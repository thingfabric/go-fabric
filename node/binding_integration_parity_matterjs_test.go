// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/binding/BindingIntegrationTest.ts
// (the lines here are those of 2fc8945be): the group kind of "Binding integration" and the describe
// "Binding integration, group sends". The client kind written by an
// administrator is node:TestLiveBinding. Of the self-binding
// binding:TestDormantThenWoken holds its resolution to this node's server; the
// command to the bound endpoint and the entry's removal are not in it.
//
// The describe "kind=client with a default subscription of one attribute"
// (BindingIntegrationTest.ts:353-510) commissions a switch (OnOffLightSwitchDevice on a root with
// ControllerBehavior) and a light onto one controller, grants any CASE
// subject of the fabric Operate on the light, puts the light's endpoint into
// the switch's Binding list and sets a sustained default subscription of the
// light's onOff on the bound ClientNode (boundLight :62-175, subscribeToOnOff
// :181-221). The port does the same on fabrictest: the switch is a
// bqSwitch whose node runs its client stack on the site (node.Client), the
// light a second device commissioned by the switch's controller, and the
// default subscription is what NetworkClient builds (NetworkClient.ts:169-211):
// a sustained subscription through the resolution's interaction. The
// switch's onOff$Changed is the subscription's reports; matter.js's
// isolation (router.intercept) is Network.Filter dropping every datagram
// from or to the light's address.
//
// matter.js runs these on one MockServerNode with an OnOffLightSwitch (the
// group sends with GroupsClient declared too) and an added fabric, writes
// the switch's Binding list locally and provisions the group key on the
// fabric; the port does the same on a commissioned fabrictest device
// (bqSwitch, binding_manager_parity_matterjs_test.go). The group
// interaction's invokes on the wire (recordSent, which wraps the node
// interaction beneath the group's) are the group datagrams on the
// site's network (Network.Filter on the multicast model), opened with the
// node's own group keys (groups.Manager.Decode) and parsed as the
// InvokeRequest they carry; the materialised group endpoint's OnOffClient
// is the resolution's Clients and its Group target, which sends.
package node_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"

	"thingfabric.dev/go-fabric/binding"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/client/interaction"
	specgroups "thingfabric.dev/go-fabric/cluster/spec/groups"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// bqGroup is the group sends' GROUP, 5.
const bqGroup datatype.GroupID = 5

// groupDatagrams records the datagrams sent to a multicast address on the
// site's network.
type groupDatagrams struct {
	mu   sync.Mutex
	sent []fabrictest.Datagram
}

func recordGroupDatagrams(t *testing.T, site *fabrictest.Site) *groupDatagrams {
	t.Helper()
	g := &groupDatagrams{}
	site.Net().Filter(func(d fabrictest.Datagram) bool {
		if d.To.IP.IsMulticast() {
			g.mu.Lock()
			g.sent = append(g.sent, d)
			g.mu.Unlock()
		}
		return true
	})
	t.Cleanup(func() { site.Net().Filter(nil) })
	return g
}

func (g *groupDatagrams) all() []fabrictest.Datagram {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.sent)
}

// sentInvokes opens every group datagram with the device's group keys and
// returns the InvokeRequests they carry.
func (b *bqSwitch) sentInvokes(t *testing.T, g *groupDatagrams) []im.InvokeRequest {
	t.Helper()
	sent := g.all()
	out := make([]im.InvokeRequest, 0, len(sent))
	for _, d := range sent {
		msg, err := b.dev.Node().Groups().Decode(parityCtx(t), d.Payload)
		if err != nil {
			t.Fatalf("opening the group datagram: %v", err)
		}
		if msg.GroupID != bqGroup {
			t.Fatalf("a group datagram to group %d", msg.GroupID)
		}
		ph, n, err := message.UnmarshalProtocolHeader(msg.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if ph.ProtocolID != im.InteractionModelProtocolID || ph.Opcode != im.OpcodeInvokeRequest {
			t.Fatalf("a group message of protocol 0x%04X opcode 0x%02X", ph.ProtocolID, ph.Opcode)
		}
		req, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(msg.Payload[n:]), nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, req)
	}
	return out
}

// groupSwitch is the describe's switchNode (BindingIntegrationTest.ts:647-659):
// OnOffLightSwitchDevice.withClientClusters(GroupsClient), its established
// observer attached.
func groupSwitch(t *testing.T) (*bqSwitch, *bqHost) {
	t.Helper()
	b := newBQSwitch(t, bqOptions{clients: []datatype.ClusterID{specgroups.ClusterID}})
	return b, observeBindings(b.dev.Node().Bindings())
}

// bindGroup writes the group binding and waits for its resolution
// (writeGroupBinding and awaitResolution, BindingIntegrationTest.ts:677-708).
func (b *bqSwitch) bindGroup(t *testing.T, h *bqHost) binding.Resolution {
	t.Helper()
	b.writeBinding(t, 0, bindingdef.TargetStruct{Group: new(bqGroup)})
	return b.awaitResolution(t, h)
}

func (b *bqSwitch) awaitResolution(t *testing.T, h *bqHost) binding.Resolution {
	t.Helper()
	b.eventually(t, "the group binding resolved", func() bool { return len(h.takeEstablished()) > 0 })
	r := h.takeEstablished()[0]
	if r.Kind != binding.KindGroup || r.Group == nil {
		t.Fatalf("expected a group resolution, got %+v", r)
	}
	return r
}

// onPath is OnOffClient.on on a group: the cluster and the command, no
// endpoint.
var onPath = onoffdef.OnRequest{}

// TestBindingIntegrationParityMatterJS ports the group kind of the
// describe "Binding integration" (BindingIntegrationTest.ts:57-637).
func TestBindingIntegrationParityMatterJS(t *testing.T) {
	holdSite(t)

	// BindingIntegrationTest.ts:566-636.
	t.Run("kind=group: binding resolves to ClientGroup with OnOffClient installed on materialized endpoint", func(t *testing.T) {
		b := newBQSwitch(t, bqOptions{})
		h := observeBindings(b.dev.Node().Bindings())
		b.provisionKey(t, bqGroup, bqKeySet)
		r := b.bindGroup(t, h)
		if !slices.Contains(r.Clients, onoffdef.ClusterID) {
			t.Errorf("Clients %v lack OnOff", r.Clients)
		}
		if r.Endpoint != b.eps[0] {
			t.Errorf("the group's endpoint is %d, want the source endpoint %d", r.Endpoint, b.eps[0])
		}
		// `typeof commands.on === "function"`: the group target sends On.
		if err := r.Group.Invoke(parityCtx(t), onPath); err != nil {
			t.Errorf("On through the group: %v", err)
		}
		b.writeBinding(t, 0)
		b.eventually(t, "the group binding removed", func() bool { return len(h.takeRemoved()) > 0 })
		if got := h.takeRemoved(); len(got) != 1 || got[0].Kind != binding.KindGroup {
			t.Fatalf("removed %+v, want one group resolution", got)
		}
	})
}

// TestBindingIntegrationGroupSendsParityMatterJS ports the describe
// "Binding integration, group sends" (BindingIntegrationTest.ts:639-894).
func TestBindingIntegrationGroupSendsParityMatterJS(t *testing.T) {
	holdSite(t)

	// BindingIntegrationTest.ts:729-751. matter.js starts the ClientGroup and finds its node store
	// without a cache fabric filter and NetworkClient silent; a Go group
	// resolution has no client node, and so no cache: no peer, no
	// interaction, only the group target — and from the provisioning on,
	// through the resolution and a send, nothing at warn level.
	t.Run("records no cache fabric filter for a group", func(t *testing.T) {
		b, h := groupSwitch(t)
		mark := b.log.mark()
		b.provisionKey(t, bqGroup, bqKeySet)
		r := b.bindGroup(t, h)
		if err := r.Group.Invoke(parityCtx(t), onPath); err != nil {
			t.Fatalf("On: %v", err)
		}
		if r.Peer != nil || r.Interaction != nil {
			t.Errorf("the group resolution carries a client node: peer %v, interaction %v", r.Peer, r.Interaction)
		}
		if p := b.log.problemsSince(mark); len(p) != 0 {
			t.Errorf("problems %q", p)
		}
	})

	// BindingIntegrationTest.ts:753-774.
	t.Run("sends a command through a binding as a group command without an endpoint", func(t *testing.T) {
		b, h := groupSwitch(t)
		b.provisionKey(t, bqGroup, bqKeySet)
		r := b.bindGroup(t, h)
		sent := recordGroupDatagrams(t, b.site)
		if err := r.Group.Invoke(parityCtx(t), onPath); err != nil {
			t.Fatalf("On: %v", err)
		}
		invokes := b.sentInvokes(t, sent)
		if len(invokes) != 1 {
			t.Fatalf("%d invokes sent, want 1", len(invokes))
		}
		req := invokes[0]
		if len(req.Invokes) != 1 {
			t.Fatalf("%d commands in the invoke, want 1", len(req.Invokes))
		}
		path, wildcard := req.Invokes[0].Path.(im.WildcardCommandPath)
		if !wildcard || path.Cluster != onoffdef.ClusterID || path.Command != 0x01 {
			t.Errorf("command path %+v, want OnOff.on without an endpoint", path)
		}
		if !req.SuppressResponse {
			t.Error("the group invoke does not suppress its response")
		}
	})

	// BindingIntegrationTest.ts:776-796. matter.js's line is "ClientInteraction Invoke » … group: 5
	// dest: … *.onOff.on"; the Go record is matter.groups.invoke with the
	// group, the destination, the cluster and the command.
	t.Run("names the group on the log line of a group command it sends", func(t *testing.T) {
		b, h := groupSwitch(t)
		b.provisionKey(t, bqGroup, bqKeySet)
		r := b.bindGroup(t, h)
		if err := r.Group.Invoke(parityCtx(t), onPath); err != nil {
			t.Fatalf("On: %v", err)
		}
		found := false
		for _, rec := range b.log.records() {
			if rec.msg == "matter.groups.invoke" && rec.attrs["group_id"] == "5" && rec.attrs["address"] != "" &&
				rec.attrs["cluster"] == "OnOff" && rec.attrs["command"] == "0x01" {
				found = true
			}
		}
		if !found {
			t.Error("no log line names group 5 and OnOff.on")
		}
	})

	// BindingIntegrationTest.ts:798-813. The resolution's group target carries no timed option; the
	// group interaction beneath it — the node's group sender of the
	// fabric's group, the one the target wraps — refuses a timed invoke
	// (InvalidGroupOperationError is groups.ErrInvalidGroupOperation).
	t.Run("refuses a timed invoke on a group", func(t *testing.T) {
		b, h := groupSwitch(t)
		b.provisionKey(t, bqGroup, bqKeySet)
		b.bindGroup(t, h)
		sent := recordGroupDatagrams(t, b.site)
		s, err := b.dev.Node().Groups().Sender(parityCtx(t), b.fabric, bqGroup)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Invoke(parityCtx(t), onPath, groups.RequestOptions{Timed: true}); !errors.Is(err, groups.ErrInvalidGroupOperation) {
			t.Fatalf("timed group invoke: %v, want ErrInvalidGroupOperation", err)
		}
		if got := sent.all(); len(got) != 0 {
			t.Errorf("%d datagrams sent for a refused invoke", len(got))
		}
	})

	// BindingIntegrationTest.ts:815-830. GroupTarget.Invoke answers no response at all; AddGroup's
	// AddGroupResponse never comes.
	t.Run("resolves a command with a response to undefined on a group", func(t *testing.T) {
		b, h := groupSwitch(t)
		b.provisionKey(t, bqGroup, bqKeySet)
		r := b.bindGroup(t, h)
		if err := r.Group.Invoke(parityCtx(t), specgroups.AddGroupRequest{GroupId: 7, GroupName: ""}); err != nil {
			t.Fatalf("AddGroup through the group: %v", err)
		}
	})

	// BindingIntegrationTest.ts:832-851.
	t.Run("resolves a group binding written before the sender holds the group's key once it does, and sends", func(t *testing.T) {
		b, h := groupSwitch(t)
		b.writeBinding(t, 0, bindingdef.TargetStruct{Group: new(bqGroup)})
		b.waitReason(t, slog.LevelInfo, "Binding entry waits for a key of its group")
		if got := h.takeEstablished(); len(got) != 0 {
			t.Fatalf("established %+v before the key", got)
		}
		b.provisionKey(t, bqGroup, bqKeySet)
		r := b.awaitResolution(t, h)
		sent := recordGroupDatagrams(t, b.site)
		if err := r.Group.Invoke(parityCtx(t), onPath); err != nil {
			t.Fatalf("On: %v", err)
		}
		if got := b.sentInvokes(t, sent); len(got) != 1 {
			t.Fatalf("%d invokes sent, want 1", len(got))
		}
	})

	// BindingIntegrationTest.ts:857-873. matter.js's GroupKeySetMissingError
	// for group 5 is groups.ErrNoKey here; the Go sender fails when it is
	// asked for, before anything is sent.
	t.Run("fails a group send for which the sender holds no key", func(t *testing.T) {
		b, _ := groupSwitch(t)
		sent := recordGroupDatagrams(t, b.site)
		_, err := b.dev.Node().Groups().Sender(parityCtx(t), b.fabric, bqGroup)
		if !errors.Is(err, groups.ErrNoKey) || !strings.Contains(err.Error(), "GroupKeyMap has no entry for group 5") {
			t.Fatalf("group send without a key: %v, want ErrNoKey for groupId 5", err)
		}
		if got := sent.all(); len(got) != 0 {
			t.Errorf("%d datagrams sent without a key", len(got))
		}
	})

	// BindingIntegrationTest.ts:875-893. Here a group invoke cannot name an endpoint at all:
	// GroupTarget.Invoke takes the request alone, which names the cluster
	// and the command, so the refusal is the compiler's.
	t.Run("refuses a group invoke that names an endpoint", func(t *testing.T) {
		m, ok := reflect.TypeFor[binding.GroupTarget]().MethodByName("Invoke")
		if !ok {
			t.Fatal("GroupTarget has no Invoke")
		}
		want := []reflect.Type{reflect.TypeFor[context.Context](), reflect.TypeFor[spec.RequestPayload]()}
		if m.Type.NumIn() != len(want) {
			t.Fatalf("GroupTarget.Invoke takes %d arguments, want %d (no endpoint)", m.Type.NumIn(), len(want))
		}
		for i, w := range want {
			if m.Type.In(i) != w {
				t.Errorf("GroupTarget.Invoke argument %d is %v, want %v", i, m.Type.In(i), w)
			}
		}
	})
}

// boundLightSite is boundLight's result.
type boundLightSite struct {
	sw       *bqSwitch
	light    *device.OnOffLight
	lightDev *fabrictest.Device
	lightEp  datatype.EndpointNumber
	res      binding.Resolution
	// isolated drops every datagram from or to the light while set.
	isolated bool
	mu       sync.Mutex
	// reports are the onOff values the subscription delivered.
	reports []bool
	// paths are every attribute path a report carried.
	paths []im.ConcreteAttributePath
	// statuses are the subscription's activity changes.
	statuses []bool
	// surfaces are the surfaceKey values of the contexts the reports were
	// delivered under (handler_context_test.go).
	surfaces []string
}

// boundLight is matter.js boundLight (BindingIntegrationTest.ts:62-175): a switch and a light on one
// controller's fabric, the light granting any CASE subject Operate, and
// the switch's endpoint bound to the light's.
func boundLight(t *testing.T) *boundLightSite {
	t.Helper()
	return boundLightWith(t, bqOptions{client: true})
}

// boundLightWith is boundLight with the switch built from o.
func boundLightWith(t *testing.T, o bqOptions) *boundLightSite {
	t.Helper()
	b := newBQSwitch(t, o)
	h := observeBindings(b.dev.Node().Bindings())
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light:1"), Name: "light"})
	if err != nil {
		t.Fatal(err)
	}
	s := &boundLightSite{sw: b, light: light}
	s.lightDev = b.site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{light}})
	if _, err := b.pair.Controller.Commission(parityCtx(t), s.lightDev, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if s.lightEp, ok = s.lightDev.EndpointOf("light:1"); !ok {
		t.Fatal("the light has no endpoint")
	}
	fabrics, err := s.lightDev.Node().FabricInfos(parityCtx(t))
	if err != nil || len(fabrics) != 1 {
		t.Fatalf("light fabrics %v, %v", fabrics, err)
	}
	lf := fabrics[0]
	// "grant-operate": any CASE subject of the fabric operates the light.
	if err := s.lightDev.Node().Store().ReplaceACL(parityCtx(t), lf.FabricIndex, []store.ACLEntry{
		{FabricIndex: lf.FabricIndex, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(bridgetest.DefaultControllerNodeID)}},
		{FabricIndex: lf.FabricIndex, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE},
	}); err != nil {
		t.Fatal(err)
	}
	lightAddr := s.lightDev.Addr().IP
	b.site.Net().Filter(func(d fabrictest.Datagram) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.isolated || (!d.From.IP.Equal(lightAddr) && !d.To.IP.Equal(lightAddr))
	})
	t.Cleanup(func() { b.site.Net().Filter(nil) })
	b.writeBinding(t, 0, bindingdef.TargetStruct{Node: new(lf.NodeID), Endpoint: new(s.lightEp)})
	b.eventually(t, "the client binding resolved", func() bool { return len(h.takeEstablished()) > 0 })
	s.res = h.takeEstablished()[0]
	if s.res.Kind != binding.KindClient || s.res.Interaction == nil {
		t.Fatalf("expected a client resolution, got %+v", s.res)
	}
	return s
}

func (s *boundLightSite) isolate(on bool) {
	s.mu.Lock()
	s.isolated = on
	s.mu.Unlock()
}

// subscribeToOnOff is subscribeToOnOff (BindingIntegrationTest.ts:181-221): the sustained default
// subscription of the light's onOff, returned once it is active.
func (s *boundLightSite) subscribeToOnOff(t *testing.T) *interaction.Subscription {
	t.Helper()
	var sub *interaction.Subscription
	floor, ceiling := time.Duration(0), time.Minute
	err := s.sw.site.Run(parityCtx(t), func(ctx context.Context) error {
		var err error
		sub, err = s.res.Interaction.Subscribe(ctx, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{{
				Endpoint: s.lightEp, Cluster: onoffdef.ClusterID, Attribute: onoffdef.AttrOnOff, HasEndpoint: true, HasCluster: true, HasAttribute: true,
			}},
			Sustain: &interaction.SustainOptions{
				ActiveChanged: func(_ context.Context, active bool) {
					s.mu.Lock()
					s.statuses = append(s.statuses, active)
					s.mu.Unlock()
				},
			},
			// The bounds the bound client node asks by default: floor 0,
			// ceiling one minute before the added jitter
			// (PhysicalDeviceProperties.ts:13, :24; minIntervalFloor and
			// deviceCeiling are chosen at PhysicalDeviceProperties.ts:116-137);
			// the Go interaction applies none of its own.
			MinIntervalFloor:   interaction.Interval(floor),
			MaxIntervalCeiling: interaction.Interval(ceiling),
			Updated: func(ctx context.Context, r *interaction.Report) error {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.surfaces = append(s.surfaces, surfaceOf(ctx))
				for i := range r.Attributes {
					a := &r.Attributes[i]
					s.paths = append(s.paths, a.Path)
					if a.Path.Attribute == onoffdef.AttrOnOff {
						s.reports = append(s.reports, a.Value.El.Bool)
					}
				}
				return nil
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("the default subscription: %v", err)
	}
	t.Cleanup(sub.Close)
	s.sw.eventually(t, "the default subscription active", sub.Active)
	return sub
}

// switchLight is switchLight (BindingIntegrationTest.ts:223-244): the light switches locally and the
// bound endpoint's subscription reports the new value.
func (s *boundLightSite) switchLight(t *testing.T, on bool) {
	t.Helper()
	if err := s.lightDev.Act(func(*node.Node) error {
		_ = s.light.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(on)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.sw.eventually(t, "the subscription reports the light", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.reports) > 0 && s.reports[len(s.reports)-1] == on
	})
}

// deliverReportStatus moves the site a second on, so the light has
// acknowledged the switch's status to the last report. switchLight can
// return as soon as the report is delivered, before that status is sent: a
// light cut off then leaves it unacknowledged, which ends the subscription
// before its timeout. As matter.js: "report status delivery",
// BindingIntegrationTest.ts:430-431 at 2fc8945be, for the lost peer. For the
// restarting one: "report status delivery", BindingIntegrationTest.ts:491-492
// at 2fc8945be.
func (s *boundLightSite) deliverReportStatus(t *testing.T) {
	t.Helper()
	if err := s.sw.site.Advance(parityCtx(t), time.Second); err != nil {
		t.Fatal(err)
	}
}

func (s *boundLightSite) takeStatuses() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.statuses)
}

// TestBindingDefaultSubscriptionParityMatterJS ports the describe
// "kind=client with a default subscription of one attribute"
// (BindingIntegrationTest.ts:353-510). Not ported: "detects a lost peer by
// the missing ack of a report status and resubscribes once it is back"
// (BindingIntegrationTest.ts:451-481).
func TestBindingDefaultSubscriptionParityMatterJS(t *testing.T) {
	holdSite(t)

	// BindingIntegrationTest.ts:399-416. matter.js asserts the bound ClientNode installed no
	// BasicInformation, Descriptor or OperationalCredentials client (no read
	// of the root endpoint) and reads Connected; the Go resolution holds no
	// client node, so the observable is the wire: every attribute the
	// subscription carried is the light's onOff on its endpoint, nothing of
	// endpoint 0, the peer holds its session, the switch knows one peer and
	// nothing logs at warn level.
	t.Run("receives reports without data of the peer's root endpoint", func(t *testing.T) {
		s := boundLight(t)
		mark := s.sw.log.mark()
		s.subscribeToOnOff(t)
		s.switchLight(t, true)
		s.switchLight(t, false)
		s.mu.Lock()
		paths := slices.Clone(s.paths)
		s.mu.Unlock()
		for _, p := range paths {
			if p.Endpoint != s.lightEp || p.Cluster != onoffdef.ClusterID || p.Attribute != onoffdef.AttrOnOff {
				t.Errorf("a report carried %+v, not the light's onOff", p)
			}
		}
		if !s.res.Peer.HasSession() {
			t.Error("the bound peer holds no session")
		}
		if n := s.sw.dev.Node().Peers().Size(); n != 1 {
			t.Errorf("the switch knows %d peers, want 1", n)
		}
		if p := s.sw.log.problemsSince(mark); len(p) != 0 {
			t.Errorf("problems %q", p)
		}
	})

	// BindingIntegrationTest.ts:418-449.
	t.Run("detects a lost peer by the subscription timeout and resubscribes once it is back", func(t *testing.T) {
		s := boundLight(t)
		sub := s.subscribeToOnOff(t)
		maxInterval := sub.MaxInterval()
		before := len(s.takeStatuses())
		mark := s.sw.log.mark()
		s.switchLight(t, true)
		s.deliverReportStatus(t)
		s.isolate(true)
		lostAt := s.sw.site.Clock().Now()
		s.sw.eventually(t, "the subscription inactive", func() bool { return !sub.Active() })
		if elapsed := s.sw.site.Clock().Now().Sub(lostAt); elapsed < maxInterval {
			t.Errorf("the loss was detected after %v, before the max interval %v", elapsed, maxInterval)
		}
		if got := s.takeStatuses()[before:]; !slices.Equal(got, []bool{false}) {
			t.Errorf("statuses %v after the loss, want [false]", got)
		}
		s.isolate(false)
		s.sw.eventually(t, "the subscription active again", sub.Active)
		if got := s.takeStatuses()[before:]; !slices.Equal(got, []bool{false, true}) {
			t.Errorf("statuses %v after the return, want [false true]", got)
		}
		s.switchLight(t, false)
		if n := s.sw.dev.Node().Peers().Size(); n != 1 {
			t.Errorf("the switch knows %d peers, want 1", n)
		}
		if p := s.sw.log.problemsSince(mark); len(p) != 0 {
			t.Errorf("problems %q", p)
		}
	})

	// BindingIntegrationTest.ts:483-509.
	t.Run("detects a restarting peer by the subscription timeout and resubscribes after its restart", func(t *testing.T) {
		s := boundLight(t)
		sub := s.subscribeToOnOff(t)
		mark := s.sw.log.mark()
		s.switchLight(t, true)
		s.deliverReportStatus(t)
		// As a light that is unplugged: no CloseSession reaches the switch.
		s.isolate(true)
		stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.sw.site.Run(stopCtx, s.lightDev.Stop); err != nil {
			t.Fatal(err)
		}
		s.sw.eventually(t, "the subscription inactive", func() bool { return !sub.Active() })
		s.isolate(false)
		// MockTime.resolve(lightNode.start()): the light re-establishes the
		// switch's former subscription while it starts, on the site's clock.
		if err := s.sw.site.Run(stopCtx, s.lightDev.Start); err != nil {
			t.Fatal(err)
		}
		s.sw.eventually(t, "the subscription active again", sub.Active)
		s.switchLight(t, false)
		if n := s.sw.dev.Node().Peers().Size(); n != 1 {
			t.Errorf("the switch knows %d peers, want 1", n)
		}
		if p := s.sw.log.problemsSince(mark); len(p) != 0 {
			t.Errorf("problems %q", p)
		}
	})
}
