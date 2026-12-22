// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// KeyFormat is the key casing an OTBR's REST surface uses
// (OtbrRestCapability.ts:9-18): pascal on older builds, camel on
// post-2024 builds.
type KeyFormat string

// The key formats.
const (
	KeyFormatCamel  KeyFormat = "camel"
	KeyFormatPascal KeyFormat = "pascal"
)

// object is a JSON object by its keys in lower case, so a key reads alike
// in either casing, the acronyms (MACCounters, macCounters) included.
type object map[string]json.RawMessage

func asObject(raw json.RawMessage) (object, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, false
	}
	out := make(object, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out, true
}

func (o object) get(key string) json.RawMessage { return o[strings.ToLower(key)] }

// keyFormat classifies a body by its key casing (caseNormalizer.ts:32-47):
// an upper-case first letter on any key is pascal, a non-empty object of
// lower-case-first keys camel, everything else no signal ("").
func keyFormat(body json.RawMessage) KeyFormat {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(body, &m) // another shape has no keys
	delete(m, "")
	for key := range m {
		if key[0] >= 'A' && key[0] <= 'Z' {
			return KeyFormatPascal
		}
	}
	if len(m) > 0 {
		return KeyFormatCamel
	}
	return ""
}

func asList(raw json.RawMessage) ([]json.RawMessage, bool) {
	var l []json.RawMessage
	err := json.Unmarshal(raw, &l)
	return l, err == nil && l != nil
}

func asString(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// asNumber is a finite JSON number (OtbrRestClient.ts:110-125,
// translation.ts:44-46); false otherwise.
func asNumber(raw json.RawMessage) (float64, bool) {
	var f *float64
	if json.Unmarshal(raw, &f) != nil || f == nil {
		return 0, false
	}
	return *f, true
}

// asUint is a finite JSON number that is an integer within [0, max].
func asUint(raw json.RawMessage, maxValue uint64) (uint64, bool) {
	f, ok := asNumber(raw)
	if !ok || f < 0 || f != math.Trunc(f) || f > float64(maxValue) {
		return 0, false
	}
	return uint64(f), true
}

// asUint64 is a 64-bit counter (translation.ts:140-160): a decimal string,
// or a number, its fraction cut off; false outside uint64's range.
func asUint64(raw json.RawMessage) (uint64, bool) {
	digits, isString := asString(raw)
	if !isString {
		digits = string(bytes.TrimSpace(raw)) // exact also past 2^53
	}
	if n, err := strconv.ParseUint(digits, 10, 64); err == nil {
		return n, true
	}
	f, ok := asNumber(raw) // false for a string
	if f = math.Trunc(f); !ok || f < 0 || f >= math.MaxUint64 {
		return 0, false
	}
	return uint64(f), true
}

// fields reads a record whose every field read is required; err keeps the
// first failure, a record's within it included.
type fields struct {
	rec   object
	where string
	err   *error
}

// read has fn read the record rec, named where in an error.
func read[T any](rec object, where string, fn func(*fields) T) (T, error) {
	var err error
	v := fn(&fields{rec: rec, where: where, err: &err})
	return v, err
}

func (f *fields) fail(key, want string) {
	if *f.err == nil {
		*f.err = protocolError("%s: field %s is missing or not %s", f.where, key, want)
	}
}

func (f *fields) uint(key string, maxValue uint64) uint64 {
	n, ok := asUint(f.rec.get(key), maxValue)
	if !ok {
		f.fail(key, "an integer in its range")
	}
	return n
}

func (f *fields) uint64(key string) uint64 {
	n, ok := asUint64(f.rec.get(key))
	if !ok {
		f.fail(key, "a 64-bit counter")
	}
	return n
}

func (f *fields) str(key string) string {
	s, ok := asString(f.rec.get(key))
	if !ok {
		f.fail(key, "a string")
	}
	return s
}

func (f *fields) hex(key string, n int) []byte {
	b, err := parseHexBytes(f.str(key), f.where+"."+key, n)
	if *f.err == nil {
		*f.err = err
	}
	return b
}

func (f *fields) rloc16(key string) uint16 {
	n, ok := parseRloc16(f.rec.get(key))
	if !ok {
		f.fail(key, "an RLOC16")
	}
	return n
}

func (f *fields) object(key string) *fields {
	rec, ok := asObject(f.rec.get(key))
	if !ok {
		f.fail(key, "an object")
	}
	return &fields{rec: rec, where: f.where + "." + key, err: f.err}
}

// list is the objects of the array key.
func (f *fields) list(key string) []*fields {
	l, ok := asList(f.rec.get(key))
	if !ok {
		f.fail(key, "an array")
	}
	out := make([]*fields, 0, len(l))
	for _, raw := range l {
		rec, ok := asObject(raw)
		if !ok {
			f.fail(key, "an array of objects")
		}
		out = append(out, &fields{rec: rec, where: f.where + "." + key, err: f.err})
	}
	return out
}

var hexDigits = regexp.MustCompile(`^[0-9a-fA-F]*$`)

// parseHexBytes decodes hex, refusing non-hex characters, an odd length
// and, with expectedLen > 0, a wrong byte count (parseHexBytes.ts:10-28).
func parseHexBytes(s, where string, expectedLen int) ([]byte, error) {
	if !hexDigits.MatchString(s) {
		return nil, protocolError("%s: not hex", where)
	}
	if len(s)%2 != 0 {
		return nil, protocolError("%s: odd hex length", where)
	}
	if expectedLen > 0 && len(s) != expectedLen*2 {
		return nil, protocolError("%s: expected %d bytes, got %d", where, expectedLen, len(s)/2)
	}
	b, _ := hex.DecodeString(s)
	return b, nil
}

var rloc16String = regexp.MustCompile(`^(?:0x[0-9a-fA-F]{1,4}|\d{1,5})$`)

// parseRloc16 reads a 16-bit RLOC from a JSON number (legacy builds) or a
// hex string like "0x4800" (post-2024 builds); false for an absent,
// malformed or out-of-range value (parseHexBytes.ts:33-47).
func parseRloc16(raw json.RawMessage) (uint16, bool) {
	s, ok := asString(raw)
	if !ok {
		n, ok := asUint(raw, math.MaxUint16)
		return uint16(n), ok //nolint:gosec // G115: bounded by asUint
	}
	if !rloc16String.MatchString(s) {
		return 0, false
	}
	digits, isHex := strings.CutPrefix(s, "0x")
	base := 10
	if isHex {
		base = 16
	}
	n, err := strconv.ParseUint(digits, base, 16)
	return uint16(n), err == nil //nolint:gosec // G115: parsed as 16 bits
}
