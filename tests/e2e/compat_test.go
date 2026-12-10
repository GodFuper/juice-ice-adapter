package e2e

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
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

	for _, p := range []*playerHarness{pA, pB} {
		resp, err := p.rpc.Call("status")
		if err != nil {
			t.Fatalf("%s status: %v", p.login, err)
		}
		var statusStr string
		if err := json.Unmarshal(resp.Result, &statusStr); err != nil {
			t.Fatalf("%s status result must be JSON string: %v (%s)", p.login, err, string(resp.Result))
		}
		var st struct {
			Relays []struct {
				Ice struct {
					Connected   bool   `json:"connected"`
					LocCandType string `json:"loc_cand_type"`
					RemCandType string `json:"rem_cand_type"`
				} `json:"ice"`
			} `json:"relays"`
		}
		if err := json.Unmarshal([]byte(statusStr), &st); err != nil {
			t.Fatalf("%s status JSON parse: %v", p.login, err)
		}
		if len(st.Relays) != 1 || !st.Relays[0].Ice.Connected {
			t.Fatalf("%s status expected 1 connected relay, got %+v", p.login, st.Relays)
		}
		// On localhost loopback, --force-relay filters signalled candidates (checked via sawRelay above),
		// but both jar and juice may still select a host/prflx pair locally per RFC 8445.
		if st.Relays[0].Ice.LocCandType == "" || st.Relays[0].Ice.RemCandType == "" {
			t.Fatalf("%s status missing candidate types: %+v", p.login, st.Relays[0].Ice)
		}
	}

	if _, err := pA.rpc.Call("disconnectFromPeer", pB.uid); err != nil {
		t.Fatalf("A disconnectFromPeer: %v", err)
	}
	if _, err := pB.rpc.Call("disconnectFromPeer", pA.uid); err != nil {
		t.Fatalf("B disconnectFromPeer: %v", err)
	}

	downDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(downDeadline) {
		pA.mu.Lock()
		upA := pA.connected[pB.uid]
		pA.mu.Unlock()
		pB.mu.Lock()
		upB := pB.connected[pA.uid]
		pB.mu.Unlock()
		needA := kindA == kindJuice && upA
		needB := kindB == kindJuice && upB
		if !needA && !needB {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	pA.mu.Lock()
	upA := pA.connected[pB.uid]
	pA.mu.Unlock()
	pB.mu.Lock()
	upB := pB.connected[pA.uid]
	pB.mu.Unlock()
	if (kindA == kindJuice && upA) || (kindB == kindJuice && upB) {
		t.Fatalf("expected onConnected(false) from juice after disconnectFromPeer (A=%v/%v, B=%v/%v)", kindA, upA, kindB, upB)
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


func TestCompatJuiceJarLostOfferAndReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var ptrA, ptrB atomic.Pointer[playerHarness]
	var droppedFirstOffer atomic.Bool
	forwardIce := func(target *atomic.Pointer[playerHarness], fromID int64, payload json.RawMessage, dropFirst bool) {
		if dropFirst && droppedFirstOffer.CompareAndSwap(false, true) {
			return
		}
		dst := target.Load()
		if dst == nil {
			return
		}
		dst.mu.Lock()
		dst.iceQueue = append(dst.iceQueue, iceEnvelope{remoteID: fromID, payload: payload})
		dst.mu.Unlock()
	}

	pA := startPlayerAdapter(t, ctx, kindJuice, 1, "Alpha", false, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrB, 1, payload, true)
	})
	ptrA.Store(pA)
	pB := startPlayerAdapter(t, ctx, kindJar, 2, "Bravo", false, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrA, 2, payload, false)
	})
	ptrB.Store(pB)

	for _, p := range []*playerHarness{pA, pB} {
		if _, err := p.rpc.Call("setLobbyInitMode", "normal"); err != nil {
			t.Fatalf("%s setLobbyInitMode: %v", p.login, err)
		}
		g, err := StartFakeGameWithOptions(ctx, p.gpgPort, p.uid, FakeGameOptions{StayInLobby: true})
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
		if err := p.game.WaitLobby(10 * time.Second); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := pA.rpc.Call("hostGame", "scmp_009"); err != nil {
		t.Fatal(err)
	}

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
					var payloadStr string
					if len(env.payload) > 0 && env.payload[0] == '"' {
						_ = json.Unmarshal(env.payload, &payloadStr)
					} else {
						payloadStr = string(env.payload)
					}
					_, _ = p.rpc.Call("iceMsg", env.remoteID, payloadStr)
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	waitConnected := func(want bool, requireJar bool, timeout time.Duration) {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			pA.mu.Lock()
			a := pA.connected[pB.uid]
			pA.mu.Unlock()
			pB.mu.Lock()
			b := pB.connected[pA.uid]
			pB.mu.Unlock()
			if a == want && (!requireJar || b == want) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		outA, _ := os.ReadFile(filepath.Join(pA.logDir, "adapter-stdout.log"))
		outB, _ := os.ReadFile(filepath.Join(pB.logDir, "adapter-stdout.log"))
		t.Fatalf("timed out waiting for connected=%v between juice and jar\n--- A ---\n%s\n--- B ---\n%s", want, string(outA), string(outB))
	}

	if _, err := pA.rpc.Call("connectToPeer", pB.login, pB.uid, true); err != nil {
		t.Fatal(err)
	}
	if _, err := pB.rpc.Call("joinGame", pA.login, pA.uid); err != nil {
		t.Fatal(err)
	}
	// First offer from juice was dropped, so juice must re-offer after 4s and connect with jar.
	waitConnected(true, true, 20*time.Second)

	// Disconnect and reconnect the same pair.
	// faf-ice-adapter.jar 3.4.2 does not reliably emit onConnected(false) on disconnectFromPeer,
	// so require the down event from juice and reset jar's tracked state before reconnect.
	if _, err := pA.rpc.Call("disconnectFromPeer", pB.uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pB.rpc.Call("disconnectFromPeer", pA.uid); err != nil {
		t.Fatal(err)
	}
	waitConnected(false, false, 5*time.Second)
	// Let faf-ice-adapter.jar finish async ice4j teardown before reconnecting the same peer id.
	teardownDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(teardownDeadline) {
		resp, err := pB.rpc.Call("status")
		if err == nil {
			var stStr string
			if err := json.Unmarshal(resp.Result, &stStr); err == nil {
				var st struct {
					Relays []any `json:"relays"`
				}
				if json.Unmarshal([]byte(stStr), &st) == nil && len(st.Relays) == 0 {
					break
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	pB.mu.Lock()
	pB.connected[pA.uid] = false
	pB.mu.Unlock()

	if _, err := pA.rpc.Call("connectToPeer", pB.login, pB.uid, true); err != nil {
		t.Fatal(err)
	}
	if _, err := pB.rpc.Call("connectToPeer", pA.login, pA.uid, false); err != nil {
		t.Fatal(err)
	}
	waitConnected(true, true, 20*time.Second)

	_, _ = pA.rpc.Call("quit")
	_, _ = pB.rpc.Call("quit")
	cancel()
	<-pumpDone
}

// rewriteIceCandidates unwraps an optional JSON-quoted ICE message, applies mutate to each
// candidate object, and re-marshals the payload.
func rewriteIceCandidates(raw json.RawMessage, mutate func(map[string]any)) json.RawMessage {
	var inner string
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &inner); err == nil {
			raw = json.RawMessage(inner)
		}
	}
	var msg map[string]any
	if err := json.Unmarshal(raw, &msg); err != nil {
		return raw
	}
	cands, ok := msg["candidates"].([]any)
	if !ok {
		return raw
	}
	for _, item := range cands {
		if c, ok := item.(map[string]any); ok {
			mutate(c)
		}
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return raw
	}
	return out
}

// TestJuiceTurnFallbackWithoutForceRelay models two Symmetric NATs locally by
// keeping host/srflx candidates in the SDP (pointing to an unreachable port)
// without --force-relay so libjuice must fall back to LocalTurnServer.
func TestJuiceTurnFallbackWithoutForceRelay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	turnSrv, err := StartLocalTurnServer()
	if err != nil {
		t.Fatalf("StartLocalTurnServer: %v", err)
	}
	defer turnSrv.Close()

	deadPort := freeUdpPort(t)
	sabotageDirectCandidates := func(raw json.RawMessage) json.RawMessage {
		return rewriteIceCandidates(raw, func(c map[string]any) {
			if typ, _ := c["type"].(string); typ != "RELAYED_CANDIDATE" {
				c["port"] = deadPort
			}
		})
	}

	var pA, pB *playerHarness
	pA = startPlayerAdapter(t, ctx, kindJuice, 11, "TurnNoForceA", false, func(remoteID int64, payload json.RawMessage) {
		if pB == nil {
			return
		}
		pB.mu.Lock()
		pB.iceQueue = append(pB.iceQueue, iceEnvelope{remoteID: 11, payload: sabotageDirectCandidates(payload)})
		pB.mu.Unlock()
	})
	pB = startPlayerAdapter(t, ctx, kindJuice, 12, "TurnNoForceB", false, func(remoteID int64, payload json.RawMessage) {
		pA.mu.Lock()
		pA.iceQueue = append(pA.iceQueue, iceEnvelope{remoteID: 12, payload: sabotageDirectCandidates(payload)})
		pA.mu.Unlock()
	})

	for _, p := range []*playerHarness{pA, pB} {
		if _, err := p.rpc.Call("setIceServers", turnSrv.IceServerConfigs()); err != nil {
			t.Fatalf("%s setIceServers: %v", p.login, err)
		}
		g, err := StartFakeGame(ctx, p.gpgPort, p.uid)
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
		if err := p.game.WaitLobby(10 * time.Second); err != nil {
			t.Fatal(err)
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
					if _, err := p.rpc.Call("iceMsg", env.remoteID, string(env.payload)); err != nil {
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
		t.Fatalf("%v\n--- A ---\n%s\n--- B ---\n%s", err, string(outA), string(outB))
	}
	if err := pB.game.WaitLaunched(25 * time.Second); err != nil {
		outA, _ := os.ReadFile(filepath.Join(pA.logDir, "adapter-stdout.log"))
		outB, _ := os.ReadFile(filepath.Join(pB.logDir, "adapter-stdout.log"))
		t.Fatalf("%v\n--- A ---\n%s\n--- B ---\n%s", err, string(outA), string(outB))
	}

	_, _ = pA.rpc.Call("quit")
	_, _ = pB.rpc.Call("quit")
	cancel()
	<-pumpDone
}

// extractTurnXorPeerIPv4 returns the IPv4 XOR-PEER-ADDRESS from STUN CreatePermission (0x0008)
// or SendIndication (0x0016) packets, or nil for all other packets.
func extractTurnXorPeerIPv4(pkt []byte) net.IP {
	if len(pkt) < 20 || binary.BigEndian.Uint32(pkt[4:8]) != 0x2112A442 {
		return nil
	}
	msgType := binary.BigEndian.Uint16(pkt[0:2])
	if msgType != 0x0008 && msgType != 0x0016 {
		return nil
	}
	msgLen := int(binary.BigEndian.Uint16(pkt[2:4]))
	end := 20 + msgLen
	if end > len(pkt) {
		end = len(pkt)
	}
	for off := 20; off+4 <= end; {
		attrType := binary.BigEndian.Uint16(pkt[off : off+2])
		attrLen := int(binary.BigEndian.Uint16(pkt[off+2 : off+4]))
		valStart := off + 4
		if valStart+attrLen > end {
			break
		}
		if attrType == 0x0012 && attrLen >= 8 && pkt[valStart+1] == 0x01 {
			val := pkt[valStart+4 : valStart+8]
			return net.IPv4(val[0]^0x21, val[1]^0x12, val[2]^0xA4, val[3]^0x42)
		}
		off = valStart + ((attrLen + 3) &^ 3)
	}
	return nil
}

// TestJuicePublicRelaySkipsPrivateHostPeers verifies that when libjuice holds a public
// RELAYED candidate (203.0.113.2) and receives a private RFC1918 host candidate from a peer,
// it never sends TURN CreatePermission or SendIndication to that private IP (which causes
// coturn to close the client's allocation on ENETUNREACH).
func TestJuicePublicRelaySkipsPrivateHostPeers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	turnSrv, err := StartLocalTurnServerWithRelayIP("203.0.113.2")
	if err != nil {
		t.Fatalf("StartLocalTurnServerWithRelayIP: %v", err)
	}
	defer turnSrv.Close()

	proxyLn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	defer proxyLn.Close()
	proxyPort := proxyLn.LocalAddr().(*net.UDPAddr).Port

	turnTarget, err := net.ResolveUDPAddr("udp4", fmt.Sprintf("%s:%d", turnSrv.IP, turnSrv.Port))
	if err != nil {
		t.Fatalf("resolve turnTarget: %v", err)
	}

	var privateTargetHits atomic.Int32
	var publicTargetHits atomic.Int32
	var firstPrivatePeer atomic.Value
	var mu sync.Mutex
	sessions := map[string]*net.UDPConn{}
	proxyDone := make(chan struct{})
	go func() {
		defer close(proxyDone)
		buf := make([]byte, 4096)
		for {
			n, clientAddr, err := proxyLn.ReadFrom(buf)
			if err != nil {
				return
			}
			pkt := append([]byte(nil), buf[:n]...)
			key := clientAddr.String()

			if peerIP := extractTurnXorPeerIPv4(pkt); peerIP != nil {
				if peerIP.IsPrivate() || peerIP.IsLoopback() || peerIP.IsLinkLocalUnicast() {
					if privateTargetHits.Add(1) == 1 {
						firstPrivatePeer.Store(peerIP.String())
					}
					continue
				}
				publicTargetHits.Add(1)
			}

			mu.Lock()
			upstream := sessions[key]
			if upstream == nil {
				c, err := net.DialUDP("udp4", nil, turnTarget)
				if err == nil {
					upstream = c
					sessions[key] = c
					ca := clientAddr
					go func(uc *net.UDPConn, dst net.Addr) {
						rbuf := make([]byte, 4096)
						for {
							rn, err := uc.Read(rbuf)
							if err != nil {
								return
							}
							_, _ = proxyLn.WriteTo(rbuf[:rn], dst)
						}
					}(c, ca)
				}
			}
			mu.Unlock()
			if upstream != nil {
				_, _ = upstream.Write(pkt)
			}
		}
	}()
	defer func() {
		_ = proxyLn.Close()
		<-proxyDone
		mu.Lock()
		for _, c := range sessions {
			_ = c.Close()
		}
		mu.Unlock()
	}()

	deadPort := freeUdpPort(t)
	rewriteCandidates := func(raw json.RawMessage) json.RawMessage {
		return rewriteIceCandidates(raw, func(c map[string]any) {
			switch typ, _ := c["type"].(string); typ {
			case "HOST_CANDIDATE":
				c["ip"] = "192.168.250.100"
				c["port"] = deadPort
			case "SERVER_REFLEXIVE_CANDIDATE":
				c["port"] = deadPort
			}
		})
	}

	iceServers := []map[string]any{
		{"urls": []string{fmt.Sprintf("stun://127.0.0.1:%d", proxyPort)}},
		{
			"urls":       []string{fmt.Sprintf("turn://127.0.0.1:%d?transport=udp", proxyPort)},
			"username":   turnSrv.User,
			"credential": turnSrv.Pass,
		},
	}

	var pA, pB *playerHarness
	pA = startPlayerAdapter(t, ctx, kindJuice, 21, "PublicRelayA", false, func(_ int64, payload json.RawMessage) {
		if pB == nil {
			return
		}
		pB.mu.Lock()
		pB.iceQueue = append(pB.iceQueue, iceEnvelope{remoteID: 21, payload: rewriteCandidates(payload)})
		pB.mu.Unlock()
	})
	pB = startPlayerAdapter(t, ctx, kindJuice, 22, "PublicRelayB", false, func(_ int64, payload json.RawMessage) {
		pA.mu.Lock()
		pA.iceQueue = append(pA.iceQueue, iceEnvelope{remoteID: 22, payload: rewriteCandidates(payload)})
		pA.mu.Unlock()
	})

	for _, p := range []*playerHarness{pA, pB} {
		if _, err := p.rpc.Call("setIceServers", iceServers); err != nil {
			t.Fatalf("%s setIceServers: %v", p.login, err)
		}
		g, err := StartFakeGame(ctx, p.gpgPort, p.uid)
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
		if err := p.game.WaitLobby(10 * time.Second); err != nil {
			t.Fatal(err)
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
					if _, err := p.rpc.Call("iceMsg", env.remoteID, string(env.payload)); err != nil {
						t.Logf("%s iceMsg error: %v", p.login, err)
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if publicTargetHits.Load() >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if publicTargetHits.Load() < 2 {
		t.Fatalf("expected libjuice to send TURN checks to public relay 203.0.113.2, got %d", publicTargetHits.Load())
	}
	// Give connectivity checks a moment to ensure no delayed private-IP TURN requests are sent.
	time.Sleep(500 * time.Millisecond)

	if hits := privateTargetHits.Load(); hits != 0 {
		t.Fatalf("libjuice sent %d TURN CreatePermission/SendIndication packets to private host IP (first=%v)", hits, firstPrivatePeer.Load())
	}

	_, _ = pA.rpc.Call("quit")
	_, _ = pB.rpc.Call("quit")
	cancel()
	<-pumpDone
}
