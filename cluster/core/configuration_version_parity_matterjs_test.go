// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/basic-information/ConfigurationVersionTest.ts
// at 2fc8945be: the root's ConfigurationVersion raised after a change, never
// lowered, and raised once for a change grouping several bridged nodes.
//
// matter.js runs the node as a MockServerNode (createBridge with bridged
// OnOffLights under an Aggregator) and changes it in node.act; the port runs
// a fabrictest device with two bridged OnOffLights under the node's
// Aggregator, changes it through its bridge (bridge.Bridge
// IncreaseNodeConfigurationVersionWith, the Go form of
// increaseConfigurationVersion(change) and of the shared context) and reads
// the versions locally, as stateOf does: the root BasicInformation server's
// ConfigurationVersion attribute and each bridged endpoint's
// ConfigurationVersion. "bumps the bridge for a standalone bridged-node
// change" is bridge:TestIncreaseConfigurationVersionRaisesTheDeviceAndTheNode.
package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// configVersionDevice is a fabrictest device serving bridged OnOffLights
// with the given keys (each its own physical device: its DeviceKey is its StableKey).
func configVersionDevice(t *testing.T, keys ...string) *fabrictest.Device {
	t.Helper()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	eps := make([]node.Endpoint, 0, len(keys))
	for _, k := range keys {
		l, err := device.NewOnOffLight(context.Background(), device.Options{
			Surface:   surface.Policies{Version: surface.Matter16},
			StableKey: endpoint.StringKey(k), Name: k,
		})
		if err != nil {
			t.Fatal(err)
		}
		eps = append(eps, l)
	}
	return site.AddDevice(fabrictest.Topology{Bridged: eps})
}

// rootBasicInformation is the device's root BasicInformation server.
func rootBasicInformation(t *testing.T, d *fabrictest.Device) *core.BasicInformation {
	t.Helper()
	root := d.Node().Bridge().Topology().FindByID(0)
	if root == nil {
		t.Fatal("no root endpoint")
	}
	for _, srv := range endpoint.ClusterServers(root) {
		if bi, ok := srv.(*core.BasicInformation); ok {
			return bi
		}
	}
	t.Fatal("no BasicInformation server on the root endpoint")
	return nil
}

// configVersion is node.stateOf(BasicInformationServer).configurationVersion.
func configVersion(t *testing.T, d *fabrictest.Device) uint32 {
	t.Helper()
	v, ok := rootBasicInformation(t, d).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018) // ConfigurationVersion
	u, isU32 := v.(uint32)
	if !ok || !isU32 {
		t.Fatalf("ConfigurationVersion = %v (%T), %v", v, v, ok)
	}
	return u
}

// bridgedConfigVersion is the bridged endpoint's
// BridgedDeviceBasicInformation ConfigurationVersion.
func bridgedConfigVersion(t *testing.T, d *fabrictest.Device, key string) uint32 {
	t.Helper()
	id, ok := d.EndpointOf(key)
	if !ok {
		t.Fatalf("no endpoint %q", key)
	}
	return d.Node().Bridge().Topology().FindByID(id).ConfigurationVersion()
}

// TestConfigurationVersionRunsTheChangeThenIncrements ports "runs the change
// callback and increments afterwards" (ConfigurationVersionTest.ts:24-37).
// The callback also sees the version not yet raised: the increment is
// afterwards (BasicInformationServer.ts:132-138).
func TestConfigurationVersionRunsTheChangeThenIncrements(t *testing.T) {
	t.Parallel()
	d := configVersionDevice(t)
	before := configVersion(t, d)

	ran := false
	if _, err := d.Node().Bridge().IncreaseNodeConfigurationVersionWith(context.Background(), func(*bridge.ConfigurationChange) error {
		ran = true
		if got := configVersion(t, d); got != before {
			t.Errorf("version inside the change = %d, want %d (raised afterwards)", got, before)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if !ran {
		t.Error("the change callback did not run")
	}
	if got := configVersion(t, d); got != before+1 {
		t.Errorf("ConfigurationVersion = %d, want %d", got, before+1)
	}
}

// TestConfigurationVersionRefusesADecrease ports "rejects a decrease of
// configurationVersion" (ConfigurationVersionTest.ts:39-53). matter.js
// throws "must not decrease" from the $Changing reactor
// (BasicInformationServer.ts:148-153) when the state is set to 1 after an
// increase. The Go server has no setter that could lower the version: the
// one way to install a value, RestoreConfigurationVersion, ignores a lower
// one, so the Go assertion is the attribute value, still 2.
func TestConfigurationVersionRefusesADecrease(t *testing.T) {
	t.Parallel()
	d := configVersionDevice(t)
	d.Node().Bridge().IncreaseNodeConfigurationVersionWith(context.Background(), nil)
	raised := configVersion(t, d)
	if raised != 2 {
		t.Fatalf("after one increase ConfigurationVersion = %d, want 2", raised)
	}

	rootBasicInformation(t, d).RestoreConfigurationVersion(1)

	if got := configVersion(t, d); got != raised {
		t.Errorf("ConfigurationVersion = %d after restoring 1, want %d (never lowered)", got, raised)
	}
}

// TestConfigurationVersionGroupsBridgedChanges ports "bumps the bridge once
// when grouping bridged-node changes via a shared context"
// (ConfigurationVersionTest.ts:55-89): two bridged-node increases inside
// the root's change raise the root once and each bridged node to 2
// (BridgedDeviceBasicInformationServer.ts:72-90).
func TestConfigurationVersionGroupsBridgedChanges(t *testing.T) {
	t.Parallel()
	d := configVersionDevice(t, "lightA", "lightB")
	before := configVersion(t, d)

	if _, err := d.Node().Bridge().IncreaseNodeConfigurationVersionWith(context.Background(), func(c *bridge.ConfigurationChange) error {
		for _, k := range []string{"lightA", "lightB"} {
			if _, err := c.IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf(endpoint.StringKey(k))); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if got := configVersion(t, d); got != before+1 {
		t.Errorf("bridge ConfigurationVersion = %d, want %d (one increment)", got, before+1)
	}
	for _, k := range []string{"lightA", "lightB"} {
		if got := bridgedConfigVersion(t, d, k); got != 2 {
			t.Errorf("%s ConfigurationVersion = %d, want 2", k, got)
		}
	}
}

// TestConfigurationVersionStandaloneRaisesTheBridge pins
// BridgedDeviceBasicInformationServer.increaseConfigurationVersion called
// standalone: one increment of the device, and the bridge's version
// with it (BridgedDeviceBasicInformationServer.ts:72-76, :79-88 at
// 2fc8945be).
func TestConfigurationVersionStandaloneRaisesTheBridge(t *testing.T) {
	t.Parallel()
	d := configVersionDevice(t, "lightA", "lightB")
	before := configVersion(t, d)
	got, err := d.Node().Bridge().IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf(endpoint.StringKey("lightA")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Node != before+1 || configVersion(t, d) != before+1 {
		t.Errorf("bridge ConfigurationVersion = %d, want %d", configVersion(t, d), before+1)
	}
	if v := bridgedConfigVersion(t, d, "lightA"); v != 2 {
		t.Errorf("lightA = %d, want 2", v)
	}
	if v := bridgedConfigVersion(t, d, "lightB"); v != 1 {
		t.Errorf("lightB = %d, want 1 (not raised)", v)
	}
}

// TestBridgedConfigurationVersionNotEnabledRefusesBeforeTheChange pins
// BridgedDeviceBasicInformationServer.ts:65-70 at 2fc8945be: a bridged
// device whose ConfigurationVersion is not enabled refuses the increase
// with an error and raises nothing; the attribute is not served. A
// ConfigurationVersion is enabled by an initial value (:22-23).
func TestBridgedConfigurationVersionNotEnabledRefusesBeforeTheChange(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u", Reachable: true})
	if err != nil {
		t.Fatal(err)
	}
	reported := 0
	b.OnAttributeChange(func(context.Context, contract.Change) { reported++ })
	if _, err := b.IncreaseConfigurationVersion(context.Background()); !errors.Is(err, core.ErrConfigurationVersionNotEnabled) {
		t.Fatalf("err = %v, want ErrConfigurationVersionNotEnabled", err)
	}
	if b.ConfigurationVersion() != 0 || reported != 0 {
		t.Errorf("version %d, %d reports; want 0, 0", b.ConfigurationVersion(), reported)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, ok := b.MatterRead(ctx, 0x0018); ok {
		t.Error("a ConfigurationVersion not enabled is served")
	}
	if slices.Contains(b.MatterDescribe().Attributes, 0x0018) {
		t.Error("a ConfigurationVersion not enabled is listed")
	}
}

// TestBridgedConfigurationVersionOverflowsToOne pins
// BasicInformationServer.nextConfigurationVersion (BasicInformationServer.ts:144-146
// at 2fc8945be), which the bridged server's increase calls
// (BridgedDeviceBasicInformationServer.ts:74-76): past 0xffffffff the
// version goes to 1, never 0, and every raise is reported once.
func TestBridgedConfigurationVersionOverflowsToOne(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u", Reachable: true, ConfigurationVersion: 0xFFFFFFFE})
	if err != nil {
		t.Fatal(err)
	}
	var reports []contract.Change
	b.OnAttributeChange(func(_ context.Context, c contract.Change) { reports = append(reports, c) })
	for _, want := range []uint32{0xFFFFFFFF, 1, 2} {
		got, err := b.IncreaseConfigurationVersion(context.Background())
		if err != nil || got != want {
			t.Fatalf("increase = %d, %v; want %d", got, err, want)
		}
	}
	if len(reports) != 3 || reports[0].Attributes[0] != 0x0018 {
		t.Errorf("reports = %+v, want three of ConfigurationVersion", reports)
	}
}

// TestBridgedConfigurationVersionRestoreNeverLowers pins the restore of a
// host-persisted version: it enables a version not enabled and never
// lowers one.
func TestBridgedConfigurationVersionRestoreNeverLowers(t *testing.T) {
	t.Parallel()
	b, err := core.NewBridgedDeviceBasicInformation(core.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u", Reachable: true})
	if err != nil {
		t.Fatal(err)
	}
	b.RestoreConfigurationVersion(5)
	b.RestoreConfigurationVersion(3)
	if v := b.ConfigurationVersion(); v != 5 {
		t.Errorf("ConfigurationVersion %d, want 5", v)
	}
	if !slices.Contains(b.MatterDescribe().Attributes, 0x0018) {
		t.Error("a restored ConfigurationVersion is not listed")
	}
}
