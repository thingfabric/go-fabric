// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func typedPtr[T any](v T) *T { return &v }

// TestTypedCommodityPriceServer drives the self-held CommodityPrice server
// through its typed server: Set goes through the setters (PriceChange goes
// out with a new CurrentPrice), a refused price changes nothing, a host
// handler replaces GetDetailedPriceRequest, and the attributes are
// read-only.
func TestTypedCommodityPriceServer(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{Version: versiontest.Profile(), DetailedPrice: true})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
	s := wrapseam.Wrap[cp.Server](srv)
	changes := 0
	defer s.OnChanged(func(context.Context, cp.State, contract.Change) { changes++ })()

	price := cp.CommodityPriceStruct{PeriodStart: 10, PeriodEnd: spec.NullOf[uint32](), Price: typedPtr(int64(25))}
	if err := s.Set(context.Background(), cp.Patch{CurrentPrice: new(spec.ValueOf(price)), TariffUnit: typedPtr(cp.TariffUnitKVAh)}); err != nil {
		t.Fatal(err)
	}
	if got := srv.CurrentPrice(); got == nil || *got.Price != 25 || s.Get(context.Background()).TariffUnit != cp.TariffUnitKVAh || changes == 0 {
		t.Errorf("CurrentPrice %+v, TariffUnit %v, %d changes", got, s.Get(context.Background()).TariffUnit, changes)
	}
	if evs := em.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != cp.EventPriceChange {
		t.Errorf("events %+v", evs)
	}
	// Neither Price nor PriceLevel: refused, the TariffUnit with it.
	if err := s.Set(context.Background(), cp.Patch{CurrentPrice: new(spec.ValueOf(cp.CommodityPriceStruct{PeriodEnd: spec.NullOf[uint32]()})), TariffUnit: typedPtr(cp.TariffUnitKWh)}); err == nil || s.Get(context.Background()).TariffUnit != cp.TariffUnitKVAh {
		t.Errorf("a refused patch: %v, TariffUnit %v", err, s.Get(context.Background()).TariffUnit)
	}

	called := 0
	if err := s.HandleGetDetailedPriceRequest(func(context.Context, cp.GetDetailedPriceRequestRequest) (cp.GetDetailedPriceResponse, error) {
		called++
		return cp.GetDetailedPriceResponse{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedPriceRequest, cp.GetDetailedPriceRequestRequest{}); err != nil || called != 1 {
		t.Errorf("host handler: %v, called %d", err, called)
	}
	srv.SetEndpoint(3) // Record<Event> emits on the endpoint the server is mounted on
	if err := s.RecordPriceChange(context.Background(), cp.PriceChangeEvent{CurrentPrice: spec.NullOf[cp.CommodityPriceStruct]()}); err != nil {
		t.Fatal(err)
	}
	if evs := em.take(); len(evs) != 1 || evs[0].endpoint != 3 {
		t.Errorf("events %+v", evs)
	}
	if err := s.OnWrite(func(context.Context, cp.State, datatype.AttributeID) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

// TestTypedGridConditionsServer: Set of CurrentConditions emits
// CurrentConditionsChanged; a carbon level outside its enum is refused.
func TestTypedGridConditionsServer(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
	s := wrapseam.Wrap[egc.Server](srv)
	c := egc.ElectricalGridConditionsStruct{PeriodStart: 1, PeriodEnd: spec.NullOf[uint32](), GridCarbonLevel: egc.ThreeLevelHigh}
	if err := s.Set(context.Background(), egc.Patch{CurrentConditions: new(spec.ValueOf(c)), LocalGenerationAvailable: typedPtr(spec.ValueOf(true))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.LocalGenerationAvailable == nil || !*st.LocalGenerationAvailable || st.CurrentConditions == nil {
		t.Errorf("state %+v", st)
	}
	if evs := em.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != egc.EventCurrentConditionsChanged {
		t.Errorf("events %+v", evs)
	}
	bad := c
	bad.LocalCarbonLevel = 7
	if err := s.Set(context.Background(), egc.Patch{CurrentConditions: new(spec.ValueOf(bad))}); err == nil {
		t.Error("a carbon level outside the enum was set")
	}
	if err := srv.Handle(0, nil); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("a command the cluster does not have: %v", err)
	}
}
