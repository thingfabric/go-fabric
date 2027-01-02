// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// What EnableCharging and EnableDischarging allowed, beyond the server they were sent
// to ([contract.KeptState]). Each direction is kept as its command gave it: the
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

// evseKept is what the commands allowed; a direction no command spoke of is nil.
type evseKept struct {
	Charging    *evseGrant `json:"charging,omitempty"`
	Discharging *evseGrant `json:"discharging,omitempty"`
}

// evseRecord is the value of [keptEvseSession]. The targets are the user's weekly plan
// for the vehicle, which connectedhomeip stores too (EvseTargetsDelegate::SetTargets,
// examples/evse-app/evse-common/src/EnergyEvseTargetsStore.cpp:368-384, loaded at the
// start, LoadTargets, EnergyEvseMain.cpp:134, and LoadTargets,
// EnergyEvseTargetsStore.cpp:75-94, at 043d5633).
type evseRecord struct {
	evseKept
	// Targets are evseDayTargets, read apart: what the server cannot read of a plan
	// takes no supply with it.
	Targets json.RawMessage `json:"targets,omitempty"`
}

// evseDayTargets is a [evse.ChargingTargetScheduleStruct].
type evseDayTargets struct {
	Days    uint8        `json:"days"`
	Targets []evseTarget `json:"targets"`
}

// evseTarget is a [evse.ChargingTargetStruct].
type evseTarget struct {
	Minute uint16 `json:"minute"`
	SoC    *uint8 `json:"soc,omitempty"`
	Energy *int64 `json:"energy,omitempty"`
}

func recordOf(kept evseKept, targets []evse.ChargingTargetScheduleStruct) string {
	r := evseRecord{evseKept: kept}
	days := make([]evseDayTargets, 0, len(targets))
	for _, day := range targets {
		d := evseDayTargets{Days: uint8(day.DayOfWeekForSequence), Targets: make([]evseTarget, 0, len(day.ChargingTargets))}
		for _, t := range day.ChargingTargets {
			d.Targets = append(d.Targets, evseTarget{Minute: t.TargetTimeMinutesPastMidnight, SoC: t.TargetSoC, Energy: t.AddedEnergy})
		}
		days = append(days, d)
	}
	if len(days) > 0 {
		r.Targets, _ = json.Marshal(days) // fields of numbers
	}
	return encodeKept(r, kept == evseKept{} && len(targets) == 0)
}

func (r evseRecord) schedules() ([]evse.ChargingTargetScheduleStruct, error) {
	days, err := decodeKept[[]evseDayTargets](string(r.Targets))
	if err != nil {
		return nil, err
	}
	out := make([]evse.ChargingTargetScheduleStruct, 0, len(days))
	for _, day := range days {
		targets := make([]evse.ChargingTargetStruct, 0, len(day.Targets))
		for _, t := range day.Targets {
			targets = append(targets, evse.ChargingTargetStruct{TargetTimeMinutesPastMidnight: t.Minute, TargetSoC: t.SoC, AddedEnergy: t.Energy})
		}
		out = append(out, evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: evse.TargetDayOfWeekBitmap(day.Days), ChargingTargets: targets})
	}
	return out, nil
}

// planLocked takes the targets of a command.
func (s *EvseServer) planLocked(targets []evse.ChargingTargetScheduleStruct) {
	s.targets, s.targetsMoved, s.targetsDecided = targets, true, s.successor == nil
	s.notifyLocked(EvseChargingPreferencesChanged)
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

// MatterKeptStates implements [contract.KeptStateKeeper].
func (s *EvseServer) MatterKeptStates() []contract.KeptState {
	return []contract.KeptState{keptEvseSession{s}}
}

// keptEvseSession is what the commands allowed as the charger's [contract.KeptState].
type keptEvseSession struct{ s *EvseServer }

// Kind implements [contract.KeptState].
func (keptEvseSession) Kind() contract.KeptStateKind { return contract.KeptSession }

// Value implements [contract.KeptState].
func (k keptEvseSession) Value() string {
	k.s.mu.Lock()
	defer k.s.mu.Unlock()
	return recordOf(k.s.kept, k.s.targets)
}

// OnChange implements [contract.KeptState].
func (k keptEvseSession) OnChange(cb func(ctx context.Context)) (unsubscribe func()) {
	return k.s.observers.observe(cb)
}

// Precede implements [contract.KeptState]: one server at a time drives the charger.
func (keptEvseSession) Precede(context.Context, contract.KeptState) {}

var errEvseKept = errors.New("energy: the kept state of an EnergyEvse has a negative current")

// Restore implements [contract.KeptState]. SupplyState follows from the
// instants as in connectedhomeip (LoadPersistentValues,
// examples/evse-app/evse-common/src/EnergyEvseManager.cpp:67-111 at 043d5633): a
// direction whose instant is ahead, or that has none, is enabled; one whose instant
// passed is disabled and its currents cleared (LoadPersistentValues, :154-178). While
// the node has no time a charge goes on (IsEnabledAtStartup, :30-45) and is checked
// with the first time there is. A discharge with an instant is not: it waits for the time and goes
// on then, if the instant is still ahead.
//
// The host is told once the server is served ([EvseServer.MatterStart]), of Disabled
// too: its charger went on by itself while the process was away. Of a supply no command
// spoke of it is told nothing, since nothing is known of it. Targets the server cannot
// read, or would refuse in a command, are left out, and the supply is not.
func (k keptEvseSession) Restore(ctx context.Context, state string) error {
	s := k.s
	ctx = hostcall.Enter(ctx)
	r, err := decodeKept[evseRecord](state)
	if err != nil {
		return err
	}
	for _, g := range []*evseGrant{r.Charging, r.Discharging} {
		if g != nil && (g.Min < evseMinimumChargeCurrentLimit || g.Max < evseMinimumChargeCurrentLimit) {
			return errEvseKept
		}
	}
	targets, err := r.schedules()
	if err == nil {
		err = s.validateTargets(targets)
	}
	if err != nil || len(targets) > 0 && !s.HasFeature(evse.FeatureChargingPreferences) {
		logger().WarnContext(ctx, "matter.evse.targets_not_restored", slog.Any("err", err))
		targets = nil
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	defer s.tellServedLocked(len(s.pending))
	if !s.targetsDecided && len(targets) > 0 {
		s.targets, s.targetsDecided = targets, true
		s.notifyLocked(EvseChargingPreferencesChanged)
	}
	if s.decided || r.evseKept == (evseKept{}) {
		return nil
	}
	s.decided = true
	_, timed := s.nowEpoch()
	waits := !timed && r.Discharging != nil && r.Discharging.Until != nil
	s.allowLocked(ctx, r.evseKept, waits)
	s.quiesced = true // the next SetEndpoint checks the instants
	if !slices.Contains(s.pending, EvseStateChanged) {
		s.notifyLocked(EvseStateChanged)
	}
	return nil
}

// tellServedLocked puts off what the host is to be told since from until the server is
// served.
func (s *EvseServer) tellServedLocked(from int) {
	if s.started {
		return
	}
	for _, c := range s.pending[from:] {
		if !slices.Contains(s.tellAtStart, c) {
			s.tellAtStart = append(s.tellAtStart, c)
		}
	}
	s.pending = s.pending[:from]
}

// Leave implements [contract.KeptState]: what the commands allowed ends, since nobody is
// there to end it at its instant, and the host is told. The targets are the user's wish
// and stay for the charger's return.
func (k keptEvseSession) Leave(ctx context.Context) {
	s := k.s
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	s.leaveLocked(ctx)
}

func (s *EvseServer) leaveLocked(ctx context.Context) {
	moved := s.kept != (evseKept{})
	_ = s.disableLocked(ctx) // refused in diagnostics, whose supply is disabled
	s.kept, s.keptMoved = evseKept{}, moved
	s.dischargeWaits, s.decided, s.successor = false, false, nobody
}

// nobody is the successor of a server whose device was taken out of the topology.
func nobody() (next contract.KeptState, running bool) { return nil, false }

// Drop implements [contract.KeptState].
func (k keptEvseSession) Drop(ctx context.Context) {
	s := k.s
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	s.leaveLocked(ctx)
	if len(s.targets) > 0 {
		s.planLocked(nil)
	}
	s.targetsDecided = false
}

// evseEstate is what a closed server gives to the one in its place. allowed and
// planned: kept and targets are a late command's, which came after all that is decided
// there; without either it is the whole of a hand-over.
type evseEstate struct {
	kept             evseKept
	waits            bool
	targets          []evse.ChargingTargetScheduleStruct
	allowed, planned bool
}

func (e evseEstate) late() bool { return e.allowed || e.planned }

func (s *EvseServer) estateLocked() evseEstate {
	return evseEstate{kept: s.kept, waits: s.dischargeWaits, targets: s.targets}
}

// HandOver implements [contract.KeptState].
func (k keptEvseSession) HandOver(ctx context.Context, successor contract.KeptStateSuccessor) {
	s := k.s
	s.mu.Lock()
	s.decided, s.targetsDecided = false, false
	s.successor = successor
	s.stopEnabledTimerLocked()
	estate := s.estateLocked()
	s.mu.Unlock()
	s.giveTo(ctx, successor, estate)
}

// giveTo gives estate to the server that has this one's place now. The caller holds no
// lock.
func (s *EvseServer) giveTo(ctx context.Context, successor contract.KeptStateSuccessor, estate evseEstate) {
	switch next, _ := successor(); n := next.(type) {
	case nil:
		if estate.kept != (evseKept{}) {
			keptEvseSession{s}.Leave(ctx)
		}
	case keptEvseSession:
		if n.s != s { // else it is about to be served again
			n.s.takeOver(ctx, estate)
		}
	default:
		if v := recordOf(estate.kept, estate.targets); v != "" {
			_ = next.Restore(ctx, v) // one that reads none has no use for it
		}
	}
}

// takeOver goes on with what the commands allowed and planned of another server of the
// place, unless a command decided here already; a late one came after that.
func (s *EvseServer) takeOver(ctx context.Context, e evseEstate) {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if !e.late() {
		s.successor = nil // it has the place, perhaps back
	}
	if e.planned || !e.late() && !s.targetsDecided {
		s.takeTargetsLocked(e.targets)
	}
	if e.kept == (evseKept{}) || e.late() && !e.allowed || s.decided && !e.late() {
		return
	}
	s.decided = true
	if s.kept != (evseKept{}) && s.disableLocked(ctx) != nil {
		return // in diagnostics, which a command began here
	}
	s.allowLocked(ctx, e.kept, e.waits)
	s.scheduleEnabledCheckLocked(ctx)
}

// takeTargetsLocked goes on with the targets of another server of the place.
func (s *EvseServer) takeTargetsLocked(targets []evse.ChargingTargetScheduleStruct) {
	if !s.HasFeature(evse.FeatureChargingPreferences) || s.validateTargets(targets) != nil || len(targets) == 0 && len(s.targets) == 0 {
		return // declared anew without what they need
	}
	s.targets, s.targetsMoved, s.targetsDecided = targets, true, true
	s.notifyLocked(EvseChargingPreferencesChanged)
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
