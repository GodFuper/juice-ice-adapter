package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func findAdapterExe(t *testing.T) string {
	t.Helper()
	if env := os.Getenv("JUICE_ADAPTER_EXE"); env != "" {
		return env
	}
	candidates := []string{
		filepath.Join("..", "..", "build", "windows-x64-release", "Release", "juice-ice-adapter.exe"),
		filepath.Join("..", "..", "build", "windows-x64-debug", "Debug", "juice-ice-adapter.exe"),
		filepath.Join("..", "..", "build", "linux-release", "juice-ice-adapter"),
		filepath.Join("..", "..", "build", "linux-asan", "juice-ice-adapter"),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			abs, err := filepath.Abs(c)
			if err == nil {
				return abs
			}
			return c
		}
	}
	t.Fatal("juice-ice-adapter binary not found; set JUICE_ADAPTER_EXE or build the project first")
	return ""
}

func freeTcpPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func dialRpcWithRetry(ctx context.Context, port int) (net.Conn, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for i := 0; i < 150 && ctx.Err() == nil; i++ {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			return conn, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, fmt.Errorf("timed out connecting to RPC port %d", port)
}

func TestCliMissingPortsExitsWith2(t *testing.T) {
	exe := findAdapterExe(t)
	cmd := exec.Command(exe, "--id", "1", "--login", "NoPorts")
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected non-zero exit error, got %v", err)
	}
	if exitErr.ExitCode() != 2 {
		t.Fatalf("expected exit code 2, got %d", exitErr.ExitCode())
	}
}

func TestCliLogDirStatusAndQuit(t *testing.T) {
	exe := findAdapterExe(t)
	rpcPort := freeTcpPort(t)
	gpgPort := freeTcpPort(t)
	logDir := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe,
		"--id", "42",
		"--login", "Test{Player}",
		"--rpc-port", strconv.Itoa(rpcPort),
		"--gpgnet-port", strconv.Itoa(gpgPort),
		"--access-token", "dummy-token",
	)
	cmd.Env = append(os.Environ(), "LOG_DIR="+logDir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	conn, err := dialRpcWithRetry(ctx, rpcPort)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	rpc := NewRpcClient(conn, nil)
	resp, err := rpc.Call("status")
	if err != nil {
		t.Fatal(err)
	}
	var statusStr string
	if err := json.Unmarshal(resp.Result, &statusStr); err != nil {
		t.Fatal(err)
	}
	var st struct {
		Version string `json:"version"`
		Options struct {
			PlayerID    int64  `json:"player_id"`
			PlayerLogin string `json:"player_login"`
		} `json:"options"`
	}
	if err := json.Unmarshal([]byte(statusStr), &st); err != nil {
		t.Fatal(err)
	}
	if st.Version != "juice-ice-adapter" {
		t.Fatalf("unexpected version: %q", st.Version)
	}
	if st.Options.PlayerID != 42 || st.Options.PlayerLogin != "Test{Player}" {
		t.Fatalf("unexpected status options: %+v", st.Options)
	}
	if fe := rpc.FramingError(); fe != nil {
		t.Fatalf("JJsonPeer framing error: %v", fe)
	}

	if _, err := rpc.Call("quit"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("expected clean exit after quit, got %v", err)
	}

	logPath := filepath.Join(logDir, "juice-ice-adapter.log")
	data, err := os.ReadFile(logPath)
	if err != nil || len(data) == 0 {
		t.Fatalf("expected non-empty log file at %s, err=%v", logPath, err)
	}
}

type gameStateRecorder struct {
	mu     sync.Mutex
	states []string
}

func (r *gameStateRecorder) record(msg RpcMessage) {
	if msg.Method != "onGpgNetMessageReceived" || len(msg.Params) < 2 {
		return
	}
	var header string
	if json.Unmarshal(msg.Params[0], &header) != nil || header != "GameState" {
		return
	}
	var args []any
	if json.Unmarshal(msg.Params[1], &args) != nil || len(args) == 0 {
		return
	}
	r.mu.Lock()
	r.states = append(r.states, fmt.Sprint(args[0]))
	r.mu.Unlock()
}

func (r *gameStateRecorder) wait(want []string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		ok := true
		for _, w := range want {
			if !slices.Contains(r.states, w) {
				ok = false
				break
			}
		}
		r.mu.Unlock()
		if ok {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func (r *gameStateRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return "[" + strings.Join(r.states, " ") + "]"
}

func runEarlyIdleRound(t *testing.T, exe string) (int, error) {
	rpcPort := freeTcpPort(t)
	gpgPort := freeTcpPort(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe,
		"--id", "4830",
		"--login", "early",
		"--rpc-port", strconv.Itoa(rpcPort),
		"--gpgnet-port", strconv.Itoa(gpgPort),
	)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	seen := &gameStateRecorder{}
	rpcErrCh := make(chan error, 1)
	go func() {
		conn, err := dialRpcWithRetry(ctx, rpcPort)
		if err != nil {
			rpcErrCh <- err
			return
		}
		defer conn.Close()
		rpc := NewRpcClient(conn, seen.record)
		_, err = rpc.Call("setLobbyInitMode", "normal")
		if err != nil {
			rpcErrCh <- err
			return
		}
		rpcErrCh <- nil
		<-ctx.Done()
	}()

	var game net.Conn
	dials := 0
	start := time.Now()
	for game == nil {
		if time.Since(start) > 10*time.Second {
			return dials, errors.New("adapter never listened on GPGNet port")
		}
		dials++
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", gpgPort), time.Second)
		if err != nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		game = c
	}
	defer game.Close()

	idleBytes, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Idle"}})
	if err != nil {
		return dials, err
	}
	if _, err := game.Write(idleBytes); err != nil {
		return dials, err
	}

	r := bufio.NewReader(game)
	_ = game.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		m, err := ReadGpgMessage(r)
		if err != nil {
			return dials, fmt.Errorf("no CreateLobby: %w", err)
		}
		if m.Command == "CreateLobby" {
			break
		}
	}

	lobbyBytes, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Lobby"}})
	if err != nil {
		return dials, err
	}
	if _, err := game.Write(lobbyBytes); err != nil {
		return dials, err
	}

	_ = game.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, err := ReadGpgMessage(r)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			break
		}
		if errors.Is(err, io.EOF) || err != nil {
			return dials, fmt.Errorf("GPGNet connection closed after CreateLobby: %w", err)
		}
	}

	if err := <-rpcErrCh; err != nil {
		return dials, err
	}
	if !seen.wait([]string{"Idle", "Lobby"}, 2*time.Second) {
		return dials, fmt.Errorf("RPC client saw %s, expected Idle and Lobby", seen.String())
	}
	return dials, nil
}

func TestEarlyIdleBeforeAccept(t *testing.T) {
	exe := findAdapterExe(t)
	rounds := 10
	if v, err := strconv.Atoi(os.Getenv("JUICE_E2E_ROUNDS")); err == nil && v > 0 {
		rounds = v
	}
	for i := 0; i < rounds; i++ {
		dials, err := runEarlyIdleRound(t, exe)
		if err != nil {
			t.Fatalf("round %d (dials=%d) failed: %v", i+1, dials, err)
		}
		t.Logf("round %d: ok (dials=%d)", i+1, dials)
	}
}

func TestAutoInitModeCreateLobbyAfterRpc(t *testing.T) {
	exe := findAdapterExe(t)
	rpcPort := freeTcpPort(t)
	gpgPort := freeTcpPort(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe,
		"--id", "101",
		"--login", "AutoPlayer",
		"--rpc-port", strconv.Itoa(rpcPort),
		"--gpgnet-port", strconv.Itoa(gpgPort),
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	rpcConn, err := dialRpcWithRetry(ctx, rpcPort)
	if err != nil {
		t.Fatal(err)
	}
	defer rpcConn.Close()
	rpc := NewRpcClient(rpcConn, nil)
	if _, err := rpc.Call("setLobbyInitMode", "auto"); err != nil {
		t.Fatal(err)
	}

	gpgConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", gpgPort), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer gpgConn.Close()

	idleBytes, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Idle"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gpgConn.Write(idleBytes); err != nil {
		t.Fatal(err)
	}

	r := bufio.NewReader(gpgConn)
	_ = gpgConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	m, err := ReadGpgMessage(r)
	if err != nil {
		t.Fatal(err)
	}
	if m.Command != "CreateLobby" || len(m.Args) < 1 {
		t.Fatalf("expected CreateLobby, got %+v", m)
	}
	initMode, ok := m.Args[0].(int32)
	if !ok || initMode != 1 {
		t.Fatalf("expected CreateLobby initMode=1 for auto, got %v", m.Args[0])
	}

	_, _ = rpc.Call("quit")
}

func TestProcessKeepSessionOnGameExit(t *testing.T) {
	exe := findAdapterExe(t)
	rpcPort := freeTcpPort(t)
	gpgPort := freeTcpPort(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe,
		"--id", "101",
		"--login", "HoldPlayer",
		"--rpc-port", strconv.Itoa(rpcPort),
		"--gpgnet-port", strconv.Itoa(gpgPort),
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	rpcConn, err := dialRpcWithRetry(ctx, rpcPort)
	if err != nil {
		t.Fatal(err)
	}
	defer rpcConn.Close()

	gpgDisconnected := make(chan struct{}, 4)
	rpc := NewRpcClient(rpcConn, func(msg RpcMessage) {
		if msg.Method == "onConnectionStateChanged" && len(msg.Params) >= 1 {
			var st string
			if json.Unmarshal(msg.Params[0], &st) == nil && st == "Disconnected" {
				select {
				case gpgDisconnected <- struct{}{}:
				default:
				}
			}
		}
	})

	gpgConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", gpgPort), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer gpgConn.Close()

	if _, err := rpc.Call("setKeepSessionOnGameExit", 5); err != nil {
		t.Fatalf("setKeepSessionOnGameExit: %v", err)
	}
	if _, err := rpc.Call("connectToPeer", "Peer2", 202, true); err != nil {
		t.Fatalf("connectToPeer: %v", err)
	}

	launchBytes, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Launching"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gpgConn.Write(launchBytes); err != nil {
		t.Fatal(err)
	}

	type peerPortsResult struct {
		LobbyPort int32            `json:"lobbyPort"`
		Peers     map[string]int32 `json:"peers"`
	}
	getPeerPorts := func() peerPortsResult {
		raw, err := rpc.Call("peerPorts")
		if err != nil {
			t.Fatalf("peerPorts: %v", err)
		}
		var res peerPortsResult
		if err := json.Unmarshal(raw.Result, &res); err != nil {
			t.Fatalf("unmarshal peerPorts %s: %v", string(raw.Result), err)
		}
		return res
	}

	before := getPeerPorts()
	if before.LobbyPort <= 0 || before.Peers["202"] <= 0 {
		t.Fatalf("unexpected peerPorts before exit: %+v", before)
	}

	_ = gpgConn.Close()
	select {
	case <-gpgDisconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for onConnectionStateChanged(Disconnected)")
	}

	duringHold := getPeerPorts()
	if duringHold.LobbyPort != before.LobbyPort || duringHold.Peers["202"] != before.Peers["202"] {
		t.Fatalf("peerPorts changed during hold: before=%+v duringHold=%+v", before, duringHold)
	}

	gpgConn2, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", gpgPort), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer gpgConn2.Close()

	idleBytes, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Idle"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gpgConn2.Write(idleBytes); err != nil {
		t.Fatal(err)
	}

	r := bufio.NewReader(gpgConn2)
	_ = gpgConn2.SetReadDeadline(time.Now().Add(3 * time.Second))
	m, err := ReadGpgMessage(r)
	if err != nil {
		t.Fatal(err)
	}
	if m.Command != "CreateLobby" || len(m.Args) < 2 {
		t.Fatalf("expected CreateLobby, got %+v", m)
	}
	gotLobbyPort, ok := m.Args[1].(int32)
	if !ok || gotLobbyPort != before.LobbyPort {
		t.Fatalf("expected CreateLobby lobbyPort=%d, got %v", before.LobbyPort, m.Args[1])
	}

	_, _ = rpc.Call("quit")
}
