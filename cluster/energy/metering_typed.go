// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"

	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// The CommodityMetering server embeds the generated server, which gives it
// Handle, Emit and SetBeforeWrite; SetAttributes is its setters'.
var (
	_ specserver.AttributeSetter   = (*CommodityMeteringServer)(nil)
	_ specserver.CommandRegistrar  = (*CommodityMeteringServer)(nil)
	_ specserver.EventEmitting     = (*CommodityMeteringServer)(nil)
	_ specserver.BeforeWriteSetter = (*CommodityMeteringServer)(nil)
)

// Set records a change the device made to attrID
// ([CommodityMeteringServer.SetAttributes]); ctx is the host's, entered as
// SetAttributes enters it.
func (s *CommodityMeteringServer) Set(ctx context.Context, attrID datatype.AttributeID, value any) error {
	return s.SetAttributes(ctx, specbase.Values{attrID: value})
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing, with the rule of [CommodityMeteringServer.SetMeteredQuantity]
// (no longer than MaximumMeteredQuantities, which it needs) and
// [CommodityMeteringServer.SetTariffUnit] (inside the enum) on top of the
// definition's checks, which already refuse a MaximumMeteredQuantities
// below 1 and more than 128 tariff component ids (constraints "min 1",
// "max 128"). ctx is the host's: entered (internal/hostcall.Enter), the
// change's observers see it, and the call is not abortable.
func (s *CommodityMeteringServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids, checked, err := checkedSet(s.Elements, values)
	if err != nil {
		return err
	}
	tx := s.Begin(ctx)
	defer tx.Commit() // after mu's release: see CommodityMeteringServer.mu
	s.mu.Lock()
	defer s.mu.Unlock()
	maximum, hasMaximum := s.Value(commtr.AttrMaximumMeteredQuantities)
	if v, set := checked[commtr.AttrMaximumMeteredQuantities]; set {
		maximum, hasMaximum = v, true
	}
	for _, id := range ids {
		v := checked[id]
		switch id {
		case commtr.AttrMeteredQuantity:
			if v == nil {
				continue
			}
			quantities, ok := listOf[commtr.MeteredQuantityStruct](v)
			if !ok {
				return fmt.Errorf("%w: CommodityMetering MeteredQuantity %T", specserver.ErrInvalidValue, v)
			}
			n, isMax := maximum.(uint16)
			if !hasMaximum || !isMax {
				return ErrMeteringNoMaximum
			}
			if len(quantities) > int(n) {
				return ErrMeteringListLength
			}
			out := make([]commtr.MeteredQuantityStruct, len(quantities))
			for i, q := range quantities {
				out[i] = commtr.MeteredQuantityStruct{TariffComponentIds: append([]uint32{}, q.TariffComponentIds...), Quantity: q.Quantity}
			}
			checked[id] = wireList(out)
		case commtr.AttrTariffUnit:
			if u, ok := v.(uint8); ok && commtr.TariffUnitEnum(u) > commtr.TariffUnitKVAh {
				return spec.Errorf(contract.StatusConstraintError, "energy: CommodityMetering: TariffUnit outside the enum")
			}
		}
	}
	return tx.SetAttributes(contract.OriginHostSet, specbase.Values(checked))
}
