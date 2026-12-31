// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/commodity-tariff-server/CommodityTariffAttrsDataMgmt.cpp (connectedhomeip) — pin lifts are followed function by function.

// Structure: parallel to src/app/clusters/commodity-tariff-server/commodity-tariff-server.cpp (connectedhomeip) — pin lifts are followed function by function.

package energy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/commodity-tariff-server/commodity-tariff-server.cpp: the update, the activation, the derived attributes and the commands;
//   - src/app/clusters/commodity-tariff-server/CommodityTariffAttrsDataMgmt.cpp: the validation;
//   - src/app/clusters/commodity-tariff-server/CommodityTariffAttrsDataMgmt.h: the update states;
//   - src/app/clusters/commodity-tariff-server/CommodityTariffConsts.h: the limits.

// CommodityTariff (0x0700). Four chip sources have its rules, all below
// src/app/clusters/commodity-tariff-server/:
//
//   - commodity-tariff-server.cpp: the update's cross validation and commit
//     (Delegate::TariffDataUpdate and its helpers), the delayed activation,
//     the derived Current*/Next* attributes and the two commands.
//   - CommodityTariffAttrsDataMgmt.cpp: the per-attribute validation of a
//     new value (ValidateNewValue, ValidateListEntry).
//   - CommodityTariffAttrsDataMgmt.h: the update state each attribute's
//     storage goes through (assigned, validated, committed).
//   - CommodityTariffConsts.h: the limits.
//
// The C++ storage scaffolding (double-buffered values, the deep copies,
// the containers) has no counterpart: a [Tariff] is a Go value, copied on the
// way in.

// The limits (CommodityTariffConsts.h:24-46).
const (
	tariffMaxString                 = 128 // kDefaultStringValuesMaxBufLength
	tariffMaxListLength             = 672 // kDefaultListAttrMaxLength
	tariffMaxCurrencyValue          = 999
	tariffMaxDayPatterns            = 28
	tariffMaxIndividualDays         = 50
	tariffMaxCalendarPatternIDs     = 7
	tariffMaxDayEntryIDs            = 96
	tariffMaxPeriodItemIDs          = 20
	tariffDayEntryDurationLimit     = 1500
	tariffFullWeekMask              = 0x7f
	tariffSecondsPerDay             = 86400
	tariffDefaultStringValuesMaxBuf = tariffMaxString
)

// The ways a tariff update fails, after the CHIP_ERRORs chip's validation
// returns.
var (
	// ErrTariffInvalid is CHIP_ERROR_INVALID_ARGUMENT: a value a rule
	// refuses.
	ErrTariffInvalid = errors.New("energy: CommodityTariff: invalid tariff value")
	// ErrTariffListLength is CHIP_ERROR_INVALID_LIST_LENGTH: an empty
	// list, or one longer than its limit.
	ErrTariffListLength = errors.New("energy: CommodityTariff: invalid list length")
	// ErrTariffDuplicateID is CHIP_ERROR_DUPLICATE_KEY_ID.
	ErrTariffDuplicateID = errors.New("energy: CommodityTariff: duplicate id")
	// ErrTariffUnknownID is CHIP_ERROR_KEY_NOT_FOUND: a reference to an id
	// the tariff does not carry.
	ErrTariffUnknownID = errors.New("energy: CommodityTariff: reference to an unknown id")
	// ErrTariffNoDays is CHIP_ERROR_INVALID_DATA_LIST: an update with
	// neither IndividualDays nor CalendarPeriods.
	ErrTariffNoDays = errors.New("energy: CommodityTariff: neither IndividualDays nor CalendarPeriods")
	// ErrTariffMissing is a cross-validated attribute the update does not
	// carry (commodity-tariff-server.cpp:143-146).
	ErrTariffMissing = errors.New("energy: CommodityTariff: TariffInfo, DayEntries, TariffComponents and TariffPeriods are required")
	// ErrTariffUpdatePending is CHIP_ERROR_INCORRECT_STATE: a new value while
	// a delayed update waits for its StartDate
	// (CommodityTariffAttrsDataMgmt.h:563-566,
	// CommodityTariffAttrsDataMgmt.h:612-615).
	ErrTariffUpdatePending = errors.New("energy: CommodityTariff: a delayed update is pending")
	// ErrNoTime: the node has no time, the update and the sync need one
	// (commodity-tariff-server.cpp:928-934 at 043d5633, CHIP_ERROR_INVALID_TIME).
	ErrNoTime = errors.New("energy: CommodityTariff: no valid time")
)

// Tariff is the tariff data a host hands to
// [CommodityTariffServer.UpdateTariff]: the eleven attributes chip's delegate
// manages (commodity-tariff-server.cpp:1243-1273). A nil field is not part of
// the update — the attribute keeps its value, as a chip data-management
// object with no new value attached does
// (CommodityTariffAttrsDataMgmt.h:770-776, :811-818); a non-nil empty list is
// refused, as chip's CreateNewListValue refuses a list of size 0 (:555-588).
type Tariff struct {
	TariffUnit                 *ct.TariffUnitEnum
	StartDate                  *uint32
	DefaultRandomizationOffset *int16
	DefaultRandomizationType   *ct.DayEntryRandomizationTypeEnum
	TariffInfo                 *ct.TariffInformationStruct
	DayEntries                 []ct.DayEntryStruct
	DayPatterns                []ct.DayPatternStruct
	TariffComponents           []ct.TariffComponentStruct
	TariffPeriods              []ct.TariffPeriodStruct
	IndividualDays             []ct.DayStruct
	CalendarPeriods            []ct.CalendarPeriodStruct
}

// tariffAttrs is the attribute of each Tariff field, in chip's
// CommodityTariffAttrTypeEnum order (commodity-tariff-server.h:103-116).
var tariffAttrs = [...]datatype.AttributeID{
	ct.AttrTariffUnit, ct.AttrStartDate, ct.AttrDefaultRandomizationOffset, ct.AttrDefaultRandomizationType,
	ct.AttrTariffInfo, ct.AttrDayEntries, ct.AttrDayPatterns, ct.AttrTariffComponents, ct.AttrTariffPeriods,
	ct.AttrIndividualDays, ct.AttrCalendarPeriods,
}

// values is the update as the attributes' values in the generated server's
// stored form (an enum as its uint8), one for each field that is not nil,
// each a copy of its own.
func (t *Tariff) values() map[datatype.AttributeID]any {
	v := map[datatype.AttributeID]any{}
	if t.TariffUnit != nil {
		v[ct.AttrTariffUnit] = uint8(*t.TariffUnit)
	}
	if t.StartDate != nil {
		v[ct.AttrStartDate] = *t.StartDate
	}
	if t.DefaultRandomizationOffset != nil {
		v[ct.AttrDefaultRandomizationOffset] = *t.DefaultRandomizationOffset
	}
	if t.DefaultRandomizationType != nil {
		v[ct.AttrDefaultRandomizationType] = uint8(*t.DefaultRandomizationType)
	}
	if t.TariffInfo != nil {
		v[ct.AttrTariffInfo] = t.TariffInfo.Clone()
	}
	if t.DayEntries != nil {
		v[ct.AttrDayEntries] = deepcopy.Each(t.DayEntries)
	}
	if t.DayPatterns != nil {
		v[ct.AttrDayPatterns] = deepcopy.Each(t.DayPatterns)
	}
	if t.TariffComponents != nil {
		v[ct.AttrTariffComponents] = deepcopy.Each(t.TariffComponents)
	}
	if t.TariffPeriods != nil {
		v[ct.AttrTariffPeriods] = deepcopy.Each(t.TariffPeriods)
	}
	if t.IndividualDays != nil {
		v[ct.AttrIndividualDays] = deepcopy.Each(t.IndividualDays)
	}
	if t.CalendarPeriods != nil {
		v[ct.AttrCalendarPeriods] = deepcopy.Each(t.CalendarPeriods)
	}
	return v
}

// delayedTariff is a validated update that waits for its StartDate
// (DelayedTariffUpdateIsActive, commodity-tariff-server.cpp:64-68).
type delayedTariff struct {
	start  uint32
	values map[datatype.AttributeID]any
}

// CommodityTariffConfig carries the construction parameters.
type CommodityTariffConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features ct.Feature
	// Clock is the clock the tariff's current day and day entry are read
	// from, and the time sync runs on. Nil is [clock.System]. Inside a
	// node the node's Matter time is read instead, unless ClockDeclared.
	Clock clock.Clock
	// ClockDeclared states that Clock is the server's declared time
	// source (the device's TimeSource): its time is the server's time
	// inside a node too, ahead of the node's Matter time, as the
	// energy-gateway app's TestTimeManager is the time the tariff reads
	// (commodity-tariff/src/CommodityTariffEventTriggers.cpp:42-195 at
	// 043d5633). The node's time stays untouched; false reads the node's
	// time once attached (issue 445).
	ClockDeclared bool
	// SyncInterval is the time sync's period: every interval the server
	// runs [CommodityTariffServer.SyncTime] itself — chip's energy-gateway
	// app polls every 30 s (CommodityTariffInstance.h:27
	// kTimerPollIntervalInSec) — from construction until MatterClose,
	// and again from the next tariff update. Zero leaves SyncTime to the
	// host.
	SyncInterval time.Duration
}

// CommodityTariffServer implements [contract.ClusterServer] for
// CommodityTariff. Reads, the data version and the change notifications
// are the generated server's; the update validation, the derived
// attributes and the two commands are chip's.
type CommodityTariffServer struct {
	*specserver.Elements
	// nodeTime is the node's Matter time the server's epoch-s times
	// are read from (mattertime.go).
	nodeTime
	specserver.SelfHeld

	srv       *specserver.Server
	now       func() time.Time
	clock     clock.Clock
	syncEvery time.Duration
	// declared is CommodityTariffConfig.ClockDeclared: clock is read
	// ahead of the node's Matter time.
	declared bool

	// mu guards active, pending, syncTimer and quiesced.
	// Nothing is told under it, so an observer may call the server back
	// (specserver.AroundStore's rule, server.go): every store under mu
	// goes through a [specserver.Tx] committed once mu is released.
	mu        sync.Mutex
	syncTimer clock.Timer
	// quiesced is set by a MatterClose that stopped the sync;
	// SetEndpoint starts it again.
	quiesced bool
	// active is a tariff the current attributes are derived from —
	// mServerTariffAttrsCtx.mTariffProvider != nullptr
	// (commodity-tariff-server.cpp:896-904).
	active bool
	// pending is the update that waits; nil without one.
	pending *delayedTariff
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*CommodityTariffServer)(nil)
	_ contract.ClusterDataVersion      = (*CommodityTariffServer)(nil)
	_ contract.AttributeChangeNotifier = (*CommodityTariffServer)(nil)
)

// NewCommodityTariff builds a CommodityTariff server. Every attribute starts
// null: chip's delegate holds no tariff until the first update (the
// data-management objects start without a value,
// CommodityTariffAttrsDataMgmt.h:538, and the current attributes are reset,
// commodity-tariff-server.cpp:575-586).
func NewCommodityTariff(cfg CommodityTariffConfig) (*CommodityTariffServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.CommodityTariffConfig"); err != nil {
		return nil, err
	}
	initial := map[datatype.AttributeID]any{}
	for _, id := range tariffAttrs {
		initial[id] = nil
	}
	for _, id := range []datatype.AttributeID{
		ct.AttrCurrentDay, ct.AttrNextDay, ct.AttrCurrentDayEntry, ct.AttrCurrentDayEntryDate,
		ct.AttrNextDayEntry, ct.AttrNextDayEntryDate, ct.AttrCurrentTariffComponents, ct.AttrNextTariffComponents,
	} {
		initial[id] = nil
	}
	if cfg.Features&ct.FeatureRandomization == 0 {
		delete(initial, ct.AttrDefaultRandomizationOffset)
		delete(initial, ct.AttrDefaultRandomizationType)
	}
	clk := clock.Or(cfg.Clock)
	s := &CommodityTariffServer{now: clk.Now, clock: clk, syncEvery: cfg.SyncInterval, declared: cfg.ClockDeclared}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		ct.CmdGetTariffComponent: s.getTariffComponent,
		ct.CmdGetDayEntry:        s.getDayEntry,
	}
	srv, err := specserver.New(ct.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)},
		specserver.Config{Handlers: handlers, Initial: initial})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	s.mu.Lock()
	s.startSyncLocked(context.Background()) // no request: the constructor arms the time sync
	s.mu.Unlock()
	return s, nil
}

// nowEpoch is the server's time in epoch-s: its declared clock's
// (CommodityTariffConfig.ClockDeclared) wherever it runs; otherwise the
// node's Matter time (nodeTime), its own clock's outside a node.
func (s *CommodityTariffServer) nowEpoch() (uint32, bool) {
	if s.declared {
		return clock.MatterTimeOf(s.clock)()
	}
	return s.epochS(s.clock)
}

// value reads a stored attribute.
func (s *CommodityTariffServer) value(attrID datatype.AttributeID) any {
	v, _ := s.srv.Value(attrID)
	return v
}

// --- the update -------------------------------------------------------------

// tariffUpdateCtx is chip's TariffUpdateCtx (commodity-tariff-server.h):
// what one attribute's validation leaves for the next and for the cross
// validation.
type tariffUpdateCtx struct {
	features    ct.Feature
	blockMode   ct.BlockModeEnum
	tariffStart *uint32
	updateTS    uint32

	dayEntryRefsFromDays    map[uint32]bool
	dayEntryRefsFromPeriods map[uint32]bool
	componentRefsByPeriods  map[uint32]bool
	patternRefsFromCalendar map[uint32]bool
	// componentFeatures maps each component id to the features its
	// fields use (TariffComponentKeyIDsFeatureMap).
	componentFeatures map[uint32]ct.Feature
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTariffInvalid, fmt.Sprintf(format, args...))
}

// addIDs is HasDuplicateIDs (CommodityTariffAttrsDataMgmt.cpp:77-89): every
// id joins seen; one already there is a duplicate.
func addIDs(ids []uint32, seen map[uint32]bool, what string) error {
	for _, id := range ids {
		if seen[id] {
			return fmt.Errorf("%w: %s %d", ErrTariffDuplicateID, what, id)
		}
		seen[id] = true
	}
	return nil
}

// UpdateTariff is Delegate::TariffDataUpdate
// (commodity-tariff-server.cpp:43-71) at the server's clock: every attribute
// the update carries is validated in chip's order (TariffDataUpd_Init,
// :73-82), then the update as a whole (TariffDataUpd_CrossValidator,
// :138-288). A refused update changes nothing and returns why. An accepted
// one whose StartDate lies ahead waits for it
// ([CommodityTariffServer.SyncTime] activates it, TryToActivateDelayedTariff,
// :316-328); any other is committed now (TariffDataUpd_Finish, :290-314): the
// changed attributes are reported and the current day, day entry and tariff
// components derived again (Instance::TariffDataUpdatedCb, :588-610).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityTariffServer) UpdateTariff(ctx context.Context, t Tariff) error {
	return s.updateTariff(hostcall.Enter(ctx), nil, t)
}

// updateTariff is [CommodityTariffServer.UpdateTariff] as a part of the
// host set tx collects; nil outside one.
func (s *CommodityTariffServer) updateTariff(ctx context.Context, tx *specserver.Tx, t Tariff) error {
	if tx == nil { // one of the call's own, told once mu is released (see mu)
		tx = s.srv.Begin(ctx)
		defer tx.Commit()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startSyncLocked(ctx)
	if s.pending != nil {
		return ErrTariffUpdatePending
	}
	now, ok := s.nowEpoch()
	if !ok {
		return ErrNoTime
	}
	uctx := &tariffUpdateCtx{
		features: ct.Feature(s.FeatureMap()), blockMode: ct.BlockModeNoBlock,
		tariffStart: t.StartDate, updateTS: now,
		dayEntryRefsFromDays: map[uint32]bool{}, dayEntryRefsFromPeriods: map[uint32]bool{},
		componentRefsByPeriods: map[uint32]bool{}, patternRefsFromCalendar: map[uint32]bool{},
		componentFeatures: map[uint32]ct.Feature{},
	}
	if err := validateTariff(&t, uctx); err != nil {
		return err
	}
	if err := crossValidateTariff(&t, uctx); err != nil {
		return err
	}
	if t.StartDate != nil && *t.StartDate > now {
		s.pending = &delayedTariff{start: *t.StartDate, values: t.values()}
		return nil
	}
	return s.finishLocked(ctx, tx, t.values())
}

// finishLocked is TariffDataUpd_Finish(true)
// (commodity-tariff-server.cpp:290-314): every carried attribute whose value
// changed is committed and reported, and a change runs TariffDataUpdatedCb.
func (s *CommodityTariffServer) finishLocked(ctx context.Context, tx *specserver.Tx, values map[datatype.AttributeID]any) error {
	changed := wireValues(values)
	maps.DeleteFunc(changed, func(id datatype.AttributeID, v any) bool {
		return !s.Serves(id) || reflect.DeepEqual(s.value(id), v) // UpdateFinish's HasChanged
	})
	if len(changed) == 0 {
		return nil
	}
	if err := s.setAll(ctx, tx, changed); err != nil {
		return err
	}
	return s.dataUpdatedLocked(ctx, tx, false)
}

// dataUpdatedLocked is Instance::TariffDataUpdatedCb
// (commodity-tariff-server.cpp:588-610) after the attributes are reported:
// the derived attributes are reset (DeinitCurrentAttrs, :1093-1097); unless
// the update erased the tariff and while TariffUnit, StartDate, TariffInfo,
// DayEntries, TariffPeriods and TariffComponents all carry a value, they are
// derived again (InitCurrentAttrs, :906-914, whose failure chip only logs).
func (s *CommodityTariffServer) dataUpdatedLocked(ctx context.Context, tx *specserver.Tx, erased bool) error {
	s.active = false
	if err := s.setAll(ctx, tx, map[datatype.AttributeID]any{ // ResetCurrentAttributes
		ct.AttrCurrentDay: nil, ct.AttrNextDay: nil, ct.AttrCurrentDayEntry: nil, ct.AttrNextDayEntry: nil,
		ct.AttrCurrentDayEntryDate: nil, ct.AttrNextDayEntryDate: nil,
		ct.AttrCurrentTariffComponents: nil, ct.AttrNextTariffComponents: nil,
	}); err != nil {
		return err
	}
	for _, id := range []datatype.AttributeID{ct.AttrTariffUnit, ct.AttrStartDate, ct.AttrTariffInfo, ct.AttrDayEntries, ct.AttrTariffPeriods, ct.AttrTariffComponents} {
		if s.value(id) == nil {
			return nil
		}
	}
	if erased {
		return nil
	}
	s.active = true
	if now, ok := s.nowEpoch(); ok { // UpdateCurrentAttrs fails without a time
		_ = s.updateCurrentLocked(ctx, tx, now) // InitCurrentAttrs logs a failure
	}
	return nil
}

// ClearTariff is Delegate::CleanupTariffData
// (commodity-tariff-server.cpp:330-357): every tariff attribute becomes null,
// the changed ones are reported, and the derived attributes are reset. A
// pending delayed update is dropped with it.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityTariffServer) ClearTariff(ctx context.Context) error {
	return s.clearTariff(hostcall.Enter(ctx), nil)
}

// clearTariff is [CommodityTariffServer.ClearTariff] as a part of the host
// set tx collects; nil outside one.
func (s *CommodityTariffServer) clearTariff(ctx context.Context, tx *specserver.Tx) error {
	if tx == nil { // one of the call's own, told once mu is released (see mu)
		tx = s.srv.Begin(ctx)
		defer tx.Commit()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
	changed := map[datatype.AttributeID]any{}
	for _, id := range tariffAttrs {
		if s.Serves(id) && s.value(id) != nil {
			changed[id] = nil
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := s.setAll(ctx, tx, changed); err != nil {
		return err
	}
	return s.dataUpdatedLocked(ctx, tx, true)
}

// SyncTime is the app's poll (CommodityTariffInstance::TariffTimeUpdCb,
// examples/energy-gateway-app/commodity-tariff/src/CommodityTariffInstance.cpp:66-77,
// every kTimerPollIntervalInSec = 30 s, CommodityTariffInstance.h:27): a
// delayed update whose StartDate has come is committed
// (TryToActivateDelayedTariff, commodity-tariff-server.cpp:316-328), then the
// current day, day entry and tariff components are derived again at the
// server's clock (TariffTimeAttrsSync, :916-923). It returns what chip logs;
// no tariff is not an error.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *CommodityTariffServer) SyncTime(ctx context.Context) error {
	ctx = hostcall.Enter(ctx)
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after mu: see mu
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncTimeLocked(ctx, tx)
}

// syncTimeLocked is [CommodityTariffServer.SyncTime] under ctx, its stores
// a part of tx; the caller holds mu and commits tx once it released mu.
func (s *CommodityTariffServer) syncTimeLocked(ctx context.Context, tx *specserver.Tx) error {
	now, ok := s.nowEpoch()
	if !ok { // UpdateCurrentAttrs
		return ErrNoTime
	}
	if due := s.pending; due != nil && now >= due.start {
		s.pending = nil
		if err := s.finishLocked(ctx, tx, due.values); err != nil {
			return err
		}
	}
	if !s.active { // chip ignores UpdateCurrentAttrs's NOT_FOUND
		return nil
	}
	return s.updateCurrentLocked(ctx, tx, now)
}

// validateTariff is the per-attribute ValidateNewValue in chip's order
// (CommodityTariffAttrsDataMgmt.cpp:611-1012), each for a field the update
// carries.
func validateTariff(t *Tariff, ctx *tariffUpdateCtx) error { //nolint:gocyclo,cyclop,funlen // one rule after the other, as chip states them
	if (t.DayEntries != nil && len(t.DayEntries) == 0) || (t.DayPatterns != nil && len(t.DayPatterns) == 0) ||
		(t.TariffComponents != nil && len(t.TariffComponents) == 0) || (t.TariffPeriods != nil && len(t.TariffPeriods) == 0) ||
		(t.IndividualDays != nil && len(t.IndividualDays) == 0) || (t.CalendarPeriods != nil && len(t.CalendarPeriods) == 0) {
		return fmt.Errorf("%w: an empty list", ErrTariffListLength) // CreateNewListValue
	}
	if t.TariffUnit != nil && *t.TariffUnit > ct.TariffUnitKVAh {
		return invalid("TariffUnit %d", *t.TariffUnit)
	}
	if t.StartDate != nil && *t.StartDate != 0 && ctx.updateTS > *t.StartDate {
		return invalid("StartDate %d before the update at %d", *t.StartDate, ctx.updateTS)
	}
	if t.DefaultRandomizationType != nil && *t.DefaultRandomizationType > ct.DayEntryRandomizationTypeRandomNegative {
		return invalid("DefaultRandomizationType %d", *t.DefaultRandomizationType)
	}
	if t.TariffInfo != nil {
		if err := validateTariffInfo(t.TariffInfo, ctx); err != nil {
			return err
		}
	}
	if t.DayEntries != nil {
		if err := validateDayEntries(t.DayEntries, ctx); err != nil {
			return err
		}
	}
	if t.DayPatterns != nil {
		if err := validateDayPatterns(t.DayPatterns, ctx); err != nil {
			return err
		}
	}
	if t.TariffComponents != nil {
		if len(t.TariffComponents) > tariffMaxListLength {
			return fmt.Errorf("%w: TariffComponents", ErrTariffListLength)
		}
		for _, c := range t.TariffComponents {
			if err := validateTariffComponent(c, ctx); err != nil {
				return err
			}
		}
	}
	if t.TariffPeriods != nil {
		if len(t.TariffPeriods) > tariffMaxListLength {
			return fmt.Errorf("%w: TariffPeriods", ErrTariffListLength)
		}
		for _, p := range t.TariffPeriods {
			if err := validateTariffPeriod(p, ctx); err != nil {
				return err
			}
		}
	}
	if t.IndividualDays != nil {
		if err := validateIndividualDays(t.IndividualDays, ctx); err != nil {
			return err
		}
	}
	if t.CalendarPeriods != nil {
		if err := validateCalendarPeriods(t.CalendarPeriods, ctx); err != nil {
			return err
		}
	}
	return nil
}

// validateTariffInfo is CommodityTariffAttrsDataMgmt.cpp:659-711: the label
// and the provider name at most 128 characters; a non-null BlockMode in the
// enum, and the mode the components' thresholds are held to (NoBlock when
// null); with PRICE the Currency present and, when not null, below 999;
// without PRICE no Currency.
func validateTariffInfo(info *ct.TariffInformationStruct, ctx *tariffUpdateCtx) error {
	if !info.TariffLabel.Null && len(info.TariffLabel.Value) > tariffMaxString {
		return invalid("TariffLabel too long")
	}
	if !info.ProviderName.Null && len(info.ProviderName.Value) > tariffMaxString {
		return invalid("ProviderName too long")
	}
	ctx.blockMode = ct.BlockModeNoBlock
	if !info.BlockMode.Null {
		if info.BlockMode.Value > ct.BlockModeIndividual {
			return invalid("BlockMode %d", info.BlockMode.Value)
		}
		ctx.blockMode = info.BlockMode.Value
	}
	if ctx.features&ct.FeaturePricing != 0 {
		if info.Currency == nil {
			return invalid("Currency missing with PRICE")
		}
		if !info.Currency.Null && info.Currency.Value.Currency >= tariffMaxCurrencyValue {
			return invalid("Currency %d", info.Currency.Value.Currency)
		}
	} else if info.Currency != nil {
		return invalid("Currency without PRICE")
	}
	return nil
}

// validateDayEntries is CommodityTariffAttrsDataMgmt.cpp:714-754 with
// ValidateListEntry for a DayEntryStruct (:421-444): 1 to 672 entries, ids
// unique, StartTime below 1500; with RNDM both randomization fields present
// and the type in the enum.
func validateDayEntries(entries []ct.DayEntryStruct, ctx *tariffUpdateCtx) error {
	if len(entries) > tariffMaxListLength {
		return fmt.Errorf("%w: DayEntries", ErrTariffListLength)
	}
	seen := map[uint32]bool{}
	for _, e := range entries {
		if seen[e.DayEntryId] {
			return fmt.Errorf("%w: DayEntryID %d", ErrTariffDuplicateID, e.DayEntryId)
		}
		seen[e.DayEntryId] = true
		if e.StartTime >= tariffDayEntryDurationLimit {
			return invalid("DayEntry %d StartTime %d", e.DayEntryId, e.StartTime)
		}
		if ctx.features&ct.FeatureRandomization != 0 {
			if e.RandomizationOffset == nil || e.RandomizationType == nil {
				return invalid("DayEntry %d without its randomization", e.DayEntryId)
			}
			if *e.RandomizationType > ct.DayEntryRandomizationTypeRandomNegative {
				return invalid("DayEntry %d RandomizationType %d", e.DayEntryId, *e.RandomizationType)
			}
		}
	}
	return nil
}

// validateDayPatterns is CommodityTariffAttrsDataMgmt.cpp:757-807 with
// ValidateListEntry for a DayPatternStruct (:403-419): 1 to 28 patterns, ids
// unique, 1 to 96 DayEntryIDs each, no day entry in two patterns (the ids
// join the update's day references), and the days of week either none at all
// (a single rotating day) or the full week.
func validateDayPatterns(patterns []ct.DayPatternStruct, ctx *tariffUpdateCtx) error {
	if len(patterns) > tariffMaxDayPatterns {
		return fmt.Errorf("%w: DayPatterns", ErrTariffListLength)
	}
	seen := map[uint32]bool{}
	var mask ct.DayPatternDayOfWeekBitmap
	for _, p := range patterns {
		if seen[p.DayPatternId] {
			return fmt.Errorf("%w: DayPatternID %d", ErrTariffDuplicateID, p.DayPatternId)
		}
		seen[p.DayPatternId] = true
		mask |= p.DaysOfWeek
		if len(p.DayEntryIds) == 0 || len(p.DayEntryIds) > tariffMaxDayEntryIDs {
			return invalid("DayPattern %d with %d DayEntryIDs", p.DayPatternId, len(p.DayEntryIds))
		}
		if err := addIDs(p.DayEntryIds, ctx.dayEntryRefsFromDays, "DayEntryID in DayPatterns"); err != nil {
			return err
		}
	}
	if mask != 0 && mask != tariffFullWeekMask {
		return invalid("DayPatterns cover days of week 0x%02X", uint8(mask))
	}
	return nil
}

// validateTariffComponent is ValidateListEntry for a TariffComponentStruct
// (CommodityTariffAttrsDataMgmt.cpp:447-557): an id above 0; a Threshold
// exactly when BlockMode is not NoBlock; a Label of at most 128; each feature
// field only with its feature, its enum in range and its amounts positive;
// the id unique, recorded with the features its fields use.
func validateTariffComponent(c ct.TariffComponentStruct, ctx *tariffUpdateCtx) error { //nolint:gocyclo,cyclop // one rule per field, as chip states them
	if c.TariffComponentId == 0 {
		return invalid("TariffComponentID 0")
	}
	if (ctx.blockMode == ct.BlockModeNoBlock) == !c.Threshold.Null {
		return invalid("TariffComponent %d Threshold against BlockMode %d", c.TariffComponentId, ctx.blockMode)
	}
	if c.Label != nil && !c.Label.Null && len(c.Label.Value) > tariffMaxString {
		return invalid("TariffComponent %d Label too long", c.TariffComponentId)
	}
	var features ct.Feature
	need := func(f ct.Feature, field string) error {
		if ctx.features&f == 0 {
			return invalid("TariffComponent %d %s without its feature", c.TariffComponentId, field)
		}
		features |= f
		return nil
	}
	if c.Price != nil && !c.Price.Null {
		if err := need(ct.FeaturePricing, "Price"); err != nil {
			return err
		}
		if c.Price.Value.PriceType > ct.TariffPriceTypeIncentiveSignal {
			return invalid("TariffComponent %d PriceType %d", c.TariffComponentId, c.Price.Value.PriceType)
		}
	}
	if c.FriendlyCredit != nil {
		if err := need(ct.FeatureFriendlyCredit, "FriendlyCredit"); err != nil {
			return err
		}
	}
	if c.AuxiliaryLoad != nil {
		if err := need(ct.FeatureAuxiliaryLoad, "AuxiliaryLoad"); err != nil {
			return err
		}
		if c.AuxiliaryLoad.RequiredState > ct.AuxiliaryLoadSettingNone {
			return invalid("TariffComponent %d RequiredState %d", c.TariffComponentId, c.AuxiliaryLoad.RequiredState)
		}
	}
	if c.PeakPeriod != nil {
		if err := need(ct.FeaturePeakPeriod, "PeakPeriod"); err != nil {
			return err
		}
		if c.PeakPeriod.Severity > ct.PeakPeriodSeverityHigh || c.PeakPeriod.PeakPeriod == 0 {
			return invalid("TariffComponent %d PeakPeriod", c.TariffComponentId)
		}
	}
	if pt := c.PowerThreshold; pt != nil {
		if err := need(ct.FeaturePowerThreshold, "PowerThreshold"); err != nil {
			return err
		}
		if (!pt.PowerThresholdSource.Null && pt.PowerThresholdSource.Value > ct.PowerThresholdSourceEquipment) ||
			(pt.PowerThreshold != nil && *pt.PowerThreshold <= 0) ||
			(pt.ApparentPowerThreshold != nil && *pt.ApparentPowerThreshold <= 0) {
			return invalid("TariffComponent %d PowerThreshold", c.TariffComponentId)
		}
	}
	if _, dup := ctx.componentFeatures[c.TariffComponentId]; dup {
		return fmt.Errorf("%w: TariffComponentID %d", ErrTariffDuplicateID, c.TariffComponentId)
	}
	ctx.componentFeatures[c.TariffComponentId] = features
	return nil
}

// validateTariffPeriod is ValidateListEntry for a TariffPeriodStruct
// (CommodityTariffAttrsDataMgmt.cpp:559-599): a non-null Label of 1 to 128
// characters; 1 to 20 DayEntryIDs, none in another period; 1 to 20
// TariffComponentIDs, unique within the period.
func validateTariffPeriod(p ct.TariffPeriodStruct, ctx *tariffUpdateCtx) error {
	if !p.Label.Null && (len(p.Label.Value) > tariffMaxString || p.Label.Value == "") {
		return invalid("TariffPeriod Label %q", p.Label.Value)
	}
	if len(p.DayEntryIds) == 0 || len(p.DayEntryIds) > tariffMaxPeriodItemIDs {
		return invalid("TariffPeriod with %d DayEntryIDs", len(p.DayEntryIds))
	}
	if len(p.TariffComponentIds) == 0 || len(p.TariffComponentIds) > tariffMaxPeriodItemIDs {
		return invalid("TariffPeriod with %d TariffComponentIDs", len(p.TariffComponentIds))
	}
	if err := addIDs(p.DayEntryIds, ctx.dayEntryRefsFromPeriods, "DayEntryID in TariffPeriods"); err != nil {
		return err
	}
	if err := addIDs(p.TariffComponentIds, map[uint32]bool{}, "TariffComponentID in a TariffPeriod"); err != nil {
		return err
	}
	for _, id := range p.TariffComponentIds {
		ctx.componentRefsByPeriods[id] = true
	}
	return nil
}

// validateIndividualDays is CommodityTariffAttrsDataMgmt.cpp:874-926: 1 to 50
// days, dates strictly increasing (and so above 0), DayType in the enum, 1 to
// 96 DayEntryIDs each, none already referenced by a day pattern or another
// day.
func validateIndividualDays(days []ct.DayStruct, ctx *tariffUpdateCtx) error {
	if len(days) > tariffMaxIndividualDays {
		return fmt.Errorf("%w: IndividualDays", ErrTariffListLength)
	}
	var previous uint32
	for _, d := range days {
		if d.Date <= previous {
			return invalid("IndividualDays date %d not after %d", d.Date, previous)
		}
		if d.DayType > ct.DayTypeEvent {
			return invalid("IndividualDays DayType %d", d.DayType)
		}
		if len(d.DayEntryIds) == 0 || len(d.DayEntryIds) > tariffMaxDayEntryIDs {
			return invalid("IndividualDays day with %d DayEntryIDs", len(d.DayEntryIds))
		}
		if err := addIDs(d.DayEntryIds, ctx.dayEntryRefsFromDays, "DayEntryID in IndividualDays"); err != nil {
			return err
		}
		previous = d.Date
	}
	return nil
}

// validateCalendarPeriods is CommodityTariffAttrsDataMgmt.cpp:929-1013: the
// update carries a StartDate; 1 to 7 DayPatternIDs per period, none in
// another period; the first period's StartDate unset (null or 0) exactly when
// the tariff's StartDate is 0; every later one set and after the one before.
func validateCalendarPeriods(periods []ct.CalendarPeriodStruct, ctx *tariffUpdateCtx) error {
	if ctx.tariffStart == nil {
		return invalid("CalendarPeriods without the tariff's StartDate")
	}
	start := *ctx.tariffStart
	var previous spec.Nullable[uint32]
	for i, p := range periods {
		if len(p.DayPatternIds) == 0 || len(p.DayPatternIds) > tariffMaxCalendarPatternIDs {
			return invalid("CalendarPeriod with %d DayPatternIDs", len(p.DayPatternIds))
		}
		if err := addIDs(p.DayPatternIds, ctx.patternRefsFromCalendar, "DayPatternID in CalendarPeriods"); err != nil {
			return err
		}
		set := !p.StartDate.Null && p.StartDate.Value > 0
		if i == 0 {
			if start == 0 && set {
				return invalid("the first CalendarPeriod has a StartDate while the tariff's is 0")
			}
			if start > 0 && !set {
				return invalid("the first CalendarPeriod has no StartDate while the tariff's is %d", start)
			}
			previous = p.StartDate
			continue
		}
		if p.StartDate.Null {
			return invalid("CalendarPeriod %d without StartDate", i)
		}
		if !previous.Null && p.StartDate.Value <= previous.Value {
			return invalid("CalendarPeriod %d StartDate not after the one before", i)
		}
		previous = p.StartDate
	}
	return nil
}

// crossValidateTariff is TariffDataUpd_CrossValidator
// (commodity-tariff-server.cpp:138-288).
func crossValidateTariff(t *Tariff, ctx *tariffUpdateCtx) error { //nolint:gocyclo,cyclop // chip's checks in chip's order
	if t.TariffInfo == nil || t.DayEntries == nil || t.TariffComponents == nil || t.TariffPeriods == nil {
		return ErrTariffMissing
	}
	dayEntries := map[uint32]*ct.DayEntryStruct{}
	for i := range t.DayEntries {
		dayEntries[t.DayEntries[i].DayEntryId] = &t.DayEntries[i]
	}
	components := map[uint32]*ct.TariffComponentStruct{}
	for i := range t.TariffComponents {
		components[t.TariffComponents[i].TariffComponentId] = &t.TariffComponents[i]
	}
	patterns := map[uint32]bool{}
	for _, p := range t.DayPatterns {
		patterns[p.DayPatternId] = true
	}
	known := func(refs map[uint32]bool, has func(uint32) bool, what string) error {
		for id := range refs {
			if !has(id) {
				return fmt.Errorf("%w: %s %d", ErrTariffUnknownID, what, id)
			}
		}
		return nil
	}
	hasEntry := func(id uint32) bool { return dayEntries[id] != nil }
	if err := known(ctx.dayEntryRefsFromPeriods, hasEntry, "DayEntryID"); err != nil {
		return err
	}
	if err := known(ctx.componentRefsByPeriods, func(id uint32) bool { return components[id] != nil }, "TariffComponentID"); err != nil {
		return err
	}
	if t.DayPatterns != nil || t.IndividualDays != nil {
		if err := known(ctx.dayEntryRefsFromDays, hasEntry, "DayEntryID"); err != nil {
			return err
		}
	}
	if t.CalendarPeriods != nil {
		if err := known(ctx.patternRefsFromCalendar, func(id uint32) bool { return patterns[id] }, "DayPatternID"); err != nil {
			return err
		}
	}
	if t.IndividualDays == nil && t.CalendarPeriods == nil {
		return ErrTariffNoDays
	}
	type startDuration struct{ start, duration uint16 }
	type threshold struct {
		value    int64
		features ct.Feature
	}
	for _, p := range t.TariffPeriods {
		seen := map[startDuration]bool{}
		for _, id := range p.DayEntryIds {
			e := dayEntries[id]
			pair := startDuration{e.StartTime, tariffDayEntryDurationLimit}
			if e.Duration != nil {
				pair.duration = *e.Duration
			}
			if seen[pair] {
				return fmt.Errorf("%w: two day entries of a period at %d for %d", ErrTariffDuplicateID, pair.start, pair.duration)
			}
			seen[pair] = true
		}
		var thresholds []threshold // ThresholdsPerFeatureValidationContext
		for _, id := range p.TariffComponentIds {
			c := components[id]
			features := ctx.componentFeatures[id]
			if c.Threshold.Null || (c.Predicted != nil && *c.Predicted) || features == 0 {
				continue
			}
			for _, th := range thresholds { // haveJointFeatures
				if th.value == c.Threshold.Value && th.features&features != 0 {
					return fmt.Errorf("%w: two components of a period share threshold %d and a feature", ErrTariffDuplicateID, th.value)
				}
			}
			thresholds = append(thresholds, threshold{c.Threshold.Value, features})
		}
	}
	return nil
}

// --- the derived attributes ---------------------------------------------------

// updateCurrentLocked is Instance::UpdateCurrentAttrs
// (commodity-tariff-server.cpp:925-949).
func (s *CommodityTariffServer) updateCurrentLocked(ctx context.Context, tx *specserver.Tx, now uint32) error {
	if err := s.updateDayLocked(ctx, tx, now); err != nil {
		return err
	}
	return s.updateDayEntryLocked(ctx, tx, now)
}

func (s *CommodityTariffServer) dayEntries() []ct.DayEntryStruct {
	l, _ := listOf[ct.DayEntryStruct](s.value(ct.AttrDayEntries))
	return l
}

func (s *CommodityTariffServer) tariffComponents() []ct.TariffComponentStruct {
	l, _ := listOf[ct.TariffComponentStruct](s.value(ct.AttrTariffComponents))
	return l
}

func (s *CommodityTariffServer) tariffPeriods() []ct.TariffPeriodStruct {
	l, _ := listOf[ct.TariffPeriodStruct](s.value(ct.AttrTariffPeriods))
	return l
}

func (s *CommodityTariffServer) dayEntryByID(id uint32) *ct.DayEntryStruct {
	for _, e := range s.dayEntries() {
		if e.DayEntryId == id {
			return &e
		}
	}
	return nil
}

func (s *CommodityTariffServer) componentByID(id uint32) *ct.TariffComponentStruct {
	for _, c := range s.tariffComponents() {
		if c.TariffComponentId == id {
			return &c
		}
	}
	return nil
}

// dayOfWeek is GetDayOfWeek (commodity-tariff-server.cpp:658-667): the UTC
// weekday of a Matter epoch-s time as a DayPatternDayOfWeekBitmap bit, Sunday
// bit 0. The Matter epoch, 2000-01-01, is a Saturday.
func dayOfWeek(epochS uint32) ct.DayPatternDayOfWeekBitmap {
	wd := (epochS/86400 + uint32(time.Saturday)) % 7
	return ct.DayPatternDayOfWeekBitmap(1) << wd
}

// findDay is FindDay (commodity-tariff-server.cpp:669-730): the individual
// day whose date falls on the day of ts; otherwise the calendar period
// starting that day — or, while the tariff's StartDate is 0, the first period
// when its own StartDate is unset — and in it the first day pattern covering
// the weekday, as a Standard day. ok is false when neither yields a day
// (DayIsValid, :732-739).
func (s *CommodityTariffServer) findDay(ts uint32) (ct.DayStruct, bool) {
	dayStart := ts - ts%tariffSecondsPerDay
	if days, _ := listOf[ct.DayStruct](s.value(ct.AttrIndividualDays)); days != nil {
		for _, d := range days {
			if d.Date >= dayStart && d.Date < dayStart+tariffSecondsPerDay {
				return d, d.Date != 0
			}
		}
	}
	calendar, _ := listOf[ct.CalendarPeriodStruct](s.value(ct.AttrCalendarPeriods))
	if calendar == nil {
		return ct.DayStruct{}, false
	}
	start, _ := s.value(ct.AttrStartDate).(uint32)
	var period *ct.CalendarPeriodStruct
	first := true
	for i := range calendar {
		entry := &calendar[i]
		if first && start == 0 && (entry.StartDate.Null || entry.StartDate.Value == 0) {
			period, first = entry, false
			continue
		}
		if entry.StartDate.Null {
			continue
		}
		if entry.StartDate.Value >= dayStart && entry.StartDate.Value < dayStart+tariffSecondsPerDay {
			period = entry
			break
		}
	}
	if period == nil {
		return ct.DayStruct{}, false
	}
	patterns, _ := listOf[ct.DayPatternStruct](s.value(ct.AttrDayPatterns))
	weekday := dayOfWeek(ts)
	for _, id := range period.DayPatternIds {
		for _, p := range patterns {
			if p.DayPatternId == id && p.DaysOfWeek&weekday != 0 {
				return ct.DayStruct{Date: dayStart, DayType: ct.DayTypeStandard, DayEntryIds: slices.Clone(p.DayEntryIds)}, dayStart != 0
			}
		}
	}
	return ct.DayStruct{}, false
}

// updateDayLocked is Instance::UpdateDayInformation
// (commodity-tariff-server.cpp:951-989): CurrentDay is the day of now — no
// such day is an error and changes nothing; it is replaced when its date
// differs. NextDay is the day just after midnight, replaced when it exists
// and its date differs.
func (s *CommodityTariffServer) updateDayLocked(ctx context.Context, tx *specserver.Tx, now uint32) error {
	current, ok := s.findDay(now)
	if !ok {
		return fmt.Errorf("energy: CommodityTariff: no current day at %d", now)
	}
	differs := func(day ct.DayStruct, attr datatype.AttributeID) bool {
		old, isDay := s.value(attr).(ct.DayStruct)
		return !isDay || old.Date != day.Date
	}
	if differs(current, ct.AttrCurrentDay) {
		if err := s.set(ctx, tx, ct.AttrCurrentDay, current); err != nil {
			return err
		}
	}
	next, ok := s.findDay(now + (tariffSecondsPerDay - now%tariffSecondsPerDay) + 1)
	if ok && differs(next, ct.AttrNextDay) {
		return s.set(ctx, tx, ct.AttrNextDay, next)
	}
	return nil
}

// findDayEntry is FindDayEntry (commodity-tariff-server.cpp:742-798): walking
// the day's entries in order, an entry's duration is its own, or — without
// one — up to the next entry's start (wrapping midnight), or to the end of
// the day; the first entry covering minutes is current and the entry after it
// next, with the minutes it has left. No covering entry leaves the last one
// walked as current and no next, as chip's loop does.
func (s *CommodityTariffServer) findDayEntry(ids []uint32, minutes uint16) (current, next *ct.DayEntryStruct, remain uint16) {
	for i, id := range ids {
		next = nil
		current = s.dayEntryByID(id)
		if current == nil {
			continue
		}
		if i+1 < len(ids) {
			next = s.dayEntryByID(ids[i+1])
		}
		duration := tariffDayEntryDurationLimit - current.StartTime
		switch {
		case current.Duration != nil:
			duration = *current.Duration
		case next != nil && next.StartTime < tariffDayEntryDurationLimit:
			if next.StartTime <= current.StartTime {
				duration = tariffDayEntryDurationLimit - current.StartTime + next.StartTime
			} else {
				duration = next.StartTime - current.StartTime
			}
		}
		if current.StartTime <= minutes && current.StartTime+duration > minutes {
			return current, next, duration - (minutes - current.StartTime)
		}
	}
	return current, next, 0
}

// updateDayEntryLocked is Instance::UpdateDayEntryInformation
// (commodity-tariff-server.cpp:991-1091).
func (s *CommodityTariffServer) updateDayEntryLocked(ctx context.Context, tx *specserver.Tx, now uint32) error {
	day, ok := s.value(ct.AttrCurrentDay).(ct.DayStruct)
	if !ok {
		return errors.New("energy: CommodityTariff: no current day")
	}
	minutes := uint16((now % tariffSecondsPerDay) / 60) //nolint:gosec // below 1440
	current, next, remain := s.findDayEntry(day.DayEntryIds, minutes)

	var entry, date any // null unless found
	if current != nil {
		entry, date = *current, day.Date+uint32(current.StartTime)*60
	}
	if !reflect.DeepEqual(s.value(ct.AttrCurrentDayEntry), entry) || !reflect.DeepEqual(s.value(ct.AttrCurrentDayEntryDate), date) {
		if current != nil {
			if err := s.setPeriodComponentsLocked(ctx, tx, current.DayEntryId, ct.AttrCurrentTariffComponents); err != nil {
				return err
			}
		}
		if err := s.setAll(ctx, tx, map[datatype.AttributeID]any{ct.AttrCurrentDayEntry: entry, ct.AttrCurrentDayEntryDate: date}); err != nil {
			return err
		}
	}
	entry, date = nil, nil
	if next != nil {
		entry = *next
		if d, ok := s.value(ct.AttrCurrentDayEntryDate).(uint32); ok {
			date = d + uint32(remain)*60
		}
	}
	if !reflect.DeepEqual(s.value(ct.AttrNextDayEntry), entry) || !reflect.DeepEqual(s.value(ct.AttrNextDayEntryDate), date) {
		if next != nil {
			if err := s.setPeriodComponentsLocked(ctx, tx, next.DayEntryId, ct.AttrNextTariffComponents); err != nil {
				return err
			}
		}
		return s.setAll(ctx, tx, map[datatype.AttributeID]any{ct.AttrNextDayEntry: entry, ct.AttrNextDayEntryDate: date})
	}
	return nil
}

// setPeriodComponentsLocked is UpdateTariffComponentAttrsDayEntryById
// (commodity-tariff-server.cpp:835-891): the components of the first tariff
// period referencing the day entry — 1 to 20, each one the tariff carries —
// go to attr.
func (s *CommodityTariffServer) setPeriodComponentsLocked(ctx context.Context, tx *specserver.Tx, dayEntryID uint32, attr datatype.AttributeID) error {
	var period *ct.TariffPeriodStruct
	for _, p := range s.tariffPeriods() { // FindTariffPeriodByDayEntryId
		if slices.Contains(p.DayEntryIds, dayEntryID) {
			period = &p
			break
		}
	}
	if period == nil {
		return fmt.Errorf("%w: no tariff period references day entry %d", ErrTariffUnknownID, dayEntryID)
	}
	if len(period.TariffComponentIds) == 0 || len(period.TariffComponentIds) > tariffMaxPeriodItemIDs {
		return fmt.Errorf("%w: period components", ErrTariffListLength)
	}
	out := make([]ct.TariffComponentStruct, 0, len(period.TariffComponentIds))
	for _, id := range period.TariffComponentIds {
		c := s.componentByID(id)
		if c == nil {
			return fmt.Errorf("%w: TariffComponentID %d", ErrTariffUnknownID, id)
		}
		out = append(out, *c)
	}
	return s.set(ctx, tx, attr, out)
}

// --- commands -------------------------------------------------------------

// getTariffComponent is HandleGetTariffComponent
// (commodity-tariff-server.cpp:1099-1210): FAILURE without an active tariff,
// NOT_FOUND for an unknown component; otherwise the component, the labels of
// the periods referencing it joined with "; " up to 128 characters (null when
// none), and their day entry ids, sorted.
func (s *CommodityTariffServer) getTariffComponent(_ context.Context, fields any) (any, error) {
	var id uint32
	switch r := fields.(type) {
	case ct.GetTariffComponentRequest:
		id = r.TariffComponentId
	case *ct.GetTariffComponentRequest:
		if r == nil {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: GetTariffComponent without fields")
		}
		id = r.TariffComponentId
	default:
		return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: GetTariffComponent fields %T", fields)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return nil, spec.Errorf(contract.StatusFailure, "energy: GetTariffComponent: the tariff is not available")
	}
	component := s.componentByID(id)
	if component == nil {
		return nil, spec.Errorf(contract.StatusNotFound, "energy: GetTariffComponent: no component %d", id)
	}
	var label []byte
	ids := []uint32{}
	first := true
	for _, p := range s.tariffPeriods() { // FindTariffPeriodsByTariffComponentId
		if !slices.Contains(p.TariffComponentIds, id) {
			continue
		}
		if !p.Label.Null {
			if !first {
				if len(label)+2 >= tariffDefaultStringValuesMaxBuf {
					break
				}
				label = append(label, ';', ' ')
			}
			// A byte count, as chip's memcpy
			// (commodity-tariff-server.cpp:1151-1157): a label cut inside a
			// multi-byte character answers a string that is not valid UTF-8
			// (kept as chip's).
			n := min(len(p.Label.Value), tariffDefaultStringValuesMaxBuf-len(label))
			label = append(label, p.Label.Value[:n]...)
			first = false
			if len(label) >= tariffDefaultStringValuesMaxBuf {
				break
			}
		}
		for _, de := range p.DayEntryIds {
			if len(ids) >= tariffMaxListLength {
				break
			}
			ids = append(ids, de)
		}
	}
	slices.Sort(ids)
	resp := ct.GetTariffComponentResponse{Label: spec.NullOf[string](), DayEntryIds: ids, TariffComponent: *component}
	if len(label) > 0 {
		resp.Label = spec.ValueOf(string(label))
	}
	return resp, nil
}

// getDayEntry is HandleGetDayEntry (commodity-tariff-server.cpp:1212-1241):
// FAILURE without an active tariff, NOT_FOUND for an unknown day entry.
func (s *CommodityTariffServer) getDayEntry(_ context.Context, fields any) (any, error) {
	var id uint32
	switch r := fields.(type) {
	case ct.GetDayEntryRequest:
		id = r.DayEntryId
	case *ct.GetDayEntryRequest:
		if r == nil {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: GetDayEntry without fields")
		}
		id = r.DayEntryId
	default:
		return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: GetDayEntry fields %T", fields)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return nil, spec.Errorf(contract.StatusFailure, "energy: GetDayEntry: the tariff is not available")
	}
	entry := s.dayEntryByID(id)
	if entry == nil {
		return nil, spec.Errorf(contract.StatusNotFound, "energy: GetDayEntry: no day entry %d", id)
	}
	return ct.GetDayEntryResponse{DayEntry: *entry}, nil
}

// --- plumbing -------------------------------------------------------------

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *CommodityTariffServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *CommodityTariffServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *CommodityTariffServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *CommodityTariffServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write: the cluster has no writable attribute.
//
// It names the attributes the generated server's write changed.
func (s *CommodityTariffServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches GetTariffComponent and GetDayEntry.
func (s *CommodityTariffServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// The host methods the typed server's Host returns.
var _ ct.Host = (*CommodityTariffServer)(nil)

// set stores v for attrID as the host's, as a part of the host set tx
// collects; nil outside one.
func (s *CommodityTariffServer) set(ctx context.Context, tx *specserver.Tx, attrID datatype.AttributeID, v any) error {
	return s.setAll(ctx, tx, map[datatype.AttributeID]any{attrID: v})
}

// setAll stores values as the host's, as a part of the host set tx
// collects; nil outside one.
func (s *CommodityTariffServer) setAll(ctx context.Context, tx *specserver.Tx, values map[datatype.AttributeID]any) error {
	return setIn(ctx, s.srv, tx, contract.OriginHostSet, wireValues(values))
}
