// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package handshake

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// TestWarnNonCanonicalPeerNOCSerial: a peer NOC whose serial is not
// canonical DER (issue 693, BD-Matter-CertSerialIsDERIntegerContent) is
// warned with the node and the serial; a canonical one and a resumed
// session (no NOC) are not. Nothing is re-issued here.
func TestWarnNonCanonicalPeerNOCSerial(t *testing.T) {
	t.Parallel()
	authority, err := ca.New(ca.Config{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := key.PublicKey.Bytes()
	canonical, err := authority.GenerateNOC(pub, 1, 0x42, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := mattercert.Decode(canonical)
	if err != nil {
		t.Fatal(err)
	}
	c.SerialNumber = []byte{0x80}
	legacy, err := mattercert.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		noc  []byte
		warn bool
	}{{"non-canonical", legacy, true}, {"canonical", canonical, false}, {"resumed", nil, false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			cc := &caseClient{peer: 0x42, log: slog.New(slog.NewTextHandler(&buf, nil))}
			cc.warnNonCanonicalSerial(tc.noc)
			out := buf.String()
			if got := strings.Contains(out, "matter.controller.case.peer_noc_serial_not_canonical"); got != tc.warn {
				t.Fatalf("warned = %v, want %v: %q", got, tc.warn, out)
			}
			if tc.warn && (!strings.Contains(out, "level=WARN") || !strings.Contains(out, "0x0000000000000042") || !strings.Contains(out, "serial=80")) {
				t.Fatalf("warning %q", out)
			}
		})
	}
}
