// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"crypto"
	"crypto/ecdsa"
	"errors"
	"io"
	"testing"
)

// publicLessSigner is a host keystore's signer without a public key.
type publicLessSigner struct{ public crypto.PublicKey }

func (s publicLessSigner) Public() crypto.PublicKey { return s.public }

func (publicLessSigner) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) {
	return nil, errors.New("node: test signer does not sign")
}

// TestSignerMatchesNOCFailsClosedOnANilSigner is review W2 H2: a host
// keystore whose Signer is nil, or whose signer has no public key, loads
// no CASE identity — an error, not a panic.
func TestSignerMatchesNOCFailsClosedOnANilSigner(t *testing.T) {
	t.Parallel()
	for name, signer := range map[string]crypto.Signer{
		"nil signer":          nil,
		"typed nil signer":    (*ecdsa.PrivateKey)(nil),
		"nil public key":      publicLessSigner{},
		"typed nil public":    publicLessSigner{public: (*ecdsa.PublicKey)(nil)},
		"not an ECDSA public": publicLessSigner{public: "key"},
	} {
		if err := signerMatchesNOC(signer, []byte{0x15, 0x18}); !errors.Is(err, errSignerNotNOCKey) {
			t.Errorf("%s: signerMatchesNOC = %v, want errSignerNotNOCKey", name, err)
		}
	}
}
