// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTypedCommodityMeteringServer: Set keeps the setters' rules — a
// MeteredQuantity needs MaximumMeteredQuantities and fits in it — and the
// cluster has no command and no event.
func TestTypedCommodityMeteringServer(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[commtr.Server](srv)
	one := []commtr.MeteredQuantityStruct{{TariffComponentIds: []uint32{1}, Quantity: 5}}
	if err := s.Set(context.Background(), commtr.Patch{MeteredQuantity: new(spec.ValueOf(one))}); !errors.Is(err, energy.ErrMeteringNoMaximum) {
		t.Errorf("without a maximum: %v", err)
	}
	if err := s.Set(context.Background(), commtr.Patch{MaximumMeteredQuantities: typedPtr(spec.ValueOf(uint16(1))), MeteredQuantity: new(spec.ValueOf(one))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.MaximumMeteredQuantities == nil || *st.MaximumMeteredQuantities != 1 || st.MeteredQuantity == nil || len(*st.MeteredQuantity) != 1 {
		t.Errorf("state %+v", st)
	}
	two := []commtr.MeteredQuantityStruct{one[0], one[0]}
	if err := s.Set(context.Background(), commtr.Patch{MeteredQuantity: new(spec.ValueOf(two))}); !errors.Is(err, energy.ErrMeteringListLength) {
		t.Errorf("two quantities, maximum 1: %v", err)
	}
	if err := srv.Handle(0, nil); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("a command the cluster does not have: %v", err)
	}
	if err := srv.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event the cluster does not define: %v", err)
	}
}
