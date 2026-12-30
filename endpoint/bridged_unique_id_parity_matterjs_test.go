// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The UniqueIDs the module derives for the keys "dev" and "other": the
// first 16 bytes of SHA-256 over 16 zero bytes, "|" and the key. Written
// out, because controllers hold them: they must never move.
const (
	uidOfDev   = "7a0190ffcad02bb0aa677a09a04e9cb4"
	uidOfOther = "61f1e5a08fbeb87eab3d85432b4b3d14"
)

func uidAssembler(t *testing.T, cfg endpoint.Config) *endpoint.Assembler {
	t.Helper()
	cfg.VendorID, cfg.ProductID = 0xFFF1, 0x8001
	a, err := endpoint.New(memstore.New(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// uidSpec is a bridged sensor under key that states uid; nil states none.
func uidSpec(key string, uid *string) endpoint.Spec {
	return endpoint.Spec{
		StableKey: endpoint.StringKey(key), BridgedBasicInformation: bdbidef.Patch{UniqueId: uid},
		DeviceType: contract.MeasurementClassDeviceType(contract.MeasurementFlow), Measurement: labelFlow{},
	}
}

func uidAssemble(a *endpoint.Assembler, specs ...endpoint.Spec) (*endpoint.Topology, error) {
	return a.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "s", Endpoints: specs}})
}

func readUID(t *testing.T, topo *endpoint.Topology, ep *endpoint.Endpoint) any {
	t.Helper()
	res := endpoint.NewTopologyDispatcher(topo).Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{
		Endpoint: ep.ID, Cluster: bdbidef.ClusterID, Attribute: bdbidef.AttrUniqueId,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	})
	if len(res) != 1 || res[0].Status != contract.StatusSuccess {
		t.Fatalf("read UniqueID of endpoint %d: %+v", ep.ID, res)
	}
	return res[0].Value.Value
}

// TestBridgedUniqueIDStated: the UniqueID the host states is the one
// served, whatever the development rotation; without one the endpoint
// serves the hash of its key, unchanged. Mirrors matter.js
// packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts:39-43
// at 2fc8945be (a uniqueId is created only where the state has none).
func TestBridgedUniqueIDStated(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("u", 32)
	own := uidOfDev
	for name, tc := range map[string]struct {
		stated *string
		want   string
	}{
		"none":                 {nil, uidOfDev},
		"stated":               {new("the device's own"), "the device's own"},
		"32 bytes":             {&long, long},
		"the endpoint's hash":  {&own, uidOfDev},
		"not only hexadecimal": {new("Gerät/7"), "Gerät/7"},
	} {
		topo, err := uidAssemble(uidAssembler(t, endpoint.Config{Version: versiontest.Profile()}), uidSpec("dev", tc.stated), uidSpec("other", nil))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for i, want := range []string{tc.want, uidOfOther} {
			if got := readUID(t, topo, topo.Bridged()[i]); got != want {
				t.Errorf("%s: endpoint %d serves UniqueID %v, want %q", name, topo.Bridged()[i].ID, got, want)
			}
		}
	}

	topo, err := uidAssemble(uidAssembler(t, endpoint.Config{Version: versiontest.Profile(), UniqueIDSalt: [16]byte{1}}), uidSpec("dev", new("stated")), uidSpec("other", nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := readUID(t, topo, topo.Bridged()[0]); got != "stated" {
		t.Errorf("rotation: a stated UniqueID is served as %v", got)
	}
	if got := readUID(t, topo, topo.Bridged()[1]); got == uidOfOther {
		t.Error("rotation: a derived UniqueID did not change")
	}
}

// TestBridgedUniqueIDRefused: a value the attribute cannot carry, and one
// another bridged endpoint of the node serves, refuse the assembly and
// leave the topology that serves as it is. matter.js has no such check of
// the values themselves: it names an endpoint without an id of its own by
// its uniqueId and refuses two of one name
// (packages/node/src/node/server/ServerEndpointInitializer.ts:86-98,
// packages/node/src/endpoint/properties/EndpointContainer.ts:150-155 at
// 2fc8945be, IdentityConflictError).
func TestBridgedUniqueIDRefused(t *testing.T) {
	t.Parallel()
	other := uidOfOther
	for name, tc := range map[string]struct {
		specs []endpoint.Spec
		want  error
		names []string
	}{
		"empty":                       {[]endpoint.Spec{uidSpec("dev", new(""))}, core.ErrBridgedIdentity, []string{"dev", "UniqueID"}},
		"33 bytes":                    {[]endpoint.Spec{uidSpec("dev", new(strings.Repeat("u", 33)))}, nil, []string{"dev", "UniqueId"}},
		"stated twice":                {[]endpoint.Spec{uidSpec("dev", new("same")), uidSpec("other", new("same"))}, endpoint.ErrUniqueIDShared, []string{"dev", "other", "same"}},
		"the hash of a later device":  {[]endpoint.Spec{uidSpec("dev", &other), uidSpec("other", nil)}, endpoint.ErrUniqueIDShared, []string{"dev", "other"}},
		"the hash of an earlier one":  {[]endpoint.Spec{uidSpec("other", nil), uidSpec("dev", &other)}, endpoint.ErrUniqueIDShared, []string{"dev", "other"}},
		"across scopes, see the body": {nil, endpoint.ErrUniqueIDShared, []string{"dev", "other"}},
	} {
		a := uidAssembler(t, endpoint.Config{Version: versiontest.Profile()})
		live, err := uidAssemble(a, uidSpec("dev", new("live")))
		if err != nil {
			t.Fatal(err)
		}
		snapshots := []endpoint.Snapshot{{Scope: "s", Endpoints: tc.specs}}
		if tc.specs == nil {
			snapshots = []endpoint.Snapshot{
				{Scope: "s", Endpoints: []endpoint.Spec{uidSpec("dev", new("same"))}},
				{Scope: "t", Endpoints: []endpoint.Spec{uidSpec("other", new("same"))}},
			}
		}
		_, err = a.Assemble(context.Background(), snapshots)
		if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want a refusal (%v)", name, err, tc.want)
			continue
		}
		for _, part := range tc.names {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%s: %q does not name %q", name, err, part)
			}
		}
		if got := readUID(t, live, live.Bridged()[0]); got != "live" {
			t.Errorf("%s: the refused assembly left UniqueID %v", name, got)
		}
	}
}

// TestBridgedUniqueIDChanged: under one key another UniqueID is another
// device. The endpoint keeps its number and what is kept under the key —
// the written label — and is a new instance, whose clusters start at new
// DataVersions (read on BridgedDeviceBasicInformation and Identify) and
// which the bridge reports whole ([endpoint.Endpoint.SameInstance]), also
// for a host that names no Spec.Instance. The same value again changes
// nothing.
func TestBridgedUniqueIDChanged(t *testing.T) {
	t.Parallel()
	own := uidOfDev
	for name, tc := range map[string]struct {
		first, next *string
		want        string
		renewed     bool
	}{
		"same value":           {new("a"), new("a"), "a", false},
		"none stated":          {nil, nil, uidOfDev, false},
		"another value":        {new("a"), new("b"), "b", true},
		"stated later":         {nil, new("a"), "a", true},
		"stated no longer":     {new("a"), nil, uidOfDev, true},
		"its own hash, stated": {nil, &own, uidOfDev, false},
	} {
		a := uidAssembler(t, endpoint.Config{Version: versiontest.Profile()})
		topo, err := uidAssemble(a, uidSpec("dev", tc.first))
		if err != nil {
			t.Fatal(err)
		}
		old := topo.Bridged()[0]
		if err := old.SetNodeLabel(context.Background(), "written"); err != nil {
			t.Fatal(err)
		}
		version, identify := old.ClusterDataVersion(bdbidef.ClusterID), old.ClusterDataVersion(0x0003)
		topo, err = uidAssemble(a, uidSpec("dev", tc.next))
		if err != nil {
			t.Fatal(err)
		}
		next := topo.Bridged()[0]
		if got := readUID(t, topo, next); got != tc.want {
			t.Errorf("%s: UniqueID %v, want %q", name, got, tc.want)
		}
		if next.ID != old.ID || next.NodeLabel() != "written" {
			t.Errorf("%s: endpoint %d with label %q, want %d and the written one", name, next.ID, next.NodeLabel(), old.ID)
		}
		if got := !next.SameInstance(old); got != tc.renewed {
			t.Errorf("%s: a new instance: %v, want %v", name, got, tc.renewed)
		}
		if moved := next.ClusterDataVersion(bdbidef.ClusterID) != version && next.ClusterDataVersion(0x0003) != identify; moved != tc.renewed {
			t.Errorf("%s: the DataVersions moved: %v, want %v", name, moved, tc.renewed)
		}
	}
}
