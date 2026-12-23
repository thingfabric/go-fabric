// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation

import (
	"encoding/binary"
	"errors"

	"thingfabric.dev/go-fabric/datatype"
)

// Sizes of a vendor id verification's inputs (Matter §6.4.10).
const (
	// FabricBindingVersion is the version of [VendorBinding]'s message and of
	// the message signed over it, the only one there is.
	FabricBindingVersion uint8 = 1
	// VendorChallengeSize is the length of the challenge the verifier draws
	// for a SignVIDVerificationRequest.
	VendorChallengeSize = 32

	sessionChallengeSize = 16
	rootPublicKeySize    = 65
)

// ErrVendorBinding is an input of a vendor id verification that does not have
// its length: a root public key or a challenge.
var ErrVendorBinding = errors.New("attestation: vendor id verification input out of form")

// VendorBinding is the vendor a fabric's administrator claims for it.
type VendorBinding struct {
	RootPublicKey []byte // uncompressed P-256 point
	FabricID      datatype.FabricID
	VendorID      datatype.VendorID
}

// Message is the binding as bytes, big endian: version, root public key,
// fabric id, vendor id. A VID Verification Statement is signed over it.
func (b VendorBinding) Message() ([]byte, error) {
	if len(b.RootPublicKey) != rootPublicKeySize {
		return nil, ErrVendorBinding
	}
	out := make([]byte, 0, 1+rootPublicKeySize+8+2)
	out = append(out, FabricBindingVersion)
	out = append(out, b.RootPublicKey...)
	out = binary.BigEndian.AppendUint64(out, uint64(b.FabricID))
	return binary.BigEndian.AppendUint16(out, uint16(b.VendorID)), nil
}

// ToBeSigned is what the fabric's operational key signs to answer a
// SignVIDVerificationRequest, and what the verifier checks: version, the
// verifier's challenge, the attestation challenge of the session the request
// came on, the fabric's index on the node that signs, the binding's
// [VendorBinding.Message], and the fabric's VID Verification Statement when
// it has one.
//
// Mirrors matter.js packages/node/src/behaviors/operational-credentials/VendorIdVerification.ts:77-91
// at effbe2151 (dataToSign); the lengths are checked as connectedhomeip does
// (src/crypto/CHIPCryptoPAL.cpp:975-978 at 043d5633).
func (b VendorBinding) ToBeSigned(clientChallenge, sessionChallenge []byte, fabricIndex datatype.FabricIndex, statement []byte) ([]byte, error) {
	if len(clientChallenge) != VendorChallengeSize || len(sessionChallenge) != sessionChallengeSize {
		return nil, ErrVendorBinding
	}
	binding, err := b.Message()
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+VendorChallengeSize+sessionChallengeSize+1+len(binding)+len(statement))
	out = append(out, FabricBindingVersion)
	out = append(out, clientChallenge...)
	out = append(out, sessionChallenge...)
	out = append(out, byte(fabricIndex))
	out = append(out, binding...)
	return append(out, statement...), nil
}
