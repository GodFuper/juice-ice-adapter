package e2e

import (
	"fmt"
	"net"

	"github.com/pion/turn/v4"
)

// LocalTurnServer runs an embedded STUN/TURN server for --force-relay tests.
type LocalTurnServer struct {
	server *turn.Server
	IP     string
	Port   int
	User   string
	Pass   string
	Realm  string
}

func pickTurnIP() string {
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if ipNet, ok := a.(*net.IPNet); ok {
					if ip4 := ipNet.IP.To4(); ip4 != nil && !ip4.IsLoopback() {
						return ip4.String()
					}
				}
			}
		}
	}
	return "127.0.0.1"
}

func StartLocalTurnServer() (*LocalTurnServer, error) {
	return StartLocalTurnServerWithRelayIP("")
}

func StartLocalTurnServerWithRelayIP(advertisedRelayIP string) (*LocalTurnServer, error) {
	var relayAddr net.IP
	if advertisedRelayIP != "" {
		relayAddr = net.ParseIP(advertisedRelayIP)
		if relayAddr == nil {
			return nil, fmt.Errorf("invalid advertisedRelayIP %q", advertisedRelayIP)
		}
	}
	ip := pickTurnIP()
	if advertisedRelayIP != "" {
		ip = "127.0.0.1"
	}
	udpLn, err := net.ListenPacket("udp4", ip+":0")
	if err != nil {
		ip = "127.0.0.1"
		udpLn, err = net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
	}
	if relayAddr == nil {
		relayAddr = net.ParseIP(ip)
	}
	port := udpLn.LocalAddr().(*net.UDPAddr).Port
	const (
		user  = "juice"
		pass  = "juice-secret"
		realm = "juice-test"
	)
	authKey := turn.GenerateAuthKey(user, realm, pass)
	srv, err := turn.NewServer(turn.ServerConfig{
		Realm: realm,
		AuthHandler: func(username, r string, srcAddr net.Addr) ([]byte, bool) {
			if username == user && r == realm {
				return authKey, true
			}
			return nil, false
		},
		PacketConnConfigs: []turn.PacketConnConfig{
			{
				PacketConn: udpLn,
				RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
					RelayAddress: relayAddr,
					Address:      ip,
				},
			},
		},
	})
	if err != nil {
		_ = udpLn.Close()
		return nil, err
	}
	return &LocalTurnServer{
		server: srv,
		IP:     ip,
		Port:   port,
		User:   user,
		Pass:   pass,
		Realm:  realm,
	}, nil
}

func (s *LocalTurnServer) IceServerConfigs() []map[string]any {
	return []map[string]any{
		{
			"urls": []string{fmt.Sprintf("stun://%s:%d", s.IP, s.Port)},
		},
		{
			"urls":       []string{fmt.Sprintf("turn://%s:%d?transport=udp", s.IP, s.Port)},
			"username":   s.User,
			"credential": s.Pass,
		},
	}
}

func (s *LocalTurnServer) Close() error {
	if s.server != nil {
		return s.server.Close()
	}
	return nil
}
