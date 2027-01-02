// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
)

// TestFlowProgress: Options.Progress hears every step started and then
// its result — Success and Stop as succeeded, Skipped as skipped, a
// Failure without an error as failed (ControllerCommissioningFlow.ts:179-184
// at 2fc8945be) — a recoverable error as failed with the flow going on
// (:459-464), and a terminating status error as failed with the
// CommissioningError the flow returns (:468-491).
func TestFlowProgress(t *testing.T) {
	t.Parallel()
	dev := &failsafeDevice{}
	f, _ := newTestFlow(t, dev.handle)
	var got []string
	var steps []Step
	f.opts.Progress = func(_ context.Context, s Step) {
		steps = append(steps, s)
		got = append(got, fmt.Sprintf("%d.%d %s %s %v", s.Number, s.Sub, s.Name, s.Phase, s.Err != nil))
	}
	status := &interaction.StatusError{Status: contract.StatusFailure}
	f.steps = []step{
		{number: 0, sub: 1, name: "ok", run: func(context.Context) (stepResult, error) { return stepSuccess, nil }},
		{number: 8, sub: 2, name: "skip", run: func(context.Context) (stepResult, error) { return stepSkipped, nil }},
		{number: 10, sub: 2, name: "recoverable", run: func(context.Context) (stepResult, error) { return 0, newError(errRecoverable, "continue", nil) }},
		{number: 11, sub: 1, name: "failure", run: func(context.Context) (stepResult, error) { return stepFailure, nil }},
		{number: 15, sub: 1, name: "status", run: func(context.Context) (stepResult, error) { return 0, status }},
		{number: 20, sub: 1, name: "never", run: func(context.Context) (stepResult, error) { return stepSuccess, nil }},
	}
	err := f.execute(context.Background())
	want := []string{
		"0.1 ok started false", "0.1 ok succeeded false",
		"8.2 skip started false", "8.2 skip skipped false",
		"10.2 recoverable started false", "10.2 recoverable failed true",
		"11.1 failure started false", "11.1 failure failed false",
		"15.1 status started false", "15.1 status failed true",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("progress %q,\nwant %q", got, want)
	}
	if last := steps[len(steps)-1]; err == nil || !errors.Is(err, last.Err) || !errors.Is(last.Err, ErrCommissioning) {
		t.Errorf("returned %v, reported %v", err, last.Err)
	}

	f, _ = newTestFlow(t, dev.handle)
	got = nil
	f.opts.Progress = func(_ context.Context, s Step) { got = append(got, fmt.Sprintf("%d.%d %s", s.Number, s.Sub, s.Phase)) }
	f.steps = []step{{number: 18, sub: 1, name: "Reconnect", run: func(context.Context) (stepResult, error) { return stepStop, nil }}}
	if err := f.execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"18.1 started", "18.1 succeeded"}; !slices.Equal(got, want) {
		t.Fatalf("stop: %q, want %q", got, want)
	}
}

// TestStepPhaseNames: the phases' names, as a UI shows them.
func TestStepPhaseNames(t *testing.T) {
	t.Parallel()
	want := []string{"unknown", "started", "succeeded", "failed", "skipped", "uncancelable", "unknown"}
	for p := range want {
		if got := StepPhase(p).String(); got != want[p] {
			t.Errorf("phase %d: %q, want %q", p, got, want[p])
		}
	}
	var got []Step
	DiscoveryStep.Report(context.Background(), func(_ context.Context, s Step) { got = append(got, s) }, StepStarted, nil)
	DiscoveryStep.Report(context.Background(), nil, StepStarted, nil)
	if len(got) != 1 || got[0].Number != 2 || got[0].Sub != 1 || got[0].Name != StepDiscovery {
		t.Fatalf("the search step reported as %+v", got)
	}
}
