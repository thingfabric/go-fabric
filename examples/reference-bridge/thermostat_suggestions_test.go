// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// TestDemoThermostatServesSuggestions: the demo thermostat serves
// ThermostatSuggestions by default, without --extensions, and a
// suggestion of one of its presets is taken and followed on the device's
// clock, the system clock here, as matter.js's default
// hasSynchronizedTime reads the host clock.
func TestDemoThermostatServesSuggestions(t *testing.T) {
	t.Parallel()
	opts := device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("demo-thermostat"), Name: "Thermostat"}
	d, err := newDemoThermostat("Thermostat").device(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if fm, _ := d.Thermostat().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm.(uint32)&uint32(thermostatdef.FeatureThermostatSuggestions) == 0 {
		t.Errorf("FeatureMap 0x%X does not serve TSUGGEST by default", fm)
	}
	srv := d.Thermostat()
	if got := srv.Get(t.Context()).MaxThermostatSuggestions; got != 5 {
		t.Errorf("MaxThermostatSuggestions %d, want 5", got)
	}
	handle := []byte("UserDef")
	if _, err := srv.Underlying().MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), thermostatdef.CmdAddThermostatSuggestion,
		thermostatdef.AddThermostatSuggestionRequest{PresetHandle: handle, EffectiveTime: spec.Nullable[uint32]{Null: true}, ExpirationInMinutes: 30}); err != nil {
		t.Fatal(err)
	}
	if st := srv.Get(t.Context()); st.ActivePresetHandle == nil || !bytes.Equal(*st.ActivePresetHandle, handle) {
		t.Errorf("ActivePresetHandle %v, want %q", st.ActivePresetHandle, handle)
	}
}
