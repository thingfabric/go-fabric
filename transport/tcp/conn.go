// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package tcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport"
	"thingfabric.dev/go-fabric/transport/route"
)

// Handler handles one message of a connection. release hands the
// connection's turn to its next message before the handler returns; a
// handler calls it before it waits for something only a later message
// of the same connection can bring (the peer's answer to what it just
// sent). Returning releases the turn too; release is idempotent. The
// handler owns msg.
type Handler func(c *Conn, msg []byte, release func())

// maxInFlightPerConn bounds the messages of one connection that are
// read but not yet finished. Beyond it the reader stops reading, which
// the peer sees as TCP backpressure — a reliable stream is never
// dropped from, unlike the UDP listener's saturated pool. matter.js
// consumes the socket by async iteration for the same backpressure
// (TcpChannel.ts:77-86).
const maxInFlightPerConn = 64

// defaultSendTimeout bounds the write of one [Conn.Send]: a peer that
// reads nothing for this long, so that the frame cannot be handed to the
// socket, loses the connection. Module's own: a blocked write holds a
// goroutine — and every Send queued behind it on the connection — where
// an asynchronous runtime parks a promise.
const defaultSendTimeout = 30 * time.Second

// readChunkSize is the size of one socket read. A Go detail with no
// matter.js counterpart; the assembler accepts chunks of any size.
const readChunkSize = 16 * 1024

// Conn is one TCP connection carrying length-framed Matter messages —
// in the role of matter.js's TcpChannel. It implements
// [transport.Conn] with Reliable() == true.
type Conn struct {
	nc             net.Conn
	remote         net.Addr
	maxPayloadSize int
	incoming       bool
	logger         *slog.Logger
	// limited is the accepting listener's limited Warn line
	// ([Listener.logPerConn]); nil for a dialed connection ([Conn.warn]).
	limited func(event string, attrs ...slog.Attr)

	// writeMu serialises frame writes on nc.
	writeMu sync.Mutex
	// sendTimeout bounds one Send's write (defaultSendTimeout).
	sendTimeout time.Duration

	closeOnce sync.Once
	closed    chan struct{}
	closeErr  error

	// served is closed once serve returned, after every message it handed
	// to the handler: what [Conn.Wait] waits for. A connection closed
	// before serve started has nothing to wait for, so close closes it
	// then; serveMu guards serveStarted and servedOnce the one close.
	served       chan struct{}
	servedOnce   sync.Once
	serveMu      sync.Mutex
	serveStarted bool

	// received is set by the first complete message; the listener's
	// idle timer reads it (TcpTransport.ts:89-104 receivedData).
	received atomic.Bool

	// now is the monotonic reading of the accepting listener's clock;
	// nil for a dialed connection, whose traffic nothing measures. With
	// it, every complete message received and every message sent stores
	// its reading in lastTraffic and sets traffic: the listener's measure
	// of how long the connection has been idle at its total bound.
	now         func() time.Duration
	traffic     atomic.Bool
	lastTraffic atomic.Int64
	// sessionNoted is set by the first [Conn.NoteSessionTraffic];
	// lastSession is the reading of the latest one. Once it is set, the
	// listener measures the connection's idleness by lastSession alone.
	sessionNoted atomic.Bool
	lastSession  atomic.Int64
	// sendRenews is set by [Conn.NoteSessionTraffic] and cleared by
	// [Conn.NoteSessionsEnded]: while it is set, a message sent renews
	// lastSession (markSentSession).
	sendRenews atomic.Bool

	recoveredPanics *panicCounter
}

var _ transport.Conn = (*Conn)(nil)

func newConn(nc net.Conn, maxPayloadSize int, incoming bool, logger *slog.Logger, panics *panicCounter) *Conn {
	if maxPayloadSize <= 0 {
		maxPayloadSize = DefaultMaxPayloadSize
	}
	if logger == nil {
		logger = slog.Default()
	}
	if panics == nil {
		panics = new(panicCounter)
	}
	return &Conn{
		nc:              nc,
		remote:          nc.RemoteAddr(),
		maxPayloadSize:  maxPayloadSize,
		incoming:        incoming,
		logger:          logger,
		closed:          make(chan struct{}),
		served:          make(chan struct{}),
		recoveredPanics: panics,
		sendTimeout:     defaultSendTimeout,
	}
}

// Send frames msg with its 4-byte little-endian length and writes it.
// Returns [ErrMessageTooLarge] above [Conn.MaxMessageSize] and
// [ErrConnClosed] after the connection closed. Mirrors matter.js
// TcpChannel.ts:110-126 send at 2fc8945be.
//
// The write is bounded by an absolute deadline: a frame not handed to the
// socket within 30 s of the Send (a peer that stopped reading, its receive
// window full) fails the Send
// with an error that wraps [os.ErrDeadlineExceeded] and closes the
// connection, whose stream may then hold part of a frame. The wait for
// writeMu — a Send queued behind a stuck one — is bounded by the same
// close.
func (c *Conn) Send(msg []byte) error {
	if c.isClosed() {
		return ErrConnClosed
	}
	frame, err := encodeFrame(msg, c.maxPayloadSize)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.isClosed() {
		return ErrConnClosed
	}
	if c.sendTimeout > 0 {
		// A socket deadline is a wall-clock instant: the system clock, not
		// an injected one (a fake clock cannot move the kernel's timer).
		_ = c.nc.SetWriteDeadline(clock.System{}.Now().Add(c.sendTimeout))
	}
	if _, err := c.nc.Write(frame); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			c.logger.Warn("matter.tcp.send_timeout",
				slog.String("peer", c.remote.String()),
				slog.Duration("timeout", c.sendTimeout))
			c.close(err)
			return fmt.Errorf("tcp: write %s: not handed to the socket within %v, connection closed: %w", c.remote, c.sendTimeout, err)
		}
		if c.isClosed() {
			return ErrConnClosed
		}
		return fmt.Errorf("tcp: write %s: %w", c.remote, err)
	}
	c.markTraffic()
	c.markSentSession()
	return nil
}

// markSentSession counts a message sent on a connection noted as carrying
// a session ([Conn.NoteSessionTraffic]) as session traffic: what the device
// sends there belongs to the sessions it carries (a subscription's
// reports), and only an authenticated message can set the note, so a party
// without a session cannot cause it. Once the host noted that the
// connection's last session ended ([Conn.NoteSessionsEnded]), a send — a
// reply to a handshake's unsecured frame — counts no more until the next
// note. A received frame does not count — the host notes the authenticated
// ones. A no-op on a dialed connection and before the first note.
func (c *Conn) markSentSession() {
	if c.now == nil || !c.sendRenews.Load() {
		return
	}
	c.lastSession.Store(int64(c.now()))
}

// markTraffic records a message received or sent at the listener's
// current reading; a no-op on a dialed connection.
func (c *Conn) markTraffic() {
	if c.now == nil {
		return
	}
	c.lastTraffic.Store(int64(c.now()))
	c.traffic.Store(true)
}

// NoteSessionTraffic tells the accepting listener that the connection just
// carried a message of a secure session — one the host authenticated. The
// listener measures a connection's place at the total bound
// ([MaxInboundConnections]) by these notes — and, once one was made, by
// every message sent on the connection ([Conn.Send]) until
// [Conn.NoteSessionsEnded] — not by every received frame: a connection
// keeps its place while its sessions carried a message within
// [idleGrace]; one never noted keeps it only for [sessionlessGrace] after
// its accept (for [reclaimAgeFloor] when it carried nothing), whatever
// frames it sends. A host that terminates sessions on the listener's
// connections calls it for every authenticated message; one that does not
// leaves its connections measured as sessionless. A no-op on a dialed
// connection.
func (c *Conn) NoteSessionTraffic() {
	if c.now == nil {
		return
	}
	c.lastSession.Store(int64(c.now()))
	c.sessionNoted.Store(true)
	c.sendRenews.Store(true)
}

// NoteSessionsEnded tells the accepting listener that the last secure
// session the connection carried has ended while the connection stays open
// (a handshake in flight on it). The connection keeps the measure of its
// last [Conn.NoteSessionTraffic]; what the device sends on it no longer
// renews that measure until the host notes session traffic again, so a
// peer without a session cannot keep the connection's place at
// [MaxInboundConnections] by frames that draw a reply. A no-op on a dialed
// connection.
func (c *Conn) NoteSessionsEnded() {
	if c.now == nil {
		return
	}
	c.sendRenews.Store(false)
}

// sessionSince is the reading of the connection's last session message
// ([Conn.NoteSessionTraffic]), and false when none was noted.
func (c *Conn) sessionSince() (time.Duration, bool) {
	if !c.sessionNoted.Load() {
		return 0, false
	}
	return time.Duration(c.lastSession.Load()), true
}

// Remote is the peer's address (a [*net.TCPAddr]).
func (c *Conn) Remote() net.Addr { return c.remote }

// Reliable is true: TCP guarantees delivery, so MRP is not used over
// it (TcpChannel.ts:44, Session.ts:368-370 at 2fc8945be).
func (c *Conn) Reliable() bool { return true }

// Transport is [route.TransportTCP]: the connection names its transport
// itself, as matter.js's MessageChannel names its type
// (packages/protocol/src/protocol/MessageChannel.ts:74 at 2fc8945be).
func (c *Conn) Transport() route.Transport { return route.TransportTCP }

// Incoming reports whether the peer opened the connection.
func (c *Conn) Incoming() bool { return c.incoming }

// MaxMessageSize is the largest message [Conn.Send] accepts and the
// largest the connection receives: the maximum payload size, the length
// prefix not counted (TcpChannel.ts:37-41, :47 at 2fc8945be).
func (c *Conn) MaxMessageSize() int { return c.maxPayloadSize }

// Closed is closed once the connection is.
func (c *Conn) Closed() <-chan struct{} { return c.closed }

// Err reports why the connection closed: nil while it is open or after
// a local [Conn.Close], else the framing violation or read error that
// closed it.
func (c *Conn) Err() error {
	select {
	case <-c.closed:
		return c.closeErr
	default:
		return nil
	}
}

// Close closes the connection: the socket is shut, which ends the
// reader. Idempotent. It is the [exchange.Channel] port's Close, whose
// ctx bounds a wait for the carrier's goroutines; this one waits for
// nothing, so ctx is not consulted and a ctx already done closes the
// connection the same way. It does not wait for a handler still running
// — a handler may close its own connection, the exchange manager does
// when its last session closes (client/exchange closeChannelIfLast) — so
// the connection's owner waits with [Conn.Wait] (the [Listener] does for
// the connections it accepted).
func (c *Conn) Close(context.Context) error {
	c.close(nil)
	return nil
}

// Wait blocks until the connection's reader returned and every handler
// call it started has returned, or ctx ends (its error is returned then).
// It returns at once for a connection that was closed before its reader
// ran.
func (c *Conn) Wait(ctx context.Context) error {
	select {
	case <-c.served:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("tcp: wait %s: %w", c, ctx.Err())
	}
}

func (c *Conn) close(reason error) {
	c.closeOnce.Do(func() {
		c.closeErr = reason
		close(c.closed)
		_ = c.nc.Close()
		c.serveMu.Lock()
		started := c.serveStarted
		c.serveMu.Unlock()
		if !started {
			c.markServed()
		}
	})
}

// startServing marks the reader started, or answers that the connection
// closed before it: [Conn.Wait] is told by close then, and no reader runs
// after it returned.
func (c *Conn) startServing() bool {
	c.serveMu.Lock()
	defer c.serveMu.Unlock()
	if c.isClosed() {
		return false
	}
	c.serveStarted = true
	return true
}

// markServed closes served, once: by serve when it returned, or by close
// for a connection whose reader never started.
func (c *Conn) markServed() {
	c.servedOnce.Do(func() { close(c.served) })
}

func (c *Conn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// String names the connection the way matter.js TcpChannel.ts:97-104
// does: the scheme, the peer and, for an inbound connection, the
// peer's ephemeral port marked as such.
func (c *Conn) String() string {
	if c.incoming {
		return "tcp://" + c.remote.String() + " (inbound)"
	}
	return "tcp://" + c.remote.String()
}

// serve reads the connection until it closes, handing every complete
// message to handler in arrival order. It owns the goroutine of each
// message and returns once the connection is closed and every one of
// them returned; then served closes.
func (c *Conn) serve(handler Handler) {
	if !c.startServing() {
		return
	}
	var handlers sync.WaitGroup
	defer func() {
		// Defence in depth: the read loop frames untrusted bytes, and
		// nothing above this goroutine recovers. A panic here closes this
		// connection and is logged and counted like a handler panic
		// (safeHandle) instead of ending the process.
		if r := recover(); r != nil {
			total := c.recoveredPanics.add()
			c.logger.Error("matter.tcp.read_panic",
				slog.Any("panic", r),
				slog.String("conn", c.String()),
				slog.Uint64("recovered_total", total),
				slog.String("stack", string(debug.Stack())))
			c.close(fmt.Errorf("tcp: reader panic: %v", r))
		}
		c.close(nil)
		handlers.Wait()
		c.markServed()
	}()

	asm := newAssembler(c.maxPayloadSize)
	sem := make(chan struct{}, maxInFlightPerConn)
	prev := make(chan struct{})
	close(prev)
	buf := make([]byte, readChunkSize)
	for {
		n, err := c.nc.Read(buf)
		if n > 0 {
			msgs, ferr := asm.push(buf[:n])
			for _, msg := range msgs {
				c.received.Store(true)
				c.markTraffic()
				select {
				case sem <- struct{}{}:
				case <-c.closed:
					return
				}
				done := make(chan struct{})
				var once sync.Once
				release := func() { once.Do(func() { close(done) }) }
				handlers.Add(1)
				go func(prev <-chan struct{}, msg []byte) {
					defer handlers.Done()
					defer func() { <-sem }()
					defer release()
					<-prev
					// matter.js stops delivering once the channel closed
					// (TcpChannel.ts:196-198).
					if c.isClosed() {
						return
					}
					c.safeHandle(handler, msg, release)
				}(prev, msg)
				prev = done
			}
			if ferr != nil {
				c.warn("matter.tcp.frame",
					slog.String("conn", c.String()),
					slog.Any("err", ferr))
				c.awaitDelivery(prev)
				c.close(ferr)
				return
			}
		}
		if err != nil {
			if !c.isClosed() && !errors.Is(err, net.ErrClosed) {
				c.logger.Debug("matter.tcp.read",
					slog.String("conn", c.String()),
					slog.Any("err", err))
				c.awaitDelivery(prev)
				c.close(err)
			}
			return
		}
	}
}

// warn writes a Warn line the peer's bytes caused, limited on an accepted
// connection, whose peer this side did not choose.
func (c *Conn) warn(event string, attrs ...slog.Attr) {
	if c.limited != nil {
		c.limited(event, attrs...)
		return
	}
	c.logger.LogAttrs(context.Background(), slog.LevelWarn, event, attrs...)
}

// awaitDelivery holds a close the peer caused (end of stream, read
// error, framing violation) until every message completed before it
// has reached the handler, so the close is observed after them. A
// local Close cuts the wait. Mirrors matter.js
// packages/protocol/src/transport/tcp/TcpChannel.ts:83-94 (the close
// follows the last chunk's #handleData) and :263-282 (a completed
// message is delivered within #extractMessages, before the bad
// header's close); the iterator drains its queue first (:176-178 at
// 2fc8945be).
func (c *Conn) awaitDelivery(last <-chan struct{}) {
	select {
	case <-last:
	case <-c.closed:
	}
}

// safeHandle recovers a handler panic so one bad message cannot take
// the connection's reader down; logged and counted like the UDP
// listener's safeDispatch.
func (c *Conn) safeHandle(handler Handler, msg []byte, release func()) {
	defer func() {
		if r := recover(); r != nil {
			total := c.recoveredPanics.add()
			c.logger.Error("matter.tcp.dispatch_panic",
				slog.Any("panic", r),
				slog.String("conn", c.String()),
				slog.Int("message_bytes", len(msg)),
				slog.Uint64("recovered_total", total),
				slog.String("stack", string(debug.Stack())))
		}
	}()
	handler(c, msg, release)
}

// panicCounter counts the panics the connections of one listener or
// dialer recovered and calls the hook [Listener.OnPanicRecovered] or
// [Dialer.OnPanicRecovered] set, once per panic.
type panicCounter struct {
	n    atomic.Uint64
	hook atomic.Pointer[func()]
}

// add counts one recovered panic, calls the hook, and returns the total.
func (p *panicCounter) add() uint64 {
	total := p.n.Add(1)
	if fn := p.hook.Load(); fn != nil {
		(*fn)()
	}
	return total
}

// set installs fn as the hook; nil removes it.
func (p *panicCounter) set(fn func()) {
	if fn == nil {
		p.hook.Store(nil)
		return
	}
	p.hook.Store(&fn)
}
