// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package channel

import (
	"encoding/binary"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/transport/message"
)

// The send half of a group session: the AEAD seal of a group message and
// the privacy obfuscation of its header — the counterparts of the
// candidate decrypt and deobfuscation groups.Manager.Decode runs. Mirrors
// matter.js packages/protocol/src/session/GroupSession.ts:298-326 (encode)
// and packages/protocol/src/codec/MessagePrivacy.ts:38-56 at effbe2151.

// ErrNotGroupHeader is returned by [EncryptGroup] for a header that is not
// a group-session header carrying a destination group id. Mirrors the
// UnexpectedDataError of GroupSession.ts:301-304 at effbe2151 ("Group ID
// and source node ID are required for GroupSession encode").
var ErrNotGroupHeader = errors.New("channel: group encode needs a group-session header with a destination group id")

// ErrSourceNodeMismatch is returned by [EncryptGroup] for a sender node id
// the header's Source Node ID disagrees with: the nonce is the header's
// (GroupSession.ts:308-309), so the two must name the same node.
var ErrSourceNodeMismatch = errors.New("channel: group encode sender node id differs from the header's source node id")

// privacyHeaderOffset is where the obfuscated header region starts: the
// Message Flags byte, the Session ID and the Security Flags stay in the
// clear (GroupSession.ts:321, :324 — `headerBytes.slice(4)` /
// `headerBytes.slice(0, 4)`).
const privacyHeaderOffset = 4

// EncryptGroup seals payload — the protocol header and the application
// payload — under an operational group key and returns the packet header
// bytes it authenticated and the ciphertext with its 16-byte MIC. Mirrors
// matter.js GroupSession.encode (GroupSession.ts:298-326 at effbe2151) line
// by line:
//
//   - :301-304 the header must name a destination group and a source node
//     id ([ErrNotGroupHeader], [ErrSourceNodeMismatch]);
//   - :306 headerBytes = MessageCodec.encodePacketHeader(packetHeader) —
//     [message.Header.MarshalPacket], with its group constraint;
//   - :307 securityFlags = headerBytes[3];
//   - :310 nonce = Session.generateNonce(securityFlags, messageId,
//     header.sourceNodeId) — the 13-byte nonce of Matter §4.8.1.1 with the
//     header's source node id (below);
//   - :311 ciphertext = crypto.encrypt(operationalGroupKey, payload,
//     nonce, headerBytes) — AES-CCM, the unobfuscated header bytes as AAD.
//
// The header is the one the caller built (sessionId already the group
// session id, GroupSession.ts:299); EncryptGroup does not change it.
//
// The nonce is built from header.SourceNodeID, the id receivers read back
// and rebuild the nonce from. sourceNodeID names the sender's node id and
// must agree with the header ([ErrSourceNodeMismatch]); a nonce from any
// other id would seal a message no receiver can open. Mirrors matter.js
// packages/protocol/src/session/GroupSession.ts:301-310 at effbe2151
// ("Receivers derive the nonce from the header, so the header's source
// node ID is the only one used").
func EncryptGroup(operationalKey []byte, sourceNodeID datatype.NodeID, header message.Header, payload []byte) (headerBytes, ciphertext []byte, err error) {
	if header.SessionType != message.SessionGroup || header.DestSize != message.DestGroup {
		return nil, nil, ErrNotGroupHeader
	}
	headerBytes, err = header.MarshalPacket()
	if err != nil {
		return nil, nil, fmt.Errorf("channel: group encode: %w", err)
	}
	if sourceNodeID != datatype.NodeID(header.SourceNodeID) {
		return nil, nil, fmt.Errorf("%w: %#x, header names %#x", ErrSourceNodeMismatch, sourceNodeID, header.SourceNodeID)
	}
	securityFlags := headerBytes[3]
	nonce := buildNonce(securityFlags, header.MessageCounter, datatype.NodeID(header.SourceNodeID))
	ccm, err := aesccm.New(operationalKey)
	if err != nil {
		return nil, nil, fmt.Errorf("channel: group key: %w", err)
	}
	ciphertext, err = ccm.Seal(nil, nonce, payload, headerBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("channel: group seal: %w", err)
	}
	return headerBytes, ciphertext, nil
}

// ObfuscateGroupHeader applies the privacy enhancement to a sealed group
// message's header and returns the header as it goes on the wire. Mirrors
// matter.js GroupSession.encode (GroupSession.ts:320-325 at effbe2151)
// line by line:
//
//   - :320 mic = the last CRYPTO_AEAD_MIC_LENGTH_BYTES (16) of the
//     ciphertext;
//   - :321 privacyNonce = MessagePrivacy.buildNonce(header.sessionId, mic)
//     — [PrivacyNonce], which [PrivacyKeystream] builds;
//   - :322 region = headerBytes.slice(4);
//   - :323 obfuscated = MessagePrivacy.obfuscate(fabric.crypto,
//     privacyKey, region, privacyNonce) — obfuscate, over the receive
//     path's keystream ([PrivacyKeystream]);
//   - :324 the wire header is headerBytes[0:4] followed by the obfuscated
//     region.
//
// The input slices are not modified.
func ObfuscateGroupHeader(privacyKey []byte, sessionID datatype.SessionID, headerBytes, ciphertext []byte) ([]byte, error) {
	if len(headerBytes) < privacyHeaderOffset {
		return nil, fmt.Errorf("channel: group header is %d bytes", len(headerBytes))
	}
	if len(ciphertext) < aesccm.TagSize {
		return nil, fmt.Errorf("%w: got %d", ErrPrivacyMICShort, len(ciphertext))
	}
	mic := ciphertext[len(ciphertext)-aesccm.TagSize:]
	obfuscated, err := obfuscate(privacyKey, sessionID, mic, headerBytes[privacyHeaderOffset:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(headerBytes))
	out = append(out, headerBytes[:privacyHeaderOffset]...)
	return append(out, obfuscated...), nil
}

// PrivacyNonce builds the 13-byte privacy nonce: the session id
// big-endian, then the last 11 bytes of the 16-byte MIC. Mirrors matter.js
// MessagePrivacy.buildNonce (MessagePrivacy.ts:38-47), which refuses a MIC
// of any other length (:40-42).
func PrivacyNonce(sessionID datatype.SessionID, mic []byte) ([]byte, error) {
	if len(mic) != privacyMICLength {
		return nil, fmt.Errorf("%w: privacy nonce requires a %d-byte MIC, got %d", ErrPrivacyMICShort, privacyMICLength, len(mic))
	}
	nonce := make([]byte, 0, PrivacyNonceSize)
	nonce = binary.BigEndian.AppendUint16(nonce, uint16(sessionID))           // :44
	return append(nonce, mic[privacyMICLength-privacyNonceMICBytes:]...), nil // :45 NONCE_MIC_OFFSET = 16 - 11
}

// obfuscate XORs data with the privacy keystream of privacyKey, sessionID
// and mic ([PrivacyKeystream], the one the receive path removes) and
// returns the result; it both obfuscates and deobfuscates. Mirrors
// matter.js MessagePrivacy.obfuscate (MessagePrivacy.ts:53-56):
// crypto.encrypt(privacyKey, data, nonce) sliced to data's length, whose
// keystream are the CCM counter blocks 0x01 ‖ nonce ‖ i for i = 1, 2, …
// (L = 2; counter 0 is the tag's).
func obfuscate(privacyKey []byte, sessionID datatype.SessionID, mic, data []byte) ([]byte, error) {
	stream, err := PrivacyKeystream(privacyKey, sessionID, mic, len(data))
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	for i := range data {
		out[i] = data[i] ^ stream[i]
	}
	return out, nil
}
