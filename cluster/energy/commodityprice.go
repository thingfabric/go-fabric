// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/commodity-price-server/CommodityPriceCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

// This file, gridconditions.go, commoditymetering.go and
// commoditytariff.go add the energy-market clusters the ElectricalEnergyTariff
// (0x0513) and ElectricalMeter (0x0514) device types carry: CommodityPrice
// (0x0095), ElectricalGridConditions (0x00A0), CommodityMetering (0x0B07)
// and CommodityTariff (0x0700). Each is built on a generated cluster
// definition (ADR 0013; cluster/spec/commodityprice, …) and the generated
// server ([specserver.Server]). matter.js's servers add nothing to the generated
// behaviors (packages/node/src/behaviors/commodity-price/
// CommodityPriceServer.ts:14, electrical-grid-conditions/
// ElectricalGridConditionsServer.ts:14, commodity-metering/
// CommodityMeteringServer.ts:14, commodity-tariff/CommodityTariffServer.ts:17);
// the rules here are connectedhomeip's, read at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9, each cited where it is applied.

package energy

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/commodity-price-server/CommodityPriceCluster.cpp: the detail filter and the checks of a price.

// CommodityPrice (0x0095). One chip source carries its rules, cited below
// by file name and line: CommodityPriceCluster.cpp and
// CommodityPriceCluster.h — src/app/clusters/commodity-price-server/.

// The spec constraints chip checks (CommodityPriceCluster.h:43-46).
const (
	commodityPriceMaxForecastEntries         = 56
	commodityPriceMaxDescriptionLength       = 32
	commodityPriceMaxComponentsPerPriceEntry = 10
	commodityPriceMaxCurrencyValue           = 999
)

// CommodityPriceConfig carries the construction parameters: chip's
// CommodityPriceCluster::Config (CommodityPriceCluster.h:58-62).
type CommodityPriceConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features cp.Feature
	// DetailedPrice accepts GetDetailedPriceRequest; DetailedForecast
	// accepts GetDetailedForecastRequest, with FORE only (the
	// OptionalCommandSet, CommodityPriceCluster.h:52-53, :77-84).
	DetailedPrice    bool
	DetailedForecast bool
}

// CommodityPriceServer implements [contract.ClusterServer] for
// CommodityPrice. Reads, the data version and the change notifications are
// the generated server's; the price storage, the detail filter and the
// PriceChange event are chip's.
type CommodityPriceServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (typed.go).
	specserver.SelfHeld

	srv *specserver.Server

	// mu guards the full prices — the attributes are served without
	// their descriptions and components, the detailed requests with them
	// (CommodityPriceCluster.cpp:296, :301, :344, :367). Nothing is told
	// under it, so an observer or an event hook may call the server back:
	// a price is stored under mu through a [specserver.Tx] committed after
	// mu is released, and its PriceChange raised into events, emitted
	// after mu is released in the order raised.
	mu       sync.Mutex
	events   eventQueue
	endpoint datatype.EndpointNumber
	current  *cp.CommodityPriceStruct
	forecast []cp.CommodityPriceStruct
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*CommodityPriceServer)(nil)
	_ contract.ClusterDataVersion      = (*CommodityPriceServer)(nil)
	_ contract.AttributeChangeNotifier = (*CommodityPriceServer)(nil)
	_ contract.EventReceiver           = (*CommodityPriceServer)(nil)
)

// NewCommodityPrice builds a CommodityPrice server. TariffUnit starts kWh,
// Currency and CurrentPrice null and PriceForecast empty, as chip's
// cluster starts (CommodityPriceCluster.h:174-181). PriceChange is
// emitted: chip generates it on every CurrentPrice change
// (CommodityPriceCluster.cpp:434).
func NewCommodityPrice(cfg CommodityPriceConfig) (*CommodityPriceServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.CommodityPriceConfig"); err != nil {
		return nil, err
	}
	opts := specserver.Selection{Features: uint32(cfg.Features), Events: []datatype.EventID{cp.EventPriceChange}}
	if cfg.DetailedPrice {
		opts.Commands = append(opts.Commands, cp.CmdGetDetailedPriceRequest)
	}
	if cfg.DetailedForecast && cfg.Features&cp.FeatureForecasting != 0 {
		opts.Commands = append(opts.Commands, cp.CmdGetDetailedForecastRequest)
	}
	initial := map[datatype.AttributeID]any{
		cp.AttrTariffUnit:   cp.TariffUnitKWh,
		cp.AttrCurrency:     nil,
		cp.AttrCurrentPrice: nil,
	}
	if cfg.Features&cp.FeatureForecasting != 0 {
		initial[cp.AttrPriceForecast] = spec.List[cp.CommodityPriceStruct]{}
	}
	s := &CommodityPriceServer{}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		cp.CmdGetDetailedPriceRequest:    s.getDetailedPrice,
		cp.CmdGetDetailedForecastRequest: s.getDetailedForecast,
	}
	srv, err := specserver.New(cp.Definition(cfg.Version), opts, specserver.Config{Handlers: handlers, Initial: initial})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	return s, nil
}

// filterDetails is FilterDetails (CommodityPriceCluster.cpp:54-70): the
// description and the components only where details asks for them.
func filterDetails(p cp.CommodityPriceStruct, details cp.CommodityPriceDetailBitmap) cp.CommodityPriceStruct {
	if details&cp.CommodityPriceDetailDescription == 0 {
		p.Description = nil
	}
	if details&cp.CommodityPriceDetailComponents == 0 {
		p.Components = nil
	}
	return p
}

// validDetails is IsValidDetails (CommodityPriceCluster.cpp:73-83): no bit
// beyond Description and Components.
func validDetails(details cp.CommodityPriceDetailBitmap) bool {
	return details&^(cp.CommodityPriceDetailDescription|cp.CommodityPriceDetailComponents) == 0
}

// validatePrice is ValidatePrice (CommodityPriceCluster.cpp:91-112).
func validatePrice(p cp.CommodityPriceStruct) error {
	constraint := func(msg string) error {
		return spec.Errorf(contract.StatusConstraintError, "%s", "energy: CommodityPrice: "+msg)
	}
	if !p.PeriodEnd.Null && p.PeriodStart > p.PeriodEnd.Value {
		return constraint("PeriodEnd before PeriodStart")
	}
	if p.Price == nil && p.PriceLevel == nil {
		return constraint("neither Price nor PriceLevel")
	}
	if p.Description != nil && len(*p.Description) > commodityPriceMaxDescriptionLength {
		return constraint("Description too long")
	}
	if p.Components != nil {
		if len(*p.Components) > commodityPriceMaxComponentsPerPriceEntry {
			return constraint("too many Components")
		}
		for _, c := range *p.Components {
			if c.Description != nil && len(*c.Description) > commodityPriceMaxDescriptionLength {
				return constraint("component Description too long")
			}
		}
	}
	return nil
}

// --- device-side setters ------------------------------------------------

// SetTariffUnit records the TariffUnit; a value outside the enum is
// CONSTRAINT_ERROR (CommodityPriceCluster.cpp:381-389).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *CommodityPriceServer) SetTariffUnit(ctx context.Context, unit cp.TariffUnitEnum) error {
	ctx = hostcall.Enter(ctx)
	return s.setTariffUnit(ctx, nil, unit)
}

// setTariffUnit is [CommodityPriceServer.SetTariffUnit] as a part of the
// host set tx collects; nil outside one.
func (s *CommodityPriceServer) setTariffUnit(ctx context.Context, tx *specserver.Tx, unit cp.TariffUnitEnum) error {
	if unit > cp.TariffUnitKVAh {
		return spec.Errorf(contract.StatusConstraintError, "energy: CommodityPrice: TariffUnit outside the enum")
	}
	return s.set(ctx, tx, cp.AttrTariffUnit, unit)
}

// SetCurrency records the Currency; nil is null, a currency above 999
// CONSTRAINT_ERROR (CommodityPriceCluster.cpp:391-408).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *CommodityPriceServer) SetCurrency(ctx context.Context, c *cp.Currency) error {
	ctx = hostcall.Enter(ctx)
	return s.setCurrency(ctx, nil, c)
}

// setCurrency is [CommodityPriceServer.SetCurrency] as a part of the host
// set tx collects; nil outside one.
func (s *CommodityPriceServer) setCurrency(ctx context.Context, tx *specserver.Tx, c *cp.Currency) error {
	if c == nil {
		return s.set(ctx, tx, cp.AttrCurrency, nil)
	}
	if c.Currency > commodityPriceMaxCurrencyValue {
		return spec.Errorf(contract.StatusConstraintError, "energy: CommodityPrice: Currency above 999")
	}
	return s.set(ctx, tx, cp.AttrCurrency, *c)
}

// SetCurrentPrice records the CurrentPrice — nil is null — and emits
// PriceChange carrying it without its description or components
// (CommodityPriceCluster.cpp:410-436, GeneratePriceChangeEvent :457-469).
// A price ValidatePrice refuses leaves the attribute as it was.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *CommodityPriceServer) SetCurrentPrice(ctx context.Context, p *cp.CommodityPriceStruct) error {
	ctx = hostcall.Enter(ctx)
	return s.setCurrentPrice(ctx, nil, p)
}

// setCurrentPrice is [CommodityPriceServer.SetCurrentPrice] as a part of
// the host set tx collects; nil outside one.
func (s *CommodityPriceServer) setCurrentPrice(ctx context.Context, tx *specserver.Tx, p *cp.CommodityPriceStruct) (err error) {
	if p != nil {
		if err := validatePrice(*p); err != nil {
			return err
		}
	}
	// Nothing is told under mu (reentry): the stores go through tx, and
	// the event is raised into events ([eventQueue]). The call's own tx is
	// committed after mu is released and the event emitted after it, an
	// emit error the call's; a caller's tx — the host set SetAttributes
	// collects — is committed by that caller, which emits after it.
	if tx == nil {
		tx = s.srv.Begin(ctx)
		defer func() {
			tx.Commit()
			err = errors.Join(err, s.events.emit(ctx, s.srv))
		}()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var stored any
	var current *cp.CommodityPriceStruct
	event := cp.PriceChangeEvent{CurrentPrice: spec.NullOf[cp.CommodityPriceStruct]()}
	if p != nil {
		full := p.Clone()
		current = &full
		filtered := filterDetails(full, 0)
		stored = filtered
		event.CurrentPrice = spec.ValueOf(filtered)
	}
	// The store first: a value it refuses leaves the price the detail
	// request answers as it was.
	if err := s.set(ctx, tx, cp.AttrCurrentPrice, stored); err != nil {
		return err
	}
	s.current = current
	return s.events.raise(ctx, s.srv, cp.EventPriceChange, event)
}

// SetForecast records the PriceForecast: FORE only, at most 56 entries,
// each one ValidatePrice accepts (CommodityPriceCluster.cpp:439-455,
// PriceStorage::Set :116-137). The attribute carries the entries without
// their descriptions and components (:298-304).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *CommodityPriceServer) SetForecast(ctx context.Context, forecast []cp.CommodityPriceStruct) error {
	ctx = hostcall.Enter(ctx)
	return s.setForecast(ctx, nil, forecast)
}

// setForecast is [CommodityPriceServer.SetForecast] as a part of the host
// set tx collects; nil outside one.
func (s *CommodityPriceServer) setForecast(ctx context.Context, tx *specserver.Tx, forecast []cp.CommodityPriceStruct) error {
	if !s.HasFeature(cp.FeatureForecasting) {
		return errors.New("energy: CommodityPrice: PriceForecast needs the Forecasting feature")
	}
	if len(forecast) > commodityPriceMaxForecastEntries {
		return spec.Errorf(contract.StatusConstraintError, "energy: CommodityPrice: more than 56 forecast entries")
	}
	for _, p := range forecast {
		if err := validatePrice(p); err != nil {
			return err
		}
	}
	// Nothing is told under mu (reentry): the store goes through tx — the
	// caller's, or one of the call's own, committed after mu is released.
	if tx == nil {
		tx = s.srv.Begin(ctx)
		defer tx.Commit()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := make([]cp.CommodityPriceStruct, len(forecast))
	for i, p := range forecast {
		filtered[i] = filterDetails(p, 0)
	}
	if err := s.set(ctx, tx, cp.AttrPriceForecast, filtered); err != nil {
		return err // the forecast the detail request answers stays as it was
	}
	s.forecast = make([]cp.CommodityPriceStruct, len(forecast))
	for i, p := range forecast {
		s.forecast[i] = p.Clone()
	}
	return nil
}

// CurrentPrice returns the full current price; nil while null.
func (s *CommodityPriceServer) CurrentPrice() *cp.CommodityPriceStruct {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil
	}
	p := s.current.Clone()
	return &p
}

// --- commands -------------------------------------------------------------

func priceDetails(name string, fields any) (cp.CommodityPriceDetailBitmap, error) {
	switch r := fields.(type) {
	case cp.GetDetailedPriceRequestRequest:
		return r.Details, nil
	case *cp.GetDetailedPriceRequestRequest:
		if r != nil {
			return r.Details, nil
		}
	case cp.GetDetailedForecastRequestRequest:
		return r.Details, nil
	case *cp.GetDetailedForecastRequestRequest:
		if r != nil {
			return r.Details, nil
		}
	}
	return 0, spec.Errorf(contract.StatusInvalidCommand, "energy: %s fields %T", name, fields)
}

// getDetailedPrice is HandleGetDetailedPriceRequest
// (CommodityPriceCluster.cpp:337-349): Details outside the bitmap is
// INVALID_COMMAND; the answer is CurrentPrice with what Details asks for.
func (s *CommodityPriceServer) getDetailedPrice(_ context.Context, fields any) (any, error) {
	details, err := priceDetails("GetDetailedPriceRequest", fields)
	if err != nil {
		return nil, err
	}
	if !validDetails(details) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: GetDetailedPriceRequest: invalid Details")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	resp := cp.GetDetailedPriceResponse{CurrentPrice: spec.NullOf[cp.CommodityPriceStruct]()}
	if s.current != nil { // GetCurrentPrice
		resp.CurrentPrice = spec.ValueOf(filterDetails(*s.current, details))
	}
	return resp, nil
}

// getDetailedForecast is HandleGetDetailedForecastRequest
// (CommodityPriceCluster.cpp:351-379).
func (s *CommodityPriceServer) getDetailedForecast(_ context.Context, fields any) (any, error) {
	details, err := priceDetails("GetDetailedForecastRequest", fields)
	if err != nil {
		return nil, err
	}
	if !validDetails(details) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: GetDetailedForecastRequest: invalid Details")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]cp.CommodityPriceStruct, len(s.forecast))
	for i, p := range s.forecast {
		out[i] = filterDetails(p, details)
	}
	return cp.GetDetailedForecastResponse{PriceForecast: out}, nil
}

// --- plumbing -------------------------------------------------------------

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (s *CommodityPriceServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *CommodityPriceServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *CommodityPriceServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *CommodityPriceServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *CommodityPriceServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *CommodityPriceServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write: the cluster has no writable attribute.
//
// It names the attributes the generated server's write changed.
func (s *CommodityPriceServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches the two detailed requests.
func (s *CommodityPriceServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields) // a host's handler first ([specserver.SelfHeld.Handle])
}

// set stores v for attrID as the host's, as a part of the host set tx
// collects; nil outside one.
func (s *CommodityPriceServer) set(ctx context.Context, tx *specserver.Tx, attrID datatype.AttributeID, v any) error {
	return setIn(ctx, s.srv, tx, contract.OriginHostSet, wireValues(map[datatype.AttributeID]any{attrID: v}))
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] CommodityPriceServer wraps, whose lifecycle a type assertion on CommodityPriceServer
// would not otherwise find.
func (s *CommodityPriceServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] CommodityPriceServer wraps, so its quieter attributes' timers end
// with the server.
func (s *CommodityPriceServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
