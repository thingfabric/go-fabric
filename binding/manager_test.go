// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package binding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
)

// TestDropReasons: an entry the manager cannot use is dropped with a reason,
// and nothing is established. The reasons are worded here, each for a warning
// of matter.js (#resolveAndEmit, BindingManager.ts:239-337;
// ignoredEntryReason, BindingManager.ts:707-720), except that of a node
// without its client stack.
func TestDropReasons(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		setup  func(h *harness)
		cfg    func(*Config)
		source uint16
		entry  bindingdef.TargetStruct
		want   string
	}{
		{name: "node and group", entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Group: new(datatype.GroupID(3)), Endpoint: new(datatype.EndpointNumber(1))}, want: "Binding entry has both a node and a group, or neither"},
		{name: "neither node nor group", entry: bindingdef.TargetStruct{FabricIndex: 1, Endpoint: new(datatype.EndpointNumber(1))}, want: "Binding entry has both a node and a group, or neither"},
		{
			name: "no client declared", setup: func(h *harness) { h.topo.setClients(1) },
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}, want: "Binding entry ignored: endpoint 1 declares no client",
		},
		{
			name:  "no client for the cluster",
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(0x0008))}, want: "Binding entry ignored: no LevelControl client on endpoint 1",
		},
		{
			name:  "no client for an unknown cluster",
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(0xFC00))}, want: "Binding entry ignored: no 0xfc00 client on endpoint 1",
		},
		{
			name: "one unbindable client", setup: func(h *harness) { h.topo.setClients(1, 0x0553) },
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}, want: "Binding entry ignored: a binding does not direct the WebRtcTransportProvider client",
		},
		{
			name: "unbindable clients", setup: func(h *harness) { h.topo.setClients(1, 0x0553, 0x0554) },
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}, want: "Binding entry ignored: the clients WebRtcTransportProvider, WebRtcTransportRequestor choose their peers without one",
		},
		{name: "group on an unknown fabric", entry: bindingdef.TargetStruct{FabricIndex: 9, Group: new(datatype.GroupID(5))}, want: "Group binding fabric unknown"},
		{name: "self-binding without endpoint", entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100))}, want: "Binding entry names no endpoint of this node"},
		{name: "self-binding to a missing endpoint", entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(7))}, want: "Binding entry names no endpoint of this node"},
		{
			name:  "self-binding to a cluster not served",
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(0x0003))}, want: "Binding entry names a cluster its endpoint of this node does not serve",
		},
		{name: "client without endpoint", entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2))}, want: "Client binding entry missing endpoint"},
		{
			name: "peer registration fails", setup: func(h *harness) { h.peers.err = errNoPeer },
			entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}, want: "Client binding peer registration failed",
		},
		{name: "client stack disabled", cfg: func(c *Config) { c.Peers = nil }, entry: bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}, want: "client stack disabled"},
		{
			name: "no group sender", cfg: func(c *Config) { c.Groups = nil }, setup: func(h *harness) { h.topo.setKey(1, 5, true) },
			entry: bindingdef.TargetStruct{FabricIndex: 1, Group: new(datatype.GroupID(5))}, want: "Group binding peer registration failed",
		},
		{
			name: "group sender fails", setup: func(h *harness) { h.topo.setKey(1, 5, true); h.group.err = errors.New("no key") },
			entry: bindingdef.TargetStruct{FabricIndex: 1, Group: new(datatype.GroupID(5))}, want: "Group binding peer registration failed",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, c.cfg)
			if c.setup != nil {
				c.setup(h)
			}
			h.listen()
			source := c.source
			if source == 0 {
				source = 1
			}
			h.m.Register(datatype.EndpointNumber(source), c.entry)
			h.flush()
			if got := h.log.reasons(slog.LevelWarn); !slices.Equal(got, []string{c.want}) {
				t.Fatalf("warnings %q, want %q", got, c.want)
			}
			if got := h.takeEstablished(); len(got) != 0 {
				t.Fatalf("established %+v", got)
			}
		})
	}
}

// TestDormantThenWoken: without an established observer an entry waits,
// logged once (BindingManager.ts:369-408); the first observer wakes it and
// a self-binding resolves locally to the server kind (:306-312).
func TestDormantThenWoken(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	self := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(0x0006))}
	group := bindingdef.TargetStruct{FabricIndex: 1, Group: new(datatype.GroupID(5))}
	h.m.Register(1, self)
	h.m.Register(1, group)
	h.flush()
	// A key change resolves the group entry again: it parks again, without
	// a second line.
	h.topo.setKey(1, 5, true)
	h.m.GroupKeysChanged(1)
	h.flush()
	if got := h.log.reasons(slog.LevelInfo); !slices.Equal(got, []string{reasonDormant, reasonDormant}) {
		t.Fatalf("info %q", got)
	}
	if len(h.takeEstablished()) != 0 || h.group.calls != 0 {
		t.Fatal("a dormant entry resolved")
	}
	h.listen()
	h.flush()
	got := h.takeEstablished()
	if len(got) != 2 {
		t.Fatalf("established %+v", got)
	}
	if r := got[0]; r.Kind != KindServer || r.Entry != self || r.SourceEndpoint != 1 || r.Endpoint != 2 || !slices.Equal(r.Clients, []datatype.ClusterID{0x0006}) || r.Peer != nil {
		t.Fatalf("self-binding %+v", r)
	}
	if r := got[1]; r.Kind != KindGroup || r.Endpoint != 1 || r.Group != (fakeGroupTarget{1, 5}) || !slices.Equal(r.Clients, []datatype.ClusterID{0x0003, 0x0006}) {
		t.Fatalf("group %+v", r)
	}
	if n := len(h.m.Established()); n != 2 {
		t.Fatalf("Established() has %d", n)
	}
}

// TestParkedAgainWithoutObserver: an entry that resolves after the last
// observer left parks again (#emitEstablished, BindingManager.ts:343-346).
func TestParkedAgainWithoutObserver(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	stop := h.listen()
	e := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}
	h.m.Register(1, e)
	h.flush()
	p, _ := h.peers.For(peerAddr(1, 2))
	stop()
	h.link.sessionAdded(p)
	h.flush()
	if len(h.takeEstablished()) != 0 || len(h.m.Established()) != 0 {
		t.Fatal("established without an observer")
	}
	h.listen()
	h.flush()
	if got := h.takeEstablished(); len(got) != 1 || got[0].Kind != KindClient {
		t.Fatalf("woken %+v", got)
	}
}

// TestClientEstablishedOnSession: a node entry registers the peer,
// connects in the background (logged at info) and is established once the
// peer has a session — on its
// SessionAdded, or at once when it already has one (BindingManager.ts:569-611).
func TestClientEstablishedOnSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.listen()
	e := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(0x0006))}
	h.m.Register(1, e)
	h.flush()
	p, _ := h.peers.For(peerAddr(1, 2))
	waitFor(t, func() bool { return h.link.connected(p) == 1 })
	if h.link.connected(p) != 1 || h.link.observing(p) != 1 {
		t.Fatalf("connects %d, observers %d", h.link.connected(p), h.link.observing(p))
	}
	if got := h.log.reasons(slog.LevelInfo); !slices.Equal(got, []string{reasonInitiatingCASE}) {
		t.Fatalf("info %q", got)
	}
	if len(h.takeEstablished()) != 0 {
		t.Fatal("established before a session")
	}
	h.link.sessionAdded(p)
	h.flush()
	got := h.takeEstablished()
	if len(got) != 1 {
		t.Fatalf("established %+v", got)
	}
	r := got[0]
	if r.Kind != KindClient || r.Peer != p || r.Interaction == nil || r.Endpoint != 1 || r.Entry != e || !slices.Equal(r.Clients, []datatype.ClusterID{0x0006}) {
		t.Fatalf("resolution %+v", r)
	}
	if h.link.observing(p) != 0 {
		t.Fatal("the session observer stayed")
	}
	// A second entry to the same peer, which has a session: established at
	// once.
	e2 := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(3))}
	h.m.Register(1, e2)
	h.flush()
	if got := h.takeEstablished(); len(got) != 1 || got[0].Entry != e2 || !slices.Equal(got[0].Clients, []datatype.ClusterID{0x0003, 0x0006}) {
		t.Fatalf("immediate %+v", got)
	}
}

// TestUnregister: an established entry's unregister emits removed
// (BindingManager.ts:131-141, :149-189); a pending one's cancels it, so a later session
// establishes nothing.
func TestUnregister(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.listen()
	est := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2))}
	pending := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(1))}
	h.m.Register(1, est)
	h.m.Register(1, pending)
	h.flush()
	if got := h.takeEstablished(); len(got) != 1 {
		t.Fatalf("established %+v", got)
	}
	h.m.Unregister(1, est)
	h.m.Unregister(1, pending)
	h.flush()
	if got := h.takeRemoved(); len(got) != 1 || got[0].Entry != est || got[0].Kind != KindServer {
		t.Fatalf("removed %+v", got)
	}
	p, _ := h.peers.For(peerAddr(1, 3))
	h.link.sessionAdded(p)
	h.flush()
	if got := h.takeEstablished(); len(got) != 0 {
		t.Fatalf("an unregistered pending entry established %+v", got)
	}
	if len(h.m.Established()) != 0 {
		t.Fatal("still established")
	}
}

// TestGroupWaitsForKey: a group entry waits while the fabric has no key for it
// (info, BindingManager.ts:293-300), resolves through the group sender on the
// key change (:476-525, membership not needed :461-464), and stays when the
// key goes (:506-509); its unregister emits removed.
func TestGroupWaitsForKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.listen()
	e := bindingdef.TargetStruct{FabricIndex: 1, Group: new(datatype.GroupID(0x0101))}
	h.m.Register(1, e)
	h.flush()
	if got := h.log.reasons(slog.LevelInfo); !slices.Equal(got, []string{reasonGroupWaitsForKey}) {
		t.Fatalf("info %q", got)
	}
	if h.group.calls != 0 {
		t.Fatal("the sender was asked without a key")
	}
	// Another fabric's change does not resolve it.
	h.topo.setKey(1, 0x0101, true)
	h.m.GroupKeysChanged(2)
	h.flush()
	if len(h.takeEstablished()) != 0 {
		t.Fatal("resolved on another fabric's change")
	}
	h.m.GroupKeysChanged(1)
	h.m.GroupKeysChanged(1) // coalesced into the one recheck
	h.flush()
	got := h.takeEstablished()
	if len(got) != 1 || got[0].Kind != KindGroup || got[0].Group != (fakeGroupTarget{1, 0x0101}) || h.group.calls != 1 {
		t.Fatalf("established %+v after %d sender calls", got, h.group.calls)
	}
	h.topo.setKey(1, 0x0101, false)
	h.m.GroupKeysChanged(1)
	h.flush()
	if len(h.takeRemoved()) != 0 || len(h.m.Established()) != 1 {
		t.Fatal("the key's removal tore the binding down")
	}
	h.m.Unregister(1, e)
	h.flush()
	if got := h.takeRemoved(); len(got) != 1 || got[0].Kind != KindGroup {
		t.Fatalf("removed %+v", got)
	}
}

// TestHandlerPanic: a handler's panic is logged with matter.js's reason
// and not raised; the next handler still runs (BindingManager.ts:358-366, :180-188).
func TestHandlerPanic(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.m.OnEstablished(func(Resolution) { panic("established boom") })
	h.listen()
	h.m.OnRemoved(func(Resolution) { panic("removed boom") })
	e := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2))}
	h.m.Register(1, e)
	h.flush()
	if len(h.takeEstablished()) != 1 {
		t.Fatal("the second handler did not run")
	}
	h.m.Unregister(1, e)
	h.flush()
	if len(h.takeRemoved()) != 1 {
		t.Fatal("the removed recorder did not run")
	}
	if got := h.log.reasons(slog.LevelWarn); !slices.Equal(got, []string{reasonEstablishedFailed, reasonRemovedFailed}) {
		t.Fatalf("warnings %q", got)
	}
}

// TestHandlerRegistrations: the handlers run in the order they registered; one
// stopped by another during an event still hears that event and none after it;
// each stop ends its own registration, also when called again; a nil handler is
// none, so entries stay dormant beside it.
func TestHandlerRegistrations(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.m.OnEstablished(nil)()
	h.m.OnRemoved(nil)()
	// Entries of this node's own, established at once.
	own := func(endpoint datatype.EndpointNumber, cluster *datatype.ClusterID) bindingdef.TargetStruct {
		return bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: &endpoint, Cluster: cluster}
	}
	h.m.Register(1, own(2, nil))
	h.flush()

	// The handlers run on the worker; flush orders them before the reads.
	var heard []string
	var stopSecond func()
	hear := func(name string) func(Resolution) {
		return func(Resolution) { heard = append(heard, name) }
	}
	stopFirst := h.m.OnEstablished(func(r Resolution) {
		hear("first")(r)
		if stopSecond != nil {
			stopSecond()
		}
	})
	h.flush()
	if !slices.Equal(heard, []string{"first"}) {
		t.Fatalf("the first handler woke %q", heard)
	}
	stopSecond = h.m.OnEstablished(hear("second"))
	h.m.OnEstablished(hear("third"))
	for _, e := range []bindingdef.TargetStruct{own(2, new(datatype.ClusterID(0x0006))), own(1, nil)} {
		h.m.Register(1, e)
		h.flush()
	}
	stopFirst()
	stopFirst()
	h.m.Register(1, own(1, new(datatype.ClusterID(0x0003))))
	h.flush()
	if want := []string{"first", "first", "second", "third", "first", "third", "third"}; !slices.Equal(heard, want) {
		t.Fatalf("heard %q, want %q", heard, want)
	}
}

// TestAttachDetachClose: an attached Binding server's entries are
// registered at once and on every write; a write that removes an entry
// emits removed; Detach and Close emit removed for every live binding
// (BindingServer.ts:120-163, BindingManager.ts:191-228).
func TestAttachDetachClose(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.topo.setClients(3, 0x0006)
	h.listen()
	b := sourcedBinding()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	a := bindingdef.TargetStruct{Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2))}
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{a}); err != nil {
		t.Fatal(err)
	}
	h.m.Attach(1, b)
	h.m.Attach(1, b) // again: nothing
	h.flush()
	if got := h.takeEstablished(); len(got) != 1 || mattercore.BindingKey(got[0].Entry) != "1/100//2/" {
		t.Fatalf("initial %+v", got)
	}
	c := bindingdef.TargetStruct{Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(0x0006))}
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{c}); err != nil {
		t.Fatal(err)
	}
	h.flush()
	if got := h.takeEstablished(); len(got) != 1 || mattercore.BindingKey(got[0].Entry) != "1/100//2/6" {
		t.Fatalf("after the change %+v", got)
	}
	if got := h.takeRemoved(); len(got) != 1 || mattercore.BindingKey(got[0].Entry) != "1/100//2/" {
		t.Fatalf("removed after the change %+v", got)
	}
	b3 := sourcedBinding()
	if _, err := b3.MatterWrite(ctx, 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2))}}); err != nil {
		t.Fatal(err)
	}
	h.m.Attach(3, b3)
	h.flush()
	if got := h.takeEstablished(); len(got) != 1 || got[0].SourceEndpoint != 3 {
		t.Fatalf("second server %+v", got)
	}
	if !slices.Equal(h.m.Attached(), []datatype.EndpointNumber{1, 3}) {
		t.Fatalf("attached %v", h.m.Attached())
	}
	h.m.Detach(1)
	h.flush()
	if got := h.takeRemoved(); len(got) != 1 || got[0].SourceEndpoint != 1 {
		t.Fatalf("detach removed %+v", got)
	}
	// A detached server's writes reach nobody.
	if _, err := b.MatterWrite(ctx, 0, []bindingdef.TargetStruct{a}); err != nil {
		t.Fatal(err)
	}
	h.flush()
	if got := h.takeEstablished(); len(got) != 0 {
		t.Fatalf("a detached server's write established %+v", got)
	}
	h.m.Close()
	if got := h.takeRemoved(); len(got) != 1 || got[0].SourceEndpoint != 3 {
		t.Fatalf("close removed %+v", got)
	}
	h.m.Close() // idempotent
	h.m.Register(1, a)
	h.m.GroupKeysChanged(1)
	h.m.Attach(4, sourcedBinding())
	if len(h.m.Attached()) != 0 {
		t.Fatal("attached after Close")
	}
}

// TestReplaceAttachedServer: attaching another server to an endpoint
// disposes the first one's bindings.
func TestReplaceAttachedServer(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.listen()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	first, second := sourcedBinding(), sourcedBinding()
	if _, err := first.MatterWrite(ctx, 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(2))}}); err != nil {
		t.Fatal(err)
	}
	h.m.Attach(1, first)
	h.flush()
	h.takeEstablished()
	h.m.Attach(1, second)
	h.flush()
	if got := h.takeRemoved(); len(got) != 1 {
		t.Fatalf("removed %+v", got)
	}
}

func TestKindString(t *testing.T) {
	t.Parallel()
	for k, want := range map[Kind]string{KindClient: "client", KindGroup: "group", KindServer: "server", 0: "unknown"} {
		if k.String() != want {
			t.Errorf("%d: %q", k, k.String())
		}
	}
	if _, err := New(Config{Version: versiontest.Profile()}); !errors.Is(err, ErrNoTopology) {
		t.Fatal(err)
	}
	var f GroupSenderFunc = func(context.Context, datatype.FabricIndex, datatype.GroupID) (GroupTarget, error) {
		return fakeGroupTarget{}, nil
	}
	if g, err := f.Sender(context.Background(), 1, 1); err != nil || g == nil {
		t.Fatal(err)
	}
}

// sourcedBinding is NewBinding with every fabric as its source (a Binding
// without one refuses every request write).
func sourcedBinding() *mattercore.Binding {
	b := mustNew(mattercore.NewBinding(mattercore.BindingConfig{Version: versiontest.Profile()}))
	b.SetFabricSource(endpointtest.EveryFabric)
	return b
}

// TestDetachRemovesInTheOrderOfEstablishment: removed is emitted for a
// disposed server's entries in the order they were established, as matter.js
// iterates its Map (disposeServer, BindingManager.ts:191-228 at
// 2fc8945be), not in the order of their keys.
func TestDetachRemovesInTheOrderOfEstablishment(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.topo.servers[3] = []datatype.ClusterID{0x0006}
	h.listen()
	want := make([]string, 0, 3)
	for _, ep := range []uint16{3, 1, 2} {
		e := bindingdef.TargetStruct{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(ep))}
		h.m.Register(1, e)
		want = append(want, mattercore.BindingKey(e))
	}
	h.flush()
	if got := h.takeEstablished(); len(got) != len(want) {
		t.Fatalf("established %+v", got)
	}
	h.m.Detach(1)
	h.flush()
	removed := h.takeRemoved()
	got := make([]string, 0, len(removed))
	for _, r := range removed {
		got = append(got, mattercore.BindingKey(r.Entry))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("removed %v, want %v", got, want)
	}
}

// entryKeys are the source endpoints and entry keys of rs, in order.
func entryKeys(rs []Resolution) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, fmt.Sprintf("%d/%s", r.SourceEndpoint, mattercore.BindingKey(r.Entry)))
	}
	return out
}

// TestRecheckGroupsResolvesInRegistrationOrder: the group entries a key
// arrives for are established by source endpoint, in the order the
// endpoints' first entries came, and within one in the order of its
// entries — the order matter.js walks its two Maps in
// (packages/node/src/behaviors/binding/BindingManager.ts:514-515 at
// 2fc8945be) — whatever the numbers of the endpoints and groups are.
func TestRecheckGroupsResolvesInRegistrationOrder(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	for _, ep := range []datatype.EndpointNumber{1, 2, 3} {
		h.topo.setClients(ep, 0x0006)
	}
	h.listen()
	var want []string
	register := func(source datatype.EndpointNumber, group datatype.GroupID) {
		h.m.Register(source, groupEntry(group))
		want = append(want, fmt.Sprintf("%d/%s", source, mattercore.BindingKey(groupEntry(group))))
	}
	register(3, 9)
	register(3, 2)
	register(3, 5)
	register(1, 7)
	register(1, 4)
	register(2, 6)
	// A later entry of an endpoint that is known already keeps the
	// endpoint's place.
	h.m.Register(3, groupEntry(1))
	want = slices.Insert(want, 3, "3/"+mattercore.BindingKey(groupEntry(1)))
	h.flush()
	if got := h.takeEstablished(); len(got) != 0 {
		t.Fatalf("established without a key: %v", entryKeys(got))
	}
	for group := datatype.GroupID(1); group < 10; group++ {
		h.topo.setKey(1, group, true)
	}
	h.m.GroupKeysChanged(1)
	h.flush()
	if got := entryKeys(h.takeEstablished()); !slices.Equal(got, want) {
		t.Fatalf("established %v, want %v", got, want)
	}
}

// TestRecheckGroupsAfterReattach: an endpoint whose server was replaced is
// known again from its new entries on, behind the endpoints that stayed.
func TestRecheckGroupsAfterReattach(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	h.topo.setClients(2, 0x0006)
	h.listen()
	h.m.Register(1, groupEntry(5))
	h.m.Register(2, groupEntry(5))
	// The entry that follows the detach at once belongs to the new server,
	// though the old one's disposal runs after it was registered.
	h.m.Detach(1)
	h.m.Register(1, groupEntry(5))
	h.flush()
	h.topo.setKey(1, 5, true)
	h.m.GroupKeysChanged(1)
	h.flush()
	key := mattercore.BindingKey(groupEntry(5))
	if got, want := entryKeys(h.takeEstablished()), []string{"2/" + key, "1/" + key}; !slices.Equal(got, want) {
		t.Fatalf("established %v, want %v", got, want)
	}
}

// TestWakeResolvesInDormantOrder: dormant entries resolve in the order they
// went dormant. An entry registered first that went dormant last — its
// peer's session came last, when nothing observed established any more —
// resolves last, as in matter.js's Map of them (BindingManager.entryKey and
// rec.dormant, packages/node/src/behaviors/binding/BindingManager.ts:380-383,
// :416-418 at 2fc8945be).
func TestWakeResolvesInDormantOrder(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	stop := h.listen()
	nodes := []datatype.NodeID{200, 201, 202}
	for _, n := range nodes {
		h.m.Register(1, bindingdef.TargetStruct{FabricIndex: 1, Node: new(n), Endpoint: new(datatype.EndpointNumber(1))})
	}
	h.flush() // each waits for its peer's session
	stop()
	want := []datatype.NodeID{202, 200, 201}
	for _, n := range want {
		p, err := h.peers.For(peerAddr(1, n))
		if err != nil {
			t.Fatal(err)
		}
		h.link.sessionAdded(p)
		h.flush()
	}
	h.listen()
	h.flush()
	taken := h.takeEstablished()
	got := make([]datatype.NodeID, 0, len(taken))
	for _, r := range taken {
		got = append(got, *r.Entry.Node)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("established %v, want %v", got, want)
	}
}
