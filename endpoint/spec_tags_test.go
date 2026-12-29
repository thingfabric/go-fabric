// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAssembleRefusesAManufacturerTagWithoutLabel: a [endpoint.Spec] whose Tags
// the Descriptor refuses fails the assembly, naming its key.
func TestAssembleRefusesAManufacturerTagWithoutLabel(t *testing.T) {
	t.Parallel()
	a, err := endpoint.New(memstore.New(), endpoint.Config{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
		StableKey:  endpoint.StringKey("dev"),
		DeviceType: contract.MeasurementClassDeviceType(contract.MeasurementFlow), Measurement: labelFlow{},
		Tags: []descdef.Semtag{{MfgCode: spec.Nullable[datatype.VendorID]{Value: 0xFFF1}, NamespaceId: 7, Tag: 2}},
	}}}})
	if !errors.Is(err, core.ErrTagWithoutLabel) || !strings.Contains(err.Error(), "dev") {
		t.Errorf("Assemble = %v, want ErrTagWithoutLabel naming the key", err)
	}
}
