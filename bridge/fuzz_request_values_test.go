// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"math"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	_ "thingfabric.dev/go-fabric/controller/client" // links every generated cluster definition
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// linkedClusters is every generated definition of the version, the
// standard clusters' ids being below 0x8000.
func linkedClusters(tb testing.TB) []*spec.Cluster {
	tb.Helper()
	var out []*spec.Cluster
	defs := spec.DefinitionsOf(versiontest.Profile())
	for id := range datatype.ClusterID(0x8000) {
		if def := defs.Cluster(id); def != nil {
			out = append(out, def)
		}
	}
	if len(out) < 100 {
		tb.Fatalf("%d cluster definitions are linked, want those of the model", len(out))
	}
	return out
}

// putSample writes a value of the TLV type t takes: 1, false, an enum's
// first value, "a", one octet, a list of one entry, a struct of samples.
// depth ends a datatype that holds itself.
func putSample(enc *tlv.Encoder, tag tlv.Tag, t spec.Type, depth int) {
	switch t.Kind {
	case spec.KindBool:
		enc.PutBool(tag, false)
	case spec.KindUint, spec.KindBitmap:
		enc.PutUint(tag, 1)
	case spec.KindEnum:
		v := uint64(0)
		if t.Enum != nil && len(t.Enum.Values) > 0 {
			v = t.Enum.Values[0].Value
		}
		enc.PutUint(tag, v)
	case spec.KindInt:
		enc.PutInt(tag, 1)
	case spec.KindFloat32:
		enc.PutFloat32(tag, 1)
	case spec.KindFloat64:
		enc.PutFloat64(tag, 1)
	case spec.KindString:
		enc.PutUTF8(tag, "a")
	case spec.KindBytes:
		enc.PutOctets(tag, []byte{1})
	case spec.KindList:
		enc.StartArray(tag)
		if t.Entry != nil && depth > 0 {
			putSample(enc, tlv.AnonymousTag(), t.Entry.Type, depth-1)
		}
		_ = enc.EndContainer()
	case spec.KindStruct:
		var fields []spec.Field
		if t.Struct != nil && depth > 0 {
			fields = t.Struct.Fields
		}
		putSampleFields(enc, tag, fields, depth-1)
	case spec.KindAny:
		enc.PutNull(tag)
	}
}

func putSampleFields(enc *tlv.Encoder, tag tlv.Tag, fields []spec.Field, depth int) {
	enc.StartStruct(tag)
	for i := range fields {
		f := &fields[i]
		if f.ID <= math.MaxUint8 {
			putSample(enc, tlv.ContextTag(uint8(f.ID)), f.Type, depth)
		}
	}
	_ = enc.EndContainer()
}

// sampleDepth is how many datatypes a sample nests.
const sampleDepth = 6

// FuzzInvokeRequestFields feeds arbitrary bytes to the Invoke decoder with
// the reader the bridge gives it, which decodes the fields of every
// command by its cluster's definition before access is judged: no panic.
// Seeded with one request per command of every definition.
func FuzzInvokeRequestFields(f *testing.F) {
	reader := commandFieldsReader(spec.DefinitionsOf(versiontest.Profile()))
	decode := func(payload []byte) error {
		_, err := im.UnmarshalInvokeRequestTLV(tlv.NewDecoder(payload), reader)
		return err
	}
	for _, def := range linkedClusters(f) {
		for i := range def.Commands {
			cmd := &def.Commands[i]
			if cmd.Direction != spec.Request {
				continue
			}
			enc := tlv.NewEncoder()
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutBool(tlv.ContextTag(0), false)
			enc.PutBool(tlv.ContextTag(1), false)
			enc.StartArray(tlv.ContextTag(2))
			enc.StartStruct(tlv.AnonymousTag())
			enc.StartList(tlv.ContextTag(0))
			enc.PutUint(tlv.ContextTag(0), 1)
			enc.PutUint(tlv.ContextTag(1), uint64(def.ID))
			enc.PutUint(tlv.ContextTag(2), uint64(cmd.ID))
			_ = enc.EndContainer()
			putSampleFields(enc, tlv.ContextTag(1), cmd.Fields, sampleDepth)
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			b, err := enc.Bytes()
			if err != nil {
				f.Fatal(err)
			}
			if err := decode(b); err != nil {
				f.Fatalf("the seed of %s.%s is no request: %v", def.Name, cmd.Name, err)
			}
			f.Add(b)
		}
	}
	f.Fuzz(func(_ *testing.T, payload []byte) { _ = decode(payload) })
}

// FuzzWriteRequestValues is [FuzzInvokeRequestFields] for the Write decoder
// and the value of every writable attribute, written whole and, for a list,
// as one appended entry.
func FuzzWriteRequestValues(f *testing.F) {
	reader := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))
	decode := func(payload []byte) error {
		_, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(payload), reader)
		return err
	}
	seed := func(def *spec.Cluster, a *spec.Attribute, t spec.Type, appended bool) {
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutBool(tlv.ContextTag(0), false)
		enc.PutBool(tlv.ContextTag(1), false)
		enc.StartArray(tlv.ContextTag(2))
		enc.StartStruct(tlv.AnonymousTag())
		im.ConcreteAttributePath{
			Endpoint: 1, Cluster: def.ID, Attribute: a.ID, HasEndpoint: true, HasCluster: true, HasAttribute: true, ListAppend: appended,
		}.MarshalTLV(enc, tlv.ContextTag(1))
		putSample(enc, tlv.ContextTag(2), t, sampleDepth)
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		b, err := enc.Bytes()
		if err != nil {
			f.Fatal(err)
		}
		if err := decode(b); err != nil {
			f.Fatalf("the seed of %s.%s is no request: %v", def.Name, a.Name, err)
		}
		f.Add(b)
	}
	for _, def := range linkedClusters(f) {
		for i := range def.Attributes {
			a := &def.Attributes[i]
			if !a.Writable() {
				continue
			}
			seed(def, a, a.Type, false)
			if a.Type.Kind == spec.KindList && a.Type.Entry != nil {
				seed(def, a, a.Type.Entry.Type, true)
			}
		}
	}
	f.Fuzz(func(_ *testing.T, payload []byte) { _ = decode(payload) })
}
