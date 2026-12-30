// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/core"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/internal/nodeseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

var (
	secureChannel = exchangeseam.SecureChannel.(func(*exchange.Session) *channel.Session)
	nodeSessions  = nodeseam.Sessions.(func(*node.Node) *operational.Manager)
)

// imMessage is one Interaction Model message a [wireTap] decrypted.
type imMessage struct {
	fromDevice bool
	opcode     uint8
	revision   uint64
	// flags are the request flags on the wire, by context tag: the
	// SuppressResponse (0) and TimedRequest (1) of an Invoke, the
	// TimedRequest (1) of a Write.
	flags map[uint64]bool
}

// wireTap keeps every datagram of a site's network and decrypts, once the
// traffic is done, what the open sessions of a pair received.
type wireTap struct {
	mu        sync.Mutex
	datagrams []fabrictest.Datagram
}

func tapSite(site *fabrictest.Site) *wireTap {
	w := &wireTap{}
	site.Net().Filter(func(d fabrictest.Datagram) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.datagrams = append(w.datagrams, fabrictest.Datagram{From: d.From, To: d.To, Payload: slices.Clone(d.Payload)})
		return true
	})
	return w
}

// messages are the Interaction Model messages of the pair's CASE sessions.
func (w *wireTap) messages(t *testing.T, p *fabrictest.Pair) []imMessage {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	toController := map[datatype.SessionID]*channel.Session{}
	for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
		toController[s.ID()] = secureChannel(s)
	}
	sessions := nodeSessions(p.Device.Node())
	toDevice := func(id datatype.SessionID) *channel.Session {
		if e, err := sessions.Get(id); err == nil {
			return e.Session()
		}
		return nil
	}
	is := func(a, b *net.UDPAddr) bool { return a.IP.Equal(b.IP) && a.Port == b.Port }
	var out []imMessage
	for _, d := range w.datagrams {
		h, n, err := message.UnmarshalHeader(d.Payload)
		if err != nil || h.SessionID == 0 {
			continue
		}
		fromDevice := is(d.From, p.Device.Addr())
		var s *channel.Session
		if fromDevice {
			s = toController[h.SessionID]
		} else {
			s = toDevice(h.SessionID)
		}
		if s == nil {
			continue
		}
		plain, _, err := s.Decrypt(&h, d.Payload[n:])
		if err != nil {
			t.Fatalf("a datagram of session %d does not open: %v", h.SessionID, err)
		}
		ph, n, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			t.Fatal(err)
		}
		if ph.ProtocolID != im.InteractionModelProtocolID {
			continue
		}
		out = append(out, decodeIM(t, fromDevice, ph.Opcode, plain[n:]))
	}
	return out
}

// decodeIM reads the message's own fields: its revision and, of a request,
// its flags.
func decodeIM(t *testing.T, fromDevice bool, opcode uint8, payload []byte) imMessage {
	t.Helper()
	m := imMessage{fromDevice: fromDevice, opcode: opcode, flags: map[uint64]bool{}}
	dec := tlv.NewDecoder(payload)
	depth := 0
	for {
		el, err := dec.Next()
		if err != nil {
			break
		}
		switch {
		case el.IsContainer:
			depth++
			continue
		case el.IsEndContainer:
			depth--
			continue
		case depth != 1:
			continue
		}
		switch tag := uint64(el.Tag.Number); {
		case tag == 0xFF:
			m.revision = el.Uint
		case (opcode == im.OpcodeInvokeRequest || opcode == im.OpcodeWriteRequest) && tag <= 1:
			m.flags[tag] = el.Bool
		}
	}
	return m
}

// versionPair is a commissioned pair of a device and a controller, each at
// its version, whose device serves one plug.
func versionPair(t *testing.T, deviceVersion, controllerVersion surface.Version) (*fabrictest.Site, *fabrictest.Pair, datatype.EndpointNumber) {
	t.Helper()
	versiontest.Preview()
	site := fabrictest.NewSite(t, fabrictest.Options{Version: deviceVersion})
	p := site.CommissionedPair(fabrictest.PairOptions{
		Device:     fabrictest.Topology{Bridged: []node.Endpoint{newPlug(t)}},
		Controller: fabrictest.ControllerOptions{Version: controllerVersion},
	})
	ep, ok := p.Device.EndpointOf("plug:1")
	if !ok {
		t.Fatal("the plug has no endpoint")
	}
	return site, p, ep
}

// TestVersionsOnTheWire pairs a node and a controller of every combination
// of the current version and one whose revisions differ. Each side states
// its own version, and one throughout: the node's in BasicInformation, the
// Descriptor, its session parameters and every Interaction Model message;
// the controller's in its session parameters and its messages. A request's
// false flags are left out between two sides that both read their absence,
// and written otherwise, unless the caller claims it.
func TestVersionsOnTheWire(t *testing.T) {
	t.Parallel()
	versions := []surface.Version{versiontest.Current, versiontest.PreviewLine}
	for _, dv := range versions {
		for _, cv := range versions {
			for _, omit := range []bool{false, true} {
				t.Run(fmt.Sprintf("node %s, controller %s, omit %t", dv, cv, omit), func(t *testing.T) {
					t.Parallel()
					site, p, ep := versionPair(t, dv, cv)
					ctx := testContext(t)
					devProfile, ctlProfile := profileOf(t, dv), profileOf(t, cv)
					tap := tapSite(site)
					exerciseIM(ctx, t, site, p, ep, omit)
					checkStatedVersion(ctx, t, p, devProfile)
					checkSessionParameters(t, p, devProfile, ctlProfile)

					bothOmit := devProfile.InteractionModelRevision() >= im.FalseRequestFlagsOmittedFromRevision &&
						ctlProfile.InteractionModelRevision() >= im.FalseRequestFlagsOmittedFromRevision
					seen := map[bool]map[uint8]int{true: {}, false: {}}
					for _, m := range tap.messages(t, p) {
						seen[m.fromDevice][m.opcode]++
						own := ctlProfile
						if m.fromDevice {
							own = devProfile
						}
						if m.revision != uint64(own.InteractionModelRevision()) {
							t.Errorf("opcode 0x%02X (from the node: %t) states revision %d, want %d", m.opcode, m.fromDevice, m.revision, own.InteractionModelRevision())
						}
						// The claim is an option of the controller's requests alone.
						omitted := bothOmit || omit && !m.fromDevice
						for _, tag := range falseFlagsOf(m.opcode) {
							if v, there := m.flags[tag]; there && !v && omitted || !there && !omitted {
								t.Errorf("opcode 0x%02X flag %d: present %t, value %t; false flags omitted: %t", m.opcode, tag, there, v, omitted)
							}
						}
					}
					wantOpcodes(t, "the controller", seen[false], im.OpcodeStatusResponse, im.OpcodeReadRequest, im.OpcodeSubscribeRequest, im.OpcodeWriteRequest, im.OpcodeInvokeRequest, im.OpcodeTimedRequest)
					wantOpcodes(t, "the node", seen[true], im.OpcodeStatusResponse, im.OpcodeReportData, im.OpcodeSubscribeResponse, im.OpcodeWriteResponse, im.OpcodeInvokeResponse, im.OpcodeInvokeRequest)
				})
			}
		}
	}
}

// falseFlagsOf are the tags of the flags the omission rule is about: an
// Invoke's SuppressResponse and TimedRequest, a Write's TimedRequest (its
// false SuppressResponse is never written).
func falseFlagsOf(opcode uint8) []uint64 {
	switch opcode {
	case im.OpcodeInvokeRequest:
		return []uint64{0, 1}
	case im.OpcodeWriteRequest:
		return []uint64{1}
	}
	return nil
}

func wantOpcodes(t *testing.T, who string, seen map[uint8]int, want ...uint8) {
	t.Helper()
	for _, op := range want {
		if seen[op] == 0 {
			t.Errorf("%s sent no message of opcode 0x%02X; it sent %v", who, op, slices.Sorted(maps.Keys(seen)))
		}
	}
}

func profileOf(t *testing.T, v surface.Version) *schema.VersionProfile {
	t.Helper()
	p, err := v.Profile()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// exerciseIM makes both sides send every Interaction Model message: a read,
// a write and an invoke, each untimed and timed, and a subscription with
// the report of a change.
func exerciseIM(ctx context.Context, t *testing.T, site *fabrictest.Site, p *fabrictest.Pair, ep datatype.EndpointNumber, omit bool) {
	t.Helper()
	label := rootAttr(basicinfo.ClusterID, basicinfo.AttrNodeLabel)
	reports := make(chan struct{}, 16)
	if _, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
		Attributes: []im.ConcreteAttributePath{onOffPath(ep)}, MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Hour),
		Updated: func(context.Context, *interaction.Report) error { reports <- struct{}{}; return nil },
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	<-reports // the priming report
	ia, err := fabrictestseam.PairOf(p).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, timed := range []bool{false, true} {
		if err := site.Run(ctx, func(ctx context.Context) error {
			res, err := ia.Write(ctx, []interaction.WriteRequest{{Path: label, Value: stringValue("label")}}, interaction.WriteOptions{Timed: timed, OmitFalseFlags: omit})
			if err != nil {
				return err
			}
			if err := res.Err(); err != nil {
				return err
			}
			_, err = ia.Invoke(ctx, ep, onoffdef.ToggleRequest{}, interaction.InvokeOptions{Timed: timed, OmitFalseFlags: omit})
			return err
		}); err != nil {
			t.Fatalf("write and invoke, timed %t: %v", timed, err)
		}
	}
	// The node's own request, as its OTA requestor sends one: the controller
	// serves no such command, and its answer is what the test needs.
	fabric := p.Device.Node().SessionDiagnostics().Sessions[0].FabricIndex
	if err := site.Run(ctx, func(ctx context.Context) error {
		peer, ok := p.Device.Node().Bridge().LivePeerSession(fabric, p.Controller.Fabric().Identity.NodeID, bridge.PeerSessionRequirement{})
		if !ok {
			return errors.New("the node has no session with the controller")
		}
		if _, err := peer.Invoke(ctx, 0, onoffdef.ClusterID, onoffdef.CmdToggle, nil); err == nil {
			return errors.New("the controller served OnOff")
		}
		return nil
	}); err != nil {
		t.Fatalf("the node's invoke: %v", err)
	}
	if err := site.Advance(ctx, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the report of the change", func() bool { return len(reports) > 0 }); err != nil {
		t.Fatal(err)
	}
}

// checkStatedVersion: BasicInformation and the root's Descriptor state the
// device's version.
func checkStatedVersion(ctx context.Context, t *testing.T, p *fabrictest.Pair, want *schema.VersionProfile) {
	t.Helper()
	bi, err := fabrictest.ReadCluster(ctx, p, 0, basicinfo.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := basicinfo.StateFrom(bi)
	if info.DataModelRevision != want.DataModelRevision() || info.SpecificationVersion != want.SpecificationVersion() {
		t.Errorf("BasicInformation states data model %d and specification 0x%08X, want %d and 0x%08X",
			info.DataModelRevision, info.SpecificationVersion, want.DataModelRevision(), want.SpecificationVersion())
	}
	dv, err := fabrictest.ReadCluster(ctx, p, 0, descriptor.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	const rootNode = 0x0016
	rev, _ := want.DeviceTypeRevision(rootNode)
	desc, _ := descriptor.StateFrom(dv)
	if !slices.ContainsFunc(desc.DeviceTypeList, func(e descriptor.DeviceTypeStruct) bool { return e.DeviceType == rootNode && e.Revision == rev }) {
		t.Errorf("the root's DeviceTypeList is %+v, want RootNode at revision %d", desc.DeviceTypeList, rev)
	}
}

// checkSessionParameters: each side has the other's version from the
// handshake.
func checkSessionParameters(t *testing.T, p *fabrictest.Pair, dev, ctl *schema.VersionProfile) {
	t.Helper()
	for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
		got := s.ReportedParameters()
		if got == nil {
			t.Fatal("the node stated no session parameters")
		}
		if got.SpecificationVersion != dev.SpecificationVersion() || got.DataModelRevision != dev.DataModelRevision() || got.InteractionModelRevision != uint16(dev.InteractionModelRevision()) {
			t.Errorf("the node's session parameters are %+v, want those of %s", got, dev.Line())
		}
	}
	sessions := nodeSessions(p.Device.Node())
	checked := 0
	for _, i := range sessions.Sessions() {
		if e, err := sessions.Get(i.SessionID); err == nil && !i.IsPASE {
			checked++
			if got := e.PeerInteractionModelRevision(); got != uint16(ctl.InteractionModelRevision()) {
				t.Errorf("the node has the controller at revision %d, want %d", got, ctl.InteractionModelRevision())
			}
		}
	}
	if checked == 0 {
		t.Error("the node holds no CASE session")
	}
}

// TestVersionChangeOfAPersistedNode restarts a commissioned node at another
// version on its own store, up and back down. Its fabric, its endpoint
// number and a written NodeLabel survive; ConfigurationVersion rises and
// BasicInformation's data version moves, so a controller that filters by the
// data version reads the new revisions. The controller resumes its session:
// a session keeps the parameters of its handshake for as long as it lives, and
// the node's end with the process, while the resumption's handshake states the
// new version, which replaces what the session record held, and from the first message on both sides speak it.
func TestVersionChangeOfAPersistedNode(t *testing.T) {
	t.Parallel()
	versiontest.Preview()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	version := surface.Version(versiontest.Current)
	p := site.CommissionedPair(fabrictest.PairOptions{
		Device: fabrictest.Topology{
			Bridged:   []node.Endpoint{newPlug(t)},
			Configure: func(cfg *node.Config) { cfg.Surface.Version = version },
		},
		Controller: fabrictest.ControllerOptions{Version: versiontest.PreviewLine},
	})
	if err := fabrictest.Write(ctx, p, rootAttr(basicinfo.ClusterID, basicinfo.AttrNodeLabel), stringValue("kept")); err != nil {
		t.Fatal(err)
	}
	ep, _ := p.Device.EndpointOf("plug:1")
	read := func() (basicinfo.State, datatype.DataVersion) {
		t.Helper()
		got, err := fabrictest.ReadCluster(ctx, p, 0, basicinfo.ClusterID)
		if err != nil {
			t.Fatal(err)
		}
		one, err := fabrictest.Read(ctx, p, rootAttr(basicinfo.ClusterID, basicinfo.AttrSpecificationVersion))
		if err != nil {
			t.Fatal(err)
		}
		st, _ := basicinfo.StateFrom(got)
		return st, *one.DataVersion
	}
	before, beforeData := read()

	// A restart at the same version is no change.
	if err := p.Device.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if same, _ := read(); same.ConfigurationVersion != before.ConfigurationVersion {
		t.Fatalf("a restart at the same version moved ConfigurationVersion from %d to %d", before.ConfigurationVersion, same.ConfigurationVersion)
	}

	for _, next := range []surface.Version{versiontest.PreviewLine, versiontest.Current} {
		open := fabrictestseam.PairOf(p).Peer().Sessions()
		stated := make([]sessionparams.Parameters, 0, len(open))
		for _, s := range open {
			stated = append(stated, *s.ReportedParameters())
		}
		version = next
		if err := p.Device.Restart(ctx); err != nil {
			t.Fatal(err)
		}
		tap := tapSite(site)
		after, afterData := read()
		want := profileOf(t, next)
		if after.SpecificationVersion != want.SpecificationVersion() || after.DataModelRevision != want.DataModelRevision() {
			t.Errorf("at %s the node states specification 0x%08X and data model %d", next, after.SpecificationVersion, after.DataModelRevision)
		}
		if got := fabrictestseam.PairOf(p).Peer().Version(); got != want {
			t.Errorf("at %s the controller describes the node in %s", next, got.Line())
		}
		if after.ConfigurationVersion <= before.ConfigurationVersion {
			t.Errorf("at %s ConfigurationVersion is %d, was %d: want it raised", next, after.ConfigurationVersion, before.ConfigurationVersion)
		}
		if afterData == beforeData {
			t.Errorf("at %s BasicInformation's data version is %d as before", next, afterData)
		}
		if got, ok := p.Device.EndpointOf("plug:1"); !ok || got != ep || after.NodeLabel != "kept" {
			t.Errorf("at %s the plug is endpoint %d (%t) and the label %q, want %d and %q", next, got, ok, after.NodeLabel, ep, "kept")
		}
		for i, s := range open {
			if got := *s.ReportedParameters(); !s.IsClosing() || got != stated[i] {
				t.Errorf("at %s the session opened before is closing: %t, with parameters %+v; want it ended with its own, %+v", next, s.IsClosing(), got, stated[i])
			}
		}
		resumed := false
		for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
			resumed = resumed || s.Resumed()
		}
		if !resumed {
			t.Errorf("at %s the controller opened no resumed session", next)
		}
		checkSessionParameters(t, p, want, profileOf(t, versiontest.PreviewLine))
		for _, m := range tap.messages(t, p) {
			if m.fromDevice && m.revision != uint64(want.InteractionModelRevision()) {
				t.Errorf("at %s the node's opcode 0x%02X states revision %d", next, m.opcode, m.revision)
			}
		}
		before, beforeData = after, afterData
	}
}

// noConn is a Conn nobody uses: the manager is refused before it reads.
type noConn struct{ exchange.Conn }

// TestEveryEntryPointNeedsAVersion: whatever a host builds refuses a missing
// version and, where the host names one, a version the module does not serve,
// before anything is built. None falls back to a default (ADR 0039).
func TestEveryEntryPointNeedsAVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, build := range map[string]func(surface.Version) error{
		"device.New": func(v surface.Version) error {
			_, err := device.New(ctx, device.OnOffLightType(versiontest.Profile()), device.Options{Surface: surface.Policies{Version: v}, StableKey: device.StringKey("light")})
			return err
		},
		"device.NewOnOffLight": func(v surface.Version) error {
			_, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: v}, StableKey: device.StringKey("light")})
			return err
		},
		"node.New": func(v surface.Version) error {
			_, err := node.New(ctx, node.Config{Surface: surface.Policies{Version: v}})
			return err
		},
		"controller.New": func(v surface.Version) error {
			_, err := controller.New(ctx, controller.Config{Version: v})
			return err
		},
	} {
		if err := build(""); !errors.Is(err, surface.ErrNoVersion) {
			t.Errorf("%s without a version: %v, want surface.ErrNoVersion", name, err)
		}
		if err := build("1.4"); !errors.Is(err, surface.ErrUnsupportedVersion) {
			t.Errorf("%s at 1.4: %v, want surface.ErrUnsupportedVersion", name, err)
		}
	}
	// The layers below take the resolved profile; none is one missing.
	for name, build := range map[string]func() error{
		"bridge.New": func() error {
			_, err := bridge.New(endpointtest.NewEmptySnapshotter(), mdns.NewNoop(), bridge.Config{}, nil)
			return err
		},
		"endpoint.New": func() error {
			_, err := endpoint.New(memstore.New(), endpoint.Config{VendorID: 0xFFF1, ProductID: 0x8001}, nil)
			return err
		},
		"core.NewBasicInformation": func() error {
			_, err := core.NewBasicInformation(core.BasicInformationConfig{VendorID: 0xFFF1, ProductID: 0x8001})
			return err
		},
		"exchange.NewManager": func() error {
			_, err := exchange.NewManager(noConn{}, exchange.Config{})
			return err
		},
		"ble.Dial": func() error {
			_, err := ble.Dial(ctx, nil, ble.Peripheral{}, ble.DialOptions{})
			return err
		},
	} {
		if err := build(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "version") {
			t.Errorf("%s without a version: %v, want a refusal that names it", name, err)
		}
	}
}

// TestDeviceOfAnotherVersion: a node takes no device built at another
// version than its own.
func TestDeviceOfAnotherVersion(t *testing.T) {
	t.Parallel()
	versiontest.Preview()
	ctx := testContext(t)
	light, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: versiontest.PreviewLine}, StableKey: device.StringKey("light"), Name: "Lamp"})
	if err != nil {
		t.Fatal(err)
	}
	d := fabrictest.NewSite(t, fabrictest.Options{}).AddDevice(fabrictest.Topology{})
	if err := d.Act(func(n *node.Node) error { return n.Aggregator().Add(ctx, light) }); !errors.Is(err, node.ErrPolicyMismatch) {
		t.Errorf("a preview device on a node of %s: %v, want node.ErrPolicyMismatch", versiontest.Current, err)
	}
}

// lockedLog is a log both hosts of a site write.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestAPreviewIsLogged: a node and a controller at a preview each say so
// when they start, at a complete version neither does.
func TestAPreviewIsLogged(t *testing.T) {
	t.Parallel()
	versiontest.Preview()
	for version, want := range map[surface.Version]int{versiontest.Current: 0, versiontest.PreviewLine: 2} {
		log := &lockedLog{}
		fabrictest.NewSite(t, fabrictest.Options{Version: version, Logger: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn}))}).
			UncommissionedPair(fabrictest.PairOptions{})
		if got := strings.Count(log.String(), "matter version is a preview"); got != want {
			t.Errorf("at %s the start logs %d previews, want %d:\n%s", version, got, want, log)
		}
	}
}
