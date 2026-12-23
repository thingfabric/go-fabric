// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/internal/failsafetest"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/mrp"
)

const (
	hostPasscode   = uint32(20202021)
	hostIterations = 1000
)

var hostSalt = []byte("SPAKE2P Key Salt")

// hostRig is a bridge a host wired without the node facade, from the
// list in bridge/bridge.go's package doc: ACL lister, session lookup and
// registry (a secure/operational Manager), ACK tracker, a per-exchange
// PASE acceptor, and the root's GeneralCommissioning on a fake clock. The
// PASE acceptor's established-session callback installs the session and
// arms the fail-safe for it, as the node facade's does
// (node/security.go buildPaseAdapterFromContext).
type hostRig struct {
	b        *bridge.Bridge
	sessions *operational.Manager
	gc       *core.GeneralCommissioning
	fs       *core.FailSafeControl
	clk      *clocktest.Fake
	closed   chan uint16
}

func newHostRig(t *testing.T, configure ...func(b *bridge.Bridge, sessions *operational.Manager)) *hostRig {
	t.Helper()
	r := &hostRig{clk: clocktest.New(time.Unix(1_700_000_000, 0))}
	b, err := bridge.New(bridge.NewEmptySnapshotter(), mdns.NewNoop(), bridge.Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.b = b
	r.sessions = operational.NewManager()
	gc, gcRole := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{
		LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, FailSafeExpiryLengthSeconds: 600, Clock: r.clk,
	})
	r.gc = gc
	r.fs = gcRole.Control()

	b.AttachACLLister(endpoint.UnenforcedACL{})
	sessions := r.sessions
	lookup, err := bridge.NewOperationalSessionLookup(func(id datatype.SessionID) (*channel.Session, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil {
			return nil, false
		}
		return e.Session(), true
	}, func(id datatype.SessionID) (bridge.SessionDescriptor, bool) {
		e, err := sessions.Get(id)
		if err != nil || e == nil || e.Session() == nil {
			return bridge.SessionDescriptor{}, false
		}
		mode := datatype.AuthModeCASE
		if e.IsPASE() {
			mode = datatype.AuthModePASE
		}
		return bridge.SessionDescriptor{
			AuthMode:    mode,
			Fabric:      e.FabricIndex(),
			PeerNodeID:  e.Session().PeerNodeID(),
			PeerCATs:    e.Session().PeerCATs(),
			LocalNodeID: e.Session().LocalNodeID(),
		}, true
	}, bridge.SessionResolvers{})
	if err != nil {
		t.Fatal(err)
	}
	b.AttachSessionLookup(lookup)
	b.AttachAckTracker(mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay))
	// The subscription manager, whose sessions' subscriptions end with the
	// session: registered before the attach, its observer runs before the
	// bridge's (node/security.go wires the same order).
	subs := subscription.NewManager(subscription.Config{Clock: r.clk}, nil)
	b.AttachSubscriptionManager(subs)
	sessions.OnSessionClose(subs.CloseSession)
	r.closed = make(chan uint16, 16)
	b.AttachSessionRegistry(signallingRegistry{Manager: sessions, closed: r.closed})
	// A CASE provider refusing every handshake until a test configures one
	// that answers (a nil factory resolves no handler).
	b.AttachCaseHandlerProvider(bridge.NewPerExchangeCaseProvider(nil))
	if err := b.AttachRootClusters([]contract.ClusterServer{gc}); err != nil {
		t.Fatal(err)
	}

	vc, err := spake2.NewVerifierContext(hostPasscode, hostSalt, hostIterations)
	if err != nil {
		t.Fatal(err)
	}
	life := t.Context()
	provider := bridge.NewPerExchangePaseProvider(func() *bridge.PaseAdapter {
		stake, err := sessions.AllocateStake()
		if err != nil {
			t.Errorf("allocate a PASE session id: %v", err)
			return nil
		}
		install := func(est bridge.PaseEstablished) error {
			defer clear(est.SharedSecret)
			e, err := sessions.OpenFromPase(stake, operational.PASESession{PeerSessionID: est.PeerSessionID, SharedSecret: est.SharedSecret, PeerParameters: est.PeerParameters})
			if err != nil {
				sessions.ReleaseStake(stake)
				return err
			}
			// The bridge closes the PASE sessions when this fail-safe
			// expires.
			if err := gcRole.Control().ArmOnPaseSession(life, stake.ID); err != nil {
				_ = sessions.Close(e.SessionID())
				return err
			}
			return nil
		}
		return bridge.NewPaseAdapter(bridge.PaseConfig{
			Verifier: func(transcript []byte) *spake2.Verifier {
				return spake2.NewVerifier(vc, nil, nil, transcript)
			},
			Iterations: hostIterations, Salt: hostSalt, SessionID: stake.ID,
			OnEstablished: install,
			OnUnfinished:  func(datatype.SessionID) { sessions.ReleaseStake(stake) },
		})
	})
	b.AttachPaseHandlerProvider(provider.Resolve)
	for _, fn := range configure {
		fn(b, sessions)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		_ = b.Stop(stopCtx)
	})
	return r
}

func (r *hostRig) commissioner(t *testing.T, fabricID datatype.FabricID) *bridgetest.Commissioner {
	t.Helper()
	return bridgetest.Dial(t, r.b.LocalAddr(), bridgetest.Options{
		Passcode: hostPasscode, FabricID: fabricID, NodeID: 0x1234,
	})
}

// signallingRegistry is the rig's session registry: the
// operational.Manager, every method of it promoted, whose Close also
// names the closed session on closed (without blocking: a full channel
// drops it) — the event the test waits on instead of polling the
// Manager. The rig stays on a kernel socket: bridgetest.Dial reaches the
// bridge over one (#654, decision 6).
type signallingRegistry struct {
	*operational.Manager
	closed chan uint16
}

func (r signallingRegistry) Close(sessionID datatype.SessionID) error {
	err := r.Manager.Close(sessionID)
	select {
	case r.closed <- uint16(sessionID):
	default:
	}
	return err
}

// paseSessions counts the registry's PASE sessions.
func (r *hostRig) paseSessions() (n int) {
	for _, s := range r.sessions.Sessions() {
		if s.IsPASE {
			n++
		}
	}
	return n
}

// awaitPASEClosed waits until the registry holds no PASE session, woken
// by each session the bridge closes; ctx bounds the wait.
func (r *hostRig) awaitPASEClosed(ctx context.Context, t *testing.T, what string) {
	t.Helper()
	for r.paseSessions() != 0 {
		select {
		case <-r.closed:
		case <-ctx.Done():
			t.Fatalf("%s: %v", what, ctx.Err())
		}
	}
}

// TestHostWithoutTheFacadeBoundsAPASESession: a host that wires the bridge
// itself, with the ports bridge/bridge.go's package doc lists and no node
// facade, gets the PASE session's bounds from the bridge: while a PASE
// session is established no second PASE is accepted (the registry lists
// it, Manager.Sessions), and when the session's fail-safe expires
// the bridge closes it (AttachRootClusters wires the expiry, the registry
// names the session) and accepts a new PASE again (TM R2.1 rest).
func TestHostWithoutTheFacadeBoundsAPASESession(t *testing.T) {
	t.Parallel()
	r := newHostRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	first, err := r.commissioner(t, 1).PASE(ctx)
	if err != nil {
		t.Fatalf("PASE: %v", err)
	}
	if n := r.paseSessions(); n != 1 {
		t.Fatalf("%d PASE sessions after the handshake, want one", n)
	}
	if !r.gc.FailSafeArmed() {
		t.Fatal("no fail-safe armed for the PASE session")
	}
	breadcrumb := im.ConcreteAttributePath{Endpoint: 0, Cluster: 0x0030, Attribute: 0x0000}
	if _, err := first.Read(ctx, breadcrumb); err != nil {
		t.Fatalf("read over the PASE session: %v", err)
	}

	// A second commissioner while the session exists: ignored, its
	// handshake runs out.
	short, cancelShort := context.WithTimeout(ctx, 3*time.Second)
	_, err = r.commissioner(t, 2).PASE(short)
	cancelShort()
	if err == nil {
		t.Fatal("a second PASE was accepted while a PASE session existed")
	}

	// The fail-safe expires: the bridge closes the PASE session.
	r.clk.Advance(time.Duration(core.PaseSessionAutoArmSeconds+1) * time.Second)
	r.awaitPASEClosed(ctx, t, "the bridge to close the PASE session at the fail-safe's expiry")
	late, cancelLate := context.WithTimeout(ctx, 2*time.Second)
	_, err = first.Read(late, breadcrumb)
	cancelLate()
	if err == nil {
		t.Fatal("the PASE session answered after its fail-safe expired")
	}

	// And accepts a new PASE.
	if _, err := r.commissioner(t, 3).PASE(ctx); err != nil {
		t.Fatalf("PASE after the first session closed: %v", err)
	}
}

// caseHost is the CASE responder a host wires on the bridge and a
// secure/operational Manager without the node facade, from public API
// only: each handshake's adapter installs its session under a stake
// establishing (Manager.OpenEstablishing) and completes or closes it when
// the adapter reports the handshake's outcome
// (CaseConfig.OnCompletion).
type caseHost struct {
	mu      sync.Mutex
	entries map[datatype.SessionID]*operational.Entry
	// listedAtCompletion records, per reported session, whether the
	// listing held it when the report came, before the completion.
	listedAtCompletion map[datatype.SessionID]bool
	reports            []bool
	// reported receives once per report, after the hook completed or
	// closed the session, so a test waits for it instead of the clock.
	reported chan struct{}
}

func listedIn(sessions *operational.Manager, id datatype.SessionID) bool {
	return slices.ContainsFunc(sessions.Sessions(), func(i operational.SessionInfo) bool { return i.SessionID == id })
}

func (h *caseHost) wire(resolver sigma.IdentityResolver) func(*bridge.Bridge, *operational.Manager) {
	return func(b *bridge.Bridge, sessions *operational.Manager) {
		provider := bridge.NewPerExchangeCaseProvider(func() *bridge.CaseAdapter {
			stake, err := sessions.AllocateStake()
			if err != nil {
				return nil
			}
			cfg := bridge.CaseConfig{
				Responder:    sigma.ResponderConfig{SessionID: stake.ID, Resolver: resolver},
				OnUnfinished: func(datatype.SessionID) { sessions.ReleaseStake(stake) },
			}
			cfg.OnCompletion = func(id datatype.SessionID, completed bool) bool {
				defer func() {
					select {
					case h.reported <- struct{}{}:
					default:
					}
				}()
				h.mu.Lock()
				e := h.entries[id]
				delete(h.entries, id)
				h.listedAtCompletion[id] = listedIn(sessions, id)
				h.reports = append(h.reports, completed)
				h.mu.Unlock()
				if e == nil {
					return completed
				}
				if !completed {
					sessions.CloseEntry(e)
					return false
				}
				return sessions.CompleteEstablishment(e)
			}
			cfg.OnEstablished = func(est sigma.Established) error {
				e, err := sessions.OpenEstablishing(stake, operational.CASESession{FabricIndex: est.FabricIndex, LocalNodeID: est.LocalNodeID, PeerNodeID: est.PeerNodeID, PeerSessionID: est.PeerSessionID, PeerCATs: est.PeerCATs, Keys: est.Keys})
				if err != nil {
					return err
				}
				h.mu.Lock()
				h.entries[e.SessionID()] = e
				h.mu.Unlock()
				return nil
			}
			return bridge.NewCaseAdapter(cfg)
		})
		b.AttachCaseHandlerProvider(provider)
	}
}

// TestHostWithoutTheFacadeAnswersCASEEstablishing: a host on bridge and
// secure/operational alone builds the CASE responder the node facade
// builds — the session is installed establishing, kept out of the listing
// until the bridge reports the handshake completed at the Success's first
// transmission, then established and listed (matter.js
// CaseServer.ts:314-331; NodeSession.ts:216-217). Before
// Manager.OpenEstablishing and CaseConfig.OnCompletion
// were public, only node could.
func TestHostWithoutTheFacadeAnswersCASEEstablishing(t *testing.T) {
	t.Parallel()
	h := &caseHost{entries: map[datatype.SessionID]*operational.Entry{}, listedAtCompletion: map[datatype.SessionID]bool{}, reported: make(chan struct{}, 8)}
	resolver := lateResolver{c: new(atomic.Pointer[bridgetest.Commissioner])}
	r := newHostRig(t, h.wire(resolver))
	c := r.commissioner(t, 1)
	resolver.c.Store(c)
	// The device's identity on the commissioner's fabric: the responder
	// resolves Sigma1's destination to it.
	c.ControllerIdentity(0x1234)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := c.CASE(ctx); err != nil {
		t.Fatalf("CASE: %v", err)
	}
	// The bridge reports the completion once the Success's send returned
	// (bridge/securechannel.go, after sendHandshakeReplyReliable), and the
	// initiator may have received that Success and returned from CASE
	// before then: wait for the report rather than read it at once.
	select {
	case <-h.reported:
	case <-ctx.Done():
		t.Fatalf("no completion report: %v", ctx.Err())
	}
	h.mu.Lock()
	reports := slices.Clone(h.reports)
	listed := maps.Clone(h.listedAtCompletion)
	h.mu.Unlock()
	if len(reports) != 1 || !reports[0] || len(listed) != 1 {
		t.Fatalf("completion reports %v for %v, want one, completed", reports, listed)
	}
	for id, was := range listed {
		if was {
			t.Fatalf("session %#x was listed before its completion", id)
		}
		if !listedIn(r.sessions, id) {
			t.Fatalf("session %#x is not listed after its completion", id)
		}
	}
}

// lateResolver resolves through the commissioner, which exists only once
// the bridge listens.
type lateResolver struct {
	c *atomic.Pointer[bridgetest.Commissioner]
}

func (r lateResolver) ResolveSigma1Destination(dest [32]byte, random [sigma.RandomSize]byte) (*sigma.Identity, sigma.PeerVerifier, bool) {
	c := r.c.Load()
	if c == nil {
		return nil, nil, false
	}
	return c.ResolveSigma1Destination(dest, random)
}

func (r lateResolver) ResolveFabricIndex(index datatype.FabricIndex) (*sigma.Identity, sigma.PeerVerifier, bool) {
	c := r.c.Load()
	if c == nil {
		return nil, nil, false
	}
	return c.ResolveFabricIndex(index)
}

func (lateResolver) CommitResolution() {}
