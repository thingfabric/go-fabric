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

// resolvedStream is the stream a track got: its id, what it delivers and how
// it came to serve. degraded: the stream misses the envelope the controller
// would have allocated, either because the ladder ended there or because the
// camera returned one it had; evicted is the video streams the request
// deallocated; budgetNarrowed the first window's ceilings the encoder budget
// gave up (allocate path only).
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:182-192
// at 0bd06f2.
type resolvedStream struct {
	streamID       uint16
	video          *videoEnvelope
	audio          *audioEnvelope
	provenance     Provenance
	degraded       bool
	evicted        []uint16
	budgetNarrowed *videoBudgetNarrowing
}

// envelopeOfVideoStream is what an allocated stream delivers; its overlays
// stay as the camera reports them, so a restore sends a conformant
// allocate. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:175-188 at
// 0bd06f2.
func envelopeOfVideoStream(s allocatedVideoStream) videoEnvelope {
	return videoEnvelope{
		overlays: s.overlays, codec: s.videoCodec,
		minResolution: s.minResolution, maxResolution: s.maxResolution,
		minFrameRate: s.minFrameRate, maxFrameRate: s.maxFrameRate,
		minBitRate: s.minBitRate, maxBitRate: s.maxBitRate, keyFrameInterval: s.keyFrameInterval,
	}
}

// allocatedVideoStreamOf builds the entry of a new stream from the request, as
// the response has nothing but the id. It serves until the camera reports the
// stream.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:190-205
// at 0bd06f2.
func allocatedVideoStreamOf(id uint16, usage csdef.StreamUsageEnum, e videoEnvelope) allocatedVideoStream {
	return allocatedVideoStream{
		videoStreamID: id, streamUsage: usage, videoCodec: e.codec,
		minResolution: e.minResolution, maxResolution: e.maxResolution,
		minFrameRate: e.minFrameRate, maxFrameRate: e.maxFrameRate,
		minBitRate: e.minBitRate, maxBitRate: e.maxBitRate,
		keyFrameInterval: e.keyFrameInterval, overlays: e.overlays,
	}
}

// videoAllocateRequest is the VideoStreamAllocate of a window.
func videoAllocateRequest(usage csdef.StreamUsageEnum, e videoEnvelope) csdef.VideoStreamAllocateRequest {
	return csdef.VideoStreamAllocateRequest{
		StreamUsage: usage, VideoCodec: e.codec,
		MinFrameRate: uint16(e.minFrameRate), MaxFrameRate: uint16(e.maxFrameRate), //nolint:gosec // G115: the plan keeps frame rates within uint16
		MinResolution: wireResolution(e.minResolution), MaxResolution: wireResolution(e.maxResolution),
		MinBitRate: uint32(e.minBitRate), MaxBitRate: uint32(e.maxBitRate), //nolint:gosec // G115: the plan keeps bit rates within uint32
		KeyFrameInterval: uint16(e.keyFrameInterval), //nolint:gosec // G115: keyFrameIntervalMS
		WatermarkEnabled: wireFlag(e.overlays.watermark), OsdEnabled: wireFlag(e.overlays.osd),
	}
}

// knownVideoCodecs are the codecs with a wire name, used when a camera states
// no trade-off points.
// Mirrors matterjs-server packages/ws-controller/src/camera/wireNames.ts:76-78
// at 0bd06f2.
var knownVideoCodecs = []csdef.VideoCodecEnum{csdef.VideoCodecH264, csdef.VideoCodecHevc, csdef.VideoCodecVvc, csdef.VideoCodecAv1}

// requireCodecCandidates refuses an empty narrowing; device is the set
// before it. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:237-252 at
// 0bd06f2.
func requireCodecCandidates(narrowed, before []csdef.VideoCodecEnum, requested []string) ([]csdef.VideoCodecEnum, error) {
	if len(narrowed) == 0 {
		return nil, &IncompatibleError{Reason: ReasonCodec, Track: TrackVideo, Device: videoCodecNamesOf(before), Requested: requested}
	}
	return narrowed, nil
}

// preferredVideoCodec chooses among the codecs of the camera's trade-off
// points, or among all known ones if it states none. First the codecs the
// offer cannot decode go, then those the caller did not ask for; the caller's
// order wins. When either step leaves no codec, that is the refusal; a codec
// the offer names but whose decode ceiling it cannot read is a level problem.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:253-286
// at 0bd06f2.
func preferredVideoCodec(deviceCodecs []csdef.VideoCodecEnum, sdp *sdpVideoConstraints, hintCodecs []string) (csdef.VideoCodecEnum, error) {
	candidates := deviceCodecs
	if len(candidates) == 0 {
		candidates = knownVideoCodecs
	}
	if sdp != nil {
		if decodable, unreadable, ok := decodableVideoCodecs(sdp); ok {
			var narrowed []csdef.VideoCodecEnum
			for _, c := range candidates {
				if slices.Contains(decodable, VideoCodecName(c)) {
					narrowed = append(narrowed, c)
				}
			}
			if len(narrowed) == 0 && slices.ContainsFunc(candidates, func(c csdef.VideoCodecEnum) bool { return slices.Contains(unreadable, VideoCodecName(c)) }) {
				return 0, &IncompatibleError{Reason: ReasonLevel, Track: TrackVideo, Device: videoCodecNamesOf(candidates), Requested: slices.Clone(unreadable)}
			}
			var err error
			if candidates, err = requireCodecCandidates(narrowed, candidates, append(slices.Clone(decodable), unreadable...)); err != nil {
				return 0, err
			}
		}
	}
	if hintCodecs != nil {
		var preferred []csdef.VideoCodecEnum
		for _, name := range hintCodecs {
			if i := slices.IndexFunc(candidates, func(c csdef.VideoCodecEnum) bool { return VideoCodecName(c) == name }); i >= 0 {
				preferred = append(preferred, candidates[i])
			}
		}
		var err error
		if candidates, err = requireCodecCandidates(preferred, candidates, hintCodecs); err != nil {
			return 0, err
		}
	}
	if len(candidates) == 0 {
		return csdef.VideoCodecH264, nil
	}
	return candidates[0], nil
}

// videoRequest is one video track to resolve.
type videoRequest struct {
	t             target
	usage         csdef.StreamUsageEnum
	limits        selectedVideoCodecLimits
	hints         *videoHints
	allowEviction bool
}

// freedRoom is what one make-room step did: the camera refused; the stream was
// gone already (NOT_FOUND), which makes room without an eviction by this
// request; or this request evicted it.
type freedRoom struct {
	streamID uint16
	outcome  roomOutcome
	spend    func()
	// restore allocates the freed video stream's equivalent once, whoever
	// calls first; nil for a snapshot stream.
	restore func(context.Context) *allocatedVideoStream
}

type roomOutcome uint8

const (
	roomRefused roomOutcome = iota
	roomGone
	roomEvicted
)

// resolveVideoStream resolves a video track alone, under the endpoint lock
// and its own scope. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:1059-1071 at
// 0bd06f2.
func (m *manager) resolveVideoStream(ctx context.Context, req videoRequest) (*resolvedStream, error) {
	return withEndpointLock(ctx, m, req.t, func() (*resolvedStream, error) {
		return withAllocationScope(ctx, m, func(s *allocationScope) (*resolvedStream, error) {
			return m.resolveVideoStreamLocked(ctx, req, s)
		})
	})
}

// resolveVideoStreamLocked tries five ways to a stream, in the order of what
// they cost others: an existing stream; a new one the free encoder budget can
// carry; a new one of a smaller window; with allowEviction, a new one in the
// place of an unused stream; and at the end an existing stream outside the
// envelope, which is degraded. The caller's bounds hold in all of them. It
// needs the endpoint's lock, and the scope is its caller's.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1085-1427
// at 0bd06f2.
func (m *manager) resolveVideoStreamLocked(ctx context.Context, req videoRequest, scope *allocationScope) (*resolvedStream, error) { //nolint:gocognit,gocyclo,funlen // one function, as the source is: split, the order of its rungs would hide
	t, usage, codec := req.t, req.usage, req.limits.codec
	st, err := m.requireState(ctx, t)
	if err != nil {
		return nil, err
	}
	deviceCodecs := st.codecs()
	incompatible := func(reason IncompatibleReason) *IncompatibleError {
		return &IncompatibleError{Reason: reason, Track: TrackVideo, Device: videoCodecNamesOf(deviceCodecs), Requested: []string{VideoCodecName(codec)}}
	}
	if len(deviceCodecs) > 0 && !slices.Contains(deviceCodecs, codec) {
		return nil, incompatible(ReasonCodec)
	}
	var stated overlayBounds
	if req.hints != nil {
		stated = req.hints.overlays
	}
	sel := resolveOverlays(stated, supportOf(st.features))
	if sel.unsupported != 0 {
		// An overlay field needs its feature, WMARK or OSD; the camera answers
		// INVALID_COMMAND to one without it (§11.2.8.4).
		e := incompatible(ReasonFeature)
		e.Feature = featureName(sel.unsupported)
		return nil, e
	}
	caps := videoCapabilities{sensor: resolution{1920, 1080}, maxFrameRate: 30, rateDistortionPoints: st.rateDistortionPoints, maxNetworkBandwidth: st.maxNetworkBandwidth}
	if st.sensor != nil {
		caps.sensor = resolution{st.sensor.width, st.sensor.height}
		caps.maxFrameRate = st.sensor.maxFPS
	}
	if st.minViewport != nil {
		caps.minViewport = *st.minViewport
	}
	selection := computeVideoEnvelope(videoEnvelopeArgs{capabilities: caps, limits: req.limits, hints: req.hints, overlays: sel.overlays})
	if selection.plan == nil {
		e := incompatible(ReasonBounds)
		e.Bound = selection.unsatisfiable
		return nil, e
	}
	plan := selection.plan
	// The ladder's own lists: what it frees goes from these, st stays as read.
	// The snapshot streams include those not reported yet, as a start can
	// follow a snapshot faster than the report does.
	liveStreams := slices.Clone(st.video)
	liveSnapshots := known(&m.leases, t, st.snapshot)
	// Without a report there is no reference count, so these are neither freed
	// nor named as occupying.
	unlisted := unreported(&m.leases, t, liveStreams)
	bounds := newVideoCallerBounds(req.limits, req.hints)
	candidates := func() []allocatedVideoStream { return append(slices.Clone(liveStreams), unlisted...) }
	fitsBudget := func(without *allocatedVideoStream) func(videoEnvelope) bool {
		return func(window videoEnvelope) bool {
			streams := slices.DeleteFunc(candidates(), func(s allocatedVideoStream) bool {
				return without != nil && s.videoStreamID == without.videoStreamID
			})
			free, ok := freeEncodedPixelRate(videoPixelRateBudget{maxEncodedPixelRate: st.maxEncodedPixelRate, videoStreams: streams, snapshotStreams: liveSnapshots})
			return !ok || float64(encodedPixelRate(window)) <= free
		}
	}
	preferred := preferredUsage{usage: usage, set: true}
	if reused := findReusableVideoStream(candidates(), plan, &bounds, func(c *allocatedVideoStream) (int, bool) {
		w, ok := firstVideoWindow(plan, fitsBudget(c))
		return w.maxFrameRate, ok
	}, preferred); reused != nil {
		r := *reused
		env := envelopeOfVideoStream(r)
		return &resolvedStream{streamID: r.videoStreamID, video: &env, provenance: existingStreamProvenance(m.leases.reused(t, r))}, nil
	}

	search := newVideoWindowSearch(plan, fitsBudget(nil), 0)
	// Of another controller's streams, those the last rung may need are not
	// evicted; no stream is a candidate twice.
	videoCandidates := slices.DeleteFunc(slices.Clone(liveStreams), func(s allocatedVideoStream) bool {
		return !m.leases.owns(t, s.ref()) && satisfiesVideoCallerBounds(&s, &bounds)
	})
	snapshotCandidates := slices.Clone(liveSnapshots)

	var (
		lastStatus      contract.Status
		hasLastStatus   bool
		answeredOutside *uint16
		freed           []func()
		freedServable   []freedVideo
		evicted         []uint16
	)
	reporting := func(r *resolvedStream) *resolvedStream {
		if len(evicted) > 0 {
			r.evicted = slices.Clone(evicted)
		}
		return r
	}
	freeSnapshot := func(ours bool) bool {
		for {
			group := slices.DeleteFunc(slices.Clone(snapshotCandidates), func(s allocatedSnapshotStream) bool { return m.ownsSnapshotStream(t, s) != ours })
			room := m.freeSnapshotStream(ctx, t, group, st.maxEncodedPixelRate, scope)
			if room == nil {
				return false
			}
			snapshotCandidates = slices.DeleteFunc(snapshotCandidates, func(s allocatedSnapshotStream) bool { return s.snapshotStreamID == room.streamID })
			if room.outcome == roomRefused {
				continue
			}
			liveSnapshots = slices.DeleteFunc(liveSnapshots, func(s allocatedSnapshotStream) bool { return s.snapshotStreamID == room.streamID })
			if room.outcome == roomEvicted {
				freed = append(freed, room.spend)
			}
			return true
		}
	}
	freeVideo := func(ours, servable bool) bool {
		for {
			group := slices.DeleteFunc(slices.Clone(videoCandidates), func(s allocatedVideoStream) bool {
				return m.leases.owns(t, s.ref()) != ours || satisfiesVideoCallerBounds(&s, &bounds) != servable
			})
			room := m.freeAnUnreferencedVideoStream(ctx, t, group, st.streamUsagePriorities, scope)
			if room == nil {
				return false
			}
			videoCandidates = slices.DeleteFunc(videoCandidates, func(s allocatedVideoStream) bool { return s.videoStreamID == room.streamID })
			if room.outcome == roomRefused {
				continue
			}
			liveStreams = slices.DeleteFunc(liveStreams, func(s allocatedVideoStream) bool { return s.videoStreamID == room.streamID })
			if room.outcome == roomEvicted {
				freed = append(freed, room.spend)
				evicted = append(evicted, room.streamID)
				if i := slices.IndexFunc(group, func(s allocatedVideoStream) bool { return s.videoStreamID == room.streamID }); servable && i >= 0 {
					freedServable = append(freedServable, freedVideo{stream: group[i], restore: room.restore})
				}
			}
			return true
		}
	}
	// makeRoom frees one of the streams the request may take. The order is:
	// this controller's own, with those the last rung may need at the end;
	// then another controller's snapshot stream; then its video stream.
	makeRoom := func() bool {
		return freeSnapshot(true) || freeVideo(true, false) || freeVideo(true, true) || freeSnapshot(false) || freeVideo(false, false)
	}
	for {
		move := search.move
		if move.kind == moveGiveUp {
			break
		}
		if move.kind == moveMakeRoom {
			// Only between two asks is room of any use.
			if req.allowEviction && search.asksLeft() > 0 && makeRoom() {
				search.roomMade()
			} else {
				search.noRoom()
			}
			continue
		}
		window := move.window
		id, err := m.io.allocateVideo(ctx, t, videoAllocateRequest(usage, window))
		if err != nil {
			if isTyped(err) {
				return nil, err
			}
			lastStatus, hasLastStatus = deviceStatusOf(err)
			switch ladderReactionOf(lastStatus, hasLastStatus) {
			case reactRethrow:
				return nil, err
			case reactIncompatible:
				e := incompatible(ReasonBounds)
				s := lastStatus
				e.DeviceStatus = &s
				return nil, e
			case reactUnservable:
				search.refuse(refusedUnservable)
			default:
				search.refuse(refusedCapacity)
			}
			continue
		}
		// The id can be that of an existing stream, if that one fits the
		// request (§11.2.8.4).
		if slices.ContainsFunc(candidates(), func(s allocatedVideoStream) bool { return s.videoStreamID == id }) {
			cur, err := streamAfterAllocate(ctx, m, t, id, func(st *cameraState) []allocatedVideoStream { return st.video })
			if err != nil {
				return nil, err
			}
			if cur == nil {
				return nil, stackError("VideoStreamAllocate returned stream %d, and the camera has no such stream now", id)
			}
			if !satisfiesVideoCallerBounds(cur, &bounds) {
				// The camera would return this stream for the next smaller
				// window too.
				m.log.InfoContext(ctx, "camera.video.answered_outside_bounds", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Int("stream_id", int(id)))
				answeredOutside = &id
				break
			}
			within := findReusableVideoStream([]allocatedVideoStream{*cur}, plan, &bounds, func(*allocatedVideoStream) (int, bool) { return window.maxFrameRate, true }, preferredUsage{}) != nil
			env := envelopeOfVideoStream(*cur)
			return reporting(&resolvedStream{streamID: id, video: &env, degraded: !within, provenance: existingStreamProvenance(m.leases.reused(t, *cur))}), nil
		}
		alloc := allocatedVideoStreamOf(id, usage, window)
		lease := m.leases.allocated(t, alloc)
		scope.returnOnFailure(func(ctx context.Context) error { return m.deallocate(ctx, t, lease) })
		for _, spend := range freed {
			spend()
		}
		out := &resolvedStream{streamID: id, video: &window, provenance: ProvenanceAllocated}
		if n, ok := search.budgetNarrowing(window); ok {
			out.budgetNarrowed = &n
		}
		return reporting(out), nil
	}

	// At the end any stream within the caller's bounds will do, also one
	// outside the envelope.
	if d := findDegradedVideoStream(slices.DeleteFunc(candidates(), func(s allocatedVideoStream) bool {
		return answeredOutside != nil && s.videoStreamID == *answeredOutside
	}), &bounds, preferred); d != nil {
		s := *d
		env := envelopeOfVideoStream(s)
		return reporting(&resolvedStream{streamID: s.videoStreamID, video: &env, degraded: true, provenance: existingStreamProvenance(m.leases.reused(t, s))}), nil
	}
	// What would have served here was freed to make room, so it is allocated
	// again.
	servable := make([]allocatedVideoStream, len(freedServable))
	for i, f := range freedServable {
		servable[i] = f.stream
	}
	if d := findDegradedVideoStream(servable, &bounds, preferred); d != nil {
		i := slices.IndexFunc(freedServable, func(f freedVideo) bool { return f.stream.videoStreamID == d.videoStreamID })
		if restored := freedServable[i].restore(ctx); restored != nil {
			env := envelopeOfVideoStream(*restored)
			return reporting(&resolvedStream{streamID: restored.videoStreamID, video: &env, degraded: true, provenance: ProvenanceAllocated}), nil
		}
	}
	if answeredOutside != nil || search.outcome() == refusedUnservable {
		e := incompatible(ReasonBounds)
		if answeredOutside == nil && hasLastStatus {
			s := lastStatus
			e.DeviceStatus = &s
		}
		return nil, e
	}
	occupied := make([]OccupyingStream, 0, len(liveStreams))
	for _, s := range liveStreams {
		occupied = append(occupied, occupying(StreamVideo, s.videoStreamID, s.referenceCount))
	}
	// From the ladder's list, which lacks the snapshot streams this request
	// freed.
	return nil, exhausted(st, append(occupied, encoderHoldingSnapshotStreams(liveSnapshots)...))
}

// freedVideo is a stream the degraded rung could have handed out that the
// request evicted, with its restore.
type freedVideo struct {
	stream  allocatedVideoStream
	restore func(context.Context) *allocatedVideoStream
}

// streamAfterAllocate looks an existing stream up that an allocate returned:
// the camera may have changed it for the request, so its current entry counts;
// nil when it is gone.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:818-859
// at 0bd06f2.
func streamAfterAllocate[S allocatedStream](ctx context.Context, m *manager, t target, id uint16, listed func(*cameraState) []S) (*S, error) {
	st, err := m.io.readCameraState(ctx, t)
	if err != nil || st == nil {
		return nil, err
	}
	for _, s := range known(&m.leases, t, listed(st)) {
		if s.ref().id == id {
			return &s, nil
		}
	}
	return nil, nil
}

// freeAnUnreferencedVideoStream deallocates one unreferenced video stream of
// streams (chooseEvictionVictim) and returns its room, nil when there was
// none. If the request fails, or has no use for the room, a stream with the
// same parameters takes its place, with another id.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1655-1714
// at 0bd06f2.
func (m *manager) freeAnUnreferencedVideoStream(ctx context.Context, t target, streams []allocatedVideoStream, priorities []csdef.StreamUsageEnum, scope *allocationScope) *freedRoom {
	ours := func(s *allocatedVideoStream) bool { return m.leases.owns(t, s.ref()) }
	v := chooseEvictionVictim(streams, priorities, ours)
	if v == nil {
		return nil
	}
	victim := *v
	if !ours(&victim) {
		m.log.InfoContext(ctx, "camera.video.evict_foreign", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("stream_id", int(victim.videoStreamID)))
	}
	if err := m.io.deallocate(ctx, t, StreamVideo, victim.videoStreamID); err != nil {
		return m.deallocateFailed(t, StreamVideo, victim.videoStreamID, err)
	}
	m.evicted(t, victim.ref())
	var (
		once     sync.Once
		restored *allocatedVideoStream
	)
	restore := func(ctx context.Context) *allocatedVideoStream {
		once.Do(func() {
			r, err := m.restoreFreedVideoStream(ctx, t, victim)
			if err != nil {
				m.log.WarnContext(ctx, "camera.video.restore_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("stream_id", int(victim.videoStreamID)), slog.Any("err", err))
				return
			}
			restored = r
		})
		return restored
	}
	spend := scope.returnUnlessSpent(func(ctx context.Context) error { restore(ctx); return nil })
	return &freedRoom{streamID: victim.videoStreamID, outcome: roomEvicted, spend: spend, restore: restore}
}

// evicted records that the camera freed a stream to make room: its lease
// goes, and the eviction is announced.
func (m *manager) evicted(t target, ref streamRef) {
	m.leases.drop(t, ref)
	m.events.streamEvicted(StreamEvicted{NodeID: t.nodeID, Endpoint: t.endpointID, Kind: ref.kind, StreamID: ref.id})
}

// deallocateFailed ends the lease on NOT_FOUND only, as after another status
// the stream may still be there. A NOT_FOUND is no eviction by this request:
// it neither announces nor restores the stream.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1716-1732
// at 0bd06f2.
func (m *manager) deallocateFailed(t target, kind StreamKind, id uint16, err error) *freedRoom {
	if statusIs(err, contract.StatusNotFound) {
		m.leases.drop(t, streamRef{kind, id})
		return &freedRoom{streamID: id, outcome: roomGone}
	}
	m.log.Info("camera.deallocate.refused", slog.String("kind", string(kind)), slog.Int("stream_id", int(id)), slog.Any("err", err))
	return &freedRoom{streamID: id, outcome: roomRefused}
}

// freeSnapshotStream deallocates one unreferenced snapshot stream of
// streams (chooseSnapshotStreamToFree), registered with the scope like
// freeAnUnreferencedVideoStream. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:1734-1777 at
// 0bd06f2.
func (m *manager) freeSnapshotStream(ctx context.Context, t target, streams []allocatedSnapshotStream, maxEncodedPixelRate ceiling, scope *allocationScope) *freedRoom {
	v := chooseSnapshotStreamToFree(streams, maxEncodedPixelRate)
	if v == nil {
		return nil
	}
	victim := *v
	if err := m.io.deallocate(ctx, t, StreamSnapshot, victim.snapshotStreamID); err != nil {
		return m.deallocateFailed(t, StreamSnapshot, victim.snapshotStreamID, err)
	}
	m.evicted(t, victim.ref())
	spend := scope.returnUnlessSpent(func(ctx context.Context) error {
		if err := m.restoreFreedSnapshotStream(ctx, t, victim); err != nil {
			m.log.WarnContext(ctx, "camera.snapshot.restore_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("stream_id", int(victim.snapshotStreamID)), slog.Any("err", err))
		}
		return nil
	})
	return &freedRoom{streamID: victim.snapshotStreamID, outcome: roomEvicted, spend: spend}
}

// ownsSnapshotStream reports whether this controller allocated the snapshot
// stream. Unlike leases.owns it compares the stream with its lease, since the
// camera can give the id of a stream that is gone to one of another
// controller.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1779-1801
// at 0bd06f2.
func (m *manager) ownsSnapshotStream(t target, reported allocatedSnapshotStream) bool {
	a, ok := m.leases.own(t, reported.ref()).(allocatedSnapshotStream)
	return ok && a.imageCodec == reported.imageCodec && a.minResolution == reported.minResolution && a.maxResolution == reported.maxResolution
}

// reportedStreamIDs are the ids on the camera at this moment. A restore reads
// them first, to tell a new stream from an existing one the camera returns for
// the request.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1803-1819
// at 0bd06f2.
func (m *manager) reportedStreamIDs(ctx context.Context, t target, kind StreamKind) (map[uint16]bool, error) {
	st, err := m.io.readCameraState(ctx, t)
	if err != nil {
		return nil, err
	}
	out := map[uint16]bool{}
	if st == nil {
		return out, nil
	}
	for s := range st.allocated() {
		if ref := s.ref(); ref.kind == kind {
			out[ref.id] = true
		}
	}
	return out, nil
}

// restoreFreedSnapshotStream allocates a stream with the parameters of a
// snapshot stream the make-room rung took and the request did not use.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1821-1869
// at 0bd06f2.
func (m *manager) restoreFreedSnapshotStream(ctx context.Context, t target, freed allocatedSnapshotStream) error {
	known, err := m.reportedStreamIDs(ctx, t, StreamSnapshot)
	if err != nil {
		return err
	}
	id, err := m.io.allocateSnapshot(ctx, t, csdef.SnapshotStreamAllocateRequest{
		ImageCodec: freed.imageCodec, MaxFrameRate: uint16(freed.frameRate), //nolint:gosec // G115: reported as uint16
		MinResolution: wireResolution(freed.minResolution), MaxResolution: wireResolution(freed.maxResolution),
		Quality:          uint8(freed.quality), //nolint:gosec // G115: reported as uint8
		WatermarkEnabled: wireFlag(freed.overlays.watermark), OsdEnabled: wireFlag(freed.overlays.osd),
	})
	if err != nil {
		return err
	}
	if known[id] {
		return nil
	}
	alloc := freed
	alloc.snapshotStreamID, alloc.referenceCount = id, 0
	m.leases.allocated(t, alloc)
	return nil
}

// restoreFreedVideoStream allocates a video stream like the freed one, either
// because the request had no use for the room or to be its degraded stream.
// The new stream has an id of its own, and this controller has the lease,
// whoever had it before. It is nil if the camera returns an existing stream.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1871-1916
// at 0bd06f2.
func (m *manager) restoreFreedVideoStream(ctx context.Context, t target, freed allocatedVideoStream) (*allocatedVideoStream, error) {
	env := envelopeOfVideoStream(freed)
	known, err := m.reportedStreamIDs(ctx, t, StreamVideo)
	if err != nil {
		return nil, err
	}
	id, err := m.io.allocateVideo(ctx, t, videoAllocateRequest(freed.streamUsage, env))
	if err != nil {
		return nil, err
	}
	if known[id] {
		return nil, nil
	}
	alloc := allocatedVideoStreamOf(id, freed.streamUsage, env)
	m.leases.allocated(t, alloc)
	return &alloc, nil
}
