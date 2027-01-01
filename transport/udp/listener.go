// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/loglimit"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/udperr"
	"thingfabric.dev/go-fabric/transport/route"
)

// MatterPort is the IANA-registered Matter operational port (5540).
const MatterPort = 5540

// MaxDatagramSize caps the size of an outbound UDP datagram. Matter
// Core Spec §4.4.4 hands a 1280-byte hard guarantee (IPv6 minimum
// MTU); the IM layer chunks ReportData in [bridge/reply.go]
// chunkReportData to fit. We still allow up to 2048 bytes here because
// individual attributes (e.g. OperationalCredentials.Fabrics with
// multiple X.509 certificates per row, or ACL lists with many entries)
// can on their own exceed the chunk budget — the chunker isolates
// such attributes into their own chunk but cannot sub-split a single
// attribute. WiFi networks routinely deliver 1500-byte datagrams, and
// IPv6 fragmentation handles the 1500-2048 range when present. A hard 1280 cap
// here would drop such a chunk, and a subscriber would never get its initial
// report whole.
const MaxDatagramSize = 2048

// maxConcurrentDispatch bounds the number of in-flight per-datagram handler
// goroutines. The operational UDP socket (port 5540) is LAN-exposed and processes
// datagrams before PASE/CASE authentication, so an unauthenticated flood would
// otherwise spawn one goroutine per packet without limit and exhaust memory.
// Legitimate operation needs only a handful of concurrent exchanges; 1024 is
// far above that yet caps a flood. When saturated the read loop drops the
// datagram rather than blocking — UDP is unreliable and Matter peers
// retransmit, so dropping preserves the receive loop's liveness (the whole
// point of dispatching off the read goroutine).
const maxConcurrentDispatch = 1024

// Errors.
var (
	// ErrListenerClosed is returned by [Listener.Send] after Close.
	ErrListenerClosed = errors.New("udp: listener closed")
	// ErrPayloadTooLarge surfaces when a Send call exceeds
	// [MaxDatagramSize].
	ErrPayloadTooLarge = errors.New("udp: payload exceeds Matter datagram limit")
	// ErrReceiveStopped says that a role's socket no longer receives: its reads
	// failed for good, or it was closed under the role, and it is not open again
	// yet. bridge.Bridge.NetworkErr and controller.Controller.NetworkErr answer
	// with it, as mdns.ErrReceiveStopped says it of DNS-SD.
	ErrReceiveStopped = errors.New("udp: the socket stopped receiving")
)

// Handler is invoked by [Listener.Serve] for every received datagram.
// The implementation must not retain the buf slice beyond the call —
// the listener reuses the buffer between iterations to avoid
// per-datagram allocation pressure.
type Handler func(buf []byte, src *net.UDPAddr)

// Config controls the listener's bind / send characteristics.
type Config struct {
	// LocalAddr is the bind address. Empty defaults to `[::]:5540`.
	LocalAddr string
	// PreferIPv4 forces an IPv4-only socket. Default (false) opens an
	// IPv6 dual-stack socket which also accepts IPv4 traffic.
	PreferIPv4 bool
	// Interfaces, when non-empty, are the names of the host's interfaces group
	// messages run over: [Listener.JoinGroup], [Listener.LeaveGroup] and
	// [Listener.SendMulticast] use them alone, each whenever it is up. [New]
	// refuses a name the host has no interface for. Unicast is not held to
	// them: the routing table chooses its interface, and the socket receives
	// on LocalAddr.
	Interfaces []string
	// Logger receives the listener's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// PacketConn is the socket a [Listener] reads and writes: the subset of
// *net.UDPConn it uses. [NewFromConn] serves one that is not a kernel
// socket — a pre-bound or userspace socket, an in-memory network's. A
// listener over a PacketConn that is not a *net.UDPConn has no multicast
// — JoinGroup, LeaveGroup and SendMulticast report
// [ErrNoMulticastInterface] — unless the socket carries the three
// methods of the same names itself (`JoinGroup(net.IP) error`,
// `LeaveGroup(net.IP) error`, `SendMulticast(net.IP, int, []byte) error`),
// as fabrictest's in-memory socket does.
type PacketConn interface {
	ReadFromUDP(b []byte) (int, *net.UDPAddr, error)
	WriteToUDP(b []byte, addr *net.UDPAddr) (int, error)
	LocalAddr() net.Addr
	Close() error
}

// Handled is the optional method of a [PacketConn] that counts the
// datagrams it handed out: the listener calls Handled once for every
// datagram ReadFromUDP returned, once the handler for it returned or the
// listener dropped it. fabrictest's in-memory socket counts a datagram as
// work of its host from the read to this call, so a site does not move
// its clock while a host handles one.
type Handled interface{ Handled() }

// Listener is the Matter UDP transport. Construct with [New] or
// [NewFromConn], invoke
// [Listener.Serve] in a goroutine to receive, [Listener.Send] to
// transmit, [Listener.Close] to tear down. The zero value is unusable.
type Listener struct {
	// log is the listener's logger ([Config.Logger]; slog.Default() when nil).
	log *slog.Logger
	// interfaces is [Config].Interfaces, nil without any. A pointer, so the
	// Listener stays comparable.
	interfaces *[]string
	// conn is the socket: a *net.UDPConn from [New], or the one
	// [NewFromConn] was given.
	conn PacketConn

	// sem bounds concurrent per-datagram dispatch goroutines; see
	// [maxConcurrentDispatch].
	sem chan struct{}
	// inflight counts the dispatch goroutines still running a handler,
	// ordered and unordered, for [Listener.WaitIdle].
	inflight serverlife.Count

	// recoveredPanics counts handler panics [Listener.safeDispatch]
	// recovered. Exposed via [Listener.RecoveredPanics] so a diagnostic
	// surface can report "datagrams were dropped by a panic" instead of
	// leaving the operator with an unexplained silence.
	recoveredPanics atomic.Uint64
	// panicHook is [Listener.OnPanicRecovered]'s fn; nil runs none.
	panicHook atomic.Pointer[func()]

	// order, when set by [Listener.ServeOrdered], keeps the datagrams
	// that share an order key in arrival order, and those of every key
	// behind the barrier datagrams read before them (ordered.go).
	order *orderedDispatch

	// handled is the socket as a [Handled], nil for a kernel
	// socket: called once per datagram read, when its handling ended. An
	// interface, not a func, so the Listener stays comparable.
	handled Handled
	// mcast sends [Listener.SendMulticast]'s datagrams on the kernel
	// socket: per platform, the state the choice of the egress interface
	// needs on this socket (multicast_send_*.go).
	mcast multicastSender
	// joins are the multicast memberships of the kernel socket. A pointer, so
	// the Listener stays comparable.
	joins *groupJoins

	// mu guards closed, set by the first [Listener.Close].
	mu     sync.Mutex
	closed bool
	// closeOnce runs the socket's Close once; every Close waits on it, so
	// no Close returns while the socket still holds its address.
	closeOnce sync.Once
}

// bindAddr resolves the (network, address) pair New binds for cfg,
// applying the empty-LocalAddr default. Split out from New so the
// default-address branches are unit-testable without occupying the
// well-known MatterPort (binding 5540 in a test races any other 5540
// listener — e.g. a parallel dual-stack [::]:5540 socket also claims
// IPv4 5540 — and flakes on shared CI runners).
func bindAddr(cfg Config) (network, addr string) {
	addr = cfg.LocalAddr
	if addr == "" {
		if cfg.PreferIPv4 {
			addr = fmt.Sprintf("0.0.0.0:%d", MatterPort)
		} else {
			addr = fmt.Sprintf("[::]:%d", MatterPort)
		}
	}
	network = "udp"
	if cfg.PreferIPv4 {
		network = "udp4"
	}
	return network, addr
}

// New opens the UDP socket per cfg and returns a Listener ready to
// Serve.
func New(cfg Config) (*Listener, error) {
	if err := netiface.Check(cfg.Interfaces); err != nil {
		return nil, fmt.Errorf("udp: %w", err)
	}
	network, addr := bindAddr(cfg)
	udpAddr, err := net.ResolveUDPAddr(network, addr)
	if err != nil {
		return nil, fmt.Errorf("udp: resolve %s: %w", addr, err)
	}
	conn, err := net.ListenUDP(network, udpAddr)
	if err != nil {
		return nil, fmt.Errorf("udp: listen %s: %w", addr, err)
	}
	l := NewFromConn(conn)
	l.log = cmp.Or(cfg.Logger, slog.Default())
	if len(cfg.Interfaces) > 0 {
		held := slices.Clone(cfg.Interfaces)
		l.interfaces = &held
	}
	return l, nil
}

// NewFromConn returns a Listener ready to Serve on conn, a socket the
// caller bound: a pre-bound or userspace socket, or the in-memory socket
// of a test network. The listener owns conn from here: [Listener.Close]
// closes it. Its diagnostics go to slog.Default(). A conn that
// implements [Handled] hears of every datagram's end.
func NewFromConn(conn PacketConn) *Listener {
	l := &Listener{conn: conn, sem: make(chan struct{}, maxConcurrentDispatch), joins: &groupJoins{}}
	if h, ok := conn.(Handled); ok {
		l.handled = h
	}
	return l
}

// KernelSocket reports whether the listener's socket is one of the
// operating system's (it has a [syscall.Conn], as a *net.UDPConn does), so
// that the host's routing table and interfaces say where its datagrams go.
// They say nothing about a userspace or in-memory socket [NewFromConn] was
// given.
func (l *Listener) KernelSocket() bool {
	_, ok := l.conn.(syscall.Conn)
	return ok
}

// done reports one datagram's handling ended to a counting socket.
func (l *Listener) done() {
	if l.handled != nil {
		l.handled.Handled()
	}
}

// LocalAddr returns the effective bound address — useful for tests
// that bind on `[::]:0` and need to learn the OS-assigned port. The
// type-assert is total because [net.ListenUDP] always returns a
// [*net.UDPConn] whose LocalAddr is a [*net.UDPAddr] (and the in-memory
// socket of a [NewFromConn] listener names itself by one too).
func (l *Listener) LocalAddr() *net.UDPAddr {
	addr, _ := l.conn.LocalAddr().(*net.UDPAddr)
	return addr
}

// Serve runs the receive loop until ctx is cancelled or the connection
// errors out. It is safe to call Serve at most once per Listener.
//
// Every datagram is read into a buffer of [MaxDatagramSize]+64 bytes. One
// up to that size is delivered whole, one larger than [MaxDatagramSize]
// included — the protocol layer is responsible for rejecting it per the
// Matter framing rules. One larger than the buffer is no message either.
// Where the system cuts it to the buffer it is delivered cut, its first
// [MaxDatagramSize]+64 bytes only, and the listener cannot tell it from a
// datagram of exactly that size; where the system reports it as a read error
// (Windows) it is dropped, and the loop reads on.
func (l *Listener) Serve(ctx context.Context, handler Handler) error {
	if handler == nil {
		return errors.New("udp: nil handler")
	}
	// Cancel-via-Close: when ctx fires we close the conn from a
	// helper goroutine to unblock ReadFromUDP. The Serve goroutine
	// then unwinds with a closed-conn error, which we suppress. Serve
	// owns the helper and returns only after it did, so a cancelled
	// Serve has returned once the socket's Close has.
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

	buf := make([]byte, MaxDatagramSize+64) // small headroom for diagnostics
	readErrors := 0
	var lines loglimit.Limiter // the loop's lines about single reads
	for {
		n, src, err := l.conn.ReadFromUDP(buf)
		if err != nil {
			if l.isClosed() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if udperr.Oversized(err) {
				// A property of the datagram, not of the socket: a sender on
				// the link chooses its length, so it neither counts towards
				// the errors that end the loop nor pauses it.
				lines.Log(ctx, l.logger(), slog.LevelWarn, clock.MonotonicOf(clock.System{}), "matter.udp.oversized",
					slog.Int("max", len(buf)))
				continue
			}
			// A receive error is logged and the endpoint keeps listening,
			// as chip's UDP transport does (src/transport/raw/UDP.cpp:134-137
			// at 043d5633, OnUdpError logs "Failed to receive UDP
			// message"). Only a socket that is gone, or one that fails
			// every read for maxConsecutiveReadErrors in a row, ends the
			// loop — the caller then sees the error.
			readErrors++
			if udperr.Gone(err) || readErrors >= maxConsecutiveReadErrors {
				return fmt.Errorf("udp: read: %w", err)
			}
			lines.Log(ctx, l.logger(), slog.LevelWarn, clock.MonotonicOf(clock.System{}), "matter.udp.read_error",
				slog.Any("err", err),
				slog.Int("count", readErrors))
			pause := clock.System{}.NewTimer(readErrorPause)
			select {
			case <-ctx.Done():
				pause.Stop()
				return nil
			case <-pause.C():
			}
			continue
		}
		readErrors = 0
		// Per-datagram goroutine + copy. Earlier code dispatched
		// synchronously on the same goroutine that owned the UDP read,
		// which serialised the whole receive pipeline behind whatever
		// the handler chose to block on. The Subscribe-Initial chunk
		// loop in `bridge/subscribe.go` blocks for up to
		// `perChunkStatusRespTimeout` (2 s) waiting for the
		// commissioner's IM:StatusResponse — but that StatusResponse
		// arrives on this same UDP socket and could not be processed
		// while the handler held the read goroutine. Net effect:
		// chip-tool retransmitted its StatusResponse four times, the
		// daemon timed out the wait, then drained all the retransmits
		// at once.
		// Spawning a fresh goroutine per datagram lets the Subscribe
		// handler's wait unblock as soon as the StatusResponse hits
		// the wire, cutting the round-trip from 2 s to ~1 ms.
		//
		// The receive buffer is reused on the next ReadFromUDP — must
		// copy before handing off.
		datagram := make([]byte, n)
		copy(datagram, buf[:n])
		if l.order != nil {
			if key, barrier, ok := l.order.key(datagram); ok {
				l.order.enqueue(l, key, barrier, datagram, src)
				continue
			}
		}
		// Bound concurrent dispatch: acquire a slot without blocking so the
		// read loop never stalls. When the pool is saturated (flood or genuine
		// burst) drop the datagram — UDP is unreliable and peers retransmit.
		select {
		case l.sem <- struct{}{}:
			l.inflight.Add()
			go func() {
				defer l.inflight.Done()
				defer l.done()
				defer func() { <-l.sem }()
				l.safeDispatch(handler, datagram, src)
			}()
		default:
			l.done()
		}
	}
}

// safeDispatch wraps handler in a defer-recover so a single bad
// datagram cannot kill the receive loop. Matter peers (especially
// during commissioning) send a wide variety of payload shapes; a
// malformed TLV decode that panics two layers up should NOT take
// down the listener and starve every other in-flight exchange.
//
// This is the only recover on the Matter datagram path, so it is also
// the only place a wire-triggered panic can be attributed: the panic
// value, the peer address and a stack are logged at ERROR and counted
// in [Listener.RecoveredPanics]. Without that record the symptom is a
// datagram that vanishes — pairing hangs, /health stays green, and the
// log holds nothing to grep for.
func (l *Listener) safeDispatch(handler Handler, buf []byte, src *net.UDPAddr) {
	defer func() {
		if r := recover(); r != nil {
			total := l.recoveredPanics.Add(1)
			if fn := l.panicHook.Load(); fn != nil {
				defer (*fn)()
			}
			peer := "<nil>"
			if src != nil {
				peer = src.String()
			}
			l.logger().Error("matter.udp.dispatch_panic",
				slog.Any("panic", r),
				slog.String("src", peer),
				slog.Int("datagram_bytes", len(buf)),
				slog.Uint64("recovered_total", total),
				slog.String("stack", string(debug.Stack())))
		}
	}()
	handler(buf, src)
}

// WaitIdle blocks until every handler a dispatch goroutine is running
// has returned, or ctx ends (its error is returned then). A host calls it
// after the serve loop stopped, so that no handler — and no host code a
// handler calls — still runs once shutdown reports done. With nothing to wait
// for it returns nil also when ctx has ended.
func (l *Listener) WaitIdle(ctx context.Context) error { return l.inflight.Wait(ctx) }

// RecoveredPanics reports how many handler panics this listener has
// recovered since it was created. Non-zero means a wire-triggered bug
// in the parsing or crypto layer swallowed at least one datagram.
func (l *Listener) RecoveredPanics() uint64 { return l.recoveredPanics.Load() }

// OnPanicRecovered sets fn to run once per handler panic the listener
// recovers, after it is counted and logged — the hook a metrics port
// counts with. nil removes it. Safe while the listener serves; fn runs on
// the dispatch goroutine and must not block.
func (l *Listener) OnPanicRecovered(fn func()) {
	if fn == nil {
		l.panicHook.Store(nil)
		return
	}
	l.panicHook.Store(&fn)
}

// Transport is the listener's transport, [route.TransportUDP]: the
// client stack's exchange manager binds UDP routes only to it.
func (l *Listener) Transport() route.Transport { return route.TransportUDP }

// Send transmits a datagram to dst. Returns [ErrPayloadTooLarge] if
// the payload exceeds [MaxDatagramSize] and [ErrListenerClosed] after
// Close.
func (l *Listener) Send(dst *net.UDPAddr, payload []byte) error {
	if len(payload) > MaxDatagramSize {
		return fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, len(payload))
	}
	if l.isClosed() {
		return ErrListenerClosed
	}
	if _, err := l.conn.WriteToUDP(payload, dst); err != nil {
		return fmt.Errorf("udp: write %s: %w", dst, err)
	}
	return nil
}

// Close shuts the listener down. Idempotent and synchronous for every
// caller: a Close that finds another one closing the socket (Serve's
// cancel, a host's shutdown) waits for it, so the socket's address is
// free once any Close returned. The socket's error goes to the Close
// that ran it; the others return nil.
func (l *Listener) Close() error {
	var err error
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.closed = true
		l.mu.Unlock()
		err = l.conn.Close()
	})
	return err
}

func (l *Listener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// maxConsecutiveReadErrors bounds how many reads in a row may fail before
// [Listener.Serve] gives up on the socket; readErrorPause spaces them so a
// failing socket does not spin.
const (
	maxConsecutiveReadErrors = 100
	readErrorPause           = 10 * time.Millisecond
)

// logger is the Listener's logger; a value built without its constructor
// logs through slog.Default().
func (l *Listener) logger() *slog.Logger {
	if l.log != nil {
		return l.log
	}
	return slog.Default()
}
