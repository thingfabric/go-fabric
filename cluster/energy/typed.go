// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces of the self-held CommodityPrice
// and ElectricalGridConditions servers: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes is their setters'.
var (
	_ specserver.AttributeSetter   = (*CommodityPriceServer)(nil)
	_ specserver.CommandRegistrar  = (*CommodityPriceServer)(nil)
	_ specserver.EventEmitting     = (*CommodityPriceServer)(nil)
	_ specserver.BeforeWriteSetter = (*CommodityPriceServer)(nil)
	_ specserver.AttributeSetter   = (*GridConditionsServer)(nil)
	_ specserver.CommandRegistrar  = (*GridConditionsServer)(nil)
	_ specserver.EventEmitting     = (*GridConditionsServer)(nil)
	_ specserver.BeforeWriteSetter = (*GridConditionsServer)(nil)
)

// checkedSet checks every value against its attribute's type and
// constraint ([specserver.Elements.CheckSet]) and returns them in their stored
// form, in id order.
func checkedSet(inst *specserver.Elements, values map[datatype.AttributeID]any) (ids []datatype.AttributeID, checked map[datatype.AttributeID]any, err error) {
	ids = slices.Sorted(maps.Keys(values))
	checked = make(map[datatype.AttributeID]any, len(ids))
	for _, id := range ids {
		v, cerr := inst.CheckSet(id, values[id], nil)
		if cerr != nil {
			return nil, nil, cerr
		}
		checked[id] = v
	}
	return ids, checked, nil
}

// structOf is a checked struct value, by value or pointer; nil is null.
func structOf[T any](v any) (*T, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case *T:
		return x, true
	case T:
		return &x, true
	}
	return nil, false
}

// listOf is a checked list value.
func listOf[T spec.Encodable](v any) ([]T, bool) {
	switch x := v.(type) {
	case []T:
		return x, true
	case spec.List[T]:
		return x, true
	case nil:
		return nil, true
	}
	return nil, false
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change.
// Every value is checked against the definition and the rules of its
// setter before any is applied, so a value either check refuses changes
// nothing; the setters then run in attribute-id order, and a value the
// store still refuses stops there with the earlier ones applied (review
// II, R2-P6-err-1612). The setters are
// [CommodityPriceServer.SetTariffUnit], [CommodityPriceServer.SetCurrency],
// [CommodityPriceServer.SetCurrentPrice] (which emits PriceChange) and
// [CommodityPriceServer.SetForecast].
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityPriceServer) SetAttributes(ctx context.Context, patch specserver.Patch) (err error) {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids, checked, err := checkedSet(s.Elements, values)
	if err != nil {
		return err
	}
	var apply []func(*specserver.Tx) error
	for _, id := range ids {
		v := checked[id]
		switch id {
		case cp.AttrTariffUnit:
			n, _ := v.(uint8)
			if cp.TariffUnitEnum(n) > cp.TariffUnitKVAh {
				return spec.Errorf(contract.StatusConstraintError, "energy: CommodityPrice: TariffUnit outside the enum")
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setTariffUnit(ctx, tx, cp.TariffUnitEnum(n)) })
		case cp.AttrCurrency:
			c, ok := structOf[cp.Currency](v)
			if !ok {
				return fmt.Errorf("%w: CommodityPrice Currency %T", specserver.ErrInvalidValue, v)
			}
			if c != nil && c.Currency > commodityPriceMaxCurrencyValue {
				return spec.Errorf(contract.StatusConstraintError, "energy: CommodityPrice: Currency above 999")
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setCurrency(ctx, tx, c) })
		case cp.AttrCurrentPrice:
			p, ok := structOf[cp.CommodityPriceStruct](v)
			if !ok {
				return fmt.Errorf("%w: CommodityPrice CurrentPrice %T", specserver.ErrInvalidValue, v)
			}
			if p != nil {
				if err := validatePrice(*p); err != nil {
					return err
				}
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setCurrentPrice(ctx, tx, p) })
		case cp.AttrPriceForecast:
			f, ok := listOf[cp.CommodityPriceStruct](v)
			if !ok {
				return fmt.Errorf("%w: CommodityPrice PriceForecast %T", specserver.ErrInvalidValue, v)
			}
			if len(f) > commodityPriceMaxForecastEntries {
				return spec.Errorf(contract.StatusConstraintError, "energy: CommodityPrice: more than 56 forecast entries")
			}
			for _, p := range f {
				if err := validatePrice(p); err != nil {
					return err
				}
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setForecast(ctx, tx, f) })
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10); the events they raised are emitted
	// after it, an emit error the set's ([eventQueue]).
	tx := s.srv.Begin(ctx)
	defer func() {
		tx.Commit()
		err = errors.Join(err, s.events.emit(ctx, s.srv))
	}()
	for _, fn := range apply {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return nil
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change.
// Every value is checked against the definition and its setter's rules
// before any is applied; the setters then run in attribute-id order, and a
// value the store still refuses stops there with the earlier ones applied
// (review II, R2-P6-err-1612). The setters are
// [GridConditionsServer.SetLocalGenerationAvailable],
// [GridConditionsServer.SetCurrentConditions] (which emits
// CurrentConditionsChanged) and [GridConditionsServer.SetForecastConditions].
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *GridConditionsServer) SetAttributes(ctx context.Context, patch specserver.Patch) (err error) {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids, checked, err := checkedSet(s.Elements, values)
	if err != nil {
		return err
	}
	var apply []func(*specserver.Tx) error
	for _, id := range ids {
		v := checked[id]
		switch id {
		case egc.AttrLocalGenerationAvailable:
			var available *bool
			if b, ok := v.(bool); ok {
				available = &b
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setLocalGenerationAvailable(ctx, tx, available) })
		case egc.AttrCurrentConditions:
			c, ok := structOf[egc.ElectricalGridConditionsStruct](v)
			if !ok {
				return fmt.Errorf("%w: ElectricalGridConditions CurrentConditions %T", specserver.ErrInvalidValue, v)
			}
			if c != nil {
				if err := validGridConditions(*c); err != nil {
					return err
				}
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setCurrentConditions(ctx, tx, c) })
		case egc.AttrForecastConditions:
			f, ok := listOf[egc.ElectricalGridConditionsStruct](v)
			if !ok {
				return fmt.Errorf("%w: ElectricalGridConditions ForecastConditions %T", specserver.ErrInvalidValue, v)
			}
			apply = append(apply, func(tx *specserver.Tx) error { return s.setForecastConditions(ctx, tx, f) })
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10); the events they raised are emitted
	// after it, an emit error the set's ([eventQueue]).
	tx := s.srv.Begin(ctx)
	defer func() {
		tx.Commit()
		err = errors.Join(err, s.events.emit(ctx, s.srv))
	}()
	for _, fn := range apply {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return nil
}
