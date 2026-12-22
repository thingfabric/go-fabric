// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

// Check names a check of the validation — matter.js DeviceAttestationCheck
// (DeviceAttestationValidator.ts:33-107 at effbe2151). The string values are
// matter.js's.
type Check string

// The checks, DeviceAttestationValidator.ts:33-107 at effbe2151, without
// CdSignerVerificationSkipped (:95-96 at effbe2151), which matter.js keeps
// for compatibility but no longer emits.
const (
	PaaNotTrusted                            Check = "PaaNotTrusted"
	CertificateChainInvalid                  Check = "CertificateChainInvalid"
	CertificateExpired                       Check = "CertificateExpired"
	VendorIDMismatch                         Check = "VendorIdMismatch"
	AttestationSignatureInvalid              Check = "AttestationSignatureInvalid"
	AttestationNonceMismatch                 Check = "AttestationNonceMismatch"
	CertificationDeclarationSignatureInvalid Check = "CertificationDeclarationSignatureInvalid"
	// CertificationDeclarationFieldMismatch: the CD is for another product,
	// Matter Core §6.2.3.1. If the DAC or the PAI says so, [Validate] fails.
	// If it is BasicInformation, where the device describes itself, the result
	// has an error finding and the policy decides; a VendorID or ProductID the
	// device left out counts as another (DeviceAttestationValidator.ts:41-48
	// at effbe2151).
	CertificationDeclarationFieldMismatch Check = "CertificationDeclarationFieldMismatch"
	CertificateRevoked                    Check = "CertificateRevoked"
	FirmwareInfoMismatch                  Check = "FirmwareInfoMismatch"
	CertificationTypeProvisional          Check = "CertificationTypeProvisional"
	CertificationTypeTest                 Check = "CertificationTypeTest"
	CertificateIDNotVerified              Check = "CertificateIdNotVerified"
	CertificateUnparseable                Check = "CertificateUnparseable"
	// DacFormatInvalid: a certificate, but not one a DAC may be by Matter Core
	// §6.2.2.3 (DeviceAttestationValidator.ts:56-61 at effbe2151).
	DacFormatInvalid Check = "DacFormatInvalid"
	// PaiFormatInvalid: a certificate, but not one a PAI may be by Matter Core
	// §6.2.2.4 (DeviceAttestationValidator.ts:63-68 at effbe2151).
	PaiFormatInvalid               Check = "PaiFormatInvalid"
	AttestationElementsUnparseable Check = "AttestationElementsUnparseable"
	// AttestationElementsTooLong: more than respMax bytes, Matter Core
	// §11.18.4.1; they are not decoded (DeviceAttestationValidator.ts:71-77 at
	// effbe2151).
	AttestationElementsTooLong          Check = "AttestationElementsTooLong"
	CertificationDeclarationUnparseable Check = "CertificationDeclarationUnparseable"
	// CertificationDeclarationFormatInvalid: the CD decodes and is not of the
	// form Matter Core §6.3.1 gives it, in its CMS envelope or its
	// format_version. A certification_type out of the reserved ones is
	// reported by it as well, as chip refuses such a CD
	// (DeviceAttestationValidator.ts:80-84 at effbe2151).
	CertificationDeclarationFormatInvalid Check = "CertificationDeclarationFormatInvalid"
	// CdSignerUnknown: none of the signers of cdsigners.go signed the CD — it
	// is not a built-in key, and the trust store has no CSA-issued certificate
	// for it (DeviceAttestationValidator.ts:86-90 at effbe2151).
	CdSignerUnknown Check = "CdSignerUnknown"
	// OfficialCdSignedByTestSigner: the CD claims certification_type official,
	// and anybody could have made it, since the test signer's key is public
	// (DeviceAttestationValidator.ts:92-93 at effbe2151).
	OfficialCdSignedByTestSigner Check = "OfficialCdSignedByTestSigner"
	PaaTrustStoreTimeMismatch    Check = "PaaTrustStoreTimeMismatch"
	DclServiceUnavailable        Check = "DclServiceUnavailable"
	// TrustedAsTestCertificate: the chain ends in a test PAA, or the test
	// signer signed the CD, and the trust store is not one for tests. It is an
	// error finding, so the policy decides
	// (DeviceAttestationValidator.ts:99-103 at effbe2151).
	TrustedAsTestCertificate Check = "TrustedAsTestCertificate"
	// ValidationError is an unexpected error during validation (an
	// unrecoverably corrupt trust-store certificate, say), DAV:105-106.
	ValidationError Check = "ValidationError"
)

// Level is a finding's severity — matter.js AttestationFinding.level
// (DAV:111-112).
type Level string

// The levels.
const (
	LevelError   Level = "error"
	LevelWarning Level = "warning"
	LevelInfo    Level = "info"
)

// Finding is one finding of the validation — matter.js AttestationFinding
// (DAV:110-119).
type Finding struct {
	Level   Level
	Check   Check
	Message string
}

// Error is a hard failure of the validation — matter.js
// DeviceAttestationError (DeviceAttestationValidator.ts:121-136 at
// effbe2151), a CommissioningError there.
type Error struct {
	Check   Check
	Message string
	// Err is the cause, when the failure wraps one (a decoder's error).
	Err error
	// PrecedingFindings are what [Validate] had found, oldest first, when this
	// failure ended it; a policy is shown both — matter.js precedingFindings
	// (DeviceAttestationValidator.ts:123-127 at effbe2151).
	PrecedingFindings []Finding
}

func (e *Error) Error() string { return "attestation: " + string(e.Check) + ": " + e.Message }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// fail is `throw new DeviceAttestationError(check, message)`.
func fail(check Check, message string) error { return &Error{Check: check, Message: message} }
