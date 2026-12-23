// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/otbr-rest/translation.ts (matter.js) — pin lifts are followed function by function.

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

// wireMode is a mode record; a flag is set when its number is not 0
// (translateMode, translation.ts:66-72).
type wireMode struct {
	RxOnWhenIdle integer[uint32] `json:"rxOnWhenIdle"`
	DeviceType   integer[uint32] `json:"deviceType"`
	NetworkData  integer[uint32] `json:"networkData"`
}

func (w wireMode) mode() thread.Mode {
	return thread.Mode{
		RxOnWhenIdle:     w.RxOnWhenIdle.value != 0,
		FullThreadDevice: w.DeviceType.value != 0,
		FullNetworkData:  w.NetworkData.value != 0,
	}
}

// wireRoute is a Route64 record (translateRoute, translation.ts:94-114).
type wireRoute struct {
	IDSequence integer[uint8]      `json:"idSequence"`
	RouteData  records[wireRouter] `json:"routeData"`
}

type wireRouter struct {
	RouteID        integer[uint8] `json:"routeId"`
	LinkQualityOut integer[uint8] `json:"linkQualityOut"`
	LinkQualityIn  integer[uint8] `json:"linkQualityIn"`
	RouteCost      integer[uint8] `json:"routeCost"`
}

func (w wireRoute) route64() thread.Route64 {
	r := thread.Route64{IDSequence: w.IDSequence.value}
	for _, e := range w.RouteData.value {
		r.Entries = append(r.Entries, thread.Route64Entry{
			RouterID:       e.RouteID.value,
			LinkQualityOut: e.LinkQualityOut.value,
			LinkQualityIn:  e.LinkQualityIn.value,
			RouteCost:      e.RouteCost.value,
		})
	}
	return r
}

// wireLeaderData is a leader record (OtbrRestClient.ts:189-196, :338-351).
type wireLeaderData struct {
	PartitionID       integer[uint32] `json:"partitionId"`
	Weighting         integer[uint8]  `json:"weighting"`
	DataVersion       integer[uint8]  `json:"dataVersion"`
	StableDataVersion integer[uint8]  `json:"stableDataVersion"`
	LeaderRouterID    integer[uint8]  `json:"leaderRouterId"`
}

func (w wireLeaderData) leaderData() thread.LeaderData {
	return thread.LeaderData{
		PartitionID:       w.PartitionID.value,
		Weighting:         w.Weighting.value,
		DataVersion:       w.DataVersion.value,
		StableDataVersion: w.StableDataVersion.value,
		LeaderRouterID:    w.LeaderRouterID.value,
	}
}

// wireMacCounters is a MAC counter record (translateMacCounters,
// translation.ts:126-138).
type wireMacCounters struct {
	IfInUnknownProtos  integer[uint32] `json:"ifInUnknownProtos"`
	IfInErrors         integer[uint32] `json:"ifInErrors"`
	IfOutErrors        integer[uint32] `json:"ifOutErrors"`
	IfInUcastPkts      integer[uint32] `json:"ifInUcastPkts"`
	IfInBroadcastPkts  integer[uint32] `json:"ifInBroadcastPkts"`
	IfInDiscards       integer[uint32] `json:"ifInDiscards"`
	IfOutUcastPkts     integer[uint32] `json:"ifOutUcastPkts"`
	IfOutBroadcastPkts integer[uint32] `json:"ifOutBroadcastPkts"`
	IfOutDiscards      integer[uint32] `json:"ifOutDiscards"`
}

func (w wireMacCounters) macCounters() thread.MacCounters {
	return thread.MacCounters{
		IfInUnknownProtos:  w.IfInUnknownProtos.value,
		IfInErrors:         w.IfInErrors.value,
		IfOutErrors:        w.IfOutErrors.value,
		IfInUcastPkts:      w.IfInUcastPkts.value,
		IfInBroadcastPkts:  w.IfInBroadcastPkts.value,
		IfInDiscards:       w.IfInDiscards.value,
		IfOutUcastPkts:     w.IfOutUcastPkts.value,
		IfOutBroadcastPkts: w.IfOutBroadcastPkts.value,
		IfOutDiscards:      w.IfOutDiscards.value,
	}
}

// wireMleCounters is an MLE counter record under the OTBR's names, which are
// not the diagnostic record's (translateMleCounters, translation.ts:162-183).
type wireMleCounters struct {
	RadioDisabledCount             integer[uint16] `json:"radioDisabledCount"`
	DetachedRoleCount              integer[uint16] `json:"detachedRoleCount"`
	ChildRoleCount                 integer[uint16] `json:"childRoleCount"`
	RouterRoleCount                integer[uint16] `json:"routerRoleCount"`
	LeaderRoleCount                integer[uint16] `json:"leaderRoleCount"`
	AttachAttemptsCount            integer[uint16] `json:"attachAttemptsCount"`
	PartIDChangesCount             integer[uint16] `json:"partIdChangesCount"`
	BetterPartIDAttachAttemptCount integer[uint16] `json:"betterPartIdAttachAttemptsCount"`
	NewParentCount                 integer[uint16] `json:"newParentCount"`
	TotalTrackingTime              counter         `json:"totalTrackingTime"`
	RadioDisabledTime              counter         `json:"radioDisabledTime"`
	DetachedRoleTime               counter         `json:"detachedRoleTime"`
	ChildRoleTime                  counter         `json:"childRoleTime"`
	RouterRoleTime                 counter         `json:"routerRoleTime"`
	LeaderRoleTime                 counter         `json:"leaderRoleTime"`
}

func (w wireMleCounters) mleCounters() thread.MleCounters {
	return thread.MleCounters{
		DisabledRole:                  w.RadioDisabledCount.value,
		DetachedRole:                  w.DetachedRoleCount.value,
		ChildRole:                     w.ChildRoleCount.value,
		RouterRole:                    w.RouterRoleCount.value,
		LeaderRole:                    w.LeaderRoleCount.value,
		AttachAttempts:                w.AttachAttemptsCount.value,
		PartitionIDChanges:            w.PartIDChangesCount.value,
		BetterPartitionAttachAttempts: w.BetterPartIDAttachAttemptCount.value,
		ParentChanges:                 w.NewParentCount.value,
		TrackedTime:                   w.TotalTrackingTime.value,
		DisabledTime:                  w.RadioDisabledTime.value,
		DetachedTime:                  w.DetachedRoleTime.value,
		ChildTime:                     w.ChildRoleTime.value,
		RouterTime:                    w.RouterRoleTime.value,
		LeaderTime:                    w.LeaderRoleTime.value,
	}
}

// wireChild is a child table entry (translateChildTable,
// translation.ts:185-209).
type wireChild struct {
	Timeout childTimeout     `json:"timeout"`
	ChildID integer[uint16]  `json:"childId"`
	Mode    record[wireMode] `json:"mode"`
}

// childTimeout is a child's timeout exponent, at most the one whose timeout a
// uint32 of seconds holds.
type childTimeout struct{ integer[uint8] }

func (c *childTimeout) UnmarshalJSON(raw []byte) error {
	err := c.integer.UnmarshalJSON(raw)
	c.ok = c.ok && c.value <= timeoutExpMin+31
	return err
}

// entry is the record's form of the child: the timeout in seconds is
// 2^(exponent-4), the exponent floored at 4; the OTBR leaves out the incoming
// link quality, 0 as OpenThread's default.
func (w wireChild) entry() thread.ChildTableEntry {
	return thread.ChildTableEntry{
		TimeoutExponent: w.Timeout.value,
		TimeoutSeconds:  uint32(1) << (max(w.Timeout.value, timeoutExpMin) - timeoutExpMin),
		ChildID:         w.ChildID.value,
		Mode:            w.Mode.value.mode(),
	}
}

// wireNodeDiagnostics is one /diagnostics entry. Every member is raw: an
// entry may lack each of them, and one it carries in an unexpected shape
// costs that member alone.
type wireNodeDiagnostics struct {
	ExtAddress  json.RawMessage `json:"extAddress"`
	Rloc16      json.RawMessage `json:"rloc16"`
	Mode        json.RawMessage `json:"mode"`
	Route       json.RawMessage `json:"route"`
	LeaderData  json.RawMessage `json:"leaderData"`
	MacCounters json.RawMessage `json:"macCounters"`
	MleCounters json.RawMessage `json:"mleCounters"`
	ChildTable  json.RawMessage `json:"childTable"`
	Version     json.RawMessage `json:"version"`
}

// logSkipped logs a member an entry carries in an unexpected shape: one
// node's malformed record must not abort the mesh view (optionalField,
// translation.ts:26-38).
func logSkipped(log *slog.Logger, member string, err error) {
	log.Debug("otbr.diagnostics.field_skipped", slog.String("field", member), slog.Any("err", err))
}

// part is the member raw of an entry, an object read into the wire struct W
// and handed to convert; nil when the entry has none, or a malformed one,
// which is logged.
func part[W, R any](log *slog.Logger, member string, raw json.RawMessage, convert func(W) R) *R {
	w, ok := asRecord[W](raw)
	if !ok {
		return nil
	}
	if err := checkFields(member, w); err != nil {
		logSkipped(log, member, err)
		return nil
	}
	return new(convert(w))
}

// translateEntry types one /diagnostics entry (translateNodeJson,
// translation.ts:264-377); ok is false for one that is not an object. A
// field the entry does not carry, or carries in an unexpected shape, stays
// nil, the latter logged on log at debug level.
func translateEntry(entry json.RawMessage, log *slog.Logger) (out thread.DiagnosticResponse, ok bool) {
	w, ok := asRecord[wireNodeDiagnostics](entry)
	if !ok {
		return out, false
	}
	if s, ok := asString(w.ExtAddress); ok { // translation.ts:276-279
		b, err := parseHexBytes(s, "extAddress", 8)
		if err != nil {
			logSkipped(log, "extAddress", err)
		}
		out.ExtMACAddress = b
	}
	if r, ok := parseRloc16(w.Rloc16); ok { // translation.ts:281-282
		out.Rloc16 = &r
	}
	out.Mode = part(log, "mode", w.Mode, wireMode.mode)                                    // translation.ts:284-285
	out.Route64 = part(log, "route", w.Route, wireRoute.route64)                           // translation.ts:295-296
	out.LeaderData = part(log, "leaderData", w.LeaderData, wireLeaderData.leaderData)      // translation.ts:298-300
	out.MacCounters = part(log, "macCounters", w.MacCounters, wireMacCounters.macCounters) // translation.ts:327-329
	out.MleCounters = part(log, "mleCounters", w.MleCounters, wireMleCounters.mleCounters) // translation.ts:331-333
	if _, ok := asList(w.ChildTable); ok {                                                 // translation.ts:335-337
		out.ChildTable = childTable(log, w.ChildTable)
	}
	if v, ok := asUint(w.Version, math.MaxUint16); ok { // translation.ts:352-353
		out.Version = new(uint16(v)) //nolint:gosec // G115: bounded by asUint
	}
	return out, true
}

// childTable is an entry's child table, nil and logged when a child in it is
// malformed.
func childTable(log *slog.Logger, raw json.RawMessage) []thread.ChildTableEntry {
	var children records[wireChild]
	_ = children.UnmarshalJSON(raw) // check says what is wrong
	if err := children.check("diagnostics", "childTable"); err != nil {
		logSkipped(log, "childTable", err)
		return nil
	}
	out := make([]thread.ChildTableEntry, 0, len(children.value))
	for _, c := range children.value {
		out = append(out, c.entry())
	}
	return out
}
