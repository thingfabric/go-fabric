// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// DefaultPasscodeID is the passcode id of the PBKDFParamRequest — matter.js
// packages/protocol/src/session/pase/PaseMessenger.ts:24 (DEFAULT_PASSCODE_ID).
const DefaultPasscodeID uint16 = 0

// sessionKeysInfo is the HKDF info of the session keys — matter.js
// session/NodeSession.ts:45 (SESSION_KEYS_INFO).
const sessionKeysInfo = "SessionKeys"

// PASEOptions configures [PASE].
type PASEOptions struct {
	// PeerParameters is what is known of the device's session parameters
	// before the handshake (its commissionable DNS-SD record), nil for
	// nothing: the timing of the unsecured session until the
	// PBKDFParamResponse reports the device's own.
	PeerParameters *sessionparams.Parameters
	// SuppressPeerLoss keeps the PASE session open when one of its
	// exchanges fails — the commissioning case (matter.js
	// PaseClient.PairOptions.suppressPeerLoss, PaseClient.ts:223-224).
	SuppressPeerLoss bool
	// OnPBKDFParamResponse is called once the device answered the
	// PBKDFParamRequest (PaseClient.ts:156, :226-227).
	OnPBKDFParamResponse func()
	// Logger receives debug diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// PASE establishes a PASE session with the device on r using passcode,
// on a fresh exchange over a new unsecured session of mgr, and returns
// the secure session, registered with mgr. Mirrors matter.js
// packages/protocol/src/session/pase/PaseClient.ts:73-216 (pair, #doPair)
// at effbe2151:
//
//  1. a 32-byte random and a free session id (:136-137);
//     PBKDFParamRequest with passcode id 0, hasPbkdfParameters false and
//     our session parameters (:139-151);
//  2. the PBKDFParamResponse must carry the PBKDF parameters (:158-160);
//     the device's session parameters become the unsecured session's
//     timing (:162-165), and the peer's parameters are the session's
//     overlaid by them (:167-171);
//  3. SPAKE2+ over SHA-256("CHIP PAKE V1 Commissioning" ‖ request ‖
//     response) (:174-178, PaseMessenger.ts:25): Pake1, Pake2 — a key
//     confirmation that does not verify is [ErrPasscodeMismatch]
//     (:186-190) — then Pake3, sent and awaited without regard to ctx
//     because the device has committed its state (:192-197);
//  4. the secure session: no fabric, peer node id unspecified, the
//     device's session id, Ke as the shared secret with an empty salt
//     (:199-212; the key split of NodeSession.ts:78-88).
//
// On an error after which the device can be told — our last message
// acknowledged, the error not a network, transient or
// retransmission-limit one — a StatusReport InvalidParam goes out even
// when ctx was cancelled, so the device does not stay locked for 60 s;
// a failure to send it is ignored (:94-115).
//
// With a tracer on mgr the handshake is a matter.pase span, failed when
// no session results (concept v16 §E).
func PASE(ctx context.Context, mgr *exchange.Manager, r route.Route, passcode uint32, opts PASEOptions) (s *exchange.Session, err error) {
	ctx, sp := managerTracer(mgr).Start(ctx, contract.SpanPASE, contract.SpanClient)
	defer func() { endHandshake(sp, s, err) }()
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	us, err := mgr.NewUnsecuredSession(r, opts.PeerParameters)
	if err != nil {
		return nil, err
	}
	defer us.Close()
	x, err := mgr.Initiate(us, mrp.SecureChannelProtocolID, exchange.Options{})
	if err != nil {
		return nil, err
	}
	s, err = pairPASE(ctx, mgr, us, x, passcode, opts)
	if err != nil && reportsFailureToPeer(x, err) {
		if serr := sendStatus(context.WithoutCancel(ctx), x, mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam); serr != nil {
			log.DebugContext(ctx, "matter.controller.pase.invalid_param_failed", slog.Any("err", serr))
		}
	}
	x.Close()
	return s, err
}

// pairPASE is #doPair.
func pairPASE(ctx context.Context, mgr *exchange.Manager, us *exchange.Session, x *exchange.Exchange, passcode uint32, opts PASEOptions) (*exchange.Session, error) {
	var random [spake2.PBKDFRandomSize]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, fmt.Errorf("handshake: random: %w", err)
	}
	sessionID, err := reserveID(ctx, mgr)
	if err != nil {
		return nil, err
	}
	defer sessionID.release()
	local := mgr.LocalParameters()
	req := encodePBKDFParamRequest(random[:], sessionID.id, &local)
	if err := send(ctx, x, mrp.SCOpcodePBKDFParamRequest, req, exchange.SendOptions{ExpectedProcessingTime: DefaultNormalProcessingTime}); err != nil {
		return nil, err
	}
	msg, err := nextMessage(ctx, x, mrp.SCOpcodePBKDFParamResponse, DefaultNormalProcessingTime)
	if err != nil {
		return nil, err
	}
	respBytes := msg.Payload
	resp, err := spake2.DecodePBKDFParamResponse(respBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed PBKDFParamResponse: %w", ErrUnexpectedData, err)
	}
	if opts.OnPBKDFParamResponse != nil {
		opts.OnPBKDFParamResponse()
	}
	if resp.Parameters == nil {
		return nil, fmt.Errorf("%w: missing requested PbkdfParameters in the response", ErrUnexpectedData)
	}
	if resp.ResponderSessionParams != nil {
		us.SetTimingParameters(*resp.ResponderSessionParams)
	}
	peerParams := exchange.Overlay(us.Parameters(), resp.ResponderSessionParams)

	h := sha256.New()
	h.Write([]byte(spake2.MatterContext))
	h.Write(req)
	h.Write(respBytes)
	prover, err := newProver(passcode, resp.Parameters.Salt, int(resp.Parameters.Iterations), nil, nil, h.Sum(nil))
	if err != nil {
		return nil, fmt.Errorf("handshake: SPAKE2+ prover: %w", err)
	}
	// The prover has served on every way out of here: w0, w1 and x when
	// the handshake ends before Pake2, its own Ke once the session keys
	// are derived below (review II, R2-P0-rv-B03).
	defer prover.Close()
	pA, err := prover.GeneratePake1()
	if err != nil {
		return nil, fmt.Errorf("handshake: Pake1: %w", err)
	}
	if err := send(ctx, x, mrp.SCOpcodePake1, spake2.EncodePake1(pA), exchange.SendOptions{ExpectedProcessingTime: ExpectedCryptoProcessingTime}); err != nil {
		return nil, err
	}
	msg, err = nextMessage(ctx, x, mrp.SCOpcodePake2, ExpectedCryptoProcessingTime)
	if err != nil {
		return nil, err
	}
	pB, cB, err := spake2.DecodePake2(msg.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed Pake2: %w", ErrUnexpectedData, err)
	}
	cA, err := prover.ProcessPake2(pB, cB)
	switch {
	case errors.Is(err, spake2.ErrConfirmationFailed):
		return nil, ErrPasscodeMismatch
	case err != nil:
		return nil, fmt.Errorf("%w: Pake2: %w", ErrUnexpectedData, err)
	}

	// From here on the device has committed its PASE state: ctx no longer
	// cancels (PaseClient.ts:192-197).
	committed := context.WithoutCancel(ctx)
	if err := send(committed, x, mrp.SCOpcodePake3, spake2.EncodePake3(cA), exchange.SendOptions{ExpectedProcessingTime: ExpectedCryptoProcessingTime}); err != nil {
		return nil, err
	}
	if _, err := nextMessage(committed, x, mrp.SCOpcodeStatusReport, ExpectedCryptoProcessingTime); err != nil {
		return nil, err
	}

	// The 48 derived bytes have served once the session holds its own
	// copies of them: channel.New copies both keys and the manager the
	// attestation challenge (TestNewKeepsItsOwnKeys in secure/channel
	// holds the first). They are overwritten on every way out, as Ke is
	// ([paseKeyBlock]).
	keys, err := paseKeyBlock(prover)
	if err != nil {
		return nil, err
	}
	defer clear(keys)
	return sessionID.registered(mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID:    sessionID.id,
		Route: us.Route(),
		Channel: channel.Config{
			EncryptKey:    keys[0:16],
			DecryptKey:    keys[16:32],
			PeerSessionID: resp.ResponderSessionID,
		},
		PeerParameters:       peerParams,
		ReportedParameters:   resp.ResponderSessionParams,
		AttestationChallenge: keys[32:48],
		SuppressPeerLoss:     opts.SuppressPeerLoss,
		AuthMode:             datatype.AuthModePASE,
	}))
}

// paseKeyBlock derives the 48 bytes the PASE session keys and the
// attestation challenge are cut from, for the caller to overwrite once the
// session holds them.
//
// Ke has served once they are derived: the copy taken here is overwritten
// on every way out, the prover's own by its Close in [pairPASE] — best
// effort, within Go's limits (secure/sigma/zero.go); connectedhomeip
// clears the same (src/crypto/CHIPCryptoPALOpenSSL.cpp:1152 at 043d5633,
// `ClearSecretData(Kae)`; review II, W1-sec-05, owner decision 6,
// R2-P0-rv-B03).
func paseKeyBlock(prover *spake2.Prover) ([]byte, error) {
	ke := prover.SharedSecret()
	defer clear(ke)
	keys, err := hkdf.Key(sha256.New, ke, nil, sessionKeysInfo, 48)
	if err != nil {
		return nil, fmt.Errorf("handshake: session keys: %w", err)
	}
	return keys, nil
}

// encodePBKDFParamRequest is the PBKDFParamRequest TLV of matter.js
// packages/protocol/src/session/pase/PaseMessages.ts:68-75
// (TlvPbkdfParamRequest): [1] initiatorRandom, [2] initiatorSessionId,
// [3] passcodeId, [4] hasPbkdfParameters, [5] initiatorSessionParams.
func encodePBKDFParamRequest(random []byte, sessionID datatype.SessionID, params *sessionparams.Parameters) []byte {
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutOctets(tlv.ContextTag(1), random)
	enc.PutUint(tlv.ContextTag(2), uint64(sessionID))
	enc.PutUint(tlv.ContextTag(3), uint64(DefaultPasscodeID))
	enc.PutBool(tlv.ContextTag(4), false)
	if params != nil && !params.IsEmpty() {
		params.Encode(enc, tlv.ContextTag(5))
	}
	_ = enc.EndContainer()
	out, _ := enc.Bytes()
	return out
}

// newProver is the test seam that lets a test hold the handshake's prover
// and see that it was closed. Production code never replaces it.
var newProver = spake2.NewProver
