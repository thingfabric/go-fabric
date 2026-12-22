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

// EncryptGroup seals payload, the protocol header and the application payload,
// under an operational group key. It returns the packet header bytes and the
// ciphertext with its 16-byte MIC. The header goes in as the caller built it,
// with the group session id in it, and is not changed.
//
// It has to name a destination group and a source node id
// ([ErrNotGroupHeader]). The header's bytes, as [message.Header.MarshalPacket]
// writes them and before any obfuscation, are the associated data of the
// AES-CCM. The 13-byte nonce (Matter §4.8.1.1) is of their fourth byte, the
// security flags, the message counter, and the source node id. That id is
// taken from the header, where a receiver takes it from as well, and
// sourceNodeID, the sender's own, has to be the same
// ([ErrSourceNodeMismatch]): with another one in the nonce nobody could open
// the message.
// Mirrors matter.js packages/protocol/src/session/GroupSession.ts:298-326 at
// effbe2151 (GroupSession.encode).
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

// ObfuscateGroupHeader hides a sealed group message's header behind the
// privacy key and returns it as it goes on the wire. Its first four bytes stay
// readable. The rest is XORed with the keystream of [PrivacyKeystream], the
// one the receive path removes, whose nonce ([PrivacyNonce]) is of sessionID
// and of the MIC, the last 16 bytes of ciphertext. headerBytes and ciphertext
// are not modified. Mirrors matter.js GroupSession.ts:320-325 at effbe2151
// (GroupSession.encode).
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

// PrivacyNonce is unlike the nonce of the payload: it is made of what a
// receiver can read before it has the header, the session id (2 bytes,
// big-endian) and the end of the MIC (11 bytes). A MIC that is not 16 bytes
// long is an error. Mirrors matter.js MessagePrivacy.buildNonce
// (MessagePrivacy.ts:38-47 at effbe2151).
func PrivacyNonce(sessionID datatype.SessionID, mic []byte) ([]byte, error) {
	if len(mic) != privacyMICLength {
		return nil, fmt.Errorf("%w: want %d bytes for the privacy nonce, got %d", ErrPrivacyMICShort, privacyMICLength, len(mic))
	}
	nonce := make([]byte, 0, PrivacyNonceSize)
	nonce = binary.BigEndian.AppendUint16(nonce, uint16(sessionID))
	return append(nonce, mic[privacyMICLength-privacyNonceMICBytes:]...), nil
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
