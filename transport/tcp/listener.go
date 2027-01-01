// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package tcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/loglimit"
	"thingfabric.dev/go-fabric/internal/serverlife"
)

// MatterPort is the IANA-registered Matter port (5540). The TCP
// listener shares it with UDP (matter.js ServerNetworkRuntime.ts:211-232
// listens on the UDP interface's port).
const MatterPort = 5540

// MaxConnectionsPerPeerIP caps the inbound connections from one peer IP
// address, any port. Mirrors matter.js
// packages/protocol/src/transport/tcp/TcpTransport.ts:27-28
// (MAX_CONNECTIONS_PER_PEER_IP = 3).
const MaxConnectionsPerPeerIP = 3

// MaxInboundConnections is the default of [Config].MaxInboundConnections, the
// inbound connections a listener holds in all — connectedhomeip's
// CHIP_CONFIG_MAX_ACTIVE_TCP_CONNECTIONS (src/transport/raw/TCPConfig.h:39-46
// at 043d5633, the pool of the server's and the controller's transport,
// src/app/server/Server.h:100,
// src/controller/CHIPDeviceControllerSystemState.h:74). matter.js caps per
// peer address only (TcpTransport.ts:27-28, :81 at 2fc8945be). At the cap
// a new connection takes the place of the one that has been idle longest
// — no message received or sent for the longest time, measured from its
// accept when it carried none — among those that carried no traffic
// within [idleGrace] or, having carried none, are older than
// [reclaimAgeFloor]; without one the new connection is closed.
// connectedhomeip reclaims, when out of space, only a connection no message
// has claimed (src/transport/raw/TCP.cpp:133-163); here a connection that
// delivered a message is no longer exempt, so a held message does not hold a
// place for good.
const MaxInboundConnections = 4

// acceptRetryFirst and acceptRetryMax pace the retry of a failed accept:
// net/http's Server.Serve waits 5 ms after the first failure, doubling up
// to 1 s (src/net/http/server.go:3584-3593 at go1.27.4).
const (
	acceptRetryFirst = 5 * time.Millisecond
	acceptRetryMax   = time.Second
)

// NewConnectionIdleTimeout is how long an inbound connection may stay
// open without delivering a complete message before it is closed.
// Mirrors TcpTransport.ts:30-31 (NEW_CONNECTION_IDLE_TIMEOUT =
// Seconds(10)); the timer stops on the first message (:98-103).
const NewConnectionIdleTimeout = 10 * time.Second

// idleGrace is how long a connection that carried traffic keeps its place
// at the total bound: a connection that received or sent a message within
// it is never replaced. It is the idle timeout of the secure sessions such
// a connection carries — secure/operational.SessionIdleTimeout
// (secure/operational/manager.go:314), after which the session reaper
// closes a session without traffic, and which a subscription's reports
// beat (im/subscription/subscription.go:14-21) — so a connection past it
// carries no session the module still keeps alive.
// TestIdleGraceIsTheSessionIdleTimeout holds the two equal.
const idleGrace = 5 * time.Minute

// reclaimAgeFloor is how long after its accept a connection that has not
// carried a message keeps its place at the total bound: long enough for
// the first message of a pairing or a session (PBKDFParamRequest,
// Sigma1) to arrive, a fifth of [NewConnectionIdleTimeout], after which a
// silent connection is closed anyway. Without it a party with source
// addresses beyond the per-address cap — IPv6 gives it any number —
// could replace every new connection before its first message with a
// silent one of its own. The floor has a cost: a party that renews silent
// connections inside it holds every place no session holds, and a new
// connection is then refused. Module's own: connectedhomeip reclaims a
// connection no message claimed as soon as its table is full
// (src/transport/raw/TCP.cpp:133-163 at 043d5633).
const reclaimAgeFloor = NewConnectionIdleTimeout / 5

// sessionlessGrace is how long after its accept a connection that carried
// messages but no secure session ([Conn.NoteSessionTraffic]) keeps its
// place at the total bound: the time a pairing or a session handshake may
// take before its session exists — the bridge's PASE pairing timeout, the
// longest of them (60 s). Its frames earn it nothing past that: a party
// that never establishes a session cannot keep places by sending a frame
// now and then, which before took two source addresses to hold all four.
// Module's own. What it does not bound: a party that closes its
// connections and opens them again within the grace, one frame on each,
// from two source addresses ([MaxConnectionsPerPeerIP] per address,
// [MaxInboundConnections] in all) still holds every place; the
// per-address cap and this grace are the whole bound against it.
const sessionlessGrace = time.Minute

// ErrListenerClosed is returned by [Listener.Serve] when it is called
// on a closed listener.
var ErrListenerClosed = errors.New("tcp: listener closed")

// errIdle closes a connection whose first message did not arrive in
// time.
var errIdle = errors.New("tcp: no message within the new-connection idle timeout")

// errReclaimed closes the connection idle longest when a new one needed
// its place ([Config].MaxInboundConnections).
var errReclaimed = errors.New("tcp: idle longest, its place taken by a new connection")

// Config controls the listener.
type Config struct {
	// LocalAddr is the bind address. Empty defaults to `[::]:5540`.
	LocalAddr string
	// PreferIPv4 forces an IPv4-only socket. Default (false) opens an
	// IPv6 dual-stack socket which also accepts IPv4 connections.
	PreferIPv4 bool
	// MaxPayloadSize is the largest message a connection sends or
	// receives, the length prefix not counted (MAX_TCP_MESSAGE_SIZE,
	// TcpChannel.ts:37-41 at 2fc8945be). Zero means [DefaultMaxPayloadSize].
	MaxPayloadSize int
	// Logger receives the listener's log lines. nil means slog.Default.
	Logger *slog.Logger
	// Clock paces the idle timeout of a new connection; nil is
	// [clock.System].
	Clock clock.Clock
	// MaxInboundConnections is the most inbound connections the listener
	// holds in all; at the bound a new connection takes the place of the
	// held one idle longest (no message received or sent for the longest
	// time) among those that carried no traffic within the secure
	// session's idle timeout (5 minutes), or is closed when every held one
	// did. Zero means [MaxInboundConnections]; a negative value is refused
	// by [Listen].
	MaxInboundConnections int
}

// Listener accepts inbound Matter TCP connections — the server role of
// matter.js TcpTransport (TcpTransport.ts:78-112).
type Listener struct {
	ln             net.Listener
	maxPayloadSize int
	logger         *slog.Logger
	idleTimeout    time.Duration
	clock          clock.Clock
	// maxConns is the total bound on held connections
	// ([Config].MaxInboundConnections).
	maxConns int

	recoveredPanics panicCounter
	// lines holds the lines a sender causes with every connection to one
	// per event and interval ([Listener.logPerConn]).
	lines loglimit.Limiter

	// work is the goroutines of the accepted connections — each one's
	// reader and its close watcher — added under mu while the listener
	// is open and waited for by [Listener.WaitIdle].
	work serverlife.Count

	// mu guards conns, seq and closed.
	mu sync.Mutex
	// conns maps each open connection to its admission.
	conns  map[*Conn]admission
	seq    uint64
	closed bool
}

// admission is when a connection was accepted: its order, and the
// monotonic reading of the listener's clock its idleness counts from
// until it carried a message.
type admission struct {
	seq uint64
	at  time.Duration
}

// bindAddr resolves the (network, address) pair Listen binds for cfg.
func bindAddr(cfg Config) (network, addr string) {
	addr = cfg.LocalAddr
	if addr == "" {
		if cfg.PreferIPv4 {
			addr = fmt.Sprintf("0.0.0.0:%d", MatterPort)
		} else {
			addr = fmt.Sprintf("[::]:%d", MatterPort)
		}
	}
	network = "tcp"
	if cfg.PreferIPv4 {
		network = "tcp4"
	}
	return network, addr
}

// Listen opens the TCP socket per cfg. A negative
// cfg.MaxInboundConnections is refused before anything is bound.
func Listen(cfg Config) (*Listener, error) {
	if cfg.MaxInboundConnections < 0 {
		return nil, fmt.Errorf("tcp: MaxInboundConnections %d is negative", cfg.MaxInboundConnections)
	}
	network, addr := bindAddr(cfg)
	tcpAddr, err := net.ResolveTCPAddr(network, addr)
	if err != nil {
		return nil, fmt.Errorf("tcp: resolve %s: %w", addr, err)
	}
	ln, err := net.ListenTCP(network, tcpAddr)
	if err != nil {
		return nil, fmt.Errorf("tcp: listen %s: %w", addr, err)
	}
	return newListener(ln, cfg), nil
}

// newListener is the Listener over the bound ln.
func newListener(ln net.Listener, cfg Config) *Listener {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxPayload := cfg.MaxPayloadSize
	if maxPayload <= 0 {
		maxPayload = DefaultMaxPayloadSize
	}
	maxConns := cfg.MaxInboundConnections
	if maxConns <= 0 {
		maxConns = MaxInboundConnections
	}
	return &Listener{
		ln:             ln,
		maxPayloadSize: maxPayload,
		logger:         logger,
		idleTimeout:    NewConnectionIdleTimeout,
		clock:          clock.Or(cfg.Clock),
		maxConns:       maxConns,
		conns:          make(map[*Conn]admission),
	}
}

// Addr returns the bound address — useful when binding port 0.
func (l *Listener) Addr() *net.TCPAddr {
	addr, _ := l.ln.Addr().(*net.TCPAddr)
	return addr
}

// RecoveredPanics reports how many handler and reader panics the
// listener's connections recovered.
func (l *Listener) RecoveredPanics() uint64 { return l.recoveredPanics.n.Load() }

// OnPanicRecovered sets fn to run once per handler or reader panic a
// connection of the listener recovers, after it is counted and logged — the hook a
// metrics port counts with. nil removes it. Safe while the listener
// serves; fn runs on the connection's reader goroutine and must not block.
func (l *Listener) OnPanicRecovered(fn func()) { l.recoveredPanics.set(fn) }

// Conns reports the number of open connections.
func (l *Listener) Conns() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.conns)
}

// Serve accepts connections until ctx is cancelled or the listener is
// closed. Every complete message goes to handler (see [Handler] for
// the ordering contract); onClose, when non-nil, runs once per
// accepted connection after it closed — the disconnect notification
// matter.js's ExchangeManager subscribes to for session eviction
// (TcpTransport.ts:216-223, ExchangeManager.ts:674-683). It is safe to
// call Serve at most once.
//
// An accept that fails for any reason other than the listener's close —
// the process out of descriptors (EMFILE, ENFILE), a connection aborted
// in the backlog — is logged (matter.tcp.accept_error) and retried after
// a wait on the listener's clock, 5 ms doubling to 1 s as net/http's
// Server.Serve waits, so a transient failure does not end the service.
// Serve returns nil once the listener is closed or ctx ends; an error
// only when it cannot start.
func (l *Listener) Serve(ctx context.Context, handler Handler, onClose func(*Conn)) error {
	if handler == nil {
		return errors.New("tcp: nil handler")
	}
	if l.isClosed() {
		return ErrListenerClosed
	}
	// Serve owns the cancel watcher and returns only after it did.
	done, watched := make(chan struct{}), make(chan struct{})
	defer func() {
		close(done)
		<-watched
	}()
	go func() {
		defer close(watched)
		select {
		case <-ctx.Done():
			_ = l.Close()
		case <-done:
		}
	}()
	var delay time.Duration
	for {
		nc, err := l.ln.Accept()
		if err != nil {
			if l.isClosed() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			delay = min(max(2*delay, acceptRetryFirst), acceptRetryMax)
			l.logger.Warn("matter.tcp.accept_error", slog.Any("err", err), slog.Duration("retry_in", delay))
			if !l.waitRetry(ctx, delay) {
				return nil
			}
			continue
		}
		delay = 0
		l.accept(nc, handler, onClose) //nolint:contextcheck // its log lines carry no request
	}
}

// waitRetry waits d on the listener's clock before the next accept; false
// when ctx ended first.
func (l *Listener) waitRetry(ctx context.Context, d time.Duration) bool {
	t := l.clock.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return true
	case <-ctx.Done():
		return false
	}
}

// logPerConn writes event at Warn once per [loglimit.Interval] and at Debug
// in between: any sender on the link opens as many connections as it likes.
func (l *Listener) logPerConn(event string, attrs ...slog.Attr) {
	l.lines.Log(context.Background(), l.logger, slog.LevelWarn, l.monotonic(), event, attrs...)
}

// accept registers one inbound connection, applying the per-peer cap
// and the idle timer. Mirrors TcpTransport.ts:78-112.
func (l *Listener) accept(nc net.Conn, handler Handler, onClose func(*Conn)) {
	c := newConn(nc, l.maxPayloadSize, true, l.logger, &l.recoveredPanics)
	c.now, c.limited = l.monotonic, l.logPerConn
	ip := peerIP(c.remote)

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		c.close(ErrListenerClosed)
		return
	}
	n := 0
	for other := range l.conns {
		if peerIP(other.remote) == ip {
			n++
		}
	}
	if n >= MaxConnectionsPerPeerIP {
		l.mu.Unlock()
		l.logPerConn("matter.tcp.reject",
			slog.String("conn", c.String()),
			slog.String("reason", "the peer's address has its share of connections"))
		c.close(nil)
		return
	}
	now := l.monotonic()
	var reclaim *Conn
	if len(l.conns) >= l.maxConns {
		reclaim = l.idleLongestLocked(now)
		if reclaim == nil {
			l.mu.Unlock()
			l.logPerConn("matter.tcp.reject",
				slog.String("conn", c.String()),
				slog.String("reason", "too many connections"))
			c.close(nil)
			return
		}
		// Out of the table at once, so the count holds while its close
		// watcher runs.
		delete(l.conns, reclaim)
	}
	l.seq++
	l.conns[c] = admission{seq: l.seq, at: now}
	// The close watcher and the reader below.
	l.work.Add()
	l.work.Add()
	l.mu.Unlock()
	if reclaim != nil {
		l.logPerConn("matter.tcp.reclaim",
			slog.String("conn", reclaim.String()),
			slog.String("reason", "idle longest and the connection table is full"))
		reclaim.close(errReclaimed)
	}

	// Detect and close zombie connections (TcpTransport.ts:89-104).
	idle := l.clock.AfterFunc(l.idleTimeout, func() {
		if !c.received.Load() {
			l.logger.Debug("matter.tcp.idle_close",
				slog.String("conn", c.String()))
			c.close(errIdle)
		}
	})

	go func() {
		defer l.work.Done()
		<-c.Closed()
		idle.Stop()
		l.mu.Lock()
		delete(l.conns, c)
		l.mu.Unlock()
		if onClose != nil {
			onClose(c)
		}
	}()
	go func() {
		defer l.work.Done()
		c.serve(handler)
	}()
}

// WaitIdle blocks until every accepted connection's reader, its handler
// calls and its close notification have returned, or ctx ends (its error
// is returned then). A host calls it after [Listener.Close], as for the
// UDP listener's WaitIdle, so no handler — and no host code a handler
// calls — still runs once shutdown reports done. Close does not wait
// itself: it runs on Serve's cancel and may be called from a handler. With
// nothing to wait for it returns nil also when ctx has ended.
func (l *Listener) WaitIdle(ctx context.Context) error {
	if err := l.work.Wait(ctx); err != nil {
		return fmt.Errorf("tcp: wait idle: %w", err)
	}
	return nil
}

// Close stops accepting and closes every open connection. Idempotent.
// Mirrors TcpTransport.ts:184-195.
func (l *Listener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	conns := make([]*Conn, 0, len(l.conns))
	for c := range l.conns {
		conns = append(conns, c)
	}
	l.mu.Unlock()
	err := l.ln.Close()
	for _, c := range conns {
		c.close(nil)
	}
	return err
}

// idleLongestLocked is the open connection idle longest at now — its last
// secure-session message ([Conn.NoteSessionTraffic], or a message sent
// after the first note until [Conn.NoteSessionsEnded]), or its accept
// when it carried no session, earliest, the earlier accept first on a tie — among
// those whose sessions carried no message within [idleGrace] and, when it
// carried no session, were accepted at least [sessionlessGrace] ago (with
// messages) or [reclaimAgeFloor] ago (silent); nil when there is none.
// l.mu is held.
func (l *Listener) idleLongestLocked(now time.Duration) *Conn {
	var pick *Conn
	var pickSince time.Duration
	var pickSeq uint64
	for c, adm := range l.conns {
		since, noted := c.sessionSince()
		if noted {
			if now-since < idleGrace {
				continue
			}
		} else {
			// No session yet: the place is held from the accept, briefly
			// for a silent connection, for a handshake's time for one
			// that carried messages; its frames do not renew it.
			since = adm.at
			floor := reclaimAgeFloor
			if c.traffic.Load() {
				floor = sessionlessGrace
			}
			if now-since < floor {
				continue
			}
		}
		if pick == nil || since < pickSince || (since == pickSince && adm.seq < pickSeq) {
			pick, pickSince, pickSeq = c, since, adm.seq
		}
	}
	return pick
}

// monotonic is the listener clock's monotonic reading.
func (l *Listener) monotonic() time.Duration { return clock.MonotonicOf(l.clock) }

func (l *Listener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// peerIP is the address part of a connection's remote, the key of the
// per-peer cap (TcpTransport.ts:229-237 #countConnectionsFromIp).
func peerIP(a net.Addr) string {
	if t, ok := a.(*net.TCPAddr); ok {
		return t.IP.String()
	}
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return host
}
