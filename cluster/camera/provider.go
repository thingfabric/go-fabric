// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.cpp: the commands and the checks of the ICE servers;
//   - examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp: the rules cited below.

// MaxSessionID is the highest WebRTC session id (chip
// WebRTCTransportProviderCluster.cpp:41).
const MaxSessionID uint16 = 65534

// ErrNoProviderPort reports a WebRtcTransportProvider built without its
// port.
var ErrNoProviderPort = errors.New("camera: WebRtcTransportProvider needs a ProviderPort")

// ErrNegativeMaxSessions reports a WebRtcTransportProvider built with a
// negative [ProviderConfig.MaxSessions] or
// [ProviderConfig.MaxSessionsPerFabric].
var ErrNegativeMaxSessions = errors.New("camera: WebRtcTransportProvider session bound is negative")

// ErrNegativeEvictIdle reports a WebRtcTransportProvider built with a
// negative [ProviderConfig.EvictIdle].
var ErrNegativeEvictIdle = errors.New("camera: WebRtcTransportProvider EvictIdle is negative")

// ProviderConfig carries the construction parameters of a [Provider].
type ProviderConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port is the camera's WebRTC stack; required.
	Port wpdef.ProviderPort
	// Streams is the camera's CameraAvStreamManagement server; nil is a
	// camera without streams, whose every offer fails the stream checks.
	Streams StreamSource
	// UTCTimeKnown reports whether the node's UTCTime is not null — a
	// turns: or stuns: ICE server needs it. nil reports known, as the
	// camera app's IsUTCTimeNull (webrtc-provider-manager.cpp:937-943).
	UTCTimeKnown func() bool
	// MaxSessions bounds the provider's sessions, CurrentSessions entries
	// the host set included: a new session over it is refused before a
	// session id is taken and before the port is asked — ProvideOffer
	// answers RESOURCE_EXHAUSTED, SolicitOffer is answered with an id and
	// the requestor is then sent End with OutOfResources. The bound of the
	// camera app's delegate, kMaxConcurrentWebRTCSessions (5; connectedhomeip
	// examples/camera-app/linux/src/clusters/webrtc-provider/
	// webrtc-provider-manager.cpp:39 at 043d5633). 0 is no bound beyond the
	// session ids; negative is [ErrNegativeMaxSessions]. The refused
	// SolicitOffer answers DeferredOffer false. Its End has no deadline of its own: the
	// PeerConnector's response timeouts bound it, and the Ends wait behind one sender in a
	// queue of at most the bound for each fabric; at worst a send that never returns holds
	// that sender, and every later over-bound SolicitOffer answers RESOURCE_EXHAUSTED.
	MaxSessions int
	// MaxSessionsPerFabric bounds the sessions of one fabric, counted over
	// the entries of the accessing fabric, the host's included, and refused
	// as [ProviderConfig.MaxSessions] is: this module's own bound, so one
	// fabric cannot take every session of the camera. 0 is no bound;
	// negative is [ErrNegativeMaxSessions].
	MaxSessionsPerFabric int
	// EvictIdle, when positive, lets a new session at a bound take the
	// place of the accessing fabric's entry whose signalling is oldest,
	// once that is at least EvictIdle old (issue #634): the entry leaves CurrentSessions, the
	// port's EndSession and the requestor's End both carry OutOfResources, and the offer goes on
	// to the port; the eviction stands whatever the port then answers, and the slot is then free.
	// Signalling is a session's accepted signalling in either direction: its commit as a new
	// session, an accepted re-offer, ProvideAnswer or ProvideICECandidates, and the camera's
	// [Provider.Offer], [Provider.Answer] and [Provider.IceCandidates];
	// a row the host set counts from the UpsertSession that entered it —
	// a later UpsertSession of the row does not count. Idle is
	// signalling-idle, not abandonment: a live view signals nothing once
	// it is up, so with EvictIdle set a fabric at its bound loses its
	// oldest established view to its own next offer once that view is
	// older than EvictIdle — replacement within the fabric, not the
	// detection of a dead session. Only a new session evicts (a re-offer
	// never does), one entry per offer, and only when that one makes
	// room: a table over the bound through the host's rows is refused as
	// without EvictIdle. Without a [PeerConnector], or with the End queue
	// full for the entry's fabric, the entry goes without an End. Another fabric's entry is
	// never taken unless [ProviderConfig.EvictAcrossFabrics] is set. 0,
	// the default, evicts nothing; negative is [ErrNegativeEvictIdle];
	// without a bound it is inert. connectedhomeip's camera app cleans
	// up on time only a session whose peer connection reported no state
	// within 30 s (kConnectionTimeoutSeconds, webrtc-provider-manager.cpp:40,
	// the timer :334-335, :602-603, cancelled at :1309, the cleanup
	// :1549-1561 at 043d5633): a value below that lets a session still
	// being set up be taken. A camera run against the certification cases keeps 0, or a
	// value longer than the run, as those cases expect the refusal.
	EvictIdle time.Duration
	// EvictAcrossFabrics extends [ProviderConfig.EvictIdle] to a fair
	// share across fabrics: at the provider's bound, a fabric holding fewer
	// entries than its share takes the place of the longest-idle entry,
	// idle for EvictIdle, of a fabric holding more than its share; without
	// such an entry, the fabric's own rule applies. The share is
	// MaxSessions divided by the number of fabrics holding an entry, the
	// accessing one included, at least 1 and at most MaxSessionsPerFabric
	// when that is set. An entry within its fabric's share is never ended
	// by another fabric; the entries beyond it are borrowed, and one of
	// them may be another administrator's view that is being watched — idle
	// is signalling-idle. The share moves with the number of fabrics
	// holding an entry (the fabrics with sessions, not the commissioned
	// ones), so a fabric's protected count shrinks when another fabric
	// first offers. A fabric over its share has the own-fabric rule only,
	// so it cannot take a slot back. A fabric whose offer fails after it
	// took another fabric's entry takes only its own for EvictIdle, or
	// until an offer of it succeeds: a camera that keeps refusing the
	// fabric ends at most one view of another fabric per EvictIdle. Inert
	// without EvictIdle > 0 and MaxSessions > 0.
	EvictAcrossFabrics bool
	// Logger receives the Debug lines of the camera's signals to the
	// requestor (provider_peer.go: reaching the requestor and invoking
	// the command, with their duration and error) and the lines of an
	// eviction at a bound (provider_cap.go): camera.provider.evicted and
	// camera.provider.evict.no_end at Debug, camera.provider.evict.port_failed
	// at Warn; slog.Default when nil.
	Logger *slog.Logger
	// Clock reads the time of the sessions' activity
	// ([ProviderConfig.EvictIdle]) and of the signals' Debug lines; nil is
	// the system clock.
	Clock clock.Clock
}

// Provider implements [contract.ClusterServer] for WebRtcTransportProvider:
// the camera side of a WebRTC stream. connectedhomeip's server logic over
// the generated server — the five commands with chip's validation and
// statuses, the session table with the provider's own session ids, the
// requestor's node and fabric matched on every signal — while the
// [wpdef.ProviderPort] runs the WebRTC stack. The streams are checked against
// the camera's [StreamSource]. Mirrors WebRTCTransportProviderCluster.cpp
// at 043d5633 (matter.js's server is the generated behaviour). The
// camera's own signals to the requestor — [Provider.Offer], [Provider.Answer],
// [Provider.IceCandidates], [Provider.End] — go through the
// [PeerConnector] the node attaches (provider_peer.go).
type Provider struct {
	*specserver.Elements
	specserver.SelfHeld

	srv  *specserver.Server
	port wpdef.ProviderPort
	cfg  ProviderConfig
	view streamView
	// clock times the Debug lines of the signals to the requestor (send)
	// and the activity of the sessions ([ProviderConfig.Clock]).
	clock clock.Clock

	// op serialises the commands and the fabric removal: each holds it
	// from its checks through the port to its commit, as chip's handlers
	// run one at a time on its single-threaded stack. The host's methods
	// never take it, so a port may call them. EndLostPeer takes it with its
	// context.
	op opLock
	// pub serialises each change of the session table with its
	// publication, so no change is lost to a concurrent one and the table
	// and CurrentSessions agree; mu guards the state below. Nothing is told
	// under op or pub (reentry): each change is told after both are
	// released ([begin], [holdOp]).
	pub      sync.Mutex
	mu       sync.Mutex
	sessions []wpdef.WebRTCSessionStruct
	nextID   uint16
	// activity is each entry's last accepted signalling, kept only while
	// eviction is on ([ProviderConfig.EvictIdle], provider_cap.go).
	activity map[uint16]time.Time
	// spent holds, per fabric, when its offer failed after it took
	// another fabric's entry: until EvictIdle has passed or an offer of
	// it succeeds, it takes only its own (provider_cap.go).
	spent map[datatype.FabricIndex]time.Time
	// beforeEvictForTests, nil in production, runs between the admission
	// and the eviction's removal, so a test can race the removal.
	beforeEvictForTests func(victim wpdef.WebRTCSessionStruct)
	// peers reaches a session's requestor for the camera's signals
	// ([Provider.AttachPeerConnector]); nil until the node attaches one.
	peers PeerConnector
	// ends sends the End of a SolicitOffer refused at a session bound
	// (provider_cap.go).
	ends endQueue
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Provider)(nil)
	_ contract.ClusterDataVersion      = (*Provider)(nil)
	_ contract.AttributeChangeNotifier = (*Provider)(nil)
	_ contract.Lifecycle               = (*Provider)(nil)
	_ specserver.CommandRegistrar      = (*Provider)(nil)
	_ wpdef.Host                       = (*Provider)(nil)
)

// MatterStart implements [contract.Lifecycle]: it arms the provider's own
// context, which the End of a refused SolicitOffer or an evicted session
// is sent under after the request that caused it is answered.
func (p *Provider) MatterStart(context.Context) error {
	p.ends.life.Start()
	return nil
}

// MatterClose implements [contract.Lifecycle]: it cancels the Ends still
// queued or in flight — each is sent with a cancelled context then, and
// its reservation released — and waits for the sender until ctx is done;
// the store's quieter attributes drop a held report
// ([specserver.Server.MatterClose]).
func (p *Provider) MatterClose(ctx context.Context) error {
	return errors.Join(p.ends.life.Close(ctx), p.srv.MatterClose(ctx))
}

// NewProvider builds a WebRtcTransportProvider server with no session, as
// chip's constructor does (WebRTCTransportProviderCluster.cpp:245-255).
func NewProvider(cfg ProviderConfig) (*Provider, error) {
	if err := versiondef.Check(cfg.Version, "camera.ProviderConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, ErrNoProviderPort
	}
	if cfg.MaxSessions < 0 || cfg.MaxSessionsPerFabric < 0 {
		return nil, fmt.Errorf("%w: MaxSessions %d, MaxSessionsPerFabric %d", ErrNegativeMaxSessions, cfg.MaxSessions, cfg.MaxSessionsPerFabric)
	}
	if cfg.EvictIdle < 0 {
		return nil, fmt.Errorf("%w: %v", ErrNegativeEvictIdle, cfg.EvictIdle)
	}
	p := &Provider{port: cfg.Port, cfg: cfg, view: streamView{cfg.Streams}, clock: clock.Or(cfg.Clock)}
	if p.evicting() {
		p.activity, p.spent = map[uint16]time.Time{}, map[datatype.FabricIndex]time.Time{}
	}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		wpdef.CmdSolicitOffer:         serial(&p.op, p.solicitOffer),
		wpdef.CmdProvideOffer:         serial(&p.op, p.provideOffer),
		wpdef.CmdProvideAnswer:        serial(&p.op, p.provideAnswer),
		wpdef.CmdProvideIceCandidates: serial(&p.op, p.provideIceCandidates),
		wpdef.CmdEndSession:           serial(&p.op, p.endSession),
	}
	srv, err := specserver.New(wpdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	p.srv, p.Elements, p.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values{wpdef.AttrCurrentSessions: spec.List[wpdef.WebRTCSessionStruct]{}}); err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	return p, nil
}

// Sessions returns CurrentSessions, in the order the sessions were added:
// a deep copy, which the caller may change.
func (p *Provider) Sessions() []wpdef.WebRTCSessionStruct {
	p.mu.Lock()
	defer p.mu.Unlock()
	return deepcopy.Each(p.sessions)
}

// UpsertSession implements [wpdef.Host]. Mirrors chip UpsertSession
// (WebRTCTransportProviderCluster.cpp:372-394): the session of the id is
// replaced in place, else appended. A table the schema refuses is not stored;
// the error says why. ctx is the host's: entered (internal/hostcall.Enter),
// the change's observers see it, and the call is not abortable.
func (p *Provider) UpsertSession(ctx context.Context, session wpdef.WebRTCSessionStruct) error {
	return p.upsertSession(hostcall.Enter(ctx), contract.OriginHostSet, session)
}

func (p *Provider) upsertSession(ctx context.Context, origin contract.Origin, session wpdef.WebRTCSessionStruct) error {
	session = session.Clone()
	return p.change(ctx, origin, func(next []wpdef.WebRTCSessionStruct) ([]wpdef.WebRTCSessionStruct, bool) {
		if i := slices.IndexFunc(next, func(s wpdef.WebRTCSessionStruct) bool { return s.Id == session.Id }); i >= 0 {
			next[i] = session
		} else {
			next = append(next, session)
		}
		return next, true
	})
}

// RemoveSession implements [wpdef.Host]. Mirrors chip RemoveSession
// (WebRTCTransportProviderCluster.cpp:396-412): only a removal reports a
// change. ctx is the host's, entered as [Provider.UpsertSession] enters it.
func (p *Provider) RemoveSession(ctx context.Context, sessionID uint16) {
	_ = p.removeSession(hostcall.Enter(ctx), contract.OriginHostSet, sessionID) // a shorter table the schema refused before cannot fail now
}

func (p *Provider) removeSession(ctx context.Context, origin contract.Origin, sessionID uint16) error {
	_, err := p.removeSessionReport(ctx, origin, sessionID)
	return err
}

// removeSessionReport is removeSession reporting whether this call
// removed the session — false when the table no longer held it.
func (p *Provider) removeSessionReport(ctx context.Context, origin contract.Origin, sessionID uint16) (removed bool, err error) {
	err = p.change(ctx, origin, func(next []wpdef.WebRTCSessionStruct) ([]wpdef.WebRTCSessionStruct, bool) {
		kept := slices.DeleteFunc(next, func(s wpdef.WebRTCSessionStruct) bool { return s.Id == sessionID })
		removed = len(kept) != len(next)
		return kept, removed
	})
	return removed, err
}

// change applies edit to a copy of the session table and, when edit
// reports a change, publishes the result and keeps it — both under pub, so
// a concurrent change applies to this one's result; a table the schema
// refuses is neither published nor kept. As [Requestor]'s change.
//
// The table is kept between the store and the notification
// ([specserver.Server.SetAttributesKept]): a change listener, and whatever
// it wakes, reads through Sessions() the table it is told about. keep runs
// under the spec server's lock, so it takes only mu, and no holder of mu
// calls the spec server: the lock order is pub, then the server's, then
// mu. Mirrors matter.js Datasource.ts at 2fc8945be: commit2 makes the
// committed values canonical (:1475-1489, the assignment :1488) before
// postCommit emits the change events (:1520), and a refused commit's
// values never become canonical (rollback, :1539-1540). The table is
// published under ctx.
func (p *Provider) change(ctx context.Context, origin contract.Origin, edit func([]wpdef.WebRTCSessionStruct) ([]wpdef.WebRTCSessionStruct, bool)) error {
	type sessions = []wpdef.WebRTCSessionStruct
	var now time.Time
	table := kept[sessions]{
		pub: &p.pub, mu: &p.mu, state: &p.sessions, clone: deepcopy.Each[wpdef.WebRTCSessionStruct],
		then: func() { p.stampLocked(now) },
	}
	if err := table.change(ctx, p.srv, origin, func(next *sessions) map[datatype.AttributeID]any {
		list, changed := edit(*next)
		if !changed {
			return nil
		}
		*next = nonNil(list)
		if p.activity != nil {
			now = p.clock.Now()
		}
		value := deepcopy.Each(*next)
		return wpdef.Patch{CurrentSessions: &value}.AttributeValues()
	}); err != nil {
		return fmt.Errorf("camera: CurrentSessions: %w", err)
	}
	return nil
}

// generateSessionID is chip's GenerateSessionId
// (WebRTCTransportProviderCluster.cpp:435-462): the next id no session holds,
// wrapping after 65534; RESOURCE_EXHAUSTED when all are in use.
func (p *Provider) generateSessionID() (uint16, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range int(MaxSessionID) + 1 {
		id := p.nextID
		p.nextID++
		if p.nextID > MaxSessionID {
			p.nextID = 0
		}
		if !slices.ContainsFunc(p.sessions, func(s wpdef.WebRTCSessionStruct) bool { return s.Id == id }) {
			return id, nil
		}
	}
	return 0, spec.Errorf(contract.StatusResourceExhausted, "WebRtcTransportProvider: every session id is in use")
}

// peerOf is the invoker's node (chip's GetNodeIdFromCtx,
// WebRTCTransportProviderCluster.cpp:53-62: 0, the undefined node, without a
// CASE session) and fabric.
func peerOf(ctx context.Context) (node datatype.NodeID, fabric datatype.FabricIndex) {
	subject := contract.SubjectOf(ctx)
	fabric, _ = subject.AccessingFabric()
	if !contract.SubjectOf(ctx).IsPASE() {
		node = contract.SubjectOf(ctx).NodeID
	}
	return node, fabric
}

// matchingSession is chip's CheckForMatchingSession
// (WebRTCTransportProviderCluster.cpp:414-433): the session of the id, if the
// invoker is its peer on its fabric.
func (p *Provider) matchingSession(ctx context.Context, id uint16) (wpdef.WebRTCSessionStruct, bool) {
	node, fabric := peerOf(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sessions {
		if s.Id == id {
			return s, s.PeerNodeId == node && s.FabricIndex == fabric
		}
	}
	return wpdef.WebRTCSessionStruct{}, false
}

// checkICEServers is chip's ICEServersFollowsSpecConstraints
// (WebRTCTransportProviderCluster.cpp:132-208): at most 10 servers of at most
// 10 URLs of at most 2000 characters, a username of at most 508 and a
// credential of at most 512 bytes, a CAID up to 65534 — CONSTRAINT_ERROR
// otherwise.
func checkICEServers(servers *[]wpdef.ICEServerStruct) error {
	if servers == nil {
		return nil
	}
	if len(*servers) > 10 {
		return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: %d ICE servers", len(*servers))
	}
	for _, s := range *servers {
		if len(s.Urls) > 10 {
			return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: %d ICE server URLs", len(s.Urls))
		}
		for _, u := range s.Urls {
			if len(u) > 2000 {
				return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: ICE server URL of %d characters", len(u))
			}
		}
		switch {
		case s.Username != nil && len(*s.Username) > 508:
			return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: ICE server username of %d bytes", len(*s.Username))
		case s.Credential != nil && len(*s.Credential) > 512:
			return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: ICE server credential of %d bytes", len(*s.Credential))
		case s.Caid != nil && *s.Caid > 65534:
			return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: ICE server CAID %d", *s.Caid)
		}
	}
	return nil
}

// checkTurnsOrStuns is chip's CheckTurnsOrStunsRequiresUTCTime
// (WebRTCTransportProviderCluster.cpp:511-559) with HasTurnsOrStunsScheme
// (:106-113): a turns: or stuns: URL needs a known UTCTime
// (INVALID_IN_STATE).
func (p *Provider) checkTurnsOrStuns(servers *[]wpdef.ICEServerStruct) error {
	if servers == nil || p.cfg.UTCTimeKnown == nil || p.cfg.UTCTimeKnown() {
		return nil
	}
	for _, s := range *servers {
		for _, u := range s.Urls {
			if strings.HasPrefix(u, "turns:") || strings.HasPrefix(u, "stuns:") {
				return spec.Errorf(contract.StatusInvalidInState, "WebRtcTransportProvider: a turns or stuns URL needs UTCTime")
			}
		}
	}
	return nil
}

// streamID is chip's ValidateStreamID
// (WebRTCTransportProviderCluster.cpp:561-602) for a deprecated VideoStreamID
// or AudioStreamID: absent leaves the kind out, null asks for automatic
// selection (INVALID_IN_STATE without an allocated stream), an id must name
// an allocated stream (DYNAMIC_CONSTRAINT_ERROR).
func (p *Provider) streamID(id *spec.Nullable[uint16], video bool) (*[]uint16, error) {
	if id == nil {
		return nil, nil
	}
	kind, has := "audio", len(p.view.audios()) > 0
	if video {
		kind, has = "video", len(p.view.videos()) > 0
	}
	if id.Null {
		if !has {
			return nil, spec.Errorf(contract.StatusInvalidInState, "WebRtcTransportProvider: no allocated %s stream", kind)
		}
		return &[]uint16{}, nil
	}
	if !p.view.allocated(id.Value, video) {
		return nil, spec.Errorf(contract.StatusDynamicConstraintError, "WebRtcTransportProvider: %s stream %d is not allocated", kind, id.Value)
	}
	return &[]uint16{id.Value}, nil
}

// streamList is chip's ValidateStreams
// (WebRTCTransportProviderCluster.cpp:604-656) for VideoStreams or
// AudioStreams: INVALID_IN_STATE without allocated streams, ALREADY_EXISTS
// for a duplicate, DYNAMIC_CONSTRAINT_ERROR for an id not allocated.
func (p *Provider) streamList(in *[]uint16, video bool, out *[]uint16) (*[]uint16, error) {
	if in == nil {
		return out, nil
	}
	kind, has := "audio", len(p.view.audios()) > 0
	if video {
		kind, has = "video", len(p.view.videos()) > 0
	}
	if !has {
		return nil, spec.Errorf(contract.StatusInvalidInState, "WebRtcTransportProvider: no allocated %s stream", kind)
	}
	seen := map[uint16]bool{}
	for _, id := range *in {
		if seen[id] {
			return nil, spec.Errorf(contract.StatusAlreadyExists, "WebRtcTransportProvider: %s stream %d twice", kind, id)
		}
		seen[id] = true
	}
	for _, id := range *in {
		if !p.view.allocated(id, video) {
			return nil, spec.Errorf(contract.StatusDynamicConstraintError, "WebRtcTransportProvider: %s stream %d is not allocated", kind, id)
		}
	}
	streams := slices.Clone(*in)
	return &streams, nil
}

// offerRequest is what SolicitOffer and ProvideOffer validate alike.
type offerRequest struct {
	usage                      uint8
	videoID, audioID           *spec.Nullable[uint16]
	videoStreams, audioStreams *[]uint16
	iceServers                 *[]wpdef.ICEServerStruct
	policy                     *string
}

// checkConstraints is the data model validation both offers open with
// (SolicitOffer WebRTCTransportProviderCluster.cpp:663-709, ProvideOffer
// :921-967): the usage, one stream field at least, the ICE servers and the
// transport policy. Mirrors chip WebRTCTransportProviderCluster.cpp:930-936
// and :1075-1081: a ProvideOffer naming none of VideoStreamID, AudioStreamID,
// VideoStreams, AudioStreams is INVALID_COMMAND. matter.js has no provider
// server (WebRtcTransportProviderServer.ts:14). A session that names no
// stream — as the port may return one — fails CurrentSessions' "O.a+" and is
// not stored (FAILURE).
func checkConstraints(r offerRequest) error {
	switch {
	case r.usage > usageLiveView:
		return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: StreamUsage %d", r.usage)
	case r.videoID == nil && r.audioID == nil && r.videoStreams == nil && r.audioStreams == nil:
		return spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportProvider: no stream requested")
	}
	if err := checkICEServers(r.iceServers); err != nil {
		return err
	}
	if r.policy != nil && len(*r.policy) > 16 {
		return spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: ICETransportPolicy of %d characters", len(*r.policy))
	}
	return nil
}

// checkStreams is the effect-on-receipt validation of an offer
// (SolicitOffer WebRTCTransportProviderCluster.cpp:711-775, ProvideOffer
// :1048-1109): the privacy modes, the prioritised usage, the deprecated and
// the list fields exclusive, each stream field against the allocated streams.
func (p *Provider) checkStreams(r offerRequest) (videos, audios *[]uint16, err error) {
	if err := p.view.checkPrivacy("WebRtcTransportProvider", r.usage); err != nil {
		return nil, nil, err
	}
	if !p.view.usagePrioritised(r.usage) {
		return nil, nil, spec.Errorf(contract.StatusDynamicConstraintError, "WebRtcTransportProvider: StreamUsage %d is not in StreamUsagePriorities", r.usage)
	}
	if (r.videoStreams != nil || r.audioStreams != nil) && (r.videoID != nil || r.audioID != nil) {
		return nil, nil, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportProvider: a stream list beside a deprecated stream id")
	}
	if videos, err = p.streamID(r.videoID, true); err != nil {
		return nil, nil, err
	}
	if audios, err = p.streamID(r.audioID, false); err != nil {
		return nil, nil, err
	}
	if videos, err = p.streamList(r.videoStreams, true, videos); err != nil {
		return nil, nil, err
	}
	if audios, err = p.streamList(r.audioStreams, false, audios); err != nil {
		return nil, nil, err
	}
	return videos, audios, nil
}

func providerRequest[T any](fields any, name string) (T, error) {
	req, ok := specserver.RequestOf[T](fields)
	if !ok {
		return req, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportProvider: %s payload %T", name, fields)
	}
	return req, nil
}

// solicitOffer carries out SolicitOffer. Mirrors chip HandleSolicitOffer
// (WebRTCTransportProviderCluster.cpp:660-905): the constraints, the streams,
// the turns/stuns rule, the camera's stream selection
// (DYNAMIC_CONSTRAINT_ERROR), a new session id, then the port; the session it
// returns is stored, and the response carries the stream ids the request
// named.
func (p *Provider) solicitOffer(ctx context.Context, fields any) (any, error) {
	req, err := providerRequest[wpdef.SolicitOfferRequest](fields, "SolicitOffer")
	if err != nil {
		return nil, err
	}
	r := offerRequest{
		usage: uint8(req.StreamUsage), videoID: req.VideoStreamId, audioID: req.AudioStreamId,
		videoStreams: req.VideoStreams, audioStreams: req.AudioStreams, iceServers: req.IceServers, policy: req.IceTransportPolicy,
	}
	if err := checkConstraints(r); err != nil {
		return nil, err
	}
	videos, audios, err := p.checkStreams(r)
	if err != nil {
		return nil, err
	}
	if err := p.checkTurnsOrStuns(req.IceServers); err != nil {
		return nil, err
	}
	if !p.view.autoSelect(r.usage, videos, audios) {
		return nil, spec.Errorf(contract.StatusDynamicConstraintError, "WebRtcTransportProvider: the camera cannot provide StreamUsage %d", r.usage)
	}
	node, fabric := peerOf(ctx)
	refused, crossed, err := p.admitNew(ctx, fabric)
	if err != nil {
		return nil, err
	} else if refused {
		return p.refuseSolicitOffer(ctx, req, node, fabric, videos, audios)
	}
	id, err := p.generateSessionID()
	if err != nil {
		return nil, err
	}
	args := wpdef.OfferArgs{
		SessionID: id, StreamUsage: req.StreamUsage, VideoStreams: videos, AudioStreams: audios,
		IceServers: req.IceServers, IceTransportPolicy: req.IceTransportPolicy, MetadataEnabled: req.MetadataEnabled,
		PeerNodeID: node, FabricIndex: fabric, OriginatingEndpointID: req.OriginatingEndpointId,
	}
	var session wpdef.WebRTCSessionStruct
	var deferred bool
	err = observe.Caught(func() (err error) {
		session, deferred, err = p.port.SolicitOffer(ctx, args)
		return err
	})
	if err != nil {
		p.settleClaim(fabric, crossed, false)
		p.endPanicked(ctx, id, err)
		return nil, portError("SolicitOffer", err)
	}
	if err := p.upsertSession(ctx, contract.OriginCommand, session); err != nil {
		p.settleClaim(fabric, crossed, false)
		return nil, p.abandonSession(ctx, session.Id, err)
	}
	p.settleClaim(fabric, crossed, true)
	resp := wpdef.SolicitOfferResponse{WebRtcSessionId: session.Id, DeferredOffer: deferred}
	if req.VideoStreamId != nil {
		resp.VideoStreamId = streamIDOf(session.VideoStreamId)
	}
	if req.AudioStreamId != nil {
		resp.AudioStreamId = streamIDOf(session.AudioStreamId)
	}
	return resp, nil
}

// streamIDOf is a session's deprecated stream id for a response; null
// when the session names none.
func streamIDOf(id *spec.Nullable[uint16]) *spec.Nullable[uint16] {
	v := spec.NullOf[uint16]()
	if id != nil {
		v = *id
	}
	return &v
}

// provideOffer carries out ProvideOffer. Mirrors chip HandleProvideOffer
// (WebRTCTransportProviderCluster.cpp:908-1226): the constraints; a session
// id names the invoker's session (NOT_FOUND otherwise) and a re-offer keeps
// its id, taking of each kind the streams the request names and the session's
// when it names none (WebRTCTransportProviderCluster.cpp:982-1044, HandleProvideOffer at
// 043d5633); a null id is a new session. Both are validated as SolicitOffer's
// but RESOURCE_EXHAUSTED when the camera cannot provide the usage, the
// re-offer for the session's usage when it names none; connectedhomeip checks
// of a re-offer the stream lists alone. Then the port, and the session it
// returns is stored.
func (p *Provider) provideOffer(ctx context.Context, fields any) (any, error) {
	req, err := providerRequest[wpdef.ProvideOfferRequest](fields, "ProvideOffer")
	if err != nil {
		return nil, err
	}
	var usage wpdef.StreamUsageEnum
	if req.StreamUsage != nil {
		usage = *req.StreamUsage
	}
	r := offerRequest{
		usage: uint8(usage), videoID: req.VideoStreamId, audioID: req.AudioStreamId,
		videoStreams: req.VideoStreams, audioStreams: req.AudioStreams, iceServers: req.IceServers, policy: req.IceTransportPolicy,
	}
	if err := checkConstraints(r); err != nil {
		return nil, err
	}
	var existing wpdef.WebRTCSessionStruct
	if !req.WebRtcSessionId.Null {
		var ok bool
		if existing, ok = p.matchingSession(ctx, req.WebRtcSessionId.Value); !ok {
			return nil, spec.Errorf(contract.StatusNotFound, "WebRtcTransportProvider: session %d not found", req.WebRtcSessionId.Value)
		}
		if req.StreamUsage == nil {
			usage = existing.StreamUsage
			r.usage = uint8(usage)
		}
	} else if req.StreamUsage == nil {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "WebRtcTransportProvider: a new session needs a StreamUsage")
	}
	videos, audios, err := p.checkStreams(r)
	if err != nil {
		return nil, err
	}
	// A null stream id selects a stream for a new session; a re-offer takes
	// the kind out of the session with it, as connectedhomeip's does.
	var provided bool
	if req.WebRtcSessionId.Null {
		provided = p.view.autoSelect(r.usage, videos, audios)
	} else {
		provided = p.view.usageSupported(r.usage)
	}
	if !provided {
		return nil, spec.Errorf(contract.StatusResourceExhausted, "WebRtcTransportProvider: the camera cannot provide StreamUsage %d", r.usage)
	}
	if err := p.checkTurnsOrStuns(req.IceServers); err != nil {
		return nil, err
	}
	node, fabric := peerOf(ctx)
	newSession, crossed := req.WebRtcSessionId.Null, false
	args := wpdef.OfferArgs{
		StreamUsage: usage, IceServers: req.IceServers, IceTransportPolicy: req.IceTransportPolicy,
		MetadataEnabled: req.MetadataEnabled, PeerNodeID: node, FabricIndex: fabric, Sdp: req.Sdp,
	}
	if req.OriginatingEndpointId != nil {
		args.OriginatingEndpointID = *req.OriginatingEndpointId
	} else {
		args.OriginatingEndpointID = existing.PeerEndpointId
	}
	if !newSession {
		args.SessionID = existing.Id
		args.VideoStreams, args.AudioStreams = reofferedStreams(videos, existing.VideoStreams), reofferedStreams(audios, existing.AudioStreams)
	} else {
		var refused bool
		if refused, crossed, err = p.admitNew(ctx, fabric); err != nil {
			return nil, err
		} else if refused {
			return nil, errSessionBound
		}
		if args.SessionID, err = p.generateSessionID(); err != nil {
			return nil, err
		}
		args.VideoStreams, args.AudioStreams = videos, audios
	}
	session, err := p.provideAtPort(ctx, args)
	if err != nil {
		if newSession {
			p.settleClaim(fabric, crossed, false)
			p.endPanicked(ctx, args.SessionID, err)
		}
		return nil, portError("ProvideOffer", err)
	}
	if err := p.upsertSession(ctx, contract.OriginCommand, session); err != nil {
		if newSession {
			p.settleClaim(fabric, crossed, false)
			return nil, p.abandonSession(ctx, session.Id, err)
		}
		// A re-offer: the table still holds the session as it was, and
		// the controller can end it.
		return nil, spec.Errorf(contract.StatusFailure, "%w", err)
	}
	if newSession {
		p.settleClaim(fabric, crossed, true)
	} else {
		p.touch(existing.Id) // an accepted re-offer
	}
	resp := wpdef.ProvideOfferResponse{WebRtcSessionId: session.Id}
	if req.VideoStreamId != nil {
		resp.VideoStreamId = streamIDOf(session.VideoStreamId)
	}
	if req.AudioStreamId != nil {
		resp.AudioStreamId = streamIDOf(session.AudioStreamId)
	}
	return resp, nil
}

// provideAtPort has the port take the offer; its panic is the error.
func (p *Provider) provideAtPort(ctx context.Context, args wpdef.OfferArgs) (session wpdef.WebRTCSessionStruct, err error) {
	err = observe.Caught(func() (err error) {
		session, err = p.port.ProvideOffer(ctx, args)
		return err
	})
	return session, err
}

// reofferedStreams are a re-offer's streams of one kind: those it names, else
// the session's own, so that the camera goes on using and counting them.
func reofferedStreams(named, current *[]uint16) *[]uint16 {
	if named != nil || current == nil {
		return named
	}
	return new(slices.Clone(*current))
}

// provideAnswer carries out ProvideAnswer. Mirrors chip HandleProvideAnswer
// (WebRTCTransportProviderCluster.cpp:1229-1243).
func (p *Provider) provideAnswer(ctx context.Context, fields any) (any, error) {
	req, err := providerRequest[wpdef.ProvideAnswerRequest](fields, "ProvideAnswer")
	if err != nil {
		return nil, err
	}
	if _, ok := p.matchingSession(ctx, req.WebRtcSessionId); !ok {
		return nil, spec.Errorf(contract.StatusNotFound, "WebRtcTransportProvider: session %d not found", req.WebRtcSessionId)
	}
	if err := p.port.ProvideAnswer(ctx, req.WebRtcSessionId, req.Sdp); err != nil {
		return nil, portError("ProvideAnswer", err)
	}
	p.touch(req.WebRtcSessionId)
	return nil, nil
}

// provideIceCandidates carries out ProvideICECandidates. Mirrors chip
// HandleProvideICECandidates (WebRTCTransportProviderCluster.cpp:1246-1285):
// an empty SDPMid is CONSTRAINT_ERROR before the session is looked up.
func (p *Provider) provideIceCandidates(ctx context.Context, fields any) (any, error) {
	req, err := providerRequest[wpdef.ProvideIceCandidatesRequest](fields, "ProvideICECandidates")
	if err != nil {
		return nil, err
	}
	for _, c := range req.IceCandidates {
		if !c.SdpMid.Null && c.SdpMid.Value == "" {
			return nil, spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: an empty SDPMid")
		}
	}
	if _, ok := p.matchingSession(ctx, req.WebRtcSessionId); !ok {
		return nil, spec.Errorf(contract.StatusNotFound, "WebRtcTransportProvider: session %d not found", req.WebRtcSessionId)
	}
	if err := p.port.ProvideIceCandidates(ctx, req.WebRtcSessionId, slices.Clone(req.IceCandidates)); err != nil {
		return nil, portError("ProvideICECandidates", err)
	}
	p.touch(req.WebRtcSessionId)
	return nil, nil
}

// abandonSession ends at the port a new session the port created but
// CurrentSessions refused to store (cause), and returns the command's
// FAILURE. Without it the session would run on with no table entry, and
// a controller's EndSession would answer NOT_FOUND. The reason is
// UnknownReason, as a removed fabric's sessions end; the port's error, if
// any, joins the FAILURE's message.
func (p *Provider) abandonSession(ctx context.Context, id uint16, cause error) error {
	if err := p.endAtPort(ctx, id, wpdef.WebRTCEndReasonUnknownReason); err != nil {
		return spec.Errorf(contract.StatusFailure, "%w (ending the session at the port: %s)", cause, err.Error())
	}
	return spec.Errorf(contract.StatusFailure, "%w", cause)
}

// endAtPort ends a session at the port for a caller that goes on whatever the port
// answers: a panic of it is logged and is an error like its own.
func (p *Provider) endAtPort(ctx context.Context, id uint16, reason wpdef.WebRTCEndReasonEnum) error {
	err := observe.Caught(func() error { return p.port.EndSession(ctx, id, reason) })
	observe.LogPanic(p.logger(), "camera.provider.panic", "end_session", err)
	return err
}

// endPanicked ends the new session id at the port when err is the port's panic: it may
// have begun the session first, and no table entry would name it.
func (p *Provider) endPanicked(ctx context.Context, id uint16, err error) {
	if observe.Panicked(err) {
		_ = p.endAtPort(ctx, id, wpdef.WebRTCEndReasonUnknownReason) // the panic is the answer
	}
}

// maxEndReason is the highest WebRTCEndReasonEnum value (UnknownReason),
// the generated value.
const maxEndReason = uint8(wpdef.WebRTCEndReasonUnknownReason)

// endSession carries out EndSession. Mirrors chip HandleEndSession
// (WebRTCTransportProviderCluster.cpp:1288-1314): an unknown reason is
// CONSTRAINT_ERROR; the session leaves CurrentSessions whatever the port
// answers, and the port's error is the command's.
func (p *Provider) endSession(ctx context.Context, fields any) (any, error) {
	req, err := providerRequest[wpdef.EndSessionRequest](fields, "EndSession")
	if err != nil {
		return nil, err
	}
	if req.Reason > maxEndReason {
		return nil, spec.Errorf(contract.StatusConstraintError, "WebRtcTransportProvider: end reason %d", req.Reason)
	}
	if _, ok := p.matchingSession(ctx, req.WebRtcSessionId); !ok {
		return nil, spec.Errorf(contract.StatusNotFound, "WebRtcTransportProvider: session %d not found", req.WebRtcSessionId)
	}
	perr := observe.Caught(func() error {
		return p.port.EndSession(ctx, req.WebRtcSessionId, wpdef.WebRTCEndReasonEnum(req.Reason))
	})
	serr := p.removeSession(ctx, contract.OriginCommand, req.WebRtcSessionId)
	if perr != nil {
		return nil, portError("EndSession", perr)
	}
	if serr != nil {
		return nil, spec.Errorf(contract.StatusFailure, "%w", serr)
	}
	return nil, nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (p *Provider) MatterDataVersion() datatype.DataVersion { return p.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets the change\'s context
// without its cancellation.
func (p *Provider) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return p.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (p *Provider) SettleChanges(ctx context.Context) { p.srv.SettleChanges(ctx) }

// readPlain resolves an attribute for a local caller: CurrentSessions
// holds every fabric's sessions.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (p *Provider) readPlain(attrID datatype.AttributeID) (any, bool) {
	return p.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// readScoped is MatterRead's read by its reader:
// CurrentSessions is fabric-sensitive ("R S M"), so a peer's read sees its
// own fabric's sessions only (matter.js ListManager.ts:615-634, as the
// requestor's).
func (p *Provider) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, _, remote := subject.FabricView()
	if attrID != wpdef.AttrCurrentSessions || !remote {
		return p.readPlain(attrID) //nolint:contextcheck // MatterRead is the unfiltered cluster-interface read
	}
	out := spec.List[wpdef.WebRTCSessionStruct]{}
	for _, s := range p.Sessions() {
		if fabric != 0 && s.FabricIndex == fabric {
			out = append(out, s)
		}
	}
	return out, true
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (p *Provider) MatterDescribe() contract.ClusterDescription {
	d := p.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Provider.readScoped] for a reader its value depends on, and
// [Provider.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (p *Provider) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := p.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, p.cfg.Version, p.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return p.readPlain(attrID)
}

// MatterWrite answers every write by the definition: the cluster has no
// writable attribute.
//
// It names the attributes the generated server's write changed.
func (p *Provider) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return p.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (p *Provider) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &p.SelfHeld, cmdID, fields)
}
