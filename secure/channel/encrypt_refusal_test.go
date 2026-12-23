// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package channel

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/transport/message"
)

// TestEncryptRefusesHeadersMatterJSDoesNotEncode holds Encrypt, which binds
// its AAD to the header it is given, to matter.js's packet encoder
// (MessageCodec.ts at effbe2151): a header with Message Extensions is not
// encoded (encodePacket :451-456, :452-454), nor a group-session header
// without its destination group id and source node id (encodePacketHeader
// :483-516, :492-499). Nothing is sealed for either.
func TestEncryptRefusesHeadersMatterJSDoesNotEncode(t *testing.T) {
	t.Parallel()
	aCfg, _ := aliceBobConfigs()
	s, err := New(aCfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		hdr  message.Header
		want error
	}{
		{"message extensions", message.Header{SessionID: 0x1234, HasExtension: true, MessageExtension: []byte{1}}, message.ErrEncodeExtensions},
		{"group without destination group", message.Header{SessionID: 0x1234, SessionType: message.SessionGroup, HasSourceNodeID: true, SourceNodeID: 1}, message.ErrGroupHeader},
	} {
		hdr := c.hdr
		if out, err := s.Encrypt(&hdr, []byte("x")); !errors.Is(err, c.want) || out != nil {
			t.Errorf("%s: %v, %v; want %v", c.name, out, err, c.want)
		}
	}
}

// TestFailedEncryptBurnsItsCounter: a counter taken for a message that is
// not sealed after all is not handed out again, so no nonce can be used
// twice under the key.
func TestFailedEncryptBurnsItsCounter(t *testing.T) {
	t.Parallel()
	aCfg, _ := aliceBobConfigs()
	alice, err := New(aCfg)
	if err != nil {
		t.Fatal(err)
	}
	seal := func(hdr *message.Header) error { _, err := alice.Encrypt(hdr, []byte("x")); return err }
	var first, failed, next message.Header
	if err := seal(&first); err != nil {
		t.Fatal(err)
	}
	failed.HasExtension, failed.MessageExtension = true, []byte{1}
	if err := seal(&failed); !errors.Is(err, message.ErrEncodeExtensions) {
		t.Fatalf("a header with extensions: %v", err)
	}
	if err := seal(&next); err != nil {
		t.Fatal(err)
	}
	if next.MessageCounter != first.MessageCounter+2 {
		t.Errorf("counters %d and %d around a failed Encrypt, want one left out", first.MessageCounter, next.MessageCounter)
	}
}
