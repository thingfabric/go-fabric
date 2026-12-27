// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package attestseam carries the one-way seam through which fabrictest makes
// attestation material under an authority of a test's own: secure/attestation
// makes it public for the CSA's test authority and test signer alone.
//
// Form (b) of ADR 0035: package secure/attestation installs the functions from
// its init; package fabrictest calls them.
package attestseam

import (
	"crypto/ecdsa"
	"crypto/x509"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// Chain is a device's certificates and the key of the first.
type Chain struct {
	DACKey   *ecdsa.PrivateKey
	DAC, PAI []byte
}

// The functions, nil until secure/attestation is linked.
var (
	// BuildChain makes a DAC and its PAI under the authority paa, whose key
	// is paaKey, valid from an hour before now.
	BuildChain func(paa *x509.Certificate, paaKey *ecdsa.PrivateKey, vid datatype.VendorID, pid uint16, now time.Time) (Chain, error)
	// BuildDeclaration makes a Certification Declaration of the
	// certification_type for the product, signed by key, which skid names.
	BuildDeclaration func(vid datatype.VendorID, pid uint16, certificationType uint8, key *ecdsa.PrivateKey, skid []byte) ([]byte, error)
)
