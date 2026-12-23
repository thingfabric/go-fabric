// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate

import (
	"context"
	"errors"
	"fmt"
	"slices"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
)

// Every host change of the state goes through [Server.move]: it changes a
// copy under the server's lock by the rules below, swaps the copy in when
// they accept it, and reports what differs, once. The setters and
// [Server.SetAttributes] state the change only, so a rule is written once
// and a refused change leaves the state as it was.
//
// ctx is the host's: each setter enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners and the event emitter see the entered context.
// No setter is abortable.

// held is a copy of the state.
func (s *Server) held() opState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// move enters ctx, the host's, applies change to the state and reports what
// it changed: as a command's when that command handed the host ctx, as the
// host's otherwise (internal/changetx.EnterHost). change runs with mu held; its error refuses all of it.
func (s *Server) move(ctx context.Context, change func(next *opState) error) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	s.mu.Lock()
	prev := s.st
	next := prev
	if err := change(&next); err != nil {
		s.mu.Unlock()
		return err
	}
	s.st = next
	if !equalPtr(prev.countdown, next.countdown) {
		s.countOrigin = origin
	}
	s.mu.Unlock()
	return s.report(ctx, origin, prev, next)
}

// report tells what differs between prev and next as one commit: the
// DataVersion advances once and the listeners hear one change of origin.
// CountdownTime goes to the change listeners at once and on the wire through
// its throttle. The
// OperationalError event follows when the error changed to one, as matter.js
// reacts to operationalError$Changed. A server outside the topology has no
// event log to record in: the state stands and the event is dropped, as
// alarmbase's SetState drops its Notify.
func (s *Server) report(ctx context.Context, origin contract.Origin, prev, next opState) error {
	var changed []datatype.AttributeID
	if (prev.phases == nil) != (next.phases == nil) || !slices.Equal(prev.phases, next.phases) {
		changed = append(changed, opdef.AttrPhaseList)
	}
	if !equalPtr(prev.currentPhase, next.currentPhase) {
		changed = append(changed, opdef.AttrCurrentPhase)
	}
	if prev.state != next.state {
		changed = append(changed, opdef.AttrOperationalState)
	}
	if prev.opError != next.opError {
		changed = append(changed, opdef.AttrOperationalError)
	}
	tx := changetx.Begin(ctx, &s.AttributeChanges)
	if len(changed) > 0 {
		tx.Before(s, s.bump)
		tx.NotifyFrom(ctx, origin, changed...)
	}
	if !equalPtr(prev.countdown, next.countdown) {
		tx.Before(s, s.bump)
		tx.ChangedFrom(ctx, origin, opdef.AttrCountdownTime)
		tx.After(func() { s.quiet.Changed(ctx, prev.countdown == nil, next.countdown == nil) })
	}
	tx.Close()
	if prev.opError == next.opError || next.opError.ID == ErrorNoError {
		return nil
	}
	if err := s.EmitEvent(ctx, opdef.EventOperationalError, s.v.gen.errorEvent(next.opError)); !errors.Is(err, specserver.ErrNotMounted) {
		return err
	}
	return nil
}

// bump advances the DataVersion once.
func (s *Server) bump() { s.tracker().Bump() }

// equalPtr compares two nullable values.
func equalPtr[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// clonePtr is a pointer of its own to what p points to; nil for nil.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// setState moves OperationalState to a state of list. Leaving Error clears
// a pending OperationalError to NoError (matter.js OperationalStateServer
// #assertOperationalState).
func (o *opState) setState(list []StateEntry, st State) error {
	if !slices.ContainsFunc(list, func(e StateEntry) bool { return e.ID == st }) {
		return fmt.Errorf("%w: 0x%02X", ErrStateNotListed, uint8(st))
	}
	if o.state == StateError && o.opError.ID != ErrorNoError && st != StateError {
		o.opError = ErrorState{}
	}
	o.state = st
	return nil
}

// setError sets OperationalError. A new error also moves the state to
// Error (matter.js OperationalStateServer #handleOperationalError); the
// error held already moves nothing.
func (o *opState) setError(v variant, e ErrorState) error {
	if err := v.checkErrorState(e); err != nil {
		return err
	}
	if o.opError == e {
		return nil
	}
	o.opError = e
	if e.ID != ErrorNoError {
		o.state = StateError
	}
	return nil
}

// setPhases replaces PhaseList and CurrentPhase together. A derivation with
// a closed set of phases takes no other: matter.js holds
// OvenCavityOperationalState's list to it when the server starts
// (OvenCavityOperationalStateServer.ts:24, :35-46 at effbe2151), this module
// on every host change too (BD-Matter-OperationalStateRulesInServer).
func (o *opState) setPhases(v variant, phases []string, current *uint8) error {
	if err := checkPhases(phases, current); err != nil {
		return err
	}
	for _, p := range phases {
		if v.phases != nil && !slices.Contains(v.phases, p) {
			return fmt.Errorf("%w: %q", ErrPhaseNotAllowed, p)
		}
	}
	o.phases, o.currentPhase = slices.Clone(phases), syncedPhase(phases, current)
	return nil
}

// setPhase moves CurrentPhase within the PhaseList (#assertCurrentPhase):
// null when the list is null or empty, an index into it otherwise.
func (o *opState) setPhase(current *uint8) error {
	n := len(o.phases)
	if (n == 0) != (current == nil) || current != nil && int(*current) >= n {
		return fmt.Errorf("%w: %v for %d phases", ErrCurrentPhase, current, n)
	}
	o.currentPhase = clonePtr(current)
	return nil
}

// setCountdown sets CountdownTime of a server that serves it.
func (o *opState) setCountdown(served bool, seconds *uint32) error {
	if !served || seconds != nil && *seconds > CountdownTimeMax {
		return ErrCountdownTime
	}
	o.countdown = clonePtr(seconds)
	return nil
}

// SetOperationalState moves OperationalState. The state must be listed, and
// leaving Error clears a pending OperationalError to NoError, as matter.js's
// OperationalStateServer #assertOperationalState. ctx is the host's,
// entered: the call is not abortable, and the listeners see it.
func (s *Server) SetOperationalState(ctx context.Context, st State) error {
	return s.move(ctx, func(next *opState) error { return next.setState(s.states, st) })
}

// SetOperationalError sets OperationalError. A new error moves
// OperationalState to Error, and its event follows the change
// (matter.js's OperationalStateServer #handleOperationalError); the event is
// dropped while the server is not in the topology. ctx is the host's,
// entered as [Server.SetOperationalState] enters it.
func (s *Server) SetOperationalError(ctx context.Context, e ErrorState) error {
	return s.move(ctx, func(next *opState) error { return next.setError(s.v, e) })
}

// SetPhaseList replaces PhaseList (nil is null) and CurrentPhase together,
// so the pair is never inconsistent in between. For a null or empty list
// CurrentPhase becomes null whatever current says
// (#syncCurrentPhaseWithPhaseList); for a non-empty one it must index the
// list (#assertCurrentPhase). OvenCavityOperationalState takes
// [OvenCavityPhases] only ([ErrPhaseNotAllowed]). ctx is the host's, entered
// as [Server.SetOperationalState] enters it.
func (s *Server) SetPhaseList(ctx context.Context, phases []string, current *uint8) error {
	return s.move(ctx, func(next *opState) error { return next.setPhases(s.v, phases, current) })
}

// SetCurrentPhase moves CurrentPhase within the current PhaseList
// (#assertCurrentPhase): null when the list is null or empty, an index
// into it otherwise. ctx is the host's, entered as
// [Server.SetOperationalState] enters it.
func (s *Server) SetCurrentPhase(ctx context.Context, current *uint8) error {
	return s.move(ctx, func(next *opState) error { return next.setPhase(current) })
}

// SetCountdownTime sets CountdownTime (nil is null). The value is read
// back at once, the DataVersion advances at once and the change listeners
// (the host's OnChanged) see it at once, but on the wire a change is
// reported as matter.js reports its "Q"
// quality: at once from or to null, otherwise at most once a second, with
// the latest value (see [cluster.Quieter]; the throttle is the
// QuietEvent's `online` view only, Events.ts:269-296 at effbe2151). The server applies matter.js's
// throttle, not the specification's fuller list of when a countdown change
// is reportable — matter.js's RvcOperationalStateServer notes the same
// gap. ctx is the host's, entered as [Server.SetOperationalState] enters
// it; a report the throttle defers goes out under it as well.
func (s *Server) SetCountdownTime(ctx context.Context, seconds *uint32) error {
	return s.move(ctx, func(next *opState) error { return next.setCountdown(s.countOn, seconds) })
}
