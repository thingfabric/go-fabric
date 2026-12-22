// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// The five types below are what OperationalCredentials answered before it
// took the generated ones (cluster/spec/operationalcredentials), with the
// same bytes. No server returns one; the bridge's value writer names them.

// FabricDescriptorStruct mirrors Matter §11.18.4.5.
type FabricDescriptorStruct struct {
	RootPublicKey            []byte
	VendorID                 datatype.VendorID
	FabricID                 datatype.FabricID
	NodeID                   datatype.NodeID
	Label                    string
	VidVerificationStatement []byte // optional (field 0x06, max 85 bytes); nil when not set
	FabricIndex              datatype.FabricIndex
}

// NOCStruct mirrors Matter §11.18.4.4.
// Vvsc (Tag 3) is the VID Verification Signed Credential blob; nil when no
// VID-Verification Statement has been installed for this fabric via
// SetVidVerificationStatement.
type NOCStruct struct {
	NOC         []byte
	ICAC        []byte
	Vvsc        []byte // optional; nil when not set
	FabricIndex datatype.FabricIndex
}

// CertificateChainResponse (Matter §11.18.6.4).
type CertificateChainResponse struct {
	Certificate []byte
}

// NOCResponse (Matter §11.18.6.10).
type NOCResponse struct {
	StatusCode  opcredsdef.NodeOperationalCertStatusEnum
	FabricIndex datatype.FabricIndex
	DebugText   string
}

// SignVidVerificationResponse (Matter §11.18.6.16, command 0x0E).
type SignVidVerificationResponse struct {
	FabricIndex          datatype.FabricIndex
	FabricBindingVersion uint8
	Signature            []byte
}

// EncodeTLV implements spec.Encodable: [0] Certificate.
func (r CertificateChainResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutOctets(tlv.ContextTag(0), r.Certificate)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (CertificateChainResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdCertificateChainResponse
}

// EncodeTLV implements spec.Encodable: [0] StatusCode, [1] FabricIndex
// (optional, left out at 0), [2] DebugText (optional, left out empty).
func (r NOCResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.StatusCode))
	if r.FabricIndex != 0 {
		enc.PutUint(tlv.ContextTag(1), uint64(r.FabricIndex))
	}
	if r.DebugText != "" {
		enc.PutUTF8(tlv.ContextTag(2), r.DebugText)
	}
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (NOCResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdNocResponse
}

// EncodeTLV implements spec.Encodable: [0] FabricIndex,
// [1] FabricBindingVersion, [2] Signature.
func (r SignVidVerificationResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(0), uint64(r.FabricIndex))
	enc.PutUint(tlv.ContextTag(1), uint64(r.FabricBindingVersion))
	enc.PutOctets(tlv.ContextTag(2), r.Signature)
	_ = enc.EndContainer()
}

// ResponseCommand implements spec.ResponsePayload.
func (SignVidVerificationResponse) ResponseCommand() (datatype.ClusterID, datatype.CommandID) {
	return opcredsdef.ClusterID, opcredsdef.CmdSignVidVerificationResponse
}
