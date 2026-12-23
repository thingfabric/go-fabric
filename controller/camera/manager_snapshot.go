// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/contract"
)

// snapshotArgs is one snapshot request: a zero maxResolution, a nil
// target and a nil codec state none.
type snapshotArgs struct {
	t             target
	maxResolution resolution
	target        *resolutionTarget
	codec         *csdef.ImageCodecEnum
	overlays      overlayBounds
}

// snapshotResult is one still frame and its stream, which stays allocated
// after a successful call. degraded says that a larger frame was possible:
// without a target, the best capability within the caller's bounds has more
// pixels; with one, every stated side is smaller than the target and the
// capability it selects.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:603-616
// at 0bd06f2.
type snapshotResult struct {
	data       []byte
	codec      csdef.ImageCodecEnum
	resolution resolution
	degraded   bool
	streamID   uint16
	provenance Provenance
}

// snapshot is one CaptureSnapshot with the search for a stream before it. The
// stream outlives a successful call, so a host that takes pictures at
// intervals allocates once.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2389-2701
// at 0bd06f2 in the streams it tries, their order and what each refusal comes
// to.
func (m *manager) snapshot(ctx context.Context, args snapshotArgs) (*snapshotResult, error) {
	return withEndpointLock(ctx, m, args.t, func() (*snapshotResult, error) {
		return withAllocationScope(ctx, m, func(scope *allocationScope) (*snapshotResult, error) {
			s, err := m.newSnapshotSearch(ctx, args)
			if err != nil {
				return nil, err
			}
			if r, err := s.adopt(ctx); r != nil || err != nil {
				return r, err
			}
			return s.allocate(ctx, scope)
		})
	})
}

// snapshotSearch is one snapshot request against one state of the camera.
type snapshotSearch struct {
	m    *manager
	args snapshotArgs
	st   *cameraState
	// overlays are the caller's, resolved for the camera.
	overlays overlayBounds
	// capabilities are the ones to try, in order, and best the largest one the
	// caller's bounds allow.
	capabilities []snapshotCapability
	best         *snapshotCapability
	codecs       []string
	// there are the snapshot streams an allocation may be matched to.
	there []allocatedSnapshotStream
}

// newSnapshotSearch reads the camera's state and refuses what it cannot serve.
func (m *manager) newSnapshotSearch(ctx context.Context, args snapshotArgs) (*snapshotSearch, error) {
	st, err := m.requireState(ctx, args.t)
	if err != nil {
		return nil, err
	}
	s := &snapshotSearch{m: m, args: args, st: st, there: known(&m.leases, args.t, st.snapshot)}
	missing := csdef.FeatureSnapshot
	if !lacksFeature(st.features, missing) {
		overlays := resolveOverlays(args.overlays, supportOf(st.features))
		s.overlays, missing = overlays.overlays, overlays.unsupported
	}
	if missing != 0 {
		e := s.incompatible(ReasonFeature)
		e.Feature = featureName(missing)
		return nil, e
	}
	for _, c := range st.snapshotCapabilities {
		if name := ImageCodecName(c.imageCodec); !slices.Contains(s.codecs, name) {
			s.codecs = append(s.codecs, name)
		}
	}
	selection := selectSnapshotCapabilities(st.snapshotCapabilities, snapshotOptions{
		encodersExhausted: encodersExhausted(st.maxConcurrentEncoders, known(&m.leases, args.t, st.video), s.there),
		maxResolution:     args.maxResolution, codec: args.codec, target: args.target,
	})
	switch {
	case selection.unsatisfiable != "":
		return nil, s.incompatible(selection.unsatisfiable)
	case len(selection.capabilities) == 0:
		// The camera stated no snapshot capability.
		return nil, s.incompatible(ReasonCapability)
	}
	s.capabilities, s.best = selection.capabilities, selection.bestWithinCallerBounds
	return s, nil
}

func (s *snapshotSearch) incompatible(reason IncompatibleReason) *IncompatibleError {
	e := &IncompatibleError{Reason: reason, Device: append([]string{}, s.codecs...), Requested: []string{}}
	if s.args.codec != nil {
		e.Requested = []string{ImageCodecName(*s.args.codec)}
	}
	return e
}

// adopt takes the picture from a stream that is there, if one is sure to be as
// good as a new one. nil without an error when there is none, or it is gone
// from the camera since the state was read.
func (s *snapshotSearch) adopt(ctx context.Context) (*snapshotResult, error) {
	stream := findAdoptableSnapshotStream(s.st.snapshot, s.capabilities[0], snapshotBounds{maxResolution: s.args.maxResolution, codec: s.args.codec, target: s.args.target, overlays: s.overlays})
	if stream == nil {
		return nil, nil
	}
	r, err := s.capture(ctx, stream.ref(), stream.maxResolution, existingStreamProvenance(s.m.leases.owns(s.args.t, stream.ref())))
	if statusIs(err, contract.StatusNotFound) {
		s.there = slices.DeleteFunc(s.there, func(o allocatedSnapshotStream) bool { return o.ref() == stream.ref() })
		return nil, nil
	}
	return r, err
}

// allocate takes the picture from a new stream, of the first capability the
// camera has room for, or from the stream it matches to it.
func (s *snapshotSearch) allocate(ctx context.Context, scope *allocationScope) (*snapshotResult, error) {
	c, id, err := s.allocateFirst(ctx)
	if err != nil {
		return nil, err
	}
	ref := streamRef{StreamSnapshot, id}
	if !lists(s.there, ref) {
		s.m.hold(s.args.t, allocatedSnapshotStream{
			overlays: s.overlays, snapshotStreamID: id, imageCodec: c.imageCodec,
			minResolution: c.resolution, maxResolution: c.resolution, quality: snapshotQuality,
			frameRate: c.maxFrameRate, encodedPixels: c.requiresEncodedPixels, hardwareEncoder: usesHardwareEncoder(c),
		}, scope)
		return s.capture(ctx, ref, c.resolution, ProvenanceAllocated)
	}
	stream, err := matchedStream(ctx, s.m, s.args.t, ref, func(st *cameraState) []allocatedSnapshotStream { return st.snapshot })
	if err != nil {
		return nil, err
	}
	// Overlays play no part in the camera's choice of a stream, so compare them
	// here.
	if s.args.codec != nil && stream.imageCodec != *s.args.codec || !overlaysMatch(stream.overlays, s.args.overlays) {
		return nil, s.incompatible(ReasonBounds)
	}
	r, err := s.capture(ctx, ref, c.resolution, existingStreamProvenance(s.m.leases.owns(s.args.t, ref)))
	// Judge the frame, not the stream's range (§11.2.8.13.3).
	if err == nil && s.args.maxResolution != (resolution{}) && !r.resolution.fitsUnder(s.args.maxResolution) {
		return nil, s.incompatible(ReasonBounds)
	}
	return r, err
}

// allocateFirst allocates the first capability the camera takes; each refusal
// it can get over is a reason to try the next one.
func (s *snapshotSearch) allocateFirst(ctx context.Context) (snapshotCapability, uint16, error) {
	var refusal error
	for _, c := range s.capabilities {
		id, err := s.m.io.allocateSnapshot(ctx, s.args.t, csdef.SnapshotStreamAllocateRequest{
			ImageCodec: c.imageCodec, MaxFrameRate: uint16(c.maxFrameRate), //nolint:gosec // G115: reported as uint16
			MinResolution: wireResolution(c.resolution), MaxResolution: wireResolution(c.resolution), Quality: snapshotQuality,
			WatermarkEnabled: wireFlag(s.overlays.watermark), OsdEnabled: wireFlag(s.overlays.osd),
		})
		if err == nil {
			return c, id, nil
		}
		if _, final := refusedAllocation(err, func() *IncompatibleError { return s.incompatible(ReasonBounds) }); final != nil {
			return c, 0, final
		}
		refusal = err
	}
	return snapshotCapability{}, 0, s.failure(refusal)
}

// capture takes the picture from a stream of the given size.
func (s *snapshotSearch) capture(ctx context.Context, ref streamRef, size resolution, provenance Provenance) (*snapshotResult, error) {
	r, err := s.m.io.captureSnapshot(ctx, s.args.t, csdef.CaptureSnapshotRequest{
		SnapshotStreamId: spec.Nullable[uint16]{Value: ref.id}, RequestedResolution: wireResolution(requestedResolution(size, s.args.target)),
	})
	switch status, ok := deviceStatusOf(err); {
	case isTyped(err):
		return nil, err
	case err != nil && ladderReactionOf(status, ok) == reactRethrow:
		return nil, s.m.privacyFailure(ctx, s.args.t, err, snapshotPrivacyModes)
	case err != nil:
		return nil, s.failure(err)
	case r.Data == nil:
		return nil, stackError("CaptureSnapshot returned an incomplete response")
	}
	got := resolutionOf(r.Resolution)
	return &snapshotResult{
		data: r.Data, codec: r.ImageCodec, resolution: got, degraded: isDegradedFrom(got, s.best, s.args.target),
		streamID: ref.id, provenance: provenance,
	}, nil
}

// failure is the error a host sees for a refusal of the camera. On exhaustion
// it names what occupies the encoders, video included, as the host may have to
// stop video for a picture.
func (s *snapshotSearch) failure(err error) error {
	status, ok := deviceStatusOf(err)
	if ladderReactionOf(status, ok) == reactCapacity {
		occupied := []OccupyingStream{}
		for _, v := range s.st.video {
			occupied = append(occupied, occupying(StreamVideo, v.videoStreamID, v.referenceCount))
		}
		return exhausted(s.st, append(occupied, encoderHoldingSnapshotStreams(s.st.snapshot)...))
	}
	e := s.incompatible(ReasonBounds)
	e.DeviceStatus = &status
	return e
}

// releaseStream deallocates one stream, passing the camera's answer on
// with no refusal of its own; INVALID_IN_STATE is ErrStreamInUse (the
// reference camera answers it only for ReferenceCount > 0). Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2702-2736
// at 0bd06f2.
func (m *manager) releaseStream(ctx context.Context, t target, kind StreamKind, id uint16) error {
	_, err := withEndpointLock(ctx, m, t, func() (struct{}, error) {
		st, err := m.requireState(ctx, t)
		if err != nil {
			return struct{}{}, err
		}
		refs := 0
		if s := st.stream(streamRef{kind, id}); s != nil {
			refs = s.references()
		}
		if err := m.io.deallocate(ctx, t, kind, id); err != nil {
			switch {
			case statusIs(err, contract.StatusInvalidInState):
				return struct{}{}, &InUseError{StreamID: id, ReferenceCount: refs, cause: err}
			case statusIs(err, contract.StatusNotFound):
				m.leases.drop(t, streamRef{kind, id})
			}
			return struct{}{}, err
		}
		m.leases.drop(t, streamRef{kind, id})
		return struct{}{}, nil
	})
	return err
}
