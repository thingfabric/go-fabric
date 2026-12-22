// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ca_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/hex"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// fixedKey is the P-256 key whose private scalar is d.
func fixedKey(t *testing.T, d byte) *ecdsa.PrivateKey {
	t.Helper()
	scalar := make([]byte, 32)
	scalar[31] = d
	k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalar)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// signatureEnd is what a certificate ends with after its signature's 64
// bytes: the end of the structure.
const signatureEnd = 1

// TestCertificatesInBytes holds each certificate the CA issues to its bytes,
// but for the signature, which differs from run to run and is verified: the
// signed bytes, and so every signature of a stored fabric, rest on the order
// and the width of each field.
func TestCertificatesInBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	noc, err := fixedKey(t, 3).PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	issue := func(c *ca.CA, cats ...uint32) []byte {
		t.Helper()
		b, err := c.GenerateNOC(ctx, noc, 0xFAB000000000001D, 0x1234, cats)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cfg := ca.Config{Clock: clocktest.New(issuedAt), RootSigner: fixedKey(t, 1)}
	two, err := ca.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.IntermediateCA, cfg.ICACSigner = true, fixedKey(t, 2)
	three, err := ca.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		cert   []byte
		icac   []byte
		issuer *ca.CA
		want   string
	}{
		{"RCAC", two.RootCert(), nil, nil, "1530010100240201370324140018260440a67f302605c0dc2c45370624140018240701240801300941046b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c2964fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5370a3501290118240260300414b467a3999eb5efa671de0032f08a9c9e5efda0e1300514b467a3999eb5efa671de0032f08a9c9e5efda0e118300b40"},
		{"ICAC", three.ICACCert(), nil, nil, "1530010101240201370324140018260440a67f302605c0dc2c45370624130118240701240801300941047cf27b188d034f7e8a52380304b51ac3c08969e277f21b35a60b48fc4766997807775510db8ed040293d9ac69f7430dbba7dade63ce982299e04b79d227873d1370a35012901182402603004145b4717b04eaced57c4eca1728ca9a71d3b224340300514b467a3999eb5efa671de0032f08a9c9e5efda0e118300b40"},
		{"NOC by the root", issue(two), nil, two, "1530010101240201370324140018260440a67f302605c0dc2c45370627151d0000000000b0fa2511341218240701240801300941045ecbe4d1a6330a44c8f7ef951d4bf165e6c6b721efada985fb41661bc6e7fd6c8734640c4998ff7e374b06ce1a64a2ecd82ab036384fb83d9a79b127a27d5032370a350128011824020136030402040118300414fc2cb70129452f936402b99c9cdea267412b1280300514b467a3999eb5efa671de0032f08a9c9e5efda0e118300b40"},
		{"NOC by the ICAC, with CATs", issue(three, 0xABCD_0002, 0x0001_0001), three.ICACCert(), three, "1530010102240201370324130118260440a67f302605c0dc2c45370627151d0000000000b0fa2511341226160200cdab26160100010018240701240801300941045ecbe4d1a6330a44c8f7ef951d4bf165e6c6b721efada985fb41661bc6e7fd6c8734640c4998ff7e374b06ce1a64a2ecd82ab036384fb83d9a79b127a27d5032370a350128011824020136030402040118300414fc2cb70129452f936402b99c9cdea267412b12803005145b4717b04eaced57c4eca1728ca9a71d3b22434018300b40"},
	} {
		if got := hex.EncodeToString(c.cert[:len(c.cert)-64-signatureEnd]); got != c.want {
			t.Errorf("%s:\n%s, want\n%s", c.name, got, c.want)
		}
		if c.issuer != nil {
			if _, err := c.issuer.Verifier().Verify(c.cert, c.icac); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		dec, err := mattercert.Decode(c.cert)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := mattercert.Encode(dec); err != nil || hex.EncodeToString(again) != hex.EncodeToString(c.cert) {
			t.Errorf("%s: decoded and encoded again, %x, %v", c.name, again, err)
		}
	}
}
