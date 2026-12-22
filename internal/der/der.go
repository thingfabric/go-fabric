// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package der is the module's one decoder of DER as a tree of nodes, for
// input nobody vouches for: a device's attestation certificates and
// Certification Declaration (controller/attestation) and a CRL from the
// network (controller/dcl). Every decode is bounded in nesting depth and in
// the number of nodes it builds, so a hostile input can neither overflow
// the stack nor multiply its size in memory (review C #87). The two callers
// read under different encoding rules ([Strict], [Lenient]); the bounds
// are the same mechanism for both.
//
// The package imports the standard library only.
package der

import (
	"errors"
	"fmt"
)

// Node is one DER element: its identifier octet, its content and, for a
// constructed element, its elements in order. Bytes is the content as it
// stands on the wire — a BIT STRING's unused-bits octet included.
type Node struct {
	// Tag is the identifier octet (class, constructed bit, tag number);
	// for a tag number of 31 or more ([Strict] only) its first octet.
	Tag      byte
	Bytes    []byte
	Elements []Node
}

// Rules are the encoding rules a [Decoder] holds its input to.
type Rules uint8

const (
	// Strict is DER as encoding/asn1 reads it: a length in its minimal
	// form (the short form below 0x80, no leading zero octet, at most four
	// length octets), a tag number of 31 or more in its minimal base-128
	// form (at most five octets, below 2^31) and no indefinite length.
	Strict Rules = iota
	// Lenient reads a one-octet identifier and a length of up to the
	// decoder's MaxLengthOctets in any form, the short form included,
	// refusing only the indefinite length — the reading controller/dcl's
	// CRL walk cites.
	Lenient
)

// DefaultMaxDepth is the nesting a [Decoder] with no MaxDepth descends:
// the root is depth 0, so a node 32 levels below it still decodes and one
// 33 levels below is refused.
const DefaultMaxDepth = 32

// DefaultLenientLengthOctets is the most length octets [Lenient] reads
// when the decoder states no MaxLengthOctets.
const DefaultLenientLengthOctets = 6

// MaxLenientLengthOctets is the most length octets a decoder's
// MaxLengthOctets may state: the length is accumulated in 64 bits.
const MaxLenientLengthOctets = 8

// ErrLengthOctets is a decoder whose MaxLengthOctets exceeds
// [MaxLenientLengthOctets].
var ErrLengthOctets = errors.New("der: MaxLengthOctets exceeds 8, the most a 64-bit length holds")

// ErrTruncated is input that ends inside an element's identifier, length
// or content.
var ErrTruncated = errors.New("DER data is truncated")

// ErrTooDeep is input that nests deeper than the decoder's MaxDepth.
var ErrTooDeep = errors.New("der: nesting exceeds the depth bound")

// ErrTooManyNodes is input that names more nodes than the decoder's
// MaxNodes.
var ErrTooManyNodes = errors.New("der: input exceeds the node budget")

// Decoder decodes the first element of its input as a tree.
type Decoder struct {
	// Rules are the encoding rules; the zero value is [Strict].
	Rules Rules
	// MaxDepth bounds the nesting; 0 is [DefaultMaxDepth].
	MaxDepth int
	// MaxLengthOctets bounds the length octets [Lenient] reads; 0 is
	// [DefaultLenientLengthOctets]. More than [MaxLenientLengthOctets] is
	// a configuration error every Decode returns ([ErrLengthOctets]): a
	// longer length cannot be held in 64 bits. [Strict] reads at most four.
	MaxLengthOctets int
	// MaxNodes bounds the nodes one Decode builds below the root; 0 is
	// no bound beyond the input's own (every element spends at least two
	// octets). A constructed node's elements are counted, headers only,
	// and charged before they are allocated, so input that names more is
	// refused without building them.
	MaxNodes int
}

// Decode decodes the first element of data and, for a constructed one, its
// elements recursively; bytes after the first element are ignored. Nodes
// share data's backing array.
func (d Decoder) Decode(data []byte) (Node, error) {
	maxDepth := d.MaxDepth
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDepth
	}
	budget := d.MaxNodes
	if budget <= 0 {
		budget = len(data)/2 + 1
	}
	lengthOctets := d.MaxLengthOctets
	if lengthOctets <= 0 {
		lengthOctets = DefaultLenientLengthOctets
	}
	if lengthOctets > MaxLenientLengthOctets {
		return Node{}, ErrLengthOctets
	}
	w := walk{rules: d.Rules, maxDepth: maxDepth, lengthOctets: lengthOctets, budget: budget}
	n, _, err := w.decode(data, 0)
	return n, err
}

type walk struct {
	rules        Rules
	maxDepth     int
	lengthOctets int
	budget       int
}

func (w *walk) decode(data []byte, depth int) (Node, []byte, error) {
	if depth > w.maxDepth {
		return Node{}, nil, fmt.Errorf("%w: deeper than %d levels", ErrTooDeep, w.maxDepth)
	}
	tag, content, rest, err := w.readTLV(data)
	if err != nil {
		return Node{}, nil, err
	}
	if tag&0x20 == 0 {
		return Node{Tag: tag, Bytes: content}, rest, nil
	}
	count := 0
	for r := content; len(r) > 0; count++ {
		if _, _, r, err = w.readTLV(r); err != nil {
			return Node{}, nil, err
		}
	}
	if count > w.budget {
		return Node{}, nil, fmt.Errorf("%w of %d nodes", ErrTooManyNodes, w.budget)
	}
	w.budget -= count
	n := Node{Tag: tag, Bytes: content, Elements: make([]Node, 0, count)}
	for r := content; len(r) > 0; {
		el, next, err := w.decode(r, depth+1)
		if err != nil {
			return Node{}, nil, err
		}
		n.Elements = append(n.Elements, el)
		r = next
	}
	return n, rest, nil
}

// readTLV reads the first element of data under the rules: its first
// identifier octet, its content and what follows it.
func (w *walk) readTLV(data []byte) (tag byte, content, rest []byte, err error) {
	if w.rules == Lenient {
		return readLenient(data, w.lengthOctets)
	}
	return readStrict(data)
}

func readLenient(data []byte, maxLengthOctets int) (tag byte, content, rest []byte, err error) {
	if len(data) < 2 {
		return 0, nil, nil, ErrTruncated
	}
	tag, length := data[0], int(data[1])
	rest = data[2:]
	if length&0x80 != 0 {
		ll := length & 0x7f
		if ll == 0 {
			return 0, nil, nil, errors.New("der: DER forbids the indefinite-length encoding")
		}
		if ll > maxLengthOctets {
			return 0, nil, nil, errors.New("der: DER length exceeds the maximum")
		}
		if len(rest) < ll {
			return 0, nil, nil, ErrTruncated
		}
		// Accumulated in 64 bits and compared with what is left before it
		// becomes an int, so a 5- or 6-byte length cannot wrap on a 32-bit
		// build (review II, R2-P6-wire-1917).
		var long uint64
		for _, b := range rest[:ll] {
			long = long<<8 | uint64(b)
		}
		rest = rest[ll:]
		if long > uint64(len(rest)) {
			return 0, nil, nil, ErrTruncated
		}
		length = int(long) //nolint:gosec // at most len(rest), checked above
	}
	if len(rest) < length {
		return 0, nil, nil, ErrTruncated
	}
	return tag, rest[:length], rest[length:], nil
}

// readStrict is encoding/asn1's parseTagAndLength and its content bound,
// with the same refusals.
func readStrict(data []byte) (tag byte, content, rest []byte, err error) {
	if len(data) == 0 {
		return 0, nil, nil, ErrTruncated
	}
	tag, off := data[0], 1
	if tag&0x1f == 0x1f {
		// The tag number in base 128, minimal and below 2^31.
		var number int64
		for i := 0; ; i++ {
			if off >= len(data) {
				return 0, nil, nil, ErrTruncated
			}
			if i == 5 {
				return 0, nil, nil, errors.New("der: tag number too large")
			}
			b := data[off]
			off++
			if i == 0 && b == 0x80 {
				return 0, nil, nil, errors.New("der: tag number not minimally encoded")
			}
			number = number<<7 | int64(b&0x7f)
			if b&0x80 == 0 {
				break
			}
		}
		if number > 1<<31-1 {
			return 0, nil, nil, errors.New("der: tag number too large")
		}
		if number < 0x1f {
			return 0, nil, nil, errors.New("der: tag number not minimally encoded")
		}
	}
	if off >= len(data) {
		return 0, nil, nil, ErrTruncated
	}
	b := data[off]
	off++
	length := int(b & 0x7f)
	if b&0x80 != 0 {
		octets := length
		if octets == 0 {
			return 0, nil, nil, errors.New("der: DER forbids the indefinite-length encoding")
		}
		length = 0
		for range octets {
			if off >= len(data) {
				return 0, nil, nil, ErrTruncated
			}
			if length >= 1<<23 {
				return 0, nil, nil, errors.New("der: length too large")
			}
			length = length<<8 | int(data[off])
			off++
			if length == 0 {
				return 0, nil, nil, errors.New("der: length has a leading zero octet")
			}
		}
		if length < 0x80 {
			return 0, nil, nil, errors.New("der: length not in its short form")
		}
	}
	if length > len(data)-off {
		return 0, nil, nil, ErrTruncated
	}
	return tag, data[off : off+length], data[off+length:], nil
}

// Encode is n in DER: its identifier octet, its content's length in the
// minimal form and its content. A node with a multi-octet tag ([Strict])
// is not re-encoded faithfully; neither caller encodes one.
func Encode(n Node) []byte {
	return EncodeContent(n.Tag, n.Bytes)
}

// EncodeContent is the element of tag around content, its length in the
// minimal form.
func EncodeContent(tag byte, content []byte) []byte {
	out := []byte{tag}
	if l := len(content); l < 0x80 {
		out = append(out, byte(l)) //nolint:gosec // below 0x80
	} else {
		var lb []byte
		for v := l; v > 0; v >>= 8 {
			lb = append([]byte{byte(v & 0xff)}, lb...)
		}
		out = append(out, 0x80|byte(len(lb)&0x7f))
		out = append(out, lb...)
	}
	return append(out, content...)
}
