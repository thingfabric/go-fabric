// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tndef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// threadDiagAttributes builds a ThreadBorderRouter whose
// ThreadNetworkDiagnostics declaration is decl and returns the cluster's
// AttributeList.
func threadDiagAttributes(t *testing.T, key string, decl tndef.Declare) []datatype.AttributeID {
	t.Helper()
	d, err := device.NewThreadBorderRouter(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey(key), Name: key}, required("ThreadBorderRouter", decl)...)
	if err != nil {
		t.Fatal(err)
	}
	return d.Server(tndef.ClusterID).MatterDescribe().Attributes
}

// TestParityMatterJS_ThreadNetworkDiagnosticsProvisional ports
// packages/node/test/behaviors/thread-network-diagnostics/ThreadNetworkDiagnosticsProvisionalTest.ts
// at 2fc8945be (:11-36), on ExtAddress (0x3F) and Rloc16 (0x40): absent by
// default, served with a value. Here the value is a declaration's Initial, null as in the matter.js
// case (:32). The provisional term makes the mandatory one optional
// (schema.Conformance's applicability, after
// packages/model/src/aspects/Conformance.ts), and an optional attribute with a
// value is served (ValidatedElements.ts:251-252).
func TestParityMatterJS_ThreadNetworkDiagnosticsProvisional(t *testing.T) {
	t.Parallel()
	t.Run("are absent by default", func(t *testing.T) {
		t.Parallel()
		ids := threadDiagAttributes(t, "tnd-default", tndef.Declare{})
		if slices.Contains(ids, tndef.AttrExtAddress) || slices.Contains(ids, tndef.AttrRloc16) {
			t.Errorf("AttributeList %v holds ExtAddress or Rloc16", ids)
		}
	})
	t.Run("are present once the application supplies a value", func(t *testing.T) {
		t.Parallel()
		ids := threadDiagAttributes(t, "tnd-supplied", tndef.Declare{
			Initial: tndef.Patch{ExtAddress: new(spec.NullOf[uint64]()), Rloc16: new(spec.NullOf[uint16]())},
		})
		if !slices.Contains(ids, tndef.AttrExtAddress) || !slices.Contains(ids, tndef.AttrRloc16) {
			t.Errorf("AttributeList %v misses ExtAddress or Rloc16", ids)
		}
	})
}
