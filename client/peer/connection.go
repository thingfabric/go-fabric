// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/transport/route"
)

// ErrNotConnectable is the error of a connection attempt after
// [Set.Disconnect]. The connection process treats it as any error it does not
// know.
var ErrNotConnectable = errors.New("peer: client networking is not initialized")

// ErrClosed is the error of [Peer.Connect] on a closed peer.
var ErrClosed = errors.New("peer: closed")

// UnreachableError ends a [Peer.Connect] whose wait for a session ran out. It
// is transient ([exchange.ErrTransient]).
type UnreachableError struct {
	// TimeOffline is how long the peer had been unreachable.
	TimeOffline time.Duration
	// Refusal is the last answer of the peer, or of whatever has its address,
	// that refused a session while the connection was tried, other than that it
	// is busy; nil when nothing answered. It is not authenticated. The error
	// does not unwrap to it: to most callers the peer is unreachable, for
	// whatever reason.
	Refusal *exchange.StatusReportError
}

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("peer: unreachable for %s", e.TimeOffline)
}

// Is makes the error match exchange.ErrTransient.
func (e *UnreachableError) Is(target error) bool { return target == exchange.ErrTransient }

// WaitEndedError ends a [Peer.Connect] whose context ended after the peer had
// refused a session. It unwraps to the context's error.
type WaitEndedError struct {
	// Err is the context's error.
	Err error
	// Refusal is that of [UnreachableError].
	Refusal *exchange.StatusReportError
}

func (e *WaitEndedError) Error() string {
	return "peer: the wait for a session ended: " + e.Err.Error()
}

// Unwrap gives the context's error.
func (e *WaitEndedError) Unwrap() error { return e.Err }

// ConnectOptions configures [Peer.Connect].
type ConnectOptions struct {
	// ConnectionTimeout bounds the wait for a session: 0 is the set's
	// DefaultConnectionTimeout, a negative value waits without bound.
	// Unless Kick is set, the time the peer has already been offline is
	// deducted.
	ConnectionTimeout time.Duration
	// Kick kicks a connection process already running.
	Kick bool
	// Timing overrides the set's timing for a process this call starts.
	Timing *Timing
	// HandleError replaces the set's error handler for a process this call
	// starts.
	HandleError ErrorHandler
	// Network names the network profile whose throttle the connection process
	// takes a slot of — its connect sub-profile when it has one — for a
	// process this call starts; "" is the peer's medium profile. A sustained
	// subscription to a LIT ICD names "icdLit", the unthrottled one: such a
	// peer listens only briefly, and a queued subscribe would miss it. A name
	// no profile has fails the call with [ErrUnknownNetworkProfile].
	Network string
	// AdditionalMrpDelay, when set, is the MRP margin of the CASE exchange in
	// place of the medium profile's connect margin.
	AdditionalMrpDelay *time.Duration
	// RequiredTransport is a hard transport constraint for a process this
	// call starts, TCP for a Large Message exchange; nil for none.
	RequiredTransport *route.Transport
	// PreferredTransport overrides the peer's transport preference for a
	// process this call starts; nil keeps it.
	PreferredTransport *route.Transport
}

// connection is one run of the connection process of a peer. It attempts CASE
// at the addresses discovery finds and at the one the peer was last reached
// at, over UDP or TCP, until one attempt has a session.
//
// The parts are four: this file runs the process, schedule.go decides which
// address is attempted when, retention.go which ones are kept after discovery
// withdrew them, and attempt.go makes the attempts. The addresses are in one
// table (candidates).
//
// Its behaviour is that of matter.js's PeerConnection
// (packages/protocol/src/peer/PeerConnection.ts:100-822 at 2fc8945be): the
// addresses, their order, the pauses and what ends an attempt. Where it goes
// ahead of matter.js, the function that does names it.
type connection struct {
	p           *Peer
	timing      Timing
	handleError ErrorHandler
	// network and margin are the profile the process holds a slot of and
	// the CASE exchanges' MRP margin.
	network *NetworkProfile
	margin  time.Duration
	// required and preferred are the transport options of the call that
	// started the process.
	required, preferred *route.Transport
	ctx                 context.Context
	cancel              context.CancelFunc
	done                chan struct{}
	workers             sync.WaitGroup
	wake                chan struct{}
	// awaited is closed by the first caller with a connection timeout that
	// waits: the process then goes ahead of those nobody has a deadline for
	// in the queue of its network profile. After a power cut those are the
	// subscriptions of every node, and a command to a node at the queue's
	// end would fail though the node is there.
	awaited     chan struct{}
	awaitedOnce sync.Once

	// mu guards the connection's state: every field below it.
	mu             sync.Mutex
	session        *exchange.Session
	fatal          error
	refusal        *exchange.StatusReportError // see UnreachableError
	candidates     candidates
	lastAttemptAt  time.Time
	addrsAttempted int
	lastRestartAt  time.Time
	lastKickAt     time.Time
	// kicks are the tries a kick may restart, in the order they began. The
	// restart cooldown is the process's, so the first that could restart is
	// the one that does.
	kicks ordered.Map[*attempt, func(kickOrigin)]
	// refall wakes retireStaleFallback when the fallback was marked or a
	// retention ended — a change the service's own notification does not
	// carry (rewakeLocked).
	refall chan struct{}
	// hintLimitLogged records that the process said it passed hinted
	// addresses over at MaxHintedAddresses.
	hintLimitLogged bool
}

// initiateConnection starts the peer's connection process unless one runs,
// which it kicks when opts asks, and returns the process. It returns none,
// and no error, when the peer has got a session since the caller looked.
func (p *Peer) initiateConnection(opts ConnectOptions) (*connection, error) {
	// The network profile reads the peer's medium through the host's hook
	// (Peer.SetMedium), which may take the host's own lock: it runs before
	// the peer's lock, as the host's fabric lookup does (ADR 0026 P6).
	network, margin, netErr := p.connectNetwork(opts)
	transports := p.ResolveTransports(opts.RequiredTransport, opts.PreferredTransport)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.connecting; c != nil {
		if opts.Kick {
			go c.kick(kickConnect)
		}
		return c, nil
	}
	if p.closed {
		return nil, ErrClosed
	}
	// A session that a process adopted since the caller looked — the
	// process has already ended — answers the caller: no second CASE
	// handshake. The check runs under the lock that adopting a session
	// takes.
	if p.liveSessionLocked(transports) {
		return nil, nil //nolint:nilnil // documented: no process is needed
	}
	if netErr != nil {
		return nil, netErr
	}
	setTiming := p.set.Timing()
	timing := setTiming
	if opts.Timing != nil {
		timing = Merge(setTiming, *opts.Timing)
	}
	handleError := opts.HandleError
	if handleError == nil {
		handleError = p.set.errorHandler()
	}
	ctx, cancel := context.WithCancel(p.ctx)
	c := &connection{
		p:           p,
		timing:      timing,
		handleError: handleError,
		network:     network,
		margin:      margin,
		required:    opts.RequiredTransport,
		preferred:   opts.PreferredTransport,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		wake:        make(chan struct{}, 1),
		awaited:     make(chan struct{}),
		refall:      make(chan struct{}, 1),
	}
	p.connecting = c
	p.workers.Add(1)
	go func() {
		defer p.workers.Done()
		c.run()
		p.mu.Lock()
		if p.connecting == c {
			p.connecting = nil
		}
		p.connectionInitiatedAt = time.Time{}
		p.mu.Unlock()
		cancel()
		close(c.done)
	}()
	return c, nil
}

// Connect returns a live session with the peer, establishing one when none
// exists: the newest live session is returned; otherwise the shared
// connection process starts (or is kicked) and Connect waits for it within
// the connection timeout, then looks again. A process that ended with a fatal
// error returns it; a timeout is a [*UnreachableError]; a closed peer
// [ErrClosed]. When the peer's DNS-SD cache closes, the process ends with an
// error that is both [ErrClosed] and [discovery.ErrClosed]. A process that waits
// for its place in the network profile's queue goes ahead of those that no
// Connect with a connection timeout waits for. With a transport
// list ([Peer.ResolveTransports]) the newest session over its first transport
// that has one is returned.
func (p *Peer) Connect(ctx context.Context, opts ConnectOptions) (*exchange.Session, error) {
	for {
		if s := p.sessionFor(p.ResolveTransports(opts.RequiredTransport, opts.PreferredTransport)); s != nil {
			return s, nil
		}
		// The process is shared and outlives this call: it runs on the
		// peer's context, not ctx.
		c, err := p.initiateConnection(opts) //nolint:contextcheck // see above
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		if err := p.waitFor(ctx, c, opts); err != nil {
			return nil, err
		}
	}
}

// waitFor waits for the process c within the connection timeout.
func (p *Peer) waitFor(ctx context.Context, c *connection, opts ConnectOptions) error {
	timeout := opts.ConnectionTimeout
	if timeout == 0 {
		timeout = p.set.Timing().DefaultConnectionTimeout
	}
	var expired <-chan struct{}
	if timeout > 0 {
		if !opts.Kick {
			timeout -= p.TimeOffline()
		}
		if timeout <= 0 {
			return c.unreachable()
		}
		c.awaitedOnce.Do(func() { close(c.awaited) })
		ch := make(chan struct{})
		t := p.set.clock.AfterFunc(timeout, func() { close(ch) })
		defer t.Stop()
		expired = ch
	}
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.fatal
	case <-ctx.Done():
		if refusal := c.unreachable().Refusal; refusal != nil {
			return &WaitEndedError{Err: ctx.Err(), Refusal: refusal}
		}
		return ctx.Err()
	case <-p.ctx.Done():
		return ErrClosed
	case <-expired:
		return c.unreachable()
	}
}

// unreachable is the error of a wait for the process that ran out.
func (c *connection) unreachable() *UnreachableError {
	c.mu.Lock()
	refusal := c.refusal
	c.mu.Unlock()
	return &UnreachableError{TimeOffline: c.p.TimeOffline(), Refusal: refusal}
}

// Kick kicks the connection process: an attempt whose CASE exchange has
// retransmitted enough restarts with a fresh backoff, rate-limited.
func (p *Peer) Kick() {
	p.mu.Lock()
	c := p.connecting
	p.mu.Unlock()
	if c != nil {
		c.kick(kickConnect)
	}
}

// KickAwake has a running connection process send its Sigma1 anew at once, to
// every address it attempts and that has not answered. It is for a peer that
// said it listens at this moment, as a sleeping device does with its Check-In:
// the pauses between two Sigma1 grow to minutes, and the device is asleep again
// after seconds. Unlike [Peer.Kick] no cooldown but KickThrottleInterval holds it
// back.
func (p *Peer) KickAwake() {
	p.mu.Lock()
	c := p.connecting
	p.mu.Unlock()
	if c != nil {
		c.kick(kickAwake)
	}
}

// TimeOffline is how long the connection process has been trying, 0 when none
// runs.
func (p *Peer) TimeOffline() time.Duration {
	p.mu.Lock()
	at := p.connectionInitiatedAt
	p.mu.Unlock()
	if at.IsZero() {
		return 0
	}
	return p.set.clock.Now().Sub(at)
}

// stopConnecting aborts the connection process and waits for it.
func (p *Peer) stopConnecting(ctx context.Context) {
	p.mu.Lock()
	c := p.connecting
	p.mu.Unlock()
	if c == nil {
		return
	}
	c.cancel()
	select {
	case <-c.done:
	case <-ctx.Done():
	}
}

// sessionAdded aborts the connection process: a session from any source ends
// it.
func (p *Peer) sessionAdded() {
	p.mu.Lock()
	c := p.connecting
	p.mu.Unlock()
	if c != nil {
		c.cancel()
	}
}

// connectNetwork is the profile a connection process opts start throttles on
// and the MRP margin of its CASE exchanges. The two may come from different
// profiles: a named network changes the throttle only, for the margin follows
// the medium the messages cross.
func (p *Peer) connectNetwork(opts ConnectOptions) (*NetworkProfile, time.Duration, error) {
	networks := p.set.networks
	network, err := networks.Select(p, opts.Network)
	if err != nil {
		return nil, 0, err
	}
	medium := networks.ForPeer(p)
	margin := medium.Margins.Messaging
	if medium.Connect != nil {
		margin = medium.Connect.Margins.Messaging
	}
	if opts.AdditionalMrpDelay != nil {
		margin = *opts.AdditionalMrpDelay
	}
	if network.Connect != nil {
		network = network.Connect
	}
	return network, margin, nil
}

// run is the process: it holds a slot of its network profile throughout,
// follows the addresses of the service, and ends with the first session, a
// fatal error, or the peer.
func (c *connection) run() {
	p := c.p
	slot, err := c.network.Semaphore.obtain(c.ctx, c.awaited)
	if err != nil {
		return
	}
	defer slot.Close()
	p.mu.Lock()
	p.connectionInitiatedAt = p.set.clock.Now()
	p.mu.Unlock()
	settle := p.status.Connecting()

	changes := p.service.AddressChanges(c.ctx)
	c.goWork(c.scheduleAttempts)
	c.goWork(c.retireStaleFallback)
	c.mu.Lock()
	c.maybeAttemptFallbackLocked()
	c.mu.Unlock()

	for change := range changes {
		if !p.Dialable(change.Address.IP) {
			continue
		}
		c.mu.Lock()
		switch change.Kind {
		case discovery.AddressAdded:
			c.addAddressLocked(change.Address)
			c.anchorLocked()
		case discovery.AddressDeleted:
			c.withdrawnLocked(change.Address)
			c.maybeAttemptFallbackLocked()
		}
		c.mu.Unlock()
	}

	c.mu.Lock()
	// The stream ends with the process's context or with the cache. On a
	// closed cache the next process would end at once as well, so this one
	// is the last: Connect returns its error instead of starting another.
	if c.ctx.Err() == nil && c.session == nil && c.fatal == nil {
		c.fatal = fmt.Errorf("%w: %w", ErrClosed, discovery.ErrClosed)
	}
	connected := c.session != nil
	// A session, or the end of the process, ends every retention.
	for _, ap := range c.candidates.retained() {
		c.unretainLocked(ap)
	}
	c.mu.Unlock()
	if connected {
		p.status.SetReachable(true)
	}
	c.cancel()
	settle(len(p.Sessions()) > 0, nil)
	c.workers.Wait()
}

func (c *connection) goWork(fn func()) {
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		fn()
	}()
}

// signal wakes the scheduler: an address was added or deleted, or the
// delay was reset.
func (c *connection) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// sleep waits d on the peer's clock; false when ctx ended first.
func (c *connection) sleep(ctx context.Context, d time.Duration) bool {
	fired := make(chan struct{})
	t := c.p.set.clock.AfterFunc(d, func() { close(fired) })
	defer t.Stop()
	select {
	case <-fired:
		return true
	case <-ctx.Done():
		return false
	}
}

// adopt takes the session an attempt established and ends the process. Two
// attempts can establish one each before either is cancelled; the first is
// the process's, and the second is closed with a CloseSession, so that it
// takes no slot of the node's. matter.js keeps both
// (notes/parity/by_design.md, BD-Matter-SecondSessionClosed).
func (c *connection) adopt(s *exchange.Session) {
	p := c.p
	c.mu.Lock()
	first := c.session == nil
	if first {
		c.session = s
	}
	c.mu.Unlock()
	if !first {
		p.log.Debug("matter.controller.peer.second_session_closed", slog.Int("session_id", int(s.ID())))
		p.set.ctx.Exchanges.CloseSession(context.WithoutCancel(c.ctx), s)
		return
	}
	p.set.initiated.Store(s, struct{}{})
	go func() { <-s.Closing(); p.set.initiated.Delete(s) }()
	p.set.Adopt(s)
	c.cancel()
}
