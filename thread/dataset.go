// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/thread/OperationalDataset.ts (matter.js) — pin lifts are followed function by function.

package thread

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// OperationalDataset is a decoded Thread operational dataset. Each named
// field is one MeshCoP TLV; nil is a TLV the dataset does not carry (an
// empty, non-nil slice is a zero-length TLV). TLVs without a field survive
// in UnknownTLVs; Raw is a copy of the decoded bytes.
//
// A dataset from [DecodeDataset] also remembers the stream it came from, so
// [OperationalDataset.Encode] writes the same bytes while no field moved.
//
// Its shape is matter.js's packages/protocol/src/thread/OperationalDataset.ts:15-42
// at effbe2151.
type OperationalDataset struct {
	// Channel is the channel number; the channel page of the three-byte
	// form is not kept.
	Channel          *uint16
	PANID            *uint16
	ExtPANID         []byte
	NetworkName      *string
	PSKc             []byte
	NetworkKey       []byte
	MeshLocalPrefix  []byte
	SecurityPolicy   *SecurityPolicy
	ActiveTimestamp  []byte
	PendingTimestamp []byte
	DelayTimer       *uint32
	ChannelMask      []byte
	UnknownTLVs      []TLV
	Raw              []byte

	// original is the decoded stream, nil for a dataset built in memory.
	original []decodedTLV
}

// decodedTLV is a TLV of the stream a dataset came from.
type decodedTLV struct {
	TLV
	// field is the named field it set, nil for an unknown TLV; canonical is
	// that value in canonical form. While the field still encodes to it, the
	// TLV stands as it was, however its source wrote it.
	field     *datasetField
	canonical []byte
}

// datasetField is a named field: its TLV and the two ways between them.
type datasetField struct {
	typ TLVType
	// decode sets the field from the TLV's value; it keeps no part of v. An
	// error states a length the TLV does not have, never the value.
	decode func(ds *OperationalDataset, v []byte) error
	// encode is the field's canonical value, a copy, nil when it is unset. Two
	// values that differ encode differently.
	encode func(ds *OperationalDataset) []byte
}

// anyLength is the size of a field whose TLV has no fixed one.
const anyLength = -1

func checkLength(name string, size int, v []byte) error {
	if size != anyLength && len(v) != size {
		return fmt.Errorf("%w: %s TLV must be %d bytes, got %d", ErrThreadDataset, name, size, len(v))
	}
	return nil
}

// sized is read for a value of exactly size bytes.
func sized[T any](name string, size int, read func([]byte) T) func([]byte) (T, error) {
	return func(v []byte) (x T, err error) {
		if err := checkLength(name, size, v); err != nil {
			return x, err
		}
		return read(v), nil
	}
}

// octetsField is a field that holds the value's bytes.
func octetsField(typ TLVType, name string, size int, at func(*OperationalDataset) *[]byte) datasetField {
	return datasetField{
		typ: typ,
		decode: func(ds *OperationalDataset, v []byte) error {
			if err := checkLength(name, size, v); err != nil {
				return err
			}
			*at(ds) = clone(v)
			return nil
		},
		encode: func(ds *OperationalDataset) []byte { return clone(*at(ds)) },
	}
}

// valueField is a field that holds what the bytes mean.
func valueField[T any](typ TLVType, at func(*OperationalDataset) **T, decode func([]byte) (T, error), encode func(T) []byte) datasetField {
	return datasetField{
		typ: typ,
		decode: func(ds *OperationalDataset, v []byte) error {
			x, err := decode(v)
			if err != nil {
				return err
			}
			*at(ds) = &x
			return nil
		},
		encode: func(ds *OperationalDataset) []byte {
			if x := *at(ds); x != nil {
				return encode(*x)
			}
			return nil
		},
	}
}

// datasetFields are the named fields in type order, the order the fields a
// stream lacked, and those of a dataset built in memory, are written in.
var datasetFields = []datasetField{
	valueField(TLVChannel, func(ds *OperationalDataset) **uint16 { return &ds.Channel }, decodeChannel,
		func(v uint16) []byte { return binary.BigEndian.AppendUint16([]byte{0}, v) }), // three bytes, on page 0
	valueField(TLVPANID, func(ds *OperationalDataset) **uint16 { return &ds.PANID },
		sized("PANID", 2, binary.BigEndian.Uint16),
		func(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }),
	octetsField(TLVExtPANID, "EXTPANID", 8, func(ds *OperationalDataset) *[]byte { return &ds.ExtPANID }),
	valueField(TLVNetworkName, func(ds *OperationalDataset) **string { return &ds.NetworkName },
		func(v []byte) (string, error) { return decodeUTF8(v), nil },
		func(v string) []byte { return []byte(v) }),
	octetsField(TLVPSKc, "PSKC", anyLength, func(ds *OperationalDataset) *[]byte { return &ds.PSKc }),
	octetsField(TLVNetworkKey, "NETWORK_KEY", 16, func(ds *OperationalDataset) *[]byte { return &ds.NetworkKey }),
	octetsField(TLVMeshLocalPrefix, "MESH_LOCAL_PREFIX", 8, func(ds *OperationalDataset) *[]byte { return &ds.MeshLocalPrefix }),
	valueField(TLVSecurityPolicy, func(ds *OperationalDataset) **SecurityPolicy { return &ds.SecurityPolicy },
		DecodeSecurityPolicy, SecurityPolicy.Encode),
	octetsField(TLVActiveTimestamp, "ACTIVE_TIMESTAMP", 8, func(ds *OperationalDataset) *[]byte { return &ds.ActiveTimestamp }),
	octetsField(TLVPendingTimestamp, "PENDING_TIMESTAMP", 8, func(ds *OperationalDataset) *[]byte { return &ds.PendingTimestamp }),
	valueField(TLVDelayTimer, func(ds *OperationalDataset) **uint32 { return &ds.DelayTimer },
		sized("DELAY_TIMER", 4, binary.BigEndian.Uint32),
		func(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }),
	octetsField(TLVChannelMask, "CHANNEL_MASK", anyLength, func(ds *OperationalDataset) *[]byte { return &ds.ChannelMask }),
}

// fieldOf is the named field of a TLV type, nil for an unknown one.
func fieldOf(typ TLVType) *datasetField {
	if i := slices.IndexFunc(datasetFields, func(f datasetField) bool { return f.typ == typ }); i >= 0 {
		return &datasetFields[i]
	}
	return nil
}

// decodeChannel accepts the three-byte CHANNEL (page:1, channel:2),
// below whose size OpenThread refuses a dataset (src/core/meshcop/dataset.cpp:159-161 at
// bc967cb5ef3f), and the one-byte form matter.js reads as well
// (packages/protocol/src/thread/OperationalDataset.ts:314-327 at effbe2151).
func decodeChannel(v []byte) (uint16, error) {
	switch len(v) {
	case 1:
		return uint16(v[0]), nil
	case 3:
		return binary.BigEndian.Uint16(v[1:]), nil
	}
	return 0, fmt.Errorf("%w: a channel of %d bytes, not 1 or 3", ErrThreadDataset, len(v))
}

// DecodeDataset decodes a MeshCoP TLV stream. A stream that does not walk
// fails with [ErrThreadTLV], a known TLV of the wrong size with
// [ErrThreadDataset]. Of a known TLV that is there twice the last value
// counts. The dataset shares no memory with blob.
//
// The lengths it takes are matter.js's
// (packages/protocol/src/thread/OperationalDataset.ts:112-180 and
// OperationalDataset.ts:314-327 at effbe2151).
func DecodeDataset(blob []byte) (*OperationalDataset, error) {
	tlvs, err := WalkTLVs(blob)
	if err != nil {
		return nil, err
	}
	ds := &OperationalDataset{UnknownTLVs: []TLV{}, Raw: append([]byte{}, blob...), original: make([]decodedTLV, 0, len(tlvs))}
	for _, t := range tlvs {
		d := decodedTLV{TLV: t, field: fieldOf(t.Type)}
		if d.field == nil {
			ds.UnknownTLVs = append(ds.UnknownTLVs, TLV{Type: t.Type, Value: clone(t.Value)})
		} else {
			if err := d.field.decode(ds, t.Value); err != nil {
				return nil, err
			}
			d.canonical = d.field.encode(ds)
		}
		ds.original = append(ds.original, d)
	}
	return ds, nil
}

// DecodeDatasetHex decodes a dataset given as hex, whitespace anywhere
// ignored: JavaScript's `\s`, which matter.js strips
// (packages/protocol/src/thread/OperationalDataset.ts:53-54 at effbe2151). Hex
// that does not parse fails with [ErrThreadDataset].
func DecodeDatasetHex(s string) (*OperationalDataset, error) {
	b, err := hex.DecodeString(strings.Map(func(r rune) rune {
		if isJSSpace(r) {
			return -1
		}
		return r
	}, s))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrThreadDataset, err)
	}
	return DecodeDataset(b)
}

// Encode writes the dataset as a MeshCoP TLV stream. A dataset from
// [DecodeDataset] keeps its stream: the decoded TLVs in their order, each
// known one in its source bytes while its field still holds the decoded value
// and in canonical form once it moved. A cleared field drops its TLV, and an
// unknown TLV goes out as often as UnknownTLVs still lists it; one added
// there does not. A field set that the source did not carry follows,
// canonical, in type order. A dataset built in memory encodes canonically:
// the known TLVs in type order, then UnknownTLVs. A value over 0xFFFF bytes
// fails with [ErrInvalidTLV].
//
// The bytes are matter.js's (packages/protocol/src/thread/OperationalDataset.ts:83-89
// and OperationalDataset.ts:182-236 at effbe2151).
func (ds *OperationalDataset) Encode() ([]byte, error) {
	out := make([]TLV, 0, len(ds.original)+len(datasetFields))
	unknown := map[TLVType][][]byte{} // the values still to be placed
	for _, u := range ds.UnknownTLVs {
		unknown[u.Type] = append(unknown[u.Type], u.Value)
	}
	carried := map[TLVType]bool{}
	for _, d := range ds.original {
		if d.field == nil {
			left := unknown[d.Type]
			if i := slices.IndexFunc(left, func(v []byte) bool { return bytes.Equal(v, d.Value) }); i >= 0 {
				unknown[d.Type] = left[i+1:]
				out = append(out, d.TLV)
			}
			continue
		}
		carried[d.Type] = true
		switch v := d.field.encode(ds); {
		case v == nil:
		case bytes.Equal(v, d.canonical):
			out = append(out, d.TLV)
		default:
			out = append(out, TLV{Type: d.Type, Value: v})
		}
	}
	for _, f := range datasetFields {
		if v := f.encode(ds); v != nil && !carried[f.typ] {
			out = append(out, TLV{Type: f.typ, Value: v})
		}
	}
	if ds.original == nil {
		out = append(out, ds.UnknownTLVs...)
	}
	return EncodeTLVs(out)
}

// Redact is a shallow copy of ds without PSKc, NetworkKey and Raw, the
// input untouched: a value that is safe to log. The copy does not remember a
// stream, so it encodes canonically.
//
// matter.js's redact (packages/protocol/src/thread/OperationalDataset.ts:100-102
// at effbe2151) keeps raw, the source bytes and both keys with them; here Raw
// goes too.
func (ds *OperationalDataset) Redact() *OperationalDataset {
	c := *ds
	c.PSKc, c.NetworkKey, c.Raw, c.original = nil, nil, nil, nil
	return &c
}

// clone copies b, nil staying nil.
func clone(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte{}, b...)
}

// isJSSpace is JavaScript's `\s`: WhiteSpace and LineTerminator
// (ECMA-262 §12.2, §12.3).
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// decodeUTF8 is `new TextDecoder("utf-8").decode`: a leading BOM dropped,
// every maximal ill-formed subsequence replaced by U+FFFD (the WHATWG
// Encoding Standard's UTF-8 decoder, which Go's per-byte replacement is
// not).
func decodeUTF8(b []byte) string {
	b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	var sb strings.Builder
	var cp rune
	needed, seen := 0, 0
	lower, upper := byte(0x80), byte(0xbf)
	for i := 0; i < len(b); {
		c := b[i]
		if needed == 0 {
			i++
			switch {
			case c <= 0x7f:
				sb.WriteByte(c)
			case c >= 0xc2 && c <= 0xdf:
				needed, cp = 1, rune(c&0x1f)
			case c >= 0xe0 && c <= 0xef:
				switch c {
				case 0xe0:
					lower = 0xa0
				case 0xed:
					upper = 0x9f
				}
				needed, cp = 2, rune(c&0x0f)
			case c >= 0xf0 && c <= 0xf4:
				switch c {
				case 0xf0:
					lower = 0x90
				case 0xf4:
					upper = 0x8f
				}
				needed, cp = 3, rune(c&0x07)
			default:
				sb.WriteRune('\uFFFD')
			}
			continue
		}
		if c < lower || c > upper {
			// The byte is not consumed: it starts the next sequence.
			needed, seen, cp = 0, 0, 0
			lower, upper = 0x80, 0xbf
			sb.WriteRune('\uFFFD')
			continue
		}
		lower, upper = 0x80, 0xbf
		cp = cp<<6 | rune(c&0x3f)
		seen++
		i++
		if seen == needed {
			sb.WriteRune(cp)
			needed, seen, cp = 0, 0, 0
		}
	}
	if needed != 0 {
		sb.WriteRune('\uFFFD')
	}
	return sb.String()
}
