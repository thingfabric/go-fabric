// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// wantCommands holds the grouped commands srv accepts to want.
func wantCommands(t *testing.T, what string, srv contract.ClusterServer, grouped, want []datatype.CommandID) {
	t.Helper()
	var got []datatype.CommandID
	for _, id := range srv.MatterDescribe().AcceptedCommands {
		if slices.Contains(grouped, id) {
			got = append(got, id)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s accepts the grouped commands %v, want %v", what, got, want)
	}
}

// TestGroupedMoveToByVersion: at Matter 1.7 a closure accepts GroupedMoveTo
// and answers it as MoveTo, also with a host's handler of MoveTo; not with
// Access, and not at 1.6, where Access is refused as a feature the server does
// not serve.
func TestGroupedMoveToByVersion(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	grouped := []datatype.CommandID{closuredef.CmdGroupedMoveTo}
	open, latch := closuredef.TargetPositionMoveToFullyOpen, true
	move := closuredef.GroupedMoveToRequest{Position: &open}
	access := closuredef.FeaturePositioning | closuredef.FeatureAccess

	now := &recordingHandlers{}
	srv := ready(mustServer(closure.NewControl(now.config())))
	wantCommands(t, "1.6", srv, grouped, nil)
	if _, err := srv.MatterInvoke(ctx, closuredef.CmdGroupedMoveTo, move); im.StatusOf(err) != contract.StatusUnsupportedCommand || len(now.moved) != 0 {
		t.Errorf("1.6: %v, moved %v; want UNSUPPORTED_COMMAND", err, now.moved)
	}
	if _, err := closure.NewControl(closure.ControlConfig{Version: versiontest.Profile(), Features: access, Mover: now}); !errors.Is(err, closure.ErrFeatures) {
		t.Errorf("1.6 with Access: %v, want ErrFeatures", err)
	}

	next := &recordingHandlers{}
	srv = ready(mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Of("1.7"), Mover: next})))
	wantCommands(t, "1.7", srv, grouped, grouped)
	for _, fields := range []any{move, &move} {
		if _, err := srv.MatterInvoke(ctx, closuredef.CmdGroupedMoveTo, fields); err != nil {
			t.Errorf("%T: %v", fields, err)
		}
	}
	if !slices.Equal(next.moved, []closuredef.TargetPositionEnum{open, open}) {
		t.Errorf("moved %v, want fully open twice", next.moved)
	}
	for what, fields := range map[string]any{"no field": closuredef.GroupedMoveToRequest{}, "another payload": closuredef.MoveToRequest{Position: &open}} {
		if _, err := srv.MatterInvoke(ctx, closuredef.CmdGroupedMoveTo, fields); im.StatusOf(err) != contract.StatusInvalidCommand {
			t.Errorf("%s: %v, want INVALID_COMMAND", what, err)
		}
	}
	if err := srv.SetMainState(ctx, closuredef.MainStateError); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, closuredef.CmdGroupedMoveTo, move); im.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("in an error state: %v, want INVALID_IN_STATE", err)
	}
	var host []closuredef.MoveToRequest
	if err := srv.Handle(closuredef.CmdMoveTo, func(_ context.Context, fields any) (any, error) {
		host = append(host, fields.(closuredef.MoveToRequest))
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, closuredef.CmdGroupedMoveTo, closuredef.GroupedMoveToRequest{Latch: &latch}); err != nil || len(host) != 1 || host[0].Latch != &latch {
		t.Errorf("a host's MoveTo got %+v, %v", host, err)
	}

	srv = mustServer(closure.NewControl(closure.ControlConfig{Version: versiontest.Of("1.7"), Features: access, Mover: next}))
	wantCommands(t, "1.7 with Access", srv, grouped, nil)
}

// TestGroupedDimensionCommandsByVersion: at Matter 1.7 a panel accepts
// GroupedSetTarget and GroupedStep and answers them as SetTarget and Step; not
// with Access, and not at 1.6.
func TestGroupedDimensionCommandsByVersion(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	grouped := []datatype.CommandID{cd.CmdGroupedSetTarget, cd.CmdGroupedStep}
	build := func(line string, more cd.Feature) (*closure.DimensionServer, *panel) {
		t.Helper()
		p := &panel{}
		cfg := chipPanel(p)
		cfg.Version, cfg.Features = versiontest.Of(line), cfg.Features|more
		srv, err := closure.NewDimension(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return srv, p
	}
	target, unlatch := uint16(4000), false
	set := cd.GroupedSetTargetRequest{Position: &target, Latch: &unlatch}
	step := cd.GroupedStepRequest{Direction: cd.StepDirectionDecrease, NumberOfSteps: 1}

	srv, p := build("1.6", 0)
	wantCommands(t, "1.6", srv, grouped, nil)
	if _, err := srv.MatterInvoke(ctx, cd.CmdGroupedSetTarget, set); im.StatusOf(err) != contract.StatusUnsupportedCommand || len(p.targets) != 0 {
		t.Errorf("1.6: %v, targets %v; want UNSUPPORTED_COMMAND", err, p.targets)
	}

	srv, p = build("1.7", 0)
	wantCommands(t, "1.7", srv, grouped, grouped)
	if _, err := srv.MatterInvoke(ctx, cd.CmdGroupedStep, step); im.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("a step while latched: %v, want INVALID_IN_STATE", err)
	}
	if _, err := srv.MatterInvoke(ctx, cd.CmdGroupedSetTarget, set); err != nil || len(p.targets) != 1 || *p.targets[0] != target {
		t.Errorf("GroupedSetTarget: %v, targets %v", err, p.targets)
	}
	if err := srv.SetCurrentState(ctx, &cd.DimensionStateStruct{Position: pos(target), Latch: latch(false), Speed: new(cd.ThreeLevelAutoAuto)}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, cd.CmdGroupedStep, &step); err != nil || len(p.steps) != 1 || srv.TargetState().Position.Value != 3000 {
		t.Errorf("GroupedStep: %v, steps %v, target %+v", err, p.steps, srv.TargetState())
	}
	if _, err := srv.MatterInvoke(ctx, cd.CmdGroupedSetTarget, cd.GroupedSetTargetRequest{}); im.StatusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("GroupedSetTarget without a field: %v, want INVALID_COMMAND", err)
	}
	for _, id := range grouped {
		if _, err := srv.MatterInvoke(ctx, id, nil); im.StatusOf(err) != contract.StatusInvalidCommand {
			t.Errorf("command 0x%02X without a payload: %v, want INVALID_COMMAND", id, err)
		}
	}

	srv, _ = build("1.7", cd.FeatureAccess)
	wantCommands(t, "1.7 with Access", srv, grouped, nil)
}
