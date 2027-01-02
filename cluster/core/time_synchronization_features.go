// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/time-synchronization-server/TimeSynchronizationCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	timesyncdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/moved"
	"thingfabric.dev/go-fabric/store"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/time-synchronization-server/TimeSynchronizationCluster.cpp: the setters and the states of the time zone and the DST offset;
//   - src/app/clusters/time-synchronization-server/DefaultTimeSyncDelegate.cpp: the rules cited below.

// The TimeSynchronization features TZ, NTPC, NTPS and TSC, served after
// connectedhomeip: matter.js's TimeSynchronizationServer is the generated
// behaviour with no command handlers (TimeSynchronizationServer.ts:14 at
// 2fc8945be), so chip's src/app/clusters/time-synchronization-server at
// 043d5633 is the authority — the attribute gating
// (TimeSynchronizationCluster.cpp:186-248), the reads (TimeSynchronizationCluster.cpp:250-331), the
// stored state (TimeSynchronizationCluster.cpp:333-353, TimeSyncDataProvider.h:58-75), the four command
// handlers (TimeSynchronizationCluster.cpp:1141-1278) with the setters they call (TimeSynchronizationCluster.cpp:573-832) and the
// state updates LocalTime runs (TimeSynchronizationCluster.cpp:877-1010), and the fabric removal
// (TimeSynchronizationCluster.cpp:1023-1031). The node's UTC is an offset over the server's clock: chip's
// SetUTCTime sets the system clock (TimeSynchronizationCluster.cpp:74-86,
// TimeSynchronizationCluster.cpp:858-875); this server sets the offset, and so do the
// trusted-time-source client and the NTP fallback
// (TimeSynchronizationCluster.cpp:379-571, time_synchronization_client.go).

// TimeSynchronizationConfig selects the features a [TimeSynchronization]
// serves and what each needs of the host.
type TimeSynchronizationConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap selection: [timesyncdef.FeatureTimeZone]
	// (TZ), [timesyncdef.FeatureNtpClient] (NTPC),
	// [timesyncdef.FeatureNtpServer] (NTPS) and
	// [timesyncdef.FeatureTimeSyncClient] (TSC). Zero serves UTCTime and
	// Granularity only.
	Features timesyncdef.Feature
	// Clock is the clock the node's UTC runs on; nil is [clock.System].
	Clock clock.Clock
	// TimeZoneDatabase is the TimeZoneDatabase attribute (TZ): what the
	// node knows of time-zone names; nil is None, chip's
	// StartupConfiguration default (TimeSynchronizationCluster.h:93).
	TimeZoneDatabase *timesyncdef.TimeZoneDatabaseEnum
	// DSTOffsetsFor answers SetTimeZone from the node's database when
	// TimeZoneDatabase is not None (TZ): the DST offsets of the time zone
	// named, true when it has them; SetTimeZoneResponse then states that
	// no DSTOffset is required and the offsets are stored. chip's
	// Delegate::HandleUpdateDSTOffset (TimeSynchronizationCluster.cpp:
	// 1194-1202 at 043d5633); nil knows none. ctx is the SetTimeZone command's, with
	// its cancellation. It runs before the command changes anything and
	// with no lock of the server held, so it may call the server; the
	// offsets are used when the zone named is the one the command makes
	// active.
	DSTOffsetsFor func(ctx context.Context, name string) ([]timesyncdef.DSTOffsetStruct, bool)
	// SupportsDNSResolve is the SupportsDNSResolve attribute (NTPC): the
	// node resolves a DefaultNTP domain name; without it SetDefaultNTP
	// refuses a domain (TimeSynchronizationCluster.cpp:1262-1268).
	SupportsDNSResolve bool
	// NTPServerAvailable is the NTPServerAvailable attribute (NTPS): the
	// node runs an NTP server ([TimeSynchronization.SetNTPServerAvailable]
	// changes it).
	NTPServerAvailable bool
	// Store keeps TrustedTimeSource, DefaultNTP, TimeZone and DSTOffset
	// across restarts (chip's TimeSyncDataProvider); nil keeps them in
	// memory.
	Store store.Settings
	// PlatformTime is the host clock as the node's time source: the
	// TimeSource and Granularity the node serves for it until SetUTCTime,
	// the trusted time source or the NTP fallback set the node's UTC.
	// connectedhomeip's Delegate::UpdateTimeFromPlatformSource
	// (time-synchronization-delegate.h:68-86 at 043d5633). NoTimeGranularity says the
	// host clock is no source: UTCTime is null and the node asks the
	// trusted time source (TSC), then the default NTP server (NTPC), at
	// Start and whenever a trusted time source is set. nil is chip's
	// DefaultTimeSyncDelegate: MixedNTP and MillisecondsGranularity while
	// the clock is past the Matter epoch, no source before it. It is read
	// on every use and must not block.
	PlatformTime func() (timesyncdef.TimeSourceEnum, timesyncdef.GranularityEnum)
	// PeerReader reads UTCTime and Granularity from the trusted time
	// source's node (TSC); nil takes the node's own reader over its client
	// stack ([TimeSynchronization.AttachTimePeerReader]), and without
	// either the trusted time source is not read.
	PeerReader TimePeerReader
	// NTPClient asks DefaultNTP for the time when the trusted time source
	// gives none (the NTP fallback); nil fails the fallback with
	// TimeFailure, as chip's default delegate does. The host supplies it:
	// the module ships no NTP client.
	NTPClient NTPClient
	// Logger logs a store failure; nil is slog.Default().
	Logger *slog.Logger
}

// The list capacities chip configures (CHIPConfig.h:1683, :1696 at
// 043d5633, CHIP_CONFIG_TIME_ZONE_LIST_MAX_SIZE and
// CHIP_CONFIG_DST_OFFSET_LIST_MAX_SIZE) and the bounds the handlers hold
// (TimeSynchronizationCluster.cpp:660, :682, TimeSyncDataProvider.h:37;
// DefaultNTP's "max 128").
const (
	timeZoneListMaxSize  = 2
	dstOffsetListMaxSize = 2
	timeZoneOffsetMin    = -43200
	timeZoneOffsetMax    = 50400
	timeZoneNameMaxLen   = 64
	defaultNTPMaxLen     = 128
)

// The store keys: the module's own names for the four values chip's
// TimeSyncDataProvider persists (TimeSyncDataProvider.cpp; chip has its keys at
// src/lib/support/DefaultStorageKeyAllocator.h:287-290 at 043d5633).
const (
	timeSyncKeyTrustedTimeSource = "timesync.trusted_time_source"
	timeSyncKeyDefaultNTP        = "timesync.default_ntp"
	timeSyncKeyTimeZone          = "timesync.time_zone"
	timeSyncKeyDSTOffset         = "timesync.dst_offset"
)

// timeState is chip's TimeState (TimeSynchronizationCluster.h).
type timeState int

const (
	timeStateInvalid timeState = iota
	timeStateActive
	timeStateChanged
	timeStateStopped
)

// timeSyncState is the features' state; mu of [TimeSynchronization]
// guards it.
type timeSyncState struct {
	trusted *timesyncdef.TrustedTimeSourceStruct
	// storedTrusted is the fabric of the trusted time source the store
	// holds, as last loaded or stored; 0 for none. It differs from
	// trusted's after a refused store, and a removed fabric's index here
	// is a clear owed to the store.
	storedTrusted datatype.FabricIndex
	defaultNTP    *string
	timeZone      []timesyncdef.TimeZoneStruct
	dstOffset     []timesyncdef.DSTOffsetStruct
	ntpServer     bool
	// told is, per attribute, the value the change listeners know: the one
	// loaded, then the last one reported.
	told map[datatype.AttributeID]any
}

// NewTimeSynchronization returns the server with cfg's features; the
// zero config serves no feature: UTCTime, Granularity and TimeSource of
// the node's UTC, SetUTCTime. It
// does no I/O: [TimeSynchronization.MatterStart] loads the stored state,
// as chip's Startup does (LoadTimeZone and the others, TimeSynchronizationCluster.cpp:333-353), or the first command or change of the
// node's UTC does when no start came first; until then the server serves
// the defaults — no trusted time source, the one default time zone
// (offset 0) and no DST offsets.
func NewTimeSynchronization(cfg TimeSynchronizationConfig) (*TimeSynchronization, error) {
	if err := versiondef.Check(cfg.Version, "core.TimeSynchronizationConfig"); err != nil {
		return nil, err
	}
	known := timesyncdef.FeatureTimeZone | timesyncdef.FeatureNtpClient | timesyncdef.FeatureNtpServer | timesyncdef.FeatureTimeSyncClient
	if cfg.Features&^known != 0 {
		return nil, fmt.Errorf("core: TimeSynchronization feature 0x%X is not one of TZ, NTPC, NTPS, TSC", uint32(cfg.Features&^known))
	}
	inst, err := specserver.NewElements(timesyncdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features), Attributes: timeSyncOptionalAttrs})
	if err != nil {
		return nil, fmt.Errorf("core: TimeSynchronization: %w", err)
	}
	t := &TimeSynchronization{inst: inst, cfg: cfg}
	t.clock.Store(cfg.Clock)
	t.state.ntpServer = cfg.NTPServerAvailable
	t.state.timeZone = defaultTimeZone()
	return t, nil
}

// loadLocked loads the stored state as chip's Startup loads it
// (TimeSynchronizationCluster.cpp:333-353): the trusted time source, the time zones (else the one
// default entry, offset 0) and the DST offsets (else none). t.mu is held.
func (t *TimeSynchronization) loadLocked(ctx context.Context) {
	t.loaded = true
	// A cleared source is stored as JSON null, which decodes to no
	// source, not to a zero one.
	var tts *timesyncdef.TrustedTimeSourceStruct
	if ok := t.load(ctx, timeSyncKeyTrustedTimeSource, &tts); ok && tts != nil {
		t.state.trusted = tts
		t.state.storedTrusted = tts.FabricIndex
	}
	// So is a cleared DefaultNTP.
	var ntp *string
	if ok := t.load(ctx, timeSyncKeyDefaultNTP, &ntp); ok {
		t.state.defaultNTP = ntp
	}
	var tz []timesyncdef.TimeZoneStruct
	if ok := t.load(ctx, timeSyncKeyTimeZone, &tz); ok && len(tz) > 0 {
		if tz = t.loadedTimeZone(tz); len(tz) > 0 {
			t.state.timeZone = tz
		}
	}
	var dst []timesyncdef.DSTOffsetStruct
	if ok := t.load(ctx, timeSyncKeyDSTOffset, &dst); ok {
		t.state.dstOffset = t.loadedDSTOffset(dst)
	}
	t.state.told = map[datatype.AttributeID]any{}
	for _, id := range []datatype.AttributeID{
		timesyncdef.AttrTrustedTimeSource, timesyncdef.AttrDefaultNtp, timesyncdef.AttrTimeZone, timesyncdef.AttrDstOffset,
	} {
		t.state.told[id] = t.featureLocked(id)
	}
}

// featureLocked is what a read answers for id, a feature's attribute. t.mu is
// held.
func (t *TimeSynchronization) featureLocked(id datatype.AttributeID) any {
	v, _ := t.readFeatureLocked(id)
	return v
}

// movedLocked tells attribute id, which read was before, unless what it reads
// now is what was served and what the listeners know. The two differ after a
// refused store and after a list was settled, neither of which is told; the
// change states the value the listeners know as the one replaced. t.mu is held.
func (t *TimeSynchronization) movedLocked(p *pending, id datatype.AttributeID, was any) {
	v := t.featureLocked(id)
	known, ok := t.state.told[id]
	if !ok { // nothing loaded yet
		known = was
	}
	if moved.Equal(was, v) && moved.Equal(known, v) {
		return
	}
	if t.state.told == nil {
		t.state.told = map[datatype.AttributeID]any{}
	}
	t.state.told[id] = v
	p.changed(contract.AttributeValue{ID: id, New: v, Old: known, HasOld: true})
}

// loadedTimeZone holds a stored TimeZone list to SetTimeZone's rules: cut
// to timeZoneListMaxSize, and dropped whole — the default zone served —
// when an entry breaks one; either is logged.
func (t *TimeSynchronization) loadedTimeZone(list []timesyncdef.TimeZoneStruct) []timesyncdef.TimeZoneStruct {
	if len(list) > timeZoneListMaxSize {
		t.logger().Warn("matter.timesync.stored_list_cut", slog.String("what", "TimeZone"), slog.Int("stored", len(list)), slog.Int("max", timeZoneListMaxSize))
		list = list[:timeZoneListMaxSize]
	}
	for i, tz := range list {
		if err := checkTimeZoneEntry(i, tz); err != nil {
			t.logger().Warn("matter.timesync.stored_list_dropped", slog.String("what", "TimeZone"), slog.String("reason", err.Error()))
			return nil
		}
	}
	return list
}

// loadedDSTOffset holds a stored DSTOffset list to SetDSTOffset's rules:
// cut to dstOffsetListMaxSize, and dropped whole when validDSTOffsets
// refuses it; either is logged.
func (t *TimeSynchronization) loadedDSTOffset(list []timesyncdef.DSTOffsetStruct) []timesyncdef.DSTOffsetStruct {
	if len(list) > dstOffsetListMaxSize {
		t.logger().Warn("matter.timesync.stored_list_cut", slog.String("what", "DSTOffset"), slog.Int("stored", len(list)), slog.Int("max", dstOffsetListMaxSize))
		list = list[:dstOffsetListMaxSize]
	}
	if err := validDSTOffsets(list); err != nil {
		t.logger().Warn("matter.timesync.stored_list_dropped", slog.String("what", "DSTOffset"), slog.String("reason", err.Error()))
		return nil
	}
	return list
}

// defaultTimeZone is chip's InitTimeZone (TimeSynchronizationCluster.cpp:610-619): one entry, offset 0,
// valid at 0, no name.
func defaultTimeZone() []timesyncdef.TimeZoneStruct {
	return []timesyncdef.TimeZoneStruct{{}}
}

func (t *TimeSynchronization) has(f timesyncdef.Feature) bool { return t.cfg.Features&f != 0 }

// timeZoneDatabase is the configured database, None when unset.
func (t *TimeSynchronization) timeZoneDatabase() timesyncdef.TimeZoneDatabaseEnum {
	if t.cfg.TimeZoneDatabase == nil {
		return timesyncdef.TimeZoneDatabaseNone
	}
	return *t.cfg.TimeZoneDatabase
}

func (t *TimeSynchronization) logger() *slog.Logger {
	if t.cfg.Logger != nil {
		return t.cfg.Logger
	}
	return slog.Default()
}

// load reads one stored value; false when none is stored or it does not
// decode. A read error or a value that does not decode is logged: either
// is served as "none stored".
func (t *TimeSynchronization) load(ctx context.Context, key string, into any) bool {
	if t.cfg.Store == nil {
		return false
	}
	var raw string
	var ok bool
	err := observe.Caught(func() (err error) {
		raw, ok, err = t.cfg.Store.GetSetting(ctx, store.Setting(key))
		return err
	})
	if err != nil {
		observe.LogPanic(t.logger(), "matter.timesync.panic", "load", err)
		t.logger().WarnContext(ctx, "matter.timesync.load_failed", slog.String("key", key), slog.String("reason", err.Error()))
		return false
	}
	if !ok {
		return false
	}
	if err := json.Unmarshal([]byte(raw), into); err != nil {
		t.logger().WarnContext(ctx, "matter.timesync.load_failed", slog.String("key", key), slog.String("reason", err.Error()))
		return false
	}
	return true
}

// save stores one value; nil v clears it (stored as JSON null). A store that panics is
// one that refused it, and the error carries the panic (observe.Caught).
func (t *TimeSynchronization) save(ctx context.Context, key string, v any) error {
	if t.cfg.Store == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return observe.Caught(func() error { return t.cfg.Store.SetSetting(ctx, store.Setting(key), string(raw)) })
}

// emit emits one of the cluster's events on the root endpoint, as chip's
// helpers do (kRootEndpointId, TimeSynchronizationCluster.cpp:91-168); an event outside the selection's
// EventList is dropped (the helpers' feature checks).
func (t *TimeSynchronization) emit(ctx context.Context, eventID datatype.EventID, data any) {
	if err := t.events.Emit(ctx, t.inst, 0, eventID, data); err != nil && !errors.Is(err, specserver.ErrNotEmitted) {
		t.logger().Warn("matter.timesync.event_failed", slog.String("reason", err.Error()))
	}
}

// pending is what a call tells behind its hold of the lock: its changes as
// one, then its events.
type pending struct {
	events  []func(context.Context)
	changes changetx.Values
}

func (p *pending) event(fn func(context.Context)) { p.events = append(p.events, fn) }
func (p *pending) eventFirst(fn func(context.Context)) {
	p.events = append([]func(context.Context){fn}, p.events...)
}

func (p *pending) changed(v contract.AttributeValue) {
	p.changes.Add([]contract.AttributeValue{v}, nil)
}

// flush queues p in st, the hold of t.mu, and ends it.
func (t *TimeSynchronization) flush(ctx context.Context, st *cluster.Storing, origin contract.Origin, p *pending) {
	values, computed := p.changes.Lists()
	st.NotifyValues(ctx, origin, values, computed...)
	if len(p.events) > 0 {
		st.Then(func() {
			for _, fn := range p.events {
				fn(ctx)
			}
		})
	}
	st.Unlock()
}

// chipEpochMicros is the node's UTC in Matter epoch microseconds; false
// before the epoch (chip's UnixEpochToChipEpochMicros failing).
func (t *TimeSynchronization) chipEpochMicros() (uint64, bool) {
	now, ok := t.UTC()
	if !ok {
		return 0, false
	}
	return uint64(now.UnixMicro() - matterEpochOffsetSec*1_000_000), true //nolint:gosec // non-negative, UTC checked it
}

// settleTimeZoneLocked makes the TimeZone list what it is now
// ([timeZoneAt]) and stores a shortened one: chip's UpdateTimeZoneState
// (TimeSynchronizationCluster.cpp:916-952). It answers Changed when another zone became the active one,
// Invalid without a UTC and, with the error, when the store refused the
// list, which is then shortened in memory alone.
func (t *TimeSynchronization) settleTimeZoneLocked(ctx context.Context) (timeState, error) {
	now, ok := t.chipEpochMicros()
	if !ok || len(t.state.timeZone) == 0 {
		return timeStateInvalid, nil
	}
	list := timeZoneAt(t.state.timeZone, now)
	if len(list) == len(t.state.timeZone) {
		return timeStateActive, nil
	}
	t.state.timeZone = list
	if err := t.save(ctx, timeSyncKeyTimeZone, list); err != nil {
		return timeStateInvalid, err
	}
	return timeStateChanged, nil
}

// settleDSTOffsetLocked makes the DSTOffset list what it is now
// ([dstOffsetAt]): chip's UpdateDSTOffsetState (TimeSynchronizationCluster.cpp:954-1010). A shortened list
// is stored, one whose last entry expired is cleared (DSTTableEmpty), and
// an entry that expired before the next starts takes offset 0 in memory, as
// chip keeps it (TimeSynchronizationCluster.cpp:995). The state is Invalid without a UTC and, with the
// error, when the store refused the shortened list.
func (t *TimeSynchronization) settleDSTOffsetLocked(ctx context.Context, p *pending) (timeState, error) {
	now, ok := t.chipEpochMicros()
	if !ok {
		return timeStateInvalid, nil
	}
	held := len(t.state.dstOffset)
	state, list := dstOffsetAt(t.state.dstOffset, now)
	if len(list) == 0 && held > 0 {
		t.dropDSTOffsetLocked(ctx, p) // a state read has no caller to answer
		return state, nil
	}
	t.state.dstOffset = list
	if len(list) < held {
		if err := t.save(ctx, timeSyncKeyDSTOffset, list); err != nil {
			return timeStateInvalid, err
		}
	}
	return state, nil
}

// clearDSTOffsetLocked is chip's ClearDSTOffset (TimeSynchronizationCluster.cpp:826-832): the list
// emptied and stored, and DSTTableEmpty. A refused store leaves the list
// empty in memory, reports nothing and answers the store's error, which
// SetDSTOffset([]) returns; the others call dropDSTOffsetLocked.
func (t *TimeSynchronization) clearDSTOffsetLocked(ctx context.Context, p *pending) error {
	was := t.featureLocked(timesyncdef.AttrDstOffset)
	t.state.dstOffset = nil
	if err := t.save(ctx, timeSyncKeyDSTOffset, []timesyncdef.DSTOffsetStruct{}); err != nil {
		t.logger().WarnContext(ctx, "matter.timesync.store_failed", slog.String("what", "DSTOffset"), slog.String("reason", err.Error()))
		return err
	}
	t.movedLocked(p, timesyncdef.AttrDstOffset, was)
	p.event(func(ctx context.Context) {
		t.emit(ctx, timesyncdef.EventDstTableEmpty, timesyncdef.DstTableEmptyEvent{})
	})
	return nil
}

// dropDSTOffsetLocked is clearDSTOffsetLocked for a caller that answers nobody: the stack
// of a store's panic is logged here.
func (t *TimeSynchronization) dropDSTOffsetLocked(ctx context.Context, p *pending) {
	observe.LogPanic(t.logger(), "matter.timesync.panic", "save", t.clearDSTOffsetLocked(ctx, p))
}

// timeZoneStatusEvent is EmitTimeZoneStatusEvent (TimeSynchronizationCluster.cpp:124-141): the active
// time zone's offset and name.
func (t *TimeSynchronization) timeZoneStatusEventLocked(p *pending) {
	if len(t.state.timeZone) == 0 {
		return
	}
	tz := t.state.timeZone[0]
	ev := timesyncdef.TimeZoneStatusEvent{Offset: tz.Offset}
	if tz.Name != nil {
		name := *tz.Name
		ev.Name = &name
	}
	p.event(func(ctx context.Context) { t.emit(ctx, timesyncdef.EventTimeZoneStatus, ev) })
}

func (t *TimeSynchronization) dstStatusEvent(p *pending, active bool) {
	p.event(func(ctx context.Context) {
		t.emit(ctx, timesyncdef.EventDstStatus, timesyncdef.DstStatusEvent{DstOffsetActive: active})
	})
}

// localTime is the LocalTime attribute: chip's GetLocalTime (TimeSynchronizationCluster.cpp:877-914)
// answered from memory — UTC with the active time zone's offset and, when
// the first DST offset has started, its offset; null without a DST list.
// It reads what chip's read would answer at this instant
// ([TimeSynchronization.localTimeAtLocked]) and changes nothing: the
// transitions chip settles in the read — the lists cut and stored, the
// TimeZoneStatus, DSTStatus and DSTTableEmpty events — are the transition
// timer's ([TimeSynchronization.settleLocked]).
func (t *TimeSynchronization) localTime() (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.localTimeAtLocked()
}

// localTimeAtLocked is [TimeSynchronization.settleLocked]'s value without
// its effects: the lists it would leave ([dstOffsetAt], [timeZoneAt]).
// t.mu is held.
func (t *TimeSynchronization) localTimeAtLocked() (uint64, bool) {
	now, ok := t.chipEpochMicros()
	if !ok {
		return 0, false
	}
	state, dst := dstOffsetAt(t.state.dstOffset, now)
	if state == timeStateInvalid || len(t.state.timeZone) == 0 || len(dst) == 0 {
		return 0, false
	}
	tzOffset := int64(timeZoneAt(t.state.timeZone, now)[0].Offset)
	var dstOffset int64
	if first := dst[0]; first.ValidStarting <= now {
		dstOffset = int64(first.Offset)
	}
	rem := now % 1_000_000
	sec := int64(now/1_000_000) + tzOffset + dstOffset //nolint:gosec // seconds since 2000 fit int64
	return uint64(sec)*1_000_000 + rem, true           //nolint:gosec // a local time after the epoch
}

// dstOffsetAt is the DST state of dst at now and the list it leaves: the
// entries before the one in effect dropped, an entry expired before the
// next starts at offset 0, none after the last one expired. dst is not
// changed.
func dstOffsetAt(dst []timesyncdef.DSTOffsetStruct, now uint64) (timeState, []timesyncdef.DSTOffsetStruct) {
	if len(dst) == 0 {
		return timeStateInvalid, dst
	}
	active, stopped := 0, true
	for i := range dst {
		if dst[i].ValidStarting <= now {
			active, stopped = i, false
		}
	}
	if stopped {
		return timeStateStopped, dst
	}
	cur := dst[active]
	if cur.Offset == 0 && cur.ValidUntil.Null {
		return timeStateStopped, dst
	}
	if !cur.ValidUntil.Null && cur.ValidUntil.Value <= now {
		if active+1 >= len(dst) {
			return timeStateInvalid, nil
		}
		out := slices.Clone(dst)
		previous := out[active].Offset
		out[active].Offset = 0
		if previous == 0 {
			return timeStateStopped, out
		}
		return timeStateChanged, out
	}
	if active > 0 {
		return timeStateChanged, slices.Clone(dst[active:])
	}
	return timeStateActive, dst
}

// timeZoneAt is the list tz leaves at now: the last entry whose validAt has
// passed is the active one, its validAt 0, and the entries before it are
// gone. tz is not changed.
func timeZoneAt(tz []timesyncdef.TimeZoneStruct, now uint64) []timesyncdef.TimeZoneStruct {
	active := 0
	for i := range tz {
		if tz[i].ValidAt != 0 && tz[i].ValidAt <= now {
			active = i
		}
	}
	if active == 0 {
		return tz
	}
	list := deepcopy.Each(tz[active:])
	list[0].ValidAt = 0
	return list
}

// settleLocked is what chip's GetLocalTime does besides answering
// (TimeSynchronizationCluster.cpp:877-914): the DST offset state updated — expired entries dropped and
// stored, the table cleared with DSTTableEmpty when the last expired —
// the time-zone state updated and stored with TimeZoneStatus, and
// DSTStatus when the DST state changed. The transition timer runs it.
// t.mu is held.
func (t *TimeSynchronization) settleLocked(ctx context.Context, p *pending) {
	now, ok := t.chipEpochMicros()
	if !ok {
		return
	}
	state, err := t.settleDSTOffsetLocked(ctx, p)
	if err != nil {
		// The cut of the DST list was not stored (the list is cut in
		// memory): the time zones are left unsettled, so settledAt stays and
		// the timer runs again at once, where chip's next read finds the DST
		// state Active and settles them (B6 Nachlese N4a). The cut in memory
		// makes the second run go past this point.
		return
	}
	// Settled up to now whatever the states answer: a transition chip's
	// read would leave standing (an empty DST list keeps the time zones
	// unsettled) is not fired again.
	t.settledAt = now
	if state == timeStateInvalid {
		return
	}
	if tz, _ := t.settleTimeZoneLocked(ctx); tz == timeStateChanged {
		t.timeZoneStatusEventLocked(p)
	}
	if len(t.state.timeZone) == 0 || len(t.state.dstOffset) == 0 || state != timeStateChanged {
		return
	}
	var dstOffset int64
	if dst := t.state.dstOffset[0]; dst.ValidStarting <= now {
		dstOffset = int64(dst.Offset)
	}
	t.dstStatusEvent(p, dstOffset != 0)
}

// transitionMaxWait bounds the transition timer's wait: a transition
// further away is re-evaluated after it, so no duration overflows and a
// clock that jumped is read again.
const transitionMaxWait = 24 * time.Hour

// nextTransitionAtLocked is the earliest instant, in Matter epoch
// microseconds, after the last settling (settledAt) at which a state
// settleLocked reads moves: a time zone's validAt, a DST offset's
// validStarting or validUntil; false when there is none. It may lie
// before now: a transition the lists or a new UTC left behind.
func (t *TimeSynchronization) nextTransitionAtLocked() (uint64, bool) {
	var next uint64
	found := false
	consider := func(at uint64) {
		if at > t.settledAt && (!found || at < next) {
			next, found = at, true
		}
	}
	for i := range t.state.timeZone {
		if at := t.state.timeZone[i].ValidAt; at != 0 {
			consider(at)
		}
	}
	for i := range t.state.dstOffset {
		consider(t.state.dstOffset[i].ValidStarting)
		if u := t.state.dstOffset[i].ValidUntil; !u.Null {
			consider(u.Value)
		}
	}
	return next, found
}

// armTransitionLocked sets the transition timer to the next transition
// ([TimeSynchronization.nextTransitionAtLocked]), replacing the one set;
// none while the server is not started or the node has no UTC. It runs at
// MatterStart, after SetTimeZone, SetDSTOffset and every change of the
// node's UTC, and after each firing. t.mu is held.
func (t *TimeSynchronization) armTransitionLocked() {
	if t.transition != nil {
		t.transition.Stop()
		t.transition = nil
	}
	if !t.started {
		return
	}
	now, ok := t.chipEpochMicros()
	if !ok {
		return
	}
	next, ok := t.nextTransitionAtLocked()
	if !ok {
		return
	}
	var wait time.Duration // a transition left behind is settled at once
	if next > now {
		wait = transitionMaxWait
		if d := next - now; d < uint64(transitionMaxWait/time.Microsecond) {
			wait = time.Duration(d) * time.Microsecond //nolint:gosec // below transitionMaxWait
		}
	}
	t.transition = clock.Or(t.clock.Load()).AfterFunc(wait, observe.Contained(nil, "matter.timesync.panic", "transition", t.onTransition))
}

// onTransition is the transition timer's work: it settles the state at
// the instant it fires — read again, not trusted from the wait — under
// the server's own context, and sets the timer to the next transition.
func (t *TimeSynchronization) onTransition() {
	var p pending
	st := t.changes.Lock(&t.mu)
	if !t.started {
		st.Unlock()
		return
	}
	ctx := t.lifeCtx
	t.settleLocked(ctx, &p)
	t.armTransitionLocked()
	t.flush(ctx, st, contract.OriginHostSet, &p)
}

// MatterStart implements [contract.Lifecycle]: the first start loads the
// stored state, as chip's Startup does (LoadTimeZone and the others, TimeSynchronizationCluster.cpp:333-353); every start reports an
// empty DST list ([TimeSynchronization.runLocked]), settles what passed
// while the server was not running and sets the transition timer.
// Idempotent while started.
func (t *TimeSynchronization) MatterStart(ctx context.Context) error {
	var p pending
	st := t.changes.Lock(&t.mu)
	if t.started {
		st.Unlock()
		return nil
	}
	t.runLocked(ctx, &p)
	t.settleLocked(ctx, &p)
	t.armTransitionLocked()
	t.flush(ctx, st, contract.OriginHostSet, &p)
	return nil
}

// ensureLoadedLocked loads the stored state when nothing loaded it yet —
// for the fabric-state reconcile (MatterHeldFabrics, MatterDropFabric),
// which the node runs while it assembles a topology, before the bridge
// starts the servers (node/client.go:582, client.go:598). It arms nothing: that
// topology may never be served, and a server it is not is never closed. t.mu is
// held.
func (t *TimeSynchronization) ensureLoadedLocked(ctx context.Context) {
	if !t.loaded {
		t.loadLocked(ctx)
	}
}

// runLocked makes the server run on its first use, as [contract.Lifecycle]
// asks of a server used without MatterStart — a host or a test without a
// bridge — and after MatterClose: the stored state is loaded once, so a
// command before the start is not overwritten by a later load, and the
// server's own context is armed, so the transition timer is set. ctx is
// the caller's; the server's context keeps its values, not its deadline or
// cancellation (life.Close ends it). A later MatterStart finds the server
// running and leaves it as it is. t.mu is held.
//
// Each start with feature TZ and an empty DST list emits DSTTableEmpty,
// without an attribute report, as chip's Startup does when its DST list
// does not load (TimeSynchronizationCluster.cpp:348-351 →
// ClearDSTOffset :826-832 at 043d5633): chip stores no empty list — it
// deletes the key (:763-766, :989-993, :829) — so its load fails at every
// start with no DST offsets, and here "empty after the load" stands for
// it: nothing stored, [] stored, a store error, a value that fails to
// decode or one loadedDSTOffset drops. The node's UTC is not asked, as
// chip's Startup asks none; settleLocked emits only when a non-empty list
// runs out, so the two never report one emptiness twice. The event goes
// first in p, before the work of the call that started the server.
func (t *TimeSynchronization) runLocked(ctx context.Context, p *pending) {
	t.ensureLoadedLocked(ctx)
	if t.started {
		return
	}
	t.started = true
	t.life.Start()
	t.lifeCtx, _ = t.life.Detach(ctx) // life.Close ends it
	if t.has(timesyncdef.FeatureTimeZone) && len(t.state.dstOffset) == 0 {
		p.eventFirst(func(ctx context.Context) {
			t.emit(ctx, timesyncdef.EventDstTableEmpty, timesyncdef.DstTableEmptyEvent{})
		})
	}
}

// MatterClose implements [contract.Lifecycle]: the transition timer is
// stopped, and a firing that already began finds the server closed. The
// next MatterStart sets it again; the loaded state stays.
//
// The server's context ends in the same hold of t.mu that marks the server
// closed: a command between the two would find it closed, start it again on
// the context about to end (runLocked's life.Start is a no-op while it is
// armed) and leave a started server whose context Close then ends. Holding
// t.mu over life.Close is safe: this server starts no goroutine under its
// Life (no life.Go), so the close waits for none, and runLocked takes the
// two locks in the same order, t.mu first.
func (t *TimeSynchronization) MatterClose(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.started = false
	t.armTransitionLocked()
	return t.life.Close(ctx)
}

// readFeatureLocked reads the features' attributes (TimeSynchronizationCluster.cpp:250-331); false for
// any other attribute.
func (t *TimeSynchronization) readFeatureLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case timesyncdef.AttrTrustedTimeSource:
		if t.state.trusted == nil {
			return nil, true
		}
		return *t.state.trusted, true
	case timesyncdef.AttrDefaultNtp:
		if t.state.defaultNTP == nil {
			return nil, true
		}
		return *t.state.defaultNTP, true
	case timesyncdef.AttrTimeZone:
		return spec.List[timesyncdef.TimeZoneStruct](deepcopy.Each(t.state.timeZone)), true
	case timesyncdef.AttrDstOffset:
		return spec.List[timesyncdef.DSTOffsetStruct](slices.Clone(t.state.dstOffset)), true
	case timesyncdef.AttrTimeZoneDatabase:
		// A plain uint8: the bridge's reply writer encodes a named enum
		// type as null.
		return uint8(t.timeZoneDatabase()), true
	case timesyncdef.AttrNtpServerAvailable:
		return t.state.ntpServer, true
	case timesyncdef.AttrTimeZoneListMaxSize:
		return uint8(timeZoneListMaxSize), true
	case timesyncdef.AttrDstOffsetListMaxSize:
		return uint8(dstOffsetListMaxSize), true
	case timesyncdef.AttrSupportsDnsResolve:
		return t.cfg.SupportsDNSResolve, true
	}
	return nil, false
}

// setTrustedTimeSource is chip's SetTrustedTimeSource (TimeSynchronizationCluster.cpp:573-595): the
// source set in memory, then stored (null clears it). The change is
// reported only once the store took it: a refused store leaves the new
// source served and unreported.
func (t *TimeSynchronization) setTrustedTimeSourceLocked(ctx context.Context, tts *timesyncdef.TrustedTimeSourceStruct, p *pending) error {
	was := t.featureLocked(timesyncdef.AttrTrustedTimeSource)
	t.state.trusted = tts
	if err := t.save(ctx, timeSyncKeyTrustedTimeSource, tts); err != nil {
		return err
	}
	t.state.storedTrusted = 0
	if tts != nil {
		t.state.storedTrusted = tts.FabricIndex
	}
	t.movedLocked(p, timesyncdef.AttrTrustedTimeSource, was)
	return nil
}

// handleSetTrustedTimeSource is chip's HandleSetTrustedTimeSource
// (TimeSynchronizationCluster.cpp:1141-1161): the source with the accessing fabric, or null, which
// emits MissingTrustedTimeSource; SUCCESS, a store failure ignored.
func (t *TimeSynchronization) handleSetTrustedTimeSource(ctx context.Context, fields any) error {
	req, ok := requestFields[timesyncdef.SetTrustedTimeSourceRequest](fields)
	if !ok {
		return spec.Errorf(contract.StatusInvalidCommand, "core: SetTrustedTimeSource carried %T", fields)
	}
	var p pending
	var tts *timesyncdef.TrustedTimeSourceStruct
	if req.TrustedTimeSource.Null {
		p.event(func(ctx context.Context) {
			t.emit(ctx, timesyncdef.EventMissingTrustedTimeSource, timesyncdef.MissingTrustedTimeSourceEvent{})
		})
	} else {
		fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
		tts = &timesyncdef.TrustedTimeSourceStruct{FabricIndex: fabricIndex, NodeId: req.TrustedTimeSource.Value.NodeId, Endpoint: req.TrustedTimeSource.Value.Endpoint}
	}
	st := t.changes.Lock(&t.mu)
	t.runLocked(ctx, &p)
	if err := t.setTrustedTimeSourceLocked(ctx, tts, &p); err != nil {
		t.logger().WarnContext(ctx, "matter.timesync.store_failed", slog.String("what", "TrustedTimeSource"), slog.String("reason", err.Error()))
	}
	t.flush(ctx, st, contract.OriginFrom(ctx), &p)
	t.requestTime() // TimeSynchronizationCluster.cpp:586-589
	return nil
}

// MatterDropFabric implements [contract.FabricScopedState], the one way
// a removed fabric leaves the server. It is chip's OnFabricRemoved
// (TimeSynchronizationCluster.cpp:1023-1031): a trusted time source of the removed fabric is cleared,
// with MissingTrustedTimeSource. A source of the removed fabric that the
// store still holds — its clear, or a later source's store, was refused —
// is stored over again with what memory serves, so the reconcile's next
// drop retries it. A drop whose store the store refuses answers that error, and the fabric stays
// listed as held until a store of the source lands.
func (t *TimeSynchronization) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	if !t.has(timesyncdef.FeatureTimeSyncClient) || fabricIndex == 0 {
		return nil
	}
	var p pending
	st := t.changes.Lock(&t.mu)
	t.ensureLoadedLocked(ctx)
	served := t.state.trusted != nil && t.state.trusted.FabricIndex == fabricIndex
	if !served && t.state.storedTrusted != fabricIndex {
		st.Unlock()
		return nil
	}
	if !served {
		err := t.setTrustedTimeSourceLocked(ctx, t.state.trusted, &p)
		t.flush(ctx, st, contract.OriginHostSet, &p)
		if err != nil {
			return fmt.Errorf("core: TimeSynchronization: store the TrustedTimeSource without fabric %d: %w", fabricIndex, err)
		}
		return nil
	}
	err := t.setTrustedTimeSourceLocked(ctx, nil, &p)
	if err != nil {
		t.logger().WarnContext(ctx, "matter.timesync.store_failed", slog.String("what", "TrustedTimeSource"), slog.String("reason", err.Error()))
		err = fmt.Errorf("core: TimeSynchronization: store the TrustedTimeSource without fabric %d: %w", fabricIndex, err)
	}
	p.event(func(ctx context.Context) {
		t.emit(ctx, timesyncdef.EventMissingTrustedTimeSource, timesyncdef.MissingTrustedTimeSourceEvent{})
	})
	t.flush(ctx, st, contract.OriginHostSet, &p)
	t.requestTime() // SetTrustedTimeSource, TimeSynchronizationCluster.cpp:586-589
	return err
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabric
// of the trusted time source, which only the TimeSyncClient feature keeps,
// in memory and in the store (they differ after a refused store).
func (t *TimeSynchronization) MatterHeldFabrics() []datatype.FabricIndex {
	if !t.has(timesyncdef.FeatureTimeSyncClient) {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ensureLoadedLocked(context.Background()) //nolint:contextcheck // the interface carries no context; a load is a short store read
	var out []datatype.FabricIndex
	if t.state.trusted != nil {
		out = append(out, t.state.trusted.FabricIndex)
	}
	if f := t.state.storedTrusted; f != 0 && !slices.Contains(out, f) {
		out = append(out, f)
	}
	return out
}

// errTooMany is chip's CHIP_ERROR_BUFFER_TOO_SMALL from a setter, which
// the handlers answer RESOURCE_EXHAUSTED; errInvalid its malformed data
// (CONSTRAINT_ERROR).
var (
	errTimeSyncTooMany = errors.New("core: list longer than the node holds")
	errTimeSyncInvalid = errors.New("core: malformed list")
)

// statusOf is the handlers' answer to a setter's error (TimeSynchronizationCluster.cpp:1171-1181,
// TimeSynchronizationCluster.cpp:1228-1238): RESOURCE_EXHAUSTED for too many entries, CONSTRAINT_ERROR
// otherwise.
func timeSyncStatusOf(what string, err error) error {
	if errors.Is(err, errTimeSyncTooMany) {
		return spec.Errorf(contract.StatusResourceExhausted, "core: %s: %w", what, err)
	}
	return spec.Errorf(contract.StatusConstraintError, "core: %s: %w", what, err)
}

// requestedTimeZone is the list a SetTimeZone of list asks for, by the
// rules of chip's SetTimeZone (TimeSynchronizationCluster.cpp:621-732): at
// most two entries, the first valid at 0 and every later one at a set time,
// each offset within -43200 to 50400 and each name at most 64 bytes; none
// is the default entry. A list that breaks one is an error.
func requestedTimeZone(list []timesyncdef.TimeZoneStruct) ([]timesyncdef.TimeZoneStruct, error) {
	if len(list) > timeZoneListMaxSize {
		return nil, errTimeSyncTooMany
	}
	for i, tz := range list {
		if err := checkTimeZoneEntry(i, tz); err != nil {
			return nil, err
		}
	}
	if len(list) == 0 {
		return defaultTimeZone(), nil
	}
	next := deepcopy.Each(list)
	for i := range next {
		if name := next[i].Name; name != nil && *name == "" { // an empty name is no name (TimeSynchronizationCluster.cpp:681-698, SetTimeZone)
			next[i].Name = nil
		}
	}
	return next, nil
}

// setTimeZoneLocked stores and serves next, a list of requestedTimeZone, as
// it is now. It reports whether the active time zone's offset or name
// changed (the TimeZoneStatus flag). A refused store changes nothing.
func (t *TimeSynchronization) setTimeZoneLocked(ctx context.Context, next []timesyncdef.TimeZoneStruct, p *pending) (statusChanged bool, err error) {
	if now, ok := t.chipEpochMicros(); ok && len(t.state.timeZone) > 0 {
		was := timeZoneAt(t.state.timeZone, now)[0]
		next = timeZoneAt(next, now)
		statusChanged = next[0].Offset != was.Offset ||
			(next[0].Name != nil && was.Name != nil && *next[0].Name != *was.Name)
	}
	if err := t.save(ctx, timeSyncKeyTimeZone, next); err != nil {
		return false, err
	}
	was := t.featureLocked(timesyncdef.AttrTimeZone)
	t.state.timeZone = next
	t.movedLocked(p, timesyncdef.AttrTimeZone, was)
	return statusChanged, nil
}

// checkTimeZoneEntry is SetTimeZone's rule for the entry at i: the offset
// within -43200 to 50400, the first valid at 0 and every later one at a
// set time, the name at most 64 bytes.
func checkTimeZoneEntry(i int, tz timesyncdef.TimeZoneStruct) error {
	switch {
	case tz.Offset < timeZoneOffsetMin || tz.Offset > timeZoneOffsetMax:
		return fmt.Errorf("%w: offset %d outside %d to %d", errTimeSyncInvalid, tz.Offset, timeZoneOffsetMin, timeZoneOffsetMax)
	case i == 0 && tz.ValidAt != 0:
		return fmt.Errorf("%w: the first time zone is valid at %d, not 0", errTimeSyncInvalid, tz.ValidAt)
	case i != 0 && tz.ValidAt == 0:
		return fmt.Errorf("%w: time zone %d is valid at 0", errTimeSyncInvalid, i)
	case tz.Name != nil && len(*tz.Name) > timeZoneNameMaxLen:
		return fmt.Errorf("%w: name of %d bytes, at most %d", errTimeSyncInvalid, len(*tz.Name), timeZoneNameMaxLen)
	}
	return nil
}

// knownDSTOffsets are the DST offsets the node's database has for one time
// zone.
type knownDSTOffsets struct {
	zone    string
	offsets []timesyncdef.DSTOffsetStruct
}

// askDSTOffsets asks the host's database ([TimeSynchronizationConfig].
// DSTOffsetsFor) for the offsets of the zone of list that is active now;
// nil when the node has no database, the zone no name, or the answer is
// none or no valid DSTOffset list. t.mu is not held: the host may call the
// server, and one that takes its time holds up no reader.
func (t *TimeSynchronization) askDSTOffsets(ctx context.Context, list []timesyncdef.TimeZoneStruct) *knownDSTOffsets {
	if t.timeZoneDatabase() == timesyncdef.TimeZoneDatabaseNone || t.cfg.DSTOffsetsFor == nil {
		return nil
	}
	if now, ok := t.chipEpochMicros(); ok {
		list = timeZoneAt(list, now)
	}
	if len(list) == 0 || list[0].Name == nil {
		return nil
	}
	zone := *list[0].Name
	offsets, ok := t.cfg.DSTOffsetsFor(ctx, zone)
	if !ok || len(offsets) > dstOffsetListMaxSize || validDSTOffsets(offsets) != nil {
		return nil
	}
	return &knownDSTOffsets{zone: zone, offsets: slices.Clone(offsets)}
}

// handleSetTimeZone is chip's HandleSetTimeZone (TimeSynchronizationCluster.cpp:1164-1216).
// The database is asked first and the command applied in one hold of t.mu
// after it: no reader sees the new zone with the old one's DST offsets.
// Offsets of a zone that is not the active one any more — its successor
// started meanwhile — are not used, and the answer is that they are
// required.
func (t *TimeSynchronization) handleSetTimeZone(ctx context.Context, fields any) (any, error) {
	req, ok := requestFields[timesyncdef.SetTimeZoneRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: SetTimeZone carried %T", fields)
	}
	requested, refused := requestedTimeZone(req.TimeZone)
	var known *knownDSTOffsets
	if refused == nil {
		known = t.askDSTOffsets(ctx, requested)
	}
	var p pending
	st := t.changes.Lock(&t.mu)
	t.runLocked(ctx, &p)
	defer func() {
		t.settledAt = 0
		t.armTransitionLocked()
		t.flush(ctx, st, contract.OriginFrom(ctx), &p)
	}()
	if refused != nil {
		return nil, timeSyncStatusOf("SetTimeZone", refused)
	}
	statusChanged, err := t.setTimeZoneLocked(ctx, requested, &p)
	if err != nil {
		return nil, timeSyncStatusOf("SetTimeZone", err)
	}
	if statusChanged {
		t.timeZoneStatusEventLocked(&p)
	}
	resp := timesyncdef.SetTimeZoneResponse{DstOffsetRequired: true}
	if name := t.state.timeZone[0].Name; known != nil && name != nil && *name == known.zone {
		was := t.featureLocked(timesyncdef.AttrDstOffset)
		t.state.dstOffset = known.offsets
		if err := t.save(ctx, timeSyncKeyDSTOffset, t.state.dstOffset); err != nil {
			t.logger().WarnContext(ctx, "matter.timesync.store_failed", slog.String("what", "DSTOffset"), slog.String("reason", err.Error()))
			observe.LogPanic(t.logger(), "matter.timesync.panic", "save", err)
		}
		t.movedLocked(&p, timesyncdef.AttrDstOffset, was)
		resp.DstOffsetRequired = false
		t.dstStatusEvent(&p, true)
	}
	if resp.DstOffsetRequired {
		state, _ := t.settleDSTOffsetLocked(ctx, &p) // a list the store refuses is cleared next
		t.dropDSTOffsetLocked(ctx, &p)               // SetTimeZone does not answer a refusal
		if state == timeStateActive || state == timeStateChanged {
			t.dstStatusEvent(&p, false)
		}
	}
	return resp, nil
}

// validDSTOffsets is chip's SetDSTOffset list check (validStarting, validUntil, TimeSynchronizationCluster.cpp:787-812): each
// entry ends after it starts, starts no earlier than the previous ended,
// and only the last may run open-ended.
func validDSTOffsets(list []timesyncdef.DSTOffsetStruct) error {
	var lastValidUntil uint64
	for i, d := range list {
		if !d.ValidUntil.Null && d.ValidStarting >= d.ValidUntil.Value {
			return fmt.Errorf("%w: DST offset %d ends before it starts", errTimeSyncInvalid, i)
		}
		if d.ValidStarting < lastValidUntil {
			return fmt.Errorf("%w: DST offset %d starts before the previous one ends", errTimeSyncInvalid, i)
		}
		if !d.ValidUntil.Null {
			lastValidUntil = d.ValidUntil.Value
		}
		if d.ValidUntil.Null && i != len(list)-1 {
			return fmt.Errorf("%w: DST offset %d is open-ended but not the last", errTimeSyncInvalid, i)
		}
	}
	return nil
}

// setDSTOffsetLocked is chip's SetDSTOffset (TimeSynchronizationCluster.cpp:752-818): at most two
// entries, validDSTOffsets' order; none clears the list (DSTTableEmpty).
func (t *TimeSynchronization) setDSTOffsetLocked(ctx context.Context, list []timesyncdef.DSTOffsetStruct, p *pending) error {
	if len(list) > dstOffsetListMaxSize {
		return errTimeSyncTooMany
	}
	if len(list) == 0 {
		// A refused store is the command's error, mapped as the non-empty
		// branch's: chip's SetDSTOffset returns it for an empty list and
		// HandleSetDSTOffset answers CONSTRAINT_ERROR
		// (TimeSynchronizationCluster.cpp:763-766, :1227-1238 at 043d5633).
		return t.clearDSTOffsetLocked(ctx, p)
	}
	if err := validDSTOffsets(list); err != nil {
		return err
	}
	// The list is stored first and served once stored: a refused store
	// keeps the previous list and reports nothing — chip notifies only on
	// success (TimeSynchronizationCluster.cpp:814-817 at 043d5633).
	next := slices.Clone(list)
	if err := t.save(ctx, timeSyncKeyDSTOffset, next); err != nil {
		return err
	}
	was := t.featureLocked(timesyncdef.AttrDstOffset)
	t.state.dstOffset = next
	t.movedLocked(p, timesyncdef.AttrDstOffset, was)
	return nil
}

// handleSetDSTOffset is chip's HandleSetDSTOffset (TimeSynchronizationCluster.cpp:1219-1246): a change
// of the DST state emits DSTStatus.
func (t *TimeSynchronization) handleSetDSTOffset(ctx context.Context, fields any) error {
	req, ok := requestFields[timesyncdef.SetDstOffsetRequest](fields)
	if !ok {
		return spec.Errorf(contract.StatusInvalidCommand, "core: SetDSTOffset carried %T", fields)
	}
	var p pending
	st := t.changes.Lock(&t.mu)
	t.runLocked(ctx, &p)
	defer func() {
		t.settledAt = 0
		t.armTransitionLocked()
		t.flush(ctx, st, contract.OriginFrom(ctx), &p)
	}()
	before, _ := t.settleDSTOffsetLocked(ctx, &p) // the list is replaced next
	if err := t.setDSTOffsetLocked(ctx, req.DstOffset, &p); err != nil {
		return timeSyncStatusOf("SetDSTOffset", err)
	}
	if after, _ := t.settleDSTOffsetLocked(ctx, &p); after != before {
		t.dstStatusEvent(&p, after == timeStateActive)
	}
	return nil
}

// ntpAddressValid is chip's DefaultTimeSyncDelegate::IsNTPAddressValid
// (DefaultTimeSyncDelegate.cpp:27-31): an IPv6 address literal.
func ntpAddressValid(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is6() && !a.Is4In6()
}

// ntpAddressDomain is IsNTPAddressDomain (DefaultTimeSyncDelegate.cpp:34-39): no address, and a dot.
func ntpAddressDomain(s string) bool { return !ntpAddressValid(s) && strings.Contains(s, ".") }

// handleSetDefaultNTP is chip's HandleSetDefaultNTP (TimeSynchronizationCluster.cpp:1249-1278): a
// non-empty address must fit 128 bytes (CONSTRAINT_ERROR) and be an IPv6
// address, or a domain the node resolves (INVALID_COMMAND); a store
// failure is FAILURE. Null clears it.
func (t *TimeSynchronization) handleSetDefaultNTP(ctx context.Context, fields any) error {
	req, ok := requestFields[timesyncdef.SetDefaultNtpRequest](fields)
	if !ok {
		return spec.Errorf(contract.StatusInvalidCommand, "core: SetDefaultNTP carried %T", fields)
	}
	var ntp *string
	if !req.DefaultNtp.Null {
		v := req.DefaultNtp.Value
		ntp = &v
	}
	if err := t.checkDefaultNTP(ntp); err != nil {
		return err
	}
	// Stored first, served once stored: chip stores the address and holds
	// no copy (TimeSynchronizationCluster.cpp:597-608 at 043d5633), so a
	// refused store leaves the previous address served.
	var p pending
	st := t.changes.Lock(&t.mu)
	t.runLocked(ctx, &p)
	err := t.save(ctx, timeSyncKeyDefaultNTP, ntp)
	if err == nil {
		was := t.featureLocked(timesyncdef.AttrDefaultNtp)
		t.state.defaultNTP = ntp
		t.movedLocked(&p, timesyncdef.AttrDefaultNtp, was)
	}
	t.flush(ctx, st, contract.OriginFrom(ctx), &p)
	if err != nil {
		return spec.Errorf(contract.StatusFailure, "core: SetDefaultNTP: %w", err)
	}
	return nil
}

func (t *TimeSynchronization) checkDefaultNTP(ntp *string) error {
	if ntp == nil || *ntp == "" {
		return nil
	}
	if len(*ntp) > defaultNTPMaxLen {
		return spec.Errorf(contract.StatusConstraintError, "core: DefaultNTP of %d bytes, at most %d", len(*ntp), defaultNTPMaxLen)
	}
	if useable := ntpAddressValid(*ntp) || (ntpAddressDomain(*ntp) && t.cfg.SupportsDNSResolve); !useable {
		return spec.Errorf(contract.StatusInvalidCommand, "core: DefaultNTP %q is neither an IPv6 address nor a domain the node resolves", *ntp)
	}
	return nil
}

// SetNTPServerAvailable sets NTPServerAvailable (NTPS) and reports it.
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the listeners see it.
func (t *TimeSynchronization) SetNTPServerAvailable(ctx context.Context, available bool) {
	if !t.has(timesyncdef.FeatureNtpServer) {
		return
	}
	st := t.changes.Lock(&t.mu)
	defer st.Unlock()
	if t.state.ntpServer != available {
		t.state.ntpServer = available
		st.NotifyValues(hostcall.Enter(ctx), contract.OriginHostSet, []contract.AttributeValue{{ID: timesyncdef.AttrNtpServerAvailable, New: available, Old: !available, HasOld: true}})
	}
}

// TrustedTimeSource is the stored trusted time source (TSC); false when
// it is null.
func (t *TimeSynchronization) TrustedTimeSource() (timesyncdef.TrustedTimeSourceStruct, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.trusted == nil {
		return timesyncdef.TrustedTimeSourceStruct{}, false
	}
	return *t.state.trusted, true
}

// DefaultNTP is the stored default NTP server (NTPC); false when it is
// null.
func (t *TimeSynchronization) DefaultNTP() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state.defaultNTP == nil {
		return "", false
	}
	return *t.state.defaultNTP, true
}

// handleSetUTCTime is chip's HandleSetUTCTime
// (TimeSynchronizationCluster.cpp:1113-1139 at 043d5633): a granularity
// or a time source outside its enum is INVALID_COMMAND; NoTimeGranularity,
// one coarser than the current Granularity unless the node has no time,
// or a time SetUTCTime refuses is TimeNotAccepted; otherwise the node's
// UTC is set with the request's granularity and TimeSource Admin — not
// the request's time source (:1130-1134) — and the answer is SUCCESS.
// chip sets the system clock (:858-875); here the offset over the
// server's clock.
func (t *TimeSynchronization) handleSetUTCTime(ctx context.Context, fields any) error {
	req, ok := requestFields[timesyncdef.SetUtcTimeRequest](fields)
	if !ok {
		return spec.Errorf(contract.StatusInvalidCommand, "core: SetUTCTime carried %T", fields)
	}
	if req.Granularity > timesyncdef.GranularityMicrosecondsGranularity { // TimeSynchronizationCluster.cpp:1121-1124
		return spec.Errorf(contract.StatusInvalidCommand, "core: SetUTCTime granularity %d", req.Granularity)
	}
	if ts := req.TimeSource; ts != nil && *ts > timesyncdef.TimeSourceGnss { // TimeSynchronizationCluster.cpp:1125-1128
		return spec.Errorf(contract.StatusInvalidCommand, "core: SetUTCTime time source %d", *ts)
	}
	var p pending
	st := t.changes.Lock(&t.mu)
	current := t.quality().granularity
	// SetUTCTime's cluster-specific failure TimeNotAccepted is FAILURE with
	// the cluster status (chip's ClusterSpecificFailure(StatusCode::kTimeNotAccepted)).
	err := spec.ClusterErrorf(contract.StatusFailure, uint8(timesyncdef.StatusCodeTimeNotAccepted), "core: SetUTCTime granularity %d is coarser than the node's %d", req.Granularity, current)
	if req.Granularity != timesyncdef.GranularityNoTimeGranularity &&
		(current == timesyncdef.GranularityNoTimeGranularity || req.Granularity >= current) { // TimeSynchronizationCluster.cpp:1130-1132
		if serr := t.setUTCLocked(ctx, req.UtcTime, req.Granularity, timesyncdef.TimeSourceAdmin, &p); serr == nil {
			err = nil
		} else {
			err = spec.ClusterErrorf(contract.StatusFailure, uint8(timesyncdef.StatusCodeTimeNotAccepted), "core: SetUTCTime %d: %w", req.UtcTime, serr)
		}
	}
	t.flush(ctx, st, contract.OriginFrom(ctx), &p)
	return err
}
