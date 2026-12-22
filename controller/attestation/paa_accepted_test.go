// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation_test

import (
	"crypto/x509"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/dcl"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// TestWhichPAAIsAccepted: what the validation makes of a chain by the root it
// ends in and by how the store of the ledger's certificates holds that root.
func TestWhichPAAIsAccepted(t *testing.T) {
	t.Parallel()
	cdRootDER, cdRootID := cdRootCertificate(t)
	root, err := x509.ParseCertificate(secattestation.TestPAAFFF1Cert)
	if err != nil {
		t.Fatal(err)
	}
	const (
		accepted = "accepted"
		asTest   = "accepted as a test root"
		refused  = "the finding TrustedAsTestCertificate"
		unknown  = "PaaNotTrusted"
	)
	for _, c := range []struct {
		name       string
		options    dcl.CertificateOptions
		der        []byte // the root the store holds, nil for none
		production bool
		akid       []byte
		want       string
	}{
		{"a production root", dcl.CertificateOptions{}, root.Raw, true, nil, accepted},
		{"a production root where test roots are accepted", acceptsTestRoots(), root.Raw, true, nil, accepted},
		{"a test root", dcl.CertificateOptions{}, root.Raw, false, nil, refused},
		{"a test root where test roots are fetched", dcl.CertificateOptions{FetchTestCertificates: true}, root.Raw, false, nil, asTest},
		{"a test root where test roots are accepted", acceptsTestRoots(), root.Raw, false, nil, asTest},
		{"a test root where test roots are fetched and refused", refusesTestRoots(), root.Raw, false, nil, refused},
		{"no root", dcl.CertificateOptions{}, nil, false, nil, unknown},
		{"no root where test roots are accepted", acceptsTestRoots(), nil, false, nil, unknown},
		{"the CSA CD root as a production root", dcl.CertificateOptions{}, cdRootDER, true, cdRootID, unknown},
		{"the CSA CD root as an accepted test root", acceptsTestRoots(), cdRootDER, false, cdRootID, unknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			store, err := dcl.OpenCertificateStore(t.Context(), c.options) // without a client: nothing is fetched
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.Close)
			if c.der != nil {
				if added, err := store.AddCertificate(t.Context(), c.der, dcl.KindPAA, c.production); !added || err != nil {
					t.Fatalf("AddCertificate: %v, %v", added, err)
				}
			}
			s := defaultSpec()
			s.paiAKID = c.akid
			f := newFixture(t, s, defaultCD())
			f.ctx.Store = store
			result, err := attestation.Validate(t.Context(), f.ctx, f.data)
			var got string
			var failure *attestation.Error
			switch {
			case errors.As(err, &failure):
				got = string(failure.Check)
			case err != nil:
				t.Fatal(err)
			case result.TestPAA:
				got = asTest
			default:
				got = accepted
			}
			for _, fd := range result.Findings {
				if fd.Check == attestation.TrustedAsTestCertificate && strings.HasPrefix(fd.Message, "The root ") {
					got = refused
				}
			}
			if got != c.want {
				t.Errorf("%s (%v), want %s", got, err, c.want)
			}
		})
	}
}

func acceptsTestRoots() dcl.CertificateOptions {
	return dcl.CertificateOptions{TestCertificates: dcl.TestCertificatesAccepted}
}

func refusesTestRoots() dcl.CertificateOptions {
	return dcl.CertificateOptions{FetchTestCertificates: true, TestCertificates: dcl.TestCertificatesRefused}
}
