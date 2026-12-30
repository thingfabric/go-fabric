// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"fmt"

	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
)

// The typed server's optional interfaces: Handle, Emit and SetBeforeWrite
// come from the embedded [specserver.SelfHeld]; SetAttributes is a tariff
// update's.
var (
	_ specserver.AttributeSetter   = (*CommodityTariffServer)(nil)
	_ specserver.CommandRegistrar  = (*CommodityTariffServer)(nil)
	_ specserver.EventEmitting     = (*CommodityTariffServer)(nil)
	_ specserver.BeforeWriteSetter = (*CommodityTariffServer)(nil)
	_ contract.Lifecycle           = (*CommodityTariffServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's tariff, as
// one [CommodityTariffServer.UpdateTariff] of the eleven tariff
// attributes the values carry — validated as a whole, refused as a whole.
// Every one of them null is [CommodityTariffServer.ClearTariff]. The
// current and next day, day entry and tariff components are derived from
// the tariff and the clock ([specserver.ErrNotHeld]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityTariffServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	var t Tariff
	null := 0
	for id, raw := range values {
		v, err := s.CheckSet(id, raw, nil)
		if err != nil {
			return err
		}
		if v == nil {
			null++
		}
		if err := t.set(id, v); err != nil {
			return err
		}
	}
	if len(values) == 0 {
		return nil
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it.
	tx := s.srv.Begin(ctx)
	defer tx.Commit()
	if null == len(values) {
		return s.clearTariff(ctx, tx)
	}
	return s.updateTariff(ctx, tx, t)
}

// set takes one checked tariff attribute value into t: the generated
// types are the Tariff's.
func (t *Tariff) set(id datatype.AttributeID, v any) error {
	switch id {
	case ct.AttrTariffInfo:
		if info, ok := v.(ct.TariffInformationStruct); ok {
			t.TariffInfo = &info
		}
	case ct.AttrTariffUnit:
		if n, ok := v.(uint8); ok {
			u := ct.TariffUnitEnum(n)
			t.TariffUnit = &u
		}
	case ct.AttrStartDate:
		if n, ok := v.(uint32); ok {
			t.StartDate = &n
		}
	case ct.AttrDayEntries:
		t.DayEntries, _ = listOf[ct.DayEntryStruct](v)
	case ct.AttrDayPatterns:
		t.DayPatterns, _ = listOf[ct.DayPatternStruct](v)
	case ct.AttrCalendarPeriods:
		t.CalendarPeriods, _ = listOf[ct.CalendarPeriodStruct](v)
	case ct.AttrIndividualDays:
		t.IndividualDays, _ = listOf[ct.DayStruct](v)
	case ct.AttrTariffComponents:
		t.TariffComponents, _ = listOf[ct.TariffComponentStruct](v)
	case ct.AttrTariffPeriods:
		t.TariffPeriods, _ = listOf[ct.TariffPeriodStruct](v)
	case ct.AttrDefaultRandomizationOffset:
		if n, ok := v.(int16); ok {
			t.DefaultRandomizationOffset = &n
		}
	case ct.AttrDefaultRandomizationType:
		if n, ok := v.(uint8); ok {
			r := ct.DayEntryRandomizationTypeEnum(n)
			t.DefaultRandomizationType = &r
		}
	default:
		return fmt.Errorf("%w: energy: CommodityTariff attribute 0x%04X is derived from the tariff", specserver.ErrNotHeld, id)
	}
	return nil
}

// startSyncLocked arms the time sync ([CommodityTariffConfig.SyncInterval])
// unless it runs or is not configured.
func (s *CommodityTariffServer) startSyncLocked(ctx context.Context) {
	if s.syncEvery <= 0 || s.syncTimer != nil {
		return
	}
	armed := hostcall.Enter(ctx)
	s.syncTimer = s.clock.AfterFunc(s.syncEvery, observe.Contained(logger(), "matter.energy.panic", "tariff_sync", func() { s.syncTick(armed) }))
}

// syncTick is one time sync: [CommodityTariffServer.SyncTime], then the
// next one — unless the server was quiesced meanwhile, which a tick
// already waiting on the lock sees before it stores anything. Every tick
// runs under ctx, the context the sync was armed under, entered
// (hostcall.Enter): the arming call's host values, none of its
// request's.
func (s *CommodityTariffServer) syncTick(ctx context.Context) {
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after mu: see mu
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.syncTimer == nil {
		return
	}
	_ = s.syncTimeLocked(ctx, tx) // chip logs what it returns; there is no caller to answer
	if s.syncTimer != nil {
		s.syncTimer.Reset(s.syncEvery)
	}
}

// MatterClose implements [contract.Lifecycle]: the time sync
// stops. The next tariff update starts it again, and so does the
// [CommodityTariffServer.SetEndpoint] of a reassembly that puts the server
// back.
func (s *CommodityTariffServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.syncTimer != nil {
		s.syncTimer.Stop()
		s.syncTimer = nil
		s.quiesced = true
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: CommodityTariffServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*CommodityTariffServer) MatterStart(context.Context) error { return nil }

// SetEndpoint implements [contract.EndpointReceiver]; the bridge calls it
// at reassembly, for every server of the new topology. A server
// [CommodityTariffServer.MatterClose] stopped comes back here: it runs
// one [CommodityTariffServer.SyncTime] at once — a delayed tariff whose
// StartDate passed while it was out activates, the current day and day
// entry are derived for now — and arms the sync again, as EvseServer
// re-arms its deadline.
func (s *CommodityTariffServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.SelfHeld.SetEndpoint(endpoint) // stamped first, before the sync acts
	ctx := context.Background()      // no request: the bridge's reassembly carries no context
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after mu: see mu
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.quiesced {
		s.quiesced = false
		_ = s.syncTimeLocked(ctx, tx) // as a tick: there is no caller to answer
		s.startSyncLocked(ctx)
	}
}
