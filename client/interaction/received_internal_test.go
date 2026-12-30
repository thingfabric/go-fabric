// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gendiag "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestArrivingValuesAreMarkedReceived: what a peer sends in a response, an
// attribute report and an event report decodes by its generated type whatever
// the constraints of its fields. A report alone takes an integer of the other
// signedness.
func TestArrivingValuesAreMarkedReceived(t *testing.T) {
	t.Parallel()
	payload := func(marshal func(*tlv.Encoder)) []byte {
		t.Helper()
		e := tlv.NewEncoder()
		marshal(e)
		b, err := e.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Run("response", func(t *testing.T) {
		t.Parallel()
		read := func(put func(*tlv.Encoder)) spec.Node {
			dec := tlv.NewDecoder(payload(func(e *tlv.Encoder) {
				e.StartStruct(tlv.ContextTag(1))
				put(e)
				_ = e.EndContainer()
			}))
			open, err := dec.Next()
			if err != nil {
				t.Fatal(err)
			}
			v, err := readFields(spec.DefinitionsOf(versiontest.Profile()))(im.ConcreteCommandPath{Cluster: gendiag.ClusterID, Command: gendiag.CmdPayloadTestResponse}, dec, open)
			if err != nil {
				t.Fatal(err)
			}
			return v.(spec.Node) //nolint:forcetypeassert // readFields' type
		}
		long := read(func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(0), make([]byte, 2049)) })
		if r, err := spec.DecodeStruct[gendiag.PayloadTestResponse](long); err != nil || len(r.Payload) != 2049 {
			t.Errorf("a payload past its bound: %d bytes, %v", len(r.Payload), err)
		}
		signed := read(func(e *tlv.Encoder) { e.PutInt(tlv.ContextTag(0), 1) })
		if _, err := spec.DecodeUint[uint8](8)(signed.Children[0]); err == nil {
			t.Error("a response's integer of the other signedness was taken")
		}
	})
	t.Run("attribute", func(t *testing.T) {
		t.Parallel()
		rd := im.ReportData{Reports: []im.AttributeReport{{Path: im.ConcreteAttributePath{Cluster: acldef.ClusterID, Attribute: acldef.AttrExtension, HasEndpoint: true, HasCluster: true, HasAttribute: true}}}}
		got, err := decodeReport(payload(func(e *tlv.Encoder) {
			rd.MarshalTLV(e, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, _ im.AttributeValue) error {
				e.StartArray(tag)
				e.StartStruct(tlv.AnonymousTag())
				e.PutOctets(tlv.ContextTag(1), make([]byte, 129))
				e.PutInt(tlv.ContextTag(254), 2)
				_ = e.EndContainer()
				return e.EndContainer()
			})
		}))
		if err != nil {
			t.Fatal(err)
		}
		a := newAssembler(nil, versiontest.Profile(), nil)
		a.add(got)
		v, err := spec.DecodeAttribute(acldef.Definition(versiontest.Profile()), acldef.AttrExtension, a.report.Attributes[0].Value)
		if l, _ := v.(spec.List[acldef.AccessControlExtensionStruct]); err != nil || len(l) != 1 || len(l[0].Data) != 129 || l[0].FabricIndex != 2 {
			t.Errorf("%+v, %v; want the entry as reported", v, err)
		}
	})
	t.Run("event", func(t *testing.T) {
		t.Parallel()
		b := payload(func(e *tlv.Encoder) {
			e.StartStruct(tlv.AnonymousTag())
			for tag := range uint8(2) {
				e.StartArray(tlv.ContextTag(tag))
				for range 5 {
					e.PutUint(tlv.AnonymousTag(), 0)
				}
				_ = e.EndContainer()
			}
			_ = e.EndContainer()
		})
		dec := tlv.NewDecoder(b)
		el, err := dec.Next()
		if err != nil {
			t.Fatal(err)
		}
		v, err := readEventValue(im.ConcreteEventPath{}, el, dec)
		if err != nil {
			t.Fatal(err)
		}
		got, err := gendiag.Definition(versiontest.Profile()).Event(gendiag.EventNetworkFaultChange).Decode(v.Value.(spec.Node)) //nolint:forcetypeassert // readNode's type
		if ev, _ := got.(gendiag.NetworkFaultChangeEvent); err != nil || len(ev.Current) != 5 {
			t.Errorf("%+v, %v; want five faults", got, err)
		}
	})
}
