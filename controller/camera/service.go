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
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// matterEpoch is the Matter epoch, 2000-01-01T00:00:00Z (Matter §7.19.2.3).
var matterEpoch = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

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
	// The refusal also matches [ErrInvalidArgument] with errors.Is
	// (review II, R2-C2-api-2201).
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
	// offer for its missing clock; nil sends SetUTCTime on the camera's
	// root endpoint.
	SyncTime func(ctx context.Context, node *client.Node) error
	// Logger is the service's logger, nil discards.
	Logger *slog.Logger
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
// at 0bd06f2).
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
// Owner finds nothing (review C #161).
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
// camera stream management at 0bd06f2 (packages/ws-controller/src/camera,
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

	// image reads the cameras' provider state; localNodeID is the
	// PeerNodeID a camera stores for this controller; reported applies one
	// report of an endpoint to the registry.
	image       imageReader
	localNodeID func() datatype.NodeID
	reported    func(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, present map[uint16]bool, restarted bool)

	mu       sync.Mutex
	closed   bool
	sessions map[sessionKey]*Session
	lastSeen map[watchKey][]sessionPeer
	// ending counts the ends of overflowed sessions and the raw provider
	// commands in flight; Close waits for them. Added to under mu while
	// not closed only. closeDone is closed when the Close that set closed
	// returns; a second Close waits for it (review II, R2-P2-stop-07).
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
// second's Close would end the first's sessions (review II,
// R2-C2-api-2201). A Service's claim on its controller ends when its
// Close has finished the teardown.
func New(ctx context.Context, ctrl *controller.Controller, cfg Config) (*Service, error) {
	return newService(ctx, ctrl, cfg, nil)
}

// newService is [New]. observe, when set, sees each CurrentSessions
// report before the service reconciles it: installed before the service
// can receive a report, so a test that records the reports does not
// write the hook while the session watch reads it.
func newService(ctx context.Context, ctrl *controller.Controller, cfg Config, observe func(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, present map[uint16]bool, restarted bool)) (*Service, error) {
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
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &Service{ctrl: ctrl, cfg: cfg, log: log, life: life, cancel: cancel, sessions: map[sessionKey]*Session{}, lastSeen: map[watchKey][]sessionPeer{}, diag: newCamRecorder(life, ctrl)}
	if !claimController(ctrl, s) {
		cancel()
		return nil, &argumentError{msg: "a camera Service over this controller is not closed; one Service runs per controller, close that Service first", also: ErrServiceInUse}
	}
	s.io = &clientIO{ctrl: ctrl, svc: s, syncTime: cfg.SyncTime, clk: ctrl.Clock(), log: log}
	s.m = newManager(s.io, ctrl.Clock(), log)
	s.image = s.io
	s.localNodeID = func() datatype.NodeID { return ctrl.Fabric().RootNodeID }
	s.reported = s.reconcile
	if observe != nil {
		s.reported = func(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, present map[uint16]bool, restarted bool) { //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
			observe(nodeID, endpointID, present, restarted)
			s.reconcile(nodeID, endpointID, present, restarted)
		}
	}
	s.w = newSessionWatch(life, serviceWatch{s}, ctrl.Clock(), log)
	s.ps = &providerSessions{nodes: clientProviderNodes{s.io}, requestor: requestor{ctrl.CameraRequestor()}, fabricIndex: ctrl.Fabric().FabricIndex, watch: s.w, log: log, cleanup: s.m.cleanupContext, values: context.WithoutCancel(life), offers: map[providerKey]*sentOffer{}}
	s.wire() //nolint:contextcheck // the service's own work runs under its life and values, not this caller's ctx
	s.unsub = ctrl.OnCameraSignal(s.onSignal)
	s.reports.attach(s, reg)
	return s, nil
}

// wire hangs the service on its manager's events: an end goes to the
// session and the observer, an eviction to the observer, and a session a
// report dropped leaves the requestor's table. Mirrors matterjs-server
// packages/ws-controller/src/controller/MatterController.ts:557-593 at
// 0bd06f2.
func (s *Service) wire() {
	s.m.onEnded = s.sessionEnded
	s.m.onEvicted = func(e StreamEvicted) {
		if s.cfg.Observer.StreamEvicted != nil {
			s.cfg.Observer.StreamEvicted(context.WithoutCancel(s.life), e)
		}
	}
	s.m.onVanished = func(ms managedSession, _ sessionEndCause) {
		s.ps.removeTrackedOf(target{ms.nodeID, ms.endpointID}, ms.webRTCSessionID, ms.life)
	}
}

// Close ends every session this service holds, stops its sweeps and
// detaches it from the controller. The sessions it ends are the ones
// [Service.StartStream] opened and every other session of the
// controller's requestor on this fabric — those a host opened through
// [Provider.ProvideOffer] or [Provider.SolicitOffer] — each with an EndSession (UserHangup) within one
// cleanup budget, announced as [EndReleased] (review II, R2-P6-fsm-2202).
// A raw provider command in flight is
// waited for; an offer of one answered once Close began ends its session
// instead of keeping it (review II, R2-P2-stop-03). The wait for those
// commands is bounded by ctx: a Close whose ctx ends first returns ctx's
// error and leaves the service closing — the rest of the teardown runs
// once the commands returned — and a later Close waits for it again. A
// second Close returns once the teardown finished, or with ctx's error
// when ctx ends first. The EndSessions that failed, and the cleanup
// budget's end when sessions were still ending, are returned joined, by
// this Close and every later one (review #151).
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
	// name are the raw route's, every one of them (R2-P6-fsm-2202,
	// R2-P6-conc-2201).
	s.ps.close()
	s.m.sessions.closeStarts()
	raw := s.untrackedSessions()
	s.reports.detach(s)
	// The EndSessions need the camera connections, so the sessions end
	// before the service lets go of the controller.
	s.closeErr = s.m.shutdown(ctx, func(ctx context.Context) error { return s.m.releaseUntracked(ctx, raw, s.ps.sendEndSession) })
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
	entries := s.ps.untracked(func(t target, id uint16) bool { return s.m.sessions.knows(t.nodeID, t.endpointID, id) })
	out := make([]sessionKey, 0, len(entries))
	for _, e := range entries {
		out = append(out, sessionKey{e.PeerNodeId, e.PeerEndpointId, e.Id})
	}
	return out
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
// Close it is [ErrClosed] (review II, R2-P6-api-2207). Mirrors
// matterjs-server packages/ws-controller/src/camera/CameraStreamManager.ts:969-1034
// at 0bd06f2.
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
// [*InUseError]). After Close it is [ErrClosed] and sends nothing (review
// II, R2-P6-api-2207). Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2702-2736 at
// 0bd06f2.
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
	if err := validateStreamID(kind, id); err != nil {
		return err
	}
	return s.m.releaseStream(ctx, t, kind, id)
}

// StopSession ends a session by its id, whoever opened it: false when the
// camera answered NOT_FOUND. requestedBy is the owner asking ("" for
// none: the zero Owner); the end is announced to the session's owner naming it. After
// Close, which ended the service's sessions, it is [ErrClosed] and sends
// nothing (review II, R2-P1-cam-b-04). Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2242-2265 at
// 0bd06f2.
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
// service's sessions, it is [ErrClosed] and sends nothing (review II,
// R2-P6-api-2207). Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2213-2230 at
// 0bd06f2.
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
// packages/ws-controller/src/camera/CameraStreamManager.ts:2327-2330 at
// 0bd06f2. The zero Owner ends nothing: matterjs-server starts no session
// without a connection (StartStreamArgs.connectionId, :540), so that case
// is this module's, and a session started without an owner is no one's
// to release — it ends by its id or Close. The EndSessions that
// failed, and the cleanup budget's end when sessions were still ending,
// are returned joined (review #151).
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
// the id — its Signals, its recorded offer — alone (review II,
// R2-P1-cam-b-02).
func (s *Service) sessionEnded(e cameraSessionEnded) {
	k := sessionKey{e.nodeID, e.endpointID, e.webRTCSessionID}
	s.ps.sessionEndedOf(s.ps.key(target{e.nodeID, e.endpointID}, e.webRTCSessionID), e.life)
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
	out := SessionEnd{NodeID: e.nodeID, Endpoint: e.endpointID, SessionID: e.webRTCSessionID, Cause: EndCause(e.cause), RequestedBy: OwnerOf(e.requestedBy), SessionRef: SessionRef{Owner: OwnerOf(e.ownerID), Key: e.clientSessionKey}}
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
	k := sessionKey{t.nodeID, t.endpointID, sig.Session.Id}
	if sig.Kind == controller.CameraSignalAnswer && answerDirectionsNarrowed {
		if offer, ok := s.ps.offerOf(s.ps.key(t, sig.Session.Id)); ok {
			sig.SDP, _ = answerWithinOfferedDirections(sig.SDP, offer)
		}
	}
	s.diag.signal(k, sig)
	s.mu.Lock()
	sess := s.sessions[k]
	s.mu.Unlock()
	switch _, owned := s.m.sessions.signallingOwner(t.nodeID, t.endpointID, sig.Session.Id); {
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
		s.ps.sessionEnded(s.ps.key(t, sig.Session.Id))
		s.m.sessions.peerEnded(t.nodeID, t.endpointID, sig.Session.Id, uint8(sig.Reason), true)
	}
}

// signalsOverflowed ends a session whose host let its Signals fill past the
// mailbox's bounds: an EndSession to the camera, as any stop of this
// controller sends it, announced as EndSignalOverflow. An EndSession that
// fails ends the session here all the same and hands it to the leftover
// sweep, as a start that gives a session up does: a session whose signals
// were dropped is never left open (review II, R2-P1-cam-b-06). The end acts
// on the session that overflowed, by identity: once the camera ended it and
// handed its id to a newer session, it does nothing, and the leftover sweep
// is pointed at the id only while the id still names it (review II,
// R2-P1-dr-rest-05). After Close it does nothing: Close's own stop ends the
// session.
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
		ctx, cancel := s.m.cleanupContext(s.life)
		defer cancel()
		named, _, err := s.m.sessions.stopOf(ctx, life, t.nodeID, t.endpointID, id, end, s.m.sendEndSession(t, id))
		if !named || err == nil {
			return
		}
		s.log.WarnContext(ctx, "camera.session.overflow_end_failed", slog.Uint64("node_id", uint64(t.nodeID)), slog.Int("webrtc_session_id", int(id)), slog.Any("err", err))
		// The sweep is pointed at the id while it still names the
		// session; a newer session under the id keeps its entry.
		still := s.m.sessions.names(life, t.nodeID, t.endpointID, id)
		s.m.sessions.abandon(life, end)
		if !still {
			return
		}
		if aerr := s.m.io.abandonSession(ctx, t, id); aerr != nil {
			s.log.WarnContext(ctx, "camera.session.abandon_failed", slog.Int("webrtc_session_id", int(id)), slog.Any("err", aerr))
		}
	}()
}

// nodeRemoved forgets a node that left the fabric: its sessions, provider
// records, leases and last reports.
func (s *Service) nodeRemoved(nodeID datatype.NodeID) {
	s.ps.nodeRemoved(nodeID)
	s.m.sessions.forgetNode(nodeID)
	s.m.forgetNode(nodeID)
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
	currentSessions(nodeID datatype.NodeID, endpointID datatype.EndpointNumber) ([]sessionPeer, bool)
}

// serviceWatch is the watch's view of the service. Mirrors
// matterjs-server packages/ws-controller/src/controller/WebRtcProviderSessions.ts:92-117
// at 0bd06f2.
type serviceWatch struct{ s *Service }

func (w serviceWatch) localNodeID() datatype.NodeID { return w.s.localNodeID() }

func (w serviceWatch) providerEndpoints(nodeID datatype.NodeID) []datatype.EndpointNumber {
	return w.s.image.providerEndpoints(nodeID)
}

func (w serviceWatch) currentSessions(nodeID datatype.NodeID, endpointID datatype.EndpointNumber) ([]sessionPeer, bool) {
	return w.s.image.currentSessions(nodeID, endpointID)
}

// requestorSessionIDs are the ids the requestor holds for the endpoint on
// this fabric: a session it holds for another endpoint or fabric is a
// leftover here.
func (w serviceWatch) requestorSessionIDs(nodeID datatype.NodeID, endpointID datatype.EndpointNumber) map[uint16]bool {
	return w.s.ps.requestorSessionIDs(nodeID, endpointID)
}

// endSession ends a leftover with UnknownReason: no reason states "this
// controller lost its record". Mirrors matterjs-server
// packages/ws-controller/src/controller/WebRtcProviderSessions.ts:107-113
// at 0bd06f2.
func (w serviceWatch) endSession(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, id uint16) error {
	_, err := w.s.ps.nodes.invokeProvider(ctx, target{nodeID, endpointID}, callEndSession, wpdef.EndSessionRequest{WebRtcSessionId: id, Reason: endReasonUnknown})
	return err
}

func (w serviceWatch) reported(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, present map[uint16]bool, restarted bool) {
	w.s.reported(nodeID, endpointID, present, restarted)
}

// reconcile applies one CurrentSessions report to the registry: a session
// an earlier report listed and this one does not ends as camera_restarted
// after a StartUp, else camera_dropped. Mirrors matterjs-server
// packages/ws-controller/src/camera/CameraStreamManager.ts:2283-2296 at
// 0bd06f2. The same report then applies to the raw route's requestor
// entries (providerSessions.reconcileUntracked; review II,
// R2-P6-store-2203).
func (s *Service) reconcile(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, present map[uint16]bool, restarted bool) {
	cause := endCameraDropped
	if restarted {
		cause = endCameraRestarted
	}
	s.m.sessions.reconcile(nodeID, endpointID, present, cause)
	s.ps.reconcileUntracked(target{nodeID, endpointID}, present, func(t target, id uint16) bool { return s.m.sessions.knows(t.nodeID, t.endpointID, id) })
}

// reportCompleted is a report batch of the node applied: each provider
// endpoint whose CurrentSessions differs from the last batch's is a
// change (the first seen is the baseline, as matter.js's first value is
// no change event), then the watch reports and sweeps.
func (s *Service) reportCompleted(nodeID datatype.NodeID) {
	for _, ep := range s.image.providerEndpoints(nodeID) {
		now, ok := s.image.currentSessions(nodeID, ep)
		if !ok {
			continue
		}
		k := watchKey{nodeID, ep}
		s.mu.Lock()
		before, seen := s.lastSeen[k]
		s.lastSeen[k] = now
		s.mu.Unlock()
		if seen && !slices.Equal(before, now) {
			s.w.currentSessionsChanged(nodeID, ep)
		}
	}
	s.w.reportCompleted(nodeID)
}

// validateStreamID refuses a stream id outside its kind's range. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraCommands.ts:61-65
// at 0bd06f2. The refusal names the field of the deallocate command whose
// range it is (VideoStreamId, AudioStreamId, SnapshotStreamId), as the
// module's other field checks name the Matter field, not a wire key of
// matterjs-server's.
func validateStreamID(kind StreamKind, id uint16) error {
	r, name := cameraFieldRanges.videoStreamID, "VideoStreamId"
	switch kind {
	case StreamVideo:
	case StreamAudio:
		r, name = cameraFieldRanges.audioStreamID, "AudioStreamId"
	case StreamSnapshot:
		r, name = cameraFieldRanges.snapshotStreamID, "SnapshotStreamId"
	}
	if int64(id) < r.min || int64(id) > r.max {
		return invalidArguments("%s must be %s", name, rangeText(r))
	}
	return nil
}

// usagesAllowed are the stream usages a session may ask for: Internal is
// device-only. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraCommands.ts:519-523 at 0bd06f2.
func usageAllowed(u csdef.StreamUsageEnum) bool {
	return u == csdef.StreamUsageRecording || u == csdef.StreamUsageAnalysis || u == csdef.StreamUsageLiveView
}
