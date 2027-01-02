// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/PeerConnection.ts (matter.js) — pin lifts are followed function by function.

package peer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// kickOrigin says who kicked the connection process.
type kickOrigin int

const (
	kickDiscover kickOrigin = iota // DNS-SD discovery found the fallback address
	kickConnect                    // Peer.Kick or ConnectOptions.Kick
	kickAwake                      // Peer.KickAwake
)

func (o kickOrigin) String() string {
	switch o {
	case kickDiscover:
		return "discover"
	case kickAwake:
		return "awake"
	case kickConnect:
	}
	return "connect"
}

// attempt is the connection attempt to one address over one transport.
type attempt struct {
	addr   discovery.Address
	tcp    bool
	addrNo int
	// startedAt is when the attempt began; the wait for the next address counts
	// from it (connection.lastAttemptAt), and so does the address's own.
	startedAt time.Time
	ctx       context.Context
	cancel    context.CancelFunc
	// exchange is the CASE exchange of the current try, which the kick
	// reads.
	exchange atomic.Pointer[exchange.Exchange]
	// busyUntil is the deadline of the last Busy this attempt received —
	// the raw minimum wait the peer asked for (holdBusyAt), never moved
	// earlier; zero when none holds. Only the attempt's own goroutine
	// (connection.connect) reads and writes it.
	busyUntil time.Time
}

// kick emits a kick through the throttle: at most one per
// KickThrottleInterval, the others are dropped.
func (c *connection) kick(origin kickOrigin) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kickLocked(origin)
}

func (c *connection) kickLocked(origin kickOrigin) {
	now := c.p.set.clock.Now()
	if !c.lastKickAt.IsZero() && !c.lastKickAt.Add(c.timing.KickThrottleInterval).Before(now) {
		return
	}
	c.lastKickAt = now
	for h := range c.kicks.Values() {
		h(origin)
	}
}

// connect attempts the address until the attempt is aborted. The tries share
// one [initialContactSchedule]: what the address has cost so far decides how
// the next Sigma1 is sent.
func (c *connection) connect(att *attempt) {
	p := c.p
	schedule := newInitialContactSchedule(c.timing, func() {
		p.goWork(func() {
			p.events.establishmentUnresponsive.Emit(p.log, observerPanic, "establishment_unresponsive", struct{}{})
		})
	})
	for n := 1; att.ctx.Err() == nil; n++ {
		if err := c.attemptOnce(att, schedule, n); err != nil {
			c.handleConnectionError(err, att)
		}
	}
}

// attemptOnce makes one CASE handshake with the address and adopts its
// session, sending Sigma1 as the schedule's next attempt says. It returns an
// error only for a failure that asks for a pause. A kick that restarts the
// attempt, an abort, and a Sigma1 the peer never acknowledged return nil: the
// next try begins at once.
func (c *connection) attemptOnce(att *attempt, schedule *initialContactSchedule, attemptNo int) error {
	p := c.p
	// The previous try's exchange is not this try's: until the handshake
	// creates the new one the kick sees none. Measured on the closed exchange
	// of the try before, a refresh attempt would pass the blocker and be
	// restarted before it sent anything.
	att.exchange.Store(nil)
	if p.set.isDisconnected() {
		return ErrNotConnectable
	}
	fabric, ok := p.set.ctx.Fabrics(p.address)
	if !ok {
		return fmt.Errorf("%w with index %d", ErrNoFabric, p.address.FabricIndex)
	}
	if !c.waitOutBusy(att) {
		return nil
	}
	p.set.events.contactAttempt.Emit(p.log, observerPanic, "contact_attempt", exchangeseam.ContactAttempt{
		FabricIndex: uint8(p.address.FabricIndex), NodeID: uint64(p.address.NodeID), Addr: att.addr.AddrPort(), TCP: att.tcp,
	})
	c.mu.Lock()
	markedFallback := c.candidates.isFallback(att.addr.AddrPort())
	retained := c.retainedLocked(att.addr.AddrPort())
	c.mu.Unlock()

	a, err := schedule.begin(c.isDelayedFallback(att))
	if err != nil {
		return err
	}
	defer a.dispose()
	local, restart := context.WithCancel(att.ctx)
	defer restart()
	margin := c.margin
	notifiers := exchange.Options{
		PeerAdditionalMrpDelay: &margin,
		OnSend: func(n int) {
			if n > 0 {
				// Retransmitting: let discovery look for a fresh address.
				p.status.SetReachable(false)
			}
			a.onSend(n)
		},
		OnReceive: func(*exchange.Message, bool) {
			p.status.SetLastReceiptAt(p.set.clock.Now())
			a.onReceive()
		},
	}
	c.mu.Lock()
	c.kicks.Set(att, func(origin kickOrigin) { c.onKickLocked(origin, att, a, restart) })
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.kicks.Delete(att)
		c.mu.Unlock()
	}()

	// A peer that does not answer is not to fill the log.
	logConnecting := p.log.Info
	if a.isRefresh {
		logConnecting = p.log.Debug
	}
	logConnecting("matter.controller.peer.connecting",
		slog.String("address", att.addr.String()), slog.Int("address_index", att.addrNo), slog.Int("attempt", attemptNo),
		slog.Bool("fallback", markedFallback), slog.Bool("retained", retained))
	params := p.SessionParameters()
	opts := handshake.CASEOptions{
		PeerParameters:                 &params,
		MaxInitialRetransmissions:      a.maxTransmissions,
		MaxInitialRetransmissionTime:   a.maxRetransmissionTime,
		InitialRetransmissionTime:      a.initialRetransmissionTime,
		InitialRetransmissionTimeLimit: a.retransmissionTimeLimit,
		InitialBackoffOffset:           a.backoffOffset,
		Exchange:                       notifiers,
		OnExchange:                     att.exchange.Store,
		Logger:                         p.log,
	}
	if r := p.set.ctx.Resumption; r != nil {
		opts.Resumption = r
	}
	r, ch, err := c.attemptRoute(local, att)
	if err != nil || !r.IsValid() {
		return err
	}
	// A Busy at another address may have arrived while the socket opened
	// (only a TCP dial takes time).
	if !c.waitOutBusy(att) {
		if ch != nil {
			_ = ch.Close(local)
		}
		return nil
	}
	s, _, err := handshake.CASE(local, p.set.ctx.Exchanges, r, fabric, p.address.NodeID, opts)
	if err == nil && att.tcp && p.tcpDenied(s.ReportedParameters()) {
		// The session is up over TCP, yet the peer reports no TCP server: it
		// is marked and the session dropped.
		p.MarkTCPUnsupported()
		s.Close()
		return ErrTCPUnsupported
	}
	if err == nil {
		c.adopt(s)
		return nil
	}
	if ch != nil {
		// No session took the connection over.
		_ = ch.Close(local)
	}
	c.holdBusyAt(att, err)
	if local.Err() != nil {
		return nil
	}
	return c.afterFailure(att, a, err)
}

// holdBusyAt records a Busy answer's minimum wait before anything else
// looks at the failure — the schedule (afterFailure) and the error handler
// (handleConnectionError): the raw delay the peer asked for, without the
// jitter and whatever the handler returns, so no handler delay shortens
// it.
//
// The attempt that received it is held at every address (att.busyUntil,
// waitOutBusy); every attempt of the peer only when it came from the
// address a session proved to be the node's (Peer.provenAddress,
// Peer.holdBusy). matter.js holds the connection process for a Busy from
// any address
// (packages/protocol/src/peer/PeerConnection.ts:536-545 at 2fc8945be;
// notes/parity/by_design.md, BD-Matter-PeerBusyDeadline).
func (c *connection) holdBusyAt(att *attempt, err error) {
	busy, ok := busyDelayOf(err)
	if !ok || busy <= 0 {
		return
	}
	if until := c.p.set.clock.Now().Add(busy); until.After(att.busyUntil) {
		att.busyUntil = until
	}
	if c.p.provenAddress(att.addr) {
		c.p.holdBusy(busy)
	}
}

// waitOutBusy holds the attempt's next Sigma1 until the Busy deadlines that
// hold it passed — the peer's (Peer.busyRemaining) and the attempt's own
// (attempt.busyUntil) — plus a jitter of up to DelayAfterNetworkError, drawn
// once per call, which spreads the attempts that wait for one deadline; false
// when the attempt ended first. A deadline may move while it waits — the peer
// answered Busy again — so it looks again after each wait and adds the same
// jitter.
func (c *connection) waitOutBusy(att *attempt) bool {
	jitter := time.Duration(-1)
	for {
		d := c.p.busyRemaining()
		if !att.busyUntil.IsZero() {
			d = max(d, att.busyUntil.Sub(c.p.set.clock.Now()))
		}
		if d <= 0 {
			return true
		}
		if jitter < 0 {
			jitter = jitterOf(c.timing, c.p.set.rand)
		}
		c.p.log.Debug("matter.controller.peer.busy_wait", slog.String("address", att.addr.String()), slog.Duration("delay", d+jitter))
		if !c.sleep(att.ctx, d+jitter) {
			return false
		}
	}
}

// jitterOf is a random part of DelayAfterNetworkError, in whole milliseconds.
func jitterOf(timing Timing, rand func() float64) time.Duration {
	return time.Duration(math.Round(rand()*float64(timing.DelayAfterNetworkError.Milliseconds()))) * time.Millisecond
}

// afterFailure ends the attempt a with its handshake's err. The schedule
// judges it: an unacknowledged Sigma1 is no failure but the schedule moving
// on (nil); anything else is returned for a pause.
func (c *connection) afterFailure(att *attempt, a *contactAttempt, err error) error {
	log := c.p.log.With(slog.String("address", att.addr.String()))
	switch a.fail(err) {
	case contactSwitched:
		log.Info("matter.controller.peer.sigma1_refresh", slog.Any("err", err))
		// The node never acknowledged: the next address starts at once
		// (advanceAfterFailure; refreshes after this do not advance again).
		c.advanceAfterFailure(att)
		return nil
	case contactRefreshed:
		log.Debug("matter.controller.peer.sigma1_refresh_again")
		return nil
	case contactRestarted:
		return nil
	}
	return err
}

// isDelayedFallback reports whether att is at the fallback and another
// address was tried before: its Sigma1 then goes out at the longest retry
// delay.
func (c *connection) isDelayedFallback(att *attempt) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.candidates.isFallback(att.addr.AddrPort()) && c.addrsAttempted > 1
}

// attemptRoute is the route an attempt's handshake runs on: the UDP
// route to the attempt's address, or — for a TCP attempt — the route the
// manager names the connection by that the attempt opens first, which
// binds the handshake's sessions to it. The zero route without an error is a
// dial ctx ended.
func (c *connection) attemptRoute(ctx context.Context, att *attempt) (route.Route, exchange.Channel, error) {
	if !att.tcp {
		return route.UDP(att.addr.AddrPort()), nil, nil
	}
	dial := c.p.set.ctx.DialTCP
	if dial == nil {
		return route.Route{}, nil, ErrNoTCP
	}
	ch, err := dial(ctx, att.addr.UDPAddr())
	if err != nil {
		if ctx.Err() != nil {
			return route.Route{}, nil, nil //nolint:nilerr // a dial the attempt's end cut short ends the attempt, no error
		}
		return route.Route{}, nil, fmt.Errorf("%w: %w", exchange.ErrNetwork, err)
	}
	r, err := c.p.set.ctx.Exchanges.AttachChannel(ch)
	if err != nil {
		_ = ch.Close(ctx)
		return route.Route{}, nil, err
	}
	return r, ch, nil
}

// onKickLocked is the kick handler of one attempt: it restarts the attempt's
// exchange when the schedule's attempt has no blocker — Sigma1 retransmitted
// enough across the schedule's attempts, the peer not answered yet, a restart
// saving enough — and the last restart of the process is older than the
// origin's cooldown. The thresholds are the connection's timing.
func (c *connection) onKickLocked(origin kickOrigin, att *attempt, a *contactAttempt, restart context.CancelFunc) {
	x := att.exchange.Load()
	if x == nil {
		return
	}
	log := c.p.log.With(slog.String("address", att.addr.String()), slog.String("origin", origin.String()))
	if origin == kickAwake {
		// The peer said that it listens now and will not for long: a saving or
		// a cooldown that is right for a guess would make it miss this Sigma1.
		if a.waiting() {
			log.Debug("matter.controller.peer.kick_restart")
			a.restart()
			restart()
		}
		return
	}
	delayed := c.candidates.isFallback(att.addr.AddrPort()) && c.addrsAttempted > 1
	if why := a.kickBlocker(x.RetransmissionRestartSaving(), delayed); why != kickAllowed {
		if why == kickBlockedSaving {
			log.Debug("matter.controller.peer.kick_suppressed", slog.String("reason", "the next transmission is near"))
		}
		return
	}
	if c.restartAllowedLocked(origin) {
		log.Info("matter.controller.peer.kick_restart")
		a.restart()
		restart()
		return
	}
	log.Debug("matter.controller.peer.kick_suppressed", slog.Duration("since_last_restart", c.p.set.clock.Now().Sub(c.lastRestartAt)))
}

// restartAllowedLocked is the per-origin restart cooldown of the kick
// handler, shared by every attempt of the process: true, and the restart
// recorded, when no restart happened yet or the last one is at least the
// origin's cooldown old, on the connection's timing.
func (c *connection) restartAllowedLocked(origin kickOrigin) bool {
	threshold := c.timing.KickRestartCooldown.Connect
	if origin == kickDiscover {
		threshold = c.timing.KickRestartCooldown.AddressChange
	}
	now := c.p.set.clock.Now()
	if c.lastRestartAt.IsZero() || now.Sub(c.lastRestartAt) >= threshold {
		c.lastRestartAt = now
		return true
	}
	return false
}

// handleConnectionError chooses the pause after a failed attempt
// (classifyError) and sleeps it. A network error marks the service
// unreachable. The error handler is consulted when a pause was chosen; it may
// replace it or end the process.
func (c *connection) handleConnectionError(err error, att *attempt) {
	p := c.p
	if errors.Is(err, ErrTCPUnsupported) {
		// The peer accepted TCP but denies it: with TCP required that is fatal; otherwise the process ends, the
		// peer is flagged, and Connect reconnects over UDP.
		if c.required != nil && *c.required == route.TransportTCP {
			p.log.Error("matter.controller.peer.tcp_required_unsupported", slog.String("address", att.addr.String()))
			c.mu.Lock()
			c.fatal = err
			c.mu.Unlock()
		} else {
			p.log.Info("matter.controller.peer.tcp_unsupported_fallback", slog.String("address", att.addr.String()))
		}
		c.cancel()
		return
	}
	delay, hasDelay, category := classifyError(err, c.timing, p.set.rand, c.deleteResumptionRecord)
	if flagsUnreachable(err) {
		p.status.SetReachable(false)
	}
	if advancesOnFailure(err, category) {
		c.advanceAfterFailure(att)
	}
	var refusal *exchange.StatusReportError
	if category == failurePeer && errors.As(err, &refusal) {
		c.mu.Lock()
		c.refusal = refusal
		c.mu.Unlock()
	}
	log := p.log.With(slog.String("address", att.addr.String()))
	if hasDelay && c.handleError != nil {
		d, replace, fatal := c.handleError(err)
		if fatal != nil {
			log.Error("matter.controller.peer.fatal", slog.Any("err", fatal))
			c.mu.Lock()
			c.fatal = fatal
			c.mu.Unlock()
			c.cancel()
			return
		}
		if replace {
			delay = d
		}
	}
	switch category {
	case failureBusy:
		log.Info("matter.controller.peer.busy", slog.Duration("retry_in", delay))
	case failureResumption:
		log.Warn("matter.controller.peer.resumption_rejected")
	default:
		log.Warn("matter.controller.peer.connect_error", slog.String("category", string(category)), slog.Duration("retry_in", delay), slog.Any("err", err))
	}
	if att.ctx.Err() != nil || delay <= 0 {
		return
	}
	c.sleep(att.ctx, delay)
}

// advancesOnFailure reports whether a failed attempt starts the next
// address at once: a timeout or another transient error (the
// "network" category), or a failure of the socket to send — the node was
// not reached. A status report means it was, and keeps the stagger.
func advancesOnFailure(err error, category failure) bool {
	return category == failureNetwork || errors.Is(err, exchange.ErrNetwork)
}

// advanceAfterFailure starts the next address at once: the delay is
// reset and the scheduler woken — also when nothing is pending yet, so an
// address queued after the failure starts as soon as it arrives, as
// connectedhomeip's ResolvingAddress state takes the next result the
// resolver delivers. DelayBeforeNextAddress stays the stagger between
// attempts still in flight; a withdrawn address ends it too
// (deleteAddressLocked). Besides the errors of advancesOnFailure, an
// unacknowledged Sigma1 whose contact schedule switches to fresh ones
// (afterFailure, contactSwitched) advances: in connectedhomeip that is
// the CHIP_ERROR_TIMEOUT the exchange's response timer reports once the
// retransmissions are exhausted (src/messaging/ReliableMessageMgr.cpp:186-205,
// src/protocols/secure_channel/CASESession.cpp:610-619 at connectedhomeip
// 043d5633).
//
// A deviation from matter.js, which starts the next address
// delayBeforeNextAddress after the previous attempt started, whatever
// became of it: its scheduler waits out the rest of the delay
// (packages/protocol/src/peer/PeerConnection.ts:244-264 at 2fc8945be), and
// begins it anew only when the fallback is retired
// (packages/protocol/src/peer/PeerConnection.ts:308-311). connectedhomeip moves to the
// next resolved address at once when CASE fails with a timeout or busy
// (OperationalSessionSetup::OnSessionEstablishmentError → TryNextResult,
// src/app/OperationalSessionSetup.cpp:454-484 at connectedhomeip
// 043d5633). Reason: a dead first candidate — issue 478, a border
// router's address published for a Thread node — otherwise costs every
// reconnect the full stagger.
//
// An attempt whose address was deleted meanwhile advances nothing: its deletion
// did (deleteAddressLocked), and the wait that runs now is another attempt's.
func (c *connection) advanceAfterFailure(att *attempt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if running, _ := c.candidates.attempts.Get(target{addr: att.addr, tcp: att.tcp}.key()); running != att {
		return
	}
	c.lastAttemptAt = time.Time{}
	c.signal()
}

// flagsUnreachable is the rediscovery gate of handleConnectionError: a
// failure of the socket to send (ENETUNREACH, EHOSTUNREACH), also as the
// cause of another error, may mean the address no longer routes, so the
// service is marked unreachable for DNS-SD to look again; a transient
// peer error is left to the MRP path.
func flagsUnreachable(err error) bool { return errors.Is(err, exchange.ErrNetwork) }

// failure is the kind of a failed attempt, which its log line names.
type failure string

const (
	// failureBusy: the peer asked to come back later.
	failureBusy failure = "busy"
	// failureResumption: the peer no longer knows the resumption record,
	// which is deleted.
	failureResumption failure = "resumption"
	// failurePeer: the peer refused.
	failurePeer failure = "peer"
	// failureNetwork: the peer was not reached, or fell silent.
	failureNetwork failure = "network"
	// failureGeneral: anything else.
	failureGeneral failure = "general"
)

// classifyError is the pause after a failed attempt, whether there is one,
// and the kind of the failure. A Busy status waits what the peer asked for
// and a jitter; the raw wait was recorded before (holdBusyAt). A
// NoSharedTrustRoots status whose resumption record could be deleted retries
// at once, for a full handshake may do; deleteRecord runs for no other. The
// pauses are matter.js's
// (packages/protocol/src/peer/PeerConnection.ts:742-765 at 2fc8945be).
func classifyError(err error, timing Timing, rand func() float64, deleteRecord func() bool) (delay time.Duration, hasDelay bool, category failure) {
	var sre *exchange.StatusReportError
	switch {
	case errors.As(err, &sre):
		r := sre.Report
		switch {
		case isBusy(r):
			busy, _ := busyDelayOf(err)
			return busy + jitterOf(timing, rand), true, failureBusy
		case mrp.SecureChannelStatusCode(r.Protocol) == mrp.SecureChannelStatusNoSharedTrustRoots && deleteRecord():
			return 0, false, failureResumption
		default:
			return timing.DelayAfterPeerError, true, failurePeer
		}
	case errors.Is(err, exchange.ErrTransient):
		return timing.DelayAfterNetworkError, true, failureNetwork
	default:
		return timing.DelayAfterUnhandledError, true, failureGeneral
	}
}

// isBusy reports whether r is a Busy status report carrying the peer's
// minimum wait.
func isBusy(r mrp.StatusReport) bool {
	return r.General == mrp.GeneralStatusBusy && mrp.SecureChannelStatusCode(r.Protocol) == mrp.SecureChannelStatusBusy && len(r.Data) == 2
}

// busyDelayOf is the minimum wait a Busy status report asks for: its protocol
// data, two bytes, little-endian, in milliseconds. It is false for any other
// error.
func busyDelayOf(err error) (time.Duration, bool) {
	var sre *exchange.StatusReportError
	if !errors.As(err, &sre) || !isBusy(sre.Report) {
		return 0, false
	}
	return time.Duration(binary.LittleEndian.Uint16(sre.Report.Data)) * time.Millisecond, true
}

// deleteResumptionRecord forgets the peer's resumption record and reports
// whether there was one. It runs on the connection process's context without
// its cancellation: the record goes also when the process is ending.
func (c *connection) deleteResumptionRecord() bool {
	r := c.p.set.ctx.Resumption
	if r == nil {
		return false
	}
	ok, err := r.DeleteResumptionRecord(context.WithoutCancel(c.ctx), c.p.address)
	if err != nil {
		c.p.log.Error("matter.controller.peer.resumption_delete_failed", slog.Any("err", err))
	}
	return ok
}
