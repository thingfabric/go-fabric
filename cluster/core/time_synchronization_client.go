// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	timesyncdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/serverlife"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/time-synchronization-server/TimeSynchronizationCluster.cpp: the steps of the trusted time source's read.

// The node's UTC as a served time source, and the time client after
// connectedhomeip. matter.js's TimeSynchronizationServer is the generated
// behaviour with no logic (TimeSynchronizationServer.ts:14 at 2fc8945be).
//
// connectedhomeip's server takes its time from the platform first, then
// from the trusted time source's node, then from the default NTP server,
// and emits TimeFailure when none gives it (AttemptToGetTime,
// TimeSynchronizationCluster.cpp:543-556 at 043d5633). It sets the system
// clock; here the host clock is never touched: the node's UTC is the
// server's clock plus an offset that SetUTCTime, the trusted time source
// and the NTP fallback set, held in memory.

// TimePeerReader reads attributes of a node of one of the node's fabrics
// over a CASE session the node opens to it or already holds. It is
// connectedhomeip's CASESessionManager::FindOrEstablishSession with a
// ReadClient on the session (TimeSynchronizationCluster.cpp:401-428,
// :527-541 at 043d5633). The result holds a value for each requested path
// the report carried one for, keyed by that path; a path answered with a
// status is absent. The node implements it over its client stack
// (node.Config.Client). A call ends when its context ends: the server
// bounds each read by [TimeSyncAttemptTimeout] on its clock and moves on
// to the NTP fallback.
type TimePeerReader interface {
	ReadPeerAttributes(ctx context.Context, fabricIndex datatype.FabricIndex, nodeID datatype.NodeID, paths []im.ConcreteAttributePath) (map[im.ConcreteAttributePath]spec.Node, error)
}

// NTPClient asks an NTP server for the current time. It is
// connectedhomeip's Delegate::UpdateTimeUsingNTPFallback
// (time-synchronization-delegate.h:88-99 at 043d5633), which sets the
// system clock; here the time it returns becomes the node's UTC. server
// is the DefaultNTP attribute: an IPv6 address, or a domain name when
// SupportsDNSResolve is set. A call ends when its context ends: the server
// bounds each query by [TimeSyncAttemptTimeout] on its clock and emits
// TimeFailure.
type NTPClient interface {
	QueryTime(ctx context.Context, server string) (time.Time, error)
}

// TimeSyncAttemptTimeout bounds each call of an attempt to get the time —
// the trusted time source's read and the NTP query, each on its own — on
// the server's clock. The bound is this module's: the node's own
// [TimePeerReader] ends with its peer set's timing, a host's reader or
// [NTPClient] need not, and an attempt that never ended would hold every
// later one, the trusted source's change included.
const TimeSyncAttemptTimeout = 30 * time.Second

// timeSyncUTC is the node's UTC over the server's clock: the offset
// SetUTCTime, the trusted time source or the NTP fallback set, with the
// granularity and the time source they gave. Until one of them sets it
// (adopted false), the platform source speaks for the host clock
// ([TimeSynchronizationConfig].PlatformTime) and the offset is zero.
type timeSyncUTC struct {
	offset      time.Duration
	granularity timesyncdef.GranularityEnum
	source      timesyncdef.TimeSourceEnum
	adopted     bool
}

// timeSyncClient is the time client's run state; its mu guards it.
type timeSyncClient struct {
	mu sync.Mutex
	// ctx bounds the attempts from Start to Stop; nil outside them.
	ctx    context.Context //nolint:containedctx // the attempts' lifetime, from Start to Stop
	cancel context.CancelFunc
	// running is an attempt in flight; again asks it to run once more.
	running bool
	again   bool
	reader  TimePeerReader
	work    serverlife.Life
}

// errTimeSyncUTCRange is a UTC past what epoch-s holds (connectedhomeip's
// UpdateUTCTime, TimeSynchronizationCluster.cpp:74-86 at 043d5633), or
// before the Matter epoch.
var errTimeSyncUTCRange = errors.New("core: UTC time outside the Matter epoch range")

// now is the server's clock.
func (t *TimeSynchronization) now() time.Time { return clock.Or(t.clock.Load()).Now() }

// platformTime is the host clock as a time source: the configured
// PlatformTime, else connectedhomeip's DefaultTimeSyncDelegate
// (DefaultTimeSyncDelegate.cpp:42-58 at 043d5633) — MixedNTP with
// milliseconds while the clock reads a real time, none before the Matter
// epoch (the threshold of GetClock_RealTime,
// src/platform/Linux/SystemTimeSupport.cpp:53-63 at 043d5633). A
// NoTimeGranularity is no source.
func (t *TimeSynchronization) platformTime() (timesyncdef.TimeSourceEnum, timesyncdef.GranularityEnum) {
	if f := t.cfg.PlatformTime; f != nil {
		if src, gran := f(); gran != timesyncdef.GranularityNoTimeGranularity {
			return src, gran
		}
		return timesyncdef.TimeSourceNone, timesyncdef.GranularityNoTimeGranularity
	}
	if _, ok := utcOf(t.clock.Load()); ok {
		return timesyncdef.TimeSourceMixedNtp, timesyncdef.GranularityMillisecondsGranularity
	}
	return timesyncdef.TimeSourceNone, timesyncdef.GranularityNoTimeGranularity
}

// quality is the node's UTC state: the adopted one, else the platform
// source's with no offset.
func (t *TimeSynchronization) quality() timeSyncUTC {
	if st := t.utc.Load(); st != nil && st.adopted {
		return *st
	}
	src, gran := t.platformTime()
	return timeSyncUTC{granularity: gran, source: src}
}

// setUTCLocked is connectedhomeip's SetUTCTime
// (TimeSynchronizationCluster.cpp:858-875 at 043d5633) over the offset:
// the node's UTC becomes utcTime (Matter epoch microseconds) with gran
// and src, and UTCTime, Granularity and TimeSource are reported. A time
// whose seconds exceed 32 bits is refused, as UpdateUTCTime refuses it
// (:74-86). t.mu is held.
func (t *TimeSynchronization) setUTCLocked(ctx context.Context, utcTime uint64, gran timesyncdef.GranularityEnum, src timesyncdef.TimeSourceEnum, p *pending) error {
	if utcTime/1_000_000 > math.MaxUint32 {
		return errTimeSyncUTCRange
	}
	t.adoptLocked(ctx, time.UnixMicro(int64(utcTime)+matterEpochOffsetSec*1_000_000), gran, src, p) //nolint:gosec // bounded above
	return nil
}

// adoptLocked makes at the node's UTC now, with gran and src, and runs
// the server when it does not run yet ([TimeSynchronization.runLocked]),
// so the transitions are timed against the new UTC; t.mu is held.
func (t *TimeSynchronization) adoptLocked(ctx context.Context, at time.Time, gran timesyncdef.GranularityEnum, src timesyncdef.TimeSourceEnum, p *pending) {
	before := t.quality()
	t.utc.Store(&timeSyncUTC{offset: at.Sub(t.now()), granularity: gran, source: src, adopted: true})
	// UTCTime runs on with the clock: a read computes it.
	p.changes.Add(nil, []datatype.AttributeID{timeSyncAttrUTCTime})
	if before.granularity != gran {
		p.changed(contract.AttributeValue{ID: timeSyncAttrGranularity, New: uint8(gran), Old: uint8(before.granularity), HasOld: true})
	}
	if before.source != src && t.inst.Serves(timesyncdef.AttrTimeSource) {
		p.changed(contract.AttributeValue{ID: timesyncdef.AttrTimeSource, New: uint8(src), Old: uint8(before.source), HasOld: true})
	}
	// The transitions lie at other distances from the new UTC.
	t.runLocked(ctx, p)
	t.settledAt = 0
	t.armTransitionLocked()
}

// AttachTimePeerReader gives the server the node's reader of the trusted
// time source's node when its configuration
// ([TimeSynchronizationConfig].PeerReader) names none; the node calls it
// with its client stack. A configured reader stays.
func (t *TimeSynchronization) AttachTimePeerReader(r TimePeerReader) {
	t.client.mu.Lock()
	defer t.client.mu.Unlock()
	if t.client.reader == nil {
		t.client.reader = r
	}
}

// peerReader is the reader the trusted time source is read through.
func (t *TimeSynchronization) peerReader() TimePeerReader {
	if t.cfg.PeerReader != nil {
		return t.cfg.PeerReader
	}
	t.client.mu.Lock()
	defer t.client.mu.Unlock()
	return t.client.reader
}

// Start is connectedhomeip's server-ready event (OnPlatformEventFn,
// TimeSynchronizationCluster.cpp:558-571 at 043d5633): without a
// granularity the server asks for the time — the trusted time source's
// node, then the default NTP server — and emits TimeFailure when neither
// gives it. A new trusted time source asks again while the node has no
// time (SetTrustedTimeSource, :573-595). ctx bounds every attempt until
// [TimeSynchronization.Stop]; the attempts run in their own goroutine.
func (t *TimeSynchronization) Start(ctx context.Context) {
	// The attempts read the trusted time source and DefaultNTP: the stored
	// state is loaded first, when MatterStart has not loaded it yet.
	t.mu.Lock()
	if !t.loaded {
		t.loadLocked(ctx)
	}
	t.mu.Unlock()
	t.client.mu.Lock()
	if t.client.ctx != nil {
		t.client.mu.Unlock()
		return
	}
	t.client.ctx, t.client.cancel = context.WithCancel(ctx)
	t.client.mu.Unlock()
	t.requestTime()
}

// Stop ends the attempts and waits for the one in flight until ctx ends, which
// is the error: a [TimePeerReader] or [NTPClient] that does not end with its
// context then still runs. Idempotent: a later Stop waits again.
func (t *TimeSynchronization) Stop(ctx context.Context) error {
	t.client.mu.Lock()
	if t.client.cancel != nil {
		t.client.cancel()
	}
	t.client.ctx, t.client.cancel = nil, nil
	t.client.mu.Unlock()
	if err := t.client.work.Wait(ctx); err != nil {
		return fmt.Errorf("core: TimeSynchronization: stop: an attempt to get the time still runs: %w", err)
	}
	return nil
}

// requestTime starts an attempt while the node has no time
// (TimeSynchronizationCluster.cpp:562-567, TimeSynchronizationCluster.cpp:586-589); one in flight runs once more instead.
//
//nolint:contextcheck // the attempts run under the client's own context by design
func (t *TimeSynchronization) requestTime() {
	if t.quality().granularity != timesyncdef.GranularityNoTimeGranularity {
		return
	}
	t.client.mu.Lock()
	defer t.client.mu.Unlock()
	if t.client.ctx == nil {
		return
	}
	if t.client.running {
		t.client.again = true
		return
	}
	t.client.running = true
	ctx := t.client.ctx
	_ = t.client.work.Go(func() { t.runAttempts(ctx) }) // never closed: Go refuses nothing
}

// runAttempts runs attempts until none is asked for.
func (t *TimeSynchronization) runAttempts(ctx context.Context) {
	for {
		if t.quality().granularity == timesyncdef.GranularityNoTimeGranularity {
			observe.Contain(nil, "matter.timesync.panic", "attempt", func() { t.attemptToGetTime(ctx) })
		}
		t.client.mu.Lock()
		if !t.client.again || ctx.Err() != nil {
			t.client.running, t.client.again = false, false
			t.client.mu.Unlock()
			return
		}
		t.client.again = false
		t.client.mu.Unlock()
	}
}

// attemptToGetTime is connectedhomeip's AttemptToGetTime past the
// platform source, which [TimeSynchronization.quality] reads live: the
// trusted time source's node, else the NTP fallback (TimeSynchronizationCluster.cpp:543-556).
func (t *TimeSynchronization) attemptToGetTime(ctx context.Context) {
	if t.timeFromTrustedNode(ctx) {
		return
	}
	if ctx.Err() != nil {
		return
	}
	t.fallbackNTP(ctx)
}

// timeFromTrustedNode is connectedhomeip's
// AttemptToGetTimeFromTrustedNode and its read (TimeSynchronizationCluster.cpp:527-541, TimeSynchronizationCluster.cpp:401-493): the
// root endpoint's UTCTime and Granularity read from the trusted time
// source's node and fabric — the root, not the source's endpoint, as chip
// reads kRootEndpointId (TimeSynchronizationCluster.cpp:405-406); a value that does not decode is null
// or NoTimeGranularity (TimeSynchronizationCluster.cpp:447-458). With both, the node's UTC is set with
// a conservative granularity — minutes for a minutes or seconds source,
// seconds for a finer one, for the network delay (ourGranularity, TimeSynchronizationCluster.cpp:470-479) — and
// TimeSource NodeTimeCluster (TimeSynchronizationCluster.cpp:481). False sends the attempt to the NTP
// fallback: no TSC feature (TimeSynchronizationCluster.cpp:538-539), no source (TimeSynchronizationCluster.cpp:537), no reader or a
// failed read (TimeSynchronizationCluster.cpp:430-434), or no usable time (TimeSynchronizationCluster.cpp:488-491).
func (t *TimeSynchronization) timeFromTrustedNode(ctx context.Context) bool {
	if !t.has(timesyncdef.FeatureTimeSyncClient) {
		return false
	}
	tts, ok := t.TrustedTimeSource()
	if !ok {
		return false
	}
	reader := t.peerReader()
	if reader == nil {
		t.logger().InfoContext(ctx, "matter.timesync.trusted_source_unreachable", slog.String("reason", "no peer reader"))
		return false
	}
	utcPath := timeSyncRootPath(timeSyncAttrUTCTime)
	granPath := timeSyncRootPath(timeSyncAttrGranularity)
	rctx, cancel := clock.WithTimeout(ctx, t.clock.Load(), TimeSyncAttemptTimeout)
	vals, err := reader.ReadPeerAttributes(rctx, tts.FabricIndex, tts.NodeId, []im.ConcreteAttributePath{utcPath, granPath})
	cancel()
	if err != nil {
		t.logger().InfoContext(ctx, "matter.timesync.trusted_source_unreachable", slog.String("reason", err.Error()))
		return false
	}
	var utc spec.Nullable[uint64]
	utc.Null = true
	if v, ok := vals[utcPath]; ok {
		if d, err := spec.DecodeNullable(spec.DecodeUint[uint64](64))(v); err == nil {
			utc = d
		}
	}
	gran := timesyncdef.GranularityNoTimeGranularity
	if v, ok := vals[granPath]; ok {
		if d, err := spec.DecodeUint[timesyncdef.GranularityEnum](8)(v); err == nil {
			gran = d
		}
	}
	if utc.Null || gran == timesyncdef.GranularityNoTimeGranularity {
		return false
	}
	ours := timesyncdef.GranularitySecondsGranularity
	if gran == timesyncdef.GranularityMinutesGranularity || gran == timesyncdef.GranularitySecondsGranularity {
		ours = timesyncdef.GranularityMinutesGranularity
	}
	var p pending
	st := t.changes.Lock(&t.mu)
	if err := t.setUTCLocked(ctx, utc.Value, ours, timesyncdef.TimeSourceNodeTimeCluster, &p); err != nil {
		st.Unlock()
		return false
	}
	t.flush(ctx, st, contract.OriginHostSet, &p)
	return true
}

// timeSyncRootPath is the concrete request path of a TimeSynchronization
// attribute on the root endpoint (readPaths, TimeSynchronizationCluster.cpp:405-406).
func timeSyncRootPath(attrID datatype.AttributeID) im.ConcreteAttributePath {
	return im.ConcreteAttributePath{
		Endpoint: 0, Cluster: timeSyncClusterID, Attribute: attrID,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}
}

// fallbackNTP is connectedhomeip's AttemptToGetFallbackNTPTimeFromDelegate
// and its completion (TimeSynchronizationCluster.cpp:379-398, OnFallbackNTPCompletionFn TimeSynchronizationCluster.cpp:512-525): no DefaultNTP or an
// empty one, which names no server, no NTPClient
// (the delegate's default answers not implemented,
// time-synchronization-delegate.h:95-99) or a failed query emits
// TimeFailure; a time sets the node's UTC with milliseconds and
// TimeSource NonMatterSNTP. A time before the Matter epoch or past
// epoch-s counts as a failed query.
func (t *TimeSynchronization) fallbackNTP(ctx context.Context) {
	server, ok := t.DefaultNTP()
	if !ok || server == "" || t.cfg.NTPClient == nil {
		t.emitTimeFailure(ctx)
		return
	}
	qctx, cancel := clock.WithTimeout(ctx, t.clock.Load(), TimeSyncAttemptTimeout)
	at, err := t.cfg.NTPClient.QueryTime(qctx, server)
	cancel()
	if err == nil {
		if s := at.Unix() - matterEpochOffsetSec; s < 0 || s > math.MaxUint32 {
			err = errTimeSyncUTCRange
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			t.logger().InfoContext(ctx, "matter.timesync.ntp_failed", slog.String("host", server), slog.String("reason", err.Error()))
			t.emitTimeFailure(ctx)
		}
		return
	}
	var p pending
	st := t.changes.Lock(&t.mu)
	t.adoptLocked(ctx, at, timesyncdef.GranularityMillisecondsGranularity, timesyncdef.TimeSourceNonMatterSntp, &p)
	t.flush(ctx, st, contract.OriginHostSet, &p)
}

// emitTimeFailure is connectedhomeip's EmitTimeFailureEvent
// (TimeSynchronizationCluster.cpp:143-153 at 043d5633) on the root
// endpoint.
func (t *TimeSynchronization) emitTimeFailure(ctx context.Context) {
	t.emit(ctx, timesyncdef.EventTimeFailure, timesyncdef.TimeFailureEvent{})
}
