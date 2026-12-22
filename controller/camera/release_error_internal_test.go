// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"errors"
	"testing"
)

// TestReleaseReturnsFailedEnds: an EndSession that fails is returned by
// the owner's release and by the shutdown's stop, not only logged; the
// session stays tracked, so the next attempt reaches it (review #151).
func TestReleaseReturnsFailedEnds(t *testing.T) {
	t.Parallel()
	errUnreachable := errors.New("device unreachable")
	fail := true
	m, _, _ := managerWith(fixtureState(), func(r *recordedInvoke) (any, error) {
		if r.command == callEndSession && fail {
			return nil, errUnreachable
		}
		return sliceBAnswers{video: 9, offer: 42}.respond(r)
	})
	sliceBMustStart(t, m, "conn-1")
	if err := m.releaseConnection(sliceBCtx, "conn-1"); !errors.Is(err, errUnreachable) {
		t.Fatalf("releaseConnection = %v, want the failed EndSession", err)
	}
	if err := m.stopAll(sliceBCtx); !errors.Is(err, errUnreachable) {
		t.Fatalf("stopAll = %v, want the failed EndSession", err)
	}
	fail = false
	if err := m.stopAll(sliceBCtx); err != nil {
		t.Fatalf("stopAll after the device answered = %v", err)
	}
}
