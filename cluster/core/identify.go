// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/clockvar"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Identify implements the Matter Identify cluster (0x0003) per Matter
// Application Cluster Specification §1.2. The device types a bridged endpoint
// carries require it (Device Library). Observed with Apple Home
// (docs/matter-ecosystem-observations.md): a bridged endpoint without Identify
// in its ServerList fails the service rebuild with HAPErrorDomain Code=24
// ("Failed to rebuild HAP services") and the pair aborts.
//
// matter.js places `IdentifyServer` in the mandatory cluster set of
// device types such as contact-sensor
// (`packages/node/src/devices/contact-sensor.ts:68`), temperature-sensor
// (`packages/node/src/devices/temperature-sensor.ts:61`) and
// on-off-plug-in-unit
// (`packages/node/src/devices/on-off-plug-in-unit.ts:115`); others have it
// as optional (`packages/node/src/devices/oven.ts:55`) or not at all
// (`packages/node/src/devices/speaker.ts`). A bridged endpoint of such a
// device type inherits the requirement.
//
// Bridge semantics: go-fabric does not drive any visual or audible
// indicator on the underlying host device, so Identify is implemented
// as a no-op surface that:
//
//   - reports IdentifyType = None (0x00) — "the device has no
//     identification mechanism", signalling clients should fall back
//     to a software cue rather than expect blinking lights;
//   - tracks IdentifyTime as a software-only countdown (set by the
//     Identify command, not driven by hardware);
//   - implements the Identify command as a successful no-op so
//     commissioner-side Identify flows complete without error.
//
// The TriggerEffect command (0x40) is optional per spec; we accept it
// and return Success, performing no effect beyond the host's handler and
// its coupling to the countdown ([Identify.triggerEffect]): Apple Home's
// service rebuild invokes it and treats UnsupportedCommand as a failed pair
// (notes/parity/by_design.md, BD-Matter-Identify-TriggerEffectEverywhere; no
// public source).
type Identify struct {
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	// clock paces the IdentifyTime countdown ([IdentifyConfig].Clock).
	clock clockvar.Var

	// identifyType is the IdentifyType the server serves
	// ([IdentifyConfig].Type), fixed at construction.
	identifyType identifydef.IdentifyTypeEnum

	// handler is the host's [contract.IdentifyHandler]
	// ([Identify.SetHandler]); nil runs none.
	handler atomic.Pointer[identifyHandlerRef]
	// gate is asked before a request reaches the host's handler
	// ([Identify.SetGate]).
	gate atomic.Pointer[contract.DeviceGate]

	// identifyTime is tracked atomically because reads (subscribe
	// reports), writes (clients setting it directly per spec §1.2.5.1),
	// and command dispatch (Identify) all touch the same field from
	// different goroutines.
	identifyTime atomic.Uint32 // logically uint16; high bits ignored

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped after every successful IdentifyTime write (via
	// MatterWrite or MatterInvoke) so DataVersionFilter evaluation works.
	// Satisfies [contract.ClusterDataVersion].
	dataVersion contract.DataVersionTracker

	// changes tells the bridge of the one change the server makes on its
	// own: the countdown reaching zero ([Identify.OnAttributeChange]). A
	// pointer, created on first use, so Identify stays comparable.
	changes atomic.Pointer[cluster.AttributeChanges]

	// Countdown state: while it runs, IdentifyTime counts down once a
	// second (Application Cluster §1.2.5.1). One goroutine per Identify cluster decrements every
	// second until either zero is reached or a write/command sets a
	// new non-zero value (in which case the existing goroutine
	// continues with the new value). The instance must therefore
	// outlive a single dispatch — a per-call instance both loses the
	// state and strands one ticker goroutine per invoke.
	//
	// op puts the changes of IdentifyTime one after the other: a request
	// holds it from the host's handler to the stored value, the countdown
	// from its decrement to the host's stop. Without it the countdown's
	// last tick could land between a request's handler call and its
	// store, and stop the host while IdentifyTime counted from the new
	// value. matter.js's tick is a callback under the behaviour's lock
	// and its handler a reactor of the same value
	// (packages/node/src/behaviors/identify/IdentifyServer.ts:62, :66,
	// :125-132, :140-143 at 2fc8945be). The host's MatterIdentify runs
	// with op held: it must not set IdentifyTime on this server (a write
	// or the Identify command) from inside the call.
	//
	// It is a queue of one slot and not a mutex, created on first use
	// ([Identify.opQueue]), because the countdown must be able to give up
	// its place: its goroutine is the one [Identify.Close] waits for, and
	// it never waits for the host — not behind a request whose handler is
	// in flight ([Identify.tick] leaves when the server closes), and not
	// in the stop it reports, which runs on a goroutine of its own that
	// takes the slot with it.
	op atomic.Pointer[chan struct{}]
	// awaitsStop is whether a start (an IdentifyTime above 0) was told
	// and no stop (0) since — told to the host's handler, or to none when
	// there was none. It changes only while op is held: a request sets it
	// once the handler (if any) consented to a time above 0, and every
	// stop clears it — a request's 0, the countdown's stop at zero,
	// TriggerEffect's stop, MatterClose's and Close's stop. Close reports a stop iff it is set, so every start the
	// host was told gets exactly one stop, also when Close lands between a
	// request's host call and the countdown it starts. Mirrors matter.js
	// IdentifyServer's internal awaitsStop
	// (packages/node/src/behaviors/identify/IdentifyServer.ts:104-108,
	// :118-123, :187-191 at 2fc8945be).
	awaitsStop atomic.Bool
	// timerMu guards run and closed, and puts the stores of IdentifyTime
	// that must not interleave with a run's end one after the other: a
	// request's store, a tick's decrement (checked against its run) and
	// MatterClose's zero. It is never held across a call to the host.
	timerMu sync.Mutex
	closed  bool
	// run is the countdown running, nil while none does. [Identify.Close]
	// and [Identify.MatterClose] end it at once — closing its stop and
	// waiting for its goroutine — so an instance whose endpoint
	// disappeared, or whose bridge stopped, cannot keep a ticker alive for
	// up to 65535 s. One per run, not one per server: a quiesced server
	// starts a new run on a later command, and a wait for the run that
	// ended never waits for the one after it.
	run *identifyRun
}

// identifyRun is one countdown: stop ends it, exited is closed when its
// goroutine has returned.
type identifyRun struct {
	stop   chan struct{}
	exited chan struct{}
	// ctx is the context the countdown's stop reaches the host under: the
	// host values of the call that started it, none of its request's
	// (hostcall.Enter) — the host's handler context among them
	// (node.Config.HandlerContext, issue 810), so a stop a controller's
	// Identify started does not reach the host context-less.
	ctx context.Context
}

// Cluster ID, revision, attribute and command ids: the generated
// definition's (cluster/spec/identify, ADR 0013, from matter.js
// identify.element.ts). The lists, FeatureMap and the write status of the
// read-only IdentifyType come from it as well; the countdown is this
// server's.
const (
	identifyClusterID = identifydef.ClusterID

	identifyAttrTime = identifydef.AttrIdentifyTime // IdentifyTime  (uint16, RW, default 0)
	identifyAttrType = identifydef.AttrIdentifyType // IdentifyType  (enum8,  R, default 0/None)

	identifyCmdIdentify      = identifydef.CmdIdentify      // Identify(IdentifyTime)
	identifyCmdTriggerEffect = identifydef.CmdTriggerEffect // TriggerEffect(EffectIdentifier, EffectVariant)

)

// identifyInst is the definition bound to what the server serves: no
// feature, both attributes, and the optional TriggerEffect, accepted as a
// no-op.
var identifyInst = derived(identifydef.Definition, specserver.Selection{Commands: []datatype.CommandID{identifyCmdTriggerEffect}})

// IdentifyConfig is an Identify server's configuration.
type IdentifyConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Type is the IdentifyType the server serves: how the device
	// identifies itself. The zero value is None, matter.js's default —
	// its IdentifyServer sets None only when the state carries no
	// identifyType, so the value is the behavior's configuration
	// (packages/node/src/behaviors/identify/IdentifyServer.ts:37-39 at
	// 2fc8945be). A controller cannot write it. A value outside
	// IdentifyTypeEnum is refused.
	Type identifydef.IdentifyTypeEnum
	// Handler is the host's handler of the Identify and TriggerEffect
	// commands ([Identify.SetHandler]); nil runs none.
	Handler contract.IdentifyHandler
	// Clock paces the IdentifyTime countdown; nil is [clock.System].
	Clock clock.Clock
}

// NewIdentify returns an Identify server with IdentifyTime 0 and cfg's
// IdentifyType, handler and clock.
//
// The returned instance is stateful (IdentifyTime + its countdown) and
// must be bound to the lifetime of the endpoint that hosts it. Call
// [Identify.Close] when that endpoint goes away.
func NewIdentify(cfg IdentifyConfig) (*Identify, error) {
	if err := versiondef.Check(cfg.Version, "core.IdentifyConfig"); err != nil {
		return nil, err
	}
	inst, err := identifyInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	if cfg.Type > identifydef.IdentifyTypeActuator {
		return nil, fmt.Errorf("core: Identify: IdentifyType %d is not an IdentifyTypeEnum value", cfg.Type)
	}
	i := &Identify{inst: inst, profile: cfg.Version, identifyType: cfg.Type}
	i.clock.Store(cfg.Clock)
	i.SetHandler(cfg.Handler)
	return i, nil
}

// identifyHandlerRef holds a handler for the atomic pointer.
type identifyHandlerRef struct{ h contract.IdentifyHandler }

// SetHandler sets the host's handler of the Identify and TriggerEffect
// commands, run before the server's own handling; an error it returns
// refuses the command. nil removes it. It stays a setter for late
// binding: the endpoint assembler keeps one Identify per endpoint identity
// and hands it the handler of each materialisation's source, so a
// reassembled source's handler replaces the former one
// ([IdentifyConfig].Handler is the first). Mirrors matter.js's
// application override of IdentifyServer.identify and triggerEffect
// (packages/node/src/behaviors/identify/IdentifyServer.ts:145-147,
// :157-180 at 2fc8945be).
func (i *Identify) SetHandler(h contract.IdentifyHandler) {
	if h == nil {
		i.handler.Store(nil)
		return
	}
	i.handler.Store(&identifyHandlerRef{h})
}

func (i *Identify) hostHandler() contract.IdentifyHandler {
	if r := i.handler.Load(); r != nil {
		return r.h
	}
	return nil
}

// SetGate sets the gate every request that starts, changes or stops the
// identification passes before the host's handler and the countdown hear of it; nil
// lets every one run. The countdown's own end passes none: the host is told to stop
// whether or not its device is there. It is a setter for the reason
// [Identify.SetHandler] is one.
func (i *Identify) SetGate(g contract.DeviceGate) { i.gate.Store(&g) }

// askGate is the gate's answer to a request; the caller holds the queue (op).
func (i *Identify) askGate(ctx context.Context) error {
	if g := i.gate.Load(); g != nil {
		return g.Ask(ctx)
	}
	return nil
}

// Close releases the cluster: a running countdown terminates at once —
// Close returns after its goroutine did — and no later write / command
// starts a new one. Idempotent and safe for concurrent use.
//
// A start the host was told and not yet told to stop is reported as a
// stop: the [contract.IdentifyHandler] is called once with 0, on a
// goroutine of its own, after any request's or countdown's call in
// flight (the IdentifyTime queue, as the countdown's own stop is
// ordered) — a countdown Close ends before it reached zero, and a
// request whose host call is in flight, or has returned before its
// countdown started, when Close lands. IdentifyTime is not changed and
// nothing is reported. A Close after the host was told to stop, and every
// later Close, calls nothing.
//
// Close does not wait for the host: a [contract.IdentifyHandler] call in
// flight — a request's, the stop the countdown reported or the stop
// Close reports — is still running when Close returns, and returns into
// a server that is closed. The countdown's goroutine is never inside the
// host's code, so a handler that is slow, or that waits for a lock the
// closing goroutine holds, does not delay it.
//
// Mirrors matter.js
// packages/node/src/behaviors/identify/IdentifyServer.ts:134-138 at
// 2fc8945be ([Symbol.asyncDispose] → #emitStop, :118-123), which stops
// the identify timer when the behavior — and with it the endpoint — is
// destroyed and emits stopIdentifying iff a startIdentifying was emitted
// without a stop (awaitsStop, IdentifyServer.ts:187-191, read without the lock
// an unfinished transaction may hold), without touching identifyTime
// (IdentifyServerTest.ts "stops identifying at close when the start has not
// finished its commit").
func (i *Identify) Close() {
	if !i.endRun() {
		return
	}
	h := i.hostHandler()
	if h == nil {
		return
	}
	op := i.opQueue()
	// Not part of the run: Close does not wait for the host. The
	// context is not one Close ends: it would cancel the call that tells
	// the host to stop. Queued behind a request in flight, so the start
	// that request tells the host is the one this stop answers; a tick
	// that took IdentifyTime to zero has cleared awaitsStop already.
	go func() {
		op <- struct{}{}
		defer func() { <-op }()
		if !i.awaitsStop.Swap(false) {
			return
		}
		stopIdentifying(context.Background(), h) // nothing to refuse: the server is closed
	}()
}

// MatterClose implements [contract.Lifecycle]: a running
// countdown ends at once — MatterClose returns after its goroutine did —
// and the server stays usable: a later Identify command or IdentifyTime
// write starts a new countdown. Idempotent, safe in either order with
// [Identify.Close], and safe for concurrent use with a request.
//
// A countdown MatterClose ends before it reached zero leaves IdentifyTime
// at 0, unreported (the DataVersion advances; no change is notified): a
// value left standing would claim an identify that no timer counts down,
// on a server the bridge may mount again. The host is told to stop as
// [Identify.Close] tells it — the [contract.IdentifyHandler] called once
// with 0, on a goroutine of its own, after any request's call in flight,
// and not waited for — unless a request set a new IdentifyTime before
// that call, which then stands, or the host was told to stop already
// ([Identify.Close] first). With no countdown running MatterClose
// changes and calls nothing.
//
// The bridge calls it when it stops (bridge/bridge.go reconcileQuiescers):
// a stopped bridge is not restarted, so its counterpart is matter.js's
// Node.close (packages/node/src/node/Node.ts:237-257 at 2fc8945be), which
// destroys every endpoint's initialised behaviors
// (packages/node/src/endpoint/properties/Behaviors.ts:444, :478;
// packages/node/src/behavior/internal/BehaviorBacking.ts:182) and with them
// IdentifyServer, whose [Symbol.asyncDispose] stops the identify timer and
// emits stopIdentifying iff one is awaited
// (packages/node/src/behaviors/identify/IdentifyServer.ts:118-123,
// :134-138 at 2fc8945be). matter.js leaves identifyTime at its last
// value there, its state being destroyed; this server outlives the
// quiesce, hence the 0.
func (i *Identify) MatterClose(ctx context.Context) error {
	// The run ends and IdentifyTime goes to 0 in one step under timerMu,
	// the lock a request's store takes ([Identify.setIdentifyTime]) and a
	// tick's decrement checks its run under ([Identify.tick]): a request
	// stores before it — its value was this countdown's, which ends here —
	// or after it, and then stands and starts a countdown of its own. The
	// zero never overwrites a request's value (#654: zeroed after the run's
	// goroutine returned, a request that landed in between was lost).
	i.timerMu.Lock()
	r := i.run
	if r == nil {
		i.timerMu.Unlock()
		return nil
	}
	i.run = nil
	close(r.stop)
	was := i.identifyTime.Swap(0)
	i.timerMu.Unlock()
	<-r.exited
	// A tick that took IdentifyTime to zero has already told the host to
	// stop.
	if was == 0 {
		return nil
	}
	i.dataVersion.Bump()
	h := i.hostHandler()
	if h == nil {
		return nil
	}
	op := i.opQueue()
	// Not waited for: MatterClose does not wait for the host. A request
	// that took the queue first and set a new IdentifyTime has told the
	// host that time, and it stands. The call carries ctx's host values,
	// entered (hostcall.Enter), not its end: it runs after MatterClose
	// returned.
	hctx := hostcall.Enter(ctx)
	go func() {
		op <- struct{}{}
		defer func() { <-op }()
		if i.identifyTime.Load() != 0 || !i.awaitsStop.Swap(false) {
			return
		}
		stopIdentifying(hctx, h) // nothing to refuse: the countdown has ended
	}()
	return nil
}

// MatterStart implements [contract.Lifecycle]: Identify arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*Identify) MatterStart(context.Context) error { return nil }

// endRun closes the server for good and ends the countdown running, if
// one is, and returns once its goroutine has; first reports that this
// call closed the server. On a server already closed it does nothing. It is
// [Identify.Close]'s; [Identify.MatterClose] ends a run with the zero
// of IdentifyTime in the same step instead.
func (i *Identify) endRun() (first bool) {
	i.timerMu.Lock()
	if i.closed {
		i.timerMu.Unlock()
		return false
	}
	i.closed = true
	r := i.run
	i.run = nil
	if r != nil {
		close(r.stop)
	}
	i.timerMu.Unlock()
	if r != nil {
		<-r.exited
	}
	return true
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*Identify)(nil)
	_ contract.ClusterDataVersion = (*Identify)(nil)
	_ contract.Lifecycle          = (*Identify)(nil)

	_ contract.AttributeChangeNotifier = (*Identify)(nil)
)

// OnAttributeChange implements [contract.AttributeChangeNotifier]: the
// countdown reaching zero reports IdentifyTime, the one edge of the
// countdown matter.js reports — its steps are quiet unless they reach 0 or
// start from 0, and every other change of IdentifyTime reports at once
// (IdentifyServer.ts:46-57 at 2fc8945be). A controller's write and the Identify
// and TriggerEffect commands are reported by the bridge's write and invoke
// paths: the write by the attribute [Identify.MatterWrite] names, a command by
// the bridge's comparison of the cluster's values before and after it
// (bridge/receive_dispatch.go reportInvokeChanges).
//
// cb gets the context of the change, without its cancellation.
func (i *Identify) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return i.attributeChanges().OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (i *Identify) SettleChanges(ctx context.Context) { i.attributeChanges().SettleChanges(ctx) }

// attributeChanges is the change listeners, created on first use.
func (i *Identify) attributeChanges() *cluster.AttributeChanges {
	if c := i.changes.Load(); c != nil {
		return c
	}
	i.changes.CompareAndSwap(nil, &cluster.AttributeChanges{})
	return i.changes.Load()
}

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the current per-cluster monotonic counter bumped after every
// successful IdentifyTime write or Identify command dispatch.
// Mirrors matter.js Datasource.ts:1672-1673 at 2fc8945be, which advances a
// cluster's version when a commit changed its state.
func (i *Identify) MatterDataVersion() datatype.DataVersion { return i.dataVersion.Current() }

// MatterRead implements [contract.ClusterServer].
func (i *Identify) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case identifyAttrTime:
		return uint16(i.identifyTime.Load() & 0xFFFF), true // value capped at uint16 by every writer
	case identifyAttrType:
		return uint8(i.identifyType), true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return i.inst.ReadGlobal(attrID)
	}
	return nil, false
}

// writeChanged applies the write, changed when it moved IdentifyTime —
// the comparison, made where the value is stored, that advances the
// server's own version (matter.js Datasource.ts:1672-1673, :1695 at
// 2fc8945be: an equal value is no change).
func (i *Identify) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != identifyAttrTime {
		// IdentifyType is "R V": UNSUPPORTED_WRITE; any other id
		// UNSUPPORTED_ATTRIBUTE, as the definition judges them.
		_, err := i.inst.ValidateWrite(attrID, value, nil)
		return false, err
	}
	t, err := coerceUint16(value)
	if errors.Is(err, errIdentifyTimeType) {
		return false, wrongWrittenType("IdentifyTime", "uint16", value)
	}
	if err != nil {
		return false, fmt.Errorf("core: Identify.IdentifyTime: %w", err)
	}
	// Mirrors matter.js packages/node/src/behaviors/identify/
	// IdentifyServer.ts:66, :125-132 at 2fc8945be: the attribute and the
	// command reach one reactor (#identifyTimeChangedHandler).
	changed, err := i.setIdentifyTime(ctx, t)
	if err != nil {
		return false, err
	}
	i.maybeStartCountdown(ctx)
	// A changed IdentifyTime advances DataVersion so DataVersionFilter
	// evaluation detects the cluster changed.
	if changed {
		i.dataVersion.Bump()
	}
	return changed, nil
}

// MatterWrite handles direct writes to IdentifyTime per Matter
// §1.2.5: the attribute counts seconds (§1.2.5.1) and its access column makes
// it writable, so clients drive Identify either via the command or by setting
// the attribute directly, and the host's handler sees both: matter.js's
// #identifyTimeChangedHandler runs whichever wrote it (IdentifyServer.ts:65-66
// at 2fc8945be), so the write runs the handler as the Identify command does and
// a refusal refuses the write with its status.
//
// It names the written attribute when [Identify.writeChanged] reports a change.
func (i *Identify) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := i.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// setIdentifyTime is a request's change of IdentifyTime: the host's
// handler first, the stored value when it consents — one step for the
// countdown (op), which therefore sees the value before the request or
// after it and never the handler's call without its store. changed is
// whether the stored value moved. A request waits for the queue only as
// long as its context lets it: a host handler that does not return holds
// the queue, not every later request.
func (i *Identify) setIdentifyTime(ctx context.Context, t uint16) (changed bool, err error) {
	op := i.opQueue()
	select {
	case op <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-op }()
	if err := i.askGate(ctx); err != nil {
		return false, err
	}
	if h := i.hostHandler(); h != nil {
		if err := h.MatterIdentify(ctx, t); err != nil {
			return false, err
		}
	}
	// A start or a stop was told ([Identify.awaitsStop]).
	i.awaitsStop.Store(t != 0)
	return i.storeIdentifyTime(t), nil
}

// MatterInvoke dispatches Identify and TriggerEffect commands.
func (i *Identify) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	switch cmdID {
	case identifyCmdIdentify:
		// Identify command argument is a struct {IdentifyTime: uint16}
		// per Matter §1.2.6.1. The IM cluster-fields decoder may pass
		// either the decoded struct or a raw value depending on the
		// commissioner's encoding; coerceUint16 handles both and refuses
		// what the attribute write refuses, with the same status — an
		// absent payload (nil) is IdentifyTime 0.
		t, err := coerceUint16(fields)
		if err != nil {
			return nil, err
		}
		changed, err := i.setIdentifyTime(ctx, t)
		if err != nil {
			return nil, err
		}
		i.maybeStartCountdown(ctx)
		// DataVersion advances when IdentifyTime moved — one rule with
		// the attribute write.
		if changed {
			i.dataVersion.Bump()
		}
		// Success path returns nil (status-only response).
		return nil, nil
	case identifyCmdTriggerEffect:
		// Without a host handler TriggerEffect is a no-op for the
		// bridge — we don't actuate any indicator. Return success, as the
		// type's comment explains. A host handler gets the effect.
		return nil, i.triggerEffect(ctx, fields)
	}
	return nil, im.UnsupportedCommandf("core: Identify command 0x%02X not supported", cmdID)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's GeneratedCommands returns nil; Identify commands carry no
// response payload (the definition generates none).
//
// The description's Reportable returns the attributes that change over the
// subscription's lifetime. IdentifyTime ticks down once per second
// while a software-driven identify is in progress; clients subscribe
// to it to render the remaining-time indicator.
func (i *Identify) MatterDescribe() contract.ClusterDescription {
	d := i.inst.MatterDescribe()
	d.ID = identifyClusterID
	d.GeneratedCommands = nil
	d.Reportable = []datatype.AttributeID{identifyAttrTime}
	return d
}

// maybeStartCountdown starts a background goroutine that decrements
// IdentifyTime once per second per Matter §1.2.5.1, if one is not
// already running. Concurrent callers are serialised by timerMu so
// only one goroutine is ever active at a time; the goroutine returns
// when the countdown reaches zero or [Identify.Close] or
// [Identify.MatterClose] ends it. The stop at zero reaches the host under
// ctx's values ([identifyRun].ctx).
func (i *Identify) maybeStartCountdown(ctx context.Context) {
	i.timerMu.Lock()
	if i.closed || i.run != nil || i.identifyTime.Load() == 0 {
		i.timerMu.Unlock()
		return
	}
	r := &identifyRun{stop: make(chan struct{}), exited: make(chan struct{}), ctx: hostcall.Enter(ctx)}
	i.run = r
	i.timerMu.Unlock()

	go func() {
		defer close(r.exited)
		ticker := i.clock.Load().NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.stop:
				return
			case <-ticker.C():
				over, zero := i.tick(r)
				endHold(zero) // outside op: a listener may call the server
				if over {
					return
				}
			}
		}
	}()
}

// opQueue is the one-slot queue [Identify.op] describes, created on first
// use: sending takes the slot, receiving gives it back.
func (i *Identify) opQueue() chan struct{} {
	if q := i.op.Load(); q != nil {
		return *q
	}
	q := make(chan struct{}, 1)
	i.op.CompareAndSwap(nil, &q)
	return *i.op.Load()
}

// tick is one second of the countdown; over reports that the countdown
// ended, zero is the hold, its lock free, that tells this tick took
// IdentifyTime to zero, nil when it did not. The decrement and
// — at zero — the host's stop are one step for a request (op), so a new
// IdentifyTime arrives before the tick, which then counts it down, or
// after the stop.
//
// The tick runs on the goroutine [Identify.Close] and
// [Identify.MatterClose] wait for, so it does not wait for the host.
// Behind a request whose handler is in flight it waits for the slot only
// until the run's stop closes, and then leaves without
// having counted. And the stop at zero is called from a goroutine of its
// own, which keeps the slot until the host's handler returns — the order
// a request sees is the same — while the tick returns at once.
func (i *Identify) tick(r *identifyRun) (over bool, zero *cluster.Storing) {
	op := i.opQueue()
	select {
	case op <- struct{}{}:
	case <-r.stop:
		return true, nil
	}
	v := i.identifyTime.Load()
	if v == 0 {
		i.timerMu.Lock()
		if i.run == r {
			i.run = nil
		}
		i.timerMu.Unlock()
		<-op
		return true, nil
	}
	// The decrement belongs to the run: one ended by Close or
	// MatterClose while this tick waited for the slot counts no more —
	// MatterClose has set the value it leaves.
	i.timerMu.Lock()
	if i.run != r {
		i.timerMu.Unlock()
		<-op
		return true, nil
	}
	i.identifyTime.Store(v - 1)
	if v != 1 {
		i.timerMu.Unlock()
		<-op
		return false, nil
	}
	// The countdown reached zero: the edge advances the DataVersion and
	// is told by the caller, from the last second to 0, and the host is told to stop, as
	// matter.js's tick drives the reactor to #stopIdentifying
	// (IdentifyServer.ts:111-116, :125-132, :140-143 at 2fc8945be); 0 is the
	// contract's "stops".
	i.dataVersion.Bump()
	zero = i.attributeChanges().Locked(&i.timerMu)
	zero.NotifyValues(r.ctx, contract.OriginUnknown, []contract.AttributeValue{{ID: identifyAttrTime, New: uint16(0), Old: uint16(1), HasOld: true}})
	i.timerMu.Unlock()
	i.awaitsStop.Store(false)
	h := i.hostHandler()
	if h == nil {
		<-op
		return false, zero
	}
	// Not part of the run: Close does not wait for the host. The
	// goroutine ends when the host's handler returns.
	go func() {
		defer func() { <-op }()
		stopIdentifying(r.ctx, h) // nothing to refuse: the countdown ended
	}()
	return false, zero
}

// triggerEffect is the TriggerEffect command. While the server identifies
// (IdentifyTime above 0) an effect works on the countdown, as in the CHIP
// SDK. FinishEffect sets IdentifyTime to 1, so the countdown ends at its
// next step, and StopEffect sets it to 0 — neither reaches the host as an
// effect; FinishEffect calls the host not at all, StopEffect tells it to
// stop (MatterIdentify with 0). Any other effect tells the host to stop,
// hands it the effect and then sets IdentifyTime to 0. While the server
// does not identify, every effect is handed to the host. Mirrors matter.js
// packages/node/src/behaviors/identify/IdentifyServer.ts:triggerEffect
// (:157-180 at 2fc8945be); its #stopIdentifying (:111-116) is the host's
// MatterIdentify with 0 here, its effectTriggered (:179) the host's
// MatterTriggerEffect.
//
// The decision and the change of IdentifyTime are one step for the
// countdown (op): the command holds the queue from its read of
// IdentifyTime to the stored value, the host's calls included, as
// matter.js runs the command under the behaviour's lock. A host's error
// refuses the command and leaves IdentifyTime and the countdown as they
// were — matter.js's rolled-back transaction ("keeps counting down when
// the transaction of an effect rolls back"); a stop the host was already
// told of stands, as matter.js's emitted stopIdentifying does. The change
// of IdentifyTime is reported by the bridge's invoke path, which compares
// the cluster's values before and after the command
// (bridge/receive_dispatch.go reportInvokeChanges), as matter.js reports
// every change of IdentifyTime that is not a countdown step at once
// (IdentifyServer.ts:46-57 at 2fc8945be).
func (i *Identify) triggerEffect(ctx context.Context, fields any) error {
	effect, variant := triggerEffectOf(identifydef.EffectVariantEnumDef(i.profile), fields)
	op := i.opQueue()
	select {
	case op <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-op }()
	if err := i.askGate(ctx); err != nil {
		return err
	}
	h := i.hostHandler()
	if i.identifyTime.Load() == 0 {
		if h == nil {
			return nil
		}
		return h.MatterTriggerEffect(ctx, effect, variant)
	}
	next := uint16(0)
	switch identifydef.EffectIdentifierEnum(effect) {
	case identifydef.EffectIdentifierFinishEffect:
		next = 1
	case identifydef.EffectIdentifierStopEffect:
		// Told, whatever the host returns: a stop the host was told of
		// stands, as matter.js's emitted stopIdentifying does.
		i.awaitsStop.Store(false)
		if h != nil {
			if err := h.MatterIdentify(ctx, 0); err != nil {
				return err
			}
		}
	default:
		i.awaitsStop.Store(false)
		if h != nil {
			if err := h.MatterIdentify(ctx, 0); err != nil {
				return err
			}
			if err := h.MatterTriggerEffect(ctx, effect, variant); err != nil {
				return err
			}
		}
	}
	if i.storeIdentifyTime(next) {
		i.dataVersion.Bump()
	}
	return nil
}

// storeIdentifyTime stores t, under timerMu — one step with a quiesce's
// end of the run and its zero, which the store therefore precedes or
// follows whole — and reports whether the stored value moved. The caller
// holds the queue (op).
func (i *Identify) storeIdentifyTime(t uint16) (changed bool) {
	i.timerMu.Lock()
	defer i.timerMu.Unlock()
	return i.identifyTime.Swap(uint32(t)) != uint32(t)
}

// triggerEffectOf reads TriggerEffect's EffectIdentifier and EffectVariant
// from the generated request the bridge decodes, or from the tag-keyed map
// of the generic path (tags 0 and 1); 0 for what it cannot read. Neither
// field is validated against its enum (the relaxation table,
// script/clustergen/relaxed.go): an EffectIdentifier the enum does not
// define is handed over as received, an EffectVariant it does not define
// becomes Default. Mirrors matter.js
// packages/node/src/behaviors/identify/IdentifyServer.ts:157-180
// (triggerEffect) and :212-216 (validate = false) at 2fc8945be. variants is
// EffectVariantEnum in the server's version.
func triggerEffectOf(variants *spec.Enum, v any) (effect, variant uint8) {
	switch x := v.(type) {
	case identifydef.TriggerEffectRequest:
		effect, variant = uint8(x.EffectIdentifier), uint8(x.EffectVariant)
	case *identifydef.TriggerEffectRequest:
		if x != nil {
			effect, variant = uint8(x.EffectIdentifier), uint8(x.EffectVariant)
		}
	case map[uint8]any:
		e, _ := coerceUint16(x[0])
		w, _ := coerceUint16(x[1])
		effect, variant = uint8(e), uint8(w) //nolint:gosec // 8-bit enums
	}
	if !slices.ContainsFunc(variants.Values, func(d spec.EnumValue) bool { return d.Value == uint64(variant) }) {
		variant = uint8(identifydef.EffectVariantDefault)
	}
	return effect, variant
}

// identifyFieldIdentifyTime is the Identify command's IdentifyTime
// context tag (identify.element.ts, Identify command field id 0x0).
const identifyFieldIdentifyTime uint8 = 0

// coerceUint16 best-effort reads a uint16 out of TLV-decoded values.
// The bridge decodes a real Identify into the generated IdentifyRequest
// (a missing or out-of-range IdentifyTime is answered INVALID_COMMAND /
// CONSTRAINT_ERROR there, as matter.js's request schema answers it); the
// tag-keyed map of the generic salvage path (cluster/wire
// DecodeGenericTagMap) with IdentifyTime under tag 0 and a bare uint64 /
// uint32 / uint16 are what a host that decoded the payload itself hands
// over. nil is 0, the spec's "clear identify"; a value out of range is refused
// with ConstraintError, one of another type with [errIdentifyTimeType].
func coerceUint16(v any) (uint16, error) {
	switch x := v.(type) {
	case identifydef.IdentifyRequest:
		return x.IdentifyTime, nil
	case *identifydef.IdentifyRequest:
		if x == nil {
			return 0, nil
		}
		return x.IdentifyTime, nil
	case map[uint8]any:
		raw, ok := x[identifyFieldIdentifyTime]
		if !ok {
			return 0, errors.New("core: missing the IdentifyTime field")
		}
		return coerceUint16(raw)
	case uint16:
		return x, nil
	case uint32:
		return boundUint16(uint64(x))
	case uint64:
		return boundUint16(x)
	case int:
		if x < 0 {
			return 0, spec.Errorf(contract.StatusConstraintError, "core: IdentifyTime %d is below 0", x)
		}
		return boundUint16(uint64(x))
	case int64:
		if x < 0 {
			return 0, spec.Errorf(contract.StatusConstraintError, "core: IdentifyTime %d is below 0", x)
		}
		return boundUint16(uint64(x))
	case nil:
		return 0, nil
	}
	return 0, fmt.Errorf("%w: %T", errIdentifyTimeType, v)
}

// errIdentifyTimeType is [coerceUint16]'s refusal of a value of another type, a
// datatype mismatch: InvalidAction for the command, as matter.js's
// ValidationDatatypeMismatchError answers it
// (packages/types/src/common/ValidationError.ts:35-38 at 2fc8945be); a write of
// the attribute answers [wrongWrittenType].
var errIdentifyTimeType error = spec.Errorf(contract.StatusInvalidAction, "core: unsupported IdentifyTime type")

// boundUint16 refuses a value above the uint16 range with ConstraintError
// instead of masking it into a different, valid IdentifyTime. Mirrors
// matter.js packages/types/src/tlv/TlvNumber.ts:151-155 at 2fc8945be
// (ValidationOutOfBoundsError, a ValidationError = ConstraintError).
func boundUint16(x uint64) (uint16, error) {
	if x > math.MaxUint16 {
		return 0, spec.Errorf(contract.StatusConstraintError, "core: IdentifyTime %d exceeds 65535", x)
	}
	return uint16(x), nil
}

// stopIdentifying tells the host's handler that no identification runs, on a
// goroutine of the server's own: its answer refuses nothing, and a panic of
// it is logged there.
func stopIdentifying(ctx context.Context, h contract.IdentifyHandler) {
	observe.Contain(nil, "matter.identify.panic", "stop", func() { _ = h.MatterIdentify(ctx, 0) }) //nolint:errcheck // nothing to refuse
}
