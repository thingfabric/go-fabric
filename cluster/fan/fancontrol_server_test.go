// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2022-2026 Project CHIP Authors, Apache-2.0.

package fan_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// device is a host fan. ApplyFanSettings applies the resolved settings
// the way a device with a simple mode mapping would; applied records each
// Patch in the settings shape the assertions read.
type device struct {
	mu       sync.Mutex
	st       fandef.State
	applied  []fanSettings
	rock     []fandef.RockBitmap
	wind     []fandef.WindBitmap
	dirs     []fandef.AirflowDirectionEnum
	applyErr error
}

// fanSetting is a resolved PercentSetting or SpeedSetting: a value or null.
type fanSetting struct {
	Null  bool
	Value uint8
}

// fanSettings is what one write or Step resolved to.
type fanSettings struct {
	FanMode        *fandef.FanModeEnum
	PercentSetting *fanSetting
	SpeedSetting   *fanSetting
}

func (d *device) FanState(context.Context) fandef.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

func settingOf(v *spec.Nullable[uint8]) *fanSetting {
	switch {
	case v == nil:
		return nil
	case v.Null:
		return &fanSetting{Null: true}
	default:
		return &fanSetting{Value: v.Value}
	}
}

func (d *device) ApplyFanSettings(_ context.Context, p fandef.Patch) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.applyErr != nil {
		return d.applyErr
	}
	switch {
	case p.RockSetting != nil:
		d.rock = append(d.rock, *p.RockSetting)
		d.st.RockSetting = *p.RockSetting
		return nil
	case p.WindSetting != nil:
		d.wind = append(d.wind, *p.WindSetting)
		d.st.WindSetting = *p.WindSetting
		return nil
	case p.AirflowDirection != nil:
		d.dirs = append(d.dirs, *p.AirflowDirection)
		d.st.AirflowDirection = *p.AirflowDirection
		return nil
	}
	s := fanSettings{
		FanMode: p.FanMode, PercentSetting: settingOf(p.PercentSetting),
		SpeedSetting: settingOf(p.SpeedSetting),
	}
	d.applied = append(d.applied, s)
	if s.FanMode != nil {
		d.st.FanMode = *s.FanMode
	}
	if s.PercentSetting != nil {
		d.st.PercentSetting = settingPtr(*s.PercentSetting)
	}
	if s.SpeedSetting != nil {
		d.st.SpeedSetting = settingPtr(*s.SpeedSetting)
	}
	return nil
}

func settingPtr(s fanSetting) *uint8 {
	if s.Null {
		return nil
	}
	v := s.Value
	return &v
}

func (d *device) last() fanSettings {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.applied[len(d.applied)-1]
}

// plainDevice is the port without a stepper of its own.
type plainDevice struct{ d *device }

func (p plainDevice) FanState(ctx context.Context) fandef.State { return p.d.FanState(ctx) }
func (p plainDevice) ApplyFanSettings(ctx context.Context, patch fandef.Patch) error {
	return p.d.ApplyFanSettings(ctx, patch)
}

// stepper takes Step over.
type stepper struct {
	plainDevice
	steps []stepCall
	err   error
}

// stepCall is a Step a [stepper] received, its optional fields resolved.
type stepCall struct {
	Direction       fandef.StepDirectionEnum
	Wrap, LowestOff bool
}

func (s *stepper) Step(_ context.Context, req fandef.StepRequest) error {
	if s.err != nil {
		return s.err
	}
	s.steps = append(s.steps, stepCall{Direction: req.Direction, Wrap: req.Wrap != nil && *req.Wrap, LowestOff: req.LowestOff != nil && *req.LowestOff})
	return nil
}

func u8(v uint8) *uint8 { return &v }

func statusOf(t *testing.T, err error) contract.Status {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		t.Fatalf("error %v carries no IM status", err)
	}
	return sce.MatterStatusCode()
}

const allFeatures = fandef.FeatureMultiSpeed | fandef.FeatureAuto | fandef.FeatureRocking | fandef.FeatureWind |
	fandef.FeatureStep | fandef.FeatureAirflowDirection

func newFull(t *testing.T, d *device) *fan.Server {
	t.Helper()
	srv, err := fan.New(fan.Config{
		Version: versiontest.Profile(),
		Source:  d, Features: allFeatures, Sequence: fandef.FanModeSequenceOffLowMedHighAuto,
		SpeedMax: 10, RockSupport: fandef.RockRockLeftRight | fandef.RockRockUpDown, WindSupport: fandef.WindNaturalWind,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv
}

func newBasic(t *testing.T, d *device, seq fandef.FanModeSequenceEnum, features fandef.Feature) *fan.Server {
	t.Helper()
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: plainDevice{d}, Features: features, Sequence: seq, SpeedMax: 3})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv
}

func TestNewServerEnforcesConformanceAndConstraints(t *testing.T) {
	t.Parallel()
	d := &device{}
	cases := []struct {
		name string
		cfg  fan.Config
		want error
	}{
		{"no source", fan.Config{Version: versiontest.Profile()}, fan.ErrNoSource},
		{"unknown feature", fan.Config{Version: versiontest.Profile(), Source: d, Features: 1 << 6}, fan.ErrUnknownFeature},
		{"auto sequence without AUT", fan.Config{Version: versiontest.Profile(), Source: d, Sequence: fandef.FanModeSequenceOffHighAuto}, fan.ErrSequence},
		{"plain sequence with AUT", fan.Config{Version: versiontest.Profile(), Source: d, Features: fandef.FeatureAuto, Sequence: fandef.FanModeSequenceOffHigh}, fan.ErrSequence},
		{"unknown sequence", fan.Config{Version: versiontest.Profile(), Source: d, Sequence: 6}, fan.ErrSequence},
		{"SPD without SpeedMax", fan.Config{Version: versiontest.Profile(), Source: d, Features: fandef.FeatureMultiSpeed}, fan.ErrSpeedMax},
		{"SPD SpeedMax 101", fan.Config{Version: versiontest.Profile(), Source: d, Features: fandef.FeatureMultiSpeed, SpeedMax: 101}, fan.ErrSpeedMax},
		{"RCK without support", fan.Config{Version: versiontest.Profile(), Source: d, Features: fandef.FeatureRocking}, fan.ErrRockSupport},
		{"RCK with unknown bit", fan.Config{Version: versiontest.Profile(), Source: d, Features: fandef.FeatureRocking, RockSupport: 1 << 3}, fan.ErrRockSupport},
		{"WND without support", fan.Config{Version: versiontest.Profile(), Source: d, Features: fandef.FeatureWind}, fan.ErrWindSupport},
		{"ExtractorHood with RCK", fan.Config{Version: versiontest.Profile(), Source: d, DeviceType: fan.DeviceTypeExtractorHood, Features: fandef.FeatureRocking, RockSupport: fandef.RockRockRound}, fan.ErrDeviceTypeFeature},
		{"ExtractorHood with DIR", fan.Config{Version: versiontest.Profile(), Source: d, DeviceType: fan.DeviceTypeExtractorHood, Features: fandef.FeatureAirflowDirection}, fan.ErrDeviceTypeFeature},
	}
	for _, tc := range cases {
		if _, err := fan.New(tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: d, DeviceType: fan.DeviceTypeExtractorHood, Features: fandef.FeatureMultiSpeed | fandef.FeatureStep, SpeedMax: 4}); err != nil {
		t.Errorf("ExtractorHood with SPD + STEP rejected: %v", err)
	}
}

func TestAttributeSurfaceFollowsFeatures(t *testing.T) {
	t.Parallel()
	d := &device{}
	basic := newBasic(t, d, fandef.FanModeSequenceOffLowHigh, 0)
	if got := basic.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2, 3}) {
		t.Errorf("basic attributes = %v", got)
	}
	if got := basic.MatterDescribe().Reportable; !slices.Equal(got, []datatype.AttributeID{0, 2, 3}) {
		t.Errorf("basic reportable = %v", got)
	}
	if got := basic.MatterDescribe().AcceptedCommands; len(got) != 0 {
		t.Errorf("basic accepted commands = %v", got)
	}
	full := newFull(t, d)
	if got := full.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}) {
		t.Errorf("full attributes = %v", got)
	}
	if got := full.MatterDescribe().Reportable; !slices.Equal(got, []datatype.AttributeID{0, 2, 3, 5, 6, 8, 10, 11}) {
		t.Errorf("full reportable = %v", got)
	}
	if got := full.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{fandef.CmdStep}) {
		t.Errorf("full accepted commands = %v", got)
	}
	if got := full.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("generated commands = %v", got)
	}
	if _, ok := basic.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrSpeedMax); ok {
		t.Error("SpeedMax readable without SPD")
	}
	if full.MatterDescribe().ID != fandef.ClusterID || full.MatterDataVersion() == 0 {
		t.Error("identity")
	}
}

func TestReadsProjectAndClampTheHostState(t *testing.T) {
	t.Parallel()
	d := &device{st: fandef.State{
		FanMode: fandef.FanModeMedium, PercentSetting: u8(150), PercentCurrent: 120,
		SpeedSetting: u8(42), SpeedCurrent: 7, RockSetting: fandef.RockRockLeftRight | fandef.RockRockRound,
		WindSetting: fandef.WindNaturalWind | fandef.WindSleepWind, AirflowDirection: fandef.AirflowDirectionReverse,
	}}
	srv := newFull(t, d)
	want := map[datatype.AttributeID]any{
		fandef.AttrFanMode:          uint8(fandef.FanModeMedium),
		fandef.AttrFanModeSequence:  uint8(fandef.FanModeSequenceOffLowMedHighAuto),
		fandef.AttrPercentSetting:   uint8(100),
		fandef.AttrPercentCurrent:   uint8(100),
		fandef.AttrSpeedMax:         uint8(10),
		fandef.AttrSpeedSetting:     uint8(10),
		fandef.AttrSpeedCurrent:     uint8(7),
		fandef.AttrRockSupport:      uint8(fandef.RockRockLeftRight | fandef.RockRockUpDown),
		fandef.AttrRockSetting:      uint8(fandef.RockRockLeftRight),
		fandef.AttrWindSupport:      uint8(fandef.WindNaturalWind),
		fandef.AttrWindSetting:      uint8(fandef.WindNaturalWind),
		fandef.AttrAirflowDirection: uint8(fandef.AirflowDirectionReverse),
		spec.AttrFeatureMap:         uint32(allFeatures),
		spec.AttrClusterRevision:    fandef.Definition(versiontest.Profile()).Revision,
	}
	for id, w := range want {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || got != w {
			t.Errorf("MatterRead(0x%04X) = (%v %T, %v), want %v %T", id, got, got, ok, w, w)
		}
	}
	d.st.PercentSetting, d.st.SpeedSetting = nil, nil
	for _, id := range []datatype.AttributeID{fandef.AttrPercentSetting, fandef.AttrSpeedSetting} {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || got != nil {
			t.Errorf("null setting 0x%04X read (%v, %v)", id, got, ok)
		}
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0C); ok {
		t.Error("undefined attribute readable")
	}
}

func TestFanModeWriteCouplesPercentAndSpeed(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	// The fan starts at High: each write below differs from the FanMode
	// the host holds, so each reaches it (a held value reaches no setter).
	d := &device{st: fandef.State{FanMode: fandef.FanModeHigh}}
	srv := newFull(t, d)

	if _, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeOff)); err != nil {
		t.Fatal(err)
	}
	if s := d.last(); *s.FanMode != fandef.FanModeOff || *s.PercentSetting != (fanSetting{}) || *s.SpeedSetting != (fanSetting{}) {
		t.Errorf("Off resolved to %+v, want percent 0 / speed 0", s)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeAuto)); err != nil {
		t.Fatal(err)
	}
	if s := d.last(); *s.FanMode != fandef.FanModeAuto || !s.PercentSetting.Null || !s.SpeedSetting.Null {
		t.Errorf("Auto resolved to %+v, want null / null", s)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeMedium)); err != nil {
		t.Fatal(err)
	}
	if s := d.last(); *s.FanMode != fandef.FanModeMedium || s.PercentSetting != nil || s.SpeedSetting != nil {
		t.Errorf("Medium resolved to %+v, want the device's own mapping", s)
	}
	// Deprecated values: On → High, Smart → Auto where offered.
	_, _ = srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeOn))
	if s := d.last(); *s.FanMode != fandef.FanModeHigh {
		t.Errorf("On resolved to %d, want High", *s.FanMode)
	}
	_, _ = srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeSmart))
	if s := d.last(); *s.FanMode != fandef.FanModeAuto {
		t.Errorf("Smart resolved to %d, want Auto", *s.FanMode)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(7)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("FanMode 7: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrFanMode, nil); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("FanMode null: %v", err)
	}

	// Without Auto: Smart becomes High, Auto is refused, and the speed
	// field stays nil without MultiSpeed.
	plain := newBasic(t, d, fandef.FanModeSequenceOffLowHigh, 0)
	_, _ = plain.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeSmart))
	if s := d.last(); *s.FanMode != fandef.FanModeHigh {
		t.Errorf("Smart without Auto resolved to %d, want High", *s.FanMode)
	}
	if _, err := plain.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeAuto)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("Auto without AUT: %v", err)
	}
	_, _ = plain.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeOff))
	if s := d.last(); s.SpeedSetting != nil {
		t.Errorf("Off without SPD carried a SpeedSetting %+v", s.SpeedSetting)
	}
}

func TestFanModeMustBeOfferedByTheSequence(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	offered := map[fandef.FanModeSequenceEnum][]fandef.FanModeEnum{
		fandef.FanModeSequenceOffLowMedHigh:     {fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeMedium, fandef.FanModeHigh},
		fandef.FanModeSequenceOffLowHigh:        {fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeHigh},
		fandef.FanModeSequenceOffLowMedHighAuto: {fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeMedium, fandef.FanModeHigh, fandef.FanModeAuto},
		fandef.FanModeSequenceOffLowHighAuto:    {fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeHigh, fandef.FanModeAuto},
		fandef.FanModeSequenceOffHighAuto:       {fandef.FanModeOff, fandef.FanModeHigh, fandef.FanModeAuto},
		fandef.FanModeSequenceOffHigh:           {fandef.FanModeOff, fandef.FanModeHigh},
	}
	for seq, modes := range offered {
		features := fandef.Feature(0)
		if slices.Contains(modes, fandef.FanModeAuto) {
			features = fandef.FeatureAuto
		}
		srv := newBasic(t, &device{}, seq, features)
		for _, m := range []fandef.FanModeEnum{fandef.FanModeOff, fandef.FanModeLow, fandef.FanModeMedium, fandef.FanModeHigh, fandef.FanModeAuto} {
			_, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(m))
			want := contract.StatusConstraintError
			if slices.Contains(modes, m) {
				want = contract.StatusSuccess
			}
			if got := specserver.StatusOf(err); got != want {
				t.Errorf("sequence %d mode %d: status %v (%v), want %v", seq, m, got, err, want)
			}
		}
	}
}

func TestPercentAndSpeedWrites(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d) // SpeedMax 10

	cases := []struct {
		percent   uint8
		wantSpeed uint8
		wantOff   bool
	}{
		{0, 0, true}, {1, 1, false}, {10, 1, false}, {11, 2, false}, {50, 5, false}, {99, 10, false}, {100, 10, false},
	}
	for _, c := range cases {
		if _, err := srv.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(c.percent)); err != nil {
			t.Fatalf("percent %d: %v", c.percent, err)
		}
		s := d.last()
		if s.SpeedSetting.Value != c.wantSpeed || s.PercentSetting.Value != c.percent || (s.FanMode != nil) != c.wantOff {
			t.Errorf("percent %d resolved to %+v (speed %d), want speed %d off=%v", c.percent, s, s.SpeedSetting.Value, c.wantSpeed, c.wantOff)
		}
	}
	speeds := []struct {
		speed       uint8
		wantPercent uint8
	}{{0, 0}, {1, 10}, {3, 30}, {10, 100}}
	for _, c := range speeds {
		if _, err := srv.MatterWrite(ctx, fandef.AttrSpeedSetting, uint64(c.speed)); err != nil {
			t.Fatalf("speed %d: %v", c.speed, err)
		}
		if s := d.last(); s.PercentSetting.Value != c.wantPercent || (s.FanMode != nil) != (c.speed == 0) {
			t.Errorf("speed %d resolved to %+v, want percent %d", c.speed, s, c.wantPercent)
		}
	}

	// Null writes leave the attributes unchanged and succeed.
	n := len(d.applied)
	for _, id := range []datatype.AttributeID{fandef.AttrPercentSetting, fandef.AttrSpeedSetting} {
		if _, err := srv.MatterWrite(ctx, id, nil); err != nil {
			t.Errorf("null write 0x%04X: %v", id, err)
		}
	}
	if len(d.applied) != n {
		t.Error("a null write reached the device")
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(101)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("percent 101: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrSpeedSetting, uint64(11)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("speed 11 > SpeedMax: %v", err)
	}
	// The floor of the speed rule: SpeedMax 3, speed 1 → 33 %.
	three := newBasic(t, d, fandef.FanModeSequenceOffLowHigh, fandef.FeatureMultiSpeed)
	_, _ = three.MatterWrite(ctx, fandef.AttrSpeedSetting, uint64(1))
	if s := d.last(); s.PercentSetting.Value != 33 {
		t.Errorf("speed 1/3 → percent %d, want 33", s.PercentSetting.Value)
	}
	_, _ = three.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(34))
	if s := d.last(); s.SpeedSetting.Value != 2 {
		t.Errorf("percent 34 of SpeedMax 3 → speed %d, want 2 (ceiling)", s.SpeedSetting.Value)
	}
	// The rest of connectedhomeip's two rules at SpeedMax 3
	// (FanControlCluster.cpp:197, :224 at the harness pin).
	for _, c := range []struct{ percent, speed uint8 }{{33, 1}, {66, 2}, {67, 3}, {100, 3}} {
		_, _ = three.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(c.percent))
		if s := d.last(); s.SpeedSetting.Value != c.speed {
			t.Errorf("percent %d of SpeedMax 3 → speed %d, want %d", c.percent, s.SpeedSetting.Value, c.speed)
		}
	}
	for _, c := range []struct{ speed, percent uint8 }{{2, 66}, {3, 100}} {
		_, _ = three.MatterWrite(ctx, fandef.AttrSpeedSetting, uint64(c.speed))
		if s := d.last(); s.PercentSetting.Value != c.percent {
			t.Errorf("speed %d of SpeedMax 3 → percent %d, want %d", c.speed, s.PercentSetting.Value, c.percent)
		}
	}
}

func TestBitmapAndDirectionWrites(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d) // RockSupport LR|UD, WindSupport Natural
	if _, err := srv.MatterWrite(ctx, fandef.AttrRockSetting, uint64(fandef.RockRockUpDown)); err != nil || d.rock[0] != fandef.RockRockUpDown {
		t.Errorf("RockSetting UpDown: %v %v", err, d.rock)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrRockSetting, uint64(fandef.RockRockRound)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("RockSetting outside support: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrWindSetting, uint64(fandef.WindNaturalWind)); err != nil || d.wind[0] != fandef.WindNaturalWind {
		t.Errorf("WindSetting Natural: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrWindSetting, uint64(fandef.WindSleepWind)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("WindSetting outside support: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrAirflowDirection, uint64(fandef.AirflowDirectionReverse)); err != nil || d.dirs[0] != fandef.AirflowDirectionReverse {
		t.Errorf("AirflowDirection Reverse: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrAirflowDirection, uint64(2)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("AirflowDirection 2: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrPercentCurrent, uint64(1)); statusOf(t, err) != contract.StatusUnsupportedWrite {
		t.Errorf("PercentCurrent write: %v", err)
	}
	basic := newBasic(t, d, fandef.FanModeSequenceOffHigh, 0)
	if _, err := basic.MatterWrite(ctx, fandef.AttrSpeedSetting, uint64(1)); statusOf(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("SpeedSetting without SPD: %v", err)
	}
}

func TestHostRefusalSurfaces(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{applyErr: fan.ErrInvalidInState}
	srv := newFull(t, d)
	_, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeHigh))
	if statusOf(t, err) != contract.StatusInvalidInState {
		t.Errorf("host refusal: %v, want InvalidInState", err)
	}
	d.applyErr = errors.New("bus error")
	if _, err := srv.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(5)); !errors.Is(err, d.applyErr) {
		t.Errorf("host failure: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, fandef.StepRequest{Direction: fandef.StepDirectionIncrease}); !errors.Is(err, d.applyErr) {
		t.Errorf("Step host failure: %v", err)
	}
}

func TestDataVersionMovesOnWrites(t *testing.T) {
	t.Parallel()
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: &device{}, Sequence: fandef.FanModeSequenceOffHigh})
	if err != nil {
		t.Fatal(err)
	}
	before := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrFanMode, uint64(fandef.FanModeHigh)); err != nil {
		t.Fatal(err)
	}
	if srv.MatterDataVersion() == before {
		t.Error("the data version did not move")
	}
}

// TestStepAdvancesTheDataVersionOnlyOnAChange: a Step that leaves the fan
// as it was — at the top without Wrap, or a host stepper that changed
// nothing — leaves the DataVersion; one that moved the fan advances it
// once. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 and
// :1692-1696 at 2fc8945be (#noteIfChanged returns for an equal value; the
// version advances only when the commit changed something).
func TestStepAdvancesTheDataVersionOnlyOnAChange(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	// At the top: SpeedSetting SpeedMax and the PercentSetting it maps to.
	d := &device{st: fandef.State{SpeedSetting: u8(10), PercentSetting: u8(100)}}
	srv := newFull(t, d)
	before := srv.MatterDataVersion()
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, step(fandef.StepDirectionIncrease, false, true)); err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDataVersion(); got != before {
		t.Errorf("a Step at the top without Wrap moved the DataVersion %d -> %d", before, got)
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, step(fandef.StepDirectionDecrease, false, true)); err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDataVersion(); got != before+1 {
		t.Errorf("a Step that moved the speed moved the DataVersion %d -> %d, want +1", before, got)
	}

	st := &stepper{plainDevice: plainDevice{&device{}}}
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: st, Stepper: st, Features: fandef.FeatureStep, Sequence: fandef.FanModeSequenceOffHigh})
	if err != nil {
		t.Fatal(err)
	}
	before = srv.MatterDataVersion()
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, step(fandef.StepDirectionIncrease, false, true)); err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDataVersion(); got != before {
		t.Errorf("a host Step that changed nothing moved the DataVersion %d -> %d", before, got)
	}
}

// TestWriteAdvancesTheDataVersionOnlyOnAChange: a write that leaves every
// attribute as it was — a setting written over itself, a null
// PercentSetting or SpeedSetting, which shall leave the value —
// leaves the DataVersion; a write that changed the fan advances it once,
// as Step does. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 and
// :1692-1697 at 2fc8945be (#noteIfChanged returns for an equal value; the
// version advances only when the commit changed something).
func TestWriteAdvancesTheDataVersionOnlyOnAChange(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	d := &device{st: fandef.State{
		FanMode: fandef.FanModeHigh, SpeedSetting: u8(10), PercentSetting: u8(100),
		RockSetting: fandef.RockRockLeftRight, WindSetting: fandef.WindNaturalWind, AirflowDirection: fandef.AirflowDirectionReverse,
	}}
	srv := newFull(t, d)
	for _, w := range []struct {
		name string
		attr datatype.AttributeID
		v    any
		want uint32
	}{
		{"PercentSetting 100 over 100", fandef.AttrPercentSetting, uint64(100), 0},
		{"PercentSetting null", fandef.AttrPercentSetting, nil, 0},
		{"SpeedSetting 10 over 10", fandef.AttrSpeedSetting, uint64(10), 0},
		{"SpeedSetting null", fandef.AttrSpeedSetting, nil, 0},
		{"FanMode High over High", fandef.AttrFanMode, uint64(fandef.FanModeHigh), 0},
		{"RockSetting over itself", fandef.AttrRockSetting, uint64(fandef.RockRockLeftRight), 0},
		{"WindSetting over itself", fandef.AttrWindSetting, uint64(fandef.WindNaturalWind), 0},
		{"AirflowDirection over itself", fandef.AttrAirflowDirection, uint64(fandef.AirflowDirectionReverse), 0},
		{"SpeedSetting 5 over 10", fandef.AttrSpeedSetting, uint64(5), 1},
		{"RockSetting UpDown over LeftRight", fandef.AttrRockSetting, uint64(fandef.RockRockUpDown), 1},
	} {
		before := srv.MatterDataVersion()
		if _, err := srv.MatterWrite(ctx, w.attr, w.v); err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
		if got := srv.MatterDataVersion() - before; got != datatype.DataVersion(w.want) {
			t.Errorf("%s moved the DataVersion by %d, want %d", w.name, got, w.want)
		}
	}
}

// step is the generated Step request with both optional fields present.
func step(dir fandef.StepDirectionEnum, wrap, lowestOff bool) fandef.StepRequest {
	return fandef.StepRequest{Direction: dir, Wrap: &wrap, LowestOff: &lowestOff}
}

// invokeWire invokes cmd on srv as the bridge does: a tag map stands for
// the payload a controller sends, decoded through the FanControl
// definition first ([paritytest.WireRequest]), whose refusal answers the
// command; any other value is handed over as it is.
func invokeWire(ctx context.Context, srv *fan.Server, cmd datatype.CommandID, fields any) (any, error) {
	if m, ok := fields.(map[uint8]any); ok {
		req, err := paritytest.WireRequest(fandef.Definition(versiontest.Profile()), cmd, m)
		if err != nil {
			return nil, err
		}
		fields = req
	}
	return srv.MatterInvoke(ctx, cmd, fields)
}

// TestDefaultStepAlongSpeed: the default Step moves SpeedSetting one unit,
// with Wrap and LowestOff; an Increase from 0 lands on 1 whatever LowestOff
// is, as TC-FAN-3.5.provisional step 14 expects
// (TC_FAN_3_5_provisional.py:973 at connectedhomeip 043d5633).
func TestDefaultStepAlongSpeed(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	cases := []struct {
		name  string
		from  *uint8
		cur   uint8
		req   fandef.StepRequest
		speed uint8
	}{
		{"up", u8(2), 0, step(fandef.StepDirectionIncrease, false, true), 3},
		{"up at top stays", u8(10), 0, step(fandef.StepDirectionIncrease, false, true), 10},
		{"up at top wraps to off", u8(10), 0, step(fandef.StepDirectionIncrease, true, true), 0},
		{"up at top wraps to 1", u8(10), 0, step(fandef.StepDirectionIncrease, true, false), 1},
		{"down", u8(5), 0, step(fandef.StepDirectionDecrease, false, true), 4},
		{"down to off", u8(1), 0, step(fandef.StepDirectionDecrease, false, true), 0},
		{"down stops at 1 without LowestOff", u8(1), 0, step(fandef.StepDirectionDecrease, false, false), 1},
		{"down at bottom wraps", u8(0), 0, step(fandef.StepDirectionDecrease, true, true), 10},
		{"null setting steps from SpeedCurrent", nil, 6, step(fandef.StepDirectionIncrease, false, true), 7},
		{"up from off without LowestOff lands on 1", u8(0), 0, step(fandef.StepDirectionIncrease, false, false), 1},
		{"up from off with LowestOff lands on 1", u8(0), 0, step(fandef.StepDirectionIncrease, false, true), 1},
		{"up from off without LowestOff, with Wrap, lands on 1", u8(0), 0, step(fandef.StepDirectionIncrease, true, false), 1},
		{"down from off without LowestOff stays at 1", u8(0), 0, step(fandef.StepDirectionDecrease, false, false), 1},
	}
	for _, c := range cases {
		d := &device{st: fandef.State{SpeedSetting: c.from, SpeedCurrent: c.cur}}
		srv := newFull(t, d)
		if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, c.req); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := d.last().SpeedSetting.Value; got != c.speed {
			t.Errorf("%s: speed %d, want %d", c.name, got, c.speed)
		}
	}
}

func TestDefaultStepAlongModes(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	cases := []struct {
		name string
		seq  fandef.FanModeSequenceEnum
		from fandef.FanModeEnum
		req  fandef.StepRequest
		want fandef.FanModeEnum
	}{
		// The specification's own example: sequence 0, Medium, Increase → High.
		{"spec example", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeMedium, step(fandef.StepDirectionIncrease, false, true), fandef.FanModeHigh},
		{"low skips the missing medium", fandef.FanModeSequenceOffLowHigh, fandef.FanModeLow, step(fandef.StepDirectionIncrease, false, true), fandef.FanModeHigh},
		{"high stays", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeHigh, step(fandef.StepDirectionIncrease, false, true), fandef.FanModeHigh},
		{"high wraps to off", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeHigh, step(fandef.StepDirectionIncrease, true, true), fandef.FanModeOff},
		{"high wraps to low without LowestOff", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeHigh, step(fandef.StepDirectionIncrease, true, false), fandef.FanModeLow},
		{"off up to low", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeOff, step(fandef.StepDirectionIncrease, false, false), fandef.FanModeLow},
		{"low down to off", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeLow, step(fandef.StepDirectionDecrease, false, true), fandef.FanModeOff},
		{"low stays without LowestOff", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeLow, step(fandef.StepDirectionDecrease, false, false), fandef.FanModeLow},
		{"off stays without LowestOff", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeOff, step(fandef.StepDirectionDecrease, false, false), fandef.FanModeOff},
		{"off wraps down to high", fandef.FanModeSequenceOffLowMedHigh, fandef.FanModeOff, step(fandef.StepDirectionDecrease, true, true), fandef.FanModeHigh},
		{"auto down to high", fandef.FanModeSequenceOffLowMedHighAuto, fandef.FanModeAuto, step(fandef.StepDirectionDecrease, false, true), fandef.FanModeHigh},
		{"auto up stays auto", fandef.FanModeSequenceOffLowMedHighAuto, fandef.FanModeAuto, step(fandef.StepDirectionIncrease, false, true), fandef.FanModeAuto},
		{"auto up wraps to off", fandef.FanModeSequenceOffLowMedHighAuto, fandef.FanModeAuto, step(fandef.StepDirectionIncrease, true, true), fandef.FanModeOff},
		{"off-high only", fandef.FanModeSequenceOffHigh, fandef.FanModeOff, step(fandef.StepDirectionIncrease, false, true), fandef.FanModeHigh},
	}
	for _, c := range cases {
		features := fandef.FeatureStep
		if c.seq == fandef.FanModeSequenceOffLowMedHighAuto {
			features |= fandef.FeatureAuto
		}
		d := &device{st: fandef.State{FanMode: c.from}}
		srv := newBasic(t, d, c.seq, features)
		if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, c.req); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := *d.last().FanMode; got != c.want {
			t.Errorf("%s: mode %d, want %d", c.name, got, c.want)
		}
	}
}

func TestStepPayloadsAndStepper(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	st := &stepper{plainDevice: plainDevice{d}}
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: st, Stepper: st, Features: fandef.FeatureStep, Sequence: fandef.FanModeSequenceOffHigh})
	if err != nil {
		t.Fatal(err)
	}
	// The wire payload, decoded through the definition: defaults applied.
	if _, err := invokeWire(ctx, srv, fandef.CmdStep, map[uint8]any{0: uint64(1)}); err != nil {
		t.Fatal(err)
	}
	if got := st.steps[0]; got != (stepCall{Direction: 1, Wrap: false, LowestOff: true}) {
		t.Errorf("wire step = %+v", got)
	}
	if _, err := invokeWire(ctx, srv, fandef.CmdStep, map[uint8]any{0: uint64(0), 1: true, 2: false}); err != nil || st.steps[1] != (stepCall{0, true, false}) {
		t.Errorf("wire step with fields: %v %+v", err, st.steps)
	}
	for name, fields := range map[string]any{
		"no direction":   map[uint8]any{1: true},
		"direction text": map[uint8]any{0: "up"},
		"nil":            nil,
	} {
		if _, err := invokeWire(ctx, srv, fandef.CmdStep, fields); statusOf(t, err) != contract.StatusInvalidCommand {
			t.Errorf("%s: %v, want InvalidCommand", name, err)
		}
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, map[uint8]any{0: uint64(1)}); statusOf(t, err) != contract.StatusInvalidCommand {
		t.Errorf("a tag map handed over: %v, want InvalidCommand", err)
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, fandef.StepRequest{Direction: 2}); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("direction 2: %v, want ConstraintError", err)
	}
	st.err = errors.New("motor")
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, fandef.StepRequest{Direction: fandef.StepDirectionIncrease}); !errors.Is(err, st.err) {
		t.Errorf("stepper failure: %v", err)
	}
	if len(d.applied) != 0 {
		t.Error("a Stepper host also received the default step")
	}
	noStep := newBasic(t, d, fandef.FanModeSequenceOffHigh, 0)
	if _, err := noStep.MatterInvoke(ctx, fandef.CmdStep, fandef.StepRequest{Direction: fandef.StepDirectionIncrease}); statusOf(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("Step without STEP: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, 0x01, nil); statusOf(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: %v", err)
	}
}
