// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

// Default is the default an element's definition states: one of the types
// below, nil when it states none. The set is closed. A server starts an
// element with the value of its default; one of [ReferenceDefault] or
// [UnresolvedDefault] starts without a value, as an element without a
// default does, and the hand-written server gives it one.
type Default interface{ isDefault() }

type (
	// NumberDefault is a number, a temperature or percentage in the encoding
	// units of the element's type.
	NumberDefault float64
	// BoolDefault is a truth value.
	BoolDefault bool
	// StringDefault is a character string.
	StringDefault string
	// NullDefault is the null of a nullable element.
	NullDefault struct{}
	// EmptyListDefault is the empty list. A mandatory list field with this
	// default that a host leaves nil is patched to an empty list.
	EmptyListDefault struct{}
	// StructDefault is a struct built from the defaults of its fields: Value
	// is the generated struct.
	StructDefault struct{ Value any }
	// ReferenceDefault is the value of the sibling element Name, as the
	// Thermostat's user limits state their Abs counterparts.
	ReferenceDefault struct{ Name string }
	// UnresolvedDefault is a stated value of the kind Kind — octets or a
	// list with entries — that the definition does not carry.
	UnresolvedDefault struct{ Kind Kind }
)

func (NumberDefault) isDefault()     {}
func (BoolDefault) isDefault()       {}
func (StringDefault) isDefault()     {}
func (NullDefault) isDefault()       {}
func (EmptyListDefault) isDefault()  {}
func (StructDefault) isDefault()     {}
func (ReferenceDefault) isDefault()  {}
func (UnresolvedDefault) isDefault() {}
