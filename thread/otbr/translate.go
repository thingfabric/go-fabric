// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/otbr-rest/translation.ts (matter.js) — pin lifts are followed function by function.

package otbr

import (
	"encoding/json"
	"log/slog"
	"net/netip"
	"strings"

	"thingfabric.dev/go-fabric/thread"
)

// The OTBR /diagnostics record translated into a
// [thread.DiagnosticResponse], after matter.js
// packages/thread-br-client/src/otbr-rest/translation.ts at 2fc8945be: every
// record the REST API carries. The child IPv6 addresses, the router
// neighbours and the unknown TLVs are not among them.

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

// wireConnectivity is a connectivity record, all nine members required
// (translateConnectivity, translation.ts:80-92).
type wireConnectivity struct {
	ParentPriority   sign            `json:"parentPriority"`
	LinkQuality3     integer[uint8]  `json:"linkQuality3"`
	LinkQuality2     integer[uint8]  `json:"linkQuality2"`
	LinkQuality1     integer[uint8]  `json:"linkQuality1"`
	LeaderCost       integer[uint8]  `json:"leaderCost"`
	IDSequence       integer[uint8]  `json:"idSequence"`
	ActiveRouters    integer[uint8]  `json:"activeRouters"`
	SEDBufferSize    integer[uint16] `json:"sedBufferSize"`
	SEDDatagramCount integer[uint8]  `json:"sedDatagramCount"`
}

func (w wireConnectivity) connectivity() thread.Connectivity {
	return thread.Connectivity{
		ParentPriority:   w.ParentPriority.value,
		LinkQuality3:     w.LinkQuality3.value,
		LinkQuality2:     w.LinkQuality2.value,
		LinkQuality1:     w.LinkQuality1.value,
		LeaderCost:       w.LeaderCost.value,
		IDSequence:       w.IDSequence.value,
		ActiveRouters:    w.ActiveRouters.value,
		SEDBufferSize:    w.SEDBufferSize.value,
		SEDDatagramCount: w.SEDDatagramCount.value,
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
	ExtAddress   json.RawMessage `json:"extAddress"`
	Rloc16       json.RawMessage `json:"rloc16"`
	Mode         json.RawMessage `json:"mode"`
	Timeout      json.RawMessage `json:"timeout"`
	Connectivity json.RawMessage `json:"connectivity"`
	Route        json.RawMessage `json:"route"`
	LeaderData   json.RawMessage `json:"leaderData"`
	NetworkData  json.RawMessage `json:"networkData"`
	// The IPv6 addresses have another name since 2024.
	IPv6Addresses      json.RawMessage `json:"ipv6Addresses"`
	IP6AddressList     json.RawMessage `json:"ip6AddressList"`
	MacCounters        json.RawMessage `json:"macCounters"`
	MleCounters        json.RawMessage `json:"mleCounters"`
	BatteryLevel       json.RawMessage `json:"batteryLevel"`
	SupplyVoltage      json.RawMessage `json:"supplyVoltage"`
	ChildTable         json.RawMessage `json:"childTable"`
	ChannelPages       json.RawMessage `json:"channelPages"`
	MaxChildTimeout    json.RawMessage `json:"maxChildTimeout"`
	EUI64              json.RawMessage `json:"eui64"`
	Version            json.RawMessage `json:"version"`
	VendorName         json.RawMessage `json:"vendorName"`
	VendorModel        json.RawMessage `json:"vendorModel"`
	VendorSwVersion    json.RawMessage `json:"vendorSwVersion"`
	ThreadStackVersion json.RawMessage `json:"threadStackVersion"`
	VendorAppURL       json.RawMessage `json:"vendorAppUrl"`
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
	out.ExtMACAddress = hexField(log, "extAddress", w.ExtAddress, 8) // translation.ts:276-279
	if r, ok := parseRloc16(w.Rloc16); ok {                          // translation.ts:281-282
		out.Rloc16 = &r
	}
	out.Mode = part(log, "mode", w.Mode, wireMode.mode)     // translation.ts:284-285
	out.Timeout = number[uint32](log, "timeout", w.Timeout) // translation.ts:287-288
	out.Connectivity = part(log, "connectivity", w.Connectivity, wireConnectivity.connectivity)
	out.Route64 = part(log, "route", w.Route, wireRoute.route64)                      // translation.ts:295-296
	out.LeaderData = part(log, "leaderData", w.LeaderData, wireLeaderData.leaderData) // translation.ts:298-300
	if b := hexField(log, "networkData", w.NetworkData, 0); b != nil {                // translation.ts:302-307
		out.NetworkData = new(thread.DecodeNetworkData(b))
	}
	out.IPv6Addresses = ipv6Addresses(log, w)
	out.MacCounters = part(log, "macCounters", w.MacCounters, wireMacCounters.macCounters) // translation.ts:327-329
	out.MleCounters = part(log, "mleCounters", w.MleCounters, wireMleCounters.mleCounters) // translation.ts:331-333
	if _, ok := asList(w.ChildTable); ok {                                                 // translation.ts:335-337
		out.ChildTable = childTable(log, w.ChildTable)
	}
	out.ChannelPages = hexField(log, "channelPages", w.ChannelPages, 0) // translation.ts:339-344
	out.MaxChildTimeout = number[uint32](log, "maxChildTimeout", w.MaxChildTimeout)
	out.EUI64 = hexField(log, "eui64", w.EUI64, 8)
	out.Version = number[uint16](log, "version", w.Version) // translation.ts:352-353
	out.VendorName = optionalText(w.VendorName)
	out.VendorModel = optionalText(w.VendorModel)
	out.VendorSwVersion = optionalText(w.VendorSwVersion)
	out.ThreadStackVersion = optionalText(w.ThreadStackVersion)
	out.VendorAppURL = optionalText(w.VendorAppURL)
	out.BatteryLevel = number[uint8](log, "batteryLevel", w.BatteryLevel) // translation.ts:370-374
	out.SupplyVoltage = number[uint16](log, "supplyVoltage", w.SupplyVoltage)
	return out, true
}

// hexField is a member of size hex bytes, of any number of them when size is
// 0; nil when the entry has none, or a malformed one, which is logged.
func hexField(log *slog.Logger, member string, raw json.RawMessage, size int) []byte {
	s, ok := asString(raw)
	if !ok {
		return nil
	}
	b, err := parseHexBytes(s, member, size)
	if err != nil {
		logSkipped(log, member, err)
		return nil
	}
	return b
}

// number is a member that is a number; one that is no T is logged and left
// out.
func number[T uint8 | uint16 | uint32](log *slog.Logger, member string, raw json.RawMessage) *T {
	if _, ok := asNumber(raw); !ok {
		return nil
	}
	n, ok := asUint(raw, uint64(^T(0)))
	if !ok {
		logSkipped(log, member, protocolError("%s: %s is out of range", member, raw))
		return nil
	}
	return new(T(n))
}

// optionalText is a member that is a string, nil without one.
func optionalText(raw json.RawMessage) *string {
	s, ok := asString(raw)
	if !ok {
		return nil
	}
	return &s
}

// ipv6Addresses is an entry's address list under the name its build gives it
// (translation.ts:309-325), nil when it has none or an entry of it is not an
// address.
func ipv6Addresses(log *slog.Logger, w wireNodeDiagnostics) []netip.Addr {
	member, raw := "ipv6Addresses", w.IPv6Addresses
	if len(raw) == 0 || string(raw) == "null" {
		member, raw = "ip6AddressList", w.IP6AddressList
	}
	list, ok := asList(raw)
	if !ok {
		return nil
	}
	out := make([]netip.Addr, 0, len(list))
	for _, entry := range list {
		a, err := parseIPv6(entry)
		if err != nil {
			logSkipped(log, member, err)
			return nil
		}
		out = append(out, a)
	}
	return out
}

// parseIPv6 reads an IPv6 address without a zone and without a dotted IPv4
// part (parseIpv6, translation.ts:211-262).
func parseIPv6(raw json.RawMessage) (netip.Addr, error) {
	s, ok := asString(raw)
	a, err := netip.ParseAddr(s)
	if !ok || err != nil || !a.Is6() || strings.ContainsAny(s, "%.") {
		return netip.Addr{}, protocolError("%s is not an IPv6 address", raw)
	}
	return a, nil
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
