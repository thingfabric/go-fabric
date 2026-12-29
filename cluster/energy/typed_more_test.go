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
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func statusOf(err error) contract.Status {
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return contract.StatusSuccess
}

// TestTypedCommodityPriceSetRules: the host's Currency, PriceForecast and a
// null CurrentPrice go through their setters; a Currency above 999, a
// forecast entry without a price and an unserved attribute are refused
// before anything is stored.
func TestTypedCommodityPriceSetRules(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{Version: versiontest.Profile(), Features: cp.FeatureForecasting})
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[cp.Server](srv)
	if err := srv.SetAttributes(context.Background(), specbase.Values{0x7F: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v", err)
	}
	eur := cp.Currency{Currency: 978, DecimalPoints: 2}
	if err := s.Set(context.Background(), cp.Patch{Currency: new(spec.ValueOf(eur))}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()).Currency; got == nil || got.Currency != 978 {
		t.Errorf("Currency %+v", got)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{cp.AttrCurrency: &cp.Currency{Currency: 840, DecimalPoints: 2}}); err != nil || s.Get(context.Background()).Currency.Currency != 840 {
		t.Errorf("Currency by pointer: %v, %+v", err, s.Get(context.Background()).Currency)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{cp.AttrCurrency: nil}); err != nil || s.Get(context.Background()).Currency != nil {
		t.Errorf("null Currency: %v, %+v", err, s.Get(context.Background()).Currency)
	}
	if err := s.Set(context.Background(), cp.Patch{Currency: new(spec.ValueOf(cp.Currency{Currency: 1000}))}); err == nil {
		t.Error("a Currency above 999 was set")
	}

	forecast := []cp.CommodityPriceStruct{
		{PeriodStart: 10, PeriodEnd: spec.ValueOf(uint32(20)), Price: typedPtr(int64(5))},
		{PeriodStart: 20, PeriodEnd: spec.NullOf[uint32](), Price: typedPtr(int64(6))},
	}
	if err := s.Set(context.Background(), cp.Patch{PriceForecast: &forecast}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()).PriceForecast; len(got) != 2 {
		t.Errorf("PriceForecast %+v", got)
	}
	bad := []cp.CommodityPriceStruct{{PeriodStart: 1, PeriodEnd: spec.NullOf[uint32]()}}
	if err := s.Set(context.Background(), cp.Patch{PriceForecast: &bad}); err == nil || len(s.Get(context.Background()).PriceForecast) != 2 {
		t.Errorf("a forecast entry without a price: %v, forecast %d", err, len(s.Get(context.Background()).PriceForecast))
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{cp.AttrCurrentPrice: nil}); err != nil || srv.CurrentPrice() != nil {
		t.Errorf("null CurrentPrice: %v, %+v", err, srv.CurrentPrice())
	}
}

// TestTypedGridConditionsForecast: the host's ForecastConditions and a null
// CurrentConditions go through their setters; an unserved attribute is
// refused.
func TestTypedGridConditionsForecast(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile(), Features: egc.FeatureForecasting})
	if err != nil {
		t.Fatal(err)
	}
	s := wrapseam.Wrap[egc.Server](srv)
	if err := srv.SetAttributes(context.Background(), specbase.Values{0x7F: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v", err)
	}
	f := []egc.ElectricalGridConditionsStruct{{PeriodStart: 1, PeriodEnd: spec.ValueOf(uint32(2)), GridCarbonLevel: egc.ThreeLevelLow}}
	if err := s.Set(context.Background(), egc.Patch{ForecastConditions: &f}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(context.Background()).ForecastConditions; len(got) != 1 {
		t.Errorf("ForecastConditions %+v", got)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{egc.AttrCurrentConditions: nil}); err != nil || s.Get(context.Background()).CurrentConditions != nil {
		t.Errorf("null CurrentConditions: %v, %+v", err, s.Get(context.Background()).CurrentConditions)
	}
}

// TestTypedCommodityMeteringRules: a maximum below 1 and more than 128
// tariff component ids are refused by the definition, a null
// MeteredQuantity is taken, a TariffUnit outside the enum is refused, and
// Set is SetAttributes for one attribute.
func TestTypedCommodityMeteringRules(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{0x7F: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v", err)
	}
	if err := srv.Set(context.Background(), commtr.AttrMaximumMeteredQuantities, uint16(0)); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("a maximum of 0: %v", err)
	}
	if err := srv.Set(context.Background(), commtr.AttrMaximumMeteredQuantities, uint16(2)); err != nil {
		t.Fatal(err)
	}
	if err := srv.Set(context.Background(), commtr.AttrMeteredQuantity, nil); err != nil {
		t.Errorf("a null MeteredQuantity: %v", err)
	}
	long := []commtr.MeteredQuantityStruct{{TariffComponentIds: make([]uint32, 130), Quantity: 1}}
	if err := wrapseam.Wrap[commtr.Server](srv).Set(context.Background(), commtr.Patch{MeteredQuantity: new(spec.ValueOf(long))}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("130 tariff component ids: %v", err)
	}
	full := []commtr.MeteredQuantityStruct{{TariffComponentIds: make([]uint32, 128), Quantity: 1}}
	if err := wrapseam.Wrap[commtr.Server](srv).Set(context.Background(), commtr.Patch{MeteredQuantity: new(spec.ValueOf(full))}); err != nil {
		t.Fatal(err)
	}
	if q := wrapseam.Wrap[commtr.Server](srv).Get(context.Background()).MeteredQuantity; q == nil || len(*q) != 1 || len((*q)[0].TariffComponentIds) != 128 {
		t.Errorf("MeteredQuantity %+v", q)
	}
	if err := srv.Set(context.Background(), commtr.AttrTariffUnit, uint8(7)); statusOf(err) != contract.StatusConstraintError && !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("TariffUnit 7: %v", err)
	}
}
