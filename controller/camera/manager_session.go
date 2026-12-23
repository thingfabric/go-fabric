// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
)

// Mode is how a session's SDP exchange runs.
type Mode string

// The two modes, spelled as matterjs-server's wire spells them.
const (
	// ModeProvideOffer: the controller sent the host's offer; the camera
	// answers with an Answer signal.
	ModeProvideOffer Mode = "provide_offer"
	// ModeSolicitOffer: the controller asked the camera for an offer; the
	// camera sends an Offer signal, and the host answers with
	// [Session.ProvideAnswer].
	ModeSolicitOffer Mode = "solicit_offer"
)

// startArgs is one session start. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:537-563 at
// 0bd06f2.
type startArgs struct {
	t            target
	connectionID string
	usage        csdef.StreamUsageEnum
	sdp          *string
	videoState   trackState
	video        *videoHints
	videoCodecs  []string
	audioState   trackState
	audio        *audioHints
	iceServers   *[]wpdef.ICEServerStruct
	icePolicy    *string
	metadata     bool
	// allowEviction defaults to true in the request; here it is stated.
	allowEviction bool
	talkback      bool
	// establishing hears the id and the identity of the session the
	// registry knows under it.
	establishing     func(sessionID uint16, life *lifecycle)
	clientSessionKey string
}

// startResult is a started session. talkback is what became of the caller's
// wish to speak: it needs an offer that sends audio, a camera with two-way
// talk and an audio stream in the session.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:580-591
// at 0bd06f2.
type startResult struct {
	sessionID uint16
	mode      Mode
	video     *resolvedStream
	audio     *resolvedStream
	talkback  bool
}

// refusalReason words why a registration was refused. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:112-117
// at 0bd06f2.
func refusalReason(r trackRefusal) string {
	switch r {
	case refusalClaimed:
		return "the requesting owner was released or the service closed"
	case refusalStopped:
		return "the start was stopped by its key"
	default:
		return ""
	}
}

// cancelledBeforeOffer is the failure of a start stopped before its offer.
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:119-124
// at 0bd06f2.
func cancelledBeforeOffer(r trackRefusal) error {
	reason := refusalReason(r)
	if reason == "" {
		reason = "it ended"
	}
	return stackError("the start was cancelled before the offer: %s", reason)
}

// givenUpEnd is how the clean-up of a given-up start went; without answered
// the other fields say nothing.
type givenUpEnd struct {
	answered bool
	ended    bool
	err      error
}

// givenUpSessionError tells the caller of a failed start whether a session may
// be left on the camera.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:125-151
// at 0bd06f2.
func givenUpSessionError(r trackRefusal, id uint16, end givenUpEnd) error {
	reason := refusalReason(r)
	if !end.answered || end.err != nil {
		failure := "EndSession got no answer within the cleanup budget"
		if end.err != nil {
			failure = "EndSession failed (" + end.err.Error() + ")"
		}
		why := reason
		if why == "" {
			why = "it ended before this controller could track it"
		}
		return stackError("the start gave WebRTC session %d up (%s), but %s; if the camera's next report lists the session, the controller ends it then", id, why, failure)
	}
	if reason == "" {
		return stackError("WebRTC session %d ended while it was being started and cannot be used", id)
	}
	if !end.ended {
		return stackError("the start gave WebRTC session %d up: %s before the camera had established it; EndSession answered NOT_FOUND, so the camera has no such session", id, reason)
	}
	return stackError("the start ended WebRTC session %d: %s before the camera had established it", id, reason)
}

// stoppedBy is the end of a session another owner stopped. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:153-156
// at 0bd06f2.
func stoppedBy(requestedBy string) sessionEnd {
	return sessionEnd{cause: endOtherConnection, requestedBy: requestedBy}
}

// startStream opens a session for args and returns it with its streams. All of
// it is under the endpoint's lock: the camera counts the session on its
// streams only once it is open, and until then they look free to another
// request's eviction.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1955-1995
// at 0bd06f2.
func (m *manager) startStream(ctx context.Context, args startArgs) (*startResult, error) {
	var sdp *sdpVideoConstraints
	offer := args.sdp
	if args.sdp != nil {
		parsed := parseSdpVideoConstraints(*args.sdp)
		sdp = &parsed
		if !args.talkback {
			rewritten := withoutTalkback(*args.sdp, parsed.sendingAudioSections)
			offer = &rewritten
		}
	}
	// Before the first wait, so a release from here on claims this
	// registration. The key check is part of it: two concurrent starts of
	// the connection cannot both register one key.
	pending, err := m.sessions.begin(sessionScope{args.t, sessionOwner{args.connectionID, args.clientSessionKey}})
	if err != nil {
		return nil, err
	}
	defer m.sessions.finish(pending)
	return withEndpointLock(ctx, m, args.t, func() (*startResult, error) {
		if err := m.throwIfClaimed(pending); err != nil {
			return nil, err
		}
		st, err := m.requireStreamingState(ctx, args.t)
		if err != nil {
			return nil, err
		}
		return withAllocationScope(ctx, m, func(scope *allocationScope) (*startResult, error) {
			return m.establishSession(ctx, pending, args, offer, st, sdp, scope)
		})
	})
}

// throwIfClaimed is a start's checkpoint, passed before each step that costs
// the camera something.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2173-2185
// at 0bd06f2.
func (m *manager) throwIfClaimed(p *lifecycle) error {
	if r := m.sessions.claimRefusal(p); r != trackAccepted {
		return cancelledBeforeOffer(r)
	}
	return nil
}

// establishSession is startStream's body, inside the lock, the
// registration and the scope; every effect is registered with the scope
// where it happens. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:1993-2171 at
// 0bd06f2.
func (m *manager) establishSession( //nolint:gocyclo // one function, as the source is: video, audio, offer, track in order
	ctx context.Context, pending *lifecycle, args startArgs, offer *string, st *cameraState, sdp *sdpVideoConstraints, scope *allocationScope,
) (*startResult, error) {
	t := args.t
	talkbackOffered := args.talkback && sdp != nil && len(sdp.sendingAudioSections) > 0
	cameraTalks := st.twoWayTalkSupport != nil && (*st.twoWayTalkSupport == csdef.TwoWayTalkSupportTypeHalfDuplex || *st.twoWayTalkSupport == csdef.TwoWayTalkSupportTypeFullDuplex)
	if talkbackOffered && !cameraTalks {
		m.log.InfoContext(ctx, "camera.talkback.unsupported", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)))
	}
	var video, audio *resolvedStream
	if args.videoState != trackDeclined {
		requested := []string{}
		if args.videoCodecs != nil {
			requested = slices.Clone(args.videoCodecs)
		}
		var o trackOutcome
		switch {
		case func() bool { _, refused := mediaRefusal(sdp, "video"); return refused }():
			// Refused by the offer: do not allocate.
			o.unavailable = &IncompatibleError{Reason: ReasonOffer, Track: TrackVideo, Device: []string{}, Requested: requested}
		case lacksFeature(st.features, csdef.FeatureVideo):
			o.unavailable = &IncompatibleError{Reason: ReasonFeature, Track: TrackVideo, Feature: featureName(csdef.FeatureVideo), Device: []string{}, Requested: requested}
		default:
			codecs := make([]csdef.VideoCodecEnum, len(st.rateDistortionPoints))
			for i, p := range st.rateDistortionPoints {
				codecs[i] = p.codec
			}
			codec, err := preferredVideoCodec(codecs, sdp, args.videoCodecs)
			if err != nil {
				return nil, err
			}
			s, err := m.resolveVideoStreamLocked(ctx, videoRequest{t: t, usage: args.usage, limits: videoCodecLimitsOf(sdp, codec), hints: args.video, allowEviction: args.allowEviction}, scope)
			if err != nil {
				return nil, err
			}
			o.stream = s
		}
		var err error
		if video, err = m.resolveTrack(TrackVideo, t.nodeID, args.videoState, o); err != nil {
			return nil, err
		}
	}
	if err := m.throwIfClaimed(pending); err != nil {
		return nil, err
	}
	if args.audioState != trackDeclined {
		o, err := m.resolveAudioStreamLocked(ctx, audioRequest{t: t, usage: args.usage, sdp: sdp, hints: args.audio}, scope)
		if err != nil {
			return nil, err
		}
		if audio, err = m.resolveTrack(TrackAudio, t.nodeID, args.audioState, o); err != nil {
			return nil, err
		}
	}
	if talkbackOffered && cameraTalks && audio == nil {
		m.log.InfoContext(ctx, "camera.talkback.no_audio", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)))
	}
	if video == nil && audio == nil {
		return nil, &IncompatibleError{Reason: ReasonNoMedia, Device: []string{}, Requested: []string{}}
	}
	if err := m.throwIfClaimed(pending); err != nil {
		return nil, err
	}
	id, err := m.invokeEstablishingOffer(ctx, pending, args, offer, video, audio)
	if err != nil {
		return nil, err
	}
	switch refusal := m.sessions.track(pending); refusal {
	case trackAccepted:
	case refusalSuperseded:
		return nil, stackError("WebRTC session %d ended while it was being started, and its id names another session now", id)
	default:
		return nil, m.giveUp(ctx, pending, t, id, refusal)
	}
	mode := ModeProvideOffer
	if args.sdp == nil {
		mode = ModeSolicitOffer
	}
	return &startResult{sessionID: id, mode: mode, video: video, audio: audio, talkback: talkbackOffered && cameraTalks && audio != nil}, nil
}

// giveUp cleans up after a start that lost its claim to the session it has
// just opened. The EndSession is the registry's (stop), so a client stopping
// the same id meanwhile shares it. Without a clean answer the provider's
// leftover sweep takes over (abandon).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2118-2160
// at 0bd06f2.
func (m *manager) giveUp(ctx context.Context, pending *lifecycle, t target, id uint16, refusal trackRefusal) error {
	answer := newOutcome[bool]()
	m.sessions.gaveUp(pending, answer)
	cctx, cancel := cleanupContext(ctx, m.clk)
	ended, err := m.stop(cctx, sessionKey{t, id}, sessionEnd{cause: endReleased})
	timedOut := cctx.Err() != nil && err != nil
	cancel()
	end := givenUpEnd{answered: !timedOut, ended: ended, err: err}
	if timedOut {
		end.err = nil
		answer.resolve(false, stackError("EndSession for WebRTC session %d got no answer within the cleanup budget", id))
	} else {
		answer.resolve(ended, err)
	}
	if !end.answered || end.err != nil {
		m.provider.abandon(sessionKey{t, id})
	}
	return givenUpSessionError(refusal, id, end)
}

// invokeEstablishingOffer makes the camera open the session, by SolicitOffer
// without an SDP and by ProvideOffer with one. pending is told the id from
// inside establish, in time for an early End.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1918-1953
// at 0bd06f2.
func (m *manager) invokeEstablishingOffer(ctx context.Context, pending *lifecycle, args startArgs, sdp *string, video, audio *resolvedStream) (uint16, error) {
	usage := wpdef.StreamUsageEnum(args.usage)
	o := offer{sdp: sdp, usage: &usage, iceServers: args.iceServers, icePolicy: args.icePolicy, metadata: &args.metadata}
	if video != nil {
		o.video.list = &[]uint16{video.streamID}
	}
	if audio != nil {
		o.audio.list = &[]uint16{audio.streamID}
	}
	answer, err := m.provider.establish(ctx, args.t, o, func(id uint16) *lifecycle {
		m.sessions.established(pending, id)
		if args.establishing != nil {
			args.establishing(id, pending)
		}
		return pending
	})
	if err != nil {
		return 0, m.privacyFailure(ctx, args.t, err, func(p privacyState) []PrivacyMode { return sessionPrivacyModes(p, args.usage) })
	}
	return answer.sessionID, nil
}

// stopStreamByKey lets a client stop a session by its own name for it, which
// it has before the camera gave an id. So the session may still be starting:
// then the start is cancelled and its end awaited.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2213-2230
// at 0bd06f2.
func (m *manager) stopStreamByKey(ctx context.Context, t target, owner, key string) (bool, error) {
	s, tracked := m.sessions.find(sessionScope{t, sessionOwner{owner, key}})
	switch {
	case s == nil:
		return false, nil
	case tracked:
		return m.stopStream(ctx, t, s.id, owner)
	case !m.sessions.cancel(s):
		return false, nil
	default:
		return s.givenUp(ctx)
	}
}

// stopStream ends one session and leaves its streams allocated, for the next
// one. The result is what the camera said, true or NotFound's false. With an
// empty requestedBy the end is announced as a release.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2242-2265
// at 0bd06f2.
func (m *manager) stopStream(ctx context.Context, t target, id uint16, requestedBy string) (bool, error) {
	end := sessionEnd{cause: endReleased}
	if requestedBy != "" {
		end = stoppedBy(requestedBy)
	}
	return m.stop(ctx, sessionKey{t, id}, end)
}

// stop ends a session through the registry, which counts the EndSession
// and shares it with every other stop of the session.
func (m *manager) stop(ctx context.Context, k sessionKey, end sessionEnd) (bool, error) {
	return m.sessions.stop(ctx, k, end, m.sendEndSession(k))
}

// endSessionForClient lets a host send EndSession as a plain command (send)
// without the registry losing track of the session: listeners get the same
// event as from stopStream.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2302-2316
// at 0bd06f2.
func (m *manager) endSessionForClient(ctx context.Context, t target, id uint16, requestedBy string, send func(context.Context) error) error {
	return m.sessions.endSession(ctx, sessionKey{t, id}, stoppedBy(requestedBy), send)
}

// releaseConnection ends every session a released owner owned. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2327-2331
// at 0bd06f2. The ends that failed are returned (releaseSessions).
func (m *manager) releaseConnection(ctx context.Context, owner string) error {
	return m.releaseSessions(ctx, func(s sessionScope) bool { return s.connectionID == owner })
}

// stopAll is releaseSessions for every owner; the service calls it at
// shutdown.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2332-2336
// at 0bd06f2.
func (m *manager) stopAll(ctx context.Context) error {
	return m.releaseSessions(ctx, func(sessionScope) bool { return true })
}

// shutdown is the Service's Close: every start that registers from now on
// is refused with ErrClosed — one that passed StartStream's closed check
// just before Close would otherwise open a session nothing ends — and
// stopAll ends the rest (review II, R2-P1-cam-b-04). stopAll itself keeps
// the manager usable, as a ported case starts again after it
// (manager_slice_d_parity_matterjsserver_test.go). untracked, when not
// nil, runs alongside stopAll: it ends the sessions the registry does not
// hold. The ends that failed, of both, are returned.
func (m *manager) shutdown(ctx context.Context, untracked func(ctx context.Context) error) error {
	m.sessions.closeStarts()
	if untracked == nil {
		return m.stopAll(ctx)
	}
	var uerr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		uerr = untracked(ctx)
	}()
	err := m.stopAll(ctx)
	<-done
	return errors.Join(err, uerr)
}

// endFailures collects the failed ends of one release, each also logged
// where it happens.
type endFailures struct {
	mu   sync.Mutex
	errs []error
}

func (f *endFailures) add(err error) {
	f.mu.Lock()
	f.errs = append(f.errs, err)
	f.mu.Unlock()
}

// err is the failures joined, with the cleanup budget's end when it cut
// the wait short (cut not nil).
func (f *endFailures) err(cut error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cut != nil {
		return errors.Join(append(f.errs, fmt.Errorf("camera: sessions still ending: %w", cut))...)
	}
	return errors.Join(f.errs...)
}

// releaseUntracked ends the sessions the registry does not hold, as
// release does.
func (m *manager) releaseUntracked(ctx context.Context, sessions []sessionKey) error {
	return m.release(ctx, sessions, nil)
}

// releaseSessions ends what a gone owner, or the whole service, leaves behind,
// and returns once it is ended or the cleanup budget is spent.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2337-2361
// at 0bd06f2.
func (m *manager) releaseSessions(ctx context.Context, matches func(sessionScope) bool) error {
	claimed := m.sessions.claim(matches)
	sessions := make([]sessionKey, len(claimed.tracked))
	for i, s := range claimed.tracked {
		sessions[i] = s.key()
	}
	return m.release(ctx, sessions, claimed.starting)
}

// release ends sessions concurrently and within one cleanup budget, each
// through the registry's stop, so the end is announced as a release, and
// then waits for the starts, which end their own. The ends that failed,
// and the budget's end when it cut the wait short, are returned (review
// #151).
func (m *manager) release(ctx context.Context, sessions []sessionKey, starting []<-chan struct{}) error {
	if len(sessions) == 0 && len(starting) == 0 {
		return nil
	}
	cctx, cancel := cleanupContext(ctx, m.clk)
	defer cancel()
	var failed endFailures
	done := make(chan struct{}, len(sessions))
	for _, k := range sessions {
		go func() {
			defer func() { done <- struct{}{} }()
			if _, err := m.stop(cctx, k, sessionEnd{cause: endReleased}); err != nil {
				m.log.WarnContext(cctx, "camera.session.release_failed", slog.Int("webrtc_session_id", int(k.id)), slog.Uint64("node_id", uint64(k.nodeID)), slog.Any("err", err))
				failed.add(fmt.Errorf("camera: ending session %d of node %d: %w", k.id, k.nodeID, err))
			}
		}()
	}
	for range sessions {
		select {
		case <-done:
		case <-cctx.Done():
			return failed.err(cctx.Err())
		}
	}
	for _, settled := range starting {
		select {
		case <-settled:
		case <-cctx.Done():
			return failed.err(cctx.Err())
		}
	}
	return failed.err(nil)
}
