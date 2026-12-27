// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/contract"
)

// streamRoom makes room on a camera for one video request, by freeing streams
// nobody uses, and has the scope allocate them again unless the request comes
// to need the room ([streamRoom.spend]).
//
// The order of the victims, and what becomes of a refused or a failed one,
// mirror matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:1700-1959 at
// 9df552b.
type streamRoom struct {
	m     *manager
	t     target
	scope *allocationScope
	// bounds are the request's: a video stream within them could serve it as
	// the last resort.
	bounds       *videoCallerBounds
	priorities   []csdef.StreamUsageEnum
	maxPixelRate ceiling

	// video and snapshots are the streams on the camera now.
	video     []allocatedVideoStream
	snapshots []allocatedSnapshotStream
	// refused are the ones the camera would not free.
	refused map[streamRef]bool
	freed   []*freedStream
}

// freedStream is a stream the request evicted.
type freedStream struct {
	stream allocatedStream
	// spend keeps the scope from allocating it again.
	spend func()

	once  sync.Once
	again allocatedStream
}

// make frees one stream, false when there is none left to free.
func (r *streamRoom) make(ctx context.Context) bool {
	for {
		victim := r.victim()
		if victim == nil {
			return false
		}
		if r.free(ctx, victim) {
			return true
		}
	}
}

// victim is the stream that is missed least: ours before another controller's;
// of either a snapshot stream before a video stream; and of video one that
// could not serve this request, then ours that could. Another controller's
// that could stays, as the request may come to share it.
func (r *streamRoom) victim() allocatedStream {
	for _, ours := range []bool{true, false} {
		if s := r.snapshotVictim(ours); s != nil {
			return *s
		}
		if v := r.videoVictim(ours, false); v != nil {
			return *v
		}
		if !ours {
			break
		}
		if v := r.videoVictim(ours, true); v != nil {
			return *v
		}
	}
	return nil
}

// videoCandidate reports whether victim could come to choose a video stream:
// one the camera would let go, and not another controller's the request may
// share.
func (r *streamRoom) videoCandidate(s *allocatedVideoStream) bool {
	return isDeallocatableVideoStream(s) && (r.m.leases.owns(r.t, s.ref()) || !satisfiesVideoCallerBounds(s, r.bounds))
}

func (r *streamRoom) snapshotVictim(ours bool) *allocatedSnapshotStream {
	return chooseSnapshotStreamToFree(slices.DeleteFunc(slices.Clone(r.snapshots), func(s allocatedSnapshotStream) bool {
		return r.refused[s.ref()] || r.m.ownsSnapshotStream(r.t, s) != ours
	}), r.maxPixelRate)
}

func (r *streamRoom) videoVictim(ours, servable bool) *allocatedVideoStream {
	owned := func(s *allocatedVideoStream) bool { return r.m.leases.owns(r.t, s.ref()) }
	return chooseEvictionVictim(slices.DeleteFunc(slices.Clone(r.video), func(s allocatedVideoStream) bool {
		return r.refused[s.ref()] || owned(&s) != ours || satisfiesVideoCallerBounds(&s, r.bounds) != servable
	}), r.priorities, owned)
}

// free deallocates the victim and reports whether there is room now. A stream
// the camera does not know is gone by somebody else's doing: that is room, but
// no eviction to announce or to undo.
func (r *streamRoom) free(ctx context.Context, victim allocatedStream) bool {
	m, ref := r.m, victim.ref()
	if ref.kind == StreamVideo && !m.leases.owns(r.t, ref) {
		m.log.InfoContext(ctx, "camera.video.evict_foreign", slog.Uint64("node_id", uint64(r.t.nodeID)), slog.Int("stream_id", int(ref.id)))
	}
	err := m.io.deallocate(ctx, r.t, ref.kind, ref.id)
	if err != nil && !statusIs(err, contract.StatusNotFound) {
		m.log.Info("camera.deallocate.refused", slog.String("kind", string(ref.kind)), slog.Int("stream_id", int(ref.id)), slog.Any("err", err))
		if r.refused == nil {
			r.refused = map[streamRef]bool{}
		}
		r.refused[ref] = true
		return false
	}
	m.leases.drop(r.t, ref)
	r.video = slices.DeleteFunc(r.video, func(s allocatedVideoStream) bool { return s.ref() == ref })
	r.snapshots = slices.DeleteFunc(r.snapshots, func(s allocatedSnapshotStream) bool { return s.ref() == ref })
	if err == nil {
		m.events.streamEvicted(StreamEvicted{NodeID: r.t.nodeID, Endpoint: r.t.endpointID, Kind: ref.kind, StreamID: ref.id})
		f := &freedStream{stream: victim}
		f.spend = r.scope.returnUnlessSpent(func(ctx context.Context) error { r.restore(ctx, f); return nil })
		r.freed = append(r.freed, f)
	}
	return true
}

// spend keeps the room: the request uses it.
func (r *streamRoom) spend() {
	for _, f := range r.freed {
		f.spend()
	}
}

// evicted are the ids of the video streams the request evicted, nil for none.
func (r *streamRoom) evicted() []uint16 {
	var ids []uint16
	for _, f := range r.freed {
		if ref := f.stream.ref(); ref.kind == StreamVideo {
			ids = append(ids, ref.id)
		}
	}
	return ids
}

// servable are the evicted video streams the request could have shared.
func (r *streamRoom) servable() []allocatedVideoStream {
	var out []allocatedVideoStream
	for _, f := range r.freed {
		if s, ok := f.stream.(allocatedVideoStream); ok && satisfiesVideoCallerBounds(&s, r.bounds) {
			out = append(out, s)
		}
	}
	return out
}

// takeBack has the camera allocate an evicted stream again now, nil when it
// did not.
func (r *streamRoom) takeBack(ctx context.Context, ref streamRef) allocatedStream {
	for _, f := range r.freed {
		if f.stream.ref() == ref {
			return r.restore(ctx, f)
		}
	}
	return nil
}

// restore allocates the equivalent of an evicted stream, once, whoever asks
// first. A failure is logged.
func (r *streamRoom) restore(ctx context.Context, f *freedStream) allocatedStream {
	f.once.Do(func() {
		again, err := r.m.allocateAgain(ctx, r.t, f.stream)
		if err != nil {
			ref := f.stream.ref()
			r.m.log.WarnContext(ctx, "camera."+string(ref.kind)+".restore_failed", slog.Uint64("node_id", uint64(r.t.nodeID)), slog.Int("stream_id", int(ref.id)), slog.Any("err", err))
			return
		}
		f.again = again
	})
	return f.again
}

// allocateAgain has the camera allocate a stream like the freed one, s, and
// leases it here. nil: the id in the answer is one the camera had before, so
// there is nothing new.
func (m *manager) allocateAgain(ctx context.Context, t target, s allocatedStream) (allocatedStream, error) {
	st, err := m.io.readCameraState(ctx, t)
	if err != nil {
		return nil, err
	}
	var again allocatedStream
	switch s := s.(type) {
	case allocatedVideoStream:
		s.videoStreamID, err = m.io.allocateVideo(ctx, t, videoAllocateRequest(s.streamUsage, envelopeOfVideoStream(s)))
		s.referenceCount = 0
		again = s
	case allocatedSnapshotStream:
		s.snapshotStreamID, err = m.io.allocateSnapshot(ctx, t, csdef.SnapshotStreamAllocateRequest{
			ImageCodec: s.imageCodec, MaxFrameRate: uint16(s.frameRate), //nolint:gosec // G115: reported as uint16
			MinResolution: wireResolution(s.minResolution), MaxResolution: wireResolution(s.maxResolution),
			Quality:          uint8(s.quality), //nolint:gosec // G115: reported as uint8
			WatermarkEnabled: wireFlag(s.overlays.watermark), OsdEnabled: wireFlag(s.overlays.osd),
		})
		s.referenceCount = 0
		again = s
	}
	if err != nil {
		return nil, err
	}
	if st != nil && st.stream(again.ref()) != nil {
		return nil, nil
	}
	m.leases.allocated(t, again)
	return again, nil
}

// ownsSnapshotStream is leases.owns with the stream's parameters compared as
// well: ids come round again, and by the id alone another controller's stream
// could pass for ours.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1822-1844
// at 9df552b.
func (m *manager) ownsSnapshotStream(t target, reported allocatedSnapshotStream) bool {
	a, ok := m.leases.own(t, reported.ref()).(allocatedSnapshotStream)
	return ok && a.imageCodec == reported.imageCodec && a.minResolution == reported.minResolution && a.maxResolution == reported.maxResolution
}
