package discovery

import (
	"context"
	"encoding/json"
	"net"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/protocol"
)

const (
	DefaultDiscoveryPort = 41899
	beaconMagicPrefix    = "AIREMOTE1:"
	peerTTL              = 12 * time.Second
)

// Service broadcasts this machine's presence over LAN UDP and tracks discovered LAN peers.
type Service struct {
	mu            sync.RWMutex
	selfID        string
	getAlias      func() string
	listenPort    int
	discoveryPort int
	peers         map[string]protocol.PeerBeacon
}

// New creates a LAN discovery service.
func New(selfID string, getAlias func() string, appPort int, discoveryPort int) *Service {
	if discoveryPort <= 0 {
		discoveryPort = DefaultDiscoveryPort
	}
	return &Service{
		selfID:        auth.CleanID(selfID),
		getAlias:      getAlias,
		listenPort:    appPort,
		discoveryPort: discoveryPort,
		peers:         make(map[string]protocol.PeerBeacon),
	}
}

// Start begins listening for LAN UDP beacons and periodically broadcasting our beacon.
func (s *Service) Start(ctx context.Context) {
	go s.listenLoop(ctx)
	go s.broadcastLoop(ctx)
}

func (s *Service) listenLoop(ctx context.Context) {
	lc := net.ListenConfig{}
	pc, err := lc.ListenPacket(ctx, "udp4", net.JoinHostPort("0.0.0.0", itoa(s.discoveryPort)))
	if err != nil {
		// If another instance on the same host already bound the UDP discovery port,
		// we still broadcast and also allow Relay discovery + direct localhost/LAN IP entry.
		return
	}
	defer pc.Close()

	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()

	buf := make([]byte, 2048)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		raw := string(buf[:n])
		if len(raw) <= len(beaconMagicPrefix) || raw[:len(beaconMagicPrefix)] != beaconMagicPrefix {
			continue
		}

		var beacon protocol.PeerBeacon
		if err := json.Unmarshal([]byte(raw[len(beaconMagicPrefix):]), &beacon); err != nil {
			continue
		}
		cleanID := auth.CleanID(beacon.DeviceID)
		if cleanID == "" || cleanID == s.selfID {
			continue
		}

		udpAddr, ok := addr.(*net.UDPAddr)
		if ok && udpAddr.IP != nil {
			beacon.Address = udpAddr.IP.String()
		}
		beacon.DeviceID = cleanID
		beacon.Source = "lan"
		beacon.LastSeenMs = time.Now().UnixMilli()

		s.mu.Lock()
		s.peers[cleanID] = beacon
		s.mu.Unlock()
	}
}

func (s *Service) broadcastLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	s.sendBeacon()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sendBeacon()
			s.pruneExpired()
		}
	}
}

func (s *Service) sendBeacon() {
	beacon := protocol.PeerBeacon{
		DeviceID:   s.selfID,
		Hostname:   s.getAlias(),
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Port:       s.listenPort,
		Source:     "lan",
		LastSeenMs: time.Now().UnixMilli(),
		LocalIPs:   auth.LocalIPv4Addresses(),
	}
	payload, err := json.Marshal(beacon)
	if err != nil {
		return
	}
	packet := []byte(beaconMagicPrefix + string(payload))

	targets := []string{
		net.JoinHostPort("255.255.255.255", itoa(s.discoveryPort)),
		net.JoinHostPort("127.0.0.1", itoa(s.discoveryPort)),
	}
	// Also send to subnet directed broadcast addresses
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagBroadcast == 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipNet.IP.To4()
				mask := ipNet.Mask
				if ip4 == nil || len(mask) != 4 {
					continue
				}
				bcast := net.IPv4(
					ip4[0]|^mask[0],
					ip4[1]|^mask[1],
					ip4[2]|^mask[2],
					ip4[3]|^mask[3],
				)
				targets = append(targets, net.JoinHostPort(bcast.String(), itoa(s.discoveryPort)))
			}
		}
	}

	for _, t := range targets {
		conn, err := net.DialTimeout("udp4", t, 500*time.Millisecond)
		if err != nil {
			continue
		}
		_, _ = conn.Write(packet)
		_ = conn.Close()
	}
}

func (s *Service) pruneExpired() {
	cutoff := time.Now().Add(-peerTTL).UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.peers {
		if p.LastSeenMs < cutoff {
			delete(s.peers, id)
		}
	}
}

// Peers returns active LAN peers sorted by hostname.
func (s *Service) Peers() []protocol.PeerBeacon {
	s.pruneExpired()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]protocol.PeerBeacon, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Hostname < out[j].Hostname
	})
	return out
}

// Lookup returns a discovered LAN peer by 9-digit Device ID.
func (s *Service) Lookup(deviceID string) (protocol.PeerBeacon, bool) {
	clean := auth.CleanID(deviceID)
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.peers[clean]
	return p, ok
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}
