// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package revocation

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// name is the DER of a Name with the common name cn.
func name(cn string) []byte {
	atv := append([]byte{0x06, 0x03, 0x55, 0x04, 0x03, 0x0c, byte(len(cn))}, cn...)
	seq := append([]byte{0x30, byte(len(atv))}, atv...)
	set := append([]byte{0x31, byte(len(seq))}, seq...)
	return append([]byte{0x30, byte(len(set))}, set...)
}

// TestInstalled: a set read and installed lists its certificates by authority,
// serial number and issuer name; the report counts what was new.
func TestInstalled(t *testing.T) {
	t.Parallel()
	issuer := name("PAA")
	set := `[
		{"type": "revocation_set", "issuer_subject_key_id": "ab:cd", "issuer_name": "` + base64.StdEncoding.EncodeToString(issuer) + `",
		 "revoked_serial_numbers": ["00E1", "0", "e1"], "crl_signer_cert": 1}
	]`
	if _, err := ParseSet([]byte(set)); !errors.Is(err, ErrInvalidSet) || !strings.Contains(err.Error(), "entry 0: revoked_serial_numbers[1]") {
		t.Fatalf("an odd number of digits: %v", err)
	}
	entries, err := ParseSet([]byte(strings.Replace(set, `"0"`, `"00"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	var in Installed
	if in.Lists([]byte{0xab, 0xcd}, []byte{0xe1}, issuer) {
		t.Fatal("the zero value lists a certificate")
	}
	// 00E1 and e1 are one serial number.
	if r, err := in.Install(entries); err != nil || r != (Report{Entries: 1, Serials: 3, Added: 2}) {
		t.Fatalf("Install = %+v, %v", r, err)
	}
	if r, err := in.Install(entries); err != nil || r != (Report{Entries: 1, Serials: 3}) {
		t.Fatalf("the same set again = %+v, %v", r, err)
	}
	for _, tc := range []struct {
		akid, serial string
		issuer       []byte
		want         bool
	}{
		{"abcd", "00e1", issuer, true},
		{"abcd", "00", nil, true},
		{"abcd", "00e1", name("paa"), true},
		{"abcd", "00e1", name("PAI"), false},
		{"abcd", "00e2", issuer, false},
		{"abce", "00e1", issuer, false},
	} {
		akid, _ := hex.DecodeString(tc.akid)
		serial, _ := hex.DecodeString(tc.serial)
		if got := in.Lists(akid, serial, tc.issuer); got != tc.want {
			t.Errorf("Lists(%s, %s, %x) = %v", tc.akid, tc.serial, tc.issuer, got)
		}
	}
	if e := in.Entries()["ABCD"]; in.Authorities() != 1 || len(e) != 1 || len(e[0].Serials) != 2 {
		t.Fatalf("Entries = %v", in.Entries())
	}
}

// TestInstallAllOrNone: an entry that states no usable key identifier, name or
// serial number is named, and nothing of its set is installed.
func TestInstallAllOrNone(t *testing.T) {
	t.Parallel()
	good := SetEntry{IssuerSubjectKeyID: "AB", RevokedSerialNumbers: []string{"01"}}
	for want, bad := range map[string]SetEntry{
		"entry 1: issuerSubjectKeyId":      {},
		"entry 1: issuer_name":             {IssuerSubjectKeyID: "AB", IssuerName: "*"},
		"entry 1: revokedSerialNumbers[0]": {IssuerSubjectKeyID: "AB", RevokedSerialNumbers: []string{"x"}},
	} {
		var in Installed
		if _, err := in.Install([]SetEntry{good, bad}); !errors.Is(err, ErrInvalidSet) || !strings.Contains(err.Error(), want) || in.Authorities() != 0 {
			t.Errorf("%s: %v, %d authorities installed", want, err, in.Authorities())
		}
	}
}

// TestParseSetRefuses: what is no revocation set is refused with the place
// that is wrong.
func TestParseSetRefuses(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`{`:                                 "is not JSON",
		`{}`:                                "no array",
		`[1]`:                               "entry 0: no object",
		`[{"type": "other"}]`:               "the type is",
		`[{"issuer_subject_key_id": 1}]`:    "issuer_subject_key_id is no string",
		`[{"issuer_subject_key_id": "AB"}]`: "revoked_serial_numbers is no list",
		`[{"issuer_subject_key_id": "AB", "issuer_name": 1}]`:                                 "issuer_name is no string",
		`[{"issuer_subject_key_id": "AB", "issuer_name": "*"}]`:                               "issuer_name is no base64",
		`[{"issuer_subject_key_id": "AB", "issuer_name": "", "revoked_serial_numbers": [1]}]`: "revoked_serial_numbers[0] is no string",
	} {
		if _, err := ParseSet([]byte(in)); !errors.Is(err, ErrInvalidSet) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
}
