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

// captureArgs is one CaptureSnapshot. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:593-601 at
// 0bd06f2.
type captureArgs struct {
	t               target
	state           *cameraState
	streamID        uint16
	requested       resolution
	deviceCodecs    []string
	requestedCodecs []string
}

// snapshotFailure is the typed error of a refused snapshot. If the camera has
// no capacity left, the error lists all streams that hold an encoder.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2363-2393
// at 0bd06f2.
func snapshotFailure(st *cameraState, status contract.Status, hasStatus bool, deviceCodecs, requestedCodecs []string) error {
	if ladderReactionOf(status, hasStatus) == reactCapacity {
		occupied := []OccupyingStream{}
		for _, s := range st.video {
			occupied = append(occupied, occupying(StreamVideo, s.videoStreamID, s.referenceCount))
		}
		return exhausted(st, append(occupied, encoderHoldingSnapshotStreams(st.snapshot)...))
	}
	e := &IncompatibleError{Reason: ReasonBounds, Device: deviceCodecs, Requested: requestedCodecs}
	if hasStatus {
		e.DeviceStatus = &status
	}
	return e
}

// snapshot captures one still frame. Its stream is one the camera reports and
// the caller's bounds admit, no matter whose, or else a new one with a lease;
// either stays on the camera when the call succeeds.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2389-2649
// at 0bd06f2.
func (m *manager) snapshot(ctx context.Context, args snapshotArgs) (*snapshotResult, error) { //nolint:gocognit,funlen // one function, as the source is: split, the order of its rungs would hide
	t := args.t
	return withEndpointLock(ctx, m, t, func() (*snapshotResult, error) {
		return withAllocationScope(ctx, m, func(scope *allocationScope) (*snapshotResult, error) {
			st, err := m.requireState(ctx, t)
			if err != nil {
				return nil, err
			}
			requestedCodecs := []string{}
			if args.codec != nil {
				requestedCodecs = []string{ImageCodecName(*args.codec)}
			}
			if lacksFeature(st.features, csdef.FeatureSnapshot) {
				return nil, &IncompatibleError{Reason: ReasonFeature, Feature: featureName(csdef.FeatureSnapshot), Device: []string{}, Requested: requestedCodecs}
			}
			sel := resolveOverlays(args.overlays, supportOf(st.features))
			if sel.unsupported != 0 {
				return nil, &IncompatibleError{Reason: ReasonFeature, Feature: featureName(sel.unsupported), Device: []string{}, Requested: requestedCodecs}
			}
			overlays := sel.overlays
			// With the allocations the camera has not reported yet: a stream
			// can be that new.
			selection := selectSnapshotCapabilities(st.snapshotCapabilities, snapshotOptions{
				encodersExhausted: encodersExhausted(st.maxConcurrentEncoders,
					known(&m.leases, t, st.video), known(&m.leases, t, st.snapshot)),
				maxResolution: args.maxResolution, codec: args.codec, target: args.target,
			})
			deviceCodecs := []string{}
			for _, c := range st.snapshotCapabilities {
				if name := ImageCodecName(c.imageCodec); !slices.Contains(deviceCodecs, name) {
					deviceCodecs = append(deviceCodecs, name)
				}
			}
			if selection.unsatisfiable != "" {
				return nil, &IncompatibleError{Reason: selection.unsatisfiable, Device: deviceCodecs, Requested: requestedCodecs}
			}
			candidates, bestWithin := selection.capabilities, selection.bestWithinCallerBounds
			if len(candidates) == 0 {
				// Reached only without any snapshot capability from the
				// camera.
				return nil, &IncompatibleError{Reason: ReasonCapability, Device: deviceCodecs, Requested: requestedCodecs}
			}
			best := candidates[0]
			listed := known(&m.leases, t, st.snapshot)
			if adopted := findAdoptableSnapshotStream(st.snapshot, best, snapshotBounds{maxResolution: args.maxResolution, codec: args.codec, target: args.target, overlays: overlays}); adopted != nil {
				a := *adopted
				captured, err := m.captureAdoptedSnapshot(ctx, captureArgs{t: t, state: st, streamID: a.snapshotStreamID, requested: requestedResolution(a.maxResolution, args.target), deviceCodecs: deviceCodecs, requestedCodecs: requestedCodecs})
				if err != nil {
					return nil, err
				}
				if captured != nil {
					captured.degraded = isDegradedFrom(captured.resolution, bestWithin, args.target)
					captured.streamID = a.snapshotStreamID
					captured.provenance = existingStreamProvenance(m.leases.owns(t, a.ref()))
					return captured, nil
				}
				listed = slices.DeleteFunc(listed, func(s allocatedSnapshotStream) bool { return s.snapshotStreamID == a.snapshotStreamID })
			}
			// DynamicConstraintError says that the request fits none of the
			// SnapshotCapabilities. Asking for the same again is useless; the
			// next capability may do.
			var (
				allocated     *snapshotCapability
				id            uint16
				lastStatus    contract.Status
				hasLastStatus bool
			)
			for _, c := range candidates {
				allocatedID, err := m.io.allocateSnapshot(ctx, t, csdef.SnapshotStreamAllocateRequest{
					ImageCodec: c.imageCodec, MaxFrameRate: uint16(c.maxFrameRate), //nolint:gosec // G115: reported as uint16
					MinResolution: wireResolution(c.resolution), MaxResolution: wireResolution(c.resolution), Quality: snapshotQuality,
					WatermarkEnabled: wireFlag(overlays.watermark), OsdEnabled: wireFlag(overlays.osd),
				})
				if err == nil {
					allocated, id = &c, allocatedID
					break
				}
				if isTyped(err) {
					return nil, err
				}
				lastStatus, hasLastStatus = deviceStatusOf(err)
				switch ladderReactionOf(lastStatus, hasLastStatus) {
				case reactRethrow:
					return nil, err
				case reactIncompatible:
					s := lastStatus
					return nil, &IncompatibleError{Reason: ReasonBounds, Device: deviceCodecs, Requested: requestedCodecs, DeviceStatus: &s}
				case reactUnservable, reactCapacity:
					// The next capability is the retry.
				}
			}
			if allocated == nil {
				return nil, snapshotFailure(st, lastStatus, hasLastStatus, deviceCodecs, requestedCodecs)
			}
			// The id can be that of an existing stream, if that one fits the
			// request (§11.2.8.8).
			if slices.ContainsFunc(listed, func(s allocatedSnapshotStream) bool { return s.snapshotStreamID == id }) {
				cur, err := streamAfterAllocate(ctx, m, t, id, func(st *cameraState) []allocatedSnapshotStream { return st.snapshot })
				if err != nil {
					return nil, err
				}
				if cur == nil {
					return nil, stackError("SnapshotStreamAllocate returned stream %d, and the camera has no such stream now", id)
				}
				outside := &IncompatibleError{Reason: ReasonBounds, Device: deviceCodecs, Requested: requestedCodecs}
				// Only overlays the caller stated: the camera does not compare
				// overlays when it picks a stream.
				if (args.codec != nil && cur.imageCodec != *args.codec) || !overlaysMatch(cur.overlays, args.overlays) {
					return nil, outside
				}
				captured, err := m.captureSnapshot(ctx, captureArgs{t: t, state: st, streamID: id, requested: requestedResolution(allocated.resolution, args.target), deviceCodecs: deviceCodecs, requestedCodecs: requestedCodecs})
				if err != nil {
					return nil, err
				}
				// A range that goes beyond the ceiling is no proof against the
				// stream; the size of the frame is what counts (§11.2.8.13.3).
				if args.maxResolution != (resolution{}) && !captured.resolution.fitsUnder(args.maxResolution) {
					return nil, outside
				}
				captured.degraded = isDegradedFrom(captured.resolution, bestWithin, args.target)
				captured.streamID = id
				captured.provenance = existingStreamProvenance(m.leases.owns(t, streamRef{StreamSnapshot, id}))
				return captured, nil
			}
			alloc := allocatedSnapshotStream{
				overlays: overlays, snapshotStreamID: id, imageCodec: allocated.imageCodec,
				minResolution: allocated.resolution, maxResolution: allocated.resolution, quality: snapshotQuality,
				frameRate: allocated.maxFrameRate, encodedPixels: allocated.requiresEncodedPixels, hardwareEncoder: usesHardwareEncoder(*allocated),
			}
			lease := m.leases.allocated(t, alloc)
			// The caller of a failed call learns no stream id and could not
			// release the stream, so it is undone here.
			scope.returnOnFailure(func(ctx context.Context) error { return m.deallocate(ctx, t, lease) })
			captured, err := m.captureSnapshot(ctx, captureArgs{t: t, state: st, streamID: id, requested: requestedResolution(allocated.resolution, args.target), deviceCodecs: deviceCodecs, requestedCodecs: requestedCodecs})
			if err != nil {
				return nil, err
			}
			captured.degraded = isDegradedFrom(captured.resolution, bestWithin, args.target)
			captured.streamID = id
			captured.provenance = ProvenanceAllocated
			return captured, nil
		})
	})
}

// captureAdoptedSnapshot is captureSnapshot on an adopted stream. NOT_FOUND is
// nil, not an error: the stream comes from the cached state and can be gone
// from the camera already.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2651-2661
// at 0bd06f2.
func (m *manager) captureAdoptedSnapshot(ctx context.Context, args captureArgs) (*snapshotResult, error) {
	r, err := m.captureSnapshot(ctx, args)
	if err != nil && statusIs(err, contract.StatusNotFound) {
		return nil, nil
	}
	return r, err
}

// captureSnapshot sends CaptureSnapshot for the stream and maps errors as
// snapshots need it, which differs from the video path.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2663-2701
// at 0bd06f2.
func (m *manager) captureSnapshot(ctx context.Context, args captureArgs) (*snapshotResult, error) {
	r, err := m.io.captureSnapshot(ctx, args.t, csdef.CaptureSnapshotRequest{
		SnapshotStreamId: spec.Nullable[uint16]{Value: args.streamID}, RequestedResolution: wireResolution(args.requested),
	})
	if err != nil {
		if isTyped(err) {
			return nil, err
		}
		status, ok := deviceStatusOf(err)
		if ladderReactionOf(status, ok) == reactRethrow {
			return nil, m.privacyFailure(ctx, args.t, err, snapshotPrivacyModes)
		}
		return nil, snapshotFailure(args.state, status, ok, args.deviceCodecs, args.requestedCodecs)
	}
	if r.Data == nil {
		return nil, stackError("CaptureSnapshot returned an incomplete response")
	}
	return &snapshotResult{data: r.Data, codec: r.ImageCodec, resolution: resolutionOf(r.Resolution)}, nil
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
