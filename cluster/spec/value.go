// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

import "thingfabric.dev/go-fabric/tlv"

// Value is a scalar a controller writes — an attribute value
// (client.Node.Write, fabrictest.Write) or a command field — as an
// [Encodable]: one of the integer widths, an enum or bitmap of a generated
// package, bool, a float, a string or an octet string. A generated struct,
// request or [List] is its own Encodable; Value covers what a definition
// types as a scalar, so a write needs no tlv:
//
//	fabrictest.Write(ctx, pair, path, spec.Int16(2250))
//	fabrictest.Write(ctx, pair, path, spec.Uint(onoffdef.StartUpOnOffToggle))
//	fabrictest.Write(ctx, pair, path, spec.NullOf[uint16]())
//
// The null of a nullable attribute is the one nullable form of the module,
// [NullOf]; a non-null value of a nullable attribute is the plain scalar
// (spec.Uint16(5)), as the wire has no separate form for it. Integers go
// on the wire at the smallest width that holds them, as every encoder of
// this module and matter.js's TlvUInt/TlvInt write them
// (packages/types/src/tlv/TlvNumber.ts); the width of the constructor is
// the Go type the value is held in, and the peer checks the attribute's
// range. matter.js encodes a written value by the attribute's model
// (packages/protocol/src/action/request/Write.ts:156-192 at effbe2151,
// TlvOfModel(attribute)); a Go value carries its type, so the constructor
// names it.
//
// Value is sealed: only the constructors below make one, so the zero
// Value is nil and no value at all — a write of it is refused (a write
// without a value), never sent as a null. [Value.Get] returns the value.
type Value[T any] interface {
	Encodable
	// Get returns the value.
	Get() T
	sealed()
}

// scalar is the one implementation of [Value].
type scalar[T any] struct {
	v   T
	put Put[T]
}

// EncodeTLV implements [Encodable]: the value under tag.
func (v scalar[T]) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { v.put(enc, tag, v.v) }

// Get implements [Value].
func (v scalar[T]) Get() T { return v.v }

func (scalar[T]) sealed() {}

// Uint is an unsigned integer, enum or bitmap of any width — a generated
// enum or bitmap type (onoffdef.StartUpOnOffEnum) keeps its type.
func Uint[T Unsigned](v T) Value[T] { return scalar[T]{v: v, put: PutUint[T]} }

// Int is a signed integer of any width.
func Int[T Signed](v T) Value[T] { return scalar[T]{v: v, put: PutInt[T]} }

// Uint8 is a uint8 (and an enum8 or map8 without its generated type).
func Uint8(v uint8) Value[uint8] { return Uint(v) }

// Uint16 is a uint16.
func Uint16(v uint16) Value[uint16] { return Uint(v) }

// Uint32 is a uint32.
func Uint32(v uint32) Value[uint32] { return Uint(v) }

// Uint64 is a uint64.
func Uint64(v uint64) Value[uint64] { return Uint(v) }

// Int8 is an int8.
func Int8(v int8) Value[int8] { return Int(v) }

// Int16 is an int16 — a temperature in 0.01 °C, for one.
func Int16(v int16) Value[int16] { return Int(v) }

// Int32 is an int32.
func Int32(v int32) Value[int32] { return Int(v) }

// Int64 is an int64.
func Int64(v int64) Value[int64] { return Int(v) }

// Bool is a boolean.
func Bool(v bool) Value[bool] { return scalar[bool]{v: v, put: PutBool} }

// Float32 is a single-precision float.
func Float32(v float32) Value[float32] { return scalar[float32]{v: v, put: PutFloat32} }

// Float64 is a double-precision float.
func Float64(v float64) Value[float64] { return scalar[float64]{v: v, put: PutFloat64} }

// String is a character string (UTF-8).
func String(v string) Value[string] { return scalar[string]{v: v, put: PutString} }

// Bytes is an octet string.
func Bytes(v []byte) Value[[]byte] { return scalar[[]byte]{v: v, put: PutBytes} }
