// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol

import (
	"context"
	"errors"
	"slices"
	"testing"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// settablePort is a LevelSource that keeps Options and OnLevel, and refuses the
// calls the test says.
type settablePort struct {
	lvldef.LevelSource
	options                 lvldef.OptionsBitmap
	onLevel                 *uint8
	refuseLevel, refuseUndo error
}

func (p *settablePort) CurrentLevel(context.Context) (uint8, bool)   { return 10, true }
func (p *settablePort) Options(context.Context) lvldef.OptionsBitmap { return p.options }
func (p *settablePort) OnLevel(context.Context) (level uint8, notNull bool) {
	return levelOf(p.onLevel)
}

func (p *settablePort) SetOptions(_ context.Context, o lvldef.OptionsBitmap) error {
	if o == 0 && p.refuseUndo != nil {
		return p.refuseUndo
	}
	p.options = o
	return nil
}

func (p *settablePort) SetOnLevel(_ context.Context, level *uint8) error {
	if p.refuseLevel != nil {
		return p.refuseLevel
	}
	p.onLevel = clonePtr(level)
	return nil
}

// TestSetOverAPortTellsWhatThePortKept: a set over a port tells what the port took:
// a changed OnLevel, also to and from null, and nothing for the value it had. When
// the port refuses a part of the set and then the undo of another, the set's error
// has both and the attribute that stayed changed is told, for no read would
// otherwise be asked for.
func TestSetOverAPortTellsWhatThePortKept(t *testing.T) {
	t.Parallel()
	port := &settablePort{}
	s := mustServer(New(PortConfig{Version: versiontest.Profile(), Features: lvldef.FeatureLighting, Source: port}))
	var told []datatype.AttributeID
	s.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes...) })
	is := func(when string, want ...datatype.AttributeID) {
		t.Helper()
		if !slices.Equal(told, want) {
			t.Errorf("%s: told %v, want %v", when, told, want)
		}
		told = nil
	}
	for _, set := range []struct {
		when string
		to   any
		want []datatype.AttributeID
	}{
		{"null to 5", uint8(5), []datatype.AttributeID{lvldef.AttrOnLevel}},
		{"5 again", uint8(5), nil},
		{"5 to 6", uint8(6), []datatype.AttributeID{lvldef.AttrOnLevel}},
		{"6 to null", nil, []datatype.AttributeID{lvldef.AttrOnLevel}},
	} {
		if err := s.SetAttributes(t.Context(), specbase.Values{lvldef.AttrOnLevel: set.to}); err != nil {
			t.Fatalf("%s: %v", set.when, err)
		}
		is(set.when, set.want...)
	}
	port.refuseLevel, port.refuseUndo = errors.New("no level"), errors.New("no way back")
	err := s.SetAttributes(t.Context(), specbase.Values{lvldef.AttrOptions: OptionExecuteIfOff, lvldef.AttrOnLevel: uint8(7)})
	if !errors.Is(err, port.refuseLevel) || !errors.Is(err, port.refuseUndo) {
		t.Errorf("the refused set = %v, want both refusals", err)
	}
	is("the undo refused", lvldef.AttrOptions)
}
