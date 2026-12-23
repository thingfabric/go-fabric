// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sessionparams_test

import (
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
)

// contextFields lists the context-tagged unsigned fields of the
// anonymous structure in b: tag → value. The width each is written with is
// not compared — matter.js writes the minimal one, this module the field's
// (Encode's doc); both decoders take either.
func contextFields(t *testing.T, b []byte) map[uint32]uint64 {
	t.Helper()
	dec := tlv.NewDecoder(b)
	open, err := dec.Next()
	if err != nil || !open.IsContainer {
		t.Fatalf("no structure in % x: %v", b, err)
	}
	out := map[uint32]uint64{}
	for {
		el, err := dec.Next()
		if err != nil {
			t.Fatalf("% x: %v", b, err)
		}
		if el.IsEndContainer {
			return out
		}
		out[el.Tag.Number] = el.Uint
	}
}

// TestSessionParametersParityMatterJS: the session parameters this module
// states carry the fields matter.js's do, for a node with each TCP role —
// SUPPORTED_TRANSPORTS (tag 8) always, 0 for a node without TCP, and
// MAX_TCP_MESSAGE_SIZE (tag 9) only with a TCP role. The bytes are
// matter.js's own encoder's at db91886c
// (notes/parity/matter/generate-session-params-fixtures.ts), for the object
// SessionManager hands its PASE and CASE servers
// (packages/protocol/src/session/SessionManager.ts:437-446,
// packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:204-210
// at effbe2151).
func TestSessionParametersParityMatterJS(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/session-params-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Cases []struct{ Label, Hex string }
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	ours := map[string]sessionparams.Parameters{
		"no_tcp":     {},
		"tcp_client": {SupportedTransports: sessionparams.TransportTCPClient, MaxTCPMessageSize: 64000},
		"tcp_server": {SupportedTransports: sessionparams.TransportTCPServer, MaxTCPMessageSize: 64000},
		"tcp_both":   {SupportedTransports: sessionparams.TransportTCPClient | sessionparams.TransportTCPServer, MaxTCPMessageSize: 64000},
	}
	if len(fx.Cases) != len(ours) {
		t.Fatalf("%d fixture cases, want %d", len(fx.Cases), len(ours))
	}
	for _, c := range fx.Cases {
		p, ok := ours[c.Label]
		if !ok {
			t.Fatalf("fixture case %q has no counterpart", c.Label)
		}
		b, err := hex.DecodeString(c.Hex)
		if err != nil {
			t.Fatal(err)
		}
		enc := tlv.NewEncoder()
		p.Encode(enc, tlv.AnonymousTag())
		got, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		if want, have := contextFields(t, b), contextFields(t, got); !maps.Equal(want, have) {
			t.Errorf("%s: fields %v, matter.js states %v", c.Label, have, want)
		}
	}
}

// TestSessionIntervalZeroIsUnstatedDivergence is a named divergence
// (notes/parity/by_design.md BD-Matter-SessionIntervalZeroIsUnstated):
// matter.js takes an idle interval, active interval or active threshold a
// peer sends as 0 (SessionParameters.ts:107-110 at effbe2151); here a sent
// 0 decodes to the zero value, the same Parameters as a structure that
// leaves the field out, so a reader falls back to the spec default.
func TestSessionIntervalZeroIsUnstatedDivergence(t *testing.T) {
	t.Parallel()
	decode := func(b []byte) sessionparams.Parameters {
		t.Helper()
		dec := tlv.NewDecoder(b)
		if _, err := dec.Next(); err != nil {
			t.Fatal(err)
		}
		p, err := sessionparams.DecodeFields(dec)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	zeros := decode([]byte{
		0x15,                               // anonymous structure
		0x26, 0x01, 0x00, 0x00, 0x00, 0x00, // [1] idle interval 0
		0x26, 0x02, 0x00, 0x00, 0x00, 0x00, // [2] active interval 0
		0x25, 0x03, 0x00, 0x00, // [3] active threshold 0
		0x18,
	})
	absent := decode([]byte{0x15, 0x18})
	if zeros != absent || !zeros.IsEmpty() {
		t.Fatalf("sent zeros decode to %+v, want the structure without the fields (%+v)", zeros, absent)
	}
}
