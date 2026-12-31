// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// typedOnOff is the endpoint's On/Off state a held server couples to: it
// reports its changes, as onoff.Server does.
type typedOnOff struct {
	mu      sync.Mutex
	on      bool
	origin  contract.Origin // of the changes it reports; zero is OriginUnknown
	changes cluster.AttributeChanges
}

func (o *typedOnOff) OnOff() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.on
}

func (o *typedOnOff) SetOnOff(_ context.Context, on bool) error {
	o.mu.Lock()
	changed := o.on != on
	o.on = on
	o.mu.Unlock()
	if changed {
		o.changes.NotifyUnstated(context.Background(), o.origin, 0x0000)
	}
	return nil
}

func (o *typedOnOff) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	return o.changes.OnAttributeChange(cb)
}

func heldServer(t *testing.T, onOff *typedOnOff) (typed *lvldef.Server, srv *levelcontrol.Server) {
	t.Helper()
	cfg := levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, Clock: clocktest.New(time.Unix(0, 0))}
	if onOff != nil {
		cfg.OnOff = onOff
	}
	srv, err := levelcontrol.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return wrapseam.Wrap[lvldef.Server](srv), srv
}

func levelOf(st lvldef.State) int {
	if st.CurrentLevel == nil {
		return -1
	}
	return int(*st.CurrentLevel)
}

// TestHeldTypedSetGetOnChanged sets the held server's state through the
// typed server and reads it back; the change is reported.
func TestHeldTypedSetGetOnChanged(t *testing.T) {
	t.Parallel()
	s, _ := heldServer(t, nil)
	var changed [][]datatype.AttributeID
	defer s.OnChanged(func(_ context.Context, _ lvldef.State, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids)
	})()

	if err := s.Set(context.Background(), lvldef.Patch{CurrentLevel: ptr(spec.ValueOf(uint8(100))), OnLevel: ptr(spec.ValueOf(uint8(50)))}); err != nil {
		t.Fatal(err)
	}
	st := s.Get(context.Background())
	if levelOf(st) != 100 || st.OnLevel == nil || *st.OnLevel != 50 || st.MinLevel != 1 || st.MaxLevel != 254 {
		t.Errorf("state %+v", st)
	}
	var all []datatype.AttributeID
	for _, ids := range changed {
		all = append(all, ids...)
	}
	if !slices.Contains(all, lvldef.AttrCurrentLevel) || !slices.Contains(all, lvldef.AttrOnLevel) {
		t.Errorf("changes %v", changed)
	}
	// MinLevel is fixed by the feature selection; RemainingTime derived.
	if err := s.Set(context.Background(), lvldef.Patch{MinLevel: ptr(uint8(5))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("MinLevel 5: %v", err)
	}
	if err := s.Set(context.Background(), lvldef.Patch{RemainingTime: ptr(uint16(5))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("RemainingTime: %v", err)
	}
	// All or nothing: a refused value leaves the other one unset.
	if err := s.Set(context.Background(), lvldef.Patch{CurrentLevel: ptr(spec.ValueOf(uint8(30))), MinLevel: ptr(uint8(5))}); err == nil || levelOf(s.Get(context.Background())) != 100 {
		t.Errorf("a refused patch: %v, level %d", err, levelOf(s.Get(context.Background())))
	}
}

// TestHeldServerRunsTheCommands runs MoveToLevel (generated request, value
// and pointer) and MoveToLevelWithOnOff on the held server: the level moves
// at once (matter.js's default, no managed transitions) and the "with
// On/Off" form switches the endpoint on, a change OnLevel does not follow.
func TestHeldServerRunsTheCommands(t *testing.T) {
	t.Parallel()
	onOff := &typedOnOff{on: true}
	s, srv := heldServer(t, onOff)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200}); err != nil {
		t.Fatal(err)
	}
	if levelOf(s.Get(context.Background())) != 200 {
		t.Fatalf("MoveToLevel: level %d", levelOf(s.Get(context.Background())))
	}
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, &lvldef.MoveToLevelRequest{Level: 120}); err != nil || levelOf(s.Get(context.Background())) != 120 {
		t.Fatalf("MoveToLevel by pointer: %v, level %d", err, levelOf(s.Get(context.Background())))
	}

	// Off, OnLevel 80: MoveToLevelWithOnOff to 150 switches on, a change
	// that does not apply OnLevel, and ends at 150.
	_ = onOff.SetOnOff(ctx, false)
	if err := s.Set(context.Background(), lvldef.Patch{OnLevel: ptr(spec.ValueOf(uint8(80)))}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 150}); err != nil {
		t.Fatal(err)
	}
	if !onOff.OnOff() || levelOf(s.Get(context.Background())) != 150 {
		t.Errorf("MoveToLevelWithOnOff: on %t, level %d", onOff.OnOff(), levelOf(s.Get(context.Background())))
	}
}

// TestHeldServerFollowsOnOff is matter.js handleOnOffChange: the endpoint
// turning on moves CurrentLevel to a non-null OnLevel; a null OnLevel
// leaves it.
func TestHeldServerFollowsOnOff(t *testing.T) {
	t.Parallel()
	onOff := &typedOnOff{}
	s, _ := heldServer(t, onOff)
	ctx := context.Background()
	if err := s.Set(context.Background(), lvldef.Patch{CurrentLevel: ptr(spec.ValueOf(uint8(10)))}); err != nil {
		t.Fatal(err)
	}
	_ = onOff.SetOnOff(ctx, true)
	if levelOf(s.Get(context.Background())) != 10 {
		t.Errorf("null OnLevel: level %d", levelOf(s.Get(context.Background())))
	}
	_ = onOff.SetOnOff(ctx, false)
	if err := s.Set(context.Background(), lvldef.Patch{OnLevel: ptr(spec.ValueOf(uint8(90)))}); err != nil {
		t.Fatal(err)
	}
	_ = onOff.SetOnOff(ctx, true)
	if levelOf(s.Get(context.Background())) != 90 {
		t.Errorf("OnLevel 90: level %d", levelOf(s.Get(context.Background())))
	}
}

// TestHeldTypedHandleEmitOnWrite: a host handler replaces the server's
// own MoveToLevel (the level stays) and nil hands it back; LevelControl
// has no event; OnWrite vetoes a controller's write.
func TestHeldTypedHandleEmitOnWrite(t *testing.T) {
	t.Parallel()
	s, srv := heldServer(t, nil)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var got []lvldef.MoveToLevelRequest
	if err := s.HandleMoveToLevel(func(_ context.Context, req lvldef.MoveToLevelRequest) (struct{}, error) {
		got = append(got, req)
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 77}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Level != 77 || levelOf(s.Get(context.Background())) != -1 {
		t.Errorf("host handler saw %v, level %d", got, levelOf(s.Get(context.Background())))
	}
	if err := s.HandleMoveToLevel(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 77}); err != nil || levelOf(s.Get(context.Background())) != 77 {
		t.Errorf("handed back: %v, level %d", err, levelOf(s.Get(context.Background())))
	}
	if err := srv.Handle(0x7F, nil); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("an unaccepted command: %v", err)
	}
	if err := srv.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event LevelControl does not define: %v", err)
	}

	refusal := errors.New("not now")
	if err := s.OnWrite(func(_ context.Context, next lvldef.State, attrID datatype.AttributeID) error {
		if attrID == lvldef.AttrOnLevel && next.OnLevel != nil && *next.OnLevel > 100 {
			return refusal
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOnLevel, uint64(150)); !errors.Is(err, refusal) {
		t.Errorf("a vetoed write: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOnLevel, uint64(60)); err != nil {
		t.Errorf("an allowed write: %v", err)
	}
	if st := s.Get(context.Background()); st.OnLevel == nil || *st.OnLevel != 60 {
		t.Errorf("OnLevel %v", st.OnLevel)
	}
	// A write of the held value calls no veto and changes nothing: the veto
	// sits behind the comparison.
	calls := 0
	if err := s.OnWrite(func(context.Context, lvldef.State, datatype.AttributeID) error { calls++; return refusal }); err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct {
		attr datatype.AttributeID
		v    any
	}{{lvldef.AttrOnLevel, uint64(60)}, {lvldef.AttrOptions, uint64(0)}} {
		e := serve(t, srv)
		before := e.version()
		if changed, err := e.write(ctx, w.attr, w.v); err != nil || changed || e.version() != before {
			t.Errorf("held 0x%04X: changed %v err %v version %d → %d", w.attr, changed, err, before, e.version())
		}
	}
	if calls != 0 {
		t.Errorf("the veto heard %d writes of the held value", calls)
	}
}

// TestPortServerDoesNotHoldCurrentLevel: over a host's LevelSource the
// level is the port's, so the host's Set of CurrentLevel is refused.
func TestPortServerDoesNotHoldCurrentLevel(t *testing.T) {
	t.Parallel()
	s := wrapseam.Wrap[lvldef.Server](mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: &fakeHost{}})))
	if err := s.Set(context.Background(), lvldef.Patch{CurrentLevel: ptr(spec.ValueOf(uint8(3)))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("CurrentLevel over a port: %v", err)
	}
}

// TestSetAttributesReportsWhatChanged: a host set stores every attribute
// it names and reports the ones it changed — in one change report, its
// attributes ascending, CurrentLevel included — and nothing when it
// changed none; an attribute set to the value it holds is not reported.
// Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1692-1697 at
// 2fc8945be (#noteIfChanged notes nothing for an equal value).
func TestSetAttributesReportsWhatChanged(t *testing.T) {
	t.Parallel()
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("ManageTransitions=%v", managed), func(t *testing.T) {
			t.Parallel()
			l10 := uint8(10)
			srv, err := levelcontrol.New(levelcontrol.HeldConfig{
				Version:  versiontest.Profile(),
				Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, Clock: clocktest.New(time.Unix(0, 0)),
				CurrentLevel: &l10, ManageTransitions: managed,
			})
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var reported []datatype.AttributeID
			var reports int
			defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
				mu.Lock()
				reported = append(reported, c.Attributes...)
				reports++
				mu.Unlock()
			})()
			for _, c := range []struct {
				name     string
				set      map[datatype.AttributeID]any
				reports  int // change reports the set makes
				reported []datatype.AttributeID
			}{
				{"CurrentLevel alone", map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(20)}, 1, []datatype.AttributeID{lvldef.AttrCurrentLevel}},
				{"OnLevel alone", map[datatype.AttributeID]any{lvldef.AttrOnLevel: uint8(50)}, 1, []datatype.AttributeID{lvldef.AttrOnLevel}},
				{
					// One set, one commit: one change, its attributes ascending.
					"CurrentLevel and OnLevel",
					map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(30), lvldef.AttrOnLevel: uint8(60)},
					1,
					[]datatype.AttributeID{lvldef.AttrCurrentLevel, lvldef.AttrOnLevel},
				},
				{"the same two again", map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(30), lvldef.AttrOnLevel: uint8(60)}, 0, nil},
				{"OnLevel unchanged", map[datatype.AttributeID]any{lvldef.AttrOnLevel: uint8(60)}, 0, nil},
				{"CurrentLevel unchanged", map[datatype.AttributeID]any{lvldef.AttrCurrentLevel: uint8(30)}, 0, nil},
				{"Options unchanged", map[datatype.AttributeID]any{lvldef.AttrOptions: uint8(0)}, 0, nil},
				{"StartUpCurrentLevel unchanged", map[datatype.AttributeID]any{lvldef.AttrStartUpCurrentLevel: nil}, 0, nil},
				{
					"OnLevel to null and StartUpCurrentLevel",
					map[datatype.AttributeID]any{lvldef.AttrOnLevel: nil, lvldef.AttrStartUpCurrentLevel: uint8(7)},
					1,
					[]datatype.AttributeID{lvldef.AttrOnLevel, lvldef.AttrStartUpCurrentLevel},
				},
			} {
				mu.Lock()
				reported, reports = nil, 0
				mu.Unlock()
				if err := srv.SetAttributes(context.Background(), specbase.Values(c.set)); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				for id, v := range c.set {
					if got := servedValue(srv, uint32(id)); got != v {
						t.Errorf("%s: 0x%04X serves %v (%T), want %v", c.name, id, got, got, v)
					}
				}
				mu.Lock()
				got, n := slices.Clone(reported), reports
				mu.Unlock()
				if n != c.reports {
					t.Errorf("%s made %d change reports, want %d", c.name, n, c.reports)
				}
				if !slices.Equal(got, c.reported) {
					t.Errorf("%s reported %v, want %v", c.name, got, c.reported)
				}
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// servedValue is attribute id as srv serves it, a nullable level as a
// uint8 or nil and Options as its uint8 bits, the form a set names it in.
func servedValue(srv *levelcontrol.Server, id uint32) any {
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
	switch x := v.(type) {
	case *uint8:
		if x == nil {
			return nil
		}
		return *x
	case lvldef.OptionsBitmap:
		return uint8(x)
	}
	return v
}
