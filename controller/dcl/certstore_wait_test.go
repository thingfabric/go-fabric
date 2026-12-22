// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/dcl"
)

// noLedger is a ledger nobody reaches.
type noLedger struct{}

func (noLedger) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no ledger")
}

// TestPAALookupWaitIsBounded holds R2-C2-conc-1904: PAA waits for a running
// update only up to attestationLookupTimeout when a stored certificate needs
// its self-heal, or until the caller's context ends when that is sooner, and
// then answers with the stored bytes.
func TestPAALookupWaitIsBounded(t *testing.T) {
	t.Parallel()
	pki := newTestPKI(t) // its certificates are of the wall clock's time
	damaged := []byte{0x30, 0x03, 0x02, 0x01, 0x01}
	for name, c := range map[string]struct{ callers, want time.Duration }{
		"the store's bound":  {0, attestationLookupTimeout},
		"the caller's bound": {time.Second, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := openStore(t, CertificateOptions{Client: &dcl.Client{HTTPClient: &http.Client{Transport: noLedger{}}}, UpdateInterval: -1})
				id := pki.paa.skidHex()
				s.storeCertificate(id, damaged, CertificateMetadata{SubjectKeyID: id, IsProduction: true, Kind: KindPAA}, true)
				s.fetching <- struct{}{} // an update in flight
				defer s.unlockFetch()
				ctx := t.Context()
				if c.callers > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, c.callers)
					defer cancel()
				}
				began := time.Now()
				p, ok := s.PAA(ctx, pki.paa.skid())
				if waited := time.Since(began); waited != c.want || !ok || !bytes.Equal(p.DER, damaged) {
					t.Errorf("PAA = %x, %v after %v; want the stored bytes after %v", p.DER, ok, waited, c.want)
				}
			})
		})
	}
}
