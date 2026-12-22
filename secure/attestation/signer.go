// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"errors"
	"fmt"
	"math/big"
)

// ErrSignerNotP256 is returned by [CheckSigner] and [Sign] for a signer
// whose public key is not a P-256 ECDSA key — the only key a Device
// Attestation Certificate carries (Matter §6.2.2).
var ErrSignerNotP256 = errors.New("attestation: the signer's public key is not a P-256 ECDSA key")

// CheckSigner refuses a nil signer — a nil *ecdsa.PrivateKey included,
// whose Public would dereference the nil key — and one whose Public is
// not a P-256 *ecdsa.PublicKey. It reads only the public half: a signer
// whose private key lives outside the process (a key file, an HSM, a
// KMS) passes as an *ecdsa.PrivateKey does.
func CheckSigner(s crypto.Signer) error {
	if k, ok := s.(*ecdsa.PrivateKey); s == nil || (ok && k == nil) {
		return errors.New("attestation: no signer")
	}
	pub, ok := s.Public().(*ecdsa.PublicKey)
	if !ok || pub == nil || pub.Curve != elliptic.P256() {
		return ErrSignerNotP256
	}
	return nil
}

// Sign signs message with ECDSA-P256-SHA256 through s and returns the
// 64-byte r || s form Matter puts on the wire (32 bytes each, big-endian,
// zero-padded) — the AttestationSignature and NOCSRSignature shape
// (Matter §11.18.4.7, §11.18.4.9). The signer is checked first ([CheckSigner]); what it
// returns is parsed as an ASN.1 ECDSA signature with no trailing bytes
// and both components in (0, n), n the order of the P-256 group, so a
// signer outside the process cannot put a malformed signature on the
// wire. Sign never reads a private scalar from s.
func Sign(s crypto.Signer, message []byte) ([]byte, error) {
	if err := CheckSigner(s); err != nil {
		return nil, err
	}
	digest := sha256.Sum256(message)
	der, err := s.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("attestation: sign: %w", err)
	}
	var sig struct{ R, S *big.Int }
	if rest, err := asn1.Unmarshal(der, &sig); err != nil || len(rest) != 0 {
		return nil, errors.New("attestation: sign: not an ASN.1 ECDSA signature")
	}
	if n := elliptic.P256().Params().N; sig.R.Sign() <= 0 || sig.S.Sign() <= 0 || sig.R.Cmp(n) >= 0 || sig.S.Cmp(n) >= 0 {
		return nil, errors.New("attestation: sign: signature component out of range")
	}
	out := make([]byte, 64)
	sig.R.FillBytes(out[:32])
	sig.S.FillBytes(out[32:])
	return out, nil
}
