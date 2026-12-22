// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package channel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors.
var (
	// ErrUnauthenticated is returned when the AES-CCM authentication
	// tag does not validate. Indicates either a wrong key or
	// tampering — the caller MUST drop the message.
	ErrUnauthenticated = errors.New("channel: authentication failed")

	// ErrSessionInactive surfaces from outbound calls when the
	// session has been [Session.Close]d.
	ErrSessionInactive = errors.New("channel: session inactive")
)

// Session is one half of an encrypted Matter conversation: the local
// node's view of a peer node sharing two AES-CCM-128 keys (one per
// direction) and per-direction message counters.
//
// Concurrency: Session is safe for concurrent Encrypt / Decrypt; the
// underlying counter and window are atomically / mutex-protected.
type Session struct {
	// encCipher / decCipher hold the AES-CCM instances built from the
	// session keys, the only place the session keeps them.
	// atomic.Pointer rather than a plain field so [Session.Close] can
	// drop the reference while Encrypt / Decrypt run concurrently:
	// crypto/aes keeps the expanded round-key schedule inside the cipher
	// (for AES-128 the first round key IS the key), so dropping the
	// cipher is what makes the key material unreachable from a closed
	// session.
	encCipher atomic.Pointer[aesccm.CCM]
	decCipher atomic.Pointer[aesccm.CCM]

	localNodeID datatype.NodeID
	peerNodeID  datatype.NodeID

	// peerCATs is the set of CASE Authenticated Tags lifted out of the
	// peer's NOC subject during CASE establishment. Used by the IM
	// dispatcher's ACL gate to evaluate per-subject ACEs that target
	// administrator groups (Matter §9.10.5.7 + chip
	// src/access/AccessControl.cpp:481). nil / empty for PASE.
	peerCATs []uint32

	// peerSessionID is the SessionID the peer has assigned for
	// inbound traffic on its side — i.e. what we MUST stamp into
	// outbound Header.SessionID so the peer can resolve the session.
	// In PASE this is the InitiatorSessionID from PBKDFParamRequest;
	// in CASE this is Sigma1.InitiatorSessionID. Distinct from the
	// local-side ID which the operational manager assigns for our
	// inbound table. 0 is a valid wire value pre-establishment;
	// callers that need to detect "not configured" must check
	// out-of-band.
	peerSessionID datatype.SessionID

	out *mrp.Counter
	in  *mrp.Window

	// rolloverNoticed is set by the first [Session.RolloverDue] that
	// reported the outbound counter near exhaustion.
	rolloverNoticed atomic.Bool

	// closed gates Encrypt / Decrypt after [Session.Close]. atomic.Bool
	// because Encrypt / Decrypt read it without a lock.
	closed atomic.Bool
}

// Config bundles the session parameters established during PASE /
// CASE.
type Config struct {
	// EncryptKey is the 16-byte AES-CCM key used for outbound traffic.
	EncryptKey []byte
	// DecryptKey is the 16-byte AES-CCM key used for inbound traffic.
	// Equal to EncryptKey for unidirectional sessions; differs for
	// bidirectional PASE / CASE (I2R vs. R2I).
	DecryptKey []byte
	// LocalNodeID is the 64-bit node identifier the local side carries
	// in outbound nonces.
	LocalNodeID datatype.NodeID
	// PeerNodeID is the 64-bit node identifier of the peer.
	PeerNodeID datatype.NodeID
	// PeerCATs is the set of CASE Authenticated Tags from the peer's
	// NOC subject. Used by the ACL gate to evaluate CAT-bearing ACE
	// subjects (Matter §9.10.5.7). PASE leaves this nil.
	PeerCATs []uint32
	// PeerSessionID is the SessionID the peer expects on its inbound
	// (i.e. our outbound) — InitiatorSessionID from PBKDFParamRequest
	// for PASE, Sigma1.InitiatorSessionID for CASE. Stamped into
	// Header.SessionID by [Bridge.sendReply] so the peer resolves the
	// session in its own table.
	PeerSessionID datatype.SessionID
	// InitialCounter primes the outbound counter. Pass 0 to seed from
	// crypto/rand. Tests typically pass a deterministic value.
	InitialCounter datatype.MessageCounter
}

// New constructs a Session from cfg. Returns an error when the keys
// are not 16 bytes each.
func New(cfg Config) (*Session, error) {
	enc, err := aesccm.New(cfg.EncryptKey)
	if err != nil {
		return nil, fmt.Errorf("channel: encrypt cipher: %w", err)
	}
	dec, err := aesccm.New(cfg.DecryptKey)
	if err != nil {
		return nil, fmt.Errorf("channel: decrypt cipher: %w", err)
	}
	var counter *mrp.Counter
	if cfg.InitialCounter != 0 {
		counter = mrp.NewCounterFromSeed(cfg.InitialCounter)
	} else {
		counter, err = mrp.NewCounter()
		if err != nil {
			return nil, fmt.Errorf("channel: counter seed: %w", err)
		}
	}
	var peerCATs []uint32
	if len(cfg.PeerCATs) > 0 {
		peerCATs = append(peerCATs, cfg.PeerCATs...)
	}
	sess := &Session{
		localNodeID:   cfg.LocalNodeID,
		peerNodeID:    cfg.PeerNodeID,
		peerCATs:      peerCATs,
		peerSessionID: cfg.PeerSessionID,
		out:           counter,
		// Secure sessions use a no-rollover reception window: a counter
		// that appears to wrap is a duplicate, not a fresh value — the
		// session re-establishes before the counter rolls over. The
		// window starts anchored at counter 0, so the counters below the
		// peer's first one stay acceptable within the 32-window. Mirrors
		// matter.js packages/protocol/src/session/NodeSession.ts:133
		// `messageReceptionState: new MessageReceptionStateEncryptedWithoutRollover(0)`
		// and connectedhomeip src/protocols/secure_channel/PairingSession.cpp:50.
		in: mrp.NewWindowNoRolloverAt(0),
	}
	sess.encCipher.Store(enc)
	sess.decCipher.Store(dec)
	return sess, nil
}

// rolloverInfoDifference is how many messages before the outbound
// counter's maximum the session is wound down: matter.js
// packages/protocol/src/protocol/MessageCounter.ts:13
// `const ROLLOVER_INFO_DIFFERENCE = 100_000;`, the margin NodeSession's
// counter calls #scheduleRolloverClose at (MessageCounter.ts:71-76,
// NodeSession.ts:132, both at effbe2151).
const rolloverInfoDifference = 100_000

// RolloverDue reports, once, that the session's outbound counter has
// come within 100 000 messages of 0xFFFFFFFF (or is used up): the caller
// then ends the session gracefully while its keys still seal, as matter.js
// does (packages/protocol/src/session/NodeSession.ts:469-483 at effbe2151,
// #scheduleRolloverClose → initiateClose with closeSubscriptions). Every
// later call returns false. A session that is not closed keeps sending
// until [Encrypt] refuses with [mrp.ErrCounterExhausted].
func (s *Session) RolloverDue() bool {
	if s.out.Peek() <= 0xFFFFFFFF-rolloverInfoDifference {
		return false
	}
	return s.rolloverNoticed.CompareAndSwap(false, true)
}

// PeerSessionID returns the SessionID the peer expects in our
// outbound Header.SessionID — see [Config.PeerSessionID] for the
// origin.
func (s *Session) PeerSessionID() datatype.SessionID { return s.peerSessionID }

// securityFlagsOffset is the place of the Security Flags in an encoded
// message header (Matter §4.4.1).
const securityFlagsOffset = 3

// EncryptResult bundles the wire-ready bytes plus the counter the
// session consumed — the caller writes the counter into the outbound
// Message Header and concatenates Header || ciphertext for the wire.
type EncryptResult struct {
	Counter    datatype.MessageCounter
	Ciphertext []byte // ciphertext || 16-byte MIC
}

// Encrypt seals plaintext under the next outbound counter, which it writes
// into header. The header as it encodes then ([message.Header.MarshalPacket])
// goes on the wire in front of the ciphertext: its bytes are what the tag
// covers, and its Security Flags byte is the nonce's, so a caller states the
// flags in one place, the header. A header still carrying the bytes it was
// received with ([message.Header.Raw]) is sealed as it encodes.
//
// The nonce names this node's id; the header does not carry it and is not
// given it.
func (s *Session) Encrypt(header *message.Header, plaintext []byte) (*EncryptResult, error) {
	if s.closed.Load() {
		return nil, ErrSessionInactive
	}
	// Secure-session counters must never roll over — a wrapped value
	// reuses an AES-CCM nonce under the live key (Matter §4.6.6). An
	// exhausted counter makes the session permanently unusable; the
	// peer re-establishes via CASE/PASE. matter.js closes the session
	// before rollover (NodeSession.ts:469-483 at effbe2151); [Session.RolloverDue]
	// tells the caller when.
	counter, err := s.out.NextNoRollover()
	if err != nil {
		return nil, fmt.Errorf("channel: %w", err)
	}
	header.MessageCounter = counter
	// Secure unicast omits the Source Node ID on the wire (S flag = 0):
	// the peer derives the nonce node id from the resolved session
	// context, not from the header. Mirrors matter.js NodeSession.ts
	// encode (packages/protocol/src/session/NodeSession.ts:308-321 at effbe2151),
	// which stamps only the peer session id and builds the nonce from
	// the local fabric node id. The nonce below binds to
	// s.localNodeID so the peer's session-derived node id matches.
	// Outbound AAD binds to the header we are about to marshal onto the
	// wire: matter.js encode uses encodePacketHeader for AAD, which
	// refuses a header it cannot encode (message.Header.MarshalPacket).
	aad, err := header.MarshalPacket()
	if err != nil {
		return nil, fmt.Errorf("channel: %w", err)
	}
	nonce := buildNonce(aad[securityFlagsOffset], counter, s.localNodeID)
	encCipher := s.encCipher.Load()
	if encCipher == nil {
		return nil, ErrSessionInactive
	}
	sealed, err := encCipher.Seal(nil, nonce, plaintext, aad)
	if err != nil {
		return nil, fmt.Errorf("channel: seal: %w", err)
	}
	return &EncryptResult{Counter: counter, Ciphertext: sealed}, nil
}

// Decrypt verifies and unseals a frame the caller has already split
// into header + ciphertext. The header carries the Message Counter
// that drives both nonce construction (with the peer's Source Node
// ID) and replay detection.
//
// The nonce takes the Security Flags byte as it was received, reserved bits
// included ([message.Header.NonceSecurityFlags]).
//
// On success returns the plaintext and `duplicate=false`. When the
// counter has already been seen (MRP retransmit) the call still
// decrypts and returns the plaintext with `duplicate=true` —
// Matter §4.12 mandates we ack the duplicate but skip
// re-processing. Returning plain on duplicate lets the caller peek
// the ProtocolHeader (it lives inside the encrypted body) so the
// MRP layer can synthesise a StandaloneAck targeted at the
// duplicate's ExchangeID; without that ack the peer keeps
// retransmitting until the exchange falls over.
func (s *Session) Decrypt(header *message.Header, ciphertext []byte) (plain []byte, duplicate bool, err error) {
	if s.closed.Load() {
		return nil, false, ErrSessionInactive
	}
	// The nonce node id is the peer id the session was established
	// with — never a value read off the header. Secure unicast omits
	// the Source Node ID on the wire, and a frame that does carry one
	// still has to authenticate under the session's own identity, or
	// the nonce becomes partly sender-chosen. Mirrors matter.js
	// NodeSession.ts:293 (generateNonce with this.#peerNodeId) and chip
	// CryptoContext::BuildNonce fed from session->GetPeerNodeId().
	nonce := buildNonce(header.NonceSecurityFlags(), header.MessageCounter, s.peerNodeID)
	// Authenticate the exact raw received header bytes, not a re-encoded
	// copy — a reserved wire bit that does not round-trip through Marshal
	// must not change the AAD. Mirrors matter.js authenticating the raw
	// received header (ExchangeManager.ts:295-296 at effbe2151). Falls back to Marshal
	// for in-memory headers (Raw nil).
	aad := header.AAD()
	decCipher := s.decCipher.Load()
	if decCipher == nil {
		return nil, false, ErrSessionInactive
	}
	plain, openErr := decCipher.Open(nil, nonce, ciphertext, aad)
	if openErr != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrUnauthenticated, openErr)
	}
	if !s.in.Accept(header.MessageCounter) {
		// Authentic but already-seen counter — return plain so the
		// receiver can extract the ExchangeID and ack, but flag it
		// as a duplicate so the IM layer skips re-processing.
		return plain, true, nil
	}
	return plain, false, nil
}

// LocalNodeID returns the local node identifier configured at session
// construction.
func (s *Session) LocalNodeID() datatype.NodeID { return s.localNodeID }

// PeerNodeID returns the peer node identifier.
func (s *Session) PeerNodeID() datatype.NodeID { return s.peerNodeID }

// PeerCATs returns a copy of the peer's CASE Authenticated Tags
// captured at session establishment. Returns nil for PASE / sessions
// constructed without CAT material. The slice is a copy so callers
// can mutate it freely.
func (s *Session) PeerCATs() []uint32 {
	if len(s.peerCATs) == 0 {
		return nil
	}
	out := make([]uint32, len(s.peerCATs))
	copy(out, s.peerCATs)
	return out
}

// Close destroys the session key material and prevents further
// Encrypt / Decrypt calls. Idempotent.
//
// The session keeps no copy of the raw key bytes: [New] builds the
// AES-CCM instances from the caller's keys and holds only those, and
// Close drops them. crypto/aes retains the expanded round-key schedule —
// for AES-128 its first round key is the key itself — so a closed
// session that still referenced its ciphers would still carry the
// I2R / R2I keys. Go cannot zeroise memory inside crypto/aes, so
// dropping the reference (making it collectable) is the strongest
// guarantee available; the pointers are atomic so a concurrent
// Encrypt / Decrypt observes the drop as [ErrSessionInactive] rather
// than a nil dereference.
//
// Close is the LOCAL half of session teardown only. A graceful
// (locally-initiated) close must notify the peer with a
// Secure-Channel CloseSession StatusReport BEFORE calling Close —
// once the ciphers are dropped the report can no longer be sealed.
// The operational manager owns that ordering via its graceful-close
// notifier; the split mirrors matter.js, where initiateClose
// (session/Session.ts:304 at effbe2151) leads to gracefulClose, emitted
// in session/NodeSession.ts:490-492 (skipped for a peer-lost session)
// while the keys are live, and the exchange layer, subscribed at
// protocol/ExchangeManager.ts:767, ships the report (#sendCloseSession,
// :790-800) before the session state is dropped.
func (s *Session) Close() {
	s.closed.Store(true)
	s.encCipher.Store(nil)
	s.decCipher.Store(nil)
}

// buildNonce assembles the 13-byte Matter Secure Channel nonce per
// Core Spec §4.8.1.1:
//
//	nonce[0]    = secFlags
//	nonce[1:5]  = counter (LE)
//	nonce[5:13] = sourceNodeID (LE)
func buildNonce(secFlags uint8, counter datatype.MessageCounter, sourceNodeID datatype.NodeID) []byte {
	n := make([]byte, aesccm.NonceSize)
	n[0] = secFlags
	binary.LittleEndian.PutUint32(n[1:5], uint32(counter))
	binary.LittleEndian.PutUint64(n[5:13], uint64(sourceNodeID))
	return n
}
