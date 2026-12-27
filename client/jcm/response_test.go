// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jcm_test

import (
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestDecodeSignVIDVerificationResponse: the answer of a peer to
// SignVIDVerificationRequest is taken only with an index a fabric has, a
// binding version and a signature; one that is refused leaves nothing.
func TestDecodeSignVIDVerificationResponse(t *testing.T) {
	t.Parallel()
	sig := make([]byte, 64)
	for name, c := range map[string]struct {
		r  opcreds.SignVidVerificationResponse
		ok bool
	}{
		"whole":        {opcreds.SignVidVerificationResponse{FabricIndex: 1, FabricBindingVersion: 1, Signature: sig}, true},
		"index 254":    {opcreds.SignVidVerificationResponse{FabricIndex: 254, FabricBindingVersion: 1, Signature: sig}, true},
		"index 0":      {opcreds.SignVidVerificationResponse{FabricBindingVersion: 1, Signature: sig}, false},
		"index 255":    {opcreds.SignVidVerificationResponse{FabricIndex: 255, FabricBindingVersion: 1, Signature: sig}, false},
		"version 0":    {opcreds.SignVidVerificationResponse{FabricIndex: 1, Signature: sig}, false},
		"no signature": {opcreds.SignVidVerificationResponse{FabricIndex: 1, FabricBindingVersion: 1}, false},
	} {
		enc := tlv.NewEncoder()
		c.r.EncodeTLV(enc, tlv.AnonymousTag())
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		got, err := jcm.DecodeSignVIDVerificationResponse(spec.Received(n, spec.InResponse))
		want := datatype.FabricIndex(0)
		if c.ok {
			want = c.r.FabricIndex
		}
		if (err == nil) != c.ok || got.FabricIndex != want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if _, err := jcm.DecodeSignVIDVerificationResponse(spec.Node{El: tlv.Element{Type: tlv.TypeNull}}); err == nil {
		t.Error("a null was taken for a response")
	}
}
