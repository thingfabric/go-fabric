// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2025 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/spec"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panel is a host device: it records the commands it is handed.
type panel struct {
	mu       sync.Mutex
	targets  []*uint16
	latches  []*bool
	steps    []cd.StepDirectionEnum
	failWith error
}

func (p *panel) SetTarget(_ context.Context, position *uint16, latch *bool, _ *cd.ThreeLevelAutoEnum) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failWith != nil {
		return p.failWith
	}
	p.targets = append(p.targets, position)
	p.latches = append(p.latches, latch)
	return nil
}

func (p *panel) Step(_ context.Context, d cd.StepDirectionEnum, _ uint16, _ *cd.ThreeLevelAutoEnum) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failWith != nil {
		return p.failWith
	}
	p.steps = append(p.steps, d)
	return nil
}

func pos(v uint16) *spec.Nullable[uint16] { return &spec.Nullable[uint16]{Value: v} }

func latch(v bool) *spec.Nullable[bool] { return &spec.Nullable[bool]{Value: v} }

// chipPanel is connectedhomeip's closure-app panel at 6170af84
// (examples/closure-app/closure-common/src/ClosureDimensionEndpoint.cpp
// Init, linux/ClosureManager.cpp SetClosurePanelInitialState): PS, LT,
// UT, LM, SP, RO; Resolution 1 %, StepValue 10 %; fully closed, latched,
// speed Auto; the target position and latch null, its speed Auto.
func chipPanel(p *panel) closure.DimensionConfig {
	auto := cd.ThreeLevelAutoAuto
	return closure.DimensionConfig{
		Version: versiontest.Profile(),
		Features: cd.FeaturePositioning | cd.FeatureMotionLatching | cd.FeatureUnit |
			cd.FeatureLimitation | cd.FeatureSpeed | cd.FeatureRotation,
		Handler: p, Resolution: 100, StepValue: 1000,
		Unit: cd.ClosureUnitMillimeter, UnitRange: &cd.UnitRangeStruct{Min: 0, Max: 10000},
		LimitRange:   cd.RangePercent100thsStruct{Min: 0, Max: 10000},
		RotationAxis: cd.RotationAxisCenteredVertical, Overflow: cd.OverflowTopInside,
		LatchControlModes: cd.LatchControlModesRemoteLatching | cd.LatchControlModesRemoteUnlatching,
		CurrentState:      &cd.DimensionStateStruct{Position: pos(10000), Latch: latch(true), Speed: &auto},
		TargetState:       &cd.DimensionStateStruct{Position: &spec.Nullable[uint16]{Null: true}, Latch: &spec.Nullable[bool]{Null: true}, Speed: &auto},
	}
}

func newDimension(t *testing.T, cfg closure.DimensionConfig) *closure.DimensionServer {
	t.Helper()
	srv, err := closure.NewDimension(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func wantStatus(t *testing.T, what string, err error, want contract.Status) {
	t.Helper()
	sce, ok := errors.AsType[im.StatusCodeError](err)
	if !ok || sce.MatterStatusCode() != want {
		t.Errorf("%s: %v, want status 0x%02X", what, err, want)
	}
}

// TestDimensionConstruction refuses what chip's constructor and setters
// refuse, and the configuration a server needs.
func TestDimensionConstruction(t *testing.T) {
	t.Parallel()
	base := chipPanel(&panel{})
	for name, mutate := range map[string]func(*closure.DimensionConfig){
		"no handler":               func(c *closure.DimensionConfig) { c.Handler = nil },
		"neither PS nor LT":        func(c *closure.DimensionConfig) { c.Features = 0 },
		"Resolution 0":             func(c *closure.DimensionConfig) { c.Resolution = 0 },
		"StepValue above 100 %":    func(c *closure.DimensionConfig) { c.StepValue = 10001 },
		"undefined unit":           func(c *closure.DimensionConfig) { c.Unit = 2 },
		"undefined rotation axis":  func(c *closure.DimensionConfig) { c.RotationAxis = 11 },
		"undefined latch mode bit": func(c *closure.DimensionConfig) { c.LatchControlModes = 4 },
		"UnitRange reversed":       func(c *closure.DimensionConfig) { c.UnitRange = &cd.UnitRangeStruct{Min: 5, Max: 1} },
		"UnitRange negative mm":    func(c *closure.DimensionConfig) { c.UnitRange = &cd.UnitRangeStruct{Min: -1, Max: 1} },
		"LimitRange reversed":      func(c *closure.DimensionConfig) { c.LimitRange = cd.RangePercent100thsStruct{Min: 200, Max: 100} },
		"LimitRange above 100 %":   func(c *closure.DimensionConfig) { c.LimitRange = cd.RangePercent100thsStruct{Max: 10100} },
		"LimitRange off the grid":  func(c *closure.DimensionConfig) { c.LimitRange = cd.RangePercent100thsStruct{Min: 50, Max: 10000} },
		"current above 100 %":      func(c *closure.DimensionConfig) { c.CurrentState = &cd.DimensionStateStruct{Position: pos(10001)} },
		"target off the grid":      func(c *closure.DimensionConfig) { c.TargetState = &cd.DimensionStateStruct{Position: pos(150)} },
		"unknown speed":            func(c *closure.DimensionConfig) { c.TargetState = &cd.DimensionStateStruct{Speed: speedOf(4)} },
	} {
		cfg := base
		mutate(&cfg)
		if _, err := closure.NewDimension(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Degrees: a span of at most 360 within -360..360.
	deg := closure.DimensionConfig{
		Version:  versiontest.Profile(),
		Features: cd.FeaturePositioning | cd.FeatureUnit | cd.FeatureRotation,
		Handler:  &panel{}, Resolution: 1, StepValue: 1, Unit: cd.ClosureUnitDegree,
	}
	for _, r := range []cd.UnitRangeStruct{{Min: -360, Max: 1}, {Min: -400, Max: 0}, {Min: 0, Max: 361}} {
		deg.UnitRange = &r
		if _, err := closure.NewDimension(deg); !errors.Is(err, closure.ErrDimensionValue) {
			t.Errorf("degree range %+v: %v", r, err)
		}
	}
	deg.UnitRange = &cd.UnitRangeStruct{Min: -180, Max: 180}
	newDimension(t, deg)
	// Fields of features the server lacks.
	lt := closure.DimensionConfig{Version: versiontest.Profile(), Features: cd.FeatureMotionLatching, Handler: &panel{}}
	for _, st := range []cd.DimensionStateStruct{{Position: pos(0)}, {Speed: speedOf(0)}} {
		lt.CurrentState = &st
		if _, err := closure.NewDimension(lt); !errors.Is(err, closure.ErrDimensionValue) {
			t.Errorf("LT-only state %+v: %v", st, err)
		}
	}
	ps := closure.DimensionConfig{Version: versiontest.Profile(), Features: cd.FeaturePositioning | cd.FeatureRotation, Handler: &panel{}, Resolution: 1, StepValue: 1}
	ps.CurrentState = &cd.DimensionStateStruct{Latch: latch(true)}
	if _, err := closure.NewDimension(ps); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("PS-only latch: %v", err)
	}
}

func speedOf(v uint8) *cd.ThreeLevelAutoEnum { s := cd.ThreeLevelAutoEnum(v); return &s }

func ptr[T any](v T) *T { return &v }

// TestDimensionReads reads the attributes of chip's panel.
func TestDimensionReads(t *testing.T) {
	t.Parallel()
	srv := newDimension(t, chipPanel(&panel{}))
	for attr, want := range map[datatype.AttributeID]any{
		cd.AttrResolution:        uint16(100),
		cd.AttrStepValue:         uint16(1000),
		cd.AttrUnit:              uint8(cd.ClosureUnitMillimeter),
		cd.AttrUnitRange:         cd.UnitRangeStruct{Min: 0, Max: 10000},
		cd.AttrLimitRange:        cd.RangePercent100thsStruct{Min: 0, Max: 10000},
		cd.AttrRotationAxis:      uint8(cd.RotationAxisCenteredVertical),
		cd.AttrOverflow:          uint8(cd.OverflowTopInside),
		cd.AttrLatchControlModes: uint8(3),
	} {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); !ok || got != want {
			t.Errorf("attribute 0x%04X = %v (%v), want %v", attr, got, ok, want)
		}
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrCurrentState); v.(cd.DimensionStateStruct).Position.Value != 10000 {
		t.Errorf("CurrentState %+v", v)
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrTranslationDirection); ok {
		t.Error("TranslationDirection read without TR")
	}
	if err := srv.SetUnitRange(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrUnitRange); !ok || v != nil {
		t.Errorf("a null UnitRange reads %v", v)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrLimitRange, cd.RangePercent100thsStruct{}); err == nil {
		t.Error("a write to LimitRange was accepted")
	}
	tr := newDimension(t, closure.DimensionConfig{
		Version:  versiontest.Profile(),
		Features: cd.FeaturePositioning | cd.FeatureTranslation, Handler: &panel{},
		Resolution: 1, StepValue: 1, TranslationDirection: cd.TranslationDirectionUpward,
	})
	if v, _ := tr.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrTranslationDirection); v != uint8(cd.TranslationDirectionUpward) {
		t.Errorf("TranslationDirection %v", v)
	}
	if v, ok := tr.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrCurrentState); !ok || v != nil {
		t.Errorf("a null CurrentState reads %v", v)
	}
	md := newDimension(t, closure.DimensionConfig{
		Version:  versiontest.Profile(),
		Features: cd.FeaturePositioning | cd.FeatureModulation, Handler: &panel{},
		Resolution: 1, StepValue: 1, ModulationType: cd.ModulationTypeOpacity,
	})
	if v, _ := md.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrModulationType); v != uint8(cd.ModulationTypeOpacity) {
		t.Errorf("ModulationType %v", v)
	}
	if v, ok := md.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); !ok || v != md.FeatureMap() {
		t.Errorf("FeatureMap %v", v)
	}
}

// TestSetTarget walks chip's HandleSetTargetCommand.
func TestSetTarget(t *testing.T) {
	t.Parallel()
	p := &panel{}
	srv := newDimension(t, chipPanel(p))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	invoke := func(req cd.SetTargetRequest) error {
		_, err := srv.MatterInvoke(ctx, cd.CmdSetTarget, req)
		return err
	}

	wantStatus(t, "no field", invoke(cd.SetTargetRequest{}), contract.StatusInvalidCommand)
	wantStatus(t, "position above 100 %", invoke(cd.SetTargetRequest{Position: ptr[uint16](10001)}), contract.StatusConstraintError)
	wantStatus(t, "unknown speed", invoke(cd.SetTargetRequest{Speed: speedOf(4)}), contract.StatusConstraintError)
	// Latched: a position alone, or with latch=true, is INVALID_IN_STATE.
	wantStatus(t, "latched position", invoke(cd.SetTargetRequest{Position: ptr[uint16](5000)}), contract.StatusInvalidInState)
	wantStatus(t, "latched position latch=true", invoke(cd.SetTargetRequest{Position: ptr[uint16](5000), Latch: ptr(true)}), contract.StatusInvalidInState)
	if len(p.targets) != 0 {
		t.Fatalf("the handler ran for a refused command: %v", p.targets)
	}

	// Unlatch and move in one command; the position is rounded to the
	// Resolution grid (5050 → 5100).
	if err := invoke(cd.SetTargetRequest{Position: ptr[uint16](5050), Latch: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if *p.targets[0] != 5100 || *p.latches[0] {
		t.Errorf("handler got position %d latch %v", *p.targets[0], *p.latches[0])
	}
	tgt := srv.TargetState()
	if tgt.Position.Value != 5100 || tgt.Latch.Value || tgt.Latch.Null || *tgt.Speed != cd.ThreeLevelAutoAuto {
		t.Errorf("TargetState %+v", tgt)
	}

	// With LM the position is clamped into LimitRange first.
	if err := srv.SetLimitRange(context.Background(), cd.RangePercent100thsStruct{Min: 1000, Max: 9000}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: pos(5100), Latch: latch(false), Speed: speedOf(0)}); err != nil {
		t.Fatal(err)
	}
	_ = invoke(cd.SetTargetRequest{Position: ptr[uint16](9500)})
	_ = invoke(cd.SetTargetRequest{Position: ptr[uint16](0), Speed: speedOf(2)})
	if got := []uint16{*p.targets[1], *p.targets[2]}; !slices.Equal(got, []uint16{9000, 1000}) {
		t.Errorf("clamped positions %v, want [9000 1000]", got)
	}
	if *srv.TargetState().Speed != cd.ThreeLevelAutoMedium {
		t.Errorf("speed not taken: %+v", srv.TargetState())
	}

	// The handler's error is FAILURE and leaves TargetState alone.
	before := srv.TargetState()
	p.failWith = errors.New("motor fault")
	wantStatus(t, "handler error", invoke(cd.SetTargetRequest{Position: ptr[uint16](2000)}), contract.StatusFailure)
	if got := srv.TargetState(); got.Position.Value != before.Position.Value {
		t.Errorf("TargetState changed after a failure: %+v", got)
	}
	p.failWith = nil

	// Rounding to the grid can leave 100 %: TargetState refuses it, and
	// chip answers FAILURE (ClosureDimensionCluster.cpp:564).
	coarse := newDimension(t, closure.DimensionConfig{
		Version:  versiontest.Profile(),
		Features: cd.FeaturePositioning | cd.FeatureRotation, Handler: &panel{},
		Resolution: 6000, StepValue: 6000, CurrentState: &cd.DimensionStateStruct{Position: pos(0)},
	})
	_, err := coarse.MatterInvoke(ctx, cd.CmdSetTarget, cd.SetTargetRequest{Position: ptr[uint16](9500)})
	wantStatus(t, "rounded past 100 %", err, contract.StatusFailure)

	// The current position unknown, or CurrentState null: INVALID_IN_STATE.
	_ = srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: &spec.Nullable[uint16]{Null: true}, Latch: latch(false)})
	wantStatus(t, "unknown position", invoke(cd.SetTargetRequest{Latch: ptr(true)}), contract.StatusInvalidInState)
	_ = srv.SetCurrentState(context.Background(), nil)
	wantStatus(t, "null CurrentState", invoke(cd.SetTargetRequest{Latch: ptr(true)}), contract.StatusInvalidInState)
}

// TestSetTargetLatchModes: a latch change the LatchControlModes do not
// allow remotely is INVALID_IN_STATE; a latch-only closure takes a latch
// without a position, and the position field is ignored without PS.
func TestSetTargetLatchModes(t *testing.T) {
	t.Parallel()
	p := &panel{}
	srv := newDimension(t, closure.DimensionConfig{
		Version:  versiontest.Profile(),
		Features: cd.FeatureMotionLatching, Handler: p,
		LatchControlModes: cd.LatchControlModesRemoteLatching,
		CurrentState:      &cd.DimensionStateStruct{Latch: latch(false)},
	})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	_, err := srv.MatterInvoke(ctx, cd.CmdSetTarget, &cd.SetTargetRequest{Latch: ptr(false)})
	wantStatus(t, "remote unlatching not allowed", err, contract.StatusInvalidInState)
	if _, err := srv.MatterInvoke(ctx, cd.CmdSetTarget, cd.SetTargetRequest{Latch: ptr(true), Position: ptr[uint16](100)}); err != nil {
		t.Fatal(err)
	}
	if tgt := srv.TargetState(); tgt.Position != nil || !tgt.Latch.Value {
		t.Errorf("TargetState %+v", tgt)
	}
	_ = srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Latch: latch(true)})
	_, err = srv.MatterInvoke(ctx, cd.CmdSetTarget, cd.SetTargetRequest{Position: ptr[uint16](100)})
	wantStatus(t, "latched, position without PS", err, contract.StatusInvalidInState)
	_, err = srv.MatterInvoke(ctx, cd.CmdStep, cd.StepRequest{Direction: cd.StepDirectionIncrease, NumberOfSteps: 1})
	wantStatus(t, "Step without PS", err, contract.StatusUnsupportedCommand)
	for _, fields := range []any{nil, (*cd.SetTargetRequest)(nil), cd.StepRequest{}} {
		_, err := srv.MatterInvoke(ctx, cd.CmdSetTarget, fields)
		wantStatus(t, "SetTarget fields", err, contract.StatusInvalidCommand)
	}
}

// TestStep walks chip's HandleStepCommand.
func TestStep(t *testing.T) {
	t.Parallel()
	p := &panel{}
	cfg := chipPanel(p)
	cfg.CurrentState = &cd.DimensionStateStruct{Position: pos(5000), Latch: latch(false)}
	srv := newDimension(t, cfg)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	step := func(d cd.StepDirectionEnum, n uint16) error {
		_, err := srv.MatterInvoke(ctx, cd.CmdStep, cd.StepRequest{Direction: d, NumberOfSteps: n, Speed: speedOf(3)})
		return err
	}
	wantStatus(t, "unknown direction", step(2, 1), contract.StatusConstraintError)
	wantStatus(t, "zero steps", step(cd.StepDirectionIncrease, 0), contract.StatusConstraintError)
	_, err := srv.MatterInvoke(ctx, cd.CmdStep, cd.StepRequest{Direction: cd.StepDirectionIncrease, NumberOfSteps: 1, Speed: speedOf(7)})
	wantStatus(t, "unknown speed", err, contract.StatusConstraintError)

	for _, c := range []struct {
		dir  cd.StepDirectionEnum
		n    uint16
		want uint16
	}{
		{cd.StepDirectionIncrease, 2, 7000},
		{cd.StepDirectionIncrease, 9, 10000}, // capped at 100 %
		{cd.StepDirectionDecrease, 1, 4000},
		{cd.StepDirectionDecrease, 60, 0}, // no underflow
	} {
		if err := step(c.dir, c.n); err != nil {
			t.Fatal(err)
		}
		if got := srv.TargetState().Position.Value; got != c.want {
			t.Errorf("step %d×%d from 5000: target %d, want %d", c.dir, c.n, got, c.want)
		}
	}
	if *srv.TargetState().Speed != cd.ThreeLevelAutoHigh {
		t.Errorf("speed not taken: %+v", srv.TargetState())
	}
	// With a LimitRange the step stops at its bounds.
	_ = srv.SetLimitRange(context.Background(), cd.RangePercent100thsStruct{Min: 2000, Max: 8000})
	_ = step(cd.StepDirectionDecrease, 9)
	if got := srv.TargetState().Position.Value; got != 2000 {
		t.Errorf("decrease into LimitRange: %d", got)
	}
	_ = step(cd.StepDirectionIncrease, 9)
	if got := srv.TargetState().Position.Value; got != 8000 {
		t.Errorf("increase into LimitRange: %d", got)
	}

	// A target off the Resolution grid is FAILURE (chip ClosureDimensionCluster.cpp:666).
	odd := chipPanel(&panel{})
	odd.StepValue = 150
	odd.CurrentState = &cd.DimensionStateStruct{Position: pos(5000), Latch: latch(false)}
	oddSrv := newDimension(t, odd)
	_, err = oddSrv.MatterInvoke(ctx, cd.CmdStep, &cd.StepRequest{Direction: cd.StepDirectionIncrease, NumberOfSteps: 1})
	wantStatus(t, "target off the grid", err, contract.StatusFailure)

	p.failWith = errors.New("jammed")
	wantStatus(t, "handler error", step(cd.StepDirectionIncrease, 1), contract.StatusFailure)
	p.failWith = nil
	_ = srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: pos(5000), Latch: latch(true)})
	wantStatus(t, "latched", step(cd.StepDirectionIncrease, 1), contract.StatusInvalidInState)
	_ = srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: &spec.Nullable[uint16]{Null: true}})
	wantStatus(t, "unknown position", step(cd.StepDirectionIncrease, 1), contract.StatusInvalidInState)
	for _, fields := range []any{nil, cd.SetTargetRequest{}} {
		_, err := srv.MatterInvoke(ctx, cd.CmdStep, fields)
		wantStatus(t, "Step fields", err, contract.StatusInvalidCommand)
	}
}

// TestCurrentStateReporting follows chip's rules (ClosureDimensionCluster.cpp:217-331): the first
// change, a change of nullness, reaching the target, and a Latch or Speed
// change report at once; any other Position change at most every 5 s.
func TestCurrentStateReporting(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1000, 0)) // drives the CurrentState throttle by hand
	cfg := chipPanel(&panel{})
	cfg.Clock = clk
	srv := newDimension(t, cfg)
	var mu sync.Mutex
	var reports, changes int
	// The wire's reports, and the change listeners, which see a held-back
	// change too: it advances the data version.
	srv.OnAttributeReport(func(_ context.Context, change contract.Change) {
		mu.Lock()
		defer mu.Unlock()
		if slices.Contains(change.Attributes, cd.AttrCurrentState) {
			reports++
		}
	})
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) {
		mu.Lock()
		defer mu.Unlock()
		if slices.Contains(change.Attributes, cd.AttrCurrentState) {
			changes++
		}
	})
	set := func(p uint16, l bool) {
		t.Helper()
		if err := srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: pos(p), Latch: latch(l)}); err != nil {
			t.Fatal(err)
		}
	}
	set(10000, false) // latch change
	if reports != 1 {
		t.Fatalf("latch change: %d reports", reports)
	}
	set(8000, false) // first Position change: no earlier report to wait for
	held := srv.MatterDataVersion()
	set(6000, false) // within 5 s: held back
	if reports != 2 {
		t.Errorf("position changes inside 5 s: %d reports, want 2", reports)
	}
	if changes != 3 || srv.MatterDataVersion() == held {
		t.Errorf("a held-back change: %d changes, version %d → %d; want it told to the change listeners and the version advanced", changes, held, srv.MatterDataVersion())
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrCurrentState); v.(cd.DimensionStateStruct).Position.Value != 6000 {
		t.Error("a held-back value does not read")
	}
	version := srv.MatterDataVersion()
	clk.Advance(5 * time.Second)
	set(5000, false) // 5 s later: reported
	if reports != 3 || srv.MatterDataVersion() == version {
		t.Errorf("after 5 s: %d reports", reports)
	}
	_ = srv.SetTargetState(context.Background(), &cd.DimensionStateStruct{Position: pos(4000)})
	set(4000, false) // target reached: at once
	if reports != 4 {
		t.Errorf("target reached: %d reports", reports)
	}
	set(4000, false) // equal: nothing
	_ = srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: &spec.Nullable[uint16]{Null: true}, Latch: latch(false)})
	if reports != 5 {
		t.Errorf("to a null position: %d reports", reports)
	}
	_ = srv.SetCurrentState(context.Background(), nil)
	if reports != 6 {
		t.Errorf("to null: %d reports", reports)
	}
	if err := srv.SetCurrentState(context.Background(), &cd.DimensionStateStruct{Position: pos(10001)}); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("position above 100 %%: %v", err)
	}
	if got := srv.MatterDescribe().Reportable; slices.Contains(got, cd.AttrCurrentState) || !slices.Contains(got, cd.AttrTargetState) {
		t.Errorf("description Reportable %v", got)
	}
}

// TestDimensionSetters holds the host's range setters to chip's rules and
// their features.
func TestDimensionSetters(t *testing.T) {
	t.Parallel()
	srv := newDimension(t, chipPanel(&panel{}))
	if err := srv.SetUnitRange(context.Background(), &cd.UnitRangeStruct{Min: 0, Max: 500}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetUnitRange(context.Background(), &cd.UnitRangeStruct{Min: 0, Max: 500}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetUnitRange(context.Background(), &cd.UnitRangeStruct{Min: 9, Max: 1}); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("reversed UnitRange: %v", err)
	}
	if err := srv.SetLimitRange(context.Background(), cd.RangePercent100thsStruct{Min: 0, Max: 10000}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetLimitRange(context.Background(), cd.RangePercent100thsStruct{Min: 1, Max: 10000}); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("LimitRange off the grid: %v", err)
	}
	for range 2 { // the second is equal: nothing changes
		if err := srv.SetTargetState(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.AttrTargetState); !ok || v != nil {
		t.Errorf("a null TargetState reads %v", v)
	}
	if err := srv.SetTargetState(context.Background(), &cd.DimensionStateStruct{Position: pos(10100)}); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("target above 100 %%: %v", err)
	}
	lt := newDimension(t, closure.DimensionConfig{Version: versiontest.Profile(), Features: cd.FeatureMotionLatching, Handler: &panel{}})
	if err := lt.SetUnitRange(context.Background(), nil); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("UnitRange without UT: %v", err)
	}
	if err := lt.SetLimitRange(context.Background(), cd.RangePercent100thsStruct{}); !errors.Is(err, closure.ErrDimensionValue) {
		t.Errorf("LimitRange without LM: %v", err)
	}
	if lt.CurrentState() != nil {
		t.Error("an unset CurrentState is not null")
	}
}

// TestHandlerStatusPassesThrough: a handler's contract.StatusError
// answers its own status for SetTarget and Step, not FAILURE
// (docs/getting-started/device.md, docs/guides/ports.md).
func TestHandlerStatusPassesThrough(t *testing.T) {
	t.Parallel()
	p := &panel{failWith: contract.StatusError{Status: contract.StatusBusy, Message: "motor busy"}}
	cfg := chipPanel(p)
	// Unlatched, so both commands pass chip's latch gate.
	cfg.CurrentState.Latch = latch(false)
	srv := newDimension(t, cfg)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, cd.CmdSetTarget, cd.SetTargetRequest{Position: ptr[uint16](3000)}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("SetTarget refused with a host status answered %v, want BUSY", err)
	}
	if _, err := srv.MatterInvoke(ctx, cd.CmdStep, cd.StepRequest{Direction: cd.StepDirectionEnum(0), NumberOfSteps: 1}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("Step refused with a host status answered %v, want BUSY", err)
	}
}
