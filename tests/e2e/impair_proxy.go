package e2e

import (
	"context"
	"encoding/json"
	"math/rand"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// ImpairConfig controls simulated packet loss, latency, jitter, burst runs, bandwidth, and partitions.
type ImpairConfig struct {
	Blocked       bool
	Latency       time.Duration
	Jitter        time.Duration
	Loss          float64
	BurstMeanLen  float64 // mean lost run length b > 1 for Gilbert-Elliott burst loss; <= 1 uses independent loss
	BandwidthKbps float64 // optional per-direction uplink limit in kbit/s (0 = unlimited)
}

// ImpairStats holds packet and byte counters recorded by ImpairProxy.
type ImpairStats struct {
	PktsIn        uint64
	PktsOut       uint64
	PktsDropped   uint64
	BytesIn       uint64
	BytesOut      uint64
	RewriteErrors uint64
}

type dirState struct {
	inBurst bool
	nextTx  time.Time
}

// ImpairProxy sits between two ICE peers by rewriting HOST_CANDIDATE addresses
// in forwarded CandidatesMessage payloads and relaying UDP datagrams.
type ImpairProxy struct {
	ip       string
	sockForA *net.UDPConn
	sockForB *net.UDPConn
	portForA int
	portForB int

	mu      sync.Mutex
	targetA *net.UDPAddr
	targetB *net.UDPAddr
	cfg     ImpairConfig
	rng     *rand.Rand
	dirA    dirState
	dirB    dirState

	pktsIn        atomic.Uint64
	pktsOut       atomic.Uint64
	pktsDropped   atomic.Uint64
	bytesIn       atomic.Uint64
	bytesOut      atomic.Uint64
	rewriteErrors atomic.Uint64
}

func StartImpairProxy(ctx context.Context) (*ImpairProxy, error) {
	ip := pickTurnIP()
	sA, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: 0})
	if err != nil {
		ip = "127.0.0.1"
		sA, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: 0})
		if err != nil {
			return nil, err
		}
	}
	sB, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: 0})
	if err != nil {
		_ = sA.Close()
		return nil, err
	}
	p := &ImpairProxy{
		ip:       ip,
		sockForA: sA,
		sockForB: sB,
		portForA: sA.LocalAddr().(*net.UDPAddr).Port,
		portForB: sB.LocalAddr().(*net.UDPAddr).Port,
		rng:      rand.New(rand.NewSource(42)),
	}
	go p.relayLoop(ctx, sA, sB, true)
	go p.relayLoop(ctx, sB, sA, false)
	return p, nil
}

func (p *ImpairProxy) SetConfig(cfg ImpairConfig) {
	p.mu.Lock()
	p.cfg = cfg
	p.dirA = dirState{}
	p.dirB = dirState{}
	p.mu.Unlock()
}

func (p *ImpairProxy) SetSeed(seed int64) {
	p.mu.Lock()
	p.rng = rand.New(rand.NewSource(seed))
	p.mu.Unlock()
}

func (p *ImpairProxy) Stats() ImpairStats {
	return ImpairStats{
		PktsIn:        p.pktsIn.Load(),
		PktsOut:       p.pktsOut.Load(),
		PktsDropped:   p.pktsDropped.Load(),
		BytesIn:       p.bytesIn.Load(),
		BytesOut:      p.bytesOut.Load(),
		RewriteErrors: p.rewriteErrors.Load(),
	}
}

// RewriteCandidatesForPeer updates the proxy's real target for the sender and
// returns a modified CandidatesMessage JSON pointing to the proxy socket.
// Handles both JSON objects (juice) and JSON-encoded strings (jar).
func (p *ImpairProxy) RewriteCandidatesForPeer(fromA bool, raw json.RawMessage) json.RawMessage {
	wasString := false
	inner := raw
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			p.rewriteErrors.Add(1)
			return raw
		}
		wasString = true
		inner = json.RawMessage(s)
	}

	var msg map[string]any
	if err := json.Unmarshal(inner, &msg); err != nil {
		p.rewriteErrors.Add(1)
		return raw
	}
	candsRaw, ok := msg["candidates"].([]any)
	if !ok || len(candsRaw) == 0 {
		return raw
	}

	var chosen map[string]any
	for _, c := range candsRaw {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		ip, _ := cm["ip"].(string)
		portF, _ := cm["port"].(float64)
		if portF <= 0 {
			continue
		}
		if ip == p.ip || ip == "127.0.0.1" || chosen == nil {
			chosen = cm
			if ip == p.ip || ip == "127.0.0.1" {
				break
			}
		}
	}
	if chosen == nil {
		return raw
	}

	realIP, _ := chosen["ip"].(string)
	realPort := int(chosen["port"].(float64))
	realAddr := &net.UDPAddr{IP: net.ParseIP(realIP), Port: realPort}

	p.mu.Lock()
	if fromA {
		p.targetA = realAddr
		chosen["port"] = p.portForB
	} else {
		p.targetB = realAddr
		chosen["port"] = p.portForA
	}
	p.mu.Unlock()

	chosen["ip"] = p.ip
	msg["candidates"] = []any{chosen}
	out, err := json.Marshal(msg)
	if err != nil {
		return raw
	}
	if wasString {
		wrapped, err := json.Marshal(string(out))
		if err != nil {
			return raw
		}
		return wrapped
	}
	return out
}

func (p *ImpairProxy) relayLoop(ctx context.Context, srcSock, dstSock *net.UDPConn, fromA bool) {
	buf := make([]byte, 65536)
	for {
		n, fromAddr, err := srcSock.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}

		p.pktsIn.Add(1)
		p.bytesIn.Add(uint64(n))

		p.mu.Lock()
		var dst *net.UDPAddr
		var ds *dirState
		if fromA {
			p.targetA = fromAddr
			dst = p.targetB
			ds = &p.dirA
		} else {
			p.targetB = fromAddr
			dst = p.targetA
			ds = &p.dirB
		}
		cfg := p.cfg
		drop := cfg.Blocked
		if !drop && cfg.Loss > 0 {
			if cfg.BurstMeanLen > 1.0 && cfg.Loss < 1.0 {
				q := 1.0 / cfg.BurstMeanLen
				if ds.inBurst {
					if p.rng.Float64() < q {
						ds.inBurst = false
					}
				} else {
					r := (cfg.Loss * q) / (1.0 - cfg.Loss)
					if r > 1.0 {
						r = 1.0
					}
					if p.rng.Float64() < r {
						ds.inBurst = true
					}
				}
				drop = ds.inBurst
			} else {
				drop = p.rng.Float64() < cfg.Loss
			}
		}
		delay := cfg.Latency
		if cfg.Jitter > 0 {
			delta := time.Duration(p.rng.Int63n(int64(cfg.Jitter)*2+1)) - cfg.Jitter
			delay += delta
			if delay < 0 {
				delay = 0
			}
		}
		if !drop && cfg.BandwidthKbps > 0 {
			now := time.Now()
			txStart := now
			if ds.nextTx.After(txStart) {
				txStart = ds.nextTx
			}
			txDur := time.Duration(float64(n+28) * 8.0 / cfg.BandwidthKbps * float64(time.Millisecond))
			ds.nextTx = txStart.Add(txDur)
			delay += txStart.Sub(now)
		}
		p.mu.Unlock()

		if drop || dst == nil {
			p.pktsDropped.Add(1)
			continue
		}

		pkt := make([]byte, n)
		copy(pkt, buf[:n])

		if delay == 0 {
			_, _ = dstSock.WriteToUDP(pkt, dst)
			p.pktsOut.Add(1)
			p.bytesOut.Add(uint64(n))
		} else {
			go func(d time.Duration, data []byte, target *net.UDPAddr) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(d):
					_, _ = dstSock.WriteToUDP(data, target)
					p.pktsOut.Add(1)
					p.bytesOut.Add(uint64(len(data)))
				}
			}(delay, pkt, dst)
		}
	}
}

func (p *ImpairProxy) Close() {
	_ = p.sockForA.Close()
	_ = p.sockForB.Close()
}
