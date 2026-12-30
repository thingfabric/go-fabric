// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// This module's own cases for the Presets and Occupancy features:
// SetActivePresetRequest (ThermostatServer.ts:512-556 at 2fc8945be), the
// active preset a direct setpoint write ends (:748-773), the setpoints in
// effect while unoccupied (:813-847), the atomic writes' fabric removal
// (AtomicWriteHandler.ts:386-396 at 2fc8945be) and the refusals of the
// request itself, the pending value the holding peer reads (:433-458), and
// the PresetStore. The server is called directly, a controller's request
// being a context with its fabric, subject, access check and command path.

// remoteCtx is a controller's request: node on fabric, granted every
// privilege, on endpoint 1.
func remoteCtx(fabric datatype.FabricIndex, node datatype.NodeID) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: node, FabricFiltered: true})
	ctx = im.WithAuthority(ctx, func(datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
		return contract.StatusSuccess
	})
	return im.WithCommandPath(ctx, im.ConcreteCommandPath{Endpoint: 1, Cluster: tdef.ClusterID, Command: tdef.CmdAtomicRequest})
}

// memoryPresetStore is a PresetStore in memory; fail refuses saves.
type memoryPresetStore struct {
	presets, active []byte
	saved           bool
	fail            error
}

func (m *memoryPresetStore) LoadPresets(context.Context) (presets, activeHandle []byte, ok bool, err error) {
	return m.presets, m.active, m.saved, nil
}

func (m *memoryPresetStore) SavePresets(_ context.Context, presets, activeHandle []byte) error {
	if m.fail != nil {
		return m.fail
	}
	m.presets, m.active, m.saved = presets, activeHandle, true
	return nil
}

func mustNew(t *testing.T, cfg thermo.ThermostatConfig) *thermo.ThermostatServer {
	t.Helper()
	if cfg.Clock == nil {
		cfg.Clock = clocktest.New(time.Unix(0, 0))
	}
	srv, err := thermo.NewThermostat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func setpointPreset(handle byte, heat, cool int16) tdef.PresetStruct {
	return newPreset(withHandle([]byte{handle}), func(p *tdef.PresetStruct) { p.HeatingSetpoint, p.CoolingSetpoint = &heat, &cool })
}

func activate(t *testing.T, srv *thermo.ThermostatServer, handle []byte) error {
	t.Helper()
	req := tdef.SetActivePresetRequestRequest{PresetHandle: spec.NullOf[[]byte]()}
	if handle != nil {
		req.PresetHandle = spec.ValueOf(handle)
	}
	_, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdSetActivePresetRequest, req)
	return err
}

func TestSetActivePresetRequest(t *testing.T) {
	t.Parallel()
	srv := mustNew(t, thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2200, 2700)}))
	wantStatusCode(t, activate(t, srv, []byte{2}), contract.StatusInvalidCommand, "Requested PresetHandle not found")

	if err := activate(t, srv, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActivePresetHandle(); !bytes.Equal(h, []byte{1}) {
		t.Errorf("active handle %x, want 01", h)
	}
	if h, c := readInt16(t, srv, tdef.AttrOccupiedHeatingSetpoint), readInt16(t, srv, tdef.AttrOccupiedCoolingSetpoint); h != 2200 || c != 2700 {
		t.Errorf("setpoints %d / %d, want the preset's 2200 / 2700", h, c)
	}

	// A command moves the setpoints without ending the preset.
	if _, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdSetpointRaiseLower, tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5}); err != nil {
		t.Fatal(err)
	}
	if srv.ActivePresetHandle() == nil {
		t.Error("SetpointRaiseLower ended the active preset")
	}
	// A direct write ends it.
	if _, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrOccupiedHeatingSetpoint, int16(2100)); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActivePresetHandle(); h != nil {
		t.Errorf("active handle %x after a direct write, want null", h)
	}
	// So does the device's own change.
	if err := activate(t, srv, []byte{1}); err != nil {
		t.Fatal(err)
	}
	srv.SetOccupiedCoolingSetpoint(context.Background(), 2800)
	if h := srv.ActivePresetHandle(); h != nil {
		t.Errorf("active handle %x after an inbound setpoint, want null", h)
	}
	// Null clears it.
	if err := activate(t, srv, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := activate(t, srv, nil); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActivePresetHandle(); h != nil {
		t.Errorf("active handle %x, want null", h)
	}
}

func TestOccupancySetpointsInEffect(t *testing.T) {
	t.Parallel()
	unoccupied := false
	cfg := thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 1800, 2900)})
	cfg.Features |= tdef.FeatureOccupancy
	cfg.Occupied = &unoccupied
	srv := mustNew(t, cfg)
	changes := recordThermostatChanges(srv)

	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupancy); v != uint8(0) {
		t.Errorf("Occupancy %v, want 0", v)
	}
	if h, c := readInt16(t, srv, tdef.AttrUnoccupiedHeatingSetpoint), readInt16(t, srv, tdef.AttrUnoccupiedCoolingSetpoint); h != 2000 || c != 2600 {
		t.Errorf("unoccupied setpoints %d / %d, want the defaults 2000 / 2600", h, c)
	}

	// SetpointRaiseLower moves the unoccupied pair.
	if _, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdSetpointRaiseLower, tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	if h, o := readInt16(t, srv, tdef.AttrUnoccupiedHeatingSetpoint), readInt16(t, srv, tdef.AttrOccupiedHeatingSetpoint); h != 2100 || o != 2000 {
		t.Errorf("unoccupied heating %d, occupied %d, want 2100 and 2000", h, o)
	}

	// A preset sets the unoccupied pair.
	if err := activate(t, srv, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if h, c := readInt16(t, srv, tdef.AttrUnoccupiedHeatingSetpoint), readInt16(t, srv, tdef.AttrUnoccupiedCoolingSetpoint); h != 1800 || c != 2900 {
		t.Errorf("unoccupied setpoints %d / %d, want the preset's 1800 / 2900", h, c)
	}
	// A direct write of the occupied pair is not the one in effect.
	if _, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrOccupiedHeatingSetpoint, int16(1900)); err != nil {
		t.Fatal(err)
	}
	if srv.ActivePresetHandle() == nil {
		t.Error("a write of the occupied pair ended the preset while unoccupied")
	}
	_, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrUnoccupiedHeatingSetpoint, int16(500))
	wantStatusCode(t, err, contract.StatusConstraintError, "HeatUnoccupiedSetpoint 500 below minHeatSetpointLimit 700")
	if _, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrUnoccupiedHeatingSetpoint, int16(2200)); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActivePresetHandle(); h != nil {
		t.Errorf("active handle %x after a write of the unoccupied pair, want null", h)
	}

	srv.SetOccupied(context.Background(), true)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupancy); v != uint8(1) {
		t.Errorf("Occupancy %v, want 1", v)
	}
	if changes.count(tdef.AttrOccupancy) != 1 {
		t.Errorf("Occupancy announced %d times, want 1", changes.count(tdef.AttrOccupancy))
	}
}

func TestAtomicRequestRefusals(t *testing.T) {
	t.Parallel()
	ps := &memoryPresetStore{}
	cfg := thermostatConfig(5, []tdef.PresetStruct{})
	cfg.PresetStore = ps
	srv := mustNew(t, cfg)
	atomic := func(ctx context.Context, rt tdef.AtomicRequestTypeEnum, attrs []datatype.AttributeID, timeout *uint16) (tdef.AtomicResponse, error) {
		r, err := srv.MatterInvoke(ctx, tdef.CmdAtomicRequest, tdef.AtomicRequestRequest{RequestType: rt, AttributeRequests: attrs, Timeout: timeout})
		if err != nil {
			return tdef.AtomicResponse{}, err
		}
		return r.(tdef.AtomicResponse), nil
	}
	presets := []datatype.AttributeID{presetsAttribute}
	peer, other := remoteCtx(1, 5), remoteCtx(2, 5)

	_, err := atomic(context.Background(), beginWrite, presets, timeoutMs(5000))
	wantStatusCode(t, err, contract.StatusInvalidCommand, "operational session")
	_, err = atomic(peer, 3, presets, nil)
	wantStatusCode(t, err, contract.StatusConstraintError, "")
	_, err = atomic(peer, beginWrite, nil, timeoutMs(5000))
	wantStatusCode(t, err, contract.StatusInvalidCommand, "no attribute requests")
	_, err = atomic(peer, beginWrite, []datatype.AttributeID{presetsAttribute, presetsAttribute}, timeoutMs(5000))
	wantStatusCode(t, err, contract.StatusInvalidCommand, "duplicate")
	_, err = atomic(peer, commitWrite, presets, nil)
	wantStatusCode(t, err, contract.StatusInvalidInState, "")

	r, err := atomic(peer, beginWrite, presets, timeoutMs(60000))
	if err != nil {
		t.Fatal(err)
	}
	if r.Timeout == nil || *r.Timeout != 9000 {
		t.Errorf("timeout %v, want the 9 s maximum", r.Timeout)
	}
	// Another peer: BUSY per attribute, INVALID_IN_STATE for a commit.
	r, err = atomic(other, beginWrite, presets, timeoutMs(5000))
	if err != nil || r.StatusCode != contract.StatusFailure || r.AttributeStatus[0].StatusCode != contract.StatusBusy {
		t.Errorf("another peer's BeginWrite %+v, %v, want BUSY", r, err)
	}
	_, err = atomic(other, rollbackWrite, presets, nil)
	wantStatusCode(t, err, contract.StatusInvalidInState, "")
	_, err = atomic(peer, commitWrite, []datatype.AttributeID{tdef.AttrOccupiedHeatingSetpoint}, nil)
	wantStatusCode(t, err, contract.StatusInvalidInState, "differs from the open atomic write")

	// The holding peer reads what it staged, another the stored value.
	if _, err := srv.MatterWrite(peer, presetsAttribute, spec.List[tdef.PresetStruct]{newPreset()}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(peer, presetsAttribute); len(v.(spec.List[tdef.PresetStruct])) != 1 {
		t.Errorf("the holding peer reads %v, want its staged preset", v)
	}
	if v, _ := srv.MatterRead(other, presetsAttribute); len(v.(spec.List[tdef.PresetStruct])) != 0 {
		t.Errorf("another peer reads %v, want the stored presets", v)
	}
	if _, err := srv.MatterWrite(other, presetsAttribute, spec.List[tdef.PresetStruct]{}); err == nil {
		t.Error("another peer's write accepted")
	}

	// A save the store refuses fails the commit with FAILURE for the
	// attribute, and nothing is stored.
	ps.fail = errors.New("disk full")
	r, err = atomic(peer, commitWrite, presets, nil)
	if err != nil || r.StatusCode != contract.StatusFailure || r.AttributeStatus[0].StatusCode != contract.StatusFailure {
		t.Errorf("commit with a failing store %+v, %v, want FAILURE", r, err)
	}
	if len(srv.Presets()) != 0 {
		t.Error("presets stored although the store refused")
	}
	ps.fail = nil

	// The removal of the holding peer's fabric ends its write.
	if _, err := atomic(peer, beginWrite, presets, timeoutMs(5000)); err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if r, err := atomic(other, beginWrite, presets, timeoutMs(5000)); err != nil || r.StatusCode != contract.StatusSuccess {
		t.Errorf("BeginWrite after the holder's fabric left %+v, %v, want SUCCESS", r, err)
	}

	// Without Presets the command is unsupported.
	plain := mustNew(t, thermo.DefaultThermostatConfig(versiontest.Profile()))
	_, err = plain.MatterInvoke(peer, tdef.CmdAtomicRequest, tdef.AtomicRequestRequest{RequestType: beginWrite, AttributeRequests: presets, Timeout: timeoutMs(5000)})
	wantStatusCode(t, err, contract.StatusUnsupportedCommand, "")
}

func TestPresetStoreRestoresPresetsAndActiveHandle(t *testing.T) {
	t.Parallel()
	ps := &memoryPresetStore{}
	cfg := thermostatConfig(5, []tdef.PresetStruct{newPreset()})
	cfg.PresetStore = ps
	first := mustNew(t, cfg)
	handle := first.Presets()[0].PresetHandle.Value
	if err := activate(t, first, handle); err != nil {
		t.Fatal(err)
	}

	// A second start on the store ignores the configured presets.
	cfg.Presets = []tdef.PresetStruct{newPreset(), newPreset(withName("x"))}
	second := mustNew(t, cfg)
	if got := second.Presets(); len(got) != 1 || !bytes.Equal(got[0].PresetHandle.Value, handle) {
		t.Errorf("restored presets %+v, want the stored one", got)
	}
	if h := second.ActivePresetHandle(); !bytes.Equal(h, handle) {
		t.Errorf("restored active handle %x, want %x", h, handle)
	}

	decoded, err := thermo.DecodePresets(versiontest.Profile(), thermo.EncodePresets(first.Presets()))
	if err != nil || len(decoded) != 1 || !bytes.Equal(decoded[0].PresetHandle.Value, handle) {
		t.Errorf("round trip %+v, %v", decoded, err)
	}
}

func TestPresetConfigurationRefused(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*thermo.ThermostatConfig){
		"no presets":      func(c *thermo.ThermostatConfig) { c.NumberOfPresets = 0 },
		"no preset types": func(c *thermo.ThermostatConfig) { c.PresetTypes = nil },
		"an unnamed type": func(c *thermo.ThermostatConfig) { c.Presets = []tdef.PresetStruct{newPreset(withName("Home"))} },
		"a missing type": func(c *thermo.ThermostatConfig) {
			c.Presets = []tdef.PresetStruct{newPreset(func(p *tdef.PresetStruct) { p.PresetScenario = tdef.PresetScenarioVacation })}
		},
		"too many presets": func(c *thermo.ThermostatConfig) {
			c.NumberOfPresets = 1
			c.Presets = []tdef.PresetStruct{newPreset(), newPreset()}
		},
		"setpoint too high": func(c *thermo.ThermostatConfig) {
			h := int16(3500)
			c.Presets = []tdef.PresetStruct{newPreset(func(p *tdef.PresetStruct) { p.HeatingSetpoint = &h })}
		},
	} {
		cfg := thermostatConfig(5, nil)
		edit(&cfg)
		if _, err := thermo.NewThermostat(cfg); !errors.Is(err, thermo.ErrPresets) {
			t.Errorf("%s: New error %v, want ErrPresets", name, err)
		}
	}
	negative := int8(-1)
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
	cfg.MinSetpointDeadBand = &negative
	if _, err := thermo.NewThermostat(cfg); !errors.Is(err, thermo.ErrSetpoints) {
		t.Errorf("negative deadband: New error %v, want ErrSetpoints", err)
	}
}

// TestLimitWriteThatMovesTheSetpointInEffectKeepsThePreset holds that a
// user setpoint limit write — a controller's or the application's — whose
// reconcile moves a setpoint in effect keeps the active preset, while the
// application's direct write of that setpoint ends it. Mirrors matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:748-773 at
// 2fc8945be (#leavePresetOnSetpointWrite skips the value
// #noteReconciledSetpoints recorded, :1431-1466); #4993 changed it.
func TestLimitWriteThatMovesTheSetpointInEffectKeepsThePreset(t *testing.T) {
	t.Parallel()
	srv := mustNew(t, thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2200, 2700)}))
	if err := activate(t, srv, []byte{1}); err != nil {
		t.Fatal(err)
	}
	// Above the setpoint in effect: the reconcile moves nothing.
	if _, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrMaxHeatSetpointLimit, int16(2500)); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActivePresetHandle(); !bytes.Equal(h, []byte{1}) {
		t.Errorf("active handle %x after a limit write that moved no setpoint, want 01", h)
	}
	// Below it: OccupiedHeatingSetpoint follows the limit.
	if _, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrMaxHeatSetpointLimit, int16(2100)); err != nil {
		t.Fatal(err)
	}
	if got := readInt16(t, srv, tdef.AttrOccupiedHeatingSetpoint); got != 2100 {
		t.Fatalf("OccupiedHeatingSetpoint %d after MaxHeatSetpointLimit 2100, want 2100", got)
	}
	if h := srv.ActivePresetHandle(); !bytes.Equal(h, []byte{1}) {
		t.Errorf("active handle %x after a limit write that moved the setpoint in effect, want 01", h)
	}
	// The application's limit change moves it again and keeps the preset.
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrMaxHeatSetpointLimit: int16(2050)}); err != nil {
		t.Fatal(err)
	}
	if got := readInt16(t, srv, tdef.AttrOccupiedHeatingSetpoint); got != 2050 {
		t.Fatalf("OccupiedHeatingSetpoint %d after the application's MaxHeatSetpointLimit 2050, want 2050", got)
	}
	if h := srv.ActivePresetHandle(); !bytes.Equal(h, []byte{1}) {
		t.Errorf("active handle %x after the application's limit change moved the setpoint, want 01", h)
	}
	// Its direct write of the setpoint ends the preset.
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrOccupiedHeatingSetpoint: int16(2000)}); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActivePresetHandle(); h != nil {
		t.Errorf("active handle %x after the application's setpoint write, want null", h)
	}
}
