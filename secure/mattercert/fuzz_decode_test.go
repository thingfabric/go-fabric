// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
)

// Seed corpus. Long seeds live in testdata as a JSON array of
// {label, description, bytesHex} records — the shape the wire-fixture
// files in tlv/ and im/ already use — so a reviewer can see what each
// seed is without decoding a Go byte literal.
//
//go:embed testdata/mattercert-fuzz-seeds.json
var fuzzSeedsJSON []byte

// fuzzSeed is one record from mattercert-fuzz-seeds.json.
type fuzzSeed struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	BytesHex    string `json:"bytesHex"`
}

// FuzzDecode drives [Decode] with arbitrary bytes.
//
// Certificates reach this decoder before anything about the sender is
// trusted: a commissioner ships its RCAC/ICAC/NOC inside Sigma3 and
// AddNOC, so every byte here is attacker-supplied and pre-authentication.
// The asserted property is therefore the weak one that actually holds —
// Decode terminates and does not panic for any input — plus, on the
// inputs it accepts, that the accessors reachable from a decoded
// certificate are equally total. What a malformed input's error VALUE is
// is deliberately not asserted: the error taxonomy is free to change
// without this target going red.
//
// The package has no TLV encoder for [Certificate], so there is no
// decode(encode(x)) round-trip to assert. The available equivalent is
// idempotence over [Certificate.Raw], which Decode documents as a copy of
// its input: re-decoding that copy must reproduce the same certificate.
func FuzzDecode(f *testing.F) {
	// Short shapes inline, mirroring im/fuzz_invoke_test.go.
	f.Add([]byte{})
	f.Add([]byte{0x15, 0x18}) // empty anonymous struct

	var seeds []fuzzSeed
	if err := json.Unmarshal(fuzzSeedsJSON, &seeds); err != nil {
		f.Fatalf("parse mattercert-fuzz-seeds.json: %v", err)
	}
	if len(seeds) == 0 {
		f.Fatal("mattercert-fuzz-seeds.json is empty")
	}
	for _, s := range seeds {
		raw, err := hex.DecodeString(s.BytesHex)
		if err != nil {
			f.Fatalf("seed %q: decode hex: %v", s.Label, err)
		}
		f.Add(raw)
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		cert, err := Decode(raw)
		if err != nil {
			// Any error is acceptable; a panic or a hang is not, and the
			// harness reports both on its own.
			return
		}
		if cert == nil {
			t.Fatal("Decode returned nil cert with nil error")
		}

		// Raw is contracted to be the input bytes, retained for chain
		// hashing. A decoder that handed back a sub-slice or a mutated
		// copy would break signature verification downstream.
		if !reflect.DeepEqual(cert.Raw, raw) {
			t.Fatalf("cert.Raw = %x, want the input %x", cert.Raw, raw)
		}

		again, err := Decode(cert.Raw)
		if err != nil {
			t.Fatalf("re-decoding cert.Raw failed after a successful Decode: %v", err)
		}
		if !reflect.DeepEqual(cert, again) {
			t.Fatalf("Decode is not idempotent over cert.Raw:\nfirst  %+v\nsecond %+v", cert, again)
		}

		// Everything reachable from an accepted certificate has to be
		// total as well — these run on attacker-supplied field values.
		_, _ = cert.PublicKeyECDSA()
		_, _ = TBSToDER(cert)
		_ = cert.IsRoot()
		_ = cert.IsICA()
		_ = cert.IsNOC()
	})
}

// FuzzDecodeDER drives [DecodeDER] with arbitrary bytes.
//
// DecodeDER is the entry point for a certificate of a PKI outside Matter
// (an operator's RCAC/ICAC/NOC in X.509 DER), read before anything about
// it is trusted. The asserted property is the one [FuzzDecode] asserts:
// DecodeDER terminates and does not panic, and on an accepted input the
// accessors reachable from the certificate are total too. Seeds are the
// three external DER fixtures; testdata/fuzz/FuzzDecodeDER holds the
// inputs that once crashed it (signature-r-of-300-bits: an ECDSA-Sig-Value
// whose r is wider than 32 bytes, review II R2-P1-sec-01).
func FuzzDecodeDER(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0x30, 0x00})
	for _, kind := range []string{"RCAC", "ICAC", "NOC"} {
		der, err := base64.StdEncoding.DecodeString(certificatesExternal[kind])
		if err != nil {
			f.Fatalf("%s: %v", kind, err)
		}
		f.Add(der)
	}

	f.Fuzz(func(t *testing.T, der []byte) {
		cert, err := DecodeDER(der)
		if err != nil {
			return
		}
		if cert == nil {
			t.Fatal("DecodeDER returned nil cert with nil error")
		}
		if len(cert.Signature) != 64 {
			t.Fatalf("Signature is %d bytes, want 64", len(cert.Signature))
		}
		_, _ = cert.PublicKeyECDSA()
		_, _ = TBSToDER(cert)
		_ = cert.IsRoot()
		_ = cert.IsICA()
		_ = cert.IsNOC()
	})
}
