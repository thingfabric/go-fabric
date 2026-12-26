// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclCertificateService.ts (matter.js) — pin lifts are followed function by function.

// Package revocation holds what a host itself knows to be revoked, beside the
// ledger: the revocation set connectedhomeip's generate_revocation_set.py
// writes (ParseSet), the entries installed from it (Installed) and the match
// of a certificate against an entry (Entry, SameName), which the entries of a
// CRL share. controller/attestation's trust store and controller/dcl's
// certificate store both hold an Installed.
//
// It is module-internal: a host reaches it through those two.
package revocation

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/internal/dclcert"
)

// Serials is a set of certificate serial numbers: a CRL's by the content
// octets of their DER INTEGER, an installed entry's by their [serialValue].
type Serials map[string]struct{}

// Add puts serial into the set.
func (s Serials) Add(serial []byte) { s[string(serial)] = struct{}{} }

// Has reports whether serial is in the set.
func (s Serials) Has(serial []byte) bool {
	_, ok := s[string(serial)]
	return ok
}

// Entry is DclCertificateService.RevocationEntry
// (DclCertificateService.ts:2543-2546): one authority's revoked serials
// and the DER of its Name: nil for an installed entry that
// names no issuer, empty for one that states a blank name.
type Entry struct {
	Serials Serials
	Issuer  []byte
}

// Lists reports whether the entry is for the issuer and names the serial
// (matchRevocation, DclCertificateService.ts:287-300 at 2fc8945be). With no name
// stated on one side, nil, the issuer is not compared. What is stated and is no
// Name, a blank one among them, is no other's.
func (e *Entry) Lists(serial, issuer []byte) bool {
	return e.Serials.Has(serial) && (issuer == nil || e.Issuer == nil || SameName(e.Issuer, issuer))
}

// AnyLists reports whether one of entries lists the serial for the issuer.
func AnyLists(entries []Entry, serial, issuer []byte) bool {
	return slices.ContainsFunc(entries, func(e Entry) bool { return e.Lists(serial, issuer) })
}

// SetEntry is what [Installed.Install] takes per authority
// (DclCertificateService.RevocationSetEntry,
// DclCertificateService.ts:2500-2512).
type SetEntry struct {
	// IssuerSubjectKeyID names the authority; colons between the bytes are
	// allowed.
	IssuerSubjectKeyID string
	// IssuerName is base64 of the issuer's Name DER; "" matches on the key
	// identifier alone.
	IssuerName string
	// RevokedSerialNumbers are hex, with or without colons.
	RevokedSerialNumbers []string
}

// InstalledEntry is DclCertificateService.InstalledRevocation
// (DclCertificateService.ts:2537-2540), as
// [Installed.Entries] reports it.
type InstalledEntry struct {
	// Serials are the revoked serial numbers, big-endian without leading zero
	// bytes, in ascending order of their bytes.
	Serials [][]byte
	// Issuer is the DER of the issuer's Name, nil when the entry states none
	// and empty when it states a blank one.
	Issuer []byte
}

// ErrInvalidSet wraps every refusal of [ParseSet] and [Installed.Install]
// (matter.js ImplementationError).
var ErrInvalidSet = errors.New("attestation: invalid revocation set")

func setErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSet, fmt.Sprintf(format, args...))
}

// serialValue is a serial number without its leading zero bytes, one zero byte
// for zero, so a certificate's DER INTEGER content (00E1…) and a set's number
// (E1…) agree (canonicalSerial, DclCertificateService.ts:345-349).
func serialValue(serial []byte) []byte {
	if v := bytes.TrimLeft(serial, "\x00"); len(v) > 0 {
		return v
	}
	return []byte{0}
}

// statedHex is statedHex (DclCertificateService.ts:83-91): a field without
// colons, refused unless it is a non-empty, even number of hex digits.
func statedHex(value, field string, index int) ([]byte, error) {
	stated := strings.ReplaceAll(value, ":", "")
	b, err := hex.DecodeString(stated)
	if stated == "" || err != nil {
		return nil, setErrorf("Revocation set, entry %d: %s is %q, want hex digits, an even number", index, field, stated)
	}
	return b, nil
}

// statedIssuerName is statedIssuerName and issuerDnOf
// (DclCertificateService.ts:106-136): the Name DER an entry states as base64,
// nil when it states none, empty when it states only whitespace.
func statedIssuerName(value string, index int) ([]byte, error) {
	if value == "" {
		return nil, nil
	}
	name, err := forgivingBase64(value)
	if err != nil {
		return nil, setErrorf("Revocation set, entry %d: issuer_name is no base64: %v", index, err)
	}
	return name, nil
}

// forgivingBase64 is atob, which Bytes.fromBase64 (packages/general/src/
// util/Bytes.ts:115-123) decodes with: ASCII whitespace dropped, padding
// optional.
func forgivingBase64(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\n\f\r", r) {
			return -1
		}
		return r
	}, s)
	if len(s)%4 == 0 {
		s = strings.TrimSuffix(strings.TrimSuffix(s, "="), "=")
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// Installed is the revocations a host supplied, by the key identifier of
// their authority: #installedRevocations (DclCertificateService.ts:392-393).
// They live in memory and are only ever added to. The zero value is empty and
// ready; it is safe for concurrent use.
type Installed struct {
	mu      sync.Mutex
	entries map[string][]Entry
}

// Report says what one [Installed.Install] did.
type Report struct {
	// Entries is how many entries were given, Serials how many serial numbers
	// they state.
	Entries, Serials int
	// Added is how many of those no installed entry of the same authority and
	// issuer name had yet.
	Added int
}

// Install adds the serials of entries, all or none (installRevocations,
// DclCertificateService.ts:725-758).
func (i *Installed) Install(entries []SetEntry) (Report, error) {
	type read struct {
		akid    string
		issuer  []byte
		serials [][]byte
	}
	reads := make([]read, 0, len(entries))
	for n := range entries {
		e := &entries[n]
		akid, err := statedHex(e.IssuerSubjectKeyID, "issuerSubjectKeyId", n)
		if err != nil {
			return Report{}, err
		}
		issuer, err := statedIssuerName(e.IssuerName, n)
		if err != nil {
			return Report{}, err
		}
		r := read{akid: dclcert.HexUpper(akid), issuer: issuer, serials: make([][]byte, len(e.RevokedSerialNumbers))}
		for j, serial := range e.RevokedSerialNumbers {
			stated, err := statedHex(serial, fmt.Sprintf("revokedSerialNumbers[%d]", j), n)
			if err != nil {
				return Report{}, err
			}
			r.serials[j] = serialValue(stated)
		}
		reads = append(reads, r)
	}
	report := Report{Entries: len(reads)}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.entries == nil {
		i.entries = map[string][]Entry{}
	}
	for _, r := range reads {
		installed := i.entries[r.akid]
		k := slices.IndexFunc(installed, func(e Entry) bool {
			return bytes.Equal(e.Issuer, r.issuer) && (e.Issuer == nil) == (r.issuer == nil)
		})
		if k < 0 {
			installed = append(installed, Entry{Serials: Serials{}, Issuer: r.issuer})
			k = len(installed) - 1
			i.entries[r.akid] = installed
		}
		for _, serial := range r.serials {
			report.Serials++
			if !installed[k].Serials.Has(serial) {
				installed[k].Serials.Add(serial)
				report.Added++
			}
		}
	}
	return report, nil
}

// Lists reports whether an installed entry names the certificate with serial,
// the content of its DER INTEGER, that the authority with the key identifier
// akid issued under the name issuer (see [Entry.Lists]).
func (i *Installed) Lists(akid, serial, issuer []byte) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return AnyLists(i.entries[dclcert.HexUpper(akid)], serialValue(serial), issuer)
}

// Authorities is how many authorities have an installed entry.
func (i *Installed) Authorities() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.entries)
}

// Entries returns a copy of what is installed, by the key identifier of the
// authority in upper-case hex.
func (i *Installed) Entries() map[string][]InstalledEntry {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make(map[string][]InstalledEntry, len(i.entries))
	for akid, entries := range i.entries {
		list := make([]InstalledEntry, len(entries))
		for n, e := range entries {
			serials := make([][]byte, 0, len(e.Serials))
			for _, serial := range slices.Sorted(maps.Keys(e.Serials)) {
				serials = append(serials, []byte(serial))
			}
			list[n] = InstalledEntry{Serials: serials, Issuer: bytes.Clone(e.Issuer)}
		}
		out[akid] = list
	}
	return out
}

// ParseSet reads the JSON of connectedhomeip's
// generate_revocation_set.py for [Installed.Install]: a host that runs the
// script itself needs no ledger for revocations (parseRevocationSet,
// DclCertificateService.ts:2190-2217). Members it has no use for do no harm;
// member names must match in case.
func ParseSet(data []byte) ([]SetEntry, error) {
	if !json.Valid(data) {
		var v any
		return nil, setErrorf("Revocation set is not JSON: %v", json.Unmarshal(data, &v))
	}
	list, ok := jsonAs[[]json.RawMessage](data, '[')
	if !ok {
		return nil, setErrorf("Revocation set is no array of entries")
	}
	out := make([]SetEntry, len(list))
	for i, item := range list {
		// A map keeps the keys' case; the fields of a struct would match
		// another one.
		fields, ok := jsonAs[map[string]json.RawMessage](item, '{')
		if !ok {
			return nil, setErrorf("Revocation set, entry %d: no object", i)
		}
		var err error
		if out[i], err = parseSetEntry(fields, i); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func parseSetEntry(fields map[string]json.RawMessage, index int) (SetEntry, error) {
	const setType = "revocation_set"
	if stated, ok := fields["type"]; ok {
		text, isText := jsonAs[string](stated, '"')
		if !isText {
			text = string(stated)
		}
		if !isText || text != setType {
			return SetEntry{}, setErrorf("Revocation set, entry %d: the type is %q, want %q", index, text, setType)
		}
	}
	stated := func(raw json.RawMessage, field string) (string, error) {
		text, ok := jsonAs[string](raw, '"')
		if !ok {
			return "", setErrorf("Revocation set, entry %d: %s is no string", index, field)
		}
		return text, nil
	}
	hexField := func(raw json.RawMessage, field string) (string, error) {
		text, err := stated(raw, field)
		if err != nil {
			return "", err
		}
		if _, err := statedHex(text, field, index); err != nil {
			return "", err
		}
		return strings.ReplaceAll(text, ":", ""), nil
	}
	var e SetEntry
	var err error
	if e.IssuerSubjectKeyID, err = hexField(fields["issuer_subject_key_id"], "issuer_subject_key_id"); err != nil {
		return SetEntry{}, err
	}
	if name, ok := fields["issuer_name"]; ok {
		if e.IssuerName, err = stated(name, "issuer_name"); err != nil {
			return SetEntry{}, err
		}
		if _, err := statedIssuerName(e.IssuerName, index); err != nil {
			return SetEntry{}, err
		}
	}
	serials, ok := jsonAs[[]json.RawMessage](fields["revoked_serial_numbers"], '[')
	if !ok {
		return SetEntry{}, setErrorf("Revocation set, entry %d: revoked_serial_numbers is no list", index)
	}
	e.RevokedSerialNumbers = make([]string, len(serials))
	for j, serial := range serials {
		if e.RevokedSerialNumbers[j], err = hexField(serial, fmt.Sprintf("revoked_serial_numbers[%d]", j)); err != nil {
			return SetEntry{}, err
		}
	}
	return e, nil
}

// jsonAs decodes a value of the JSON type that begins with open; false for
// any other type, null and an absent value among them.
func jsonAs[T any](raw json.RawMessage, open byte) (v T, ok bool) {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	if len(raw) == 0 || raw[0] != open {
		return v, false
	}
	ok = json.Unmarshal(raw, &v) == nil
	return v, ok
}
