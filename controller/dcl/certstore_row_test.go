// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// duringRequest runs do in front of every request.
type duringRequest struct {
	http.RoundTripper
	do func()
}

func (d *duringRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.do != nil {
		d.do()
	}
	return d.RoundTripper.RoundTrip(r)
}

// TestPAAIsOneRow: what PAA answers — the bytes, the production flag and the
// time they were fetched — is one row of the store as it stands after the
// re-fetch of a certificate that no longer parses: a row replaced meanwhile
// answers whole, one dropped meanwhile is not in the store.
func TestPAAIsOneRow(t *testing.T) {
	t.Parallel()
	genuine := mint(t, certSpec{cn: "Test PAA", vid: new(datatype.VendorID(0xFFF1)), ca: true, noAKID: true}, nil)
	other := mint(t, certSpec{cn: "Test PAA", vid: new(datatype.VendorID(0xFFF1)), ca: true, noAKID: true, skid: genuine.skid()}, nil)
	id := genuine.skidHex()
	then := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	for name, tc := range map[string]struct {
		meanwhile  func(s *CertificateStore)
		ok         bool
		production bool
	}{
		"replaced": {ok: true, production: true, meanwhile: func(s *CertificateStore) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.index[id] = storedCertificate{CertificateMetadata: CertificateMetadata{
				SubjectKeyID: id, IsProduction: true, Kind: KindPAA, IsRoot: true, FetchedAt: then,
			}, DER: other.der}
		}},
		"dropped": {meanwhile: func(s *CertificateStore) {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.index, id)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeDCL(t) // lists no root: the re-fetch finds nothing
			client := f.client()
			hook := &duringRequest{RoundTripper: client.HTTPClient.Transport}
			client.HTTPClient.Transport = hook
			s := openStore(t, CertificateOptions{Client: client, TestClient: client, Clock: newManualClock()})
			s.storeCertificate(id, genuine.der, CertificateMetadata{SubjectKeyID: id, Kind: KindPAA, IsRoot: true}, false)
			dclCertSvcCorrupt(s, id)
			hook.do = func() { tc.meanwhile(s) }

			p, ok := s.PAA(context.Background(), genuine.skid())
			if ok != tc.ok || p.Production != tc.production {
				t.Fatalf("PAA = production %v, %v; want %v, %v", p.Production, ok, tc.production, tc.ok)
			}
			if ok && (!bytes.Equal(p.DER, other.der) || !p.FetchedAt.Equal(then)) {
				t.Errorf("PAA carries the bytes of one row (%d) and the metadata of another (%v)", len(p.DER), p.FetchedAt)
			}
			if !ok && p.DER != nil {
				t.Error("bytes for a certificate that is not in the store")
			}
		})
	}
}

// TestPAAMetadata: a production root answers as one with its fetch time, a
// test root as none, an unknown identifier not at all.
func TestPAAMetadata(t *testing.T) {
	t.Parallel()
	prod := mint(t, certSpec{cn: "Prod PAA", ca: true, noAKID: true}, nil)
	test := mint(t, certSpec{cn: "Test PAA", ca: true, noAKID: true}, nil)
	clock := newManualClock()
	s := openStore(t, CertificateOptions{Clock: clock})
	for _, c := range []struct {
		cert       testCert
		production bool
	}{{prod, true}, {test, false}} {
		id := c.cert.skidHex()
		s.storeCertificate(id, c.cert.der, CertificateMetadata{SubjectKeyID: id, IsProduction: c.production, Kind: KindPAA, IsRoot: true, FetchedAt: clock.Now()}, c.production)
		p, ok := s.PAA(context.Background(), c.cert.skid())
		if !ok || p.Production != c.production || !p.FetchedAt.Equal(clock.Now()) || !bytes.Equal(p.DER, c.cert.der) {
			t.Errorf("PAA(production %v) = production %v, fetched %v, %v", c.production, p.Production, p.FetchedAt, ok)
		}
	}
	if p, ok := s.PAA(context.Background(), []byte{1, 2, 3}); ok || p.Production || p.DER != nil {
		t.Errorf("an unknown identifier answered %+v", p)
	}
}
