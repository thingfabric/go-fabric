// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package der

import (
	"bytes"
	"encoding/asn1"
	"errors"
	"fmt"
	"testing"
)

// nested is depth SEQUENCEs around a NULL; long uses a four-octet length
// (Lenient only), otherwise the minimal form.
func nested(depth int, long bool) []byte {
	b := []byte{0x05, 0x00}
	for range depth {
		if long {
			n := len(b)
			b = append([]byte{0x30, 0x84, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, b...)
		} else {
			b = EncodeContent(0x30, b)
		}
	}
	return b
}

// TestDepthBound: a node DefaultMaxDepth levels below the root decodes, one
// more level is ErrTooDeep, under both rules and with a stated MaxDepth.
func TestDepthBound(t *testing.T) {
	t.Parallel()
	for _, rules := range []Rules{Strict, Lenient} {
		d := Decoder{Rules: rules}
		n, err := d.Decode(nested(DefaultMaxDepth, false))
		if err != nil {
			t.Fatalf("rules %d: %d levels: %v", rules, DefaultMaxDepth, err)
		}
		for range DefaultMaxDepth {
			if len(n.Elements) != 1 {
				t.Fatalf("rules %d: the tree lost a level", rules)
			}
			n = n.Elements[0]
		}
		if n.Tag != 0x05 {
			t.Fatalf("rules %d: leaf tag %#x, want NULL", rules, n.Tag)
		}
		for _, depth := range []int{DefaultMaxDepth + 1, 1000} {
			if _, err := d.Decode(nested(depth, false)); !errors.Is(err, ErrTooDeep) {
				t.Fatalf("rules %d: %d levels: %v, want ErrTooDeep", rules, depth, err)
			}
		}
		if _, err := (Decoder{Rules: rules, MaxDepth: 2}).Decode(nested(3, false)); !errors.Is(err, ErrTooDeep) {
			t.Fatalf("rules %d: MaxDepth 2, 3 levels: %v", rules, err)
		}
	}
}

// TestNodeBudget: the budget counts every node below the root and refuses
// before it allocates; 0 is the input's own bound.
func TestNodeBudget(t *testing.T) {
	t.Parallel()
	body := EncodeContent(0x30, bytes.Repeat([]byte{0x05, 0x00}, 10))
	for _, rules := range []Rules{Strict, Lenient} {
		if _, err := (Decoder{Rules: rules, MaxNodes: 10}).Decode(body); err != nil {
			t.Fatalf("rules %d: 10 nodes within a budget of 10: %v", rules, err)
		}
		if _, err := (Decoder{Rules: rules, MaxNodes: 9}).Decode(body); !errors.Is(err, ErrTooManyNodes) {
			t.Fatalf("rules %d: 10 nodes over a budget of 9: %v", rules, err)
		}
		// Nested: two levels of five spend the budget across the levels.
		inner := EncodeContent(0x30, bytes.Repeat([]byte{0x05, 0x00}, 5))
		outer := EncodeContent(0x30, append(append([]byte{}, inner...), inner...))
		if _, err := (Decoder{Rules: rules, MaxNodes: 11}).Decode(outer); !errors.Is(err, ErrTooManyNodes) {
			t.Fatalf("rules %d: 12 nodes over a budget of 11: %v", rules, err)
		}
		if _, err := (Decoder{Rules: rules}).Decode(EncodeContent(0x30, bytes.Repeat([]byte{0x05, 0x00}, 4000))); err != nil {
			t.Fatalf("rules %d: no budget stated: %v", rules, err)
		}
	}
}

// TestTruncation: input that ends inside an identifier, a length or a
// content is ErrTruncated, at the root and inside a constructed node.
func TestTruncation(t *testing.T) {
	t.Parallel()
	for _, in := range [][]byte{
		{},
		{0x30},
		{0x04, 0x05, 1, 2, 3},
		{0x04, 0x82, 0x01},
		{0x30, 0x04, 0x04, 0x05, 1, 2},
	} {
		for _, rules := range []Rules{Strict, Lenient} {
			if _, err := (Decoder{Rules: rules}).Decode(in); !errors.Is(err, ErrTruncated) {
				t.Errorf("rules %d, % x: %v, want ErrTruncated", rules, in, err)
			}
		}
	}
	// A multi-octet tag that ends before its last octet (Strict reads it).
	if _, err := (Decoder{}).Decode([]byte{0x1f, 0x81}); !errors.Is(err, ErrTruncated) {
		t.Errorf("a truncated tag number: %v", err)
	}
}

// TestLengthForms holds each rule set's length forms: Strict refuses what
// encoding/asn1 refuses, Lenient reads any form of up to MaxLengthOctets
// octets; both refuse the indefinite length.
func TestLengthForms(t *testing.T) {
	t.Parallel()
	payload := []byte{1, 2, 3, 4, 5}
	cases := []struct {
		length          []byte
		strict, lenient bool
	}{
		{[]byte{0x05}, true, true},
		{[]byte{0x81, 0x05}, false, true},                                // long form below 0x80
		{[]byte{0x82, 0x00, 0x05}, false, true},                          // leading zero octet
		{[]byte{0x85, 0, 0, 0, 0, 5}, false, true},                       // five octets
		{[]byte{0x86, 0, 0, 0, 0, 0, 5}, false, true},                    // six octets
		{[]byte{0x87, 0, 0, 0, 0, 0, 0, 5}, false, false},                // seven octets
		{[]byte{0x80}, false, false},                                     // indefinite
		{[]byte{0x86, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, false, false}, // beyond the input
	}
	for _, c := range cases {
		in := append(append([]byte{0x04}, c.length...), payload...)
		_, serr := (Decoder{Rules: Strict}).Decode(in)
		_, lerr := (Decoder{Rules: Lenient}).Decode(in)
		if (serr == nil) != c.strict || (lerr == nil) != c.lenient {
			t.Errorf("length % x: strict %v, lenient %v; want ok %v, %v", c.length, serr, lerr, c.strict, c.lenient)
		}
	}
	if _, err := (Decoder{Rules: Lenient, MaxLengthOctets: 4}).Decode(append([]byte{0x04, 0x85, 0, 0, 0, 0, 5}, payload...)); err == nil {
		t.Error("MaxLengthOctets 4 read a five-octet length")
	}
	// More than eight length octets cannot be held in 64 bits: the decoder
	// refuses the configuration on every input (review C, C-S3 N3).
	for _, rules := range []Rules{Lenient, Strict} {
		if _, err := (Decoder{Rules: rules, MaxLengthOctets: MaxLenientLengthOctets + 1}).Decode([]byte{0x04, 0x01, 0x00}); !errors.Is(err, ErrLengthOctets) {
			t.Errorf("MaxLengthOctets %d: %v; want ErrLengthOctets", MaxLenientLengthOctets+1, err)
		}
	}
	if _, err := (Decoder{Rules: Lenient, MaxLengthOctets: MaxLenientLengthOctets}).Decode(append([]byte{0x04, 0x88, 0, 0, 0, 0, 0, 0, 0, 5}, payload...)); err != nil {
		t.Errorf("MaxLengthOctets 8 refused an eight-octet length: %v", err)
	}
	long := EncodeContent(0x04, bytes.Repeat([]byte{7}, 300))
	for _, rules := range []Rules{Strict, Lenient} {
		if n, err := (Decoder{Rules: rules}).Decode(long); err != nil || len(n.Bytes) != 300 {
			t.Errorf("rules %d: a minimal two-octet length: %v", rules, err)
		}
	}
}

// TestTagForms: Strict reads a tag number of 31 or more in its minimal
// base-128 form and keeps the first identifier octet; Lenient reads one
// octet.
func TestTagForms(t *testing.T) {
	t.Parallel()
	ok := []byte{0x9f, 0x81, 0x00, 0x01, 0xaa} // [128] IMPLICIT, one content octet
	n, err := (Decoder{Rules: Strict}).Decode(ok)
	if err != nil || n.Tag != 0x9f || !bytes.Equal(n.Bytes, []byte{0xaa}) {
		t.Fatalf("a two-octet tag number: %+v, %v", n, err)
	}
	for _, bad := range [][]byte{
		{0x9f, 0x1e, 0x01, 0xaa},                         // below 31
		{0x9f, 0x80, 0x1f, 0x01, 0xaa},                   // leading 0x80
		{0x9f, 0x88, 0x80, 0x80, 0x80, 0x00, 0x01, 0xaa}, // 2^31
		{0x9f, 0x81, 0x80, 0x80, 0x80, 0x80, 0x00, 0x01}, // six octets
	} {
		if _, err := (Decoder{Rules: Strict}).Decode(bad); err == nil {
			t.Errorf("Strict read the tag % x", bad)
		}
	}
	// Lenient: 0x9f is one octet, the next its length.
	if n, err := (Decoder{Rules: Lenient}).Decode([]byte{0x9f, 0x01, 0xaa}); err != nil || n.Tag != 0x9f || !bytes.Equal(n.Bytes, []byte{0xaa}) {
		t.Fatalf("Lenient one-octet tag: %+v, %v", n, err)
	}
}

// TestBitStringKeepsItsContent: a BIT STRING's content is the wire's, its
// unused-bits octet first.
func TestBitStringKeepsItsContent(t *testing.T) {
	t.Parallel()
	for _, rules := range []Rules{Strict, Lenient} {
		n, err := (Decoder{Rules: rules}).Decode([]byte{0x03, 0x03, 0x07, 0x80, 0x00})
		if err != nil || !bytes.Equal(n.Bytes, []byte{0x07, 0x80, 0x00}) {
			t.Fatalf("rules %d: %+v, %v", rules, n, err)
		}
	}
}

// TestEncodeRoundTrip: Encode of a decoded node is its minimal encoding.
func TestEncodeRoundTrip(t *testing.T) {
	t.Parallel()
	for _, in := range [][]byte{
		{0x05, 0x00},
		EncodeContent(0x30, EncodeContent(0x04, bytes.Repeat([]byte{1}, 200))),
		EncodeContent(0x04, bytes.Repeat([]byte{1}, 70000)),
	} {
		n, err := (Decoder{}).Decode(in)
		if err != nil || !bytes.Equal(Encode(n), in) {
			t.Fatalf("round trip of %d bytes: %v", len(in), err)
		}
	}
}

// asn1Tree is the reading controller/attestation made before review C
// #87 — encoding/asn1's RawValue, recursively, without a bound — the
// oracle the Strict rules are held to.
func asn1Tree(b []byte, depth int) (Node, error) {
	if depth > 64 {
		return Node{}, errors.New("oracle: too deep")
	}
	var raw asn1.RawValue
	if _, err := asn1.Unmarshal(b, &raw); err != nil {
		return Node{}, err
	}
	n := Node{Tag: raw.FullBytes[0], Bytes: raw.Bytes}
	if raw.IsCompound {
		rest := raw.Bytes
		for len(rest) > 0 {
			var child asn1.RawValue
			var err error
			if rest, err = asn1.Unmarshal(rest, &child); err != nil {
				return Node{}, err
			}
			c, err := asn1Tree(child.FullBytes, depth+1)
			if err != nil {
				return Node{}, err
			}
			n.Elements = append(n.Elements, c)
		}
	}
	return n, nil
}

// lenientTree is the reading controller/dcl's CRL walk made before review
// C #87 (its derDecodeRec without the bounds), with the BIT STRING split
// joined back — the oracle the Lenient rules are held to.
func lenientTree(data []byte, depth int) (Node, []byte, error) {
	if depth > 64 {
		return Node{}, nil, errors.New("oracle: too deep")
	}
	if len(data) < 2 {
		return Node{}, nil, ErrTruncated
	}
	tag, length := data[0], int(data[1])
	rest := data[2:]
	if length&0x80 != 0 {
		ll := length & 0x7f
		if ll == 0 || ll > 6 || len(rest) < ll {
			return Node{}, nil, errors.New("oracle: length")
		}
		var long uint64
		for _, b := range rest[:ll] {
			long = long<<8 | uint64(b)
		}
		rest = rest[ll:]
		if long > uint64(len(rest)) {
			return Node{}, nil, ErrTruncated
		}
		length = int(long) //nolint:gosec // at most len(rest)
	}
	if len(rest) < length {
		return Node{}, nil, ErrTruncated
	}
	content, rest := rest[:length], rest[length:]
	if tag&0x20 == 0 {
		return Node{Tag: tag, Bytes: content}, rest, nil
	}
	n := Node{Tag: tag, Bytes: content}
	for r := content; len(r) > 0; {
		el, next, err := lenientTree(r, depth+1)
		if err != nil {
			return Node{}, nil, err
		}
		n.Elements = append(n.Elements, el)
		r = next
	}
	return n, rest, nil
}

func depthOf(n Node) int {
	d := 0
	for _, e := range n.Elements {
		d = max(d, depthOf(e)+1)
	}
	return d
}

func sameTree(a, b Node) bool {
	if a.Tag != b.Tag || !bytes.Equal(a.Bytes, b.Bytes) || len(a.Elements) != len(b.Elements) {
		return false
	}
	for i := range a.Elements {
		if !sameTree(a.Elements[i], b.Elements[i]) {
			return false
		}
	}
	return true
}

func seeds(f *testing.F) {
	f.Helper()
	f.Add([]byte{0x30, 0x03, 0x02, 0x01, 0x03})
	f.Add([]byte{0x30, 0x81})
	f.Add([]byte{0x04, 0x81, 0x05, 1, 2, 3, 4, 5})
	f.Add([]byte{0x9f, 0x81, 0x00, 0x01, 0xaa})
	f.Add([]byte{0x03, 0x00})
	f.Add(nested(DefaultMaxDepth+1, false))
	f.Add(nested(40, true))
	f.Add(EncodeContent(0x30, bytes.Repeat([]byte{0x05, 0x00}, 50)))
}

// FuzzStrictIsEncodingASN1: within the bounds, Strict accepts exactly what
// the encoding/asn1 reading accepted and builds the same tree; past them
// it refuses with ErrTooDeep — the decoder only tightens the attestation
// path, it never loosens it.
func FuzzStrictIsEncodingASN1(f *testing.F) {
	seeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := (Decoder{Rules: Strict}).Decode(data)
		want, oerr := asn1Tree(data, 0)
		switch {
		case oerr != nil && err == nil:
			t.Fatalf("Strict accepted % x, which encoding/asn1 refuses: %v", data, oerr)
		case oerr == nil && err != nil:
			if errors.Is(err, ErrTooDeep) && depthOf(want) > DefaultMaxDepth {
				return
			}
			t.Fatalf("Strict refused % x, which encoding/asn1 reads: %v", data, err)
		case err == nil && !sameTree(got, want):
			t.Fatalf("Strict built another tree for % x", data)
		}
	})
}

// FuzzLenientIsTheCRLReading: within the bounds, Lenient reads what the
// CRL walk read before review C #87, into the same tree.
func FuzzLenientIsTheCRLReading(f *testing.F) {
	seeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := (Decoder{Rules: Lenient}).Decode(data)
		want, _, oerr := lenientTree(data, 0)
		switch {
		case oerr != nil && err == nil:
			t.Fatalf("Lenient accepted % x, which the CRL walk refused: %v", data, oerr)
		case oerr == nil && err != nil:
			if errors.Is(err, ErrTooDeep) && depthOf(want) > DefaultMaxDepth {
				return
			}
			t.Fatalf("Lenient refused % x, which the CRL walk read: %v", data, err)
		case err == nil && !sameTree(got, want):
			t.Fatalf("Lenient built another tree for % x", data)
		}
	})
}

func Example() {
	n, err := Decoder{Rules: Strict}.Decode([]byte{0x30, 0x03, 0x02, 0x01, 0x03})
	fmt.Println(n.Tag == 0x30, len(n.Elements), n.Elements[0].Bytes[0], err)
	// Output: true 1 3 <nil>
}
