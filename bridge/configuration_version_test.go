// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestIncreaseConfigurationVersionRaisesTheDeviceAndTheNode: every bridged
// endpoint of the device gets the next version, and so — once — does the
// node's BasicInformation, because a bridged node's configuration change
// is the bridge's. matter.js's increaseConfigurationVersion raises the one
// bridged endpoint and then the node's
// (BridgedDeviceBasicInformationServer.ts:61-91 at 2fc8945be).
// connectedhomeip's TC-BRBINFO-3.2 drives it through the app pipe
// (SimulateConfigurationVersionChange).
func TestIncreaseConfigurationVersionRaisesTheDeviceAndTheNode(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridgeWithSnapshotter(t, manyTempSensorsSnapshotterForTest())
		bi, err := mattercore.NewBasicInformation(mattercore.BasicInformationConfig{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001, NodeLabel: "n", VendorName: "v", ProductName: "p", SerialNumber: "s"})
		if err != nil {
			t.Fatal(err)
		}
		mustAttachRoot(t, b, []contract.ClusterServer{bi})

		got, err := b.IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf("MANYTMP"))
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Bridged) != 30 {
			t.Fatalf("raised %d bridged endpoints, want the device's 30", len(got.Bridged))
		}
		for ep, v := range got.Bridged {
			if v != 2 {
				t.Errorf("endpoint %d: version %d, want 2", ep, v)
			}
			if served := b.Topology().FindByID(ep).ConfigurationVersion(); served != 2 {
				t.Errorf("endpoint %d serves %d, want 2", ep, served)
			}
		}
		if got.Node != 2 {
			t.Errorf("node version %d, want 2 (raised once for the device)", got.Node)
		}
		if v, _ := bi.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0018); v != uint32(2) {
			t.Errorf("BasicInformation.ConfigurationVersion = %v, want 2", v)
		}
		none, err := b.IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf("NO-SUCH-DEVICE"))
		if !errors.Is(err, ErrUnknownDevice) || len(none.Bridged) != 0 || none.Node != 0 {
			t.Errorf("an unknown device: %+v, %v; want nothing raised and ErrUnknownDevice", none, err)
		}
	})
}

// TestIncreaseNodeConfigurationVersionWithRaisesTheNodeOnce pins the
// grouped form (matter.js BasicInformationServer.increaseConfigurationVersion
// with the bridged nodes' changes under its context): the device raised
// inside the change gets its next version, the node one increment however
// many devices changed, and a nil change raises the node alone.
func TestIncreaseNodeConfigurationVersionWithRaisesTheNodeOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridgeWithSnapshotter(t, manyTempSensorsSnapshotterForTest())
		bi, err := mattercore.NewBasicInformation(mattercore.BasicInformationConfig{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001, NodeLabel: "n", VendorName: "v", ProductName: "p", SerialNumber: "s"})
		if err != nil {
			t.Fatal(err)
		}
		mustAttachRoot(t, b, []contract.ClusterServer{bi})

		got, err := b.IncreaseNodeConfigurationVersionWith(context.Background(), func(c *ConfigurationChange) error {
			if raised, err := c.IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf("MANYTMP")); err != nil || len(raised) != 30 {
				t.Errorf("raised %d endpoints (%v), want 30", len(raised), err)
			}
			if raised, err := c.IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf("NO-SUCH-DEVICE")); !errors.Is(err, ErrUnknownDevice) || len(raised) != 0 {
				t.Errorf("an unknown device raised %v (%v)", raised, err)
			}
			return nil
		})
		if err != nil || got.Node != 2 || len(got.Bridged) != 30 {
			t.Errorf("grouped change = node %d, %d bridged, %v; want 2, 30", got.Node, len(got.Bridged), err)
		}
		if alone, _ := b.IncreaseNodeConfigurationVersionWith(context.Background(), nil); alone.Node != 3 || len(alone.Bridged) != 0 {
			t.Errorf("nil change = %+v, want node 3 alone", alone)
		}
		var nilBridge *Bridge
		if none, _ := nilBridge.IncreaseNodeConfigurationVersionWith(context.Background(), nil); none.Node != 0 {
			t.Errorf("nil bridge raised %+v", none)
		}
	})
}

// TestIncreaseConfigurationVersionRefusesNotEnabled pins matter.js
// BridgedDeviceBasicInformationServer.increaseConfigurationVersion on a
// device whose ConfigurationVersion is not enabled: an error, checked before
// anything — the device or the node — is raised
// (BridgedDeviceBasicInformationServer.ts:65-70 at 2fc8945be). A change that
// fails raises the node not at all.
func TestIncreaseConfigurationVersionRefusesNotEnabled(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
			if err != nil {
				return nil, err
			}
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "ccu1", Endpoints: []endpoint.Spec{{
				StableKey:    endpoint.StringKey("ccu1|OFF|1"),
				DeviceType:   contract.MeasurementClassDeviceType(contract.MeasurementTemperature),
				DeviceKey:    endpoint.DeviceKeyOf("OFF"),
				FriendlyName: "Off",
				Measurement:  &fakeTempSource{value: 20},
			}}}})
		}
		b := newStartedBridgeWithSnapshotter(t, snap)
		bi, err := mattercore.NewBasicInformation(mattercore.BasicInformationConfig{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001, NodeLabel: "n", VendorName: "v", ProductName: "p", SerialNumber: "s"})
		if err != nil {
			t.Fatal(err)
		}
		mustAttachRoot(t, b, []contract.ClusterServer{bi})
		got, err := b.IncreaseConfigurationVersion(context.Background(), endpoint.DeviceKeyOf("OFF"))
		if !errors.Is(err, mattercore.ErrConfigurationVersionNotEnabled) {
			t.Fatalf("err = %v, want ErrConfigurationVersionNotEnabled", err)
		}
		if got.Node != 0 || len(got.Bridged) != 0 {
			t.Errorf("raised %+v; want nothing", got)
		}
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		if v, _ := bi.MatterRead(ctx, 0x0018); v != uint32(1) {
			t.Errorf("node version %v, want 1 (not raised)", v)
		}
		ep := b.Topology().Device(endpoint.DeviceKeyOf("OFF"))[0]
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv.MatterDescribe().ID == mattercore.BridgedDeviceBasicInformationClusterID {
				if _, ok := srv.MatterRead(ctx, 0x0018); ok {
					t.Error("a ConfigurationVersion not enabled is served")
				}
			}
		}
	})
}
