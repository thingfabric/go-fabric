// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestSealRefusesSecuredExtensions holds the client's one framing path to
// matter.js encodePayload (MessageCodec.ts:440-449 at 2fc8945be), which
// encodes no Secured Extensions (:441-443): the protocol header is refused
// before anything is sealed, and nothing is sent.
func TestSealRefusesSecuredExtensions(t *testing.T) {
	t.Parallel()
	m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
	s, _ := newSecurePair(t, m, 0x0101, false)
	proto := message.ProtocolHeader{Initiator: true, HasSecuredExt: true, SecuredExtension: []byte{1}}
	if _, _, err := m.seal(s, proto, nil, 0); !errors.Is(err, message.ErrEncodeSecuredExtensions) {
		t.Fatalf("seal: %v, want ErrEncodeSecuredExtensions", err)
	}
	conn.none(t)
}
