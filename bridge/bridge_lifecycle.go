// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/clock"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/tcp"
	"thingfabric.dev/go-fabric/transport/udp"
)

// prepareStart is Start's work before it binds: the serve context's parent
// ([Bridge.handlerBase]) first — a hook that returns nil refuses the run
// with nothing to undo — then the required ports and the initial assembly.
func (b *Bridge) prepareStart(ctx context.Context) (context.Context, error) {
	base, err := b.handlerBase()
	if err != nil {
		return nil, err
	}
	if err := b.assembleWithRequiredPorts(ctx); err != nil {
		return nil, err
	}
	return base, nil
}

// assembleWithRequiredPorts is the part of [Bridge.Start] before any
// socket is bound: the required-port check and the initial topology
// assembly, which refuses a Groups server without group messaging
// ([Bridge.missingGroupMessaging]).
func (b *Bridge) assembleWithRequiredPorts(ctx context.Context) error {
	// The required ports (ErrPortMissing), before anything is assembled
	// or bound: a bridge without one would bind its socket, publish and
	// answer — wrongly. The PASE provider is not among them: it is
	// attached while a commissioning window is open and detached when it
	// closes, so a commissioned node starts without one on purpose.
	if err := b.missingRequiredPorts(); err != nil {
		return err
	}

	// The live PartsList of the root and the Aggregator.
	b.installDefaultPartsListProviders()

	// --- Topology assembly ---
	// Group messaging is required once the assembled topology serves a
	// Groups cluster; the assembly refuses it, still before the socket is
	// bound.
	if err := b.reassembleLocked(ctx, nil); err != nil {
		return fmt.Errorf("bridge: initial topology: %w", err)
	}
	return nil
}

// requiredPortFixedLocked reports whether the required ports are fixed:
// from the moment a [Bridge.Start] claims the bridge until that Start
// failed or a [Bridge.Stop] finished, unless a test lifted the check
// (requiredPortsUnchecked). The caller holds b.mu.
func (b *Bridge) requiredPortFixedLocked() bool {
	return !b.requiredPortsUnchecked && (b.started || b.startClaim.Load())
}

// missingRequiredPorts returns, joined, the error of every required port
// not attached: the ACL lister ([endpoint.UnenforcedACL] counts as one),
// the session lookup and its fabric, subject and PASE resolvers, the
// session registry, the ACK tracker, the
// subscription manager and the CASE handler provider. nil when all are.
func (b *Bridge) missingRequiredPorts() error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.requiredPortsUnchecked {
		return nil
	}
	var missing []error
	if b.aclLister == nil {
		missing = append(missing, ErrACLListerMissing)
	}
	if _, detached := b.sessions.(noopSessionLookup); b.sessions == nil || detached {
		missing = append(missing, ErrSessionLookupMissing)
	}
	if b.sessionRegistry == nil {
		missing = append(missing, ErrSessionRegistryMissing)
	}
	if b.ackTracker == nil {
		missing = append(missing, ErrAckTrackerMissing)
	}
	if b.subManager == nil {
		missing = append(missing, ErrSubscriptionManagerMissing)
	}
	if b.caseProvider == nil {
		missing = append(missing, ErrCaseHandlerProviderMissing)
	}
	return errors.Join(missing...)
}

// missingGroupMessaging returns [ErrGroupMessagingMissing] when topo —
// the topology an assembly is about to serve, at Start and at every
// Reassemble — serves a Groups cluster on some endpoint and no group
// messaging is attached; nil otherwise.
func (b *Bridge) missingGroupMessaging(topo *endpoint.Topology) error {
	b.mu.RLock()
	_, detached := b.groupMessaging.(noopGroupMessaging)
	attached := b.groupMessaging != nil && !detached
	unchecked := b.requiredPortsUnchecked
	b.mu.RUnlock()
	if attached || unchecked || topo == nil {
		return nil
	}
	for _, ep := range topo.Endpoints {
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv != nil && srv.MatterDescribe().ID == groupsdef.ClusterID {
				return ErrGroupMessagingMissing
			}
		}
	}
	return nil
}

// foreignVersion returns an [ErrEndpointVersion] that names the first
// endpoint of topo without a Matter version or at another than the
// bridge's; nil when every endpoint, the parts included, is at it.
func (b *Bridge) foreignVersion(topo *endpoint.Topology) error {
	for _, ep := range topo.Endpoints {
		switch {
		case ep == nil || ep.Version == b.cfg.Version:
		case ep.Version == nil:
			return fmt.Errorf("%w: endpoint %d has none", ErrEndpointVersion, ep.ID)
		default:
			return fmt.Errorf("%w: endpoint %d is at %s, the bridge at %s", ErrEndpointVersion, ep.ID, ep.Version.Line(), b.cfg.Version.Line())
		}
	}
	return nil
}

// unattachedRootGeneralCommissioning returns
// [ErrRootGeneralCommissioningUnattached] when topo's root serves a
// GeneralCommissioning server and attached is false — no
// [Bridge.AttachRootClusters] set replaced the snapshot's root servers, so
// the server holds no port of this bridge; nil otherwise, and nil while a
// test lifted the required-port check.
func (b *Bridge) unattachedRootGeneralCommissioning(topo *endpoint.Topology, attached bool) error {
	b.mu.RLock()
	unchecked := b.requiredPortsUnchecked
	b.mu.RUnlock()
	if attached || unchecked || topo == nil {
		return nil
	}
	root := topo.FindByID(0)
	if root == nil {
		return nil
	}
	for _, srv := range endpoint.ClusterServers(root) {
		if srv != nil && srv.MatterDescribe().ID == generalCommissioningClusterID {
			return ErrRootGeneralCommissioningUnattached
		}
	}
	return nil
}

// seedCounters starts the unsecured message counter and the exchange-id
// counter at random values, as both references start them, so a process
// restart does not replay the same numbers from 1.
//
// The unsecured counter starts at a random 28-bit value plus one, the
// first message taking the next: matter.js
// packages/protocol/src/protocol/MessageCounter.ts:60
// `this.messageCounter = (crypto.randomUint32 >>> 4) + 1;`, the global
// unencrypted counter of SessionManager.ts:315 at 2fc8945be; connectedhomeip
// src/transport/MessageCounter.h:57, :65 at 043d5633 (a random 28-bit initial
// value). The exchange ids start at a random 16-bit value: matter.js
// ExchangeManager.ts:803-808 (`ExchangeCounter`, seeded with
// entropy.randomUint16); connectedhomeip src/messaging/ExchangeMgr.cpp:67
// `mNextExchangeId = chip::Crypto::GetRandU16();`.
func (b *Bridge) seedCounters() error {
	var seed [6]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return fmt.Errorf("bridge: counter seed: %w", err)
	}
	b.unsecuredCounter.Store(binary.BigEndian.Uint32(seed[:4])>>4 + 1)
	b.outboundExchangeID.Store(uint32(binary.BigEndian.Uint16(seed[4:])))
	return nil
}

// Start brings the bridge online: assembles the initial topology,
// constructs the dispatcher and opens the UDP listener. It publishes
// no operational mDNS record: that waits for a fabric identity, which
// [Bridge.AnnounceFabric] publishes (publishOperationalRecord only logs
// the deferral).
//
// Start blocks only on the synchronous setup steps; the receive loop
// runs in a background goroutine. Returns immediately when the
// listener is bound and the goroutine is running. ctx bounds those setup
// steps only: the receive loop and the handlers run under the bridge's
// own context, which [Bridge.Stop] ends — call Stop to tear everything
// down.
//
// Calling Start a second time on the same instance returns
// [ErrAlreadyStarted]. A bridge is single-run: from the first
// [Bridge.Stop] on, Start returns [ErrStopped] — Stop closes what the
// bridge holds, the advertiser among them, and a host that comes back
// builds a new bridge. A Start that failed leaves the bridge startable,
// and leaves nothing of its assembly installed: [Bridge.Topology] and
// [Bridge.Dispatcher] return nil, the servers it assembled are quiesced,
// and the device-type validation judges the next Start's topology as the
// first.
//
//nolint:contextcheck // serve/ack-pump goroutines run in a fresh context torn down explicitly via the stored serveCancel (Stop); rooting them in the caller ctx would race listener teardown
func (b *Bridge) Start(ctx context.Context) error {
	// Claim the started flag atomically so two concurrent Starts
	// can't both pass the check + race ahead to bind the same UDP
	// port. If any downstream step fails, the deferred reset gives
	// the caller a chance to retry without a stale flag blocking it.
	release, err := b.claimStart(ctx)
	if err != nil {
		return err
	}
	defer release()
	committed := false
	defer func() {
		if !committed {
			// The initial assembly may have wired the host's listeners;
			// a Start that failed after it leaves none behind — Stop on a bridge
			// that never started does not detach them. Nor does it leave what the
			// assembly installed.
			b.detachHostListeners()
			b.clearFailedAssembly(ctx)
			b.startClaim.Store(false)
		}
	}()

	// The host's handler base, the required ports and the initial
	// assembly, before anything is bound.
	base, err := b.prepareStart(ctx)
	if err != nil {
		return err
	}

	// --- UDP listener, and the TCP listener on its port ---
	listener, tcpListener, err := b.openTransports()
	if err != nil {
		return fmt.Errorf("bridge: udp: %w", err)
	}
	// A recovered panic counts in the listener and, through the hook, in
	// the attached metrics port (panics.recovered).
	listener.OnPanicRecovered(b.panicRecovered)
	if tcpListener != nil {
		tcpListener.OnPanicRecovered(b.panicRecovered)
	}

	// The previous run's subscriptions become the former ones before any
	// subscription of this run can be established — the serve loop below
	// is what admits the first — and only once nothing can fail Start any
	// more, so a failed Start leaves the store untouched. Mirrors matter.js
	// ServerNetworkRuntime running SubscriptionsServer.beginRun ahead of
	// installing the InteractionServer.
	b.beginSubscriptionRun(base)

	serveCtx, cancel := context.WithCancel(base)
	// Before the serve goroutines start: the first datagram they hand to
	// a handler runs under the serve context, not under the fallback
	// that never ends.
	b.setServeContext(serveCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := listener.ServeOrdered(serveCtx, message.SessionOrderKey, b.handleOrderedDatagram); err != nil {
			// The listener's own close ends Serve with nil, so an error
			// here means the socket is gone or failed every read: the node
			// no longer receives, which the operator must see.
			b.logger.WarnContext(serveCtx, "matter.udp.serve.exit", slog.Any("err", err))
		}
	}()

	// The TCP accept loop runs under the same context: Stop's cancel
	// ends both. Every message goes through the transport-neutral
	// receive entry; a dropped connection evicts its sessions.
	var tcpDone chan struct{}
	if tcpListener != nil {
		tcpDone = make(chan struct{})
		go func() {
			defer close(tcpDone)
			// Serve retries a failed accept and returns nil on its close,
			// so an error means TCP is not served: the operator must see
			// it.
			if err := tcpListener.Serve(serveCtx, b.handleTCPMessage, b.handleTCPClose); err != nil {
				b.logger.WarnContext(serveCtx, "matter.tcp.serve.exit", slog.Any("err", err))
			}
		}()
	}

	b.mu.Lock()
	b.listener = listener
	b.tcpListener = tcpListener
	b.tcpServeDone = tcpDone
	b.serveCancel = cancel
	b.serveDone = done
	b.started = true
	committed = true
	// A manager attached while Start ran found the run not started and
	// left the wiring to it; the initial assembly wired the manager it
	// saw then. An attach from here on finds the run started and wires by
	// itself.
	rewire, run := b.subManager != b.wiring.manager(), b.runGen
	// Spawn the ACK pump only when an AckTracker has been wired
	// (daemon's [Bridge.AttachAckTracker] call). Test setups that
	// skip the wiring leave the pump dormant, which is fine — the
	// bridge still answers individual datagrams; peers just see
	// retransmits instead of timely standalone ACKs.
	pumpTracker := b.ackTracker
	b.mu.Unlock()
	b.setBLERunning(true)
	if pumpTracker != nil {
		b.startAckPump()
	}
	if rewire {
		b.rewireListenersOfRun(run)
	}

	// Join the multicast group of every group with a member endpoint, and
	// follow membership changes from here on (ServerGroupNetworking).
	b.startGroupNetworking(listener)

	b.logger.InfoContext(ctx,
		"matter.bridge.started",
		slog.String("listen", listener.LocalAddr().String()),
		slog.Int("endpoints", b.endpointCount()),
	)
	if tcpListener != nil {
		b.logger.InfoContext(ctx, "matter.tcp.listening",
			slog.String("listen", tcpListener.Addr().String()),
			slog.Bool("incoming", b.cfg.TCP.Incoming),
			slog.Bool("outgoing", b.cfg.TCP.Outgoing))
	}

	// --- mDNS advertise ---
	if err := b.publishOperationalRecord(ctx); err != nil {
		// Advertise failure is non-fatal — the bridge is live and a
		// commissioner can still find it via direct addressing. Log
		// loudly so operators know to investigate.
		b.logger.WarnContext(ctx, "matter.mdns.publish",
			slog.Any("err", err),
			slog.String("hint", "bridge is operational; commissioners may need a direct address until DNS-SD recovers"))
	}

	return nil
}

// Reassemble re-runs the topology assembly against a fresh snapshot.
// Call after the model registry sees changes (device added / removed,
// channel configuration changed, …). The new topology and a fresh
// dispatcher swap in atomically so in-flight IM dispatches see a
// consistent view at every point.
//
// Returns [ErrNotStarted] when the bridge has not been [Start]ed, and
// [ErrGroupMessagingMissing] when the new topology serves a Groups
// cluster and no group messaging is attached, and
// [ErrRootGeneralCommissioningUnattached] when its root serves a
// GeneralCommissioning server that did not come through
// [Bridge.AttachRootClusters], and [ErrEndpointVersion] when an endpoint is
// not at the bridge's Matter version; the served topology stays then.
//
// Concurrent Reassembles run one at a time from the snapshot to the swap:
// the one whose snapshot is taken later is installed later, so the live
// topology is always the newest snapshot the Snapshotter returned, and
// [Bridge.DeviceTypeViolations] describes it. A Reassemble waits for the
// one in progress until ctx ends, and returns ctx's error then. The
// Snapshotter and the registration and unregistration of the host's
// notifiers run inside it: neither may wait for a Reassemble. One that
// waited across a [Bridge.Stop] returns [ErrNotStarted] without calling
// the Snapshotter.
//
// A Reassemble that overlaps a [Bridge.Stop] — it passed this check
// before the Stop ran — swaps nothing in and leaves no host listener
// registered once the run it began in is over; it returns
// [ErrNotStarted].
func (b *Bridge) Reassemble(ctx context.Context) error {
	b.mu.RLock()
	started, run := b.started, b.runGen
	b.mu.RUnlock()
	if !started {
		return ErrNotStarted
	}
	return b.reassembleLocked(ctx, &run)
}

// clearFailedAssembly takes back what the initial assembly of a Start that
// failed installed: the topology and its dispatcher (a failed Start serves
// nothing), the servers' event emitters and transitions
// ([Bridge.reconcileQuiescers]), and the device-type validator's record of
// a topology that was never served — the next Start judges its own as the
// first and reports every violation it finds. Called with the lifecycle
// slot held, so no Reassemble or Stop runs beside it.
func (b *Bridge) clearFailedAssembly(ctx context.Context) {
	b.mu.Lock()
	assembled := b.topology
	b.topology = nil
	b.dispatcher = nil
	b.servedTopology = nil
	b.servedGen++
	if v := b.deviceTypes; v != nil {
		b.deviceTypes = endpoint.NewDeviceTypeValidator(v.Mode())
	}
	b.mu.Unlock()
	b.logLifecycle(b.reconcileQuiescers(ctx, assembled))
}

// logLifecycle logs what a reconcile outside Stop could not start or
// close: the topology it served stands, and the server's work ends or
// starts with its next use.
func (b *Bridge) logLifecycle(err error) {
	if err != nil {
		b.logger.Warn("matter.bridge.server_lifecycle_failed", slog.Any("err", err))
	}
}

// claimStart takes the start claim — [ErrAlreadyStarted] when a run or
// a Stop holds it — and then the lifecycle slot; the claim is given back
// when the slot cannot be had.
func (b *Bridge) claimStart(ctx context.Context) (release func(), err error) {
	if b.stop.begun.Load() {
		return nil, ErrStopped
	}
	if !b.startClaim.CompareAndSwap(false, true) {
		return nil, ErrAlreadyStarted
	}
	release, err = b.enterLifecycle(ctx)
	if err != nil {
		b.startClaim.Store(false)
		return nil, err
	}
	// A Stop that began while this Start waited for the lifecycle slot.
	if b.stop.begun.Load() {
		release()
		b.startClaim.Store(false)
		return nil, ErrStopped
	}
	return release, nil
}

// startAckPump runs the ACK pump of the run Start is bringing up until
// Stop cancels it. Its context carries the run's values ([Bridge.runValues];
// Start calls it after the serve context is in place) and is torn down
// explicitly through the stored pumpCancel, after the serve context.
func (b *Bridge) startAckPump() {
	pumpCtx, pumpCancel := context.WithCancel(b.runValues())
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		b.runAckPump(pumpCtx)
	}()
	b.mu.Lock()
	b.pumpCancel = pumpCancel
	b.pumpDone = pumpDone
	b.mu.Unlock()
}

// stopProgress is how far [Bridge.Stop] has come.
type stopProgress struct {
	// begun: a Stop was called; Start is refused from then on with
	// ErrStopped — the bridge is single-run.
	begun atomic.Bool
	// tearsDown: a Stop has the lifecycle slot and takes the bridge down; no
	// operational announcement goes out from then on. A Stop whose wait for a
	// Start ends first has begun and tears nothing down.
	tearsDown atomic.Bool
}

// enterLifecycle waits for the lifecycle slot ([Bridge.lifecycle]) until
// ctx ends and returns its release. A free slot is always taken, whatever
// ctx's state: only the wait for a Start or Stop in progress is bounded by
// ctx, so a Stop with a context already done still tears the run down
// — a select over both would pick ctx.Done() at random.
func (b *Bridge) enterLifecycle(ctx context.Context) (release func(), err error) {
	b.mu.Lock()
	if b.lifecycle == nil {
		b.lifecycle = make(chan struct{}, 1)
	}
	slot := b.lifecycle
	b.mu.Unlock()
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	default:
	}
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("bridge: waiting for a start or stop in progress: %w", ctx.Err())
	}
}

// enterAssembly waits for the assembly slot ([Bridge.assembly]) until ctx
// ends and returns its release, which may be called more than once. A free
// slot is always taken, whatever ctx's state, as [Bridge.enterLifecycle]
// takes its own.
func (b *Bridge) enterAssembly(ctx context.Context) (release func(), err error) {
	b.mu.Lock()
	if b.assembly == nil {
		b.assembly = make(chan struct{}, 1)
	}
	slot := b.assembly
	b.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { <-slot }) }
	select {
	case slot <- struct{}{}:
		return release, nil
	default:
	}
	select {
	case slot <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("bridge: waiting for an assembly in progress: %w", ctx.Err())
	}
}

// runEndedLocked reports whether the run a Reassemble began in (run, nil
// for Start's own assembly) is over. Caller holds b.mu.
func (b *Bridge) runEndedLocked(run *uint64) bool {
	return run != nil && (!b.started || b.runGen != *run)
}

// rewireListenersOfRun wires the host's value listeners onto the attached
// subscription manager for run, and detaches them again when a Stop ended
// run meanwhile — the wiring a Stop that set in before it missed.
func (b *Bridge) rewireListenersOfRun(run uint64) {
	generation := b.rewireMeasurementListeners()
	b.mu.RLock()
	ended := b.runEndedLocked(&run)
	b.mu.RUnlock()
	if ended {
		b.detachListenersOfGeneration(generation)
	}
}

// Stop tears down the bridge: reports what every subscription owes,
// gracefully closes every secure session (best-effort CloseSession
// StatusReport per peer; each step capped by [stopSessionCloseBudget]),
// closes the UDP listener, withdraws
// every published mDNS record, and waits up to ctx's deadline for
// the serve goroutine to exit. Idempotent — a second call is a
// no-op. Safe to call after a failed [Start], and on a bridge never
// started: it withdraws and closes the advertiser and closes the
// commissioning window there too, so neither a record nor an open window
// outlives a bridge that can no longer start. The bridge is single-run:
// from the first Stop on, [Bridge.Start] returns [ErrStopped]. A Stop
// that overlaps a Start waits for it, until ctx ends, and then stops its
// run; when that wait ends first Stop returns its error and has torn
// nothing down. A Stop with a context already done when no Start or Stop
// is running tears the run down all the same and cuts short only the
// waits ctx bounds; a wait cut short — by ctx or by its own budget —
// makes Stop return [ErrStopIncomplete] joined with the wait's error,
// after the whole teardown ran.
//
//nolint:funlen,gocyclo // one teardown sequence; its order is the contract, and split up it is no longer visible in one place
func (b *Bridge) Stop(ctx context.Context) error {
	// A Start still running finishes first; Stop then stops its run. No
	// Start is let in from here on.
	b.stop.begun.Store(true)
	release, err := b.enterLifecycle(ctx)
	if err != nil {
		return err
	}
	defer release()
	b.stop.tearsDown.Store(true)
	// The bridge observes and owns the session registry until the
	// sessions are torn down below: the shutdown's closes still reach
	// [Bridge.SessionClosed], a close after Stop does not.
	defer b.releaseSessionRegistry()
	defer b.releaseCaseEvictObserver()
	// Session farewell FIRST, while the listener can still ship the
	// CloseSession StatusReports — without it controllers keep stale
	// CASE sessions and show the bridge unresponsive for minutes after
	// a restart. The order is matter.js's at 2fc8945be: the runtime's
	// stop() (ServerNetworkRuntime.ts:427-498) ends the sessions
	// (:456-459 prepareRuntimeShutdown → SessionManager.ts:1197-1213
	// closeAllSessions) before the exchanges and the transports close
	// (ServerNetworkRuntime.ts:475-490). The CloseSession is this module's: closeAllSessions
	// force-closes each session without one (the comment of
	// operational.Manager.CloseAllGraceful). What the subscriptions owe goes out before the
	// sessions close.
	b.beginSubscriptionShutdown()
	b.flushSubscriptionsForShutdown(ctx)
	// A revoked PASE session's deferred close ends here: the shutdown
	// closes every session next, and no deferral timer outlives Stop.
	b.dropPASECloses()
	b.closeSecureSessionsForShutdown()
	// Off the radio before the transports go: the advertisement stops,
	// the central is disconnected and the GATT service unregistered.
	b.stopBLEForShutdown(ctx)
	b.mu.Lock()
	if !b.started {
		b.mu.Unlock()
		// No run to end — none began, or Start failed and took its own
		// assembly back ([Bridge.clearFailedAssembly]) — but what the host
		// attached and published before goes as at the end of a run.
		b.closeAdvertiser() //nolint:contextcheck // shutdown path: each withdraw runs on a fresh timeout ctx, as at the end of a run
		b.stopCommissioningWindow()
		b.zeroGauges(ctx)
		return nil
	}
	// Going offline loses the buffered events, as a real restart does; the
	// numbering continues. Without this the priming report of a
	// subscription re-established after Stop/Start replays the former
	// run's events (matter.js #4594: EventsBehavior clears a volatile
	// store when the node goes offline).
	b.eventLog.DropBuffered()
	listener := b.listener
	tcpListener := b.tcpListener
	tcpDone := b.tcpServeDone
	cancel := b.serveCancel
	done := b.serveDone
	pumpCancel := b.pumpCancel
	pumpDone := b.pumpDone
	b.listener = nil
	b.tcpListener = nil
	b.tcpServeDone = nil
	b.serveCancel = nil
	b.serveDone = nil
	// The handler context stays: the serve context, cancelled below. A handler
	// the ordered pool still dispatches after this point runs under a
	// cancelled context instead of one that never ends.
	b.pumpCancel = nil
	b.pumpDone = nil
	b.started = false
	b.runGen++
	b.servedTopology = nil
	b.servedGen++
	b.mu.Unlock()
	// The start claim is given back when this Stop has finished, not
	// here: what follows — the wait for the handlers in flight, the
	// host's listeners, the advertiser, the servers' transitions, the
	// commissioning window's timer — takes the run apart, and a
	// [Bridge.Start] let in before it is done had the run it had just
	// wired taken apart with it (it served without its value and switch
	// listeners). Until then Start returns [ErrAlreadyStarted].
	defer b.startClaim.Store(false)

	// Leave the multicast groups while the socket is still open.
	b.stopGroupNetworking()

	// Cancel first so the serve loop unwinds; Close as belt-and-braces
	// in case the listener wraps the context-cancel in its own way.
	if cancel != nil {
		cancel()
	}
	if pumpCancel != nil {
		pumpCancel()
	}
	if listener != nil {
		_ = listener.Close()
	}
	if tcpListener != nil {
		_ = tcpListener.Close()
	}
	// Each bounded wait that ends before what it waits for is reported:
	// the teardown goes on, and Stop returns ErrStopIncomplete with it.
	incomplete := b.waitServeStopped(ctx, listener, tcpListener, done, tcpDone)
	if err := b.waitBLEHandlers(ctx); err != nil {
		incomplete = append(incomplete, err)
	}
	if err := b.waitPumpStopped(pumpDone); err != nil {
		incomplete = append(incomplete, err)
	}

	// The host's notifiers are detached once nothing is served: a value
	// change no longer marks paths dirty on a stopped engine or emits
	// into the event log. Start's reassemble wires them again.
	b.detachHostListeners()

	// A session re-announce still running publishes on the advertiser;
	// the serve context's cancel above ends it, and it is gone before the
	// advertiser closes.
	b.reannounces.Wait()
	b.rolloverCloses.Wait()
	// A BDX responder (an OTA image transfer) runs under the handler
	// context the cancel above ended; it is gone before Stop returns.
	if !b.waitBDXResponders(ctx) {
		b.logger.WarnContext(ctx, "matter.bridge.stop.bdx_responder_timeout", slog.Any("err", ctx.Err()))
		incomplete = append(incomplete, fmt.Errorf("bridge: BDX responders: %w", ctx.Err()))
	}

	b.closeAdvertiser() //nolint:contextcheck // shutdown path: each withdraw runs on a fresh timeout ctx, not the cancelled serve ctx

	// A timer still running — a transition stepping a device, an Identify
	// countdown — acts for a node nobody can reach any more; end it. Stop
	// is terminal, so its matter.js counterpart is Node.close
	// (packages/node/src/node/Node.ts:237-258 at 2fc8945be), which destroys
	// every endpoint's behaviors and so runs each one's [Symbol.asyncDispose]
	// (LevelControlServer.ts:888-894, ColorControlServer.ts:2073-2079,
	// IdentifyServer.ts:134-138) — not Node.stop (Node.ts:193-196), which
	// takes the node offline and disposes none.
	if err := b.reconcileQuiescers(ctx, b.Topology()); err != nil {
		b.logger.WarnContext(ctx, "matter.bridge.stop.server_close_incomplete", slog.Any("err", err))
		incomplete = append(incomplete, err)
	}

	// A CASE handshake answered in the run is over with it: its record's
	// deadline does not outlive Stop ([Bridge.endSigma1RecordsForStop]).
	b.endSigma1RecordsForStop()

	b.stopCommissioningWindow()

	// The run's sessions and subscriptions are gone: every attribute set
	// the two gauges reported reads 0.
	b.zeroGauges(ctx)

	if len(incomplete) > 0 {
		return errors.Join(append([]error{ErrStopIncomplete}, incomplete...)...)
	}
	return nil
}

// stopCommissioningWindow ends the attached commissioning window with the
// bridge: its expiry timer stops, so no timer stays armed on its clock
// after Stop (ADR 0026 P5), and it opens no more ([ErrStopped]).
func (b *Bridge) stopCommissioningWindow() {
	if w := b.CommissioningWindow(); w != nil {
		w.stopTimer()
	}
}

// closeAdvertiser withdraws every record the advertiser holds and closes
// it, once: a second [Bridge.Stop] finds it closed. Best effort — errors
// are logged but don't block teardown; an mDNS that cannot be reached on
// shutdown is no worse than one that was never published.
func (b *Bridge) closeAdvertiser() {
	if b.advertiser == nil {
		return
	}
	b.mu.Lock()
	closed := b.advertiserClosed
	b.advertiserClosed = true
	b.operationalByFabric = nil
	b.mu.Unlock()
	if closed {
		return
	}
	active := b.advertiser.Active()
	for i := range active {
		svc := &active[i]
		// Shutdown path: the run's values, not its (cancelled)
		// cancellation, bounded by the withdraw's own timeout.
		withdrawCtx, withdrawCancel := clock.WithTimeout(b.runValues(), b.clk(), b.cfg.AdvertiseTimeout)
		if err := b.advertiser.Withdraw(withdrawCtx, svc.InstanceName, svc.ServiceType); err != nil {
			b.logger.Debug("matter.mdns.withdraw",
				slog.String("instance", svc.InstanceName),
				slog.Any("err", err))
		}
		withdrawCancel()
	}
	if err := b.advertiser.Close(); err != nil {
		b.logger.Debug("matter.mdns.close", slog.Any("err", err))
	}
}

// beginSubscriptionShutdown keeps the stored records of the subscriptions the
// stop's session closes end ([subscription.Manager.BeginShutdown]); a node that
// closes sessions before [Bridge.Stop] says so itself first.
func (b *Bridge) beginSubscriptionShutdown() {
	if m := b.subscriptionManagerLocked(); m != nil {
		m.BeginShutdown()
	}
}

// flushSubscriptionsForShutdown reports what every subscription owes —
// the pending events, the ShutDown event the node emitted a moment before
// among them, and the dirty attributes — before [Bridge.Stop] closes the
// sessions, one fabric's subscriptions beside the other's
// ([subscription.Manager.FlushFabric], each report waiting for its
// answer), bounded by ctx and by [stopSessionCloseBudget]. The
// subscriptions stay open; they close with their sessions right after,
// for the shutdown, so they stay persisted for the re-establishment on the
// next start (ADR 0008). A subscription engine the node stopped before
// still flushes; without a subscription manager or its flush reporter, or
// on a bridge that is not started, nothing is sent.
//
// Mirrors the flush of matter.js's shutdown at 2fc8945be:
// ServerNode.ts:152-155 prepareRuntimeShutdown → SessionManager.ts:1197-1213
// closeAllSessions, which runs each session's closeSubscriptionsForShutdown
// (NodeSession.ts:404-407, a flush through the session; the subscription
// is closed without being terminated, ServerSubscription.ts:792-794) before
// the session ends.
func (b *Bridge) flushSubscriptionsForShutdown(ctx context.Context) {
	b.mu.RLock()
	started := b.started
	m := b.subManager
	b.mu.RUnlock()
	if !started || m == nil {
		return
	}
	fabrics := map[datatype.FabricIndex]struct{}{}
	for _, info := range m.Snapshot() {
		fabrics[info.FabricIndex] = struct{}{}
	}
	if len(fabrics) == 0 {
		return
	}
	ctx, cancel := clock.WithTimeout(ctx, b.clk(), stopSessionCloseBudget)
	defer cancel()
	var wg sync.WaitGroup
	for fabricIndex := range fabrics {
		wg.Go(func() { m.FlushFabric(ctx, fabricIndex, 0) })
	}
	wg.Wait()
}

// waitServeStopped waits, bounded by ctx, for the UDP and TCP serve loops
// to end and then for the handlers the UDP and TCP listeners dispatched
// (the TCP one's connection readers and close notifications too), so no
// cluster server or host port still runs once [Bridge.Stop] returns (the
// handler context was cancelled before, so a handler that honours it
// ends promptly). It returns one error per wait ctx ended first.
func (b *Bridge) waitServeStopped(ctx context.Context, listener *udp.Listener, tcpListener *tcp.Listener, done, tcpDone <-chan struct{}) []error {
	var incomplete []error
	if done != nil && !closedBefore(ctx, done) {
		b.logger.WarnContext(ctx, "matter.bridge.stop.serve_timeout", slog.Any("err", ctx.Err()))
		incomplete = append(incomplete, fmt.Errorf("bridge: UDP serve loop: %w", ctx.Err()))
	}
	if listener != nil {
		if err := listener.WaitIdle(ctx); err != nil {
			b.logger.WarnContext(ctx, "matter.bridge.stop.handlers_timeout", slog.Any("err", err))
			incomplete = append(incomplete, fmt.Errorf("bridge: UDP handlers: %w", err))
		}
	}
	if tcpDone != nil && !closedBefore(ctx, tcpDone) {
		b.logger.WarnContext(ctx, "matter.bridge.stop.tcp_serve_timeout", slog.Any("err", ctx.Err()))
		incomplete = append(incomplete, fmt.Errorf("bridge: TCP serve loop: %w", ctx.Err()))
	}
	if tcpListener != nil {
		if err := tcpListener.WaitIdle(ctx); err != nil {
			b.logger.WarnContext(ctx, "matter.bridge.stop.tcp_handlers_timeout", slog.Any("err", err))
			incomplete = append(incomplete, fmt.Errorf("bridge: TCP handlers: %w", err))
		}
	}
	return incomplete
}

// closedBefore waits, bounded by ctx, for ch to close and reports whether
// it did; a ch closed already counts as closed whatever ctx's state, so a
// Stop with a done context does not report a wait it did not need.
func closedBefore(ctx context.Context, ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
	}
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

// waitPumpStopped waits for the ACK pump's goroutine (pumpDone; nil
// without one) on its own bounded budget. If Stop's ctx already expired
// waiting for the serve loop, the pump still gets a fresh window —
// pumpCancel fired before, so the goroutine should already be unwinding.
// Without this, a slow serve-loop teardown burns the entire ctx and the
// pump select falls through immediately while the goroutine is still
// alive — that's the leak the original "Same context" branch was hiding.
// It returns an error when the grace ended first.
func (b *Bridge) waitPumpStopped(pumpDone chan struct{}) error {
	if pumpDone == nil {
		return nil
	}
	pumpStopCtx, pumpStopCancel := clock.WithTimeout(context.Background(), b.clk(), pumpStopGrace)
	defer pumpStopCancel()
	select {
	case <-pumpDone:
		return nil
	case <-pumpStopCtx.Done():
		b.logger.Warn("matter.bridge.stop.pump_timeout", slog.Duration("grace", pumpStopGrace))
		return fmt.Errorf("bridge: ACK pump not stopped within %v: %w", pumpStopGrace, pumpStopCtx.Err())
	}
}

// handlerBase is the parent of the serve context: context.Background(),
// or what [Config].HandlerContext derives from it with its cancellation
// and deadline stripped (context.WithoutCancel), so the host's values
// reach every handler and only [Bridge.Stop] ends the run.
func (b *Bridge) handlerBase() (context.Context, error) {
	base := context.Background()
	if b.cfg.HandlerContext == nil {
		return base, nil
	}
	derived := b.cfg.HandlerContext(base)
	if derived == nil {
		return nil, errors.New("bridge: Config.HandlerContext returned a nil context")
	}
	return context.WithoutCancel(derived), nil
}

// setServeContext installs the run's serve context and its values
// ([serveContexts]).
func (b *Bridge) setServeContext(serveCtx context.Context) {
	values := context.WithoutCancel(serveCtx)
	b.mu.Lock()
	b.serve.handler = serveCtx
	b.serve.values.Store(&values)
	b.mu.Unlock()
}

// handlerContext returns the context every IM/SC handler call runs
// under: the serve context of the current run, set before the serve
// goroutines start and left in place — cancelled — by Stop. Returns
// context.Background for a bridge that was never started (no receive
// loop runs then; the default avoids a nil deref).
func (b *Bridge) handlerContext() context.Context {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.serve.handler != nil {
		return b.serve.handler
	}
	return context.Background()
}

// runValues is the handler context without its cancellation
// (context.WithoutCancel): the host's values ([Config].HandlerContext)
// for work that runs to its end even once Stop has cancelled the run —
// a store write, a disconnect, an mDNS withdrawal, a fail-safe rollback.
// What bounds such work is its own timeout, never the run (#814). It
// takes no lock: a caller may hold b.mu. Before the first Start it is
// context.Background.
//
//nolint:contextcheck // the run's values, never a caller's: before the first Start there is no run, and context.Background stands in for it
func (b *Bridge) runValues() context.Context {
	if v := b.serve.values.Load(); v != nil {
		return *v
	}
	return context.Background()
}
