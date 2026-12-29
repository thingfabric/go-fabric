// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/route"
)

// fakeClock is the test clock, a [clocktest.Fake]: timers fire, in order,
// inside Advance.
type fakeClock struct{ *clocktest.Fake }

func newFakeClock() *fakeClock { return &fakeClock{clocktest.New(time.Unix(2_000_000, 0))} }

// eventually polls cond until it holds or ten seconds pass. Inside the
// synctest bubbles of the harness cases its sleep is the bubble's virtual
// clock; the cases outside a bubble (the parity ports over the harness)
// poll the wall clock.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// datagram is one datagram the manager sent.
type datagram struct {
	to    *net.UDPAddr
	bytes []byte
}

// fakeUDP is the manager's socket: it records every datagram.
type fakeUDP struct {
	mu  sync.Mutex
	out []datagram
	ch  chan datagram
	// fail, when set, is the error of every Send, which then sends nothing.
	fail atomic.Pointer[error]
	// failFor, when set, is the error of every Send to its one address.
	failFor atomic.Pointer[sendFailure]
}

// sendFailure is a send error for one destination.
type sendFailure struct {
	to  string
	err error
}

func newFakeUDP() *fakeUDP { return &fakeUDP{ch: make(chan datagram, 4096)} }

func (c *fakeUDP) Send(dst *net.UDPAddr, payload []byte) error {
	if err := c.fail.Load(); err != nil {
		return *err
	}
	if f := c.failFor.Load(); f != nil && dst.String() == f.to {
		return f.err
	}
	d := datagram{to: dst, bytes: append([]byte(nil), payload...)}
	c.mu.Lock()
	c.out = append(c.out, d)
	c.mu.Unlock()
	c.ch <- d
	return nil
}

// next returns the next datagram, failing after ten seconds.
func (c *fakeUDP) next(t *testing.T) datagram {
	t.Helper()
	select {
	case d := <-c.ch:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("no datagram sent")
		return datagram{}
	}
}

// none fails when a datagram is queued.
func (c *fakeUDP) none(t *testing.T) {
	t.Helper()
	select {
	case d := <-c.ch:
		t.Fatalf("unexpected datagram to %v", d.to)
	default:
	}
}

// drain discards the queued datagrams.
func (c *fakeUDP) drain() {
	for {
		select {
		case <-c.ch:
		default:
			return
		}
	}
}

// fakeMDNS is an mdns.QueryConn the test feeds responses into.
type fakeMDNS struct {
	out chan mdns.QueryResponse

	mu sync.Mutex
	// gate, when set, holds every Send — and with it the discovery loop,
	// which sends its queries — until it is closed; entered receives one
	// value per held Send.
	gate    chan struct{}
	entered chan struct{}
	// record keeps every query sent in sent.
	record bool
	sent   [][]byte
}

func newFakeMDNS() *fakeMDNS { return &fakeMDNS{out: make(chan mdns.QueryResponse, 256)} }

func (f *fakeMDNS) Send(msg []byte) error {
	f.mu.Lock()
	if f.record {
		f.sent = append(f.sent, append([]byte(nil), msg...))
	}
	gate, entered := f.gate, f.entered
	f.mu.Unlock()
	if gate != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
	return nil
}

// hold makes every later Send wait for the returned release; the channel
// receives when a Send waits.
func (f *fakeMDNS) hold() (entered <-chan struct{}, release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate, f.entered = make(chan struct{}), make(chan struct{}, 1)
	gate := f.gate
	return f.entered, sync.OnceFunc(func() { close(gate) })
}

func (f *fakeMDNS) Responses() <-chan mdns.QueryResponse { return f.out }
func (f *fakeMDNS) Close() error                         { return nil }

// announce injects one response with rrs.
func (f *fakeMDNS) announce(t *testing.T, rrs ...dns.RR) {
	t.Helper()
	m := new(dns.Msg)
	m.Response = true
	m.Answer = rrs
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	f.out <- mdns.QueryResponse{Msg: b}
}

func rrHdr(name string, typ uint16, ttl uint32) dns.RR_Header {
	return dns.RR_Header{Name: dns.Fqdn(name), Rrtype: typ, Class: dns.ClassINET | 0x8000, Ttl: ttl}
}

func srvRR(name, target string, port uint16, ttl uint32) dns.RR {
	return &dns.SRV{Hdr: rrHdr(name, dns.TypeSRV, ttl), Target: dns.Fqdn(target), Port: port}
}

func txtRR(name string, ttl uint32, entries ...string) dns.RR {
	return &dns.TXT{Hdr: rrHdr(name, dns.TypeTXT, ttl), Txt: entries}
}

func aaaaRR(name, ip string, ttl uint32) dns.RR {
	return &dns.AAAA{Hdr: rrHdr(name, dns.TypeAAAA, ttl), AAAA: net.ParseIP(ip)}
}

// testFabric is our side of a test fabric, with no device behind it:
// controller node 112233 on fabric 0x0F0B, fabric index 1, its NOC issued
// by a controller/ca authority of its own.
func testFabric(t *testing.T) handshake.Fabric {
	t.Helper()
	const fabricID, nodeID = datatype.FabricID(0x0F0B), datatype.NodeID(112233)
	// The CA issues at a fixed instant: the cases in synctest bubbles read
	// 2000-01-01 UTC on the system clock, and a certificate backdated from
	// there falls before the Matter epoch.
	authority, err := ca.New(context.Background(), ca.Config{Clock: clocktest.New(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	noc, err := authority.GenerateNOC(context.Background(), pub, fabricID, nodeID, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := authority.RootPublicKey()
	cfid, err := ca.CompressedFabricID(root, fabricID)
	if err != nil {
		t.Fatal(err)
	}
	ipk, err := sigma.DeriveOperationalIPK(make([]byte, 16), cfid)
	if err != nil {
		t.Fatal(err)
	}
	id := &sigma.Identity{
		NOC: noc, ICAC: authority.ICACCert(), Signer: key,
		NodeID: nodeID, FabricID: fabricID, CompressedFabricID: cfid, IPK: ipk, FabricIndex: 1,
	}
	return handshake.Fabric{Identity: id, RootPublicKey: root, Verifier: authority.Verifier()}
}

// harness is a set on a fake socket, a fake mDNS and a fake clock.
type harness struct {
	set    *Set
	mgr    *exchange.Manager
	udp    *fakeUDP
	mdns   *fakeMDNS
	names  *discovery.Names
	clock  *fakeClock
	fabric handshake.Fabric
	store  *MemoryStore
	resume *handshake.MemoryResumptionStore
	qname  string
	hostQ  string

	mu      sync.Mutex
	seen    map[uint32]bool
	counter datatype.MessageCounter
}

const testNode datatype.NodeID = 0x1234

var testAddr = exchange.PeerAddress{FabricIndex: 1, NodeID: testNode}

// harnessNetworks are the default profiles with "unknown" the fast one.
func harnessNetworks(clk clock.Clock) *NetworkProfiles {
	t := DefaultTemplates()
	t.Unknown = t.Fast
	return NewNetworkProfiles(clk, &t, slog.New(slog.DiscardHandler))
}

func newHarness(t *testing.T, edit func(*Context)) *harness {
	t.Helper()
	h := &harness{udp: newFakeUDP(), mdns: newFakeMDNS(), clock: newFakeClock(), fabric: testFabric(t), store: &MemoryStore{}, resume: &handshake.MemoryResumptionStore{}}
	mgr, err := exchange.NewManager(h.udp, exchange.Config{Version: versiontest.Profile(), Clock: h.clock, Rand: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	h.mgr = mgr
	h.names = discovery.NewNames(h.mdns, slog.New(slog.DiscardHandler))
	c := Context{
		Exchanges:  mgr,
		Names:      h.names,
		Fabrics:    func(a exchange.PeerAddress) (handshake.Fabric, bool) { return h.fabric, a.FabricIndex == 1 },
		Resumption: h.resume,
		Store:      h.store,
		Clock:      h.clock,
		Rand:       func() float64 { return 0.5 },
		// The harness peers report no medium; their "unknown" profile is
		// the fast one, so the connection tests see neither a throttle nor
		// an MRP margin (network_parity tests hold the profiles themselves).
		Networks: harnessNetworks(h.clock),
	}
	if edit != nil {
		edit(&c)
	}
	set, err := NewSet(c)
	if err != nil {
		t.Fatal(err)
	}
	h.set = set
	h.qname = discovery.OperationalQName(h.fabric.Identity.CompressedFabricID, testNode)
	h.hostQ = "node1234.local"
	t.Cleanup(func() {
		set.Close(closingCtx())
		_ = mgr.Close(context.Background())
		_ = h.names.Close()
	})
	return h
}

// secureSession registers a CASE-like session with the test node.
func (h *harness) secureSession(t *testing.T, id uint16, addr *net.UDPAddr) *exchange.Session {
	t.Helper()
	return h.secureSessionOn(t, id, route.FromUDPAddr(addr))
}

// secureSessionOn is secureSession on the route r.
func (h *harness) secureSessionOn(t *testing.T, id uint16, r route.Route) *exchange.Session {
	t.Helper()
	s, _ := h.securePairOn(t, id, r)
	return s
}

// attach attaches ch to the harness's manager and returns its route.
func (h *harness) attach(t *testing.T, ch exchange.Channel) route.Route {
	t.Helper()
	r, err := h.mgr.AttachChannel(ch)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// securePair registers a CASE-like session with the test node and
// returns the node's side of its keys.
func (h *harness) securePair(t *testing.T, id uint16, addr *net.UDPAddr) (s *exchange.Session, node *channel.Session) {
	t.Helper()
	return h.securePairOn(t, id, route.FromUDPAddr(addr))
}

// securePairOn is securePair on the route r.
func (h *harness) securePairOn(t *testing.T, id uint16, r route.Route) (s *exchange.Session, node *channel.Session) {
	t.Helper()
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	s, err := h.mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID:             datatype.SessionID(id),
		Route:          r,
		Channel:        channel.Config{EncryptKey: key, DecryptKey: key, LocalNodeID: 1, PeerNodeID: testNode, PeerSessionID: datatype.SessionID(id)},
		PeerParameters: exchange.PeerParameters(nil),
		FabricIndex:    1,
	})
	if err != nil {
		t.Fatal(err)
	}
	node, err = channel.New(channel.Config{EncryptKey: key, DecryptKey: key, LocalNodeID: testNode, PeerNodeID: 1, PeerSessionID: datatype.SessionID(id)})
	if err != nil {
		t.Fatal(err)
	}
	return s, node
}

func udpAddr(s string) *net.UDPAddr {
	a, err := net.ResolveUDPAddr("udp", s)
	if err != nil {
		panic(err)
	}
	return a
}

// closingCtx is the context of a Close in a cleanup.
func closingCtx() context.Context { return context.Background() }

// onEveryUpdate registers fn for the descriptor saves of every peer that
// joins s from now on.
func onEveryUpdate(s *Set, fn func()) {
	s.OnPeerAdded(func(p *Peer) { p.OnUpdated(fn) })
}
