// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package pairsignal

import "testing"

func TestSinkEmit(t *testing.T) {
	var nilSink Sink
	nilSink.Emit(Event{Kind: Command}) // a nil sink records nothing and does not panic
	var got []Event
	s := Sink(func(e Event) { got = append(got, e) })
	s.Emit(Event{Kind: FailSafeEnded, Cause: FailSafeTimer})
	if len(got) != 1 || got[0].Kind != FailSafeEnded || got[0].Cause != FailSafeTimer {
		t.Fatalf("got %+v", got)
	}
}
