// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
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

// TestOpcredsWireTypesByteIdentity holds the wire form of the entries of
// Fabrics and NOCs and of three responses of OperationalCredentials to a
// reference spelled out here: every field at its smallest, largest, absent,
// empty and null. The module wrote these five by hand before it took the
// generated types, with the same bytes.
func TestOpcredsWireTypesByteIdentity(t *testing.T) {
	t.Parallel()
	key, cert := bytes.Repeat([]byte{4}, 65), bytes.Repeat([]byte{7}, 400)
	for _, tc := range []struct {
		name string
		list bool
		gen  any
		want func(enc *tlv.Encoder)
	}{
		{
			"fabric descriptor, no statement", true,
			[]opcredsdef.FabricDescriptorStruct{{RootPublicKey: key, VendorId: 0xFFF1, FabricId: 1, NodeId: 2, FabricIndex: 1}},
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
			[]opcredsdef.FabricDescriptorStruct{{RootPublicKey: key, VendorId: 0xFFFF, FabricId: ^datatype.FabricID(0), NodeId: ^datatype.NodeID(0), Label: strings.Repeat("ä", 16), VidVerificationStatement: &key, FabricIndex: 254}},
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
			[]opcredsdef.FabricDescriptorStruct{{VendorId: 0x100, FabricId: 0x10000, NodeId: 0x100000000}},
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
			[]opcredsdef.NOCStruct{{Noc: cert, Icac: spec.NullOf[[]byte](), FabricIndex: 1}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), cert)
				enc.PutNull(tlv.ContextTag(2))
				enc.PutUint(tlv.ContextTag(254), 1)
			},
		},
		{
			"NOC with every field", true,
			[]opcredsdef.NOCStruct{{Noc: cert, Icac: spec.ValueOf(cert), Vvsc: &cert, FabricIndex: 254}},
			func(enc *tlv.Encoder) {
				enc.PutOctets(tlv.ContextTag(1), cert)
				enc.PutOctets(tlv.ContextTag(2), cert)
				enc.PutOctets(tlv.ContextTag(3), cert)
				enc.PutUint(tlv.ContextTag(254), 254)
			},
		},
		{
			"certificate chain", false,
			opcredsdef.CertificateChainResponse{Certificate: bytes.Repeat(cert, 2)},
			func(enc *tlv.Encoder) { enc.PutOctets(tlv.ContextTag(0), bytes.Repeat(cert, 2)) },
		},
		{
			"certificate chain, empty", false,
			opcredsdef.CertificateChainResponse{},
			func(enc *tlv.Encoder) { enc.PutOctets(tlv.ContextTag(0), nil) },
		},
		{
			"NOC response, success", false,
			opcredsdef.NocResponse{FabricIndex: ptrTo(datatype.FabricIndex(1))},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), 0)
				enc.PutUint(tlv.ContextTag(1), 1)
			},
		},
		{
			"NOC response, no fabric and no text", false,
			opcredsdef.NocResponse{StatusCode: opcredsdef.NodeOperationalCertStatusInvalidNoc},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), uint64(opcredsdef.NodeOperationalCertStatusInvalidNoc))
			},
		},
		{
			"NOC response, a fabric and a text of 129 bytes beside a failure", false,
			opcredsdef.NocResponse{StatusCode: opcredsdef.NodeOperationalCertStatusLabelConflict, FabricIndex: ptrTo(datatype.FabricIndex(254)), DebugText: ptrTo(strings.Repeat("x", 129))},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), uint64(opcredsdef.NodeOperationalCertStatusLabelConflict))
				enc.PutUint(tlv.ContextTag(1), 254)
				enc.PutUTF8(tlv.ContextTag(2), strings.Repeat("x", 129))
			},
		},
		{
			"vendor id verification", false,
			opcredsdef.SignVidVerificationResponse{FabricIndex: 254, FabricBindingVersion: 1, Signature: key[:64]},
			func(enc *tlv.Encoder) {
				enc.PutUint(tlv.ContextTag(0), 254)
				enc.PutUint(tlv.ContextTag(1), 1)
				enc.PutOctets(tlv.ContextTag(2), key[:64])
			},
		},
		{
			"vendor id verification, zero", false,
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
			got, err := bridge.AttributeValueTLV(tc.gen)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("wrote\n%x, want\n%x", got, want)
			}
		})
	}
	// An empty list stays a list.
	for name, v := range map[string]any{
		"Fabrics": []opcredsdef.FabricDescriptorStruct{},
		"NOCs":    []opcredsdef.NOCStruct{},
	} {
		if b, err := bridge.AttributeValueTLV(v); err != nil || !bytes.Equal(b, []byte{0x16, 0x18}) {
			t.Errorf("%s: an empty list is %x (%v)", name, b, err)
		}
	}
}
