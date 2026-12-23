// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020 Project CHIP Authors, Copyright 2015-2017 Nest Labs, Inc, Apache-2.0.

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
)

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

// outgoing is one queued message and how much of it was sent.
type outgoing struct {
	data []byte
	sent int
}

// cut takes the next segment off the message, as much as a packet of size
// bytes has room for beside its header and, when withAck, an acknowledgement.
// Every size a session may have leaves room ([MinimumBTPSegmentSize]).
func (m *outgoing) cut(size int, withAck bool) Packet {
	var pk Packet
	room := size - 2 // the flags and the sequence number
	if withAck {
		room--
	}
	if m.sent == 0 {
		room -= 2
		n := uint16(len(m.data)) //nolint:gosec // Send bounds a message to 16 bits
		pk.Header.IsBeginningSegment, pk.Payload.MessageLength = true, &n
	} else {
		pk.Header.IsContinuingSegment = true
	}
	end := min(m.sent+room, len(m.data))
	pk.Payload.SegmentPayload = m.data[m.sent:end]
	m.sent = end
	pk.Header.IsEndingSegment = m.sent == len(m.data)
	return pk
}

// sessionState is whether a session still works, and if not, how it ended.
type sessionState int

const (
	sessionOpen sessionState = iota
	// sessionSuspended: the connection is another session's now.
	sessionSuspended
	// sessionStalled: suspended by its stall report ([Session.OnStall]).
	sessionStalled
	sessionClosed
)

// Session is one BTP session — matter.js BtpSessionHandler
// (packages/protocol/src/ble/BtpSessionHandler.ts:31-738 at effbe2151, as
// every reference to it in this file). It is safe for concurrent use.
//
// The bytes on the wire come from one place, [Session.flush]: whoever has
// something to send — a queued message, an acknowledgement that is due — puts
// it down and flushes. One call at a time writes; one that finds another at it
// leaves its work to that. So the packets go out in the order of their numbers,
// and Send still answers for the write it made.
type Session struct {
	role         Role
	cb           Callbacks
	log          *slog.Logger
	fragmentSize int

	// mu guards everything below, the timers' state too. No callback is
	// called with it held.
	mu    sync.Mutex
	state sessionState
	// reason is why the session closed itself, "" while it did not.
	reason CloseReason

	window   window
	incoming reassembler
	queue    []outgoing
	// writing: a call is in flush. ackDue: an owed acknowledgement goes
	// without waiting for a segment to carry it.
	writing, ackDue bool

	// unheard are the messages sent while mayStall holds: nothing has come
	// from the peer yet, and a smaller segment could be the way to reach it.
	mayStall bool
	unheard  [][]byte
	onStall  func(replay [][]byte)

	// ackReceived runs while a packet of ours is in flight, sendAck from a
	// packet of the peer's to its acknowledgement, idle from a central's last
	// segment.
	ackReceived, sendAck, idle sessionTimer

	closed chan struct{}
}

// sessionTimer is a one-shot timer under its session's lock. A start while it
// runs starts it again.
type sessionTimer struct {
	s     *Session
	after time.Duration
	fn    func() // called without the lock
	timer clock.Timer
	clock clock.Clock
	// run counts the starts and stops, so that a timer that fired before a
	// stop and got the lock after it does nothing.
	run uint64
}

func (t *sessionTimer) running() bool { return t.timer != nil }

func (t *sessionTimer) start() {
	t.stop()
	run := t.run
	t.timer = t.clock.AfterFunc(t.after, func() {
		t.s.mu.Lock()
		due := t.run == run
		if due {
			t.timer = nil
		}
		t.s.mu.Unlock()
		if due {
			t.fn()
		}
	})
}

func (t *sessionTimer) stop() {
	t.run++
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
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
	// peer that can never be sent a packet is no session (by_design).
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
	s.ackReceived.start()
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

// newSession is a session after its handshake, in version 4, the only one
// there is. A central owes the acknowledgement of the handshake response, so
// its send-ack timer runs from here on; the peripheral's ack-received timer
// waits for the response to be written ([NewPeripheral]).
func newSession(role Role, version, fragmentSize, windowSize int, cb Callbacks, opts Options) (*Session, error) {
	if version != 4 {
		return nil, protocolError(fmt.Sprintf("Unsupported BTP version %d", version))
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default() // the module's logger rule (ADR 0026 P9), as client/*
	}
	s := &Session{
		role: role, cb: cb, log: opts.Logger,
		fragmentSize: fragmentSize,
		window:       newWindow(role, windowSize),
		mayStall:     role == RoleCentral && fragmentSize > MinimumATTMTU,
		closed:       make(chan struct{}),
	}
	clk := clock.Or(opts.TimeSource)
	s.ackReceived = sessionTimer{s: s, clock: clk, after: AckTimeout, fn: s.ackTimedOut}
	s.sendAck = sessionTimer{s: s, clock: clk, after: SendAckTimeout, fn: s.sendOwedAck}
	s.idle = sessionTimer{s: s, clock: clk, after: ConnIdleTimeout, fn: s.idleTimedOut}
	if role == RoleCentral {
		s.mu.Lock()
		s.sendAck.start()
		s.mu.Unlock()
	}
	return s, nil
}

// Role is the session's side.
func (s *Session) Role() Role { return s.role }

// FragmentSize is the negotiated segment size.
func (s *Session) FragmentSize() int { return s.fragmentSize }

// WindowSize is the negotiated window size.
func (s *Session) WindowSize() int { return s.window.size }

// Closed is closed when the session closes — matter.js `closed`
// (BtpSessionHandler.ts:62-65). A suspended session does not close it.
func (s *Session) Closed() <-chan struct{} { return s.closed }

// OnStall gives a central's transport the chance to save a connection on which
// the peer went silent right after the handshake. matter.js reports peripherals
// that do so with large segments and names no cause (BtpSessionHandler.ts:73-74),
// so this is for sessions with more than the smallest. f gets every message the
// peer has not acknowledged, in the order they were sent, and the session is
// suspended: f may open another one on the connection, or not. Without an f the session closes, as at any other timeout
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
	return s.state == sessionStalled
}

// HandleIncoming takes one BTP packet from the GATT layer and hands every
// completed Matter message to [Callbacks].Message. Ignored on an inactive
// session. On any error the session closes; a protocol violation is then
// swallowed, every other error returned.
func (s *Session) HandleIncoming(data []byte) error {
	msg, done, err := s.receive(data)
	if err == nil && done {
		err = s.cb.Message(msg)
	}
	if err == nil {
		// The peer's acknowledgement may have made room for queued segments,
		// and its packet may have left it few places.
		err = s.flush()
	}
	if err == nil {
		return nil
	}
	s.log.Warn("matter.btp.rx_error", slog.Any("err", err))
	if cerr := s.close(CloseProtocolError); cerr != nil {
		return cerr
	}
	var pe *ProtocolError
	if errors.As(err, &pe) {
		return nil
	}
	return err
}

// receive judges one packet and takes what it carries; done reports that it
// completed msg.
func (s *Session) receive(data []byte) (msg []byte, done bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionOpen {
		s.log.Debug("matter.btp.rx_inactive")
		return nil, false, nil
	}
	if len(data) > s.fragmentSize {
		// Apple seems to read the ATT_MTU as the size of one ATT packet, by
		// matter.js's comment
		// (packages/protocol/src/ble/BtpSessionHandler.ts:264-275 at
		// effbe2151): three bytes over are accepted.
		if len(data) > s.fragmentSize+3 {
			return nil, false, protocolError(fmt.Sprintf("a packet of %d bytes, segments have %d at most", len(data), s.fragmentSize))
		}
		s.log.Warn("matter.btp.rx_oversized", slog.Int("bytes", len(data)), slog.Int("fragment_size", s.fragmentSize))
	}
	pk, err := DecodePacket(data)
	if err != nil {
		return nil, false, err
	}
	if pk.Header.IsHandshakeRequest || pk.Header.HasManagementOpcode {
		return nil, false, protocolError("a handshake packet inside a session")
	}
	if len(pk.Payload.SegmentPayload) == 0 && !pk.Header.HasAckNumber {
		return nil, false, protocolError("a packet with neither a segment nor an ack")
	}
	if err := s.window.receive(pk.Payload.SequenceNumber); err != nil {
		return nil, false, err
	}
	s.mayStall, s.unheard = false, nil
	if !s.sendAck.running() {
		s.sendAck.start()
	}
	if ack := pk.Payload.AckNumber; ack != nil {
		if err := s.window.acknowledge(*ack); err != nil {
			return nil, false, err
		}
		s.ackReceived.stop()
		if s.window.inFlight() > 0 {
			s.ackReceived.start()
		}
	}
	return s.incoming.add(pk)
}

// Send fragments one Matter message into BTP segments and sends what the
// peer's window allows now. The rest goes out as acknowledgements reopen the
// window.
func (s *Session) Send(msg []byte) error {
	if err := s.enqueue(msg); err != nil {
		return err
	}
	return s.flush()
}

func (s *Session) enqueue(msg []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.state != sessionOpen:
		return &FlowError{Message: "BTP session is not active"}
	case len(msg) == 0:
		return &FlowError{Message: "an empty message cannot be sent"}
	case len(msg) > 0xFFFF:
		// The message length field is 16 bits (BtpCodec.ts:182).
		return &FlowError{Message: fmt.Sprintf("BTP message of %d bytes exceeds the 16-bit message length", len(msg))}
	case len(s.queue) >= maxQueuedMessages:
		return &FlowError{Message: fmt.Sprintf("BTP send queue holds %d messages the peer has not made room for", len(s.queue))}
	}
	data := slices.Clone(msg)
	if s.mayStall {
		s.unheard = append(s.unheard, data)
	}
	s.queue = append(s.queue, outgoing{data: data})
	return nil
}

// sendOwedAck is the end of the send-ack timer.
func (s *Session) sendOwedAck() {
	s.mu.Lock()
	s.ackDue = true
	s.mu.Unlock()
	if err := s.flush(); err != nil {
		s.log.Warn("matter.btp.standalone_ack_failed", slog.Any("err", err))
	}
}

// flush writes what is due until nothing is, or leaves it to the call that is
// writing already. A failed write ends the session, because its sequence
// number is spent whether or not the packet arrived; the error is the
// caller's, unless the peer is gone or the session had ended before. Nobody
// writes after it.
func (s *Session) flush() error {
	s.mu.Lock()
	busy := s.writing
	s.writing = true
	s.mu.Unlock()
	if busy {
		return nil
	}
	for {
		packet, segment, err := s.nextPacket()
		if packet == nil {
			return err
		}
		if err := s.cb.Write(packet); err != nil {
			return s.writeFailed(err)
		}
		s.written(segment)
	}
}

// nextPacket is the packet that is due, a segment before an acknowledgement
// alone, or nil. With nil the caller's turn to write is over, in the same step
// that found nothing, so work put down later finds nobody writing.
//
// The number and the acknowledgement are taken before the write. What the peer
// sends during it is a further acknowledgement with a send-ack timer of its
// own (BD-Matter-BTP-AckDuringAckWrite).
func (s *Session) nextPacket() (packet []byte, segment bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	open := s.state == sessionOpen && s.window.room()
	owed := s.window.owed() > 0
	segment = open && len(s.queue) > 0
	alone := open && owed && (s.ackDue || s.window.low())
	if !segment && !alone {
		s.writing, s.ackDue = false, false
		return nil, false, nil
	}
	var pk Packet
	if segment {
		pk = s.queue[0].cut(s.fragmentSize, owed)
	}
	pk.Header.HasAckNumber = owed
	pk.Payload.SequenceNumber, pk.Payload.AckNumber = s.window.next()
	if owed {
		s.sendAck.stop()
	}
	// What arrives while a segment is written is acknowledged right after the
	// segments: its timer may run out during the writes.
	s.ackDue = segment
	packet, err = EncodePacket(pk)
	if err != nil {
		s.writing = false
	}
	return packet, segment, err
}

// written accounts for a packet that went out, unless the session ended during
// the write: then the connection may be another's.
func (s *Session) written(segment bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionOpen {
		return
	}
	if !s.ackReceived.running() {
		s.ackReceived.start()
	}
	if !segment {
		return
	}
	if s.role == RoleCentral {
		// Segments restart the central's idle timer, acknowledgements do not
		// (BtpSessionHandler.ts:518-524).
		// It is the "Central Device Idle Timer" (BtpSessionHandler.ts:48): a peripheral
		// session runs none, so a central that completed the
		// handshake and then goes silent is not bounded here. Above
		// this package the bridge bounds it — a BLE connection that
		// carries neither a secure session nor a PASE handshake in
		// flight is dropped every ConnRspTimeout (bridge/ble.go
		// watchBLEPASE) until a secure session runs; a session over
		// BLE is a commissioning one (a node with a fabric is never
		// on the radio, ADR 0031), bounded from then on by the
		// commissioning window and its fail-safe.
		s.idle.start()
	}
	// A message holds its place in the queue until its last segment is out.
	if m := s.queue[0]; m.sent == len(m.data) {
		s.queue = slices.Delete(s.queue, 0, 1)
	}
}

func (s *Session) writeFailed(err error) error {
	s.mu.Lock()
	open := s.state == sessionOpen
	s.mu.Unlock()
	if !open {
		s.log.Debug("matter.btp.write_failed_after_end", slog.Any("err", err))
		return nil
	}
	gone := errors.Is(err, ErrDisconnected)
	reason := CloseIndicateFailed
	if gone {
		reason = CloseRemoteDisconnected
	}
	if cerr := s.close(reason); cerr != nil {
		s.log.Debug("matter.btp.close_after_write_failed", slog.Any("err", cerr))
	}
	if gone {
		s.log.Debug("matter.btp.write_disconnected", slog.Any("err", err))
		return nil
	}
	return err
}

// Close closes the session: timers stopped, the BLE connection dropped, Closed
// closed. The session is closed whether or not the disconnect succeeds; its
// error is returned.
func (s *Session) Close() error { return s.close("") }

// close closes the session for reason; the first reason stays.
func (s *Session) close(reason CloseReason) error {
	s.mu.Lock()
	if s.reason == "" {
		s.reason = reason
	}
	ended := s.endLocked(sessionClosed)
	s.mu.Unlock()
	if !ended {
		return nil
	}
	s.log.Debug("matter.btp.close", slog.String("role", s.role.String()))
	defer close(s.closed)
	return s.cb.Disconnect()
}

// Suspend makes room for another session on the same connection. So neither
// Closed nor Disconnect tells anybody of an end
// (BtpSessionHandler.ts:579-586).
func (s *Session) Suspend() {
	s.mu.Lock()
	s.endLocked(sessionSuspended)
	s.mu.Unlock()
}

// endLocked ends an open session and reports whether this call did.
func (s *Session) endLocked(to sessionState) bool {
	if s.state != sessionOpen {
		return false
	}
	s.state = to
	s.sendAck.stop()
	s.ackReceived.stop()
	s.idle.stop()
	s.queue, s.unheard = nil, nil
	return true
}

func (s *Session) idleTimedOut() {
	s.log.Info("matter.btp.idle_timeout", slog.String("role", s.role.String()))
	_ = s.Close()
}

// ackTimedOut is the end of the ack-received timer: the session closes, or
// reports a stall ([Session.OnStall]).
func (s *Session) ackTimedOut() {
	s.mu.Lock()
	if s.state != sessionOpen || s.window.inFlight() == 0 {
		s.mu.Unlock()
		return
	}
	replay, observer := s.unheard, s.onStall
	stalled := len(replay) > 0 && observer != nil
	if stalled {
		s.endLocked(sessionStalled)
	}
	s.mu.Unlock()
	if stalled {
		s.log.Debug("matter.btp.stall", slog.Int("fragment_size", s.fragmentSize))
		observer(replay)
		return
	}
	s.log.Warn("matter.btp.ack_timeout")
	_ = s.close(CloseAckTimeout)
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
