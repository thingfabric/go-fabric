// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The eviction at the session bounds (issue #634, owner decisions
// 702-711): with ProviderConfig.EvictIdle set, a new session at a bound
// takes the place of the accessing fabric's entry whose accepted
// signalling is oldest, once that is EvictIdle old — the port's
// EndSession and the requestor's End, both OutOfResources; with
// EvictAcrossFabrics also set, at MaxSessions a fabric under its fair
// share takes a borrowed entry of a fabric over it. Neither matter.js
// (the empty WebRtcTransportProviderServer) nor connectedhomeip's camera
// app evicts, so no reference test is ported; the idle time runs on a
// fake clock.

const evictIdle = time.Minute

// portEnd is one EndSession the port was asked for.
type portEnd struct {
	id     uint16
	reason uint8
}

// evictPort is the mockProvider recording EndSession's reason, failing it
// with endErr.
type evictPort struct {
	*mockProvider
	endMu  sync.Mutex
	ends   []portEnd
	endErr error
}

func (e *evictPort) EndSession(_ context.Context, id uint16, reason wpdef.WebRTCEndReasonEnum) error {
	e.endMu.Lock()
	defer e.endMu.Unlock()
	e.ends = append(e.ends, portEnd{id, uint8(reason)})
	return e.endErr
}

func (e *evictPort) ended() []portEnd {
	e.endMu.Lock()
	defer e.endMu.Unlock()
	return slices.Clone(e.ends)
}

// evictRig is a provider with eviction, its port, its requestors and its
// clock.
type evictRig struct {
	p     *camera.Provider
	port  *evictPort
	peers *endPeers
	clk   *clocktest.Fake
}

func newEvictRig(t *testing.T, edit func(*camera.ProviderConfig)) *evictRig {
	t.Helper()
	port := &evictPort{mockProvider: &mockProvider{}}
	clk := clocktest.New(time.Unix(1_000_000, 0))
	cfg := camera.ProviderConfig{Port: port, Streams: cameraStreams(), EvictIdle: evictIdle, Logger: slog.New(slog.DiscardHandler), Clock: clk}
	edit(&cfg)
	p, err := camera.NewProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	peers := newEndPeers()
	p.AttachPeerConnector(peers)
	return &evictRig{p: p, port: port, peers: peers, clk: clk}
}

func bounds(total, perFabric int) func(*camera.ProviderConfig) {
	return func(c *camera.ProviderConfig) { c.MaxSessions, c.MaxSessionsPerFabric = total, perFabric }
}

func across(total, perFabric int) func(*camera.ProviderConfig) {
	return func(c *camera.ProviderConfig) {
		c.MaxSessions, c.MaxSessionsPerFabric, c.EvictAcrossFabrics = total, perFabric, true
	}
}

// open is a new session of ctx's requestor, then a second on the clock.
func (r *evictRig) open(ctx context.Context, t *testing.T) uint16 {
	t.Helper()
	id, err := provideNew(ctx, t, r.p)
	if err != nil {
		t.Fatalf("ProvideOffer: %v", err)
	}
	r.clk.Advance(time.Second)
	return id
}

// nextEnd is the next End a requestor was sent.
func (r *evictRig) nextEnd(t *testing.T) endCall {
	t.Helper()
	for c := range r.peers.calls {
		if c.command == wrdef.CmdEnd {
			return c
		}
	}
	t.Fatal("the End channel closed")
	return endCall{}
}

// nextEndSettled is [evictRig.nextEnd], returned once the End queue holds
// no End: the queue gives a slot back only after the End's send returned
// (endQueue.run), and an eviction that finds its fabric's share still held
// sends no End (camera.provider.evict.no_end), so a test that evicts right
// after a received End would race the release. Only for a test that has
// no other End outstanding.
func (r *evictRig) nextEndSettled(t *testing.T) endCall {
	t.Helper()
	c := r.nextEnd(t)
	for deadline := time.Now().Add(10 * time.Second); camera.EndsHeld(r.p) > 0; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("the End queue still holds %d Ends after the send", camera.EndsHeld(r.p))
		}
	}
	return c
}

func fabricsOf(p *camera.Provider) map[datatype.FabricIndex]int {
	held := map[datatype.FabricIndex]int{}
	for _, s := range p.Sessions() {
		held[s.FabricIndex]++
	}
	return held
}

func wantEnded(t *testing.T, port *evictPort, ids ...uint16) {
	t.Helper()
	want := make([]portEnd, len(ids))
	for i, id := range ids {
		want[i] = portEnd{id, endOutOfResources}
	}
	if got := port.ended(); !slices.Equal(got, want) {
		t.Fatalf("the port's EndSession %v, want %v", got, want)
	}
}

// TestProviderEvictOwnIdleSession (issue test 1): at the fabric's bound
// with an entry idle for EvictIdle, ProvideOffer succeeds; the oldest
// entry leaves CurrentSessions, the port ends it and its requestor is
// sent End, both with OutOfResources.
func TestProviderEvictOwnIdleSession(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(0, 2))
	first, second := r.open(a, t), r.open(a, t)
	r.clk.Advance(evictIdle)
	id, err := provideNew(a, t, r.p)
	if err != nil {
		t.Fatalf("ProvideOffer at the bound with an idle session: %v", err)
	}
	if got := sessionIDs(r.p); !sameIDs(got, []uint16{second, id}) {
		t.Fatalf("CurrentSessions %v, want [%d %d]", got, second, id)
	}
	wantEnded(t, r.port, first)
	if c := r.nextEnd(t); c.fabric != 1 || c.node != 0x55 || c.endpoint != 1 || c.req.WebRtcSessionId != first || c.req.Reason != endOutOfResources {
		t.Fatalf("End %+v", c)
	}
}

// TestProviderEvictNoneIdleLongEnough (issue test 2): at the bound with
// no entry idle for EvictIdle, ProvideOffer is RESOURCE_EXHAUSTED as
// without eviction, and nothing is ended.
func TestProviderEvictNoneIdleLongEnough(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(0, 2))
	r.open(a, t)
	r.open(a, t)
	r.clk.Advance(evictIdle - 3*time.Second) // the oldest is EvictIdle less a second
	before, offers := sessionIDs(r.p), r.port.offerCount()
	_, err := provideNew(a, t, r.p)
	wantCode(t, "at the bound, nothing idle", statusOf(err), contract.StatusResourceExhausted)
	if !sameIDs(sessionIDs(r.p), before) || r.port.offerCount() != offers || len(r.port.ended()) != 0 {
		t.Fatal("a refused offer changed the table, asked the port or ended a session")
	}
	r.clk.Advance(time.Second) // exactly EvictIdle
	if _, err := provideNew(a, t, r.p); err != nil {
		t.Fatalf("at EvictIdle: %v", err)
	}
}

// TestProviderEvictNeverAnotherFabric (issue test 3): another fabric's
// idle session is never taken — not when it is older than the accessing
// fabric's, and not at the provider's bound when the accessing fabric
// holds none.
func TestProviderEvictNeverAnotherFabric(t *testing.T) {
	t.Parallel()
	a, b := peer(1, 0x55), peer(2, 0x66)
	r := newEvictRig(t, bounds(0, 2))
	b0, b1 := r.open(b, t), r.open(b, t)
	a0, a1 := r.open(a, t), r.open(a, t)
	r.clk.Advance(evictIdle)
	if _, err := provideNew(a, t, r.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, r.port, a0)
	if held := fabricsOf(r.p); held[2] != 2 || !slices.Contains(sessionIDs(r.p), b0) || !slices.Contains(sessionIDs(r.p), b1) || !slices.Contains(sessionIDs(r.p), a1) {
		t.Fatalf("CurrentSessions %v", sessionIDs(r.p))
	}

	q := newEvictRig(t, bounds(2, 0))
	q.open(a, t)
	q.open(a, t)
	q.clk.Advance(evictIdle)
	_, err := provideNew(b, t, q.p)
	wantCode(t, "fabric B holding none at the provider's bound", statusOf(err), contract.StatusResourceExhausted)
	if len(q.port.ended()) != 0 {
		t.Fatal("fabric B's offer ended fabric A's session")
	}
}

// TestProviderEvictSolicitOffer (issue test 4): SolicitOffer at the bound
// follows the same rule — with a victim it opens its session through the
// port; without one it is answered with an id and End, as before.
func TestProviderEvictSolicitOffer(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(0, 1))
	old, err := solicitNew(a, t, r.p, 1)
	if err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(30 * time.Second)
	offers := r.port.offerCount()
	refused, err := solicitNew(a, t, r.p, 3)
	if err != nil || r.port.offerCount() != offers {
		t.Fatalf("SolicitOffer at the bound, nothing idle = %+v, %v; want answered without the port", refused, err)
	}
	if c := r.nextEndSettled(t); c.req.WebRtcSessionId != refused.WebRtcSessionId || c.endpoint != 3 || c.req.Reason != endOutOfResources {
		t.Fatalf("End of the refused SolicitOffer %+v", c)
	}
	r.clk.Advance(30 * time.Second)
	resp, err := solicitNew(a, t, r.p, 1)
	if err != nil || r.port.offerCount() != offers+1 {
		t.Fatalf("SolicitOffer at the bound with an idle session = %+v, %v; want through the port", resp, err)
	}
	if got := sessionIDs(r.p); !sameIDs(got, []uint16{resp.WebRtcSessionId}) {
		t.Fatalf("CurrentSessions %v, want [%d]", got, resp.WebRtcSessionId)
	}
	wantEnded(t, r.port, old.WebRtcSessionId)
	if c := r.nextEnd(t); c.req.WebRtcSessionId != old.WebRtcSessionId || c.req.Reason != endOutOfResources {
		t.Fatalf("End of the evicted session %+v", c)
	}
}

// evictTrace is everything a command sequence shows from outside.
type evictTrace struct {
	responses []any
	codes     []contract.Status
	sessions  []wpdef.WebRTCSessionStruct
	offers    int
	ended     []portEnd
}

// TestProviderEvictIdleZeroByteForByte (issue test 5): EvictIdle 0 — and
// EvictAcrossFabrics without it, or EvictIdle without a bound — answers a
// sequence of offers, past every idle time, exactly as the provider
// without either field: the same responses and statuses, the same table,
// the same port calls. The tests of provider_cap_test.go run unchanged.
func TestProviderEvictIdleZeroByteForByte(t *testing.T) {
	t.Parallel()
	a, b, c := peer(1, 0x55), peer(2, 0x66), peer(3, 0x77)
	run := func(edit func(*camera.ProviderConfig)) evictTrace {
		r := newEvictRig(t, edit)
		var tr evictTrace
		for _, ctx := range []context.Context{a, a, b, b, a, a, c, a, b, c} {
			for _, solicit := range []bool{false, true} {
				var (
					resp any
					err  error
				)
				if solicit {
					offers := r.port.offerCount()
					resp, err = r.p.MatterInvoke(ctx, wpdef.CmdSolicitOffer, solicitReq(1))
					if err == nil && r.port.offerCount() == offers {
						r.nextEndSettled(t) // the refusal's End is out, its slot back, before the next command
					}
				} else {
					resp, err = r.p.MatterInvoke(ctx, wpdef.CmdProvideOffer, newSessionOffer())
				}
				tr.responses, tr.codes = append(tr.responses, resp), append(tr.codes, statusOf(err))
				r.clk.Advance(time.Hour)
			}
		}
		tr.sessions, tr.offers, tr.ended = r.p.Sessions(), r.port.offerCount(), r.port.ended()
		return tr
	}
	// The provider without either field: EvictIdle 0, the default.
	plain := run(func(c *camera.ProviderConfig) { c.MaxSessions, c.MaxSessionsPerFabric, c.EvictIdle = 4, 2, 0 })
	if len(plain.ended) != 0 || plain.offers != 4 {
		t.Fatalf("the provider without eviction ended %v, asked the port %d times", plain.ended, plain.offers)
	}
	inert := run(func(c *camera.ProviderConfig) {
		c.MaxSessions, c.MaxSessionsPerFabric, c.EvictIdle, c.EvictAcrossFabrics = 4, 2, 0, true
	})
	if !reflect.DeepEqual(inert, plain) {
		t.Errorf("EvictAcrossFabrics without EvictIdle: %+v\nwant %+v", inert, plain)
	}
	// The same sequence with EvictIdle does evict: the trace is not
	// blind to the field.
	if evicting := run(bounds(4, 2)); reflect.DeepEqual(evicting, plain) || len(evicting.ended) == 0 {
		t.Fatal("EvictIdle set: the trace equals the provider's without it")
	}
	unbounded := run(func(c *camera.ProviderConfig) { c.EvictAcrossFabrics = true })
	if want := run(func(c *camera.ProviderConfig) { c.EvictIdle = 0 }); !reflect.DeepEqual(unbounded, want) || len(unbounded.ended) != 0 {
		t.Fatalf("EvictIdle without a bound: %+v, want %+v", unbounded, want)
	}
}

func solicitReq(endpoint datatype.EndpointNumber) wpdef.SolicitOfferRequest {
	return solicit(wpdef.StreamUsageLiveView, func(r *wpdef.SolicitOfferRequest) { r.OriginatingEndpointId = endpoint })
}

// TestProviderEvictTieTableOrder: entries of the same activity go in the
// table's order.
func TestProviderEvictTieTableOrder(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(0, 3))
	ids := make([]uint16, 0, 3)
	for range 3 {
		id, err := provideNew(a, t, r.p) // the clock stands: one activity
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	r.clk.Advance(evictIdle)
	if _, err := provideNew(a, t, r.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, r.port, ids[0])
}

// TestProviderEvictActivity (decision 704): each accepted signal, in
// either direction, makes its session the youngest — the oldest then goes
// next; a refused one (another node's, or one the port fails) does not.
func TestProviderEvictActivity(t *testing.T) {
	t.Parallel()
	a, other := peer(1, 0x55), peer(1, 0x56)
	cand := []wpdef.ICECandidateStruct{{Candidate: "c", SdpMid: spec.ValueOf("0")}}
	signals := map[string]func(r *evictRig, id uint16) error{
		"ProvideICECandidates": func(r *evictRig, id uint16) error {
			_, err := r.p.MatterInvoke(a, wpdef.CmdProvideIceCandidates, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: id, IceCandidates: cand})
			return err
		},
		"ProvideAnswer": func(r *evictRig, id uint16) error {
			_, err := r.p.MatterInvoke(a, wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: id, Sdp: "v=0"})
			return err
		},
		"re-offer": func(r *evictRig, id uint16) error {
			re := newSessionOffer()
			re.WebRtcSessionId, re.StreamUsage, re.OriginatingEndpointId, re.VideoStreamId = spec.ValueOf(id), nil, nil, nv(1)
			_, err := r.p.MatterInvoke(a, wpdef.CmdProvideOffer, re)
			return err
		},
		"Offer":         func(r *evictRig, id uint16) error { return r.p.Offer(context.Background(), id, "v=0") },
		"Answer":        func(r *evictRig, id uint16) error { return r.p.Answer(context.Background(), id, "v=0") },
		"IceCandidates": func(r *evictRig, id uint16) error { return r.p.IceCandidates(context.Background(), id, cand) },
	}
	for name, signal := range signals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newEvictRig(t, bounds(0, 2))
			first, second := r.open(a, t), r.open(a, t)
			r.clk.Advance(evictIdle)
			if err := signal(r, first); err != nil {
				t.Fatal(err)
			}
			r.clk.Advance(time.Second)
			if _, err := provideNew(a, t, r.p); err != nil {
				t.Fatal(err)
			}
			wantEnded(t, r.port, second)
		})
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, bounds(0, 2))
		first := r.open(a, t)
		r.open(a, t)
		r.clk.Advance(evictIdle)
		_, err := r.p.MatterInvoke(other, wpdef.CmdProvideIceCandidates, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: first, IceCandidates: cand})
		wantCode(t, "another node's candidates", statusOf(err), contract.StatusNotFound)
		r.port.mu.Lock()
		r.port.err = errors.New("stack down")
		r.port.mu.Unlock()
		_, err = r.p.MatterInvoke(a, wpdef.CmdProvideAnswer, wpdef.ProvideAnswerRequest{WebRtcSessionId: first, Sdp: "v=0"})
		wantCode(t, "ProvideAnswer the port fails", statusOf(err), contract.StatusFailure)
		r.port.mu.Lock()
		r.port.err = nil
		r.port.mu.Unlock()
		if _, err := provideNew(a, t, r.p); err != nil {
			t.Fatal(err)
		}
		wantEnded(t, r.port, first)
	})
}

// TestProviderEvictAtTotalBoundOwnFabric: at the provider's bound,
// without EvictAcrossFabrics, the accessing fabric's own idle entry goes.
func TestProviderEvictAtTotalBoundOwnFabric(t *testing.T) {
	t.Parallel()
	a, b := peer(1, 0x55), peer(2, 0x66)
	r := newEvictRig(t, bounds(3, 0))
	b0 := r.open(b, t)
	a0 := r.open(a, t)
	r.open(a, t)
	r.clk.Advance(evictIdle)
	if _, err := provideNew(a, t, r.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, r.port, a0)
	if !slices.Contains(sessionIDs(r.p), b0) {
		t.Fatal("fabric B's session went")
	}
}

// TestProviderEvictHostRowsOverBound (decision 706): a table the host's
// rows hold over the bound is refused — one eviction would not make room
// — and nothing is ended; a host row is evictable EvictIdle after its
// UpsertSession.
func TestProviderEvictHostRowsOverBound(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(2, 0))
	for id := range uint16(3) {
		if err := r.p.UpsertSession(context.Background(), hostSession(100+id, 1)); err != nil {
			t.Fatal(err)
		}
	}
	r.clk.Advance(evictIdle)
	_, err := provideNew(a, t, r.p)
	wantCode(t, "over the bound through host rows", statusOf(err), contract.StatusResourceExhausted)
	if len(r.port.ended()) != 0 || len(r.p.Sessions()) != 3 {
		t.Fatal("a session was ended in vain")
	}

	q := newEvictRig(t, bounds(0, 1))
	if err := q.p.UpsertSession(context.Background(), hostSession(100, 1)); err != nil {
		t.Fatal(err)
	}
	q.clk.Advance(evictIdle - time.Second)
	_, err = provideNew(a, t, q.p)
	wantCode(t, "a host row younger than EvictIdle", statusOf(err), contract.StatusResourceExhausted)
	q.clk.Advance(time.Second)
	if _, err := provideNew(a, t, q.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, q.port, 100)
	if c := q.nextEnd(t); c.node != 0x99 || c.req.WebRtcSessionId != 100 {
		t.Fatalf("End %+v", c)
	}
}

// TestProviderEvictWithoutEnd (decision 707): without a PeerConnector, or
// with the End queue full, the entry is evicted without an End.
func TestProviderEvictWithoutEnd(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(1, 0))
	r.p.AttachPeerConnector(nil)
	first := r.open(a, t)
	r.clk.Advance(evictIdle)
	if _, err := provideNew(a, t, r.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, r.port, first)

	q := newEvictRig(t, bounds(1, 0))
	q.peers.gate = make(chan struct{})
	held := q.open(a, t)
	refused, err := solicitNew(a, t, q.p, 1) // its End holds the queue of one
	if err != nil {
		t.Fatal(err)
	}
	q.clk.Advance(evictIdle)
	if _, err := provideNew(a, t, q.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, q.port, held)
	// A later refusal of another fabric, whose share of the queue is its
	// own, queues its End behind anything the eviction queued: the queue
	// is sent in order, so the End after the first refusal's is this one
	// unless the eviction queued one. It is asked while the gate holds
	// the sender, not after the first End is sent: that End's slot is
	// released only once its Invoke returned, after the End is handed
	// over, so a refusal of fabric 1 asked then would race the release.
	again, err := solicitNew(peer(2, 0x66), t, q.p, 1)
	if err != nil {
		t.Fatal(err)
	}
	close(q.peers.gate)
	if c := q.nextEnd(t); c.req.WebRtcSessionId != refused.WebRtcSessionId {
		t.Fatalf("End %+v, want the refused SolicitOffer's", c)
	}
	if c := q.nextEnd(t); c.req.WebRtcSessionId != again.WebRtcSessionId {
		t.Fatalf("End %+v, want the second refusal's (%d): the eviction sent one", c, again.WebRtcSessionId)
	}
}

// TestProviderEvictEndQueuePerFabric (review II, P10-bound-6602, decision
// 761): the End queue is reserved per fabric, so the Ends of one fabric's
// refused SolicitOffers, held by a requestor that does not answer, do not
// cost another fabric's evicted entry its End; a fabric's own full share
// still evicts without one (decision 707, TestProviderEvictWithoutEnd).
func TestProviderEvictEndQueuePerFabric(t *testing.T) {
	t.Parallel()
	a, b := peer(1, 0x55), peer(2, 0x66)
	var logs bytes.Buffer
	r := newEvictRig(t, func(c *camera.ProviderConfig) {
		bounds(2, 1)(c)
		c.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	r.peers.gate = make(chan struct{})
	evicted := r.open(b, t)
	r.open(a, t)
	refused := make([]uint16, 0, 2)
	for range 2 { // fabric 1's Ends fill a queue of two
		resp, err := solicitNew(a, t, r.p, 1)
		if err != nil {
			t.Fatal(err)
		}
		refused = append(refused, resp.WebRtcSessionId)
	}
	if _, err := solicitNew(a, t, r.p, 1); statusOf(err) != contract.StatusResourceExhausted {
		t.Fatalf("a third refusal of fabric 1 = %v, want RESOURCE_EXHAUSTED: its share of the queue is full", err)
	}
	r.clk.Advance(evictIdle)
	if _, err := provideNew(b, t, r.p); err != nil {
		t.Fatal(err)
	}
	wantEnded(t, r.port, evicted)
	if strings.Contains(logs.String(), "camera.provider.evict.no_end") {
		t.Fatal("fabric 2's evicted entry went without its End: fabric 1's Ends held the queue")
	}
	close(r.peers.gate)
	got := make([]uint16, 0, 3)
	for range 3 {
		got = append(got, r.nextEnd(t).req.WebRtcSessionId)
	}
	if want := append(slices.Clone(refused), evicted); !slices.Equal(got, want) {
		t.Fatalf("Ends %v, want %v", got, want)
	}
}

// TestProviderEvictPortErrors: the port's EndSession error does not stop
// the offer (the entry is gone); a ProvideOffer the port fails after the
// eviction leaves the victim ended; the evicted id is NOT_FOUND to its
// requestor afterwards.
func TestProviderEvictPortErrors(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(1, 0))
	r.port.endErr = errors.New("stack gone")
	first := r.open(a, t)
	r.clk.Advance(evictIdle)
	id, err := provideNew(a, t, r.p)
	if err != nil {
		t.Fatalf("offer after a failing EndSession: %v", err)
	}
	if got := sessionIDs(r.p); !sameIDs(got, []uint16{id}) {
		t.Fatalf("CurrentSessions %v", got)
	}
	_, err = r.p.MatterInvoke(a, wpdef.CmdEndSession, wpdef.EndSessionRequest{WebRtcSessionId: first, Reason: 2})
	wantCode(t, "EndSession of the evicted id", statusOf(err), contract.StatusNotFound)
	_, err = r.p.MatterInvoke(a, wpdef.CmdProvideIceCandidates, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: first, IceCandidates: []wpdef.ICECandidateStruct{{Candidate: "c", SdpMid: spec.ValueOf("0")}}})
	wantCode(t, "candidates for the evicted id", statusOf(err), contract.StatusNotFound)

	r.clk.Advance(evictIdle)
	r.port.mu.Lock()
	r.port.err = errors.New("no stream")
	r.port.mu.Unlock()
	if _, err := provideNew(a, t, r.p); err == nil {
		t.Fatal("a ProvideOffer the port fails: accepted")
	}
	if len(r.p.Sessions()) != 0 {
		t.Fatalf("CurrentSessions %v, want the victim ended", sessionIDs(r.p))
	}
}

// TestProviderEvictFreshStampForAReusedID: an id that left the table
// starts with a fresh activity when it is used again.
func TestProviderEvictFreshStampForAReusedID(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(0, 1))
	if err := r.p.UpsertSession(context.Background(), hostSession(7, 1)); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(evictIdle)
	r.p.RemoveSession(context.Background(), 7)
	if err := r.p.UpsertSession(context.Background(), hostSession(7, 1)); err != nil {
		t.Fatal(err)
	}
	_, err := provideNew(a, t, r.p)
	wantCode(t, "a reused id", statusOf(err), contract.StatusResourceExhausted)
}

// TestProviderEvictNegative: a negative EvictIdle is refused.
func TestProviderEvictNegative(t *testing.T) {
	t.Parallel()
	_, err := camera.NewProvider(camera.ProviderConfig{Port: &mockProvider{}, EvictIdle: -time.Second})
	if !errors.Is(err, camera.ErrNegativeEvictIdle) {
		t.Fatalf("NewProvider = %v, want ErrNegativeEvictIdle", err)
	}
}

// TestProviderEvictRaces (-race): the host's End of the victim against an
// evicting offer — one End and one removal; two offers at the bound evict
// one victim each; EndLostPeer and MatterDropFabric against an evicting
// offer end each session once.
func TestProviderEvictRaces(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	t.Run("host End", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, bounds(1, 0))
		victim := r.open(a, t)
		r.clk.Advance(evictIdle)
		var wg sync.WaitGroup
		var hostErr, offerErr error
		wg.Go(func() { hostErr = r.p.End(context.Background(), victim, 2) })
		wg.Go(func() { _, offerErr = provideNew(a, t, r.p) })
		wg.Wait()
		if offerErr != nil {
			t.Fatalf("offer: %v", offerErr)
		}
		c := r.nextEnd(t)
		if c.req.WebRtcSessionId != victim {
			t.Fatalf("End %+v", c)
		}
		switch {
		case hostErr == nil: // the host's End won: no eviction, no port call
			if c.req.Reason != 2 || len(r.port.ended()) != 0 {
				t.Fatalf("host End won, then End %+v, port %v", c, r.port.ended())
			}
		case errors.Is(hostErr, camera.ErrUnknownSession): // the eviction won
			if c.req.Reason != endOutOfResources {
				t.Fatalf("End %+v", c)
			}
			wantEnded(t, r.port, victim)
		default:
			t.Fatalf("host End: %v", hostErr)
		}
		sessions := sessionIDs(r.p)
		if len(sessions) != 1 {
			t.Fatalf("CurrentSessions %v", sessions)
		}
		// One End only: the next is the sentinel's.
		if err := r.p.End(context.Background(), sessions[0], 3); err != nil {
			t.Fatal(err)
		}
		if c := r.nextEnd(t); c.req.WebRtcSessionId != sessions[0] || c.req.Reason != 3 {
			t.Fatalf("End %+v, want the sentinel: the victim was sent two", c)
		}
	})
	t.Run("two offers", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, bounds(0, 2))
		v0, v1 := r.open(a, t), r.open(a, t)
		r.clk.Advance(evictIdle)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = provideNew(a, t, r.p) })
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		wantEnded(t, r.port, v0, v1)
		if len(r.p.Sessions()) != 2 {
			t.Fatalf("CurrentSessions %v", sessionIDs(r.p))
		}
	})
	t.Run("EndLostPeer", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, bounds(1, 0))
		victim := r.open(peer(1, 0x44), t)
		r.clk.Advance(evictIdle)
		var wg sync.WaitGroup
		var offerErr error
		wg.Go(func() { _, _, _ = r.p.EndLostPeer(context.Background(), 1, 0x44, 1, nil) })
		wg.Go(func() { _, offerErr = provideNew(a, t, r.p) })
		wg.Wait()
		if offerErr != nil {
			t.Fatal(offerErr)
		}
		if ends := r.port.ended(); len(ends) != 1 || ends[0].id != victim {
			t.Fatalf("the port's EndSession %v, want the victim once", ends)
		}
	})
	t.Run("MatterDropFabric", func(t *testing.T) {
		t.Parallel()
		b, c := peer(2, 0x66), peer(3, 0x77)
		r := newEvictRig(t, across(4, 0))
		for _, ctx := range []context.Context{a, a, a, b} {
			r.open(ctx, t)
		}
		r.clk.Advance(evictIdle)
		var wg sync.WaitGroup
		var offerErr error
		wg.Go(func() { _ = r.p.MatterDropFabric(context.Background(), 1) })
		wg.Go(func() { _, offerErr = provideNew(c, t, r.p) })
		wg.Wait()
		if offerErr != nil {
			t.Fatal(offerErr)
		}
		seen := map[uint16]int{}
		for _, e := range r.port.ended() {
			seen[e.id]++
			if seen[e.id] > 1 {
				t.Fatalf("session %d ended twice: %v", e.id, r.port.ended())
			}
		}
		if held := fabricsOf(r.p); held[1] != 0 || held[2] != 1 || held[3] != 1 {
			t.Fatalf("CurrentSessions by fabric %v", held)
		}
	})
}

// TestProviderEvictAcrossFabricsWalk (§8.6): 8 sessions, 4 per fabric; A
// and B hold four each, C offers. With three fabrics the share is 2, A
// and B hold borrowed entries: C's first two offers take the longest-idle
// of them (A's, then B's) — A3 B3 C2; at its share C's third has the own
// rule only (refused while its entries are younger than EvictIdle, then
// its own oldest goes). A, over its share, never takes C's or B's back:
// no ping-pong at a fixed number of fabrics.
func TestProviderEvictAcrossFabricsWalk(t *testing.T) {
	t.Parallel()
	a, b, c := peer(1, 0x55), peer(2, 0x66), peer(3, 0x77)
	r := newEvictRig(t, across(8, 4))
	aIDs, bIDs := make([]uint16, 0, 4), make([]uint16, 0, 4)
	for range 4 {
		aIDs = append(aIDs, r.open(a, t))
		bIDs = append(bIDs, r.open(b, t))
	}
	r.clk.Advance(evictIdle)
	c0, c1 := r.open(c, t), r.open(c, t)
	wantEnded(t, r.port, aIDs[0], bIDs[0])
	if held := fabricsOf(r.p); held[1] != 3 || held[2] != 3 || held[3] != 2 {
		t.Fatalf("CurrentSessions by fabric %v, want A3 B3 C2", held)
	}
	for _, want := range []uint16{aIDs[0], bIDs[0]} {
		if e := r.nextEnd(t); e.req.WebRtcSessionId != want || e.req.Reason != endOutOfResources {
			t.Fatalf("End %+v, want session %d", e, want)
		}
	}
	_, err := provideNew(c, t, r.p)
	wantCode(t, "C at its share, its own entries young", statusOf(err), contract.StatusResourceExhausted)
	r.clk.Advance(evictIdle)
	r.open(c, t)
	wantEnded(t, r.port, aIDs[0], bIDs[0], c0)
	r.clk.Advance(evictIdle)
	r.open(a, t) // A over its share: its own oldest, never B's or C's
	wantEnded(t, r.port, aIDs[0], bIDs[0], c0, aIDs[1])
	if held := fabricsOf(r.p); held[1] != 3 || held[2] != 3 || held[3] != 2 || !slices.Contains(sessionIDs(r.p), c1) {
		t.Fatalf("CurrentSessions by fabric %v", held)
	}
}

// TestProviderEvictAcrossFabricsWithinShare: a fabric at exactly its share
// is never a victim — two fabrics at 4 of 8, 4 per fabric, each end only
// their own; three fabrics on two slots (share 1) find no borrowed entry.
func TestProviderEvictAcrossFabricsWithinShare(t *testing.T) {
	t.Parallel()
	a, b, c := peer(1, 0x55), peer(2, 0x66), peer(3, 0x77)
	r := newEvictRig(t, across(8, 4))
	bIDs := make([]uint16, 0, 4)
	for range 4 {
		bIDs = append(bIDs, r.open(b, t))
	}
	aFirst := r.open(a, t)
	for range 3 {
		r.open(a, t)
	}
	r.clk.Advance(evictIdle)
	r.open(a, t)
	wantEnded(t, r.port, aFirst)
	r.open(b, t)
	wantEnded(t, r.port, aFirst, bIDs[0])

	q := newEvictRig(t, across(2, 0))
	q.open(a, t)
	q.open(b, t)
	q.clk.Advance(evictIdle)
	_, err := provideNew(c, t, q.p)
	wantCode(t, "a third fabric on two slots", statusOf(err), contract.StatusResourceExhausted)
	if len(q.port.ended()) != 0 {
		t.Fatal("an entry within its share was ended")
	}
}

// TestProviderEvictAcrossFabricsFallback: no borrowed entry idle long
// enough — the fabric's own idle entry goes; neither — RESOURCE_EXHAUSTED.
// Without MaxSessionsPerFabric the share is MaxSessions over the fabrics.
func TestProviderEvictAcrossFabricsFallback(t *testing.T) {
	t.Parallel()
	a, b, c := peer(1, 0x55), peer(2, 0x66), peer(3, 0x77)
	r := newEvictRig(t, across(4, 0))
	cOld := r.open(c, t)
	r.clk.Advance(evictIdle)
	for range 3 {
		r.open(a, t) // A holds 3 > share 2 (n 2), all young
	}
	r.open(c, t)
	wantEnded(t, r.port, cOld)
	_, err := provideNew(c, t, r.p)
	wantCode(t, "nothing idle", statusOf(err), contract.StatusResourceExhausted)
	_, err = provideNew(b, t, r.p)
	wantCode(t, "B under its share, A's entries young", statusOf(err), contract.StatusResourceExhausted)

	q := newEvictRig(t, across(8, 0))
	aIDs := make([]uint16, 0, 8)
	for range 8 {
		aIDs = append(aIDs, q.open(a, t))
	}
	q.clk.Advance(evictIdle)
	q.open(b, t)
	wantEnded(t, q.port, aIDs[0])
}

// TestProviderEvictAcrossFabricsInert (decision 711): EvictAcrossFabrics
// without MaxSessions has the own-fabric rule only; a table over
// MaxSessions through host rows is refused (decision 706); SolicitOffer
// takes a borrowed entry as ProvideOffer does.
func TestProviderEvictAcrossFabricsInert(t *testing.T) {
	t.Parallel()
	a, b, c := peer(1, 0x55), peer(2, 0x66), peer(3, 0x77)
	r := newEvictRig(t, across(0, 2))
	r.open(a, t)
	r.open(a, t)
	r.clk.Advance(evictIdle)
	r.open(b, t)
	r.open(b, t)
	_, err := provideNew(b, t, r.p)
	wantCode(t, "B at its bound, its own entries young", statusOf(err), contract.StatusResourceExhausted)
	if len(r.port.ended()) != 0 {
		t.Fatal("A's entry was taken without MaxSessions")
	}

	q := newEvictRig(t, across(2, 0))
	for id := range uint16(3) {
		if err := q.p.UpsertSession(context.Background(), hostSession(100+id, 1)); err != nil {
			t.Fatal(err)
		}
	}
	q.clk.Advance(evictIdle)
	_, err = provideNew(c, t, q.p)
	wantCode(t, "over MaxSessions through host rows", statusOf(err), contract.StatusResourceExhausted)
	if len(q.port.ended()) != 0 {
		t.Fatal("a session was ended in vain")
	}

	s := newEvictRig(t, across(4, 0))
	aIDs := make([]uint16, 0, 4)
	for range 4 {
		aIDs = append(aIDs, s.open(a, t))
	}
	s.clk.Advance(evictIdle)
	resp, err := solicitNew(c, t, s.p, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantEnded(t, s.port, aIDs[0])
	if !slices.Contains(sessionIDs(s.p), resp.WebRtcSessionId) {
		t.Fatalf("CurrentSessions %v, want the solicited session", sessionIDs(s.p))
	}
}

// failPort makes the port refuse every offer (fail true) or take them.
func (r *evictRig) failPort(fail bool) {
	r.port.mu.Lock()
	defer r.port.mu.Unlock()
	r.port.err = nil
	if fail {
		r.port.err = errors.New("upstream down")
	}
}

// TestProviderEvictSpentClaim (decision 713, review M1): a fabric whose
// offer the port refuses after it took another fabric's entry takes only
// its own until EvictIdle has passed — a camera that keeps refusing it
// ends at most one view of another fabric per EvictIdle — or until a
// session of it is stored, or its claim goes with a removed fabric. The
// eviction stands whatever the port answers: the slot is free.
func TestProviderEvictSpentClaim(t *testing.T) {
	t.Parallel()
	a, c := peer(1, 0x55), peer(3, 0x77)
	// fill is A at four of four entries, the oldest idle.
	fill := func(t *testing.T, r *evictRig) []uint16 {
		t.Helper()
		ids := make([]uint16, 0, 4)
		for range 4 {
			ids = append(ids, r.open(a, t))
		}
		r.clk.Advance(evictIdle)
		return ids
	}
	t.Run("retries", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, across(4, 0))
		aIDs := fill(t, r)
		r.failPort(true)
		_, err := provideNew(c, t, r.p)
		wantCode(t, "C's offer the port refuses", statusOf(err), contract.StatusFailure)
		wantEnded(t, r.port, aIDs[0])
		if len(r.p.Sessions()) != 3 {
			t.Fatalf("CurrentSessions %v, want the slot free", sessionIDs(r.p))
		}
		r.failPort(false)
		r.open(a, t) // A refills the slot
		r.failPort(true)
		for range 3 {
			_, err = provideNew(c, t, r.p)
			wantCode(t, "C's retry with its claim spent", statusOf(err), contract.StatusResourceExhausted)
		}
		wantEnded(t, r.port, aIDs[0])
		r.clk.Advance(evictIdle - 2*time.Second) // a second short of EvictIdle after the failure
		_, err = provideNew(c, t, r.p)
		wantCode(t, "C a second before EvictIdle", statusOf(err), contract.StatusResourceExhausted)
		r.clk.Advance(time.Second) // EvictIdle after the failure
		_, err = provideNew(c, t, r.p)
		wantCode(t, "C after EvictIdle, the port refusing", statusOf(err), contract.StatusFailure)
		wantEnded(t, r.port, aIDs[0], aIDs[1])
	})
	t.Run("stored session clears", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, across(4, 0))
		aIDs := fill(t, r)
		r.failPort(true)
		if _, err := provideNew(c, t, r.p); err == nil {
			t.Fatal("accepted")
		}
		r.failPort(false)
		r.open(c, t) // the free slot: stored without an eviction
		_, err := provideNew(c, t, r.p)
		if err != nil {
			t.Fatalf("C after a stored session: %v", err)
		}
		wantEnded(t, r.port, aIDs[0], aIDs[1])
	})
	t.Run("fabric removal clears", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, across(4, 0))
		aIDs := fill(t, r)
		r.failPort(true)
		if _, err := provideNew(c, t, r.p); err == nil {
			t.Fatal("accepted")
		}
		r.failPort(false)
		r.open(a, t)
		if err := r.p.MatterDropFabric(context.Background(), 3); err != nil {
			t.Fatal(err)
		}
		if _, err := provideNew(c, t, r.p); err != nil {
			t.Fatalf("C after its fabric's removal: %v", err)
		}
		wantEnded(t, r.port, aIDs[0], aIDs[1])
	})
	t.Run("own fabric unaffected", func(t *testing.T) {
		t.Parallel()
		r := newEvictRig(t, across(0, 2))
		first := r.open(a, t)
		r.open(a, t)
		r.clk.Advance(evictIdle)
		r.failPort(true)
		if _, err := provideNew(a, t, r.p); err == nil {
			t.Fatal("accepted")
		}
		r.failPort(false)
		r.open(a, t)
		r.clk.Advance(evictIdle)
		if _, err := provideNew(a, t, r.p); err != nil {
			t.Fatalf("A's own eviction after a failed own one: %v", err)
		}
		if got := r.port.ended(); len(got) != 2 || got[0].id != first {
			t.Fatalf("the port's EndSession %v", got)
		}
	})
}

// TestProviderEvictRacingRemoval (review L3): a removal between the
// admission and the eviction's own removal — the host's RemoveSession —
// owns the victim: the offer is judged again and admitted without an
// eviction, no EndSession, no End; a second such race, with the host
// refilling the slot each time, refuses.
func TestProviderEvictRacingRemoval(t *testing.T) {
	t.Parallel()
	a := peer(1, 0x55)
	r := newEvictRig(t, bounds(0, 1))
	victim := r.open(a, t)
	r.clk.Advance(evictIdle)
	once := false
	camera.SetEvictHook(r.p, func(v wpdef.WebRTCSessionStruct) {
		if !once {
			once = true
			r.p.RemoveSession(context.Background(), v.Id)
		}
	})
	id, err := provideNew(a, t, r.p)
	if err != nil {
		t.Fatalf("offer after the host removed the victim: %v", err)
	}
	if len(r.port.ended()) != 0 || !once || slices.Contains(sessionIDs(r.p), victim) {
		t.Fatalf("the port's EndSession %v, CurrentSessions %v", r.port.ended(), sessionIDs(r.p))
	}
	if err := r.p.End(context.Background(), id, 3); err != nil {
		t.Fatal(err)
	}
	if c := r.nextEnd(t); c.req.WebRtcSessionId != id {
		t.Fatalf("End %+v, want the sentinel's: the evict sent one", c)
	}

	q := newEvictRig(t, bounds(0, 2))
	q.open(a, t)
	q.open(a, t)
	q.clk.Advance(evictIdle)
	refill := uint16(200)
	camera.SetEvictHook(q.p, func(v wpdef.WebRTCSessionStruct) {
		q.p.RemoveSession(context.Background(), v.Id)
		if err := q.p.UpsertSession(context.Background(), hostSession(refill, 1)); err != nil {
			t.Error(err)
		}
		refill++
	})
	_, err = provideNew(a, t, q.p)
	wantCode(t, "two races", statusOf(err), contract.StatusResourceExhausted)
	if len(q.port.ended()) != 0 || refill != 202 {
		t.Fatalf("the port's EndSession %v, %d races", q.port.ended(), refill-200)
	}
}

// TestProviderDropFabricPurgesItsQueuedEnds (review II, P10S-bound-7405
// (e)): a fabric's removal drops its queued Ends and gives their share of
// the End queue back, so an index handed out again starts with an empty
// share and the old Ends are not sent under it; another fabric's queued
// Ends are sent.
func TestProviderDropFabricPurgesItsQueuedEnds(t *testing.T) {
	t.Parallel()
	a, b := peer(1, 0x55), peer(2, 0x66)
	r := newEvictRig(t, bounds(2, 1))
	gate := make(chan struct{})
	var opened sync.Once
	openGate := func() { opened.Do(func() { close(gate) }) }
	t.Cleanup(openGate) // a failed test does not leave the sender blocked
	r.peers.gate = gate
	r.open(b, t)
	r.open(a, t)
	refuse := func(ctx context.Context, what string) uint16 {
		t.Helper()
		resp, err := solicitNew(ctx, t, r.p, 1)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return resp.WebRtcSessionId
	}
	b1 := refuse(b, "fabric 2's first refusal") // its End holds the sender at the gate
	refuse(a, "fabric 1's first refusal")
	refuse(a, "fabric 1's second refusal")
	b2 := refuse(b, "fabric 2's second refusal")
	if err := r.p.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	r.open(a, t) // the index handed out again
	n1 := refuse(a, "the new fabric 1's first refusal: its share starts empty")
	n2 := refuse(a, "the new fabric 1's second refusal")
	openGate()
	got := make([]uint16, 0, 4)
	for range 4 {
		got = append(got, r.nextEnd(t).req.WebRtcSessionId)
	}
	if want := []uint16{b1, b2, n1, n2}; !slices.Equal(got, want) {
		t.Fatalf("Ends %v, want %v: the removed fabric's queued Ends are not sent", got, want)
	}
}
