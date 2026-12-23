// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sigma

import (
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
)

// Sizes per Matter Core Spec §4.14.2.
const (
	// RandomSize is the length of the per-message random nonces (32B).
	RandomSize = 32
	// EphPubKeySize is the uncompressed P-256 public key length.
	EphPubKeySize = 65
	// SessionKeySize is the per-direction AES-CCM key length.
	SessionKeySize = 16
	// AttestationChallengeSize is the attestation-binding key length.
	AttestationChallengeSize = 16
	// FinalKeyMaterialSize bundles I2RKey || R2IKey || AttestationChallenge.
	FinalKeyMaterialSize = 3 * SessionKeySize
	// HKDFInfoSigma2 is the info string for the Sigma2 encryption key.
	HKDFInfoSigma2 = "Sigma2"
	// HKDFInfoSigma3 is the info string for the Sigma3 encryption key.
	HKDFInfoSigma3 = "Sigma3"
	// HKDFInfoSessionKeys is the info string for the final session keys.
	HKDFInfoSessionKeys = "SessionKeys"

	// Resumption KDF info strings per Matter §4.13.2.4 /
	// matter.js packages/protocol/src/session/case/CaseMessages.ts.

	// HKDFInfoSigma1Resume is the KDFSR1 info string used to derive the
	// peer-resume key for verifying initiatorResumeMIC in Sigma1.
	HKDFInfoSigma1Resume = "Sigma1_Resume"
	// HKDFInfoSigma2Resume is the KDFSR2 info string used to derive the
	// resume key for generating Sigma2ResumeMIC.
	HKDFInfoSigma2Resume = "Sigma2_Resume"
	// HKDFInfoSessionResumptionKeys is the info string used to derive
	// I2R/R2I/AttestationChallenge after a Sigma2_Resume (replaces
	// HKDFInfoSessionKeys for the resumption path).
	// matter.js packages/protocol/src/session/NodeSession.ts:SESSION_RESUMPTION_KEYS_INFO.
	HKDFInfoSessionResumptionKeys = "SessionResumptionKeys"

	// Resume AES-CCM nonces per Matter §4.14.2.3 /
	// matter.js CaseMessages.ts RESUME1_MIC_NONCE / RESUME2_MIC_NONCE.
	nonceResume1MIC = "NCASE_SigmaS1"
	nonceResume2MIC = "NCASE_SigmaS2"

	// ResumptionIDSize is the canonical 16-byte length of a resumption id.
	ResumptionIDSize = 16

	// transcriptSignatureSize is the raw r || s form of the ECDSA P-256
	// transcript signature a TBE2 or TBE3 carries ([unpackECDSASig]).
	transcriptSignatureSize = 64
)

// Errors.
var (
	// ErrInvalidPoint surfaces for malformed peer ephemeral public
	// keys (wrong length, off-curve, identity element).
	ErrInvalidPoint = errors.New("sigma: invalid ephemeral public key")
	// ErrSignatureInvalid is returned when the peer's NOC signature
	// over the transcript does not validate. This is the canonical
	// "wrong identity" / "tampered transcript" signal.
	ErrSignatureInvalid = errors.New("sigma: signature verification failed")
	// ErrUnauthenticated wraps an AES-CCM tag-verification failure on
	// encrypted2 or encrypted3. Indicates either a wrong key (peer
	// outside the fabric) or tampering.
	ErrUnauthenticated = errors.New("sigma: encrypted payload authentication failed")
	// ErrSessionState surfaces when methods are invoked out of order.
	ErrSessionState = errors.New("sigma: invalid session state")
	// ErrNoSharedTrustRoots is returned when a Sigma1's DestinationID
	// addresses no fabric this node holds. The transport answers it with
	// StatusReport(SecureChannel, NoSharedTrustRoots) before any key
	// material is generated — mirrors matter.js CaseServer.ts:90-92 and
	// :249 (FabricNotFoundError thrown ahead of createKeyPair).
	ErrNoSharedTrustRoots = errors.New("sigma: no shared trust roots for the addressed fabric")
	// ErrSigma3Retransmitted is [Responder.ProcessSigma3]'s answer to the
	// bytes of the Sigma3 that finished the handshake, received again: the
	// responder accepts them and changes nothing, and the step establishes
	// no session — the call that finished the handshake returned it. A
	// caller only acknowledges the message (MRP) and installs nothing; it
	// sends no reply — the first Sigma3 was answered with
	// StatusReport(Success), and that is not sent again.
	ErrSigma3Retransmitted = errors.New("sigma: the accepted retransmission of the Sigma3 that finished the handshake")
)

// SessionKeys is the final key material both sides derive after
// successful Sigma3.
type SessionKeys struct {
	// I2RKey encrypts traffic flowing initiator → responder.
	I2RKey [SessionKeySize]byte
	// R2IKey encrypts traffic flowing responder → initiator.
	R2IKey [SessionKeySize]byte
	// AttestationChallenge binds attestation requests to this session
	// (Matter §11.18.4.7).
	AttestationChallenge [AttestationChallengeSize]byte
}

// Identity bundles a node's operational certificate plus its private
// key. The NOC is the X.509-style certificate signed by a CA on the
// fabric; for the Sigma protocol layer we work with raw byte slices —
// validation happens against the [Fabric] root key on the peer side.
type Identity struct {
	// NOC is the node operational certificate (raw TLV per Matter
	// §11.18.4 in production; opaque bytes here).
	NOC []byte
	// ICAC is the optional Intermediate CA certificate. Empty means
	// the NOC is signed directly by the fabric root.
	ICAC []byte
	// Signer signs the Sigma2 / Sigma3 transcript with the operational
	// key matching the NOC public key: a crypto.Signer whose Public is a
	// P-256 *ecdsa.PublicKey. An *ecdsa.PrivateKey is one; a signer whose
	// private key lives outside the process (a key file, an HSM, a KMS)
	// is another. The handshake never reads a private scalar from it: it
	// calls Sign and checks what comes back.
	Signer crypto.Signer
	// NodeID is the 64-bit operational node identifier.
	NodeID datatype.NodeID
	// FabricID is the 64-bit fabric identifier.
	FabricID datatype.FabricID
	// CompressedFabricID is the 8-byte derived fabric identifier
	// (see fabric.New).
	CompressedFabricID [8]byte
	// IPK is the 16-byte Operational Identity Protection Key for this
	// fabric: [DeriveOperationalIPK] applied to the raw value the
	// commissioner supplied in AddNOC.IPKValue, never that value
	// itself. Per
	// Matter Core §4.14.2.6 the IPK is the leading prefix of every
	// CASE Sigma HKDF salt — without it the responder derives a
	// different `S2K` than the initiator and Apple Home rejects
	// Sigma2 with SecureChannel/INVALID_PARAMETER.
	IPK [16]byte
	// FabricIndex is the local 1..254 fabric table slot. Optional from
	// the sigma layer's point of view (signatures don't carry it), but
	// the node sets it so [Responder.SessionIdentity] can
	// report which fabric the multi-fabric resolver landed on without
	// a second FabricID-to-index lookup.
	FabricIndex datatype.FabricIndex
}

// PeerIdentity is what a [PeerVerifier] reads out of a peer's NOC once
// the certificate chain verified: the operational public key the
// transcript signature is checked against, and the subject the session
// is opened for.
type PeerIdentity struct {
	// PublicKey is the operational public key embedded in the NOC.
	PublicKey *ecdsa.PublicKey
	// NodeID is the subject's matter-node-id. It is the session's
	// subject and feeds the AES-CCM nonce of the peer's packets
	// (Matter §4.8.1.1: nonce = securityFlags || counter || sourceNodeID).
	NodeID datatype.NodeID
	// FabricID is the subject's matter-fabric-id (Matter §6.5.6.1). The
	// chain walk proves only that the NOC links to the fabric root, so the
	// handshake compares it with its own fabric separately.
	FabricID datatype.FabricID
	// CATs are the subject's CASE Authenticated Tags, nil when the NOC
	// carries none. They feed the ACL gate's per-subject match (Matter
	// §9.10.5.7).
	CATs []uint32
}

// PeerVerifier is the trust-anchor side of a handshake: it verifies the
// peer's NOC (and ICAC) back to the local fabric root and returns the
// [PeerIdentity] read from the same decoded NOC.
//
// The identity comes out in one piece, from one decode: a NOC whose
// subject cannot be read in full — node id, fabric id or CATs — is an
// error of Verify, never a partial identity. matter.js reads the public
// key, fabric id, node id and CATs from one Noc.fromTlv decode, so it has
// no path that proceeds without the CATs when that decode fails
// (packages/protocol/src/session/case/CaseServer.ts:308-311).
// A wrapper around a PeerVerifier — logging, metrics, a cache — keeps the
// whole identity by delegating the one method.
//
// The Sigma layer treats certificate parsing as opaque so a TLV-aware
// verifier (mattercert.Verifier) plugs in without changing this package.
type PeerVerifier interface {
	// Verify validates noc + icac and returns the peer identity. An
	// error becomes [ErrSignatureInvalid] at the Sigma layer, which keeps
	// it wrapped for diagnostics.
	Verify(noc, icac []byte) (PeerIdentity, error)
}

// IdentityResolver picks the per-fabric operational identity that a
// Sigma1 datagram is addressed to. Apple Home's Multi-Admin pairing
// installs two fabrics in quick succession (primary Hub then iCloud
// system commissioner); after pair the iPhone reconnects under
// fabric #1 while the iCloud Hub uses fabric #2, both targeting the
// same bridge over the same UDP listener. Sigma1 carries a
// `DestinationID = HMAC-SHA256(opIPK, random || rootPubKey ||
// fabricID || nodeID)` (Matter Core §4.14.2.4) that uniquely
// identifies which fabric the initiator means to address. A
// single-identity Responder that signs Sigma2 with whichever fabric
// happened to be installed last produces a NOC the commissioner
// cannot verify — Apple responds with StatusReport(SecureChannel,
// INVALID_PARAMETER) and the post-pair ongoing CASE never lands,
// surfacing as an unsupported-device error in Home.
//
// Implementations iterate every installed fabric, compute the
// candidate destinationID, and return the matching (Identity,
// PeerVerifier) tuple. Returning (_, _, false) makes the responder
// refuse the Sigma1 ([ErrNoSharedTrustRoots]); it never answers a resolver's
// miss with its own identity, which serves a responder without a resolver.
// Mirrors matter.js packages/protocol/src/fabric/FabricManager.ts:
// `findFabricFromDestinationId`.
type IdentityResolver interface {
	ResolveSigma1Destination(destinationID [32]byte, initiatorRandom [RandomSize]byte) (*Identity, PeerVerifier, bool)
	// CommitResolution says that the Sigma1 the last resolution served was
	// accepted: from here on the handshake answers under that resolution. A
	// resolution for a Sigma1 the responder then refuses — a bad ephemeral
	// key, no session id — is never committed (review II, decision 244). It
	// runs under the responder's lock and must not call back into it. A
	// resolver that keeps nothing between the two does nothing here.
	CommitResolution()
}

// FabricIndexResolver is the optional companion to [IdentityResolver]
// used on the Sigma2_Resume path. A resuming Sigma1 carries no
// DestinationID worth trusting for identity selection — the fabric is
// authoritative from the stored [ResumptionRecord] instead (matter.js
// CaseServer.ts:162 destructures `fabric` from the record). Resolvers
// that manage multiple fabric identities should implement this so the
// resumed session is registered under the record's fabric; without it
// (no resolver, or one that only implements [IdentityResolver]) the
// responder resumes under its baseline identity only a record of the
// baseline's own fabric — a record whose FabricIndex is set resumes only
// under a baseline whose [Identity.FabricIndex] is the same — an
// unstamped baseline (0) included; only an unstamped record (0) is not
// compared — and otherwise falls through to Full Sigma. Returning
// (_, _, false) means the record's fabric no longer has an installed
// identity — the responder then falls through to Full Sigma.
type FabricIndexResolver interface {
	ResolveFabricIndex(fabricIndex datatype.FabricIndex) (*Identity, PeerVerifier, bool)
}

// --- Sigma1 ---

// Sigma1 is the first message: plaintext on the wire.
type Sigma1 struct {
	InitiatorRandom    [RandomSize]byte
	InitiatorSessionID datatype.SessionID
	DestinationID      [32]byte // HMAC-SHA256 truncated/full over fabric+nodeID
	InitiatorEphPubKey []byte   // 65-byte uncompressed P-256
	// ResumptionID is the optional 16-byte resumption id from a prior CASE
	// session (Matter §4.14.2.3 tag 6). Nil if not present.
	ResumptionID []byte
	// InitiatorResumeMIC is the optional 16-byte AES-CCM tag proving the
	// initiator holds the prior shared secret (Matter §4.14.2.3 tag 7).
	// Nil if not present.
	InitiatorResumeMIC []byte
	// InitiatorSessionParams carries the initiator's MRP tuning hints
	// (Matter §4.14.2.3 tag 5). Nil when the initiator omitted the
	// struct. The responder sizes its retransmission backoff to the
	// initiator's advertised idle/active intervals — matter.js
	// MRP.ts:162-190 (at effbe2151) retransmissionIntervalOf reads them from the
	// session's parameters.
	InitiatorSessionParams *sessionparams.Parameters
}

// Marshal serialises Sigma1 as a Matter TLV anonymous structure per
// Matter Core Specification §4.14.2.3:
//
//	[0] anonymous structure {
//	    [1] octets-32  initiator random
//	    [2] uint16     initiator session id
//	    [3] octets-32  destination id (HMAC-SHA256)
//	    [4] octets-65  initiator ephemeral pub key (P-256 uncompressed)
//	    [5] struct?    initiator session params (omitted)
//	    [6] octets-16? resumption id (omitted)
//	    [7] octets-16? initiator resume mic (omitted)
//	}
//
// Apple Home, Google Home, and chip-tool all send the TLV form; the
// previous deterministic raw-concat format made the responder reject
// every real-world Sigma1 with `bad sigma1 length=174`.
func (s Sigma1) Marshal() []byte {
	return encodeStruct(func(e *tlv.Encoder) {
		e.PutOctets(tlv.ContextTag(1), s.InitiatorRandom[:])
		e.PutUint(tlv.ContextTag(2), uint64(s.InitiatorSessionID))
		e.PutOctets(tlv.ContextTag(3), s.DestinationID[:])
		e.PutOctets(tlv.ContextTag(4), s.InitiatorEphPubKey)
		if s.InitiatorSessionParams != nil {
			s.InitiatorSessionParams.Encode(e, tlv.ContextTag(5))
		}
		// Each of the two resumption members is written when it is set: a test
		// builds a Sigma1 with one of them that way, which the decoder refuses.
		if len(s.ResumptionID) > 0 {
			e.PutOctets(tlv.ContextTag(6), s.ResumptionID)
		}
		if len(s.InitiatorResumeMIC) > 0 {
			e.PutOctets(tlv.ContextTag(7), s.InitiatorResumeMIC)
		}
	})
}

// UnmarshalSigma1 decodes a Sigma1. A refusal is [ErrSessionState], which the
// responder answers with InvalidParam
// (packages/protocol/src/session/case/CaseServer.ts:90-97 at effbe2151).
//
// The random, the session id, the destination id and the ephemeral key are
// mandatory, as in matter.js
// (packages/protocol/src/session/case/CaseMessages.ts:29-33). The resumption id
// and its MIC come both or not at all: one alone is refused, as connectedhomeip
// refuses it (src/protocols/secure_channel/CASESession.cpp:2571-2582 at
// 043d5633), and does not turn a resumption into a full handshake.
func UnmarshalSigma1(b []byte) (Sigma1, error) {
	var s Sigma1
	if err := decodeStruct(b,
		octets32(1, "initiatorRandom", &s.InitiatorRandom),
		sessionID(2, "initiatorSessionId", &s.InitiatorSessionID),
		octets32(3, "destinationId", &s.DestinationID),
		octetsN(4, "initiatorEphPubKey", EphPubKeySize, &s.InitiatorEphPubKey),
		sessionParams(5, &s.InitiatorSessionParams),
		opt(octetsN(6, "resumptionId", ResumptionIDSize, &s.ResumptionID)),
		opt(octetsN(7, "initiatorResumeMic", aesccm.TagSize, &s.InitiatorResumeMIC)),
	); err != nil {
		return s, fmt.Errorf("%w: sigma1: %w", ErrSessionState, err)
	}
	if (s.ResumptionID == nil) != (s.InitiatorResumeMIC == nil) {
		return s, fmt.Errorf("%w: sigma1: a resumptionId (%d bytes) and an initiatorResumeMic (%d bytes) come together or not at all",
			ErrSessionState, len(s.ResumptionID), len(s.InitiatorResumeMIC))
	}
	return s, nil
}

// --- Sigma2 ---

// Sigma2 is the second message. ResponderRandom + ResponderSessionId
// + ResponderEphPubKey ride in the clear; the rest is wrapped in
// Encrypted2 (AES-CCM under S2K).
type Sigma2 struct {
	ResponderRandom    [RandomSize]byte
	ResponderSessionID datatype.SessionID
	ResponderEphPubKey []byte // 65-byte uncompressed P-256
	Encrypted2         []byte // AES-CCM ciphertext + 16-byte tag
	// SessionParams, when non-nil and non-empty, emits Sigma2's
	// optional context-tag-5 responderSessionParams sub-struct. The
	// initiator learns the bridge's preferred MRP intervals and tunes
	// its post-CASE retransmit budget; without the hint a commissioner
	// defaults to spec values (500/300/4000 ms) which can be wrong for
	// a bridge that wants longer idle intervals to coalesce upstream
	// poll bursts.
	SessionParams *sessionparams.Parameters
}

// Marshal serialises Sigma2 as a Matter TLV anonymous structure per
// Matter Core Spec §4.14.2.3:
//
//	[0] anonymous structure {
//	    [1] octets-32  responder random
//	    [2] uint16     responder session id
//	    [3] octets-65  responder ephemeral pub key
//	    [4] octets     encrypted2 (AES-CCM ciphertext || 16-byte tag)
//	    [5] struct?    responder session params (OPTIONAL)
//	}
//
// Sigma2 includes `responderSessionParams` whenever the responder wants
// the initiator to tune its MRP retransmit budget. Mirrors matter.js
// CaseServer.ts:275-281 at effbe2151 (`sendSigma2({ ...,
// responderSessionParams: this.#sessions.sessionParameters })`) and chip
// CASESession.cpp:1339-1341, :1383-1384 at 043d5633
// (kResponderSessionParams = 5). The empty
// case (SessionParams==nil OR SessionParams.IsEmpty()) still omits
// the tag entirely so the wire is byte-identical to the pre-fix
// shape — only callers that supply non-empty hints emit the new field.
func (s Sigma2) Marshal() []byte {
	return encodeStruct(func(e *tlv.Encoder) {
		e.PutOctets(tlv.ContextTag(1), s.ResponderRandom[:])
		e.PutUint16(tlv.ContextTag(2), uint16(s.ResponderSessionID))
		e.PutOctets(tlv.ContextTag(3), s.ResponderEphPubKey)
		e.PutOctets(tlv.ContextTag(4), s.Encrypted2)
		if s.SessionParams != nil && !s.SessionParams.IsEmpty() {
			s.SessionParams.Encode(e, tlv.ContextTag(5))
		}
	})
}

// TBE2Plaintext is the cleartext form of the Sigma2 encrypted payload.
type TBE2Plaintext struct {
	ResponderNOC  []byte
	ResponderICAC []byte
	Signature     []byte // ECDSA-P256-SHA256 over (initiatorEphPubKey || responderEphPubKey)
	ResumptionID  []byte
}

// marshalTBE2 produces the cleartext bytes the AES-CCM-Sigma2 layer
// encrypts. Format mirrors matter.js TlvEncryptedDataSigma2 (Matter
// §4.14.2.3): anonymous TLV structure with the responder NOC, optional
// ICAC, the operational signature, and a 16-byte resumption id.
func marshalTBE2(p TBE2Plaintext) []byte {
	return encodeStruct(func(e *tlv.Encoder) {
		e.PutOctets(tlv.ContextTag(1), p.ResponderNOC)
		if len(p.ResponderICAC) > 0 {
			e.PutOctets(tlv.ContextTag(2), p.ResponderICAC)
		}
		e.PutOctets(tlv.ContextTag(3), p.Signature)
		e.PutOctets(tlv.ContextTag(4), p.ResumptionID)
	})
}

// unmarshalTBE2 is the inverse of [marshalTBE2]. What it refuses it refuses
// before the initiator keeps a resumption id its store would refuse later
// (R2-P6-wire-0102). The members are matter.js's
// (packages/protocol/src/session/case/CaseMessages.ts:78-83 at effbe2151),
// decoded with validation (packages/protocol/src/session/case/CaseClient.ts:273).
func unmarshalTBE2(b []byte) (TBE2Plaintext, error) {
	var p TBE2Plaintext
	if err := decodeStruct(b,
		octets(1, "responderNoc", &p.ResponderNOC),
		opt(octets(2, "responderIcac", &p.ResponderICAC)),
		octetsN(3, "signature", transcriptSignatureSize, &p.Signature),
		octetsN(4, "resumptionId", ResumptionIDSize, &p.ResumptionID),
	); err != nil {
		return p, fmt.Errorf("sigma: tbe2: %w", err)
	}
	return p, nil
}

// --- Sigma3 ---

// Sigma3 is the third message: a single AES-CCM-wrapped TBE3 payload
// wrapped as a Matter TLV anonymous structure per Matter §4.14.2.3:
//
//	[0] anonymous structure {
//	    [1] octets  encrypted3 (AES-CCM ciphertext || 16-byte tag)
//	}
type Sigma3 struct {
	Encrypted3 []byte
}

// Marshal returns Sigma3 wire bytes (TLV-encoded).
func (s Sigma3) Marshal() []byte {
	return encodeStruct(func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(1), s.Encrypted3) })
}

// UnmarshalSigma3 decodes a Sigma3; a refusal is [ErrSessionState]. One whose
// payload is empty is refused as one without it.
func UnmarshalSigma3(b []byte) (Sigma3, error) {
	var s Sigma3
	err := decodeStruct(b, octets(1, "encrypted3", &s.Encrypted3))
	if err == nil && len(s.Encrypted3) == 0 {
		err = errors.New("encrypted3 is empty")
	}
	if err != nil {
		return s, fmt.Errorf("%w: sigma3: %w", ErrSessionState, err)
	}
	return s, nil
}

// TBE3Plaintext is the cleartext form of the Sigma3 encrypted payload.
type TBE3Plaintext struct {
	InitiatorNOC  []byte
	InitiatorICAC []byte
	Signature     []byte // ECDSA-P256-SHA256 over (initiatorEphPubKey || responderEphPubKey)
}

// marshalTBE3 produces the cleartext bytes the AES-CCM-Sigma3 layer
// encrypts. Format mirrors matter.js TlvEncryptedDataSigma3 (Matter
// §4.14.2.3): anonymous TLV with the initiator NOC, optional ICAC,
// and the operational signature.
func marshalTBE3(p TBE3Plaintext) []byte {
	return encodeStruct(func(e *tlv.Encoder) {
		e.PutOctets(tlv.ContextTag(1), p.InitiatorNOC)
		if len(p.InitiatorICAC) > 0 {
			e.PutOctets(tlv.ContextTag(2), p.InitiatorICAC)
		}
		e.PutOctets(tlv.ContextTag(3), p.Signature)
	})
}

// unmarshalTBE3 is the inverse of [marshalTBE3] (R2-P6-wire-0102). The members
// are matter.js's (packages/protocol/src/session/case/CaseMessages.ts:87-91 at
// effbe2151), decoded with validation
// (packages/protocol/src/session/case/CaseServer.ts:298).
func unmarshalTBE3(b []byte) (TBE3Plaintext, error) {
	var p TBE3Plaintext
	if err := decodeStruct(b,
		octets(1, "initiatorNoc", &p.InitiatorNOC),
		opt(octets(2, "initiatorIcac", &p.InitiatorICAC)),
		octetsN(3, "signature", transcriptSignatureSize, &p.Signature),
	); err != nil {
		return p, fmt.Errorf("sigma: tbe3: %w", err)
	}
	return p, nil
}

// --- Sigma2Resume ---

// Sigma2Resume is the server's one-round-trip response when Sigma1
// carries a valid resumptionId + initiatorResumeMic pair. Sending this
// message establishes the session immediately — no Sigma3 is expected.
//
// Mirrors matter.js packages/protocol/src/session/case/CaseMessages.ts
// ::TlvCaseSigma2Resume (Matter §4.14.2.3).
type Sigma2Resume struct {
	// ResumptionID is the bridge's fresh 16-byte resumption id for the
	// next resumption. Replaces the prior id stored in the peer's record.
	ResumptionID []byte
	// Sigma2ResumeMIC is the 16-byte AES-CCM tag proving the bridge
	// holds the same shared secret as the initiator (KDFSR2 path).
	Sigma2ResumeMIC []byte
	// ResponderSessionID is the bridge's newly-allocated session id.
	ResponderSessionID datatype.SessionID
	// SessionParams, when non-nil and non-empty, emits the optional
	// context-tag-4 responderSessionParams sub-struct so a resuming
	// peer learns the bridge's preferred MRP intervals.
	//
	// Mirrors matter.js packages/protocol/src/session/case/CaseServer.ts:205-211
	// at effbe2151 (`sendSigma2Resume({ ..., responderSessionParams })`) and
	// chip CASESession.cpp:1171-1173, :1201-1202 at 043d5633
	// (`outSigma2ResData.responderSessionParams`, tag 4 =
	// kResponderSessionParams).
	SessionParams *sessionparams.Parameters
}

// MarshalSigma2Resume encodes the Sigma2Resume reply as a Matter TLV
// anonymous structure per Matter §4.14.2.3:
//
//	[0] anonymous structure {
//	    [1] octets-16  resumptionId
//	    [2] octets-16  sigma2ResumeMic
//	    [3] uint16     responderSessionId
//	    [4] struct?    responderSessionParams (OPTIONAL, emitted when non-nil)
//	}
//
// Sigma2Resume includes `responderSessionParams` (tag 4) whenever the
// responder wants the resuming peer to tune its MRP retransmit budget.
// Mirrors matter.js packages/protocol/src/session/case/CaseServer.ts:205-211
// at effbe2151 (`sendSigma2Resume({ ..., responderSessionParams })`) and
// chip CASESession.cpp:1171-1173, :1201-1202 at 043d5633. The empty case
// (SessionParams==nil OR SessionParams.IsEmpty()) still omits the tag
// entirely so the wire is byte-identical to the pre-fix shape.
func MarshalSigma2Resume(s Sigma2Resume) []byte {
	return encodeStruct(func(e *tlv.Encoder) {
		e.PutOctets(tlv.ContextTag(1), s.ResumptionID)
		e.PutOctets(tlv.ContextTag(2), s.Sigma2ResumeMIC)
		e.PutUint16(tlv.ContextTag(3), uint16(s.ResponderSessionID))
		if s.SessionParams != nil && !s.SessionParams.IsEmpty() {
			s.SessionParams.Encode(e, tlv.ContextTag(4))
		}
	})
}

// --- Helpers ---

// ComputeDestinationID derives the 32-byte Sigma1.DestinationID a
// commissioner stamps into Sigma1 when addressing a specific operational
// fabric on a multi-fabric node. Matter Core §4.14.2.4:
//
//	destinationMessage = random || rootPublicKey || fabricID || nodeID
//	                       (8-byte LE)   (8-byte LE)
//	destinationID      = HMAC-SHA256(opIPK, destinationMessage)
//
// `opIPK` is the per-fabric operational IPK, NOT the raw AddNOC.IPKValue:
// derive it with [DeriveOperationalIPK] and keep the result as
// `Identity.IPK`. The raw value matches no fabric a commissioner ever
// addresses. `rootPublicKey` is the 65-byte uncompressed P-256 fabric root
// key (`0x04 || X || Y`).
//
// Used by [IdentityResolver] implementations to match an inbound
// Sigma1.DestinationID against every installed fabric. Mirrors
// matter.js `Fabric.ts::destinationIdsFor` / `#generateSalt`.
func ComputeDestinationID(opIPK [16]byte, initiatorRandom [RandomSize]byte, rootPublicKey []byte, fabricID datatype.FabricID, nodeID datatype.NodeID) [32]byte {
	var (
		fabricBytes [8]byte
		nodeBytes   [8]byte
	)
	binary.LittleEndian.PutUint64(fabricBytes[:], uint64(fabricID))
	binary.LittleEndian.PutUint64(nodeBytes[:], uint64(nodeID))

	mac := hmac.New(sha256.New, opIPK[:])
	mac.Write(initiatorRandom[:])
	mac.Write(rootPublicKey)
	mac.Write(fabricBytes[:])
	mac.Write(nodeBytes[:])

	var out [32]byte
	copy(out[:], mac.Sum(nil))
	return out
}

// signedDataBytes builds the TLV-encoded `signed-data` payload that
// every CASE Sigma signature is computed over (Matter §4.14.2.3
// `signed_data`). Layout:
//
//	[0] anonymous structure {
//	    [1] octets  signer NOC
//	    [2] octets? signer ICAC (if present)
//	    [3] octets  signer ephemeral pub key
//	    [4] octets  peer ephemeral pub key
//	}
//
// `selfEph` / `peerEph` carry the ephemeral keys in the order each
// peer sees them: for Sigma2 the responder signs (respEph, initEph);
// for Sigma3 the initiator signs (initEph, respEph).
func signedDataBytes(noc, icac, selfEph, peerEph []byte) []byte {
	return encodeStruct(func(e *tlv.Encoder) {
		e.PutOctets(tlv.ContextTag(1), noc)
		if len(icac) > 0 {
			e.PutOctets(tlv.ContextTag(2), icac)
		}
		e.PutOctets(tlv.ContextTag(3), selfEph)
		e.PutOctets(tlv.ContextTag(4), peerEph)
	})
}

// checkSigner refuses a missing signer and one whose Public is not a
// P-256 ECDSA key — the only operational key Matter has (§3.5.1,
// ECDSA with P-256 and SHA-256). A nil *ecdsa.PrivateKey is a missing
// signer too: it is not a nil interface, and its Public would
// dereference the nil key.
func checkSigner(key crypto.Signer) error {
	if k, ok := key.(*ecdsa.PrivateKey); key == nil || (ok && k == nil) {
		return errors.New("sigma: no operational signing key")
	}
	pub, ok := key.Public().(*ecdsa.PublicKey)
	if !ok || pub == nil || pub.Curve != elliptic.P256() {
		return errors.New("sigma: the operational signer's public key is not a P-256 ECDSA key")
	}
	return nil
}

// signTranscript signs the TLV `signed-data` derived from the
// signer's NOC + ICAC + ephemeral keys. ECDSA-P256-SHA256 through
// key.Sign (for an *ecdsa.PrivateKey that is ecdsa.SignASN1, which
// ecdsa.Sign wraps); output is the 64-byte concatenation of 32-byte BE
// r || 32-byte BE s expected by chip-tool / matter.js for downstream
// parsing. The signer is checked first ([checkSigner]), and what it
// returns is parsed as an ASN.1 ECDSA signature with both components in
// (0, n), n the order of the P-256 group, before it is packed: a signer
// outside the process is not trusted to produce the shape the wire needs.
func signTranscript(key crypto.Signer, noc, icac, selfEph, peerEph []byte) ([]byte, error) {
	if err := checkSigner(key); err != nil {
		return nil, err
	}
	digest := sha256.Sum256(signedDataBytes(noc, icac, selfEph, peerEph))
	der, err := key.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("sigma: sign: %w", err)
	}
	var sig struct{ R, S *big.Int }
	if rest, err := asn1.Unmarshal(der, &sig); err != nil || len(rest) != 0 {
		return nil, errors.New("sigma: sign: not an ASN.1 ECDSA signature")
	}
	if n := elliptic.P256().Params().N; sig.R.Sign() <= 0 || sig.S.Sign() <= 0 || sig.R.Cmp(n) >= 0 || sig.S.Cmp(n) >= 0 {
		return nil, errors.New("sigma: sign: signature component out of range")
	}
	return packECDSASig(sig.R, sig.S), nil
}

// verifyTranscript verifies a signature produced by [signTranscript].
// The verifier reconstructs the `signed-data` layout from the peer's
// NOC + ICAC + ephemerals, hashes, and validates against the supplied
// public key. The key comes from the [PeerVerifier], which may be the
// host's: one that is nil or not on P-256 fails the check as an invalid
// signature before ecdsa.Verify runs, which would dereference a nil key
// on network input.
func verifyTranscript(pub *ecdsa.PublicKey, sig, noc, icac, selfEph, peerEph []byte) error {
	if pub == nil || pub.Curve != elliptic.P256() {
		return ErrSignatureInvalid
	}
	r, s, err := unpackECDSASig(sig)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(signedDataBytes(noc, icac, selfEph, peerEph))
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return ErrSignatureInvalid
	}
	return nil
}

// packECDSASig serialises (r, s) as 32-byte BE r || 32-byte BE s.
func packECDSASig(r, s *big.Int) []byte {
	out := make([]byte, 64)
	rb := r.Bytes()
	sb := s.Bytes()
	copy(out[32-len(rb):32], rb)
	copy(out[64-len(sb):64], sb)
	return out
}

// unpackECDSASig is the inverse of [packECDSASig].
func unpackECDSASig(sig []byte) (r, s *big.Int, err error) {
	if len(sig) != 64 {
		return nil, nil, fmt.Errorf("%w: signature length=%d, want 64", ErrSignatureInvalid, len(sig))
	}
	return new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]), nil
}

// validatePoint decodes b as an uncompressed P-256 point and rejects
// the identity / off-curve cases. Returns only the error path —
// callers that need the decoded point use [crypto/ecdh.P256.NewPublicKey]
// directly because the validation here mirrors what NewPublicKey does
// internally; the standalone check exists so we can fail fast with
// our typed [ErrInvalidPoint] before falling into the ecdh layer.
func validatePoint(b []byte) error {
	if len(b) != EphPubKeySize || b[0] != 0x04 {
		return fmt.Errorf("%w: bad encoding", ErrInvalidPoint)
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), b) //nolint:staticcheck // SA1019: required for raw point decode
	if x == nil || y == nil {
		return fmt.Errorf("%w: not on curve", ErrInvalidPoint)
	}
	if x.Sign() == 0 && y.Sign() == 0 {
		return fmt.Errorf("%w: identity element", ErrInvalidPoint)
	}
	return nil
}

// ecdhSharedSecret computes the ECDH shared secret between a local
// private key and a peer public key. Returns the 32-byte X coordinate
// per Matter §4.13.2.3.
func ecdhSharedSecret(priv *ecdh.PrivateKey, peerPub *ecdh.PublicKey) ([]byte, error) {
	secret, err := priv.ECDH(peerPub)
	if err != nil {
		return nil, fmt.Errorf("sigma: ecdh: %w", err)
	}
	return secret, nil
}

// hkdfDerive runs HKDF-Extract-then-Expand and returns L bytes.
func hkdfDerive(ikm, salt []byte, info string, l int) ([]byte, error) {
	out, err := hkdf.Key(sha256.New, ikm, salt, info, l)
	if err != nil {
		return nil, fmt.Errorf("sigma: hkdf: %w", err)
	}
	return out, nil
}

// constantTimeEqual is a small wrapper for clarity at call sites.
func constantTimeEqual(a, b []byte) bool {
	return subtle.ConstantTimeCompare(a, b) == 1
}
