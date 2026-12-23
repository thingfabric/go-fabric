// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestResumeTakesARecordOfItsOwnFabricOnly: a record resumes under the identity
// of the fabric it names, and any other record gets the full handshake, or its
// peer would have a session on a fabric it proved nothing about
// (R2-C2-sec-0101). A resolver says which identity a fabric has. Without one
// the responder's own takes the records of its fabric index and those that name
// none; an identity without a fabric index, and no identity, take no record
// that names one (decision 517).
func TestResumeTakesARecordOfItsOwnFabricOnly(t *testing.T) {
	t.Parallel()
	const none = -1 // no identity
	for name, tc := range map[string]struct {
		identity int
		record   datatype.FabricIndex
		alone    bool // resumes without a resolver
		resolved bool // resumes with one
	}{
		"the same fabric":                {1, 1, true, true},
		"another fabric":                 {1, 2, false, false},
		"a record without an index":      {1, 0, true, false},
		"an identity without an index":   {0, 1, false, false},
		"neither has an index":           {0, 0, true, true},
		"no identity, a record with one": {none, 1, false, false},
	} {
		for resolver, want := range map[string]bool{"alone": tc.alone, "resolver": tc.resolved} {
			t.Run(name+"/"+resolver, func(t *testing.T) {
				t.Parallel()
				sigma1, secret, rid := buildValidSigma1WithResume(t)
				store := newStubStore()
				store.put(&ResumptionRecord{SharedSecret: secret, ResumptionID: rid, FabricIndex: tc.record})
				var identity *Identity
				if tc.identity != none {
					identity = newTestIdentity(t, 0xBBBB, 1, fabricIPK())
					identity.FabricIndex = datatype.FabricIndex(tc.identity)
				}
				cfg := ResponderConfig{SessionID: 0x2001, Resumption: store}
				if resolver == "alone" {
					cfg.Identity, cfg.Verifier = identity, testVerifier{}
				} else {
					cfg.Resolver = oneIdentityResolver{identity: identity, verifier: testVerifier{}}
				}
				responder := NewResponder(cfg)
				result, err := responder.ProcessSigma1(sigma1)
				if identity == nil {
					if !errors.Is(err, ErrSessionState) {
						t.Errorf("without an identity: %v, want ErrSessionState", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if result.IsResume() != want || (result.Sigma2 == nil) != want {
					t.Fatalf("resumed %v, a Sigma2 %v; want resumed %v", result.IsResume(), result.Sigma2 != nil, want)
				}
				fabric, ok := responder.Fabric()
				if !ok || fabric != identity.FabricIndex || result.FabricIndex != fabric {
					t.Errorf("answers under fabric %d (%v), the result says %d; want %d", fabric, ok, result.FabricIndex, identity.FabricIndex)
				}
			})
		}
	}
}
