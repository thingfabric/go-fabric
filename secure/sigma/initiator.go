// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// ErrPeerIdentityMismatch is returned by [Initiator.ProcessSigma2Bytes] when the
// responder's operational certificate names a different node than the one
// the initiator set out to reach. Mirrors matter.js
// packages/protocol/src/session/case/CaseClient.ts:#doPair, which throws
// UnexpectedDataError when `peerNodeIdNOCert !== peerNodeId`.
var ErrPeerIdentityMismatch = errors.New("sigma: responder NOC does not name the expected peer node")

// ErrUnexpectedSigma2Resume is returned by [Initiator.ProcessSigma2Resume]
// when the responder answers with Sigma2_Resume although the initiator
// offered no resumption. Mirrors matter.js CaseClient.ts:#doPair
// ("Received an unexpected sigma2Resume.").
var ErrUnexpectedSigma2Resume = errors.New("sigma: unexpected Sigma2_Resume")

// Initiator drives the initiator side of CASE.
//
// [NewPeerInitiator] builds it to reach a peer on its own fabric: it
// derives the destination id from the Sigma1 random as Matter
// §4.14.2.4 requires, offers resumption when it holds a record, and
// binds the responder's NOC to the node and fabric it meant to reach.
// There is no initiator without that binding (review wave B, #74).
//
// Mirrors matter.js packages/protocol/src/session/case/CaseClient.ts:pair.
type Initiator struct {
	// mu guards the state and what the steps leave in it. What Sigma1 was made
	// of, the ephemeral private key aside, stays as it is once
	// GenerateSigma1 returned, and a later step reads it without mu.
	mu sync.Mutex

	identity    *Identity
	verifier    PeerVerifier
	ephPriv     *ecdh.PrivateKey
	ephPubBytes []byte
	sessionID   datatype.SessionID
	dest        [32]byte
	random      [RandomSize]byte

	// The peer the initiator was built to reach (NewPeerInitiator).
	peerNodeID    datatype.NodeID
	rootPublicKey []byte
	resumption    *ResumptionRecord
	sessionParams *sessionparams.Parameters

	sigma1Bytes []byte
	sigma3Bytes []byte
	keys        SessionKeys
	state       initiatorState

	// Outcome, valid once state == initiatorStateFinished.
	peerSessionID     datatype.SessionID
	peerSessionParams *sessionparams.Parameters
	peerCATs          []uint32
	peerNOC           []byte
	shared            []byte
	resumptionID      []byte
	resumed           bool
}

type initiatorState uint8

const (
	initiatorStateInit initiatorState = iota
	initiatorStateSigma1Sent
	// initiatorStateSigma2Step: a Sigma2 is being judged, without i.mu
	// ([Initiator.ProcessSigma2Bytes]).
	initiatorStateSigma2Step
	initiatorStateFinished
	initiatorStateFailed
)

// InitiatorConfig configures [NewPeerInitiator].
type InitiatorConfig struct {
	// Identity is this node's operational identity on the shared fabric.
	Identity *Identity
	// Verifier checks the responder's NOC chain back to the fabric root
	// and returns its subject, which the initiator binds to PeerNodeID
	// and Identity.FabricID; the responder's CATs are lifted for the
	// session.
	Verifier PeerVerifier
	// SessionID is the local session id announced in Sigma1.
	SessionID datatype.SessionID
	// PeerNodeID is the operational node id of the responder.
	PeerNodeID datatype.NodeID
	// RootPublicKey is the 65-byte uncompressed fabric root key; it is an
	// input of the destination id (Matter §4.14.2.4).
	RootPublicKey []byte
	// Resumption, when non-nil, makes Sigma1 offer session resumption with
	// the record's id and shared secret. matter.js looks the record up by
	// peer address (SessionManager.findResumptionRecordByAddress). A
	// record whose secret is not 32 bytes or whose id is not 16 is not
	// offered: the handshake is a full one.
	Resumption *ResumptionRecord
	// SessionParams are this node's session parameters, sent as Sigma1
	// tag 5 (matter.js sends `this.#sessions.sessionParameters`).
	SessionParams *sessionparams.Parameters
}

// NewPeerInitiator returns an Initiator for reaching PeerNodeID on the
// fabric of cfg.Identity.
func NewPeerInitiator(cfg InitiatorConfig) (*Initiator, error) {
	if cfg.Identity == nil {
		return nil, errors.New("sigma: initiator needs an operational identity")
	}
	if err := checkSigner(cfg.Identity.Signer); err != nil {
		return nil, fmt.Errorf("sigma: initiator: %w", err)
	}
	if cfg.Verifier == nil {
		return nil, errors.New("sigma: initiator needs a peer verifier")
	}
	if len(cfg.RootPublicKey) == 0 {
		return nil, errors.New("sigma: initiator needs the fabric root public key")
	}
	i := &Initiator{
		identity:      cfg.Identity,
		verifier:      cfg.Verifier,
		sessionID:     cfg.SessionID,
		peerNodeID:    cfg.PeerNodeID,
		rootPublicKey: append([]byte(nil), cfg.RootPublicKey...),
	}
	if cfg.Resumption.wellFormed() {
		rec := *cfg.Resumption
		rec.SharedSecret = append([]byte(nil), rec.SharedSecret...)
		rec.ResumptionID = append([]byte(nil), rec.ResumptionID...)
		rec.PeerCATs = append([]uint32(nil), rec.PeerCATs...)
		i.resumption = &rec
	}
	if cfg.SessionParams != nil && !cfg.SessionParams.IsEmpty() {
		sp := *cfg.SessionParams
		i.sessionParams = &sp
	}
	return i, nil
}

// SessionID returns the local session id announced in Sigma1.
func (i *Initiator) SessionID() datatype.SessionID { return i.sessionID }

// PeerNodeID returns the node the initiator was built to reach.
func (i *Initiator) PeerNodeID() datatype.NodeID { return i.peerNodeID }

// GenerateSigma1 produces the Sigma1 message bytes for transmission.
//
// The destination id is computed from the freshly drawn random, and a
// held resumption record adds resumptionId +
// initiatorResumeMIC — matter.js CaseClient.ts:#doPair, KDFSR1 over
// `initiatorRandom || resumptionId` and an AES-CCM tag over empty
// plaintext under nonce "NCASE_SigmaS1".
func (i *Initiator) GenerateSigma1() ([]byte, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != initiatorStateInit {
		return nil, fmt.Errorf("%w: GenerateSigma1 already called", ErrSessionState)
	}
	if _, err := rand.Read(i.random[:]); err != nil {
		return nil, fmt.Errorf("sigma: random: %w", err)
	}
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("sigma: ephemeral keygen: %w", err)
	}
	i.ephPriv = priv
	i.ephPubBytes = priv.PublicKey().Bytes()

	i.dest = ComputeDestinationID(i.identity.IPK, i.random, i.rootPublicKey, i.identity.FabricID, i.peerNodeID)
	msg := Sigma1{
		InitiatorRandom:        i.random,
		InitiatorSessionID:     i.sessionID,
		DestinationID:          i.dest,
		InitiatorEphPubKey:     i.ephPubBytes,
		InitiatorSessionParams: i.sessionParams,
	}
	if i.resumption != nil {
		key, err := hkdfDerive(i.resumption.SharedSecret, resumeSalt(i.random, i.resumption.ResumptionID), HKDFInfoSigma1Resume, SessionKeySize)
		if err != nil {
			return nil, fmt.Errorf("sigma resume: KDFSR1: %w", err)
		}
		mic, err := sealResumeMIC(key, nonceResume1MIC)
		// The key has sealed its one MIC ([zero]).
		secretHook("resume.s1rk", key)
		zero(key)
		if err != nil {
			return nil, fmt.Errorf("sigma resume: initiatorResumeMIC: %w", err)
		}
		msg.ResumptionID = append([]byte(nil), i.resumption.ResumptionID...)
		msg.InitiatorResumeMIC = mic
	}
	i.sigma1Bytes = msg.Marshal()
	i.state = initiatorStateSigma1Sent
	return i.sigma1Bytes, nil
}

// resumeSalt concatenates the initiator random and a resumption id, the
// salt of every resumption KDF (Matter §4.14.2.6).
func resumeSalt(random [RandomSize]byte, resumptionID []byte) []byte {
	out := make([]byte, 0, RandomSize+len(resumptionID))
	out = append(out, random[:]...)
	return append(out, resumptionID...)
}

// ProcessSigma2Bytes takes the responder's Sigma2 as it came over the wire —
// the later keys hash it — and returns the Sigma3 that answers it. Whatever it
// refuses, one that does not decode included, ends the handshake. Before
// [Initiator.GenerateSigma1], and for a second Sigma2, also one that comes while
// the first is judged, it is [ErrSessionState] and changes nothing.
//
// The Sigma2 is judged without the initiator's lock: the verifier and the
// signer are the host's.
func (i *Initiator) ProcessSigma2Bytes(raw []byte) ([]byte, error) {
	i.mu.Lock()
	if i.state != initiatorStateSigma1Sent {
		i.mu.Unlock()
		return nil, fmt.Errorf("%w: no Sigma2 is awaited", ErrSessionState)
	}
	// The ephemeral private key serves this step and no other; dropping the
	// reference is all Go allows.
	ephPriv := i.ephPriv
	i.ephPriv = nil
	i.state = initiatorStateSigma2Step
	i.mu.Unlock()

	var out *sigma2Outcome
	// A step that does not come to its end, a panic of the host's included,
	// ends the handshake.
	defer func() {
		i.mu.Lock()
		defer i.mu.Unlock()
		if out == nil {
			i.state = initiatorStateFailed
			return
		}
		i.sigma3Bytes, i.keys = out.sigma3, out.keys
		i.peerSessionID, i.peerSessionParams = out.peerSessionID, out.peerSessionParams
		i.peerCATs, i.peerNOC = out.peerCATs, out.peerNOC
		i.shared, i.resumptionID, i.resumed = out.shared, out.resumptionID, false
		i.state = initiatorStateFinished
	}()
	accepted, err := i.judgeSigma2(raw, ephPriv)
	if err != nil {
		return nil, err
	}
	out = accepted
	return out.sigma3, nil
}

// sigma2Outcome is the session an accepted Sigma2 leads to, and the Sigma3 that
// says so.
type sigma2Outcome struct {
	sigma3            []byte
	keys              SessionKeys
	peerSessionID     datatype.SessionID
	peerSessionParams *sessionparams.Parameters
	peerCATs          []uint32
	peerNOC           []byte
	shared            []byte
	resumptionID      []byte
}

// judgeSigma2 decrypts and verifies the responder's Sigma2, makes the Sigma3
// and derives the session keys. It changes nothing of the initiator. The
// certificate chain is verified first, so nothing else of the certificate is
// used before the fabric vouches for it; matter.js makes the same checks with
// the chain last
// (packages/protocol/src/session/case/CaseClient.ts:290-314 at effbe2151).
func (i *Initiator) judgeSigma2(sigma2Bytes []byte, ephPriv *ecdh.PrivateKey) (out *sigma2Outcome, err error) { //nolint:funlen // one linear handshake step; splitting it scatters the transcript
	// S2K, S3K, the salts that carry the IPK and the session-key material
	// end with this step on every way out; one without an outcome, a panic of
	// the host's verifier or signer included, takes the shared secret with it
	// ([zero]).
	var sc scrub
	defer sc.wipe()
	var shared []byte
	defer func() {
		if out == nil {
			secretHook("sharedSecret", shared)
			zero(shared)
		}
	}()
	sigma2, err := UnmarshalSigma2(sigma2Bytes)
	if err != nil {
		return nil, err
	}
	if err := validatePoint(sigma2.ResponderEphPubKey); err != nil {
		return nil, err
	}

	respECDH, err := ecdh.P256().NewPublicKey(sigma2.ResponderEphPubKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPoint, err) //nolint:errorlint // intentional double-wrap
	}
	shared, err = ecdhSharedSecret(ephPriv, respECDH)
	if err != nil {
		return nil, err
	}
	// S2K per Matter §4.14.2.3:
	// salt = IPK || responderRandom || responderEphPubKey || SHA256(sigma1)
	salt2 := sc.add("sigma2.salt", sigma2Salt(i.identity.IPK[:], sigma2.ResponderRandom[:], sigma2.ResponderEphPubKey, i.sigma1Bytes))
	s2k, err := hkdfDerive(shared, salt2, HKDFInfoSigma2, SessionKeySize)
	if err != nil {
		return nil, err
	}
	sc.add("sigma2.s2k", s2k)
	// AES-CCM AAD is empty for Sigma2/Sigma3; the transcript binding rides
	// in the salt (matter.js `crypto.decrypt(key, data, nonce)`).
	cipher, err := aesccm.New(s2k)
	if err != nil {
		return nil, err
	}
	plain, err := cipher.Open(nil, nonceTBE2, sigma2.Encrypted2, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	tbe2, err := unmarshalTBE2(plain)
	if err != nil {
		return nil, err
	}

	peer, err := i.verifier.Verify(tbe2.ResponderNOC, tbe2.ResponderICAC)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSignatureInvalid, err)
	}
	if err := verifyTranscript(peer.PublicKey, tbe2.Signature, tbe2.ResponderNOC, tbe2.ResponderICAC, sigma2.ResponderEphPubKey, i.ephPubBytes); err != nil {
		return nil, err
	}

	// matter.js CaseClient.ts:#doPair checks the NOC subject's node id
	// and fabric id against the peer it set out to reach, after the
	// signature and before Sigma3.
	if peer.NodeID != i.peerNodeID {
		return nil, fmt.Errorf("%w: NOC node id 0x%016X, expected 0x%016X", ErrPeerIdentityMismatch, peer.NodeID, i.peerNodeID)
	}
	if peer.FabricID != i.identity.FabricID {
		return nil, fmt.Errorf("%w: NOC fabric-id 0x%016X != fabric-id 0x%016X", ErrFabricIDMismatch, peer.FabricID, i.identity.FabricID)
	}
	// The responder's CATs, lifted from its now-authenticated NOC, are
	// the subject CATs of requests it sends over this session
	// (Matter §6.6.2.1.2; chip CASESession::HandleSigma2 extracts them
	// the same way, and matter.js does since #4884:
	// packages/protocol/src/session/case/CaseClient.ts:285, :355 at effbe2151).
	var peerCATs []uint32
	if len(peer.CATs) > 0 {
		peerCATs = append([]uint32(nil), peer.CATs...)
	}

	// TBE3: initiator signed data carries (initNOC, initICAC, initEph,
	// respEph) per Matter §4.14.2.3.
	mySig, err := signTranscript(i.identity.Signer, i.identity.NOC, i.identity.ICAC, i.ephPubBytes, sigma2.ResponderEphPubKey)
	if err != nil {
		return nil, err
	}
	tbe3Bytes := marshalTBE3(TBE3Plaintext{
		InitiatorNOC:  i.identity.NOC,
		InitiatorICAC: i.identity.ICAC,
		Signature:     mySig,
	})

	// S3K: salt = IPK || SHA256(sigma1 || sigma2_as_received).
	salt3 := sc.add("sigma3.salt", sigma3Salt(i.identity.IPK[:], i.sigma1Bytes, sigma2Bytes))
	s3k, err := hkdfDerive(shared, salt3, HKDFInfoSigma3, SessionKeySize)
	if err != nil {
		return nil, err
	}
	sc.add("sigma3.s3k", s3k)
	enc, err := aesccm.New(s3k)
	if err != nil {
		return nil, err
	}
	enc3, err := enc.Seal(nil, nonceTBE3, tbe3Bytes, nil)
	if err != nil {
		return nil, err
	}
	sigma3Bytes := Sigma3{Encrypted3: enc3}.Marshal()

	// Secure-session salt = IPK || SHA256(sigma1 || sigma2 || sigma3).
	finalSalt := sc.add("sessionKeys.salt", sessionKeysSalt(i.identity.IPK[:], i.sigma1Bytes, sigma2Bytes, sigma3Bytes))
	final, err := hkdfDerive(shared, finalSalt, HKDFInfoSessionKeys, FinalKeyMaterialSize)
	if err != nil {
		return nil, err
	}
	sc.add("sessionKeyMaterial", final)
	out = &sigma2Outcome{
		sigma3: sigma3Bytes, peerSessionID: sigma2.ResponderSessionID, peerSessionParams: sigma2.SessionParams,
		peerCATs: peerCATs, peerNOC: tbe2.ResponderNOC, shared: shared, resumptionID: tbe2.ResumptionID,
	}
	copy(out.keys.I2RKey[:], final[0:SessionKeySize])
	copy(out.keys.R2IKey[:], final[SessionKeySize:2*SessionKeySize])
	copy(out.keys.AttestationChallenge[:], final[2*SessionKeySize:3*SessionKeySize])
	return out, nil
}

// failLocked ends the handshake with err: a step that failed is the last one,
// and the ephemeral private key goes with it. Caller holds i.mu.
func (i *Initiator) failLocked(err error) error {
	i.ephPriv = nil
	i.state = initiatorStateFailed
	return err
}

// ProcessSigma2Resume consumes the responder's Sigma2_Resume wire payload.
// On success the session is established and no Sigma3 follows; the caller
// answers with a StatusReport(Success).
//
// Mirrors matter.js CaseClient.ts:#doPair (sigma2Resume branch): verify
// the responder's MIC under KDFSR2 over `initiatorRandom ||
// newResumptionId`, then derive the session keys with
// "SessionResumptionKeys" over `initiatorRandom || presentedResumptionId`.
func (i *Initiator) ProcessSigma2Resume(raw []byte) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != initiatorStateSigma1Sent {
		return fmt.Errorf("%w: GenerateSigma1 must run first", ErrSessionState)
	}
	if i.resumption == nil {
		return i.failLocked(ErrUnexpectedSigma2Resume)
	}
	s2r, err := UnmarshalSigma2Resume(raw)
	if err != nil {
		return i.failLocked(err)
	}
	rec := i.resumption
	// The resumption key and the session-key material end here on every
	// way out ([zero]); the record stays the caller's.
	var sc scrub
	defer sc.wipe()
	i.ephPriv = nil
	resumeKey, err := hkdfDerive(rec.SharedSecret, resumeSalt(i.random, s2r.ResumptionID), HKDFInfoSigma2Resume, SessionKeySize)
	if err != nil {
		return i.failLocked(fmt.Errorf("sigma resume: KDFSR2: %w", err))
	}
	sc.add("resume.s2rk", resumeKey)
	if !verifyResumeMIC(resumeKey, s2r.Sigma2ResumeMIC, nonceResume2MIC) {
		return i.failLocked(fmt.Errorf("%w: sigma2ResumeMIC", ErrUnauthenticated))
	}
	final, err := hkdfDerive(rec.SharedSecret, resumeSalt(i.random, rec.ResumptionID), HKDFInfoSessionResumptionKeys, FinalKeyMaterialSize)
	if err != nil {
		return i.failLocked(fmt.Errorf("sigma resume: session keys: %w", err))
	}
	sc.add("resume.sessionKeyMaterial", final)
	copy(i.keys.I2RKey[:], final[0:SessionKeySize])
	copy(i.keys.R2IKey[:], final[SessionKeySize:2*SessionKeySize])
	copy(i.keys.AttestationChallenge[:], final[2*SessionKeySize:3*SessionKeySize])

	i.peerSessionID = s2r.ResponderSessionID
	if s2r.SessionParams != nil {
		sp := *s2r.SessionParams
		i.peerSessionParams = &sp
	}
	i.peerCATs = append([]uint32(nil), rec.PeerCATs...)
	i.peerNOC = nil
	i.shared = append([]byte(nil), rec.SharedSecret...)
	i.resumptionID = append([]byte(nil), s2r.ResumptionID...)
	i.resumed = true
	i.state = initiatorStateFinished
	return nil
}

// SessionKeys returns the derived I2R / R2I / AttestationChallenge.
// Valid only after the handshake finished.
func (i *Initiator) SessionKeys() (SessionKeys, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != initiatorStateFinished {
		return SessionKeys{}, false
	}
	return i.keys, true
}

// InitiatorResult is what a finished initiator hands to the session layer.
type InitiatorResult struct {
	// Keys are the session keys. I2RKey is for what this side sends,
	// R2IKey for what it receives.
	Keys SessionKeys
	// PeerSessionID is the responder's session id (Sigma2 tag 2 or
	// Sigma2_Resume tag 3).
	PeerSessionID datatype.SessionID
	// PeerNodeID is the responder's operational node id.
	PeerNodeID datatype.NodeID
	// PeerCATs are the responder's CASE Authenticated Tags: lifted from
	// its NOC on a full handshake, taken from the record on resumption.
	PeerCATs []uint32
	// PeerNOC is the responder's NOC (Matter TLV) on a full handshake,
	// verified under the fabric's root; nil on resumption.
	PeerNOC []byte
	// PeerSessionParams are the responder's session parameters, when sent.
	PeerSessionParams *sessionparams.Parameters
	// Resumed reports that the session came from Sigma2_Resume.
	Resumed bool
	// SharedSecret and ResumptionID form the resumption record for the
	// next handshake with this peer (matter.js saves it after every
	// successful pair).
	SharedSecret []byte
	ResumptionID []byte
}

// PeerSessionParameters returns the session parameters the responder's
// Sigma2 or Sigma2_Resume stated, nil until one was processed or when it
// stated none. Unlike [Initiator.Result] it answers before the handshake
// finished, so the Sigma3 can be paced on them.
func (i *Initiator) PeerSessionParameters() *sessionparams.Parameters {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.peerSessionParams == nil {
		return nil
	}
	sp := *i.peerSessionParams
	return &sp
}

// Result returns the handshake outcome. The second return is false until
// the handshake finished.
func (i *Initiator) Result() (InitiatorResult, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != initiatorStateFinished {
		return InitiatorResult{}, false
	}
	res := InitiatorResult{
		Keys:          i.keys,
		PeerSessionID: i.peerSessionID,
		PeerNodeID:    i.peerNodeID,
		PeerCATs:      append([]uint32(nil), i.peerCATs...),
		PeerNOC:       append([]byte(nil), i.peerNOC...),
		Resumed:       i.resumed,
		SharedSecret:  append([]byte(nil), i.shared...),
		ResumptionID:  append([]byte(nil), i.resumptionID...),
	}
	if i.peerSessionParams != nil {
		sp := *i.peerSessionParams
		res.PeerSessionParams = &sp
	}
	return res, true
}

// UnmarshalSigma2 decodes a Sigma2; a refusal is [ErrSessionState]. The members
// are matter.js's
// (packages/protocol/src/session/case/CaseMessages.ts:41-47 at effbe2151).
func UnmarshalSigma2(b []byte) (Sigma2, error) {
	var s Sigma2
	if err := decodeStruct(b,
		octets32(1, "responderRandom", &s.ResponderRandom),
		sessionID(2, "responderSessionId", &s.ResponderSessionID),
		octetsN(3, "responderEphPubKey", EphPubKeySize, &s.ResponderEphPubKey),
		octets(4, "encrypted2", &s.Encrypted2),
		sessionParams(5, &s.SessionParams),
	); err != nil {
		return s, fmt.Errorf("%w: sigma2: %w", ErrSessionState, err)
	}
	return s, nil
}

// UnmarshalSigma2Resume decodes a Sigma2_Resume; a refusal is
// [ErrSessionState]. The members are matter.js's
// (packages/protocol/src/session/case/CaseMessages.ts:51-56 at effbe2151).
func UnmarshalSigma2Resume(b []byte) (Sigma2Resume, error) {
	var s Sigma2Resume
	if err := decodeStruct(b,
		octetsN(1, "resumptionId", ResumptionIDSize, &s.ResumptionID),
		octetsN(2, "sigma2ResumeMic", aesccm.TagSize, &s.Sigma2ResumeMIC),
		sessionID(3, "responderSessionId", &s.ResponderSessionID),
		sessionParams(4, &s.SessionParams),
	); err != nil {
		return s, fmt.Errorf("%w: sigma2resume: %w", ErrSessionState, err)
	}
	return s, nil
}
