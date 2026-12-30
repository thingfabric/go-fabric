// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/controller/discovery/Discovery.ts (matter.js) — pin lifts are followed function by function.

package discovery

// The controller's discovery of commissionable devices as matter.js shapes
// it: a cancelable search over every transport a request allows, in the
// kinds of packages/node/src/behavior/system/controller/discovery/ at
// 2fc8945be — Discovery.ts (the engine, :43-491), InstanceDiscovery.ts
// (:18-46), ContinuousDiscovery.ts (:18-44), ParallelPaseDiscovery.ts
// (:46-240, the race) with its two subclasses PaseDiscovery.ts (:33-76)
// and CommissioningDiscovery.ts (:24-92), and DiscoveryError.ts (:13-30).
// matter.js's ActiveDiscoveries.ts (the node's registry of running
// discoveries, closed with the node) and index.ts have no counterpart: a
// Session ends with the context it was started under.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	fabricclock "thingfabric.dev/go-fabric/clock"
)

// TransportKind names a discovery transport — matter.js ChannelType of a
// Scanner (UDP for DNS-SD, BLE).
type TransportKind string

// The transports.
const (
	TransportIP  TransportKind = "ip"
	TransportBLE TransportKind = "ble"
)

// Transport is one way a discovery searches — a matter.js Scanner of the
// node's ScannerSet, its findCommissionableDevicesContinuously
// (Discovery.ts:290-301).
type Transport interface {
	// Kind is the transport's kind.
	Kind() TransportKind
	// FindContinuously reports every commissionable device id selects to
	// found until ctx ends, and then returns nil; an error is the
	// transport's failure. found may run on any goroutine.
	FindContinuously(ctx context.Context, id Identifier, found func(Device)) error
}

// IPTransport is the DNS-SD scanner s as a [Transport].
func IPTransport(s *Scanner) Transport { return ipTransport{s} }

type ipTransport struct{ s *Scanner }

func (ipTransport) Kind() TransportKind { return TransportIP }

func (t ipTransport) FindContinuously(ctx context.Context, id Identifier, found func(Device)) error {
	_, err := t.s.find(ctx, id, func(d Device) {
		if len(d.Addresses) > 0 {
			found(d)
		}
	}, false)
	return err
}

// Capabilities are the transports an onboarding payload names — its
// discovery capabilities bitmap (Matter 1.6.1 Core §5.1.3.1 Table 60).
type Capabilities struct {
	SoftAP, BLE, OnIPNetwork bool
}

// CapabilitiesOf decodes a QR payload's discovery capabilities bitmap: bit
// 0 SoftAP, bit 1 BLE, bit 2 on the IP network.
func CapabilitiesOf(bitmap uint8) Capabilities {
	return Capabilities{SoftAP: bitmap&1 != 0, BLE: bitmap&2 != 0, OnIPNetwork: bitmap&4 != 0}
}

// SelectTransports is the transports of available a discovery with caps
// runs on — ScannerSet.select (Discovery.ts:280-281): every one for nil
// caps, else the IP network regardless of its bit and BLE only where caps
// name it (Discovery.Options.discoveryCapabilities, :502-510).
func SelectTransports(available []Transport, caps *Capabilities) []Transport {
	if caps == nil {
		return available
	}
	var out []Transport
	for _, t := range available {
		if t.Kind() != TransportBLE || caps.BLE {
			out = append(out, t)
		}
	}
	return out
}

// Candidate is one device a transport found.
type Candidate struct {
	// Transport is the kind of the transport that found the device.
	Transport TransportKind
	// Device is the device as the transport reports it; over BLE its
	// InstanceID is the peripheral's address.
	Device Device
}

// SessionOptions configure a discovery — matter.js Discovery.Options and
// InstanceOptions (Discovery.ts:493-521).
type SessionOptions struct {
	// Identifier selects the devices; the zero value is any commissionable
	// device (Discovery.#identifier, Discovery.ts:170-201).
	Identifier Identifier
	// Timeout ends the search after it as Stop does (Discovery.ts:305-307); 0 searches
	// until stopped, cancelled or the context ends.
	Timeout time.Duration
	// Capabilities are the transports the device is expected on; nil is
	// every transport given.
	Capabilities *Capabilities
	// Prepare, when set, runs for each device found, before the discovery
	// takes it; a host makes its registry node here, say (matter.js's
	// ClientNodeFactory step, #found, Discovery.ts:341-370). A device whose
	// Prepare fails is left out. The error is logged once per device, and
	// where the discovery would have ended with "not discovered" the first of
	// them is the outcome instead (Discovery.ts:430-460). The discovery ends
	// only after every preparation finished (Discovery.ts:315-336). At most 16
	// devices are prepared at once; while 16 are, the transport that found the
	// next one waits until a preparation has finished. This bound drops no
	// device; the delivery queue of [IPTransport]'s search, which holds what
	// it finds while it waits, drops its oldest device past
	// maxQueuedDeliveries (logged as matter.discovery.deliveries_dropped), and
	// that device is delivered again on its next announcement. One still
	// waiting when the search stops is not prepared, so the discovery ends at
	// most one Prepare time after its search.
	Prepare func(ctx context.Context, c Candidate) error
	// Clock times Timeout and the race's stagger; nil is the system clock.
	Clock fabricclock.Clock
	// Logger receives the diagnostics; nil discards.
	Logger *slog.Logger
}

// ErrDiscovery is what the errors below have in common for errors.Is. An
// [*AggregateError] does not match it, nor does matter.js count its own among
// the discovery errors (DiscoveryError.ts:13, DiscoveryError.ts:32).
var ErrDiscovery = errors.New("discovery: no result")

// The outcomes of a discovery without a result (DiscoveryError.ts:15-30).
var (
	// ErrDeviceNotDiscovered: no device matched the request.
	ErrDeviceNotDiscovered = fmt.Errorf("%w: device not discovered", ErrDiscovery)
	// ErrDiscoveryIncomplete: there were devices, and the time ran out over
	// the attempts with them; the attempts themselves reported nothing.
	ErrDiscoveryIncomplete = fmt.Errorf("%w: incomplete", ErrDiscovery)
	// ErrNoDiscoveryTransport: no transport the request allows is there.
	ErrNoDiscoveryTransport = fmt.Errorf("%w: no transport", ErrDiscovery)
)

// AggregateError is the failure of several transports or attempts, each
// with an error of its own — matter.js DiscoveryAggregateError
// (DiscoveryError.ts:32). A race of attempts keeps the errors of 32 of them,
// those of devices that answered before the others; its message counts them all.
type AggregateError struct {
	Message string
	Errs    []error
}

func (e *AggregateError) Error() string {
	msgs := make([]string, len(e.Errs))
	for i, err := range e.Errs {
		msgs[i] = err.Error()
	}
	return e.Message + ": " + strings.Join(msgs, "; ")
}

// Unwrap returns the errors.
func (e *AggregateError) Unwrap() []error { return e.Errs }

// kind is what a discovery does with what it finds — Discovery's abstract
// onDiscovered and onComplete and its onInterrupt hook (Discovery.ts:108-109, :211-213).
type kind[T any] interface {
	onDiscovered(s *Session[T], c Candidate)
	onComplete(s *Session[T]) (T, error)
	onInterrupt(s *Session[T], reason error) bool
	onStop(s *Session[T])
}

// cancelKind is a kind that takes a cancel itself instead of having it
// interrupt the discovery — matter.js's onCancel override (Discovery.ts:203-205
// at 2fc8945be is the default, the interruption): onCancel reports whether
// it took it.
type cancelKind[T any] interface {
	onCancel(s *Session[T], reason error) bool
}

// Session is one running discovery — matter.js Discovery, a cancelable promise
// (Discovery.ts:43-491). It can be ended in two ways: [Session.Stop] is
// content with what was found so far, [Session.Cancel] is not, and its reason
// becomes the outcome. The end of the context it was started under counts as a
// Cancel, and so does the failure of every transport; the failure of only some
// is logged. Once there is a result (a race's winner, an instance's node) both
// come too late, except that a race passes a Cancel on to the winner's
// attempt. [Session.Wait] returns the outcome after every preparation and
// attempt finished.
type Session[T any] struct {
	kind   kind[T]
	opts   SessionOptions
	log    *slog.Logger
	clock  fabricclock.Clock
	ctx    context.Context // values of the caller's context, never its end
	caller context.Context
	scan   context.Context
	stopFn context.CancelFunc

	mu             sync.Mutex
	stopped        bool
	abortReason    error
	localError     error
	unusable       map[string]bool
	scannerCount   int
	scannerErrors  []error
	preparing      sync.WaitGroup
	prepareSlots   chan struct{} // one per running preparation, at most maxConcurrentPreparations
	done           chan struct{}
	result         T
	err            error
	description    string
	callerStopHook func() bool
	// callerHookDone is closed when the caller's hook has run.
	callerHookDone chan struct{}
}

func start[T any](ctx context.Context, k kind[T], transports []Transport, opts SessionOptions, name string) *Session[T] {
	s := &Session[T]{
		kind: k, opts: opts, log: opts.Logger, clock: opts.Clock, done: make(chan struct{}), unusable: map[string]bool{}, description: name,
		prepareSlots: make(chan struct{}, maxConcurrentPreparations),
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.clock == nil {
		s.clock = fabricclock.System{}
	}
	s.ctx = context.WithoutCancel(ctx)
	s.scan, s.stopFn = context.WithCancel(s.ctx) //nolint:gosec // G118: Stop and the end of run call stopFn
	// The caller's context ends the discovery as a cancel with its cause
	// does (the abort option, Discovery.ts:497-500), at once when it already
	// ended.
	s.caller = ctx
	s.callerHookDone = make(chan struct{})
	s.callerStopHook = context.AfterFunc(ctx, func() {
		defer close(s.callerHookDone)
		s.Cancel(context.Cause(ctx))
	})
	s.checkCaller()
	go s.run(transports)
	return s
}

// checkCaller interrupts the discovery at once when the caller's context
// has ended — the race's decisions read it so an abort is never missed for
// the delivery of the context's own notification.
func (s *Session[T]) checkCaller() {
	if s.caller.Err() != nil {
		s.Cancel(context.Cause(s.caller))
	}
}

// String names the discovery as matter.js's toString does (Discovery.ts:128-165).
func (s *Session[T]) String() string { return s.description }

// Done is closed once the discovery has its outcome.
func (s *Session[T]) Done() <-chan struct{} { return s.done }

// Wait waits for the outcome, or for ctx to end (ctx's error then; the
// discovery runs on).
func (s *Session[T]) Wait(ctx context.Context) (T, error) {
	select {
	case <-s.done:
		return s.result, s.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// Stop ends the search: the outcome is what it would be at the timeout
// (Discovery.stop, Discovery.ts:119-126).
func (s *Session[T]) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.mu.Unlock()
	s.kind.onStop(s)
	s.stopFn()
}

// Cancel interrupts the discovery with reason (nil is context.Canceled):
// the search stops and the outcome is reason, unless the discovery
// already has its result. The first reason stays (Discovery.ts:215-222). In a race
// ([CommissioningRace], [PASERace]) whose candidate has won PASE, the
// cancel ends the winner's attempt context with reason instead, and the
// winner's outcome decides (raceKind.onCancel).
func (s *Session[T]) Cancel(reason error) {
	if reason == nil {
		reason = context.Canceled
	}
	if c, ok := s.kind.(cancelKind[T]); ok && c.onCancel(s, reason) {
		return
	}
	s.interrupt(reason)
}

func (s *Session[T]) interrupt(reason error) {
	if !s.kind.onInterrupt(s, reason) {
		s.log.Info("matter.controller.discovery.interruption_ignored", slog.String("discovery", s.description), slog.Any("reason", reason))
		return
	}
	s.mu.Lock()
	if s.abortReason == nil {
		s.abortReason = reason
	}
	s.mu.Unlock()
	s.Stop()
}

func (s *Session[T]) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// run is #performDiscovery and #afterDiscovery (Discovery.ts:271-313, :465-490).
func (s *Session[T]) run(transports []Transport) {
	selected := SelectTransports(transports, s.opts.Capabilities)
	s.reportTransports(transports, selected)
	s.mu.Lock()
	s.scannerCount = len(selected)
	s.mu.Unlock()
	if s.opts.Timeout > 0 {
		t := s.clock.AfterFunc(s.opts.Timeout, s.Stop)
		defer t.Stop()
	}
	var scanners sync.WaitGroup
	if !s.isStopped() {
		for _, t := range selected {
			scanners.Go(func() {
				err := t.FindContinuously(s.scan, s.opts.Identifier, func(d Device) { s.prepare(Candidate{Transport: t.Kind(), Device: d}) })
				if err != nil && (s.scan.Err() == nil || !errors.Is(err, context.Canceled)) {
					s.scannerFailed(t, err)
				}
			})
		}
	}
	scanners.Wait()
	s.preparing.Wait()
	result, err := s.kind.onComplete(s)
	if err != nil {
		err = s.failure(err)
	}
	s.mu.Lock()
	if s.abortReason != nil {
		if err == nil || !errors.Is(err, s.abortReason) {
			s.log.Debug("matter.controller.discovery.interrupted", slog.String("discovery", s.description), slog.Any("instead_of", err))
		}
		var zero T
		result, err = zero, s.abortReason
	}
	s.stopped = true
	s.result, s.err = result, err
	s.mu.Unlock()
	s.stopFn()
	// The caller's hook is released before the outcome is visible: a hook
	// already running finishes first, so once Wait returns nothing of
	// this discovery runs or logs any more (the hook used to be released
	// after done, and logged into a caller that had moved on).
	if !s.callerStopHook() {
		<-s.callerHookDone
	}
	close(s.done)
}

// maxConcurrentPreparations is how many found devices a discovery
// prepares and hands to its kind at once. A sender announcing ever-new
// matching devices would otherwise start a goroutine and a Prepare call
// for each; past the bound the transport's found callback waits, so the
// backlog stays with the transport. This module's own bound, at the
// race's number of places.
const maxConcurrentPreparations = 16

// prepare readies a found device, then hands it to the kind (#prepare,
// #tryFound, #found, Discovery.ts:319-370). It waits for one of the
// maxConcurrentPreparations slots first, on the transport's goroutine. No
// device is dropped while the search runs; one still waiting when the
// search stops is not prepared — a transport may hand over a batch after
// the search ended (Scanner.find's deliver), and a backlog held to the
// slots would otherwise outlast Timeout, Stop and Cancel by its length
// times the Prepare time. A device handed over after the stop while a
// slot is free is still prepared, as the ported DiscoveryCancelTest case
// "does not start an attempt for a device that is handed over after the
// cancel" expects.
func (s *Session[T]) prepare(c Candidate) {
	select {
	case s.prepareSlots <- struct{}{}:
	default:
		select {
		case s.prepareSlots <- struct{}{}:
		case <-s.scan.Done():
			return
		}
	}
	s.preparing.Go(func() {
		defer func() { <-s.prepareSlots }()
		if s.opts.Prepare != nil {
			if err := s.opts.Prepare(s.ctx, c); err != nil {
				s.localFailure(c, err)
				return
			}
		}
		s.kind.onDiscovered(s, c)
	})
}

// scannerFailed is #scannerFailed (Discovery.ts:376-383): one failed transport is a
// warning; every one failed interrupts the discovery.
func (s *Session[T]) scannerFailed(t Transport, err error) {
	s.log.Warn("matter.controller.discovery.scanner_failed", slog.String("discovery", s.description), slog.String("transport", string(t.Kind())), slog.Any("err", err))
	s.mu.Lock()
	s.scannerErrors = append(s.scannerErrors, err)
	all := len(s.scannerErrors) == s.scannerCount
	s.mu.Unlock()
	if all {
		s.interrupt(s.scannerFailure())
	}
}

func (s *Session[T]) scannerFailure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &AggregateError{
		Message: fmt.Sprintf("%s failed: %d of %d scanner(s) failed", s.description, len(s.scannerErrors), s.scannerCount),
		Errs:    append([]error(nil), s.scannerErrors...),
	}
}

// reportTransports is #reportTransports (Discovery.ts:394-423).
func (s *Session[T]) reportTransports(available, selected []Transport) {
	bleInstalled, bleUsed := false, false
	for _, t := range available {
		bleInstalled = bleInstalled || t.Kind() == TransportBLE
	}
	for _, t := range selected {
		bleUsed = bleUsed || t.Kind() == TransportBLE
	}
	attrs := []any{slog.String("discovery", s.description)}
	switch id := s.opts.Identifier; id.kind {
	case identifyLongDiscriminator:
		attrs = append(attrs, slog.Int("discriminator", int(id.long)))
	case identifyShortDiscriminator:
		attrs = append(attrs, slog.Int("short_discriminator", int(id.short)))
	case identifyAny, identifyInstance, identifyVendor, identifyDeviceType, identifyProduct:
	}
	if bleInstalled && !bleUsed {
		attrs = append(attrs, slog.String("note", "BLE not requested"))
	}
	s.log.Info("matter.controller.discovery.initiating", attrs...)
	if len(selected) == 0 {
		s.log.Warn("matter.controller.discovery.no_scanner", slog.String("discovery", s.description))
		return
	}
	if c := s.opts.Capabilities; c != nil && c.BLE && !bleInstalled {
		s.log.Info("matter.controller.discovery.ble_not_enabled", slog.String("discovery", s.description))
	}
}

// localFailure is #localFailure (Discovery.ts:430-438): a found device that cannot be
// used, a warning once per device.
func (s *Session[T]) localFailure(c Candidate, err error) {
	s.mu.Lock()
	first := !s.unusable[c.Device.InstanceID]
	s.unusable[c.Device.InstanceID] = true
	if s.localError == nil {
		s.localError = err
	}
	s.mu.Unlock()
	if first {
		s.log.Warn("matter.controller.discovery.device_unusable", slog.String("discovery", s.description), slog.String("device", c.Device.InstanceID), slog.Any("err", err))
	} else {
		s.log.Debug("matter.controller.discovery.device_still_unusable", slog.String("discovery", s.description), slog.String("device", c.Device.InstanceID), slog.Any("err", err))
	}
}

// failure prefers the real cause over "not discovered" (#failure,
// Discovery.ts:444-460): an unusable device, a failed transport, no transport at all.
func (s *Session[T]) failure(err error) error {
	if !errors.Is(err, ErrDeviceNotDiscovered) {
		return err
	}
	s.mu.Lock()
	local, failed, count := s.localError, len(s.scannerErrors), s.scannerCount
	s.mu.Unlock()
	switch {
	case local != nil:
		return local
	case failed > 0:
		return s.scannerFailure()
	case count == 0:
		return fmt.Errorf("%w: %s has no scanner for any of the transports asked for", ErrNoDiscoveryTransport, s.description)
	}
	return err
}

// describe names a discovery of id (Discovery.#description, Discovery.ts:136-165).
func describe(id Identifier) string {
	switch id.kind {
	case identifyAny:
	case identifyInstance:
		return "discovery of node instance " + id.instanceID
	case identifyLongDiscriminator:
		return fmt.Sprintf("discovery of node with discriminator %d", id.long)
	case identifyShortDiscriminator:
		return fmt.Sprintf("discovery of node with discriminator %d", id.short)
	case identifyVendor:
		if id.hasProduct {
			return fmt.Sprintf("discovery of product %d from vendor %d", id.product, id.vendor)
		}
		return fmt.Sprintf("discovery of node from vendor %d", id.vendor)
	case identifyProduct:
		return fmt.Sprintf("discovery of product %d", id.product)
	case identifyDeviceType:
		return fmt.Sprintf("discovery of node with device type %d", id.deviceType)
	}
	return "node discovery"
}
