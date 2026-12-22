// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package handshake

import (
	"bytes"
	"context"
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
	authority, err := ca.New(context.Background(), ca.Config{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := key.PublicKey.Bytes()
	canonical, err := authority.GenerateNOC(context.Background(), pub, 1, 0x42, nil)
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
			cc.warnNonCanonicalSerial(context.Background(), tc.noc)
			out := buf.String()
			if got := strings.Contains(out, "matter.controller.case.peer_noc_serial_not_canonical"); got != tc.warn {
				t.Fatalf("warned = %v, want %v: %q", got, tc.warn, out)
			}
			if tc.warn && (!strings.Contains(out, "level=WARN") || !strings.Contains(out, "node_id=66") || !strings.Contains(out, "serial=80")) {
				t.Fatalf("warning %q", out)
			}
		})
	}
}

// TestWarnNonCanonicalPeerNOCSerialOnce: the warning is given once per
// node id and serial per process; a repeat is logged at Debug, another
// node with the same serial is warned again.
func TestWarnNonCanonicalPeerNOCSerialOnce(t *testing.T) {
	t.Parallel()
	authority, err := ca.New(context.Background(), ca.Config{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := key.PublicKey.Bytes()
	noc, err := authority.GenerateNOC(context.Background(), pub, 1, 0x43, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := mattercert.Decode(noc)
	if err != nil {
		t.Fatal(err)
	}
	c.SerialNumber = []byte{0x81}
	legacy, err := mattercert.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	logAt := func(peer uint64) string {
		var buf bytes.Buffer
		cc := &caseClient{peer: peer, log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
		cc.warnNonCanonicalSerial(context.Background(), legacy)
		return buf.String()
	}
	const event = "matter.controller.case.peer_noc_serial_not_canonical"
	if out := logAt(0x4301); !strings.Contains(out, "level=WARN") || !strings.Contains(out, event) {
		t.Fatalf("first: %q, want a warning", out)
	}
	if out := logAt(0x4301); !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, event) {
		t.Fatalf("repeat: %q, want Debug", out)
	}
	if out := logAt(0x4302); !strings.Contains(out, "level=WARN") {
		t.Fatalf("another node: %q, want a warning", out)
	}
}
