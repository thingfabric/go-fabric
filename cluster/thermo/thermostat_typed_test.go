// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func ptrOf[T any](v T) *T { return &v }

// typedThermostat is the self-held Thermostat server (HEAT, COOL, AUTO;
// heating 20.00 °C, cooling 26.00 °C, deadband 2.0 °C) under its typed
// server.
func typedThermostat(t *testing.T) *tdef.Server {
	t.Helper()
	srv, err := thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile()))
	if err != nil {
		t.Fatal(err)
	}
	return wrapseam.Wrap[tdef.Server](srv)
}

func TestThermostatTypedSetGetOnChanged(t *testing.T) {
	t.Parallel()
	s := typedThermostat(t)
	var changes [][]datatype.AttributeID
	unsubscribe := s.OnChanged(func(_ context.Context, _ tdef.State, change contract.Change) {
		changed := change.Attributes
		changes = append(changes, changed)
	})
	defer unsubscribe()

	// A heating setpoint 1.00 °C below cooling: the reconcile moves the
	// cooling setpoint to keep the 2.0 °C deadband, as a write's does.
	if err := s.Set(context.Background(), tdef.Patch{
		OccupiedHeatingSetpoint: ptrOf(int16(2500)),
		LocalTemperature:        ptrOf(spec.ValueOf(int16(2150))),
		SystemMode:              ptrOf(tdef.SystemModeHeat),
	}); err != nil {
		t.Fatal(err)
	}
	st := s.Get(context.Background())
	if st.OccupiedHeatingSetpoint != 2500 || st.OccupiedCoolingSetpoint != 2700 || st.SystemMode != tdef.SystemModeHeat ||
		st.LocalTemperature == nil || *st.LocalTemperature != 2150 {
		t.Errorf("state %+v", st)
	}
	want := []datatype.AttributeID{tdef.AttrLocalTemperature, tdef.AttrOccupiedCoolingSetpoint, tdef.AttrOccupiedHeatingSetpoint, tdef.AttrSystemMode}
	if len(changes) != 1 || !slices.Equal(changes[0], want) {
		t.Errorf("changes %v, want [%v]", changes, want)
	}
	if err := s.Set(context.Background(), tdef.Patch{LocalTemperature: new(spec.NullOf[int16]())}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()); got.LocalTemperature != nil {
		t.Errorf("LocalTemperature after null: %d", *got.LocalTemperature)
	}

	// Above MaxHeatSetpointLimit: nothing of the patch is stored.
	if err := s.Set(context.Background(), tdef.Patch{OccupiedHeatingSetpoint: ptrOf(int16(3500)), SystemMode: ptrOf(tdef.SystemModeCool)}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("a setpoint above its limit: %v", err)
	}
	if got := s.Get(context.Background()); got.OccupiedHeatingSetpoint != 2500 || got.SystemMode != tdef.SystemModeHeat {
		t.Errorf("a refused patch stored %+v", got)
	}
	if err := s.Set(context.Background(), tdef.Patch{ControlSequenceOfOperation: ptrOf(tdef.ControlSequenceOfOperationEnum(0))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("ControlSequenceOfOperation: %v", err)
	}
}

func TestThermostatTypedHandleReplacesTheCommand(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := typedThermostat(t)
	var got []tdef.SetpointRaiseLowerRequest
	if err := s.HandleSetpointRaiseLower(func(_ context.Context, req tdef.SetpointRaiseLowerRequest) (struct{}, error) {
		got = append(got, req)
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	req := tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 10}
	if _, err := s.Underlying().MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, req); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != req || s.Get(context.Background()).OccupiedHeatingSetpoint != 2000 {
		t.Errorf("the host's handler saw %v; heating %d", got, s.Get(context.Background()).OccupiedHeatingSetpoint)
	}
	if err := s.HandleSetpointRaiseLower(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Underlying().MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, &req); err != nil {
		t.Fatal(err)
	}
	if h := s.Get(context.Background()).OccupiedHeatingSetpoint; h != 2100 || len(got) != 1 {
		t.Errorf("after nil: heating %d, host calls %d", h, len(got))
	}
	// SetActivePresetRequest needs the Presets feature.
	if err := s.HandleSetActivePresetRequest(func(context.Context, tdef.SetActivePresetRequestRequest) (struct{}, error) {
		return struct{}{}, nil
	}); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("a command the selection does not accept: %v", err)
	}
}

func TestThermostatTypedEmitAndOnWrite(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := typedThermostat(t)
	// The server serves none of the event feature TEVT's events.
	if err := s.RecordSystemModeChange(context.Background(), tdef.SystemModeChangeEvent{}); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event outside EventList: %v", err)
	}
	refusal := errors.New("the boiler is in service")
	var seen []int16
	if err := s.OnWrite(func(_ context.Context, next tdef.State, attrID datatype.AttributeID) error {
		if attrID == tdef.AttrOccupiedHeatingSetpoint {
			seen = append(seen, next.OccupiedHeatingSetpoint)
			return refusal
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Underlying().MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int64(2100)); !errors.Is(err, refusal) {
		t.Fatalf("a vetoed write: %v", err)
	}
	if len(seen) != 1 || seen[0] != 2100 || s.Get(context.Background()).OccupiedHeatingSetpoint != 2000 {
		t.Errorf("the veto saw %v; heating %d", seen, s.Get(context.Background()).OccupiedHeatingSetpoint)
	}
}

// TestThermostatTypedSetPresets: the host sets Presets and
// ActivePresetHandle through the typed Set, as through SetPresets and
// SetActivePresetHandle — validated against the preset rules; a refused
// preset list leaves the other attributes of the patch unset.
func TestThermostatTypedSetPresets(t *testing.T) {
	t.Parallel()
	srv, err := thermo.NewThermostat(unconfiguredPresets())
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[tdef.Server](srv)

	// A handle the old list does not hold is refused (NOT_FOUND), and the
	// patch's LocalTemperature is not stored.
	if err := s.Set(context.Background(), tdef.Patch{
		Presets:          ptrOf([]tdef.PresetStruct{newPreset(withHandle([]byte{1, 2, 3, 4}))}),
		LocalTemperature: ptrOf(spec.ValueOf(int16(2150))),
	}); specserver.StatusOf(err) != contract.StatusNotFound {
		t.Fatalf("a preset with an unknown handle: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusNotFound)
	}
	if st := s.Get(context.Background()); len(st.Presets) != 0 || st.LocalTemperature != nil {
		t.Fatalf("a refused patch stored %+v / %v", st.Presets, st.LocalTemperature)
	}

	if err := s.Set(context.Background(), tdef.Patch{Presets: ptrOf([]tdef.PresetStruct{newPreset()}), LocalTemperature: ptrOf(spec.ValueOf(int16(2150)))}); err != nil {
		t.Fatal(err)
	}
	st := s.Get(context.Background())
	if len(st.Presets) != 1 || len(st.Presets[0].PresetHandle.Value) != 16 || st.LocalTemperature == nil || *st.LocalTemperature != 2150 {
		t.Fatalf("presets %+v, LocalTemperature %v", st.Presets, st.LocalTemperature)
	}
	handle := st.Presets[0].PresetHandle.Value
	if err := s.Set(context.Background(), tdef.Patch{ActivePresetHandle: new(spec.ValueOf(handle))}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()).ActivePresetHandle; got == nil || !slices.Equal(*got, handle) {
		t.Errorf("ActivePresetHandle %v, want %v", got, handle)
	}
	// The configuration's lists stay refused.
	if err := s.Set(context.Background(), tdef.Patch{NumberOfPresets: ptrOf(uint8(9))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("NumberOfPresets: %v", err)
	}
}
