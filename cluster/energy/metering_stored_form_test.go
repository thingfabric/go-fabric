// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestMeteredQuantityIsStoredAsItIsRead: a list set through the embedded Server as a
// plain slice is told, as the new and later as the old value, in the form a read
// answers.
func TestMeteredQuantityIsStoredAsItIsRead(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	maximum := uint16(4)
	if err := srv.SetMaximumMeteredQuantities(t.Context(), &maximum); err != nil {
		t.Fatal(err)
	}
	var told []contract.AttributeValue
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Values...) })
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	read := make([]any, 0, 3)
	for _, set := range []func() error{
		func() error {
			return srv.Server.Set(t.Context(), commtr.AttrMeteredQuantity, []commtr.MeteredQuantityStruct{{TariffComponentIds: []uint32{1}, Quantity: 5}})
		},
		func() error {
			return srv.SetMeteredQuantity(t.Context(), []commtr.MeteredQuantityStruct{{TariffComponentIds: []uint32{1}, Quantity: 6}})
		},
		func() error {
			return srv.Server.Set(t.Context(), commtr.AttrMeteredQuantity, []commtr.MeteredQuantityStruct(nil))
		},
	} {
		if err := set(); err != nil {
			t.Fatal(err)
		}
		v, _ := srv.MatterRead(peer, commtr.AttrMeteredQuantity)
		read = append(read, v)
	}
	if len(told) != len(read) {
		t.Fatalf("told %d values, want %d", len(told), len(read))
	}
	for i, v := range told {
		if !reflect.DeepEqual(v.New, read[i]) || i > 0 && !reflect.DeepEqual(v.Old, read[i-1]) {
			t.Errorf("change %d is from %T %v to %T %v, a read answered %T %v", i, v.Old, v.Old, v.New, v.New, read[i], read[i])
		}
	}
}
