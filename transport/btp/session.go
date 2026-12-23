// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package btp

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport/udp"
)

// maximumSequenceNumber is the last sequence number before the wrap to 0
// (BtpSessionHandler.ts:27).
const maximumSequenceNumber = 255

// ErrDisconnected marks a GATT write that failed because the peer is gone
// — matter.js BleDisconnectedError (packages/protocol/src/ble/Ble.ts:15).
// A [Callbacks].Write error wrapping it ends the session without being
// reported to the sender (BtpSessionHandler.ts:557-577).
var ErrDisconnected = errors.New("btp: BLE disconnected")

// Role is the side of the BTP session: the GATT client (central) that
// writes C1 or the GATT server (peripheral) that indicates on C2.
type Role int

// The two roles.
const (
	RoleCentral Role = iota
	RolePeripheral
)

func (r Role) String() string {
	if r == RoleCentral {
		return "central"
	}
	return "peripheral"
}

// Callbacks are the session's way out — matter.js's writeBleCallback,
// disconnectBleCallback and handleMatterMessagePayload
// (BtpSessionHandler.ts:228-236). Each is called with no session lock
// held, as matter.js awaits each.
type Callbacks struct {
	// Write ships one BTP packet: on C1 for the central, as an indication
	// on C2 for the peripheral. An error wrapping [ErrDisconnected] is the
	// peer gone.
	Write func(packet []byte) error
	// Disconnect drops the BLE connection; called once, when the session
	// closes.
	Disconnect func() error
	// Message receives one reassembled Matter message.
	Message func(msg []byte) error
}

// Options are the session's clock and logger; the zero value is the
// system clock and no log.
type Options struct {
	// TimeSource paces the session's timers; nil is [clock.System].
	TimeSource clock.Clock
	Logger     *slog.Logger
	// Observer, when set, receives the peripheral side's connection
	// events ([Accept]): the connect, the handshake request, the
	// established session and the close with its typed reason. An
	// interface, not a func field, so Options stays comparable.
	Observer Observer
}

// Observer receives a peripheral's BTP connection events ([Options]).
// ObserveBTP runs inline on the connection's goroutine, outside the
// server's lock, and must not block.
type Observer interface {
	ObserveBTP(e Event)
}

// EventKind names a BTP connection event ([Options].Observer).
type EventKind string

// The BTP connection events.
const (
	// EventConnected: a central connected.
	EventConnected EventKind = "connected"
	// EventHandshakeRequest: the central wrote its handshake request
	// (Versions, RequestMTU, Window).
	EventHandshakeRequest EventKind = "handshake-request"
	// EventSession: the central subscribed and the session began
	// (LinkMTU the ATT_MTU, SegmentSize, Window).
	EventSession EventKind = "session"
	// EventClosed: the connection ended (Reason).
	EventClosed EventKind = "closed"
)

// CloseReason is why a BTP connection ended, typed as connectedhomeip
// types it (src/ble/BleError.h:58-300 at 043d5633, the BLE_ERROR_* names);
// matter.js closes with one untyped close()
// (packages/protocol/src/ble/BtpSessionHandler.ts:542-555 at effbe2151).
type CloseReason string

// The close reasons.
const (
	// CloseCentralUnsubscribed: the central ended its C2 subscription
	// (BLE_ERROR_CENTRAL_UNSUBSCRIBED).
	CloseCentralUnsubscribed CloseReason = "central-unsubscribed"
	// CloseRemoteDisconnected: the link went down
	// (BLE_ERROR_REMOTE_DEVICE_DISCONNECTED).
	CloseRemoteDisconnected CloseReason = "remote-device-disconnected"
	// CloseAppClosed: this side closed it (BLE_ERROR_APP_CLOSED_CONNECTION).
	CloseAppClosed CloseReason = "app-closed-connection"
	// CloseHandshakeTimeout: the handshake was not completed in time
	// (BLE_ERROR_RECEIVE_TIMED_OUT).
	CloseHandshakeTimeout CloseReason = "receive-timed-out"
	// CloseIncompatibleVersions: no common BTP version
	// (BLE_ERROR_INCOMPATIBLE_PROTOCOL_VERSIONS).
	CloseIncompatibleVersions CloseReason = "incompatible-protocol-versions"
	// CloseAckTimeout: a fragment's acknowledgement did not come
	// (BLE_ERROR_FRAGMENT_ACK_TIMED_OUT).
	CloseAckTimeout CloseReason = "fragment-ack-timed-out"
	// CloseProtocolError: an invalid ack, sequence number, header or
	// reassembly (BLE_ERROR_INVALID_ACK, …_INVALID_BTP_SEQUENCE_NUMBER,
	// …_INVALID_BTP_HEADER_FLAGS, …_REASSEMBLER_*), or a handshake this
	// side refused.
	CloseProtocolError CloseReason = "protocol-error"
	// CloseIndicateFailed: an indication could not be sent
	// (BLE_ERROR_GATT_INDICATE_FAILED).
	CloseIndicateFailed CloseReason = "gatt-indicate-failed"
)

// Event is one BTP connection event ([Options].Observer). It carries the
// header-level facts only, never a segment's payload.
type Event struct {
	At   time.Time
	Kind EventKind
	// Peer is the central's address as the platform names it.
	Peer string
	// Versions, RequestMTU and Window are the handshake request's (Window
	// the session's on EventSession).
	Versions   []int
	RequestMTU uint16
	Window     int
	// LinkMTU is the ATT_MTU the subscription stated and SegmentSize the
	// session's segment size.
	LinkMTU, SegmentSize int
	Reason               CloseReason
}

// maxQueuedMessages bounds the messages waiting in a session's send queue
// for room in the peer's window. How many wait is the peer's to decide: a
// peer that acknowledges nothing leaves every message the node sends after
// its window filled in the queue, and the ack-received timeout ([AckTimeout])
// bounds that in time only — a peer that acknowledges one segment within
// each timeout keeps the session. A message past the bound is refused
// ([Session.Send]); the queued ones stay. The number is the largest window
// a session may negotiate ([MaximumWindowSize]): as many messages as that
// window has segments. Neither reference bounds the queue — matter.js
// queues every message (packages/protocol/src/ble/BtpSessionHandler.ts:42
// and :413 at effbe2151), connectedhomeip chains each onto its send queue
// (src/ble/BLEEndPoint.cpp:591-602 at 043d5633); the bound is this
// module's own.
const maxQueuedMessages = MaximumWindowSize

// outgoing is one queued Matter message and how much of it is sent —
// matter.js keeps a DataReader per message (BtpSessionHandler.ts:42).
type outgoing struct {
	data []byte
	off  int
}

// Session is one BTP session — matter.js BtpSessionHandler
// (packages/protocol/src/ble/BtpSessionHandler.ts:31-738 at effbe2151, as
// every reference to it in this file). It is safe for concurrent use.
type Session struct {
	role         Role
	cb           Callbacks
	clock        clock.Clock
	log          *slog.Logger
	fragmentSize int
	windowSize   int

	// mu guards the session's state below it: the receive and send state,
	// the queue, pendingFirstAck, onStall and the sessionTimers' state. It is
	// released around the Message, Write and Disconnect callbacks.
	mu sync.Mutex
	// Receive side (BtpSessionHandler.ts:32-35): the message being reassembled, the last
	// sequence number received, the last acknowledgement received.
	reassembling    bool
	incomingLen     int
	incoming        []byte
	prevIncomingSeq int
	prevIncomingAck int
	// Send side (BtpSessionHandler.ts:40-43): the last sequence number sent, the last
	// sequence number we acknowledged, the queue.
	seq            int
	prevAckedSeq   int
	queue          []*outgoing
	sendInProgress bool
	active         bool
	// pendingFirstAck are the messages sent while the peer has sent
	// nothing yet; nil once any packet arrived (BtpSessionHandler.ts:55-60).
	pendingFirstAck [][]byte
	pendingLive     bool
	onStall         func(replay [][]byte)
	// stalled is the session suspended by its stall report.
	stalled bool
	// reason is why the session closed itself, "" while it did not
	// ([Session.closeReason]).
	reason CloseReason

	ackReceiveTimer, sendAckTimer, idleTimer *sessionTimer

	closed     chan struct{}
	closedOnce sync.Once
}

// sessionTimer is matter.js's one-shot Timer (packages/general/src/time/StandardTime.ts):
// start restarts a running timer, a fired timer is no longer running. Its
// state is guarded by the session's mutex.
type sessionTimer struct {
	s       *Session
	d       time.Duration
	fn      func()
	t       clock.Timer
	gen     uint64
	running bool
}

func (t *sessionTimer) start() {
	t.stop()
	t.running = true
	t.gen++
	g := t.gen
	t.t = t.s.clock.AfterFunc(t.d, func() {
		t.s.mu.Lock()
		if !t.running || t.gen != g {
			t.s.mu.Unlock()
			return
		}
		t.running = false
		t.s.mu.Unlock()
		t.fn()
	})
}

func (t *sessionTimer) stop() {
	if t.t != nil {
		t.t.Stop()
		t.t = nil
	}
	t.running = false
	t.gen++
}

// NewPeripheral answers a central's handshake request and returns the
// peripheral's session — matter.js createFromHandshakeRequest
// (BtpSessionHandler.ts:95-164): the highest version both support, else
// the request is refused with a [*ProtocolError] over [ErrVersion]; the
// segment size the minimum, or with maxDataSize above it the smallest of
// maxDataSize, the offered size (when above the minimum) and the maximum;
// the window the smaller of the central's and the maximum; the response
// written, and only then the acknowledgement timer started for it.
// maxDataSize 0 is matter.js's undefined. One departure: a request that
// states a window of 0 is refused, as connectedhomeip does.
//
// It never drops the connection, nor does matter.js's (BtpSessionHandler.ts:89-90): the caller
// of a refused request does, once it has recorded why.
func NewPeripheral(maxDataSize int, handshakeRequest []byte, cb Callbacks, opts Options) (*Session, error) {
	req, err := DecodeHandshakeRequest(handshakeRequest)
	if err != nil {
		return nil, err
	}
	version, found := 0, false
	for _, v := range SupportedVersions {
		if slices.Contains(req.Versions, v) {
			version, found = v, true
			break
		}
	}
	if !found {
		vs := make([]string, len(req.Versions))
		for i, v := range req.Versions {
			vs[i] = strconv.Itoa(v)
		}
		return nil, &ProtocolError{Message: "no BTP version in common, the central has " + strings.Join(vs, ","), Cause: ErrVersion}
	}
	attMTU := MinimumATTMTU
	if maxDataSize > MinimumATTMTU {
		if int(req.ATTMTU) <= MinimumATTMTU {
			attMTU = min(maxDataSize, MaximumBTPMTU)
		} else {
			attMTU = min(int(req.ATTMTU), maxDataSize, MaximumBTPMTU)
		}
	}
	// A window of 0 is refused, as connectedhomeip does
	// (src/ble/BLEEndPoint.cpp:1014 at 043d5633,
	// VerifyOrReturnError(req.mWindowSize > 0, CHIP_ERROR_INVALID_ARGUMENT),
	// after which Receive releases the connection, src/ble/BLEEndPoint.cpp:1162-1169, src/ble/BLEEndPoint.cpp:1294-1297).
	// matter.js answers it with window 0
	// (packages/protocol/src/ble/BtpSessionHandler.ts:130 at effbe2151); a
	// peer that can never be sent a packet is no session (owner decision
	// 2026-11-13, by_design).
	if req.ClientWindowSize == 0 {
		return nil, protocolError("BTP handshake request states a window size of 0")
	}
	window := min(MaximumWindowSize, int(req.ClientWindowSize))
	resp := EncodeHandshakeResponse(HandshakeResponse{Version: version, ATTMTU: uint16(attMTU), WindowSize: uint8(window)}) //nolint:gosec // both clamped above
	s, err := newSession(RolePeripheral, version, attMTU, window, cb, opts)
	if err != nil {
		return nil, err
	}
	if err := cb.Write(resp); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.ackReceiveTimer.start()
	s.mu.Unlock()
	return s, nil
}

// NewCentral returns the central's session for the peripheral's handshake
// response — matter.js createAsCentral (BtpSessionHandler.ts:166-214 at
// effbe2151): requestedSegmentSize, the size the central offered, must be
// at least the minimum; the segment size is the smallest of the
// peripheral's choice, the offered size and the maximum, so a peripheral
// echoing a larger size cannot undo a deliberate reduction. A response
// that selects a window of 0, or a segment size below
// [MinimumBTPSegmentSize], is refused with a [*ProtocolError]; the factory
// does not close the connection, the caller does, as for every error here.
func NewCentral(handshakeResponse []byte, cb Callbacks, requestedSegmentSize int, opts Options) (*Session, error) {
	if requestedSegmentSize < MinimumATTMTU {
		return nil, fmt.Errorf("btp: the least segment size is %d, asked for is %d", MinimumATTMTU, requestedSegmentSize)
	}
	resp, err := DecodeHandshakeResponse(handshakeResponse)
	if err != nil {
		return nil, err
	}
	fragment := min(int(resp.ATTMTU), requestedSegmentSize, MaximumBTPMTU)
	// Mirrors matter.js packages/protocol/src/ble/BtpSessionHandler.ts:
	// createAsCentral (:197-204 at effbe2151), as connectedhomeip refuses a
	// window of 0 too (src/ble/BLEEndPoint.cpp:1081 at 043d5633). A segment
	// below the minimum leaves no room for a payload byte beside the
	// largest header.
	if resp.WindowSize == 0 {
		return nil, protocolError("the handshake response leaves no window")
	}
	if fragment < MinimumBTPSegmentSize {
		return nil, protocolError(fmt.Sprintf("the handshake response has segment size %d, the least is %d", fragment, MinimumBTPSegmentSize))
	}
	return newSession(RoleCentral, resp.Version, fragment, int(resp.WindowSize), cb, opts)
}

// newSession is the constructor (BtpSessionHandler.ts:228-250): version 4
// only; the peripheral has nothing to acknowledge yet (the handshake
// request is unsequenced) and its handshake response was sequence 0; the
// central owes the acknowledgement of that response (sequence 0), so its
// send-ack timer starts at once, and its first packet is sequence 0.
func newSession(role Role, version, fragmentSize, windowSize int, cb Callbacks, opts Options) (*Session, error) {
	if version != 4 {
		return nil, protocolError(fmt.Sprintf("Unsupported BTP version %d", version))
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default() // the module's logger rule (ADR 0026 P9), as client/*
	}
	s := &Session{
		role: role, cb: cb, clock: clock.Or(opts.TimeSource), log: opts.Logger,
		fragmentSize: fragmentSize, windowSize: windowSize,
		prevIncomingSeq: 255, prevIncomingAck: -1,
		seq: 0, prevAckedSeq: -1,
		active: true, pendingLive: true,
		closed: make(chan struct{}),
	}
	s.ackReceiveTimer = &sessionTimer{s: s, d: AckTimeout, fn: s.ackTimeoutTriggered}
	s.sendAckTimer = &sessionTimer{s: s, d: SendAckTimeout, fn: s.sendAckTimeoutTriggered}
	s.idleTimer = &sessionTimer{s: s, d: ConnIdleTimeout, fn: func() {
		s.log.Info("matter.btp.idle_timeout", slog.String("role", s.role.String()))
		_ = s.Close()
	}}
	if role == RolePeripheral {
		s.prevAckedSeq = s.prevIncomingSeq
	} else {
		// matter.js BtpSessionHandler.ts:244-249 (at effbe2151) assigns these after
		// sendAckTimer.start() in one synchronous constructor; here the
		// timer's callback reads them under s.mu on another goroutine, so
		// they are written first, inside the lock that starts it.
		s.mu.Lock()
		s.prevIncomingSeq = 0
		s.prevIncomingAck = -1
		s.seq = -1 // the first sequence number is 0
		s.sendAckTimer.start()
		s.mu.Unlock()
	}
	return s, nil
}

// Role is the session's side.
func (s *Session) Role() Role { return s.role }

// FragmentSize is the negotiated segment size.
func (s *Session) FragmentSize() int { return s.fragmentSize }

// WindowSize is the negotiated window size.
func (s *Session) WindowSize() int { return s.windowSize }

// Closed is closed when the session closes — matter.js `closed`
// (BtpSessionHandler.ts:62-65). A suspended session does not close it.
func (s *Session) Closed() <-chan struct{} { return s.closed }

// OnStall gives a central's transport the chance to save a connection on which
// the peer went silent right after the handshake. The usual cause is a segment
// size it cannot take, so this is for sessions with more than the smallest. f
// gets every message the peer has not acknowledged, in the order they were
// sent, and the session is suspended: f may open another one on the
// connection, or not. Without an f the session closes, as at any other timeout
// (matter.js stalledAfterHandshake, BtpSessionHandler.ts:67-84).
func (s *Session) OnStall(f func(replay [][]byte)) {
	s.mu.Lock()
	s.onStall = f
	s.mu.Unlock()
}

// Stalled reports whether the session was suspended by its stall report.
// matter.js suspends and emits in one synchronous step
// (BtpSessionHandler.ts:680-681 at effbe2151); here the observer runs
// after the lock is released, so a transport whose Send met the inactive
// session in between asks this and waits for the renegotiation the
// report starts.
func (s *Session) Stalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stalled
}

// HandleIncoming takes one BTP packet from the GATT layer and hands every
// completed Matter message to [Callbacks].Message — matter.js
// handleIncomingBleData (BtpSessionHandler.ts:258-393). Ignored on an
// inactive session. On any error the session closes; a protocol
// violation is then swallowed, every other error returned.
func (s *Session) HandleIncoming(data []byte) error {
	s.mu.Lock()
	if !s.active {
		s.mu.Unlock()
		s.log.Debug("matter.btp.rx_inactive")
		return nil
	}
	err := s.handleIncomingLocked(data)
	s.mu.Unlock()
	if err == nil {
		return nil
	}
	s.log.Warn("matter.btp.rx_error", slog.Any("err", err))
	s.setReason(CloseProtocolError)
	if cerr := s.Close(); cerr != nil {
		return cerr
	}
	var pe *ProtocolError
	if errors.As(err, &pe) {
		return nil
	}
	return err
}

// maxInboundMessage is the largest message a session reassembles: the
// module's datagram bound, [udp.MaxDatagramSize], so a message over BLE is
// held to the size of one over UDP (TM R5 5a.5). The declared length is
// judged at the beginning segment; connectedhomeip bounds the reassembled
// data instead, by its one reassembly buffer, and refuses at the segment
// that overflows it, CHIP_ERROR_INBOUND_MESSAGE_TOO_BIG
// (src/ble/BtpEngine.cpp:305, src/ble/BtpEngine.cpp:312-331 at 043d5633); matter.js
// bounds it by the declared 16-bit length only
// (packages/protocol/src/ble/BtpSessionHandler.ts:337, :346-354 at
// effbe2151). The controller's channel holds the same bound
// (controller/ble Channel.deliver).
const maxInboundMessage = udp.MaxDatagramSize

func (s *Session) handleIncomingLocked(data []byte) error {
	if len(data) > s.fragmentSize {
		// Apple seems to read the ATT_MTU as the size of one ATT packet
		// (BtpSessionHandler.ts:264-275): three bytes over are accepted.
		if len(data) > s.fragmentSize+3 {
			return protocolError(fmt.Sprintf("a packet of %d bytes, segments have %d at most", len(data), s.fragmentSize))
		}
		s.log.Warn("matter.btp.rx_oversized", slog.Int("bytes", len(data)), slog.Int("fragment_size", s.fragmentSize))
	}
	pk, err := DecodePacket(data)
	if err != nil {
		return err
	}
	h, p := pk.Header, pk.Payload
	if h.IsHandshakeRequest || h.HasManagementOpcode {
		return protocolError("a handshake packet inside a session")
	}
	if len(p.SegmentPayload) == 0 && !h.HasAckNumber {
		return protocolError("a packet with neither a segment nor an ack")
	}
	if int(p.SequenceNumber) != (s.prevIncomingSeq+1)%256 {
		return protocolError("a sequence number out of order")
	}
	s.prevIncomingSeq = int(p.SequenceNumber)
	s.pendingFirstAck, s.pendingLive = nil, false
	if !s.sendAckTimer.running {
		s.sendAckTimer.start()
	}
	if h.HasAckNumber && p.AckNumber != nil {
		// A valid ack lies in the outstanding interval
		// (prevIncomingAck, seq], as a wrap-safe distance (BtpSessionHandler.ts:311-318).
		// The interval is open at prevIncomingAck: an ack number already
		// received acknowledges nothing and is refused, as is any ack
		// while nothing is outstanding — connectedhomeip
		// src/ble/BtpEngine.cpp:142-162 (IsValidAck) and src/ble/BtpEngine.cpp:169
		// (BLE_ERROR_INVALID_ACK) at 043d5633, where matter.js accepts
		// the repeated one (BtpSessionHandler.ts:310-327 at effbe2151;
		// review II, R2-P3-ble-03).
		ack := int(*p.AckNumber)
		outstanding := modularDistance(s.prevIncomingAck, s.seq)
		if d := modularDistance(s.prevIncomingAck, ack); d == 0 || d > outstanding {
			return protocolError(fmt.Sprintf("ack of %d, outstanding are the packets up to %d after %d", ack, s.seq, s.prevIncomingAck))
		}
		s.ackReceiveTimer.stop()
		s.prevIncomingAck = ack
		if ack != s.seq {
			s.ackReceiveTimer.start()
		}
	}
	switch {
	case h.IsBeginningSegment:
		if s.reassembling {
			return protocolError("a beginning segment before the last message was complete")
		}
		if n := int(*p.MessageLength); n > maxInboundMessage {
			return protocolError(fmt.Sprintf("BTP message length %d exceeds the %d-byte inbound bound", n, maxInboundMessage))
		}
		s.reassembling, s.incomingLen, s.incoming = true, int(*p.MessageLength), p.SegmentPayload
	case h.IsContinuingSegment || h.IsEndingSegment:
		if !s.reassembling {
			return protocolError("a segment of a message that never began")
		}
		if len(p.SegmentPayload) == 0 {
			return protocolError("an empty segment")
		}
		if n := len(s.incoming) + len(p.SegmentPayload); n > s.incomingLen {
			return protocolError(fmt.Sprintf("%d bytes received of a message of %d", n, s.incomingLen))
		}
		s.incoming = append(s.incoming, p.SegmentPayload...)
	}
	if h.IsEndingSegment {
		if !s.reassembling {
			return protocolError("the end of a message that never began")
		}
		if len(s.incoming) != s.incomingLen {
			return protocolError(fmt.Sprintf("a complete message of %d bytes was announced with %d", len(s.incoming), s.incomingLen))
		}
		msg := s.incoming
		s.reassembling, s.incomingLen, s.incoming = false, 0, nil
		s.mu.Unlock()
		err := s.cb.Message(msg)
		s.mu.Lock()
		if err != nil {
			return err
		}
	}
	// The peer's ack may let waiting packets go, which take our own ack along;
	// so flush before sending one alone (BtpSessionHandler.ts:382-385).
	if err := s.processSendQueueLocked(); err != nil {
		return err
	}
	return s.sendImmediateAckIfWindowLowLocked()
}

// Send fragments one Matter message into BTP segments and sends what the
// peer's window allows now — matter.js sendMatterMessage
// (BtpSessionHandler.ts:402-415). The rest goes out as acknowledgements
// reopen the window.
func (s *Session) Send(msg []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return &FlowError{Message: "BTP session is not active"}
	}
	if len(msg) == 0 {
		return &FlowError{Message: "an empty message cannot be sent"}
	}
	if len(msg) > 0xFFFF {
		// The message length field is 16 bits (BtpCodec.ts:182).
		return &FlowError{Message: fmt.Sprintf("BTP message of %d bytes exceeds the 16-bit message length", len(msg))}
	}
	if len(s.queue) >= maxQueuedMessages {
		return &FlowError{Message: fmt.Sprintf("BTP send queue holds %d messages the peer has not made room for", len(s.queue))}
	}
	data := append([]byte(nil), msg...)
	if s.pendingLive {
		s.pendingFirstAck = append(s.pendingFirstAck, data)
	}
	s.queue = append(s.queue, &outgoing{data: data})
	return s.processSendQueueLocked()
}

// processSendQueueLocked is processSendQueue (BtpSessionHandler.ts:417-537).
func (s *Session) processSendQueueLocked() error {
	if s.sendInProgress || !s.active || len(s.queue) == 0 {
		return nil
	}
	s.sendInProgress = true
	for len(s.queue) > 0 {
		hasAck := s.prevIncomingSeq != s.prevAckedSeq
		// §4.19.4.7: not into a full window, and not into the reserved
		// last slot without an ack (BtpSessionHandler.ts:425-432).
		if !s.canSend(hasAck) {
			break
		}
		if hasAck {
			s.sendAckTimer.stop()
		}
		m := s.queue[0]
		remaining := len(m.data) - m.off
		isBeginning := remaining == len(m.data)
		headerLen := 2
		if isBeginning {
			headerLen += 2
		}
		if hasAck {
			headerLen++
		}
		room := s.fragmentSize - headerLen
		if room <= 0 {
			s.sendInProgress = false
			return &FlowError{Message: fmt.Sprintf("BTP segment size %d leaves no room for payload", s.fragmentSize)}
		}
		isEnding := remaining <= room
		n := min(room, remaining)
		seg := m.data[m.off : m.off+n]
		m.off += n
		pk := Packet{
			Header:  Header{HasAckNumber: hasAck, IsBeginningSegment: isBeginning, IsContinuingSegment: !isBeginning, IsEndingSegment: isEnding},
			Payload: Payload{SequenceNumber: s.nextSequenceNumber(), SegmentPayload: seg},
		}
		if hasAck {
			a := uint8(s.prevIncomingSeq) //nolint:gosec // a sequence number, 0..255
			pk.Payload.AckNumber = &a
			// Commit the ack before the write, so a concurrent send cannot
			// ack the same sequence twice (BtpSessionHandler.ts:490-494).
			s.prevAckedSeq = s.prevIncomingSeq
		}
		if isBeginning {
			l := uint16(remaining) //nolint:gosec // Send bounds a message to 16 bits
			pk.Payload.MessageLength = &l
		}
		packet, err := EncodePacket(pk)
		if err != nil {
			s.sendInProgress = false
			return err
		}
		s.mu.Unlock()
		werr := s.cb.Write(packet)
		s.mu.Lock()
		if werr != nil {
			// The sequence number is spent whether or not the packet
			// arrived: the session cannot go on (BtpSessionHandler.ts:496-505).
			s.queue = nil
			s.sendInProgress = false
			return s.handleFailedWriteLocked(werr)
		}
		if !s.active {
			// Suspended during the write: the transport is someone else's
			// now (BtpSessionHandler.ts:507-513).
			s.queue = nil
			s.sendInProgress = false
			return nil
		}
		if !s.ackReceiveTimer.running {
			s.ackReceiveTimer.start()
		}
		if s.role == RoleCentral {
			// Unique data restarts the central's idle timer (BtpSessionHandler.ts:518-524).
			// It is the "Central Device Idle Timer" (BtpSessionHandler.ts:48): a peripheral
			// session runs none, so a central that completed the
			// handshake and then goes silent is not bounded here. Above
			// this package the bridge bounds it — a BLE connection that
			// carries neither a secure session nor a PASE handshake in
			// flight is dropped every ConnRspTimeout (bridge/ble.go
			// watchBLEPASE) until a secure session runs; a session over
			// BLE is a commissioning one (a node with a fabric is never
			// on the radio, ADR 0031), bounded from then on by the
			// commissioning window and its fail-safe (review II,
			// R2-P6-fsm-0212).
			s.idleTimer.start()
		}
		if isEnding {
			s.queue = s.queue[1:]
		}
	}
	s.sendInProgress = false
	// An ack that could not be piggybacked would otherwise wait for the
	// send-ack timer, which may have fired while the send held the lock
	// (BtpSessionHandler.ts:533-536).
	return s.sendStandaloneAckLocked()
}

// Close closes the session: timers stopped, the BLE connection dropped,
// Closed closed — matter.js close (BtpSessionHandler.ts:539-555). The
// session is closed whether or not the disconnect succeeds; its error is
// returned.
func (s *Session) Close() error {
	s.mu.Lock()
	s.stopTimersLocked()
	if !s.active {
		s.mu.Unlock()
		return nil
	}
	s.log.Debug("matter.btp.close", slog.String("role", s.role.String()))
	s.active = false
	s.mu.Unlock()
	defer s.closedOnce.Do(func() { close(s.closed) })
	return s.cb.Disconnect()
}

// handleFailedWriteLocked closes the session, which cannot go on without the
// packet, and gives Send its result: the error, or nil for a peer that
// disconnected or a session closed before (BtpSessionHandler.ts:557-577).
func (s *Session) handleFailedWriteLocked(err error) error {
	if !s.active {
		s.log.Debug("matter.btp.write_failed_after_end", slog.Any("err", err))
		return nil
	}
	if errors.Is(err, ErrDisconnected) {
		s.reasonLocked(CloseRemoteDisconnected)
	} else {
		s.reasonLocked(CloseIndicateFailed)
	}
	s.mu.Unlock()
	if cerr := s.Close(); cerr != nil {
		s.log.Debug("matter.btp.close_after_write_failed", slog.Any("err", cerr))
	}
	s.mu.Lock()
	if errors.Is(err, ErrDisconnected) {
		s.log.Debug("matter.btp.write_disconnected", slog.Any("err", err))
		return nil
	}
	return err
}

// Suspend makes room for another session on the same connection. So neither
// Closed nor Disconnect tells anybody of an end
// (BtpSessionHandler.ts:579-586).
func (s *Session) Suspend() {
	s.mu.Lock()
	s.stopTimersLocked()
	s.active = false
	s.mu.Unlock()
}

func (s *Session) stopTimersLocked() {
	s.sendAckTimer.stop()
	s.ackReceiveTimer.stop()
	s.idleTimer.stop()
}

// sendAckTimeoutTriggered sends the pending acknowledgement when the
// send-ack timer expires (BtpSessionHandler.ts:594-601).
func (s *Session) sendAckTimeoutTriggered() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return
	}
	if err := s.sendStandaloneAckLocked(); err != nil {
		s.log.Warn("matter.btp.standalone_ack_failed", slog.Any("err", err))
	}
}

// sendImmediateAckIfWindowLowLocked acknowledges at once when the local
// receive window runs low, unless queued data will carry the ack
// (§4.19.4.8, BtpSessionHandler.ts:603-608), and when the send-ack timer ran out
// while another packet was being written.
func (s *Session) sendImmediateAckIfWindowLowLocked() error {
	if len(s.queue) > 0 || s.sendInProgress {
		return nil
	}
	if s.localWindowFreeSlots() > ImmediateAckWindowThreshold && s.sendAckTimer.running {
		return nil
	}
	return s.sendStandaloneAckLocked()
}

// sendStandaloneAckLocked sends a stand-alone acknowledgement when one is
// pending and the remote window has room (BtpSessionHandler.ts:610-661).
func (s *Session) sendStandaloneAckLocked() error {
	if s.sendInProgress || !s.active {
		return nil
	}
	ack := s.prevIncomingSeq
	if ack == s.prevAckedSeq {
		return nil
	}
	// An ack consumes a remote-window slot too (§4.19.4.7).
	if !s.canSend(true) {
		return nil
	}
	s.sendInProgress = true
	a := uint8(ack) //nolint:gosec // a sequence number, 0..255
	packet, err := EncodePacket(Packet{
		Header:  Header{HasAckNumber: true},
		Payload: Payload{AckNumber: &a, SequenceNumber: s.nextSequenceNumber()},
	})
	if err != nil {
		s.sendInProgress = false
		return err
	}
	s.prevAckedSeq = ack
	// Stopped with the ack taken, not after the write, where matter.js stops it
	// (BtpSessionHandler.ts:651 at effbe2151): a packet that arrives meanwhile
	// has started it again for itself (BD-Matter-BTP-AckDuringAckWrite).
	s.sendAckTimer.stop()
	s.mu.Unlock()
	werr := s.cb.Write(packet)
	s.mu.Lock()
	if werr != nil {
		err := s.handleFailedWriteLocked(werr)
		s.sendInProgress = false
		return err
	}
	if s.active && !s.ackReceiveTimer.running {
		s.ackReceiveTimer.start()
	}
	s.sendInProgress = false
	// Send may have been called during the write
	// (BtpSessionHandler.ts:659-660).
	if err := s.processSendQueueLocked(); err != nil {
		return err
	}
	return s.sendImmediateAckIfWindowLowLocked()
}

// ackTimeoutTriggered is the acknowledgement-received timer: the session
// closes, or reports a stall (BtpSessionHandler.ts:663-686).
func (s *Session) ackTimeoutTriggered() {
	s.mu.Lock()
	if !s.active || s.prevIncomingAck == s.seq {
		s.mu.Unlock()
		return
	}
	if replay := s.messagesToReplayOnStallLocked(); replay != nil {
		s.log.Debug("matter.btp.stall", slog.Int("fragment_size", s.fragmentSize))
		s.pendingFirstAck, s.pendingLive = nil, false
		s.stopTimersLocked()
		s.active, s.stalled = false, true
		observer := s.onStall
		s.mu.Unlock()
		observer(replay)
		return
	}
	s.reasonLocked(CloseAckTimeout)
	s.mu.Unlock()
	s.log.Warn("matter.btp.ack_timeout")
	_ = s.Close()
}

// setReason records why the session is about to close itself; the first
// reason stays.
func (s *Session) setReason(r CloseReason) {
	s.mu.Lock()
	s.reasonLocked(r)
	s.mu.Unlock()
}

func (s *Session) reasonLocked(r CloseReason) {
	if s.reason == "" {
		s.reason = r
	}
}

// closeReason is why the session closed itself, "" when it did not.
func (s *Session) closeReason() CloseReason {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// messagesToReplayOnStallLocked is #messagesToReplayOnStall
// (BtpSessionHandler.ts:688-701).
func (s *Session) messagesToReplayOnStallLocked() [][]byte {
	if !s.pendingLive || len(s.pendingFirstAck) == 0 || s.onStall == nil {
		return nil
	}
	if s.role != RoleCentral || s.fragmentSize <= MinimumATTMTU {
		return nil
	}
	return slices.Clone(s.pendingFirstAck)
}

// nextSequenceNumber is getNextSequenceNumber (BtpSessionHandler.ts:703-712 at effbe2151).
func (s *Session) nextSequenceNumber() uint8 {
	s.seq++
	if s.seq > maximumSequenceNumber {
		s.seq = 0
	}
	return uint8(s.seq) //nolint:gosec // wrapped to 0..255 above
}

// modularDistance counts from one sequence number up to another, round at 256;
// -1, for none yet, stands in for 255 (BtpSessionHandler.ts:714-717 at
// effbe2151).
func modularDistance(from, to int) int {
	return ((to-from)%256 + 256) % 256
}

// remoteWindowFreeSlots gates our sending (§4.19.4.7, BtpSessionHandler.ts:719-722).
func (s *Session) remoteWindowFreeSlots() int {
	return s.windowSize - modularDistance(s.prevIncomingAck, s.seq)
}

// localWindowFreeSlots drives the immediate acknowledgement (§4.19.4.8, BtpSessionHandler.ts:724-729).
func (s *Session) localWindowFreeSlots() int {
	return s.windowSize - modularDistance(s.prevAckedSeq, s.prevIncomingSeq)
}

// canSend is §4.19.4.7: a data-only packet leaves the last slot free; an
// ack-bearing one may use it (BtpSessionHandler.ts:731-737).
func (s *Session) canSend(carriesAck bool) bool {
	free := s.remoteWindowFreeSlots()
	if free <= 0 {
		return false
	}
	if free <= WindowNoAckSendThreshold && !carriesAck {
		return false
	}
	return true
}
