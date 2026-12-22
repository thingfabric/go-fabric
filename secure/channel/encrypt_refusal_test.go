// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
		if out, err := s.Encrypt(&hdr, hdr.SecurityFlags(), []byte("x")); !errors.Is(err, c.want) || out != nil {
			t.Errorf("%s: %v, %v; want %v", c.name, out, err, c.want)
		}
	}
}
