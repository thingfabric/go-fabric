// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thread

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// TestDatasetEncodeKeepsTheStream: what Encode writes of a decoded dataset,
// unchanged and after each kind of change, byte for byte.
func TestDatasetEncodeKeepsTheStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in     string
		change func(ds *OperationalDataset)
		want   string
	}{
		"empty":                               {"", nil, ""},
		"empty, a field set":                  {"", func(ds *OperationalDataset) { ds.PANID = ptr[uint16](1) }, "01020001"},
		"empty, an unknown TLV added":         {"", func(ds *OperationalDataset) { ds.UnknownTLVs = []TLV{{Type: 0xaa, Value: []byte{1}}} }, ""},
		"channel on a page":                   {"0003020010", nil, "0003020010"},
		"channel set to the value it has":     {"0003020010", func(ds *OperationalDataset) { ds.Channel = ptr[uint16](16) }, "0003020010"},
		"channel changed":                     {"000110", func(ds *OperationalDataset) { ds.Channel = ptr[uint16](17) }, "0003000011"},
		"a name twice":                        {"030141" + "010200ff" + "030142", nil, "030142" + "010200ff" + "030142"},
		"a name twice, the first one's value": {"030141" + "030142", func(ds *OperationalDataset) { ds.NetworkName = ptr("A") }, "030141" + "030141"},
		"a name twice, cleared":               {"030141" + "010200ff" + "030142", func(ds *OperationalDataset) { ds.NetworkName = nil }, "010200ff"},
		"a name with a BOM":                   {"0304efbbbf41", nil, "0304efbbbf41"},
		"a name that is no UTF-8":             {"0302ff41", nil, "0302ff41"},
		"a name that is no UTF-8, another":    {"0302ff41", func(ds *OperationalDataset) { *ds.NetworkName += "B" }, "0305efbfbd4142"},
		"an empty name and PSKc":              {"0300" + "0400", nil, "0300" + "0400"},
		"an empty PSKc cleared":               {"0400", func(ds *OperationalDataset) { ds.PSKc = nil }, ""},
		"an octet changed in place":           {"0402aabb", func(ds *OperationalDataset) { ds.PSKc[1] = 0xcc }, "0402aacc"},
		"the policy changed in place":         {"0c0402a0f7f8", func(ds *OperationalDataset) { ds.SecurityPolicy.Flags = 1 }, "0c0402a00001"},
		"fields follow in type order": {"aa0101" + "340400000001", func(ds *OperationalDataset) {
			ds.ChannelMask, ds.Channel, ds.PSKc = []byte{9}, ptr[uint16](11), []byte{}
		}, "aa0101" + "340400000001" + "000300000b" + "0400" + "350109"},
		"unknown TLVs listed the other way":   {"aa0101" + "aa0102", func(ds *OperationalDataset) { ds.UnknownTLVs = []TLV{ds.UnknownTLVs[1], ds.UnknownTLVs[0]} }, "aa0101"},
		"unknown TLVs of two types swapped":   {"aa0101" + "bb0102", func(ds *OperationalDataset) { ds.UnknownTLVs = []TLV{ds.UnknownTLVs[1], ds.UnknownTLVs[0]} }, "aa0101" + "bb0102"},
		"an unknown TLV changed":              {"aa0101" + "bb0102", func(ds *OperationalDataset) { ds.UnknownTLVs[0].Value = []byte{7} }, "bb0102"},
		"a long value in the extended length": {"0dff0002" + "0102", nil, "0d02" + "0102"},
	} {
		ds, err := DecodeDatasetHex(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if tc.change != nil {
			tc.change(ds)
		}
		b, err := ds.Encode()
		if got := hex.EncodeToString(b); err != nil || got != tc.want {
			t.Errorf("%s: %s, %v; want %s", name, got, err, tc.want)
		}
	}
}

// TestDatasetEncodeInMemory: the known fields in type order, then the unknown
// TLVs as listed.
func TestDatasetEncodeInMemory(t *testing.T) {
	t.Parallel()
	ds := &OperationalDataset{
		ChannelMask: []byte{}, Channel: ptr[uint16](11), NetworkName: ptr(""),
		UnknownTLVs: []TLV{{Type: 0xbb, Value: []byte{2}}, {Type: 0xaa}},
	}
	b, err := ds.Encode()
	if got, want := hex.EncodeToString(b), "000300000b"+"0300"+"3500"+"bb0102"+"aa00"; err != nil || got != want {
		t.Fatalf("%s, %v; want %s", got, err, want)
	}
}

// TestDatasetRefusals: the error of each length a TLV does not have, and that
// it names no byte of a key.
func TestDatasetRefusals(t *testing.T) {
	t.Parallel()
	const secret = "deadbeefdeadbeefdeadbeefdeadbeef"
	for in, want := range map[string]string{
		"0000":                 "a channel of 0 bytes, not 1 or 3",
		"00020001":             "a channel of 2 bytes, not 1 or 3",
		"010101":               "PANID TLV must be 2 bytes, got 1",
		"0200":                 "EXTPANID TLV must be 8 bytes, got 0",
		"0511" + secret + "00": "NETWORK_KEY TLV must be 16 bytes, got 17",
		"07020102":             "MESH_LOCAL_PREFIX TLV must be 8 bytes, got 2",
		"0c020102":             "a security policy of 2 bytes, not 4",
		"0e0101":               "ACTIVE_TIMESTAMP TLV must be 8 bytes, got 1",
		"330101":               "PENDING_TIMESTAMP TLV must be 8 bytes, got 1",
		"34050102030405":       "DELAY_TIMER TLV must be 4 bytes, got 5",
	} {
		ds, err := DecodeDatasetHex("0510" + secret + in)
		if ds != nil || !errors.Is(err, ErrThreadDataset) || !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), secret[:8]) {
			t.Errorf("%s: %v, %v; want %q", in, ds, err, want)
		}
	}
}
