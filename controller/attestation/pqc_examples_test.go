// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

// The ML-DSA attestation certificates of the PQC Phase 1 tests: two PAAs,
// five PAIs and two DACs, minted here from fixed seeds, so every run sees
// the same bytes. They have the shape of the nine example certificates
// matter.js's tests read (PqcAnnexHCertificates.ts) and carry their names;
// TestPqcAnnexHCertificatesParityMatterJS holds the two sets to each other.

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/sha1" //nolint:gosec // the subject key identifier is SHA-1 by definition (RFC 5280 §4.2.1.2)
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"fmt"
	"io"
	"math/big"
	"slices"
	"sync"
	"testing"
	"time"
)

// PQCExampleSpec describes one certificate: its kind, the algorithm of its
// key, the algorithm of its signature, the name of its issuer (its own for
// a PAA) and its product id (0: none).
type PQCExampleSpec struct {
	Name, Kind string
	Key        KeyAlgorithm
	Sig        x509.SignatureAlgorithm
	Issuer     string
	ProductID  uint16
}

// PQCExamples are the certificates, issuers first.
var PQCExamples = []PQCExampleSpec{
	{"paaMlDsa65", "PAA", KeyMLDSA65, x509.MLDSA65, "paaMlDsa65", 0},
	{"paaMlDsa44", "PAA", KeyMLDSA44, x509.MLDSA44, "paaMlDsa44", 0},
	{"paiMlDsa65ByPaaMlDsa65", "PAI", KeyMLDSA65, x509.MLDSA65, "paaMlDsa65", 0x8065},
	{"paiMlDsa44ByPaaMlDsa65", "PAI", KeyMLDSA44, x509.MLDSA65, "paaMlDsa65", 0x8065},
	{"paiEcdsaByPaaMlDsa65", "PAI", KeyECDSAP256, x509.MLDSA65, "paaMlDsa65", 0x8065},
	{"paiMlDsa44ByPaaMlDsa44", "PAI", KeyMLDSA44, x509.MLDSA44, "paaMlDsa44", 0x8044},
	{"paiEcdsaByPaaMlDsa44", "PAI", KeyECDSAP256, x509.MLDSA44, "paaMlDsa44", 0x8044},
	{"dacByPaiMlDsa65", "DAC", KeyECDSAP256, x509.MLDSA65, "paiMlDsa65ByPaaMlDsa65", 0x8065},
	{"dacByPaiMlDsa44", "DAC", KeyECDSAP256, x509.MLDSA44, "paiMlDsa44ByPaaMlDsa65", 0x8065},
}

// PQCExample is the certificate name, parsed anew for every caller.
func PQCExample(t *testing.T, name string) *x509.Certificate {
	t.Helper()
	ders, err := pqcExampleDERs()
	if err != nil {
		t.Fatal(err)
	}
	der, ok := ders[name]
	if !ok {
		t.Fatalf("no PQC example certificate %s", name)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return c
}

// pqcExampleDERs mints the certificates once per test binary.
var pqcExampleDERs = sync.OnceValues(func() (map[string][]byte, error) {
	ders, certs, keys := map[string][]byte{}, map[string]*x509.Certificate{}, map[string]crypto.Signer{}
	for i, s := range PQCExamples {
		key, err := pqcExampleKey(s.Name, s.Key)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		keys[s.Name] = key
		tmpl, err := pqcExampleTemplate(s, int64(i+1), key.Public())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		parent := certs[s.Issuer]
		if parent == nil {
			parent = tmpl
		}
		// CreateCertificate copies the issuer's key identifier only where
		// the two subjects differ; a DAC here has its PAI's subject.
		tmpl.AuthorityKeyId = parent.SubjectKeyId
		mint := func() (*x509.Certificate, error) {
			der, err := x509.CreateCertificate(nil, tmpl, parent, key.Public(), keys[s.Issuer])
			if err != nil {
				return nil, err
			}
			return x509.ParseCertificate(der)
		}
		c, err := mint()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		// CreateCertificate writes keyUsage before basicConstraints,
		// matter.js's certificates have them the other way round. Extra
		// extensions replace its own and keep their order.
		tmpl.ExtraExtensions = slices.Clone(c.Extensions)
		slices.SortStableFunc(tmpl.ExtraExtensions, func(a, b pkix.Extension) int {
			return pqcExtensionRank(a) - pqcExtensionRank(b)
		})
		if c, err = mint(); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		certs[s.Name], ders[s.Name] = c, c.Raw
	}
	return ders, nil
})

// pqcExtensionRank puts basicConstraints first and leaves the rest as it is.
func pqcExtensionRank(e pkix.Extension) int {
	if e.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 19}) {
		return 0
	}
	return 1
}

func pqcExampleTemplate(s PQCExampleSpec, serial int64, pub crypto.PublicKey) (*x509.Certificate, error) {
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	skid := sha1.Sum(spki) //nolint:gosec // see the import
	id := func(arc int, v uint16) pkix.AttributeTypeAndValue {
		return pkix.AttributeTypeAndValue{
			Type:  asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 2, arc},
			Value: asn1.RawValue{Tag: asn1.TagUTF8String, Bytes: fmt.Appendf(nil, "%04X", v)},
		}
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{ExtraNames: []pkix.AttributeTypeAndValue{id(1, 0xFFF1)}},
		NotBefore:             time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2045, 1, 1, 0, 0, 0, 0, time.UTC),
		BasicConstraintsValid: true,
		SubjectKeyId:          skid[:],
	}
	if s.ProductID != 0 {
		tmpl.Subject.ExtraNames = append(tmpl.Subject.ExtraNames, id(2, s.ProductID))
	}
	switch s.Kind {
	case "PAA":
		tmpl.KeyUsage, tmpl.IsCA, tmpl.MaxPathLen = x509.KeyUsageCertSign|x509.KeyUsageCRLSign, true, 1
	case "PAI":
		tmpl.KeyUsage, tmpl.IsCA, tmpl.MaxPathLenZero = x509.KeyUsageCertSign|x509.KeyUsageCRLSign, true, true
	default:
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	}
	return tmpl, nil
}

// pqcExampleKey is the key of certificate name, its seed (ML-DSA) or
// scalar (P-256) the SHA-256 of a fixed text.
func pqcExampleKey(name string, alg KeyAlgorithm) (crypto.Signer, error) {
	seed := sha256.Sum256([]byte("go-fabric PQC example key " + name))
	params := mldsa.MLDSA65()
	switch alg {
	case KeyECDSAP256:
		return ecdsa.ParseRawPrivateKey(elliptic.P256(), seed[:])
	case KeyMLDSA44:
		params = mldsa.MLDSA44()
	case KeyMLDSA65:
	}
	k, err := mldsa.NewPrivateKey(params, seed[:])
	if err != nil {
		return nil, err
	}
	return deterministicMLDSA{k}, nil
}

// deterministicMLDSA signs with ML-DSA's deterministic variant.
type deterministicMLDSA struct{ *mldsa.PrivateKey }

func (k deterministicMLDSA) Sign(_ io.Reader, message []byte, opts crypto.SignerOpts) ([]byte, error) {
	return k.SignDeterministic(message, opts)
}
