package e2e

import (
	"context"
	"encoding/json"
	"math/rand"
	"net"
	"sync"
	"time"
)

// ImpairConfig controls simulated packet loss, latency, jitter, and partitions.
type ImpairConfig struct {
	Blocked bool
	Latency time.Duration
	Jitter  time.Duration
	Loss    float64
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
	p.mu.Unlock()
}

// RewriteCandidatesForPeer updates the proxy's real target for the sender and
// returns a modified CandidatesMessage JSON pointing to the proxy socket.
func (p *ImpairProxy) RewriteCandidatesForPeer(fromA bool, raw json.RawMessage) json.RawMessage {
	var msg map[string]any
	if err := json.Unmarshal(raw, &msg); err != nil {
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

		p.mu.Lock()
		if fromA {
			p.targetA = fromAddr
		} else {
			p.targetB = fromAddr
		}
		var dst *net.UDPAddr
		if fromA {
			dst = p.targetB
		} else {
			dst = p.targetA
		}
		cfg := p.cfg
		drop := cfg.Blocked || (cfg.Loss > 0 && p.rng.Float64() < cfg.Loss)
		delay := cfg.Latency
		if cfg.Jitter > 0 {
			delta := time.Duration(p.rng.Int63n(int64(cfg.Jitter)*2+1)) - cfg.Jitter
			delay += delta
			if delay < 0 {
				delay = 0
			}
		}
		p.mu.Unlock()

		if drop || dst == nil {
			continue
		}

		pkt := make([]byte, n)
		copy(pkt, buf[:n])

		if delay == 0 {
			_, _ = dstSock.WriteToUDP(pkt, dst)
		} else {
			go func(d time.Duration, data []byte, target *net.UDPAddr) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(d):
					_, _ = dstSock.WriteToUDP(data, target)
				}
			}(delay, pkt, dst)
		}
	}
}

func (p *ImpairProxy) Close() {
	_ = p.sockForA.Close()
	_ = p.sockForB.Close()
}
