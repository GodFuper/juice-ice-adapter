package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func queryProcessWorkingSetKB(pid int) int64 {
	if runtime.GOOS != "windows" || pid <= 0 {
		return 0
	}
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		fmt.Sprintf("(Get-Process -Id %d -ErrorAction SilentlyContinue).WorkingSet64", pid)).Output()
	if err != nil {
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0
	}
	return v / 1024
}

func runSingleBench(t *testing.T, rec *MetricsRecorder, label string, kind adapterKind, forceRelay bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var iceServers []map[string]any
	if forceRelay {
		turnSrv, err := StartLocalTurnServer()
		if err != nil {
			t.Fatalf("start TURN: %v", err)
		}
		defer turnSrv.Close()
		iceServers = turnSrv.IceServerConfigs()
	}

	tStart := time.Now()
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

	pA := startPlayerAdapter(t, ctx, kind, 1, "Alpha", forceRelay, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrB, 1, payload)
	})
	ptrA.Store(pA)
	rpcReadyMsA := time.Since(tStart).Milliseconds()
	tBStart := time.Now()
	pB := startPlayerAdapter(t, ctx, kind, 2, "Bravo", forceRelay, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrA, 2, payload)
	})
	ptrB.Store(pB)
	rpcReadyMsB := time.Since(tBStart).Milliseconds()

	for _, p := range []*playerHarness{pA, pB} {
		if _, err := p.rpc.Call("setLobbyInitMode", "normal"); err != nil {
			t.Fatal(err)
		}
		if len(iceServers) > 0 {
			if _, err := p.rpc.Call("setIceServers", iceServers); err != nil {
				t.Fatal(err)
			}
		}
		g, err := StartFakeGame(ctx, p.gpgPort, p.uid)
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
	}
	for _, p := range []*playerHarness{pA, pB} {
		if err := p.game.WaitLobby(15 * time.Second); err != nil {
			t.Fatal(err)
		}
	}

	tLinkStart := time.Now()
	if _, err := pA.rpc.Call("hostGame", "scmp_009"); err != nil {
		t.Fatalf("hostGame: %v", err)
	}
	if _, err := pA.rpc.Call("connectToPeer", pB.login, pB.uid, true); err != nil {
		t.Fatalf("connectToPeer: %v", err)
	}
	if _, err := pB.rpc.Call("joinGame", pA.login, pA.uid); err != nil {
		t.Fatalf("joinGame: %v", err)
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

	if err := pA.game.WaitLaunched(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := pB.game.WaitLaunched(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	linkSetupMs := time.Since(tLinkStart).Milliseconds()

	time.Sleep(5 * time.Second)
	rssAKB := queryProcessWorkingSetKB(pA.cmd.Process.Pid)
	rssBKB := queryProcessWorkingSetKB(pB.cmd.Process.Pid)

	mA := pA.game.Metrics(pB.uid)
	mB := pB.game.Metrics(pA.uid)
	summary := map[string]any{
		"label":           label,
		"adapter":         string(kind),
		"force_relay":     forceRelay,
		"rpc_ready_ms_a":  rpcReadyMsA,
		"rpc_ready_ms_b":  rpcReadyMsB,
		"link_setup_ms":   linkSetupMs,
		"rss_kb_a":        rssAKB,
		"rss_kb_b":        rssBKB,
		"a_sent":          mA.Sent,
		"a_acked":         mA.Acked,
		"a_lost":          mA.Lost,
		"a_avg_rtt_us":    mA.AvgRtt.Microseconds(),
		"b_sent":          mB.Sent,
		"b_acked":         mB.Acked,
		"b_lost":          mB.Lost,
		"b_avg_rtt_us":    mB.AvgRtt.Microseconds(),
	}
	rec.Record("summary", 0, string(kind), summary, float64(linkSetupMs))
	t.Logf("%s: rpcReady=(%dms,%dms) linkSetup=%dms rss=(%dKB,%dKB) A->B(acked=%d,lost=%d,rtt=%s) B->A(acked=%d,lost=%d,rtt=%s)",
		label, rpcReadyMsA, rpcReadyMsB, linkSetupMs, rssAKB, rssBKB,
		mA.Acked, mA.Lost, mA.AvgRtt, mB.Acked, mB.Lost, mB.AvgRtt)

	_, _ = pA.rpc.Call("quit")
	_, _ = pB.rpc.Call("quit")
	cancel()
	<-pumpDone
}

func TestBenchmarkAdapters(t *testing.T) {
	if os.Getenv("JUICE_BENCH") == "" {
		t.Skip("JUICE_BENCH not set; skipping 3-way adapter benchmark")
	}
	rec := NewMetricsRecorder("Benchmark3Way")
	defer rec.Close()

	t.Run("juice_direct", func(t *testing.T) { runSingleBench(t, rec, "juice_direct", kindJuice, false) })
	t.Run("juice_relay", func(t *testing.T) { runSingleBench(t, rec, "juice_relay", kindJuice, true) })
	t.Run("netbridge_direct", func(t *testing.T) { runSingleBench(t, rec, "netbridge_direct", kindNetbridge, false) })
	t.Run("netbridge_relay", func(t *testing.T) { runSingleBench(t, rec, "netbridge_relay", kindNetbridge, true) })
	t.Run("jar_direct", func(t *testing.T) { runSingleBench(t, rec, "jar_direct", kindJar, false) })
	t.Run("jar_relay", func(t *testing.T) { runSingleBench(t, rec, "jar_relay", kindJar, true) })
}

func runImpairBench(t *testing.T, rec *MetricsRecorder, label string, kind adapterKind) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	proxy, err := StartImpairProxy(ctx)
	if err != nil {
		t.Fatalf("StartImpairProxy: %v", err)
	}
	defer proxy.Close()

	var ptrA, ptrB atomic.Pointer[playerHarness]
	forwardIce := func(target *atomic.Pointer[playerHarness], fromID int64, fromA bool, payload json.RawMessage) {
		dst := target.Load()
		if dst == nil {
			return
		}
		rewritten := proxy.RewriteCandidatesForPeer(fromA, payload)
		dst.mu.Lock()
		dst.iceQueue = append(dst.iceQueue, iceEnvelope{remoteID: fromID, payload: rewritten})
		dst.mu.Unlock()
	}

	pA := startPlayerAdapter(t, ctx, kind, 1, "Alpha", false, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrB, 1, true, payload)
	})
	ptrA.Store(pA)
	pB := startPlayerAdapter(t, ctx, kind, 2, "Bravo", false, func(_ int64, payload json.RawMessage) {
		forwardIce(&ptrA, 2, false, payload)
	})
	ptrB.Store(pB)

	for _, p := range []*playerHarness{pA, pB} {
		if _, err := p.rpc.Call("setLobbyInitMode", "normal"); err != nil {
			t.Fatal(err)
		}
		g, err := StartFakeGame(ctx, p.gpgPort, p.uid)
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
	}
	for _, p := range []*playerHarness{pA, pB} {
		if err := p.game.WaitLobby(15 * time.Second); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := pA.rpc.Call("hostGame", "scmp_009"); err != nil {
		t.Fatalf("hostGame: %v", err)
	}
	if _, err := pA.rpc.Call("connectToPeer", pB.login, pB.uid, true); err != nil {
		t.Fatalf("connectToPeer: %v", err)
	}
	if _, err := pB.rpc.Call("joinGame", pA.login, pA.uid); err != nil {
		t.Fatalf("joinGame: %v", err)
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

	if err := pA.game.WaitLaunched(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := pB.game.WaitLaunched(30 * time.Second); err != nil {
		t.Fatal(err)
	}

	// Phase 1: worst profile (150ms latency, +-50ms jitter, 5% loss) for 8s
	proxy.SetConfig(ImpairConfig{
		Latency: 150 * time.Millisecond,
		Jitter:  50 * time.Millisecond,
		Loss:    0.05,
	})
	pA.game.ResetMetrics()
	pB.game.ResetMetrics()
	stBefore := proxy.Stats()
	startA := pA.game.Metrics(pB.uid)
	startB := pB.game.Metrics(pA.uid)
	time.Sleep(8 * time.Second)

	// Phase 2: 2s full partition
	proxy.SetConfig(ImpairConfig{Blocked: true})
	time.Sleep(2 * time.Second)

	// Phase 3: restore degraded link for 3s recovery
	proxy.SetConfig(ImpairConfig{
		Latency: 150 * time.Millisecond,
		Jitter:  50 * time.Millisecond,
		Loss:    0.05,
	})
	time.Sleep(3 * time.Second)

	stAfter := proxy.Stats()
	if stAfter.RewriteErrors > 0 {
		t.Fatalf("%s: ImpairProxy had %d candidate rewrite errors", label, stAfter.RewriteErrors)
	}
	if stAfter.PktsIn <= stBefore.PktsIn || stAfter.PktsDropped <= stBefore.PktsDropped {
		t.Fatalf("%s: ImpairProxy was bypassed! (PktsIn delta=%d, PktsDropped delta=%d)",
			label, stAfter.PktsIn-stBefore.PktsIn, stAfter.PktsDropped-stBefore.PktsDropped)
	}

	endA := pA.game.Metrics(pB.uid)
	endB := pB.game.Metrics(pA.uid)
	ackedDeltaA := endA.Acked - startA.Acked
	ackedDeltaB := endB.Acked - startB.Acked
	lostDeltaA := endA.Lost - startA.Lost
	lostDeltaB := endB.Lost - startB.Lost

	summary := map[string]any{
		"label":         label,
		"adapter":       string(kind),
		"acked_delta_a": ackedDeltaA,
		"lost_delta_a":  lostDeltaA,
		"avg_rtt_ms_a":  float64(endA.AvgRtt.Microseconds()) / 1000.0,
		"max_rtt_ms_a":  float64(endA.MaxRtt.Microseconds()) / 1000.0,
		"acked_delta_b": ackedDeltaB,
		"lost_delta_b":  lostDeltaB,
		"avg_rtt_ms_b":  float64(endB.AvgRtt.Microseconds()) / 1000.0,
		"max_rtt_ms_b":  float64(endB.MaxRtt.Microseconds()) / 1000.0,
	}
	rec.Record("summary", 0, string(kind), summary, float64(ackedDeltaA+ackedDeltaB))
	t.Logf("%s (150ms+-50ms, 5%% loss, 2s partition): A->B(acked=%d,lost=%d,avgRtt=%.1fms,maxRtt=%.1fms) B->A(acked=%d,lost=%d,avgRtt=%.1fms,maxRtt=%.1fms)",
		label,
		ackedDeltaA, lostDeltaA, float64(endA.AvgRtt.Microseconds())/1000.0, float64(endA.MaxRtt.Microseconds())/1000.0,
		ackedDeltaB, lostDeltaB, float64(endB.AvgRtt.Microseconds())/1000.0, float64(endB.MaxRtt.Microseconds())/1000.0)

	if ackedDeltaA < 20 || ackedDeltaB < 20 {
		t.Fatalf("%s: expected >=20 acked pings under worst profile, got A=%d B=%d", label, ackedDeltaA, ackedDeltaB)
	}

	_, _ = pA.rpc.Call("quit")
	_, _ = pB.rpc.Call("quit")
	cancel()
	<-pumpDone
}

func TestBenchmarkImpairment(t *testing.T) {
	if os.Getenv("JUICE_BENCH") == "" {
		t.Skip("JUICE_BENCH not set; skipping 3-way impairment benchmark")
	}
	rec := NewMetricsRecorder("ImpairBench3Way")
	defer rec.Close()

	t.Run("juice_worst", func(t *testing.T) { runImpairBench(t, rec, "juice_worst", kindJuice) })
	t.Run("netbridge_worst", func(t *testing.T) { runImpairBench(t, rec, "netbridge_worst", kindNetbridge) })
	t.Run("jar_worst", func(t *testing.T) { runImpairBench(t, rec, "jar_worst", kindJar) })
}
