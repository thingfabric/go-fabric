// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestAttestationAuthority: a device under an authority that is none of the
// CSA's commissions with a store that has the authority's root, of the kind the
// mode asks for, and is refused by one that has not, or that does not know the
// signer of its declaration.
func TestAttestationAuthority(t *testing.T) {
	t.Parallel()
	const (
		noRoot = iota
		testRoot
		productionRoot
	)
	for _, tc := range []struct {
		name   string
		mode   attestation.TrustMode
		root   int
		signer bool
		check  attestation.Check // the refusal; "" commissions
	}{
		{"production, no root", attestation.Production, noRoot, true, attestation.PaaNotTrusted},
		{"production, a test root", attestation.Production, testRoot, true, attestation.TrustedAsTestCertificate},
		{"production, a production root", attestation.Production, productionRoot, true, ""},
		{"production, an unknown signer", attestation.Production, productionRoot, false, attestation.CdSignerUnknown},
		{"development, no root", attestation.Development, noRoot, true, attestation.PaaNotTrusted},
		{"development, a test root", attestation.Development, testRoot, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			site := fabrictest.NewSite(t, fabrictest.Options{})
			authority := site.NewAttestationAuthority()
			dev := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
				cfg.Attestation = authority.Material(cfg.ProductDescription.VendorID, cfg.ProductDescription.ProductID)
			}})
			trust, err := controller.Trust(tc.mode, controller.TrustOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var store attestation.PAAStore = trust
			if tc.signer {
				store = authority.TrustSigner(trust)
			}
			// The root is added after the store is wrapped: a program adds
			// one while its controller runs.
			if tc.root != noRoot {
				if got, err := trust.AddPAA(t.Context(), authority.PAA(), tc.root == productionRoot); err != nil || got != attestation.PAAAdded {
					t.Fatalf("AddPAA = %v, %v", got, err)
				}
			}
			c := site.AddController(fabrictest.ControllerOptions{Attestation: store})
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			_, err = c.Commission(ctx, dev, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
				o.OnAttestationFailure = attestation.Policy{}
			}})
			if tc.check == "" {
				if err != nil {
					t.Fatalf("Commission: %v", err)
				}
				return
			}
			var refused *attestation.Error
			if errors.As(err, &refused) {
				if refused.Check != tc.check {
					t.Fatalf("Commission = %v, want %s", err, tc.check)
				}
				return
			}
			// An error finding, which the policy refused.
			if err == nil || !strings.Contains(err.Error(), "rejected by policy") {
				t.Fatalf("Commission = %v, want %s", err, tc.check)
			}
		})
	}
}
