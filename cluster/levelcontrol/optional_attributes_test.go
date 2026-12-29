// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func readAttr(srv *levelcontrol.Server, id datatype.AttributeID) (any, bool) {
	return srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
}

func rate(v uint8) *spec.Nullable[uint8] { return new(spec.ValueOf(v)) }

// optionalConfigs are the three servers that can carry the two attributes, by
// what moves the level.
func optionalConfigs(tt *uint16, r *spec.Nullable[uint8]) map[string]levelcontrol.Config {
	return map[string]levelcontrol.Config{
		"held":   levelcontrol.HeldConfig{Version: versiontest.Profile(), CurrentLevel: u8(4), OnOffTransitionTime: tt, DefaultMoveRate: r},
		"native": levelcontrol.PortConfig{Version: versiontest.Profile(), Source: levelcontrol.NewNativeSource(&silentRamp{}, nil, levelcontrol.NativeConfig{}), OnOffTransitionTime: tt, DefaultMoveRate: r},
		"engine": levelcontrol.PortConfig{Version: versiontest.Profile(), Source: levelcontrol.NewNativeSource(&silentRamp{}, nil, levelcontrol.NativeConfig{}), Transitions: &levelcontrol.Transitions{}, OnOffTransitionTime: tt, DefaultMoveRate: r},
	}
}

// TestOptionalAttributesAreServedWhenConfigured: OnOffTransitionTime and
// DefaultMoveRate are in the AttributeList and readable when the configuration
// states them, null and 0 included, and absent otherwise.
func TestOptionalAttributesAreServedWhenConfigured(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		time     *uint16
		rate     *spec.Nullable[uint8]
		wantTime any
		wantRate any
	}{
		"neither":    {},
		"both":       {time: u16(20), rate: rate(5), wantTime: uint16(20), wantRate: uint8(5)},
		"0 and null": {time: u16(0), rate: new(spec.NullOf[uint8]()), wantTime: uint16(0)},
		"time alone": {time: u16(1), wantTime: uint16(1)},
	} {
		for kind, cfg := range optionalConfigs(tc.time, tc.rate) {
			t.Run(name+", "+kind, func(t *testing.T) {
				t.Parallel()
				srv := mustServer(levelcontrol.New(cfg))
				list := srv.MatterDescribe().Attributes
				for id, want := range map[datatype.AttributeID]struct {
					served bool
					value  any
				}{
					lvldef.AttrOnOffTransitionTime: {tc.time != nil, tc.wantTime},
					lvldef.AttrDefaultMoveRate:     {tc.rate != nil, tc.wantRate},
				} {
					v, ok := readAttr(srv, id)
					if ok != want.served || v != want.value || slices.Contains(list, id) != want.served {
						t.Errorf("attribute 0x%02X reads %v (%t), listed %t, want %v (%t)", id, v, ok, slices.Contains(list, id), want.value, want.served)
					}
				}
			})
		}
	}
}

// TestOptionalAttributesRefusedValues: a DefaultMoveRate of 0 is outside the
// attribute's constraint for the configuration, the host and a controller, and
// an attribute that is not served takes no value.
func TestOptionalAttributesRefusedValues(t *testing.T) {
	t.Parallel()
	if _, err := levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), DefaultMoveRate: rate(0)}); err == nil {
		t.Error("New took a DefaultMoveRate of 0")
	}
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), DefaultMoveRate: rate(5)}))
	if err := srv.SetAttributes(ctx, lvldef.Patch{DefaultMoveRate: rate(0)}); err == nil {
		t.Error("SetAttributes took a DefaultMoveRate of 0")
	}
	_, err := srv.MatterWrite(ctx, lvldef.AttrDefaultMoveRate, uint64(0))
	if st, _ := statusOf(err); st != contract.StatusConstraintError {
		t.Errorf("the write of 0: %v, want CONSTRAINT_ERROR", err)
	}
	_, err = srv.MatterWrite(ctx, lvldef.AttrOnOffTransitionTime, uint64(3))
	if st, _ := statusOf(err); st != contract.StatusUnsupportedAttribute {
		t.Errorf("the write of an attribute that is not served: %v, want UNSUPPORTED_ATTRIBUTE", err)
	}
	if v, _ := readAttr(srv, lvldef.AttrDefaultMoveRate); v != uint8(5) {
		t.Errorf("DefaultMoveRate %v after the refused writes, want 5", v)
	}
}

// TestOptionalAttributesWritten: a write that moves one of the attributes is
// reported once, one of the held value is not, the host's veto sees the stored
// form, and the next command without the field goes by the new value.
func TestOptionalAttributesWritten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version:      versiontest.Profile(),
			CurrentLevel: u8(4), ManageTransitions: true, OnOffTransitionTime: u16(0), DefaultMoveRate: new(spec.NullOf[uint8]()),
		}))
		var told []datatype.AttributeID
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes...) })
		vetoed := errors.New("vetoed")
		srv.SetBeforeWrite(func(_ context.Context, _ datatype.AttributeID, v any) error {
			if v == uint16(7) {
				return vetoed
			}
			return nil
		})
		ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
		write := func(id datatype.AttributeID, v any, want ...datatype.AttributeID) {
			t.Helper()
			told = nil
			moved, err := srv.MatterWrite(ctx, id, v)
			if err != nil || !slices.Equal(moved, want) || !slices.Equal(told, want) {
				t.Errorf("write 0x%02X = %v: moved %v, told of %v, %v; want %v", id, v, moved, told, err, want)
			}
		}
		write(lvldef.AttrOnOffTransitionTime, uint64(0))
		write(lvldef.AttrOnOffTransitionTime, uint64(20), lvldef.AttrOnOffTransitionTime)
		write(lvldef.AttrDefaultMoveRate, nil)
		write(lvldef.AttrDefaultMoveRate, uint64(50), lvldef.AttrDefaultMoveRate)
		if _, err := srv.MatterWrite(ctx, lvldef.AttrOnOffTransitionTime, uint64(7)); !errors.Is(err, vetoed) {
			t.Errorf("the vetoed write: %v", err)
		}
		wantInvoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 104, TransitionTime: nullable[uint16](nil)})
		sleep(time.Second)
		if l := level(t, srv); !within(l, 49, 59) {
			t.Errorf("CurrentLevel %d half-way, want about 54", l)
		}
		sleep(time.Second)
		wantInvoke(t, srv, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable[uint8](nil)})
		sleep(time.Second)
		if l := level(t, srv); !within(l, 50, 58) {
			t.Errorf("CurrentLevel %d a second into the move, want about 54", l)
		}
		told = nil
		if err := srv.SetAttributes(ctx, lvldef.Patch{OnOffTransitionTime: u16(30), DefaultMoveRate: rate(50)}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(told, []datatype.AttributeID{lvldef.AttrOnOffTransitionTime}) {
			t.Errorf("the host's set told of %v, want the attribute it moved", told)
		}
	})
}

// TestOptionalAttributesOnTheHandOffPath: a device that ramps by itself gets
// the attribute's time or rate where the command gives none, and the command's
// own otherwise, 0 included; a Step has no such attribute.
func TestOptionalAttributesOnTheHandOffPath(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cmd  datatype.CommandID
		req  any
		want string
	}{
		"MoveToLevel, none":          {lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: nullable[uint16](nil)}, "ramp 60 2s false"},
		"MoveToLevelWithOnOff, none": {lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: nullable[uint16](nil)}, "ramp 60 2s false"},
		"MoveToLevel, 0":             {lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: nullable(u16(0))}, "ramp 60 0s false"},
		"MoveToLevel, 5":             {lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: nullable(u16(5))}, "ramp 60 500ms false"},
		"Move, none":                 {lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable[uint8](nil)}, "ramp 0 2s false"},
		"MoveWithOnOff, 10":          {lvldef.CmdMoveWithOnOff, lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(10))}, "ramp 0 1s false"},
		"Step, none":                 {lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 5, TransitionTime: nullable[uint16](nil)}, "ramp 15 0s false"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dev := &silentRamp{}
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
				Version: versiontest.Profile(),
				Source:  levelcontrol.NewNativeSource(dev, nil, levelcontrol.NativeConfig{}), OnOffTransitionTime: u16(20), DefaultMoveRate: rate(5),
			}))
			wantInvoke(t, srv, tc.cmd, tc.req)
			if !slices.Equal(dev.log, []string{tc.want}) {
				t.Errorf("the device got %q, want %q", dev.log, tc.want)
			}
		})
	}
}
