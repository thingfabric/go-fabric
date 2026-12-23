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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, s.InitiatorRandom[:])
	enc.putUint(2, uint64(s.InitiatorSessionID))
	enc.putOctets(3, s.DestinationID[:])
	enc.putOctets(4, s.InitiatorEphPubKey)
	// Optional initiator session parameters (tag 5): the MRP hints the
	// responder copies onto the operational entry. Emitted when set, in
	// tag order ahead of the resumption pair.
	if s.InitiatorSessionParams != nil {
		encodeSessionParameters(enc, 5, *s.InitiatorSessionParams)
	}
	// Optional resumption fields (tags 6 + 7) — emitted asymmetrically
	// only when set. The decoder enforces the all-or-nothing pairing
	// rule (chip CASESession.cpp:2571-2582 at 043d5633); tests rely on this
	// permissive encoder to construct malformed inputs.
	if len(s.ResumptionID) > 0 {
		enc.putOctets(6, s.ResumptionID)
	}
	if len(s.InitiatorResumeMIC) > 0 {
		enc.putOctets(7, s.InitiatorResumeMIC)
	}
	enc.endContainer()
	return enc.bytes()
}

// UnmarshalSigma1 parses a Matter TLV-encoded Sigma1. Mandatory fields
// 1-4 are decoded; optional fields 5 (sessionParams container), 6
// (resumptionId) and 7 (resumeMic) are decoded into the matching struct
// fields — the responder uses them to attempt the Sigma2_Resume fast
// path (Matter §4.14.2.3 / §4.13.2.4).
// Mirrors matter.js packages/protocol/src/session/case/CaseMessages.ts::TlvCaseSigma1.
func UnmarshalSigma1(b []byte) (Sigma1, error) {
	var s Sigma1
	// Tags 1-4 are TlvField (mandatory) in matter.js
	// CaseMessages.ts:29-33; a Sigma1 missing one is a decode error, which
	// the responder answers with InvalidParam (CaseServer.ts:90-97).
	var hasRandom, hasSessionID, hasDestination bool
	dec := sigmaTLVDecoder(b)
	if err := dec.openStruct(); err != nil {
		return s, fmt.Errorf("%w: %w / first16=%x", ErrSessionState, err, peek(b, 16))
	}
	for {
		tag, val, end, err := dec.next()
		if err != nil {
			return s, fmt.Errorf("%w: %w", ErrSessionState, err)
		}
		if end {
			break
		}
		switch tag {
		case 1:
			if len(val.octets) != RandomSize {
				return s, fmt.Errorf("%w: random length=%d (type=%d) / first32=%x", ErrSessionState, len(val.octets), val.elemType, peek(b, 32))
			}
			copy(s.InitiatorRandom[:], val.octets)
			hasRandom = true
		case 2:
			id, err := sessionIDOf(val)
			if err != nil {
				return s, fmt.Errorf("%w: initiatorSessionId: %w", ErrSessionState, err)
			}
			s.InitiatorSessionID = id
			hasSessionID = true
		case 3:
			if len(val.octets) != 32 {
				return s, fmt.Errorf("%w: destinationID length=%d", ErrSessionState, len(val.octets))
			}
			copy(s.DestinationID[:], val.octets)
			hasDestination = true
		case 4:
			if len(val.octets) != EphPubKeySize {
				return s, fmt.Errorf("%w: ephPub length=%d", ErrSessionState, len(val.octets))
			}
			s.InitiatorEphPubKey = append([]byte(nil), val.octets...)
		case 5:
			// initiatorSessionParams container — the initiator's MRP
			// tuning hints; retained so the responder's retransmission
			// backoff can honour them (matter.js MRP.ts:129).
			sp, err := sessionParamsOf(dec, val)
			if err != nil {
				return s, fmt.Errorf("%w: sessionParams (tag=5): %w", ErrSessionState, err)
			}
			s.InitiatorSessionParams = &sp
		case 6:
			// resumptionId — 16 bytes; present only on a resume attempt.
			if len(val.octets) != 16 {
				return s, fmt.Errorf("%w: resumptionId length=%d (want 16)", ErrSessionState, len(val.octets))
			}
			s.ResumptionID = append([]byte(nil), val.octets...)
		case 7:
			// initiatorResumeMic — 16 bytes; present only on a resume attempt.
			if len(val.octets) != 16 {
				return s, fmt.Errorf("%w: initiatorResumeMic length=%d (want 16)", ErrSessionState, len(val.octets))
			}
			s.InitiatorResumeMIC = append([]byte(nil), val.octets...)
		default:
			// Unknown future optional field; drain containers to keep cursor aligned.
			if val.container {
				if err := dec.skipContainer(); err != nil {
					return s, fmt.Errorf("%w: skip optional field tag=%d: %w", ErrSessionState, tag, err)
				}
			}
		}
	}
	if s.InitiatorEphPubKey == nil {
		return s, fmt.Errorf("%w: sigma1 missing ephPub", ErrSessionState)
	}
	if !hasRandom || !hasSessionID || !hasDestination {
		return s, fmt.Errorf("%w: sigma1 missing a mandatory field (initiatorRandom=%t, initiatorSessionId=%t, destinationId=%t)",
			ErrSessionState, hasRandom, hasSessionID, hasDestination)
	}
	// Resumption-tag all-or-nothing rule (chip CASESession.cpp:2571-2582
	// at 043d5633, `CHIP_ERROR_UNEXPECTED_TLV_ELEMENT`). Matter Core §4.14.2.3
	// pairs tag 6 (resumptionId) and tag 7 (initiatorResumeMic) — a
	// commissioner that sends one without the other is non-spec and
	// chip's strict parser rejects the entire Sigma1. Mirror the
	// rejection so a malformed commissioner surfaces the same error
	// as chip rather than silently downgrading to a fresh CASE.
	if (len(s.ResumptionID) > 0) != (len(s.InitiatorResumeMIC) > 0) {
		return s, fmt.Errorf("%w: sigma1 resumption-tags must be all-or-nothing (resumptionId=%d bytes, initiatorResumeMic=%d bytes)",
			ErrSessionState, len(s.ResumptionID), len(s.InitiatorResumeMIC))
	}
	return s, nil
}

func peek(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	return b[:n]
}

// Per-element Sigma1 TLV iteration debug logging was removed here.
// The calls (sigma1.start, sigma1.iter.end, sigma1.iter) were
// flagged for removal once the parser was stable; they produced
// verbose output at every CASE handshake even at the default INFO
// log level. The slog import and slogDefaultDebug indirection have
// been dropped along with the helper.

// --- Sigma2 ---

// The SessionParameters structure carries the responder's MRP tuning hints emitted
// inside Sigma2 (and Sigma2_Resume) as context-tag 5. Mirrors matter.js
// `packages/protocol/src/session/SessionParameters.ts` and chip
// `src/protocols/secure_channel/Constants.h` `SessionParameters`. The
// initiator merges these into its post-CASE retransmit budget.
//
// All three numeric fields are *optional* per matter.js
// `TlvSessionParameters`. When a zero value is passed, the field is
// omitted (the peer falls back to the spec default for that field —
// 500 ms / 300 ms / 4000 ms).
//
// Width is fixed by the spec — matter.js's `TlvSessionParameters`
// (packages/protocol/src/session/pase/PaseMessages.ts:28-55 at effbe2151) and
// chip's CASESession.cpp::EncodeSigma2 SessionParameters fields:
//
//	[1] uint32  SessionIdleInterval
//	[2] uint32  SessionActiveInterval
//	[3] uint16  SessionActiveThreshold
//	[4] uint16  DataModelRevision
//	[5] uint16  InteractionModelRevision
//	[6] uint32  SpecificationVersion
//	[7] uint16  MaxPathsPerInvoke
//
// All fields are optional on the wire — a zero value omits the
// corresponding tag so the peer falls back to its own defaults.
// SessionParameters is the handshake's SessionParameters structure,
// shared with the PASE path: [sessionparams.Parameters] (tags 1-9,
// PaseMessages.ts:28-55; CaseMessages.ts:34, :46, :55 reuse the schema).

// parseSessionParameters reads a SessionParameters container the
// decoder has just entered (Sigma1 initiatorSessionParams, Sigma2 and
// Sigma2_Resume responderSessionParams) with the one decoder the PASE
// messages use: decoded strictly, unknown tags skipped
// ([sessionparams.DecodeFields]).
func parseSessionParameters(dec *sigmaDecoder) (sessionparams.Parameters, error) {
	return sessionparams.DecodeFields(dec.dec)
}

// encodeSessionParameters writes sp into `enc` as a context-tag-`outerTag`
// sub-struct (Sigma2 uses 5; Sigma2_Resume uses 4 — Matter §4.14.2.3 /
// §4.14.2.4). Widths and the tag-9 rule are [sessionparams.Parameters.Encode].
func encodeSessionParameters(enc *sigmaEncoder, outerTag uint8, sp sessionparams.Parameters) {
	sp.Encode(enc.enc, tlv.ContextTag(outerTag))
}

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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, s.ResponderRandom[:])
	enc.putUint16(2, uint16(s.ResponderSessionID))
	enc.putOctets(3, s.ResponderEphPubKey)
	enc.putOctets(4, s.Encrypted2)
	if s.SessionParams != nil && !s.SessionParams.IsEmpty() {
		encodeSessionParameters(enc, 5, *s.SessionParams)
	}
	enc.endContainer()
	return enc.bytes()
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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, p.ResponderNOC)
	if len(p.ResponderICAC) > 0 {
		enc.putOctets(2, p.ResponderICAC)
	}
	enc.putOctets(3, p.Signature)
	enc.putOctets(4, p.ResumptionID)
	enc.endContainer()
	return enc.bytes()
}

// unmarshalTBE2 is the inverse of [marshalTBE2]. The responder's NOC
// (tag 1), its transcript signature (tag 3, 64 bytes) and the resumption
// id (tag 4, 16 bytes) are mandatory octet strings, the ICAC (tag 2) an
// optional one: a TBE2 that lacks one or carries one of another type or
// length is refused here, before the initiator keeps a resumption id the
// store would refuse later (R2-P6-wire-0102). Mirrors matter.js
// packages/protocol/src/session/case/CaseMessages.ts:78-83 at effbe2151,
// decoded with validation (CaseClient.ts:273): another
// TLV type is refused (packages/types/src/tlv/TlvString.ts:67), a missing
// mandatory member (TlvObject.ts:257-261), a wrong length
// (TlvString.ts:92-100). connectedhomeip makes the same refusals
// (src/protocols/secure_channel/CASESession.cpp:1751-1792 at 043d5633).
func unmarshalTBE2(b []byte) (TBE2Plaintext, error) {
	var p TBE2Plaintext
	var hasNOC, hasSignature, hasResumptionID bool
	dec := sigmaTLVDecoder(b)
	if err := dec.openStruct(); err != nil {
		return p, fmt.Errorf("tbe2 open struct: %w", err)
	}
	for {
		tag, val, end, err := dec.next()
		if err != nil {
			return p, fmt.Errorf("tbe2 next: %w", err)
		}
		if end {
			break
		}
		switch tag {
		case 1:
			if p.ResponderNOC, err = octetsOf(val, anyLength); err != nil {
				return p, fmt.Errorf("tbe2 responderNoc: %w", err)
			}
			hasNOC = true
		case 2:
			if p.ResponderICAC, err = octetsOf(val, anyLength); err != nil {
				return p, fmt.Errorf("tbe2 responderIcac: %w", err)
			}
		case 3:
			if p.Signature, err = octetsOf(val, transcriptSignatureSize); err != nil {
				return p, fmt.Errorf("tbe2 signature: %w", err)
			}
			hasSignature = true
		case 4:
			if p.ResumptionID, err = octetsOf(val, ResumptionIDSize); err != nil {
				return p, fmt.Errorf("tbe2 resumptionId: %w", err)
			}
			hasResumptionID = true
		default:
			if val.container {
				if err := dec.skipContainer(); err != nil {
					return p, fmt.Errorf("tbe2 skip tag=%d: %w", tag, err)
				}
			}
		}
	}
	if !hasNOC || !hasSignature || !hasResumptionID {
		return p, fmt.Errorf("sigma: tbe2 missing a mandatory field (responderNoc=%t, signature=%t, resumptionId=%t)",
			hasNOC, hasSignature, hasResumptionID)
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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, s.Encrypted3)
	enc.endContainer()
	return enc.bytes()
}

// UnmarshalSigma3 extracts the encrypted3 octets from Apple's
// TLV-wrapped Sigma3 payload.
func UnmarshalSigma3(b []byte) (Sigma3, error) {
	var s Sigma3
	dec := sigmaTLVDecoder(b)
	if err := dec.openStruct(); err != nil {
		return s, fmt.Errorf("%w: sigma3 open struct: %w", ErrSessionState, err)
	}
	for {
		tag, val, end, err := dec.next()
		if err != nil {
			return s, fmt.Errorf("%w: sigma3 next: %w", ErrSessionState, err)
		}
		if end {
			break
		}
		switch tag {
		case 1:
			enc, err := octetsOf(val, anyLength)
			if err != nil {
				return s, fmt.Errorf("%w: sigma3 encrypted3: %w", ErrSessionState, err)
			}
			s.Encrypted3 = enc
		default:
			if val.container {
				if err := dec.skipContainer(); err != nil {
					return s, fmt.Errorf("%w: sigma3 skip tag=%d: %w", ErrSessionState, tag, err)
				}
			}
		}
	}
	if len(s.Encrypted3) == 0 {
		return s, fmt.Errorf("%w: sigma3 missing encrypted3", ErrSessionState)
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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, p.InitiatorNOC)
	if len(p.InitiatorICAC) > 0 {
		enc.putOctets(2, p.InitiatorICAC)
	}
	enc.putOctets(3, p.Signature)
	enc.endContainer()
	return enc.bytes()
}

// unmarshalTBE3 is the inverse of [marshalTBE3]. The initiator's NOC
// (tag 1) and its transcript signature (tag 3, 64 bytes) are mandatory
// octet strings, the ICAC (tag 2) an optional one; a TBE3 that lacks one
// or carries one of another type or length is refused (R2-P6-wire-0102).
// Mirrors matter.js CaseMessages.ts:87-91 at effbe2151, decoded with
// validation (CaseServer.ts:298) and refused as for TBE2; connectedhomeip the same (CASESession.cpp:2173-2203 at 043d5633).
func unmarshalTBE3(b []byte) (TBE3Plaintext, error) {
	var p TBE3Plaintext
	var hasNOC, hasSignature bool
	dec := sigmaTLVDecoder(b)
	if err := dec.openStruct(); err != nil {
		return p, fmt.Errorf("tbe3 open struct: %w", err)
	}
	for {
		tag, val, end, err := dec.next()
		if err != nil {
			return p, fmt.Errorf("tbe3 next: %w", err)
		}
		if end {
			break
		}
		switch tag {
		case 1:
			if p.InitiatorNOC, err = octetsOf(val, anyLength); err != nil {
				return p, fmt.Errorf("tbe3 initiatorNoc: %w", err)
			}
			hasNOC = true
		case 2:
			if p.InitiatorICAC, err = octetsOf(val, anyLength); err != nil {
				return p, fmt.Errorf("tbe3 initiatorIcac: %w", err)
			}
		case 3:
			if p.Signature, err = octetsOf(val, transcriptSignatureSize); err != nil {
				return p, fmt.Errorf("tbe3 signature: %w", err)
			}
			hasSignature = true
		default:
			if val.container {
				if err := dec.skipContainer(); err != nil {
					return p, fmt.Errorf("tbe3 skip tag=%d: %w", tag, err)
				}
			}
		}
	}
	if !hasNOC || !hasSignature {
		return p, fmt.Errorf("sigma: tbe3 missing a mandatory field (initiatorNoc=%t, signature=%t)", hasNOC, hasSignature)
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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, s.ResumptionID)
	enc.putOctets(2, s.Sigma2ResumeMIC)
	enc.putUint16(3, uint16(s.ResponderSessionID))
	if s.SessionParams != nil && !s.SessionParams.IsEmpty() {
		encodeSessionParameters(enc, 4, *s.SessionParams)
	}
	enc.endContainer()
	return enc.bytes()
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
	enc := sigmaTLVEncoder()
	enc.startStruct()
	enc.putOctets(1, noc)
	if len(icac) > 0 {
		enc.putOctets(2, icac)
	}
	enc.putOctets(3, selfEph)
	enc.putOctets(4, peerEph)
	enc.endContainer()
	return enc.bytes()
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
