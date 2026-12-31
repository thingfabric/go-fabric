// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// releaseFixture is a service over a camera that has the session 42 of conn-1
// and refuses its EndSession until answers is set.
type releaseFixture struct {
	*reuseFixture
	clk     *clocktest.Fake
	answers bool
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	x := &releaseFixture{reuseFixture: newReuseFixture(t)}
	clk, ok := x.s.m.clk.(*clocktest.Fake)
	if !ok {
		t.Fatalf("clock %T", x.s.m.clk)
	}
	x.clk = clk
	x.f.respond = func(command string) (any, error) {
		x.f.mu.Lock()
		defer x.f.mu.Unlock()
		if command != callEndSession {
			return wpdef.ProvideOfferResponse{WebRtcSessionId: 42}, nil
		}
		if !x.answers {
			return nil, errors.New("camera unreachable")
		}
		return struct{}{}, nil
	}
	x.s.m = newManager(&fakeIO{state: fixtureState(), respond: sliceBNumbering()}, x.s.ps, x.s, clk, x.s.log)
	x.s.reported = x.s.reconcile
	x.s.cfg.Observer.SessionEnded = x.ended
	x.start(t, "a")
	x.f.setCamera(datatype.EndpointNumber(tEndpoint), []sessionPeer{{42, datatype.NodeID(psServer)}})
	x.f.batch() // the first sweep spares a session in use
	if n := x.sent(); n != 0 {
		t.Fatalf("%d EndSessions of a session in use", n)
	}
	return x
}

// sent is how many EndSessions reached the camera.
func (x *releaseFixture) sent() (n int) {
	for _, c := range x.f.callsNow() {
		if strings.HasPrefix(c, callEndSession+":") {
			n++
		}
	}
	return n
}

func (x *releaseFixture) answer() {
	x.f.mu.Lock()
	x.answers = true
	x.f.mu.Unlock()
}

// TestReleasedSessionIsEndedLater: a session whose end failed at its owner's
// release stays known and is ended after a later report of the camera, announced
// as the release it is.
func TestReleasedSessionIsEndedLater(t *testing.T) {
	t.Parallel()
	x := newReleaseFixture(t)
	if err := x.s.Release(t.Context(), OwnerOf("conn-1")); err == nil {
		t.Fatal("Release returned nil for a refused EndSession")
	}
	if got := x.endsOf(42); len(got) != 0 || !x.s.m.sessions.knows(sessionKey{tTarget, 42}) {
		t.Fatalf("ends %v after the failure, want none and the session still known", got)
	}
	x.f.batch() // refused again
	x.answer()
	x.f.batch() // too early for the next attempt
	if n := x.sent(); n != 2 {
		t.Fatalf("%d EndSessions, want the release's and the first retry", n)
	}
	x.clk.Advance(leftoverSweepRetryDelay)
	x.f.batch()
	if got := x.endsOf(42); x.sent() != 3 || !slices.Equal(got, []EndCause{EndReleased}) {
		t.Errorf("%d EndSessions, ends %v; want 3 and one release", x.sent(), got)
	}
	if x.s.m.sessions.knows(sessionKey{tTarget, 42}) || len(x.f.sessions()) != 0 {
		t.Error("the ended session left a record")
	}
}

// TestReleaseRetriesAreBounded: a camera that never ends the session is asked as
// often as for any leftover, and the session can still be stopped by its id.
func TestReleaseRetriesAreBounded(t *testing.T) {
	t.Parallel()
	x := newReleaseFixture(t)
	_ = x.s.Release(t.Context(), OwnerOf("conn-1"))
	for range 10 {
		x.f.batch()
		x.clk.Advance(leftoverSweepRetryDelay)
	}
	if n := x.sent(); n != 1+maxFailedLeftoverSweeps {
		t.Errorf("%d EndSessions, want the release's and %d", n, maxFailedLeftoverSweeps)
	}
	x.answer()
	if ended, err := x.s.m.stopStream(t.Context(), tTarget, 42, ""); !ended || err != nil {
		t.Errorf("stop by id: %v, %v", ended, err)
	}
}

// TestReleaseRetrySparesANewerSession: once the camera dropped the released
// session and gave its id to a new one, the retry leaves that one alone.
func TestReleaseRetrySparesANewerSession(t *testing.T) {
	t.Parallel()
	x := newReleaseFixture(t)
	_ = x.s.Release(t.Context(), OwnerOf("conn-1"))
	newer := x.start(t, "b")
	x.answer()
	x.f.batch()
	if n := x.sent(); n != 1 {
		t.Errorf("%d EndSessions, want the release's alone", n)
	}
	x.intact(t, newer)
}
