// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package btp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/clock"
)

// GATTConnection is one central's GATT connection to the Matter service,
// as the peripheral sees it: what [Accept] serves a BTP session on. It is
// the method set of the host port contract.BLEConnection, which every
// implementation of that port satisfies; it is restated here because the
// transport layer sits below the port contracts (script/archcheck).
type GATTConnection interface {
	// Remote names the central.
	Remote() string
	// OnWrite receives every C1 write, in order.
	OnWrite(func(value []byte))
	// OnSubscribe receives the C2 subscription with the ATT_MTU.
	OnSubscribe(func(attMTU int))
	// OnUnsubscribe receives the end of the C2 subscription.
	OnUnsubscribe(func())
	// Indicate sends an indication on C2 and returns once the central
	// confirmed it.
	Indicate(ctx context.Context, value []byte) error
	// Disconnect drops the connection, bounded by ctx.
	Disconnect(ctx context.Context) error
	// Disconnected is closed when the connection is gone.
	Disconnected() <-chan struct{}
}

// ErrNoConnection is returned by [Accept] for a nil connection or a nil
// open function.
var ErrNoConnection = errors.New("btp: nil GATT connection or open function")

// Accept serves the peripheral's side of the Matter GATT service on c —
// matter.js BlenoBleServer (packages/nodejs-ble/src/BlenoBleServer.ts at
// effbe2151), with the platform cut away. It registers its handlers on c
// and returns at once:
//
//   - The accept starts the handshake timer of [ConnRspTimeout]: a central
//     that has not completed the handshake — its C2 subscription has not
//     started the session — when it ends is disconnected, a silent one
//     included. Ahead of matter.js, whose accept handler starts no timer
//     (BlenoBleServer.ts:202-206; its timer starts at the handshake request, :271), so a central that never writes holds the
//     connection; review II, R2-P1-req-07, owner decision 31.
//   - A C1 write of a handshake request (a 9-byte value starting 0x65 0x6C)
//     is kept (:269-277); the central must subscribe C2 before the timer
//     the accept started ends, or the connection is dropped (:160-162,
//     :433-436; BleConsts.ts:59). A request does not start the timer
//     again, so a central that repeats it does not extend the bound, and
//     one written on an open session, which matter.js keeps (its TODO at
//     BlenoBleServer.ts:277), changes nothing (review II, R2-P6-fsm-0205,
//     R2-P6-fsm-0206). Any other C1 write feeds the session; one without a
//     session is refused (:278-288).
//   - The C2 subscription starts the session from the kept request, its
//     segment size bounded by the ATT_MTU less the 3-byte ATT header
//     (:301-347) — refused before a handshake request and while a
//     session runs (:302-309). The session's handshake response and
//     every later packet go out as indications, each complete once the
//     central confirmed it (:318-324, :349-356). The accept timer also
//     drops a central that never confirms the handshake response (review
//     II, R2-P6-fsm-0204); a C1 write that arrives while the response
//     waits, waits for the session.
//     A kept request that states a window of 0 starts no session and
//     drops the connection — connectedhomeip's rule, not matter.js's
//     ([NewPeripheral]).
//   - open receives the connection once the session is established, before
//     any of its messages, and returns the receiver of every reassembled
//     Matter message, in order (:330-336); nil drops them. The central's
//     writes wait until open returns; it may use or close the connection.
//   - The end of the C2 subscription closes the session and drops the
//     connection (:93-96, :481-495); so does the session's own close — a
//     missed acknowledgement, a protocol violation (:326-327). A dropped
//     connection closes the session (:208-226).
//
// A refused write or subscription is logged: the platform has answered
// the central's GATT operation already (matter.js answers a refused write
// with RESULT_UNLIKELY_ERROR, BlenoBleServer.ts:63-69, which a platform that delivers C1
// over a socket cannot). opts paces the timer and the session and names
// the logger.
func Accept(c GATTConnection, open func(conn *Conn) (handle func(msg []byte)), opts Options) error {
	if c == nil || open == nil {
		return ErrNoConnection
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &gattServer{c: c, open: open, opts: opts, clock: clock.Or(opts.TimeSource), log: opts.Logger, ctx: ctx, cancel: cancel}
	s.observe(Event{Kind: EventConnected})
	s.mu.Lock()
	s.timer = s.clock.AfterFunc(ConnRspTimeout, s.handshakeTimedOut)
	s.mu.Unlock()
	c.OnWrite(s.written)
	c.OnSubscribe(s.subscribed)
	c.OnUnsubscribe(func() { s.end(CloseCentralUnsubscribed, gattOpen) })
	go func() {
		<-c.Disconnected()
		cancel() // also when an end of this side is under way and waits for the platform
		s.end(CloseRemoteDisconnected, gattOpen)
	}()
	return nil
}

// gattPhase is how far a connection has come. It only moves forward.
type gattPhase uint8

const (
	// gattHandshake: no C2 subscription has begun a session yet.
	gattHandshake gattPhase = iota
	// gattOpening: the subscription negotiates the session, whose handshake
	// response waits for the central's confirmation.
	gattOpening
	// gattOpen: the session runs.
	gattOpen
	// gattEnded: the connection is over.
	gattEnded
)

// gattServer serves one central's connection. It runs no loop of its own:
// the platform's callbacks are answered on their goroutines, a write only
// once it is delivered, so a loop would be asked and waited for at each and
// be no more than the lock.
type gattServer struct {
	c     GATTConnection
	open  func(conn *Conn) (handle func(msg []byte))
	opts  Options
	clock clock.Clock
	log   *slog.Logger
	// ctx ends with the connection: an indication waiting for its
	// confirmation gives up.
	ctx    context.Context
	cancel context.CancelFunc

	// mu guards the fields below. It is held across no call to the
	// platform, the session, the observer or open.
	mu    sync.Mutex
	phase gattPhase
	// timer bounds the phases before gattOpen.
	timer clock.Timer
	// request is the handshake request the subscription will answer.
	request []byte
	// served is made once, by the subscription that leaves gattHandshake, and
	// closed when that is through: a write waits for it, so that what the
	// central sends right after its confirmation finds the session and its
	// receiver.
	served  chan struct{}
	session *Session
}

// observe hands e to [Options].Observer, stamped and named.
func (s *gattServer) observe(e Event) {
	if s.opts.Observer == nil {
		return
	}
	e.At, e.Peer = s.clock.Now(), s.c.Remote()
	s.opts.Observer.ObserveBTP(e)
}

// refuse logs a GATT operation that does not fit the connection's phase.
func (s *gattServer) refuse(event, why string) {
	s.log.Warn(event, slog.String("peer", s.c.Remote()), slog.Any("err", &FlowError{Message: why}))
}

// isHandshakeRequest tells a handshake request from a session's packet by
// its first two bytes and its length (BlenoBleServer.ts:269).
func isHandshakeRequest(data []byte) bool {
	return len(data) == 9 && data[0] == 0x65 && data[1] == 0x6c
}

// written takes a C1 write: a handshake request is kept for the
// subscription, anything else is the session's.
func (s *gattServer) written(data []byte) {
	data = slices.Clone(data)
	request := isHandshakeRequest(data)
	s.mu.Lock()
	if served := s.served; served != nil {
		s.mu.Unlock()
		<-served
		s.mu.Lock()
	}
	// The hold that finds no subscription under way, or found the one there
	// is through, is the one that decides: a write that let go in between
	// could meet a session whose receiver is not set yet.
	phase, session := s.phase, s.session
	if request && phase == gattHandshake {
		s.request = data
	}
	s.mu.Unlock()
	switch {
	case phase == gattEnded:
	case request:
		s.log.Debug("matter.btp.handshake_request", slog.String("peer", s.c.Remote()))
		if req, err := DecodeHandshakeRequest(data); err == nil {
			s.observe(Event{Kind: EventHandshakeRequest, Versions: req.Versions, RequestMTU: req.ATTMTU, Window: int(req.ClientWindowSize)})
		}
	case session == nil:
		s.refuse("matter.btp.c1_refused", "C1 write before the C2 subscription and no handshake request")
	default:
		if err := session.HandleIncoming(data); err != nil {
			s.log.Info("matter.btp.rx_failed", slog.String("peer", s.c.Remote()), slog.Any("err", err))
		}
	}
}

// subscribed takes a C2 subscription: with a handshake request kept it
// begins the session, or ends the connection when the request opens none.
func (s *gattServer) subscribed(attMTU int) {
	s.mu.Lock()
	phase, request := s.phase, s.request
	if phase != gattHandshake || request == nil {
		s.mu.Unlock()
		switch phase {
		case gattHandshake:
			s.refuse("matter.btp.c2_refused", "C2 subscription without a handshake request")
		case gattOpening, gattOpen:
			s.refuse("matter.btp.c2_refused", "C2 subscription while a session runs on this connection")
		case gattEnded:
		}
		return
	}
	served := make(chan struct{})
	defer close(served)
	s.phase, s.served, s.request = gattOpening, served, nil
	s.mu.Unlock()

	// The receiver is set before served is closed, and the session gets no
	// packet before that.
	var handle func(msg []byte)
	// An ATT_MTU leaves its 3-byte header less for the packet
	// (BlenoBleServer.ts:314).
	session, err := NewPeripheral(attMTU-3, request, Callbacks{
		Write:      s.indicate,
		Disconnect: s.sessionClosed,
		Message: func(msg []byte) error {
			if handle != nil {
				handle(msg)
			}
			return nil
		},
	}, s.opts)
	if err != nil {
		s.log.Warn("matter.btp.session_failed", slog.String("peer", s.c.Remote()), slog.Any("err", err))
		reason := CloseProtocolError
		if errors.Is(err, ErrVersion) {
			reason = CloseIncompatibleVersions
		}
		s.end(reason, gattOpen)
		return
	}
	if !s.begin(session) {
		_ = session.Close() // the connection ended while the response waited
		return
	}
	handle = s.open(NewConn(session, Addr{Peripheral: s.c.Remote()}))
	s.observe(Event{Kind: EventSession, LinkMTU: attMTU, SegmentSize: session.FragmentSize(), Window: session.WindowSize()})
}

// begin makes session the connection's, false when the connection has ended.
func (s *gattServer) begin(session *Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase != gattOpening {
		return false
	}
	s.phase, s.session = gattOpen, session
	s.timer.Stop()
	return true
}

// indicate is the session's way out: an indication on C2, complete with the
// central's confirmation (BlenoBleServer.ts:318-324). One the connection's
// end cut short is [ErrDisconnected], which ends the session without an
// error.
func (s *gattServer) indicate(packet []byte) error {
	err := s.c.Indicate(s.ctx, packet)
	if err == nil {
		return nil
	}
	select {
	case <-s.c.Disconnected():
	case <-s.ctx.Done():
	default:
		return err
	}
	return fmt.Errorf("%w: %w", ErrDisconnected, err)
}

// handshakeTimedOut ends a connection that has no session yet.
func (s *gattServer) handshakeTimedOut() {
	if s.end(CloseHandshakeTimeout, gattOpening) {
		s.log.Warn("matter.btp.handshake_timeout", slog.String("peer", s.c.Remote()))
	}
}

// sessionClosed follows a session that closed, on a goroutine of its own:
// the end closes the session, whose call this is.
func (s *gattServer) sessionClosed() error {
	go s.end("", gattOpen)
	return nil
}

// end ends the connection for reason, or for the session's own when reason
// is empty, unless its phase is past last. It reports whether it did: the
// first end is the one the observer hears of.
func (s *gattServer) end(reason CloseReason, last gattPhase) bool {
	s.mu.Lock()
	if s.phase > last {
		s.mu.Unlock()
		return false
	}
	s.phase = gattEnded
	s.timer.Stop()
	session := s.session
	s.mu.Unlock()
	if reason != CloseRemoteDisconnected {
		// The end comes from a timer, the peer or the session, none of which
		// has a context for it; the platform bounds its own wait.
		if err := s.c.Disconnect(context.Background()); err != nil {
			s.log.Debug("matter.btp.disconnect_failed", slog.String("peer", s.c.Remote()), slog.Any("err", err))
		}
	}
	// After a Disconnect that failed the link is still up, and nothing else
	// would end an indication's wait (R2-C2-fsm-0205).
	s.cancel()
	if session != nil {
		_ = session.Close()
	}
	if reason == "" {
		reason = session.closeReason()
	}
	if reason == "" {
		reason = CloseAppClosed
	}
	s.observe(Event{Kind: EventClosed, Reason: reason})
	return true
}
