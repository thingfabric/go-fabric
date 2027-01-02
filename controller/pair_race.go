// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
)

// The sub-steps of "Discovery" 2.1 a Pair over both transports reports,
// one per transport: started when its search starts, then succeeded for
// the transport of the device that won PASE, skipped for the other, or
// failed with the search's error. They are this module's names (matter.js
// reports no step for its discovery), dotted as matter.js's step names
// are ("GeneralCommissioning.ArmFailsafe"), with Discovery's number 2.1.
const (
	PairingStepDiscoveryIP  = commissioner.StepDiscovery + ".IP"
	PairingStepDiscoveryBLE = commissioner.StepDiscovery + ".BLE"
)

// searchAndPair is the commissioning of a device Pair has to find: a
// race over every transport the controller has and the target allows —
// DNS-SD, and BLE with [PairOptions].BLE — in which every device found
// is commissioned in parallel and the first to establish PASE wins
// (discovery.CommissioningRace, matter.js CommissioningDiscovery over
// ParallelPaseDiscovery, packages/node/src/behavior/system/controller/
// discovery/CommissioningDiscovery.ts:24-92 at 2fc8945be, which
// CommissioningController.commissionNode runs, CommissioningController.ts:465-503).
// The transports are matter.js's selection (Discovery.ts:277-280): the IP
// network always, BLE where a QR code's capabilities name it or the target
// names none (a manual code, an identifier with a passcode).
func (c *Controller) searchAndPair(ctx context.Context, st stack, req pairRequest, opts PairOptions) (*client.Node, error) {
	// The search alone is bounded: a deadline around the whole pairing would
	// cut the commissioning of a device that was found — over BLE onto Thread
	// the step-18 reconnect alone may take minutes.
	searchTimeout := opts.SearchTimeout
	if searchTimeout <= 0 {
		searchTimeout = DefaultPairTimeout
	}
	// Each attempt's PASE budget is the search's bound.
	if opts.PASETimeout == 0 {
		opts.PASETimeout = searchTimeout
	}
	// The race reports from each transport's search and each attempt's
	// goroutine: the host's hook runs one call at a time.
	opts.Progress = serialProgress(opts.Progress)
	r := &pairRace{ctx: context.WithoutCancel(ctx), progress: opts.Progress, identity: req.search.identity}
	log := opts.rec.logger(c.log)
	opts.rec.searchStarted()
	var transports []discovery.Transport
	var sc *discovery.Scanner
	if st.names != nil && !opts.withoutIP {
		sc = discovery.NewScanner(st.names)
		defer sc.Close()
		transports = append(transports, r.observe(discovery.IPTransport(sc)))
	}
	var bsc *ble.Scanner
	if opts.BLE != nil {
		bsc = ble.NewScanner(opts.BLE, ble.ScannerOptions{Clock: c.clock, Logger: log})
		defer func() { _ = bsc.Close(context.WithoutCancel(ctx)) }()
		transports = append(transports, r.observe(ble.Transport(bsc)))
	}
	r.multi = len(discovery.SelectTransports(transports, req.search.caps)) > 1
	r.report(commissioner.DiscoveryStep, PairingStarted, nil)
	s := discovery.CommissioningRace(ctx, transports, discovery.SessionOptions{
		Identifier: req.search.id, Capabilities: req.search.caps, Timeout: searchTimeout, Clock: c.clock, Logger: log,
	}, req.search.identity, func(actx context.Context, cand discovery.Candidate, win func() bool) (*client.Node, error) {
		a := pairAttempt{c: c, reg: st.reg, ip: sc, scanner: bsc, passcode: req.passcode, opts: opts, race: r, cand: cand, win: win}
		return a.run(actx, ctx)
	})
	n, err := s.Wait(context.WithoutCancel(ctx))
	if err == nil {
		return n, nil
	}
	if winner := r.winnerNode(); winner != nil {
		return winner, err
	}
	started, answered := r.progressed()
	// The race's own verdict counts for a device it was handed too late to
	// register.
	if !answered || errors.Is(err, discovery.ErrDeviceNotDiscovered) {
		err = fmt.Errorf("%w: %w", ErrNoDevice, err)
	}
	step := commissioner.DiscoveryStep
	if started {
		step = commissioner.PASEStep
	}
	r.report(step, PairingFailed, err)
	return nil, err
}

// pairAttempt is one candidate's commissioning in the race of a Pair.
type pairAttempt struct {
	c        *Controller
	reg      *client.Registry
	ip       *discovery.Scanner // nil without the IP transport
	scanner  *ble.Scanner       // nil without a BLE transport
	passcode uint32
	opts     PairOptions
	race     *pairRace

	cand discovery.Candidate
	// win claims the race for this candidate; false when another has it.
	win func() bool
}

// run commissions the candidate; the race's gate is the commissioner's
// ClaimNodeIDAfterPASE, matter.js's continueCommissioningAfterPase
// (packages/node/src/behavior/system/controller/discovery/CommissioningDiscovery.ts:66-74
// at 2fc8945be). The attempt ends with Pair's ctx as well as with the race,
// and after [PairOptions].CommissionTimeout when one is set.
func (a pairAttempt) run(raceCtx, pairCtx context.Context) (*client.Node, error) {
	actx, stop := attemptContext(raceCtx, pairCtx)
	defer stop()
	bctx, cancel, ended, remaining := a.opts.commissionContext(actx, a.c.clock)
	defer cancel()
	n, commissioned, err := a.commission(bctx, actx, remaining)
	if commissioned {
		// Registry.Commission bounded and named its own end.
		return n, err
	}
	return n, ended(err)
}

// commission dials the candidate over BLE when it was found there, and
// commissions it.
//
// bounded is bounded by [PairOptions].CommissionTimeout for the BLE
// connection and the node's lookup; Registry.Commission runs under
// unbounded and takes the bound's rest as its own option, so that the
// node's start past the commit cut-off is not bounded. commissioned
// reports that Registry.Commission ran and err is its own.
func (a pairAttempt) commission(bounded, unbounded context.Context, remaining func() time.Duration) (n *client.Node, commissioned bool, err error) {
	a.race.attemptStarted()
	rec := a.opts.rec
	ci := rec.candidate(string(a.cand.Transport), a.cand.Device)
	defer func() { rec.candidateEnded(ci, false, err) }()
	var channel commissioner.Channel // nil over IP
	if a.cand.Transport == discovery.TransportBLE {
		ch, err := a.dial(bounded)
		if err != nil {
			return nil, false, notReached(bounded, err)
		}
		rec.observeBLE(ch.Exchanges())
		// Under unbounded: the channel outlives the connection's bound, and
		// its close is released either way.
		defer func() { _ = ch.Close(unbounded) }()
		channel = ch
	}
	n, err = a.c.forDevice(bounded, a.reg, a.cand.Device)
	if err != nil {
		return nil, false, err
	}
	rec.setNode(n)
	o := a.c.pairOptions(a.passcode, channel, a.opts, a.race.attemptProgress)
	if a.cand.Transport == discovery.TransportIP {
		o.AddressChanges = func(ctx context.Context) <-chan discovery.AddressChange {
			return a.ip.AddressChanges(ctx, a.cand.Device.InstanceID)
		}
	}
	claim, nodeID := o.ClaimNodeIDAfterPASE, o.NodeID
	o.ClaimNodeIDAfterPASE = func(ctx context.Context) (datatype.NodeID, bool) {
		if !a.win() {
			return 0, false
		}
		a.race.won(a.cand.Transport, n)
		rec.candidateWon(ci)
		if claim != nil {
			return claim(ctx)
		}
		return nodeID, true
	}
	return n, true, a.reg.Commission(unbounded, n, client.CommissionOptions{Options: o, AutoSubscribe: a.opts.AutoSubscribe, OnboardingCode: a.opts.keptCode(o, a.passcode), CommissionTimeout: remaining()})
}

// dial opens the BTP channel to the candidate's peripheral. [ble.Dial] tells
// the race that the peripheral answered once it accepted the connection.
func (a pairAttempt) dial(ctx context.Context) (*ble.Channel, error) {
	d, err := a.scanner.Device(a.cand.Device.InstanceID)
	if err != nil {
		return nil, err
	}
	return ble.Dial(ctx, a.opts.BLE, d.Peripheral, ble.DialOptions{Version: a.c.version, Clock: a.c.clock, Logger: a.opts.rec.logger(a.c.log), Tracer: a.c.trace.Tracer()})
}

// notReached is what an attempt reports when the channel to a BLE candidate did
// not open: a [commissioner.PeerCommunicationError], as when PASE over the open
// channel gets no answer. That goes for a peripheral out of reach, a radio that
// refuses, a connection or a BTP handshake that fails. When ctx, the attempt's,
// has ended, err stays as it is: the caller's cancel, the race decided for
// another candidate, or [PairOptions].CommissionTimeout, which is named on the
// way out.
//
// In matter.js opening the channel is a part of the attempt
// (packages/protocol/src/peer/ControllerCommissioner.ts:464-471 at 2fc8945be),
// and all of these are a BleError by the third try
// (packages/nodejs-ble/src/NobleBleChannel.ts:152-160 at 2fc8945be;
// packages/protocol/src/common/BleScanner.ts:148-151 at 2fc8945be). Here the
// first failure ends the attempt.
func notReached(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return &commissioner.PeerCommunicationError{
		Message: "Could not connect to device",
		Cause:   &commissioner.PairRetransmissionLimitReachedError{Message: "the device's BLE channel did not open", Cause: err},
	}
}

// forDevice is [client.Registry.ForDevice] for a Pair: the node of the
// device, found or created. A node whose record could not be saved comes
// back with [client.ErrNotPersisted], which says the change took effect
// and the node works on; Pair commissions it all the same, and the
// commissioning saves the record again. Taken for the attempt's failure,
// a passing store error ended a commissioning the device never saw: over
// discovery the race then waited for another candidate until its timeout
// (issue 778).
func (c *Controller) forDevice(ctx context.Context, reg *client.Registry, d client.Device) (*client.Node, error) {
	n, err := reg.ForDevice(ctx, d, "")
	if n != nil && errors.Is(err, client.ErrNotPersisted) {
		c.log.WarnContext(ctx, "matter.controller.pair.record_not_saved", slog.String("node", n.ID()), slog.Any("err", err))
		return n, nil
	}
	return n, err
}

// serialProgress is progress called one report at a time; nil stays nil.
func serialProgress(progress func(context.Context, PairingStep)) func(context.Context, PairingStep) {
	if progress == nil {
		return nil
	}
	var mu sync.Mutex
	return func(ctx context.Context, st PairingStep) {
		mu.Lock()
		defer mu.Unlock()
		progress(ctx, st)
	}
}

// attemptContext is the context of one attempt: Pair's, which the end of the
// race ends as well. It is derived from Pair's, not from the race's, so that
// a cancel of the caller's has reached it once the cancel returned: the
// commissioner's last look before CommissioningComplete must not miss one
// ([PairingUncancelable]). The race's end arrives a moment later, which
// decides nothing: an attempt that did not win the race does not commission.
func attemptContext(raceCtx, pairCtx context.Context) (ctx context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(pairCtx)
	stopRace := context.AfterFunc(raceCtx, func() { cancel(context.Cause(raceCtx)) }) //nolint:contextcheck // the race's end, beside the caller's
	return attemptValues{Context: ctx, race: raceCtx}, func() {
		stopRace()
		cancel(nil)
	}
}

// attemptValues adds the values of the race's context, the mark by which the
// race learns that the candidate answered among them. Its own context is asked
// first: a context derived from this one finds there what to hang on to, and
// ends together with it instead of through a goroutine.
type attemptValues struct {
	context.Context //nolint:containedctx // it is a context
	race            context.Context
}

func (a attemptValues) Value(key any) any {
	if v := a.Context.Value(key); v != nil {
		return v
	}
	return a.race.Value(key)
}

// pairRace keeps a Pair's progress reports in the order a single search
// has them — Discovery, then PASE once the first attempt starts — while
// several attempts run: the attempts' own PASE reports are dropped, the
// race reports PASE succeeded for the winner, and only the winner reports
// the steps after it.
type pairRace struct {
	// ctx is Pair's without its cancellation, the context of the race's
	// own reports.
	ctx      context.Context //nolint:containedctx // Pair's values for the race's progress reports
	progress func(context.Context, PairingStep)
	multi    bool
	// identity is the vendor and product the race passes other devices over
	// for.
	identity discovery.Identity

	mu sync.Mutex
	// answered is set once a device the race takes was found, started once
	// the first attempt runs. A device found as the search ends has answered
	// and is not attempted.
	answered bool
	started  bool
	winner   *client.Node
	searches []*transportSearch // one per transport, in the order configured
}

// transportSearch is one transport's sub-step of Discovery: started once its
// search runs, reported once its outcome is. Guarded by the race's mu.
type transportSearch struct {
	kind              discovery.TransportKind
	started, reported bool
}

// step is the search's sub-step.
func (s *transportSearch) step() commissioner.StepID {
	name := PairingStepDiscoveryIP
	if s.kind == discovery.TransportBLE {
		name = PairingStepDiscoveryBLE
	}
	return commissioner.StepID{Number: 2, Sub: 1, Name: name}
}

// report makes one of the race's own reports.
func (r *pairRace) report(id commissioner.StepID, phase PairingPhase, err error) {
	id.Report(r.ctx, r.progress, phase, err)
}

// progressed is how far the race got: whether an attempt started, and whether
// a device answered at all, which decides on [ErrNoDevice] as in matter.js
// the attemptCount of the registered attempts decides on
// DeviceNotDiscoveredError
// (packages/node/src/behavior/system/controller/discovery/ParallelPaseDiscovery.ts:224-235
// at 2fc8945be).
func (r *pairRace) progressed() (started, answered bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started, r.answered
}

// found notes a device a transport reports, unless the race passes it over.
func (r *pairRace) found(d *discovery.Device) {
	if discovery.MismatchOf(r.identity, d.AdvertisedIdentity()) != nil {
		return
	}
	r.mu.Lock()
	r.answered = true
	r.mu.Unlock()
}

func (r *pairRace) winnerNode() *client.Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.winner
}

// attemptStarted reports Discovery succeeded and PASE started for the
// first attempt.
func (r *pairRace) attemptStarted() {
	r.mu.Lock()
	first := !r.started
	r.started = true
	r.mu.Unlock()
	if first {
		r.report(commissioner.DiscoveryStep, PairingSucceeded, nil)
		r.report(commissioner.PASEStep, PairingStarted, nil)
	}
}

// attemptProgress is an attempt's progress hook: its PASE reports are
// the race's to make; every other step runs only after the attempt won.
func (r *pairRace) attemptProgress(ctx context.Context, st PairingStep) {
	if st.Name != commissioner.StepPASE && r.progress != nil {
		r.progress(ctx, st)
	}
}

// won reports the transports' sub-steps (the winner's succeeded, the
// others skipped) and PASE succeeded.
func (r *pairRace) won(kind discovery.TransportKind, n *client.Node) {
	r.mu.Lock()
	r.winner = n
	var open []*transportSearch
	if r.multi {
		for _, s := range r.searches {
			if s.started && !s.reported {
				s.reported = true
				open = append(open, s)
			}
		}
	}
	r.mu.Unlock()
	for _, s := range open {
		phase := PairingSkipped
		if s.kind == kind {
			phase = PairingSucceeded
		}
		r.report(s.step(), phase, nil)
	}
	r.report(commissioner.PASEStep, PairingSucceeded, nil)
}

// observe notes the devices t finds, and reports t's sub-step when the race
// runs on several transports; the calls, before the race starts, give the
// order of the reports.
func (r *pairRace) observe(t discovery.Transport) discovery.Transport {
	s := &transportSearch{kind: t.Kind()}
	r.searches = append(r.searches, s)
	return observedTransport{Transport: t, r: r, search: s}
}

type observedTransport struct {
	discovery.Transport
	r      *pairRace
	search *transportSearch
}

func (o observedTransport) FindContinuously(ctx context.Context, id DiscoveryIdentifier, found func(discovery.Device)) error {
	r, s := o.r, o.search
	if r.multi {
		r.mu.Lock()
		s.started = true
		r.mu.Unlock()
		r.report(s.step(), PairingStarted, nil)
	}
	err := o.Transport.FindContinuously(ctx, id, func(d discovery.Device) {
		r.found(&d)
		found(d)
	})
	if r.multi && err != nil && !errors.Is(err, context.Canceled) {
		r.mu.Lock()
		first := !s.reported
		s.reported = true
		r.mu.Unlock()
		if first {
			r.report(s.step(), PairingFailed, err)
		}
	}
	return err
}
