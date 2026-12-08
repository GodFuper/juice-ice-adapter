package e2e

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

type impairHarness struct {
	ctx    context.Context
	cancel context.CancelFunc
	proxy  *ImpairProxy
	pA     *playerHarness
	pB     *playerHarness
	iceACt atomic.Int32
	iceBCt atomic.Int32
	done   chan struct{}
}

func setupImpairedPair(t *testing.T, timeout time.Duration) *impairHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)

	proxy, err := StartImpairProxy(ctx)
	if err != nil {
		cancel()
		t.Fatalf("StartImpairProxy: %v", err)
	}

	h := &impairHarness{
		ctx:    ctx,
		cancel: cancel,
		proxy:  proxy,
		done:   make(chan struct{}),
	}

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

	h.pA = startPlayerAdapter(t, ctx, kindJuice, 1, "Alpha", false, func(_ int64, payload json.RawMessage) {
		h.iceACt.Add(1)
		forwardIce(&ptrB, 1, true, payload)
	})
	ptrA.Store(h.pA)
	h.pB = startPlayerAdapter(t, ctx, kindJuice, 2, "Bravo", false, func(_ int64, payload json.RawMessage) {
		h.iceBCt.Add(1)
		forwardIce(&ptrA, 2, false, payload)
	})
	ptrB.Store(h.pB)

	for _, p := range []*playerHarness{h.pA, h.pB} {
		if _, err := p.rpc.Call("setLobbyInitMode", "normal"); err != nil {
			t.Fatal(err)
		}
		g, err := StartFakeGame(ctx, p.gpgPort, p.uid)
		if err != nil {
			t.Fatal(err)
		}
		p.game = g
	}

	for _, p := range []*playerHarness{h.pA, h.pB} {
		if err := p.game.WaitLobby(10 * time.Second); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := h.pA.rpc.Call("hostGame", "scmp_009"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pA.rpc.Call("connectToPeer", h.pB.login, h.pB.uid, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pB.rpc.Call("joinGame", h.pA.login, h.pA.uid); err != nil {
		t.Fatal(err)
	}

	go func() {
		defer close(h.done)
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			for _, p := range []*playerHarness{h.pA, h.pB} {
				p.mu.Lock()
				q := p.iceQueue
				p.iceQueue = nil
				p.mu.Unlock()
				for _, env := range q {
					_, _ = p.rpc.Call("iceMsg", env.remoteID, json.RawMessage(env.payload))
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	if err := h.pA.game.WaitLaunched(15 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := h.pB.game.WaitLaunched(15 * time.Second); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cancel()
		<-h.done
		proxy.Close()
	})
	return h
}

func TestImpairLossAndJitter(t *testing.T) {
	h := setupImpairedPair(t, 45*time.Second)

	h.proxy.SetConfig(ImpairConfig{
		Latency: 50 * time.Millisecond,
		Jitter:  20 * time.Millisecond,
		Loss:    0.05,
	})

	beforeA := h.pA.game.Metrics(h.pB.uid).Acked
	beforeB := h.pB.game.Metrics(h.pA.uid).Acked
	time.Sleep(6 * time.Second)
	afterA := h.pA.game.Metrics(h.pB.uid)
	afterB := h.pB.game.Metrics(h.pA.uid)

	deltaA := afterA.Acked - beforeA
	deltaB := afterB.Acked - beforeB
	t.Logf("Loss/Jitter 6s delta: A->B acked=%d (lost=%d), B->A acked=%d (lost=%d)", deltaA, afterA.Lost, deltaB, afterB.Lost)
	if deltaA < 20 || deltaB < 20 {
		t.Fatalf("expected >=20 acked pings under 5%% loss/jitter, got A=%d B=%d", deltaA, deltaB)
	}
}

func TestImpairPartition2s(t *testing.T) {
	h := setupImpairedPair(t, 45*time.Second)

	iceBefore := h.iceACt.Load()
	dropBefore := h.proxy.Stats().PktsDropped
	h.proxy.SetConfig(ImpairConfig{Blocked: true})
	time.Sleep(2 * time.Second)
	h.proxy.SetConfig(ImpairConfig{Blocked: false})
	dropAfter := h.proxy.Stats().PktsDropped
	if dropAfter <= dropBefore {
		t.Fatalf("expected ImpairProxy to drop packets during 2s partition (before=%d, after=%d)", dropBefore, dropAfter)
	}
	if h.iceACt.Load() != iceBefore {
		t.Fatalf("expected no ICE restart during 2s partition (before=%d, after=%d)", iceBefore, h.iceACt.Load())
	}

	midA := h.pA.game.Metrics(h.pB.uid).Acked
	midB := h.pB.game.Metrics(h.pA.uid).Acked
	time.Sleep(3 * time.Second)
	afterA := h.pA.game.Metrics(h.pB.uid).Acked
	afterB := h.pB.game.Metrics(h.pA.uid).Acked

	t.Logf("Post-2s-partition 3s delta: A->B=%d, B->A=%d", afterA-midA, afterB-midB)
	if afterA-midA < 10 || afterB-midB < 10 {
		t.Fatalf("traffic did not resume after 2s partition (A=%d B=%d)", afterA-midA, afterB-midB)
	}
}

func TestImpairPartition12sRestartsIce(t *testing.T) {
	h := setupImpairedPair(t, 60*time.Second)

	iceBefore := h.iceACt.Load()
	h.proxy.SetConfig(ImpairConfig{Blocked: true})
	time.Sleep(12 * time.Second)
	iceDuring := h.iceACt.Load()
	t.Logf("Offerer onIceMsg count before=%d, after 12s partition=%d", iceBefore, iceDuring)
	if iceDuring <= iceBefore {
		t.Fatalf("expected offerer to restart ICE and emit new candidates after >10s echo timeout")
	}

	h.proxy.SetConfig(ImpairConfig{Blocked: false})
	midA := h.pA.game.Metrics(h.pB.uid).Acked
	midB := h.pB.game.Metrics(h.pA.uid).Acked

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		curA := h.pA.game.Metrics(h.pB.uid).Acked
		curB := h.pB.game.Metrics(h.pA.uid).Acked
		if curA-midA >= 10 && curB-midB >= 10 {
			t.Logf("Recovered after 12s partition: A->B +%d, B->A +%d", curA-midA, curB-midB)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("ICE did not recover after 12s partition (A delta=%d, B delta=%d)",
		h.pA.game.Metrics(h.pB.uid).Acked-midA, h.pB.game.Metrics(h.pA.uid).Acked-midB)
}

func TestDuplicateMsReducesLoss(t *testing.T) {
	runCase := func(dupMs string) (PeerMetrics, PeerMetrics, ImpairStats) {
		if dupMs != "" {
			t.Setenv("JUICE_E2E_DUPLICATE_MS", dupMs)
		} else {
			t.Setenv("JUICE_E2E_DUPLICATE_MS", "")
		}
		h := setupImpairedPair(t, 45*time.Second)
		h.proxy.SetConfig(ImpairConfig{
			Latency: 40 * time.Millisecond,
			Jitter:  10 * time.Millisecond,
			Loss:    0.10,
		})
		h.pA.game.ResetMetrics()
		h.pB.game.ResetMetrics()
		bA := h.pA.game.Metrics(h.pB.uid)
		bB := h.pB.game.Metrics(h.pA.uid)
		sBefore := h.proxy.Stats()
		time.Sleep(8 * time.Second)
		aA := h.pA.game.Metrics(h.pB.uid)
		aB := h.pB.game.Metrics(h.pA.uid)
		sAfter := h.proxy.Stats()

		deltaA := PeerMetrics{
			Sent:   aA.Sent - bA.Sent,
			Acked:  aA.Acked - bA.Acked,
			Lost:   aA.Lost - bA.Lost,
			Heard:  aA.Heard - bA.Heard,
			P50Rtt: aA.P50Rtt,
			P95Rtt: aA.P95Rtt,
			P99Rtt: aA.P99Rtt,
			Frozen: aA.Frozen - bA.Frozen,
			Pauses: aA.Pauses - bA.Pauses,
		}
		deltaB := PeerMetrics{
			Sent:   aB.Sent - bB.Sent,
			Acked:  aB.Acked - bB.Acked,
			Lost:   aB.Lost - bB.Lost,
			Heard:  aB.Heard - bB.Heard,
			P50Rtt: aB.P50Rtt,
			P95Rtt: aB.P95Rtt,
			P99Rtt: aB.P99Rtt,
			Frozen: aB.Frozen - bB.Frozen,
			Pauses: aB.Pauses - bB.Pauses,
		}
		stats := ImpairStats{
			PktsIn:      sAfter.PktsIn - sBefore.PktsIn,
			PktsOut:     sAfter.PktsOut - sBefore.PktsOut,
			PktsDropped: sAfter.PktsDropped - sBefore.PktsDropped,
			BytesIn:     sAfter.BytesIn - sBefore.BytesIn,
			BytesOut:    sAfter.BytesOut - sBefore.BytesOut,
		}
		return deltaA, deltaB, stats
	}

	offA, offB, offStats := runCase("-1")
	onA, onB, onStats := runCase("20")

	rec := NewMetricsRecorder("DuplicateMsReducesLoss")
	defer rec.Close()
	recordCase := func(label string, a, b PeerMetrics, st ImpairStats) {
		rec.Record("summary", 0, label, map[string]any{
			"acked":        a.Acked + b.Acked,
			"lost":         a.Lost + b.Lost,
			"heard":        a.Heard + b.Heard,
			"p50_ms":       float64(a.P50Rtt.Microseconds()) / 1000.0,
			"p95_ms":       float64(a.P95Rtt.Microseconds()) / 1000.0,
			"p99_ms":       float64(a.P99Rtt.Microseconds()) / 1000.0,
			"frozen_ms":    float64((a.Frozen + b.Frozen).Microseconds()) / 1000.0,
			"pauses":       a.Pauses + b.Pauses,
			"proxy_in":     st.PktsIn,
			"proxy_out":    st.PktsOut,
			"proxy_drop":   st.PktsDropped,
			"proxy_bytes":  st.BytesIn,
		}, float64(a.Lost+b.Lost))
	}
	recordCase("dup=off", offA, offB, offStats)
	recordCase("dup=20", onA, onB, onStats)

	t.Logf("10%% loss WITHOUT --duplicate-ms: A->B(acked=%d,lost=%d,heard=%d,p95=%v,frozen=%v,pauses=%d) B->A(acked=%d,lost=%d,heard=%d) proxy(in=%d,out=%d,drop=%d)",
		offA.Acked, offA.Lost, offA.Heard, offA.P95Rtt, offA.Frozen, offA.Pauses,
		offB.Acked, offB.Lost, offB.Heard, offStats.PktsIn, offStats.PktsOut, offStats.PktsDropped)
	t.Logf("10%% loss WITH --duplicate-ms 20: A->B(acked=%d,lost=%d,heard=%d,p95=%v,frozen=%v,pauses=%d) B->A(acked=%d,lost=%d,heard=%d) proxy(in=%d,out=%d,drop=%d)",
		onA.Acked, onA.Lost, onA.Heard, onA.P95Rtt, onA.Frozen, onA.Pauses,
		onB.Acked, onB.Lost, onB.Heard, onStats.PktsIn, onStats.PktsOut, onStats.PktsDropped)

	if onA.Lost+onB.Lost >= offA.Lost+offB.Lost {
		t.Fatalf("expected --duplicate-ms 20 to strictly reduce lost pings (off=%d, on=%d)",
			offA.Lost+offB.Lost, onA.Lost+onB.Lost)
	}
	if onA.Heard > onB.Sent+2 {
		t.Fatalf("expected FakeGame Heard deduplication (heard=%d > sent=%d)", onA.Heard, onB.Sent)
	}
	if onStats.PktsIn <= offStats.PktsIn {
		t.Fatalf("expected ImpairProxy PktsIn to reflect duplicated traffic (off=%d, on=%d)",
			offStats.PktsIn, onStats.PktsIn)
	}
}

func TestImpairBurstAndTelemetry(t *testing.T) {
	h := setupImpairedPair(t, 45*time.Second)
	h.proxy.SetSeed(123)
	h.proxy.SetConfig(ImpairConfig{
		Latency:       35 * time.Millisecond,
		Jitter:        10 * time.Millisecond,
		Loss:          0.08,
		BurstMeanLen:  2.5,
		BandwidthKbps: 256,
	})
	h.pA.game.ResetMetrics()
	h.pB.game.ResetMetrics()

	bA := h.pA.game.Metrics(h.pB.uid)
	time.Sleep(5 * time.Second)
	aA := h.pA.game.Metrics(h.pB.uid)
	st := h.proxy.Stats()

	t.Logf("Burst+256kbps 5s: sent=%d acked=%d lost=%d p50=%v p95=%v p99=%v max=%v frozen=%v pauses=%d proxy(in=%d,out=%d,drop=%d)",
		aA.Sent-bA.Sent, aA.Acked-bA.Acked, aA.Lost-bA.Lost,
		aA.P50Rtt, aA.P95Rtt, aA.P99Rtt, aA.MaxRtt,
		aA.Frozen-bA.Frozen, aA.Pauses-bA.Pauses,
		st.PktsIn, st.PktsOut, st.PktsDropped)

	rec := NewMetricsRecorder("ImpairBurstAndTelemetry")
	defer rec.Close()
	rec.Record("summary", 0, "burst+256kbps", map[string]any{
		"acked":       aA.Acked - bA.Acked,
		"lost":        aA.Lost - bA.Lost,
		"p50_ms":      float64(aA.P50Rtt.Microseconds()) / 1000.0,
		"p95_ms":      float64(aA.P95Rtt.Microseconds()) / 1000.0,
		"p99_ms":      float64(aA.P99Rtt.Microseconds()) / 1000.0,
		"frozen_ms":   float64((aA.Frozen - bA.Frozen).Microseconds()) / 1000.0,
		"pauses":      aA.Pauses - bA.Pauses,
		"proxy_in":    st.PktsIn,
		"proxy_out":   st.PktsOut,
		"proxy_drop":  st.PktsDropped,
		"proxy_bytes": st.BytesIn,
	}, float64(aA.Lost-bA.Lost))

	if aA.P50Rtt == 0 || aA.P95Rtt < aA.P50Rtt || aA.P99Rtt < aA.P95Rtt || aA.MaxRtt < aA.P99Rtt {
		t.Fatalf("invalid RTT percentiles: p50=%v p95=%v p99=%v max=%v", aA.P50Rtt, aA.P95Rtt, aA.P99Rtt, aA.MaxRtt)
	}
	if st.PktsIn == 0 || st.PktsOut == 0 || st.PktsDropped == 0 {
		t.Fatalf("expected non-zero ImpairProxy stats under burst loss, got %+v", st)
	}
}
