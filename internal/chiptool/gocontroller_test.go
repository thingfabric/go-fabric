// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// goControllerFabricID and goControllerNodeID are the fabric and node id
// of the module's own commissioner here, apart from chip-tool's.
const (
	goControllerFabricID datatype.FabricID = 0x0000_0000_0000_0A11
	goControllerNodeID   datatype.NodeID   = 0x0000_0000_0001_B669
)

// TestGoControllerCommissionsReferenceBridge: the module's own
// commissioner (controller/commissioner, ADR 0020 stage 2) finds the
// reference daemon over the host's multicast DNS-SD, commissions it —
// PASE, attestation against the CSA test trust store, the CSR, the
// certificates, the operational CASE session, CommissioningComplete — and
// reads BasicInformation.VendorID back over CASE. It needs the daemon
// binary and the host's multicast, nothing of the CHIP harness, and skips
// where multicast is unavailable, as TestMatterJSController skips without
// its prerequisites.
func TestGoControllerCommissionsReferenceBridge(t *testing.T) {
	bin := requireBridgeBinary(t)
	flags := requireBridgeFlags(t, bin, "db", "listen")
	br := startBridge(t, bin, flags)

	names, err := discovery.Open(nil)
	if err != nil {
		t.Skipf("no multicast here: %v", err)
	}
	l, err := udp.New(udp.Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	mgr, err := exchange.NewManager(l, exchange.Config{Version: versiontest.Profile(), Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stopServe := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(serveCtx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) { mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	authority, err := ca.New(t.Context(), ca.Config{Store: &ca.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := commissioner.NewFabric(t.Context(), authority, commissioner.FabricConfig{
		FabricID: goControllerFabricID, RootNodeID: goControllerNodeID, VendorID: 0xFFF1, Label: "go-fabric controller",
	})
	if err != nil {
		t.Fatal(err)
	}
	set, err := peer.NewSet(peer.Context{Exchanges: mgr, Names: names, Fabrics: fabric.Lookup, Resumption: &handshake.MemoryResumptionStore{}, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	scanner := discovery.NewScanner(names)
	t.Cleanup(func() {
		scanner.Close()
		set.Close(context.Background())
		_ = mgr.Close(context.Background())
		stopServe()
		<-served
		_ = names.Close()
	})
	com, err := commissioner.New(commissioner.Context{Exchanges: mgr, Peers: set, Attestation: attestation.TestStore(), Logger: log})
	if err != nil {
		t.Fatal(err)
	}

	findCtx, cancelFind := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelFind()
	local := mustHostAddrs(t)
	var found *discovery.Device
	foreign := 0
	_, err = scanner.FindCommissionable(findCtx, discovery.ByLongDiscriminator(br.info.discriminator), func(_ context.Context, d discovery.Device) {
		if found != nil {
			return
		}
		if !isDaemon(d, br.info.port, local) {
			foreign++
			t.Logf("ignoring a foreign commissionable device with discriminator %d: instance %s, addresses %v", d.D, d.InstanceID, d.Addresses)
			return
		}
		found = &d
		cancelFind()
	})
	if found == nil && foreign > 0 {
		t.Fatalf("the daemon's commissionable record (port %d) was not seen, although %d foreign record(s) on discriminator %d were: multicast works, the daemon did not advertise (%v)",
			br.info.port, foreign, br.info.discriminator, err)
	}
	if err != nil || found == nil {
		t.Skipf("the daemon's commissionable record was not seen: multicast unavailable here (%v)", err)
	}
	addrs := make([]string, 0, len(found.Addresses))
	for _, a := range found.Addresses {
		addrs = append(addrs, a.String())
	}
	t.Logf("found the daemon: instance %s, addresses %v", found.InstanceID, addrs)

	// The reference daemon presents the CSA test chain and a test CD: the
	// one finding is CertificationTypeTest (info). Anything else fails.
	var findings []attestation.Finding
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := com.Commission(ctx, commissioner.Options{
		Fabric: fabric, Passcode: br.info.passcode, Addresses: udpAddrsOf(*found), DiscoveryData: found,
		OnAttestationFailure: attestation.Policy{Decide: func(_ context.Context, f []attestation.Finding) (bool, string, error) {
			findings = f
			for _, x := range f {
				if x.Level != attestation.LevelInfo {
					return false, "unexpected attestation finding " + string(x.Check) + ": " + x.Message, nil
				}
			}
			return true, "", nil
		}},
	})
	if err != nil {
		br.dump(t)
		t.Fatalf("Commission: %v", err)
	}
	if len(findings) != 1 || findings[0].Check != attestation.CertificationTypeTest {
		t.Errorf("attestation findings %+v, want one CertificationTypeTest", findings)
	}
	t.Logf("commissioned as node 0x%016X, fabric index on the daemon %d", res.Address.NodeID, res.FabricIndexOnPeer)

	p := set.Get(res.Address)
	if p == nil || p.NewestSession() == nil {
		t.Fatal("no CASE session with the commissioned daemon")
	}
	report, err := interaction.Bind(interaction.SessionProvider(mgr, p.NewestSession()), interaction.Config{Logger: log}).Read(ctx, interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{{
		Endpoint: 0, Cluster: basicinfo.ClusterID, Attribute: basicinfo.AttrVendorId, HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}}})
	if err != nil {
		br.dump(t)
		t.Fatalf("Read over CASE: %v", err)
	}
	v, ok := report.Value(0, basicinfo.ClusterID, basicinfo.AttrVendorId)
	if !ok {
		t.Fatal("no VendorID in the report")
	}
	if vid, err := spec.DecodeUint[uint16](16)(v); err != nil || int64(vid) != testVendorID {
		t.Fatalf("VendorID = 0x%X (%v), want 0x%X", vid, err, testVendorID)
	}
}

// isDaemon reports whether d is the reference daemon listening on port on
// this host: at least one of its addresses names that port at one of the
// host's own interface addresses (local). The discriminator alone does not
// identify it — a LAN may hold another commissionable device on the
// default discriminator 3840 (issue 481), and commissioning that one fails
// with a wrong passcode — and the port alone does not either: the Go-TH
// leg's daemon listens on the Matter port 5540 as such a device does.
func isDaemon(d discovery.Device, port int, local hostAddrs) bool {
	return slices.ContainsFunc(d.Addresses, func(a discovery.Address) bool { return int(a.Port) == port && local.has(a.IP) })
}

// hostAddrs is this host's interface addresses, without zone, IPv4 unmapped.
type hostAddrs map[netip.Addr]bool

// has reports whether ip is one of the host's addresses.
func (h hostAddrs) has(ip netip.Addr) bool { return h[ip.WithZone("").Unmap()] }

// localHostAddrs reads the host's interface addresses.
func localHostAddrs() (hostAddrs, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("the host's interface addresses: %w", err)
	}
	h := hostAddrs{}
	for _, a := range as {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			h[addr.Unmap()] = true
		}
	}
	return h, nil
}

// mustHostAddrs is [localHostAddrs] for a leg; a failure fails the leg.
func mustHostAddrs(t *testing.T) hostAddrs {
	t.Helper()
	h, err := localHostAddrs()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestIsDaemon: the daemon is the record with an address at its port on
// one of this host's addresses; a record on the same discriminator whose
// addresses name other ports, or the same port on another host — the
// foreign device of issue 481 — or none at all is not.
func TestIsDaemon(t *testing.T) {
	addr := func(ip string, port uint16) discovery.Address {
		return discovery.Address{IP: netip.MustParseAddr(ip), Port: port}
	}
	local := hostAddrs{netip.MustParseAddr("192.168.1.2"): true, netip.MustParseAddr("fe80::1"): true}
	const port = 5540
	for _, tc := range []struct {
		name  string
		addrs []discovery.Address
		want  bool
	}{
		{"a local address at the port", []discovery.Address{addr("192.168.1.2", port)}, true},
		{"a zoned link-local address at the port", []discovery.Address{addr("fe80::1%eth0", port)}, true},
		{"an IPv4-mapped local address at the port", []discovery.Address{addr("::ffff:192.168.1.2", port)}, true},
		{"the local address after a foreign one", []discovery.Address{addr("172.18.4.29", port), addr("192.168.1.2", port)}, true},
		{"a foreign address at the same port", []discovery.Address{addr("172.18.4.29", port)}, false},
		{"a local address at another port", []discovery.Address{addr("192.168.1.2", 40123)}, false},
		{"local IP and port on different addresses", []discovery.Address{addr("192.168.1.2", 40123), addr("172.18.4.29", port)}, false},
		{"no address", nil, false},
	} {
		d := discovery.Device{InstanceID: "ABCDEF0123456789", D: 3840, Addresses: tc.addrs}
		if got := isDaemon(d, port, local); got != tc.want {
			t.Errorf("%s: isDaemon = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// udpAddrsOf is the device's addresses as UDP addresses.
func udpAddrsOf(d discovery.Device) []*net.UDPAddr {
	out := make([]*net.UDPAddr, 0, len(d.Addresses))
	for _, a := range d.Addresses {
		out = append(out, a.UDPAddr())
	}
	return out
}

// TestGoControllerSubscribesReferenceBridge: the module's own controller
// (ADR 0020, stage 3) commissions the reference daemon, then — over the
// peer's CASE sessions — subscribes to OnOff on a bridged light, toggles
// it with an Invoke and receives the pushed report, writes NodeLabel and
// reads it back; the daemon restarts on its database and re-establishes
// the subscription by opening CASE to the controller, which answers as the
// responder, advertised on the host's DNS-SD; the re-established report
// and a Toggle's arrive over that inbound session.
func TestGoControllerSubscribesReferenceBridge(t *testing.T) {
	bin := requireBridgeBinary(t)
	flags := requireBridgeFlags(t, bin, "db", "listen")
	br := startBridge(t, bin, flags)

	names, err := discovery.Open(nil)
	if err != nil {
		t.Skipf("no multicast here: %v", err)
	}
	l, err := udp.New(udp.Config{LocalAddr: "[::]:0"})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	mgr, err := exchange.NewManager(l, exchange.Config{Version: versiontest.Profile(), Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stopServe := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(serveCtx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) { mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	authority, err := ca.New(t.Context(), ca.Config{Store: &ca.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := commissioner.NewFabric(t.Context(), authority, commissioner.FabricConfig{
		FabricID: goControllerFabricID + 1, RootNodeID: goControllerNodeID, VendorID: 0xFFF1, Label: "go-fabric subscriber",
	})
	if err != nil {
		t.Fatal(err)
	}
	resumption := &handshake.MemoryResumptionStore{}
	set, err := peer.NewSet(peer.Context{Exchanges: mgr, Names: names, Fabrics: fabric.Lookup, Resumption: resumption, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Logger: log})
	scanner := discovery.NewScanner(names)
	com, err := commissioner.New(commissioner.Context{
		Exchanges: mgr, Peers: set, Attestation: attestation.TestStore(), Logger: log,
		Subscriptions: reg, Fabrics: []*commissioner.Fabric{fabric}, Resumption: resumption,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Our operational record: the restarted daemon resolves us by it.
	adv := mdns.NewResponder()
	t.Cleanup(func() {
		_ = reg.Close(context.Background())
		com.Close()
		_ = adv.Close()
		scanner.Close()
		set.Close(context.Background())
		_ = mgr.Close(context.Background())
		stopServe()
		<-served
		_ = names.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := adv.Publish(ctx, mdns.BuildOperationalService(mdns.OperationalServiceConfig{
		CompressedFabricID: fabric.Identity.CompressedFabricID, NodeID: goControllerNodeID, Port: uint16(l.LocalAddr().Port), //nolint:gosec // a bound port
	}), mdns.EventStartup); err != nil {
		t.Skipf("cannot advertise on the host's DNS-SD: %v", err)
	}

	findCtx, cancelFind := context.WithTimeout(ctx, 30*time.Second)
	local := mustHostAddrs(t)
	var found *discovery.Device
	foreign := 0
	_, err = scanner.FindCommissionable(findCtx, discovery.ByLongDiscriminator(br.info.discriminator), func(_ context.Context, d discovery.Device) {
		if found != nil {
			return
		}
		if !isDaemon(d, br.info.port, local) {
			foreign++
			t.Logf("ignoring a foreign commissionable device with discriminator %d: instance %s, addresses %v", d.D, d.InstanceID, d.Addresses)
			return
		}
		found = &d
		cancelFind()
	})
	cancelFind()
	if found == nil && foreign > 0 {
		t.Fatalf("the daemon's commissionable record (port %d) was not seen, although %d foreign record(s) on discriminator %d were: multicast works, the daemon did not advertise (%v)",
			br.info.port, foreign, br.info.discriminator, err)
	}
	if err != nil || found == nil {
		t.Skipf("the daemon's commissionable record was not seen: multicast unavailable here (%v)", err)
	}
	res, err := com.Commission(ctx, commissioner.Options{
		Fabric: fabric, Passcode: br.info.passcode, Addresses: udpAddrsOf(*found), DiscoveryData: found, OnAttestationFailure: attestation.Policy{On: attestation.Accept},
	})
	if err != nil {
		br.dump(t)
		t.Fatalf("Commission: %v", err)
	}
	p := set.Get(res.Address)
	c := com.Interaction(p)

	light := br.endpointFor(t, 0x0100) // OnOffLight
	if light == 0 {
		t.Fatal("the daemon has no OnOffLight")
	}
	onOff := im.ConcreteAttributePath{Endpoint: datatype.EndpointNumber(light), Cluster: 0x0006, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	reports := make(chan bool, 32)
	start := time.Now()
	sub, err := c.Subscribe(ctx, interaction.SubscribeRequest{
		Attributes: []im.ConcreteAttributePath{onOff}, Sustain: &interaction.SustainOptions{},
		MinIntervalFloor: interaction.Interval(0), MaxIntervalCeiling: interaction.Interval(time.Minute),
		Updated: func(_ context.Context, r *interaction.Report) error {
			if v, ok := r.Value(datatype.EndpointNumber(light), 0x0006, 0x0000); ok {
				reports <- v.El.Bool
			}
			return nil
		},
	})
	if err != nil {
		br.dump(t)
		t.Fatalf("Subscribe: %v", err)
	}
	expect := func(what string, want bool) {
		t.Helper()
		deadline := time.After(60 * time.Second)
		for {
			select {
			case v := <-reports:
				if v == want {
					t.Logf("%s: OnOff = %v after %s", what, v, time.Since(start).Round(time.Millisecond))
					return
				}
			case <-deadline:
				br.dump(t)
				t.Fatalf("%s: no report with OnOff = %v", what, want)
			}
		}
	}
	first := <-reports
	t.Logf("priming report: OnOff = %v", first)
	toggle := func() {
		t.Helper()
		if _, err := c.Invoke(ctx, datatype.EndpointNumber(light), spec.CustomRequest{Cluster: 0x0006, Command: 0x02}, interaction.InvokeOptions{}); err != nil {
			br.dump(t)
			t.Fatalf("Toggle: %v", err)
		}
	}
	toggle()
	expect("pushed report after Toggle", !first)

	label := im.ConcreteAttributePath{Endpoint: 0, Cluster: basicinfo.ClusterID, Attribute: basicinfo.AttrNodeLabel, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	written, err := c.Write(ctx, []interaction.WriteRequest{{Path: label, Value: interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeUTF8Str1, String: "go controller"}})}}, interaction.WriteOptions{})
	if err != nil || written.Err() != nil {
		br.dump(t)
		t.Fatalf("Write NodeLabel: %+v, %v", written, err)
	}
	r, err := c.Read(ctx, interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{label}})
	if err != nil {
		t.Fatalf("Read NodeLabel: %v", err)
	}
	if v, ok := r.Value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel); !ok || v.El.String != "go controller" {
		t.Fatalf("NodeLabel %+v after the write", v)
	}

	id := sub.ID()
	start = time.Now()
	br = br.restart(t)
	// The daemon does not keep the light's state across the restart: the
	// re-established priming report carries whatever it starts with.
	var after bool
	select {
	case after = <-reports:
		t.Logf("re-established subscription's report: OnOff = %v after %s", after, time.Since(start).Round(time.Millisecond))
	case <-time.After(60 * time.Second):
		br.dump(t)
		t.Fatal("no report of the re-established subscription")
	}
	if s := p.NewestSession(); s == nil || !sub.Active() || sub.ID() != id {
		t.Fatalf("after the restart: session %v, active %v, id %d (was %d)", s, sub.Active(), sub.ID(), id)
	}
	toggle()
	expect("pushed report after the restart", !after)
}
