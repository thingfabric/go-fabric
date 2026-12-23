// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"slices"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/datatype"
)

// tracked is a registry with the sessions ids tracked, told in order.
func tracked(t *testing.T, announce func(cameraSessionEnded), ids ...uint16) *sessionRegistry {
	t.Helper()
	r := newSessionRegistry(announce, func(*lifecycle, sessionEndCause) {})
	for _, id := range ids {
		p := beginAt(r, datatype.NodeID(regNode), datatype.EndpointNumber(regEndpoint), "conn-1", "")
		r.established(p, id)
		if got := r.track(p); got != trackAccepted {
			t.Fatalf("track %d = %v", id, got)
		}
		r.finish(p)
	}
	return r
}

func regKey(id uint16) sessionKey {
	return sessionKey{target{datatype.NodeID(regNode), datatype.EndpointNumber(regEndpoint)}, id}
}

// TestRegistryAnnouncesOneAtATime: an end decided while another is
// announced — on another goroutine, or by the announcement itself — is
// announced after it, and its caller does not wait.
func TestRegistryAnnouncesOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ended []uint16
		var r *sessionRegistry
		release := make(chan struct{})
		r = tracked(t, func(e cameraSessionEnded) {
			if e.id == 1 {
				r.peerEnded(regKey(2), 0, false)
				<-release
			}
			ended = append(ended, e.id)
		}, 1, 2, 3)
		go r.peerEnded(regKey(1), 0, false)
		synctest.Wait()
		r.peerEnded(regKey(3), 0, false)
		close(release)
		synctest.Wait()
		if !slices.Equal(ended, []uint16{1, 2, 3}) {
			t.Fatalf("announced %v, want [1 2 3]", ended)
		}
	})
}

// TestRegistryAfterAPanickingAnnouncement: the panic reaches the caller, and
// the registry goes on announcing.
func TestRegistryAfterAPanickingAnnouncement(t *testing.T) {
	t.Parallel()
	var ended []uint16
	r := tracked(t, func(e cameraSessionEnded) {
		if e.id == 1 {
			panic("announce")
		}
		ended = append(ended, e.id)
	}, 1, 2)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		r.peerEnded(regKey(1), 0, false)
	}()
	r.peerEnded(regKey(2), 0, false)
	if !slices.Equal(ended, []uint16{2}) {
		t.Fatalf("announced %v, want [2]", ended)
	}
}
