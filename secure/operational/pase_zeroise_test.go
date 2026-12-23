// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/transport/message"
)

// TestPASEKeyMaterialIsOverwritten: the bytes a PASE session's keys and its
// attestation challenge are cut from are overwritten once the entry has copies
// of its own, which still work; the caller's shared secret stays as it is
// (review II, R2-P0-rv-B03).
func TestPASEKeyMaterialIsOverwritten(t *testing.T) {
	t.Parallel()
	m := NewManager()
	keys := bytes.Repeat([]byte{0x5A}, paseKeyMaterial)
	copy(keys[32:], bytes.Repeat([]byte{0xA5}, 16))
	e, err := m.paseEntry(PASESession{PeerSessionID: 7}, keys)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(keys, make([]byte, paseKeyMaterial)) {
		t.Errorf("the key material is still readable: % x", keys)
	}
	if !bytes.Equal(e.attestationChallenge, bytes.Repeat([]byte{0xA5}, 16)) {
		t.Errorf("the attestation challenge went with it: % x", e.attestationChallenge)
	}
	if _, err := e.session.Encrypt(&message.Header{SessionID: 7}, []byte{1}); err != nil {
		t.Errorf("the session went with it: %v", err)
	}

	stake, err := m.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{0x11}, 16)
	if _, err := m.OpenFromPase(stake, PASESession{SharedSecret: secret}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secret, bytes.Repeat([]byte{0x11}, 16)) {
		t.Error("the caller's shared secret was changed")
	}
}
