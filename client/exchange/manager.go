// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/session/SessionManager.ts (matter.js) — pin lifts are followed function by function.

package exchange

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	mrand "math/rand/v2"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/tracing"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// MaxConcurrentExchangesPerSession is the number of open exchanges one
// secure session keeps; opening one more closes the least recently active
// one. Mirrors matter.js packages/protocol/src/protocol/ExchangeManager.ts:62
// (MAXIMUM_CONCURRENT_OUTGOING_EXCHANGES_PER_SESSION = 30) and the
// eviction of :560-575, :587-605 at 2fc8945be; the unsecured session is
// exempt (:588-591, #cleanupSessionExchanges). It holds for the exchanges the peer opens too
// ([Exchange.evict]).
const MaxConcurrentExchangesPerSession = 30

// initiatedExchangeFlag sets an initiated exchange's table index apart
// from a received exchange with the same id — matter.js
// ExchangeManager.ts:171 (`exchangeId | 0x10000`) and :399 at 2fc8945be.
const initiatedExchangeFlag uint32 = 0x10000

// sessionIDUpperBound is the largest local session id; ids cycle through
// 1..sessionIDUpperBound — matter.js session/SessionManager.ts:208
// (ID_SPACE_UPPER_BOUND = 0xffff), :655-660.
const sessionIDUpperBound datatype.SessionID = 0xFFFF

// maxSessionsPerPeer bounds the sessions the CASE responder keeps for one
// peer. Each CASE a peer runs adds one beside those it has; past the bound
// the one unused for longest closes. Mirrors matter.js packages/protocol/src/session/SessionManager.ts:214
// (MAX_SESSIONS_PER_PEER = 5); the device side's counterpart is
// secure/operational.MaxSessionsPerPeer.
const maxSessionsPerPeer = 5

// Operational node id bounds an ephemeral initiator node id is drawn
// from — matter.js packages/types/src/datatype/NodeId.ts:45-52
// (randomOperationalNodeId) with OPERATIONAL_NODE_MIN / MAX.
const (
	operationalNodeMin uint64 = 0x0000_0000_0000_0001
	operationalNodeMax uint64 = 0xFFFF_FFEF_FFFF_FFFF
)

// Conn is the send side of the socket a [Manager] uses. A
// *transport/udp.Listener satisfies it; its Serve handler calls
// [Manager.HandleMessage] with route.FromUDPAddr of the datagram's source.
// A Conn that also names its transport ([TransportNamer]: the UDP listener
// and the BTP channel do) holds the manager to it: a session on a UDP or
// BLE route of another transport is refused with [ErrUnboundRoute].
type Conn interface {
	Send(dst *net.UDPAddr, payload []byte) error
}

// TransportNamer is a [Conn] (or a [Channel]) that names the transport it
// carries.
type TransportNamer interface {
	Transport() route.Transport
}

// Config configures a [Manager].
type Config struct {
	// Version is the profile of the Matter version this side speaks;
	// required ([ErrNoVersion]). Its revisions are the ones every handshake
	// and every message states.
	Version *schema.VersionProfile
	// LocalParameters are our session parameters: sent in the handshakes
	// and the timing of our own retransmissions. Nil is
	// [DefaultLocalParameters]; the three revisions are Version's whatever
	// they hold.
	LocalParameters *sessionparams.Parameters
	// Clock is the time source; nil is [clock.System].
	Clock clock.Clock
	// Rand returns the MRP jitter draw in [0, 1); nil is math/rand/v2.Float64.
	Rand func() float64
	// Logger receives debug diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// PeerLost is called when a send or a wait on an exchange of a secure
	// session fails in a way that shows the peer is gone — matter.js
	// MessageExchangeContext.peerLost (ExchangeManager.ts:630-653), fired
	// from MessageExchange.ts:656-667 and :882-892, at 2fc8945be. Nil ignores it.
	PeerLost func(s *Session, cause error)
	// Retransmitted is called once per message the manager sends again
	// because its acknowledgement did not arrive in time — the hook a
	// metrics port counts mrp.retransmits with, by the type of the
	// session s it went on. It runs on the exchange's timer goroutine and
	// must not block. Nil ignores it.
	Retransmitted func(s *Session)
	// LocalAdditionalMrpDelay is the MRP margin of our own network, the
	// sender-side axis every exchange's backoff takes the larger of it and
	// the peer's margin for — matter.js SessionManager.localAdditionalMrpDelay,
	// set from the node's own network profile ("fast" by default, so 0;
	// ServerNetworkRuntime.ts:409-410, NetworkServer.ts:254 at 2fc8945be).
	LocalAdditionalMrpDelay time.Duration
	// LocalFixedMrpBackoff is the flat pad added after every exchange's
	// backoff, not amplified by it — matter.js
	// SessionManager.localFixedMrpBackoff (SessionManager.ts:284-288), an
	// ICD sender's fast-polling grace; 0 for a controller.
	LocalFixedMrpBackoff time.Duration
	// Tracer receives the spans of the client stack the manager carries:
	// every reliable send's matter.mrp.send, and — reached through the
	// manager — the handshakes' and the interactions' spans that run on it.
	// It is the stack's one wiring point; nil traces nothing.
	Tracer contract.Tracer
	// Table is the node's session table the manager takes its local
	// session ids from and tells of its secure sessions ([SessionTable]).
	// Nil keeps an id space of the manager's own.
	Table SessionTable
}

// SessionTable is the session table of a node that keeps secure sessions
// beside a manager's: a node whose server and client stacks each own the
// sessions they opened. The manager takes every local session id from it, so
// an id names one session of the node whichever stack keeps it, and tells it
// when a session of its own begins and ends, so what is keyed by the session
// — a subscription the peer made on it — follows.
//
// The manager calls it with none of its locks held, possibly from several
// goroutines at once; the calls for one session come in the order Hold,
// Established, Closing, Release, each at most once but Closing, and
// Established not for a session that closed before. An implementation must
// not open or close a session of the manager from a call.
//
// The module's own: matter.js keeps the sessions of both roles in one
// SessionManager (packages/protocol/src/session/SessionManager.ts:635-653,
// :758-777 at 2fc8945be).
type SessionTable interface {
	// Allocate reserves a session id for a handshake.
	Allocate(ctx context.Context) (datatype.SessionID, error)
	// Hold keeps the reserved id for the session about to be registered
	// under it. An error refuses the session: the id is not reserved any
	// more.
	Hold(id datatype.SessionID) error
	// Established says that s's handshake completed. It runs before any
	// message the peer sent on s is delivered, and before the per-peer
	// cap evicts anything.
	Established(s *Session)
	// Closing says that s ends. flush asks for what is owed on it to go
	// out first, bounded by ctx: s still takes exchanges until Closing
	// returned.
	Closing(ctx context.Context, s *Session, flush bool)
	// Release gives the id back: its session is gone, or the handshake
	// that reserved it failed.
	Release(id datatype.SessionID)
}

// Manager is the controller's exchange manager: one socket, the session
// table, the exchange table and the receive path. It is safe for
// concurrent use.
type Manager struct {
	version  *schema.VersionProfile
	conn     Conn
	clock    clock.Clock
	rand     func() float64
	log      *slog.Logger
	local    sessionparams.Parameters
	peerLost func(s *Session, cause error)
	// retransmitted is [Config.Retransmitted].
	retransmitted func(s *Session)
	// table is [Config.Table].
	table SessionTable
	// trace is [Config.Tracer]'s port.
	trace tracing.Port
	// localAdditional and localFixed are [Config].LocalAdditionalMrpDelay
	// and LocalFixedMrpBackoff.
	localAdditional time.Duration
	localFixed      time.Duration

	// lifetime ends when the manager closes: the context of the work the
	// manager starts by itself (the rollover close's farewell).
	lifetime       context.Context
	cancelLifetime context.CancelFunc

	// inflight counts the messages delivered to an exchange whose reader
	// has not finished with them (internal/inflight ExchangeDelivered):
	// the group the clock carries, nil outside a fabrictest site.
	inflight *inflight.Group

	// counter is the global unencrypted message counter every unsecured
	// session sends with (SessionManager.ts:274, :315, :544).
	counter *mrp.Counter

	// work is the goroutines the manager starts — the protocol handler of
	// each inbound exchange, the close of an evicted exchange and the
	// watcher of an attached channel — added under mu while the manager is
	// open ([Manager.startWorkLocked]) and waited for by [Manager.Close];
	// running counts those still running, so a Close with nothing left to
	// wait for returns nil whatever its ctx.
	work    sync.WaitGroup
	running atomic.Int64

	// mu guards closed, the handler, session and exchange tables and the
	// id counters below.
	mu        sync.Mutex
	closed    bool
	handlers  map[uint16]ProtocolHandler
	checkIn   CheckInReceiver
	sessions  map[datatype.SessionID]*Session
	unsecured map[datatype.NodeID]*Session
	// registrations counts the secure sessions registered so far: the
	// next one's registration position ([Session].position). Written
	// under mu with the session table, read without it by an exchange
	// taking its peer-loss cutoff. Mirrors matter.js
	// SessionManager.ts:1264-1307 at 2fc8945be (RegisteredSessions: #count
	// declared at :1267, positionOf, isRegisteredBefore).
	registrations atomic.Uint64
	// inboundOrder is the inbound unsecured sessions, oldest first
	// ([maxInboundUnsecuredSessions]); ackWaits the messages sent on them
	// that wait for an acknowledgement, oldest first
	// ([inboundUnsecuredAckWaitLimit]).
	inboundOrder []*Session
	ackWaits     []ackWait
	// exchanges is the open exchanges by session and index: two peers
	// may use the same exchange id at once (matter.js
	// ExchangeManager.ts:102 at 2fc8945be, a map per session).
	exchanges map[exchangeKey]*Exchange
	// channels and channelRoutes are the attached channels by the route
	// that names them and back; lastChannel is the connection id the last
	// attached channel took (channel.go).
	channels       map[route.Route]Channel
	channelRoutes  map[Channel]route.Route
	lastChannel    uint64
	exchangeID     datatype.ExchangeID
	nextSessionID  datatype.SessionID
	sessionIDLimit datatype.SessionID

	// observers are the message observers of exchangeseam.ObserveMessages
	// (observe.go).
	observers messageObservers

	// afterUnsecuredLookup, when set (tests only), runs after an
	// unsecured message found the session it names, before the message
	// is delivered on it.
	afterUnsecuredLookup func(found *Session)
}

// ErrNoVersion refuses a [Config] without a Version.
var ErrNoVersion = errors.New("exchange: no Matter version")

// NewManager returns a manager that sends on conn. A cfg without a Version
// is refused ([ErrNoVersion]).
func NewManager(conn Conn, cfg Config) (*Manager, error) {
	if conn == nil {
		return nil, errors.New("exchange: nil Conn")
	}
	if cfg.Version == nil {
		return nil, ErrNoVersion
	}
	counter, err := mrp.NewCounter()
	if err != nil {
		return nil, fmt.Errorf("exchange: message counter: %w", err)
	}
	var seed [4]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, fmt.Errorf("exchange: seed: %w", err)
	}
	m := &Manager{
		conn:            conn,
		clock:           cfg.Clock,
		rand:            cfg.Rand,
		log:             cfg.Logger,
		version:         cfg.Version,
		local:           DefaultLocalParameters(cfg.Version),
		peerLost:        cfg.PeerLost,
		retransmitted:   cfg.Retransmitted,
		table:           cfg.Table,
		trace:           tracing.New(cfg.Tracer),
		counter:         counter,
		localAdditional: cfg.LocalAdditionalMrpDelay,
		localFixed:      cfg.LocalFixedMrpBackoff,
		sessions:        make(map[datatype.SessionID]*Session),
		// unsecured is keyed by our ephemeral initiator node id
		// (SessionManager.ts:551-559).
		unsecured:     make(map[datatype.NodeID]*Session),
		exchanges:     make(map[exchangeKey]*Exchange),
		handlers:      make(map[uint16]ProtocolHandler),
		channels:      make(map[route.Route]Channel),
		channelRoutes: make(map[Channel]route.Route),
		// The exchange counter and the session-id cursor start at a
		// random value (ExchangeManager.ts:806-808, SessionManager.ts:314).
		exchangeID:     datatype.ExchangeID(binary.LittleEndian.Uint16(seed[0:2])),
		sessionIDLimit: sessionIDUpperBound,
	}
	m.nextSessionID = datatype.SessionID(binary.LittleEndian.Uint16(seed[2:4]))%sessionIDUpperBound + 1
	m.lifetime, m.cancelLifetime = context.WithCancel(context.Background())
	if cfg.LocalParameters != nil {
		m.local = stateVersion(*cfg.LocalParameters, cfg.Version)
	}
	if m.clock == nil {
		m.clock = clock.System{}
	}
	m.inflight = inflight.Of(m.clock)
	if m.rand == nil {
		m.rand = mrand.Float64
	}
	if m.log == nil {
		m.log = slog.Default()
	}
	return m, nil
}

// LocalAdditionalMrpDelay is our own network's MRP margin
// ([Config].LocalAdditionalMrpDelay) — matter.js
// SessionManager.localAdditionalMrpDelay.
func (m *Manager) LocalAdditionalMrpDelay() time.Duration { return m.localAdditional }

// LocalFixedMrpBackoff is our sender-side fixed MRP backoff
// ([Config].LocalFixedMrpBackoff) — matter.js
// SessionManager.localFixedMrpBackoff.
func (m *Manager) LocalFixedMrpBackoff() time.Duration { return m.localFixed }

// LocalPad is the pad our own retransmissions carry: the local additional
// delay and the fixed backoff, as [MaxPeerResponseTime] takes them.
func (m *Manager) LocalPad() Pad {
	return Pad{Additional: m.localAdditional, Fixed: m.localFixed}
}

// InteractionModelRevision is our own Interaction Model revision, the
// version's ([Config].Version), which every message we send states.
func (m *Manager) InteractionModelRevision() datatype.InteractionModelRevision {
	return m.version.InteractionModelRevision()
}

// LocalParameters is our session parameters.
func (m *Manager) LocalParameters() sessionparams.Parameters { return m.local }

// ProtocolHandler handles an exchange the peer opened: x is the new
// exchange, first its first message, already taken by x — acknowledged as
// x acknowledges any message, and not returned by [Exchange.Next], which
// waits for the message after it. It is matter.js
// ProtocolHandler.onNewExchange (packages/protocol/src/protocol/ProtocolHandler.ts:22-23
// at 2fc8945be). It runs on a goroutine of its own, one per exchange, so
// the receive path never waits for it; the exchange is closed when it
// returns, if the handler did not close it.
type ProtocolHandler func(x *Exchange, first *Message)

// SetProtocolHandler installs h for the exchanges the peer opens with
// protocol — matter.js ExchangeManager.addProtocolHandler, consulted for
// the first message of an exchange at ExchangeManager.ts:440-489 (this and
// the lines below at 2fc8945be). A nil h removes it. The Secure Channel
// protocol is special:
//
//   - on a secure session its handler stays the built-in one (the
//     StatusReport-only handler of SecureChannelProtocol.ts:30-88), h is
//     not consulted;
//   - on an unsecured session h receives a Sigma1 — matter.js
//     SecureChannelProtocol.ts:132-134 hands it to the CaseServer — and a
//     PBKDFParamRequest is refused with InvalidParam, the controller having
//     no PASE server (:121-129).
//
// Every other protocol's handler runs for the exchanges opened on a
// secure session only, as matter.js's InteractionServer and
// ClientSubscriptionHandler require (requiresSecureSession,
// ExchangeManager.ts:442-454). A message no handler takes is acknowledged
// when it asks for it and dropped (:490-531).
func (m *Manager) SetProtocolHandler(protocol uint16, h ProtocolHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h == nil {
		delete(m.handlers, protocol)
		return
	}
	m.handlers[protocol] = h
}

// CheckInReceiver takes the payload of an ICD Check-In message and reports
// whether a registered peer's key matched it.
type CheckInReceiver func(payload []byte) bool

// SetCheckInReceiver installs fn for the Check-In of a sleeping device,
// Secure Channel opcode 0x50 on the unsecured session: each one goes to fn,
// nothing is answered and, the Check-In being unreliable, nothing is
// acknowledged; the exchange closes once fn returns. nil drops them again.
// Mirrors matter.js
// packages/protocol/src/securechannel/SecureChannelProtocol.ts:135-166
// (#handleIcdCheckIn), where the fabrics' ICD state is fn.
func (m *Manager) SetCheckInReceiver(fn CheckInReceiver) {
	m.mu.Lock()
	m.checkIn = fn
	m.mu.Unlock()
}

// receiveCheckIn hands a Check-In to the receiver (SecureChannelProtocol.ts:150-166).
func (m *Manager) receiveCheckIn(_ *Exchange, msg *Message) {
	m.mu.Lock()
	fn := m.checkIn
	m.mu.Unlock()
	if fn == nil || !fn(msg.Payload) {
		m.log.Debug("matter.controller.icd_checkin_unmatched", slog.Int("exchange_id", int(msg.ExchangeID)))
	}
}

func (m *Manager) handler(protocol uint16) ProtocolHandler {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handlers[protocol]
}

// NewUnsecuredSession opens the unsecured session of a handshake with the
// peer at addr. peer is what is known of the peer's session parameters
// (from its DNS-SD record), nil for none. Our side is the initiator: the
// session draws a random ephemeral node id, sends with the global
// unencrypted counter and counts the peer as idle until it answers —
// matter.js SessionManager.ts:523-563 (createUnsecuredSession) and
// UnsecuredSession.ts:26-40 at 2fc8945be. The peer's intervals are clamped to
// [sessionparams.MaxUnauthenticatedInterval]: nothing has authenticated
// them.
func (m *Manager) NewUnsecuredSession(r route.Route, peer *sessionparams.Parameters) (*Session, error) {
	ch, err := m.bind(r)
	if err != nil {
		return nil, err
	}
	if peer != nil {
		clamped := sessionparams.ClampUnauthenticated(*peer)
		peer = &clamped
	}
	s := &Session{
		m:         m,
		route:     r,
		channel:   ch,
		window:    mrp.NewWindow(),
		params:    PeerParameters(peer),
		exchanges: make(map[*Exchange]struct{}),
		closing:   make(chan struct{}),
	}
	s.timestamp = m.clock.Now()
	s.createdAt = s.timestamp
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrSessionClosed
	}
	if err := m.stillBound(r, ch); err != nil {
		return nil, err
	}
	for tries := 0; ; tries++ {
		id, err := randomOperationalNodeID()
		if err != nil {
			return nil, err
		}
		if _, taken := m.unsecured[id]; !taken {
			s.nodeID = id
			m.unsecured[id] = s
			return s, nil
		}
		if tries >= 4 {
			return nil, errors.New("exchange: unable to allocate a unique ephemeral node id")
		}
	}
}

// randomOperationalNodeID draws a node id in the operational range.
func randomOperationalNodeID() (datatype.NodeID, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("exchange: random node id: %w", err)
		}
		if id := binary.LittleEndian.Uint64(b[:]); id >= operationalNodeMin && id <= operationalNodeMax {
			return datatype.NodeID(id), nil
		}
	}
}

// AllocateSessionID returns the next free local session id for a PASE or
// CASE session: the cursor's next id that no session holds, cycling
// through 1..0xFFFF; when every id is taken the least recently used
// session is closed (the peer is told) and its id reused. Mirrors matter.js
// SessionManager.ts:607-660 at 2fc8945be (getNextAvailableSessionId,
// findOldestInactiveSession, #takeSessionId).
//
// With a [Config].Table the id is the table's. A handshake that ends
// without a session gives it back with [Manager.ReleaseSessionID].
func (m *Manager) AllocateSessionID(ctx context.Context) (datatype.SessionID, error) {
	if m.table != nil {
		return m.table.Allocate(ctx)
	}
	m.mu.Lock()
	for range int(m.sessionIDLimit) {
		id := m.takeSessionIDLocked()
		if _, taken := m.sessions[id]; !taken {
			m.mu.Unlock()
			return id, nil
		}
	}
	var oldest *Session
	for _, s := range m.sessions {
		if oldest == nil || s.lastTimestamp().Before(oldest.lastTimestamp()) {
			oldest = s
		}
	}
	m.mu.Unlock()
	if oldest == nil {
		return 0, ErrNoSessionID
	}
	m.CloseSession(ctx, oldest)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextSessionID = oldest.id
	return m.takeSessionIDLocked(), nil
}

// ReleaseSessionID gives back an id [Manager.AllocateSessionID] handed out
// for a handshake that registered no session. An id a session holds is left
// alone: it goes back when the session closes. Without a [Config].Table
// nothing is reserved and the call does nothing.
func (m *Manager) ReleaseSessionID(id datatype.SessionID) {
	if m.table == nil || m.Session(id) != nil {
		return
	}
	m.table.Release(id)
}

// takeSessionIDLocked returns the cursor's id and advances it.
func (m *Manager) takeSessionIDLocked() datatype.SessionID {
	id := m.nextSessionID
	if id >= m.sessionIDLimit {
		m.nextSessionID = 1
	} else {
		m.nextSessionID = id + 1
	}
	return id
}

// SecureSessionConfig describes a session a handshake established.
type SecureSessionConfig struct {
	// ID is the local session id ([Manager.AllocateSessionID]).
	ID datatype.SessionID
	// Route is the carrier of the session: the peer's UDP address, the
	// route [Manager.AttachChannel] gave a connection, or the BLE route of
	// a BTP manager.
	Route route.Route
	// Channel carries the keys, the node ids and the peer's session id.
	Channel channel.Config
	// PeerParameters is the peer's parameters: the fallbacks overlaid by
	// what it reported (SessionParameters.ts:48-91).
	PeerParameters sessionparams.Parameters
	// ReportedParameters is what the peer reported, nil for nothing.
	ReportedParameters *sessionparams.Parameters
	// CaseAuthenticatedTags are the peer's CATs from its NOC (CASE only):
	// the subject CATs of the requests the peer sends over this session,
	// on both sides of the handshake (matter.js NodeSession
	// caseAuthenticatedTags; CaseClient.ts:355 at 2fc8945be).
	CaseAuthenticatedTags []uint32
	// AttestationChallenge is the third 16 bytes of the session keys.
	AttestationChallenge []byte
	// SuppressPeerLoss keeps the session open when an exchange fails
	// instead of reporting the peer lost — matter.js NodeSession
	// suppressPeerLoss (NodeSession.ts:424-426), set for the PASE session
	// of a commissioning.
	SuppressPeerLoss bool
	// Resumed marks a session from Sigma2_Resume.
	Resumed bool
	// AuthMode is how the session was established:
	// [datatype.AuthModePASE] or [datatype.AuthModeCASE]. The
	// session's observers read it ([Session.AuthMode], the session type
	// of the metrics); [datatype.AuthModeNone] leaves it unknown.
	AuthMode datatype.AuthMode
	// FabricIndex is our fabric index of a CASE session, 0 for PASE: with
	// the channel's peer node id it is the session's peer address
	// (NodeSession.ts:516-521), the key of [Manager.HandlePeerLoss].
	FabricIndex datatype.FabricIndex
	// Responder marks a CASE session the peer established with us (we
	// were the responder). Such sessions are capped per peer: registering
	// one beyond [maxSessionsPerPeer] closes the peer's least recently used
	// one — matter.js NodeSession.isInitiator false, the sessions
	// SessionManager.ts:772-776 (#sessionEstablished) hands to
	// #evictExcessSessionsFor (:787-816).
	Responder bool
}

// NewSecureSession registers the secure session a handshake established.
// It counts the peer as active from the start (NodeSession.ts:137).
func (m *Manager) NewSecureSession(cfg SecureSessionConfig) (*Session, error) {
	return m.newSecureSession(cfg, false)
}

// maxHeldWhileEstablishing bounds the distinct messages a session still
// establishing holds ([Session.holdWhileEstablishing]). One beyond it is
// dropped before it is decrypted ([Session.holdFull]), as a message for an
// unknown session is, so its counter is not recorded and its
// retransmission is taken; a retransmission of a held message is dropped
// and takes no place. Only the peer the handshake authenticated can
// produce a message that decrypts on the session, and a peer is expected
// to send its first request after its Success.
const maxHeldWhileEstablishing = 16

// newSecureSession registers the session; establishing registers it
// before the handshake finished (installed through internal/exchangeseam).
// The establishing state has two forms, told apart by the session's role
// (cfg.Responder):
//
//   - the CASE initiator's, before Sigma3 goes out: it decrypts what the
//     peer sends on it but holds every message until [Session.activate],
//     and [Manager.SessionsFor] does not list it until then. The module's
//     own rule, ahead of matter.js, whose initiator registers the session
//     only after the responder's Success
//     (BD-Matter-CASEClient-SessionBeforeSigma3);
//   - the CASE responder's, from its creation until
//     [Session.completeEstablishment]: its messages are processed, and
//     [Manager.SessionsFor] — routing, peer loss and close — sees it; only
//     the per-peer cap neither counts nor evicts it until it is
//     established. Mirrors matter.js NodeSession.ts:216-258 at 2fc8945be
//     (isEstablishing, its state table, completeEstablishment) and
//     SessionManager.ts:1274-1292 (RegisteredSessions.add: an establishing
//     session joins the established view only once established).
//
// Each registered session takes the next registration position, which
// peer loss compares (SessionManager.ts:1279 at 2fc8945be).
func (m *Manager) newSecureSession(cfg SecureSessionConfig, establishing bool) (*Session, error) {
	if cfg.ID == datatype.UnsecuredSessionID {
		return nil, errors.New("exchange: secure session id 0")
	}
	bound, err := m.bind(cfg.Route)
	if err != nil {
		return nil, err
	}
	ch, err := channel.New(cfg.Channel)
	if err != nil {
		return nil, fmt.Errorf("exchange: %w", err)
	}
	if m.table != nil {
		if err := m.table.Hold(cfg.ID); err != nil {
			ch.Close()
			return nil, fmt.Errorf("exchange: session id %d: %w", cfg.ID, err)
		}
	}
	now := m.clock.Now()
	s := &Session{
		m:                    m,
		id:                   cfg.ID,
		peer:                 cfg.Channel.PeerSessionID,
		route:                cfg.Route,
		channel:              bound,
		secure:               ch,
		cats:                 append([]uint32(nil), cfg.CaseAuthenticatedTags...),
		attestationChallenge: append([]byte(nil), cfg.AttestationChallenge...),
		suppressPeerLoss:     cfg.SuppressPeerLoss,
		resumed:              cfg.Resumed,
		authMode:             cfg.AuthMode,
		responder:            cfg.Responder,
		fabricIndex:          cfg.FabricIndex,
		createdAt:            now,
		closing:              make(chan struct{}),
		params:               cfg.PeerParameters,
		timestamp:            now,
		activeTimestamp:      now,
		activeMono:           clock.MonotonicOf(m.clock),
		exchanges:            make(map[*Exchange]struct{}),
	}
	if establishing {
		s.establishing.Store(true)
		s.holding = !cfg.Responder
	}
	if cfg.ReportedParameters != nil {
		p := *cfg.ReportedParameters
		s.reported = &p
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		ch.Close()
		return nil, ErrSessionClosed
	}
	if _, taken := m.sessions[cfg.ID]; taken {
		m.mu.Unlock()
		ch.Close()
		return nil, fmt.Errorf("exchange: session id %d is taken", cfg.ID)
	}
	if err := m.stillBound(cfg.Route, bound); err != nil {
		m.mu.Unlock()
		ch.Close()
		return nil, err
	}
	s.position = m.registrations.Load()
	m.registrations.Add(1)
	m.sessions[cfg.ID] = s
	m.mu.Unlock()
	if !establishing {
		m.sessionEstablished(s)
	}
	return s, nil
}

// sessionEstablished runs what an established session sets off: the
// node's session table hears of it ([Config].Table), which moves the
// subscriptions of the sessions it supersedes, then the per-peer cap for a
// responder session. Mirrors matter.js SessionManager.ts:758-777 at
// 2fc8945be (#sessionEstablished: supersession first, then the eviction).
// A session that left the table meanwhile is not checked.
func (m *Manager) sessionEstablished(s *Session) {
	if m.table != nil && !s.IsClosing() {
		m.table.Established(s)
	}
	m.mu.Lock()
	var victims []*Session
	if m.sessions[s.id] == s {
		victims = m.excessPeerSessionsLocked(s)
	}
	m.mu.Unlock()
	m.evict(victims)
}

// evict closes the sessions the per-peer cap chose.
func (m *Manager) evict(victims []*Session) {
	for _, v := range victims {
		m.log.Info("matter.controller.session_evicted",
			slog.Int("session_id", int(v.id)), slog.Int("fabric_index", int(v.fabricIndex)),
			slog.Uint64("node_id", uint64(v.secure.PeerNodeID())), slog.Int("max", maxSessionsPerPeer))
		// Closed without a CloseSession: the graceful path would wait on a
		// peer the eviction typically cannot reach (SessionManager.ts:814-816
		// at 2fc8945be).
		v.Close()
	}
}

// excessPeerSessionsLocked returns the least recently used sessions of
// added's peer beyond [maxSessionsPerPeer], for the caller to close
// outside m.mu. Only established sessions the peer established claim a
// slot — a session still establishing neither counts nor is chosen, nor
// does a closing added prompt a check; added itself is never chosen, however
// many others arrive in the same moment; a session already closing still counts but is not chosen again. Mirrors
// matter.js SessionManager.ts:787-816 at 2fc8945be (#evictExcessSessionsFor
// over #establishedSessions) and :608-616 (#leastRecentlyUsedSession on
// the session's timestamp, the time of its last traffic).
func (m *Manager) excessPeerSessionsLocked(added *Session) []*Session {
	if !added.responder || added.fabricIndex == 0 || added.IsClosing() {
		return nil
	}
	peer := added.secure.PeerNodeID()
	count := 1
	var candidates []*Session
	for _, s := range m.sessions {
		if s == added || !s.responder || s.fabricIndex != added.fabricIndex || s.secure.PeerNodeID() != peer || s.establishing.Load() {
			continue
		}
		count++
		if !s.IsClosing() {
			candidates = append(candidates, s)
		}
	}
	excess := count - maxSessionsPerPeer
	if excess <= 0 {
		return nil
	}
	// Least recently used first; the earlier registered session breaks a
	// tie, as matter.js's iteration in insertion order does.
	slices.SortFunc(candidates, func(a, b *Session) int {
		if c := a.lastTimestamp().Compare(b.lastTimestamp()); c != 0 {
			return c
		}
		return cmp.Compare(a.position, b.position)
	})
	return candidates[:min(excess, len(candidates))]
}

// Session returns the secure session with local id id, nil for none.
func (m *Manager) Session(id datatype.SessionID) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

// sessionClosing tells the node's session table that s ends
// ([SessionTable].Closing).
func (m *Manager) sessionClosing(ctx context.Context, s *Session, flush bool) {
	if m.table != nil && s.secure != nil {
		m.table.Closing(ctx, s, flush)
	}
}

// forget removes s from the session tables; the id of a secure session goes
// back to the node's session table.
func (m *Manager) forget(s *Session) {
	m.mu.Lock()
	if s.secure == nil {
		m.forgetUnsecuredLocked(s)
		m.mu.Unlock()
		return
	}
	held := m.sessions[s.id] == s
	if held {
		delete(m.sessions, s.id)
	}
	m.mu.Unlock()
	if held && m.table != nil {
		m.table.Release(s.id)
	}
}

// forgetUnsecuredLocked removes the unsecured session s from the tables;
// m.mu is held. A session of the same node id that replaced s stays.
func (m *Manager) forgetUnsecuredLocked(s *Session) {
	if m.unsecured[s.nodeID] == s {
		delete(m.unsecured, s.nodeID)
	}
	if s.inbound {
		m.inboundOrder = slices.DeleteFunc(m.inboundOrder, func(o *Session) bool { return o == s })
		if s.lifetime != nil {
			s.lifetime.Stop()
		}
	}
}

// CloseSession ends a session: a secure session whose peer is not lost
// (NodeSession.ts:497-503 at 2fc8945be) first sends CloseSession
// on a fresh exchange — a StatusReport (Success, CloseSession) without an
// acknowledgement request — then is dropped. Mirrors matter.js
// ExchangeManager.ts:790-800 (#sendCloseSession) and
// SecureChannelMessenger.ts:199-204 (sendCloseSession, suppressAck). A
// failure to send is logged, never returned: the session is gone either
// way.
//
// The session is closing from the entry on, before the CloseSession goes
// out: a CASE responder session still establishing is then never
// established by its handshake ([Session.completeEstablishment]) — not
// counted for the per-peer cap, not handed over, its record not saved.
// The mark is taken under s.mu, the lock that completion checks and flips
// under. Mirrors matter.js packages/protocol/src/session/Session.ts:311
// before :319 at 2fc8945be (initiateClose: closing, then the close). Only
// the close emits the graceful close that sends CloseSession
// (NodeSession.ts:497-499 at 2fc8945be). From :318 on the establishment
// is declined (NodeSession.ts:252-254 at 2fc8945be). [Manager.Initiate]
// refuses a closed or lost session but not a closing one, so the
// CloseSession's own exchange still opens; a lost session gets no
// CloseSession at all.
//
// A connection whose peer stopped reading holds a send for as long as the
// transport allows (30 s over TCP). The close waits [farewellSendTimeout]
// for it, not past the end of ctx, and goes on without it; a ctx already
// done sends none.
func (m *Manager) CloseSession(ctx context.Context, s *Session) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.markClosing()
	s.mu.Unlock()
	m.sessionClosing(ctx, s, false)
	taken := true
	if s.secure != nil && !s.IsPeerLost() && ctx.Err() == nil {
		taken = s.bounded(ctx.Done(), func() { m.sendCloseSession(ctx, s) })
		if !taken {
			m.log.DebugContext(ctx, "matter.controller.close_session_failed", slog.Int("session_id", int(s.id)), slog.Any("err", errFarewellNotTaken))
		}
	}
	s.closeAfterFarewell(ErrSessionClosed, taken)
}

// sendCloseSession tells the peer of s that the session ends.
func (m *Manager) sendCloseSession(ctx context.Context, s *Session) {
	x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
	if err != nil {
		return
	}
	report := mrp.StatusReport{
		General:    mrp.GeneralStatusSuccess,
		ProtocolID: mrp.SecureChannelProtocolID,
		Protocol:   uint16(mrp.SecureChannelStatusCloseSession),
	}
	if err := x.Send(ctx, uint8(mrp.SCOpcodeStatusReport), report.Encode(), SendOptions{SuppressAck: true}); err != nil {
		m.log.DebugContext(ctx, "matter.controller.close_session_failed", slog.Int("session_id", int(s.id)), slog.Any("err", err))
	}
	x.Close()
}

// farewellSendTimeout bounds the hand-over of a CloseSession to a
// connection, and the wait for a send under way on it: this module's
// judgement, the value the device side's farewells have (package bridge). A
// connection whose peer reads takes the few bytes at once.
const farewellSendTimeout = 500 * time.Millisecond

// errFarewellNotTaken reports a connection that did not take a CloseSession
// within [farewellSendTimeout].
var errFarewellNotTaken = errors.New("exchange: the connection does not take the CloseSession")

// Close closes every exchange, session and attached channel without
// telling the peers, then waits, bounded by ctx, for the protocol
// handlers of inbound exchanges to return — closing their exchanges ends
// any wait on the peer, so a handler returns unless host code it calls
// blocks. Everything is released before the wait, so a ctx already done
// still closes the manager; Close then returns an error wrapping ctx's,
// as it does when a handler still runs at ctx's end (the pattern of
// internal/serverlife.Life.Close, internal/serverlife/serverlife.go:141).
// A Close that finds no goroutine left returns nil whatever its ctx.
// It is idempotent; the manager accepts no new session and starts no
// handler afterwards. It is not to be called from such a handler, which
// it waits for.
func (m *Manager) Close(ctx context.Context) error {
	m.closeAll(ctx)
	if m.running.Load() == 0 {
		// closeAll set closed under mu: no goroutine starts any more.
		return nil
	}
	idle := make(chan struct{})
	go func() {
		m.work.Wait()
		close(idle)
	}()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("exchange: close: %w", ctx.Err())
	}
}

// goWork runs fn on a goroutine [Manager.Close] waits for, unless the
// manager is closed; it reports whether fn was started.
func (m *Manager) goWork(fn func()) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.startWorkLocked(fn)
	return true
}

// startWorkLocked runs fn on a goroutine [Manager.Close] waits for; m.mu
// is held and the manager is open.
func (m *Manager) startWorkLocked(fn func()) {
	m.running.Add(1)
	m.work.Go(func() {
		defer m.running.Add(-1)
		fn()
	})
}

// closeAll marks the manager closed and closes every session and every
// attached channel, the channels bounded by ctx.
func (m *Manager) closeAll(ctx context.Context) {
	m.cancelLifetime()
	m.mu.Lock()
	m.closed = true
	all := make([]*Session, 0, len(m.sessions)+len(m.unsecured))
	for _, s := range m.sessions {
		all = append(all, s)
	}
	for _, s := range m.unsecured {
		all = append(all, s)
	}
	chans := make([]Channel, 0, len(m.channelRoutes))
	for ch := range m.channelRoutes {
		chans = append(chans, ch)
	}
	m.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
	for _, ch := range chans {
		_ = ch.Close(ctx)
	}
}

// exchangeKey is an exchange's place in the table: its session and its
// index.
type exchangeKey struct {
	s     *Session
	index uint32
}

// Initiate opens an exchange on s for protocol — matter.js
// ExchangeManager.ts:169-180 (initiateExchangeForSession): the exchange id
// is the next value of a counter that starts at random and wraps at
// 0xFFFF (ExchangeManager.ts:803-817), past the ids of the exchanges
// Initiate opened on s and that are still open (#freeExchangeIdFor,
// ExchangeManager.ts:188-198 at 2fc8945be), and the exchange is indexed apart
// from received ones.
//
// A session closed, released or lost to its peer takes no new exchange:
// Initiate returns [ErrSessionClosed] ([Session.addExchange]). A session
// merely closing still does.
func (m *Manager) Initiate(s *Session, protocol uint16, opts Options) (*Exchange, error) {
	if s.IsClosed() {
		return nil, ErrSessionClosed
	}
	m.mu.Lock()
	var id datatype.ExchangeID
	free := false
	for range 0x10000 {
		m.exchangeID++
		id = m.exchangeID
		if _, taken := m.exchanges[exchangeKey{s, uint32(id) | initiatedExchangeFlag}]; !taken {
			free = true
			break
		}
	}
	if !free {
		m.mu.Unlock()
		return nil, errors.New("exchange: no exchange id is left on the session")
	}
	x := newExchange(m, s, id, protocol, true, opts)
	m.exchanges[exchangeKey{s, x.index}] = x
	m.mu.Unlock()
	// In the table first, then on the session: a close between the two
	// either aborts x (it is on the session, abort removes it from the
	// table) or refuses it here.
	if !s.addExchange(x) {
		m.unregister(x)
		return nil, ErrSessionClosed
	}
	m.cleanupSessionExchanges(s)
	return x, nil
}

// unregister drops x, which never reached its session, from the table.
func (m *Manager) unregister(x *Exchange) {
	m.mu.Lock()
	if key := (exchangeKey{x.session, x.index}); m.exchanges[key] == x {
		delete(m.exchanges, key)
	}
	m.mu.Unlock()
}

// removeExchange drops x from the table if the index still maps to it.
func (m *Manager) removeExchange(x *Exchange) {
	m.unregister(x)
	x.session.deleteExchange(x)
	x.session.closeIfDeferred()
}

// cleanupSessionExchanges closes the least recently active exchange of s
// once it has more than [MaxConcurrentExchangesPerSession] open ones —
// matter.js ExchangeManager.ts:587-605 at 2fc8945be. An exchange evicted
// already counts no more and is not picked again, and one the peer opened
// ends at once ([Exchange.evict]), so the bound holds whoever opened them:
// notes/parity/by_design.md BD-Matter-Controller-PeerOpenedExchangesBounded.
func (m *Manager) cleanupSessionExchanges(s *Session) {
	if s.secure == nil {
		return
	}
	var lru *Exchange
	for lru == nil {
		open := 0
		var last time.Time
		for _, x := range s.liveExchanges() {
			active, counts := x.holdsPlace()
			if !counts {
				continue
			}
			open++
			if lru == nil || active.Before(last) {
				lru, last = x, active
			}
		}
		if open <= MaxConcurrentExchangesPerSession {
			return
		}
		if !lru.takePlace() {
			lru = nil // another message evicted it meanwhile
		}
	}
	m.log.Debug("matter.controller.exchange_evicted", slog.Int("session_id", int(s.id)), slog.Int("exchange_id", int(lru.id)))
	// On a goroutine of the manager: the caller is the receive path or an
	// Initiate. A closed manager closed the session's exchanges already.
	m.goWork(lru.evict)
}

// HandleMessage processes one message received on the route src — the
// UDP route of a datagram, the route of an attached channel
// ([Manager.HandleChannelMessage]), the BLE route of a BTP manager.
// Mirrors matter.js ExchangeManager.ts:282-533 at 2fc8945be for unicast messages: a
// message for an unknown session is dropped, the counter goes through
// the session's reception window (a duplicate still reaches its
// exchange, which acknowledges it), every decoded message marks the peer
// active, and a message no exchange of ours accepts is acknowledged when
// it asks for it and dropped otherwise.
//
// The caller hands over the messages of one session one after the other, in
// the order they arrived — transport/udp ServeOrdered with
// message.SessionOrderKey does, the unsecured session of a handshake
// included. A message that overtakes the acknowledgement before it is
// dropped, and its retransmissions are duplicates, acknowledged and not
// delivered: the exchange then waits until its timeout.
func (m *Manager) HandleMessage(buf []byte, src route.Route) {
	hdr, hl, err := message.UnmarshalHeader(buf)
	if err != nil {
		m.log.Debug("matter.controller.drop", slog.String("reason", "header"), slog.Any("err", err))
		return
	}
	if hdr.SessionType != message.SessionUnicast || hdr.Privacy {
		// No group sessions; a unicast message with the privacy flag is
		// invalid (matter.js hasPrivacyEnhancements, MessageCodec.ts:252-255).
		m.log.Debug("matter.controller.drop", slog.String("reason", "session type"))
		return
	}
	body := append([]byte(nil), buf[hl:]...)
	if !m.receive(&hdr, body, src) {
		return
	}
	// The inbound unsecured session this initiating message found was
	// released before an exchange took the message: the message is
	// received again, on a new session. In matter.js the lookup and the
	// exchange admission run without an await between them, so the
	// message lands on the session before its release or finds no
	// session and creates one (ExchangeManager.ts:307-327 and :472-483 at
	// 2fc8945be); Go's handlers run on goroutines of their own, and the
	// release can come in between. Once only: the new session is looked
	// up after the release took the old one out of the table.
	m.log.Debug("matter.controller.unsecured_session_released", slog.Uint64("node_id", hdr.SourceNodeID))
	m.receive(&hdr, body, src)
}

// receive opens the session of a received message and delivers it; it
// reports true when the message is to be received again because it found
// an inbound unsecured session released before an exchange took it — only
// a message that names no destination node id, an initiating one
// (ExchangeManager.ts:313-327 at 2fc8945be: a response without its session
// is dropped).
func (m *Manager) receive(hdr *message.Header, body []byte, src route.Route) (again bool) {
	s, duplicate, inbound, ok := m.openSession(hdr, &body, src)
	if !ok {
		return false
	}
	if inbound {
		// An unsecured session created for this message does not outlive
		// it unless a handler took an exchange on it (ExchangeManager.ts:244-256
		// at 2fc8945be).
		defer m.releaseInbound(s)
	}
	counter := hdr.MessageCounter
	if s.holdWhileEstablishing(duplicate, func() { m.deliver(s, counter, body, duplicate, src) }) {
		return false
	}
	released := m.deliver(s, counter, body, duplicate, src)
	return released && hdr.SessionID == datatype.UnsecuredSessionID && hdr.DestSize != message.DestNodeID
}

// deliver routes the decoded body of a message received on s; released
// is [Manager.route]'s.
func (m *Manager) deliver(s *Session, counter datatype.MessageCounter, body []byte, duplicate bool, src route.Route) (released bool) {
	proto, pl, err := message.UnmarshalProtocolHeader(body)
	if err != nil {
		m.log.Debug("matter.controller.drop", slog.String("reason", "protocol header"), slog.Any("err", err))
		return false
	}
	// Every decoded message proves the peer active, a duplicate too
	// (ExchangeManager.ts:361-363).
	s.notifyActivity(true)
	s.received.Emit(m.log, "matter.controller.exchange.observer_panic", "received", struct{}{})
	msg := &Message{
		Counter:     counter,
		ProtocolID:  proto.ProtocolID,
		vendorID:    proto.VendorID,
		Opcode:      proto.Opcode,
		ExchangeID:  proto.ExchangeID,
		Initiator:   proto.Initiator,
		RequiresAck: proto.NeedsAck,
		HasAck:      proto.HasAck,
		AckCounter:  proto.AckCounter,
		Payload:     body[pl:],
	}
	// A message asking for an acknowledgement on a session without MRP is
	// treated as not asking (MessageExchange.ts:492-496).
	if msg.RequiresAck && !s.UsesMRP() {
		msg.RequiresAck = false
	}
	return m.route(s, msg, duplicate, src)
}

// openSession resolves the session of a received message and decrypts
// it. ok is false when the message is dropped; inbound is true when the
// session was created for this message.
func (m *Manager) openSession(hdr *message.Header, body *[]byte, src route.Route) (s *Session, duplicate, inbound, ok bool) {
	if hdr.SessionID == datatype.UnsecuredSessionID {
		// A response names our ephemeral node id as destination; a
		// request names the peer's as source (ExchangeManager.ts:305-311
		// at 2fc8945be).
		var initiator datatype.NodeID
		hasDest := hdr.DestSize == message.DestNodeID
		switch {
		case hasDest:
			initiator = datatype.NodeID(hdr.DestNodeID)
		case hdr.HasSourceNodeID:
			initiator = datatype.NodeID(hdr.SourceNodeID)
		}
		m.mu.Lock()
		s = m.unsecured[initiator]
		m.mu.Unlock()
		if s != nil && m.afterUnsecuredLookup != nil {
			m.afterUnsecuredLookup(s)
		}
		if s == nil {
			if hasDest {
				// The handshake it answers is over and its session gone
				// (ExchangeManager.ts:313-323 at 2fc8945be).
				m.log.Debug("matter.controller.drop", slog.String("reason", "unsecured response for unknown session"))
				return nil, false, false, false
			}
			if s = m.newInboundSession(hdr, src); s == nil {
				return nil, false, false, false
			}
			inbound = true
		}
		return s, !s.window.Accept(hdr.MessageCounter), inbound, true
	}
	if s = m.Session(hdr.SessionID); s == nil {
		m.log.Debug("matter.controller.drop", slog.String("reason", "unknown session"), slog.Int("session_id", int(hdr.SessionID)))
		return nil, false, false, false
	}
	if s.holdFull() {
		// Before the decryption, so the message's counter is not recorded
		// and its retransmission is not taken for a duplicate.
		m.log.Debug("matter.controller.drop", slog.String("reason", "session establishing, hold full"), slog.Int("session_id", int(s.id)))
		return nil, false, false, false
	}
	plain, dup, err := s.secure.Decrypt(hdr, *body)
	if err != nil {
		m.log.Debug("matter.controller.drop", slog.String("reason", "decrypt"), slog.Any("err", err))
		return nil, false, false, false
	}
	*body = plain
	return s, dup, false, true
}

// newInboundSession creates the unsecured session of a peer's initiating
// message, keyed by the peer's source node id — matter.js
// ExchangeManager.ts:307-311, :324-327 at 2fc8945be
// (createUnsecuredSession with the initiator's node id). A request without a source node id is dropped: the session
// could not be told apart from another peer's.
func (m *Manager) newInboundSession(hdr *message.Header, src route.Route) *Session {
	if !hdr.HasSourceNodeID {
		m.log.Debug("matter.controller.drop", slog.String("reason", "unsecured request without source node id"))
		return nil
	}
	ch, err := m.bind(src)
	if err != nil {
		m.log.Debug("matter.controller.drop", slog.String("reason", "route"), slog.Any("err", err))
		return nil
	}
	s := &Session{
		m:         m,
		route:     src,
		channel:   ch,
		nodeID:    datatype.NodeID(hdr.SourceNodeID),
		inbound:   true,
		window:    mrp.NewWindow(),
		params:    PeerParameters(nil),
		exchanges: make(map[*Exchange]struct{}),
		closing:   make(chan struct{}),
	}
	s.timestamp = m.clock.Now()
	s.createdAt = s.timestamp
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	if _, taken := m.unsecured[s.nodeID]; taken {
		m.mu.Unlock()
		return nil
	}
	if err := m.stillBound(src, ch); err != nil {
		m.mu.Unlock()
		m.log.Debug("matter.controller.drop", slog.String("reason", "route"), slog.Any("err", err))
		return nil
	}
	var evicted *Session
	if len(m.inboundOrder) >= maxInboundUnsecuredSessions {
		evicted = m.inboundOrder[0]
		m.inboundOrder = slices.Delete(m.inboundOrder, 0, 1)
	}
	m.unsecured[s.nodeID] = s
	m.inboundOrder = append(m.inboundOrder, s)
	s.lifetime = m.clock.AfterFunc(inboundUnsecuredLifetime, s.Close)
	m.mu.Unlock()
	if evicted != nil {
		m.log.Warn("matter.controller.unsecured_session_evicted", slog.Uint64("node_id", uint64(evicted.nodeID)),
			slog.String("reason", "too many sessions opened by unauthenticated peers"))
		evicted.Close()
	}
	return s
}

// The bounds on what peers that have not authenticated can make the
// controller hold — the sessions their initiating messages open, the
// messages sent on those that wait for an acknowledgement, and how long
// such a session lives. This module's own rule (the controller takes the
// device side's policy). Of the references, connectedhomeip bounds the
// sessions: a pool of 4 unauthenticated sessions
// (CHIP_CONFIG_UNAUTHENTICATED_CONNECTION_POOL_SIZE,
// src/lib/core/CHIPConfig.h:768-777 at 043d5633) whose least recently
// used entry makes room for a new one where its pools are static
// (src/transport/UnauthenticatedSessionTable.h:341-355); matter.js ends
// the unsecured session of an inbound message that no protocol handler
// adopts (packages/protocol/src/protocol/ExchangeManager.ts:244-256 at
// 2fc8945be). Each bound evicts the oldest entry and never touches a
// secure session or an unsecured session this node opened.
const (
	// maxInboundUnsecuredSessions is how many inbound unsecured sessions
	// are held; the next one closes the oldest. The number is the device
	// side's bound on per-source state of unauthenticated traffic
	// (bridge/securechannel.go:756, maxUnsecuredWindows). A flood that
	// fills it within one handshake's round trips closes that handshake;
	// one that fills it more slowly costs a legitimate peer nothing.
	maxInboundUnsecuredSessions = 256
	// inboundUnsecuredAckWaitLimit is how many messages on inbound
	// unsecured sessions wait for their acknowledgement; the next one ends
	// the oldest wait — the message went out, it loses its retransmissions
	// and nothing else, and its send returns as if acknowledged. The
	// number and the rule are the device side's unsecured retransmit
	// table (bridge/outbound_reliable.go:548, unsecuredEntryLimit). A
	// flood that ends a legitimate handshake's wait costs it a lost
	// datagram's retransmission only.
	inboundUnsecuredAckWaitLimit = 16
	// inboundUnsecuredLifetime is how long an inbound unsecured session
	// lives, whatever its handshake waits for: the device side's lifetime
	// of a message on the unsecured session (bridge/outbound_reliable.go:565,
	// unsecuredEntryLifetime, matter.js's PASE_PAIRING_TIMEOUT at
	// PaseServer.ts:35 as cited there).
	inboundUnsecuredLifetime = 60 * time.Second
	// maxInboundUnsecuredHandshakes is how many exchanges a Sigma1 opened
	// an inbound unsecured session holds at once; a further Sigma1 on a
	// new exchange starts no handler while they are open — it is answered
	// Busy ([Manager.answerBusy]) — so the session bound bounds the CASE
	// handlers too. One, because a session carries one handshake: the CASE
	// responder closes the session when its handshake ends
	// (client/handshake/server.go:274, CaseServer.ts:97-101). An ICD
	// Check-In's exchange, which ends with its message, and a refused
	// PBKDFParamRequest's, whose answer's wait inboundUnsecuredAckWaitLimit
	// bounds, are not counted. The rule is the device side's for a second PASE
	// handshake while one is in progress (bridge/securechannel.go:702-709,
	// matter.js PaseServer.ts:82-92 as cited there): the running attempt is
	// kept. A device whose Sigma1 opens a second exchange on its source's
	// session, while its earlier handshake still runs, is answered Busy with
	// the time to wait; its retry after that handshake ended (its session lives
	// inboundUnsecuredLifetime at most) is served.
	maxInboundUnsecuredHandshakes = 1
)

// ackWait is a message on an inbound unsecured session that waits for its
// acknowledgement.
type ackWait struct {
	x *Exchange
	p *pending
}

// holdAckWait counts p, sent on x, against [inboundUnsecuredAckWaitLimit]
// while its send waits for the acknowledgement, ending the oldest wait at
// the limit; the returned func releases the place. A message on any other
// session is not counted.
func (m *Manager) holdAckWait(x *Exchange, p *pending) (release func()) {
	if x.session.secure != nil || !x.session.inbound {
		return func() {}
	}
	m.mu.Lock()
	m.ackWaits = append(m.ackWaits, ackWait{x: x, p: p})
	var evicted []ackWait
	if over := len(m.ackWaits) - inboundUnsecuredAckWaitLimit; over > 0 {
		evicted = slices.Clone(m.ackWaits[:over])
		m.ackWaits = slices.Delete(m.ackWaits, 0, over)
	}
	m.mu.Unlock()
	for _, e := range evicted {
		m.log.Warn("matter.controller.unsecured_ack_wait_evicted", slog.Uint64("node_id", uint64(e.x.session.nodeID)), slog.Int("exchange_id", int(e.x.id)),
			slog.String("reason", "too many messages to unauthenticated peers wait for an acknowledgement"))
		e.x.dropPending(e.p)
	}
	return func() {
		m.mu.Lock()
		m.ackWaits = slices.DeleteFunc(m.ackWaits, func(e ackWait) bool { return e.p == p })
		m.mu.Unlock()
	}
}

// releaseInbound closes an inbound session no exchange holds. The test,
// the mark that makes the session refuse exchanges and the removal from
// the table are one step under m.mu and s.mu — s.mu being the lock an
// exchange is admitted under ([Session.addExchange]) — and the close
// comes after: a message either took its exchange on the session before,
// and the session stays, or finds no session, or found it before the
// release and is received again on a new one ([Manager.receive]). Mirrors
// matter.js packages/protocol/src/protocol/ExchangeManager.ts:249-254 at
// 2fc8945be (#onMessage: the test, detachChannel, initiateClose, with no
// await before the table entry is gone; UnsecuredSession.ts:94-97
// detachChannel deletes the entry first). matter.js releases only from the
// message that created the session, or from the PASE/CASE handler that
// adopted it (PaseServer.ts:114-115, CaseServer.ts:99-100 at 2fc8945be);
// Go after every handler on an inbound session too, since a handler runs on
// a goroutine of its own.
func (m *Manager) releaseInbound(s *Session) {
	m.mu.Lock()
	s.mu.Lock()
	release := !s.closed && !s.released && len(s.exchanges) == 0
	if release {
		s.released = true
		m.forgetUnsecuredLocked(s)
	}
	s.mu.Unlock()
	m.mu.Unlock()
	if release {
		s.Close()
	}
}

// route hands msg to the exchange it belongs to — its index sets the
// exchanges we initiated apart (ExchangeManager.ts:397-400 at 2fc8945be) —
// or treats it as unsolicited. released reports that msg would open an
// exchange on an inbound unsecured session released meanwhile
// ([Manager.releaseInbound]) and was not taken.
func (m *Manager) route(s *Session, msg *Message, duplicate bool, src route.Route) (released bool) {
	if m.observing() {
		m.emitMessage(m.inboundEvent(s, msg, duplicate))
	}
	idx := uint32(msg.ExchangeID)
	if !msg.Initiator {
		idx |= initiatedExchangeFlag
	}
	m.mu.Lock()
	x := m.exchanges[exchangeKey{s, idx}]
	m.mu.Unlock()
	if x != nil {
		if x.considerClosed() && !msg.isStandaloneAck() {
			// ExchangeManager.ts:416-427 at 2fc8945be: acknowledge, then close.
			x.sendStandaloneAckFor(msg)
			x.Close()
			return false
		}
		x.onMessageReceived(msg, duplicate)
		return false
	}
	// A new exchange on a closing session is declined
	// (ExchangeManager.ts:435-438 at 2fc8945be) — but for an inbound
	// unsecured session released since the lookup: matter.js takes that
	// one out of its table before it closes, so the message would have
	// found none (ExchangeManager.ts:249-254, UnsecuredSession.ts:94-97).
	if s.IsClosing() {
		if s.isReleased() {
			return true
		}
		m.log.Debug("matter.controller.drop", slog.String("reason", "session closing"), slog.Int("session_id", int(s.id)))
		return false
	}
	// A Secure Channel message that opens an exchange on a secure session
	// goes to the Secure Channel handler (ExchangeManager.ts:440-488); an
	// unsolicited standalone ack opens nothing (:462-470).
	if s.secure != nil && msg.of(mrp.SecureChannelProtocolID) && msg.Initiator && !duplicate {
		if msg.isStandaloneAck() && !msg.RequiresAck {
			m.log.Debug("matter.controller.drop", slog.String("reason", "unsolicited standalone ack"), slog.Int("session_id", int(s.id)))
			return false
		}
		x := m.accept(s, msg)
		if x == nil {
			// The session closed since the check above.
			return false
		}
		s.adoptSource(src)
		x.onMessageReceived(msg, false)
		m.handleSecureChannel(x, msg)
		return false
	}
	// A handler takes the first message of an exchange the peer opens
	// (ExchangeManager.ts:440-488): on an unsecured session a Sigma1 or a
	// PBKDFParamRequest, on a secure session any other protocol's message.
	if msg.Initiator && !duplicate {
		if h := m.handlerFor(s, msg); h != nil {
			if s.secure != nil {
				s.adoptSource(src)
			}
			return m.dispatch(s, msg, h)
		}
	}
	// Anything else is acknowledged when it asks for it
	// (ExchangeManager.ts:490-500) and dropped otherwise (:501-531).
	if msg.RequiresAck {
		m.sendAck(s, msg, 0)
	}
	m.log.Debug("matter.controller.unsolicited",
		slog.Int("session_id", int(s.id)), slog.Int("exchange_id", int(msg.ExchangeID)),
		slog.Int("protocol_id", int(msg.ProtocolID)), slog.Int("opcode", int(msg.Opcode)), slog.Bool("duplicate", duplicate))
	return false
}

// handlerFor is the handler of the exchange msg opens on s, nil for
// none: on an unsecured session the installed Secure Channel handler for
// a Sigma1 (SecureChannelProtocol.ts:132-134), the built-in refusal for
// a PBKDFParamRequest (:121-129) and the Check-In receiver for an ICD
// Check-In (:135-137); on a secure session the installed
// handler of any protocol but the Secure Channel, whose secure-session
// handler is built in.
//
// An unsecured session this node opened takes none of the three: only a
// session a peer's initiating message opened ([Session.IsInbound]) does.
// A Sigma1, PBKDFParamRequest or Check-In naming the ephemeral node id of
// a handshake this node runs is acknowledged and dropped — no legitimate
// peer opens an exchange there, and such a session is outside every
// bound of the inbound sessions. The module's own rule, ahead of
// matter.js, which looks the session up by the node id alone.
func (m *Manager) handlerFor(s *Session, msg *Message) ProtocolHandler {
	if msg.of(mrp.SecureChannelProtocolID) {
		if s.secure != nil || !s.inbound {
			return nil
		}
		switch mrp.SCOpcode(msg.Opcode) {
		case mrp.SCOpcodeSigma1:
			return m.handler(mrp.SecureChannelProtocolID)
		case mrp.SCOpcodePBKDFParamRequest:
			return m.refusePASE
		case mrp.SCOpcodeIcdCheckIn:
			m.mu.Lock()
			set := m.checkIn != nil
			m.mu.Unlock()
			if set {
				return m.receiveCheckIn
			}
		default:
		}
		return nil
	}
	if s.secure == nil || msg.vendorID != 0 {
		return nil
	}
	return m.handler(msg.ProtocolID)
}

// dispatch opens the exchange msg starts, lets it take msg — owing the
// acknowledgement — and runs h on a goroutine of its own
// (ExchangeManager.ts:472-486 at 2fc8945be: fromInitialMessage,
// #addExchange, onMessageReceived, then onNewExchange). Once h returns the
// exchange is closed, and an inbound unsecured session no exchange holds
// any longer is released ([Manager.releaseInbound], :244-256). The handler
// runs on a goroutine of the manager, which [Manager.Close] waits for;
// a manager closed meanwhile starts no handler and closes the exchange.
// released is [Manager.route]'s: the session was released since route's
// check.
func (m *Manager) dispatch(s *Session, msg *Message, h ProtocolHandler) (released bool) {
	x := m.accept(s, msg)
	if x == nil && s.refusesExchanges() {
		// The session closed or was released since route's check:
		// nothing to answer on.
		return s.isReleased()
	}
	var running *Exchange
	if x == nil {
		// An inbound unsecured session holds its one handshake
		// ([maxInboundUnsecuredHandshakes]). One whose handler is done
		// with its exchange no longer runs: its place goes to this
		// Sigma1, as connectedhomeip counts only a handshake in progress
		// as busy (src/protocols/secure_channel/CASEServer.cpp:85 at
		// 043d5633, a finished one is back in kInitialized). chip's
		// watchdog (CASEServer.cpp:92-93) has no counterpart here: the module runs no
		// background work helper a handshake could be stuck on.
		if running = s.heldHandshake(); running != nil && running.ended() && s.releaseHandshakeOf(running) {
			x = m.accept(s, msg)
		}
	}
	if x == nil && s.refusesExchanges() {
		return s.isReleased()
	}
	if x == nil {
		// The running handshake continues; this Sigma1 is answered Busy
		// with a minimum wait time ([Manager.answerBusy]).
		m.log.Warn("matter.controller.unsecured_handshake_refused", slog.Uint64("node_id", uint64(s.nodeID)), slog.Int("exchange_id", int(msg.ExchangeID)),
			slog.String("reason", "the session of an unauthenticated peer holds a handshake already"))
		return m.answerBusy(s, msg, running)
	}
	x.onMessageReceived(msg, false)
	x.takeFirst(msg)
	if !m.goWork(func() {
		// The listener's recover does not reach this goroutine: a panic of the
		// handler ends its exchange as a return does.
		observe.Contain(m.log, "matter.controller.exchange.handler_panic", "handle_message", func() { h(x, msg) })
		x.Close()
		if s.inbound {
			<-x.Done()
			m.releaseInbound(s)
		}
	}) {
		x.Close()
	}
	return false
}

// busyDefaultWait is the minimum wait time of a Busy answer while the
// running handshake has not sent its Sigma2 — connectedhomeip's
// (src/protocols/secure_channel/CASEServer.cpp:116-120 at 043d5633).
const busyDefaultWait = 5000 * time.Millisecond

// busyWait is the minimum wait time a Sigma1 refused for running is told:
// while running has sent its Sigma2 and waits for Sigma3, the time it
// waits; else [busyDefaultWait]. Sent as 16-bit milliseconds, a wait at or
// above the maximum as the maximum. Mirrors connectedhomeip
// src/protocols/secure_channel/CASEServer.cpp:99-121 at 043d5633, where the
// wait in kSentSigma2 is the responder's Sigma2 response timeout
// (CASESession.cpp:2779-2783) and the cast to Milliseconds16 is clamped
// (CASEServer.cpp:105-114).
func busyWait(running *Exchange) uint16 {
	wait := busyDefaultWait
	if running != nil {
		running.mu.Lock()
		if mrp.SCOpcode(running.sentOpcode) == mrp.SCOpcodeSigma2 && running.waitTimeout > 0 {
			wait = running.waitTimeout
		}
		running.mu.Unlock()
	}
	if ms := wait.Milliseconds(); ms < math.MaxUint16 {
		return uint16(ms) //nolint:gosec // below MaxUint16, checked
	}
	return math.MaxUint16
}

// answerBusy answers msg, a Sigma1 on s refused for the handshake running
// holds, with a StatusReport Busy whose protocol data is the minimum wait
// time ([busyWait]), on an exchange of its own that the handshake bound does
// not count; the running handshake continues. The report asks for no
// acknowledgement (Core §4.11.1.5; matter.js sends its Busy so,
// packages/protocol/src/securechannel/SecureChannelMessenger.ts:186-197 at
// 2fc8945be): one that is lost is answered by the initiator's next Sigma1.
// connectedhomeip answers a Sigma1 that meets a running handshake so
// (src/protocols/secure_channel/CASEServer.cpp:85-121,
// CASEServer.cpp:225-237 at 043d5633); matter.js's CASE server has no
// such bound (packages/protocol/src/session/case/CaseServer.ts:62-65 at
// 2fc8945be). released is [Manager.route]'s: the session was released
// meanwhile.
func (m *Manager) answerBusy(s *Session, msg *Message, running *Exchange) (released bool) {
	x := m.acceptAs(s, msg, false)
	if x == nil {
		return s.isReleased()
	}
	x.onMessageReceived(msg, false)
	x.takeFirst(msg)
	wait := busyWait(running)
	x.mu.Lock()
	x.busyWait = wait
	x.mu.Unlock()
	// Run as dispatch runs a handler: the exchange closes after it, and
	// the session with it when nothing else holds it.
	var h ProtocolHandler = m.sendBusy
	if !m.goWork(func() {
		h(x, msg)
		x.Close()
		<-x.Done()
		m.releaseInbound(s)
	}) {
		x.Close()
	}
	return false
}

// sendBusy sends the Busy StatusReport of [Manager.answerBusy] on x, the
// refused Sigma1's exchange, with the minimum wait time answerBusy set.
func (m *Manager) sendBusy(x *Exchange, _ *Message) {
	x.mu.Lock()
	wait := x.busyWait
	x.mu.Unlock()
	var data [2]byte
	binary.LittleEndian.PutUint16(data[:], wait)
	report := mrp.StatusReport{General: mrp.GeneralStatusBusy, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(mrp.SecureChannelStatusBusy), Data: data[:]}
	if err := x.Send(context.Background(), uint8(mrp.SCOpcodeStatusReport), report.Encode(), SendOptions{SuppressAck: true}); err != nil {
		m.log.Debug("matter.controller.busy_answer_failed", slog.Int("exchange_id", int(x.id)), slog.Any("err", err))
	}
}

// refusePASE answers a PBKDFParamRequest with a StatusReport
// InvalidParam: the controller runs no PASE server. Mirrors matter.js
// SecureChannelProtocol.ts:121-129 (sendError, a reliable StatusReport with
// general code Failure, SecureChannelMessenger.ts:170-172 at 2fc8945be),
// then the exchange closes.
func (m *Manager) refusePASE(x *Exchange, _ *Message) {
	report := mrp.StatusReport{General: mrp.GeneralStatusFailure, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(mrp.SecureChannelStatusInvalidParam)}
	if err := x.Send(context.Background(), uint8(mrp.SCOpcodeStatusReport), report.Encode(), SendOptions{}); err != nil {
		m.log.Debug("matter.controller.pase_refusal_failed", slog.Int("exchange_id", int(x.id)), slog.Any("err", err))
	}
}

// sendAck sends a standalone ack for msg on s, outside any exchange.
// dest is the destination node id of an unsecured ack, 0 for none.
func (m *Manager) sendAck(s *Session, msg *Message, dest uint64) {
	proto := message.ProtocolHeader{
		Initiator:  !msg.Initiator,
		Opcode:     uint8(mrp.StandaloneAckOpcode),
		ExchangeID: msg.ExchangeID,
		ProtocolID: mrp.SecureChannelProtocolID,
		HasAck:     true,
		AckCounter: msg.Counter,
	}
	datagram, counter, err := m.seal(s, proto, nil, dest)
	if err != nil {
		return
	}
	_ = m.send(s, s.Route(), datagram)
	if m.observing() {
		m.emitMessage(m.messageEvent(s, true, proto, counter, nil))
	}
}

// seal frames one message on s: on the unsecured session with the global
// counter and our ephemeral node id as source (or dest as destination),
// on a secure session encrypted under the peer's session id. It returns
// the datagram and the message counter.
func (m *Manager) seal(s *Session, proto message.ProtocolHeader, payload []byte, dest uint64) (datagram []byte, counter datatype.MessageCounter, err error) {
	plain, err := proto.MarshalPayload()
	if err != nil {
		return nil, 0, err
	}
	plain = append(plain, payload...)
	if s.secure == nil {
		hdr := message.Header{MessageCounter: m.counter.Next()}
		switch {
		case dest != 0:
			hdr.DestSize, hdr.DestNodeID = message.DestNodeID, dest
		case s.inbound:
			// Our messages on a session the peer opened name the peer's
			// ephemeral node id as destination (fromInitialMessage,
			// MessageExchange.ts:225-243).
			hdr.DestSize, hdr.DestNodeID = message.DestNodeID, uint64(s.nodeID)
		case s.nodeID != 0:
			hdr.HasSourceNodeID, hdr.SourceNodeID = true, uint64(s.nodeID)
		}
		hdrBytes, err := hdr.MarshalPacket()
		if err != nil {
			return nil, 0, err
		}
		return append(hdrBytes, plain...), hdr.MessageCounter, nil
	}
	hdr := message.Header{SessionID: s.peer}
	sealed, err := s.secure.Encrypt(&hdr, plain)
	if s.secure.RolloverDue() {
		m.endSessionAtRollover(s)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrSessionClosed, err)
	}
	hdrBytes, err := hdr.MarshalPacket()
	if err != nil {
		return nil, 0, err
	}
	return append(hdrBytes, sealed...), hdr.MessageCounter, nil
}

// endSessionAtRollover ends the secure session s whose outbound counter
// nears exhaustion ([channel.Session.RolloverDue]): the session turns
// closing at once, so it takes no new exchange and the next interaction
// establishes a new one; the exchanges in flight, the one whose send
// consumed the counter included, end normally; when the last has ended
// the peer is told with a CloseSession while the keys still seal, and the
// session closes ([Session.closeIfDeferred]). Mirrors matter.js
// packages/protocol/src/session/NodeSession.ts:476-490
// (#scheduleRolloverClose → initiateClose) with :445-454 and :462-469 at
// 2fc8945be: the close is deferred while exchanges are active, and no
// timer bounds the wait — an exchange ends by its own MRP retransmission
// limit, its receive timeout or its caller's context. The device side is
// bridge/reply.go endSessionAtRollover.
func (m *Manager) endSessionAtRollover(s *Session) {
	if !s.deferClose() {
		return
	}
	m.log.Info("matter.controller.session.rollover_close", slog.Int("session_id", int(s.id)))
	s.closeIfDeferred()
}

// closeGracefully sends s a CloseSession and closes it on a goroutine of
// the manager ([Manager.CloseSession]), after what the node owes on it went
// out ([SessionTable].Closing with flush); a closed manager closed the
// session already. Mirrors matter.js
// packages/protocol/src/session/NodeSession.ts:483-488 at 2fc8945be, where
// the session's subscriptions close with a flush before it does.
func (m *Manager) closeGracefully(s *Session) {
	if !m.goWork(func() {
		m.sessionClosing(m.lifetime, s, true)
		m.CloseSession(m.lifetime, s)
	}) {
		s.Close()
	}
}

// reportPeerLost calls the PeerLost hook once for a secure session that
// became lost ([Session.HandlePeerLoss]).
func (m *Manager) reportPeerLost(s *Session, cause error) {
	if m.peerLost == nil || s.secure == nil {
		return
	}
	m.peerLost(s, cause)
}

// exchangePeerLost is the peer loss an exchange observed. Mirrors matter.js
// ExchangeManager.ts:622-657 at 2fc8945be (#messageExchangeContextFor,
// peerLost): ignored off a secure session; a session without a peer
// address (PASE, or no node id) alone is lost, sparing the exchange;
// otherwise every session of the peer registered before the exchange was
// created is (registeredBefore, the registration count the exchange took
// at its creation, :623, :650): a session registered since is kept.
func (m *Manager) exchangePeerLost(x *Exchange, cause error) {
	s := x.session
	if s.secure == nil {
		return
	}
	if s.fabricIndex == 0 || s.PeerNodeID() == 0 {
		s.handlePeerLoss(cause, x)
		return
	}
	m.handlePeerLoss(PeerAddress{FabricIndex: s.fabricIndex, NodeID: s.PeerNodeID()}, cause, x.registeredBefore, x)
}

// PeerAddress names a peer on one of our fabrics: our fabric index and
// the peer's operational node id — matter.js PeerAddress
// (packages/protocol/src/peer/PeerAddress.ts), the key of
// SessionManager.findResumptionRecordByAddress (SessionManager.ts:988-994,
// called at CaseClient.ts:128, at 2fc8945be). The handshake and peer
// packages use this type.
type PeerAddress struct {
	FabricIndex datatype.FabricIndex
	NodeID      datatype.NodeID
}

// SessionsFor returns the open secure sessions with peer, in the order
// they registered — matter.js SessionManager.sessionsFor over the
// registered sessions (SessionManager.ts:710-713 at 2fc8945be). A CASE
// responder session still establishing is one of them, as in matter.js;
// a CASE initiator session still establishing is not
// (BD-Matter-CASEClient-SessionBeforeSigma3, [Manager.newSecureSession]).
func (m *Manager) SessionsFor(peer PeerAddress) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if s.establishing.Load() && !s.responder {
			continue
		}
		if s.fabricIndex == peer.FabricIndex && s.secure.PeerNodeID() == peer.NodeID && peer.FabricIndex != 0 {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b *Session) int { return cmp.Compare(a.position, b.position) })
	return out
}

// HandlePeerLossBefore gives up every secure session with peer that
// registered before keep — each as [Session.HandlePeerLoss] does; keep and
// every session registered after it are kept, whatever their creation
// times. A nil keep, or a session that never registered with m, keeps
// none: every session registered at the call is given up. A session that
// registers while the call runs is kept. Mirrors matter.js
// SessionManager.ts:730-743 at 2fc8945be (handlePeerShutdown: registeredBefore
// = keep's registration position, else the registration count now),
// :750-756 (handlePeerLoss: the count now by default) and :820-846
// (#handlePeerLoss: a session not registered before the cutoff is kept).
func (m *Manager) HandlePeerLossBefore(peer PeerAddress, cause error, keep *Session) {
	before := m.registrations.Load()
	if keep != nil && keep.m == m && keep.secure != nil {
		before = keep.position
	}
	m.handlePeerLoss(peer, cause, before, nil)
}

// SessionsRegisteredSince returns what [Manager.HandlePeerLossBefore] given
// session leaves open: session, unless it closed, and the peer's secure
// sessions that came after it, in the order they registered. A session m
// does not know has none. Mirrors matter.js
// packages/protocol/src/session/SessionManager.ts:420-432 at 2fc8945be
// (sessionsRegisteredSince: positionOf, else []; sessionsFor filtered by
// isRegisteredBefore).
func (m *Manager) SessionsRegisteredSince(session *Session) []*Session {
	if session == nil || session.m != m || session.secure == nil {
		return nil
	}
	peer := PeerAddress{FabricIndex: session.fabricIndex, NodeID: session.secure.PeerNodeID()}
	var out []*Session
	for _, s := range m.SessionsFor(peer) {
		if s.position >= session.position {
			out = append(out, s)
		}
	}
	return out
}

// handlePeerLoss gives up the sessions with peer registered before
// registeredBefore; current is the exchange that observed the loss,
// spared until it ends.
func (m *Manager) handlePeerLoss(peer PeerAddress, cause error, registeredBefore uint64, current *Exchange) {
	for _, s := range m.SessionsFor(peer) {
		if s.position >= registeredBefore {
			continue
		}
		s.handlePeerLoss(cause, current)
	}
}

// accept registers the exchange the peer opened with msg — matter.js
// MessageExchange.fromInitialMessage and #addExchange
// (ExchangeManager.ts:472-483, :560-575 at 2fc8945be). A Sigma1 on an inbound
// unsecured session that holds [maxInboundUnsecuredHandshakes] handshakes
// already registers none and returns nil, as does a closed session: the
// exchange enters the table first and the session second, so a close in
// between either aborts it or refuses it.
func (m *Manager) accept(s *Session, msg *Message) *Exchange { return m.acceptAs(s, msg, true) }

// acceptAs is [Manager.accept]; a Sigma1 takes a handshake place only when
// countHandshake is set ([Manager.answerBusy] answers one on an exchange
// the bound does not count).
func (m *Manager) acceptAs(s *Session, msg *Message, countHandshake bool) *Exchange {
	x := newExchange(m, s, msg.ExchangeID, msg.ProtocolID, false, Options{})
	handshake := countHandshake && s.inbound && s.secure == nil && msg.ProtocolID == mrp.SecureChannelProtocolID && mrp.SCOpcode(msg.Opcode) == mrp.SCOpcodeSigma1
	m.mu.Lock()
	m.exchanges[exchangeKey{s, x.index}] = x
	m.mu.Unlock()
	var added bool
	if handshake {
		added = s.addHandshake(x)
	} else {
		added = s.addExchange(x)
	}
	if !added {
		m.unregister(x)
		return nil
	}
	m.cleanupSessionExchanges(s)
	return x
}

// handleSecureChannel is the Secure Channel handler of a controller for an
// exchange the peer opened on a secure session. Mirrors matter.js
// packages/protocol/src/securechannel/SecureChannelProtocol.ts:30-88
// (StatusReportOnlySecureChannelProtocol) at 2fc8945be: an initial
// StatusReport Success / CloseSession means the peer closed the session —
// NodeSession.handlePeerClose (NodeSession.ts:413-417), the session lost
// with a [PeerInitiatedCloseError] — and the exchange that carried it
// closes, acknowledging it; any other initial StatusReport is ignored
// (:69-77); a standalone ack ends there, unacknowledged as every
// standalone ack (:43-45, MessageExchange.ts:562-565);
// any other message is refused as unexpected (:46-49). Every branch closes
// the exchange, so an ack the message asked for goes out.
func (m *Manager) handleSecureChannel(x *Exchange, msg *Message) {
	switch {
	case msg.isStatusReport():
		r, ok := mrp.DecodeStatusReport(msg.Payload)
		if !ok || r.General != mrp.GeneralStatusSuccess || mrp.SecureChannelStatusCode(r.Protocol) != mrp.SecureChannelStatusCloseSession {
			m.log.Debug("matter.controller.secure_channel.ignored_status",
				slog.Int("session_id", int(x.session.id)), slog.Int("exchange_id", int(x.id)),
				slog.Int("general_code", int(r.General)), slog.Int("protocol_code", int(r.Protocol)))
			x.Close()
			return
		}
		m.log.Debug("matter.controller.secure_channel.closed_by_peer", slog.Int("session_id", int(x.session.id)))
		x.session.handlePeerLoss(&PeerInitiatedCloseError{}, x)
		x.Close()
	case msg.isStandaloneAck():
		x.Close()
	default:
		m.log.Warn("matter.controller.secure_channel.unexpected",
			slog.Int("session_id", int(x.session.id)), slog.Int("exchange_id", int(x.id)), slog.Int("opcode", int(msg.Opcode)),
			slog.Any("err", ErrFlow))
		x.Close()
	}
}
