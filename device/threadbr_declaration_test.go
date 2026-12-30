// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package device_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	tbrmdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	tnddef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/thread/otbr"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

func fakeBorderRouter(t *testing.T) *otbr.BorderRouter {
	t.Helper()
	srv := otbrtest.New(otbrtest.Options{})
	t.Cleanup(srv.Close)
	c, err := otbr.NewClient(otbr.Config{Host: srv.Host(), Port: srv.Port(), Clock: clocktest.New(time.Unix(0, 0))})
	if err != nil {
		t.Fatal(err)
	}
	br, err := otbr.NewBorderRouter(c, otbr.BorderRouterConfig{Name: "kit OTBR", ThreadVersion: 5})
	if err != nil {
		t.Fatal(err)
	}
	return br
}

// TestThreadBorderRouterDeclaresTheThreadbrServers: a ThreadBorderRouter
// whose ThreadBorderRouterManagement declaration carries a BorderRouter
// mounts cluster/threadbr's two servers on it, with the selected
// features; without one both clusters keep the generated server.
func TestThreadBorderRouterDeclaresTheThreadbrServers(t *testing.T) {
	t.Parallel()
	br := fakeBorderRouter(t)
	d, err := device.NewThreadBorderRouter(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("tbr"), Name: "tbr"}, required("ThreadBorderRouter",
		tbrmdef.Declare{BorderRouter: br, Features: tbrmdef.FeaturePanChange},
		tnddef.Declare{Features: threadbr.DiagnosticsFeatures})...)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := d.ThreadBorderRouterManagement().Underlying().(*threadbr.ManagementServer)
	if !ok {
		t.Fatalf("ThreadBorderRouterManagement is %T", d.ThreadBorderRouterManagement().Underlying())
	}
	if m.BorderRouter() != br {
		t.Error("the management server runs on another border router")
	}
	st := d.ThreadBorderRouterManagement().Get(context.Background())
	if st.BorderRouterName != "kit OTBR" || len(st.BorderAgentId) != 16 || st.ThreadVersion != 5 || st.InterfaceEnabled || st.ActiveDatasetTimestamp != nil {
		t.Errorf("management state %+v", st)
	}
	if _, ok := d.ThreadNetworkDiagnostics().Underlying().(*threadbr.DiagnosticsServer); !ok {
		t.Fatalf("ThreadNetworkDiagnostics is %T", d.ThreadNetworkDiagnostics().Underlying())
	}
	if fm, _ := d.ThreadNetworkDiagnostics().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(threadbr.DiagnosticsFeatures) {
		t.Errorf("diagnostics FeatureMap %v", fm)
	}

	plain, err := device.NewThreadBorderRouter(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("plain"), Name: "plain"}, required("ThreadBorderRouter")...)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.ThreadBorderRouterManagement().Underlying().(*threadbr.ManagementServer); ok {
		t.Error("a border router without a BorderRouter got the kit's server")
	}
	if _, ok := plain.ThreadNetworkDiagnostics().Underlying().(*threadbr.DiagnosticsServer); ok {
		t.Error("diagnostics without a BorderRouter got the kit's server")
	}
}

// Declaring the four diagnostics features (threadbr.DiagnosticsFeatures,
// chip's camera-app root FeatureMap 0x000F) mounts the kit's server; what
// that server serves is not read here.
func TestThreadBorderRouterServesTheFourCounts(t *testing.T) {
	t.Parallel()
	d, err := device.NewThreadBorderRouter(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("tbr"), Name: "tbr"}, required("ThreadBorderRouter",
		tbrmdef.Declare{BorderRouter: fakeBorderRouter(t)},
		tnddef.Declare{Features: threadbr.DiagnosticsFeatures})...)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.ThreadNetworkDiagnostics().Underlying().(*threadbr.DiagnosticsServer); !ok {
		t.Errorf("diagnostics is %T", d.ThreadNetworkDiagnostics().Underlying())
	}
}
