// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha1" //nolint:gosec // the subject key identifier is SHA-1 by definition (RFC 5280 §4.2.1.2)
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"testing"
	"time"
)

// certificatesMintDN is one Matter attribute of a distinguished name: the
// last arc of its object identifier, its TLV tag and its value.
type certificatesMintDN struct {
	arc   int
	tag   byte
	value uint64
}

// certificatesMintSpec is one certificate of certificatesOwnSet. Its key
// and its issuer's are named; a name has one key (certificatesMintKey).
type certificatesMintSpec struct {
	key, issuerKey  string
	serial          []byte
	subject, issuer []certificatesMintDN
	ca              bool
}

// certificatesMintKey is the P-256 key of name, its scalar the SHA-256 of a
// fixed text.
func certificatesMintKey(t *testing.T, name string) *ecdsa.PrivateKey {
	t.Helper()
	scalar := sha256.Sum256([]byte("go-fabric operational test key " + name))
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalar[:])
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// certificatesMint mints one certificate and returns its TLV and its
// TBSCertificate in DER, both in hex. The DER is crypto/x509's; the TLV is
// written here byte by byte. Neither passes through this package's code,
// and the signature is deterministic, so every run gives the same bytes.
func certificatesMint(t *testing.T, s certificatesMintSpec) (tlvHex, asn1Hex string) {
	t.Helper()
	key, issuerKey := certificatesMintKey(t, s.key), certificatesMintKey(t, s.issuerKey)
	point := func(k *ecdsa.PrivateKey) []byte {
		b, err := k.PublicKey.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	keyID := func(k *ecdsa.PrivateKey) []byte {
		sum := sha1.Sum(point(k)) //nolint:gosec // see the import
		return sum[:]
	}
	notBefore := time.Date(2022, 3, 4, 5, 6, 7, 0, time.UTC)
	notAfter := time.Date(2043, 8, 9, 10, 11, 12, 0, time.UTC)

	// The extensions, in one order in both encodings: basic constraints,
	// key usage, extended key usage (NOC), the two key identifiers.
	var extensions []pkix.Extension
	extension := func(arc int, critical bool, value any) {
		der, err := asn1.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		extensions = append(extensions, pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, arc}, Critical: critical, Value: der})
	}
	extensionsTLV := []byte{0x37, 0x0a, 0x35, 0x01}
	extension(19, true, struct {
		CA bool `asn1:"optional"`
	}{s.ca})
	if s.ca {
		extension(15, true, asn1.BitString{Bytes: []byte{0x06}, BitLength: 7}) // keyCertSign, cRLSign
		extensionsTLV = append(extensionsTLV, 0x29, 0x01, 0x18, 0x24, 0x02, 0x60)
	} else {
		extension(15, true, asn1.BitString{Bytes: []byte{0x80}, BitLength: 1}) // digitalSignature
		extension(37, true, []asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 2}, {1, 3, 6, 1, 5, 5, 7, 3, 1}})
		extensionsTLV = append(extensionsTLV, 0x28, 0x01, 0x18, 0x24, 0x02, 0x01, 0x36, 0x03, 0x04, 0x02, 0x04, 0x01, 0x18)
	}
	extension(14, false, keyID(key))
	extension(35, false, struct {
		ID []byte `asn1:"optional,tag:0"`
	}{keyID(issuerKey)})
	extensionsTLV = append(append(extensionsTLV, 0x30, 0x04, 20), keyID(key)...)
	extensionsTLV = append(append(extensionsTLV, 0x30, 0x05, 20), keyID(issuerKey)...)
	extensionsTLV = append(extensionsTLV, 0x18)

	name := func(attributes []certificatesMintDN) (n pkix.Name) {
		for _, a := range attributes {
			n.ExtraNames = append(n.ExtraNames, pkix.AttributeTypeAndValue{
				Type:  asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, a.arc},
				Value: asn1.RawValue{Tag: asn1.TagUTF8String, Bytes: fmt.Appendf(nil, "%016X", a.value)},
			})
		}
		return n
	}
	der, err := x509.CreateCertificate(nil, &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(s.serial), Subject: name(s.subject), NotBefore: notBefore, NotAfter: notAfter,
		ExtraExtensions: extensions, SignatureAlgorithm: x509.ECDSAWithSHA256,
	}, &x509.Certificate{Subject: name(s.issuer), PublicKey: &issuerKey.PublicKey}, &key.PublicKey, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	var signature struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(c.Signature, &signature); err != nil {
		t.Fatal(err)
	}

	nameTLV := func(tag byte, attributes []certificatesMintDN) []byte {
		b := []byte{0x37, tag}
		for _, a := range attributes {
			b = binary.LittleEndian.AppendUint64(append(b, 0x27, a.tag), a.value)
		}
		return append(b, 0x18)
	}
	seconds := func(at time.Time) uint32 { // since 2000-01-01, Matter's epoch
		return uint32(at.Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) / time.Second) //nolint:gosec // two fixed dates before 2136
	}
	b := append([]byte{0x15, 0x30, 0x01, byte(len(s.serial))}, s.serial...)
	b = append(b, 0x24, 0x02, 0x01)
	b = append(b, nameTLV(0x03, s.issuer)...)
	b = binary.LittleEndian.AppendUint32(append(b, 0x26, 0x04), seconds(notBefore))
	b = binary.LittleEndian.AppendUint32(append(b, 0x26, 0x05), seconds(notAfter))
	b = append(b, nameTLV(0x06, s.subject)...)
	b = append(append(b, 0x24, 0x07, 0x01, 0x24, 0x08, 0x01, 0x30, 0x09, 65), point(key)...)
	b = append(b, extensionsTLV...)
	b = append(b, 0x30, 0x0b, 64)
	b = append(b, signature.R.FillBytes(make([]byte, 32))...)
	b = append(b, signature.S.FillBytes(make([]byte, 32))...)
	return hex.EncodeToString(append(b, 0x18)), hex.EncodeToString(c.RawTBSCertificate)
}

// TestCertificatesOwnSetIsMinted makes certificatesOwnSet again and holds
// its literals to the result. The literals stay the expected values of the
// other tests; when the set has to change, change it here and take the
// values this test prints.
func TestCertificatesOwnSetIsMinted(t *testing.T) {
	t.Parallel()
	rootDN := []certificatesMintDN{{4, 20, 0xB1C6A9D25E7F0041}}
	icacDN := []certificatesMintDN{{3, 19, 0xB1C6A9D25E7F0052}}
	nocDN := []certificatesMintDN{{1, 17, 0xA7D3051E9B4C2F68}, {5, 21, 0xE96F13B8047AD25C}}
	set := certificatesSetByName(t, certificatesOwnSet)
	for _, c := range []struct {
		name, tlv, asn1 string
		spec            certificatesMintSpec
	}{
		{"root", set.rootTLV, set.rootASN1, certificatesMintSpec{
			key: "root", issuerKey: "root", serial: certificatesHex(t, "2b91f4d0637ce85a"), subject: rootDN, issuer: rootDN, ca: true,
		}},
		{"intermediate", set.icacTLV, set.icacASN1, certificatesMintSpec{
			key: "icac", issuerKey: "root", serial: certificatesHex(t, "4706e3a85dc219bf"), subject: icacDN, issuer: rootDN, ca: true,
		}},
		{"operational", set.nocTLV, set.nocASN1, certificatesMintSpec{
			key: "noc", issuerKey: "icac", serial: certificatesHex(t, "63d81a2f9e74b50c"), subject: nocDN, issuer: icacDN,
		}},
	} {
		tlvHex, asn1Hex := certificatesMint(t, c.spec)
		if tlvHex != c.tlv {
			t.Errorf("%s certificate: minted TLV\n%s\nthe set has\n%s", c.name, tlvHex, c.tlv)
		}
		if asn1Hex != c.asn1 {
			t.Errorf("%s certificate: minted ASN1\n%s\nthe set has\n%s", c.name, asn1Hex, c.asn1)
		}
	}
}
