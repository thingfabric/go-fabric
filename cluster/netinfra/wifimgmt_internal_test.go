// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netinfra

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestReplacedPassphraseIsZeroed: a passphrase that a new one replaces is
// zeroed, as ClearNetworkCredentials zeroes it.
func TestReplacedPassphraseIsZeroed(t *testing.T) {
	s, err := NewWiFiManagement(WiFiManagementConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNetworkCredentials(context.Background(), []byte("home"), []byte("passphrase-1")); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	old := s.passphrase
	s.mu.Unlock()
	if err := s.SetNetworkCredentials(context.Background(), []byte("home"), []byte("passphrase-2")); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(old, make([]byte, len(old))) {
		t.Fatalf("the replaced passphrase is still %q", old)
	}
}
