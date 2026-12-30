// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	bscdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	hepadef "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	tuidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func noSiblings(datatype.ClusterID) contract.ClusterServer { return nil }

// TestSelfHeldFactoriesRefuseASelectionTheyDoNotServe: every factory
// answers a selection its server does not serve with ErrSelectionNotServed,
// so the cluster keeps the generated server.
func TestSelfHeldFactoriesRefuseASelectionTheyDoNotServe(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cluster datatype.ClusterID
		opts    specserver.Selection
	}{
		{"LevelControl FQ", 0x0008, specserver.Selection{Features: uint32(lvldef.FeatureFrequency)}},
		{"ColorControl unknown bit", 0x0300, specserver.Selection{Features: 1 << 7}},
		{"Thermostat without HEAT or COOL", 0x0201, specserver.Selection{}},
		{"DoorLock unserved bit", 0x0101, specserver.Selection{Features: 1 << 20}},
		{"WindowCovering AbsolutePosition", 0x0102, specserver.Selection{Features: 0x1 | 0x4 | 0x8}},
		{"HepaFilterMonitoring ResetCondition", 0x0071, specserver.Selection{Commands: []datatype.CommandID{hepadef.CmdResetCondition}}},
	}
	for _, tc := range cases {
		_, err := selfHeldDefaults[tc.cluster](defaultBuild{version: versiontest.Profile(), opts: tc.opts, sibling: noSiblings})
		if !errors.Is(err, ErrSelectionNotServed) {
			t.Errorf("%s: %v, want ErrSelectionNotServed", tc.name, err)
		}
	}
}

// TestSelfHeldFactoriesMapTheSelection: the optional attributes a selection
// mandates reach the server's configuration.
func TestSelfHeldFactoriesMapTheSelection(t *testing.T) {
	t.Parallel()
	attrs := func(srv contract.ClusterServer) []datatype.AttributeID {
		return srv.MatterDescribe().Attributes
	}
	bsc, err := selfHeldDefaults[0x0080](defaultBuild{
		version: versiontest.Profile(),
		opts:    specserver.Selection{Features: uint32(bscdef.FeatureSensitivityLevel | bscdef.FeatureVisual), Attributes: []datatype.AttributeID{bscdef.AttrDefaultSensitivityLevel, bscdef.AttrAlarmsEnabled, bscdef.AttrSensorFault}},
		sibling: noSiblings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if missing := absent([]datatype.AttributeID{bscdef.AttrDefaultSensitivityLevel, bscdef.AttrAlarmsEnabled, bscdef.AttrSensorFault}, attrs(bsc)); len(missing) > 0 {
		t.Errorf("BooleanStateConfiguration lacks %v", missing)
	}
	hepa, err := selfHeldDefaults[0x0071](defaultBuild{
		version: versiontest.Profile(),
		opts:    specserver.Selection{Attributes: []datatype.AttributeID{hepadef.AttrInPlaceIndicator, hepadef.AttrLastChangedTime}},
		sibling: noSiblings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if missing := absent([]datatype.AttributeID{hepadef.AttrInPlaceIndicator, hepadef.AttrLastChangedTime}, attrs(hepa)); len(missing) > 0 {
		t.Errorf("HepaFilterMonitoring lacks %v", missing)
	}
	tui, err := selfHeldDefaults[0x0204](defaultBuild{
		version: versiontest.Profile(),
		opts:    specserver.Selection{Attributes: []datatype.AttributeID{tuidef.AttrScheduleProgrammingVisibility}},
		sibling: noSiblings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := tui.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tuidef.AttrScheduleProgrammingVisibility); !ok || v == nil {
		t.Errorf("ScheduleProgrammingVisibility %v, %t", v, ok)
	}
}

// bareServer is a cluster server with nothing but the contract: no
// setter, no notifier, no listers.
type bareServer struct {
	id   uint32
	read map[datatype.AttributeID]any
}

func (b bareServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	v, ok := b.read[attrID]
	return v, ok
}

func (bareServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (bareServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (b bareServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(b.id),
		Reportable: nil,
	}
}

// listingServer adds the attribute, command and event lists.
type listingServer struct {
	bareServer
	attrs  []datatype.AttributeID
	cmds   []datatype.CommandID
	events []datatype.EventID
}

// MatterDescribe implements [contract.ClusterServer].
func (l listingServer) MatterDescribe() contract.ClusterDescription {
	d := l.bareServer.MatterDescribe()
	d.Attributes = l.attrs
	d.AcceptedCommands = l.cmds
	d.Events = l.events
	return d
}

// TestCheckSelection: a FeatureMap, attribute, command or event the
// selection mandates and the server does not advertise is not served.
func TestCheckSelection(t *testing.T) {
	t.Parallel()
	srv := listingServer{bareServer: bareServer{read: map[datatype.AttributeID]any{0xFFFC: uint32(1)}}, attrs: []datatype.AttributeID{1}, cmds: []datatype.CommandID{2}, events: []datatype.EventID{3}}
	if err := checkSelection(t.Context(), "X", srv, specserver.Selection{Features: 1, Attributes: []datatype.AttributeID{1}, Commands: []datatype.CommandID{2}, Events: []datatype.EventID{3}}); err != nil {
		t.Errorf("a served selection: %v", err)
	}
	for name, opts := range map[string]specserver.Selection{
		"features":  {Features: 3},
		"attribute": {Features: 1, Attributes: []datatype.AttributeID{9}},
		"command":   {Features: 1, Commands: []datatype.CommandID{9}},
		"event":     {Features: 1, Events: []datatype.EventID{9}},
	} {
		if err := checkSelection(t.Context(), "X", srv, opts); !errors.Is(err, ErrSelectionNotServed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if missing := absent([]uint32{1, 2}, []uint32{2}); len(missing) != 1 || missing[0] != 1 {
		t.Errorf("absent %v", missing)
	}
}

// refusingSetter refuses every value.
type refusingSetter struct{ bareServer }

func (refusingSetter) SetAttributes(context.Context, specserver.Patch) error {
	return specserver.ErrInvalidValue
}

// TestApplyInitial: no values is no call; a server without a setter, and
// a setter's refusal, are errors that name the cluster.
func TestApplyInitial(t *testing.T) {
	t.Parallel()
	if err := applyInitial(context.Background(), "X", bareServer{}, nil); err != nil {
		t.Errorf("no values: %v", err)
	}
	if err := applyInitial(context.Background(), "X", bareServer{}, map[datatype.AttributeID]any{1: uint8(1)}); !errors.Is(err, specserver.ErrNotSettable) {
		t.Errorf("no setter: %v", err)
	}
	if err := applyInitial(context.Background(), "X", refusingSetter{}, map[datatype.AttributeID]any{1: uint8(1)}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("a refusal: %v", err)
	}
}

// TestOnOffPortOverABareServer: the coupling reads OnOff through the
// attribute, switches through the server's On / Off command (matter.js
// OnOffServer.on() / off(), LevelControlServer.ts:715, :756 at 2fc8945be)
// and follows nothing on a server without a notifier.
func TestOnOffPortOverABareServer(t *testing.T) {
	t.Parallel()
	p := onOffOf(bareServer{read: map[datatype.AttributeID]any{0x0000: true}})
	if !p.OnOff() {
		t.Error("OnOff not read through the attribute")
	}
	inv := &invokeRecorder{bareServer: bareServer{read: map[datatype.AttributeID]any{0x0000: true}}}
	if err := onOffOf(inv).SetOnOff(context.Background(), false); err != nil || !slices.Equal(inv.cmds, []datatype.CommandID{onoffdef.CmdOff}) {
		t.Errorf("SetOnOff(false): %v, commands %v, want Off", err, inv.cmds)
	}
	if err := onOffOf(inv).SetOnOff(context.Background(), true); err != nil || !slices.Equal(inv.cmds, []datatype.CommandID{onoffdef.CmdOff, onoffdef.CmdOn}) {
		t.Errorf("SetOnOff(true): %v, commands %v, want On", err, inv.cmds)
	}
	called := false
	p.OnAttributeChange(func(context.Context, contract.Change) { called = true })()
	if called {
		t.Error("a bare server notified")
	}
}

// invokeRecorder is a bare server that records the commands invoked on it.
type invokeRecorder struct {
	bareServer
	cmds []datatype.CommandID
}

func (r *invokeRecorder) MatterInvoke(_ context.Context, cmd datatype.CommandID, _ any) (any, error) {
	r.cmds = append(r.cmds, cmd)
	return nil, nil
}

// TestOnOffPortSwitchesAnOffOnlyServerOn: a "with On/Off" level command
// switches an OFFONLY On/Off server on although its On command answers
// UNSUPPORTED_COMMAND, as matter.js's coupling calls the method
// OnOffServer.on() (LevelControlServer.ts:715 at 2fc8945be), which runs
// whatever the features (OnOffServer.ts:26, :98-112).
func TestOnOffPortSwitchesAnOffOnlyServerOn(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureOffOnly})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, onoffdef.CmdOn, nil); specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Fatalf("On on OFFONLY: %v, want UNSUPPORTED_COMMAND", err)
	}
	p := onOffOf(srv)
	if err := p.SetOnOff(ctx, true); err != nil || !p.OnOff() {
		t.Fatalf("SetOnOff(true): %v, OnOff %v, want on", err, p.OnOff())
	}
	if err := p.SetOnOff(ctx, false); err != nil || p.OnOff() {
		t.Fatalf("SetOnOff(false): %v, OnOff %v, want off", err, p.OnOff())
	}
}
