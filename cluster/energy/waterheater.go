// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package energy

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/schema"

	whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// WaterHeaterState is the state the device reports.
type WaterHeaterState struct {
	// HeatDemand is the heat sources currently heating; a subset of
	// HeaterTypes.
	HeatDemand whm.WaterHeaterHeatSourceBitmap
	// TankVolume is the tank's volume in litres (EM).
	TankVolume uint16
	// EstimatedHeatRequired is the energy to heat the tank to its target,
	// in mWh (EM).
	EstimatedHeatRequired int64
	// TankPercentage is the hot water in the tank, in percent (TP).
	TankPercentage uint8
}

// WaterHeaterConfig carries the construction parameters.
type WaterHeaterConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features whm.Feature
	// HeaterTypes is the heat sources the water heater has (quality "F").
	HeaterTypes whm.WaterHeaterHeatSourceBitmap
	// Initial is the state the server starts with.
	Initial WaterHeaterState
	// Booster carries out Boost and CancelBoost; required.
	Booster whm.Booster
}

// Configuration and state errors.
var (
	ErrNoBooster    = errors.New("energy: WaterHeaterManagement needs a Booster")
	ErrInvalidValue = errors.New("energy: value outside the cluster's model")
)

// WaterHeaterManagementServer implements [contract.ClusterServer] for
// WaterHeaterManagement. Reads, the data version, the change
// notifications and the event priorities are the generated server's; the
// lists, globals and privileges its embedded [specserver.Elements]'s. What stays
// here is chip's Boost field validation and the BoostState transitions
// with their events.
type WaterHeaterManagementServer struct {
	*specserver.Elements
	specserver.SelfHeld

	srv     *specserver.Server
	booster whm.Booster

	// op serialises Boost and CancelBoost, their host calls included, so
	// a cancel's end cannot overwrite a boost another session started
	// while the cancel was at the host. A one-slot channel, so that a
	// waiter is durably blocked for a testing/synctest bubble.
	op chan struct{}
	// mu serialises the BoostState transitions and their events; it is
	// never held across a host call.
	//
	// reentry: neither op nor mu is held while a transition is told. A
	// transition stores BoostState under mu through the operation's
	// [specserver.Tx] and raises its event into events; both are told
	// ([WaterHeaterManagementServer.tell]) after op and mu are released,
	// so an observer or an event hook may call the server back — a host
	// setter, or a command that takes op. The store keeps mu's order, and
	// events emits in the order raised, so BoostStarted and BoostEnded
	// follow the BoostState they belong to.
	mu       sync.Mutex
	events   eventQueue
	endpoint datatype.EndpointNumber
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*WaterHeaterManagementServer)(nil)
	_ contract.ClusterDataVersion      = (*WaterHeaterManagementServer)(nil)
	_ contract.AttributeChangeNotifier = (*WaterHeaterManagementServer)(nil)
	_ contract.EventReceiver           = (*WaterHeaterManagementServer)(nil)
)

// NewWaterHeaterManagement builds a WaterHeaterManagement server. BoostState
// starts Inactive.
func NewWaterHeaterManagement(cfg WaterHeaterConfig) (*WaterHeaterManagementServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.WaterHeaterConfig"); err != nil {
		return nil, err
	}
	if cfg.Booster == nil {
		return nil, ErrNoBooster
	}
	s := &WaterHeaterManagementServer{booster: cfg.Booster, op: make(chan struct{}, 1)}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		whm.CmdBoost:       s.boost,
		whm.CmdCancelBoost: s.cancelBoost,
	}
	srv, err := specserver.New(whm.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	values := s.stateValues(cfg.Initial)
	values[whm.AttrHeaterTypes] = cfg.HeaterTypes
	values[whm.AttrBoostState] = whm.BoostStateInactive
	// no request: the constructor's initial store, before any observer.
	if err := s.set(context.Background(), values); err != nil {
		return nil, err
	}
	return s, nil
}

// stateValues maps the served attributes of st to their values.
func (s *WaterHeaterManagementServer) stateValues(st WaterHeaterState) map[datatype.AttributeID]any {
	out := map[datatype.AttributeID]any{whm.AttrHeatDemand: st.HeatDemand}
	if s.Serves(whm.AttrTankVolume) {
		out[whm.AttrTankVolume] = st.TankVolume
		out[whm.AttrEstimatedHeatRequired] = st.EstimatedHeatRequired
	}
	if s.Serves(whm.AttrTankPercentage) {
		out[whm.AttrTankPercentage] = st.TankPercentage
	}
	return out
}

// set checks values against the definition (bitmap bits, "min 0",
// "max 100") and stores them as the host's; HeatDemand must lie inside
// HeaterTypes. The change is told under ctx.
func (s *WaterHeaterManagementServer) set(ctx context.Context, values map[datatype.AttributeID]any) error {
	if d, ok := values[whm.AttrHeatDemand]; ok {
		types := s.heaterTypes()
		if t, set := values[whm.AttrHeaterTypes]; set {
			types, _ = t.(whm.WaterHeaterHeatSourceBitmap)
		}
		if demand, _ := d.(whm.WaterHeaterHeatSourceBitmap); demand&^types != 0 {
			return fmt.Errorf("%w: HeatDemand 0x%02X outside HeaterTypes 0x%02X", ErrInvalidValue, demand, types)
		}
	}
	if err := s.srv.SetAttributes(ctx, specbase.Values(values)); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	return nil
}

func (s *WaterHeaterManagementServer) heaterTypes() whm.WaterHeaterHeatSourceBitmap {
	v, _ := s.srv.Value(whm.AttrHeaterTypes)
	n, _ := v.(uint8)
	return whm.WaterHeaterHeatSourceBitmap(n)
}

// State returns the reported state.
func (s *WaterHeaterManagementServer) State() WaterHeaterState {
	var st WaterHeaterState
	if v, ok := s.srv.Value(whm.AttrHeatDemand); ok {
		n, _ := v.(uint8)
		st.HeatDemand = whm.WaterHeaterHeatSourceBitmap(n)
	}
	if v, ok := s.srv.Value(whm.AttrTankVolume); ok {
		st.TankVolume, _ = v.(uint16)
	}
	if v, ok := s.srv.Value(whm.AttrEstimatedHeatRequired); ok {
		st.EstimatedHeatRequired, _ = v.(int64)
	}
	if v, ok := s.srv.Value(whm.AttrTankPercentage); ok {
		st.TankPercentage, _ = v.(uint8)
	}
	return st
}

// SetHeatDemand records which heat sources are heating; a source outside
// HeaterTypes is refused.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WaterHeaterManagementServer) SetHeatDemand(ctx context.Context, demand whm.WaterHeaterHeatSourceBitmap) error {
	return s.set(hostcall.Enter(ctx), map[datatype.AttributeID]any{whm.AttrHeatDemand: demand})
}

// SetTankPercentage records the hot-water share of the tank (TP).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WaterHeaterManagementServer) SetTankPercentage(ctx context.Context, percent uint8) error {
	return s.set(hostcall.Enter(ctx), map[datatype.AttributeID]any{whm.AttrTankPercentage: percent})
}

// SetTankVolume records the tank volume in litres (EM).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WaterHeaterManagementServer) SetTankVolume(ctx context.Context, litres uint16) error {
	return s.set(hostcall.Enter(ctx), map[datatype.AttributeID]any{whm.AttrTankVolume: litres})
}

// SetEstimatedHeatRequired records the energy still needed, in mWh (EM).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WaterHeaterManagementServer) SetEstimatedHeatRequired(ctx context.Context, mWh int64) error {
	return s.set(hostcall.Enter(ctx), map[datatype.AttributeID]any{whm.AttrEstimatedHeatRequired: mWh})
}

// BoostState returns the current BoostState.
func (s *WaterHeaterManagementServer) BoostState() whm.BoostStateEnum {
	v, _ := s.srv.Value(whm.AttrBoostState)
	n, _ := v.(uint8)
	return whm.BoostStateEnum(n)
}

// EndBoost records that the running boost ended on its own — its duration
// elapsed, or a one-shot boost reached its target: BoostState goes
// Inactive and BoostEnded is emitted, as chip's water-heater app does on
// both paths (WaterHeaterDelegateImpl.cpp:234-259 HandleBoostTimerExpiry,
// :439-455 the one-shot end in ChangeHeatingIfNecessary). Without a
// running boost it does nothing.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and the event see it, and the call is not abortable.
func (s *WaterHeaterManagementServer) EndBoost(ctx context.Context) (err error) {
	ctx = hostcall.Enter(ctx)
	tx := s.srv.Begin(ctx)
	defer func() { err = errors.Join(err, s.tell(ctx, tx)) }() // after mu: see mu
	return s.endBoost(ctx, tx, contract.OriginHostSet)
}

// endBoost is [WaterHeaterManagementServer.EndBoost] with the change's
// origin: the host's own, or a CancelBoost's; stored in tx, told under
// ctx when the caller tells tx.
func (s *WaterHeaterManagementServer) endBoost(ctx context.Context, tx *specserver.Tx, origin contract.Origin) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.BoostState() != whm.BoostStateActive {
		return nil
	}
	return s.transitionLocked(ctx, tx, origin, whm.BoostStateInactive, whm.EventBoostEnded, whm.BoostEndedEvent{})
}

// transitionLocked stores state in tx and raises the event that goes with
// it, under ctx; both are told when the caller tells tx (see mu).
func (s *WaterHeaterManagementServer) transitionLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, state whm.BoostStateEnum, eventID datatype.EventID, data any) error {
	if err := tx.SetAttributes(origin, specbase.Values{whm.AttrBoostState: state}); err != nil {
		return fmt.Errorf("energy: BoostState: %w", err)
	}
	return s.events.raise(ctx, s.srv, eventID, data)
}

// tell commits tx and emits the raised events, with no lock of the
// server's held (see mu), and returns an emit error, the operation's
// (eventQueue.emit). Every operation that opens a Tx defers it before it
// takes op or mu, so it runs after both are released; ctx is the
// operation's.
func (s *WaterHeaterManagementServer) tell(ctx context.Context, tx *specserver.Tx) error {
	tx.Commit()
	return s.events.emit(ctx, s.srv)
}

// boost carries out Boost. The field rules are chip's
// (WaterHeaterManagementCluster.cpp:154-191, HandleBoost): with TP, a
// TargetPercentage or TargetReheat above 100 is INVALID_COMMAND, as is a
// TargetReheat without a TargetPercentage or together with OneShot;
// without TP, either field is INVALID_COMMAND. Then the host boosts; on
// success BoostState is Active and BoostStarted carries the request's
// BoostInfo — also when a boost was already running, which the new one
// replaces (WaterHeaterDelegateImpl.cpp:175-193, :212-213).
func (s *WaterHeaterManagementServer) boost(ctx context.Context, fields any) (_ any, err error) {
	var info whm.WaterHeaterBoostInfoStruct
	switch r := fields.(type) {
	case whm.BoostRequest:
		info = r.BoostInfo
	case *whm.BoostRequest:
		if r == nil {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: Boost without fields")
		}
		info = r.BoostInfo
	default:
		return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: Boost fields %T", fields)
	}
	if err := s.checkBoost(info); err != nil {
		return nil, err
	}
	tx := s.srv.Begin(ctx)
	defer func() { err = errors.Join(err, s.tell(ctx, tx)) }() // after op and mu: see mu
	s.op <- struct{}{}
	defer func() { <-s.op }()
	if err := s.booster.Boost(ctx, info); err != nil {
		return nil, fmt.Errorf("energy: Boost: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return nil, s.transitionLocked(ctx, tx, contract.OriginCommand, whm.BoostStateActive, whm.EventBoostStarted, whm.BoostStartedEvent{BoostInfo: info})
}

// checkBoost applies chip's HandleBoost field rules
// (WaterHeaterManagementCluster.cpp:155-191).
func (s *WaterHeaterManagementServer) checkBoost(info whm.WaterHeaterBoostInfoStruct) error {
	invalid := func(msg string) error { return spec.Errorf(contract.StatusInvalidCommand, "%s", "energy: Boost: "+msg) }
	if !s.HasFeature(whm.FeatureTankPercent) {
		if info.TargetPercentage != nil || info.TargetReheat != nil {
			return invalid("TargetPercentage or TargetReheat without the TankPercent feature")
		}
		return nil
	}
	switch {
	case info.TargetPercentage != nil && *info.TargetPercentage > 100:
		return invalid(fmt.Sprintf("TargetPercentage %d > 100", *info.TargetPercentage))
	case info.TargetReheat == nil:
		return nil
	case *info.TargetReheat > 100:
		return invalid(fmt.Sprintf("TargetReheat %d > 100", *info.TargetReheat))
	case info.TargetPercentage == nil:
		return invalid("TargetReheat without TargetPercentage")
	case info.OneShot != nil:
		return invalid("TargetReheat together with OneShot")
	}
	return nil
}

// cancelBoost carries out CancelBoost. Without a running boost it
// succeeds and does nothing — no host call, no event — as chip's
// water-heater app answers it (WaterHeaterDelegateImpl.cpp:270-296: only
// an Active boost is cancelled, SUCCESS either way) and as the
// certification case expects (TC_EWATERHTR_2_2.py:195-196, :469-472:
// "status SUCCESS(0x00) and no event sent"). With one, the host cancels
// it; on success BoostState is Inactive and BoostEnded is emitted
// (WaterHeaterDelegateImpl.cpp:272, :287).
func (s *WaterHeaterManagementServer) cancelBoost(ctx context.Context, _ any) (_ any, err error) {
	tx := s.srv.Begin(ctx)
	defer func() { err = errors.Join(err, s.tell(ctx, tx)) }() // after op and mu: see mu
	s.op <- struct{}{}
	defer func() { <-s.op }()
	if s.BoostState() != whm.BoostStateActive {
		return nil, nil
	}
	if err := s.booster.CancelBoost(ctx); err != nil {
		return nil, fmt.Errorf("energy: CancelBoost: %w", err)
	}
	return nil, s.endBoost(ctx, tx, contract.OriginCommand)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (s *WaterHeaterManagementServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *WaterHeaterManagementServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *WaterHeaterManagementServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *WaterHeaterManagementServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *WaterHeaterManagementServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *WaterHeaterManagementServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write: the cluster has no writable attribute.
//
// It names the attributes the generated server's write changed.
func (s *WaterHeaterManagementServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches Boost and CancelBoost: the host's handler where
// it registered one ([specserver.SelfHeld]), the server's own otherwise.
func (s *WaterHeaterManagementServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// report, all or nothing, through [WaterHeaterManagementServer.set] —
// HeatDemand inside HeaterTypes, the tank values in range. BoostState
// Inactive ends a running boost ([WaterHeaterManagementServer.EndBoost],
// the BoostEnded event); a boost starts only with the Boost command, and
// HeaterTypes is the configuration's ([specserver.ErrNotHeld]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WaterHeaterManagementServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	state := map[datatype.AttributeID]any{}
	end := false
	for id, v := range values {
		switch id {
		case whm.AttrBoostState:
			c, err := s.CheckSet(id, v, nil)
			if err != nil {
				return err
			}
			if n, _ := c.(uint8); whm.BoostStateEnum(n) != whm.BoostStateInactive {
				return fmt.Errorf("%w: energy: a boost starts with the Boost command", specserver.ErrNotHeld)
			}
			end = true
		case whm.AttrHeaterTypes:
			return fmt.Errorf("%w: energy: HeaterTypes is the configuration's", specserver.ErrNotHeld)
		default:
			c, err := s.CheckSet(id, v, nil)
			if err != nil {
				return err
			}
			if id == whm.AttrHeatDemand {
				n, _ := c.(uint8)
				c = whm.WaterHeaterHeatSourceBitmap(n)
			}
			state[id] = c
		}
	}
	if len(state) > 0 {
		if err := s.set(ctx, state); err != nil {
			return err
		}
	}
	if end {
		return s.EndBoost(ctx)
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] WaterHeaterManagementServer wraps, whose lifecycle a type assertion on WaterHeaterManagementServer
// would not otherwise find.
func (s *WaterHeaterManagementServer) MatterStart(ctx context.Context) error {
	return s.srv.MatterStart(ctx)
}

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] WaterHeaterManagementServer wraps, so its quieter attributes' timers end
// with the server.
func (s *WaterHeaterManagementServer) MatterClose(ctx context.Context) error {
	return s.srv.MatterClose(ctx)
}
