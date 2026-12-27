// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestcert_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/attestcert"
	"thingfabric.dev/go-fabric/internal/der"
)

// The key usages of a PAI and of a delegated CRL signer.
const (
	caUsage  = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	crlUsage = x509.KeyUsageCRLSign
)

// certificate is a self-signed certificate after edit: a PAI by its profile
// without one.
func certificate(t *testing.T, edit func(c *x509.Certificate)) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "Test Mvid:FFF1 Mpid:8000"},
		NotBefore:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     attestcert.NonWellDefined,
		KeyUsage:     caUsage, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
		SubjectKeyId: make([]byte, 20), AuthorityKeyId: make([]byte, 20),
	}
	if edit != nil {
		edit(c)
	}
	out, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestParseByRole holds what each role asks of a certificate, with its
// profile and without: a delegated CRL signer is read as the certificate of
// its issuer's role without the profile.
func TestParseByRole(t *testing.T) {
	t.Parallel()
	pai := certificate(t, nil)
	delegate := certificate(t, func(c *x509.Certificate) {
		c.BasicConstraintsValid, c.IsCA, c.MaxPathLenZero, c.KeyUsage = false, false, false, crlUsage
	})
	dac := certificate(t, func(c *x509.Certificate) {
		c.IsCA, c.MaxPathLenZero, c.KeyUsage = false, false, x509.KeyUsageDigitalSignature
	})
	noAKID := certificate(t, func(c *x509.Certificate) { c.AuthorityKeyId, c.SubjectKeyId = nil, make([]byte, 20) })
	for _, tc := range []struct {
		name    string
		der     []byte
		kind    attestcert.Kind
		accept  bool
		want    string // "": accepted
		profile bool
	}{
		{"PAI", pai, attestcert.KindPAI, false, "", false},
		{"PAA", pai, attestcert.KindPAA, false, "", false},
		{"CD signer", pai, attestcert.KindCDSigner, false, "", false},
		{"DAC", dac, attestcert.KindDAC, false, "", false},
		{"DAC as a PAI", dac, attestcert.KindPAI, false, "no CA certificate", true},
		{"PAI as a DAC", pai, attestcert.KindDAC, false, "is a CA certificate", true},
		{"delegate of a PAA", delegate, attestcert.KindPAA, true, "", false},
		{"delegate of a PAI", delegate, attestcert.KindPAI, true, "", false},
		{"delegate as a PAA", delegate, attestcert.KindPAA, false, "missing required extensions in certificate: basicConstraints", false},
		{"delegate as a PAI", delegate, attestcert.KindPAI, false, "PAI without basic constraints", true},
		{"PAI without a path length", certificate(t, func(c *x509.Certificate) { c.MaxPathLenZero = false }), attestcert.KindPAI, false, "pathLen has to be 0 and is undefined", true},
		{"PAI without cRLSign", certificate(t, func(c *x509.Certificate) { c.KeyUsage = x509.KeyUsageCertSign }), attestcert.KindPAI, false, "key usage is not keyCertSign and cRLSign", true},
		{"PAA without a key usage", certificate(t, func(c *x509.Certificate) { c.KeyUsage = 0 }), attestcert.KindPAA, true, "keyUsage", false},
		{"no DER", []byte{0x30}, attestcert.KindPAI, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := attestcert.Parse(tc.der, tc.kind, tc.accept)
			if tc.name == "no DER" {
				if err == nil {
					t.Fatal("parsed")
				}
				return
			}
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if c.VendorID == nil || *c.VendorID != 0xFFF1 || c.ProductID == nil || *c.ProductID != 0x8000 || c.NotAfter != 0 {
					t.Fatalf("parsed %+v", c)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || attestcert.IsProfileError(err) != tc.profile {
				t.Fatalf("err %v (profile %v), want %q (profile %v)", err, attestcert.IsProfileError(err), tc.want, tc.profile)
			}
		})
	}
	t.Run("authority key identifier", func(t *testing.T) {
		t.Parallel()
		enc, err := attestcert.ReadEncoding(noAKID)
		if err != nil {
			t.Fatal(err)
		}
		if enc.Has(attestcert.ExtAuthorityKeyID) {
			t.Fatal("the certificate carries the key identifier")
		}
		if _, err := attestcert.Parse(noAKID, attestcert.KindPAI, true); err == nil {
			t.Error("a PAI without an authority key identifier parsed")
		}
		if _, err := attestcert.Parse(noAKID, attestcert.KindPAA, false); err != nil {
			t.Errorf("a PAA without an authority key identifier: %v", err)
		}
	})
}

// TestParseReadsBeyondCryptoX509: an extension carried twice is a profile
// violation of a PAI, and a certificate below v3 is none of the four roles.
func TestParseReadsBeyondCryptoX509(t *testing.T) {
	t.Parallel()
	edited := func(t *testing.T, edit func(tbs *der.Node)) []byte {
		t.Helper()
		n, err := attestcert.DecodeDER(certificate(t, nil))
		if err != nil {
			t.Fatal(err)
		}
		edit(&n.Elements[0])
		return encode(n)
	}
	twice := edited(t, func(tbs *der.Node) {
		exts := &tbs.Elements[len(tbs.Elements)-1].Elements[0]
		exts.Elements = append(exts.Elements, exts.Elements[0])
	})
	if _, err := attestcert.Parse(twice, attestcert.KindPAI, false); !attestcert.IsProfileError(err) || !strings.Contains(err.Error(), "more than one") {
		t.Errorf("an extension twice: %v", err)
	}
	v2 := edited(t, func(tbs *der.Node) { tbs.Elements[0].Elements[0].Bytes = []byte{1} })
	if _, err := attestcert.Parse(v2, attestcert.KindPAI, false); !attestcert.IsProfileError(err) {
		t.Errorf("a v2 PAI: %v", err)
	}
	for _, kind := range []attestcert.Kind{attestcert.KindPAA, attestcert.KindCDSigner} {
		if _, err := attestcert.Parse(v2, kind, false); err == nil || !strings.Contains(err.Error(), kind.String()+" is no X.509 v3") {
			t.Errorf("a v2 %s: %v", kind, err)
		}
	}
}

func encode(n der.Node) []byte {
	content := n.Bytes
	if n.Tag&0x20 != 0 {
		content = nil
		for _, c := range n.Elements {
			content = append(content, encode(c)...)
		}
	}
	return der.EncodeContent(n.Tag, content)
}

// TestParseSizeAndAlgorithm: a traditional certificate ends at 600 bytes, any
// at 10240, a DAC's key is EC P-256, and ML-DSA is refused as such while the
// forward feature is off.
func TestParseSizeAndAlgorithm(t *testing.T) {
	t.Parallel()
	padded := func(n int) []byte {
		return certificate(t, func(c *x509.Certificate) {
			c.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 2, 3}, Value: make([]byte, n)}}
		})
	}
	for n, limit := range map[int]string{400: "at most 600", 11000: "at most 10240"} {
		if _, err := attestcert.Parse(padded(n), attestcert.KindPAI, false); err == nil || !strings.Contains(err.Error(), limit) {
			t.Errorf("%d bytes of padding: %v, want %q", n, err, limit)
		}
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotAfter: attestcert.NonWellDefined, KeyUsage: caUsage,
		BasicConstraintsValid: true, IsCA: true, SubjectKeyId: make([]byte, 20),
	}
	signer, err := x509.CreateCertificate(rand.Reader, c, c, key.PublicKey(), key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attestcert.Parse(signer, attestcert.KindPAA, true); !errors.Is(err, attestcert.ErrMLDSADisabled) {
		t.Errorf("ML-DSA: %v", err)
	}
}

// TestCheckValidityForm: the validity is found with and without a version
// before it, and a certificate that holds none, or a time in another form, is
// refused.
func TestCheckValidityForm(t *testing.T) {
	t.Parallel()
	utc := func(text string) []byte { return der.EncodeContent(der.TagUTCTime, []byte(text)) }
	seq := func(parts ...[]byte) []byte { return der.EncodeContent(0x30, slices.Concat(parts...)) }
	serial := []byte{0x02, 0x01, 0x01}
	version := []byte{0xa0, 0x03, 0x02, 0x01, 0x02}
	good := seq(utc("250101000000Z"), utc("350101000000Z"))
	for _, tc := range []struct {
		name string
		raw  []byte
		ok   bool
	}{
		{"with a version", seq(seq(version, serial, seq(), seq(), good)), true},
		{"without a version", seq(seq(serial, seq(), seq(), good)), true},
		{"notBefore without seconds", seq(seq(serial, seq(), seq(), seq(utc("2501010000Z"), utc("350101000000Z")))), false},
		{"notAfter with a zone offset", seq(seq(serial, seq(), seq(), seq(utc("250101000000Z"), utc("350101000000+0100")))), false},
		{"a validity of one time", seq(seq(serial, seq(), seq(), seq(utc("250101000000Z")))), false},
		{"no validity", seq(seq(serial, seq(), seq())), false},
		{"no TBSCertificate", seq(), false},
		{"no DER", []byte{0x30}, false},
	} {
		if err := attestcert.CheckValidityForm(tc.raw); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want accepted %v", tc.name, err, tc.ok)
		}
	}
}
