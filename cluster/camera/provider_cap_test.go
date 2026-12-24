// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package camera_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// The session bounds of a WebRtcTransportProvider (issue #590):
// ProviderConfig.MaxSessions bounds the provider's sessions, as the
// delegate of connectedhomeip's camera app does
// (kMaxConcurrentWebRTCSessions, webrtc-provider-manager.cpp:39 at
// 043d5633; compared for either command, webrtc-provider-manager.cpp:306-322
// and webrtc-provider-manager.cpp:516-521, the End in
// OnDeviceConnected webrtc-provider-manager.cpp:1098-1101);
// ProviderConfig.MaxSessionsPerFabric is this module's own bound per
// fabric.

// endOutOfResources is WebRTCEndReasonEnum OutOfResources
// (parity/schema.json, WebRTCEndReasonEnum id 8).
const endOutOfResources = uint8(wrdef.WebRTCEndReasonOutOfResources)

// endCall is one End the provider sent a requestor.
type endCall struct {
	fabric   datatype.FabricIndex
	node     datatype.NodeID
	endpoint datatype.EndpointNumber
	command  datatype.CommandID
	req      wrdef.EndRequest
}

// endPeers is a PeerConnector that hands every Invoke to calls; while gate
// is non-nil each Invoke waits for it to be closed, and with untilDone
// each Invoke waits for its context to end and hands nothing.
type endPeers struct {
	calls     chan endCall
	gate      chan struct{}
	untilDone bool
}

func newEndPeers() *endPeers { return &endPeers{calls: make(chan endCall, 64)} }

func (e *endPeers) ConnectPeer(_ context.Context, fabric datatype.FabricIndex, node datatype.NodeID) (camera.PeerSession, error) {
	return endPeerSession{e: e, fabric: fabric, node: node}, nil
}

type endPeerSession struct {
	e      *endPeers
	fabric datatype.FabricIndex
	node   datatype.NodeID
}

func (s endPeerSession) Invoke(ctx context.Context, endpoint datatype.EndpointNumber, _ datatype.ClusterID, command datatype.CommandID, fields spec.Encodable) (*spec.Node, error) {
	if s.e.untilDone {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.e.gate != nil {
		<-s.e.gate
	}
	req, _ := fields.(wrdef.EndRequest)
	s.e.calls <- endCall{fabric: s.fabric, node: s.node, endpoint: endpoint, command: command, req: req}
	return nil, nil
}

// capProvider is a provider with the bounds and an endPeers attached.
func capProvider(t *testing.T, maxSessions, perFabric int) (*camera.Provider, *mockProvider, *endPeers) {
	t.Helper()
	p, m := newProvider(t, cameraStreams(), func(c *camera.ProviderConfig) {
		c.MaxSessions, c.MaxSessionsPerFabric = maxSessions, perFabric
	})
	peers := newEndPeers()
	p.AttachPeerConnector(peers)
	return p, m, peers
}

// newSessionOffer is a ProvideOffer of a new LiveView session from
// endpoint 1.
func newSessionOffer() wpdef.ProvideOfferRequest {
	u, ep := wpdef.StreamUsageLiveView, datatype.EndpointNumber(1)
	return wpdef.ProvideOfferRequest{WebRtcSessionId: spec.NullOf[uint16](), Sdp: "v=0", StreamUsage: &u, OriginatingEndpointId: &ep, VideoStreamId: nnull()}
}

func provideNew(ctx context.Context, t *testing.T, p *camera.Provider) (uint16, error) {
	t.Helper()
	resp, err := p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newSessionOffer())
	if err != nil {
		return 0, err
	}
	return resp.(wpdef.ProvideOfferResponse).WebRtcSessionId, nil
}

func solicitNew(ctx context.Context, t *testing.T, p *camera.Provider, endpoint datatype.EndpointNumber) (wpdef.SolicitOfferResponse, error) {
	t.Helper()
	resp, err := p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageLiveView, func(r *wpdef.SolicitOfferRequest) { r.OriginatingEndpointId = endpoint }))
	if err != nil {
		return wpdef.SolicitOfferResponse{}, err
	}
	return resp.(wpdef.SolicitOfferResponse), nil
}

func (m *mockProvider) offerCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.offers)
}

func sessionIDs(p *camera.Provider) []uint16 {
	sessions := p.Sessions()
	ids := make([]uint16, 0, len(sessions))
	for _, s := range sessions {
		ids = append(ids, s.Id)
	}
	return ids
}

func sameIDs(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hostSession(id uint16, fabric datatype.FabricIndex) wpdef.WebRTCSessionStruct {
	return wpdef.WebRTCSessionStruct{Id: id, PeerNodeId: 0x99, FabricIndex: fabric, StreamUsage: wpdef.StreamUsageLiveView, VideoStreams: &[]uint16{1}}
}

// TestProviderMaxSessionsProvideOffer: n new sessions through both
// commands are accepted; ProvideOffer n+1 is RESOURCE_EXHAUSTED before the
// id and the port — the port is not asked, CurrentSessions and the next id
// stay. The camera app counts in the delegate (kMaxConcurrentWebRTCSessions,
// webrtc-provider-manager.cpp:516-521).
func TestProviderMaxSessionsProvideOffer(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, m, _ := capProvider(t, 3, 0)
	if _, err := solicitNew(ctx, t, p, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := provideNew(ctx, t, p); err != nil {
		t.Fatal(err)
	}
	if _, err := solicitNew(ctx, t, p, 1); err != nil {
		t.Fatal(err)
	}
	before, offers := sessionIDs(p), m.offerCount()
	_, err := provideNew(ctx, t, p)
	wantCode(t, "ProvideOffer over the bound", statusOf(err), contract.StatusResourceExhausted)
	if m.offerCount() != offers {
		t.Fatal("the port was asked for a session over the bound")
	}
	if got := sessionIDs(p); !sameIDs(got, before) {
		t.Fatalf("CurrentSessions %v, want %v", got, before)
	}
	// The refusal took no id: after one session ends, the next is 3.
	if _, err := p.MatterInvoke(ctx, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: 0, Reason: 2}); err != nil {
		t.Fatal(err)
	}
	if id, err := provideNew(ctx, t, p); err != nil || id != 3 {
		t.Fatalf("the offer after the refusal = id %d, %v; want id 3", id, err)
	}
}

// TestProviderMaxSessionsSolicitOffer: SolicitOffer over the bound is
// answered with a fresh id and no deferred offer; the port is not asked,
// CurrentSessions stays, and the requestor's End with OutOfResources
// reaches the invoker's node and fabric at its OriginatingEndpointID, after
// the response (kMaxConcurrentWebRTCSessions, webrtc-provider-manager.cpp:306-322,
// and OnDeviceConnected, webrtc-provider-manager.cpp:1098-1101).
func TestProviderMaxSessionsSolicitOffer(t *testing.T) {
	t.Parallel()
	p, m, peers := capProvider(t, 1, 0)
	ctx := peer(2, 0x77)
	if _, err := solicitNew(ctx, t, p, 1); err != nil {
		t.Fatal(err)
	}
	before, offers := sessionIDs(p), m.offerCount()

	after := &im.AfterResponse{}
	resp, err := solicitNew(im.WithAfterResponse(ctx, after), t, p, 4)
	if err != nil {
		t.Fatalf("SolicitOffer over the bound: %v; want a response", err)
	}
	if resp.WebRtcSessionId != 1 || resp.DeferredOffer {
		t.Fatalf("response %+v, want id 1 without a deferred offer", resp)
	}
	if m.offerCount() != offers {
		t.Fatal("the port was asked for a session over the bound")
	}
	if got := sessionIDs(p); !sameIDs(got, before) {
		t.Fatalf("CurrentSessions %v, want %v", got, before)
	}
	if len(peers.calls) != 0 {
		t.Fatal("the End went out before the response")
	}
	after.Run()
	c := <-peers.calls
	if c.fabric != 2 || c.node != 0x77 || c.endpoint != 4 || c.command != wrdef.CmdEnd ||
		c.req.WebRtcSessionId != 1 || c.req.Reason != endOutOfResources {
		t.Fatalf("End %+v", c)
	}
}

// TestProviderMaxSessionsSolicitOfferEndQueue: the Ends wait in a queue of
// at most the bound; with the queue full, and without a connector,
// SolicitOffer over the bound is RESOURCE_EXHAUSTED instead.
func TestProviderMaxSessionsSolicitOfferEndQueue(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, m, peers := capProvider(t, 1, 0)
	peers.gate = make(chan struct{})
	if _, err := solicitNew(ctx, t, p, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := solicitNew(ctx, t, p, 1); err != nil { // its End waits at the gate
		t.Fatal(err)
	}
	offers := m.offerCount()
	_, err := solicitNew(ctx, t, p, 1)
	wantCode(t, "SolicitOffer with the End queue full", statusOf(err), contract.StatusResourceExhausted)
	if m.offerCount() != offers {
		t.Fatal("the port was asked")
	}
	close(peers.gate)
	if c := <-peers.calls; c.req.WebRtcSessionId != 1 {
		t.Fatalf("End %+v", c)
	}

	q, _, _ := capProvider(t, 1, 0)
	q.AttachPeerConnector(nil)
	if _, err := solicitNew(ctx, t, q, 1); err != nil {
		t.Fatal(err)
	}
	_, err = solicitNew(ctx, t, q, 1)
	wantCode(t, "SolicitOffer without a connector", statusOf(err), contract.StatusResourceExhausted)
}

// TestProviderMaxSessionsReOffer: a re-offer of a held session is not a
// new session and passes at the bound.
func TestProviderMaxSessionsReOffer(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, _ := capProvider(t, 1, 0)
	id, err := provideNew(ctx, t, p)
	if err != nil {
		t.Fatal(err)
	}
	re := newSessionOffer()
	re.WebRtcSessionId, re.StreamUsage, re.OriginatingEndpointId, re.VideoStreamId = spec.ValueOf(id), nil, nil, nv(1)
	if _, err := p.MatterInvoke(ctx, wpdef.CmdProvideOffer, re); err != nil {
		t.Fatalf("re-offer at the bound: %v", err)
	}
}

// TestProviderMaxSessionsFreedSlot: each way a session leaves —
// EndSession, Provider.End, RemoveSession, the fabric's removal — lets a
// new one in.
func TestProviderMaxSessionsFreedSlot(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	ends := map[string]func(p *camera.Provider, id uint16) error{
		"EndSession": func(p *camera.Provider, id uint16) error {
			_, err := p.MatterInvoke(ctx, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: 2})
			return err
		},
		"End":              func(p *camera.Provider, id uint16) error { return p.End(context.Background(), id, 2) },
		"RemoveSession":    func(p *camera.Provider, id uint16) error { p.RemoveSession(context.Background(), id); return nil },
		"MatterDropFabric": func(p *camera.Provider, _ uint16) error { return p.MatterDropFabric(context.Background(), 1) },
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _, peers := capProvider(t, 1, 0)
			id, err := provideNew(ctx, t, p)
			if err != nil {
				t.Fatal(err)
			}
			_, err = provideNew(ctx, t, p)
			wantCode(t, "at the bound", statusOf(err), contract.StatusResourceExhausted)
			if err := end(p, id); err != nil {
				t.Fatal(err)
			}
			if name == "End" {
				<-peers.calls
			}
			if _, err := provideNew(ctx, t, p); err != nil {
				t.Fatalf("an offer after %s: %v", name, err)
			}
		})
	}
}

// TestProviderMaxSessionsInvalidRequestFirst: at the bound an invalid
// request answers its own status — the bound is checked after every
// validation, directly before the session id.
func TestProviderMaxSessionsInvalidRequestFirst(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, peers := capProvider(t, 1, 0)
	if _, err := provideNew(ctx, t, p); err != nil {
		t.Fatal(err)
	}
	bad := newSessionOffer()
	u := wpdef.StreamUsageEnum(9)
	bad.StreamUsage = &u
	_, err := p.MatterInvoke(ctx, wpdef.CmdProvideOffer, bad)
	wantCode(t, "unknown usage", statusOf(err), contract.StatusConstraintError)
	bad = newSessionOffer()
	bad.WebRtcSessionId = spec.ValueOf[uint16](7)
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, bad)
	wantCode(t, "unknown session", statusOf(err), contract.StatusNotFound)
	bad = newSessionOffer()
	a := wpdef.StreamUsageAnalysis
	bad.StreamUsage = &a
	_, err = p.MatterInvoke(ctx, wpdef.CmdProvideOffer, bad)
	wantCode(t, "usage not prioritised", statusOf(err), contract.StatusDynamicConstraintError)
	_, err = p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(wpdef.StreamUsageAnalysis))
	wantCode(t, "solicit usage not prioritised", statusOf(err), contract.StatusDynamicConstraintError)
	_, err = p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicit(4))
	wantCode(t, "solicit unknown usage", statusOf(err), contract.StatusConstraintError)
	if len(peers.calls) != 0 {
		t.Fatal("a refused request sent an End")
	}
}

// TestProviderMaxSessionsConcurrentOffers: of two offers at n-1 from two
// goroutines exactly one is accepted. Run with -race -count=20.
func TestProviderMaxSessionsConcurrentOffers(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, _ := capProvider(t, 2, 0)
	if _, err := provideNew(ctx, t, p); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { _, errs[i] = provideNew(ctx, t, p) })
	}
	wg.Wait()
	accepted, exhausted := 0, 0
	for _, err := range errs {
		switch statusOf(err) {
		case contract.StatusSuccess:
			accepted++
		case contract.StatusResourceExhausted:
			exhausted++
		default:
			t.Fatalf("offer: %v", err)
		}
	}
	if accepted != 1 || exhausted != 1 || len(p.Sessions()) != 2 {
		t.Fatalf("accepted %d, exhausted %d, %d sessions; want 1, 1, 2", accepted, exhausted, len(p.Sessions()))
	}
}

// TestProviderMaxSessionsHostRows: the host's rows count against the
// bound, and UpsertSession at the bound still stores.
func TestProviderMaxSessionsHostRows(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, _ := capProvider(t, 2, 0)
	for id := range uint16(2) {
		if err := p.UpsertSession(context.Background(), hostSession(100+id, 3)); err != nil {
			t.Fatal(err)
		}
	}
	_, err := provideNew(ctx, t, p)
	wantCode(t, "over host rows", statusOf(err), contract.StatusResourceExhausted)
	if err := p.UpsertSession(context.Background(), hostSession(200, 3)); err != nil || len(p.Sessions()) != 3 {
		t.Fatalf("UpsertSession at the bound = %v, %d sessions; want stored", err, len(p.Sessions()))
	}
}

// TestProviderMaxSessionsZero: with both bounds 0, twelve sessions are
// accepted; 0 is no bound.
func TestProviderMaxSessionsZero(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, _ := capProvider(t, 0, 0)
	for range 12 {
		if _, err := provideNew(ctx, t, p); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProviderMaxSessionsPerFabric: fabric A at its bound is refused while
// fabric B is accepted; the host's rows of A count for A; the whole
// provider's bound holds over both.
func TestProviderMaxSessionsPerFabric(t *testing.T) {
	t.Parallel()
	a, b := peer(1, 0x55), peer(2, 0x66)
	p, m, peers := capProvider(t, 0, 2)
	if err := p.UpsertSession(context.Background(), hostSession(100, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := provideNew(a, t, p); err != nil {
		t.Fatal(err)
	}
	offers := m.offerCount()
	_, err := provideNew(a, t, p)
	wantCode(t, "fabric A over its bound", statusOf(err), contract.StatusResourceExhausted)
	resp, err := solicitNew(a, t, p, 6)
	if err != nil || resp.DeferredOffer {
		t.Fatalf("fabric A's SolicitOffer over its bound = %+v, %v", resp, err)
	}
	if c := <-peers.calls; c.fabric != 1 || c.req.Reason != endOutOfResources || c.req.WebRtcSessionId != resp.WebRtcSessionId {
		t.Fatalf("End %+v", c)
	}
	if m.offerCount() != offers {
		t.Fatal("the port was asked for fabric A's session over its bound")
	}
	for range 2 {
		if _, err := provideNew(b, t, p); err != nil {
			t.Fatalf("fabric B: %v", err)
		}
	}
	_, err = provideNew(b, t, p)
	wantCode(t, "fabric B over its bound", statusOf(err), contract.StatusResourceExhausted)

	q, _, _ := capProvider(t, 3, 2)
	for _, ctx := range []context.Context{a, a, b} {
		if _, err := provideNew(ctx, t, q); err != nil {
			t.Fatal(err)
		}
	}
	_, err = provideNew(peer(3, 0x77), t, q)
	wantCode(t, "the provider's bound over the fabric's", statusOf(err), contract.StatusResourceExhausted)
}

// TestProviderSessionBoundParityChip: the pair the camera app's delegate
// answers at its bound of 5 (kMaxConcurrentWebRTCSessions,
// webrtc-provider-manager.cpp:39 at 043d5633) — ProvideOffer
// RESOURCE_EXHAUSTED (`kMaxConcurrentWebRTCSessions`,
// webrtc-provider-manager.cpp:516-521), which connectedhomeip's
// TC-WEBRTCP-2.16 drives; SolicitOffer answered, then the requestor's End
// with OutOfResources (`kMaxConcurrentWebRTCSessions`,
// webrtc-provider-manager.cpp:306-322, and OnDeviceConnected,
// webrtc-provider-manager.cpp:1098-1101), which its TC-WEBRTCP-2.12 drives.
func TestProviderSessionBoundParityChip(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, peers := capProvider(t, 5, 0)
	for range 5 {
		if _, err := provideNew(ctx, t, p); err != nil {
			t.Fatal(err)
		}
	}
	_, err := provideNew(ctx, t, p)
	wantCode(t, "a sixth ProvideOffer", statusOf(err), contract.StatusResourceExhausted)
	resp, err := solicitNew(ctx, t, p, 1)
	if err != nil {
		t.Fatalf("a sixth SolicitOffer: %v", err)
	}
	if c := <-peers.calls; c.command != wrdef.CmdEnd || c.req.WebRtcSessionId != resp.WebRtcSessionId || c.req.Reason != endOutOfResources {
		t.Fatalf("End %+v", c)
	}
	if len(p.Sessions()) != 5 {
		t.Fatalf("%d sessions, want 5", len(p.Sessions()))
	}
}

// TestProviderCloseEndsTheEndQueue: the End of a refused SolicitOffer is
// sent after the answer under the provider's own context; MatterClose
// cancels the send in flight and returns once the sender ended, and the
// fabric's End slot is free again.
func TestProviderCloseEndsTheEndQueue(t *testing.T) {
	t.Parallel()
	ctx := peer(1, 0x55)
	p, _, peers := capProvider(t, 1, 0)
	peers.untilDone = true
	if err := p.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := solicitNew(ctx, t, p, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := solicitNew(ctx, t, p, 1); err != nil { // refused: its End blocks in flight
		t.Fatal(err)
	}
	closeCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.MatterClose(closeCtx); err != nil {
		t.Fatalf("MatterClose: %v, want the End's send ended and waited for", err)
	}
	peers.untilDone = false
	if _, err := solicitNew(ctx, t, p, 1); err != nil {
		t.Fatalf("SolicitOffer after MatterClose: %v, want the End slot free", err)
	}
}
