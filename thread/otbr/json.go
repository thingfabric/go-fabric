// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"math"
	"reflect"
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

// entryList is the first [maxEntries] entries of a JSON array; more is that
// it has further ones.
type entryList struct {
	list []json.RawMessage
	more bool
}

// firstEntries is [asList] of an array of any length: the entries past the
// bound are not decoded.
func firstEntries(raw json.RawMessage) (entryList, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, err := dec.Token(); err != nil || open != json.Delim('[') {
		return entryList{}, false
	}
	out := entryList{list: []json.RawMessage{}}
	for dec.More() {
		if len(out.list) == maxEntries {
			out.more = true
			break
		}
		var entry json.RawMessage
		if err := dec.Decode(&entry); err != nil {
			return entryList{}, false
		}
		out.list = append(out.list, entry)
	}
	return out, true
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

// A wire struct is one JSON object of the REST surface, its keys in the json
// tags. encoding/json matches a key without regard to its case, so a struct
// reads both casings, the acronyms (MACCounters, macCounters) included. Its
// members are of the field types below, which every record must carry, or raw
// JSON where the member may be missing.

// field is a required member of a wire struct. A value of another shape does
// not end the decoding: [checkFields] names the first member that has none.
type field interface {
	// check is the error of the member called key of the record where.
	check(where, key string) error
}

// scalar is a field read as a T, ok once the record carried one.
type scalar[T any] struct {
	value T
	ok    bool
}

func (s scalar[T]) missing(where, key, want string) error {
	if s.ok {
		return nil
	}
	return protocolError("%s: field %s is missing or not %s", where, key, want)
}

// integer is a JSON number that is an integer a T holds.
type integer[T uint8 | uint16 | uint32] struct{ scalar[T] }

func (i *integer[T]) UnmarshalJSON(raw []byte) error {
	n, ok := asUint(raw, uint64(^T(0)))
	i.value, i.ok = T(n), ok
	return nil
}

func (i integer[T]) check(where, key string) error {
	return i.missing(where, key, "an integer in its range")
}

// sign is the sign of a JSON number, -1, 0 or 1: a parent priority
// (parentPriorityFromInt, translation.ts:74-78).
type sign struct{ scalar[int8] }

func (s *sign) UnmarshalJSON(raw []byte) error {
	f, ok := asNumber(raw)
	s.value, s.ok = int8(cmp.Compare(f, 0)), ok //nolint:gosec // G115: -1, 0 or 1
	return nil
}

func (s sign) check(where, key string) error { return s.missing(where, key, "a number") }

// counter is a 64-bit counter ([asUint64]).
type counter struct{ scalar[uint64] }

func (c *counter) UnmarshalJSON(raw []byte) error {
	c.value, c.ok = asUint64(raw)
	return nil
}

func (c counter) check(where, key string) error { return c.missing(where, key, "a 64-bit counter") }

// text is a JSON string.
type text struct{ scalar[string] }

func (s *text) UnmarshalJSON(raw []byte) error {
	s.value, s.ok = asString(raw)
	return nil
}

func (s text) check(where, key string) error { return s.missing(where, key, "a string") }

// shortAddress is an RLOC16 ([parseRloc16]).
type shortAddress struct{ scalar[uint16] }

func (a *shortAddress) UnmarshalJSON(raw []byte) error {
	a.value, a.ok = parseRloc16(raw)
	return nil
}

func (a shortAddress) check(where, key string) error { return a.missing(where, key, "an RLOC16") }

// record is a JSON object read into the wire struct T.
type record[T any] struct{ scalar[T] }

func (r *record[T]) UnmarshalJSON(raw []byte) error {
	r.value, r.ok = asRecord[T](raw)
	return nil
}

func (r record[T]) check(where, key string) error {
	if err := r.missing(where, key, "an object"); err != nil {
		return err
	}
	return checkFields(where+"."+key, r.value)
}

// records is a JSON array of objects, each read into the wire struct T.
type records[T any] struct{ scalar[[]T] }

func (r *records[T]) UnmarshalJSON(raw []byte) error {
	r.value, r.ok = asRecords[T](raw)
	return nil
}

func (r records[T]) check(where, key string) error {
	if err := r.missing(where, key, "an array of objects"); err != nil {
		return err
	}
	for _, entry := range r.value {
		if err := checkFields(where+"."+key, entry); err != nil {
			return err
		}
	}
	return nil
}

// asRecord reads a JSON object into the wire struct T; false for another
// shape. Whether T's fields are there says [checkFields].
func asRecord[T any](raw json.RawMessage) (T, bool) {
	var rec *T
	if json.Unmarshal(raw, &rec) != nil || rec == nil {
		var none T
		return none, false
	}
	return *rec, true
}

// asRecords is [asRecord] of every entry of a JSON array.
func asRecords[T any](raw json.RawMessage) ([]T, bool) {
	list, ok := asList(raw)
	if !ok {
		return nil, false
	}
	out := make([]T, len(list))
	for i := range list {
		if out[i], ok = asRecord[T](list[i]); !ok {
			return nil, false
		}
	}
	return out, true
}

// checkFields is the error of the first required member the wire struct rec,
// named where in it, does not carry.
func checkFields(where string, rec any) error {
	v := reflect.ValueOf(rec)
	for i := range v.NumField() {
		if f, required := v.Field(i).Interface().(field); required {
			if err := f.check(where, v.Type().Field(i).Tag.Get("json")); err != nil {
				return err
			}
		}
	}
	return nil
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

// parseRloc16 reads an RLOC16 from old and new border routers: since 2024 it
// is a string such as "0x4800", no longer a number (parseHexBytes.ts:33-47).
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
