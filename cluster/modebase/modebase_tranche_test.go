// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	"thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	"thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	"thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	"thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	"thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	rtcc "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/cluster/spec/waterheatermode"
	"thingfabric.dev/go-fabric/im"
)

var ovenModes = []modebase.ModeOption{
	{Label: "Bake", Mode: 0, Tags: tags(modebase.OvenTagBake)},
	{Label: "Convection", Mode: 1, Tags: tags(modebase.OvenTagConvection)},
}

var fridgeModes = []modebase.ModeOption{
	{Label: "Auto", Mode: 0, Tags: tags(modebase.TagAuto)},
	{Label: "Rapid Cool", Mode: 1, Tags: tags(modebase.RefrigeratorTagRapidCool)},
}

var microwaveModes = []modebase.ModeOption{
	{Label: "Normal", Mode: 0, Tags: tags(modebase.MicrowaveTagNormal)},
	{Label: "Defrost", Mode: 1, Tags: tags(modebase.MicrowaveTagDefrost)},
}

var evseModes = []modebase.ModeOption{
	{Label: "Manual", Mode: 0, Tags: tags(modebase.EvseTagManual)},
	{Label: "Time of use", Mode: 1, Tags: tags(modebase.EvseTagTimeOfUse)},
}

var waterHeaterModes = []modebase.ModeOption{
	{Label: "Off", Mode: 0, Tags: tags(modebase.WaterHeaterTagOff)},
	{Label: "Manual", Mode: 1, Tags: tags(modebase.WaterHeaterTagManual)},
	{Label: "Timed", Mode: 2, Tags: tags(modebase.WaterHeaterTagTimed)},
}

var demModes = []modebase.ModeOption{
	{Label: "No optimization", Mode: 0, Tags: tags(modebase.DemTagNoOptimization)},
	{Label: "Local", Mode: 1, Tags: tags(modebase.DemTagLocalOptimization)},
	{Label: "Grid", Mode: 2, Tags: tags(modebase.DemTagGridOptimization)},
	{Label: "Device", Mode: 3, Tags: tags(modebase.DemTagDeviceOptimization, modebase.DemTagLocalOptimization)},
}

func mode(label string, value uint8, values ...uint16) modebase.ModeOption {
	return modebase.ModeOption{Label: label, Mode: value, Tags: tags(values...)}
}

// TestTrancheConstructionChecks walks each new derivation's
// #assertSupportedModes: the fixtures pass, and each case breaks one rule.
func TestTrancheConstructionChecks(t *testing.T) {
	t.Parallel()
	c := &changer{}
	cases := []struct {
		name  string
		build func(modebase.Config) (*modebase.Server, error)
		modes []modebase.ModeOption
		want  error
	}{
		// The fixtures themselves.
		{"oven", modebase.NewOvenMode, ovenModes, nil},
		{"fridge", modebase.NewRefrigeratorAndTemperatureControlledCabinetMode, fridgeModes, nil},
		{"microwave", modebase.NewMicrowaveOvenMode, microwaveModes, nil},
		{"evse", modebase.NewEnergyEvseMode, evseModes, nil},
		{"water heater", modebase.NewWaterHeaterMode, waterHeaterModes, nil},
		{"dem", modebase.NewDeviceEnergyManagementMode, demModes, nil},
		// OvenMode: at least one Bake mode.
		{"oven without Bake", modebase.NewOvenMode, []modebase.ModeOption{mode("G", 0, modebase.OvenTagGrill), mode("R", 1, modebase.OvenTagRoast)}, modebase.ErrRequiredTag},
		// RefrigeratorAndTemperatureControlledCabinetMode: at least one Auto mode.
		{"fridge without Auto", modebase.NewRefrigeratorAndTemperatureControlledCabinetMode, []modebase.ModeOption{mode("C", 0, modebase.RefrigeratorTagRapidCool), mode("F", 1, modebase.RefrigeratorTagRapidFreeze)}, modebase.ErrRequiredTag},
		// MicrowaveOvenMode: exactly one Normal, never with Defrost.
		{"microwave without Normal", modebase.NewMicrowaveOvenMode, []modebase.ModeOption{mode("D", 0, modebase.MicrowaveTagDefrost), mode("Q", 1, modebase.TagQuick)}, modebase.ErrRequiredTag},
		{"microwave with two Normal", modebase.NewMicrowaveOvenMode, []modebase.ModeOption{mode("N", 0, modebase.MicrowaveTagNormal), mode("NQ", 1, modebase.MicrowaveTagNormal, modebase.TagQuick)}, modebase.ErrRequiredTag},
		// MicrowaveOvenMode's ModeTags is "max 8": a mode without tags is
		// allowed there, and nowhere else.
		{"microwave mode without tags", modebase.NewMicrowaveOvenMode, append(microwaveModes[:2:2], mode("Plain", 2)), nil},
		{"microwave mode with nine tags", modebase.NewMicrowaveOvenMode, append(microwaveModes[:2:2], mode("Many", 2, 0, 1, 2, 3, 4, 5, 6, 7, 8)), modebase.ErrTagCount},
		{"oven mode without tags", modebase.NewOvenMode, append(ovenModes[:2:2], mode("Plain", 2)), modebase.ErrTagCount},
		{"microwave Normal with Defrost", modebase.NewMicrowaveOvenMode, []modebase.ModeOption{mode("ND", 0, modebase.MicrowaveTagNormal, modebase.MicrowaveTagDefrost), mode("Q", 1, modebase.TagQuick)}, modebase.ErrTagCombination},
		// EnergyEvseMode: a Manual mode without TimeOfUse and SolarCharging.
		{"evse without Manual", modebase.NewEnergyEvseMode, []modebase.ModeOption{mode("T", 0, modebase.EvseTagTimeOfUse), mode("S", 1, modebase.EvseTagSolarCharging)}, modebase.ErrRequiredTag},
		{"evse Manual only with TimeOfUse", modebase.NewEnergyEvseMode, []modebase.ModeOption{mode("MT", 0, modebase.EvseTagManual, modebase.EvseTagTimeOfUse), mode("S", 1, modebase.EvseTagSolarCharging)}, modebase.ErrRequiredTag},
		{"evse Manual only with SolarCharging", modebase.NewEnergyEvseMode, []modebase.ModeOption{mode("MS", 0, modebase.EvseTagManual, modebase.EvseTagSolarCharging), mode("T", 1, modebase.EvseTagTimeOfUse)}, modebase.ErrRequiredTag},
		{"evse Manual with V2X", modebase.NewEnergyEvseMode, []modebase.ModeOption{mode("MV", 0, modebase.EvseTagManual, modebase.EvseTagV2X), mode("T", 1, modebase.EvseTagTimeOfUse)}, nil},
		// WaterHeaterMode: Manual and Off both present; Off, Manual and
		// Timed only in single-tag modes.
		{"water heater without Off", modebase.NewWaterHeaterMode, []modebase.ModeOption{mode("M", 0, modebase.WaterHeaterTagManual), mode("T", 1, modebase.WaterHeaterTagTimed)}, modebase.ErrRequiredTag},
		{"water heater without Manual", modebase.NewWaterHeaterMode, []modebase.ModeOption{mode("O", 0, modebase.WaterHeaterTagOff), mode("T", 1, modebase.WaterHeaterTagTimed)}, modebase.ErrRequiredTag},
		{"water heater Timed with another tag", modebase.NewWaterHeaterMode, append(waterHeaterModes[:2:2], mode("TQ", 2, modebase.WaterHeaterTagTimed, modebase.TagQuick)), modebase.ErrTagCombination},
		{"water heater Manual with a manufacturer tag", modebase.NewWaterHeaterMode, []modebase.ModeOption{waterHeaterModes[0], {Label: "M", Mode: 1, Tags: []modebase.ModeTag{{Value: modebase.WaterHeaterTagManual}, mfg(0xFFF1, 0x8000)}}}, modebase.ErrTagCombination},
		{"water heater Off and Manual together", modebase.NewWaterHeaterMode, append(waterHeaterModes[:2:2], mode("OM", 2, modebase.WaterHeaterTagOff, modebase.WaterHeaterTagManual)), modebase.ErrTagCombination},
		// DeviceEnergyManagementMode: NoOptimization, LocalOptimization and
		// GridOptimization present; NoOptimization never with them.
		{"dem without Grid", modebase.NewDeviceEnergyManagementMode, demModes[:2], modebase.ErrRequiredTag},
		{"dem without NoOptimization", modebase.NewDeviceEnergyManagementMode, demModes[1:], modebase.ErrRequiredTag},
		{"dem without Local", modebase.NewDeviceEnergyManagementMode, []modebase.ModeOption{demModes[0], demModes[2]}, modebase.ErrRequiredTag},
		{"dem NoOptimization with Device", modebase.NewDeviceEnergyManagementMode, append(demModes[:3:3], mode("ND", 3, modebase.DemTagNoOptimization, modebase.DemTagDeviceOptimization)), modebase.ErrTagCombination},
		{"dem NoOptimization with Grid", modebase.NewDeviceEnergyManagementMode, append(demModes[:3:3], mode("NG", 3, modebase.DemTagNoOptimization, modebase.DemTagGridOptimization)), modebase.ErrTagCombination},
	}
	for _, tc := range cases {
		if _, err := tc.build(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: tc.modes, CurrentMode: tc.modes[0].Mode}); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	// The ModeBase rules and ModeUtils.assertMode hold for the new
	// derivations too.
	if _, err := modebase.NewOvenMode(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: ovenModes[:1]}); !errors.Is(err, modebase.ErrModeCount) {
		t.Errorf("one oven mode: %v", err)
	}
	// An unsupported initial CurrentMode is the first supported mode
	// (ModeUtils.supportedModeOrFirst).
	if srv, err := modebase.NewEnergyEvseMode(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: evseModes, CurrentMode: 9, Logger: slog.New(slog.DiscardHandler)}); err != nil {
		t.Errorf("evse current mode 9: %v", err)
	} else if got := current(srv); got != evseModes[0].Mode {
		t.Errorf("evse current mode 9: CurrentMode %d, want the first supported %d", got, evseModes[0].Mode)
	}
	// A Changer is required where ChangeToMode is accepted, and only there.
	if _, err := modebase.NewOvenMode(modebase.Config{Version: versiontest.Profile(), SupportedModes: ovenModes}); !errors.Is(err, modebase.ErrNoChanger) {
		t.Errorf("oven without changer: %v", err)
	}
	if _, err := modebase.NewMicrowaveOvenMode(modebase.Config{Version: versiontest.Profile(), SupportedModes: microwaveModes}); err != nil {
		t.Errorf("microwave without changer: %v", err)
	}
	if _, err := modebase.NewOvenMode(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: ovenModes, Features: modebase.Feature(rvcrunmode.FeatureDirectModeChange)}); !errors.Is(err, modebase.ErrUnknownFeature) {
		t.Errorf("DIRECTMODECH on OvenMode: %v", err)
	}
}

// TestChangeToModeAcceptsGeneratedRequests: the bridge hands the new
// derivations the generated definitions' ChangeToModeRequest and the old
// four cluster/wire's; MatterInvoke takes both.
func TestChangeToModeAcceptsGeneratedRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		build func(modebase.Config) (*modebase.Server, error)
		modes []modebase.ModeOption
		req   any
	}{
		{modebase.NewOvenMode, ovenModes, ovenmode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewRefrigeratorAndTemperatureControlledCabinetMode, fridgeModes, rtcc.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewEnergyEvseMode, evseModes, energyevsemode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewWaterHeaterMode, waterHeaterModes, waterheatermode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewDeviceEnergyManagementMode, demModes, deviceenergymanagementmode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewLaundryWasherMode, laundryModes, laundrywashermode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewDishwasherMode, dishModes, dishwashermode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewRvcRunMode, runModes, rvcrunmode.ChangeToModeRequest{NewMode: 1}},
		{modebase.NewRvcCleanMode, cleanModes, rvccleanmode.ChangeToModeRequest{NewMode: 2}},
		{modebase.NewOvenMode, ovenModes, ovenmode.ChangeToModeRequest{NewMode: 1}},
	} {
		c := &changer{}
		srv, err := tc.build(modebase.Config{Version: versiontest.Profile(), Changer: c, SupportedModes: tc.modes, CurrentMode: tc.modes[0].Mode})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, tc.req)
		if err != nil || !isResponse(srv, resp, modeResponse{Status: uint8(modebase.Status(rvcrunmode.ModeChangeStatusSuccess))}) || current(srv) == tc.modes[0].Mode || len(c.asked) != 1 {
			t.Errorf("0x%04X %T: %+v, %v, current %d", srv.MatterDescribe().ID, tc.req, resp, err, current(srv))
		}
		// An unsupported mode through a generated request: UnsupportedMode.
		resp, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, ovenmode.ChangeToModeRequest{NewMode: 200})
		if r, ok := responseOf(srv, resp); err != nil || !ok || r.Status != uint8(modebase.Status(rvcrunmode.ModeChangeStatusUnsupportedMode)) {
			t.Errorf("0x%04X unsupported mode: %+v, %v", srv.MatterDescribe().ID, resp, err)
		}
	}
}

// TestMicrowaveOvenModeAcceptsNoCommand: the definition's ChangeToMode is
// "X", so the server answers UNSUPPORTED_COMMAND whatever the payload.
func TestMicrowaveOvenModeAcceptsNoCommand(t *testing.T) {
	t.Parallel()
	srv, err := modebase.NewMicrowaveOvenMode(modebase.Config{Version: versiontest.Profile(), SupportedModes: microwaveModes})
	if err != nil {
		t.Fatal(err)
	}
	if len(srv.MatterDescribe().AcceptedCommands) != 0 || len(srv.MatterDescribe().GeneratedCommands) != 0 {
		t.Errorf("command lists %v / %v", srv.MatterDescribe().AcceptedCommands, srv.MatterDescribe().GeneratedCommands)
	}
	var sce im.StatusCodeError
	for _, req := range []any{microwaveovenmode.ChangeToModeRequest{NewMode: 1}} {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, req); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedCommand {
			t.Errorf("%T: %v", req, err)
		}
	}
	// The device still moves CurrentMode out of band.
	if err := srv.SetCurrentMode(context.Background(), 1); err != nil || current(srv) != 1 {
		t.Errorf("SetCurrentMode: %v", err)
	}
}

// TestMicrowaveOvenModeAcceptsAModeWithoutTags: MicrowaveOvenMode's
// ModeTags constraint has no lower bound, where every other derivation's
// has one; the bound is read from each derivation's generated
// definition, so a mode without tags is accepted here and refused by
// OvenMode.
func TestMicrowaveOvenModeAcceptsAModeWithoutTags(t *testing.T) {
	t.Parallel()
	srv, err := modebase.NewMicrowaveOvenMode(modebase.Config{Version: versiontest.Profile(), SupportedModes: append(microwaveModes[:2:2], mode("Plain", 2))})
	if err != nil {
		t.Fatalf("MicrowaveOvenMode with a mode without tags: %v", err)
	}
	if got := supportedModes(t, srv); len(got) != 3 || len(got[2].Tags) != 0 {
		t.Errorf("SupportedModes = %+v, want the third mode without tags", got)
	}
	if _, err := modebase.NewOvenMode(modebase.Config{Version: versiontest.Profile(), Changer: &changer{}, SupportedModes: append(ovenModes[:2:2], mode("Plain", 2))}); !errors.Is(err, modebase.ErrTagCount) {
		t.Errorf("OvenMode with a mode without tags: %v, want ErrTagCount", err)
	}
}
