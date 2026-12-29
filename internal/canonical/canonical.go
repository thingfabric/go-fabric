// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package canonical writes a Go value in one canonical JSON form, so that a
// test holds a generated definition or table to a recorded digest
// ([Digest]) whatever variable, pointer or map order it is reached through
// (ADR 0039: what a served version states moves only when its source does).
package canonical

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Digest is the SHA-256 of [Text](v), in hex.
func Digest(v any) string {
	sum := sha256.Sum256([]byte(Text(v)))
	return hex.EncodeToString(sum[:])
}

// Differences compares the digests got with recorded, the text of a digest
// file: one "<name>\t<digest>" a line, "#" opening a comment. It names each
// value whose digest moved, each the record has and got does not, and each
// got has and the record does not.
func Differences(recorded string, got map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for line := range strings.Lines(recorded) {
		line = strings.TrimRight(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, want, ok := strings.Cut(line, "\t")
		seen[name] = true
		switch digest, has := got[name]; {
		case !ok:
			out = append(out, fmt.Sprintf("the record's line %q is no name and digest", line))
		case !has:
			out = append(out, fmt.Sprintf("%s: recorded, and gone", name))
		case digest != want:
			out = append(out, fmt.Sprintf("%s: digest %s, recorded %s", name, digest, want))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if !seen[name] {
			out = append(out, fmt.Sprintf("%s\t%s: not recorded", name, got[name]))
		}
	}
	return out
}

// Text is v's canonical JSON form. A pointer is written as what it points
// to; a struct as an object of its fields that are not zero, unexported
// ones included, in declaration order; a map sorted by key; the value of an
// interface with its type's name. A function is written as "func": a
// digest holds that a decoder is set, not which one. A value that contains
// itself is an error of the caller and panics.
func Text(v any) string {
	var b strings.Builder
	write(&b, reflect.ValueOf(v), nil)
	return b.String()
}

//nolint:gocyclo,cyclop // one case per kind
func write(b *strings.Builder, v reflect.Value, above []uintptr) {
	switch v.Kind() {
	case reflect.Invalid:
		b.WriteString("null")
	case reflect.Pointer:
		if v.IsNil() {
			b.WriteString("null")
			return
		}
		if slices.Contains(above, v.Pointer()) {
			panic(fmt.Sprintf("canonical: a %s contains itself", v.Type()))
		}
		write(b, v.Elem(), append(slices.Clip(above), v.Pointer()))
	case reflect.Interface:
		if v.IsNil() {
			b.WriteString("null")
			return
		}
		fmt.Fprintf(b, "{%s:", quote(v.Elem().Type().String()))
		write(b, v.Elem(), above)
		b.WriteByte('}')
	case reflect.Struct:
		b.WriteByte('{')
		sep := ""
		for i := range v.NumField() {
			if f := v.Field(i); !f.IsZero() {
				b.WriteString(sep + quote(v.Type().Field(i).Name) + ":")
				write(b, f, above)
				sep = ","
			}
		}
		b.WriteByte('}')
	case reflect.Map:
		entries := make([]string, 0, v.Len())
		for it := v.MapRange(); it.Next(); {
			var e strings.Builder
			e.WriteByte('[')
			write(&e, it.Key(), above)
			e.WriteByte(',')
			write(&e, it.Value(), above)
			e.WriteByte(']')
			entries = append(entries, e.String())
		}
		slices.Sort(entries)
		b.WriteString("[" + strings.Join(entries, ",") + "]")
	case reflect.Slice, reflect.Array:
		b.WriteByte('[')
		for i := range v.Len() {
			if i > 0 {
				b.WriteByte(',')
			}
			write(b, v.Index(i), above)
		}
		b.WriteByte(']')
	case reflect.Func:
		b.WriteString(`"func"`)
	case reflect.String:
		b.WriteString(quote(v.String()))
	case reflect.Bool:
		b.WriteString(strconv.FormatBool(v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		b.WriteString(strconv.FormatUint(v.Uint(), 10))
	case reflect.Float32, reflect.Float64:
		b.WriteString(strconv.FormatFloat(v.Float(), 'g', -1, 64))
	default:
		panic(fmt.Sprintf("canonical: a %s has no canonical form", v.Type()))
	}
}

func quote(s string) string {
	q, err := json.Marshal(s)
	if err != nil {
		panic(err) // a string always marshals
	}
	return string(q)
}
