// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

// The OperationalCredentials ids, enums and payloads of the flow come from
// the generated definition (cluster/spec/operationalcredentials, ADR 0013,
// generated from parity/schema.json). What stays here is the decoding the
// flow needs beyond it: the attestation and CSR responses, whose signature
// is decoded at any length and judged downstream (decodeSignedElements), the
// bounds the flow relies on, which no decoder holds a peer's value to
// (spec.Received), and the CSR's TlvCertSigningRequest, which is not a
// cluster payload.

import (
	"fmt"
	"math"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// opCredsCluster is the OperationalCredentials cluster id.
const opCredsCluster = opcredsdef.ClusterID

// The NodeOperationalCertStatusEnum values the flow acts on.
const (
	nocStatusOk             = opcredsdef.NodeOperationalCertStatusOk
	nocStatusTableFull      = opcredsdef.NodeOperationalCertStatusTableFull
	nocStatusFabricConflict = opcredsdef.NodeOperationalCertStatusFabricConflict
	nocStatusLabelConflict  = opcredsdef.NodeOperationalCertStatusLabelConflict
)

// nocStatusName is the NodeOperationalCertStatusEnum name of status the
// flow's messages print (ControllerCommissioningFlow.ts:679, :705), as
// [enumName] gives it: "undefined" for a value the enum does not name.
func nocStatusName(status opcredsdef.NodeOperationalCertStatusEnum) string {
	return enumName(opcredsdef.NodeOperationalCertStatusEnumDef, uint64(status))
}

// commandText is a command's name as the flow's messages write it, its
// first letter small: "addNoc".
func commandText(version *schema.VersionProfile, cluster datatype.ClusterID, command datatype.CommandID) string {
	name, ok := version.CommandName(cluster, command)
	if !ok {
		return fmt.Sprintf("command 0x%02X", command)
	}
	return strings.ToLower(name[:1]) + name[1:]
}

// addNOCRequest is the AddNoc payload; IcacValue is always sent, empty
// without an ICAC (ControllerCommissioningFlow.ts:1562).
func addNOCRequest(noc, icac, ipk []byte, caseAdminSubject datatype.NodeID, adminVendorID datatype.VendorID) opcredsdef.AddNocRequest {
	if icac == nil {
		icac = []byte{}
	}
	return opcredsdef.AddNocRequest{NocValue: noc, IcacValue: &icac, IpkValue: ipk, CaseAdminSubject: uint64(caseAdminSubject), AdminVendorId: adminVendorID}
}

// maxChainCertificate is the longest certificate a CertificateChainResponse
// carries, in bytes (its Certificate field in the generated definition).
const maxChainCertificate = 600

// decodeCertificateChainResponse is the certificate of a
// CertificateChainResponse. A longer one than the field holds is refused here,
// before it is parsed: a received value is not held to its field's length by the
// decoder ([spec.Received]).
func decodeCertificateChainResponse(n spec.Node) ([]byte, error) {
	var r opcredsdef.CertificateChainResponse
	if err := r.DecodeTLV(n); err != nil {
		return nil, err
	}
	if l := len(r.Certificate); l > maxChainCertificate {
		return nil, fmt.Errorf("commissioner: a certificate of %d bytes, at most %d", l, maxChainCertificate)
	}
	return r.Certificate, nil
}

// signedElements is AttestationResponse {[0] AttestationElements, [1]
// AttestationSignature}: elements and a signature of any length, the
// message size their only bound. A command response is decoded without a
// check against its schema; the validator judges the lengths —
// AttestationElements over RESP_MAX is the hard failure
// AttestationElementsTooLong
// (packages/protocol/src/certificate/DeviceAttestationValidator.ts:316-321
// at 2fc8945be), which the flow hands to the attestation policy as an error
// finding.
type signedElements struct {
	elements, signature []byte
}

// decodeSignedElements enforces no signature length: a length other than
// 64 is judged downstream — in the AttestationResponse the error finding
// AttestationSignatureInvalid the policy judges, in the CSRResponse the
// CSR signature verification failure (an empty one stays unexpected
// data). Mirrors matter.js, whose client decodes the signature without
// validating its length
// (packages/protocol/src/action/client/ClientInteraction.ts:571, :580 at
// 2fc8945be) and judges the length in EcdsaSignature
// (packages/general/src/crypto/EcdsaSignature.ts:39-40):
// DeviceAttestationValidator.ts:342-353 for the attestation,
// packages/protocol/src/certificate/NocsrValidator.ts:86-91 (empty
// elements or signature refused) and :100-109 (the signature judged by
// EcdsaSignature in the verification) for the CSR.
// The decoders here state no length, so what they take does not depend on
// whether the node is marked as received ([spec.Received]).
func decodeSignedElements(n spec.Node, what string) (signedElements, error) {
	var s signedElements
	err := spec.DecodeFields(n, what,
		spec.Bind(0, "Elements", true, &s.elements, spec.DecodeBytesIn(0, math.MaxInt)),
		spec.Bind(1, "AttestationSignature", true, &s.signature, spec.DecodeBytesIn(0, math.MaxInt)))
	return s, err
}

// decodeCSRResponse decodes CsrResponse {[0] NocsrElements, [1]
// AttestationSignature} without a check against its schema: a field the
// device left out is marked absent and any length decodes, for
// attestation.ValidateNOCSR to judge (FieldMissing, ResponseEmpty,
// ElementsTooLong). Mirrors matter.js, which hands the decoded response to
// NocsrValidator.validate as a Partial<CsrResponse>
// (packages/protocol/src/certificate/NocsrValidator.ts:63-64, :82-98 at
// 2fc8945be).
func decodeCSRResponse(n spec.Node) (attestation.NOCSRResponse, error) {
	var elements, signature *[]byte
	err := spec.DecodeFields(n, "CsrResponse",
		spec.Bind(0, "NOCSRElements", false, &elements, spec.DecodeOptional(spec.DecodeBytes)),
		spec.Bind(1, "AttestationSignature", false, &signature, spec.DecodeOptional(spec.DecodeBytes)))
	if err != nil {
		return attestation.NOCSRResponse{}, err
	}
	r := attestation.NOCSRResponse{ElementsAbsent: elements == nil, SignatureAbsent: signature == nil}
	if elements != nil {
		r.Elements = *elements
	}
	if signature != nil {
		r.Signature = *signature
	}
	return r, nil
}

// nocResponse is NocResponse {[0] StatusCode, [1] FabricIndex, [2]
// DebugText}.
type nocResponse struct {
	status      opcredsdef.NodeOperationalCertStatusEnum
	fabricIndex *datatype.FabricIndex
	debugText   *string
}

// decodeNOCResponse decodes a NocResponse. The flow keeps its FabricIndex as our
// fabric's on the device, where 0 says that none is known, so an index no fabric
// has is refused here: the decoder takes whatever the device sent
// ([spec.Received]).
func decodeNOCResponse(n spec.Node) (nocResponse, error) {
	var g opcredsdef.NocResponse
	if err := g.DecodeTLV(n); err != nil {
		return nocResponse{}, err
	}
	if g.FabricIndex != nil && !g.FabricIndex.IsValid() {
		return nocResponse{}, fmt.Errorf("commissioner: NocResponse names fabric index %d, which no fabric has", *g.FabricIndex)
	}
	return nocResponse{status: g.StatusCode, fabricIndex: g.FabricIndex, debugText: g.DebugText}, nil
}
