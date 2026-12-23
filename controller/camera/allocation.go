// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

// What the allocations of the three stream kinds have in common.

import (
	"context"
)

// hold leases a stream the camera just allocated, and gives it back unless the
// request succeeds: the caller of a failed one has no id for a release.
func (m *manager) hold(t target, s allocatedStream, scope *allocationScope) {
	lease := m.leases.allocated(t, s)
	scope.returnOnFailure(func(ctx context.Context) error { return m.deallocate(ctx, t, lease) })
}

// matchedStream is the stream id the camera answered an allocation with
// although it was there already (§11.2.8.1, §11.2.8.4, §11.2.8.8), read again,
// as the allocation may have changed it.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:818-859
// at 0bd06f2.
func matchedStream[S allocatedStream](ctx context.Context, m *manager, t target, ref streamRef, listed func(*cameraState) []S) (S, error) {
	var none S
	st, err := m.io.readCameraState(ctx, t)
	if err != nil {
		return none, err
	}
	if st != nil {
		for _, s := range known(&m.leases, t, listed(st)) {
			if s.ref() == ref {
				return s, nil
			}
		}
	}
	command := map[StreamKind]string{StreamVideo: "VideoStreamAllocate", StreamAudio: "AudioStreamAllocate", StreamSnapshot: "SnapshotStreamAllocate"}[ref.kind]
	return none, stackError("%s returned stream %d, and the camera has no such stream now", command, ref.id)
}

// lists reports whether a stream of the list is ref.
func lists[S allocatedStream](streams []S, ref streamRef) bool {
	for _, s := range streams {
		if s.ref() == ref {
			return true
		}
	}
	return false
}

// refusedAllocation reads the camera's refusal of an allocation that another
// one may follow: the reaction is reactUnservable or reactCapacity then. Any
// other refusal ends the request with the error returned, outside's with the
// status when the camera found the request itself wrong.
func refusedAllocation(err error, outside func() *IncompatibleError) (ladderReaction, error) {
	status, ok := deviceStatusOf(err)
	reaction := ladderReactionOf(status, ok)
	switch {
	case isTyped(err) || reaction == reactRethrow:
		return reactRethrow, err
	case reaction == reactIncompatible:
		e := outside()
		e.DeviceStatus = &status
		return reaction, e
	}
	return reaction, nil
}
