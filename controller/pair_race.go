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

// pairDiscovered is the commissioning of a device Pair has to find: a
// race over every transport the controller has and the code allows —
// DNS-SD, and BLE with [PairOptions].BLE — in which every device found
// is commissioned in parallel and the first to establish PASE wins
// (discovery.CommissioningRace, matter.js CommissioningDiscovery over
// ParallelPaseDiscovery, packages/node/src/behavior/system/controller/
// discovery/CommissioningDiscovery.ts:24-92 at effbe2151, which
// CommissioningController.commissionNode runs, CommissioningController.ts:465-503).
// The transports are matter.js's selection (Discovery.ts:272-273): the IP
// network always, BLE where a QR code's capabilities name it or the code
// names none (a manual code).
func (c *Controller) pairDiscovered(ctx context.Context, st stack, pc PairingCode, identity discovery.Identity, opts PairOptions, searchTimeout time.Duration) (*client.Node, error) {
	// The race reports from each transport's search and each attempt's
	// goroutine: the host's hook runs one call at a time (review II,
	// R2-P6-doc-2313).
	opts.Progress = serialProgress(opts.Progress)
	r := &pairRace{ctx: context.WithoutCancel(ctx), progress: opts.Progress}
	log := opts.rec.logger(c.log)
	opts.rec.searchStarted()
	var transports []discovery.Transport
	if st.names != nil && !opts.withoutIP {
		sc := discovery.NewScanner(st.names)
		defer sc.Close()
		transports = append(transports, r.observe(discovery.IPTransport(sc), PairingStepDiscoveryIP))
	}
	var bsc *ble.Scanner
	if opts.BLE != nil {
		bsc = ble.NewScanner(opts.BLE, ble.ScannerOptions{Clock: c.clock, Logger: log})
		defer func() { _ = bsc.Close(context.WithoutCancel(ctx)) }()
		transports = append(transports, r.observe(ble.Transport(bsc), PairingStepDiscoveryBLE))
	}
	var caps *discovery.Capabilities
	if !pc.Manual {
		cc := discovery.CapabilitiesOf(pc.Capabilities)
		caps = &cc
	}
	r.multi = len(discovery.SelectTransports(transports, caps)) > 1
	commissioner.ReportDiscovery(ctx, opts.Progress, PairingStarted, nil)
	s := discovery.CommissioningRace(ctx, transports, discovery.SessionOptions{
		Identifier: pc.Identifier(), Capabilities: caps, Timeout: searchTimeout, Clock: c.clock, Logger: log,
	}, identity, func(actx context.Context, cand discovery.Candidate, win func() bool) (*client.Node, error) {
		return c.pairAttempt(actx, ctx, st.reg, cand, win, bsc, pc.Passcode, opts, r)
	})
	n, err := s.Wait(context.WithoutCancel(ctx))
	if err == nil {
		return n, nil
	}
	if winner := r.winnerNode(); winner != nil {
		return winner, err
	}
	if !r.attempted() {
		err = fmt.Errorf("%w: %w", ErrNoDevice, err)
		commissioner.ReportDiscovery(ctx, opts.Progress, PairingFailed, err)
		return nil, err
	}
	r.report(PairingStep{Number: 2, Sub: 2, Name: commissioner.StepPASE, Phase: PairingFailed, Err: err})
	return nil, err
}

// pairAttempt commissions one candidate of the race: over BLE it opens the
// BTP channel to the peripheral first (ble.Dial); the commissioner's
// ClaimNodeIDAfterPASE is the race's gate (matter.js's
// continueCommissioningAfterPase, CommissioningDiscovery.ts:66-74). The
// attempt ends with Pair's ctx as well as with the race, and after
// [PairOptions].CommissionTimeout when one is set.
func (c *Controller) pairAttempt(actx, pairCtx context.Context, reg *client.Registry, cand discovery.Candidate, win func() bool, bsc *ble.Scanner, passcode uint32, opts PairOptions, r *pairRace) (*client.Node, error) {
	actx, stop := bothContexts(actx, pairCtx)
	defer stop()
	bctx, cancel, ended, remaining := opts.commissionContext(actx, c.clock)
	defer cancel()
	n, commissioned, err := c.commissionCandidate(bctx, actx, remaining, reg, cand, bsc, passcode, opts, r, win)
	if commissioned {
		// Registry.Commission bounded and named its own end.
		return n, err
	}
	return n, ended(err)
}

// commissionCandidate dials the candidate over BLE when it was found
// there, and commissions it.
//
// actx is bounded by [PairOptions].CommissionTimeout for the BLE
// connection and the node's lookup; Registry.Commission runs under
// unbounded and takes the bound's rest as its own option, so that the
// node's start past the commit cut-off is not bounded. commissioned
// reports that Registry.Commission ran and err is its own.
func (c *Controller) commissionCandidate(actx, unbounded context.Context, remaining func() time.Duration, reg *client.Registry, cand discovery.Candidate, bsc *ble.Scanner, passcode uint32, opts PairOptions, r *pairRace, win func() bool) (n *client.Node, commissioned bool, err error) {
	r.attemptStarted()
	dev := cand.Device
	ci := opts.rec.candidate(string(cand.Transport), dev)
	defer func() { opts.rec.candidateEnded(ci, false, err) }()
	var channel commissioner.Channel
	if cand.Transport == discovery.TransportBLE {
		bd, err := bsc.Device(dev.InstanceID)
		if err != nil {
			return nil, false, notReached(actx, err)
		}
		ch, err := ble.Dial(actx, opts.BLE, bd.Peripheral, ble.DialOptions{Clock: c.clock, Logger: opts.rec.logger(c.log), Tracer: c.trace.Tracer()})
		if err != nil {
			return nil, false, notReached(actx, err)
		}
		opts.rec.observeBLE(ch.Exchanges())
		// Under unbounded, not actx: the channel outlives the
		// connection's bound, and its close is released either way.
		defer func() { _ = ch.Close(unbounded) }()
		channel = ch
		// The peripheral answered once it accepted the connection:
		// ble.Dial marks the attempt (N3-rwrace-2).
	}
	n, err = c.forDevice(actx, reg, dev)
	if err != nil {
		return nil, false, err
	}
	opts.rec.setNode(n)
	o := c.pairOptions(passcode, channel, opts, r.attemptProgress)
	claim, nodeID := o.ClaimNodeIDAfterPASE, o.NodeID
	o.ClaimNodeIDAfterPASE = func(cctx context.Context) (datatype.NodeID, bool) {
		if !win() {
			return 0, false
		}
		r.won(cand.Transport, n)
		opts.rec.candidateWon(ci)
		if claim != nil {
			return claim(cctx)
		}
		return nodeID, true
	}
	return n, true, reg.Commission(unbounded, n, client.CommissionOptions{Options: o, AutoSubscribe: opts.AutoSubscribe, OnboardingCode: opts.keptCode(o, passcode), CommissionTimeout: remaining()})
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
// (packages/protocol/src/peer/ControllerCommissioner.ts:459-466 at effbe2151),
// and all of these are a BleError by the third try
// (packages/nodejs-ble/src/NobleBleChannel.ts:152-160 at effbe2151;
// packages/protocol/src/common/BleScanner.ts:148-151 at effbe2151). Here the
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

// bothContexts is a context that ends with a or b.
func bothContexts(a, b context.Context) (ctx context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(a)
	stopB := context.AfterFunc(b, func() { cancel(context.Cause(b)) })
	return ctx, func() {
		stopB()
		cancel(nil)
	}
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

	mu       sync.Mutex
	started  bool
	winner   *client.Node
	searches []*transportSearch // one per transport, in the order configured
}

// transportSearch is one transport's sub-step of Discovery: started once its
// search runs, reported once its outcome is. Guarded by the race's mu.
type transportSearch struct {
	name              string
	started, reported bool
}

func (r *pairRace) report(st PairingStep) { r.reportIn(r.ctx, st) }

// reportIn reports st under ctx, an attempt's or the race's own.
func (r *pairRace) reportIn(ctx context.Context, st PairingStep) {
	if r.progress != nil {
		r.progress(ctx, st)
	}
}

func (r *pairRace) attempted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started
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
		commissioner.ReportDiscovery(r.ctx, r.progress, PairingSucceeded, nil)
		r.report(PairingStep{Number: 2, Sub: 2, Name: commissioner.StepPASE, Phase: PairingStarted})
	}
}

// attemptProgress is an attempt's progress hook: its PASE reports are
// the race's to make; every other step runs only after the attempt won.
func (r *pairRace) attemptProgress(ctx context.Context, st PairingStep) {
	if st.Name == commissioner.StepPASE {
		return
	}
	r.reportIn(ctx, st)
}

// won reports the transports' sub-steps (the winner's succeeded, the
// others skipped) and PASE succeeded.
func (r *pairRace) won(kind discovery.TransportKind, n *client.Node) {
	r.mu.Lock()
	r.winner = n
	var steps []PairingStep
	if r.multi {
		for _, s := range r.searches {
			if !s.started || s.reported {
				continue
			}
			s.reported = true
			phase := PairingSkipped
			if s.name == transportStep(kind) {
				phase = PairingSucceeded
			}
			steps = append(steps, PairingStep{Number: 2, Sub: 1, Name: s.name, Phase: phase})
		}
	}
	r.mu.Unlock()
	for _, st := range steps {
		r.report(st)
	}
	r.report(PairingStep{Number: 2, Sub: 2, Name: commissioner.StepPASE, Phase: PairingSucceeded})
}

func transportStep(kind discovery.TransportKind) string {
	if kind == discovery.TransportBLE {
		return PairingStepDiscoveryBLE
	}
	return PairingStepDiscoveryIP
}

// observe reports t's sub-step when the race runs on several transports; the
// calls, before the race starts, give the order of the reports.
func (r *pairRace) observe(t discovery.Transport, name string) discovery.Transport {
	s := &transportSearch{name: name}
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
		r.report(PairingStep{Number: 2, Sub: 1, Name: s.name, Phase: PairingStarted})
	}
	err := o.Transport.FindContinuously(ctx, id, found)
	if r.multi && err != nil && !errors.Is(err, context.Canceled) {
		r.mu.Lock()
		first := !s.reported
		s.reported = true
		r.mu.Unlock()
		if first {
			r.report(PairingStep{Number: 2, Sub: 1, Name: s.name, Phase: PairingFailed, Err: err})
		}
	}
	return err
}
