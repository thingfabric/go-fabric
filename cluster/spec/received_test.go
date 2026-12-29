// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	netcomm "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// receivedCase is a value and what each kind of node makes of it: refused with
// a status, or taken (0).
type receivedCase struct {
	name                       string
	put                        func(*tlv.Encoder)
	decode                     func(spec.Node) error
	strict, response, reported contract.Status
}

func decoding[T any](d spec.Decoder[T]) func(spec.Node) error {
	return func(n spec.Node) error { _, err := d(n); return err }
}

// TestReceivedValueIsNotHeldToTheModel: a value of a peer decodes whatever the
// bounds of its field, at the top and nested; its TLV type and its width stay
// checked. Only a report takes an integer of the other signedness, and holds
// that one to the bounds. Any other value is held to everything.
func TestReceivedValueIsNotHeldToTheModel(t *testing.T) {
	t.Parallel()
	const (
		taken      = contract.StatusSuccess
		constraint = contract.StatusConstraintError
		wrong      = contract.StatusInvalidCommand
	)
	top := tlv.AnonymousTag()
	uints := decoding(spec.DecodeUintIn[uint8](8, 10, 20))
	ints := decoding(spec.DecodeIntIn[int8](8, -20, 20))
	list := func(vs ...uint64) func(*tlv.Encoder) {
		return func(e *tlv.Encoder) {
			e.StartArray(top)
			for _, v := range vs {
				e.PutUint(top, v)
			}
			_ = e.EndContainer()
		}
	}
	text := func(s string) func(*tlv.Encoder) { return func(e *tlv.Encoder) { e.PutUTF8(top, s) } }
	for _, c := range []receivedCase{
		{"unsigned within", func(e *tlv.Encoder) { e.PutUint(top, 10) }, uints, taken, taken, taken},
		{"unsigned below", func(e *tlv.Encoder) { e.PutUint(top, 0) }, uints, constraint, taken, taken},
		{"unsigned above", func(e *tlv.Encoder) { e.PutUint(top, 255) }, uints, constraint, taken, taken},
		{"unsigned wider than the type", func(e *tlv.Encoder) { e.PutUint(top, 256) }, uints, constraint, constraint, constraint},
		{"64 bits, above", func(e *tlv.Encoder) { e.PutUint(top, math.MaxUint64) }, decoding(spec.DecodeUintIn[uint64](64, 0, 5)), constraint, taken, taken},
		{"unsigned as signed, within", func(e *tlv.Encoder) { e.PutInt(top, 10) }, uints, wrong, wrong, taken},
		{"unsigned as signed, above", func(e *tlv.Encoder) { e.PutInt(top, 21) }, uints, wrong, wrong, constraint},
		{"unsigned as signed, negative", func(e *tlv.Encoder) { e.PutInt(top, -1) }, uints, wrong, wrong, wrong},
		{"unsigned as a string", text("10"), uints, wrong, wrong, wrong},
		{"signed below", func(e *tlv.Encoder) { e.PutInt(top, -21) }, ints, constraint, taken, taken},
		{"signed above", func(e *tlv.Encoder) { e.PutInt(top, 127) }, ints, constraint, taken, taken},
		{"signed wider than the type", func(e *tlv.Encoder) { e.PutInt(top, -129) }, ints, constraint, constraint, constraint},
		{"signed as unsigned, within", func(e *tlv.Encoder) { e.PutUint(top, 20) }, ints, wrong, wrong, taken},
		{"signed as unsigned, above", func(e *tlv.Encoder) { e.PutUint(top, 21) }, ints, wrong, wrong, constraint},
		{"signed as unsigned, beyond 64 signed bits", func(e *tlv.Encoder) { e.PutUint(top, math.MaxUint64) }, ints, wrong, wrong, wrong},
		{"signed as a boolean", func(e *tlv.Encoder) { e.PutBool(top, true) }, ints, wrong, wrong, wrong},
		{"string too short", text("a"), decoding(spec.DecodeStringIn(2, 3)), constraint, taken, taken},
		{"string too long", text("abcd"), decoding(spec.DecodeStringIn(2, 3)), constraint, taken, taken},
		{"string cut at an IS1, too long before it", text("ab\x1fcd"), decoding(spec.DecodeStringIn(2, 3)), constraint, constraint, constraint},
		{"string as octets", func(e *tlv.Encoder) { e.PutOctets(top, []byte("ab")) }, decoding(spec.DecodeStringIn(2, 3)), wrong, wrong, wrong},
		{"octets too short", func(e *tlv.Encoder) { e.PutOctets(top, []byte{1}) }, decoding(spec.DecodeBytesIn(2, 3)), constraint, taken, taken},
		{"octets too long", func(e *tlv.Encoder) { e.PutOctets(top, make([]byte, 4)) }, decoding(spec.DecodeBytesIn(2, 3)), constraint, taken, taken},
		{"octets as a string", text("ab"), decoding(spec.DecodeBytesIn(2, 3)), wrong, wrong, wrong},
		{"list too short", list(10), decoding(spec.DecodeListIn(spec.DecodeUint[uint8](8), 2, 3)), constraint, taken, taken},
		{"list too long", list(1, 2, 3, 4), decoding(spec.DecodeListIn(spec.DecodeUint[uint8](8), 2, 3)), constraint, taken, taken},
		{"list with an entry above", list(10, 21), decoding(spec.DecodeList(spec.DecodeUintIn[uint8](8, 10, 20))), constraint, taken, taken},
		{"list with an entry wider than the type", list(10, 256), decoding(spec.DecodeList(spec.DecodeUintIn[uint8](8, 10, 20))), constraint, constraint, constraint},
		{"list as a TLV list", func(e *tlv.Encoder) { e.StartList(top); _ = e.EndContainer() }, decoding(spec.DecodeList(spec.DecodeUint[uint8](8))), wrong, wrong, wrong},
		{"optional nullable above", func(e *tlv.Encoder) { e.PutUint(top, 21) }, decoding(spec.DecodeOptional(spec.DecodeNullable(spec.DecodeUintIn[uint8](8, 10, 20)))), constraint, taken, taken},
		{"struct without a mandatory field", func(e *tlv.Encoder) { e.StartStruct(top); _ = e.EndContainer() }, decoding(spec.DecodeStruct[acldef.AccessControlExtensionStruct]), wrong, wrong, wrong},
	} {
		n := wireNodeOf(t, encodeFunc(func(e *tlv.Encoder, _ tlv.Tag) { c.put(e) }))
		for kind, k := range map[string]struct {
			n    spec.Node
			want contract.Status
		}{
			"unmarked": {n, c.strict},
			"response": {spec.Received(n, spec.InResponse), c.response},
			"report":   {spec.Received(n, spec.InReport), c.reported},
		} {
			got := taken
			if err := c.decode(k.n); err != nil {
				fe := new(spec.FieldError)
				if !errors.As(err, &fe) {
					t.Errorf("%s, %s: %v is no FieldError", c.name, kind, err)
					continue
				}
				got = fe.Status
			}
			if got != k.want {
				t.Errorf("%s, %s: %v, want %v", c.name, kind, got, k.want)
			}
		}
	}
}

// longExtension is an AccessControlExtensionStruct with a byte more of data
// than the model allows and an index no fabric has.
func longExtension(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutOctets(tlv.ContextTag(1), make([]byte, 129))
	enc.PutUint(tlv.ContextTag(254), 255)
	_ = enc.EndContainer()
}

// TestReceivedMarkIsTheNodes: the mark holds for every node below and for a
// child taken out alone, leaves the node it was made from as it was, and is
// gone once the value is encoded and read again.
func TestReceivedMarkIsTheNodes(t *testing.T) {
	t.Parallel()
	list := wireNodeOf(t, encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
		enc.StartArray(tag)
		longExtension(enc, tlv.AnonymousTag())
		_ = enc.EndContainer()
	}))
	entry := func(n spec.Node) (acldef.AccessControlExtensionStruct, error) {
		return spec.DecodeStruct[acldef.AccessControlExtensionStruct](n)
	}
	received := spec.Received(list, spec.InReport)
	if v, err := entry(received.Children[0]); err != nil || len(v.Data) != 129 || v.FabricIndex != 255 {
		t.Errorf("the received entry: %d bytes, index %d, %v; want it as sent", len(v.Data), v.FabricIndex, err)
	}
	if _, err := entry(list.Children[0]); err == nil {
		t.Error("the node it was made from lost its bounds")
	}
	again := wireNodeOf(t, received)
	if _, err := entry(again.Children[0]); err == nil || !strings.Contains(err.Error(), "129") {
		t.Errorf("encoded and read again: %v, want the 129 bytes refused", err)
	}
	v, err := spec.DecodeAttribute(acldef.Definition(versiontest.Profile()), acldef.AttrExtension, received)
	if l, ok := v.(spec.List[acldef.AccessControlExtensionStruct]); err != nil || !ok || len(l) != 1 {
		t.Errorf("DecodeAttribute: %T, %v", v, err)
	}
	// A network without an id.
	networks := wireNodeOf(t, spec.List[netcomm.NetworkInfoStruct]{{Connected: true}})
	if st, absent := netcomm.StateFrom(spec.AttributeValues{Cluster: netcomm.Definition(versiontest.Profile()), Nodes: map[datatype.AttributeID]spec.Node{netcomm.AttrNetworks: spec.Received(networks, spec.InReport)}}); len(st.Networks) != 1 {
		t.Errorf("StateFrom has no Networks; absent %v", absent)
	}
	if st, _ := netcomm.StateFrom(spec.AttributeValues{Cluster: netcomm.Definition(versiontest.Profile()), Nodes: map[datatype.AttributeID]spec.Node{netcomm.AttrNetworks: networks}}); len(st.Networks) != 0 {
		t.Error("StateFrom took an unmarked value past its bounds")
	}
}

// TestReceivedStaysMarkedThroughRedact: the containers Redact builds anew are
// received as those they stand for, so a list longer than the model has it still
// decodes with its secrets taken out.
func TestReceivedStaysMarkedThroughRedact(t *testing.T) {
	t.Parallel()
	entry := &spec.Struct{Name: "S", Fields: []spec.Field{
		{ID: 0, Name: "Key", Type: spec.Type{Name: "octstr", Kind: spec.KindBytes}, Secret: true},
	}}
	field := &spec.Field{Name: "l", Type: spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{
		Name: "entry", Type: spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{
			Name: "s", Type: spec.Type{Name: "S", Kind: spec.KindStruct, Struct: entry},
		}},
	}}}
	list := wireNodeOf(t, encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
		enc.StartArray(tag)
		enc.StartArray(tlv.AnonymousTag())
		for range 2 {
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutOctets(tlv.ContextTag(0), []byte{1})
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
		_ = enc.EndContainer()
	}))
	members := func(n spec.Node) (int, error) { return len(n.Children), nil }
	decode := spec.DecodeListIn(spec.DecodeListIn(members, 0, 1), 2, 3)
	if v, err := decode(spec.Redact(field, spec.Received(list, spec.InReport))); err != nil || len(v) != 1 || len(v[0]) != 2 {
		t.Errorf("the received list, redacted: %v, %v; want it as sent", v, err)
	}
	if _, err := decode(spec.Redact(field, list)); err == nil {
		t.Error("the redacted list without a mark is not held to its length")
	}
}

// TestReceiptReadsMarked: what a Receipt reads is what Received makes of the same
// bytes, an array refused for a tagged element included.
func TestReceiptReadsMarked(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.StartArray(tlv.ContextTag(0))
	enc.PutUint(tlv.AnonymousTag(), 7)
	_ = enc.EndContainer()
	enc.PutUTF8(tlv.ContextTag(1), "a")
	_ = enc.EndContainer()
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	plain, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		t.Fatal(err)
	}
	for _, as := range []spec.Receipt{0, spec.InResponse, spec.InReport} {
		want := spec.Received(plain, as)
		if got, err := as.ReadElement(tlv.NewDecoder(b)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("receipt %d: read %+v, %v; want %+v", as, got, err, want)
		}
		scalar, err := as.ReadElement(tlv.NewDecoder([]byte{0x04, 9}))
		if err != nil || !reflect.DeepEqual(scalar, spec.Received(scalar, as)) {
			t.Errorf("receipt %d: read the scalar as %+v, %v", as, scalar, err)
		}
	}
	dec := tlv.NewDecoder([]byte{0x16, 0x24, 0x00, 0x01, 0x18})
	open, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spec.InReport.ReadContainer(dec, open); !errors.Is(err, spec.ErrArrayElementTag) {
		t.Errorf("an array with a tagged element: %v, want ErrArrayElementTag", err)
	}
}

// TestRequireFabricIndexChecksTheValue: the index of an entry is one a fabric
// has, also where the decoder no longer says so, and also where the field
// stands twice.
func TestRequireFabricIndexChecksTheValue(t *testing.T) {
	t.Parallel()
	node := func(put ...func(*tlv.Encoder)) spec.Node {
		return wireNodeOf(t, encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.StartStruct(tag)
			for _, p := range put {
				p(enc)
			}
			_ = enc.EndContainer()
		}))
	}
	index := func(v uint64) func(*tlv.Encoder) {
		return func(enc *tlv.Encoder) { enc.PutUint(tlv.ContextTag(254), v) }
	}
	signed := func(enc *tlv.Encoder) { enc.PutInt(tlv.ContextTag(254), 1) }
	for name, c := range map[string]struct {
		n  spec.Node
		as spec.Receipt
		ok bool
	}{
		"1, reported":            {node(index(1)), spec.InReport, true},
		"254, reported":          {node(index(254)), spec.InReport, true},
		"0, reported":            {node(index(0)), spec.InReport, false},
		"255, reported":          {node(index(255)), spec.InReport, false},
		"257, reported":          {node(index(257)), spec.InReport, false},
		"absent, reported":       {node(), spec.InReport, false},
		"1 as signed, reported":  {node(signed), spec.InReport, true},
		"1 as signed, stored":    {node(signed), 0, false},
		"1, then 0, reported":    {node(index(1), index(0)), spec.InReport, false},
		"0, then 1, reported":    {node(index(0), index(1)), spec.InReport, false},
		"255 of another command": {node(index(255)), spec.InResponse, false},
	} {
		if err := spec.RequireFabricIndex(spec.Received(c.n, c.as)); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
