// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestReceivedValueWrittenToAServerIsHeldToTheModel: a value a controller
// received past its bounds, encoded as it was and sent on to a server as a
// write or a request, is refused there. The bytes carry nothing of where the
// value came from.
func TestReceivedValueWrittenToAServerIsHeldToTheModel(t *testing.T) {
	t.Parallel()
	received := func(put func(*tlv.Encoder)) spec.Node {
		t.Helper()
		enc := tlv.NewEncoder()
		put(enc)
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		return spec.Received(n, spec.InReport)
	}
	encoded := func(n spec.Node) (*tlv.Decoder, tlv.Element) {
		t.Helper()
		enc := tlv.NewEncoder()
		n.EncodeTLV(enc, tlv.AnonymousTag())
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		dec := tlv.NewDecoder(b)
		el, err := dec.Next()
		if err != nil {
			t.Fatal(err)
		}
		return dec, el
	}

	extension := received(func(e *tlv.Encoder) {
		e.StartArray(tlv.AnonymousTag())
		e.StartStruct(tlv.AnonymousTag())
		e.PutOctets(tlv.ContextTag(1), make([]byte, 129))
		e.PutUint(tlv.ContextTag(254), 1)
		_ = e.EndContainer()
		_ = e.EndContainer()
	})
	if _, err := spec.DecodeAttribute(acldef.Definition(versiontest.Profile()), acldef.AttrExtension, extension); err != nil {
		t.Fatalf("the received value does not decode: %v", err)
	}
	dec, el := encoded(extension)
	path := im.ConcreteAttributePath{Cluster: acldef.ClusterID, Attribute: acldef.AttrExtension, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	v, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, el, dec)
	if _, refused := v.Value.(undecodedValue); err != nil || !refused {
		t.Errorf("the write decodes to %T, %v; want it refused", v.Value, err)
	}

	label := received(func(e *tlv.Encoder) {
		e.StartStruct(tlv.AnonymousTag())
		e.PutUTF8(tlv.ContextTag(0), "a label of thirty-three characters")
		_ = e.EndContainer()
	})
	if _, err := spec.DecodeStruct[opcredsdef.UpdateFabricLabelRequest](label); err != nil {
		t.Fatalf("the received fields do not decode: %v", err)
	}
	dec, el = encoded(label)
	if got, _, err := decodeByDefinition(spec.DefinitionsOf(versiontest.Profile()), im.ConcreteCommandPath{Cluster: opcredsdef.ClusterID, Command: opcredsdef.CmdUpdateFabricLabel}, dec, el); err == nil {
		t.Errorf("the request decodes to %+v, want it refused", got)
	}
}

// TestProviderAnswerIsReceived: the answer of an OTA provider to the node's
// requestor is a peer's response, decoded whatever the bounds of its fields.
func TestProviderAnswerIsReceived(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	im.InvokeResponse{Responses: []im.InvokeResponseEntry{{Path: im.ConcreteCommandPath{Cluster: provdef.ClusterID, Command: provdef.CmdQueryImageResponse}, HasResponse: true}}}.MarshalTLV(enc, versiontest.IM(),
		func(e *tlv.Encoder, tag tlv.Tag, _ any) {
			e.StartStruct(tag)
			e.PutUint(tlv.ContextTag(0), 2)
			e.PutUTF8(tlv.ContextTag(4), "")
			_ = e.EndContainer()
		})
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	n, err := decodeInvokeResult(b, provdef.CmdQueryImage)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := spec.DecodeStruct[provdef.QueryImageResponse](*n); err != nil || r.SoftwareVersionString == nil {
		t.Errorf("%+v, %v; want the empty SoftwareVersionString kept", r, err)
	}
}
