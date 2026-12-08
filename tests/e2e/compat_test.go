package e2e

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type adapterKind string

const (
	kindJuice     adapterKind = "juice"
	kindNetbridge adapterKind = "netbridge"
	kindJar       adapterKind = "jar"
)

type playerHarness struct {
	uid       int64
	login     string
	kind      adapterKind
	cmd       *exec.Cmd
	rpc       *RpcClient
	game      *FakeGame
	rpcPort   int
	gpgPort   int
	logDir    string
	mu        sync.Mutex
	connected map[int64]bool
	sawRelay  bool
	iceQueue  []iceEnvelope
}

type iceEnvelope struct {
	remoteID int64
	payload  json.RawMessage
}

func freeUdpPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	_ = pc.Close()
	return port
}

func startPlayerAdapter(
	t *testing.T,
	ctx context.Context,
	kind adapterKind,
	uid int64,
	login string,
	forceRelay bool,
	onIce func(remoteID int64, payload json.RawMessage),
) *playerHarness {
	t.Helper()
	rpcPort := freeTcpPort(t)
	gpgPort := freeTcpPort(t)
	lobbyPort := freeUdpPort(t)
	logDir := t.TempDir()

	args := []string{
		"--id", strconv.FormatInt(uid, 10),
		"--game-id", "1",
		"--login", login,
		"--rpc-port", strconv.Itoa(rpcPort),
		"--gpgnet-port", strconv.Itoa(gpgPort),
	}
	if kind == kindJuice || kind == kindNetbridge {
		args = append(args, "--lobby-port", strconv.Itoa(lobbyPort))
	}
	if kind == kindJuice {
		if dup := os.Getenv("JUICE_E2E_DUPLICATE_MS"); dup != "" {
			args = append(args, "--duplicate-ms", dup)
		}
	}
	if forceRelay {
		args = append(args, "--force-relay")
	}

	var cmd *exec.Cmd
	if kind == kindJuice {
		exe := findAdapterExe(t)
		cmd = exec.CommandContext(ctx, exe, args...)
	} else if kind == kindNetbridge {
		exe := os.Getenv("FAF_NETBRIDGE_EXE")
		if exe == "" {
			t.Skip("FAF_NETBRIDGE_EXE not set; skipping faf-netbridge benchmark")
		}
		cmd = exec.CommandContext(ctx, exe, args...)
	} else {
		jar := os.Getenv("FAF_ICE_ADAPTER_JAR")
		if jar == "" {
			t.Skip("FAF_ICE_ADAPTER_JAR not set; skipping jar compatibility test")
		}
		javaExe := os.Getenv("FAF_JAVA_EXE")
		if javaExe == "" {
			javaExe = "java"
		}
		cpEntries := []string{jar}
		if libDir := os.Getenv("FAF_CLIENT_LIB_DIR"); libDir != "" {
			if matches, err := filepath.Glob(filepath.Join(libDir, "javafx-*.jar")); err == nil {
				cpEntries = append(cpEntries, matches...)
			}
		}
		cp := strings.Join(cpEntries, string(os.PathListSeparator))
		javaArgs := append([]string{
			"-Dorg.ice4j.ipv6.DISABLED=true",
			"-cp", cp,
			"com.faforever.iceadapter.IceAdapter",
		}, args...)
		cmd = exec.CommandContext(ctx, javaExe, javaArgs...)
		cmd.Dir = filepath.Dir(jar)
	}
	cmd.Env = append(os.Environ(), "LOG_DIR="+logDir)
	if f, err := os.Create(filepath.Join(logDir, "adapter-stdout.log")); err == nil {
		cmd.Stdout = f
		cmd.Stderr = f
		t.Cleanup(func() { _ = f.Close() })
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s adapter (%s): %v", kind, login, err)
	}

	h := &playerHarness{
		uid:       uid,
		login:     login,
		kind:      kind,
		cmd:       cmd,
		rpcPort:   rpcPort,
		gpgPort:   gpgPort,
		logDir:    logDir,
		connected: make(map[int64]bool),
	}

	conn, err := dialRpcWithRetry(ctx, rpcPort)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		out, _ := os.ReadFile(filepath.Join(logDir, "adapter-stdout.log"))
		t.Fatalf("dial RPC for %s: %v\nadapter output:\n%s", login, err, string(out))
	}

	h.rpc = NewRpcClient(conn, func(msg RpcMessage) {
		switch msg.Method {
		case "onIceMsg":
			if len(msg.Params) < 3 {
				return
			}
			var destID int64
			if json.Unmarshal(msg.Params[1], &destID) != nil {
				return
			}
			if strings.Contains(string(msg.Params[2]), "RELAYED_CANDIDATE") {
				h.mu.Lock()
				h.sawRelay = true
				h.mu.Unlock()
			}
			onIce(destID, msg.Params[2])
		case "onConnected":
			if len(msg.Params) < 3 {
				return
			}
			var remoteID int64
			var connState bool
			if json.Unmarshal(msg.Params[1], &remoteID) == nil && json.Unmarshal(msg.Params[2], &connState) == nil {
				h.mu.Lock()
				h.connected[remoteID] = connState
				h.mu.Unlock()
			}
		}
	})

	t.Cleanup(func() {
		if h.game != nil {
			h.game.Close()
		}
		_ = conn.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return h
}

func runCompatPair(t *testing.T, scenario string, kindA, kindB adapterKind, forceRelay bool) {
	t.Helper()

	rec := NewMetricsRecorder(scenario)
	defer rec.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var iceServers []map[string]any
	if forceRelay {
		turnSrv, err := StartLocalTurnServer()
		if err != nil {
			t.Fatalf("start local TURN: %v", err)
		}
		defer turnSrv.Close()
		iceServers = turnSrv.IceServerConfigs()
	}

	var ptrA, ptrB atomic.Pointer[playerHarness]
	forwardIce := func(target *atomic.Pointer[playerHarness], fromID int64, payload json.RawMessage) {
		dst := target.Load()
		if dst == nil {
			return
		}
		dst.mu.Lock()
		dst.iceQueue = append(dst.iceQueue, iceEnvelope{remoteID: fromID, payload: payload})
		dst.mu.Unlock()
	}

	pA := startPlayerAdapter(t, ctx, kindA, 1, "Alpha", forceRelay, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrB, 1, payload)
	})
	ptrA.Store(pA)
	pB := startPlayerAdapter(t, ctx, kindB, 2, "Bravo", forceRelay, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrA, 2, payload)
	})
	ptrB.Store(pB)

	for _, p := range []*playerHarness{pA, pB} {
		if _, err := p.rpc.Call("setLobbyInitMode", "normal"); err != nil {
			t.Fatalf("%s setLobbyInitMode: %v", p.login, err)
		}
		if len(iceServers) > 0 {
			if _, err := p.rpc.Call("setIceServers", iceServers); err != nil {
				t.Fatalf("%s setIceServers: %v", p.login, err)
			}
		}
		g, err := StartFakeGame(ctx, p.gpgPort, p.uid)
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
	}

	for _, p := range []*playerHarness{pA, pB} {
		if err := p.game.WaitLobby(10 * time.Second); err != nil {
			out, _ := os.ReadFile(filepath.Join(p.logDir, "adapter-stdout.log"))
			t.Fatalf("%v\nadapter (%s) output:\n%s", err, p.kind, string(out))
		}
	}

	if _, err := pA.rpc.Call("hostGame", "scmp_009"); err != nil {
		t.Fatal(err)
	}
	if _, err := pA.rpc.Call("connectToPeer", pB.login, pB.uid, true); err != nil {
		t.Fatal(err)
	}
	if _, err := pB.rpc.Call("joinGame", pA.login, pA.uid); err != nil {
		t.Fatal(err)
	}

	// Pump ICE signalling messages until both fake games reach Launching.
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			for _, p := range []*playerHarness{pA, pB} {
				p.mu.Lock()
				q := p.iceQueue
				p.iceQueue = nil
				p.mu.Unlock()
				for _, env := range q {
					// faf-ice-adapter.jar expects iceMsg params[1] as a JSON string;
					// juice-ice-adapter accepts both JSON object and JSON string.
					var payloadStr string
					if len(env.payload) > 0 && env.payload[0] == '"' {
						_ = json.Unmarshal(env.payload, &payloadStr)
					} else {
						payloadStr = string(env.payload)
					}
					if _, err := p.rpc.Call("iceMsg", env.remoteID, payloadStr); err != nil {
						t.Logf("%s iceMsg error: %v", p.login, err)
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	if err := pA.game.WaitLaunched(25 * time.Second); err != nil {
		outA, _ := os.ReadFile(filepath.Join(pA.logDir, "adapter-stdout.log"))
		outB, _ := os.ReadFile(filepath.Join(pB.logDir, "adapter-stdout.log"))
		t.Fatalf("%v\n--- A (%s) ---\n%s\n--- B (%s) ---\n%s", err, pA.kind, string(outA), pB.kind, string(outB))
	}
	if err := pB.game.WaitLaunched(25 * time.Second); err != nil {
		outA, _ := os.ReadFile(filepath.Join(pA.logDir, "adapter-stdout.log"))
		outB, _ := os.ReadFile(filepath.Join(pB.logDir, "adapter-stdout.log"))
		t.Fatalf("%v\n--- A (%s) ---\n%s\n--- B (%s) ---\n%s", err, pA.kind, string(outA), pB.kind, string(outB))
	}

	// Hold steady traffic for 5 seconds and verify zero loss.
	time.Sleep(5 * time.Second)
	mA := pA.game.Metrics(pB.uid)
	mB := pB.game.Metrics(pA.uid)
	t.Logf("A->B metrics: %+v; B->A metrics: %+v", mA, mB)
	rec.Record("udp_metrics", pA.uid, string(kindA), mA, float64(mA.Acked))
	rec.Record("udp_metrics", pB.uid, string(kindB), mB, float64(mB.Acked))
	rec.Record("summary", 0, "", map[string]any{
		"a_avg_rtt_us": mA.AvgRtt.Microseconds(),
		"b_avg_rtt_us": mB.AvgRtt.Microseconds(),
		"a_lost":       mA.Lost,
		"b_lost":       mB.Lost,
		"force_relay":  forceRelay,
	}, float64(mA.Acked+mB.Acked))

	if mA.Acked < 10 || mB.Acked < 10 {
		t.Fatalf("expected >=10 acked pings each way, got A=%d B=%d", mA.Acked, mB.Acked)
	}
	if mA.Lost != 0 || mB.Lost != 0 {
		t.Fatalf("expected 0 lost pings on local link, got A=%d B=%d", mA.Lost, mB.Lost)
	}

	if forceRelay {
		pA.mu.Lock()
		relayA := pA.sawRelay
		pA.mu.Unlock()
		pB.mu.Lock()
		relayB := pB.sawRelay
		pB.mu.Unlock()
		if !relayA || !relayB {
			t.Fatalf("expected RELAYED_CANDIDATE on both peers in force-relay mode (A=%v, B=%v)", relayA, relayB)
		}
	}

	if _, err := pA.rpc.Call("disconnectFromPeer", pB.uid); err != nil {
		t.Fatalf("A disconnectFromPeer: %v", err)
	}
	if _, err := pB.rpc.Call("disconnectFromPeer", pA.uid); err != nil {
		t.Fatalf("B disconnectFromPeer: %v", err)
	}

	if fe := pA.rpc.FramingError(); fe != nil {
		t.Fatalf("A JJsonPeer framing error: %v", fe)
	}
	if fe := pB.rpc.FramingError(); fe != nil {
		t.Fatalf("B JJsonPeer framing error: %v", fe)
	}

	_, _ = pA.rpc.Call("quit")
	_, _ = pB.rpc.Call("quit")

	cancel()
	<-pumpDone
}

func TestCompatJuiceJuiceDirect(t *testing.T) {
	runCompatPair(t, "CompatJuiceJuiceDirect", kindJuice, kindJuice, false)
}

func TestCompatJuiceJuiceRelay(t *testing.T) {
	runCompatPair(t, "CompatJuiceJuiceRelay", kindJuice, kindJuice, true)
}

func TestCompatJarJuiceDirect(t *testing.T) {
	runCompatPair(t, "CompatJarJuiceDirect", kindJar, kindJuice, false)
}

func TestCompatJarJuiceRelay(t *testing.T) {
	runCompatPair(t, "CompatJarJuiceRelay", kindJar, kindJuice, true)
}
