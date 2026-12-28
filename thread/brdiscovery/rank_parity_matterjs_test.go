// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package brdiscovery_test

import (
	"net/netip"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/thread/brdiscovery"
)

const (
	bbrActive        = "00000080"
	bbrActivePrimary = "00000180"
)

// br is an entry with a state bitmap and addresses.
func br(xa, state string, addresses ...string) brdiscovery.Entry {
	e := brdiscovery.Entry{ExtAddress: xa, StateBitmap: state}
	for _, a := range addresses {
		e.Addresses = append(e.Addresses, netip.MustParseAddr(a))
	}
	return e
}

// TestRankParityMatterJS ports matter.js
// packages/thread-br-client/test/SelectBrTest.ts:26-118 at 2fc8945be:
// selectBr is the first of Rank.
func TestRankParityMatterJS(t *testing.T) {
	t.Parallel()
	const ula = "fd00::1"
	const x1, x2, x3 = "1111111111111111", "2222222222222222", "3333333333333333"
	for _, tc := range []struct {
		name string
		in   []brdiscovery.Entry
		want []string
	}{
		{"an empty list", nil, nil}, // SelectBrTest.ts:26
		{"the only entry", []brdiscovery.Entry{br(x1, "", ula)}, []string{x1}},                                                                                                // SelectBrTest.ts:30
		{"active and primary first", []brdiscovery.Entry{br(x1, "", ula), br(x2, bbrActivePrimary, ula)}, []string{x2, x1}},                                                   // SelectBrTest.ts:35
		{"link-local among equal states", []brdiscovery.Entry{br(x1, "", "192.168.1.1"), br(x2, "", "fd00::9", "fe80::1")}, []string{x2, x1}},                                 // SelectBrTest.ts:41
		{"ties by extended address", []brdiscovery.Entry{br("BBBBBBBBBBBBBBBB", "", ula), br("AAAAAAAAAAAAAAAA", "", ula)}, []string{"AAAAAAAAAAAAAAAA", "BBBBBBBBBBBBBBBB"}}, // SelectBrTest.ts:47
		{"the highest combined score", []brdiscovery.Entry{br(x1, "", "fd00::a", "fe80::1"), br(x2, "", "192.168.1.1"), br(x3, bbrActivePrimary, ula)}, []string{x3, x1, x2}}, // SelectBrTest.ts:53
		{"active above link-local", []brdiscovery.Entry{br(x1, "", "fd00::b", "fe80::1"), br(x2, bbrActive, ula)}, []string{x2, x1}},                                          // SelectBrTest.ts:63
		{"primary above active", []brdiscovery.Entry{br(x1, bbrActive, ula), br(x2, bbrActivePrimary, ula)}, []string{x2, x1}},                                                // SelectBrTest.ts:71
		{"a malformed bitmap sets nothing", []brdiscovery.Entry{br(x1, "ZZ", ula), br(x2, "", ula)}, []string{x1, x2}},                                                        // SelectBrTest.ts:79
		{"link-local in upper case", []brdiscovery.Entry{br(x2, "", "fd00::c", "FE80::1"), br(x1, "", ula)}, []string{x2, x1}},                                                // SelectBrTest.ts:86
		{"link-local alone is not dialable", []brdiscovery.Entry{br(x1, "", "fe80::1%eth0"), br(x2, "", ula)}, []string{x2}},                                                  // SelectBrTest.ts:92
		{"all of fe80::/10 is link-local", []brdiscovery.Entry{br(x1, "", "fe90::1"), br(x2, "", "fea0::1"), br(x3, "", "feb0::1")}, nil},                                     // SelectBrTest.ts:99
		{"no address is not dialable", []brdiscovery.Entry{br(x1, "", ula), br(x2, "")}, []string{x1}},                                                                        // SelectBrTest.ts:106
		{"none dialable", []brdiscovery.Entry{br(x1, ""), br(x2, "")}, nil},                                                                                                   // SelectBrTest.ts:112
		{"a better state without an address", []brdiscovery.Entry{br(x1, bbrActivePrimary), br(x2, "", ula)}, []string{x2}},                                                   // SelectBrTest.ts:118
	} {
		ranked := brdiscovery.Rank(tc.in)
		got := make([]string, 0, len(ranked))
		for i := range ranked {
			got = append(got, ranked[i].ExtAddress)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestEntryStateParityMatterJS ports matter.js
// packages/thread-br-client/test/SelectBrTest.ts:130-163 (decodeStateBitmap)
// at 2fc8945be. An unknown bitmap and an empty one are the same here.
func TestEntryStateParityMatterJS(t *testing.T) {
	t.Parallel()
	for bitmap, want := range map[string]brdiscovery.State{
		"":          {},                                  // SelectBrTest.ts:130, :159
		"00000000":  {},                                  // SelectBrTest.ts:134
		"00000080":  {BBRActive: true},                   // SelectBrTest.ts:138
		"00000100":  {BBRPrimary: true},                  // SelectBrTest.ts:142
		"00000180":  {BBRActive: true, BBRPrimary: true}, // SelectBrTest.ts:146
		"180":       {BBRActive: true, BBRPrimary: true}, // SelectBrTest.ts:150
		"ZZZZZZZZ":  {},                                  // SelectBrTest.ts:155
		"0000018a":  {BBRActive: true, BBRPrimary: true}, // SelectBrTest.ts:163
		"000000180": {},                                  // nine digits (selectBr.ts:28)
	} {
		if got := (brdiscovery.Entry{StateBitmap: bitmap}).State(); got != want {
			t.Errorf("State of %q = %+v, want %+v", bitmap, got, want)
		}
	}
}
