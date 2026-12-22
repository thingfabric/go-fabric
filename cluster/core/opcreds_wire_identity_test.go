// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// wireBytes are the bytes write puts into an anonymous structure, inside a
// list when list is set: the reference the responses and attributes of
// OperationalCredentials are held to, field by field.
func wireBytes(t *testing.T, list bool, write func(enc *tlv.Encoder)) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	if list {
		enc.StartArray(tlv.AnonymousTag())
	}
	enc.StartStruct(tlv.AnonymousTag())
	write(enc)
	_ = enc.EndContainer()
	if list {
		_ = enc.EndContainer()
	}
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ptrTo[T any](v T) *T { return &v }

// TestOpcredsWireTypesByteIdentity holds the five structures of
// OperationalCredentials the module wrote by hand to the generated ones:
// for every field at its smallest, largest, absent, empty and null, the
// hand-written type, the generated one and a reference spelled out here
// write the same bytes.
func TestOpcredsWireTypesByteIdentity(t *testing.T) {
	t.Parallel()
	key, cert := bytes.Repeat([]byte{4}, 65), bytes.Repeat([]byte{7}, 400)
	for _, tc := range []struct {
		name      string
		list      bool
		hand, gen any
		want      func(enc *tlv.Encoder)
	}{
		{
			"fabric descriptor, no statement", true,
			[]core.FabricDescriptorStruct{{RootPublicKey: key, VendorID: 0xFFF1, FabricID: 1, NodeID: 2, FabricIndex: 1}},
			spec.List[opcredsdef.FabricDescriptorStruct]{{RootPublicKey: key, VendorId: 0xFFF1, FabricId: 1, NodeId: 2, FabricIndex: 1}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), key)
				enc.PutUint(tlv.ContextTag(2), 0xFFF1)
				enc.PutUint(tlv.ContextTag(3), 1)
				enc.PutUint(tlv.ContextTag(4), 2)
				enc.PutUTF8(tlv.ContextTag(5), "")
				enc.PutUint(tlv.ContextTag(254), 1)
			},
		},
		{
			"fabric descriptor, every field at its widest", true,
			[]core.FabricDescriptorStruct{{RootPublicKey: key, VendorID: 0xFFFF, FabricID: ^datatype.FabricID(0), NodeID: ^datatype.NodeID(0), Label: strings.Repeat("ä", 16), VidVerificationStatement: key, FabricIndex: 254}},
			spec.List[opcredsdef.FabricDescriptorStruct]{{RootPublicKey: key, VendorId: 0xFFFF, FabricId: ^datatype.FabricID(0), NodeId: ^datatype.NodeID(0), Label: strings.Repeat("ä", 16), VidVerificationStatement: &key, FabricIndex: 254}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), key)
				enc.PutUint(tlv.ContextTag(2), 0xFFFF)
				enc.PutUint(tlv.ContextTag(3), ^uint64(0))
				enc.PutUint(tlv.ContextTag(4), ^uint64(0))
				enc.PutUTF8(tlv.ContextTag(5), strings.Repeat("ä", 16))
				enc.PutOctets(tlv.ContextTag(6), key)
				enc.PutUint(tlv.ContextTag(254), 254)
			},
		},
		{
			"fabric descriptor, an empty key and an empty statement", true,
			[]core.FabricDescriptorStruct{{VidVerificationStatement: []byte{}, VendorID: 0x100, FabricID: 0x10000, NodeID: 0x100000000}},
			spec.List[opcredsdef.FabricDescriptorStruct]{{VendorId: 0x100, FabricId: 0x10000, NodeId: 0x100000000}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), nil)
				enc.PutUint(tlv.ContextTag(2), 0x100)
				enc.PutUint(tlv.ContextTag(3), 0x10000)
				enc.PutUint(tlv.ContextTag(4), 0x100000000)
				enc.PutUTF8(tlv.ContextTag(5), "")
				enc.PutUint(tlv.ContextTag(254), 0)
			},
		},
		{
			"NOC without an intermediate", true,
			[]core.NOCStruct{{NOC: cert, ICAC: []byte{}, Vvsc: []byte{}, FabricIndex: 1}},
			spec.List[opcredsdef.NOCStruct]{{Noc: cert, Icac: spec.NullOf[[]byte](), FabricIndex: 1}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), cert)
				enc.PutNull(tlv.ContextTag(2))
				enc.PutUint(tlv.ContextTag(254), 1)
			},
		},
		{
			"NOC with every field", true,
			[]core.NOCStruct{{NOC: cert, ICAC: cert, Vvsc: cert, FabricIndex: 254}},
			spec.List[opcredsdef.NOCStruct]{{Noc: cert, Icac: spec.ValueOf(cert), Vvsc: &cert, FabricIndex: 254}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), cert)
				enc.PutOctets(tlv.ContextTag(2), cert)
				enc.PutOctets(tlv.ContextTag(3), cert)
				enc.PutUint(tlv.ContextTag(254), 254)
			},
		},
		{
			"certificate chain", false,
			core.CertificateChainResponse{Certificate: bytes.Repeat(cert, 2)},
			opcredsdef.CertificateChainResponse{Certificate: bytes.Repeat(cert, 2)},
			func(enc *tlv.Encoder) { enc.PutOctets(tlv.ContextTag(0), bytes.Repeat(cert, 2)) },
		},
		{
			"certificate chain, empty", false,
			core.CertificateChainResponse{},
			opcredsdef.CertificateChainResponse{},
			func(enc *tlv.Encoder) { enc.PutOctets(tlv.ContextTag(0), nil) },
		},
		{
			"NOC response, success", false,
			core.NOCResponse{FabricIndex: 1},
			opcredsdef.NocResponse{FabricIndex: ptrTo(datatype.FabricIndex(1))},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), 0)
				enc.PutUint(tlv.ContextTag(1), 1)
			},
		},
		{
			"NOC response, no fabric and no text", false,
			core.NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc},
			opcredsdef.NocResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), uint64(opcredsdef.NodeOperationalCertStatusInvalidNoc))
			},
		},
		{
			"NOC response, a fabric and a text of 129 bytes beside a failure", false,
			core.NOCResponse{StatusCode: opcredsdef.NodeOperationalCertStatusLabelConflict, FabricIndex: 254, DebugText: strings.Repeat("x", 129)},
			opcredsdef.NocResponse{StatusCode: opcredsdef.NodeOperationalCertStatusLabelConflict, FabricIndex: ptrTo(datatype.FabricIndex(254)), DebugText: ptrTo(strings.Repeat("x", 129))},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), uint64(opcredsdef.NodeOperationalCertStatusLabelConflict))
				enc.PutUint(tlv.ContextTag(1), 254)
				enc.PutUTF8(tlv.ContextTag(2), strings.Repeat("x", 129))
			},
		},
		{
			"vendor id verification", false,
			core.SignVidVerificationResponse{FabricIndex: 254, FabricBindingVersion: 1, Signature: key[:64]},
			opcredsdef.SignVidVerificationResponse{FabricIndex: 254, FabricBindingVersion: 1, Signature: key[:64]},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), 254)
				enc.PutUint(tlv.ContextTag(1), 1)
				enc.PutOctets(tlv.ContextTag(2), key[:64])
			},
		},
		{
			"vendor id verification, zero", false,
			core.SignVidVerificationResponse{},
			opcredsdef.SignVidVerificationResponse{},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), 0)
				enc.PutUint(tlv.ContextTag(1), 0)
				enc.PutOctets(tlv.ContextTag(2), nil)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := wireBytes(t, tc.list, tc.want)
			for name, v := range map[string]any{"hand-written": tc.hand, "generated": tc.gen} {
				got, err := bridge.AttributeValueTLV(v)
				if err != nil {
					t.Errorf("%s: %v", name, err)
				} else if !bytes.Equal(got, want) {
					t.Errorf("%s wrote\n%x, want\n%x", name, got, want)
				}
			}
		})
	}
	// Both forms name the same response command.
	for _, pair := range [][2]spec.ResponsePayload{
		{core.CertificateChainResponse{}, opcredsdef.CertificateChainResponse{}},
		{core.NOCResponse{}, opcredsdef.NocResponse{}},
		{core.SignVidVerificationResponse{}, opcredsdef.SignVidVerificationResponse{}},
	} {
		c0, id0 := pair[0].ResponseCommand()
		c1, id1 := pair[1].ResponseCommand()
		if c0 != c1 || id0 != id1 {
			t.Errorf("%T is response %v/%v, %T %v/%v", pair[0], c0, id0, pair[1], c1, id1)
		}
	}
	// An empty list stays a list.
	for name, pair := range map[string][2]any{
		"Fabrics": {[]core.FabricDescriptorStruct{}, spec.List[opcredsdef.FabricDescriptorStruct]{}},
		"NOCs":    {[]core.NOCStruct{}, spec.List[opcredsdef.NOCStruct]{}},
	} {
		a, errA := bridge.AttributeValueTLV(pair[0])
		b, errB := bridge.AttributeValueTLV(pair[1])
		if errA != nil || errB != nil || !bytes.Equal(a, b) || !bytes.Equal(a, []byte{0x16, 0x18}) {
			t.Errorf("%s: an empty list is %x (%v) and %x (%v)", name, a, errA, b, errB)
		}
	}
}
