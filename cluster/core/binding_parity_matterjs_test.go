// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/binding/BindingServerTest.ts
// at 2fc8945be: the stored entry that resolves for an observer attached
// later. The replay of stored entries, the write diff, the close and the
// entry written while nothing observes are binding:TestAttachDetachClose,
// binding:TestDormantThenWoken and TestBindingPersist.
//
// matter.js adds an OnOffLightSwitch whose BindingServer starts with a
// stored self-binding and observes established only after its initialize
// registered the entries; the port restores the stored list into a
// Binding server (Persist), attaches it to a binding manager over the
// switch's node — our node 100 on fabric 1, endpoint 1 with the device
// type's mandatory client clusters — and observes established once the
// entry registered and went dormant.
package core_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/binding"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// switchTopology is the node of the case: our node 100 on fabric 1 and
// the OnOffLightSwitch on endpoint 1, serving Identify, Descriptor and
// Binding, declaring the device type's mandatory client clusters.
type switchTopology struct{ clients []datatype.ClusterID }

func (switchTopology) NodeID(fabricIndex datatype.FabricIndex) (datatype.NodeID, bool) {
	return 100, fabricIndex == 1
}
func (switchTopology) HasEndpoint(ep datatype.EndpointNumber) bool { return ep <= 1 }
func (switchTopology) HasServer(ep datatype.EndpointNumber, cluster datatype.ClusterID) bool {
	return ep == 1 && slices.Contains([]datatype.ClusterID{0x0003, 0x001D, 0x001E}, cluster)
}

func (s switchTopology) ClientClusters(ep datatype.EndpointNumber) []datatype.ClusterID {
	if ep != 1 {
		return nil
	}
	return s.clients
}
func (switchTopology) HasGroupKey(datatype.FabricIndex, datatype.GroupID) bool { return false }

// dormantLog signals the manager's "binding.entry.dormant" record.
type dormantLog struct{ dormant chan struct{} }

func (dormantLog) Enabled(context.Context, slog.Level) bool { return true }

func (d dormantLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "binding.entry.dormant" {
		select {
		case d.dormant <- struct{}{}:
		default:
		}
	}
	return nil
}
func (d dormantLog) WithAttrs([]slog.Attr) slog.Handler { return d }
func (d dormantLog) WithGroup(string) slog.Handler      { return d }

// TestBindingServerParityMatterJS ports the last case of the describe
// "BindingServer" (BindingServerTest.ts:16-213).
func TestBindingServerParityMatterJS(t *testing.T) {
	t.Parallel()

	// BindingServerTest.ts:191-212.
	t.Run("resolves a stored entry for a behavior that observes established after the entries registered", func(t *testing.T) {
		t.Parallel()
		def, ok := versiontest.Profile().DeviceTypeDefinitionOf(0x0103) // OnOffLightSwitch
		if !ok {
			t.Fatal("no OnOffLightSwitch in the schema")
		}
		var clients []datatype.ClusterID
		for i := range def.Requirements {
			r := &def.Requirements[i]
			if r.Element == schema.RequirementClientCluster && r.HasID && r.Conformance.Op == "M" {
				clients = append(clients, datatype.ClusterID(r.ID))
			}
		}
		log := dormantLog{dormant: make(chan struct{}, 1)}
		m, err := binding.New(binding.Config{Version: versiontest.Profile(), Topology: switchTopology{clients: clients}, Logger: slog.New(log)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		b := sourcedBinding()
		stored := []bindingdef.TargetStruct{{FabricIndex: 1, Node: new(datatype.NodeID(100)), Endpoint: new(datatype.EndpointNumber(1))}}
		if err := b.Persist(context.Background(), core.BindingConfig{
			Version: versiontest.Profile(),
			Load:    func(_ context.Context) ([]bindingdef.TargetStruct, error) { return slices.Clone(stored), nil },
			Save:    func(context.Context, []bindingdef.TargetStruct) error { return nil },
		}); err != nil {
			t.Fatal(err)
		}
		m.Attach(1, b)
		select {
		case <-log.dormant:
		case <-time.After(10 * time.Second):
			t.Fatal("the stored entry did not register")
		}
		established := make(chan binding.Resolution, 2)
		m.OnEstablished(func(r binding.Resolution) { established <- r })
		select {
		case r := <-established:
			if r.Kind != binding.KindServer || r.Endpoint != 1 {
				t.Fatalf("established %+v, want a server resolution on endpoint 1", r)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the stored entry did not resolve once observed")
		}
	})
}
