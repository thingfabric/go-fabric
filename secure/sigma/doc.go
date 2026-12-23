// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package sigma implements Matter CASE (Certificate-Authenticated
// Session Establishment) per Matter Core Specification §4.14.2.
//
// CASE is the post-commissioning operational session protocol: two
// nodes that already share a fabric — i.e., both have a Node
// Operational Certificate (NOC) signed by a common root CA — derive
// a fresh session key without involving a passcode. The protocol
// is a three-message handshake known as Sigma1 / Sigma2 / Sigma3:
//
//	Sigma1 (initiator → responder):
//	    initiatorRandom (32B), initiatorSessionId,
//	    destinationId (HMAC under the IPK, see [ComputeDestinationID]),
//	    initiatorEphPubKey (P-256 uncompressed)
//
//	Sigma2 (responder → initiator):
//	    responderRandom (32B), responderSessionId,
//	    responderEphPubKey,
//	    encrypted2 := AES-CCM(S2K, "NCASE_Sigma2N", plaintext={
//	        responderNOC, responderICAC, signature, resumptionID
//	    }, no aad)
//
//	Sigma3 (initiator → responder):
//	    encrypted3 := AES-CCM(S3K, "NCASE_Sigma3N", plaintext={
//	        initiatorNOC, initiatorICAC, signature
//	    }, no aad)
//
// Key schedule (Matter §4.13.2.3):
//
//	sharedSecret = ECDH(initiatorEph, responderEph)
//	transcriptHash_1   = SHA-256(Sigma1)
//	S2K = HKDF(sharedSecret, salt=IPK || responderRandom ||
//	    responderEphPubKey || transcriptHash_1, info="Sigma2", L=16)
//	transcriptHash_2   = SHA-256(Sigma1 || Sigma2)
//	S3K = HKDF(sharedSecret, salt=IPK || transcriptHash_2, info="Sigma3", L=16)
//	transcriptHash_3   = SHA-256(Sigma1 || Sigma2 || Sigma3)
//	(I2RKey || R2IKey || AttestationChallenge) = HKDF(
//	    sharedSecret, salt=IPK || transcriptHash_3, info="SessionKeys", L=48)
//
// matter.js computes the same (packages/protocol/src/session/case/CaseServer.ts
// :253-259, :273, :288-293, :320-323 at effbe2151): the salts bind the
// transcript, the encryption takes no additional data.
//
// The signature inside encrypted2 / encrypted3 binds the operational
// identity (NOC) to the freshly-generated ephemeral keys and is
// verified by the peer using the NOC's public key.
//
// This package implements the protocol layer plus key derivation;
// AES-CCM frame encryption is delegated to [..]/secure/aesccm and the
// transcript-binding uses SHA-256 + HKDF from stdlib.
package sigma
