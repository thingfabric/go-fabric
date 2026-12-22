// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"encoding/json"
	"log/slog"
	"math"

	"thingfabric.dev/go-fabric/thread"
)

// The OTBR /diagnostics record translated into a
// [thread.DiagnosticResponse], after matter.js
// packages/thread-br-client/src/otbr-rest/translation.ts at effbe2151 — the
// records the ThreadNetworkDiagnostics server reads: the extended address,
// RLOC16, mode, Route64, leader data, MAC and MLE counters, child table and
// Thread version. Connectivity, network data, the IPv6 addresses, the
// channel pages and the vendor strings matter.js also translates are left
// out; nothing the module serves reads them.

// timeoutExpMin is the child timeout exponent's floor
// (translation.ts:22).
const timeoutExpMin = 4

// readMode is translateMode (translation.ts:66-72): a flag is set when its
// number is not 0.
func readMode(f *fields) thread.Mode {
	return thread.Mode{
		RxOnWhenIdle:     f.uint("rxOnWhenIdle", math.MaxUint32) != 0,
		FullThreadDevice: f.uint("deviceType", math.MaxUint32) != 0,
		FullNetworkData:  f.uint("networkData", math.MaxUint32) != 0,
	}
}

// readRoute is translateRoute (translation.ts:94-114).
func readRoute(f *fields) thread.Route64 {
	r := thread.Route64{IDSequence: uint8(f.uint("idSequence", math.MaxUint8))} //nolint:gosec // bounded
	for _, e := range f.list("routeData") {
		u := func(key string) uint8 { return uint8(e.uint(key, math.MaxUint8)) } //nolint:gosec // bounded
		r.Entries = append(r.Entries, thread.Route64Entry{
			RouterID: u("routeId"), LinkQualityOut: u("linkQualityOut"), LinkQualityIn: u("linkQualityIn"), RouteCost: u("routeCost"),
		})
	}
	return r
}

// readLeaderData reads a leader record (OtbrRestClient.ts:189-196, :338-351).
func readLeaderData(f *fields) thread.LeaderData {
	u := func(key string) uint8 { return uint8(f.uint(key, math.MaxUint8)) } //nolint:gosec // bounded
	return thread.LeaderData{
		PartitionID: uint32(f.uint("partitionId", math.MaxUint32)), //nolint:gosec // bounded
		Weighting:   u("weighting"), DataVersion: u("dataVersion"), StableDataVersion: u("stableDataVersion"), LeaderRouterID: u("leaderRouterId"),
	}
}

// readMacCounters is translateMacCounters (translation.ts:126-138).
func readMacCounters(f *fields) thread.MacCounters {
	u := func(key string) uint32 { return uint32(f.uint(key, math.MaxUint32)) } //nolint:gosec // bounded
	return thread.MacCounters{
		IfInUnknownProtos: u("ifInUnknownProtos"), IfInErrors: u("ifInErrors"), IfOutErrors: u("ifOutErrors"),
		IfInUcastPkts: u("ifInUcastPkts"), IfInBroadcastPkts: u("ifInBroadcastPkts"), IfInDiscards: u("ifInDiscards"),
		IfOutUcastPkts: u("ifOutUcastPkts"), IfOutBroadcastPkts: u("ifOutBroadcastPkts"), IfOutDiscards: u("ifOutDiscards"),
	}
}

// readMleCounters is translateMleCounters (translation.ts:162-183): the
// OTBR names MLE counters differently from the record's fields
// (radioDisabledCount is disabledRole, totalTrackingTime trackedTime, …).
func readMleCounters(f *fields) thread.MleCounters {
	u := func(key string) uint16 { return uint16(f.uint(key, math.MaxUint16)) } //nolint:gosec // bounded
	return thread.MleCounters{
		DisabledRole:                  u("radioDisabledCount"),
		DetachedRole:                  u("detachedRoleCount"),
		ChildRole:                     u("childRoleCount"),
		RouterRole:                    u("routerRoleCount"),
		LeaderRole:                    u("leaderRoleCount"),
		AttachAttempts:                u("attachAttemptsCount"),
		PartitionIDChanges:            u("partIdChangesCount"),
		BetterPartitionAttachAttempts: u("betterPartIdAttachAttemptsCount"),
		ParentChanges:                 u("newParentCount"),
		TrackedTime:                   f.uint64("totalTrackingTime"),
		DisabledTime:                  f.uint64("radioDisabledTime"),
		DetachedTime:                  f.uint64("detachedRoleTime"),
		ChildTime:                     f.uint64("childRoleTime"),
		RouterTime:                    f.uint64("routerRoleTime"),
		LeaderTime:                    f.uint64("leaderRoleTime"),
	}
}

// readChildTable is translateChildTable (translation.ts:185-209): the
// timeout in seconds is 2^(exponent-4), the exponent floored at 4; the
// OTBR leaves out the incoming link quality, 0 as OpenThread's default.
func readChildTable(f *fields) []thread.ChildTableEntry {
	children := f.list("childTable")
	out := make([]thread.ChildTableEntry, 0, len(children))
	for _, e := range children {
		exp := e.uint("timeout", timeoutExpMin+31)
		out = append(out, thread.ChildTableEntry{
			TimeoutExponent: uint8(exp),                                             //nolint:gosec // bounded
			TimeoutSeconds:  uint32(1) << (max(exp, timeoutExpMin) - timeoutExpMin), //nolint:gosec // bounded
			ChildID:         uint16(e.uint("childId", math.MaxUint16)),              //nolint:gosec // bounded
			Mode:            readMode(e.object("mode")),
		})
	}
	return out
}

// optional reads a part of a record and keeps it only when it reads whole —
// one node's malformed record must not abort the mesh view (optionalField,
// translation.ts:26-38).
func optional[T any](log *slog.Logger, rec object, where string, fn func(*fields) T) (T, bool) {
	v, err := read(rec, where, fn)
	if err != nil {
		log.Debug("otbr.diagnostics.field_skipped", slog.String("field", where), slog.Any("err", err))
		var none T
		return none, false
	}
	return v, true
}

// optionalRecord is [optional] of the object key, nil when rec has none.
func optionalRecord[T any](log *slog.Logger, rec object, key string, fn func(*fields) T) *T {
	if part, ok := asObject(rec.get(key)); ok {
		if v, ok := optional(log, part, key, fn); ok {
			return &v
		}
	}
	return nil
}

// translateEntry types one /diagnostics entry (translateNodeJson,
// translation.ts:264-377); ok is false for one that is not an object. A
// field the entry does not carry, or carries in an unexpected shape, stays
// nil, the latter logged on log at debug level.
func translateEntry(entry json.RawMessage, log *slog.Logger) (out thread.DiagnosticResponse, ok bool) {
	rec, ok := asObject(entry)
	if !ok {
		return out, false
	}
	if _, ok := asString(rec.get("extAddress")); ok { // translation.ts:276-279
		out.ExtMACAddress, _ = optional(log, rec, "extAddress", func(f *fields) []byte { return f.hex("extAddress", 8) })
	}
	if r, ok := parseRloc16(rec.get("rloc16")); ok { // translation.ts:281-282
		out.Rloc16 = &r
	}
	out.Mode = optionalRecord(log, rec, "mode", readMode)                      // translation.ts:284-285
	out.Route64 = optionalRecord(log, rec, "route", readRoute)                 // translation.ts:295-296
	out.LeaderData = optionalRecord(log, rec, "leaderData", readLeaderData)    // translation.ts:298-300
	out.MacCounters = optionalRecord(log, rec, "macCounters", readMacCounters) // translation.ts:327-329
	out.MleCounters = optionalRecord(log, rec, "mleCounters", readMleCounters) // translation.ts:331-333
	if _, ok := asList(rec.get("childTable")); ok {                            // translation.ts:335-337
		out.ChildTable, _ = optional(log, rec, "childTable", readChildTable)
	}
	if v, ok := asUint(rec.get("version"), math.MaxUint16); ok { // translation.ts:352-353
		out.Version = new(uint16(v)) //nolint:gosec // G115: bounded by asUint
	}
	return out, true
}
