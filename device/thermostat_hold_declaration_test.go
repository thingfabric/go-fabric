// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/surface"
)

// holdSink is a thermostatdef.Sink that records the holds it is told and
// refuses each with err.
type holdSink struct {
	mu    sync.Mutex
	holds []uint8
	err   error
}

func (*holdSink) SetSystemMode(context.Context, thermostatdef.SystemModeEnum) error { return nil }

func (*holdSink) SetSetpoint(context.Context, datatype.AttributeID, int16, []thermostatdef.SetpointChange) error {
	return nil
}

func (h *holdSink) SetTemperatureSetpointHold(_ context.Context, hold thermostatdef.TemperatureSetpointHoldEnum) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds = append(h.holds, uint8(hold))
	return h.err
}

// TestThermostatDeclaresHoldAndRunningState: a declaration's Initial that
// sets TemperatureSetpointHold and ThermostatRunningState serves them on
// the kit's Thermostat server, with the hold also its duration, null —
// matter.js sets temperatureSetpointHoldDuration to null
// (ThermostatServer.ts:851-855 at 2fc8945be) — and a controller's hold
// write reaches the declared Sink,
// whose refusal refuses the write with its status. A declaration that
// sets neither serves neither.
func TestThermostatDeclaresHoldAndRunningState(t *testing.T) {
	t.Parallel()
	opts := func(key string) device.Options {
		return device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey(key), Name: key}
	}
	sink := &holdSink{}
	off, heating := thermostatdef.TemperatureSetpointHoldSetpointHoldOff, thermostatdef.RelayStateHeat
	d, err := device.NewThermostat(context.Background(), opts("thermo-hold"), thermostatdef.Declare{
		Features: thermostatdef.FeatureHeating,
		Initial:  thermostatdef.Patch{TemperatureSetpointHold: &off, ThermostatRunningState: &heating},
		Sink:     sink,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := d.Thermostat()
	for _, id := range []uint32{
		uint32(thermostatdef.AttrTemperatureSetpointHold), uint32(thermostatdef.AttrTemperatureSetpointHoldDuration),
		uint32(thermostatdef.AttrThermostatRunningState),
	} {
		if _, ok := srv.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id)); !ok {
			t.Errorf("attribute 0x%04X not served", id)
		}
	}
	st := srv.Get(context.Background())
	if st.TemperatureSetpointHold != off || st.ThermostatRunningState != heating || st.TemperatureSetpointHoldDuration != nil {
		t.Errorf("state hold %v running %v duration %v, want %v / %v / null",
			st.TemperatureSetpointHold, st.ThermostatRunningState, st.TemperatureSetpointHoldDuration, off, heating)
	}

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.Underlying().MatterWrite(ctx, thermostatdef.AttrTemperatureSetpointHold, uint8(1)); err != nil {
		t.Fatal(err)
	}
	sink.err = spec.Errorf(contract.StatusBusy, "device busy")
	_, err = srv.Underlying().MatterWrite(ctx, thermostatdef.AttrTemperatureSetpointHold, uint8(0))
	var sc im.StatusCodeError
	if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusBusy {
		t.Errorf("refused hold write: %v, want BUSY", err)
	}
	if got := srv.Get(context.Background()).TemperatureSetpointHold; got != thermostatdef.TemperatureSetpointHoldSetpointHoldOn {
		t.Errorf("TemperatureSetpointHold = %v after the refusal, want SetpointHoldOn", got)
	}
	if !slices.Equal(sink.holds, []uint8{1, 0}) {
		t.Errorf("Sink holds %v, want [1 0]", sink.holds)
	}

	plain, err := device.NewThermostat(context.Background(), opts("thermo-plain"), thermostatdef.Declare{Features: thermostatdef.FeatureHeating})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Thermostat().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), thermostatdef.AttrTemperatureSetpointHold); ok {
		t.Error("TemperatureSetpointHold served without the declaration setting it")
	}
}
