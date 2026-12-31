// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package sensing

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/occupancy-sensor-server/OccupancySensingCluster.cpp: the hold timer.

// OccupancyConfig carries the construction parameters of an [Occupancy].
// HoldTime and HoldTimeLimits are the values the host persisted or fixed
// (the declaration's Initial).
type OccupancyConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap: at least one detector type (OTHER, PIR,
	// US, PHY, AIR, RAD, RFS, VIS: "O.a+"), and OccupancyEvent (OCCEVENT)
	// for the OccupancyChanged event.
	Features occdef.Feature
	// Attributes are the optional attributes served: HoldTime — which
	// brings HoldTimeLimits and the hold timer — and the deprecated delay
	// attributes the definition gates on it.
	Attributes []datatype.AttributeID
	// Events are the optional events served beyond the selection's.
	Events []datatype.EventID
	// HoldTimeLimits is fixed; nil is chip's empty limits, sanitised as
	// chip's SetHoldTimeLimits does to {1, 10, 1}.
	HoldTimeLimits *occdef.HoldTimeLimitsStruct
	// HoldTime is the value the host persisted; nil starts at
	// HoldTimeLimits.HoldTimeDefault. A value outside the limits refuses
	// construction with CONSTRAINT_ERROR, as matter.js validates the
	// configured state at initialization
	// (packages/node/test/node/DotQualifiedConstraintTest.ts:189 at
	// 2fc8945be); chip clamps it (OccupancySensingCluster.cpp:100).
	HoldTime *uint16
	// Clock is the device's clock: the hold timer; nil is the system
	// clock.
	Clock clock.Clock
	// Source, optional, is the reading Occupancy follows: the host's
	// classified data point ([contract.MeasurementOccupancy]) in place of
	// the host's own Set. See [Occupancy] for when it is read.
	Source contract.BoolMeasurementSource
}

// Occupancy implements [contract.ClusterServer] for OccupancySensing: the
// generated server ([specserver.Server]) with matter.js's OccupancySensingServer
// behaviour and, ahead of matter.js, chip's hold timer.
//
//   - The sensor type and its bitmap follow the detector features when
//     the host leaves them unset (matter.js
//     packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:27-65
//     at 2fc8945be; [OccupancySensorTypeFor]).
//   - With OccupancyEvent (OCCEVENT) every change of Occupancy emits
//     OccupancyChanged with the new bitmap, whoever made it — the host's
//     Set or the hold timer (OccupancySensingServer.ts:67-74, :88-90:
//     reactTo occupancy$Changed). Without the feature no event is
//     emitted: chip forces OCCEVENT on and always emits
//     (connectedhomeip src/app/clusters/occupancy-sensor-server/OccupancySensingCluster.h:51-56,
//     OccupancySensingCluster.cpp:315-320 at 043d5633); matter.js decides.
//   - With HoldTime served, the hold timer is chip's
//     (OccupancySensingCluster.cpp:206-302 at 043d5633). matter.js has no
//     timer: it only clears the HoldTime dependents when HoldTime is unset
//     (OccupancySensingServer.ts:76-85, :93-104) — the Ahead-of-matter.js
//     register in notes/parity/by_design.md lists it. A host's occupied
//     sets Occupancy and cancels the timer; its unoccupied starts the timer
//     on the clock's monotonic reading, and Occupancy clears when HoldTime
//     elapses (SetOccupancy :277-297, TimerFired :299-302). A HoldTime
//     outside HoldTimeLimits is refused with CONSTRAINT_ERROR, and a new
//     HoldTime re-arms a running timer for the time that remains, or
//     clears Occupancy at once when that has already elapsed (SetHoldTime
//     :206-275). The deprecated *OccupiedToUnoccupiedDelay attributes,
//     when served, read and write HoldTime (:151-155, :170-181).
//
// Persistence: chip persists HoldTime (OccupancySensingCluster.cpp:111-123,
// :265-272). As for [AmbientContext], the host persists it here: a change is
// reported through the server's change notification (the typed OnChanged),
// and [OccupancyConfig].HoldTime restores it.
//
// With an [OccupancyConfig].Source the server is the one the measurement
// class Occupancy materialises: Occupancy starts at the source's reading
// (occupied when it reads true, unoccupied while it observes none), and
// while the bridge serves the server (from MatterStart to MatterClose)
// every notification of a source that is a [contract.ChangeNotifier]
// stores the source's reading as the host's Set does, through the hold
// timer when HoldTime is served. OccupancyChanged follows the attribute,
// as without a source. The description marks the server as one the
// endpoint keeps ([contract.ClusterDescription].KeepInstance), so the
// value held survives every materialisation.
type Occupancy struct {
	*specserver.Elements
	specserver.SelfHeld

	srv   *specserver.Server
	clock clock.Clock
	event bool // OCCEVENT
	feed  sourceFeed

	// mu guards endpoint, hold, limits, holdTime, timer, started, gen,
	// pending, publishing and closed.
	//
	// Every decision about Occupancy and HoldTime is taken under mu and
	// queues its store in pending: the hold timer's check that it is
	// still current and its unoccupied, a host report's stop of the timer
	// and its value, setHoldTime's new hold time and its clear of an
	// elapsed hold. The stores are made outside mu, one goroutine at a
	// time, in the order decided ([Occupancy.publish]): a host's occupied
	// report decided after the timer's check is stored after the timer's
	// unoccupied, and a controller's HoldTime write and the host's Set
	// leave the attribute at the hold time the timer uses. No lock is held
	// across a store, whose change notification reaches the host: a
	// listener that sets this server again returns.
	mu         sync.Mutex
	endpoint   datatype.EndpointNumber
	hold       bool      // HoldTime served: chip's IsHoldTimeEnabled
	limits     [3]uint16 // min, max, default
	holdTime   uint16
	timer      clock.Timer
	started    time.Duration // the monotonic reading the timer started at
	gen        uint64
	pending    []occStore // decided under mu, not yet stored, in order
	publishing bool       // a goroutine is making the pending stores
	closed     bool       // MatterClose ran and no MatterStart since
}

// occStore is one store a decision queued: values stored from origin, or
// the deprecated delay attributes reported changed, as a part of the host
// set tx collects (nil outside one) — whichever
// goroutine makes the store.
type occStore struct {
	ctx     context.Context // the decision's; a tx's store tells under the tx's
	tx      *specserver.Tx
	origin  contract.Origin
	values  map[datatype.AttributeID]any
	changed []datatype.AttributeID
}

// errHoldTimeQueued tells MatterWrite that the Sink queued the HoldTime
// store itself, in decision order, so the generated server does not
// store the write a second time, out of that order.
var errHoldTimeQueued = errors.New("sensing: OccupancySensing: HoldTime store queued")

// errHoldTimeKept tells MatterWrite that the written HoldTime is the one
// held: a successful write that changed nothing, nothing to store.
var errHoldTimeKept = errors.New("sensing: OccupancySensing: HoldTime unchanged")

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Occupancy)(nil)
	_ contract.Lifecycle               = (*Occupancy)(nil)
	_ contract.ClusterDataVersion      = (*Occupancy)(nil)
	_ contract.AttributeChangeNotifier = (*Occupancy)(nil)
	_ contract.EventReceiver           = (*Occupancy)(nil)
	_ specserver.AttributeSetter       = (*Occupancy)(nil)
	_ specserver.EventEmitting         = (*Occupancy)(nil)
)

// holdTimeAliases are the deprecated attributes chip reads and writes as
// HoldTime (OccupancySensingCluster.cpp:151-155, :170-173).
var holdTimeAliases = []datatype.AttributeID{
	occdef.AttrPirOccupiedToUnoccupiedDelay,
	occdef.AttrUltrasonicOccupiedToUnoccupiedDelay,
	occdef.AttrPhysicalContactOccupiedToUnoccupiedDelay,
}

// OccupancySensorTypeFor is matter.js's sync of OccupancySensorTypeBitmap
// and OccupancySensorType from the detector features
// (packages/node/src/behaviors/occupancy-sensing/OccupancySensingServer.ts:34-55
// at 2fc8945be): the bitmap from PIR, Ultrasonic and PhysicalContact, the
// type PirAndUltrasonic, Pir, else PhysicalContact. ok is false when none
// of the three is selected; typed is false when the bitmap leaves the type
// unset (Ultrasonic alone), as there.
func OccupancySensorTypeFor(features occdef.Feature) (kind occdef.OccupancySensorTypeEnum, bitmap occdef.OccupancySensorTypeBitmap, typed, ok bool) {
	if features&occdef.FeaturePassiveInfrared != 0 {
		bitmap |= occdef.OccupancySensorTypeBitmapPir
	}
	if features&occdef.FeatureUltrasonic != 0 {
		bitmap |= occdef.OccupancySensorTypeBitmapUltrasonic
	}
	if features&occdef.FeaturePhysicalContact != 0 {
		bitmap |= occdef.OccupancySensorTypeBitmapPhysicalContact
	}
	if bitmap == 0 {
		return 0, 0, false, false
	}
	switch {
	case bitmap&occdef.OccupancySensorTypeBitmapPir != 0 && bitmap&occdef.OccupancySensorTypeBitmapUltrasonic != 0:
		return occdef.OccupancySensorTypeEnumPirAndUltrasonic, bitmap, true, true
	case bitmap&occdef.OccupancySensorTypeBitmapPir != 0:
		return occdef.OccupancySensorTypeEnumPir, bitmap, true, true
	case bitmap&occdef.OccupancySensorTypeBitmapPhysicalContact != 0:
		return occdef.OccupancySensorTypeEnumPhysicalContact, bitmap, true, true
	}
	return 0, bitmap, false, true
}

// NewOccupancy builds an OccupancySensing server, unoccupied. Mirrors
// chip OccupancySensingCluster.cpp:95-101 (the constructor: the limits
// sanitised; a configured HoldTime is held to them, not clamped, as
// matter.js validates it) and matter.js
// OccupancySensingServer.ts:22-86 (initialize).
func NewOccupancy(cfg OccupancyConfig) (*Occupancy, error) {
	if err := versiondef.Check(cfg.Version, "sensing.OccupancyConfig"); err != nil {
		return nil, err
	}
	opts := specserver.Selection{Features: uint32(cfg.Features), Attributes: slices.Clone(cfg.Attributes), Events: slices.Clone(cfg.Events)}
	if slices.Contains(opts.Attributes, occdef.AttrHoldTime) && !slices.Contains(opts.Attributes, occdef.AttrHoldTimeLimits) {
		// HoldTimeLimits' conformance is "HoldTime".
		opts.Attributes = append(opts.Attributes, occdef.AttrHoldTimeLimits)
	}
	o := &Occupancy{clock: clock.Or(cfg.Clock), event: cfg.Features&occdef.FeatureOccupancyEvent != 0}
	srv, err := specserver.New(occdef.Definition(cfg.Version), opts, specserver.Config{
		Source: occSource{o}, Sink: occSink{o},
	})
	if err != nil {
		return nil, fmt.Errorf("sensing: OccupancySensing: %w", err)
	}
	o.srv, o.Elements, o.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	o.hold = srv.Serves(occdef.AttrHoldTime)

	// A type the features leave unset starts at the enum's
	// SelectDefaultValue, Pir (0), as the kit's generated default does
	// (device fillSelectDefaults).
	kind, bitmap, _, _ := OccupancySensorTypeFor(cfg.Features)
	var occupancy occdef.OccupancyBitmap
	if cfg.Source != nil {
		// no request: the assembly-time read of the initial value.
		if occupiedOf(context.Background(), cfg.Source) {
			occupancy = occdef.OccupancyOccupied
		}
		o.feed = sourceFeed{src: cfg.Source, store: func(ctx context.Context) {
			o.setOccupancyUnless(ctx, nil, occupiedOf(ctx, cfg.Source), true)
		}}
	}
	initial := map[datatype.AttributeID]any{
		occdef.AttrOccupancy:                 occupancy,
		occdef.AttrOccupancySensorType:       kind,
		occdef.AttrOccupancySensorTypeBitmap: bitmap,
	}
	if o.hold {
		var limits occdef.HoldTimeLimitsStruct
		if cfg.HoldTimeLimits != nil {
			limits = *cfg.HoldTimeLimits
		}
		o.limits = sanitizeOccupancyLimits(limits)
		o.holdTime = o.limits[2]
		if cfg.HoldTime != nil {
			if h := *cfg.HoldTime; h < o.limits[0] || h > o.limits[1] {
				return nil, spec.Errorf(contract.StatusConstraintError, "sensing: OccupancySensing: HoldTime %d outside %s (%d to %d)",
					h, occdef.Definition(cfg.Version).Attribute(occdef.AttrHoldTime).Constraint.Text, o.limits[0], o.limits[1])
			}
			o.holdTime = *cfg.HoldTime
		}
		initial[occdef.AttrHoldTimeLimits] = o.limitsValue()
		initial[occdef.AttrHoldTime] = o.holdTime
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(initial)); err != nil {
		return nil, fmt.Errorf("sensing: OccupancySensing: %w", err)
	}
	if o.event {
		// OccupancySensingServer.ts:68-69: reactTo(occupancy$Changed).
		srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
			if slices.Contains(c.Attributes, occdef.AttrOccupancy) {
				o.emitOccupancyChanged(ctx)
			}
		})
	}
	return o, nil
}

// sanitizeOccupancyLimits is chip's SetHoldTimeLimits sanitising
// (OccupancySensingCluster.cpp:333-351): min at least 1, max at least
// max(10, min), default clamped into them.
func sanitizeOccupancyLimits(l occdef.HoldTimeLimitsStruct) [3]uint16 {
	lo := max(1, l.HoldTimeMin)
	hi := max(10, lo, l.HoldTimeMax)
	return [3]uint16{lo, hi, min(max(l.HoldTimeDefault, lo), hi)}
}

func (o *Occupancy) limitsValue() occdef.HoldTimeLimitsStruct {
	return occdef.HoldTimeLimitsStruct{HoldTimeMin: o.limits[0], HoldTimeMax: o.limits[1], HoldTimeDefault: o.limits[2]}
}

// emitOccupancyChanged is #emitOccupancyChanged
// (OccupancySensingServer.ts:88-90): the event carries the new bitmap and
// is emitted under the change's context.
func (o *Occupancy) emitOccupancyChanged(ctx context.Context) {
	v, _ := o.srv.Value(occdef.AttrOccupancy)
	bitmap, _ := convertTo[occdef.OccupancyBitmap](v)
	_ = o.srv.EmitEvent(ctx, occdef.EventOccupancyChanged, occdef.OccupancyChangedEvent{Occupancy: bitmap})
}

// occSource answers the deprecated delay attributes with HoldTime
// (OccupancySensingCluster.cpp:151-155).
type occSource struct{ o *Occupancy }

// MatterAttribute implements [specserver.Source].
func (s occSource) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	if !slices.Contains(holdTimeAliases, attrID) {
		return nil, false
	}
	s.o.mu.Lock()
	defer s.o.mu.Unlock()
	return s.o.holdTime, true
}

// occSink carries out a controller's write of HoldTime after the
// definition's checks; the generated server stores it and reports it.
type occSink struct{ o *Occupancy }

// MatterWriteAttribute implements [specserver.Sink]: the hold time is changed
// and its store queued with the decision, so the write answers
// errHoldTimeQueued for the generated server not to store it again, or
// errHoldTimeKept when it is the hold time held.
func (k occSink) MatterWriteAttribute(ctx context.Context, attrID datatype.AttributeID, value any) error {
	if attrID != occdef.AttrHoldTime {
		return nil
	}
	h, _ := value.(uint16)
	changed, err := k.o.setHoldTime(ctx, nil, h, contract.OriginControllerWrite)
	switch {
	case err != nil:
		return err
	case !changed:
		return errHoldTimeKept
	}
	return errHoldTimeQueued
}

// setHoldTime is chip's SetHoldTime (OccupancySensingCluster.cpp:206-275):
// the limits, the aliases' change report, a running timer re-armed for
// what remains of the new hold time — or Occupancy cleared at once when
// that has elapsed — and the store of HoldTime from origin, queued in that
// order and made before it returns unless another goroutine is making
// them ([Occupancy.publish]). changed is false for the hold time held.
// The stores, and a re-armed timer's expiry, run under ctx.
func (o *Occupancy) setHoldTime(ctx context.Context, tx *specserver.Tx, h uint16, origin contract.Origin) (changed bool, err error) {
	o.mu.Lock()
	if !o.hold {
		o.mu.Unlock()
		return false, spec.Errorf(contract.StatusUnsupportedAttribute, "OccupancySensing: HoldTime is not served")
	}
	if h < o.limits[0] || h > o.limits[1] {
		o.mu.Unlock()
		return false, spec.Errorf(contract.StatusConstraintError, "OccupancySensing: HoldTime %d outside %d..%d", h, o.limits[0], o.limits[1])
	}
	if h == o.holdTime { // the same value is a successful no-op
		o.mu.Unlock()
		return false, nil
	}
	o.holdTime = h
	elapsedAll := false
	if o.timer != nil {
		elapsed := clock.MonotonicOf(o.clock) - o.started
		hold := time.Duration(h) * time.Second
		if elapsed >= hold {
			o.stopLocked()
			elapsedAll = true
		} else {
			o.armLocked(ctx, hold-elapsed)
		}
	}
	var aliases []datatype.AttributeID
	for _, id := range holdTimeAliases {
		if o.Serves(id) {
			aliases = append(aliases, id)
		}
	}
	if len(aliases) > 0 {
		o.pending = append(o.pending, occStore{ctx: ctx, tx: tx, changed: aliases})
	}
	if elapsedAll {
		o.queueOccupancyLocked(ctx, tx, false)
	}
	o.pending = append(o.pending, occStore{ctx: ctx, tx: tx, origin: origin, values: map[datatype.AttributeID]any{occdef.AttrHoldTime: h}})
	o.mu.Unlock()
	o.publish()
	return true, nil
}

// armLocked (re)starts the hold timer to fire after d; the timer started
// reading stays as it is (chip keeps mTimerStartedTimestamp on a re-arm,
// OccupancySensingCluster.cpp:253-256). The expiry runs under ctx entered
// (hostcall.Enter): the arming change's host values, none of its
// request's.
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, entered
func (o *Occupancy) armLocked(ctx context.Context, d time.Duration) {
	o.gen++
	if o.timer != nil {
		o.timer.Stop()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gen, armed := o.gen, hostcall.Enter(ctx)
	o.timer = o.clock.AfterFunc(d, observe.Contained(nil, "matter.sensing.panic", "occupancy_hold", func() { o.timerFired(armed, gen) }))
}

func (o *Occupancy) stopLocked() {
	o.gen++
	if o.timer != nil {
		o.timer.Stop()
		o.timer = nil
	}
}

// timerFired is chip's TimerFired (OccupancySensingCluster.cpp:299-302).
func (o *Occupancy) timerFired(ctx context.Context, gen uint64) {
	o.mu.Lock()
	if gen != o.gen {
		o.mu.Unlock()
		return
	}
	o.timer = nil
	o.queueOccupancyLocked(ctx, nil, false)
	o.mu.Unlock()
	o.publish()
}

// setOccupancy is chip's SetOccupancy (OccupancySensingCluster.cpp:277-297):
// with the hold timer, occupied cancels it and sets Occupancy, unoccupied
// starts it from now and leaves Occupancy as it is until it fires.
func (o *Occupancy) setOccupancy(ctx context.Context, tx *specserver.Tx, occupied bool) {
	o.setOccupancyUnless(ctx, tx, occupied, false)
}

// setOccupancyUnless is setOccupancy, which does nothing when ifOpen is set
// and the server is closed: the source's reading a store that began
// before MatterClose carries arms no hold timer after it.
func (o *Occupancy) setOccupancyUnless(ctx context.Context, tx *specserver.Tx, occupied, ifOpen bool) {
	o.mu.Lock()
	if ifOpen && o.closed {
		o.mu.Unlock()
		return
	}
	if o.hold {
		if occupied {
			o.stopLocked()
		} else {
			o.started = clock.MonotonicOf(o.clock)
			o.armLocked(ctx, time.Duration(o.holdTime)*time.Second)
			o.mu.Unlock()
			return
		}
	}
	o.queueOccupancyLocked(ctx, tx, occupied)
	o.mu.Unlock()
	o.publish()
}

// queueOccupancyLocked queues chip's DoSetOccupancy
// (OccupancySensingCluster.cpp:304-321): the store reports a change and
// the OCCEVENT reaction emits the event; an equal value changes nothing.
func (o *Occupancy) queueOccupancyLocked(ctx context.Context, tx *specserver.Tx, occupied bool) {
	var bitmap occdef.OccupancyBitmap
	if occupied {
		bitmap = occdef.OccupancyOccupied
	}
	o.pending = append(o.pending, occStore{ctx: ctx, tx: tx, origin: contract.OriginHostSet, values: map[datatype.AttributeID]any{occdef.AttrOccupancy: bitmap}})
}

// publish makes the queued stores in the order they were decided, outside mu,
// so their change notification may set this server again. publishing marks
// the goroutine that does it; a set that finds the mark only queues its
// store, one made from within a notification included. A caller nobody races
// stores before it returns.
func (o *Occupancy) publish() {
	o.mu.Lock()
	if o.publishing {
		o.mu.Unlock()
		return
	}
	o.publishing = true
	locked := true
	defer func() { // a panic below leaves the next caller to publish
		if !locked {
			o.mu.Lock()
		}
		o.publishing = false
		o.mu.Unlock()
	}()
	for len(o.pending) > 0 {
		next := o.pending[0]
		o.pending[0] = occStore{}
		o.pending = o.pending[1:]
		locked = false
		o.mu.Unlock()
		if next.values != nil {
			_ = setIn(next.ctx, o.srv, next.tx, next.origin, attrs(next.values))
		} else {
			_ = markIn(next.ctx, o.srv, next.tx, next.changed...)
		}
		o.mu.Lock()
		locked = true
	}
}

// SetAttributes implements [specserver.AttributeSetter], the typed Set: the
// values are checked and stored as the generated server stores them, all
// or nothing, except that Occupancy goes through the hold timer when
// HoldTime is served (chip SetOccupancy) and HoldTime through its limits
// and the running timer (chip SetHoldTime); a deprecated delay attribute
// sets HoldTime.
//
// Occupancy and HoldTime are stored in the order they were decided, with
// no lock held across the store, so a change listener may set the server
// again. A set that finds another goroutine storing — the listener's own
// among them — leaves its store to that goroutine and returns before it
// is made.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (o *Occupancy) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	rest := maps.Clone(values)
	var occ *bool
	if v, ok := rest[occdef.AttrOccupancy]; ok {
		delete(rest, occdef.AttrOccupancy)
		if _, err := o.srv.CheckSet(occdef.AttrOccupancy, v, nil); err != nil {
			return err
		}
		bitmap, _ := convertTo[occdef.OccupancyBitmap](v)
		occupied := bitmap&occdef.OccupancyOccupied != 0
		occ = &occupied
	}
	var hold *uint16
	for _, id := range append([]datatype.AttributeID{occdef.AttrHoldTime}, holdTimeAliases...) {
		v, ok := rest[id]
		if !ok {
			continue
		}
		delete(rest, id)
		if !o.Serves(id) {
			return fmt.Errorf("%w: OccupancySensing 0x%04X", specserver.ErrNotServed, id)
		}
		h, ok := convertTo[uint16](v)
		if !ok {
			return fmt.Errorf("%w: OccupancySensing 0x%04X: %T", specserver.ErrInvalidValue, id, v)
		}
		if err := o.checkHoldTime(h); err != nil {
			return fmt.Errorf("%w: %w", specserver.ErrInvalidValue, err)
		}
		hold = &h
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it.
	tx := o.srv.Begin(ctx)
	defer tx.Commit()
	if len(rest) > 0 {
		if err := setIn(ctx, o.srv, tx, contract.OriginHostSet, attrs(rest)); err != nil {
			return err
		}
	}
	if hold != nil {
		if _, err := o.setHoldTime(ctx, tx, *hold, contract.OriginHostSet); err != nil {
			return fmt.Errorf("%w: %w", specserver.ErrInvalidValue, err)
		}
	}
	if occ != nil {
		o.setOccupancy(ctx, tx, *occ)
	}
	return nil
}

// convertTo is v in T's form (spec.Convert); false when T cannot hold it.
func convertTo[T any](v any) (T, bool) {
	var zero T
	c, ok := spec.Convert(v, reflect.TypeFor[T]())
	if !ok || !c.IsValid() {
		return zero, false
	}
	t, ok := c.Interface().(T)
	return t, ok
}

// checkHoldTime is SetHoldTime's limit check (OccupancySensingCluster.cpp:209-210).
func (o *Occupancy) checkHoldTime(h uint16) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if h < o.limits[0] || h > o.limits[1] {
		return spec.Errorf(contract.StatusConstraintError, "OccupancySensing: HoldTime %d outside %d..%d", h, o.limits[0], o.limits[1])
	}
	return nil
}

// HoldTime returns the hold time in seconds; zero when HoldTime is not
// served.
func (o *Occupancy) HoldTime() uint16 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.holdTime
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (o *Occupancy) MatterDataVersion() datatype.DataVersion { return o.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (o *Occupancy) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return o.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (o *Occupancy) SettleChanges(ctx context.Context) { o.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (o *Occupancy) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return o.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a controller's write: HoldTime, or a deprecated
// delay attribute as HoldTime (OccupancySensingCluster.cpp:170-181).
//
// It names the written attribute when HoldTime moved — decided
// with the hold time under the server's lock (chip's same-value no-op,
// OccupancySensingCluster.cpp:212-215) — or the generated server's store
// changed the value.
func (o *Occupancy) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	written := attrID
	if slices.Contains(holdTimeAliases, attrID) && o.Serves(attrID) {
		attrID = occdef.AttrHoldTime
	}
	// The Sink queues the HoldTime store with its decision
	// (errHoldTimeQueued) or keeps the hold time held (errHoldTimeKept);
	// the generated server's checks run before it.
	changed, err := o.srv.MatterWrite(ctx, attrID, value)
	switch {
	case errors.Is(err, errHoldTimeQueued):
		changed, err = []datatype.AttributeID{attrID}, nil
	case errors.Is(err, errHoldTimeKept):
		return nil, nil
	}
	if err != nil || len(changed) == 0 || written == attrID {
		return changed, err
	}
	// A write of a deprecated delay attribute moves HoldTime and the
	// attribute written, which reads HoldTime.
	return append(changed, written), nil
}

// MatterInvoke answers every command: the cluster has none.
func (o *Occupancy) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &o.SelfHeld, cmdID, fields)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (o *Occupancy) SetMatterEventEmitter(emitter contract.EventEmitter) {
	o.srv.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (o *Occupancy) SetEndpoint(endpoint datatype.EndpointNumber) {
	o.mu.Lock()
	o.endpoint = endpoint
	o.mu.Unlock()
	o.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// Close stops the hold timer; it is [Occupancy.MatterClose].
func (o *Occupancy) Close() { _ = o.MatterClose(context.Background()) }

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops, and it cancels the hold
// timer, so Occupancy does not change after the bridge let the server go.
// Mirrors connectedhomeip
// src/app/clusters/occupancy-sensor-server/OccupancySensingCluster.cpp:127-134
// at 043d5633 (Shutdown: CancelTimer).
func (o *Occupancy) MatterClose(ctx context.Context) error {
	o.feed.stop()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	o.stopLocked()
	return nil
}

// MatterStart implements [contract.Lifecycle]: Occupancy arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
// With a source it stores the source's reading and follows the source's
// notifications until MatterClose. Idempotent: the bridge starts the
// servers it serves at every reassembly. The source is read, and its
// readings stored, under ctx (a notification's under the notification's).
func (o *Occupancy) MatterStart(ctx context.Context) error {
	o.mu.Lock()
	o.closed = false
	o.mu.Unlock()
	o.feed.start(ctx)
	return nil
}

// occupiedOf is whether src reads occupied: false while it observes none,
// as Occupancy is not nullable. src is read under ctx.
func occupiedOf(ctx context.Context, src contract.BoolMeasurementSource) bool {
	v, observed := src.MatterBoolValue(ctx)
	return v && observed
}

// MatterDescribe implements [contract.ClusterServer]: with a source the
// description marks the server as one the endpoint keeps
// ([contract.ClusterDescription].KeepInstance) — Occupancy is state of its
// own, and the event follows its changes.
func (o *Occupancy) MatterDescribe() contract.ClusterDescription {
	d := o.Elements.MatterDescribe()
	d.KeepInstance = o.feed.src != nil
	return d
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: the
// changes as they are reported, so the bridge settles a change it saw
// already through the notification of the endpoint's source (one change,
// one DataVersion advance). cb gets the change's context without its
// cancellation.
func (o *Occupancy) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return o.srv.OnAttributeReport(cb)
}
