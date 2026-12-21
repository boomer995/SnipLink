package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"runtime"
	"sort"
	"time"
	"unicode/utf8"
)

// Discovery is a hint only. The TCP pairing handshake and manual code check
// still authenticate the peer. Neither a destination address nor a TCP port
// can be supplied by a discovery packet.
type device struct {
	Name     string `json:"name"`
	Address  string `json:"address"`
	Platform string `json:"platform"`
}

const (
	discoveryPort     = 47322
	discoveryMagic    = "SnipLink/1"
	discoveryInterval = 2 * time.Second
	discoveryExpiry   = 7 * time.Second
	discoveryLimit    = 64
)

type discoveryID [16]byte
type discoveredPeer struct {
	device
	seen time.Time
}

type discoveryState struct {
	id       discoveryID
	name     string
	platform byte
	networks []netip.Prefix // Keep each interface's actual IPv4 address for self filtering.
	peers    map[discoveryID]discoveredPeer
	answered map[netip.Addr]time.Time
}

func newDiscovery(name string) *discoveryState {
	d := &discoveryState{
		name: cleanName(name), platform: 'M',
		peers:    make(map[discoveryID]discoveredPeer),
		answered: make(map[netip.Addr]time.Time),
	}
	rand.Read(d.id[:])
	if runtime.GOOS == "windows" {
		d.platform = 'W'
	}
	return d
}

func broadcastIP(p netip.Prefix) netip.Addr {
	ip := p.Addr().As4()
	binary.BigEndian.PutUint32(ip[:], binary.BigEndian.Uint32(ip[:])|(^uint32(0)>>p.Bits()))
	return netip.AddrFrom4(ip)
}

func discoveryNetwork(p netip.Prefix) bool {
	return p.IsValid() && p.Addr().Is4() && p.Bits() <= 30 &&
		p.Masked().Addr().IsPrivate() && broadcastIP(p).IsPrivate()
}

func discoveryNetworks() []netip.Prefix {
	interfaces, _ := net.Interfaces()
	var result []netip.Prefix
	for _, iface := range interfaces {
		const required = net.FlagUp | net.FlagBroadcast
		if iface.Flags&required != required || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			if subnet, ok := addr.(*net.IPNet); ok {
				ones, bits := subnet.Mask.Size()
				ip, valid := netip.AddrFromSlice(subnet.IP)
				if valid && bits == 32 {
					p := netip.PrefixFrom(ip.Unmap(), ones)
					if discoveryNetwork(p) {
						result = append(result, p)
					}
				}
			}
		}
	}
	return result
}

func (d *discoveryState) onLAN(ip netip.Addr) bool {
	if !ip.Is4() || !ip.IsPrivate() {
		return false
	}
	match := false
	for _, p := range d.networks {
		if ip == p.Addr() || ip == p.Masked().Addr() || ip == broadcastIP(p) {
			return false
		}
		if p.Contains(ip) {
			match = true
		}
	}
	return match
}

// Query: magic + '?' + temporary requester ID. Broadcast no name or platform.
// Reply: magic + '!' + requester ID + responder ID + platform byte + UTF-8 name.
// The unicast reply is accepted only for the current discovery session.
func (d *discoveryState) query() []byte {
	return append([]byte(discoveryMagic+"?"), d.id[:]...)
}

func (d *discoveryState) receive(src netip.AddrPort, packet []byte, now time.Time) (reply []byte, changed bool) {
	const header = len(discoveryMagic) + 1
	const idSize = len(discoveryID{})
	if src.Port() != discoveryPort || len(packet) < header+idSize || string(packet[:header-1]) != discoveryMagic || !d.onLAN(src.Addr()) {
		return nil, false
	}
	requester := discoveryID(packet[header:])
	body := packet[header+idSize:]
	if requester == (discoveryID{}) {
		return nil, false
	}
	switch packet[header-1] {
	case '?':
		if len(body) != 0 || requester == d.id {
			return nil, false
		}
		// One unicast response per source per second, with a bounded set.
		if last, ok := d.answered[src.Addr()]; (ok && now.Sub(last) < time.Second) || (!ok && len(d.answered) >= discoveryLimit) {
			return nil, false
		}
		d.answered[src.Addr()] = now
		reply = append([]byte(discoveryMagic+"!"), requester[:]...)
		reply = append(reply, d.id[:]...)
		reply = append(reply, d.platform)
		return append(reply, d.name...), false
	case '!':
		if requester != d.id || len(body) < idSize+2 || len(body) > idSize+1+128 {
			return nil, false
		}
		id := discoveryID(body)
		if id == d.id || id == (discoveryID{}) {
			return nil, false
		}
		var platform string
		switch body[idSize] {
		case 'M':
			platform = "macOS"
		case 'W':
			platform = "Windows"
		default:
			return nil, false
		}
		name := string(body[idSize+1:])
		if !utf8.ValidString(name) || cleanName(name) != name {
			return nil, false
		}
		candidate := device{Name: name, Address: src.Addr().String(), Platform: platform}
		old, exists := d.peers[id]
		// On dual-homed devices stick to one reachable address, and fail over
		// when it stops responding. A restarted helper may reuse the same IP.
		if exists && old.Address != candidate.Address && now.Sub(old.seen) < discoveryInterval+time.Second {
			return nil, false
		}
		for other, p := range d.peers {
			if id != other && p.Address == candidate.Address {
				delete(d.peers, other)
			}
		}
		if !exists && len(d.peers) >= discoveryLimit {
			return nil, false
		}
		d.peers[id] = discoveredPeer{candidate, now}
		return nil, !exists || old.device != candidate
	}
	return nil, false
}

func (d *discoveryState) expire(now time.Time) {
	for ip, t := range d.answered {
		if now.Sub(t) >= time.Second {
			delete(d.answered, ip)
		}
	}
	for id, p := range d.peers {
		if now.Sub(p.seen) >= discoveryExpiry || !d.onLAN(netip.MustParseAddr(p.Address)) {
			delete(d.peers, id)
		}
	}
}

func (d *discoveryState) devices() []device {
	list := make([]device, 0, len(d.peers))
	for _, p := range d.peers {
		list = append(list, p.device)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].Address < list[j].Address
	})
	return list
}

var errDiscovery = errors.New("暂时无法自动发现设备，请检查局域网权限和 UDP 47322 端口，或手动输入地址。")

// One socket handles queries and responses. Refresh adapters to follow Wi-Fi
// changes and use directed broadcasts only, never a scan or a global broadcast.
func discover(ctx context.Context, name string, emit func([]device, error)) {
	for ctx.Err() == nil {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: discoveryPort})
		if err == nil {
			runDiscovery(ctx, conn, name, discoveryNetworks, emit)
		}
		if ctx.Err() != nil {
			return
		}
		emit([]device{}, errDiscovery)
		select {
		case <-ctx.Done():
			return
		case <-time.After(discoveryInterval):
		}
	}
}

func runDiscovery(ctx context.Context, conn *net.UDPConn, name string, networks func() []netip.Prefix, emit func([]device, error)) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	d := newDiscovery(name)
	query := d.query()
	// Read the whole datagram so oversized packets cannot look valid when truncated.
	buf := make([]byte, 65535)
	var tick, nextQuery time.Time
	var problem error
	for ctx.Err() == nil {
		now := time.Now()
		if !now.Before(tick) {
			tick = now.Add(time.Second)
			if conn.SetDeadline(tick) != nil {
				return
			}
			if !now.Before(nextQuery) {
				nextQuery = now.Add(discoveryInterval)
				d.networks = networks()
				problem = errDiscovery
				sent := make(map[netip.Addr]bool)
				for _, p := range d.networks {
					addr := broadcastIP(p)
					if sent[addr] || ctx.Err() != nil {
						continue
					}
					if _, err := conn.WriteToUDPAddrPort(query, netip.AddrPortFrom(addr, discoveryPort)); err == nil {
						sent[addr] = true
						problem = nil
					}
				}
			}
			d.expire(now)
			if ctx.Err() != nil {
				return
			}
			emit(d.devices(), problem)
		}
		n, src, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if e, ok := err.(net.Error); ok && e.Timeout() {
				continue
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		reply, changed := d.receive(src, buf[:n], time.Now())
		if reply != nil {
			conn.WriteToUDPAddrPort(reply, src)
		}
		if changed {
			emit(d.devices(), problem)
		}
	}
}
