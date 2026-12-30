// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// ---- helpers ----

func newNetcomm(cfg core.NetworkCommissioningConfig) *core.NetworkCommissioning {
	return mustNew(core.NewNetworkCommissioning(cfg))
}

func defaultNetcomm() *core.NetworkCommissioning {
	return newNetcomm(core.NetworkCommissioningConfig{Version: versiontest.Profile()})
}

// ---- ClusterID / Revision ----

func TestNetcomm_ClusterID(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	if got := nc.MatterDescribe().ID; got != 0x0031 {
		t.Fatalf("description ID = 0x%04X, want 0x0031", got)
	}
}

func TestNetcomm_ClusterRevision(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 2 {
		t.Fatalf("ClusterRevision = %v, want 2", v)
	}
}

// ---- Constructor defaults ----

func TestNetcomm_DefaultInterfaceID(t *testing.T) {
	t.Parallel()
	nc := newNetcomm(core.NetworkCommissioningConfig{Version: versiontest.Profile(), InterfaceID: nil})
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // Networks
	if !ok {
		t.Fatal("Networks: ok=false")
	}
	nets := v.(spec.List[netcommdef.NetworkInfoStruct])
	if len(nets) != 1 {
		t.Fatalf("Networks len = %d, want 1", len(nets))
	}
	if !bytes.Equal(nets[0].NetworkId, []byte("eth0")) {
		t.Fatalf("NetworkID = %q, want eth0", nets[0].NetworkId)
	}
}

func TestNetcomm_CustomInterfaceID(t *testing.T) {
	t.Parallel()
	custom := []byte("enp3s0")
	nc := newNetcomm(core.NetworkCommissioningConfig{Version: versiontest.Profile(), InterfaceID: custom})
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("Networks: ok=false")
	}
	nets := v.(spec.List[netcommdef.NetworkInfoStruct])
	if !bytes.Equal(nets[0].NetworkId, custom) {
		t.Fatalf("NetworkID = %q, want %q", nets[0].NetworkId, custom)
	}
}

// ---- Read attributes ----

func TestNetcomm_ReadMaxNetworks(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("MaxNetworks: ok=false")
	}
	if v.(uint8) != 1 {
		t.Fatalf("MaxNetworks = %v, want 1", v)
	}
}

func TestNetcomm_ReadNetworks_OneEntry_Connected(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("Networks: ok=false")
	}
	nets := v.(spec.List[netcommdef.NetworkInfoStruct])
	if len(nets) != 1 {
		t.Fatalf("Networks len = %d, want 1", len(nets))
	}
	if !nets[0].Connected {
		t.Fatal("Networks[0].Connected = false, want true")
	}
}

func TestNetcomm_ReadScanMaxTimeSeconds_NotAdvertisedOnEthernet(t *testing.T) {
	t.Parallel()
	// ScanMaxTimeSeconds (0x0002) has conformance WI|TH — not applicable
	// to Ethernet-only mode. MatterRead must return ok=false so the IM
	// dispatcher signals UnsupportedAttribute.
	nc := defaultNetcomm()
	_, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if ok {
		t.Fatal("ScanMaxTimeSeconds: ok=true on ETH-only, want false (WI|TH conformance)")
	}
}

func TestNetcomm_ReadConnectMaxTimeSeconds_NotAdvertisedOnEthernet(t *testing.T) {
	t.Parallel()
	// ConnectMaxTimeSeconds (0x0003) has conformance WI|TH — not applicable
	// to Ethernet-only mode. MatterRead must return ok=false so the IM
	// dispatcher signals UnsupportedAttribute.
	nc := defaultNetcomm()
	_, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if ok {
		t.Fatal("ConnectMaxTimeSeconds: ok=true on ETH-only, want false (WI|TH conformance)")
	}
}

func TestNetcomm_ReadInterfaceEnabled_InitialTrue(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if !ok {
		t.Fatal("InterfaceEnabled: ok=false")
	}
	if !v.(bool) {
		t.Fatal("InterfaceEnabled = false initially, want true")
	}
}

// TestNetcomm_ReadLastNetworkingStatus_SuccessOnEthernet pins TC-CNET-4.3
// step 5: a node on its Ethernet network reports Success, as matter.js's
// bridge test node is configured.
func TestNetcomm_ReadLastNetworkingStatus_SuccessOnEthernet(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0005)
	if !ok {
		t.Fatal("LastNetworkingStatus: ok=false")
	}
	if v != uint8(netcommdef.NetworkCommissioningStatusSuccess) {
		t.Fatalf("LastNetworkingStatus = %v, want Success", v)
	}
}

// TestNetcomm_ReadLastNetworkID_IsTheInterface pins TC-CNET-4.3 step 6:
// LastNetworkID names the entry of Networks the node is connected to.
func TestNetcomm_ReadLastNetworkID_IsTheInterface(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0006)
	if !ok {
		t.Fatal("LastNetworkID: ok=false")
	}
	nets, _ := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if id, isBytes := v.([]byte); !isBytes || !bytes.Equal(id, nets.(spec.List[netcommdef.NetworkInfoStruct])[0].NetworkId) {
		t.Fatalf("LastNetworkID = %v, want the network id of Networks[0]", v)
	}
}

func TestNetcomm_ReadLastConnectErrorValue_NilInitially(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007)
	if !ok {
		t.Fatal("LastConnectErrorValue: ok=false")
	}
	if v != nil {
		t.Fatalf("LastConnectErrorValue = %v, want nil", v)
	}
}

func TestNetcomm_ReadFeatureMap_Ethernet(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if v.(uint32) != core.NetworkCommFeatureEthernet {
		t.Fatalf("FeatureMap = 0x%04X, want NetworkCommFeatureEthernet (0x%04X)",
			v.(uint32), core.NetworkCommFeatureEthernet)
	}
}

func TestNetcomm_ReadUnknownAttr(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xDEAD)
	if ok || v != nil {
		t.Fatalf("unknown attr: got (%v, %v), want (nil, false)", v, ok)
	}
}

// ---- Write InterfaceEnabled ----

func TestNetcomm_WriteInterfaceEnabled_False(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	if _, err := nc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004, false); err != nil {
		t.Fatalf("MatterWrite InterfaceEnabled=false: %v", err)
	}
	v, ok := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if !ok {
		t.Fatal("InterfaceEnabled: ok=false")
	}
	if v.(bool) {
		t.Fatal("InterfaceEnabled = true after write false, want false")
	}
}

// TestNetcomm_WriteInterfaceEnabled_AdvancesDataVersion: a write that
// changes InterfaceEnabled advances the cluster's DataVersion once and
// reports Networks, whose Connected follows it; an unchanged write does
// neither. Mirrors matter.js packages/node/src/behavior/state/managed/
// Datasource.ts:1662-1673 at 2fc8945be (a commit that changed a value calls
// advanceVersion), the server being the generated class
// (NetworkCommissioningServer.ts:18).
func TestNetcomm_WriteInterfaceEnabled_AdvancesDataVersion(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	var mu sync.Mutex
	var changes []contract.Change
	if notifier, ok := any(nc).(contract.AttributeChangeNotifier); ok {
		defer notifier.OnAttributeChange(func(_ context.Context, c contract.Change) {
			mu.Lock()
			changes = append(changes, c)
			mu.Unlock()
		})()
	}

	before := nc.MatterDataVersion()
	if _, err := nc.MatterWrite(contract.WithSubject(t.Context(), contract.InternalSubject()), 0x0004, true); err != nil {
		t.Fatal(err)
	}
	if got := nc.MatterDataVersion(); got != before {
		t.Errorf("an unchanged write moved DataVersion %d -> %d", before, got)
	}
	if _, err := nc.MatterWrite(contract.WithOrigin(t.Context(), contract.OriginControllerWrite), 0x0004, false); err != nil {
		t.Fatal(err)
	}
	if got := nc.MatterDataVersion(); got == before {
		t.Error("a write that changed InterfaceEnabled left DataVersion unchanged")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(changes) != 1 || !slices.Equal(changes[0].Attributes, []datatype.AttributeID{0x0001}) || changes[0].Origin != contract.OriginControllerWrite {
		t.Errorf("changes %+v, want one of Networks (0x0001) from the controller", changes)
	}
}

func TestNetcomm_WriteInterfaceEnabled_WrongType(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	_, err := nc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004, "yes")
	if specserver.StatusOf(err) != contract.StatusInvalidDataType {
		t.Fatalf("InterfaceEnabled of the wrong type: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidDataType)
	}
}

func TestNetcomm_WriteReadOnlyAttr(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	// MaxNetworks (0x0000) is read-only.
	_, err := nc.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, uint8(2))
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("write to read-only MaxNetworks: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

// ---- Invoke — all rejected for Ethernet-only ----

func TestNetcomm_Invoke_AllRejected(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, cmdID := range []uint32{0x00, 0x02, 0x03, 0x04, 0x06, 0x08} {
		_, err := nc.MatterInvoke(ctx, datatype.CommandID(cmdID), nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("MatterInvoke(0x%02X): status %v (%v), want %v", cmdID, specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
		}
	}
}

// ---- the description's Reportable ----

func TestNetcomm_Reportable_ContainsExpected(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	attrs := nc.MatterDescribe().Reportable
	for _, want := range []uint32{0x0001, 0x0004, 0x0005} { // Networks, InterfaceEnabled, LastNetworkingStatus
		if !slices.Contains(attrs, datatype.AttributeID(want)) {
			t.Errorf("description Reportable missing attr 0x%04X", want)
		}
	}
}

// ---- Defensive copy for Networks ----

func TestNetcomm_Networks_DefensiveCopy(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	v, _ := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	nets := v.(spec.List[netcommdef.NetworkInfoStruct])
	// Mutate the returned slice.
	nets[0].Connected = false
	nets[0].NetworkId = []byte("tampered")

	// Read again — internal state must be unchanged.
	v2, _ := nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	nets2 := v2.(spec.List[netcommdef.NetworkInfoStruct])
	if !nets2[0].Connected {
		t.Fatal("defensive copy failed: Connected was mutated in internal state")
	}
	if bytes.Equal(nets2[0].NetworkId, []byte("tampered")) {
		t.Fatal("defensive copy failed: NetworkID was mutated in internal state")
	}
}

// ---- Concurrent safety ----

func TestNetcomm_Concurrent_Race(t *testing.T) {
	t.Parallel()
	nc := defaultNetcomm()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				_, _ = nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
				_, _ = nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
			case 1:
				_, _ = nc.MatterWrite(ctx, 0x0004, i%2 == 0)
			case 2:
				_, _ = nc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
			}
		}(i)
	}
	wg.Wait()
}

func TestNetcomm_MatterDataVersionNonZero(t *testing.T) {
	t.Parallel()
	n := mustNew(core.NewNetworkCommissioning(core.NetworkCommissioningConfig{Version: versiontest.Profile()}))
	// Seeded non-zero at construction so DataVersionFilter=0 doesn't
	// produce false-positive cache hits.
	if n.MatterDataVersion() == 0 {
		t.Fatal("MatterDataVersion() = 0 — expected non-zero sentinel")
	}
}

func TestNetcomm_MatterAttributesSurface(t *testing.T) {
	t.Parallel()
	n := mustNew(core.NewNetworkCommissioning(core.NetworkCommissioningConfig{Version: versiontest.Profile()}))
	list := n.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	// MaxNetworks (0x0000) and Networks (0x0001) must be present.
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X", want)
		}
	}
}

// TestNetcomm_ReadPrivileges pins the per-attribute read privilege of the
// NetworkCommissioning cluster. MaxNetworks / Networks / LastNetworkingStatus /
// LastNetworkId / LastConnectErrorValue are all read-access "R A" (Administer),
// so a merely-View subject must not read them nor have them streamed via a
// wildcard subscribe; InterfaceEnabled is "RW VA" (View read). Mirrors matter.js
// packages/model/src/standard/elements/network-commissioning.element.ts:29-59.
func TestNetcomm_ReadPrivileges(t *testing.T) {
	t.Parallel()
	n := mustNew(core.NewNetworkCommissioning(core.NetworkCommissioningConfig{Version: versiontest.Profile()}))

	const (
		administer datatype.Privilege = 5
		view       datatype.Privilege = 1
	)
	cases := []struct {
		name string
		attr datatype.AttributeID
		want datatype.Privilege
	}{
		{"MaxNetworks", 0x0000, administer},
		{"Networks", 0x0001, administer},
		{"InterfaceEnabled", 0x0004, view},
		{"LastNetworkingStatus", 0x0005, administer},
		{"LastNetworkId", 0x0006, administer},
		{"LastConnectErrorValue", 0x0007, administer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := max(datatype.PrivilegeView, n.MatterDescribe().ReadPrivilege[tc.attr]); got != tc.want {
				t.Errorf("MinReadPrivilege(0x%04X %s) = %d, want %d", tc.attr, tc.name, got, tc.want)
			}
		})
	}
}
