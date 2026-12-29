// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/CameraStreamManager.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"context"
	"log/slog"
	"slices"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/contract"
)

// resolvedStream is the search's result. What a client may want to know of how
// it was found is in degraded (it is less than the controller would have
// allocated), evicted (video streams that had to go for it) and budgetNarrowed
// (what the free encoder budget cost it, on an allocate).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraTypes.ts:182-192
// at 9df552b.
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
// packages/ws-controller/src/camera/CameraStreamManager.ts:178-191 at
// 9df552b.
func envelopeOfVideoStream(s allocatedVideoStream) videoEnvelope {
	return videoEnvelope{
		overlays: s.overlays, codec: s.videoCodec,
		minResolution: s.minResolution, maxResolution: s.maxResolution,
		minFrameRate: s.minFrameRate, maxFrameRate: s.maxFrameRate,
		minBitRate: s.minBitRate, maxBitRate: s.maxBitRate, keyFrameInterval: s.keyFrameInterval,
	}
}

// allocatedVideoStreamOf fills the gap between an allocate and the camera's
// next report: the response has only the id, the rest is what was requested.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:193-208
// at 9df552b.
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
		KeyFrameInterval: uint16(e.keyFrameInterval), //nolint:gosec // G115: the camera's own, or checked by New
		WatermarkEnabled: wireFlag(e.overlays.watermark), OsdEnabled: wireFlag(e.overlays.osd),
	}
}

// knownVideoCodecs stand in for the trade-off points of a camera without any.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/wireNames.ts:76-78
// at 9df552b.
var knownVideoCodecs = []csdef.VideoCodecEnum{csdef.VideoCodecH264, csdef.VideoCodecHevc, csdef.VideoCodecVvc, csdef.VideoCodecAv1}

// preferredVideoCodec picks the codec both ends can use, the caller's
// favourite if it has one. The error says whose list left nothing over, the
// offer's or the caller's. A codec whose level in the offer is unreadable
// cannot be picked, and is reported as such.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:240-289
// at 9df552b.
func preferredVideoCodec(deviceCodecs []csdef.VideoCodecEnum, sdp *sdpVideoConstraints, hintCodecs []string) (csdef.VideoCodecEnum, error) {
	codecs := deviceCodecs
	if len(codecs) == 0 {
		codecs = knownVideoCodecs
	}
	nothingLeft := func(reason IncompatibleReason, requested []string) error {
		return &IncompatibleError{Reason: reason, Track: TrackVideo, Device: videoCodecNamesOf(codecs), Requested: requested}
	}
	if sdp != nil {
		if decodable, unreadable, stated := decodableVideoCodecs(sdp); stated {
			in := func(names []string) func(csdef.VideoCodecEnum) bool {
				return func(c csdef.VideoCodecEnum) bool { return slices.Contains(names, VideoCodecName(c)) }
			}
			left := slices.DeleteFunc(slices.Clone(codecs), func(c csdef.VideoCodecEnum) bool { return !in(decodable)(c) })
			switch {
			case len(left) > 0:
			case slices.ContainsFunc(codecs, in(unreadable)):
				return 0, nothingLeft(ReasonLevel, slices.Clone(unreadable))
			default:
				return 0, nothingLeft(ReasonCodec, append(slices.Clone(decodable), unreadable...))
			}
			codecs = left
		}
	}
	if hintCodecs == nil {
		return codecs[0], nil
	}
	for _, name := range hintCodecs {
		for _, c := range codecs {
			if VideoCodecName(c) == name {
				return c, nil
			}
		}
	}
	return 0, nothingLeft(ReasonCodec, hintCodecs)
}

// videoRequest is one video track to resolve.
type videoRequest struct {
	t             target
	usage         csdef.StreamUsageEnum
	limits        selectedVideoCodecLimits
	hints         *videoHints
	allowEviction bool
}

// resolveVideoStream resolves a video track alone, under the endpoint lock
// and its own scope.
func (m *manager) resolveVideoStream(ctx context.Context, req videoRequest) (*resolvedStream, error) {
	return withEndpointLock(ctx, m, req.t, func() (*resolvedStream, error) {
		return withAllocationScope(ctx, m, func(s *allocationScope) (*resolvedStream, error) {
			return m.resolveVideoStreamLocked(ctx, req, s)
		})
	})
}

// resolveVideoStreamLocked finds the video stream for req, or allocates one,
// on a camera whose encoders are shared with other sessions and controllers.
// The search is a ladder: each rung costs somebody more than the one before,
// from sharing a stream to evicting one, and the last takes a stream that is
// less than asked for (degraded). What the caller stated as a bound holds on
// every rung. The caller holds the endpoint's lock and the scope.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1101-1469
// at 9df552b in the rungs, their order and what each refusal comes to.
func (m *manager) resolveVideoStreamLocked(ctx context.Context, req videoRequest, scope *allocationScope) (*resolvedStream, error) {
	l, err := m.newVideoLadder(ctx, req, scope)
	if err != nil {
		return nil, err
	}
	r := l.reuse()
	if r == nil {
		r, err = l.allocate(ctx)
	}
	if r == nil && err == nil {
		r = l.degraded(ctx)
	}
	switch {
	case err != nil:
		return nil, err
	case r == nil:
		return nil, l.refusal()
	}
	r.evicted = l.room.evicted()
	return r, nil
}

// videoLadder is one request's way through the rungs.
type videoLadder struct {
	m      *manager
	req    videoRequest
	scope  *allocationScope
	st     *cameraState
	plan   *videoPlan
	bounds videoCallerBounds
	// room has the streams the camera reports; unlisted are the ones allocated
	// here that it does not report yet. Without a ReferenceCount nobody can
	// say whether those are in use, so they are never freed.
	room     *streamRoom
	unlisted []allocatedVideoStream
	// search is the second rung's, nil before it.
	search *videoWindowSearch
	// pinned says that no new stream can come of it (encodersPinned).
	pinned bool
	// answered is a stream the camera allocated the request that is outside
	// the caller's bounds: asking on would end there again.
	answered *uint16
	// status is the camera's last refusal.
	status *contract.Status
}

// newVideoLadder reads the camera's state and refuses what no rung can serve.
func (m *manager) newVideoLadder(ctx context.Context, req videoRequest, scope *allocationScope) (*videoLadder, error) {
	st, err := m.requireState(ctx, req.t)
	if err != nil {
		return nil, err
	}
	limits := requestVideoLimits(req.limits, req.hints)
	l := &videoLadder{m: m, req: req, scope: scope, st: st, bounds: newVideoCallerBounds(limits, req.hints)}
	if codecs := st.codecs(); len(codecs) > 0 && !slices.Contains(codecs, req.limits.codec) {
		return nil, l.incompatible(ReasonCodec)
	}
	overlays := resolveOverlays(l.bounds.overlays, supportOf(st.features))
	if overlays.unsupported != 0 {
		// WatermarkEnabled and OSDEnabled depend on WMARK and OSD (§11.2.8.4).
		e := l.incompatible(ReasonFeature)
		e.Feature = featureName(overlays.unsupported)
		return nil, e
	}
	if limits != req.limits {
		l.log(ctx, "camera.video.offer_limits_raised", slog.String("max_resolution", req.hints.maxResolution.String()), limitsAttr("offer", req.limits), limitsAttr("used", limits))
	}
	selection := computeVideoEnvelope(videoEnvelopeArgs{capabilities: videoCapabilitiesOf(st), limits: limits, hints: req.hints, overlays: overlays.overlays, defaults: l.m.defaults})
	if selection.plan == nil {
		e := l.incompatible(ReasonBounds)
		e.Bound = selection.unsatisfiable
		return nil, e
	}
	l.plan = selection.plan
	if before := selection.beforeOffer; before != nil {
		env := l.plan.envelope
		l.log(ctx, "camera.video.offer_limits_window", limitsAttr("used", limits),
			slog.String("from", before.maxResolution.String()), slog.Int("from_frame_rate", before.maxFrameRate),
			slog.String("to", env.maxResolution.String()), slog.Int("to_frame_rate", env.maxFrameRate))
	}
	l.unlisted = unreported(&m.leases, req.t, st.video)
	l.room = &streamRoom{
		m: m, t: req.t, scope: scope, bounds: &l.bounds, priorities: st.streamUsagePriorities, maxPixelRate: st.maxEncodedPixelRate,
		video: slices.Clone(st.video), snapshots: known(&m.leases, req.t, st.snapshot),
	}
	return l, nil
}

// videoCapabilitiesOf is what the camera states about its video; without a
// sensor it is taken for a Full HD one with 30 frames per second.
func videoCapabilitiesOf(st *cameraState) videoCapabilities {
	caps := videoCapabilities{sensor: resolution{1920, 1080}, maxFrameRate: 30, rateDistortionPoints: st.rateDistortionPoints, maxNetworkBandwidth: st.maxNetworkBandwidth}
	if st.sensor != nil {
		caps.sensor = resolution{st.sensor.width, st.sensor.height}
		caps.maxFrameRate = st.sensor.maxFPS
	}
	if st.minViewport != nil {
		caps.minViewport = *st.minViewport
	}
	return caps
}

// log writes an info line about the request's video track.
func (l *videoLadder) log(ctx context.Context, event string, attrs ...slog.Attr) {
	l.m.log.LogAttrs(ctx, slog.LevelInfo, event, append([]slog.Attr{
		slog.Uint64("node_id", uint64(l.req.t.nodeID)), slog.Int("endpoint", int(l.req.t.endpointID)), slog.String("codec", VideoCodecName(l.req.limits.codec)),
	}, attrs...)...)
}

// limitsAttr is a log's group of what an offer's limits allow. The pixels
// are those of the coded frame ([codedPixels]).
func limitsAttr(key string, limits selectedVideoCodecLimits) slog.Attr {
	var attrs []any
	for _, c := range []struct {
		name string
		ceiling
	}{{"max_pixels", limits.maxPixels}, {"max_pixels_per_second", limits.maxPixelsPerSecond}, {"max_frame_rate", limits.maxFrameRate}} {
		if c.set {
			attrs = append(attrs, slog.String(c.name, formatNumber(c.value)))
		}
	}
	return slog.Group(key, attrs...)
}

func (l *videoLadder) incompatible(reason IncompatibleReason) *IncompatibleError {
	return &IncompatibleError{Reason: reason, Track: TrackVideo, Device: videoCodecNamesOf(l.st.codecs()), Requested: []string{VideoCodecName(l.req.limits.codec)}}
}

func (l *videoLadder) preferred() preferredUsage {
	return preferredUsage{usage: l.req.usage, set: true}
}

// streams are the video streams on the camera now.
func (l *videoLadder) streams() []allocatedVideoStream {
	return slices.Concat(l.room.video, l.unlisted)
}

// fitsBudget tells whether the camera's encoders have the pixels for a window,
// with the stream without counted as free.
func (l *videoLadder) fitsBudget(without *allocatedVideoStream) func(videoEnvelope) bool {
	return func(window videoEnvelope) bool {
		streams := slices.DeleteFunc(l.streams(), func(s allocatedVideoStream) bool { return without != nil && s.ref() == without.ref() })
		free, limited := freeEncodedPixelRate(videoPixelRateBudget{maxEncodedPixelRate: l.st.maxEncodedPixelRate, videoStreams: streams, snapshotStreams: l.room.snapshots})
		return !limited || float64(encodedPixelRate(window)) <= free
	}
}

// share is a stream of the camera as the request's.
func (l *videoLadder) share(s allocatedVideoStream) *resolvedStream {
	env := envelopeOfVideoStream(s)
	return &resolvedStream{streamID: s.videoStreamID, video: &env, provenance: existingStreamProvenance(l.m.leases.reused(l.req.t, s))}
}

// reuse is the first rung: a stream within the plan, no worse than a new one in
// its place would be.
func (l *videoLadder) reuse() *resolvedStream {
	s := findReusableVideoStream(l.streams(), l.plan, &l.bounds, func(c *allocatedVideoStream) *videoEnvelope {
		if w, ok := firstVideoWindow(l.plan, l.fitsBudget(c)); ok {
			return &w
		}
		return nil
	}, l.preferred())
	if s == nil {
		return nil
	}
	return l.share(*s)
}

// startSearch begins the second rung's search. With every encoder pinned the
// camera gets one question, for the first window: a new stream is not possible,
// but the camera may answer with one it has. The certification window, which a
// search keeps for its last question, is not it.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1236-1252
// at 9df552b, the const pinned and the search after it.
func (l *videoLadder) startSearch(ctx context.Context) {
	l.pinned = encodersPinned(l.st.maxConcurrentEncoders, l.streams(), l.room.snapshots,
		func(s *allocatedVideoStream) bool {
			return l.req.allowEviction && !lists(l.unlisted, s.ref()) && l.room.videoCandidate(s)
		},
		func(s *allocatedSnapshotStream) bool { return l.req.allowEviction && s.referenceCount == 0 })
	if !l.pinned {
		l.search = newVideoWindowSearch(l.plan, l.fitsBudget(nil), 0)
		return
	}
	l.log(ctx, "camera.video.encoders_pinned", slog.String("max_concurrent_encoders", formatNumber(l.st.maxConcurrentEncoders.value)))
	first := *l.plan
	first.certificationWindow = nil
	l.search = newVideoWindowSearch(&first, l.fitsBudget(nil), 1)
}

// allocate is the second rung: the windows of the search, and room made for
// them where the request allows it. nil without an error when the camera takes
// none.
func (l *videoLadder) allocate(ctx context.Context) (*resolvedStream, error) {
	l.startSearch(ctx)
	for l.search.move.kind != moveGiveUp {
		if l.search.move.kind == moveMakeRoom {
			// There must be an ask left to use the room.
			if l.req.allowEviction && l.search.asksLeft() > 0 && l.room.make(ctx) {
				l.search.roomMade()
			} else {
				l.search.noRoom()
			}
			continue
		}
		window := l.search.move.window
		id, err := l.m.io.allocateVideo(ctx, l.req.t, videoAllocateRequest(l.req.usage, window))
		if err != nil {
			if err := l.refused(err); err != nil {
				return nil, err
			}
			continue
		}
		if ref := (streamRef{StreamVideo, id}); lists(l.streams(), ref) {
			return l.matched(ctx, ref, window)
		}
		l.m.hold(l.req.t, allocatedVideoStreamOf(id, l.req.usage, window), l.scope)
		l.room.spend()
		r := &resolvedStream{streamID: id, video: &window, provenance: ProvenanceAllocated}
		if n, ok := l.search.budgetNarrowing(window); ok {
			r.budgetNarrowed = &n
		}
		return r, nil
	}
	return nil, nil
}

// refused takes in the camera's refusal of a window; an error ends the
// request.
func (l *videoLadder) refused(err error) error {
	reaction, final := refusedAllocation(err, func() *IncompatibleError { return l.incompatible(ReasonBounds) })
	if final != nil {
		return final
	}
	status, _ := deviceStatusOf(err)
	l.status = &status
	if reaction == reactUnservable {
		l.search.refuse(refusedUnservable)
	} else {
		l.search.refuse(refusedCapacity)
	}
	return nil
}

// matched is the stream the camera matched to a window; nil for one outside
// the caller's bounds.
func (l *videoLadder) matched(ctx context.Context, ref streamRef, window videoEnvelope) (*resolvedStream, error) {
	s, err := matchedStream(ctx, l.m, l.req.t, ref, func(st *cameraState) []allocatedVideoStream { return st.video })
	if err != nil {
		return nil, err
	}
	if !satisfiesVideoCallerBounds(&s, &l.bounds) {
		l.m.log.InfoContext(ctx, "camera.video.answered_outside_bounds", slog.Uint64("node_id", uint64(l.req.t.nodeID)), slog.Int("endpoint", int(l.req.t.endpointID)), slog.Int("stream_id", int(ref.id)))
		l.answered = &ref.id
		return nil, nil
	}
	within := findReusableVideoStream([]allocatedVideoStream{s}, l.plan, &l.bounds, func(*allocatedVideoStream) *videoEnvelope { return &window }, preferredUsage{})
	r := l.share(s)
	r.degraded = within == nil
	return r, nil
}

// degraded is the last rung, which drops the plan and keeps the caller's
// bounds: a stream that is there, else one the second rung evicted.
func (l *videoLadder) degraded(ctx context.Context) *resolvedStream {
	there := slices.DeleteFunc(l.streams(), func(s allocatedVideoStream) bool { return l.answered != nil && s.videoStreamID == *l.answered })
	if s := findDegradedVideoStream(there, &l.bounds, l.preferred()); s != nil {
		r := l.share(*s)
		r.degraded = true
		return r
	}
	s := findDegradedVideoStream(l.room.servable(), &l.bounds, l.preferred())
	if s == nil {
		return nil
	}
	again, ok := l.room.takeBack(ctx, s.ref()).(allocatedVideoStream)
	if !ok {
		return nil
	}
	env := envelopeOfVideoStream(again)
	return &resolvedStream{streamID: again.videoStreamID, video: &env, degraded: true, provenance: ProvenanceAllocated}
}

// refusal is why no rung served: the camera cannot, or it has no room, and
// then what is in the way. What the request freed is not. With every encoder
// pinned it is the room, whatever the camera said to the one window.
func (l *videoLadder) refusal() error {
	if l.answered != nil || (!l.pinned && l.search.outcome() == refusedUnservable) {
		e := l.incompatible(ReasonBounds)
		if l.answered == nil {
			e.DeviceStatus = l.status
		}
		return e
	}
	occupied := make([]OccupyingStream, 0, len(l.room.video))
	for _, s := range l.room.video {
		occupied = append(occupied, occupying(StreamVideo, s.videoStreamID, s.referenceCount))
	}
	return exhausted(l.st, append(occupied, encoderHoldingSnapshotStreams(l.room.snapshots)...))
}
