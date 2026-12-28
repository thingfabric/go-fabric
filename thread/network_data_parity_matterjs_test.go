// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thread_test

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/thread"
)

// networkData is the network data of matter.js's recorded /diagnostics
// (packages/thread-br-client/test/NetworkDataTlvTest.ts:14-15 at 2fc8945be).
const networkData = "08040B0207D703140040FD000000000000010702114005047400F3000B0E8001010D09740049000500000E1003070000010374000003130060FD000000000000020000000001037400E00B1981015D0D147400FD000000000000016C84A8550C8A02C1D11F"

func decodeNetworkData(t *testing.T, s string) thread.NetworkData {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	nd := thread.DecodeNetworkData(b)
	if got := hex.EncodeToString(nd.Raw); !strings.EqualFold(got, s) {
		t.Fatalf("raw %s, want %s", got, s)
	}
	return nd
}

// TestDecodeNetworkDataParityMatterJS ports matter.js
// packages/thread-br-client/test/NetworkDataTlvTest.ts:18-58 at 2fc8945be:
// the bytes kept, the top-level entries, the prefixes and the services.
func TestDecodeNetworkDataParityMatterJS(t *testing.T) {
	t.Parallel()
	nd := decodeNetworkData(t, networkData)
	types := make([]thread.NetworkDataType, 0, len(nd.Entries))
	for _, e := range nd.Entries {
		types = append(types, e.Type)
	}
	if want := []thread.NetworkDataType{4, 1, 5, 1, 1, 5}; !reflect.DeepEqual(types, want) {
		t.Fatalf("entry types %v, want %v", types, want)
	}
	if nd.Entries[0].Stable || !nd.Entries[1].Stable {
		t.Errorf("stable flags of %+v", nd.Entries)
	}
	unhex := func(s string) []byte {
		b, _ := hex.DecodeString(s)
		return b
	}
	if want := []thread.NetworkDataPrefix{
		{Length: 64, Prefix: unhex("fd00000000000001"), BorderRouters: []thread.PrefixBorderRouter{{Rloc16: 0x7400, Flags: 0xF300}}},
		{Length: 0, Prefix: []byte{}, HasRoutes: []thread.HasRoute{{Rloc16: 0x7400}}},
		{Length: 96, Prefix: unhex("fd0000000000000200000000"), HasRoutes: []thread.HasRoute{{Rloc16: 0x7400, Preference: 3}}},
	}; !reflect.DeepEqual(nd.Prefixes, want) {
		t.Errorf("prefixes %+v, want %+v", nd.Prefixes, want)
	}
	if want := []thread.NetworkDataService{
		{ID: 0, Data: []byte{1}, Servers: []thread.NetworkDataServer{{Rloc16: 0x7400, Data: unhex("49000500000e10")}}},
		{ID: 1, Data: []byte{0x5D}, Servers: []thread.NetworkDataServer{{Rloc16: 0x7400, Data: unhex("fd000000000000016c84a8550c8a02c1d11f")}}},
	}; !reflect.DeepEqual(nd.Services, want) {
		t.Errorf("services %+v, want %+v", nd.Services, want)
	}
}

// TestDecodeNetworkDataMalformed ports NetworkDataTlvTest.ts:60-93 (empty,
// cut off at the top level, a malformed inner TLV, a server without an
// RLOC16) and adds this module's own cases.
func TestDecodeNetworkDataMalformed(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]struct{ entries, prefixes, services, servers int }{
		"":               {},
		"0304aa":         {},
		"03":             {},
		"0303000004":     {entries: 1},
		"0A0580000C0140": {entries: 1, services: 1},
		// Own: a prefix without its length byte, a service without anything,
		// without its whole enterprise number, without its data's length and
		// with a server cut off.
		"030100":         {entries: 1},
		"0A00":           {entries: 1},
		"0A0400000001":   {entries: 1},
		"0A050000000001": {entries: 1},
		"0A0480000C02":   {entries: 1},
		// A service of an enterprise, its data and a server; the same with a
		// byte too many behind the server.
		"0A0C010000A2B501AA0D02740000": {entries: 1},
		"0A0B010000A2B501AA0D027400":   {entries: 1, services: 1, servers: 1},
	} {
		nd := decodeNetworkData(t, in)
		servers := 0
		for _, s := range nd.Services {
			servers += len(s.Servers)
			if in == "0A0B010000A2B501AA0D027400" && (s.ID != 1 || s.EnterpriseNumber == nil || *s.EnterpriseNumber != 0xA2B5) {
				t.Errorf("%s: service %+v", in, s)
			}
		}
		if len(nd.Entries) != want.entries || len(nd.Prefixes) != want.prefixes || len(nd.Services) != want.services || servers != want.servers {
			t.Errorf("%s: %+v, want %+v", in, nd, want)
		}
	}
}

// FuzzDecodeNetworkData: a border router's bytes never panic the decoder and
// come back whole.
func FuzzDecodeNetworkData(f *testing.F) {
	b, _ := hex.DecodeString(networkData)
	f.Add(b)
	f.Fuzz(func(t *testing.T, in []byte) {
		if nd := thread.DecodeNetworkData(in); !bytes.Equal(nd.Raw, in) || len(nd.Prefixes)+len(nd.Services) > len(nd.Entries) {
			t.Fatalf("%x: %+v", in, nd)
		}
	})
}
