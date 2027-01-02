// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

// cutOffFlow is a flow of ArmFailSafe and CommissioningComplete over a
// scripted device that counts the commands it got; hook is the host's Progress.
func cutOffFlow(t *testing.T, hook func(Step)) (f *flow, dev *cancelDevice, completes, signals *atomic.Int32) {
	t.Helper()
	completes, signals = new(atomic.Int32), new(atomic.Int32)
	dev = newCancelDevice()
	dev.onComplete = func() { completes.Add(1) }
	f, _ = newTestFlow(t, dev.handle)
	f.opts.Progress = func(_ context.Context, s Step) {
		if s.Phase == StepUncancelable {
			signals.Add(1)
			if (StepID{s.Number, s.Sub, s.Name}) != CompleteStep || s.Err != nil || s.Data != nil {
				t.Errorf("the report %+v, want the bare step %+v", s, CompleteStep)
			}
			if completes.Load() != 0 {
				t.Error("the report came after CommissioningComplete")
			}
		}
		hook(s)
	}
	f.steps = []step{armStep(f), {number: 20, sub: 1, name: StepComplete, run: f.completeCommissioning}}
	return f, dev, completes, signals
}

// TestCancelAroundTheCutOff: a cancel before the report StepUncancelable ends
// the commissioning with CommissioningComplete unsent and the report not made;
// from the report on it changes nothing.
func TestCancelAroundTheCutOff(t *testing.T) {
	t.Parallel()
	at := func(phase StepPhase, cancel func()) func(Step) {
		return func(s Step) {
			if s.Name == StepComplete && s.Phase == phase {
				cancel()
			}
		}
	}
	none := func(Step) {}
	for _, tc := range []struct {
		name string
		hook func(cancel func()) func(Step)
		// before is Options.BeforeComplete.
		before func(cancel func()) error
		want   error
	}{
		{name: "no cancel", hook: func(func()) func(Step) { return none }},
		{name: "as the step starts", hook: func(c func()) func(Step) { return at(StepStarted, c) }, want: errCallerGaveUp},
		{
			name: "in BeforeComplete", hook: func(func()) func(Step) { return none },
			before: func(c func()) error { c(); return nil }, want: errCallerGaveUp,
		},
		{
			name: "no cancel, BeforeComplete fails", hook: func(func()) func(Step) { return none },
			before: func(func()) error { return errFull }, want: errFull,
		},
		{name: "in the report", hook: func(c func()) func(Step) { return at(StepUncancelable, c) }},
		{name: "as the step ends", hook: func(c func()) func(Step) { return at(StepSucceeded, c) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			giveUp := func() { cancel(errCallerGaveUp) }
			f, dev, completes, signals := cutOffFlow(t, tc.hook(giveUp))
			if tc.before != nil {
				f.opts.BeforeComplete = func(context.Context, Result) error { return tc.before(giveUp) }
			}
			err := f.execute(ctx)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v, want %v", err, tc.want)
			}
			sent, disarmed := int32(1), int32(0)
			if tc.want != nil {
				sent, disarmed = 0, 1
			}
			if signals.Load() != sent || completes.Load() != sent || dev.expiries.Load() != disarmed {
				t.Errorf("%d reports, %d CommissioningComplete, %d disarms; want %d, %d, %d", signals.Load(), completes.Load(), dev.expiries.Load(), sent, sent, disarmed)
			}
		})
	}
}

// errFull is a store's refusal before the cut-off.
var errFull = errors.New("the store is full")

// TestCancelRacesTheCutOff: whenever a cancel from another goroutine arrives,
// the report, the command and the success come all three or not at all.
func TestCancelRacesTheCutOff(t *testing.T) {
	t.Parallel()
	for range 100 {
		ctx, cancel := context.WithCancelCause(t.Context())
		gone := make(chan struct{})
		f, _, completes, signals := cutOffFlow(t, func(s Step) {
			if s.Name == StepComplete && s.Phase == StepStarted {
				go func() { defer close(gone); cancel(errCallerGaveUp) }()
			}
		})
		err := f.execute(ctx)
		<-gone
		told := signals.Load()
		if told > 1 || completes.Load() != told || (err == nil) != (told == 1) || (err != nil && !isCancel(err)) {
			t.Fatalf("%d reports, %d CommissioningComplete, error %v", told, completes.Load(), err)
		}
	}
}
