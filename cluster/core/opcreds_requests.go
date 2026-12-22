// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// The OperationalCredentials server takes its requests as the generated
// operationalcredentials types, by value or by pointer
// (specserver.RequestOf), and nothing else: the definition decoded them,
// with the CertificateChainRequest relaxation, before the server runs
// (O6, notes/review/read-core-readers-inventory.md). Each converter below
// reads one into the struct the handler is written against, field for
// field as the bridge's hand reader did; ok is false for any other Go
// type, which the handler answers INVALID_COMMAND.

// presentBytes is the bytes of an optional octet-string field; absent and
// present-but-empty both read as nil, as the hand reader's
// append(nil, empty...) did.
func presentBytes(p *[]byte) []byte {
	if p == nil || len(*p) == 0 {
		return nil
	}
	return *p
}

func attestationRequestFrom(fields any) (attestationRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.AttestationRequestRequest](fields)
	return attestationRequest{AttestationNonce: r.AttestationNonce}, ok
}

func certificateChainRequestFrom(fields any) (certificateChainRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.CertificateChainRequestRequest](fields)
	return certificateChainRequest{CertificateType: r.CertificateType}, ok
}

func csrRequestFrom(fields any) (csrRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.CsrRequestRequest](fields)
	return csrRequest{CSRNonce: r.CsrNonce, IsForUpdateNOC: r.IsForUpdateNoc != nil && *r.IsForUpdateNoc}, ok
}

func addNOCRequestFrom(fields any) (addNOCRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.AddNocRequest](fields)
	return addNOCRequest{
		NOCValue:         r.NocValue,
		ICACValue:        presentBytes(r.IcacValue),
		IPKValue:         r.IpkValue,
		CaseAdminSubject: r.CaseAdminSubject,
		AdminVendorID:    r.AdminVendorId,
	}, ok
}

func updateNOCRequestFrom(fields any) (updateNOCRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.UpdateNocRequest](fields)
	return updateNOCRequest{NOCValue: r.NocValue, ICACValue: presentBytes(r.IcacValue)}, ok
}

func updateFabricLabelRequestFrom(fields any) (updateFabricLabelRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.UpdateFabricLabelRequest](fields)
	return updateFabricLabelRequest{Label: r.Label}, ok
}

func removeFabricRequestFrom(fields any) (removeFabricRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.RemoveFabricRequest](fields)
	return removeFabricRequest{FabricIndex: r.FabricIndex}, ok
}

func addTrustedRootCertificateRequestFrom(fields any) (addTrustedRootCertificateRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.AddTrustedRootCertificateRequest](fields)
	return addTrustedRootCertificateRequest{RootCACertificate: r.RootCaCertificate}, ok
}

// setVidVerificationStatementRequestFrom keeps which optional field the
// request carried: a present empty statement or VVSC clears the stored one.
func setVidVerificationStatementRequestFrom(fields any) (setVidVerificationStatementRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.SetVidVerificationStatementRequest](fields)
	var out setVidVerificationStatementRequest
	if r.VendorId != nil {
		out.VendorID, out.HasVendorID = *r.VendorId, true
	}
	if r.VidVerificationStatement != nil {
		out.VidVerificationStatement, out.HasVidVerificationStatement = append([]byte{}, *r.VidVerificationStatement...), true
	}
	if r.Vvsc != nil {
		out.Vvsc, out.HasVvsc = append([]byte{}, *r.Vvsc...), true
	}
	return out, ok
}

func signVidVerificationRequestFrom(fields any) (signVidVerificationRequest, bool) {
	r, ok := specserver.RequestOf[opcredsdef.SignVidVerificationRequestRequest](fields)
	return signVidVerificationRequest{FabricIndex: r.FabricIndex, ClientChallenge: r.ClientChallenge}, ok
}
