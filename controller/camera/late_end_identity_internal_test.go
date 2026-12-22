// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
)

// routedIO is the manager's device I/O with the establishing offer routed
// through the service's provider sessions, as clientIO routes it
// (client_io.go): the requestor takes the session and the offer is
// recorded.
type routedIO struct {
	*fakeIO
	s *Service
}

func (r routedIO) invoke(ctx context.Context, call deviceCall) (any, error) {
	if call.command == callProvideOffer {
		return r.s.ps.establishOwned(ctx, call.target, call.fields, call.establishing)
	}
	return r.fakeIO.invoke(ctx, call)
}

// reuseFixture is a service whose camera hands out the ids of ids in
// turn, wired as New wires it, with its observer's session ends recorded.
type reuseFixture struct {
	f   *psFixture
	s   *Service
	mu  sync.Mutex
	end []SessionEnd
}

func newReuseFixture(t *testing.T, ids ...uint16) *reuseFixture {
	t.Helper()
	x := &reuseFixture{f: newPSFixture()}
	x.s = x.f.svc
	x.s.life = t.Context()
	numbering := sliceBNumbering()
	var next int
	x.f.respond = func(command string) (any, error) {
		x.f.mu.Lock()
		defer x.f.mu.Unlock()
		id := ids[next]
		next++
		return wpdef.ProvideOfferResponse{WebRtcSessionId: id}, nil
	}
	clk := x.s.m.clk
	x.s.m = newManager(routedIO{fakeIO: &fakeIO{state: fixtureState(), respond: numbering}, s: x.s}, clk, x.s.log)
	x.s.ps.cleanup = x.s.m.cleanupContext
	x.s.wire()
	return x
}

func (x *reuseFixture) start(t *testing.T, key string) *Session {
	t.Helper()
	offer := psOffer
	sess, err := x.s.StartStream(t.Context(), StartRequest{Node: cmdErrNode(t), Endpoint: datatype.EndpointNumber(tEndpoint), Usage: csdef.StreamUsageLiveView, Offer: &offer, Audio: DeclineAudio(), SessionRef: SessionRef{Owner: OwnerOf("conn-1"), Key: key}})
	if err != nil {
		t.Fatalf("start %s: %v", key, err)
	}
	return sess
}

func (x *reuseFixture) ended(_ context.Context, e SessionEnd) {
	x.mu.Lock()
	x.end = append(x.end, e)
	x.mu.Unlock()
}

func (x *reuseFixture) endsOf(id uint16) []EndCause {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []EndCause
	for _, e := range x.end {
		if e.SessionID == id {
			out = append(out, e.Cause)
		}
	}
	return out
}

// intact fails unless the session under id 42 is the given one, with its
// Signals open, its offer recorded and its entry in the requestor.
func (x *reuseFixture) intact(t *testing.T, sess *Session) {
	t.Helper()
	k := sessionKey{datatype.NodeID(tNode), datatype.EndpointNumber(tEndpoint), 42}
	x.s.mu.Lock()
	held := x.s.sessions[k]
	x.s.mu.Unlock()
	if held != sess {
		t.Error("the newer session under id 42 left the service's sessions")
	}
	sess.box.mu.Lock()
	closed := sess.box.closed
	sess.box.mu.Unlock()
	if closed {
		t.Error("the newer session's Signals were closed")
	}
	if _, ok := x.s.ps.offerOf(x.s.ps.key(tTarget, 42)); !ok {
		t.Error("the newer session's recorded offer is gone")
	}
	if !slices.ContainsFunc(x.f.sessions(), func(s wrdef.WebRTCSessionStruct) bool { return s.Id == 42 }) {
		t.Error("the newer session's entry left the requestor")
	}
}

// TestLateEndSparesTheSessionThatReusedItsID (review II, R2-P1-cam-b-02):
// the end of a session the camera lost is applied to that session alone.
// A newer session the camera gave the same id keeps its Signals, its
// recorded offer and its requestor entry, whether the old end is
// delivered late by another goroutine's delivery or a host restarts the
// stream from inside SessionEnded before the vanished callback runs.
// Before, both were applied by (node, endpoint, id) and tore the newer
// session down.
func TestLateEndSparesTheSessionThatReusedItsID(t *testing.T) {
	t.Parallel()
	t.Run("an end announced late by another goroutine's delivery", func(t *testing.T) {
		t.Parallel()
		x := newReuseFixture(t, 42, 43, 42)
		entered, release := make(chan struct{}), make(chan struct{})
		x.s.cfg.Observer.SessionEnded = func(_ context.Context, e SessionEnd) {
			x.ended(context.Background(), e)
			if e.SessionID == 43 {
				close(entered)
				<-release
			}
		}
		x.start(t, "a")
		x.start(t, "b")
		delivered := make(chan struct{})
		go func() {
			defer close(delivered)
			// The camera ends 43: this goroutine delivers its end and
			// holds the delivery in the observer.
			x.s.onSignal(context.Background(), controller.CameraSignal{Kind: controller.CameraSignalEnd, Session: wrdef.WebRTCSessionStruct{Id: 43, PeerNodeId: datatype.NodeID(tNode), PeerEndpointId: datatype.EndpointNumber(tEndpoint)}})
		}()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("the end of 43 was not delivered")
		}
		// The camera rebooted and hands 42 out again: the old 42's end is
		// queued behind the held delivery.
		c := x.start(t, "c")
		close(release)
		select {
		case <-delivered:
		case <-ctx.Done():
			t.Fatal("the held delivery did not finish")
		}
		if got := x.endsOf(42); !slices.Equal(got, []EndCause{EndCause(endCameraRestarted)}) {
			t.Fatalf("ends of 42 = %v, want the old session's camera_restarted", got)
		}
		x.intact(t, c)
	})
	t.Run("a stream restarted from inside SessionEnded", func(t *testing.T) {
		t.Parallel()
		x := newReuseFixture(t, 42, 42)
		var restarted *Session
		x.s.cfg.Observer.SessionEnded = func(_ context.Context, e SessionEnd) {
			x.ended(context.Background(), e)
			if e.SessionID == 42 && restarted == nil {
				restarted = x.start(t, "c")
			}
		}
		x.start(t, "a")
		sliceBReport(x.s.m, false, 42)
		// The camera dropped 42: its end is announced, the host restarts
		// the stream and the camera hands 42 out again, then the vanished
		// callback of the old 42 runs.
		sliceBReport(x.s.m, false)
		if restarted == nil {
			t.Fatal("the dropped session's end was not announced")
		}
		x.intact(t, restarted)
	})
}

// TestOverflowEndSparesTheSessionThatReusedItsID (review II,
// R2-P1-dr-rest-05): a session's Signals overflow, and before the
// overflow's end runs the camera ends that session and hands its id to a
// newer one. The overflow's end acts on the session that overflowed, by
// identity: it sends no EndSession for the id, announces no
// EndSignalOverflow, and leaves the newer session — its Signals, its
// recorded offer, its requestor entry — alone. Before, the end resolved
// the id and ended the newer session.
func TestOverflowEndSparesTheSessionThatReusedItsID(t *testing.T) {
	t.Parallel()
	x := newReuseFixture(t, 42, 42)
	x.s.cfg.Observer.SessionEnded = x.ended
	old := x.start(t, "a")
	// The camera ends 42 and hands it out again.
	x.s.onSignal(context.Background(), controller.CameraSignal{Kind: controller.CameraSignalEnd, Session: wrdef.WebRTCSessionStruct{Id: 42, PeerNodeId: datatype.NodeID(tNode), PeerEndpointId: datatype.EndpointNumber(tEndpoint)}})
	c := x.start(t, "c")
	before := len(x.s.m.io.(routedIO).recorded())

	x.s.signalsOverflowed(old, tTarget, 42) // the overflow of the old 42, run late
	x.s.ending.Wait()

	for _, r := range x.s.m.io.(routedIO).recorded()[before:] {
		if r.command == callEndSession {
			t.Errorf("EndSession %+v sent for the newer session that reused id 42", r.fields)
		}
	}
	if got := x.endsOf(42); slices.Contains(got, EndCause(endSignalOverflow)) {
		t.Errorf("ends of 42 = %v: the old session's overflow was announced for the newer one", got)
	}
	x.intact(t, c)
}
