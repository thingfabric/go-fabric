// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"errors"

	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// What EnableCharging and EnableDischarging allowed, beyond the server they were sent
// to ([contract.StateKeeper]). Each direction is kept as its command gave it: the
// instant it ends at and the currents, one record, so that no crash leaves the
// currents of one command beside the instant of another. The attributes do not say
// it whole: MaximumChargeCurrent and MaximumDischargeCurrent are the least of the
// command's limit and those of the hardware.

// evseGrant is what the last command allowed of one direction.
type evseGrant struct {
	// Until is the instant in epoch-s; nil for no end, 0 for disabled.
	Until *uint32 `json:"until"`
	Min   int64   `json:"min,omitempty"`
	Max   int64   `json:"max,omitempty"`
}

// over reports a grant that allows nothing: a command disabled it, or the node has a
// time and the instant passed.
func (g evseGrant) over(now uint32, timed bool) bool {
	return g.Until != nil && (*g.Until == 0 || timed && *g.Until <= now)
}

// evseKept is the state of [EvseServer.MatterKeptState]; a direction no command spoke
// of is nil.
type evseKept struct {
	Charging    *evseGrant `json:"charging,omitempty"`
	Discharging *evseGrant `json:"discharging,omitempty"`
}

func untilOf(v spec.Nullable[uint32]) *uint32 {
	if v.Null {
		return nil
	}
	return &v.Value
}

func (s *EvseServer) keepLocked(kept **evseGrant, g evseGrant) {
	*kept, s.keptMoved = &g, true
}

// grantChargingLocked records what EnableCharging allows.
func (s *EvseServer) grantChargingLocked(ctx context.Context, g evseGrant) {
	_ = s.setLocked(ctx, evse.AttrChargingEnabledUntil, ptrValue(g.Until))
	s.chargeFromCommand = g.Max
	s.setMinimumChargeCurrentLocked(ctx, g.Min)
	s.keepLocked(&s.kept.Charging, g)
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
}

// grantDischargingLocked records what EnableDischarging allows.
func (s *EvseServer) grantDischargingLocked(ctx context.Context, g evseGrant) {
	_ = s.setLocked(ctx, evse.AttrDischargingEnabledUntil, ptrValue(g.Until))
	s.dischargeFromCmd = g.Max
	s.keepLocked(&s.kept.Discharging, g)
	s.computeDischargeLimitLocked(ctx)
}

// MatterKeptState implements [contract.StateKeeper].
func (s *EvseServer) MatterKeptState() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return encodeKept(s.kept)
}

// OnMatterKeptState implements [contract.StateKeeper].
func (s *EvseServer) OnMatterKeptState(cb func(ctx context.Context)) (unsubscribe func()) {
	return s.observers.observe(cb)
}

var errEvseKept = errors.New("energy: the kept state of an EnergyEvse has a negative current")

// MatterRestoreState implements [contract.StateKeeper]. SupplyState follows from the
// instants as in connectedhomeip (LoadPersistentValues,
// examples/evse-app/evse-common/src/EnergyEvseManager.cpp:67-111 at 043d5633): a
// direction whose instant is ahead, or that has none, is enabled; one whose instant
// passed is disabled and its currents cleared (:154-178). While the node has no
// time a charge goes on (IsEnabledAtStartup, :30-45) and is checked with the first
// time there is. A discharge with an instant is not: it waits for the time and goes
// on then, if the instant is still ahead. The host is told
// ([EvseStateChanged]).
func (s *EvseServer) MatterRestoreState(ctx context.Context, state string) error {
	ctx = hostcall.Enter(ctx)
	kept, err := decodeKept[evseKept](state)
	if err != nil {
		return err
	}
	for _, g := range []*evseGrant{kept.Charging, kept.Discharging} {
		if g != nil && (g.Min < evseMinimumChargeCurrentLimit || g.Max < evseMinimumChargeCurrentLimit) {
			return errEvseKept
		}
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.decided || kept == (evseKept{}) {
		return nil
	}
	s.decided = true
	_, timed := s.nowEpoch()
	waits := !timed && kept.Discharging != nil && kept.Discharging.Until != nil
	s.allowLocked(ctx, kept, waits)
	s.quiesced = true // the next SetEndpoint checks the instants
	return nil
}

// MatterHandOver implements [contract.StateKeeper]. Without a successor nothing is
// changed: what the charger does then is the host's, and a server put back goes on
// from its instants.
func (s *EvseServer) MatterHandOver(ctx context.Context, successor contract.ClusterServer) {
	next, _ := successor.(*EvseServer)
	if next == s {
		return
	}
	s.mu.Lock()
	s.heir, s.decided = next, false
	if next == nil {
		s.mu.Unlock()
		return
	}
	s.stopEnabledTimerLocked()
	kept, waits := s.kept, s.dischargeWaits
	s.mu.Unlock()
	next.takeOver(ctx, kept, waits, false)
}

// takeOver goes on with what the commands allowed of another server of the place,
// unless a command decided here already; a late one came after that.
func (s *EvseServer) takeOver(ctx context.Context, kept evseKept, waits, late bool) {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if !late {
		s.heir = nil // it has the place, perhaps back
	}
	if kept == (evseKept{}) || s.decided && !late {
		return
	}
	s.decided = true
	if s.kept != (evseKept{}) && s.disableLocked(ctx) != nil {
		return // in diagnostics, which a command began here
	}
	s.allowLocked(ctx, kept, waits)
	s.scheduleEnabledCheckLocked(ctx)
}

// allowLocked enables what kept still allows, on a supply that is disabled; waits
// leaves the discharge to [EvseServer.resumeDischargeLocked].
func (s *EvseServer) allowLocked(ctx context.Context, kept evseKept, waits bool) {
	now, timed := s.nowEpoch()
	charging, discharging := kept.Charging != nil, kept.Discharging != nil && s.Serves(evse.AttrDischargingEnabledUntil)
	if charging && kept.Charging.over(now, timed) {
		s.clearChargingLocked(ctx)
		charging = false
	}
	if discharging && kept.Discharging.over(now, timed) {
		s.clearDischargingLocked(ctx)
		discharging = false
	}
	if charging {
		s.grantChargingLocked(ctx, *kept.Charging)
	}
	if discharging {
		s.grantDischargingLocked(ctx, *kept.Discharging)
		s.dischargeWaits = waits
	}
	s.enableLocked(ctx, charging, discharging && !waits)
}

// enableLocked sets SupplyState to the directions that are enabled. During a fault it
// is what the clear returns to; a vehicle that already asks for current gets it.
func (s *EvseServer) enableLocked(ctx context.Context, charging, discharging bool) {
	var supply evse.SupplyStateEnum
	switch {
	case charging && discharging:
		supply = evse.SupplyStateEnabled
	case charging:
		supply = evse.SupplyStateChargingEnabled
	case discharging:
		supply = evse.SupplyStateDischargingEnabled
	default:
		return
	}
	if s.supplyBeforeFault != nil {
		s.supplyBeforeFault = &supply
		return
	}
	s.setSupplyStateLocked(ctx, supply)
	if s.State() == evse.StatePluggedInDemand {
		s.evDemandLocked(ctx)
	}
}

// resumeDischargeLocked ends the wait of a discharge once the node has a time: it goes
// on, or its instant has passed. It reports that the time is still missing. A fault
// and diagnostics hold it back; their end checks again.
func (s *EvseServer) resumeDischargeLocked(ctx context.Context) (waits bool) {
	if !s.dischargeWaits {
		return false
	}
	now, ok := s.nowEpoch()
	if !ok {
		return true
	}
	supply := s.SupplyState()
	if supply != evse.SupplyStateDisabled && supply != evse.SupplyStateChargingEnabled {
		return false
	}
	if expired(s.nullU32(evse.AttrDischargingEnabledUntil), now) {
		s.clearDischargingLocked(ctx)
		return false
	}
	s.dischargeWaits = false
	s.enableLocked(ctx, supply == evse.SupplyStateChargingEnabled, true)
	return false
}

// MatterTimeChanged checks the instants against the time the node adopted, rather than
// at the next check of a timer set by the time before.
func (s *EvseServer) MatterTimeChanged() {
	ctx := hostcall.NoRequest() // no request: a change of the node's time
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.enabledTimer != nil {
		s.scheduleEnabledCheckLocked(ctx)
	}
}
