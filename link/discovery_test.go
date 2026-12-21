package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestDiscoveryPrivateNetworks(t *testing.T) {
	for raw, target := range map[string]string{
		"192.168.2.71/24": "192.168.2.255",
		"172.18.13.3/20":  "172.18.15.255",
		"10.42.0.29/30":   "10.42.0.31",
		"10.1.1.1/8":      "10.255.255.255",
	} {
		p := netip.MustParsePrefix(raw)
		if !discoveryNetwork(p) || broadcastIP(p).String() != target {
			t.Errorf("bad broadcast for %s", raw)
		}
	}
	for _, raw := range []string{"127.0.0.1/8", "172.32.0.1/16", "192.168.0.2/8", "169.254.1.1/16", "10.1.1.2/31", "10.1.1.2/32", "fd00::1/64"} {
		if discoveryNetwork(netip.MustParsePrefix(raw)) {
			t.Errorf("unexpected network %s", raw)
		}
	}
}

// Synthetic datagrams only. Test the exact query -> reply -> device flow
// without enumerating or transmitting to any real network adapters.
func TestDiscoveryProtocol(t *testing.T) {
	now := time.Now()
	mac, pc := newDiscovery("测试机 Mac"), newDiscovery("工作电脑")
	mac.platform, pc.platform = 'M', 'W'
	mac.networks = []netip.Prefix{netip.MustParsePrefix("192.168.1.1/24"), netip.MustParsePrefix("10.0.0.1/24")}
	pc.networks = []netip.Prefix{netip.MustParsePrefix("192.168.1.2/24"), netip.MustParsePrefix("10.0.0.2/24")}
	a, b := netip.MustParseAddrPort("192.168.1.1:47322"), netip.MustParseAddrPort("192.168.1.2:47322")
	q := mac.query()
	if len(q) != len(discoveryMagic)+17 || bytes.Contains(q, []byte(mac.name)) {
		t.Fatal("query discloses name or unexpected data")
	}
	if reply, _ := mac.receive(a, q, now); reply != nil {
		t.Fatal("responded to self")
	}
	r, changed := pc.receive(a, q, now)
	if r == nil || changed {
		t.Fatal("query should return a unicast reply, never create a trusted peer")
	}
	if repeated, _ := pc.receive(a, q, now); repeated != nil {
		t.Fatal("unlimited replies")
	}
	if again, _ := pc.receive(a, q, now.Add(discoveryInterval)); again == nil {
		t.Fatal("subsequent query ignored")
	}
	for _, raw := range []string{"127.0.0.1:47322", "192.168.1.1:47322", "10.0.0.1:47322", "192.168.1.0:47322", "192.168.1.255:47322", "172.20.1.2:47322", "192.168.1.2:1234"} {
		if v, ok := mac.receive(netip.MustParseAddrPort(raw), r, now); v != nil || ok {
			t.Fatalf("unexpected source %s", raw)
		}
	}
	for _, bad := range [][]byte{nil, []byte("another app"), q, append(bytes.Clone(q), 1), r[:len(q)], append(bytes.Clone(r), 0), append(bytes.Clone(r), 255), append(bytes.Clone(r), make([]byte, 140)...)} {
		if v, ok := mac.receive(b, bad, now); v != nil || ok {
			t.Fatal("accepted malformed or unrelated packet")
		}
	}
	other := newDiscovery("Other")
	other.networks = mac.networks
	if _, ok := other.receive(b, r, now); ok {
		t.Fatal("accepted reply for a different query")
	}
	if v, ok := mac.receive(b, r, now); v != nil || !ok {
		t.Fatal("valid first device not listed")
	}
	got, _ := json.Marshal(mac.devices())
	if string(got) != `[{"name":"工作电脑","address":"192.168.1.2","platform":"Windows"}]` {
		t.Fatalf("unexpected device %s", got)
	}
	if _, ok := mac.receive(b, r, now); ok {
		t.Fatal("duplicate device")
	}
	b2 := netip.MustParseAddrPort("10.0.0.2:47322")
	if _, ok := mac.receive(b2, r, now); ok {
		t.Fatal("unnecessary address switch")
	}
	if _, ok := mac.receive(b2, r, now.Add(4*time.Second)); !ok || len(mac.devices()) != 1 || mac.devices()[0].Address != "10.0.0.2" {
		t.Fatal("address failover")
	}
	mac.expire(now.Add(8 * time.Second))
	if len(mac.devices()) != 1 {
		t.Fatal("device expired too early")
	}
	mac.expire(now.Add(11 * time.Second))
	if len(mac.devices()) != 0 {
		t.Fatal("device did not expire")
	}
}

func TestDiscoveryBounded(t *testing.T) {
	now := time.Now()
	d := newDiscovery("A")
	d.networks = []netip.Prefix{netip.MustParsePrefix("10.0.0.1/24")}
	p := newDiscovery("B")
	p.networks = []netip.Prefix{netip.MustParsePrefix("10.0.0.2/24")}
	for i := 2; i < 100; i++ {
		p.id[0] = byte(i)
		src := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}), discoveryPort)
		reply, _ := p.receive(netip.MustParseAddrPort("10.0.0.1:47322"), d.query(), now.Add(time.Duration(i)*time.Second))
		d.receive(src, reply, now)
		d.receive(src, p.query(), now)
	}
	if len(d.peers) != discoveryLimit || len(d.answered) != discoveryLimit {
		t.Fatalf("size limits: %d %d", len(d.peers), len(d.answered))
	}
	d.networks = nil
	d.expire(now.Add(2 * time.Second))
	if len(d.peers)+len(d.answered) != 0 {
		t.Fatal("stale peers retained after network change")
	}
}

// This socket is bound to loopback, and the injected interface list is empty,
// so there are no broadcast or unicast destinations at all.
func TestDiscoveryCancellation(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, done := make(chan bool, 1), make(chan struct{})
	go func() {
		defer close(done)
		runDiscovery(ctx, conn, "test", func() []netip.Prefix { return nil }, func(items []device, err error) {
			select {
			case ready <- items != nil && len(items) == 0 && err != nil:
			default:
			}
		})
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("unexpected no-network result")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no discovery startup")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("cancel did not interrupt read")
	}
}
