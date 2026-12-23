// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/CameraStreamManager.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"log/slog"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/datatype"
)

// trackState is what a request says of one track: declined (no stream),
// deferred (one when available) or demanded (a stream or the reason
// there is none). Mirrors matterjs-server
// packages/ws-controller/src/camera/streamPolicy.ts:81-94 at 0bd06f2.
type trackState uint8

const (
	trackDeferred trackState = iota
	trackDeclined
	trackDemanded
)

// unavailableError is why a track has no stream, when a session can go on
// without it.
type unavailableError struct{ why error }

func (e *unavailableError) Error() string { return e.why.Error() }

func unavailable(why error) error { return &unavailableError{why} }

// settleTrack decides whether a missing stream fails the request: it does if
// the track was demanded; a deferred one is left out.
func (m *manager) settleTrack(track Track, nodeID datatype.NodeID, state trackState, s *resolvedStream, err error) (*resolvedStream, error) {
	var missing *unavailableError
	switch {
	case !errors.As(err, &missing):
		return s, err
	case state == trackDemanded:
		return nil, missing.why
	}
	m.log.Info("camera.track.unavailable", slog.String("track", string(track)), slog.Uint64("node_id", uint64(nodeID)), slog.Any("err", missing.why))
	return nil, nil
}

// envelopeOfAudioStream is what an allocated audio stream delivers.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:224-232
// at 0bd06f2.
func envelopeOfAudioStream(s allocatedAudioStream) audioEnvelope {
	return audioEnvelope{codec: s.audioCodec, channelCount: s.channelCount, sampleRate: s.sampleRate, bitRate: s.bitRate, bitDepth: s.bitDepth}
}

// audioRequest is one audio track to resolve.
type audioRequest struct {
	t     target
	usage csdef.StreamUsageEnum
	sdp   *sdpVideoConstraints
	hints *audioHints
}

// resolveAudioStream resolves an audio track alone; a declined track is
// nil.
func (m *manager) resolveAudioStream(ctx context.Context, req audioRequest, state trackState) (*resolvedStream, error) {
	if state == trackDeclined {
		return nil, nil
	}
	return withEndpointLock(ctx, m, req.t, func() (*resolvedStream, error) {
		return withAllocationScope(ctx, m, func(scope *allocationScope) (*resolvedStream, error) {
			s, err := m.resolveAudioStreamLocked(ctx, req, scope)
			return m.settleTrack(TrackAudio, req.t.nodeID, state, s, err)
		})
	})
}

// resolveAudioStreamLocked makes one attempt, without the video path's ladder:
// a stream that is there, else a new one. Its error is for the caller's own
// values; everything else a session can go on without is an unavailableError.
// The caller holds the endpoint's lock and the scope.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1446-1653
// at 0bd06f2 in the order of the refusals and what each one is.
func (m *manager) resolveAudioStreamLocked(ctx context.Context, req audioRequest, scope *allocationScope) (*resolvedStream, error) {
	st, err := m.requireState(ctx, req.t)
	if err != nil {
		return nil, err
	}
	a := audioSearch{m: m, req: req, st: st}
	if err := a.plan(); err != nil {
		return nil, err
	}
	there := known(&m.leases, req.t, st.audio)
	if s := a.reusable(there); s != nil {
		return a.share(*s), nil
	}
	id, err := m.io.allocateAudio(ctx, req.t, csdef.AudioStreamAllocateRequest{
		StreamUsage: req.usage, AudioCodec: a.env.codec,
		ChannelCount: uint8(a.env.channelCount), SampleRate: uint32(a.env.sampleRate), //nolint:gosec // G115: from the camera's own lists
		BitRate: uint32(a.env.bitRate), BitDepth: uint8(a.env.bitDepth), //nolint:gosec // G115: from the camera's own lists
	})
	if err != nil {
		return nil, a.refused(err)
	}
	if ref := (streamRef{StreamAudio, id}); lists(there, ref) {
		s, err := matchedStream(ctx, m, req.t, ref, func(st *cameraState) []allocatedAudioStream { return st.audio })
		if err != nil {
			return nil, unavailable(err)
		}
		// A match is not equality: a reference camera is generous with bit
		// rate, channels and sample rate.
		if s.audioCodec != a.env.codec || !satisfiesAudioCallerBounds(&s, &a.bounds) {
			return nil, unavailable(a.incompatible(ReasonBounds))
		}
		return a.share(s), nil
	}
	m.hold(req.t, allocatedAudioStream{
		audioStreamID: id, streamUsage: req.usage, audioCodec: a.env.codec,
		channelCount: a.env.channelCount, sampleRate: a.env.sampleRate, bitRate: a.env.bitRate, bitDepth: a.env.bitDepth,
	}, scope)
	return &resolvedStream{streamID: id, audio: &a.env, provenance: ProvenanceAllocated}, nil
}

// audioSearch is one audio request against one state of the camera.
type audioSearch struct {
	m   *manager
	req audioRequest
	st  *cameraState
	// bounds are the caller's values, env the stream to ask for.
	bounds audioHints
	env    audioEnvelope
	// codecs are the camera's, empty until it is known to have audio.
	codecs []string
}

func (a *audioSearch) incompatible(reason IncompatibleReason) *IncompatibleError {
	return &IncompatibleError{Reason: reason, Track: TrackAudio, Device: append([]string{}, a.codecs...), Requested: append([]string{}, a.bounds.codecs...)}
}

// plan works out the stream to ask for.
func (a *audioSearch) plan() error {
	if a.req.hints != nil {
		a.bounds = *a.req.hints
	}
	// Nothing about the camera can change this one.
	if _, refused := mediaRefusal(a.req.sdp, "audio"); refused {
		return unavailable(a.incompatible(ReasonOffer))
	}
	if lacksFeature(a.st.features, csdef.FeatureAudio) {
		// MicrophoneCapabilities can be there without the feature; the command
		// cannot.
		e := a.incompatible(ReasonFeature)
		e.Feature = featureName(csdef.FeatureAudio)
		return unavailable(e)
	}
	mic := a.st.microphone
	if mic == nil || len(mic.supportedCodecs) == 0 || len(mic.supportedSampleRates) == 0 || len(mic.supportedBitDepths) == 0 {
		return unavailable(a.incompatible(ReasonCapability))
	}
	for _, c := range mic.supportedCodecs {
		a.codecs = append(a.codecs, AudioCodecName(c))
	}
	sel := computeAudioEnvelope(*mic, a.req.sdp, a.req.hints)
	switch {
	case sel.unsatisfiable != nil:
		e := a.incompatible(ReasonBounds)
		e.Bound = sel.unsatisfiable
		return e
	case sel.envelope == nil:
		return unavailable(a.incompatible(ReasonCodec))
	}
	a.env = *sel.envelope
	return nil
}

// reusable is a stream as good as the one to ask for, one of the same usage
// first; nil for none.
func (a *audioSearch) reusable(streams []allocatedAudioStream) *allocatedAudioStream {
	var best *allocatedAudioStream
	rank := func(s *allocatedAudioStream) int { return usageRank(s.streamUsage, a.req.usage, true) }
	for _, s := range streams {
		if satisfiesAudioCallerBounds(&s, &a.bounds) && s.audioCodec == a.env.codec && s.channelCount == a.env.channelCount && s.sampleRate == a.env.sampleRate &&
			(best == nil || rank(&s) < rank(best)) {
			best = &s
		}
	}
	return best
}

// share is a stream of the camera as the request's.
func (a *audioSearch) share(s allocatedAudioStream) *resolvedStream {
	env := envelopeOfAudioStream(s)
	return &resolvedStream{streamID: s.audioStreamID, audio: &env, provenance: existingStreamProvenance(a.m.leases.reused(a.req.t, s))}
}

// refused reads the camera's refusal.
func (a *audioSearch) refused(err error) error {
	if isTyped(err) && !isUnanswered(err) {
		return err
	}
	status, ok := deviceStatusOf(err)
	switch ladderReactionOf(status, ok) {
	case reactRethrow:
		return unavailable(err)
	case reactCapacity:
		occupied := []OccupyingStream{}
		for _, s := range a.st.audio {
			occupied = append(occupied, occupying(StreamAudio, s.audioStreamID, s.referenceCount))
		}
		return unavailable(exhausted(a.st, occupied))
	default:
		e := a.incompatible(ReasonBounds)
		e.DeviceStatus = &status
		return unavailable(e)
	}
}
