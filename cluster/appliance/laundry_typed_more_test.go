// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	"thingfabric.dev/go-fabric/cluster/appliance"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestTypedLaundrySetRefusals: an attribute the server does not serve is
// refused before anything is stored, and the dryer's SupportedDrynessLevels
// is the configuration's.
func TestTypedLaundrySetRefusals(t *testing.T) {
	t.Parallel()
	washer, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:  versiontest.Profile(),
		Features: lwc.FeatureSpin, SpinSpeeds: []string{"400", "800"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := washer.SetAttributes(context.Background(), specbase.Values{lwc.AttrNumberOfRinses: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("NumberOfRinses without RINSE: %v", err)
	}

	dryer, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow, ldc.DrynessLevelExtra}})
	if err != nil {
		t.Fatal(err)
	}
	if err := dryer.SetAttributes(context.Background(), specbase.Values{0x7F: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v", err)
	}
	s := wrapseam.Wrap[ldc.Server](dryer)
	if err := s.Set(context.Background(), ldc.Patch{SupportedDrynessLevels: ptrTo([]ldc.DrynessLevelEnum{ldc.DrynessLevelLow})}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("SupportedDrynessLevels: %v", err)
	}
	if err := s.Set(context.Background(), ldc.Patch{SupportedDrynessLevels: ptrTo([]ldc.DrynessLevelEnum{ldc.DrynessLevelLow, ldc.DrynessLevelExtra})}); err != nil {
		t.Errorf("the configured levels themselves: %v", err)
	}
}

// TestTypedWasherConfiguredLists: SpinSpeeds and SupportedRinses are the
// configuration's — their own value is no change, any other is refused.
func TestTypedWasherConfiguredLists(t *testing.T) {
	t.Parallel()
	washer, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:    versiontest.Profile(),
		Features:   lwc.FeatureSpin | lwc.FeatureRinse,
		SpinSpeeds: []string{"400", "800"}, SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal},
		NumberOfRinses: lwc.NumberOfRinsesNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[lwc.Server](washer)
	if err := s.Set(context.Background(), lwc.Patch{SpinSpeeds: ptrTo([]string{"400", "800"}), SupportedRinses: ptrTo([]lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal})}); err != nil {
		t.Errorf("the configured lists themselves: %v", err)
	}
	if err := s.Set(context.Background(), lwc.Patch{SpinSpeeds: ptrTo([]string{"1200"})}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("other SpinSpeeds: %v", err)
	}
	if err := s.Set(context.Background(), lwc.Patch{SupportedRinses: ptrTo([]lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesExtra})}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("other SupportedRinses: %v", err)
	}
	if err := s.Set(context.Background(), lwc.Patch{NumberOfRinses: ptrTo(lwc.NumberOfRinsesExtra)}); specserver.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("a NumberOfRinses outside SupportedRinses: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidInState)
	}
	// The stored list form compares as the configured list too.
	stored, _ := washer.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lwc.AttrSupportedRinses)
	if err := washer.SetAttributes(context.Background(), specbase.Values{lwc.AttrSupportedRinses: stored}); err != nil {
		t.Errorf("the stored SupportedRinses: %v", err)
	}
}
