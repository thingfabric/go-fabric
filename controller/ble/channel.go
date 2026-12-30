// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/nodejs-ble/src/NobleBleChannel.ts (matter.js) — pin lifts are followed function by function.

package ble

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/btp"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// ErrHandshakeTimeout is a peripheral that sent no BTP handshake response
// within btp.ConnRspTimeout — matter.js's BleError("Handshake Response
// not received", packages/nodejs-ble/src/NobleBleChannel.ts:650-661).
var ErrHandshakeTimeout = errors.New("ble: BTP handshake response not received")

// ErrChannelClosed is the cause a PASE session over a lost channel is
// closed with — matter.js BleChannelClosedError
// (packages/protocol/src/ble/Ble.ts:25-30). It wraps btp.ErrDisconnected,
// so the commissioning flow reads it as a channel drop. [Channel.Send]
// returns it for a message the channel can no longer carry.
var ErrChannelClosed = fmt.Errorf("ble: commissioning channel closed: %w", btp.ErrDisconnected)

// ATTMTUSettleTimeout is how long [Dial] waits for a pending ATT_MTU
// exchange before it sizes the BTP segment without it — matter.js
// ATT_MTU_SETTLE_TIMEOUT (packages/nodejs-ble/src/NobleBleChannel.ts:40-41
// at 2fc8945be).
const ATTMTUSettleTimeout = 2 * time.Second

// DisconnectTimeout bounds each C2 unsubscribe: a GATT stack can leave
// the operation pending when the peripheral vanished without a disconnect
// event — matter.js BLE_DISCONNECT_TIMEOUT
// (packages/nodejs-ble/src/NobleBleChannel.ts:38 at 2fc8945be) and its
// unsubscribeC2 (:575-590), which runs the unsubscribe under it (:581).
const DisconnectTimeout = 5 * time.Second

// dialAttempts is how often [Dial] tries to open a channel
// (NobleBleChannel.ts:152-160 at 2fc8945be).
const dialAttempts = 3

// disconnectSettleTimeout is what a failed attempt's link gets to end, beyond
// [DisconnectTimeout], before the next attempt is given up
// (NobleBleChannel.ts:211 at 2fc8945be).
const disconnectSettleTimeout = time.Minute

// notRetriedError is an error [NotRetried] marked.
type notRetriedError struct{ err error }

func (e *notRetriedError) Error() string { return e.err.Error() }
func (e *notRetriedError) Unwrap() error { return e.err }

// NotRetried marks err, a failure of [Central.Connect] or of a [Connection],
// as one [Dial] returns at once instead of trying again. The error reads and
// unwraps as err; nil stays nil.
func NotRetried(err error) error {
	if err == nil {
		return nil
	}
	return &notRetriedError{err: err}
}

// DialOptions configure [Dial]; the zero value is the system clock, no
// log, the default session parameters and the segment size the ATT_MTU
// gives.
type DialOptions struct {
	// Version is the profile of the Matter version the controller speaks;
	// required (exchange.ErrNoVersion).
	Version *schema.VersionProfile
	// Clock paces the BTP timers, the handshake timeout and the channel's
	// exchanges.
	Clock clock.Clock
	// Logger receives the channel's diagnostics.
	Logger *slog.Logger
	// LocalParameters are our session parameters in PASE.
	LocalParameters *sessionparams.Parameters
	// Tracer receives the spans of the channel's exchange manager — the
	// PASE handshake over the channel; nil traces nothing.
	Tracer contract.Tracer
}

// Channel is a BTP session to one peripheral as a commissioning channel:
// the exchange manager whose one carrier is the session, reliable, so no
// MRP runs — matter.js NobleBleChannel
// (packages/nodejs-ble/src/NobleBleChannel.ts:672-1024 at 2fc8945be) under
// the ExchangeManager it feeds. It satisfies commissioner.Channel.
//
// The session behind the channel is replaceable: a peripheral that
// completes the handshake and then answers no BTP packet before the
// acknowledgement timeout is given a fresh session at the minimum segment
// size, once, with the unacknowledged messages replayed — matter.js's
// renegotiation (NobleBleChannel.ts:866-920 at 2fc8945be), an interop
// workaround its session documents as having no basis in the
// specification (packages/protocol/src/ble/BtpSessionHandler.ts:67-84 at
// 2fc8945be). Every [Channel.Send] waits for a renegotiation in flight; a
// renegotiation that fails closes the channel. See
// BD-Matter-BTP-RenegotiationAfterStall.
type Channel struct {
	peripheral Peripheral
	conn       Connection
	mgr        *exchange.Manager
	route      route.Route
	log        *slog.Logger
	clock      clock.Clock
	// gattCtx is the context of the session's GATT operations; they
	// outlive Dial's context.
	gattCtx context.Context
	// life ends when the channel closes or is lost; the renegotiation
	// handshake runs under it (NobleBleChannel.ts:730 #lifetime at
	// 2fc8945be) and a Send parked on a renegotiation wakes on it.
	life *lifetime

	// mu guards session, btpConn, c2, swapped, renegotiation, closing and
	// lost.
	mu      sync.Mutex
	session *btp.Session
	btpConn *btp.Conn
	// c2 is the C2 subscription's handler (NobleBleChannel.ts:848 #c2DataHandler).
	c2 *handshakeState
	// swapped is closed when session is replaced, so watch re-reads it.
	swapped chan struct{}
	// renegotiation is what Send waits on: nil before the first one, closed
	// when it is over (NobleBleChannel.ts:870-872 at 2fc8945be).
	renegotiation chan struct{}
	// stallReported is closed when the first stall report arrived, so a
	// Send that met the suspended session before it can wait for the
	// renegotiation it starts.
	stallReported chan struct{}
	closing       bool
	// lost is the session closed or the connection gone
	// (NobleBleChannel.ts:832-836, :934-936 at 2fc8945be).
	lost bool

	// released is the GATT connection given up: C2 unsubscribed and the
	// connection dropped, by the session's close or by Close.
	released atomic.Bool

	closeOnce sync.Once
	closed    chan struct{}
	// watched is closed when watch returned; Close waits for it.
	watched chan struct{}
}

// lifetime is the channel's lifetime context and its cancel, behind one
// pointer so Channel stays comparable.
type lifetime struct {
	ctx context.Context
	end context.CancelFunc
}

// handshakeState routes C2 data: to the handshake until the response
// arrived, to the session afterwards (NobleBleChannel.ts:611-622,
// :839-849 at 2fc8945be); detached, it drops everything (:852-857
// #detachDataHandler). Each handshake has its own.
type handshakeState struct {
	// mu guards session and detached.
	mu       sync.Mutex
	session  *btp.Session
	detached bool
	response chan []byte
	log      *slog.Logger
	address  string
}

func newHandshakeState(log *slog.Logger, address string) *handshakeState {
	return &handshakeState{response: make(chan []byte, 1), log: log, address: address}
}

// attach routes C2 data to s from now on.
func (h *handshakeState) attach(s *btp.Session) {
	h.mu.Lock()
	h.session = s
	h.mu.Unlock()
}

// detach drops every C2 datum from now on.
func (h *handshakeState) detach() {
	h.mu.Lock()
	h.detached = true
	h.mu.Unlock()
}

func (h *handshakeState) onC2(data []byte) {
	h.mu.Lock()
	s, detached := h.session, h.detached
	h.mu.Unlock()
	if detached {
		h.log.Debug("matter.ble.c2_after_detach", slog.String("address", h.address))
		return
	}
	if s == nil {
		if btp.IsHandshakeResponse(data) {
			select {
			case h.response <- append([]byte(nil), data...):
			default:
			}
			return
		}
		h.log.Debug("matter.ble.c2_before_handshake", slog.String("address", h.address))
		return
	}
	if err := s.HandleIncoming(data); err != nil {
		h.log.Info("matter.ble.rx_error", slog.String("address", h.address), slog.Any("err", err))
	}
}

// Dial opens the commissioning channel to p — matter.js
// NobleBleChannel.create (NobleBleChannel.ts:672-717) and
// performBtpHandshake (:595-670): the GATT connection, the segment size
// from the ATT_MTU (a pending exchange awaited for [ATTMTUSettleTimeout]
// when the connection reports one, the minimum while it stays unknown),
// the handshake request (versions, segment size, the maximum window)
// written on C1, C2 subscribed, the handshake response awaited for
// btp.ConnRspTimeout, then the central's BTP session on C1 and C2. A lost
// GATT connection closes the session and the channel.
//
// It makes up to three attempts, connection and handshake together, and
// returns the last one's error. They follow each other at once; only the link
// of a failed one has to have ended. All of them run under ctx, whose end is
// returned without another attempt, as is an error marked with [NotRetried].
// Mirrors matter.js NobleBleCentralInterface #openChannel
// (NobleBleChannel.ts:107-489 at 2fc8945be).
func Dial(ctx context.Context, central Central, p Peripheral, opts DialOptions) (*Channel, error) {
	if opts.Version == nil {
		return nil, exchange.ErrNoVersion
	}
	if opts.Clock == nil {
		opts.Clock = clock.System{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("ble: connect %s: %w", p.Address, err)
		}
		c, conn, err := open(ctx, central, p, opts)
		if err == nil {
			return c, nil
		}
		if conn != nil {
			_ = conn.Disconnect()
		}
		if ended := ctx.Err(); ended != nil && !errors.Is(err, ended) {
			return nil, fmt.Errorf("ble: connect %s: %w: %w", p.Address, ended, err)
		}
		var final *notRetriedError
		if ctx.Err() != nil || errors.As(err, &final) {
			return nil, err
		}
		if attempt == dialAttempts {
			return nil, fmt.Errorf("ble: %s: no channel in %d attempts: %w", p.Address, dialAttempts, err)
		}
		opts.Logger.InfoContext(ctx, "matter.ble.dial_again", slog.String("address", p.Address), slog.Int("attempt", attempt), slog.Any("err", err))
		if conn != nil {
			if err := awaitDisconnected(ctx, conn, opts.Clock, p.Address, err); err != nil {
				return nil, err
			}
		}
	}
}

// awaitDisconnected waits for the link of a failed attempt to end, which cause
// ended: a peripheral still connected takes no new connection. A link that
// stays past [DisconnectTimeout] and disconnectSettleTimeout ends the dial
// (NobleBleChannel.ts:415, :463-467, :211-217 at 2fc8945be).
func awaitDisconnected(ctx context.Context, conn Connection, clk clock.Clock, address string, cause error) error {
	expired := make(chan struct{})
	t := clk.AfterFunc(DisconnectTimeout+disconnectSettleTimeout, func() { close(expired) })
	defer t.Stop()
	select {
	case <-conn.Disconnected():
		return nil
	case <-ctx.Done():
		return fmt.Errorf("ble: connect %s: %w", address, ctx.Err())
	case <-expired:
		return fmt.Errorf("ble: %s: the failed connection did not end: %w", address, cause)
	}
}

// open is one attempt of [Dial]. A failure after the connection opened returns
// that connection, for Dial to drop.
func open(ctx context.Context, central Central, p Peripheral, opts DialOptions) (*Channel, Connection, error) {
	conn, err := central.Connect(ctx, p)
	if err != nil {
		return nil, nil, fmt.Errorf("ble: connect %s: %w", p.Address, err)
	}
	// A peripheral that accepted the connection has answered: a race
	// attempt dialling it keeps its place through the BTP handshake
	// (discovery.AttemptAnswered does nothing outside a race).
	discovery.AttemptAnswered(ctx)
	segment, err := segmentSizeFor(ctx, conn, opts.Clock, opts.Logger, p.Address)
	if err != nil {
		return nil, conn, err
	}
	h := newHandshakeState(opts.Logger, p.Address)
	resp, err := handshake(ctx, conn, h, segment, opts.Clock)
	if err != nil {
		return nil, conn, err
	}
	c := &Channel{
		peripheral: p, conn: conn, log: opts.Logger, clock: opts.Clock, c2: h,
		swapped: make(chan struct{}), stallReported: make(chan struct{}), closed: make(chan struct{}),
		watched: make(chan struct{}),
	}
	// The route the manager names the peer by: the sessions on it run
	// no MRP (BTP is reliable, matter.js Ble.ts:46).
	c.route = route.BLE(p.Address)
	// The session's GATT operations outlive Dial's context.
	c.gattCtx = context.WithoutCancel(ctx)
	c.life = &lifetime{}
	c.life.ctx, c.life.end = context.WithCancel(c.gattCtx)
	session, err := c.adoptSession(resp, segment)
	if err != nil {
		c.life.end()
		return nil, conn, err
	}
	c.mgr, err = exchange.NewManager(c, exchange.Config{Version: opts.Version, Clock: opts.Clock, Logger: opts.Logger, LocalParameters: opts.LocalParameters, Tracer: opts.Tracer})
	if err != nil {
		c.life.end()
		_ = session.Close()
		close(c.watched)
		return nil, nil, NotRetried(err)
	}
	h.attach(session)
	go c.watch()
	return c, nil, nil
}

// segmentSizeFor sizes the BTP segment for the whole session, from the
// connection's ATT_MTU (attMtuOf and create, NobleBleChannel.ts:528-569,
// :681-692 at 2fc8945be). Where the platform announces the MTU late
// ([MTUExchange]), it gives it [ATTMTUSettleTimeout] and otherwise falls back
// to 20 bytes; only ctx ending is an error.
func segmentSizeFor(ctx context.Context, conn Connection, clk clock.Clock, log *slog.Logger, address string) (int, error) {
	mtu := conn.ATTMTU()
	if mtu <= 0 {
		if x, ok := conn.(MTUExchange); ok {
			if err := ctx.Err(); err != nil {
				return 0, fmt.Errorf("ble: %s: ATT_MTU wait: %w", address, err)
			}
			expired := make(chan struct{})
			t := clk.AfterFunc(ATTMTUSettleTimeout, func() { close(expired) })
			select {
			case <-x.ATTMTUExchanged():
				mtu = conn.ATTMTU()
			case <-expired:
			case <-conn.Disconnected():
			case <-ctx.Done():
				t.Stop()
				return 0, fmt.Errorf("ble: %s: ATT_MTU wait: %w", address, ctx.Err())
			}
			t.Stop()
		}
	}
	if mtu <= 0 {
		log.InfoContext(ctx, "matter.ble.att_mtu_unknown", slog.String("address", address), slog.Int("fragment_size", btp.MinimumATTMTU))
		return btp.MinimumATTMTU, nil
	}
	segment := btp.SegmentSizeFromATTMTU(mtu)
	log.DebugContext(ctx, "matter.ble.segment_size", slog.String("address", address), slog.Int("fragment_size", segment), slog.Int("att_mtu", mtu))
	return segment, nil
}

// unsubscribeC2 is matter.js unsubscribeC2
// (packages/nodejs-ble/src/NobleBleChannel.ts:575-590 at 2fc8945be): the
// unsubscribe under [DisconnectTimeout] on the clock, so a peripheral that
// vanished without a disconnect event cannot hold the caller.
func unsubscribeC2(ctx context.Context, conn Connection, c clock.Clock) error {
	bounded, cancel := clock.WithTimeout(ctx, c, DisconnectTimeout)
	defer cancel()
	err := conn.UnsubscribeC2(bounded)
	if err != nil && ctx.Err() == nil && bounded.Err() != nil {
		return fmt.Errorf("ble: unsubscribe C2 not completed within %v: %w", DisconnectTimeout, err)
	}
	return err
}

// handshake is performBtpHandshake (NobleBleChannel.ts:595-670 at
// 2fc8945be). The C1 write and the C2 subscribe run under the
// btp.ConnRspTimeout attempt as the response wait does (:604-608,
// :635-643), so a write that never completes ends in
// [ErrHandshakeTimeout]. A context that ends meanwhile is the caller's
// abort (:647-649).
func handshake(ctx context.Context, conn Connection, h *handshakeState, segment int, c clock.Clock) ([]byte, error) {
	req := btp.EncodeHandshakeRequest(btp.HandshakeRequest{Versions: btp.SupportedVersions, ATTMTU: uint16(segment), ClientWindowSize: btp.MaximumWindowSize}) //nolint:gosec // a segment size, at most 244
	attempt, cancel := clock.WithTimeout(ctx, c, btp.ConnRspTimeout)
	defer cancel()
	// timedOut abandons the handshake whose attempt expired: C2
	// unsubscribed while the connection is up (NobleBleChannel.ts:654-656 at
	// 2fc8945be).
	timedOut := func() ([]byte, error) {
		select {
		case <-conn.Disconnected():
		default:
			_ = unsubscribeC2(context.WithoutCancel(ctx), conn, c)
		}
		return nil, ErrHandshakeTimeout
	}
	if err := conn.WriteC1(attempt, req); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ble: %s: BTP handshake: %w", h.address, ctx.Err())
		}
		if attempt.Err() != nil {
			return timedOut()
		}
		return nil, fmt.Errorf("ble: write the BTP handshake request: %w", err)
	}
	if err := conn.SubscribeC2(attempt, h.onC2); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ble: %s: BTP handshake: %w", h.address, ctx.Err())
		}
		if attempt.Err() != nil {
			return timedOut()
		}
		return nil, fmt.Errorf("ble: subscribe C2: %w", err)
	}
	select {
	case resp := <-h.response:
		return resp, nil
	case <-conn.Disconnected():
		return nil, fmt.Errorf("ble: %s disconnected during the BTP handshake: %w", h.address, btp.ErrDisconnected)
	case <-attempt.Done():
		if ctx.Err() != nil {
			_ = unsubscribeC2(context.WithoutCancel(ctx), conn, c)
			return nil, ctx.Err()
		}
		return timedOut()
	}
}

// adoptSession makes resp's session the channel's: bound to C1 and C2, watched
// for a stall, swapped in under the lock Send and watch take (#adoptSession,
// NobleBleChannel.ts:772-850 at 2fc8945be). It suspends the session itself on
// a channel already lost (NobleBleChannel.ts:820-827), for nobody else has it
// yet. The caller routes C2 data to it.
func (c *Channel) adoptSession(handshakeResponse []byte, segment int) (*btp.Session, error) {
	session, err := btp.NewCentral(handshakeResponse, btp.Callbacks{
		Write: func(b []byte) error { return c.conn.WriteC1(c.gattCtx, b) },
		// Unsubscribing C2 closes the BTP session (§4.19.4.10), then the
		// connection goes (NobleBleChannel.ts:791-807 at 2fc8945be). matter.js
		// starts both without awaiting them (:794-806), so its
		// session's closed observer ends the channel at once; here the
		// release runs inside Session.Close, before the session's Closed
		// channel closes, so the channel is ended first — a send in the
		// release's window (up to DisconnectTimeout on a dead link) reads
		// as ErrChannelClosed and Closed reports the loss without waiting.
		Disconnect: func() error {
			c.endLost()
			return c.releaseGATT(true)
		},
		Message: c.deliver,
	}, segment, btp.Options{TimeSource: c.clock, Logger: c.log})
	if err != nil {
		return nil, err
	}
	// Mirrors matter.js packages/nodejs-ble/src/NobleBleChannel.ts:837 at
	// 2fc8945be: session.stalledAfterHandshake.once(#startRenegotiation).
	session.OnStall(c.startRenegotiation)
	c.mu.Lock()
	if !c.usableLocked() {
		c.mu.Unlock()
		session.Suspend()
		return nil, fmt.Errorf("ble: %s: channel lost during the BTP handshake: %w", c.peripheral.Address, ErrChannelClosed)
	}
	c.session = session
	c.btpConn = btp.NewConn(session, btp.Addr{Peripheral: c.peripheral.Address})
	close(c.swapped)
	c.swapped = make(chan struct{})
	c.mu.Unlock()
	return session, nil
}

// releaseGATT gives the GATT connection up, once: C2 unsubscribed when
// the session's close asks for it (NobleBleChannel.ts:791-807) and the
// connection dropped. Close calls it for a session that is suspended,
// without the unsubscribe (:1015-1021).
func (c *Channel) releaseGATT(unsubscribe bool) error {
	if !c.released.CompareAndSwap(false, true) {
		return nil
	}
	if unsubscribe {
		if err := unsubscribeC2(c.gattCtx, c.conn, c.clock); err != nil {
			c.log.Debug("matter.ble.unsubscribe_failed", slog.Any("err", err))
		}
	}
	return c.conn.Disconnect()
}

// startRenegotiation answers the stall watch reported: from here every Send
// waits, and what the renegotiation cannot repair ends the channel
// (#startRenegotiation, NobleBleChannel.ts:866-891 at 2fc8945be). There is no
// loop: the session it leads to has the smallest segments, at which a stall is
// not reported.
func (c *Channel) startRenegotiation(replay [][]byte) {
	c.mu.Lock()
	// None starts once Close began: Close waits only for one it saw.
	if c.renegotiation != nil || c.closing {
		c.mu.Unlock()
		return
	}
	done := make(chan struct{})
	c.renegotiation = done
	close(c.stallReported)
	c.mu.Unlock()
	go func() {
		defer close(done)
		err := c.renegotiate(replay)
		if err == nil {
			return
		}
		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if closing {
			c.log.Debug("matter.ble.renegotiation_ended_by_close", slog.String("address", c.peripheral.Address))
			return
		}
		if c.connected() {
			c.log.Warn("matter.ble.renegotiation_failed", slog.String("address", c.peripheral.Address), slog.Any("err", err))
		} else {
			c.log.Debug("matter.ble.renegotiation_ended_by_disconnect", slog.String("address", c.peripheral.Address), slog.Any("err", err))
		}
		// Not Close: it waits for this renegotiation. Unbounded: what
		// it waits for — the manager's handlers, the watcher — ends with
		// the life the close ends, and Close's own ctx bounds its caller.
		if cerr := c.close(context.Background(), false); cerr != nil {
			c.log.Debug("matter.ble.close_after_renegotiation_failed", slog.Any("err", cerr))
		}
	}()
}

// renegotiate replaces the stalled session by one of the smallest segments and
// sends what the peer had not acknowledged (#renegotiate,
// NobleBleChannel.ts:893-920 at 2fc8945be). The peripheral ends its side when
// C2 is unsubscribed (§4.19.4.10), so a failed unsubscribe fails the whole. No
// step can wait forever on a peripheral that vanished: the unsubscribe has
// [DisconnectTimeout] (NobleBleChannel.ts:581), the handshake its
// btp.ConnRspTimeout.
func (c *Channel) renegotiate(replay [][]byte) error {
	c.mu.Lock()
	old := c.c2
	c.mu.Unlock()
	old.detach()
	c.log.Info("matter.ble.renegotiate", slog.String("address", c.peripheral.Address), slog.Int("fragment_size", btp.MinimumATTMTU))
	if err := unsubscribeC2(c.life.ctx, c.conn, c.clock); err != nil {
		return fmt.Errorf("ble: unsubscribe C2 for the renegotiation: %w", err)
	}
	if err := c.assertRenegotiable(); err != nil {
		return err
	}
	h := newHandshakeState(c.log, c.peripheral.Address)
	resp, err := handshake(c.life.ctx, c.conn, h, btp.MinimumATTMTU, c.clock)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.c2 = h
	c.mu.Unlock()
	if err := c.assertRenegotiable(); err != nil {
		return err
	}
	session, err := c.adoptSession(resp, btp.MinimumATTMTU)
	if err != nil {
		return err
	}
	h.attach(session)
	if err := c.assertRenegotiable(); err != nil {
		return err
	}
	for _, msg := range replay {
		if err := session.Send(msg); err != nil {
			return fmt.Errorf("ble: replay after the renegotiation: %w", err)
		}
	}
	return nil
}

// assertRenegotiable is #assertRenegotiable (NobleBleChannel.ts:922-928).
func (c *Channel) assertRenegotiable() error {
	c.mu.Lock()
	usable := c.usableLocked()
	c.mu.Unlock()
	if !usable {
		return fmt.Errorf("ble: %s: channel lost during the renegotiation: %w", c.peripheral.Address, ErrChannelClosed)
	}
	return nil
}

// connected is the GATT connection still up (NobleBleChannel.ts:930-932).
func (c *Channel) connected() bool {
	select {
	case <-c.conn.Disconnected():
		return false
	default:
		return true
	}
}

// usableLocked is #usable (NobleBleChannel.ts:934-936): not closing, the
// session not lost, the connection up.
func (c *Channel) usableLocked() bool {
	return !c.closing && !c.lost && c.connected()
}

// watch closes the channel when the current session closes or the
// connection drops (NobleBleChannel.ts:740-756, :832-836); a session
// swapped in by a renegotiation is watched in its turn.
//
// It returns, too, when the channel's life ended — by Close, or by the
// loss the session's release reports (endLost) — so Close's wait for it
// does not depend on the platform reporting the disconnect.
func (c *Channel) watch() {
	defer close(c.watched)
	for {
		c.mu.Lock()
		s, swapped := c.session, c.swapped
		c.mu.Unlock()
		select {
		case <-s.Closed():
		case <-c.conn.Disconnected():
			_ = s.Close()
		case <-swapped:
			continue
		case <-c.life.ctx.Done():
			return
		}
		c.endLost()
		return
	}
}

// endLost marks the channel lost and closes it — the session closed or
// the connection gone, what watch observes.
func (c *Channel) endLost() {
	c.mu.Lock()
	c.lost = true
	c.mu.Unlock()
	c.life.end()
	c.closeOnce.Do(func() { close(c.closed) })
}

// maxInboundMessage is the largest reassembled message deliver hands on:
// the module's datagram bound, [udp.MaxDatagramSize] — the UDP listener
// reads into a buffer of that plus 64 bytes (transport/udp/listener.go
// Serve) — so a message over BLE is held to the size of one over UDP
// (TM R5 5a.5). connectedhomeip reassembles a BTP message in one
// packet buffer and refuses a larger one, CHIP_ERROR_INBOUND_MESSAGE_TOO_BIG
// (src/ble/BtpEngine.cpp:305, BtpEngine.cpp:312-314, BtpEngine.cpp:329-331 at 043d5633); matter.js
// bounds it by the declared 16-bit length only
// (packages/protocol/src/ble/BtpSessionHandler.ts:337, BtpSessionHandler.ts:346-354 at
// 2fc8945be) and states a BLE channel's payload bound as 1232 bytes
// (packages/protocol/src/ble/Ble.ts:45, BleConsts.ts:82,
// packages/general/src/net/udp/UdpSocket.ts:12 at 2fc8945be).
const maxInboundMessage = udp.MaxDatagramSize

// deliver hands a reassembled Matter message to the exchange manager. A
// message above [maxInboundMessage] is refused as a protocol violation:
// the BTP session closes and the channel ends.
func (c *Channel) deliver(msg []byte) error {
	if len(msg) > maxInboundMessage {
		return &btp.ProtocolError{Message: fmt.Sprintf("BTP message of %d bytes exceeds the %d-byte inbound bound", len(msg), maxInboundMessage)}
	}
	c.mgr.HandleMessage(msg, c.route)
	return nil
}

// Transport is the channel's transport, [route.TransportBLE]: its
// exchange manager binds BLE routes only.
func (c *Channel) Transport() route.Transport { return route.TransportBLE }

// Send is the exchange manager's carrier: one Matter message on the BTP
// session; dst, the socket address of the channel's BLE route, is nil and
// ignored. It waits for a renegotiation in flight — the replay goes first — as
// matter.js's send awaits it before it takes the session, which the
// renegotiation exchanges and which takes no messages from then on
// (NobleBleChannel.ts:946-955 at 2fc8945be). It returns [ErrChannelClosed]
// when the channel is lost meanwhile: matter.js's test wants the channel-loss
// error for a send parked on a failed renegotiation, not the flow error of the
// session (packages/nodejs-ble/test/NobleBleChannelTest.ts:787 at 2fc8945be).
func (c *Channel) Send(_ *net.UDPAddr, payload []byte) error {
	for {
		// The renegotiation and the session are read in one critical
		// section: a session swapped in by a renegotiation this send has
		// not seen would carry the payload ahead of the replay.
		c.mu.Lock()
		if wait := c.renegotiation; wait != nil {
			select {
			case <-wait:
			default:
				c.mu.Unlock()
				select {
				case <-wait:
				case <-c.life.ctx.Done():
				}
				c.mu.Lock()
			}
		}
		usable, conn := c.usableLocked(), c.btpConn
		c.mu.Unlock()
		if !usable {
			return ErrChannelClosed
		}
		err := conn.Send(payload)
		if err == nil || !conn.Session().Stalled() {
			return err
		}
		// The session stalled between the lookup and the send, its report
		// not yet through to startRenegotiation (matter.js suspends and
		// emits in one step): wait for the renegotiation it starts and
		// send on the new session.
		select {
		case <-c.stallReported:
		case <-c.life.ctx.Done():
		}
	}
}

// Exchanges is the manager whose sessions run over the channel.
func (c *Channel) Exchanges() *exchange.Manager { return c.mgr }

// Route is the BLE route the manager names the peripheral by.
func (c *Channel) Route() route.Route { return c.route }

// Peripheral is the peripheral the channel runs to.
func (c *Channel) Peripheral() Peripheral { return c.peripheral }

// PeripheralAddress is the peripheral's address — the BLE address the
// commissioner hands the scanners once the device is commissioned
// (commissioner.CommissionedScanner).
func (c *Channel) PeripheralAddress() string { return c.peripheral.Address }

// Conn is the current BTP session as a transport.Conn; a renegotiation
// replaces it, so send through [Channel.Send], which waits for one.
func (c *Channel) Conn() *btp.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.btpConn
}

// Closed is closed when the channel is gone.
func (c *Channel) Closed() <-chan struct{} { return c.closed }

// ClosedCause is the error a session over the lost channel ends with.
func (c *Channel) ClosedCause() error { return ErrChannelClosed }

// Close closes the exchange manager and the BTP session, which
// unsubscribes C2 and disconnects — matter.js close
// (NobleBleChannel.ts:1006-1023 at 2fc8945be). A renegotiation in flight
// is abandoned, its parked sends released, the C2 handler detached so
// data that still arrives is dropped (:1012 #detachDataHandler), and the
// connection a suspended session no longer owns is dropped here.
//
// Close returns once the channel's goroutines have, or when ctx ends:
// the exchange manager's handlers, the watcher of its session, which
// ends with the channel's life, and a renegotiation in flight, whose
// handshake runs under that life and whose GATT writes end with the
// connection Close dropped (ADR 0026 principle 5). Everything is released
// before the wait — the life ended, C2 detached, the manager, the BTP
// session and the GATT connection closed — so a ctx already done still
// closes the channel; Close then returns an error wrapping ctx's, joined
// with a release error, as internal/serverlife.Life.Close does
// (internal/serverlife/serverlife.go:141). It is not to be called from a
// handler of the channel's exchange manager, which it waits for.
func (c *Channel) Close(ctx context.Context) error {
	return c.close(ctx, true)
}

// close is Close; a renegotiation that failed closes the channel without
// waiting for itself (waitRenegotiation false).
func (c *Channel) close(ctx context.Context, waitRenegotiation bool) error {
	c.mu.Lock()
	c.closing = true
	s, h, renegotiation := c.session, c.c2, c.renegotiation
	c.mu.Unlock()
	c.life.end()
	h.detach()
	// Release first, wait after: the manager's sessions and exchanges,
	// the BTP session (which unsubscribes C2) and the GATT connection are
	// closed before any wait, so a handler blocked in host code holds
	// neither the link nor Closed (#739). The manager's Close below
	// repeats the release as a no-op and waits for its handlers.
	releaseManager(c.mgr, ctx)
	err := s.Close()
	if rerr := c.releaseGATT(false); err == nil {
		err = rerr
	}
	c.closeOnce.Do(func() { close(c.closed) })
	waitErr := c.mgr.Close(ctx)
	if waitErr == nil {
		waitErr = waitDone(ctx, c.watched)
	}
	if waitErr == nil && waitRenegotiation && renegotiation != nil {
		waitErr = waitDone(ctx, renegotiation)
	}
	if waitErr != nil {
		return errors.Join(err, fmt.Errorf("ble: close %s: %w", c.peripheral.Address, waitErr))
	}
	return err
}

// waitDone waits for done to close until ctx ends; it returns ctx's error
// then, and nil for a done already closed whatever ctx.
func waitDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
