// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package onoff_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// sinkFunc is a Sink that is a function.
type sinkFunc func(ctx context.Context, on bool) error

func (f sinkFunc) SetOnOff(ctx context.Context, on bool) error { return f(ctx, on) }

// TestASwitchWhoseQuestionIsRefused: the question a switch depends on is asked once the
// sink took the switch. Its refusal is the answer and the sink is told the former value
// again, also where it confirmed the switch by a Set. Where the sink keeps the switch,
// OnOff says so and the answer names it. A panic goes on, over a server that serves the
// next command.
func TestASwitchWhoseQuestionIsRefused(t *testing.T) {
	t.Parallel()
	errLevel, errStuck := errors.New("no such level"), errors.New("stuck")
	for name, tc := range map[string]struct {
		before          bool
		level           error
		panics          bool
		confirms, stuck bool
		sink            []bool
		on              bool
	}{
		"taken":                       {sink: []bool{true}, on: true},
		"refused":                     {level: errLevel, sink: []bool{true, false}},
		"refused, on already":         {before: true, level: errLevel, sink: []bool{true}, on: true},
		"refused, confirmed":          {level: errLevel, confirms: true, sink: []bool{true, false}},
		"refused, not switched back":  {level: errLevel, stuck: true, sink: []bool{true, false}, on: true},
		"panicked":                    {panics: true, sink: []bool{true, false}},
		"panicked, not switched back": {panics: true, stuck: true, sink: []bool{true, false}, on: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var srv *onoff.Server
			var told []bool
			srv, err := onoff.New(onoff.Config{
				Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Initial: onoffdef.Patch{OnOff: new(tc.before)},
				Sink: sinkFunc(func(ctx context.Context, on bool) error {
					told = append(told, on)
					if on && tc.confirms {
						srv.Set(ctx, true)
					}
					if !on && tc.stuck {
						return errStuck
					}
					return nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, then := onoffseam.WithThen(contract.WithSubject(t.Context(), contract.InternalSubject()), func(context.Context) error {
				if tc.panics {
					panic("the level")
				}
				return tc.level
			})
			var answer error
			p := observe.Catch(func() { _, answer = srv.MatterInvoke(ctx, onoffdef.CmdOn, nil) })
			if !then.Asked() || (p != nil) != tc.panics || !errors.Is(answer, tc.level) {
				t.Errorf("asked %t, panic %v, answer %v; want panic %t, answer %v", then.Asked(), p, answer, tc.panics, tc.level)
			}
			if srv.OnOff() != tc.on || !slices.Equal(told, tc.sink) {
				t.Errorf("OnOff %t, sink told %v; want %t, %v", srv.OnOff(), told, tc.on, tc.sink)
			}
			if _, err := srv.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), onoffdef.CmdOn, nil); err != nil || !srv.OnOff() {
				t.Errorf("the next On: %v, OnOff %t", err, srv.OnOff())
			}
		})
	}
}
