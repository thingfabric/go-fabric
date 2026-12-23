// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2022 Project CHIP Authors, Apache-2.0.

package contract

import (
	"context"
	"crypto"
	"errors"

	"thingfabric.dev/go-fabric/datatype"
)

// Parts of this file are ported from connectedhomeip:
//   - src/crypto/OperationalKeystore.h: the method set of [OperationalKeystore].

// OperationalKeystore holds the node's operational key of each fabric — the
// key its NOC certifies, which signs the CASE handshake and the VID
// verification response. The key never leaves it: the node asks it for a
// CSR and for signatures, never for the key. A host that keeps the key in
// a secure element, an HSM or a key service implements it; without one the
// node keeps the key in its store, sealed when the store seals.
//
// The method set and its semantics follow connectedhomeip's
// OperationalKeystore (src/crypto/OperationalKeystore.h at 043d5633): there is
// one pending key at most (OperationalKeystore.h:67); a pending key is usable for signing only
// after Activate (ActivateOpKeypairForFabric, OperationalKeystore.h:62-63), which serves AddNOC and UpdateNOC so the key is
// used for CASE before it is committed to permanent storage (NewOpKeypairForFabric, OperationalKeystore.h:87-88); Commit,
// when CommissioningComplete is received, replaces an earlier committed key
// (OperationalKeystore.h:105-109); RevertPending cannot fail (OperationalKeystore.h:184-186), after it the earlier
// committed key signs again (OperationalKeystore.h:179-180); a signature uses the activated pending
// key first, else the last committed one (OperationalKeystore.h:207-209). matter.js has no such
// seam — its fabric signs with the key pair it holds in its configuration — so
// this one is ahead of it.
//
// The node calls the lifecycle methods (New, Activate, Commit, Remove,
// RevertPending) and HasPending from one goroutine at a time. Has and
// Signer, and the Public and Sign of a [crypto.Signer] from Signer, it
// calls at any time, concurrently with them and with each other: when it
// loads a fabric's CASE identity after a fabric change, from the CASE
// responder and from SignVIDVerificationRequest. An implementation guards
// its state itself.
type OperationalKeystore interface {
	// HasPending reports whether a key from New is pending: neither
	// committed nor reverted, activated or not. ctx is the caller's, with
	// its cancellation, as Has's is.
	HasPending(ctx context.Context) bool
	// Has reports whether a signature for fabric would succeed now: the
	// fabric has a committed key or an activated pending key. A pending
	// key that is not activated does not count.
	Has(ctx context.Context, fabric datatype.FabricIndex) bool
	// New draws a fresh key pair pending for fabric and returns a PKCS#10
	// certification request over it (DER, signed ECDSA-SHA256 by the new
	// key, subject O=CSR — what the node's CSRResponse carries). fabric is
	// the fabric an UpdateNOC replaces the key of, or [datatype.NoFabric]
	// for the fabric an AddNOC installs, whose index is not known before
	// it; Activate binds such a key. A pending key of the same fabric is
	// replaced; one of another fabric refuses the call with
	// [ErrKeystoreFabric]. The new key does not sign until Activate.
	New(ctx context.Context, fabric datatype.FabricIndex) (csr []byte, err error)
	// Activate makes the pending key the one that signs for fabric, before
	// it is committed: nocPublicKey (the NOC's public key, the 65-byte
	// uncompressed P-256 point) must be the pending key's
	// ([ErrKeystorePublicKey]), and the pending key must be fabric's or
	// one New drew for [datatype.NoFabric] ([ErrKeystoreFabric]). No pending
	// key is [ErrKeystoreFabric].
	Activate(ctx context.Context, fabric datatype.FabricIndex, nocPublicKey []byte) error
	// Commit makes fabric's activated pending key its committed key,
	// replacing an earlier one, and ends the pending state. A pending key
	// that is not activated is [ErrKeystoreState]; no pending key for
	// fabric is [ErrKeystoreFabric]. A failed Commit leaves the key
	// pending.
	Commit(ctx context.Context, fabric datatype.FabricIndex) error
	// Remove removes fabric's keys: its pending key, if any, and its
	// committed key, if any — the fabric's removal and the rollback of an
	// AddNOC. A fabric without either is [ErrKeystoreFabric].
	Remove(ctx context.Context, fabric datatype.FabricIndex) error
	// RevertPending discards the pending key, activated or not, so the
	// committed key of its fabric, if any, signs again — the end of a
	// fail-safe before CommissioningComplete. It cannot fail: without a
	// pending key it does nothing.
	RevertPending(ctx context.Context)
	// Signer returns the signer of fabric: a [crypto.Signer] whose Sign
	// signs with fabric's activated pending key, else its committed key,
	// as it stands at that call, and whose Public is that key's public
	// key (nil when the fabric has none). Sign takes the SHA-256 digest
	// (opts [crypto.SHA256]) and returns the ASN.1 ECDSA signature, as an
	// *ecdsa.PrivateKey does; without a key it fails with
	// [ErrKeystoreFabric].
	Signer(fabric datatype.FabricIndex) crypto.Signer
}

// The errors of an [OperationalKeystore], matched with errors.Is; they
// name connectedhomeip's CHIP_ERROR_INVALID_FABRIC_INDEX,
// CHIP_ERROR_INCORRECT_STATE and CHIP_ERROR_INVALID_PUBLIC_KEY
// (OperationalKeystore.h:75-76, OperationalKeystore.h:114-115, OperationalKeystore.h:97-98 at 043d5633).
var (
	// ErrKeystoreFabric is a fabric the keystore holds no fitting key for.
	ErrKeystoreFabric = errors.New("contract: operational keystore: no key for this fabric")
	// ErrKeystoreState is a call the keystore's state does not admit,
	// such as Commit before Activate.
	ErrKeystoreState = errors.New("contract: operational keystore: incorrect state")
	// ErrKeystorePublicKey is an Activate whose NOC public key is not the
	// pending key's.
	ErrKeystorePublicKey = errors.New("contract: operational keystore: public key does not match the pending key")
)
