// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation

import (
	"thingfabric.dev/go-fabric/internal/attestcert"
)

// The parse by role that the parity and unit tests of this package name: the
// one implementation is internal/attestcert, which controller/dcl reads a CRL
// signer with too.
type (
	attCert           = attestcert.Cert
	certKind          = attestcert.Kind
	certEncoding      = attestcert.Encoding
	extensionEncoding = attestcert.ExtensionEncoding
)

const (
	kindPAA      = attestcert.KindPAA
	kindPAI      = attestcert.KindPAI
	kindDAC      = attestcert.KindDAC
	kindCDSigner = attestcert.KindCDSigner

	extBasicConstraints = attestcert.ExtBasicConstraints
	extKeyUsage         = attestcert.ExtKeyUsage
	extSubjectKeyID     = attestcert.ExtSubjectKeyID
	extAuthorityKeyID   = attestcert.ExtAuthorityKeyID

	attestationDERMaxNodes = attestcert.DERMaxNodes
)

var (
	parseAttCert   = attestcert.Parse
	readEncoding   = attestcert.ReadEncoding
	isProfileError = attestcert.IsProfileError
	decodeDER      = attestcert.DecodeDER
	nonWellDefined = attestcert.NonWellDefined
)
