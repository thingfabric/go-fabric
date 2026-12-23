// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package channel

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/transport/message"
)

func groupHeader(privacy bool) message.Header {
	return message.Header{
		SessionID: 0x5FEF, MessageCounter: 0x01020304,
		HasSourceNodeID: true, SourceNodeID: 0x1B669,
		DestSize: message.DestGroup, DestGroupID: 0x0101,
		SessionType: message.SessionGroup, Privacy: privacy,
	}
}

// TestEncryptGroupOpensWithTheReceiveNonce: the ciphertext EncryptGroup
// seals opens under the nonce and AAD the receive path builds — the
// Security Flags byte, the counter and the source node id, the
// unobfuscated header (GroupSession.ts:307-311, GroupSession.ts:411-413).
func TestEncryptGroupOpensWithTheReceiveNonce(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0xA5}, 16)
	hdr := groupHeader(true)
	plain := []byte("protocol header and payload")
	raw, ct, err := EncryptGroup(key, datatype.NodeID(hdr.SourceNodeID), hdr, plain)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, headerBytes(hdr)) || len(ct) != len(plain)+aesccm.TagSize {
		t.Fatalf("header % X, ciphertext %d bytes", raw, len(ct))
	}
	ccm, _ := aesccm.New(key)
	got, err := ccm.Open(nil, buildNonce(raw[3], hdr.MessageCounter, datatype.NodeID(hdr.SourceNodeID)), ct, raw)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("open: %q, %v", got, err)
	}
	// The nonce is the sender's node id, not a value of the header.
	if _, err := ccm.Open(nil, buildNonce(raw[3], hdr.MessageCounter, 0x1B66A), ct, raw); err == nil {
		t.Error("opened under another source node id")
	}
}

func TestEncryptGroupRefusals(t *testing.T) {
	t.Parallel()
	key := make([]byte, 16)
	uni := groupHeader(false)
	uni.SessionType = message.SessionUnicast
	noGroup := groupHeader(false)
	noGroup.DestSize = message.DestNone
	for name, h := range map[string]message.Header{"unicast": uni, "no group id": noGroup} {
		if _, _, err := EncryptGroup(key, 1, h, nil); !errors.Is(err, ErrNotGroupHeader) {
			t.Errorf("%s: %v, want ErrNotGroupHeader", name, err)
		}
	}
	noSource := groupHeader(false)
	noSource.HasSourceNodeID = false
	if _, _, err := EncryptGroup(key, 1, noSource, nil); !errors.Is(err, message.ErrGroupHeader) {
		t.Errorf("no source node id: %v, want ErrGroupHeader", err)
	}
	if _, _, err := EncryptGroup(make([]byte, 15), 1, groupHeader(false), nil); err == nil {
		t.Error("a 15-byte key sealed")
	}
}

// TestObfuscateIsTheReceiveKeystream: ObfuscateGroupHeader masks the
// region past the Security Flags with the keystream the receive path
// removes (PrivacyKeystream + ApplyPrivacyMask), and the first four bytes
// stay in the clear (GroupSession.ts:321-324).
func TestObfuscateIsTheReceiveKeystream(t *testing.T) {
	t.Parallel()
	opKey := bytes.Repeat([]byte{0x3C}, 16)
	pk, err := DerivePrivacyKey(opKey)
	if err != nil {
		t.Fatal(err)
	}
	hdr := groupHeader(true)
	raw, ct, err := EncryptGroup(opKey, datatype.NodeID(hdr.SourceNodeID), hdr, []byte{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := ObfuscateGroupHeader(pk, hdr.SessionID, raw, ct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire[:4], raw[:4]) || bytes.Equal(wire[4:], raw[4:]) || len(wire) != len(raw) {
		t.Fatalf("wire % X from % X", wire, raw)
	}
	region := bytes.Clone(wire[4:])
	mask, err := PrivacyKeystream(pk, hdr.SessionID, ct[len(ct)-aesccm.TagSize:], len(region))
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyPrivacyMask(mask, region); err != nil || !bytes.Equal(region, raw[4:]) {
		t.Fatalf("deobfuscated % X, want % X (%v)", region, raw[4:], err)
	}
	if !bytes.Equal(raw, headerBytes(hdr)) {
		t.Error("ObfuscateGroupHeader modified its input")
	}
	// obfuscate is its own inverse, over more than one block too.
	mic := ct[len(ct)-aesccm.TagSize:]
	long := bytes.Repeat([]byte{0x77}, 20)
	once, _ := obfuscate(pk, hdr.SessionID, mic, long)
	twice, _ := obfuscate(pk, hdr.SessionID, mic, once)
	if !bytes.Equal(twice, long) {
		t.Error("obfuscate is not symmetric over two blocks")
	}
	stream, _ := PrivacyKeystream(pk, hdr.SessionID, ct[len(ct)-aesccm.TagSize:], 20)
	for i := range long {
		if once[i] != long[i]^stream[i] {
			t.Fatalf("byte %d differs from the receive keystream", i)
		}
	}
}

// TestObfuscateGroupHeaderFixture pins the wire bytes of the send path's
// header obfuscation. The expected region was computed by the former
// separate AES-CTR loop of Obfuscate (MessagePrivacy.obfuscate's nonce
// built by PrivacyNonce) and equalled the receive keystream
// (PrivacyKeystream) byte for byte before the two were merged into one
// keystream function; it holds the merged path to those bytes, over two
// counter blocks (a 20-byte region).
func TestObfuscateGroupHeaderFixture(t *testing.T) {
	t.Parallel()
	pk := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	header := make([]byte, 0, 24)
	header = append(header, 0x05, 0x00, 0x34, 0x12)
	for i := range 20 {
		header = append(header, byte(i*7))
	}
	ct := make([]byte, 0, 2+aesccm.TagSize)
	ct = append(ct, 0xAA, 0xBB)
	for i := range aesccm.TagSize {
		ct = append(ct, byte(0xF0-i))
	}
	wire, err := ObfuscateGroupHeader(pk, 0x1234, header, ct)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte{0x05, 0x00, 0x34, 0x12}, mustHexBytes(t, "2347180BD9BFC7F96C9337C1052458900A107BD0")...)
	if !bytes.Equal(wire, want) {
		t.Fatalf("wire % X\nwant % X", wire, want)
	}
}

func mustHexBytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestPrivacyNonceLayout pins MessagePrivacy.buildNonce: the session id
// big-endian, then MIC bytes 5..15; any MIC but 16 bytes is refused.
func TestPrivacyNonceLayout(t *testing.T) {
	t.Parallel()
	mic := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	n, err := PrivacyNonce(0xABCD, mic)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0xAB, 0xCD, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}; !bytes.Equal(n, want) {
		t.Errorf("nonce % X, want % X", n, want)
	}
	for _, l := range []int{15, 17} {
		if _, err := PrivacyNonce(1, make([]byte, l)); !errors.Is(err, ErrPrivacyMICShort) {
			t.Errorf("%d-byte MIC: %v", l, err)
		}
	}
}

func TestObfuscateRefusals(t *testing.T) {
	t.Parallel()
	if _, err := obfuscate(make([]byte, 15), 1, make([]byte, aesccm.TagSize), nil); !errors.Is(err, ErrPrivacyKeySource) {
		t.Errorf("short key: %v", err)
	}
	if _, err := obfuscate(make([]byte, 16), 1, make([]byte, 12), nil); !errors.Is(err, ErrPrivacyMICShort) {
		t.Errorf("short MIC: %v", err)
	}
	if _, err := ObfuscateGroupHeader(make([]byte, 16), 1, []byte{1, 2, 3}, make([]byte, 16)); err == nil {
		t.Error("3-byte header accepted")
	}
	if _, err := ObfuscateGroupHeader(make([]byte, 16), 1, make([]byte, 8), make([]byte, 15)); !errors.Is(err, ErrPrivacyMICShort) {
		t.Errorf("short ciphertext: %v", err)
	}
	if _, err := ObfuscateGroupHeader(make([]byte, 15), 1, make([]byte, 8), make([]byte, 16)); !errors.Is(err, ErrPrivacyKeySource) {
		t.Errorf("short privacy key: %v", err)
	}
}
