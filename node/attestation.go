// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/secure/attestation"
)

// AttestationFiles names a vendor attestation chain on disk
// ([attestation.ChainFiles]): the Device Attestation Certificate, its
// private key, the Product Attestation Intermediate and the Certification
// Declaration. Each file may be PEM or DER, the key PKCS#8 or SEC1.
type AttestationFiles = attestation.ChainFiles

// resolveAttestation loads an [AttestationFromFiles]
// (attestation.LoadChainFiles) and puts the [AttestationMaterial] it holds
// in its place; files that name nothing, or a load blocked by
// BlockCommissioningOnError, leave the CSA test chain (nil). A chain that does not load fails New — a node told
// to serve a vendor identity must not pair as the test vendor — unless
// BlockCommissioningOnError is set: then the test chain stays, which no
// commissioner reaches, and blocked is the load error New blocks
// commissioning with.
func (c *Config) resolveAttestation() (blocked, err error) {
	a, ok := c.Attestation.(AttestationFromFiles)
	if !ok {
		return nil, nil
	}
	c.Attestation = nil
	chain, cd, err := attestation.LoadChainFiles(a.Files)
	switch {
	case errors.Is(err, attestation.ErrNoChainConfigured):
		return nil, nil
	case err != nil && a.BlockCommissioningOnError:
		return fmt.Errorf("node: attestation files: %w", err), nil
	case err != nil:
		return nil, fmt.Errorf("node: attestation files: %w", err)
	}
	// The chain must be the product's — matter.js validates the
	// certification against the product description after the servable
	// check (DeviceCertification.ts:75-78 at effbe2151).
	if pd := c.ProductDescription; (pd.VendorID != 0 || pd.ProductID != 0) && validateProduct(chain, pd) != nil {
		err := productMismatch{validateProduct(chain, pd)}
		if a.BlockCommissioningOnError {
			return fmt.Errorf("node: attestation files: %w", err), nil
		}
		return nil, fmt.Errorf("node: attestation files: %w", err)
	}
	c.Attestation = AttestationMaterial{Chain: chain, CertificationDeclaration: cd}
	return nil, nil
}

// AttestationError is the load error of [AttestationFromFiles] under its
// BlockCommissioningOnError: the node runs on the test chain
// and refuses every commissioning until the files are fixed and a new
// node is built. nil when the files loaded, named nothing, or are unset.
func (n *Node) AttestationError() error { return n.attestationErr }

// validateProduct is [attestation.ValidateProduct] for the node's product.
func validateProduct(chain *attestation.Chain, pd ProductDescription) error {
	return attestation.ValidateProduct(chain, pd.VendorID, pd.ProductID)
}
