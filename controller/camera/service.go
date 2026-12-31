// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// The refusals of [New].
var (
	// ErrTCPRequired: the controller opens no outgoing TCP
	// (controller.Config.TCP.Outgoing). ProvideOffer and ProvideAnswer
	// carry the Large Message quality, so their exchange requires TCP.
	ErrTCPRequired = errors.New("camera: the controller opens no outgoing TCP (controller.Config.TCP.Outgoing)")
	// ErrNoRequestor: the controller serves no WebRtcTransportRequestor
	// (controller.Config.Camera).
	ErrNoRequestor = errors.New("camera: the controller serves no camera requestor (controller.Config.Camera)")
	// ErrControllerClosed: the controller's Close has begun; its registry,
	// whose nodes the service observes, is gone.
	ErrControllerClosed = errors.New("camera: the controller is closed")
	// ErrClosed: the service was closed.
	ErrClosed = errors.New("camera: the service is closed")
	// ErrServiceInUse: a Service over the same controller is not closed.
	// One Service runs per controller: the requestor's table and the
	// camera signals are the controller's, and a Service's Close and its
	// reconciliation act on every requestor session of the fabric that
	// its own registry does not name — a second Service's among them.
	// The refusal also matches [ErrInvalidArgument] with errors.Is.
	ErrServiceInUse = errors.New("camera: a camera Service over this controller is not closed")
)

// services is the Service each controller runs, from New's claim to the
// end of its Close's teardown (finishClose).
var services = struct {
	mu sync.Mutex
	of map[*controller.Controller]*Service
}{of: map[*controller.Controller]*Service{}}

// claimController records s as ctrl's Service, false when another holds
// it.
func claimController(ctrl *controller.Controller, s *Service) bool {
	services.mu.Lock()
	defer services.mu.Unlock()
	if _, held := services.of[ctrl]; held {
		return false
	}
	services.of[ctrl] = s
	return true
}

// releaseController lets go of ctrl's claim when s holds it.
func releaseController(ctrl *controller.Controller, s *Service) {
	services.mu.Lock()
	defer services.mu.Unlock()
	if services.of[ctrl] == s {
		delete(services.of, ctrl)
	}
}

// Config configures a [Service].
type Config struct {
	// Observer receives what no call's own result reports.
	Observer Observer
	// SyncTime pushes the controller's time to a camera that refused an
	// offer for its missing clock; nil is the controller's Time
	// (controller.Config.Time) and, without one, SetUTCTime by the
	// controller's clock.
	SyncTime func(ctx context.Context, node *client.Node) error
	// Logger is the service's logger, nil discards.
	Logger *slog.Logger
	// KeyFrameInterval is the time between two key frames a new video stream
	// is asked for, whole milliseconds up to 65500 ms; 0 is 4 s. A camera
	// may take one value only, and refuse a stream with another. A running
	// stream that serves a request is used whatever its interval is.
	KeyFrameInterval time.Duration
	// DefaultMaxFrameRate is the highest frame rate, in frames per second, a
	// new video stream is asked for when the request states no
	// [VideoBounds].MaxFrameRate, lowered to what the camera and the offer
	// allow and raised to a stated MinFrameRate. 0 is 30, but for the last
	// window a start tries, which ends at what the camera allows. A value set
	// here holds for that one too, so a start on a camera whose lowest rate is
	// above it is refused with an [IncompatibleError]. A running stream that serves
	// a request is used whatever its rate is.
	DefaultMaxFrameRate uint16
}

// maxKeyFrameInterval is the attribute's upper bound (KeyFrameInterval of
// VideoStreamAllocate: 0 to 65500).
const maxKeyFrameInterval = 65500 * time.Millisecond

// videoDefaults are the configured values, checked.
func (c Config) videoDefaults() (videoDefaults, error) {
	if d := c.KeyFrameInterval; d < 0 || d > maxKeyFrameInterval || d%time.Millisecond != 0 {
		return videoDefaults{}, invalidArguments("camera: Config.KeyFrameInterval %s: want whole milliseconds, 0 to %s", d, maxKeyFrameInterval)
	}
	return videoDefaults{keyFrameInterval: int(c.KeyFrameInterval.Milliseconds()), maxFrameRate: int(c.DefaultMaxFrameRate)}, nil
}

// Observer is the camera effects no caller's own result reports; a nil
// field is not called. Each runs outside the service's locks, on the
// goroutine that decided it; it must not block. That goroutine can be the
// client stack's receive path — a new session registered at its offer's
// arrival ends a session the camera gave the same id before
// (EndCameraRestarted) there — so a callback must not call the Service or
// the node synchronously: a host that waits on the camera from
// SessionEnded deadlocks that camera's connection.
type Observer struct {
	// SessionEnded is every end of a session this controller holds. ctx
	// is the service's values (the context [New] was given, without its
	// cancellation): an end has many causes — a host's stop, a camera's
	// End, a report, a sweep — and none of them owns it.
	SessionEnded func(ctx context.Context, end SessionEnd)
	// StreamEvicted is a stream a request deallocated to make room, with
	// ctx as for SessionEnded.
	StreamEvicted func(ctx context.Context, e StreamEvicted)
	// Signal is a signal of a session no [Session] of this service holds:
	// one the raw provider route ([Provider]) opened, or a command the
	// requestor refused ([controller.CameraSignalRefused]). ctx is the
	// camera command's ([controller.Controller.OnCameraSignal]).
	Signal func(ctx context.Context, sig controller.CameraSignal)
}

// EndCause says why a session ended.
type EndCause string

// The causes, spelled as matterjs-server's camera_session_ended spells
// them (packages/ws-client/src/models/model.ts:816-836 of matterjs-server
// at 9df552b).
const (
	// EndPeer: the camera sent End; SessionEnd.Reason is its reason.
	EndPeer EndCause = EndCause(endPeer)
	// EndOtherOwner: another owner, or a raw EndSession, stopped it;
	// SessionEnd.RequestedBy names it.
	EndOtherOwner EndCause = EndCause(endOtherConnection)
	// EndCameraRestarted: the camera restarted, or gave the id to a new
	// session.
	EndCameraRestarted EndCause = EndCause(endCameraRestarted)
	// EndCameraDropped: the session is gone from CurrentSessions without an
	// End.
	EndCameraDropped EndCause = EndCause(endCameraDropped)
	// EndNodeRemoved: the node left the fabric.
	EndNodeRemoved EndCause = EndCause(endNodeRemoved)
	// EndReleased: this controller ended it for a released owner or at
	// Close.
	EndReleased EndCause = EndCause(endReleased)
	// EndSignalOverflow: this controller ended it because the host did not
	// read the session's Signals while the camera kept signalling, past
	// the bounds [Session.Signals] states; the signals not yet read were
	// dropped. The module's own cause, which matterjs-server does not
	// spell.
	EndSignalOverflow EndCause = EndCause(endSignalOverflow)
)

// Owner is who a session belongs to, as the host names it — a connection.
// The zero Owner is no owner: a session started without one, whose end
// every owner hears of and which no [Service.Release] ends. [OwnerOf]
// names one.
type Owner struct{ name string }

// OwnerOf is the owner the host names name; "" is the zero Owner, no
// owner.
func OwnerOf(name string) Owner { return Owner{name: name} }

// Name is the host's name of the owner, "" for no owner.
func (o Owner) Name() string { return o.name }

// IsZero reports whether o is no owner.
func (o Owner) IsZero() bool { return o.name == "" }

// String is the owner's name, or "(no owner)".
func (o Owner) String() string {
	if o.name == "" {
		return "(no owner)"
	}
	return o.name
}

// SessionRef names a session by its owner and the owner's own name for
// it, its key ("" for none), as [Service.StopByKey] takes it. A key is
// its owner's: the zero Owner is no name, so it holds no key — a start
// stating a Key without an Owner is refused, and StopByKey of the zero
// Owner finds nothing.
type SessionRef struct {
	Owner Owner
	Key   string
}

// SessionEnd is the end of a session. SessionRef is the session's owner
// and its key (the zero Owner for a session without one, which every
// owner hears of); RequestedBy is the owner that asked for the end, the
// zero Owner for none.
type SessionEnd struct {
	NodeID      datatype.NodeID
	Endpoint    datatype.EndpointNumber
	SessionID   uint16
	Cause       EndCause
	Reason      *uint8
	RequestedBy Owner
	SessionRef
}

// Service is the controller side of Matter camera streaming over one
// controller: it picks, allocates, reuses and frees a camera's streams,
// opens the WebRTC sessions on them as the controller's one operational
// identity, keeps the controller's WebRtcTransportRequestor table in step,
// routes each camera signal to its [Session], and ends the sessions a
// camera holds for this controller that nothing here does. It is safe for
// concurrent use; [Service.Close] ends it. Mirrors matterjs-server's
// camera stream management at 9df552b (packages/ws-controller/src/camera,
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts).
type Service struct {
	ctrl *controller.Controller
	cfg  Config
	log  *slog.Logger
	io   *clientIO
	m    *manager
	ps   *providerSessions
	w    *sessionWatch
	// reports bring the cameras' reports from the controller's registry.
	reports nodeReports
	// diag records each stream session for its diagnostic report
	// (diagreport.go).
	diag *camRecorder

	life   context.Context //nolint:containedctx // the service's lifetime, cancelled by Close
	cancel context.CancelFunc
	unsub  func()

	// What sessionWatch needs of its surroundings: image for the cameras'
	// provider state, localNodeID to pick this controller's sessions, reported
	// as the way to the registry.
	image       imageReader
	localNodeID func() datatype.NodeID
	reported    func(t target, present map[uint16]bool, restarted bool)

	mu       sync.Mutex
	closed   bool
	sessions map[sessionKey]*Session
	lastSeen map[target][]sessionPeer
	// ending counts the ends of overflowed sessions and the raw provider
	// commands in flight; Close waits for them. Added to under mu while
	// not closed only. closeDone is closed when the Close that set closed
	// returns; a second Close waits for it.
	ending    sync.WaitGroup
	closeDone chan struct{}
	// closeErr is the teardown's failed ends, written by the Close that
	// set closed before closeDone can close, read after it.
	closeErr error
}

// New starts a service over ctrl, attaching to its requestor
// (ctrl.CameraRequestor) and its signals (ctrl.OnCameraSignal). It
// refuses a controller whose Close has begun ([ErrControllerClosed]), one
// without a requestor ([ErrNoRequestor]), without outgoing TCP
// ([ErrTCPRequired]), and a controller a Service that is not closed runs
// over ([ErrServiceInUse], which also matches [ErrInvalidArgument]): the
// second's Close would end the first's sessions. A Service's claim on its
// controller ends when its Close has finished the teardown.
func New(ctx context.Context, ctrl *controller.Controller, cfg Config) (*Service, error) {
	return newService(ctx, ctrl, cfg, nil)
}

// newService is [New]. observe, when set, sees each CurrentSessions
// report before the service reconciles it: installed before the service
// can receive a report, so a test that records the reports does not
// write the hook while the session watch reads it.
func newService(ctx context.Context, ctrl *controller.Controller, cfg Config, observe func(t target, present map[uint16]bool, restarted bool)) (*Service, error) {
	// The service observes the nodes of the controller's registry from
	// here to its Close, whether the controller started its nodes already
	// or a ManualStart host starts them later: a node it has not heard of
	// is learnt at attach, and its next report reaches the service.
	reg := ctrl.Registry()
	switch {
	case reg == nil:
		return nil, ErrControllerClosed
	case ctrl.CameraRequestor() == nil:
		return nil, ErrNoRequestor
	case !ctrl.TCP().Outgoing:
		return nil, ErrTCPRequired
	}
	defaults, err := cfg.videoDefaults()
	if err != nil {
		return nil, err
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &Service{ctrl: ctrl, cfg: cfg, log: log, life: life, cancel: cancel, sessions: map[sessionKey]*Session{}, lastSeen: map[target][]sessionPeer{}, diag: newCamRecorder(life, ctrl)}
	if !claimController(ctrl, s) {
		cancel()
		return nil, &argumentError{msg: "a camera Service over this controller is not closed; one Service runs per controller, close that Service first", also: ErrServiceInUse}
	}
	s.io = newClientIO(ctrl, cfg.SyncTime, log)
	s.image = s.io
	s.localNodeID = func() datatype.NodeID { return ctrl.Fabric().RootNodeID }
	s.reported = s.reconcile
	if observe != nil {
		s.reported = func(t target, present map[uint16]bool, restarted bool) { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			observe(t, present, restarted)
			s.reconcile(t, present, restarted)
		}
	}
	s.w = newSessionWatch(life, serviceWatch{s}, ctrl.Clock(), log)
	s.ps = newProviderSessions(context.WithoutCancel(life), s.io, requestor{ctrl.CameraRequestor()}, ctrl.Fabric().FabricIndex, s.w, ctrl.Clock(), log)
	s.m = newManager(s.io, s.ps, s, ctrl.Clock(), log)
	s.m.defaults = defaults
	s.unsub = ctrl.OnCameraSignal(s.onSignal)
	s.reports.attach(s, reg)
	return s, nil
}

// streamEvicted tells the observer of an eviction, and sessionVanished takes a
// session a report dropped out of the requestor's table. Mirrors
// matterjs-server at 9df552b:
// packages/ws-controller/src/server/WebSocketControllerHandler.ts:743 for the
// first, packages/ws-controller/src/controller/MatterController.ts:588-592 for
// the second.
func (s *Service) streamEvicted(e StreamEvicted) {
	if s.cfg.Observer.StreamEvicted != nil {
		s.cfg.Observer.StreamEvicted(context.WithoutCancel(s.life), e)
	}
}

func (s *Service) sessionVanished(life *lifecycle) {
	s.ps.removeTrackedOf(life.key(), life)
}

// Close ends every session this service holds, stops its sweeps and
// detaches it from the controller. The sessions it ends are the ones
// [Service.StartStream] opened and every other session of the
// controller's requestor on this fabric — those a host opened through
// [Provider.ProvideOffer] or [Provider.SolicitOffer] — each with an EndSession (UserHangup) within one
// cleanup budget, announced as [EndReleased]. A raw provider command in flight is waited for; an offer
// of one answered once Close began ends its session instead of keeping it. The wait for those commands
// is bounded by ctx: a Close whose ctx ends first returns ctx's error and leaves the service closing —
// the rest of the teardown runs once the commands returned — and a later Close waits for it again. A
// second Close returns once the teardown finished, or with ctx's error when ctx ends first. The
// EndSessions that failed, and the cleanup budget's end when sessions were still ending, are returned
// joined, by this Close and every later one.
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		select {
		case <-done:
			return s.closeErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.closed = true
	done := make(chan struct{})
	s.closeDone = done
	s.mu.Unlock()
	// From here on no session is added to the requestor (ps.close) and no
	// start registers (closeStarts), so the entries the registry does not
	// name are the raw route's, every one of them.
	s.ps.close()
	s.m.sessions.closeStarts()
	raw := s.untrackedSessions()
	s.reports.detach(s)
	// The EndSessions need the camera connections, so the sessions end
	// before the service lets go of the controller.
	s.closeErr = s.m.shutdown(ctx, func(ctx context.Context) error { return s.m.releaseUntracked(ctx, raw) })
	go func() {
		defer close(done)
		s.ending.Wait()
		s.finishClose()
	}()
	select {
	case <-done:
		return s.closeErr
	case <-ctx.Done():
		select {
		case <-done:
			return s.closeErr
		default:
		}
		return ctx.Err()
	}
}

// untrackedSessions are the requestor's sessions of this fabric the
// registry does not name.
func (s *Service) untrackedSessions() []sessionKey {
	return s.ps.untracked(s.m.sessions.knows)
}

// finishClose is the teardown after the raw provider commands returned:
// the service lets go of the controller, its sweeps stop and its sessions
// close.
func (s *Service) finishClose() {
	if s.unsub != nil {
		s.unsub()
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.w.stop()
	s.mu.Lock()
	open := s.sessions
	s.sessions = map[sessionKey]*Session{}
	s.mu.Unlock()
	for _, sess := range open {
		sess.box.close()
	}
	s.diag.stop()
	releaseController(s.ctrl, s)
}

// enter counts a raw provider command in with ending, false once Close
// has begun; the caller calls ending.Done when it returns.
func (s *Service) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.ending.Add(1)
	return true
}

func (s *Service) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// targetOf is the camera endpoint a node and endpoint name.
func targetOf(node *client.Node, endpoint datatype.EndpointNumber) (target, error) {
	if node == nil {
		return target{}, invalidArguments("no node")
	}
	addr, ok := node.PeerAddress()
	if !ok || !node.IsCommissioned() {
		return target{}, invalidArguments("node %s is not commissioned", node.ID())
	}
	if endpoint > 0xFFFE {
		return target{}, invalidArguments("endpoint %d is not an endpoint number", endpoint)
	}
	return target{nodeID: addr.NodeID, endpointID: endpoint}, nil
}

// Capabilities reads what the camera endpoint states and holds; after
// Close it is [ErrClosed]. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:985-1050 at 9df552b.
func (s *Service) Capabilities(ctx context.Context, node *client.Node, endpoint datatype.EndpointNumber) (*Capabilities, error) {
	if s.isClosed() {
		return nil, ErrClosed
	}
	t, err := targetOf(node, endpoint)
	if err != nil {
		return nil, err
	}
	return s.m.capabilities(ctx, t)
}

// ReleaseStream deallocates one stream, passing the camera's answer on;
// a stream the camera still references is [ErrStreamInUse] (an
// [*InUseError]). After Close it is [ErrClosed] and sends nothing.
// Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2745-2779 at
// 9df552b.
func (s *Service) ReleaseStream(ctx context.Context, node *client.Node, endpoint datatype.EndpointNumber, kind StreamKind, id uint16) error {
	if s.isClosed() {
		return ErrClosed
	}
	t, err := targetOf(node, endpoint)
	if err != nil {
		return err
	}
	if kind != StreamVideo && kind != StreamAudio && kind != StreamSnapshot {
		return invalidArguments(`kind must be "video", "audio", or "snapshot"`)
	}
	if err := modelAt(node.Version()).ranges.validateStreamID(kind, id); err != nil {
		return err
	}
	return s.m.releaseStream(ctx, t, kind, id)
}

// StopSession ends a session by its id, whoever opened it: false when the
// camera answered NOT_FOUND. requestedBy is the owner asking ("" for
// none: the zero Owner); the end is announced to the session's owner naming it. After
// Close, which ended the service's sessions, it is [ErrClosed] and sends
// nothing. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2285-2308 at 9df552b.
func (s *Service) StopSession(ctx context.Context, node *client.Node, endpoint datatype.EndpointNumber, id uint16, requestedBy Owner) (bool, error) {
	if s.isClosed() {
		return false, ErrClosed
	}
	t, err := targetOf(node, endpoint)
	if err != nil {
		return false, err
	}
	return s.m.stopStream(ctx, t, id, requestedBy.name)
}

// StopByKey stops the session ref names — the one ref.Owner started with
// ref.Key — on the node and endpoint; a start still running is cancelled (its StartStream fails)
// and this answers once it gave up. false when the key names no session
// of the owner, or the camera held none; false, without a search, for the
// zero Owner, which holds no key ([SessionRef]). After Close, which ended the
// service's sessions, it is [ErrClosed] and sends nothing. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2256-2273 at
// 9df552b.
func (s *Service) StopByKey(ctx context.Context, node *client.Node, endpoint datatype.EndpointNumber, ref SessionRef) (bool, error) {
	if s.isClosed() {
		return false, ErrClosed
	}
	t, err := targetOf(node, endpoint)
	if err != nil {
		return false, err
	}
	if ref.Owner.IsZero() {
		return false, nil
	}
	return s.m.stopStreamByKey(ctx, t, ref.Owner.name, ref.Key)
}

// Release ends every session owner holds or is starting, as a host does
// when the owner goes away; only EndSession lowers a stream's
// ReferenceCount. After Close it stays callable — the one camera-acting
// method that does: Close claimed every session, so it finds none, or
// retries the EndSession of one whose end failed at Close. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2370-2373 at
// 9df552b. The zero Owner ends nothing: matterjs-server starts no session
// without a connection (StartStreamArgs.connectionId, :556), so that case
// is this module's, and a session started without an owner is no one's
// to release — it ends by its id or Close. The EndSessions that
// failed, and the cleanup budget's end when sessions were still ending,
// are returned joined; the service tries those sessions again after the
// camera's next reports, three times at most and 30 s apart, and a second
// Release or StopSession may end them before.
func (s *Service) Release(ctx context.Context, owner Owner) error {
	if owner.IsZero() {
		return nil
	}
	return s.m.releaseConnection(ctx, owner.name)
}

// sessionEnded announces an end: to the session's Signals, closed after
// the signals before it, and to the observer. The registry can deliver an
// end late, after the camera handed the id to a newer session: the end
// acts on the session it names (e.life) and leaves a newer session under
// the id — its Signals, its recorded offer — alone.
func (s *Service) sessionEnded(e cameraSessionEnded) {
	k := e.sessionKey
	s.ps.sessionEndedOf(k, e.life)
	s.diag.ended(e)
	s.mu.Lock()
	sess := s.sessions[k]
	if sess != nil && sess.life == e.life {
		delete(s.sessions, k)
	} else {
		sess = nil
	}
	s.mu.Unlock()
	if sess != nil {
		sess.box.close()
	}
	if s.cfg.Observer.SessionEnded == nil {
		return
	}
	out := SessionEnd{NodeID: e.nodeID, Endpoint: e.endpointID, SessionID: e.id, Cause: EndCause(e.cause), RequestedBy: OwnerOf(e.requestedBy), SessionRef: SessionRef{Owner: OwnerOf(e.connectionID), Key: e.clientSessionKey}}
	if e.hasReason {
		r := e.reason
		out.Reason = &r
	}
	s.cfg.Observer.SessionEnded(context.WithoutCancel(s.life), out)
}

// onSignal routes one requestor signal: an Answer narrowed to the offer
// sent, an End recorded as the peer's, then to the session's Signals or
// the observer; a refusal goes to the observer alone.
func (s *Service) onSignal(ctx context.Context, sig controller.CameraSignal) {
	if sig.Kind == controller.CameraSignalRefused {
		s.diag.refused(sig)
		// No session holds it: the requestor knew none of that id.
		if s.cfg.Observer.Signal != nil {
			s.cfg.Observer.Signal(ctx, sig)
		}
		return
	}
	t := target{sig.Session.PeerNodeId, sig.Session.PeerEndpointId}
	k := sessionKey{t, sig.Session.Id}
	if sig.Kind == controller.CameraSignalAnswer && answerDirectionsNarrowed {
		if offer, ok := s.ps.offerOf(k); ok {
			sig.SDP, _ = answerWithinOfferedDirections(sig.SDP, offer)
		}
	}
	s.diag.signal(k, sig)
	s.mu.Lock()
	sess := s.sessions[k]
	s.mu.Unlock()
	switch _, owned := s.m.sessions.signallingOwner(k); {
	case sess != nil:
		if sess.box.put(sig) {
			s.signalsOverflowed(sess, t, sig.Session.Id) //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
		}
	case owned:
		// A start the host never learned the id of: its signals go with it.
	case s.cfg.Observer.Signal != nil:
		s.cfg.Observer.Signal(ctx, sig)
	}
	if sig.Kind == controller.CameraSignalEnd {
		s.ps.sessionEnded(k)
		s.m.sessions.peerEnded(k, uint8(sig.Reason), true)
	}
}

// signalsOverflowed ends a session whose host let its Signals fill past the
// mailbox's bounds: an EndSession to the camera, as any stop of this
// controller sends it, announced as EndSignalOverflow. An EndSession that
// fails ends the session here all the same and hands it to the leftover
// sweep, as a start that gives a session up does: a session whose signals
// were dropped is never left open. The end acts on the session that
// overflowed, by identity: once the camera ended it and handed its id to a
// newer session, it does nothing, and the leftover sweep is pointed at the
// id only while the id still names it. After Close it does nothing: Close's
// own stop ends the session.
func (s *Service) signalsOverflowed(sess *Session, t target, id uint16) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	life := sess.life
	s.ending.Add(1)
	s.mu.Unlock()
	s.log.Warn("camera.session.signals_overflow", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("endpoint", int(t.endpointID)), slog.Int("webrtc_session_id", int(id)), slog.Int("max", signalMailboxLimit), slog.Int("max_bytes", signalMailboxBytes))
	go func() {
		defer s.ending.Done()
		end := sessionEnd{cause: endSignalOverflow}
		ctx, cancel := cleanupContext(s.life, s.m.clk)
		defer cancel()
		named, err := s.m.sessions.stopOf(ctx, life, end, s.m.sendEndSession(sessionKey{t, id}))
		if !named || err == nil {
			return
		}
		s.log.WarnContext(ctx, "camera.session.overflow_end_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("webrtc_session_id", int(id)), slog.Any("err", err))
		// The sweep is pointed at the id while it still names the
		// session; a newer session under the id keeps its entry.
		still := s.m.sessions.names(life)
		s.m.sessions.abandon(life, end)
		if !still {
			return
		}
		s.m.provider.abandon(sessionKey{t, id})
	}()
}

// nodeRemoved forgets a node that left the fabric: its sessions, provider
// records, leases and last reports.
func (s *Service) nodeRemoved(nodeID datatype.NodeID) {
	s.ps.nodeRemoved(nodeID)
	s.m.sessions.forgetNode(nodeID)
	s.m.leases.forgetNode(nodeID)
	s.mu.Lock()
	for k := range s.lastSeen {
		if k.nodeID == nodeID {
			delete(s.lastSeen, k)
		}
	}
	s.mu.Unlock()
}

// imageReader reads the cameras' WebRtcTransportProvider state from the
// controller's image.
type imageReader interface {
	providerEndpoints(nodeID datatype.NodeID) []datatype.EndpointNumber
	currentSessions(t target) ([]sessionPeer, bool)
}

// serviceWatch is the watch's view of the service. Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:109-127
// at 9df552b.
type serviceWatch struct{ s *Service }

func (w serviceWatch) localNodeID() datatype.NodeID { return w.s.localNodeID() }

func (w serviceWatch) providerEndpoints(nodeID datatype.NodeID) []datatype.EndpointNumber {
	return w.s.image.providerEndpoints(nodeID)
}

func (w serviceWatch) currentSessions(t target) ([]sessionPeer, bool) {
	return w.s.image.currentSessions(t)
}

// requestorSessionIDs are the ids the requestor holds for the endpoint on
// this fabric: a session it holds for another endpoint or fabric is a
// leftover here, and so is one whose release failed.
func (w serviceWatch) requestorSessionIDs(t target) map[uint16]bool {
	held := w.s.ps.requestorSessionIDs(t)
	for id := range held {
		if w.s.m.sessions.unreleased(sessionKey{t, id}) != nil {
			delete(held, id)
		}
	}
	return held
}

// endSession ends a leftover with UnknownReason: no reason states "this
// controller lost its record". One whose release failed has its record, and
// ends as that release would have ended it. Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:119-125
// at 9df552b.
func (w serviceWatch) endSession(ctx context.Context, k sessionKey) error {
	if life := w.s.m.sessions.unreleased(k); life != nil {
		_, err := w.s.m.sessions.stopOf(ctx, life, sessionEnd{cause: endReleased}, w.s.m.sendEndSession(k))
		return err
	}
	return w.s.ps.nodes.sendEndSession(ctx, k, endReasonUnknown)
}

func (w serviceWatch) reported(t target, present map[uint16]bool, restarted bool) {
	w.s.reported(t, present, restarted)
}

// reconcile passes a CurrentSessions report on, to the registry and to the raw
// route's entries (providerSessions.reconcileUntracked). restarted picks the
// cause of what ends by it: camera_restarted or camera_dropped.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:2326-2339
// at 9df552b.
func (s *Service) reconcile(t target, present map[uint16]bool, restarted bool) {
	cause := endCameraDropped
	if restarted {
		cause = endCameraRestarted
	}
	s.m.sessions.reconcile(t, present, cause)
	s.ps.reconcileUntracked(t, present, s.m.sessions.knows)
}

// reportCompleted is a report batch of the node applied: each provider
// endpoint whose CurrentSessions differs from the last batch's is a change,
// then the watch reports and sweeps. The first value seen of an endpoint is
// this module's baseline and no change; matterjs-server forwards every update of
// a peer once it is reporting
// (packages/ws-controller/src/controller/PeerChangeBus.ts:84-90,
// PeerChangeBus.ts:132-141, PeerChangeBus.ts:191-193 at 9df552b).
// BD-matterjs-server-Camera-SessionWatch.
func (s *Service) reportCompleted(nodeID datatype.NodeID) {
	for _, ep := range s.image.providerEndpoints(nodeID) {
		k := target{nodeID, ep}
		now, ok := s.image.currentSessions(k)
		if !ok {
			continue
		}
		s.mu.Lock()
		before, seen := s.lastSeen[k]
		s.lastSeen[k] = now
		s.mu.Unlock()
		if seen && !slices.Equal(before, now) {
			s.w.currentSessionsChanged(k)
		}
	}
	s.w.reportCompleted(nodeID)
}

// validateStreamID refuses a stream id outside its kind's range. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraCommands.ts:62-65
// at 9df552b. The refusal names the field of the deallocate command whose
// range it is (VideoStreamId, AudioStreamId, SnapshotStreamId), as the
// module's other field checks name the Matter field, not a wire key of
// matterjs-server's.
func (c *cameraRanges) validateStreamID(kind StreamKind, id uint16) error {
	r, name := c.videoStreamID, "VideoStreamId"
	switch kind {
	case StreamVideo:
	case StreamAudio:
		r, name = c.audioStreamID, "AudioStreamId"
	case StreamSnapshot:
		r, name = c.snapshotStreamID, "SnapshotStreamId"
	}
	if int64(id) < r.min || int64(id) > r.max {
		return invalidArguments("%s must be %s", name, rangeText(r))
	}
	return nil
}

// usageAllowed reports whether a session may ask for the usage: Internal is
// device-only. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraCommands.ts:441-445 at 9df552b.
func usageAllowed(u csdef.StreamUsageEnum) bool {
	return u == csdef.StreamUsageRecording || u == csdef.StreamUsageAnalysis || u == csdef.StreamUsageLiveView
}
