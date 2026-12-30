// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package energy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"

	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// CommodityMetering (0x0B07). Its chip rules are in
// src/app/clusters/commodity-metering-server/CommodityMeteringCluster.cpp.

// The metering limits chip applies (CommodityMeteringCluster.cpp:36-37).
const (
	meteringMaxTariffComponentIDs   = 128
	meteringMaxMeteredQuantitiesMin = 1
)

var (
	// ErrMeteringNoMaximum refuses a MeteredQuantity other than null as
	// long as no MaximumMeteredQuantities is set (CHIP_ERROR_INCORRECT_STATE,
	// CommodityMeteringCluster.cpp:184).
	ErrMeteringNoMaximum = errors.New("energy: CommodityMetering: MeteredQuantity needs MaximumMeteredQuantities")
	// ErrMeteringListLength is a MeteredQuantity longer than
	// MaximumMeteredQuantities (CHIP_ERROR_INVALID_LIST_LENGTH,
	// CommodityMeteringCluster.cpp:185).
	ErrMeteringListLength = errors.New("energy: CommodityMetering: MeteredQuantity longer than MaximumMeteredQuantities")
	// ErrMeteringMaximum is a MaximumMeteredQuantities below 1
	// (CHIP_ERROR_INVALID_ARGUMENT, CommodityMeteringCluster.cpp:237).
	ErrMeteringMaximum = errors.New("energy: CommodityMetering: MaximumMeteredQuantities below 1")
)

// CommodityMeteringConfig carries the construction parameters.
type CommodityMeteringConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
}

// CommodityMeteringServer is the CommodityMetering server: the generated
// server, which serves the four read-only attributes, with chip's setter
// rules in front of it. It has no command and no event.
type CommodityMeteringServer struct {
	*specserver.Server

	// mu serialises the setters that read an attribute before they write
	// (SetMaximumMeteredQuantities, SetMeteredQuantity, SetAttributes):
	// each stores under mu through a [specserver.Tx] and tells when the Tx
	// commits, after mu is released (reentry), so an observer may call a
	// setter back from the change. The store stays in mu's order, so no
	// setter checks against a value another one is about to replace; only
	// the telling may be out of order, and a [contract.Change] names
	// attributes, not values. The server has no field of its own to guard.
	mu sync.Mutex
}

// NewCommodityMetering builds a CommodityMetering server. Every attribute
// starts null, as chip's cluster has them (CommodityMeteringCluster.h:72-75).
func NewCommodityMetering(cfg CommodityMeteringConfig) (*CommodityMeteringServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.CommodityMeteringConfig"); err != nil {
		return nil, err
	}
	srv, err := specserver.New(commtr.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Initial: map[datatype.AttributeID]any{
			commtr.AttrMeteredQuantity:          nil,
			commtr.AttrMeteredQuantityTimestamp: nil,
			commtr.AttrTariffUnit:               nil,
			commtr.AttrMaximumMeteredQuantities: nil,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	return &CommodityMeteringServer{Server: srv}, nil
}

// SetMaximumMeteredQuantities records MaximumMeteredQuantities; nil is
// null, a value below 1 [ErrMeteringMaximum]
// (CommodityMeteringCluster.cpp:233-252).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityMeteringServer) SetMaximumMeteredQuantities(ctx context.Context, maximum *uint16) error {
	tx := s.Begin(ctx)
	defer tx.Commit() // after mu's release: see mu
	s.mu.Lock()
	defer s.mu.Unlock()
	if maximum == nil {
		return tx.SetAttributes(contract.OriginHostSet, specbase.Values{commtr.AttrMaximumMeteredQuantities: nil})
	}
	if *maximum < meteringMaxMeteredQuantitiesMin {
		return ErrMeteringMaximum
	}
	return tx.SetAttributes(contract.OriginHostSet, specbase.Values{commtr.AttrMaximumMeteredQuantities: *maximum})
}

// SetMeteredQuantity records MeteredQuantity; nil is null. A list equal to the
// stored one changes nothing and is not checked. Any other needs a non-null
// MaximumMeteredQuantities and may not be longer; of an entry's
// TariffComponentIDs the first 128 are kept. A refused list leaves the
// attribute as it was (CommodityMeteringCluster.cpp:173-200 at 043d5633).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityMeteringServer) SetMeteredQuantity(ctx context.Context, quantities []commtr.MeteredQuantityStruct) error {
	tx := s.Begin(ctx)
	defer tx.Commit() // after mu's release: see mu
	s.mu.Lock()
	defer s.mu.Unlock()
	if quantities == nil {
		return tx.SetAttributes(contract.OriginHostSet, specbase.Values{commtr.AttrMeteredQuantity: nil})
	}
	stored, _ := s.Value(commtr.AttrMeteredQuantity)
	if old, ok := listOf[commtr.MeteredQuantityStruct](stored); ok && old != nil && slices.EqualFunc(old, quantities, equalMeteredQuantity) {
		return nil
	}
	v, _ := s.Value(commtr.AttrMaximumMeteredQuantities)
	maximum, ok := v.(uint16)
	if !ok {
		return ErrMeteringNoMaximum
	}
	if len(quantities) > int(maximum) {
		return ErrMeteringListLength
	}
	out := make([]commtr.MeteredQuantityStruct, len(quantities))
	for i, q := range quantities {
		ids := q.TariffComponentIds
		if len(ids) > meteringMaxTariffComponentIDs {
			ids = ids[:meteringMaxTariffComponentIDs]
		}
		out[i] = commtr.MeteredQuantityStruct{TariffComponentIds: append([]uint32{}, ids...), Quantity: q.Quantity}
	}
	return tx.SetAttributes(contract.OriginHostSet, specbase.Values{commtr.AttrMeteredQuantity: wireList(out)})
}

func equalMeteredQuantity(a, b commtr.MeteredQuantityStruct) bool {
	return a.Quantity == b.Quantity && slices.Equal(a.TariffComponentIds, b.TariffComponentIds)
}

// SetMeteredQuantityTimestamp records MeteredQuantityTimestamp, in Matter
// epoch seconds; nil is null (CommodityMeteringCluster.cpp:202-216).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityMeteringServer) SetMeteredQuantityTimestamp(ctx context.Context, epochS *uint32) error {
	ctx = hostcall.Enter(ctx)
	if epochS == nil {
		return s.Server.Set(ctx, commtr.AttrMeteredQuantityTimestamp, nil)
	}
	return s.Server.Set(ctx, commtr.AttrMeteredQuantityTimestamp, *epochS)
}

// SetTariffUnit records TariffUnit; nil is null, a value outside the
// enum CONSTRAINT_ERROR (CommodityMeteringCluster.cpp:218-231).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityMeteringServer) SetTariffUnit(ctx context.Context, unit *commtr.TariffUnitEnum) error {
	ctx = hostcall.Enter(ctx)
	if unit == nil {
		return s.Server.Set(ctx, commtr.AttrTariffUnit, nil)
	}
	if *unit > commtr.TariffUnitKVAh {
		return spec.Errorf(contract.StatusConstraintError, "energy: CommodityMetering: TariffUnit outside the enum")
	}
	return s.Server.Set(ctx, commtr.AttrTariffUnit, *unit)
}

// MaximumMeteredQuantities returns MaximumMeteredQuantities; nil while
// null.
func (s *CommodityMeteringServer) MaximumMeteredQuantities() *uint16 {
	v, _ := s.Value(commtr.AttrMaximumMeteredQuantities)
	if n, ok := v.(uint16); ok {
		return &n
	}
	return nil
}

// MatterRead resolves an attribute; MeteredQuantity as its generated
// list also when the host stored a plain slice with the embedded Server's Set.
func (s *CommodityMeteringServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	v, ok := s.Server.MatterRead(ctx, attrID)
	return commodityWireValue(v), ok
}

// MeteredQuantity returns MeteredQuantity; nil while null. It is a deep
// copy, which the caller may change.
func (s *CommodityMeteringServer) MeteredQuantity() []commtr.MeteredQuantityStruct {
	v, _ := s.Value(commtr.AttrMeteredQuantity)
	q, _ := listOf[commtr.MeteredQuantityStruct](v)
	return deepcopy.Each(q)
}

// MeteredQuantityTimestamp returns MeteredQuantityTimestamp; nil while
// null.
func (s *CommodityMeteringServer) MeteredQuantityTimestamp() *uint32 {
	v, _ := s.Value(commtr.AttrMeteredQuantityTimestamp)
	if n, ok := v.(uint32); ok {
		return &n
	}
	return nil
}

// TariffUnit returns TariffUnit; nil while null.
func (s *CommodityMeteringServer) TariffUnit() *commtr.TariffUnitEnum {
	v, _ := s.Value(commtr.AttrTariffUnit)
	if n, ok := v.(uint8); ok {
		u := commtr.TariffUnitEnum(n)
		return &u
	}
	return nil
}
