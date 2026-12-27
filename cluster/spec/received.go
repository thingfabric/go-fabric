// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec

import "thingfabric.dev/go-fabric/tlv"

// Receipt is the message a value from a peer came in. The zero Receipt is no
// receipt: a value that is held to the model, as a write, a request and a
// stored value of a server are.
type Receipt uint8

const (
	// InResponse is a value of an invoke response.
	InResponse Receipt = iota + 1
	// InReport is a value of an attribute or an event of a report, one a
	// controller kept from an earlier report included.
	InReport
)

// Received returns n as a value a peer sent in the message as names, and so is
// every node below it. Its children are copies: n and what shares its children
// stay as they were. Bytes from a peer are read as received without that copy by
// [Receipt.ReadElement] and [Receipt.ReadContainer].
//
// The device decides what values it has, so its reader does not hold them to
// the model: the decoders of this package, and with them every generated
// DecodeTLV, [Attribute].Decode and [Event].Decode, take such a node whatever
// the minimum and the maximum of its numbers and whatever the length of its
// strings, octet strings and lists. What stays refused is a value the Go type
// has no room for (an integer wider than the field), another TLV type than the
// field's, and a mandatory field that is missing. In a report an integer of the
// other signedness counts as the field's type, and only such a one is held to
// the field's minimum and maximum, as in matter.js (relaxNumberTypeChecks,
// packages/types/src/tlv/TlvNumber.ts:126-141, validateBoundaries :151-156 at
// 2fc8945be).
//
// So a caller that relies on a bound (an index, the size of a key, a
// certificate) checks it.
//
// The mark is the node's, not the bytes': a value that is encoded and read
// again, the way a write takes to a server, is without it and held to the
// model.
func Received(n Node, as Receipt) Node {
	n.receipt = as
	if len(n.Children) == 0 {
		return n
	}
	children := make([]Node, len(n.Children))
	for i, c := range n.Children {
		children[i] = Received(c, as)
	}
	n.Children = children
	return n
}

// integer is n's element as a decoder of the signedness takes it, and whether
// the element is held to the field's bounds: one of the model's side always,
// a received one only when the report wrote it with the other signedness.
func (n Node) integer(signed bool) (el tlv.Element, bounded bool) {
	if n.receipt == InReport && (n.El.Type <= tlv.TypeSignedInt8) != signed {
		return relaxedInteger(n, signed).El, true
	}
	return n.El, n.receipt == 0
}
