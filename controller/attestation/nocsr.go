// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/certificate/NocsrValidator.ts (matter.js) — pin lifts are followed function by function.

package attestation

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/tlv"
)

// NOCSRCheck names a check of [ValidateNOCSR] — matter.js NocsrCheck
// (packages/protocol/src/certificate/NocsrValidator.ts:14-36 at effbe2151).
// The string values are matter.js's.
type NOCSRCheck string

// The checks, NocsrValidator.ts:14-36 at effbe2151.
const (
	// NOCSRFieldMissing: NOCSRElements or AttestationSignature is missing.
	NOCSRFieldMissing NOCSRCheck = "FieldMissing"
	// NOCSRResponseEmpty: NOCSRElements or AttestationSignature is empty.
	NOCSRResponseEmpty NOCSRCheck = "ResponseEmpty"
	// NOCSRElementsTooLong: NOCSRElements is longer than RESP_MAX (900
	// bytes, Matter Core §11.18.4.1).
	NOCSRElementsTooLong NOCSRCheck = "ElementsTooLong"
	// NOCSRAttestationSignatureInvalid: not signed by the DAC's key, or not in
	// the form of a signature.
	NOCSRAttestationSignatureInvalid NOCSRCheck = "AttestationSignatureInvalid"
	// NOCSRElementsUnparseable: NOCSRElements does not decode.
	NOCSRElementsUnparseable NOCSRCheck = "ElementsUnparseable"
	// NOCSRCSRNonceMismatch: the response is to another request, by its
	// CSRNonce.
	NOCSRCSRNonceMismatch NOCSRCheck = "CsrNonceMismatch"
	// NOCSRCSRInvalid: not a PKCS #10 request, one of another algorithm or key
	// type than a NOC has, or one its own key did not sign.
	NOCSRCSRInvalid NOCSRCheck = "CsrInvalid"
)

// NOCSRError is a CSRResponse that failed one of the [NOCSRCheck]s —
// matter.js NocsrError (NocsrValidator.ts:38-47 at effbe2151), a
// CommissioningError there; the commissioner returns it as one.
type NOCSRError struct {
	Check   NOCSRCheck
	Message string
	// Err is the cause, when the failure wraps one (a decoder's error).
	Err error
}

func (e *NOCSRError) Error() string { return "attestation: " + string(e.Check) + ": " + e.Message }

// Unwrap returns the cause.
func (e *NOCSRError) Unwrap() error { return e.Err }

// NOCSRContext is what [ValidateNOCSR] works with — matter.js
// NocsrValidator.Context (NocsrValidator.ts:50-61 at effbe2151).
type NOCSRContext struct {
	// Challenge is the attestation challenge of the session CSRRequest went
	// over.
	Challenge []byte
	// CSRNonce is the CSRNonce sent in CSRRequest.
	CSRNonce []byte
	// DACPublicKey is the key of the device's DAC.
	DACPublicKey *ecdsa.PublicKey
}

// NOCSRResponse is what the device answered to CSRRequest. The two flags stand
// for a field that is missing, which is another failure than an empty one —
// matter.js Partial<OperationalCredentials.CsrResponse>
// (NocsrValidator.ts:63-64 at effbe2151).
type NOCSRResponse struct {
	// Elements and Signature are NOCSRElements and AttestationSignature.
	Elements, Signature []byte
	// ElementsAbsent and SignatureAbsent mark a field the device left
	// out; the zero value is a response that carries both.
	ElementsAbsent, SignatureAbsent bool
}

// ValidateNOCSR makes sure that the key a NOC is about to be issued for is the
// attested device's, and returns it, as its 65-byte uncompressed point. There
// is no policy to ask, as there is for the attestation: any [*NOCSRError] ends
// the commissioning.
// Mirrors matter.js packages/protocol/src/certificate/NocsrValidator.ts:78-127
// at effbe2151 (NocsrValidator.validate), check for check and in its order
// (Matter Core §6.4.6.1, §11.18.4.1, §11.18.4.9).
func ValidateNOCSR(ctx NOCSRContext, resp NOCSRResponse) ([]byte, error) {
	// NocsrValidator.ts:82-84.
	if resp.ElementsAbsent || resp.SignatureAbsent {
		return nil, &NOCSRError{Check: NOCSRFieldMissing, Message: "CSRResponse lacks NOCSRElements or AttestationSignature"}
	}
	// NocsrValidator.ts:86-91.
	if len(resp.Elements) == 0 || len(resp.Signature) == 0 {
		return nil, &NOCSRError{Check: NOCSRResponseEmpty, Message: "CSRResponse without NOCSRElements or without a signature"}
	}
	// NocsrValidator.ts:93-98.
	if len(resp.Elements) > respMax {
		return nil, &NOCSRError{Check: NOCSRElementsTooLong, Message: fmt.Sprintf("NOCSRElements is too long: %d bytes, RESP_MAX is %d", len(resp.Elements), respMax)}
	}
	// The signature over NOCSRElements ‖ challenge, raw r‖s, verifies with
	// the DAC key; a signature that is not 64 bytes fails it as matter.js's
	// EcdsaSignature does (NocsrValidator.ts:100-109).
	if ctx.DACPublicKey == nil || !verifyRaw(ctx.DACPublicKey, slices.Concat(resp.Elements, ctx.Challenge), resp.Signature) {
		return nil, &NOCSRError{Check: NOCSRAttestationSignatureInvalid, Message: "the DAC's key did not sign this CSRResponse"}
	}
	// NocsrValidator.ts:111-115.
	csr, nonce, err := decodeCertSigningRequest(resp.Elements)
	if err != nil {
		return nil, &NOCSRError{Check: NOCSRElementsUnparseable, Message: "CSRResponse NOCSRElements cannot be decoded: " + err.Error(), Err: err}
	}
	// NocsrValidator.ts:117-122.
	if !bytes.Equal(nonce, ctx.CSRNonce) {
		return nil, &NOCSRError{Check: NOCSRCSRNonceMismatch, Message: "CSRResponse answers another CSRNonce than this one"}
	}
	// NocsrValidator.ts:124-126.
	key, err := publicKeyFromCSR(csr)
	if err != nil {
		return nil, &NOCSRError{Check: NOCSRCSRInvalid, Message: "CSRResponse contains an invalid CSR: " + err.Error(), Err: err}
	}
	return key, nil
}

// decodeCertSigningRequest is TlvCertSigningRequest
// (packages/protocol/src/common/OperationalCredentialsTypes.ts:24-31 at
// effbe2151): [1] certSigningRequest, [2] csrNonce (32 bytes), [3]-[5]
// vendor reserved. The nonce is returned for [ValidateNOCSR] to compare.
func decodeCertSigningRequest(b []byte) (csr, nonce []byte, err error) {
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return nil, nil, err
	}
	err = spec.DecodeFields(n, "CertSigningRequest",
		spec.Bind(1, "certSigningRequest", true, &csr, spec.DecodeBytesIn(0, math.MaxInt)),
		spec.Bind(2, "csrNonce", true, &nonce, spec.DecodeBytesIn(32, 32)))
	if err != nil {
		return nil, nil, err
	}
	return csr, nonce, nil
}

// publicKeyFromCSR is Certificate.getPublicKeyFromCsr
// (packages/protocol/src/certificate/kinds/Certificate.ts:842-903 at
// effbe2151): version 0, an EC P-256 key, ecdsa-with-SHA256, the CSR's own
// signature verified; the key as its 65-byte uncompressed point.
func publicKeyFromCSR(der []byte) ([]byte, error) {
	req, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, fmt.Errorf("CSR: %w", err)
	}
	if req.Version != 0 {
		return nil, fmt.Errorf("attestation: unsupported CSR version %d", req.Version)
	}
	key, ok := req.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("attestation: unsupported public key in CSR")
	}
	if req.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		return nil, errors.New("attestation: unsupported signature algorithm in CSR")
	}
	if err := req.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	return key.Bytes()
}
