// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/secure/attestation"
	"thingfabric.dev/go-fabric/surface"
)

// writeChainFiles writes a fresh test chain for 0xFFF1/0x8002 as DER files.
func writeChainFiles(t *testing.T) (files AttestationFiles, chain *attestation.Chain, cd []byte) {
	t.Helper()
	chain, err := attestation.BuildTestChain(0xFFF1, 0x8002)
	if err != nil {
		t.Fatal(err)
	}
	cd, err = attestation.BuildTestCertificationDeclaration(0xFFF1, 0x8002)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(chain.DACSigner)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	return AttestationFiles{
		DACPath: write("dac.der", chain.DAC), DACKeyPath: write("dac-key.der", key),
		PAIPath: write("pai.der", chain.PAI), CDPath: write("cd.der", cd),
	}, chain, cd
}

// AttestationFromFiles loads the chain and the CD into an
// AttestationMaterial; files that name nothing keep the test chain; a
// chain that does not load is an error, or with BlockCommissioningOnError
// the error to block with. A pointer to a variant is refused.
func TestAttestationFilesLoad(t *testing.T) {
	files, chain, cd := writeChainFiles(t)
	c := Config{Surface: surface.Policies{Version: surface.Matter16}, Attestation: AttestationFromFiles{Files: files}}
	if blocked, err := c.resolveAttestation(); err != nil || blocked != nil {
		t.Fatal(blocked, err)
	}
	a, _ := c.Attestation.(AttestationMaterial)
	if a.Chain == nil || !bytes.Equal(a.Chain.DAC, chain.DAC) || !bytes.Equal(a.Chain.PAI, chain.PAI) ||
		!a.Chain.DACSigner.Public().(*ecdsa.PublicKey).Equal(chain.DACSigner.Public()) || !bytes.Equal(a.CertificationDeclaration, cd) {
		t.Fatal("AttestationFromFiles did not load the chain and the CD")
	}

	c = Config{Surface: surface.Policies{Version: surface.Matter16}, Attestation: AttestationFromFiles{}}
	if blocked, err := c.resolveAttestation(); err != nil || blocked != nil || c.Attestation != nil {
		t.Fatalf("empty files: %v %v, attestation %v — want the test chain", blocked, err, c.Attestation)
	}

	broken := files
	broken.PAIPath = filepath.Join(t.TempDir(), "missing.der")
	c = Config{Surface: surface.Policies{Version: surface.Matter16}, Attestation: AttestationFromFiles{Files: broken}}
	if blocked, err := c.resolveAttestation(); err == nil || blocked != nil || !strings.Contains(err.Error(), "attestation files") {
		t.Fatalf("missing PAI: %v %v, want an error", blocked, err)
	}
	c = Config{Surface: surface.Policies{Version: surface.Matter16}, Attestation: AttestationFromFiles{Files: broken, BlockCommissioningOnError: true}}
	if blocked, err := c.resolveAttestation(); err != nil || blocked == nil || c.Attestation != nil {
		t.Fatalf("missing PAI, blocking: %v %v, want the error to block with and the test chain", blocked, err)
	}

	c = Config{Surface: surface.Policies{Version: surface.Matter16}, Attestation: &AttestationMaterial{Chain: chain}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "is not AttestationFromFiles") {
		t.Fatalf("a pointer variant: %v, want refused", err)
	}
	c = Config{Surface: surface.Policies{Version: surface.Matter16}, Attestation: AttestationProvider(nil)}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "AttestationProvider is nil") {
		t.Fatalf("a nil provider: %v, want refused", err)
	}
}

// A node whose chain does not load under BlockCommissioningOnError builds,
// reports the error and refuses its own window.
func TestAttestationBlocksCommissioning(t *testing.T) {
	files, _, _ := writeChainFiles(t)
	files.CDPath = filepath.Join(t.TempDir(), "missing.der")
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSOff{}
	cfg.Attestation = AttestationFromFiles{Files: files, BlockCommissioningOnError: true}
	n := newMDNSTestNode(t, cfg)
	if n.AttestationError() == nil {
		t.Fatal("AttestationError is nil for a chain that did not load")
	}
	if err := n.Bridge().CommissioningWindow().OpenOwnWindow(context.Background(), 0); !errors.Is(err, ErrCommissioningBlocked) {
		t.Fatalf("own window: %v, want ErrCommissioningBlocked", err)
	}
}

// AttestationFromFiles are judged against the product (matter.js
// DeviceCertification.#validateCertification, DeviceCertification.ts:107-145
// at 2fc8945be): a chain of another product id fails New, or blocks
// commissioning under BlockCommissioningOnError; a config without a
// product (the zero description) does not judge.
func TestAttestationFilesProduct(t *testing.T) {
	files, _, _ := writeChainFiles(t) // VID 0xFFF1, PID 0x8002
	c := Config{Surface: surface.Policies{Version: surface.Matter16}, ProductDescription: ProductDescription{VendorID: 0xFFF1, ProductID: 0x8002}, Attestation: AttestationFromFiles{Files: files}}
	if blocked, err := c.resolveAttestation(); err != nil || blocked != nil || c.Attestation == nil {
		t.Fatalf("matching product: %v %v", blocked, err)
	}
	c = Config{Surface: surface.Policies{Version: surface.Matter16}, ProductDescription: ProductDescription{VendorID: 0xFFF1, ProductID: 0x8003}, Attestation: AttestationFromFiles{Files: files}}
	if _, err := c.resolveAttestation(); !errors.Is(err, attestation.ErrProductMismatch) {
		t.Fatalf("other product id: err = %v, want ErrProductMismatch", err)
	}
	c = Config{Surface: surface.Policies{Version: surface.Matter16}, ProductDescription: ProductDescription{VendorID: 0xFFF1, ProductID: 0x8003}, Attestation: AttestationFromFiles{Files: files, BlockCommissioningOnError: true}}
	if blocked, err := c.resolveAttestation(); err != nil || !errors.Is(blocked, attestation.ErrProductMismatch) || c.Attestation != nil {
		t.Fatalf("other product id, blocking: blocked %v err %v", blocked, err)
	}
}
