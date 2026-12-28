// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"encoding/json"
	"net/netip"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// The 22 cases of matter.js packages/thread-br-client/test/TranslationTest.ts
// at 2fc8945be, ported by meaning.

// mesh is the records a [BorderRouter] reads from a /diagnostics body.
func mesh(t *testing.T, diagnostics string) []thread.DiagnosticResponse {
	t.Helper()
	s := newStub().on("GET", "/node", 200, otbrtest.NodeCamel).on("GET", "/diagnostics", 200, diagnostics)
	br, err := NewBorderRouter(s.client(t), BorderRouterConfig{Name: "br"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := br.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return d.Mesh
}

func entryWithRloc16(t *testing.T, rloc16 uint16) thread.DiagnosticResponse {
	t.Helper()
	records := mesh(t, otbrtest.Diagnostics)
	for i := range records {
		if r := records[i].Rloc16; r != nil && *r == rloc16 {
			return records[i]
		}
	}
	t.Fatalf("no entry %d", rloc16)
	return thread.DiagnosticResponse{}
}

// translate is the record of one /diagnostics entry.
func translate(t *testing.T, entry any) thread.DiagnosticResponse {
	t.Helper()
	b, err := json.Marshal([]any{entry})
	if err != nil {
		t.Fatal(err)
	}
	m := mesh(t, string(b))
	if len(m) != 1 {
		t.Fatalf("%d records of one entry", len(m))
	}
	return m[0]
}

// thread-br-client/test/TranslationTest.ts:21-83.
func TestTranslateRouterWithChildren(t *testing.T) {
	t.Parallel()
	d := entryWithRloc16(t, 5120)
	if d.Rloc16 == nil || *d.Rloc16 != 5120 || hexOf(d.ExtMACAddress) != "0011223344556603" {
		t.Errorf("identity %v %x", d.Rloc16, d.ExtMACAddress)
	}
	if d.Mode == nil || *d.Mode != (thread.Mode{RxOnWhenIdle: true, FullThreadDevice: true, FullNetworkData: true}) {
		t.Errorf("mode %+v", d.Mode)
	}
	if d.Route64 == nil || d.Route64.IDSequence != 198 || len(d.Route64.Entries) != 5 || d.Route64.Entries[0].RouterID != 5 ||
		d.Route64.Entries[2] != (thread.Route64Entry{RouterID: 29, LinkQualityOut: 3, LinkQualityIn: 3, RouteCost: 1}) {
		t.Errorf("route64 %+v", d.Route64)
	}
	if d.LeaderData == nil || *d.LeaderData != (thread.LeaderData{PartitionID: 305419896, Weighting: 64, DataVersion: 147, StableDataVersion: 205, LeaderRouterID: 61}) {
		t.Errorf("leader data %+v", d.LeaderData)
	}
	if d.MacCounters == nil || d.MacCounters.IfInUcastPkts != 76259 || d.MacCounters.IfOutDiscards != 29 {
		t.Errorf("mac counters %+v", d.MacCounters)
	}
	if len(d.ChildTable) != 1 || d.ChildTable[0].ChildID != 3 || d.ChildTable[0].TimeoutExponent != 12 || d.ChildTable[0].Mode.RxOnWhenIdle ||
		d.ChildTable[0].TimeoutSeconds != 256 {
		t.Errorf("child table %+v", d.ChildTable)
	}
	if want := (thread.Connectivity{LinkQuality3: 3, LinkQuality2: 1, LeaderCost: 1, IDSequence: 198, ActiveRouters: 5, SEDBufferSize: 1280, SEDDatagramCount: 1}); d.Connectivity == nil || *d.Connectivity != want {
		t.Errorf("connectivity %+v, want %+v", d.Connectivity, want)
	}
	if d.NetworkData == nil || len(d.NetworkData.Raw) == 0 || len(d.NetworkData.Prefixes) != 3 {
		t.Errorf("network data %+v", d.NetworkData)
	}
	if len(d.IPv6Addresses) != 4 {
		t.Errorf("addresses %v", d.IPv6Addresses)
	}
	if string(d.ChannelPages) != "\x00" || d.MaxChildTimeout == nil || *d.MaxChildTimeout != 240 {
		t.Errorf("channel pages %v, longest child timeout %v", d.ChannelPages, d.MaxChildTimeout)
	}
	// "returns response with empty unknown[]" (TranslationTest.ts), and the two the API has not.
	if d.Unknown != nil || d.ChildIPv6Addresses != nil || d.RouterNeighbors != nil {
		t.Errorf("records the REST API does not have: %+v", d)
	}
}

// TestTranslateIPv6Addresses ports the address cases of matter.js
// packages/thread-br-client/test/TranslationTest.ts at 2fc8945be: the list under its name since 2024, and what an address may look like.
func TestTranslateIPv6Addresses(t *testing.T) {
	t.Parallel()
	d := translate(t, map[string]any{"rloc16": json.Number("5120"), "ipv6Addresses": []any{"fe80::1", "fd00:0:0:1:0:ff:fe00:7400", "::1", "::"}, "ip6AddressList": []any{"fd00::9"}})
	if want := []netip.Addr{netip.MustParseAddr("fe80::1"), netip.MustParseAddr("fd00::1:0:ff:fe00:7400"), netip.IPv6Loopback(), netip.IPv6Unspecified()}; !reflect.DeepEqual(d.IPv6Addresses, want) {
		t.Errorf("addresses %v, want %v", d.IPv6Addresses, want)
	}
	if d := translate(t, map[string]any{"ipv6Addresses": nil, "ip6AddressList": []any{"fd00::9"}}); len(d.IPv6Addresses) != 1 {
		t.Errorf("addresses %v under the older name", d.IPv6Addresses)
	}
	for _, bad := range []any{"1:2:3:4:5:6:7:8:9", "1::2::3", "fe80::1%wpan0", "::ffff:192.0.2.1", "192.0.2.1", "", json.Number("5")} {
		if d := translate(t, map[string]any{"rloc16": json.Number("5120"), "ipv6Addresses": []any{"fd00::1", bad}}); d.IPv6Addresses != nil || d.Rloc16 == nil {
			t.Errorf("%v: addresses %v", bad, d.IPv6Addresses)
		}
	}
}

// TestTranslateParentPriority ports the parent priority case of the same file,
// the sign; and a connectivity record all of whose members are required.
func TestTranslateParentPriority(t *testing.T) {
	t.Parallel()
	connectivity := func(priority any) map[string]any {
		m := map[string]any{"parentPriority": priority}
		for _, k := range []string{"linkQuality3", "linkQuality2", "linkQuality1", "leaderCost", "idSequence", "activeRouters", "sedBufferSize", "sedDatagramCount"} {
			m[k] = json.Number("0")
		}
		return m
	}
	for in, want := range map[string]int8{"-1": -1, "0": 0, "1": 1, "-64": -1, "64": 1} {
		if d := translate(t, map[string]any{"connectivity": connectivity(json.Number(in))}); d.Connectivity == nil || d.Connectivity.ParentPriority != want {
			t.Errorf("%s: %+v, want %d", in, d.Connectivity, want)
		}
	}
	if d := translate(t, map[string]any{"connectivity": connectivity("high")}); d.Connectivity != nil {
		t.Errorf("connectivity %+v", d.Connectivity)
	}
}

// The members that are one number, text or hex string, and each malformed one dropped alone.
func TestTranslateScalarFields(t *testing.T) {
	t.Parallel()
	d := translate(t, map[string]any{
		"timeout": json.Number("240"), "maxChildTimeout": json.Number("4294967295"), "batteryLevel": json.Number("87"), "supplyVoltage": json.Number("3300"),
		"channelPages": "0002", "eui64": "0011223344556677", "networkData": "0800",
		"vendorName": "V", "vendorModel": "", "vendorSwVersion": "1.0", "threadStackVersion": "OT", "vendorAppUrl": "https://example.com",
	})
	if *d.Timeout != 240 || *d.MaxChildTimeout != 4294967295 || *d.BatteryLevel != 87 || *d.SupplyVoltage != 3300 ||
		string(d.ChannelPages) != "\x00\x02" || hexOf(d.EUI64) != "0011223344556677" || len(d.NetworkData.Entries) != 1 ||
		*d.VendorName != "V" || *d.VendorModel != "" || *d.VendorSwVersion != "1.0" || *d.ThreadStackVersion != "OT" || *d.VendorAppURL != "https://example.com" {
		t.Errorf("entry %+v", d)
	}
	d = translate(t, map[string]any{
		"rloc16": json.Number("1024"), "timeout": json.Number("-1"), "maxChildTimeout": json.Number("4294967296"), "batteryLevel": json.Number("256"),
		"supplyVoltage": "3300", "channelPages": "0", "eui64": "00", "networkData": "zz", "vendorName": json.Number("1"),
	})
	if want := (thread.DiagnosticResponse{Rloc16: d.Rloc16}); d.Rloc16 == nil || !reflect.DeepEqual(d, want) {
		t.Errorf("entry %+v, want the RLOC16 alone", d)
	}
}

// thread-br-client/test/TranslationTest.ts:85-96.
func TestTranslateWithoutChildren(t *testing.T) {
	t.Parallel()
	d := entryWithRloc16(t, 18432)
	if d.Rloc16 == nil || *d.Rloc16 != 18432 || d.ChildTable == nil || len(d.ChildTable) != 0 {
		t.Errorf("entry %+v", d)
	}
}

// thread-br-client/test/TranslationTest.ts:98-112: a hex-string rloc16, and a malformed one
// omitted rather than mis-decoded.
func TestTranslateRloc16(t *testing.T) {
	t.Parallel()
	if d := translate(t, map[string]any{"rloc16": "0x4800"}); d.Rloc16 == nil || *d.Rloc16 != 18432 {
		t.Errorf("hex rloc16 %v", d.Rloc16)
	}
	for _, bad := range []string{"0x10000", "garbage"} {
		if d := translate(t, map[string]any{"rloc16": bad}); d.Rloc16 != nil {
			t.Errorf("%s: rloc16 %d", bad, *d.Rloc16)
		}
	}
}

// thread-br-client/test/TranslationTest.ts:120-126.
func TestTranslateAllFixtureEntries(t *testing.T) {
	t.Parallel()
	records := mesh(t, otbrtest.Diagnostics)
	if len(records) != 5 {
		t.Errorf("%d records, want 5", len(records))
	}
	for i := range records {
		if records[i].Rloc16 == nil {
			t.Errorf("record %d without rloc16", i)
		}
	}
}

func mle(overrides map[string]any) map[string]any {
	m := map[string]any{
		"radioDisabledCount": json.Number("1"), "detachedRoleCount": json.Number("2"), "childRoleCount": json.Number("3"),
		"routerRoleCount": json.Number("4"), "leaderRoleCount": json.Number("5"), "attachAttemptsCount": json.Number("6"),
		"partIdChangesCount": json.Number("7"), "betterPartIdAttachAttemptsCount": json.Number("8"), "newParentCount": json.Number("9"),
		"totalTrackingTime": json.Number("100000"), "radioDisabledTime": json.Number("200000"), "detachedRoleTime": json.Number("300000"),
		"childRoleTime": json.Number("400000"), "routerRoleTime": json.Number("500000"), "leaderRoleTime": json.Number("600000"),
	}
	for k, v := range overrides {
		m[k] = v
	}
	return m
}

// thread-br-client/test/TranslationTest.ts:178-225: the OTBR's MLE counter names, absence,
// 64-bit strings, the uint64 bound, a negative and a malformed counter.
func TestTranslateMleCounters(t *testing.T) {
	t.Parallel()
	d := translate(t, map[string]any{"mleCounters": mle(nil)})
	if c := d.MleCounters; c == nil || c.DisabledRole != 1 || c.ParentChanges != 9 || c.TrackedTime != 100000 || c.LeaderTime != 600000 {
		t.Errorf("counters %+v", d.MleCounters)
	}
	if d := translate(t, map[string]any{"rloc16": json.Number("0")}); d.MleCounters != nil {
		t.Error("counters without the field")
	}
	d = translate(t, map[string]any{"mleCounters": mle(map[string]any{"totalTrackingTime": "9007199254740993", "radioDisabledTime": "200000"})})
	if c := d.MleCounters; c == nil || c.TrackedTime != 9007199254740993 || c.DisabledTime != 200000 {
		t.Errorf("string counters %+v", d.MleCounters)
	}
	d = translate(t, map[string]any{"mleCounters": mle(map[string]any{"totalTrackingTime": "18446744073709551615"})})
	if c := d.MleCounters; c == nil || c.TrackedTime != 18446744073709551615 {
		t.Errorf("uint64 maximum %+v", d.MleCounters)
	}
	for name, v := range map[string]any{"past uint64": "18446744073709551616", "negative": json.Number("-1"), "malformed": "12.5", "number past uint64": json.Number("1e20")} {
		d := translate(t, map[string]any{"rloc16": json.Number("5120"), "mleCounters": mle(map[string]any{"totalTrackingTime": v})})
		if d.MleCounters != nil || d.Rloc16 == nil || *d.Rloc16 != 5120 {
			t.Errorf("%s: counters %+v, node %v", name, d.MleCounters, d.Rloc16)
		}
	}
	if d := translate(t, map[string]any{"mleCounters": mle(map[string]any{"childRoleCount": json.Number("70000")})}); d.MleCounters != nil {
		t.Error("a role count past uint16 was kept")
	}
	if d := translate(t, map[string]any{"mleCounters": mle(map[string]any{"totalTrackingTime": json.Number("1.5")})}); d.MleCounters == nil || d.MleCounters.TrackedTime != 1 {
		t.Errorf("a fractional time is truncated (Math.trunc): %+v", d.MleCounters)
	}
}

// thread-br-client/test/TranslationTest.ts:227-238.
func TestTranslateModeAllZero(t *testing.T) {
	t.Parallel()
	zero := json.Number("0")
	d := translate(t, map[string]any{"extAddress": "0011223344556677", "rloc16": zero, "mode": map[string]any{"rxOnWhenIdle": zero, "deviceType": zero, "networkData": zero}})
	if d.Mode == nil || *d.Mode != (thread.Mode{}) || hexOf(d.ExtMACAddress) != "0011223344556677" {
		t.Errorf("mode %+v", d.Mode)
	}
}

// The skips translation.ts:26-38 makes: a malformed field goes, the node
// stays; an entry that is not an object is left out.
func TestTranslateSkipsMalformedFields(t *testing.T) {
	t.Parallel()
	d := translate(t, map[string]any{
		"rloc16":      json.Number("1024"),
		"extAddress":  "zz",
		"mode":        map[string]any{"rxOnWhenIdle": "x"},
		"route":       map[string]any{"idSequence": json.Number("1")},
		"leaderData":  map[string]any{},
		"macCounters": map[string]any{},
		"childTable":  []any{"x"},
		"version":     json.Number("5"),
	})
	if d.Rloc16 == nil || d.ExtMACAddress != nil || d.Mode != nil || d.Route64 != nil || d.LeaderData != nil || d.MacCounters != nil || d.ChildTable != nil {
		t.Errorf("entry %+v", d)
	}
	if d.Version == nil || *d.Version != 5 {
		t.Errorf("version %v", d.Version)
	}
	for _, route := range []any{
		map[string]any{"idSequence": json.Number("1"), "routeData": []any{"x"}},
		map[string]any{"idSequence": json.Number("1"), "routeData": []any{map[string]any{"routeId": json.Number("300")}}},
	} {
		if d := translate(t, map[string]any{"route": route}); d.Route64 != nil {
			t.Errorf("route %v kept", route)
		}
	}
	for _, child := range []any{
		map[string]any{"childId": json.Number("1"), "timeout": json.Number("12")},
		map[string]any{"childId": json.Number("1"), "timeout": json.Number("99"), "mode": map[string]any{}},
		map[string]any{"childId": json.Number("1"), "timeout": json.Number("2"), "mode": map[string]any{"rxOnWhenIdle": json.Number("1")}},
	} {
		if d := translate(t, map[string]any{"childTable": []any{child}}); d.ChildTable != nil {
			t.Errorf("child %v kept", child)
		}
	}
	zero := json.Number("0")
	d = translate(t, map[string]any{"childTable": []any{map[string]any{"childId": json.Number("1"), "timeout": json.Number("2"), "mode": map[string]any{"rxOnWhenIdle": zero, "deviceType": zero, "networkData": zero}}}})
	if len(d.ChildTable) != 1 || d.ChildTable[0].TimeoutSeconds != 1 {
		t.Errorf("an exponent under 4 is floored: %+v", d.ChildTable)
	}
	if m := mesh(t, `[null, 5, [], "x", {"Rloc16": 1024}]`); len(m) != 1 || m[0].Rloc16 == nil {
		t.Errorf("records %+v, want the one of the object", m)
	}
}

// TestTranslateReadsBothKeyCasings: a build before 2024 spells its keys in
// Pascal case, its acronyms irregularly; the addresses, mode, route, leader
// data, MAC counters and child table below read alike in both
// (CaseNormalizerTest.ts:10-82).
func TestTranslateReadsBothKeyCasings(t *testing.T) {
	t.Parallel()
	camel := `[{"extAddress":"0011223344556677","rloc16":"0x0400","version":5,
		"mode":{"rxOnWhenIdle":1,"deviceType":1,"networkData":0},
		"route":{"idSequence":9,"routeData":[{"routeId":1,"linkQualityOut":2,"linkQualityIn":3,"routeCost":4}]},
		"leaderData":{"partitionId":7,"weighting":64,"dataVersion":1,"stableDataVersion":2,"leaderRouterId":3},
		"macCounters":{"ifInUnknownProtos":1,"ifInErrors":2,"ifOutErrors":3,"ifInUcastPkts":4,"ifInBroadcastPkts":5,"ifInDiscards":6,"ifOutUcastPkts":7,"ifOutBroadcastPkts":8,"ifOutDiscards":9},
		"childTable":[{"childId":3,"timeout":12,"mode":{"rxOnWhenIdle":0,"deviceType":0,"networkData":1}}]}]`
	pascal := regexp.MustCompile(`"([a-z])([A-Za-z0-9]*)":`).ReplaceAllStringFunc(camel, func(k string) string {
		return `"` + strings.ToUpper(k[1:2]) + k[2:]
	})
	pascal = strings.ReplaceAll(pascal, "MacCounters", "MACCounters")
	a, b := mesh(t, camel), mesh(t, pascal)
	if len(a) != 1 || a[0].MacCounters == nil || a[0].Route64 == nil || a[0].LeaderData == nil || a[0].Mode == nil || len(a[0].ChildTable) != 1 || a[0].Version == nil {
		t.Fatalf("camel %+v", a)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("pascal %+v, want %+v", b, a)
	}
}
