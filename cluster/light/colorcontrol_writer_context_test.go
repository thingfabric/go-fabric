// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// contextWriter is a colour writer whose calls run during, which answers them.
type contextWriter struct {
	during func(ctx context.Context) error
	calls  int
}

func (w *contextWriter) SetColor(ctx context.Context, _ ccdef.Color) error {
	w.calls++
	return w.during(ctx)
}

func (w *contextWriter) SetColorTemperatureMireds(ctx context.Context, _ uint16) error {
	w.calls++
	return w.during(ctx)
}

// TestACommandsColourEndsWithItsContext: a colour a command applies at once is written
// in one call under the command's context, also where it moves two attributes; a command
// given up during the call leaves the colour as it was.
func TestACommandsColourEndsWithItsContext(t *testing.T) {
	t.Parallel()
	features := ccdef.FeatureHueSaturation | ccdef.FeatureXy | ccdef.FeatureColorTemperature
	for name, tc := range map[string]struct {
		cmd    datatype.CommandID
		fields any
	}{
		"MoveToColorTemperature": {ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300}},
		"MoveToColor":            {ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 30000, ColorY: 20000}},
		"StepColor":              {ccdef.CmdStepColor, ccdef.StepColorRequest{StepX: 500, StepY: 700}},
		"MoveToHueAndSaturation": {ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 90, Saturation: 120}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(contract.WithSubject(t.Context(), contract.InternalSubject()))
			defer cancel()
			w := &contextWriter{during: func(ctx context.Context) error {
				cancel()
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Error("the command was cancelled, the writer's call was not")
				}
				return context.Canceled
			}}
			s, err := New(Config{Version: versiontest.Profile(), MinMireds: 153, MaxMireds: 500, InitialMireds: 250, Features: features, ManageTransitions: true})
			if err != nil {
				t.Fatal(err)
			}
			s.SetColorWriter(w)
			before := s.state()
			if _, err := s.MatterInvoke(ctx, tc.cmd, tc.fields); !errors.Is(err, context.Canceled) {
				t.Errorf("answered %v, want the writer's error", err)
			}
			if after := s.state(); after != before || w.calls != 1 {
				t.Errorf("%d calls, the state %+v, want one and %+v", w.calls, after, before)
			}
		})
	}
}

// TestAColourStepOutlivesItsCommand: the steps of a transition are written after the
// command was answered, under a context its end does not cancel.
func TestAColourStepOutlivesItsCommand(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0))
	ctx, cancel := context.WithCancel(contract.WithSubject(t.Context(), contract.InternalSubject()))
	w := &contextWriter{during: func(ctx context.Context) error { return ctx.Err() }}
	s, err := New(Config{Version: versiontest.Profile(), MinMireds: 153, MaxMireds: 500, InitialMireds: 250, Features: ccdef.FeatureColorTemperature, ManageTransitions: true, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	s.SetWriter(w)
	if _, err := s.MatterInvoke(ctx, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300, TransitionTime: 10}); err != nil {
		t.Fatal(err)
	}
	cancel()
	for range 12 {
		clk.Advance(100 * time.Millisecond)
	}
	if got := s.state().mireds; got != 300 || w.calls < 2 {
		t.Errorf("at %d mireds after %d calls, want the transition to reach 300 in steps", got, w.calls)
	}
}
