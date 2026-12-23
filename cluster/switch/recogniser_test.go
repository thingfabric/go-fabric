// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package switchserver

import (
	"reflect"
	"testing"

	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
)

// TestRecogniserTransitions: from each phase and sequence, what an input tells,
// does to the timers and leaves. MultiPressMax is 2; the press under way stands
// on position 1, the last release was from 2.
func TestRecogniserTransitions(t *testing.T) {
	t.Parallel()
	const release, press1, press3, move3, held, paused = "release", "press 1", "press 3", "move 3", "held", "paused"
	apply := func(r *recogniser, input string) verdict {
		switch input {
		case release:
			return r.release(1)
		case press1:
			return r.press(1, 2)
		case press3:
			return r.press(3, 2)
		case move3:
			return r.move(3)
		case held:
			return r.held()
		}
		return r.paused()
	}
	var (
		initial1 = switchEvent{swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: 1}}
		initial3 = switchEvent{swdef.EventInitialPress, swdef.InitialPressEvent{NewPosition: 3}}
		long1    = switchEvent{swdef.EventLongPress, swdef.LongPressEvent{NewPosition: 1}}
		short1   = switchEvent{swdef.EventShortRelease, swdef.ShortReleaseEvent{PreviousPosition: 1}}
		longRel1 = switchEvent{swdef.EventLongRelease, swdef.LongReleaseEvent{PreviousPosition: 1}}
		ongoing2 = switchEvent{swdef.EventMultiPressOngoing, swdef.MultiPressOngoingEvent{NewPosition: 3, CurrentNumberOfPressesCounted: 2}}
		complete = func(n uint8) switchEvent {
			return switchEvent{swdef.EventMultiPressComplete, swdef.MultiPressCompleteEvent{PreviousPosition: 2, TotalNumberOfPressesCounted: n}}
		}
	)
	none := pressSequence{}
	one, two, over := pressSequence{presses: 1, released: 2}, pressSequence{presses: 2, released: 2}, pressSequence{presses: 3, over: true, released: 2}
	from := func(s pressSequence, released uint8) pressSequence { s.released = released; return s }

	for _, tc := range []struct {
		name          string
		multi, action bool
		phase         pressPhase
		sequence      pressSequence
		input         string
		events        []switchEvent
		hold, gap     timerVerdict
		wantPhase     pressPhase
		wantSequence  pressSequence
	}{
		// Single presses.
		{"a press", false, false, phaseReleased, none, press1, []switchEvent{initial1}, timerStarts, timerStops, phasePressed, none},
		{"a move of a told press", false, false, phasePressed, none, move3, []switchEvent{initial3}, timerStarts, timerStays, phasePressed, none},
		{"a move of a press not seen", false, false, phaseReleased, none, move3, []switchEvent{initial3}, timerStarts, timerStays, phasePressed, none},
		{"a move after LongPress", false, false, phaseHeld, none, move3, nil, timerStays, timerStays, phaseHeld, none},
		{"a release of a told press", false, false, phasePressed, none, release, []switchEvent{short1}, timerStops, timerStays, phaseReleased, none},
		{"a release after LongPress", false, false, phaseHeld, none, release, []switchEvent{longRel1}, timerStops, timerStays, phaseReleased, none},
		{"a release of a press not seen", false, false, phaseReleased, none, release, nil, timerStops, timerStays, phaseReleased, none},
		{"a press held", false, false, phasePressed, none, held, []switchEvent{long1}, timerStays, timerStays, phaseHeld, none},
		{"a press after one whose release was not seen", false, false, phaseHeld, none, press3, []switchEvent{initial3}, timerStarts, timerStops, phasePressed, none},

		// Sequences.
		{"the first press", true, false, phaseReleased, none, press1, []switchEvent{initial1}, timerStarts, timerStops, phasePressed, pressSequence{presses: 1}},
		{"the second press", true, false, phaseReleased, one, press3, []switchEvent{initial3, ongoing2}, timerStarts, timerStops, phasePressed, two},
		{"the press over the maximum", true, false, phaseReleased, two, press3, []switchEvent{initial3}, timerStarts, timerStops, phasePressed, over},
		{"a press after it", true, false, phaseReleased, over, press3, nil, timerStarts, timerStops, phaseSilent, over},
		{"a move within a sequence", true, false, phasePressed, two, move3, []switchEvent{initial3}, timerStarts, timerStays, phasePressed, two},
		{"a move of the press over the maximum", true, false, phasePressed, over, move3, nil, timerStarts, timerStays, phasePressed, over},
		{"a move of a silent press", true, false, phaseSilent, over, move3, nil, timerStarts, timerStays, phaseSilent, over},
		{"a move of a press not seen, over the maximum", true, false, phaseReleased, over, move3, nil, timerStarts, timerStays, phaseSilent, over},
		{"a release within a sequence", true, false, phasePressed, two, release, []switchEvent{short1}, timerStops, timerStarts, phaseReleased, from(two, 1)},
		{"a release of a silent press", true, false, phaseSilent, over, release, nil, timerStops, timerStarts, phaseReleased, from(over, 1)},
		{"a release after the LongPress that ended the sequence", true, false, phaseHeld, none, release, []switchEvent{longRel1}, timerStops, timerStays, phaseReleased, none},
		{"the first press held", true, false, phasePressed, one, held, []switchEvent{long1}, timerStays, timerStays, phaseHeld, none},
		{"the second press held", true, false, phasePressed, two, held, nil, timerStays, timerStays, phasePressed, two},
		{"a silent press held", true, false, phaseSilent, over, held, nil, timerStays, timerStays, phaseSilent, over},
		{"a pause after one press", true, false, phaseReleased, one, paused, []switchEvent{complete(1)}, timerStays, timerStays, phaseReleased, none},
		{"a pause after two", true, false, phaseReleased, two, paused, []switchEvent{complete(2)}, timerStays, timerStays, phaseReleased, none},
		{"a pause over the maximum", true, false, phaseReleased, over, paused, []switchEvent{complete(0)}, timerStays, timerStays, phaseReleased, none},
		{"a pause without a sequence", true, false, phaseReleased, none, paused, nil, timerStays, timerStays, phaseReleased, none},

		// Action switches.
		{"action: the first press", true, true, phaseReleased, none, press1, []switchEvent{initial1}, timerStarts, timerStops, phasePressed, pressSequence{presses: 1}},
		{"action: the second press", true, true, phaseReleased, one, press3, nil, timerStarts, timerStops, phaseSilent, two},
		{"action: the press over the maximum", true, true, phaseReleased, two, press3, nil, timerStarts, timerStops, phaseSilent, over},
		{"action: a move", true, true, phasePressed, one, move3, nil, timerStays, timerStays, phasePressed, one},
		{"action: a release", true, true, phasePressed, one, release, nil, timerStops, timerStarts, phaseReleased, from(one, 1)},
		{"action: a release of a further press", true, true, phaseSilent, two, release, nil, timerStops, timerStarts, phaseReleased, from(two, 1)},
		{"action: a release after LongPress", true, true, phaseHeld, none, release, []switchEvent{longRel1}, timerStops, timerStays, phaseReleased, none},
		{"action: the first press held", true, true, phasePressed, one, held, []switchEvent{long1}, timerStays, timerStays, phaseHeld, none},
		{"action: a further press held", true, true, phaseSilent, two, held, nil, timerStays, timerStays, phaseSilent, two},
	} {
		r := recogniser{multiPress: tc.multi, action: tc.action, phase: tc.phase, position: 1, sequence: tc.sequence}
		got := apply(&r, tc.input)
		if want := (verdict{tc.events, tc.hold, tc.gap}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, want)
		}
		if r.phase != tc.wantPhase || r.sequence != tc.wantSequence {
			t.Errorf("%s: left phase %d, %+v; want %d, %+v", tc.name, r.phase, r.sequence, tc.wantPhase, tc.wantSequence)
		}
		r.reset()
		if r.phase != phaseReleased || r.sequence != none {
			t.Errorf("%s: reset left phase %d, %+v", tc.name, r.phase, r.sequence)
		}
	}
}

// TestRecogniserHeldPosition: a LongPress names the position a move went on to.
func TestRecogniserHeldPosition(t *testing.T) {
	t.Parallel()
	r := recogniser{multiPress: true, action: true}
	r.press(1, 2)
	r.move(3)
	if got, want := r.held().events, []switchEvent{{swdef.EventLongPress, swdef.LongPressEvent{NewPosition: 3}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("held after a move: %+v, want %+v", got, want)
	}
}
