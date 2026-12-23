// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package onoff_test

import (
	"context"
	"slices"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// TestSwitchRunsTheLogicWhateverTheFeatures: Switch is matter.js's
// OnOffServer.on() / off() as LevelControl's coupling calls them
// (LevelControlServer.ts:703-716, :756 at effbe2151), which run whatever the
// features: an OFFONLY server, whose On command answers
// UNSUPPORTED_COMMAND, is switched on and off through its Sink, and a
// host's handler for the command is not run.
func TestSwitchRunsTheLogicWhateverTheFeatures(t *testing.T) {
	f := newFixture(t, onoffdef.FeatureOffOnly, onoffdef.Patch{})
	if err := f.invoke(onoffdef.CmdOn, nil); specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Fatalf("On with OFFONLY: %v, want UNSUPPORTED_COMMAND", err)
	}
	handled := 0
	if err := f.srv.Handle(onoffdef.CmdOff, func(context.Context, any) (any, error) {
		handled++
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if err := f.srv.Switch(ctx, true); err != nil {
		t.Fatalf("Switch(on): %v", err)
	}
	if !f.read(onoffdef.AttrOnOff).(bool) {
		t.Error("OnOff false after Switch(on)")
	}
	if err := f.srv.Switch(ctx, false); err != nil {
		t.Fatalf("Switch(off): %v", err)
	}
	if f.read(onoffdef.AttrOnOff).(bool) {
		t.Error("OnOff true after Switch(off)")
	}
	f.sink.mu.Lock()
	calls := slices.Clone(f.sink.calls)
	f.sink.mu.Unlock()
	if !slices.Equal(calls, []bool{true, false}) || handled != 0 {
		t.Errorf("sink %v, handler runs %d; want [true false] and none", calls, handled)
	}
}
