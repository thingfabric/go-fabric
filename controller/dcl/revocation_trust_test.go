// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"context"
	"math/big"
	"reflect"
	"strings"
	"testing"
)

// TestDefaultStoreRefusesATestPAA: a store opened without a word on test
// certificates holds a test PAA it was given, and does not trust it.
func TestDefaultStoreRefusesATestPAA(t *testing.T) {
	t.Parallel()
	pki := newTestPKI(t)
	s := openStore(t, CertificateOptions{UpdateInterval: -1})
	if _, err := s.AddCertificate(t.Context(), pki.paa.der, KindPAA, false); err != nil {
		t.Fatal(err)
	}
	if s.AcceptsTestCertificates() {
		t.Error("the store accepts test certificates")
	}
	if m, ok := s.Certificate(pki.paa.skidHex(), GetCertificateOptions{}); ok {
		t.Errorf("the store trusts %+v", m)
	}
	paa, ok := s.PAA(t.Context(), pki.paa.skid())
	if !ok || paa.Production {
		t.Errorf("the validator sees %+v, %v; want the root, marked as no production one", paa, ok)
	}
}

// TestRevocationAnchorsInTheCurrentTrustStore: the PAA behind a CRL is
// looked up in the trust store when the CRL is authenticated. A test PAA
// anchors one although the store does not accept test certificates, since
// the validator decided about the PAA before; a PAA the store no longer
// holds, and a CD signer under its id, anchor none.
func TestRevocationAnchorsInTheCurrentTrustStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, x *revocationFixture)
		want   bool
	}{
		{"a production PAA", func(*testing.T, *revocationFixture) {}, true},
		{"a test PAA", func(t *testing.T, x *revocationFixture) {
			t.Helper()
			x.s.DeleteCertificate(t.Context(), x.pki.paa.skidHex())
			if _, err := x.s.AddCertificate(t.Context(), x.pki.paa.der, KindPAA, false); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"a PAA deleted since the store opened", func(t *testing.T, x *revocationFixture) {
			t.Helper()
			x.s.DeleteCertificate(t.Context(), x.pki.paa.skidHex())
		}, false},
		{"a certificate of another kind under the PAA's id", func(_ *testing.T, x *revocationFixture) {
			x.s.mu.Lock()
			defer x.s.mu.Unlock()
			e := x.s.index[x.pki.paa.skidHex()]
			e.Kind = KindCDSigner
			x.s.index[x.pki.paa.skidHex()] = e
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newRevocationFixture(t)
			tc.change(t, x)
			x.paiCRL(t, crlSpec{revoked: []*big.Int{x.pki.dac.cert.SerialNumber}})
			if got := x.dacRevoked(t); got != tc.want {
				t.Errorf("revoked %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRevocationMatchesNamesAndSerials: the issuer names match by value,
// whatever the case of the hex; a stated name that is not hex matches no
// named entry, and an installed entry without a name matches every one.
func TestRevocationMatchesNamesAndSerials(t *testing.T) {
	t.Parallel()
	x := newRevocationFixture(t)
	x.paiCRL(t, crlSpec{revoked: []*big.Int{x.pki.dac.cert.SerialNumber}})
	dac := x.pki.dac.cert
	revoked := func(serial, issuer []byte) bool {
		t.Helper()
		r, err := x.s.IsRevoked(context.Background(), dac.AuthorityKeyId, serial, issuer)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	serial, name := serialContent(dac.SerialNumber), dac.RawIssuer
	if !revoked(serial, name) || !revoked(serial, nil) {
		t.Error("the listed serial is not revoked under its issuer's name")
	}
	if revoked(serial, []byte("no name")) || revoked(serial, name[1:]) {
		t.Error("what is no name matched the CRL's issuer")
	}
	// The ledger's serials are compared as stated, an installed one as a
	// number.
	if revoked(append([]byte{0}, serial...), name) {
		t.Error("the ledger's serial matched with a leading zero byte")
	}
	akid := hexUpper(dac.AuthorityKeyId)
	if err := x.s.InstallRevocations([]RevocationSetEntry{{IssuerSubjectKeyID: akid, RevokedSerialNumbers: []string{"E1"}}}); err != nil {
		t.Fatal(err)
	}
	for _, issuer := range [][]byte{name, nil, []byte("no name"), x.pki.paa.cert.RawSubject} {
		if !revoked([]byte{0x00, 0xE1}, issuer) {
			t.Errorf("an installed serial without an issuer name is not revoked under %x", issuer)
		}
	}
	// A blank name is stated and is nobody's: it lists the serial for a
	// question without a name only.
	if err := x.s.InstallRevocations([]RevocationSetEntry{{IssuerSubjectKeyID: akid, IssuerName: " ", RevokedSerialNumbers: []string{"00:00:E2"}}}); err != nil {
		t.Fatal(err)
	}
	for _, issuer := range [][]byte{name, []byte("no name")} {
		if revoked([]byte{0xE2}, issuer) {
			t.Errorf("a serial under a blank name is revoked under %x", issuer)
		}
	}
	if !revoked([]byte{0xE2}, nil) {
		t.Error("a serial under a blank name is not revoked for a question without a name")
	}
	// A question that states an empty name asks for no named issuer.
	if revoked(serial, []byte{}) || !revoked([]byte{0xE1}, []byte{}) {
		t.Error("an empty name is taken for every name, or misses an entry without one")
	}
	want := map[string][]InstalledRevocation{akid: {{Serials: [][]byte{{0xE1}}}, {Serials: [][]byte{{0xE2}}, Issuer: []byte{}}}}
	if got := x.s.InstalledRevocations(); !reflect.DeepEqual(got, want) {
		t.Errorf("installed %+v, want %+v", got, want)
	}
}

// TestParseRevocationSetReadsTheStatedKeys: a key counts as it is spelled,
// null is a stated value of another type, and each refusal names the entry
// and what it states.
func TestParseRevocationSetReadsTheStatedKeys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, set, want string }{
		{"a key in another case is another key", `[{"Issuer_Subject_Key_Id":"AB","revoked_serial_numbers":[]}]`, "entry 0: issuer_subject_key_id is no string"},
		{"another case beside the key changes nothing", `[{"issuer_subject_key_id":"AB","Issuer_Name":5,"TYPE":1,"revoked_serial_numbers":[]}]`, ""},
		{"null for the type", `[{"type":null,"issuer_subject_key_id":"AB","revoked_serial_numbers":[]}]`, `entry 0: the type is "null", want "revocation_set"`},
		{"a number for the type", `[{"type":7,"issuer_subject_key_id":"AB","revoked_serial_numbers":[]}]`, `entry 0: the type is "7", want "revocation_set"`},
		{"null for the issuer name", `[{"issuer_subject_key_id":"AB","issuer_name":null,"revoked_serial_numbers":[]}]`, "entry 0: issuer_name is no string"},
		{"an empty issuer name is none", `[{"issuer_subject_key_id":"AB","issuer_name":"","revoked_serial_numbers":[]}]`, ""},
		{"null for the serials", `[{"issuer_subject_key_id":"AB","revoked_serial_numbers":null}]`, "entry 0: revoked_serial_numbers is no list"},
		{"null among the serials", `[{"issuer_subject_key_id":"AB","revoked_serial_numbers":["01",null]}]`, "entry 0: revoked_serial_numbers[1] is no string"},
		{"null for an entry", `[{"issuer_subject_key_id":"AB","revoked_serial_numbers":[]},null]`, "entry 1: no object"},
		{"null for the set", `null`, "is no array of entries"},
		{"text after the set", `[] []`, "is not JSON"},
		{"colons go, the case stays", `[{"issuer_subject_key_id":"a:bC:D","revoked_serial_numbers":["0:0"]}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseRevocationSet([]byte(tc.set))
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("read %+v, %v; want %q", got, err, tc.want)
			}
		})
	}
	got, err := ParseRevocationSet([]byte(`[{"issuer_subject_key_id":"a:bC:D","issuer_name":"AQI=","revoked_serial_numbers":["0:0"]}]`))
	want := []RevocationSetEntry{{IssuerSubjectKeyID: "abCD", IssuerName: "AQI=", RevokedSerialNumbers: []string{"00"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, %v; want %+v", got, err, want)
	}
}
