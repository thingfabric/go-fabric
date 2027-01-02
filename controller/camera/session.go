// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/server/startingSessionSignalling.ts (matterjs-server) — pin lifts are followed function by function.

// Structure: parallel to packages/ws-controller/src/camera/cameraCommands.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// clientSessionKeyMaxLength bounds an owner's key for a session. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraCommands.ts:304
// at 9df552b (CLIENT_SESSION_KEY_MAX_LENGTH; the check, toClientSessionKey,
// :309-311).
const clientSessionKeyMaxLength = 128

// StartRequest is one session start. A zero numeric bound and a nil
// pointer are unstated.
type StartRequest struct {
	Node     *client.Node
	Endpoint datatype.EndpointNumber
	// Usage is the session's stream usage: Recording, Analysis or
	// LiveView (Internal is the camera's own).
	Usage csdef.StreamUsageEnum
	// Offer is the host's SDP offer (ModeProvideOffer); nil asks the
	// camera for one (ModeSolicitOffer).
	Offer *string
	// Video is what the session asks of video: the zero value takes a
	// stream when the camera has one, [DemandVideo] demands one within its
	// bounds, [DeclineVideo] asks for none.
	Video VideoTrack
	// Audio is what the session asks of audio, as Video is: the zero
	// value, [DemandAudio] or [DeclineAudio].
	Audio AudioTrack
	// ICEServers and ICETransportPolicy go to the camera as stated; the
	// zero policy states none.
	ICEServers         []wpdef.ICEServerStruct
	ICETransportPolicy ICETransportPolicy
	MetadataEnabled    bool
	// AllowEviction false protects other controllers' idle streams on a full
	// camera, at the price of a refusal or a lesser stream. nil is true.
	AllowEviction *bool
	// Talkback forwards the offer's sending audio sections unchanged;
	// without it they are rewritten not to send. It needs an Offer.
	Talkback bool
	// SessionRef is who the session belongs to and the owner's own name
	// for it: Owner's sessions end with [Service.Release]; Key, unique
	// among the owner's starting and open sessions, is what
	// [Service.StopByKey] takes.
	SessionRef
}

// VideoTrack is what a start asks of video: the zero value takes a stream
// when the camera has one, [DemandVideo] demands one within its bounds,
// [DeclineVideo] asks for none. A track that is declined and bounded at
// once cannot be stated.
type VideoTrack struct {
	state  trackState
	bounds VideoBounds
}

// DemandVideo demands a video stream within b.
func DemandVideo(b VideoBounds) VideoTrack { return VideoTrack{state: trackDemanded, bounds: b} }

// DeclineVideo asks for no video stream.
func DeclineVideo() VideoTrack { return VideoTrack{state: trackDeclined} }

// Declined reports whether t asks for no video.
func (t VideoTrack) Declined() bool { return t.state == trackDeclined }

// Bounds are the bounds t demands a stream within; false when t demands
// none.
func (t VideoTrack) Bounds() (VideoBounds, bool) { return t.bounds, t.state == trackDemanded }

// AudioTrack is what a start asks of audio: the zero value takes a stream
// when the camera has one, [DemandAudio] demands one with its values,
// [DeclineAudio] asks for none.
type AudioTrack struct {
	state  trackState
	bounds AudioBounds
}

// DemandAudio demands an audio stream with b's values.
func DemandAudio(b AudioBounds) AudioTrack { return AudioTrack{state: trackDemanded, bounds: b} }

// DeclineAudio asks for no audio stream.
func DeclineAudio() AudioTrack { return AudioTrack{state: trackDeclined} }

// Declined reports whether t asks for no audio.
func (t AudioTrack) Declined() bool { return t.state == trackDeclined }

// Bounds are the values t demands a stream with; false when t demands
// none.
func (t AudioTrack) Bounds() (AudioBounds, bool) { return t.bounds, t.state == trackDemanded }

// ICETransportPolicy is the ICE transport policy a session's offer states
// to the camera (the WebRTC policies "all" and "relay"); the zero value
// states none. The camera takes it as a string of at most the field's
// length, so another value is sent as given.
type ICETransportPolicy string

// The WebRTC ICE transport policies.
const (
	ICETransportPolicyAll   ICETransportPolicy = "all"
	ICETransportPolicyRelay ICETransportPolicy = "relay"
)

// VideoBounds are a start's video bounds; each stated one is hard. A nil
// field is unstated; a stated one is held to its field's range in the
// cluster's model, so a stated 0 is refused where the floor is 1, as
// matterjs-server refuses it (toOptionalNumber against
// CAMERA_FIELD_RANGES, cameraCommands.ts:378-382 and
// cameraFieldRanges.ts:48-56 at 9df552b).
type VideoBounds struct {
	// Codecs are the codecs the host accepts, in its order of preference;
	// nil is any.
	Codecs []csdef.VideoCodecEnum
	// MaxResolution above the frame size of the offer's level is asked for
	// all the same, at the frame rate the level allows at its own size: a
	// browser decodes more than the level it offers. Without a MaxResolution
	// the level is the ceiling.
	MinResolution, MaxResolution *csdef.VideoResolutionStruct
	MinFrameRate, MaxFrameRate   *uint16
	MinBitRate, MaxBitRate       *uint32
	Overlays                     Overlays
}

// Overlays are the watermark and on-screen display flags; nil is
// unstated, which is not the same as off.
type Overlays struct {
	Watermark *bool
	OSD       *bool
}

// AudioBounds are a start's audio values; each stated one is exact. A
// nil field is unstated; a stated one is held to its field's range, as
// [VideoBounds]' are.
type AudioBounds struct {
	// Codecs are the codecs the host accepts, in its order of preference;
	// nil is any.
	Codecs       []csdef.AudioCodecEnum
	ChannelCount *uint8
	SampleRate   *uint32
	BitRate      *uint32
}

// VideoEnvelope is what a video stream delivers.
type VideoEnvelope struct {
	Codec                        csdef.VideoCodecEnum
	MinResolution, MaxResolution csdef.VideoResolutionStruct
	MinFrameRate, MaxFrameRate   uint16
	MinBitRate, MaxBitRate       uint32
	KeyFrameInterval             uint16
	// Overlays are nil when the stream has no such overlay.
	Overlays Overlays
}

// AudioEnvelope is what an audio stream delivers.
type AudioEnvelope struct {
	Codec        csdef.AudioCodecEnum
	ChannelCount uint8
	SampleRate   uint32
	BitRate      uint32
	BitDepth     uint8
}

// BudgetNarrowing is what the camera's encoder budget made a start give
// up of its first window; a zero field gave up nothing.
type BudgetNarrowing struct {
	MaxFrameRate  uint16
	MaxResolution *csdef.VideoResolutionStruct
}

// Lease is a stream a session carries: how it came to serve, and what it
// delivers (Video for a video stream, Audio for audio). Degraded: the
// stream misses the window the controller would have allocated.
type Lease struct {
	Kind           StreamKind
	ID             uint16
	Provenance     Provenance
	Degraded       bool
	Video          *VideoEnvelope
	Audio          *AudioEnvelope
	BudgetNarrowed *BudgetNarrowing
}

func leaseOf(kind StreamKind, r *resolvedStream) Lease {
	l := Lease{Kind: kind, ID: r.streamID, Provenance: r.provenance, Degraded: r.degraded}
	if v := r.video; v != nil {
		l.Video = &VideoEnvelope{
			Codec: v.codec, MinResolution: wireResolution(v.minResolution), MaxResolution: wireResolution(v.maxResolution),
			MinFrameRate: uint16(v.minFrameRate), MaxFrameRate: uint16(v.maxFrameRate), //nolint:gosec // G115: within the stream's uint16 range
			MinBitRate: uint32(v.minBitRate), MaxBitRate: uint32(v.maxBitRate), //nolint:gosec // G115: within the stream's uint32 range
			KeyFrameInterval: uint16(v.keyFrameInterval), //nolint:gosec // G115: within the stream's uint16 range
			Overlays:         Overlays{Watermark: wireFlag(v.overlays.watermark), OSD: wireFlag(v.overlays.osd)},
		}
	}
	if a := r.audio; a != nil {
		l.Audio = &AudioEnvelope{Codec: a.codec, ChannelCount: uint8(a.channelCount), SampleRate: uint32(a.sampleRate), BitRate: uint32(a.bitRate), BitDepth: uint8(a.bitDepth)} //nolint:gosec // G115: the camera's own widths
	}
	if n := r.budgetNarrowed; n != nil {
		b := &BudgetNarrowing{MaxFrameRate: uint16(n.maxFrameRate)} //nolint:gosec // G115: a frame rate
		if n.maxResolution != (resolution{}) {
			res := wireResolution(n.maxResolution)
			b.MaxResolution = &res
		}
		l.BudgetNarrowed = b
	}
	return l
}

// Session is a WebRTC session the service opened. Signals carries the
// camera's half of the signalling, from the camera's first signal on —
// one sent before StartStream returned is kept — and is closed once the
// session ended, whatever ended it.
type Session struct {
	ID       uint16
	Node     *client.Node
	Endpoint datatype.EndpointNumber
	Mode     Mode
	// Streams are the session's video and audio streams.
	Streams []Lease
	// Evicted are the video streams the start deallocated to make room.
	Evicted []uint16
	// Talkback: the host's audio is played. False although asked for means the
	// offer sends none, the camera has no two-way talk or the session got no
	// audio stream.
	Talkback bool
	// SessionRef is the start's owner and key.
	SessionRef

	svc *Service
	t   target
	box *mailbox
	// life is the session's identity in the manager's registry: an end
	// announced for another session that had the same id leaves this one
	// alone.
	life *lifecycle
}

// Signals is the camera's signalling of the session. The service holds
// what the host has not read yet up to 1024 signals and 1 MiB of SDP,
// candidate and ICE server text; a camera that signals past either bound
// while the host does not read ends the session: Signals closes at once,
// without the signals it held, and the end is announced as
// [EndSignalOverflow] after an EndSession to the camera. Once the session
// ended otherwise, what the host has not read within ten seconds of the
// end — the camera's End among it — is discarded and Signals closes: a
// host that reads its Signals gets every signal, and one that dropped its
// Session holds nothing past the grace.
func (s *Session) Signals() <-chan controller.CameraSignal { return s.box.out }

// ProvideAnswer sends the host's SDP answer to a camera's Offer
// (ModeSolicitOffer); it travels over TCP (the command's Large Message
// quality). The request is held to the cluster's model first, as
// [Provider.ProvideAnswer] holds it. Once the session ended nothing is
// sent and it is [ErrSessionEnded], also when the camera gave its id to
// another one. After the service's Close it is [ErrClosed].
func (s *Session) ProvideAnswer(ctx context.Context, sdp string) error {
	if s.svc.isClosed() {
		return ErrClosed
	}
	req := wpdef.ProvideAnswerRequest{WebRtcSessionId: s.ID, Sdp: sdp}
	if err := CheckProviderRequest(s.Node.Version(), req); err != nil {
		return err
	}
	if s.svc.m.sessions.ended(s.life) {
		return ErrSessionEnded
	}
	return s.svc.io.command(ctx, s.t, req)
}

// ProvideICECandidates sends the host's candidates as
// [Service.ProvideICECandidates] does, for this session: once it ended,
// nothing is sent, also when the camera gave its id to another one.
func (s *Session) ProvideICECandidates(ctx context.Context, candidates []wpdef.ICECandidateStruct) error {
	return s.svc.provideICECandidates(ctx, s.Node, sessionKey{s.t, s.ID}, candidates, func() bool { return s.svc.m.sessions.ended(s.life) })
}

// ProvideICECandidates sends the host's candidates for the camera's session id,
// in order, in as many ProvideICECandidates as keep each within one Matter
// message over UDP. Every one of them is tried, and the first failure is
// returned. Once the session ended, whoever ended it, no further one goes out,
// which is the failure [ErrSessionEnded] unless an earlier one failed.
//
// The session may be a [Session] or one the host opened through a [Provider].
// For an id that names neither at the call, every command is sent and the
// camera's answer says what it knows of it, as matterjs-server sends them for
// every session named by id
// (provideAll with no throwIfRenamed, packages/ws-controller/src/server/WebSocketControllerHandler.ts:2138-2141
// at 9df552b). [Provider.ProvideICECandidates] is the command
// itself, sent once as given.
//
// The candidates are held to the cluster's model first by
// [CheckProviderRequest] (at least one candidate; ICECandidateStruct: a
// non-null sdpMid of at least one character); a refusal matches
// [ErrInvalidArgument] and sends nothing. After the service's Close it is
// [ErrClosed].
func (s *Service) ProvideICECandidates(ctx context.Context, node *client.Node, endpoint datatype.EndpointNumber, id uint16, candidates []wpdef.ICECandidateStruct) error {
	t, err := targetOf(node, endpoint)
	if err != nil {
		return err
	}
	k := sessionKey{t, id}
	return s.provideICECandidates(ctx, node, k, candidates, s.endOf(k))
}

// endOf reports of the session the id names now whether it has ended. It is
// about that session, not the id, which the camera may give to another one.
// Nothing is known of an id that names none.
func (s *Service) endOf(k sessionKey) (ended func() bool) {
	if life := s.m.sessions.holder(k); life != nil {
		return func() bool { return s.m.sessions.ended(life) }
	}
	if opening := s.ps.openingOf(k); opening != 0 {
		return func() bool { return s.ps.openingOf(k) != opening }
	}
	return func() bool { return false }
}

// provideICECandidates is both forms of ProvideICECandidates.
func (s *Service) provideICECandidates(ctx context.Context, node *client.Node, k sessionKey, candidates []wpdef.ICECandidateStruct, ended func() bool) error {
	if s.isClosed() {
		return ErrClosed
	}
	if err := CheckProviderRequest(node.Version(), wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: k.id, IceCandidates: candidates}); err != nil {
		return err
	}
	return provideCandidates(ctx, candidates, ended, func(ctx context.Context, send []wpdef.ICECandidateStruct) error {
		return s.io.command(ctx, k.target, wpdef.ProvideIceCandidatesRequest{WebRtcSessionId: k.id, IceCandidates: send})
	})
}

// provideCandidates sends the candidates in sends that fit the byte
// budget, each with provide, and answers with the first failure, else
// success. The end of the session, asked for ahead of each send, is the last
// failure there can be. Mirrors matterjs-server
// packages/ws-controller/src/server/WebSocketControllerHandler.ts:2126-2137
// (provideAll) at 9df552b, and :2153-2159 (trackedSessionId) for the end.
func provideCandidates(ctx context.Context, candidates []wpdef.ICECandidateStruct, ended func() bool, provide func(context.Context, []wpdef.ICECandidateStruct) error) error {
	var first error
	for _, send := range iceCandidateSends(candidates) {
		if ended() {
			return cmp.Or(first, ErrSessionEnded)
		}
		if err := provide(ctx, send); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Stop ends the session on the camera; its streams stay allocated for a
// later start. ended false: the camera no longer held it (NOT_FOUND). A
// refused EndSession is returned; the session stays open then, and Stop
// again is the retry. After the service's Close, which ended its
// sessions, it is [ErrClosed] and sends nothing; [Service.Release]
// retries an end Close could not make.
func (s *Session) Stop(ctx context.Context) (ended bool, err error) {
	if s.svc.isClosed() {
		return false, ErrClosed
	}
	return s.svc.m.stopStream(ctx, s.t, s.ID, s.Owner.name)
}

// iceCandidatesByteBudget is the room for the candidates of one
// ProvideICECandidates that fits a Matter message not sent over TCP: 1232
// bytes (Core §4.4.4) less 128 for the headers and the invoke around the
// fields. iceCandidateFramingBytes is one candidate's TLV framing. Mirrors
// matterjs-server packages/ws-controller/src/server/startingSessionSignalling.ts:15-27
// at 9df552b.
const (
	iceCandidatesByteBudget  = 1232 - 128
	iceCandidateFramingBytes = 16
)

// iceCandidateSends cuts the candidates, in order, into sends that each
// fit the byte budget; a candidate larger than the budget goes alone.
// Mirrors matterjs-server packages/ws-controller/src/server/startingSessionSignalling.ts:243-260
// at 9df552b.
func iceCandidateSends(candidates []wpdef.ICECandidateStruct) [][]wpdef.ICECandidateStruct {
	var sends [][]wpdef.ICECandidateStruct
	cur := make([]wpdef.ICECandidateStruct, 0, len(candidates))
	bytes := 0
	for _, c := range candidates {
		n := candidateBytes(c)
		if len(cur) > 0 && bytes+n > iceCandidatesByteBudget {
			sends = append(sends, cur)
			cur, bytes = nil, 0
		}
		cur = append(cur, c)
		bytes += n
	}
	if len(cur) > 0 {
		sends = append(sends, cur)
	}
	return sends
}

// candidateBytes is a candidate's size in a send: its framing and its
// strings.
func candidateBytes(c wpdef.ICECandidateStruct) int {
	n := iceCandidateFramingBytes + len(c.Candidate)
	if !c.SdpMid.Null {
		n += len(c.SdpMid.Value)
	}
	return n
}

// signalMailboxLimit and signalMailboxBytes bound what a session's
// mailbox holds for a host that has not read it yet: signals, and their
// SDP, candidate and ICE server bytes (signalBytes). The module's own
// choice; neither reference bounds the queue. A legitimate session sends
// one Offer or Answer, one End and its ICE candidates; trickled one per
// ICECandidates command, a camera that gathers one server-reflexive or
// relayed candidate per ICE server URL and address family sends about
// 200 for the most a start can hand it, 10 servers of 10 URLs each (the
// IceServers and Urls bounds of ProvideOffer in the generated definition,
// iceLimits). 1024 is that with fourfold headroom. In bytes such a
// session holds one SDP of at most one TCP message (64000 bytes,
// transport/tcp DefaultMaxPayloadSize) and a few hundred candidates of
// some hundred bytes; 1 MiB is that with ample headroom, and bounds what
// a flood of maximum-size messages can hold, where the count alone would
// let it hold 64 MB.
const (
	signalMailboxLimit = 1024
	signalMailboxBytes = 1 << 20
)

// endedSignalsGrace is how long an ended session's box still hands what
// it holds to a reader before it discards the rest and its pump ends. The
// module's own choice: a host that reads its Signals takes what the camera sent before the end —
// the End itself, typically — within milliseconds; ten seconds is the
// device cleanup budget, the time this module gives any teardown. A host
// that dropped its Session costs one goroutine and its held signals for
// that long, not until the service closes.
const endedSignalsGrace = deviceCleanupBudget

// signalBytes is a signal's size against signalMailboxBytes: its SDP, its
// candidates as a send counts them, and the ICE servers an Offer carries.
func signalBytes(sig controller.CameraSignal) int {
	n := len(sig.SDP)
	for _, c := range sig.Candidates {
		n += iceCandidateFramingBytes + len(c.Candidate)
		if !c.SdpMid.Null {
			n += len(c.SdpMid.Value)
		}
	}
	if servers := sig.Offer.IceServers; servers != nil {
		for _, srv := range *servers {
			for _, u := range srv.Urls {
				n += len(u)
			}
			if srv.Username != nil {
				n += len(*srv.Username)
			}
			if srv.Credential != nil {
				n += len(*srv.Credential)
			}
		}
	}
	if sig.Offer.IceTransportPolicy != nil {
		n += len(*sig.Offer.IceTransportPolicy)
	}
	return n
}

// mailbox holds a session's signals until the host reads them, so the
// serving goroutine that delivers a camera's signal never waits for the
// host — up to signalMailboxLimit signals and signalMailboxBytes bytes
// held. A signal past either bound overflows the box: it drops what it
// holds, closes out and refuses everything after; the Service ends the
// session.
type mailbox struct {
	mu     sync.Mutex
	queue  []controller.CameraSignal
	closed bool
	// held and heldBytes count the signals put and not yet handed to the
	// host: the queue's and the ones the pump took and still offers.
	held, heldBytes int
	overflowed      bool
	wake            chan struct{}
	out             chan controller.CameraSignal
	// done closes when the pump has ended.
	done chan struct{}
	// abandoned closes when no one will ever read out: the pump drops
	// what it holds and ends.
	abandoned chan struct{}
	abandon   sync.Once
	// ended closes when the session ended: the pump offers what it holds
	// for endedSignalsGrace on clk, then drops the rest and ends.
	ended chan struct{}
	end   sync.Once
	clk   clock.Clock
}

// newMailbox is a box whose pump runs until life ends at the latest; clk
// (nil: the system clock) times the grace of an ended session.
func newMailbox(life context.Context, clk clock.Clock) *mailbox {
	b := &mailbox{wake: make(chan struct{}, 1), out: make(chan controller.CameraSignal), done: make(chan struct{}), abandoned: make(chan struct{}), ended: make(chan struct{}), clk: clock.Or(clk)}
	go b.pump(life)
	return b
}

// put queues sig. It reports true once, for the signal that took the box
// past a bound: the box has then dropped its signals and closed, and the
// caller ends the session. A closed box drops sig.
func (b *mailbox) put(sig controller.CameraSignal) (overflowed bool) {
	n := signalBytes(sig)
	b.mu.Lock()
	switch {
	case b.closed:
	case b.held >= signalMailboxLimit || b.heldBytes+n > signalMailboxBytes:
		b.closed, b.overflowed, overflowed = true, true, true
		b.queue, b.held, b.heldBytes = nil, 0, 0
	default:
		b.queue = append(b.queue, sig)
		b.held++
		b.heldBytes += n
	}
	b.mu.Unlock()
	if overflowed {
		b.abandon.Do(func() { close(b.abandoned) })
		return true
	}
	b.notify()
	return false
}

// handed counts a signal the host took off the box.
func (b *mailbox) handed(sig controller.CameraSignal) {
	b.mu.Lock()
	if b.held > 0 {
		b.held--
		b.heldBytes = max(b.heldBytes-signalBytes(sig), 0)
	}
	b.mu.Unlock()
}

// close ends the session's box: it takes nothing more, hands what it
// holds to a reader for endedSignalsGrace, then discards the rest.
func (b *mailbox) close() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.end.Do(func() { close(b.ended) })
	b.notify()
}

// discard ends a mailbox whose Session never reached the host: the queued
// signals go and the pump ends at once, where close would have it wait for
// a reader of out that never comes.
func (b *mailbox) discard() {
	b.mu.Lock()
	b.closed = true
	b.queue, b.held, b.heldBytes = nil, 0, 0
	b.mu.Unlock()
	b.abandon.Do(func() { close(b.abandoned) })
}

func (b *mailbox) notify() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// pump hands the queued signals on in order and closes out once the box
// is closed and drained, discarded, ended for endedSignalsGrace, or the
// service's life ended. What it did not hand on is dropped.
func (b *mailbox) pump(life context.Context) {
	defer close(b.done)
	defer close(b.out)
	defer func() {
		b.mu.Lock()
		b.queue, b.held, b.heldBytes = nil, 0, 0
		b.mu.Unlock()
	}()
	ended := b.ended
	var grace <-chan time.Time
	var timer clock.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	// endGrace starts the grace once the session ended; ended is then
	// no longer selected.
	endGrace := func() {
		timer = b.clk.NewTimer(endedSignalsGrace)
		grace, ended = timer.C(), nil
	}
	for {
		b.mu.Lock()
		queue := b.queue
		b.queue = nil
		closed := b.closed
		b.mu.Unlock()
		for i := 0; i < len(queue); {
			select {
			case b.out <- queue[i]:
				b.handed(queue[i])
				i++
			case <-ended:
				endGrace()
			case <-grace:
				return
			case <-life.Done():
				return
			case <-b.abandoned:
				return
			}
		}
		if len(queue) > 0 {
			continue
		}
		if closed {
			return
		}
		select {
		case <-b.wake:
		case <-ended:
			endGrace()
		case <-life.Done():
			return
		case <-b.abandoned:
			return
		}
	}
}

// StartStream resolves the session's streams — reuse, allocate, narrow,
// evict, degrade — and opens the WebRTC session with ProvideOffer
// (Offer set) or SolicitOffer, as the controller's identity: the camera
// stores RootNodeID as the session's peer and signals back to the
// controller's requestor. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:1998-2214 at
// 9df552b.
func (s *Service) StartStream(ctx context.Context, req StartRequest) (*Session, error) {
	if s.isClosed() {
		return nil, ErrClosed
	}
	rec := s.diag.begin(req)
	args, err := req.args()
	if err != nil {
		//nolint:contextcheck // a kept report is written under the controller's lifetime, not the start's request
		s.diag.failed(nil, rec, err, false)
		return nil, err
	}
	sess := &Session{Node: req.Node, Endpoint: req.Endpoint, SessionRef: req.SessionRef, svc: s, t: args.t, box: newMailbox(s.life, s.m.clk)} //nolint:contextcheck // the mailbox lives as long as the service, not the call
	var registered *sessionKey
	args.establishing = func(id uint16, life *lifecycle) {
		k := sessionKey{args.t, id}
		registered = &k
		s.diag.bind(k, rec, life)
		sess.ID = id
		s.mu.Lock()
		sess.life = life
		s.sessions[k] = sess
		s.mu.Unlock()
	}
	res, err := s.m.startStream(ctx, args)
	if err != nil {
		// The host never learned the session's id: its held signals go,
		// and with them the pump that would wait for a reader.
		if registered != nil {
			s.mu.Lock()
			if s.sessions[*registered] == sess {
				delete(s.sessions, *registered)
			}
			s.mu.Unlock()
		}
		sess.box.discard()
		//nolint:contextcheck // a kept report is written under the controller's lifetime, not the start's request
		s.diag.failed(registered, rec, err, req.Node != nil && req.Node.ConnectionState() == client.Connected)
		return nil, err
	}
	s.diag.started(sessionKey{args.t, res.sessionID}, rec, res)
	sess.ID, sess.Mode, sess.Talkback = res.sessionID, res.mode, res.talkback
	if res.video != nil {
		sess.Streams = append(sess.Streams, leaseOf(StreamVideo, res.video))
		sess.Evicted = slices.Clone(res.video.evicted)
	}
	if res.audio != nil {
		sess.Streams = append(sess.Streams, leaseOf(StreamAudio, res.audio))
	}
	return sess, nil
}

// args checks a start against the cluster's field ranges and the rules a
// camera_start_stream follows, and converts it. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraCommands.ts parseStartStreamArgs
// (from :439) at 9df552b.
func (req StartRequest) args() (startArgs, error) {
	t, err := targetOf(req.Node, req.Endpoint)
	if err != nil {
		return startArgs{}, err
	}
	m := modelAt(req.Node.Version())
	if !usageAllowed(req.Usage) {
		return startArgs{}, invalidArguments("Usage %d is unknown or the camera's own", req.Usage)
	}
	if req.Talkback && req.Offer == nil {
		return startArgs{}, invalidArguments("Talkback requires an Offer; without one the answer decides talkback")
	}
	if req.Key != "" && req.Owner.IsZero() {
		return startArgs{}, invalidArguments("Key needs an Owner: a key names a session within its owner's")
	}
	if req.Key != "" && jsLength(req.Key) > clientSessionKeyMaxLength {
		return startArgs{}, invalidArguments("Key is longer than %d characters", clientSessionKeyMaxLength)
	}
	if req.ICETransportPolicy != "" && spec.StringLength(string(req.ICETransportPolicy)) > m.ice.maxTransportPolicyLength {
		return startArgs{}, invalidArguments("ICETransportPolicy is longer than %d characters", m.ice.maxTransportPolicyLength)
	}
	if err := m.ice.validateServers(req.ICEServers); err != nil {
		return startArgs{}, err
	}
	a := startArgs{t: t, connectionID: req.Owner.name, usage: req.Usage, sdp: req.Offer, metadata: req.MetadataEnabled, allowEviction: req.AllowEviction == nil || *req.AllowEviction, talkback: req.Talkback, clientSessionKey: req.Key}
	if req.ICEServers != nil {
		servers := slices.Clone(req.ICEServers)
		a.iceServers = &servers
	}
	if req.ICETransportPolicy != "" {
		p := string(req.ICETransportPolicy)
		a.icePolicy = &p
	}
	a.videoState = req.Video.state
	if b, ok := req.Video.Bounds(); ok {
		if a.video, a.videoCodecs, err = b.hints(&m.ranges); err != nil {
			return startArgs{}, err
		}
	}
	a.audioState = req.Audio.state
	if b, ok := req.Audio.Bounds(); ok {
		if a.audio, err = b.hints(&m.ranges); err != nil {
			return startArgs{}, err
		}
	}
	return a, nil
}

// codecNames are codecs by their wire names, as the stream policy compares
// them with an offer's; nil stays nil (any codec).
func codecNames[C any](codecs []C, name func(C) string) []string {
	if codecs == nil {
		return nil
	}
	out := make([]string, len(codecs))
	for i, c := range codecs {
		out[i] = name(c)
	}
	return out
}

// checkResolution refuses a stated resolution outside the cluster's
// range. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraCommands.ts:75-88 at 9df552b.
func (c *cameraRanges) checkResolution(r *csdef.VideoResolutionStruct, field string) (resolution, error) {
	if r == nil {
		return resolution{}, nil
	}
	w, h := c.resolutionWidth, c.resolutionHeight
	if int64(r.Width) < w.min || int64(r.Width) > w.max || int64(r.Height) < h.min || int64(r.Height) > h.max {
		return resolution{}, invalidArguments("%s is out of range: the width is %s, the height %s", field, rangeText(w), rangeText(h))
	}
	return resolutionOf(*r), nil
}

// checkRange refuses a stated value outside its field's range and is the
// value, 0 for an unstated (nil) one — every range's floor is at least 1,
// so 0 stays free to mean unstated inside the policy (a package test
// holds every hint range's floor at 1 or more). Mirrors
// matterjs-server's toOptionalNumber (defined at cameraCommands.ts:115-119,
// called at :378-382, at 9df552b): undefined is unstated, a stated value is held to the range
// fieldRange takes from the constraint (cameraFieldRanges.ts:48-56).
func checkRange[T ~uint8 | ~uint16 | ~uint32](v *T, field string, r fieldRange) (int, error) {
	if v == nil {
		return 0, nil
	}
	if n := int64(*v); n < r.min || n > r.max {
		return 0, invalidArguments("%s must be %s", field, rangeText(r))
	}
	// Saturated on a 32-bit build, as the camera's values are.
	return saturatedInt(uint32(*v), math.MaxInt), nil
}

// hints converts the video bounds. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraCommands.ts parseVideoHints
// (:372-407) at 9df552b.
func (b VideoBounds) hints(r *cameraRanges) (*videoHints, []string, error) {
	minFrameRate, err := checkRange(b.MinFrameRate, "Video.MinFrameRate", r.minFrameRate)
	if err != nil {
		return nil, nil, err
	}
	maxFrameRate, err := checkRange(b.MaxFrameRate, "Video.MaxFrameRate", r.maxFrameRate)
	if err != nil {
		return nil, nil, err
	}
	minBitRate, err := checkRange(b.MinBitRate, "Video.MinBitRate", r.minBitRate)
	if err != nil {
		return nil, nil, err
	}
	maxBitRate, err := checkRange(b.MaxBitRate, "Video.MaxBitRate", r.maxBitRate)
	if err != nil {
		return nil, nil, err
	}
	minRes, err := r.checkResolution(b.MinResolution, "Video.MinResolution")
	if err != nil {
		return nil, nil, err
	}
	maxRes, err := r.checkResolution(b.MaxResolution, "Video.MaxResolution")
	if err != nil {
		return nil, nil, err
	}
	h := &videoHints{
		videoRangeBounds: videoRangeBounds{
			minResolution: minRes, maxResolution: maxRes,
			minFrameRate: minFrameRate, maxFrameRate: maxFrameRate,
			minBitRate: minBitRate, maxBitRate: maxBitRate,
		},
		overlays: overlayBoundsOf(b.Overlays.Watermark, b.Overlays.OSD),
	}
	return h, codecNames(b.Codecs, VideoCodecName), nil
}

// hints converts the audio values. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraCommands.ts parseAudioHints
// (:409-424) at 9df552b.
func (b AudioBounds) hints(r *cameraRanges) (*audioHints, error) {
	channelCount, err := checkRange(b.ChannelCount, "Audio.ChannelCount", r.channelCount)
	if err != nil {
		return nil, err
	}
	sampleRate, err := checkRange(b.SampleRate, "Audio.SampleRate", r.sampleRate)
	if err != nil {
		return nil, err
	}
	bitRate, err := checkRange(b.BitRate, "Audio.BitRate", r.audioBitRate)
	if err != nil {
		return nil, err
	}
	return &audioHints{codecs: codecNames(b.Codecs, AudioCodecName), channelCount: channelCount, sampleRate: sampleRate, bitRate: bitRate}, nil
}

// validateServers holds typed ICE servers to the list's ceiling and
// each to validateServer. Mirrors matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:76-108 at
// 9df552b (toIceServer :76-100, toIceServers :103-108).
func (l *iceLimits) validateServers(servers []wpdef.ICEServerStruct) error {
	if len(servers) > l.maxServers {
		return invalidArguments("ICEServers takes 0 to %d entries", l.maxServers)
	}
	for i, s := range servers {
		if err := l.validateServer(s, fmt.Sprintf("ICEServers[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

// validateServer holds one ICE server, named name in a refusal, to the
// struct's ceilings, counted in UTF-8 bytes (spec.StringLength), and this
// controller's floor of one character. Both routes run it: a start's
// ICEServers and the ICE servers of a raw offer (checkFor).
func (l *iceLimits) validateServer(s wpdef.ICEServerStruct, name string) error {
	if len(s.Urls) == 0 || len(s.Urls) > l.maxUrls {
		return invalidArguments("%s.urls takes 1 to %d URLs", name, l.maxUrls)
	}
	for _, u := range s.Urls {
		if n := spec.StringLength(u); n == 0 || n > l.maxURLLength {
			return invalidArguments("%s.urls takes URLs of 1 to %d characters", name, l.maxURLLength)
		}
	}
	if s.Username != nil && (*s.Username == "" || spec.StringLength(*s.Username) > l.maxUsernameLength) {
		return invalidArguments("%s.username must be 1 to %d characters", name, l.maxUsernameLength)
	}
	if s.Credential != nil && (*s.Credential == "" || spec.StringLength(*s.Credential) > l.maxCredentialLength) {
		return invalidArguments("%s.credential must be 1 to %d characters", name, l.maxCredentialLength)
	}
	if s.Caid != nil && int64(*s.Caid) > l.caid.max {
		return invalidArguments("%s.caid must be %s", name, rangeText(l.caid))
	}
	return nil
}

// ResolutionTarget is a snapshot size a host wants: at least one side
// stated, 0 unstated.
type ResolutionTarget struct {
	Width, Height uint16
}

// SnapshotRequest is one still frame. Nil fields are unstated.
type SnapshotRequest struct {
	Node     *client.Node
	Endpoint datatype.EndpointNumber
	// MaxResolution is a ceiling on the frame.
	MaxResolution *csdef.VideoResolutionStruct
	// Resolution is the size the host wants; the camera gets the closest
	// it can give.
	Resolution *ResolutionTarget
	Codec      *csdef.ImageCodecEnum
	Overlays   Overlays
}

// Snapshot is one still frame and the stream it came from, which the
// camera keeps. Degraded: the frame is smaller than the best the request
// allowed.
type Snapshot struct {
	Data       []byte
	Codec      csdef.ImageCodecEnum
	Resolution csdef.VideoResolutionStruct
	Degraded   bool
	StreamID   uint16
	Provenance Provenance
}

// Snapshot returns one picture. The first call may allocate a stream for it,
// which later calls find again and [Service.ReleaseStream] frees. After Close
// it is [ErrClosed] and allocates nothing.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2432-2692
// at 9df552b.
func (s *Service) Snapshot(ctx context.Context, req SnapshotRequest) (*Snapshot, error) {
	if s.isClosed() {
		return nil, ErrClosed
	}
	t, err := targetOf(req.Node, req.Endpoint)
	if err != nil {
		return nil, err
	}
	maxRes, err := modelAt(req.Node.Version()).ranges.checkResolution(req.MaxResolution, "max_resolution")
	if err != nil {
		return nil, err
	}
	args := snapshotArgs{t: t, maxResolution: maxRes, codec: req.Codec, overlays: overlayBoundsOf(req.Overlays.Watermark, req.Overlays.OSD)}
	if rt := req.Resolution; rt != nil {
		if rt.Width == 0 && rt.Height == 0 {
			return nil, invalidArguments("resolution has neither a width nor a height")
		}
		args.target = &resolutionTarget{width: int(rt.Width), height: int(rt.Height)}
	}
	r, err := s.m.snapshot(ctx, args)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Data: r.data, Codec: r.codec, Resolution: wireResolution(r.resolution), Degraded: r.degraded, StreamID: r.streamID, Provenance: r.provenance}, nil
}

var _ = wrdef.ClusterID
