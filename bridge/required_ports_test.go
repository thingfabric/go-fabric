// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/transport/udp"
)

// portRig is a bridge with every required port attached
// (bridgetest.AttachRequiredPortsUnenforcedACL) whose UDP listener comes from a factory
// that counts its calls: a Start that binds no socket never calls it.
type portRig struct {
	b      *bridge.Bridge
	opened int
}

func newPortRig(t *testing.T) *portRig {
	t.Helper()
	r := &portRig{}
	b, err := bridge.New(emptySnapshotter, mdns.NewNoop(), bridge.Config{
		OpenListener: func() (*udp.Listener, error) {
			r.opened++
			return udp.New(udp.Config{LocalAddr: "127.0.0.1:0"})
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(b); err != nil {
		t.Fatal(err)
	}
	r.b = b
	t.Cleanup(func() { _ = b.Stop(context.Background()) })
	return r
}

// refused asserts that Start failed with want (and ErrPortMissing) and
// left no socket bound and no topology installed.
func (r *portRig) refused(t *testing.T, want error) {
	t.Helper()
	err := r.b.Start(t.Context())
	if !errors.Is(err, want) || !errors.Is(err, bridge.ErrPortMissing) {
		t.Fatalf("Start = %v, want %v (an ErrPortMissing)", err, want)
	}
	if r.opened != 0 {
		t.Fatalf("Start opened %d listener(s) before it refused", r.opened)
	}
	if r.b.LocalAddr() != "" || r.b.Topology() != nil {
		t.Fatalf("a refused Start left a listener (%q) or a topology behind", r.b.LocalAddr())
	}
}

// TestStartRefusesAMissingRequiredPort pins the required ports of
// Bridge.Start: without any one of them Start fails with that port's error,
// before it binds a socket; with all of them it starts. The PASE provider
// is not one of them — a commissioned node starts without it.
func TestStartRefusesAMissingRequiredPort(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		detach func(b *bridge.Bridge)
		want   error
	}{
		{"ACLLister", func(b *bridge.Bridge) { b.AttachACLLister(nil) }, bridge.ErrACLListerMissing},
		{"SessionLookup", func(b *bridge.Bridge) { b.AttachSessionLookup(nil) }, bridge.ErrSessionLookupMissing},
		{"SessionRegistry", func(b *bridge.Bridge) { b.AttachSessionRegistry(nil) }, bridge.ErrSessionRegistryMissing},
		{"AckTracker", func(b *bridge.Bridge) { b.AttachAckTracker(nil) }, bridge.ErrAckTrackerMissing},
		{"SubscriptionManager", func(b *bridge.Bridge) { b.AttachSubscriptionManager(nil) }, bridge.ErrSubscriptionManagerMissing},
		{"CaseHandlerProvider", func(b *bridge.Bridge) { b.AttachCaseHandlerProvider(nil) }, bridge.ErrCaseHandlerProviderMissing},
	}
	for _, c := range cases {
		t.Run("without "+c.name, func(t *testing.T) {
			t.Parallel()
			r := newPortRig(t)
			c.detach(r.b)
			r.refused(t, c.want)
		})
	}

	t.Run("without all of them, every one is named", func(t *testing.T) {
		t.Parallel()
		r := newPortRig(t)
		for _, c := range cases {
			c.detach(r.b)
		}
		err := r.b.Start(t.Context())
		for _, c := range cases {
			if !errors.Is(err, c.want) {
				t.Errorf("Start = %v, lacks %v", err, c.want)
			}
		}
	})

	t.Run("with all of them, and no PASE provider", func(t *testing.T) {
		t.Parallel()
		r := newPortRig(t)
		if err := r.b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if r.opened != 1 {
			t.Fatalf("listener opened %d times, want 1", r.opened)
		}
	})
}

// TestStartRequiresTheSessionSubjectResolver pins decision A55: the
// session lookup must resolve a CASE session's peer subject. Start refuses
// a lookup that cannot — an OperationalSessionLookup without
// WithSubjectResolver, a lookup without SubjectFor — with
// ErrSessionSubjectResolverMissing, before it binds a socket; the
// helper's lookup resolves it, and a CASE read on it is served.
func TestStartRequiresTheSessionSubjectResolver(t *testing.T) {
	t.Parallel()
	for name, lookup := range map[string]bridge.SessionLookup{
		"an adapter without WithSubjectResolver": bridge.NewOperationalSessionLookup(func(datatype.SessionID) (*channel.Session, bool) { return nil, false }),
		"a lookup without SubjectFor":            lookupOnly{},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPortRig(t)
			if err := r.b.AttachSessionLookup(lookup); err != nil {
				t.Fatal(err)
			}
			r.refused(t, bridge.ErrSessionSubjectResolverMissing)
		})
	}

	t.Run("the helper's lookup, a CASE read served", func(t *testing.T) {
		t.Parallel()
		b, err := bridge.New(emptySnapshotter, mdns.NewNoop(), bridge.Config{Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ports, err := bridgetest.AttachRequiredPortsUnenforcedACL(b)
		if err != nil {
			t.Fatal(err)
		}
		gc, _ := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{LocationCapability: core.RegulatoryIndoor, FailSafeMaxSeconds: 600})
		if err := b.AttachRootClusters([]contract.ClusterServer{gc}); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })
		e, err := ports.Sessions.OpenFromSigma(1, 0x10, 0x20, sigma.SessionKeys{})
		if err != nil {
			t.Fatal(err)
		}
		subject := bridge.SessionSubject(b, e.SessionID)
		if subject.AuthMode != contract.AuthModeCASE || subject.Fabric != 1 || subject.NodeID != 0x20 {
			t.Fatalf("subject = %+v, want CASE on fabric 1 for node 0x20", subject)
		}
		// GeneralCommissioning's Breadcrumb on the root endpoint.
		path := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x0030, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		resp := im.HandleReadRequest(context.Background(), b.Dispatcher(), subject, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{path}})
		if len(resp.Reports) != 1 || resp.Reports[0].IsStatus {
			t.Fatalf("reports %+v, want Breadcrumb's value", resp.Reports)
		}
	})
}

// lookupOnly is a session lookup with no capability beyond Lookup.
type lookupOnly struct{}

func (lookupOnly) Lookup(datatype.SessionID) (*channel.Session, bool) { return nil, false }

// paseWithoutFabric resolves one session as PASE and resolves no fabric:
// a lookup without a SessionFabricResolver.
type paseWithoutFabric struct{ id datatype.SessionID }

func (paseWithoutFabric) Lookup(datatype.SessionID) (*channel.Session, bool) { return nil, false }

func (l paseWithoutFabric) IsPASE(id datatype.SessionID) (pase, ok bool) {
	return id == l.id, id == l.id
}

func (paseWithoutFabric) SubjectFor(datatype.SessionID) (datatype.NodeID, []uint32, bool) {
	return 0, nil, false
}

// TestStartRequiresTheSessionFabricAndPASEResolvers pins finding A-1 of
// the PR 2 review: the session lookup must resolve a session's fabric and
// say whether it is PASE, as it must resolve the subject. Start refuses a
// lookup that cannot — an OperationalSessionLookup without
// WithFabricResolver or WithPASEResolver, a lookup without FabricFor or
// IsPASE — with ErrSessionFabricResolverMissing and
// ErrSessionPASEResolverMissing, each an ErrPortMissing, before it binds a
// socket.
func TestStartRequiresTheSessionFabricAndPASEResolvers(t *testing.T) {
	t.Parallel()
	get := func(datatype.SessionID) (*channel.Session, bool) { return nil, false }
	subject := func(datatype.SessionID) (datatype.NodeID, []uint32, bool) { return 0, nil, false }
	fabric := func(datatype.SessionID) (datatype.FabricIndex, bool) { return 0, false }
	pase := func(datatype.SessionID) (bool, bool) { return false, false }
	for _, c := range []struct {
		name    string
		lookup  bridge.SessionLookup
		want    []error
		notWant []error
	}{
		{
			"an adapter with the subject resolver alone",
			bridge.NewOperationalSessionLookup(get).WithSubjectResolver(subject),
			[]error{bridge.ErrSessionFabricResolverMissing, bridge.ErrSessionPASEResolverMissing},
			[]error{bridge.ErrSessionSubjectResolverMissing},
		},
		{
			"an adapter without WithPASEResolver",
			bridge.NewOperationalSessionLookup(get).WithSubjectResolver(subject).WithFabricResolver(fabric),
			[]error{bridge.ErrSessionPASEResolverMissing},
			[]error{bridge.ErrSessionFabricResolverMissing, bridge.ErrSessionSubjectResolverMissing},
		},
		{
			"an adapter without WithFabricResolver",
			bridge.NewOperationalSessionLookup(get).WithSubjectResolver(subject).WithPASEResolver(pase),
			[]error{bridge.ErrSessionFabricResolverMissing},
			[]error{bridge.ErrSessionPASEResolverMissing, bridge.ErrSessionSubjectResolverMissing},
		},
		{
			"a lookup without FabricFor",
			paseWithoutFabric{},
			[]error{bridge.ErrSessionFabricResolverMissing},
			[]error{bridge.ErrSessionPASEResolverMissing, bridge.ErrSessionSubjectResolverMissing},
		},
		{
			"a lookup with no resolver",
			lookupOnly{},
			[]error{bridge.ErrSessionFabricResolverMissing, bridge.ErrSessionSubjectResolverMissing, bridge.ErrSessionPASEResolverMissing},
			nil,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newPortRig(t)
			if err := r.b.AttachSessionLookup(c.lookup); err != nil {
				t.Fatal(err)
			}
			r.refused(t, c.want[0])
			err := r.b.Start(t.Context())
			for _, w := range c.want {
				if !errors.Is(err, w) {
					t.Errorf("Start = %v, lacks %v", err, w)
				}
			}
			for _, w := range c.notWant {
				if errors.Is(err, w) {
					t.Errorf("Start = %v, names %v, which the lookup has", err, w)
				}
			}
		})
	}
}

// TestSessionSubjectRefusesAnUnresolvableFabric pins the other half of
// A-1: a session whose fabric the lookup cannot resolve has no subject,
// PASE or not — not a PASE subject on FabricIndexUnresolvable, which the
// fail-safe would take as its owner and every fabric-scoped server as a
// fabric.
func TestSessionSubjectRefusesAnUnresolvableFabric(t *testing.T) {
	t.Parallel()
	b, err := bridge.New(emptySnapshotter, mdns.NewNoop(), bridge.Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const id datatype.SessionID = 0x0A0A
	if err := b.AttachSessionLookup(paseWithoutFabric{id: id}); err != nil {
		t.Fatal(err)
	}
	if s := bridge.SessionSubject(b, id); s.AuthMode != contract.AuthModeNone || s.Fabric != 0 {
		t.Fatalf("subject of a PASE session with no resolvable fabric = %+v, want the zero subject", s)
	}
}

// paseUnknownToFabric resolves one session as PASE and has a fabric
// resolver that does not know it: FabricFor answers (0, false), as a host
// lookup whose two resolvers disagree would.
type paseUnknownToFabric struct{ paseWithoutFabric }

func (paseUnknownToFabric) FabricFor(datatype.SessionID) (datatype.FabricIndex, bool) {
	return 0, false
}

// TestSessionSubjectRefusesAFabricTheResolverDoesNotKnow pins the low of
// the F1 read (notes/review/fact-f1-f3.md §2): a PASE session whose wired
// fabric resolver does not know it has no subject — its fabric is
// FabricIndexUnresolvable, not the 0 of a PASE session before AddNOC.
func TestSessionSubjectRefusesAFabricTheResolverDoesNotKnow(t *testing.T) {
	t.Parallel()
	b, err := bridge.New(emptySnapshotter, mdns.NewNoop(), bridge.Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const id datatype.SessionID = 0x0B0B
	if err := b.AttachSessionLookup(paseUnknownToFabric{paseWithoutFabric{id: id}}); err != nil {
		t.Fatal(err)
	}
	if s := bridge.SessionSubject(b, id); s.AuthMode != contract.AuthModeNone || s.Fabric != 0 {
		t.Fatalf("subject of a PASE session its fabric resolver does not know = %+v, want the zero subject", s)
	}
}

// TestStartRequiresGroupMessagingWithAGroupsServer pins the conditional
// port: once the assembled topology serves a Groups cluster, Start
// requires group messaging, before it binds a socket; attached, it starts.
func TestStartRequiresGroupMessagingWithAGroupsServer(t *testing.T) {
	t.Parallel()
	withGroups := func(t *testing.T) (*portRig, *groups.Manager) {
		t.Helper()
		mgr, err := groups.NewManager(memstore.New(), nil)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := core.NewGroups(core.GroupsConfig{Endpoint: 0, Manager: mgr})
		if err != nil {
			t.Fatal(err)
		}
		r := newPortRig(t)
		if err := r.b.AttachRootClusters([]contract.ClusterServer{srv}); err != nil {
			t.Fatal(err)
		}
		return r, mgr
	}

	t.Run("refused without it", func(t *testing.T) {
		t.Parallel()
		r, _ := withGroups(t)
		r.refused(t, bridge.ErrGroupMessagingMissing)
	})
	t.Run("started with it", func(t *testing.T) {
		t.Parallel()
		r, mgr := withGroups(t)
		r.b.AttachGroupMessaging(mgr)
		if err := r.b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
	})
	t.Run("a Reassemble that brings the first one is refused without it", func(t *testing.T) {
		t.Parallel()
		mgr, err := groups.NewManager(memstore.New(), nil)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := core.NewGroups(core.GroupsConfig{Endpoint: 0, Manager: mgr})
		if err != nil {
			t.Fatal(err)
		}
		r := newPortRig(t)
		if err := r.b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		served := r.b.Topology()
		if err := r.b.AttachRootClusters([]contract.ClusterServer{srv}); err != nil {
			t.Fatal(err)
		}
		err = r.b.Reassemble(t.Context())
		if !errors.Is(err, bridge.ErrGroupMessagingMissing) || !errors.Is(err, bridge.ErrPortMissing) {
			t.Fatalf("Reassemble = %v, want ErrGroupMessagingMissing (an ErrPortMissing)", err)
		}
		if r.b.Topology() != served {
			t.Fatal("the refused Reassemble swapped its topology in")
		}
		r.b.AttachGroupMessaging(mgr)
		if err := r.b.Reassemble(t.Context()); err != nil {
			t.Fatalf("Reassemble with group messaging: %v", err)
		}
		if r.b.Topology() == served {
			t.Fatal("the Reassemble with group messaging swapped nothing in")
		}
	})
	t.Run("not required without a Groups server", func(t *testing.T) {
		t.Parallel()
		r := newPortRig(t)
		if err := r.b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
	})
}

// TestARefusedStartLeavesThePortsAttachable pins that a Start refused for
// a missing port does not fix the ports: the host attaches what was
// missing and starts.
func TestARefusedStartLeavesThePortsAttachable(t *testing.T) {
	t.Parallel()
	r := newPortRig(t)
	if err := r.b.AttachACLLister(nil); err != nil {
		t.Fatal(err)
	}
	r.refused(t, bridge.ErrACLListerMissing)
	if err := r.b.AttachACLLister(endpoint.UnenforcedACL{}); err != nil {
		t.Fatalf("attach after a refused Start: %v", err)
	}
	if err := r.b.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.b.AttachACLLister(endpoint.UnenforcedACL{}); !errors.Is(err, bridge.ErrRequiredPortFixed) {
		t.Fatalf("attach after Start = %v, want ErrRequiredPortFixed", err)
	}
}

// TestCommissioningWindowIsFixedFromStart (Fable W6 H2): the commissioning
// window is optional, but from Start on it is fixed as a required port
// is — neither detached nor replaced — so GeneralCommissioning's CASE-steal
// guard, the end of the window after CommissioningComplete and the
// attempt count keep reading the window the node wired.
func TestCommissioningWindowIsFixedFromStart(t *testing.T) {
	t.Parallel()
	r := newPortRig(t)
	w := bridge.NewCommissioningWindow(bridge.CommissioningWindowConfig{})
	if err := r.b.AttachCommissioningWindow(w); err != nil {
		t.Fatalf("attach before Start: %v", err)
	}
	if err := r.b.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	for _, other := range []*bridge.CommissioningWindow{nil, bridge.NewCommissioningWindow(bridge.CommissioningWindowConfig{})} {
		if err := r.b.AttachCommissioningWindow(other); !errors.Is(err, bridge.ErrRequiredPortFixed) {
			t.Fatalf("attach %p after Start = %v, want ErrRequiredPortFixed", other, err)
		}
	}
	if got := r.b.CommissioningWindow(); got != w {
		t.Fatalf("window after the refused attaches = %p, want the one attached before Start %p", got, w)
	}
}

// TestStartRefusesARootGeneralCommissioningTheSnapshotPublished pins
// finding A-3 of the PR 2 review: a GeneralCommissioning server the
// snapshot puts on the root, not AttachRootClusters, holds no
// commissioning-sessions port of the bridge — its fail-safe would close no
// PASE session — and Start refuses the topology with
// ErrRootGeneralCommissioningUnattached, an ErrPortMissing, before it binds
// a socket. The same server attached through AttachRootClusters starts.
func TestStartRefusesARootGeneralCommissioningTheSnapshotPublished(t *testing.T) {
	t.Parallel()
	for _, attach := range []bool{false, true} {
		name := "published by the snapshot"
		if attach {
			name = "attached through AttachRootClusters"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gc, _ := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{LocationCapability: core.RegulatoryIndoor, FailSafeMaxSeconds: 600})
			opened := 0
			snap := func(ctx context.Context) (*endpoint.Topology, error) {
				topo, err := emptySnapshotter(ctx)
				if err != nil {
					return nil, err
				}
				if !attach {
					topo.FindByID(0).PublishClusterServers([]contract.ClusterServer{gc})
				}
				return topo, nil
			}
			b, err := bridge.New(snap, mdns.NewNoop(), bridge.Config{
				OpenListener: func() (*udp.Listener, error) {
					opened++
					return udp.New(udp.Config{LocalAddr: "127.0.0.1:0"})
				},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.Stop(context.Background()) })
			if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(b); err != nil {
				t.Fatal(err)
			}
			if attach {
				if err := b.AttachRootClusters([]contract.ClusterServer{gc}); err != nil {
					t.Fatal(err)
				}
			}
			err = b.Start(t.Context())
			if attach {
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				return
			}
			if !errors.Is(err, bridge.ErrRootGeneralCommissioningUnattached) || !errors.Is(err, bridge.ErrPortMissing) {
				t.Fatalf("Start = %v, want ErrRootGeneralCommissioningUnattached (an ErrPortMissing)", err)
			}
			if opened != 0 {
				t.Fatalf("Start opened %d listener(s) before it refused", opened)
			}
		})
	}
}
