// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// TestEveryRequestNamesItsCommand: the payload type of every request
// command of every committed definition is a [spec.RequestPayload] that
// names that cluster and that command, so a client invoke derives the
// path from the payload alone and a payload cannot travel under another
// command's path.
func TestEveryRequestNamesItsCommand(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	_ = enc.EndContainer()
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	empty, err := spec.ReadElement(tlv.NewDecoder(raw))
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	for id := range schema.Clusters() {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(id)
		if def == nil {
			continue
		}
		for i := range def.Commands {
			c := &def.Commands[i]
			if c.Direction != spec.Request || c.Decode == nil {
				continue
			}
			v, _ := c.Decode(empty)
			if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && !rv.IsNil() {
				v = rv.Elem().Interface()
			}
			req, ok := v.(spec.RequestPayload)
			if !ok {
				t.Errorf("%s.%s: payload %T is no spec.RequestPayload", def.Name, c.Name, v)
				continue
			}
			if cl, cmd := req.RequestCommand(); cl != def.ID || cmd != c.ID {
				t.Errorf("%s.%s: %T names %#x/%#x, want %#x/%#x", def.Name, c.Name, v, cl, cmd, def.ID, c.ID)
			}
			requests++
		}
	}
	if requests == 0 {
		t.Fatal("no request command checked")
	}
}

// TestCustomRequest: a CustomRequest names the cluster and command it
// carries, and nil Fields encode the empty structure as an empty generated
// request does.
func TestCustomRequest(t *testing.T) {
	t.Parallel()
	r := spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: onoffdef.CmdToggle}
	if cl, cmd := r.RequestCommand(); cl != onoffdef.ClusterID || cmd != onoffdef.CmdToggle {
		t.Fatalf("RequestCommand %#x/%#x", cl, cmd)
	}
	encode := func(e spec.Encodable) []byte {
		enc := tlv.NewEncoder()
		e.EncodeTLV(enc, tlv.ContextTag(1))
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if got, want := encode(r), encode(onoffdef.ToggleRequest{}); !reflect.DeepEqual(got, want) {
		t.Errorf("nil Fields encode %x, want the empty structure %x", got, want)
	}
	withFields := spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: onoffdef.CmdOffWithEffect, Fields: onoffdef.OffWithEffectRequest{EffectVariant: 1}}
	if got, want := encode(withFields), encode(onoffdef.OffWithEffectRequest{EffectVariant: 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("Fields encode %x, want %x", got, want)
	}
	var _ spec.RequestPayload = onoffdef.ToggleRequest{}
}
