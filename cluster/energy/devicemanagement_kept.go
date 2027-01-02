// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"log/slog"
	"time"

	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
)

// The sessions and the user's opt-out beyond the server ([contract.KeptState]).
//
// A server that takes the place of another one goes on with the sessions that run,
// for the time they have left. A start does not: how long a session ran is not known,
// its whole duration again may be longer than the appliance allows, and the
// controller that asked has lost its subscription. What is stored is only that the
// appliance was paused or adjusted; the start has the host end it, so that no
// appliance stays that way with nobody to resume it.

// demSession is a session the appliance is in. Start is when it began in epoch-s, 0
// for a pause, whose end names no time.
type demSession struct {
	Start uint32 `json:"start,omitempty"`
}

// demSessions are the sessions of the three kinds, nil for none.
type demSessions struct {
	PowerAdjust *demSession `json:"powerAdjust,omitempty"`
	PowerRange  *demSession `json:"powerRange,omitempty"`
	Pause       *demSession `json:"pause,omitempty"`
}

// or is s with the sessions of other where it has none.
func (s demSessions) or(other demSessions) demSessions {
	if s.PowerAdjust == nil {
		s.PowerAdjust = other.PowerAdjust
	}
	if s.PowerRange == nil {
		s.PowerRange = other.PowerRange
	}
	if s.Pause == nil {
		s.Pause = other.Pause
	}
	return s
}

// demKept is the value of [keptDemSession].
type demKept struct {
	OptOut dem.OptOutStateEnum `json:"optOut,omitempty"`
	demSessions
}

func (s *DeviceEnergyManagementServer) keepLocked(kept **demSession, start uint32) {
	*kept, s.keptMoved = &demSession{Start: start}, true
}

func (s *DeviceEnergyManagementServer) dropLocked(kept **demSession) {
	if *kept != nil {
		*kept, s.keptMoved = nil, true
	}
}

// release ends an operation: the next one may begin, a changed kept state is told,
// and a closed server passes on what the operation left. A panic of the manager in it
// goes on from here. The caller holds op and no longer mu.
func (s *DeviceEnergyManagementServer) release(ctx context.Context) {
	defer observe.Raise(s.takePanic())
	s.op.Unlock()
	s.tellKept(ctx)
	s.passOn(ctx)
}

// takePanic is the first panic of the manager in the operation that ends. The caller
// holds op.
func (s *DeviceEnergyManagementServer) takePanic() error {
	err := s.panicked
	s.panicked = nil
	return err
}

// tellKept tells a changed kept state; the caller holds no lock.
func (s *DeviceEnergyManagementServer) tellKept(ctx context.Context) {
	s.mu.Lock()
	moved := s.keptMoved
	s.keptMoved = false
	s.mu.Unlock()
	if moved {
		s.observers.tell(context.WithoutCancel(ctx))
	}
}

// MatterKeptStates implements [contract.KeptStateKeeper].
func (s *DeviceEnergyManagementServer) MatterKeptStates() []contract.KeptState {
	return []contract.KeptState{keptDemSession{s}}
}

// keptDemSession is the sessions and the opt-out as the server's [contract.KeptState].
type keptDemSession struct{ s *DeviceEnergyManagementServer }

// Kind implements [contract.KeptState].
func (keptDemSession) Kind() contract.KeptStateKind { return contract.KeptSession }

// Value implements [contract.KeptState].
func (k keptDemSession) Value() string {
	s := k.s
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := demKept{OptOut: s.OptOutState(), demSessions: s.kept.or(s.left)}
	return encodeKept(kept, kept == demKept{})
}

// OnChange implements [contract.KeptState].
func (k keptDemSession) OnChange(cb func(ctx context.Context)) (unsubscribe func()) {
	return k.s.observers.observe(cb)
}

// Precede implements [contract.KeptState]: a session's timer runs here until the close.
func (keptDemSession) Precede(context.Context, contract.KeptState) {}

// Restore implements [contract.KeptState]: the user's opt-out holds again, and
// [DeviceEnergyManagementServer.MatterStart] ends the sessions.
func (k keptDemSession) Restore(ctx context.Context, state string) error {
	s := k.s
	ctx = hostcall.Enter(ctx)
	kept, err := decodeKept[demKept](state)
	if err != nil {
		return err
	}
	tx, end := s.begin(ctx, nil)
	defer end()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Serves(dem.AttrOptOutState) && !s.optOutSet {
		if err := s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrOptOutState, kept.OptOut); err != nil {
			return err
		}
	}
	if s.ranges == nil {
		kept.PowerRange = nil // declared anew without the hooks that could end it
	}
	if s.kept == (demSessions{}) { // else it is the server that was stored
		s.left = kept.demSessions
		s.endLeftSoonLocked(ctx)
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: the server is served from here on. What
// an earlier process left is ended, on a goroutine of its own: an appliance may take
// its time.
func (s *DeviceEnergyManagementServer) MatterStart(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started, s.successor = true, nil
	s.resumeTimersLocked() // one inherited since SetEndpoint
	s.endLeftSoonLocked(ctx)
	return nil
}

func (s *DeviceEnergyManagementServer) resumeTimersLocked() {
	s.powerAdjustTimer.resume()
	s.pauseTimer.resume()
	s.rangeTimer.resume()
}

func (s *DeviceEnergyManagementServer) endLeftSoonLocked(ctx context.Context) {
	if s.left == (demSessions{}) || !s.started || s.ending {
		return
	}
	ended := make(chan struct{})
	s.ending, s.ended = true, ended
	ctx = hostcall.Enter(ctx)
	go func() {
		defer close(ended)
		observe.Contain(logger(), "matter.energy.panic", "interrupted", func() { s.endLeft(ctx) })
	}()
}

// endLeft has the host end the sessions an earlier process left. One it refuses stays
// stored, and the host is asked again when it next sets an ESAState that is not
// Offline, and at the next start.
func (s *DeviceEnergyManagementServer) endLeft(ctx context.Context) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() { s.ending = false }()
	if s.started {
		s.endLeftLocked(ctx, tx)
	}
}

func (s *DeviceEnergyManagementServer) endLeftLocked(ctx context.Context, tx *specserver.Tx) {
	for _, k := range []struct {
		kind   string
		left   **demSession
		cancel func(ctx context.Context) error
		ended  func(was demSession)
	}{
		{"pause", &s.left.Pause, func(ctx context.Context) error { return s.manager.CancelPause(ctx, dem.CauseOffline) }, func(demSession) {
			s.backOnlineLocked(ctx, tx, dem.ESAStatePaused)
			_ = emitIn(tx, dem.EventResumed, dem.ResumedEvent{Cause: dem.CauseOffline})
		}},
		{"power adjustment", &s.left.PowerAdjust, func(ctx context.Context) error { return s.manager.CancelPowerAdjust(ctx, dem.CauseOffline) }, func(was demSession) {
			s.backOnlineLocked(ctx, tx, dem.ESAStatePowerAdjustActive)
			_ = s.setCapabilityCauseLocked(ctx, tx, contract.OriginHostSet, dem.PowerAdjustReasonNoAdjustment)
			if d, energy, ok := s.interruptedLocked(ctx, "PowerAdjustEnd", was); ok {
				_ = emitIn(tx, dem.EventPowerAdjustEnd, dem.PowerAdjustEndEvent{Cause: dem.CauseOffline, Duration: d, EnergyUse: energy})
			}
		}},
		{"power range adjustment", &s.left.PowerRange, func(ctx context.Context) error { return s.ranges.CancelPowerRangeAdjust(ctx, dem.CauseOffline) }, func(was demSession) {
			s.backOnlineLocked(ctx, tx, dem.ESAStatePowerAdjustActive)
			if d, energy, ok := s.interruptedLocked(ctx, "PowerRangeAdjustEnd", was); ok {
				_ = emitIn(tx, dem.EventPowerRangeAdjustEnd, dem.PowerRangeAdjustEndEvent{Cause: dem.CauseOffline, Duration: d, EnergyUse: energy})
			}
		}},
	} {
		if *k.left == nil {
			continue
		}
		was := **k.left
		if err := s.hook(ctx, k.cancel); err != nil {
			logger().WarnContext(ctx, "matter.energy.interrupted_session_not_ended", slog.String("kind", k.kind), slog.Any("err", err))
			continue
		}
		s.dropLocked(k.left)
		k.ended(was)
	}
}

// backOnlineLocked ends the ESAState of an interrupted session when the host stated it
// for the start; any other is the host's word on the appliance.
func (s *DeviceEnergyManagementServer) backOnlineLocked(ctx context.Context, tx *specserver.Tx, of dem.ESAStateEnum) {
	if s.EsaState() == of {
		_ = s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, dem.ESAStateOnline)
	}
}

// interruptedLocked is what the end of an interrupted adjustment has to name: how long
// it lasted, by the node's time, and the energy, by the host
// ([dem.DemInterruptedEnergy]). False when one is not known; the event is left out
// then, and that is logged, rather than told with a number nobody measured.
func (s *DeviceEnergyManagementServer) interruptedLocked(ctx context.Context, event string, was demSession) (duration uint32, energy int64, ok bool) {
	now, timed := s.nowEpoch()
	known := false
	if s.interruptedMeter != nil {
		_ = s.hook(ctx, func(ctx context.Context) error {
			energy, known = s.interruptedMeter.InterruptedSessionEnergy(ctx)
			return nil
		})
	}
	if !timed || now < was.Start || !known {
		var missing []string
		if !timed || now < was.Start {
			missing = append(missing, "duration")
		}
		if !known {
			missing = append(missing, "energy")
		}
		logger().InfoContext(ctx, "matter.energy.interrupted_session_untold", slog.String("event", event), slog.Any("missing", missing))
		return 0, 0, false
	}
	return now - was.Start, energy, true
}

// demRunning is a session that runs, on its way to the next server. timer: with the
// time left, armed under ctx.
type demRunning struct {
	runs  bool
	start uint32
	timer bool
	rest  time.Duration
	ctx   context.Context
}

func runningOf(runs bool, start uint32, t *heldTimer) demRunning {
	r := demRunning{runs: runs, start: start}
	if runs {
		r.rest, r.ctx, r.timer = t.left()
	}
	t.stop()
	return r
}

// demEstate is what a closed server hands over. The attributes are those the sessions
// show in.
type demEstate struct {
	optOut                  dem.OptOutStateEnum
	powerAdjust, rng, pause demRunning
	left                    demSessions
	esaState                dem.ESAStateEnum
	capability              *dem.PowerAdjustCapabilityStruct
	adjustment              *dem.PowerRangeAdjustStruct
	forecast                *dem.ForecastStruct
}

// HandOver implements [contract.KeptState]: the successor goes on with the sessions for
// the time they have left, under the cause and the state they have, and with the user's
// opt-out. A session it does not take, of a feature it does not have, ends here through
// the manager's cancel hook with the cause Offline, before HandOver returns. A command
// still in a hook passes its session on when it ends.
func (k keptDemSession) HandOver(ctx context.Context, successor contract.KeptStateSuccessor) {
	k.s.mu.Lock()
	k.s.successor = successor
	k.s.mu.Unlock()
	k.s.passOn(hostcall.Enter(ctx))
}

// Leave implements [contract.KeptState]: the host ends every session, with the cause
// Offline, or after the command that is still in a hook. One it refuses to end is left
// for the next server or start to end. The opt-out is the user's on the appliance and
// stays with it, as the values of its attributes do.
func (k keptDemSession) Leave(ctx context.Context) {
	k.HandOver(ctx, nobody)
}

// Drop implements [contract.KeptState].
func (k keptDemSession) Drop(ctx context.Context) {
	k.Leave(ctx)
	s := k.s
	ctx = hostcall.Enter(ctx)
	tx, end := s.begin(ctx, nil)
	s.mu.Lock()
	if s.left != (demSessions{}) {
		s.left, s.keptMoved = demSessions{}, true
	}
	if s.Serves(dem.AttrOptOutState) && s.OptOutState() != dem.OptOutStateNoOptOut {
		_ = s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrOptOutState, dem.OptOutStateNoOptOut)
		s.keptMoved = true
	}
	s.optOutSet = false
	s.mu.Unlock()
	end()
	s.tellKept(ctx)
}

// passOn hands over what a closed server has, unless an operation runs, whose
// [DeviceEnergyManagementServer.release] does it then. The caller holds no lock.
func (s *DeviceEnergyManagementServer) passOn(ctx context.Context) {
	s.mu.Lock()
	successor := s.successor
	s.mu.Unlock()
	if successor == nil {
		return
	}
	next, _ := successor()
	k, known := next.(keptDemSession)
	if known && k.s == s { // it is about to be served again
		return
	}
	if !s.op.TryLock() {
		return
	}
	estate := s.settleEstate(ctx, k.s)
	defer observe.Raise(s.takePanic())
	s.op.Unlock()
	if known {
		k.s.inherit(ctx, estate)
	} else if v := (keptDemSession{s}).Value(); next != nil && v != "" {
		_ = next.Restore(ctx, v) // the opt-out is left; one that reads none has no use for it
	}
	s.tellKept(ctx) // after it: the store never misses a session that runs
}

// settleEstate ends the sessions heir does not take and gives up the others. The
// caller holds op.
func (s *DeviceEnergyManagementServer) settleEstate(ctx context.Context, heir *DeviceEnergyManagementServer) demEstate {
	tx, end := s.begin(ctx, nil)
	defer end()
	s.mu.Lock()
	defer s.mu.Unlock()
	takes := func(f dem.Feature) bool { return heir != nil && heir.HasFeature(f) }
	if s.kept.Pause != nil && !s.pauseInProgress { // its extension was refused: no timer ends it
		s.left.Pause, s.kept.Pause = s.kept.Pause, nil
	}
	if heir == nil {
		s.endLeftLocked(ctx, tx)
	}
	// untaken ends a session; one the host refuses to end is left, and asked for again.
	untaken := func(kind string, kept, left **demSession, cancel func(context.Context, *specserver.Tx, contract.Origin, dem.CauseEnum) error) {
		session := *kept
		if err := cancel(ctx, tx, contract.OriginHostSet, dem.CauseOffline); err != nil {
			*left, s.keptMoved = session, true
			logger().WarnContext(ctx, "matter.energy.session_not_ended", slog.String("kind", kind), slog.Any("err", err))
		}
	}
	if s.powerAdjustInProgress && !takes(dem.FeaturePowerAdjustment) {
		untaken("power adjustment", &s.kept.PowerAdjust, &s.left.PowerAdjust, s.cancelPowerAdjustLocked)
	}
	if s.pauseInProgress && !takes(dem.FeaturePausable) {
		untaken("pause", &s.kept.Pause, &s.left.Pause, s.cancelPauseLocked)
	}
	if s.rangeInProgress && !takes(dem.FeaturePowerRangeAdjustment) {
		untaken("power range adjustment", &s.kept.PowerRange, &s.left.PowerRange, s.cancelRangeLocked)
	}
	if heir == nil {
		return demEstate{}
	}
	e := demEstate{
		optOut: s.OptOutState(), esaState: s.EsaState(),
		capability: s.PowerAdjustmentCapability(), adjustment: s.PowerRangeAdjustment(), forecast: s.Forecast(),
		powerAdjust: runningOf(s.powerAdjustInProgress, s.powerAdjustStartUtc, &s.powerAdjustTimer),
		rng:         runningOf(s.rangeInProgress, s.rangeStartUtc, &s.rangeTimer),
		pause:       runningOf(s.pauseInProgress, 0, &s.pauseTimer),
		left:        s.left,
	}
	s.powerAdjustInProgress, s.rangeInProgress, s.pauseInProgress, s.optOutSet = false, false, false, false
	if s.kept != (demSessions{}) || s.left != (demSessions{}) {
		s.kept, s.left, s.keptMoved = demSessions{}, demSessions{}, true
	}
	return e
}

// inherit goes on with what a closed server of the place had. A session of a kind that
// runs here already, and an opt-out the host stated here, stay as they are. It calls
// no hook, so it waits for no command.
func (s *DeviceEnergyManagementServer) inherit(ctx context.Context, e demEstate) {
	tx, end := s.begin(ctx, nil)
	s.inheritIn(ctx, tx, e)
	end()
	s.tellKept(ctx)
	s.passOn(ctx) // replaced itself meanwhile
}

func (s *DeviceEnergyManagementServer) inheritIn(ctx context.Context, tx *specserver.Tx, e demEstate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := func(id datatype.AttributeID, v any) { _ = s.setLocked(ctx, tx, contract.OriginHostSet, id, v) }
	if s.Serves(dem.AttrOptOutState) && !s.optOutSet && e.optOut != s.OptOutState() {
		set(dem.AttrOptOutState, e.optOut)
		s.keptMoved = true
	}
	took, paused := false, false
	arm := func(t *heldTimer, r demRunning) {
		took = true
		if r.timer {
			t.arm(r.ctx, r.rest, s.quiesced || !s.started)
		}
	}
	if r := e.powerAdjust; r.runs && !s.powerAdjustInProgress {
		s.powerAdjustInProgress, s.powerAdjustStartUtc = true, r.start
		s.keepLocked(&s.kept.PowerAdjust, r.start)
		switch own := s.PowerAdjustmentCapability(); {
		case e.capability == nil:
		case own == nil:
			set(dem.AttrPowerAdjustmentCapability, *e.capability)
		default:
			_ = s.setCapabilityCauseLocked(ctx, tx, contract.OriginHostSet, e.capability.Cause)
		}
		arm(&s.powerAdjustTimer, r)
	}
	if r := e.rng; r.runs && !s.rangeInProgress && e.adjustment != nil {
		s.rangeInProgress, s.rangeStartUtc = true, r.start
		s.keepLocked(&s.kept.PowerRange, r.start)
		set(dem.AttrPowerRangeAdjustment, *e.adjustment)
		arm(&s.rangeTimer, r)
	}
	if r := e.pause; r.runs && !s.pauseInProgress {
		s.pauseInProgress, paused = true, true
		s.keepLocked(&s.kept.Pause, 0)
		arm(&s.pauseTimer, r)
	}
	if took && (e.esaState == dem.ESAStatePaused || e.esaState == dem.ESAStatePowerAdjustActive) {
		set(dem.AttrEsaState, e.esaState)
	}
	if f := e.forecast; paused && f != nil && s.Serves(dem.AttrForecast) {
		if own := s.Forecast(); own != nil {
			own.ForecastUpdateReason = f.ForecastUpdateReason
			f = own
		}
		_ = s.setForecastLocked(ctx, tx, contract.OriginHostSet, f)
	}
	if s.ranges == nil {
		e.left.PowerRange = nil // as in Restore
	}
	if left := s.left.or(e.left); left != s.left {
		s.left, s.keptMoved = left, true
		s.endLeftSoonLocked(ctx)
	}
}
