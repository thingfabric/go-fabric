// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package appliance_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/spec"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// oven is a host microwave: state, modes and the calls it received.
type oven struct {
	state     uint8
	noNormal  bool
	noStart   bool
	refuse    error
	params    []cooking
	cookTimes []uint32
}

type cooking struct {
	mode         uint8
	cookTime     uint32
	start        bool
	power, watts *uint8
}

func (o *oven) OperationalState(_ context.Context) uint8 { return o.state }
func (o *oven) NormalMode(_ context.Context) (uint8, bool) {
	return 0, !o.noNormal
}
func (o *oven) SupportedMode(_ context.Context, m uint8) bool { return m <= 1 }
func (o *oven) StartSupported(_ context.Context) bool         { return !o.noStart }
func (o *oven) SetCookingParameters(_ context.Context, mode uint8, cookTime uint32, start bool, power, watts *uint8) error {
	o.params = append(o.params, cooking{mode, cookTime, start, power, watts})
	return o.refuse
}

func (o *oven) ModifyCookTime(_ context.Context, cookTime uint32) error {
	o.cookTimes = append(o.cookTimes, cookTime)
	return o.refuse
}

func status(t *testing.T, err error) contract.Status {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		t.Fatalf("error %v carries no status", err)
	}
	return sce.MatterStatusCode()
}

func ptr[T any](v T) *T { return &v }

func newMicrowave(t *testing.T, o *oven, f mwo.Feature) *appliance.MicrowaveServer {
	t.Helper()
	srv, err := appliance.NewMicrowaveOvenControl(appliance.MicrowaveConfig{
		Version:  versiontest.Profile(),
		Features: f, Oven: o, Commands: []datatype.CommandID{mwo.CmdAddMoreTime}, MaxCookTime: 600,
		PowerSetting: 80, MinPower: 20, MaxPower: 80, PowerStep: 20,
		SupportedWatts: []uint16{300, 600, 900}, SelectedWattIndex: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestMicrowaveDefaults(t *testing.T) {
	t.Parallel()
	srv := newMicrowave(t, &oven{}, mwo.FeaturePowerAsNumber)
	if srv.CookTime() != appliance.DefaultCookTime {
		t.Errorf("CookTime %d", srv.CookTime())
	}
	// PowerSetting 100 is out of the PWRLMTS range 20..80 but within the
	// default 10..100 of a server without PWRLMTS.
	if _, err := appliance.NewMicrowaveOvenControl(appliance.MicrowaveConfig{
		Version:  versiontest.Profile(),
		Features: mwo.FeaturePowerAsNumber | mwo.FeaturePowerNumberLimits, Oven: &oven{},
		MaxCookTime: 600, PowerSetting: 100, MinPower: 20, MaxPower: 80, PowerStep: 20,
	}); !errors.Is(err, appliance.ErrMicrowaveValue) {
		t.Errorf("PowerSetting outside the limits: %v", err)
	}
	for name, cfg := range map[string]appliance.MicrowaveConfig{
		"no oven":         {Version: versiontest.Profile(), Features: mwo.FeaturePowerAsNumber, MaxCookTime: 60, PowerSetting: 100},
		"no max":          {Version: versiontest.Profile(), Features: mwo.FeaturePowerAsNumber, Oven: &oven{}, PowerSetting: 100},
		"cook above max":  {Version: versiontest.Profile(), Features: mwo.FeaturePowerAsNumber, Oven: &oven{}, MaxCookTime: 60, CookTime: 61, PowerSetting: 100},
		"no watts":        {Version: versiontest.Profile(), Features: mwo.FeaturePowerInWatts, Oven: &oven{}, MaxCookTime: 60},
		"no feature":      {Version: versiontest.Profile(), Oven: &oven{}, MaxCookTime: 60},
		"power off-step":  {Version: versiontest.Profile(), Features: mwo.FeaturePowerAsNumber, Oven: &oven{}, MaxCookTime: 60, PowerSetting: 15},
		"max above 86400": {Version: versiontest.Profile(), Features: mwo.FeaturePowerAsNumber, Oven: &oven{}, MaxCookTime: 86401, PowerSetting: 100},
	} {
		if _, err := appliance.NewMicrowaveOvenControl(cfg); err == nil {
			t.Errorf("%s: built", name)
		}
	}
}

// TestSetCookingParameters walks chip's HandleSetCookingParameters checks
// in order (MicrowaveOvenControlCluster.cpp:195-318).
func TestSetCookingParameters(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	f := mwo.FeaturePowerAsNumber | mwo.FeaturePowerNumberLimits
	for _, c := range []struct {
		name string
		o    *oven
		req  mwo.SetCookingParametersRequest
		want contract.Status
	}{
		{"running", &oven{state: 1}, mwo.SetCookingParametersRequest{}, contract.StatusInvalidInState},
		{"start unsupported", &oven{noStart: true}, mwo.SetCookingParametersRequest{StartAfterSetting: ptr(false)}, contract.StatusInvalidCommand},
		{"no normal mode", &oven{noNormal: true}, mwo.SetCookingParametersRequest{}, contract.StatusInvalidCommand},
		{"mode unsupported", &oven{}, mwo.SetCookingParametersRequest{CookMode: ptr(uint8(7))}, contract.StatusConstraintError},
		{"cook time 0", &oven{}, mwo.SetCookingParametersRequest{CookTime: ptr(uint32(0))}, contract.StatusConstraintError},
		{"cook time above max", &oven{}, mwo.SetCookingParametersRequest{CookTime: ptr(uint32(601))}, contract.StatusConstraintError},
		{"watt index with PWRNUM", &oven{}, mwo.SetCookingParametersRequest{WattSettingIndex: ptr(uint8(0))}, contract.StatusInvalidCommand},
		{"power below min", &oven{}, mwo.SetCookingParametersRequest{PowerSetting: ptr(uint8(10))}, contract.StatusConstraintError},
		{"power off step", &oven{}, mwo.SetCookingParametersRequest{PowerSetting: ptr(uint8(30))}, contract.StatusConstraintError},
		{"host refuses", &oven{refuse: errors.New("door open")}, mwo.SetCookingParametersRequest{}, contract.StatusFailure},
		{"host refuses with status", &oven{refuse: spec.Errorf(contract.StatusBusy, "busy")}, mwo.SetCookingParametersRequest{}, contract.StatusBusy},
	} {
		srv := newMicrowave(t, c.o, f)
		_, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, c.req)
		if got := status(t, err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if srv.CookTime() != appliance.DefaultCookTime {
			t.Errorf("%s: CookTime changed to %d", c.name, srv.CookTime())
		}
	}

	o := &oven{}
	srv := newMicrowave(t, o, f)
	// Defaults: the Normal mode, 30 s, the maximum power.
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{CookTime: ptr(uint32(120))}); err != nil {
		t.Fatal(err)
	}
	if got := o.params[0]; got.mode != 0 || got.cookTime != 120 || got.start || *got.power != 80 || got.watts != nil {
		t.Errorf("host saw %+v", got)
	}
	if srv.CookTime() != 120 {
		t.Errorf("CookTime %d", srv.CookTime())
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{CookMode: ptr(uint8(1)), PowerSetting: ptr(uint8(40)), StartAfterSetting: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if got := o.params[1]; got.mode != 1 || got.cookTime != 30 || !got.start || *got.power != 40 {
		t.Errorf("host saw %+v", got)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.AttrPowerSetting); v != uint8(40) {
		t.Errorf("PowerSetting %v", v)
	}
}

func TestSetCookingParametersWatts(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	o := &oven{}
	srv := newMicrowave(t, o, mwo.FeaturePowerInWatts)
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{PowerSetting: ptr(uint8(50))}); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("PowerSetting with WATTS: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{WattSettingIndex: ptr(uint8(3))}); status(t, err) != contract.StatusConstraintError {
		t.Errorf("index 3 of 3: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{WattSettingIndex: ptr(uint8(0))}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.AttrSelectedWattIndex); v != uint8(0) || *o.params[0].watts != 0 {
		t.Errorf("SelectedWattIndex %v", v)
	}
	// Default: the last index.
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.AttrSelectedWattIndex); v != uint8(2) {
		t.Errorf("SelectedWattIndex %v", v)
	}
	if err := srv.SetSelectedWattIndex(context.Background(), 3); err == nil {
		t.Error("watt index 3 set")
	}
	if err := srv.SetPowerSetting(context.Background(), 10); err == nil {
		t.Error("PowerSetting on WATTS set")
	}
	// SupportedWatts encodes as a list of unsigned integers.
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.AttrSupportedWatts)
	enc := tlv.NewEncoder()
	v.(spec.Encodable).EncodeTLV(enc, tlv.AnonymousTag())
	got, _ := enc.Bytes()
	want := spectest.Encode(t, wattsList{300, 600, 900})
	if !bytes.Equal(got, want) {
		t.Errorf("SupportedWatts % X, want % X", got, want)
	}
}

// wattsList is the reference encoding: the generated list encoder.
type wattsList []uint16

func (l wattsList) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	spec.PutList(spec.PutUint[uint16])(enc, tag, []uint16(l))
}

// TestAddMoreTime follows chip's HandleAddMoreTime
// (MicrowaveOvenControlCluster.cpp:320-339).
func TestAddMoreTime(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	o := &oven{state: 1} // running is fine
	srv := newMicrowave(t, o, mwo.FeaturePowerAsNumber)
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 60}); err != nil {
		t.Fatal(err)
	}
	if srv.CookTime() != 90 || o.cookTimes[0] != 90 {
		t.Errorf("CookTime %d, host %v", srv.CookTime(), o.cookTimes)
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 511}); status(t, err) != contract.StatusConstraintError {
		t.Errorf("past MaxCookTime: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 601}); status(t, err) != contract.StatusConstraintError {
		t.Errorf("above MaxCookTime: %v", err)
	}
	o.state = 3
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 1}); status(t, err) != contract.StatusInvalidInState {
		t.Errorf("in Error: %v", err)
	}
	o.state, o.refuse = 0, errors.New("no")
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 1}); status(t, err) != contract.StatusFailure {
		t.Errorf("refused: %v", err)
	}
	if srv.CookTime() != 90 {
		t.Errorf("CookTime %d", srv.CookTime())
	}
	if err := srv.SetCookTime(context.Background(), 0); status(t, err) != contract.StatusConstraintError {
		t.Errorf("SetCookTime(0): %v", err)
	}
	if err := srv.SetCookTime(context.Background(), 600); err != nil || srv.CookTime() != 600 {
		t.Errorf("SetCookTime(600): %v %d", err, srv.CookTime())
	}
	if err := srv.SetPowerSetting(context.Background(), 50); err != nil {
		t.Error(err)
	}
	if err := srv.SetSelectedWattIndex(context.Background(), 0); err == nil {
		t.Error("watt index on PWRNUM set")
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, "junk"); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("junk: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, "junk"); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("junk: %v", err)
	}
}

// washerListener records the controller changes it hears of.
type washerListener struct {
	spins  []*uint8
	rinses []lwc.NumberOfRinsesEnum
}

func (l *washerListener) SpinSpeedCurrentChanged(_ context.Context, s *uint8) {
	l.spins = append(l.spins, s)
}

func (l *washerListener) NumberOfRinsesChanged(_ context.Context, r lwc.NumberOfRinsesEnum) {
	l.rinses = append(l.rinses, r)
}

func TestLaundryWasherControls(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	l := &washerListener{}
	srv, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:  versiontest.Profile(),
		Features: lwc.FeatureSpin | lwc.FeatureRinse, Listener: l,
		SpinSpeeds: []string{"Off", "800", "1200"}, SpinSpeedCurrent: ptr(uint8(1)),
		SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal, lwc.NumberOfRinsesExtra}, NumberOfRinses: lwc.NumberOfRinsesNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	// An index past the list: CONSTRAINT_ERROR
	// (LaundryWasherControlsCluster.cpp:115-130); past "max 15" the
	// definition answers the same.
	for _, v := range []uint64{3, 16} {
		if _, err := srv.MatterWrite(ctx, lwc.AttrSpinSpeedCurrent, v); status(t, err) != contract.StatusConstraintError {
			t.Errorf("SpinSpeedCurrent %d: %v", v, err)
		}
	}
	// A defined but unsupported rinse count: INVALID_IN_STATE
	// (LaundryWasherControlsCluster.cpp:132-145).
	if _, err := srv.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(lwc.NumberOfRinsesMax)); status(t, err) != contract.StatusInvalidInState {
		t.Errorf("NumberOfRinses Max: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrSpinSpeedCurrent, uint64(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrSpinSpeedCurrent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrSpinSpeedCurrent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(lwc.NumberOfRinsesExtra)); err != nil {
		t.Fatal(err)
	}
	if len(l.spins) != 2 || *l.spins[0] != 2 || l.spins[1] != nil || len(l.rinses) != 1 || l.rinses[0] != lwc.NumberOfRinsesExtra {
		t.Errorf("listener heard %v %v", l.spins, l.rinses)
	}
	if srv.SpinSpeedCurrent() != nil || srv.NumberOfRinses() != lwc.NumberOfRinsesExtra {
		t.Errorf("state %v %v", srv.SpinSpeedCurrent(), srv.NumberOfRinses())
	}
	if err := srv.SetSpinSpeedCurrent(context.Background(), ptr(uint8(5))); status(t, err) != contract.StatusConstraintError {
		t.Errorf("SetSpinSpeedCurrent 5: %v", err)
	}
	if err := srv.SetSpinSpeedCurrent(context.Background(), ptr(uint8(0))); err != nil {
		t.Error(err)
	}
	if err := srv.SetNumberOfRinses(context.Background(), lwc.NumberOfRinsesNone); status(t, err) != contract.StatusInvalidInState {
		t.Errorf("SetNumberOfRinses None: %v", err)
	}
	if err := srv.SetNumberOfRinses(context.Background(), lwc.NumberOfRinsesNormal); err != nil {
		t.Error(err)
	}
	if len(l.spins) != 2 {
		t.Error("a device-side change reached the listener")
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lwc.AttrSpinSpeeds); len(v.([]string)) != 3 {
		t.Errorf("SpinSpeeds %v", v)
	}

	spinOnly, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{Version: versiontest.Profile(), Features: lwc.FeatureSpin, SpinSpeeds: []string{"Off"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := spinOnly.SetNumberOfRinses(context.Background(), lwc.NumberOfRinsesNormal); status(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("rinses without RINSE: %v", err)
	}
	if _, err := spinOnly.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(1)); status(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("write rinses without RINSE: %v", err)
	}
	rinseOnly, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{Version: versiontest.Profile(), Features: lwc.FeatureRinse, SupportedRinses: []lwc.NumberOfRinsesEnum{0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := rinseOnly.SetSpinSpeedCurrent(context.Background(), nil); status(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("spin without SPIN: %v", err)
	}
	for name, cfg := range map[string]appliance.WasherConfig{
		"spin index past list": {Version: versiontest.Profile(), Features: lwc.FeatureSpin, SpinSpeeds: []string{"Off"}, SpinSpeedCurrent: ptr(uint8(1))},
		"rinses not supported": {Version: versiontest.Profile(), Features: lwc.FeatureRinse, SupportedRinses: []lwc.NumberOfRinsesEnum{0}, NumberOfRinses: 1},
		"five rinses":          {Version: versiontest.Profile(), Features: lwc.FeatureRinse, SupportedRinses: []lwc.NumberOfRinsesEnum{0, 1, 2, 3, 0}},
		"no feature":           {Version: versiontest.Profile()},
	} {
		if _, err := appliance.NewLaundryWasherControls(cfg); err == nil {
			t.Errorf("%s: built", name)
		}
	}
}

type dryerListener struct{ levels []*ldc.DrynessLevelEnum }

func (l *dryerListener) SelectedDrynessLevelChanged(_ context.Context, level *ldc.DrynessLevelEnum) {
	l.levels = append(l.levels, level)
}

func TestLaundryDryerControls(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	l := &dryerListener{}
	srv, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{
		Version:                versiontest.Profile(),
		SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow, ldc.DrynessLevelNormal},
		SelectedDrynessLevel:   ptr(ldc.DrynessLevelNormal), Listener: l,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Unsupported level: CONSTRAINT_ERROR
	// (IsSupportedDrynessLevel, LaundryDryerControlsCluster.cpp:50-53).
	if _, err := srv.MatterWrite(ctx, ldc.AttrSelectedDrynessLevel, uint64(ldc.DrynessLevelMax)); status(t, err) != contract.StatusConstraintError {
		t.Errorf("Max: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, ldc.AttrSelectedDrynessLevel, uint64(ldc.DrynessLevelLow)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, ldc.AttrSelectedDrynessLevel, nil); err != nil {
		t.Fatal(err)
	}
	if len(l.levels) != 2 || *l.levels[0] != ldc.DrynessLevelLow || l.levels[1] != nil || srv.SelectedDrynessLevel() != nil {
		t.Errorf("listener %v, level %v", l.levels, srv.SelectedDrynessLevel())
	}
	if err := srv.SetSelectedDrynessLevel(context.Background(), ptr(ldc.DrynessLevelExtra)); status(t, err) != contract.StatusConstraintError {
		t.Errorf("SetSelected Extra: %v", err)
	}
	if err := srv.SetSelectedDrynessLevel(context.Background(), ptr(ldc.DrynessLevelLow)); err != nil || *srv.SelectedDrynessLevel() != ldc.DrynessLevelLow {
		t.Errorf("SetSelected Low: %v", err)
	}
	if err := srv.SetSelectedDrynessLevel(context.Background(), nil); err != nil {
		t.Error(err)
	}
	if _, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile()}); err == nil {
		t.Error("no levels built")
	}
	if _, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{0}, SelectedDrynessLevel: ptr(ldc.DrynessLevelMax)}); err == nil {
		t.Error("unsupported initial level built")
	}
	if _, err := srv.MatterInvoke(ctx, 0, nil); status(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("invoke: %v", err)
	}
}

// TestChangeReporting: each server reports a change with a data-version
// bump and a notification, through the generated server.
func TestChangeReporting(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	type server interface {
		MatterDataVersion() datatype.DataVersion
		OnAttributeChange(func(context.Context, contract.Change)) func()
	}
	mw := newMicrowave(t, &oven{}, mwo.FeaturePowerAsNumber)
	washer, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{Version: versiontest.Profile(), Features: lwc.FeatureSpin, SpinSpeeds: []string{"Off", "800"}})
	if err != nil {
		t.Fatal(err)
	}
	dryer, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{0, 1}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		srv    server
		change func() error
		attr   datatype.AttributeID
	}{
		{mw, func() error { return mw.SetCookTime(context.Background(), 60) }, mwo.AttrCookTime},
		{washer, func() error { return washer.SetSpinSpeedCurrent(context.Background(), ptr(uint8(1))) }, lwc.AttrSpinSpeedCurrent},
		{dryer, func() error { return dryer.SetSelectedDrynessLevel(context.Background(), ptr(ldc.DrynessLevelEnum(1))) }, ldc.AttrSelectedDrynessLevel},
	} {
		var seen []datatype.AttributeID
		stop := c.srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; seen = append(seen, ids...) })
		before := c.srv.MatterDataVersion()
		if err := c.change(); err != nil {
			t.Fatal(err)
		}
		stop()
		if c.srv.MatterDataVersion() == before || len(seen) != 1 || seen[0] != c.attr {
			t.Errorf("%T: version %d → %d, notified %v", c.srv, before, c.srv.MatterDataVersion(), seen)
		}
	}
	if _, err := washer.MatterInvoke(ctx, 0, nil); status(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("washer invoke: %v", err)
	}
	// A write without a listener stores the value.
	if _, err := washer.MatterWrite(ctx, lwc.AttrSpinSpeedCurrent, uint64(0)); err != nil || *washer.SpinSpeedCurrent() != 0 {
		t.Errorf("write: %v", err)
	}
	if err := mw.SetPowerSetting(context.Background(), 15); status(t, err) != contract.StatusConstraintError {
		t.Errorf("SetPowerSetting off step: %v", err)
	}
	watts := newMicrowave(t, &oven{}, mwo.FeaturePowerInWatts)
	if err := watts.SetSelectedWattIndex(context.Background(), 1); err != nil {
		t.Error(err)
	}
	if _, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{9}}); err == nil {
		t.Error("undefined dryness level built")
	}
}

// TestMicrowaveHostStatusPassesThrough: a host's contract.StatusError — by
// value or by pointer — answers its own status from SetCookingParameters
// and AddMoreTime, not FAILURE (docs/guides/ports.md; as OnOff and
// ClosureDimension do).
func TestMicrowaveHostStatusPassesThrough(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	busy := contract.StatusError{Status: contract.StatusBusy, Message: "door open"}
	for name, refusal := range map[string]error{"value": busy, "pointer": &busy} {
		srv := newMicrowave(t, &oven{refuse: refusal}, mwo.FeaturePowerAsNumber)
		if _, err := srv.MatterInvoke(ctx, mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{}); specserver.StatusOf(err) != contract.StatusBusy {
			t.Errorf("%s: SetCookingParameters refused with a host status answered %v, want BUSY", name, err)
		}
		if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 10}); specserver.StatusOf(err) != contract.StatusBusy {
			t.Errorf("%s: AddMoreTime refused with a host status answered %v, want BUSY", name, err)
		}
	}
	// Any other host error stays FAILURE.
	srv := newMicrowave(t, &oven{refuse: errors.New("door open")}, mwo.FeaturePowerAsNumber)
	if _, err := srv.MatterInvoke(ctx, mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 10}); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("AddMoreTime refused without a status answered %v, want FAILURE", err)
	}
}

// TestLaundryWasherControlsCertificationStep holds the answer
// connectedhomeip's TC-WASHERCTRL-2.2 expects in step 6
// (Test_TC_WASHERCTRL_2_2.yaml:86-95 at 043d5633): NumberOfRinses 4, a
// value NumberOfRinsesEnum does not define, is INVALID_IN_STATE — chip
// judges it as a rinse count the device does not support
// (LaundryWasherControlsCluster.cpp:132-145), where a check against the
// model's enum would answer CONSTRAINT_ERROR. A value past the enum's
// and None, unsupported, refused, so the check reads the written value
// rather than a None it fell back to.
func TestLaundryWasherControlsCertificationStep(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:         versiontest.Profile(),
		Features:        lwc.FeatureRinse,
		SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal}, NumberOfRinses: lwc.NumberOfRinsesNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(4)); status(t, err) != contract.StatusInvalidInState {
		t.Errorf("NumberOfRinses 4: %v, want INVALID_IN_STATE", err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(256)); status(t, err) != contract.StatusConstraintError {
		t.Errorf("NumberOfRinses 256: %v, want CONSTRAINT_ERROR", err)
	}
	if got := srv.NumberOfRinses(); got != lwc.NumberOfRinsesNormal {
		t.Errorf("NumberOfRinses after the refusals = %d, want Normal", got)
	}

	srv, err = appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:         versiontest.Profile(),
		Features:        lwc.FeatureRinse,
		SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal, lwc.NumberOfRinsesExtra}, NumberOfRinses: lwc.NumberOfRinsesNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(lwc.NumberOfRinsesExtra)); err != nil {
		t.Errorf("NumberOfRinses Extra, supported: %v, want success", err)
	}
	if got := srv.NumberOfRinses(); got != lwc.NumberOfRinsesExtra {
		t.Errorf("NumberOfRinses after a write of Extra = %d, want Extra", got)
	}
	if _, err := srv.MatterWrite(ctx, lwc.AttrNumberOfRinses, uint64(lwc.NumberOfRinsesNone)); status(t, err) != contract.StatusInvalidInState {
		t.Errorf("NumberOfRinses None, unsupported: %v, want INVALID_IN_STATE", err)
	}
	if got := srv.NumberOfRinses(); got != lwc.NumberOfRinsesExtra {
		t.Errorf("NumberOfRinses after a refused None = %d, want Extra", got)
	}
}
