// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/secure/attestation"
)

// TestVendorBindingBytes holds the bytes a vendor id verification signs, with
// and without a statement, and the refusal of an input of another length.
func TestVendorBindingBytes(t *testing.T) {
	t.Parallel()
	binding := attestation.VendorBinding{RootPublicKey: bytes.Repeat([]byte{0x04}, 65), FabricID: 0x0102030405060708, VendorID: 0xFFF1}
	client, session := bytes.Repeat([]byte{0xC1}, 32), bytes.Repeat([]byte{0xA7}, 16)
	message := "01" + strings.Repeat("04", 65) + "0102030405060708" + "fff1"
	tbs := "01" + strings.Repeat("c1", 32) + strings.Repeat("a7", 16) + "2a" + message

	if got, err := binding.Message(); err != nil || hex.EncodeToString(got) != message {
		t.Errorf("Message = %x, %v; want %s", got, err, message)
	}
	for _, statement := range []string{"", strings.Repeat("21", 85)} {
		raw, _ := hex.DecodeString(statement)
		if got, err := binding.ToBeSigned(client, session, 42, raw); err != nil || hex.EncodeToString(got) != tbs+statement {
			t.Errorf("ToBeSigned with a statement of %d bytes = %x, %v; want %s", len(raw), got, err, tbs+statement)
		}
	}
	short := attestation.VendorBinding{RootPublicKey: make([]byte, 64), FabricID: 1, VendorID: 1}
	for name, err := range map[string]error{
		"a short client challenge":  errOf(binding.ToBeSigned(client[:31], session, 1, nil)),
		"a short session challenge": errOf(binding.ToBeSigned(client, session[:15], 1, nil)),
		"a short root key":          errOf(short.ToBeSigned(client, session, 1, nil)),
		"a short root key, alone":   errOf(short.Message()),
	} {
		if !errors.Is(err, attestation.ErrVendorBinding) {
			t.Errorf("%s: %v, want ErrVendorBinding", name, err)
		}
	}
}

func errOf(_ []byte, err error) error { return err }
