// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package switchserver

import (
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/datatype"
)

// recogniser turns the positions of a momentary switch into the presses its
// events tell: short and long ones, and sequences of them. It knows no clock, no
// lock and no way out: each transition answers a [verdict], the events in their
// order and what becomes of the two timers, and the [Server] carries it out.
//
// The positions a transition is handed are the switch's, which also move without
// it ([Server] gesture): a press may end, or move on, that the recogniser never
// saw begin.
//
// The events, their order and the rules beyond the cluster's text are
// matter.js's, packages/node/src/behaviors/switch/SwitchServer.ts:230-377 at
// effbe2151.
type recogniser struct {
	// multiPress tells sequences of presses (MSM). action tells the sequences
	// alone (AS): neither a ShortRelease nor the count as it goes.
	multiPress, action bool

	phase pressPhase
	// position is where the press stands, which a LongPress names.
	position uint8
	sequence pressSequence
}

// pressPhase is how far the press under way was told.
type pressPhase uint8

const (
	// phaseReleased: no press is under way.
	phaseReleased pressPhase = iota
	// phaseSilent: a press without an InitialPress, and so without a
	// ShortRelease: of a sequence that went over MultiPressMax before it, or a
	// further one of an action switch's.
	phaseSilent
	// phasePressed: its InitialPress is out.
	phasePressed
	// phaseHeld: its LongPress is out.
	phaseHeld
)

// pressSequence is a sequence of presses, each within the multi-press delay of
// the release before it.
type pressSequence struct {
	// presses counts them, 0 while no sequence runs. The press that goes over
	// MultiPressMax is the last one counted.
	presses int
	// over: that press came. The sequence ends as one of 0 presses.
	over bool
	// released is the position the last release left.
	released uint8
}

// switchEvent is an event the recogniser tells.
type switchEvent struct {
	id   datatype.EventID
	data any
}

// verdict is what a transition brings.
type verdict struct {
	events []switchEvent
	// hold is the long-press timer, gap the multi-press timer.
	hold, gap timerVerdict
}

// timerVerdict is what becomes of a timer.
type timerVerdict uint8

const (
	timerStays timerVerdict = iota
	timerStarts
	timerStops
)

func (v *verdict) tell(id datatype.EventID, data any) {
	v.events = append(v.events, switchEvent{id, data})
}

// press is the switch leaving its neutral position for position. maxPresses is
// MultiPressMax.
func (r *recogniser) press(position uint8, maxPresses int) verdict {
	v := verdict{hold: timerStarts, gap: timerStops}
	r.position, r.phase = position, phasePressed
	if r.sequence.over || r.action && r.sequence.presses > 0 {
		r.phase = phaseSilent
	} else {
		v.tell(swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: position})
	}
	if !r.multiPress || r.sequence.over {
		return v
	}
	r.sequence.presses++
	r.sequence.over = r.sequence.presses > maxPresses
	if r.sequence.presses > 1 && !r.sequence.over && !r.action {
		v.tell(swdef.EventMultiPressOngoing, swdef.MultiPressOngoingEvent{
			NewPosition: position, CurrentNumberOfPressesCounted: uint8(r.sequence.presses), //nolint:gosec // at most MultiPressMax, a uint8
		})
	}
	return v
}

// move is the switch going on to position without a release. It is no further
// press of the sequence. An action switch goes on holding, and a held press has
// told all but its release; any other press begins anew.
func (r *recogniser) move(position uint8) verdict {
	r.position = position
	if r.action || r.phase == phaseHeld {
		return verdict{}
	}
	v := verdict{hold: timerStarts}
	switch {
	case !r.sequence.over:
		r.phase = phasePressed
		v.tell(swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: position})
	case r.phase == phaseReleased:
		r.phase = phaseSilent
	}
	return v
}

// release is the switch returning from position to neutral.
func (r *recogniser) release(position uint8) verdict {
	v := verdict{hold: timerStops}
	switch {
	case r.phase == phaseHeld:
		v.tell(swdef.EventLongRelease, swdef.LongReleaseEvent{PreviousPosition: position})
	case r.phase == phasePressed && !r.action:
		v.tell(swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: position})
	}
	r.phase = phaseReleased
	if r.sequence.presses > 0 {
		r.sequence.released = position
		v.gap = timerStarts
	}
	return v
}

// held is the press having lasted the long-press delay. Only a sequence's first
// press can become a long one, and it ends the sequence, which is then not told.
func (r *recogniser) held() verdict {
	var v verdict
	if r.sequence.presses <= 1 {
		r.phase = phaseHeld
		r.sequence = pressSequence{}
		v.tell(swdef.EventLongPress, swdef.LongPressEvent{NewPosition: r.position})
	}
	return v
}

// paused is the switch having stayed released for the multi-press delay: the
// sequence is complete.
func (r *recogniser) paused() verdict {
	var v verdict
	if q := r.sequence; q.presses > 0 {
		if q.over {
			q.presses = 0
		}
		v.tell(swdef.EventMultiPressComplete, swdef.MultiPressCompleteEvent{
			PreviousPosition: q.released, TotalNumberOfPressesCounted: uint8(q.presses), //nolint:gosec // at most MultiPressMax, a uint8
		})
	}
	r.sequence = pressSequence{}
	return v
}

// reset forgets the press and the sequence.
func (r *recogniser) reset() {
	r.phase, r.sequence = phaseReleased, pressSequence{}
}
