package e2e

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FakeGameOptions configures FakeGame packet cadence and payload size.
type FakeGameOptions struct {
	PingInterval time.Duration // default 100ms
	PayloadBytes int           // optional minimum payload size in bytes
	StayInLobby  bool          // do not auto-transition to GameState=Launching
}

// PeerMetrics summarizes UDP ping/pong health for one remote peer.
type PeerMetrics struct {
	Sent   uint64
	Acked  uint64
	Lost   uint64
	Heard  uint64
	Up     bool
	AvgRtt time.Duration
	P50Rtt time.Duration
	P95Rtt time.Duration
	P99Rtt time.Duration
	MaxRtt time.Duration
	Frozen time.Duration // cumulative stall time beyond expected beat cadence
	Pauses uint64        // gaps >= 150ms between consecutive unique pings
}

type fakePeer struct {
	uid         int64
	addr        *net.UDPAddr
	sent        uint64
	inflight    map[uint64]time.Time
	lost        uint64
	up          bool
	heard       uint64
	maxHeardSeq uint64
	seenSeq     map[uint64]struct{}
	lastHeardAt time.Time
	frozen      time.Duration
	pauses      uint64
	acked       uint64
	rttSum      time.Duration
	rttMax      time.Duration
	rtts        []time.Duration
}

// FakeGame emulates Forged Alliance's GPGNet + UDP loopback traffic for one player.
type FakeGame struct {
	uid          int64
	conn         net.Conn
	pingInterval time.Duration
	payloadBytes int
	stayInLobby  bool
	mu           sync.Mutex
	udp          *net.UDPConn
	peers        map[int64]*fakePeer

	lobbyReady   chan struct{}
	launchedCh   chan struct{}
	launchedOnce sync.Once
	disconnected map[int64]bool
}

func StartFakeGame(ctx context.Context, gpgPort int, uid int64) (*FakeGame, error) {
	return StartFakeGameWithOptions(ctx, gpgPort, uid, FakeGameOptions{})
}

func StartFakeGameWithOptions(ctx context.Context, gpgPort int, uid int64, opts FakeGameOptions) (*FakeGame, error) {
	if opts.PingInterval <= 0 {
		opts.PingInterval = 100 * time.Millisecond
	}
	var conn net.Conn
	var err error
	addr := fmt.Sprintf("127.0.0.1:%d", gpgPort)
	for i := 0; i < 60 && ctx.Err() == nil; i++ {
		conn, err = net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		return nil, fmt.Errorf("fakegame %d connect GPGNet: %w", uid, err)
	}

	g := &FakeGame{
		uid:          uid,
		conn:         conn,
		pingInterval: opts.PingInterval,
		payloadBytes: opts.PayloadBytes,
		stayInLobby:  opts.StayInLobby,
		peers:        make(map[int64]*fakePeer),
		lobbyReady:   make(chan struct{}),
		launchedCh:   make(chan struct{}),
		disconnected: make(map[int64]bool),
	}

	idle, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Idle"}})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	// Give the adapter's GPGNetServer accept loop a brief moment to register the client
	// (avoids triggering java-ice-adapter's early-Idle race in cross-compat tests).
	time.Sleep(250 * time.Millisecond)
	if _, err := conn.Write(idle); err != nil {
		_ = conn.Close()
		return nil, err
	}

	go g.gpgReadLoop(ctx)
	go g.pingLoop(ctx)
	return g, nil
}

func (g *FakeGame) WaitLobby(timeout time.Duration) error {
	select {
	case <-g.lobbyReady:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("fakegame %d timed out waiting for CreateLobby", g.uid)
	}
}

func (g *FakeGame) WaitLaunched(timeout time.Duration) error {
	select {
	case <-g.launchedCh:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("fakegame %d timed out waiting for Launching", g.uid)
	}
}

func (g *FakeGame) ResetMetrics() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.peers {
		p.rtts = nil
		p.rttSum = 0
		p.rttMax = 0
		p.frozen = 0
		p.pauses = 0
	}
}

func (g *FakeGame) Metrics(remoteUID int64) PeerMetrics {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.peers[remoteUID]
	if p == nil {
		return PeerMetrics{}
	}
	now := time.Now()
	lost := p.lost
	for _, sentAt := range p.inflight {
		if p.up && now.Sub(sentAt) > time.Second {
			lost++
		}
	}
	var avg, p50, p95, p99 time.Duration
	if p.acked > 0 {
		avg = p.rttSum / time.Duration(p.acked)
	}
	if len(p.rtts) > 0 {
		sorted := slices.Clone(p.rtts)
		slices.Sort(sorted)
		pct := func(q float64) time.Duration {
			idx := int(float64(len(sorted)-1) * q)
			return sorted[idx]
		}
		p50 = pct(0.50)
		p95 = pct(0.95)
		p99 = pct(0.99)
	}
	return PeerMetrics{
		Sent:   p.sent,
		Acked:  p.acked,
		Lost:   lost,
		Heard:  p.heard,
		Up:     p.up,
		AvgRtt: avg,
		P50Rtt: p50,
		P95Rtt: p95,
		P99Rtt: p99,
		MaxRtt: p.rttMax,
		Frozen: p.frozen,
		Pauses: p.pauses,
	}
}

func (g *FakeGame) gpgReadLoop(ctx context.Context) {
	r := bufio.NewReader(g.conn)
	var lobbyOnce sync.Once
	for {
		msg, err := ReadGpgMessage(r)
		if err != nil {
			return
		}
		switch msg.Command {
		case "CreateLobby":
			if len(msg.Args) < 2 {
				continue
			}
			port, ok := msg.Args[1].(int32)
			if !ok {
				continue
			}
			udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: int(port)})
			if err != nil {
				continue
			}
			g.mu.Lock()
			g.udp = udp
			g.mu.Unlock()
			go g.udpReadLoop(ctx, udp)
			if b, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Lobby"}}); err == nil {
				_, _ = g.conn.Write(b)
			}
			lobbyOnce.Do(func() { close(g.lobbyReady) })

		case "JoinGame", "ConnectToPeer":
			if len(msg.Args) < 3 {
				continue
			}
			addrStr, _ := msg.Args[0].(string)
			peerID, ok := msg.Args[2].(int32)
			if !ok {
				continue
			}
			udpAddr, err := net.ResolveUDPAddr("udp4", addrStr)
			if err != nil {
				continue
			}
			g.mu.Lock()
			g.peers[int64(peerID)] = &fakePeer{
				uid:      int64(peerID),
				addr:     udpAddr,
				inflight: make(map[uint64]time.Time),
				seenSeq:  make(map[uint64]struct{}),
			}
			g.mu.Unlock()

		case "DisconnectFromPeer":
			if len(msg.Args) < 1 {
				continue
			}
			if peerID, ok := msg.Args[0].(int32); ok {
				g.mu.Lock()
				delete(g.peers, int64(peerID))
				g.disconnected[int64(peerID)] = true
				g.mu.Unlock()
			}
		}
	}
}

func (g *FakeGame) pingLoop(ctx context.Context) {
	t := time.NewTicker(g.pingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.mu.Lock()
		udp := g.udp
		now := time.Now()
		for _, p := range g.peers {
			if udp == nil {
				break
			}
			for seq, sentAt := range p.inflight {
				if now.Sub(sentAt) > time.Second {
					delete(p.inflight, seq)
					if p.up {
						p.lost++
					}
				}
			}
			p.sent++
			p.inflight[p.sent] = now
			pkt := fmt.Sprintf("P %d %d %d", g.uid, p.sent, now.UnixNano())
			if g.payloadBytes > len(pkt)+1 {
				pkt += " " + strings.Repeat("x", g.payloadBytes-len(pkt)-1)
			}
			_, _ = udp.WriteToUDP([]byte(pkt), p.addr)
		}
		g.mu.Unlock()
	}
}

func (g *FakeGame) udpReadLoop(ctx context.Context, udp *net.UDPConn) {
	buf := make([]byte, 2048)
	for {
		n, from, err := udp.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		fields := strings.Fields(string(buf[:n]))
		if len(fields) < 4 {
			continue
		}
		sender, _ := strconv.ParseInt(fields[1], 10, 64)

		g.mu.Lock()
		p := g.peers[sender]
		now := time.Now()
		switch fields[0] {
		case "P":
			seq, _ := strconv.ParseUint(fields[2], 10, 64)
			isDup := false
			if p != nil {
				if _, seen := p.seenSeq[seq]; seen || (p.maxHeardSeq > 1024 && seq < p.maxHeardSeq-1024) {
					isDup = true
				} else {
					p.seenSeq[seq] = struct{}{}
					if seq > p.maxHeardSeq {
						p.maxHeardSeq = seq
						if p.maxHeardSeq > 1024 {
							delete(p.seenSeq, p.maxHeardSeq-1025)
						}
					}
					if !p.lastHeardAt.IsZero() {
						gap := now.Sub(p.lastHeardAt)
						if gap > g.pingInterval+50*time.Millisecond {
							p.frozen += gap - g.pingInterval
						}
						pauseThresh := 150 * time.Millisecond
						if g.pingInterval+50*time.Millisecond > pauseThresh {
							pauseThresh = g.pingInterval + 50*time.Millisecond
						}
						if gap >= pauseThresh {
							p.pauses++
						}
					}
					p.lastHeardAt = now
					p.heard++
				}
			}
			if !isDup {
				reply := fmt.Sprintf("A %d %s %s", g.uid, fields[2], fields[3])
				_, _ = udp.WriteToUDP([]byte(reply), from)
			}
		case "A":
			seq, _ := strconv.ParseUint(fields[2], 10, 64)
			if p != nil {
				if sentTime, ok := p.inflight[seq]; ok {
					delete(p.inflight, seq)
					if !p.up {
						p.up = true
						for older := range p.inflight {
							if older < seq {
								delete(p.inflight, older)
							}
						}
					}
					p.acked++
					rtt := now.Sub(sentTime)
					p.rttSum += rtt
					p.rtts = append(p.rtts, rtt)
					if rtt > p.rttMax {
						p.rttMax = rtt
					}
				}
			}
		}

		allUp := len(g.peers) > 0
		for _, peer := range g.peers {
			if peer.acked == 0 || peer.heard == 0 {
				allUp = false
				break
			}
		}
		g.mu.Unlock()

		if allUp && !g.stayInLobby {
			g.launchedOnce.Do(func() {
				if b, err := EncodeGpgMessage(GpgMessage{Command: "GameState", Args: []any{"Launching"}}); err == nil {
					_, _ = g.conn.Write(b)
				}
				close(g.launchedCh)
			})
		}
	}
}

func (g *FakeGame) Close() {
	g.mu.Lock()
	if g.udp != nil {
		_ = g.udp.Close()
		g.udp = nil
	}
	g.mu.Unlock()
	if g.conn != nil {
		_ = g.conn.Close()
	}
}
