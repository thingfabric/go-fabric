// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/CameraStreamManager.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// unreportedLeaseGrace is how long a stream this controller allocated is
// handed out again although the camera does not list it: a camera answers
// an allocation before its list has the stream, and the next request would
// allocate the same stream once more. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:339-343 at
// 0bd06f2.
const unreportedLeaseGrace = 10 * time.Second

// streamRef names one stream of a camera endpoint: stream ids are counted
// per kind.
type streamRef struct {
	kind StreamKind
	id   uint16
}

// allocatedStream is a stream of any of the three kinds, as a camera lists
// it or as this controller allocated it.
type allocatedStream interface {
	ref() streamRef
	references() int
}

func (s allocatedVideoStream) ref() streamRef { return streamRef{StreamVideo, s.videoStreamID} }
func (s allocatedAudioStream) ref() streamRef { return streamRef{StreamAudio, s.audioStreamID} }
func (s allocatedSnapshotStream) ref() streamRef {
	return streamRef{StreamSnapshot, s.snapshotStreamID}
}

func (s allocatedVideoStream) references() int    { return s.referenceCount }
func (s allocatedAudioStream) references() int    { return s.referenceCount }
func (s allocatedSnapshotStream) references() int { return s.referenceCount }

// streamLease is the record of a stream this controller handed out, from
// then until the camera or this controller lets the stream go. The camera
// reissues freed ids, so a lease is known by its address, not by its ref.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraTypes.ts:96-121 at 0bd06f2.
type streamLease struct {
	// ref does not change; the fields below are guarded by leases.mu.
	ref streamRef
	// stream is the camera's report of the stream, or the allocation that
	// stands in for it until the report arrives.
	stream allocatedStream
	// ours: allocated in this run of the process, so a request may free the
	// stream without anyone asking for it.
	ours bool
	// shadowUntil is the instant until which the lease may stand in for a
	// report; zero for a stream this controller did not allocate.
	shadowUntil time.Time
	reported    bool
}

// leases are the streams this controller handed out, per endpoint in the
// order they were handed out last: that is the order the streams a camera
// has not reported yet are offered for reuse in.
type leases struct {
	clk clock.Clock

	mu   sync.Mutex
	held map[target][]*streamLease
}

// find is the lease of the stream, nil for none; the caller holds mu.
func (l *leases) find(t target, ref streamRef) *streamLease {
	for _, lease := range l.held[t] {
		if lease.ref == ref {
			return lease
		}
	}
	return nil
}

// remove drops the leases that match; the caller holds mu.
func (l *leases) remove(t target, match func(*streamLease) bool) {
	left := slices.DeleteFunc(l.held[t], match)
	if len(left) == 0 {
		delete(l.held, t)
		return
	}
	l.held[t] = left
}

// put makes lease the last of its endpoint, in place of an earlier one
// under its ref; the caller holds mu.
func (l *leases) put(t target, lease *streamLease) {
	l.remove(t, func(o *streamLease) bool { return o.ref == lease.ref })
	if l.held == nil {
		l.held = map[target][]*streamLease{}
	}
	l.held[t] = append(l.held[t], lease)
}

// allocated leases a stream this controller just allocated. Mirrors
// matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:716-730 at
// 0bd06f2.
func (l *leases) allocated(t target, s allocatedStream) *streamLease {
	l.mu.Lock()
	defer l.mu.Unlock()
	lease := &streamLease{ref: s.ref(), stream: s, ours: true, shadowUntil: l.clk.Now().Add(unreportedLeaseGrace)}
	l.put(t, lease)
	return lease
}

// reused leases a stream handed out as it is and reports whether this
// controller allocated it; a lease the stream has keeps its grace window
// and what the camera reported. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:732-746, :883-907
// at 0bd06f2.
func (l *leases) reused(t target, s allocatedStream) (ours bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lease := l.find(t, s.ref())
	if lease == nil {
		lease = &streamLease{ref: s.ref(), reported: true}
	}
	lease.stream = s
	l.put(t, lease)
	return lease.ours
}

// reconcile applies the camera's list of streams: a lease goes when the
// camera listed its stream before and does not now. A stream it has not
// listed yet keeps its lease, however long that takes. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:748-771 at
// 0bd06f2.
func (l *leases) reconcile(t target, st *cameraState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.remove(t, func(lease *streamLease) bool {
		named := st.stream(lease.ref) != nil
		gone := lease.reported && !named
		lease.reported = lease.reported || named
		return gone
	})
}

// drop forgets the lease of the stream.
func (l *leases) drop(t target, ref streamRef) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.remove(t, func(o *streamLease) bool { return o.ref == ref })
}

// dropLease drops this very lease: the answer to a give-back can come when
// the camera has issued the id again and a newer lease holds it, which
// stays. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:860-868 at
// 0bd06f2.
func (l *leases) dropLease(t target, lease *streamLease) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.remove(t, func(o *streamLease) bool { return o == lease })
}

// forgetNode drops every lease of a node that left the fabric: they are
// dead state, which a camera commissioned later under the same node id
// would inherit as this controller's allocations. matterjs-server drops
// such a node's sessions only (CameraStreamManager.ts:2297-2300 at
// 0bd06f2) and keeps its leases; dropping them is the module's own
// rule.
func (l *leases) forgetNode(nodeID datatype.NodeID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for t := range l.held {
		if t.nodeID == nodeID {
			delete(l.held, t)
		}
	}
}

// own is the stream as this controller allocated it, nil when it did not.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:909-914 at
// 0bd06f2.
func (l *leases) own(t target, ref streamRef) allocatedStream {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease := l.find(t, ref); lease != nil && lease.ours {
		return lease.stream
	}
	return nil
}

// owns reports whether this controller allocated the stream.
func (l *leases) owns(t target, ref streamRef) bool { return l.own(t, ref) != nil }

// unreported are the streams of kind S this controller allocated and the
// camera's list, reported, lacks, each while its grace lasts. Mirrors
// matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:773-816 at
// 0bd06f2.
func unreported[S allocatedStream](l *leases, t target, reported []S) []S {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clk.Now()
	var out []S
	for _, lease := range l.held[t] {
		s, ofKind := lease.stream.(S)
		if ofKind && now.Before(lease.shadowUntil) && !slices.ContainsFunc(reported, func(r S) bool { return r.ref() == lease.ref }) {
			out = append(out, s)
		}
	}
	return out
}

// known are the streams the camera reports and, after them, the ones it
// does not report yet.
func known[S allocatedStream](l *leases, t target, reported []S) []S {
	return append(slices.Clone(reported), unreported(l, t, reported)...)
}
