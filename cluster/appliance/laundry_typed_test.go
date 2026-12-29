// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package appliance_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/spec"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func ptrTo[T any](v T) *T { return &v }

// TestTypedLaundryWasherControls drives the self-held washer controls
// through the typed server: Set checks the spin speed and the rinses, the
// configured lists are fixed, the cluster has no command and no event, and
// OnWrite vetoes a controller's write.
func TestTypedLaundryWasherControls(t *testing.T) {
	t.Parallel()
	srv, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
		Version:    versiontest.Profile(),
		Features:   lwc.FeatureSpin | lwc.FeatureRinse,
		SpinSpeeds: []string{"400", "800", "1200"}, SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal, lwc.NumberOfRinsesExtra},
		NumberOfRinses: lwc.NumberOfRinsesNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[lwc.Server](srv)
	changes := 0
	defer s.OnChanged(func(context.Context, lwc.State, contract.Change) { changes++ })()
	if err := s.Set(context.Background(), lwc.Patch{SpinSpeedCurrent: ptrTo(spec.ValueOf(uint8(2))), NumberOfRinses: ptrTo(lwc.NumberOfRinsesExtra)}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.SpinSpeedCurrent == nil || *st.SpinSpeedCurrent != 2 || st.NumberOfRinses != lwc.NumberOfRinsesExtra || changes != 1 {
		t.Errorf("state %+v, %d changes", st, changes)
	}
	if err := s.Set(context.Background(), lwc.Patch{SpinSpeedCurrent: ptrTo(spec.ValueOf(uint8(3)))}); err == nil {
		t.Error("a spin speed outside SpinSpeeds was set")
	}
	if err := s.Set(context.Background(), lwc.Patch{SpinSpeeds: &[]string{"1"}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("SpinSpeeds: %v", err)
	}
	if err := srv.Handle(0x00, nil); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("a command the cluster does not have: %v", err)
	}
	if err := srv.Emit(context.Background(), 1, 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event the cluster does not define: %v", err)
	}
	refusal := errors.New("not now")
	if err := s.OnWrite(func(context.Context, lwc.State, datatype.AttributeID) error { return refusal }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lwc.AttrSpinSpeedCurrent, uint64(0)); !errors.Is(err, refusal) {
		t.Errorf("a vetoed write: %v", err)
	}
}

// TestTypedLaundryDryerControls: Set checks the dryness level against the
// supported ones; the supported list is fixed.
func TestTypedLaundryDryerControls(t *testing.T) {
	t.Parallel()
	srv, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow, ldc.DrynessLevelExtra}})
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[ldc.Server](srv)
	if err := s.Set(context.Background(), ldc.Patch{SelectedDrynessLevel: ptrTo(spec.ValueOf(ldc.DrynessLevelExtra))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.SelectedDrynessLevel == nil || *st.SelectedDrynessLevel != ldc.DrynessLevelExtra {
		t.Errorf("state %+v", st)
	}
	if err := s.Set(context.Background(), ldc.Patch{SelectedDrynessLevel: ptrTo(spec.ValueOf(ldc.DrynessLevelNormal))}); err == nil {
		t.Error("an unsupported dryness level was set")
	}
	if err := s.Set(context.Background(), ldc.Patch{SupportedDrynessLevels: &[]ldc.DrynessLevelEnum{ldc.DrynessLevelLow}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("SupportedDrynessLevels: %v", err)
	}
}
