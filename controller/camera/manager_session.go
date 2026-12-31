// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/CameraStreamManager.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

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
// packages/ws-controller/src/camera/CameraStreamManager.ts:553-579 at
// 9df552b.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:596-607
// at 9df552b.
type startResult struct {
	sessionID uint16
	mode      Mode
	video     *resolvedStream
	audio     *resolvedStream
	talkback  bool
}

// refusalReason words why a registration was refused. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:115-120
// at 9df552b.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:122-127
// at 9df552b.
func cancelledBeforeOffer(r trackRefusal) error {
	reason := refusalReason(r)
	if reason == "" {
		reason = "it ended"
	}
	return stackError("the start was cancelled before the offer: %s", reason)
}

// givenUpSessionError tells the caller of a failed start whether a session may
// be left on the camera: failure is why its EndSession says nothing of that,
// "" after an answer, and ended whether the camera had the session.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:128-154
// at 9df552b.
func givenUpSessionError(r trackRefusal, id uint16, ended bool, failure string) error {
	reason := refusalReason(r)
	if failure != "" {
		if reason == "" {
			reason = "it ended before this controller could track it"
		}
		return stackError("the start gave WebRTC session %d up (%s), but %s; if the camera's next report lists the session, the controller ends it then", id, reason, failure)
	}
	switch {
	case reason == "":
		return stackError("WebRTC session %d ended while it was being started and cannot be used", id)
	case !ended:
		return stackError("the start gave WebRTC session %d up: %s before the camera had established it; EndSession answered NOT_FOUND, so the camera has no such session", id, reason)
	}
	return stackError("the start ended WebRTC session %d: %s before the camera had established it", id, reason)
}

// stoppedBy is the end of a session another owner stopped. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:156-159
// at 9df552b.
func stoppedBy(requestedBy string) sessionEnd {
	return sessionEnd{cause: endOtherConnection, requestedBy: requestedBy}
}

// startStream opens a session for args and returns it with its streams. All of
// it is under the endpoint's lock: the camera counts the session on its
// streams only once it is open, and until then they look free to another
// request's eviction.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:1998-2214
// at 9df552b in the order of the steps and what a failure of each leaves.
func (m *manager) startStream(ctx context.Context, args startArgs) (*startResult, error) {
	s := &sessionStart{m: m, args: args, offer: args.sdp}
	if args.sdp != nil {
		parsed := parseSdpVideoConstraints(*args.sdp)
		s.sdp = &parsed
		if !args.talkback {
			rewritten := withoutTalkback(*args.sdp, parsed.sendingAudioSections)
			s.offer = &rewritten
		}
	}
	// Before the first wait, so a release from here on claims this
	// registration. The key check is part of it: two concurrent starts of
	// the connection cannot both register one key.
	var err error
	if s.pending, err = m.sessions.begin(sessionScope{args.t, sessionOwner{args.connectionID, args.clientSessionKey}}); err != nil {
		return nil, err
	}
	defer m.sessions.finish(s.pending)
	return withEndpointLock(ctx, m, args.t, func() (*startResult, error) {
		if err := s.checkpoint(); err != nil {
			return nil, err
		}
		if s.st, err = m.requireStreamingState(ctx, args.t); err != nil {
			return nil, err
		}
		return withAllocationScope(ctx, m, func(scope *allocationScope) (*startResult, error) {
			s.scope = scope
			if err := s.resolveTracks(ctx); err != nil {
				return nil, err
			}
			return s.open(ctx)
		})
	})
}

// sessionStart is one session being started.
type sessionStart struct {
	m       *manager
	args    startArgs
	pending *lifecycle
	// offer is the SDP to send, nil to ask the camera for one; sdp is what the
	// host's says.
	offer *string
	sdp   *sdpVideoConstraints
	st    *cameraState
	scope *allocationScope

	video, audio *resolvedStream
}

// checkpoint is passed before each step that costs the camera something: it
// fails once somebody claimed the start.
func (s *sessionStart) checkpoint() error {
	if r := s.m.sessions.claimRefusal(s.pending); r != trackAccepted {
		return cancelledBeforeOffer(r)
	}
	return nil
}

// resolveTracks gives the session its streams, video first, as it is the one
// that may evict others.
func (s *sessionStart) resolveTracks(ctx context.Context) error {
	if s.wantsTalkback() && !s.cameraTalks() {
		s.logTalkback(ctx, "camera.talkback.unsupported")
	}
	var err error
	if s.args.videoState != trackDeclined {
		video, verr := s.resolveVideo(ctx)
		if s.video, err = s.m.settleTrack(TrackVideo, s.args.t.nodeID, s.args.videoState, video, verr); err != nil {
			return err
		}
	}
	if err := s.checkpoint(); err != nil {
		return err
	}
	if s.args.audioState != trackDeclined {
		audio, aerr := s.m.resolveAudioStreamLocked(ctx, audioRequest{t: s.args.t, usage: s.args.usage, sdp: s.sdp, hints: s.args.audio}, s.scope)
		if s.audio, err = s.m.settleTrack(TrackAudio, s.args.t.nodeID, s.args.audioState, audio, aerr); err != nil {
			return err
		}
	}
	if s.wantsTalkback() && s.cameraTalks() && s.audio == nil {
		s.logTalkback(ctx, "camera.talkback.no_audio")
	}
	if s.video == nil && s.audio == nil {
		return &IncompatibleError{Reason: ReasonNoMedia, Device: []string{}, Requested: []string{}}
	}
	return nil
}

// resolveVideo finds the video stream, or why there is none.
func (s *sessionStart) resolveVideo(ctx context.Context) (*resolvedStream, error) {
	missing := &IncompatibleError{Track: TrackVideo, Device: []string{}, Requested: append([]string{}, s.args.videoCodecs...)}
	if _, refused := mediaRefusal(s.sdp, "video"); refused {
		// Refused by the offer: do not allocate.
		missing.Reason = ReasonOffer
		return nil, unavailable(missing)
	}
	if lacksFeature(s.st.features, csdef.FeatureVideo) {
		missing.Reason, missing.Feature = ReasonFeature, featureName(csdef.FeatureVideo)
		return nil, unavailable(missing)
	}
	// Each codec once, also in the error: matterjs-server passes one for every
	// rate-distortion point (BD-matterjs-server-Camera-CodecsNamedOnce).
	codec, err := preferredVideoCodec(s.st.codecs(), s.sdp, s.args.videoCodecs)
	if err != nil {
		return nil, err
	}
	return s.m.resolveVideoStreamLocked(ctx, videoRequest{
		t: s.args.t, usage: s.args.usage, limits: videoCodecLimitsOf(s.sdp, codec), hints: s.args.video, allowEviction: s.args.allowEviction,
	}, s.scope)
}

// wantsTalkback reports whether the caller wants to speak and its offer sends
// audio.
func (s *sessionStart) wantsTalkback() bool {
	return s.args.talkback && s.sdp != nil && len(s.sdp.sendingAudioSections) > 0
}

func (s *sessionStart) cameraTalks() bool {
	talk := s.st.twoWayTalkSupport
	return talk != nil && (*talk == csdef.TwoWayTalkSupportTypeHalfDuplex || *talk == csdef.TwoWayTalkSupportTypeFullDuplex)
}

func (s *sessionStart) logTalkback(ctx context.Context, event string) {
	s.m.log.InfoContext(ctx, event, slog.Uint64("node_id", uint64(s.args.t.nodeID)), slog.Int("endpoint", int(s.args.t.endpointID)))
}

// open sends the offer and opens the session in the registry.
func (s *sessionStart) open(ctx context.Context) (*startResult, error) {
	if err := s.checkpoint(); err != nil {
		return nil, err
	}
	id, err := s.sendOffer(ctx)
	if err != nil {
		return nil, err
	}
	switch refusal := s.m.sessions.track(s.pending); refusal {
	case trackAccepted:
	case refusalSuperseded:
		return nil, stackError("WebRTC session %d ended while it was being started, and its id names another session now", id)
	default:
		return nil, s.giveUp(ctx, id, refusal)
	}
	mode := ModeProvideOffer
	if s.args.sdp == nil {
		mode = ModeSolicitOffer
	}
	return &startResult{sessionID: id, mode: mode, video: s.video, audio: s.audio, talkback: s.wantsTalkback() && s.cameraTalks() && s.audio != nil}, nil
}

// sendOffer makes the camera open the session, by SolicitOffer without an SDP
// and by ProvideOffer with one. The registry is told the id from inside
// establish, in time for an early End.
func (s *sessionStart) sendOffer(ctx context.Context) (uint16, error) {
	usage := wpdef.StreamUsageEnum(s.args.usage)
	o := offer{sdp: s.offer, usage: &usage, iceServers: s.args.iceServers, icePolicy: s.args.icePolicy, metadata: &s.args.metadata}
	if s.video != nil {
		o.video.list = &[]uint16{s.video.streamID}
	}
	if s.audio != nil {
		o.audio.list = &[]uint16{s.audio.streamID}
	}
	answer, err := s.m.provider.establish(ctx, s.args.t, o, func(id uint16) *lifecycle {
		s.m.sessions.established(s.pending, id)
		if s.args.establishing != nil {
			s.args.establishing(id, s.pending)
		}
		return s.pending
	})
	if err != nil {
		return 0, s.m.privacyFailure(ctx, s.args.t, err, func(p privacyState) []PrivacyMode { return sessionPrivacyModes(p, s.args.usage) })
	}
	return answer.sessionID, nil
}

// giveUp cleans up after a start that lost its claim to the session it has
// just opened. The EndSession is the registry's (stop), so a client stopping
// the same id meanwhile shares it. Without a clean answer the provider's
// leftover sweep takes over (abandon).
func (s *sessionStart) giveUp(ctx context.Context, id uint16, refusal trackRefusal) error {
	answer := newOutcome[bool]()
	s.m.sessions.gaveUp(s.pending, answer)
	cctx, cancel := cleanupContext(ctx, s.m.clk)
	defer cancel()
	k := sessionKey{s.args.t, id}
	ended, err := s.m.stop(cctx, k, sessionEnd{cause: endReleased})
	var failure string
	if err != nil {
		failure = "EndSession failed (" + err.Error() + ")"
		if cctx.Err() != nil {
			failure = "EndSession got no answer within the cleanup budget"
			err = stackError("EndSession for WebRTC session %d got no answer within the cleanup budget", id)
		}
		s.m.provider.abandon(k)
	}
	answer.resolve(ended, err)
	return givenUpSessionError(refusal, id, ended, failure)
}

// stopStreamByKey lets a client stop a session by its own name for it, which
// it has before the camera gave an id. So the session may still be starting:
// then the start is cancelled and its end awaited.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2256-2273
// at 9df552b.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2285-2308
// at 9df552b.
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
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2345-2359
// at 9df552b.
func (m *manager) endSessionForClient(ctx context.Context, t target, id uint16, requestedBy string, send func(context.Context) error) error {
	return m.sessions.endSession(ctx, sessionKey{t, id}, stoppedBy(requestedBy), send)
}

// releaseConnection ends every session a released owner owned. Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2370-2374
// at 9df552b. The ends that failed are returned (releaseSessions).
func (m *manager) releaseConnection(ctx context.Context, owner string) error {
	return m.releaseSessions(ctx, func(s sessionScope) bool { return s.connectionID == owner })
}

// stopAll is releaseSessions for every owner; the service calls it at
// shutdown.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2375-2379
// at 9df552b.
func (m *manager) stopAll(ctx context.Context) error {
	return m.releaseSessions(ctx, func(sessionScope) bool { return true })
}

// shutdown is the Service's Close: every start that registers from now on
// is refused with ErrClosed — one that passed StartStream's closed check
// just before Close would otherwise open a session nothing ends — and
// stopAll ends the rest. stopAll itself keeps the manager usable, as a
// ported case starts again after it
// (manager_slice_d_parity_matterjsserver_test.go). untracked, when not
// nil, runs alongside stopAll: it ends the sessions the registry does not
// hold. The ends that failed, of both, are returned.
func (m *manager) shutdown(ctx context.Context, untracked func(ctx context.Context) error) error {
	m.sessions.closeStarts()
	if untracked == nil {
		return m.stopAll(ctx)
	}
	rest := make(chan error, 1)
	go func() { rest <- untracked(ctx) }()
	return errors.Join(m.stopAll(ctx), <-rest)
}

// releaseUntracked ends the sessions the registry does not hold, as
// release does.
func (m *manager) releaseUntracked(ctx context.Context, sessions []sessionKey) error {
	ends := make([]releasedSession, len(sessions))
	for i, k := range sessions {
		ends[i].sessionKey = k
	}
	return m.release(ctx, ends, nil)
}

// releasedSession is a session a release ends; life is nil for one the registry
// does not hold.
type releasedSession struct {
	sessionKey
	life *lifecycle
}

// releaseSessions ends what a gone owner, or the whole service, leaves behind,
// and returns once it is ended or the cleanup budget is spent. A session whose
// end failed stays in the registry, so a second release or a stop by its id
// reaches it, and the leftover sweep ends it after one of the camera's next
// reports: no owner is left who would. The source's release
// leaves such a session to a later pass. BD-matterjs-server-Camera-SessionWatch.
//
// Mirrors #releaseSessions of matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2380-2400 at 9df552b.
func (m *manager) releaseSessions(ctx context.Context, matches func(sessionScope) bool) error {
	claimed := m.sessions.claim(matches)
	sessions := make([]releasedSession, len(claimed.tracked))
	for i, s := range claimed.tracked {
		sessions[i] = releasedSession{s.key(), s}
	}
	return m.release(ctx, sessions, claimed.starting)
}

// release ends sessions concurrently and within one cleanup budget, each
// through the registry's stop, so the end is announced as a release, and
// then waits for the starts, which end their own. The ends that failed,
// and the budget's end when it cut the wait short, are returned.
func (m *manager) release(ctx context.Context, sessions []releasedSession, starting []<-chan struct{}) error {
	if len(sessions) == 0 && len(starting) == 0 {
		return nil
	}
	cctx, cancel := cleanupContext(ctx, m.clk)
	defer cancel()
	ends := make(chan error, len(sessions))
	for _, s := range sessions {
		go func() {
			k := s.sessionKey
			_, err := m.stop(cctx, k, sessionEnd{cause: endReleased})
			if err != nil {
				if m.sessions.releaseFailed(s.life) {
					m.provider.sweepAgain(k.target)
				}
				m.log.WarnContext(cctx, "camera.session.release_failed", slog.Int("webrtc_session_id", int(k.id)), slog.Uint64("node_id", uint64(k.nodeID)), slog.Any("err", err))
				err = fmt.Errorf("camera: ending session %d of node %d: %w", k.id, k.nodeID, err)
			}
			ends <- err
		}()
	}
	var failed []error
	for range sessions {
		select {
		case err := <-ends:
			failed = append(failed, err)
		case <-cctx.Done():
			return releaseCut(failed, ends, cctx.Err())
		}
	}
	for _, settled := range starting {
		select {
		case <-settled:
		case <-cctx.Done():
			return releaseCut(failed, ends, cctx.Err())
		}
	}
	return errors.Join(failed...)
}

// releaseCut is the error of a release the cleanup budget cut short: what had
// failed by then, and the cut.
func releaseCut(failed []error, ends <-chan error, cut error) error {
	for {
		select {
		case err := <-ends:
			failed = append(failed, err)
		default:
			return errors.Join(append(failed, fmt.Errorf("camera: sessions still ending: %w", cut))...)
		}
	}
}
