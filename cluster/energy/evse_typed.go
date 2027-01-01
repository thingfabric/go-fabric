// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"fmt"
	"slices"

	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces of the self-held EnergyEvse
// server: Handle, Emit and SetBeforeWrite come from the embedded
// [specserver.SelfHeld]; SetAttributes keeps the state machine's rules.
var (
	_ specserver.AttributeSetter   = (*EvseServer)(nil)
	_ specserver.CommandRegistrar  = (*EvseServer)(nil)
	_ specserver.EventEmitting     = (*EvseServer)(nil)
	_ specserver.BeforeWriteSetter = (*EvseServer)(nil)
	_ specserver.Restorer          = (*EvseServer)(nil)
)

// evseDerived are the attributes the state machine computes — State,
// SupplyState and FaultState from [EvseServer.SetHardwareState],
// [EvseServer.SetFault] and the commands, the enable deadlines from the
// Enable / Disable commands, the charge limits from the hardware, circuit,
// cable and user limits, the session from the charging state.
var evseDerived = map[datatype.AttributeID]bool{
	evse.AttrState: true, evse.AttrSupplyState: true, evse.AttrFaultState: true,
	evse.AttrChargingEnabledUntil: true, evse.AttrDischargingEnabledUntil: true,
	evse.AttrMinimumChargeCurrent: true, evse.AttrMaximumChargeCurrent: true, evse.AttrMaximumDischargeCurrent: true,
	evse.AttrSessionId: true, evse.AttrSessionDuration: true, evse.AttrSessionEnergyCharged: true, evse.AttrSessionEnergyDischarged: true,
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing — every value is checked against the definition and its
// setter's rule before any is applied — and the host port is not called.
// CircuitCapacity and UserMaximumChargeCurrent recompute the charge limit
// as [EvseServer.SetCircuitCapacity] and [EvseServer.SetUserMaximumChargeCurrent]
// do; VehicleId is [EvseServer.SetVehicleID]'s (an empty one is null);
// StateOfCharge, BatteryCapacity, the NextCharge attributes,
// RandomizationDelayWindow and ApproximateEvEfficiency are stored as they
// are. The attributes the state machine computes are refused
// ([specserver.ErrNotHeld]): its inputs are [EvseServer.SetHardwareState],
// [EvseServer.SetFault] and the commands.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *EvseServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids, checked, err := checkedSet(s.Elements, values)
	if err != nil {
		return err
	}
	for _, id := range ids {
		v := checked[id]
		switch {
		case evseDerived[id]:
			return fmt.Errorf("%w: energy: EnergyEvse attribute 0x%04X is the state machine's", specserver.ErrNotHeld, id)
		case id == evse.AttrCircuitCapacity:
			if mA, _ := v.(int64); mA < evseMinimumChargeCurrentLimit {
				return demConstraint("circuit capacity %d mA", mA)
			}
		case id == evse.AttrUserMaximumChargeCurrent:
			if mA, _ := v.(int64); mA < 0 {
				return demConstraint("user maximum charge current %d mA", mA)
			}
		case id == evse.AttrVehicleId:
			if str, _ := v.(string); len(str) > evseMaxVehicleIDLen {
				return demFailure("vehicle id of %d bytes", len(str))
			}
		}
	}
	// One set, one commit: the stores collect in the lock's Tx, told once
	// when unlock closes it, after the state lock is released.
	s.lock(ctx)
	defer s.unlock(ctx)
	recompute := false
	for _, id := range ids {
		v := checked[id]
		switch id {
		case evse.AttrCircuitCapacity:
			recompute = true
		case evse.AttrUserMaximumChargeCurrent:
			s.userMaxCharge, _ = v.(int64)
			s.userMaxSet, recompute = true, true
		case evse.AttrVehicleId:
			if str, _ := v.(string); str != "" {
				s.vehicleID = &str
			} else {
				s.vehicleID, v = nil, nil
			}
		}
		if err := s.setLockedFrom(ctx, contract.OriginHostSet, id, v); err != nil {
			return err
		}
	}
	if recompute {
		s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
	}
	return nil
}

// evseSessionValues are the attributes of the last session, which a store keeps.
var evseSessionValues = []datatype.AttributeID{
	evse.AttrSessionId, evse.AttrSessionDuration, evse.AttrSessionEnergyCharged, evse.AttrSessionEnergyDischarged,
}

// RestoreAttributes implements [specserver.Restorer]: the values a store kept, set
// as [EvseServer.SetAttributes] sets them, and with them the last session's. The
// next session then gets the next SessionID; a vehicle the hardware reported before
// the restore is in that one already. What the commands allowed is no part of it:
// [EvseServer.MatterRestoreState] takes that back.
//
// ctx is the restoring caller's, entered as a host call
// (internal/hostcall.Enter).
func (s *EvseServer) RestoreAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	rest, session := map[datatype.AttributeID]any{}, map[datatype.AttributeID]any{}
	for id, v := range patch.AttributeValues() {
		if slices.Contains(evseSessionValues, id) {
			session[id] = v
		} else {
			rest[id] = v
		}
	}
	_, last, err := checkedSet(s.Elements, session)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		if err := s.SetAttributes(ctx, attrs(rest)); err != nil {
			return err
		}
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.hwState != evse.StateNotPluggedIn {
		id, ok := last[evse.AttrSessionId].(uint32)
		if !ok {
			return nil
		}
		last = map[datatype.AttributeID]any{evse.AttrSessionId: id + 1}
	}
	for _, id := range evseSessionValues {
		v, ok := last[id]
		if !ok {
			continue
		}
		if err := s.setLocked(ctx, id, v); err != nil {
			return err
		}
	}
	return nil
}
