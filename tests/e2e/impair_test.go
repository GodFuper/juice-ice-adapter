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

	forwardIce := func(target **playerHarness, fromID int64, fromA bool, payload json.RawMessage) {
		dst := *target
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
		forwardIce(&h.pB, 1, true, payload)
	})
	h.pB = startPlayerAdapter(t, ctx, kindJuice, 2, "Bravo", false, func(_ int64, payload json.RawMessage) {
		h.iceBCt.Add(1)
		forwardIce(&h.pA, 2, false, payload)
	})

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

	h.proxy.SetConfig(ImpairConfig{Blocked: true})
	time.Sleep(2 * time.Second)
	h.proxy.SetConfig(ImpairConfig{Blocked: false})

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
	runCase := func(dupMs string) (uint64, uint64, uint64, uint64) {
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
		bA := h.pA.game.Metrics(h.pB.uid)
		bB := h.pB.game.Metrics(h.pA.uid)
		time.Sleep(8 * time.Second)
		aA := h.pA.game.Metrics(h.pB.uid)
		aB := h.pB.game.Metrics(h.pA.uid)
		return aA.Acked - bA.Acked, aA.Lost - bA.Lost, aB.Acked - bB.Acked, aB.Lost - bB.Lost
	}

	ackOffA, lostOffA, ackOffB, lostOffB := runCase("-1")
	ackOnA, lostOnA, ackOnB, lostOnB := runCase("20")

	t.Logf("10%% loss WITHOUT --duplicate-ms: A->B(acked=%d,lost=%d) B->A(acked=%d,lost=%d)",
		ackOffA, lostOffA, ackOffB, lostOffB)
	t.Logf("10%% loss WITH --duplicate-ms 20: A->B(acked=%d,lost=%d) B->A(acked=%d,lost=%d)",
		ackOnA, lostOnA, ackOnB, lostOnB)

	if lostOnA+lostOnB >= lostOffA+lostOffB {
		t.Fatalf("expected --duplicate-ms 20 to strictly reduce lost pings (off=%d, on=%d)",
			lostOffA+lostOffB, lostOnA+lostOnB)
	}
}
