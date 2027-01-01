// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/dcl"
)

// restartWithoutLedger starts a store over what the one before kept, its
// certificates included, while the ledger answers no query for revocation
// points.
func (d *dclCrlDates) restartWithoutLedger(t *testing.T, points ...dclCrlPoint) {
	t.Helper()
	d.serve(t, points...)
	d.unavailable(d.pointsPath())
}

// TestStoredCRLAnswersWithoutTheLedger: after a restart without an answer of
// the ledger the stored lists of the issuer answer, a list past its
// nextUpdate too. The ledger is asked again at each check, and its next answer
// counts.
func TestStoredCRLAnswersWithoutTheLedger(t *testing.T) {
	t.Parallel()
	for name, age := range map[string]dclCrlOptions{
		"current":             {},
		"past its nextUpdate": {thisUpdate: dclCrlAt(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)), nextUpdate: dclCrlAt(time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			point := d.point(t, age, dclCrlRevokedSerial)
			d.serve(t, point)
			d.want(t, true)
			d.restartWithoutLedger(t, point)
			d.want(t, true)
			if !d.log.hasMessage("dcl.revocation.stored_lists") {
				t.Error("no line says that the stored lists answer")
			}
			if dclCrlIsRevoked(t, d.s, d.paa.skid, dclCrlOtherRevoked, nil) {
				t.Error("a serial no list has is revoked")
			}
			before := d.f.hit(d.pointsPath())
			d.want(t, true)
			if d.f.hit(d.pointsPath()) != before+1 {
				t.Error("the ledger was not asked again")
			}
		})
	}
}

// TestNoStoredCRLWithoutTheLedger: without a stored list that passes the checks
// an issuer the ledger does not answer for has no known revocation.
func TestNoStoredCRLWithoutTheLedger(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, d *dclCrlDates, crls storedCRLs) []byte{
		"nothing stored": func(*testing.T, *dclCrlDates, storedCRLs) []byte { return nil },
		"an altered list": func(t *testing.T, _ *dclCrlDates, crls storedCRLs) []byte {
			t.Helper()
			for url, crl := range crls {
				crl.DER = slices.Clone(crl.DER)
				crl.DER[len(crl.DER)-1] ^= 1
				crls[url] = crl
			}
			return marshalCRLs(t, crls)
		},
		"a list without its signer": func(t *testing.T, _ *dclCrlDates, crls storedCRLs) []byte {
			t.Helper()
			plain := map[string][]byte{}
			for url, crl := range crls {
				plain[url] = crl.DER
			}
			return marshalCRLs(t, plain)
		},
		"a signer that is not trusted": func(t *testing.T, _ *dclCrlDates, crls storedCRLs) []byte {
			t.Helper()
			other := dclCrlIssue(t, "Untrusted PAA", dclCrlIssueOptions{ca: true})
			for url, crl := range crls {
				crl.Signer.Certificate = pemEncode(other.der)
				crl.DER = dclCrlBy(t, other.crlSigner(), dclCrlOptions{}, dclCrlRevokedSerial)
				crls[url] = crl
			}
			return marshalCRLs(t, crls)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			point := d.point(t, dclCrlOptions{}, dclCrlRevokedSerial)
			d.serve(t, point)
			d.want(t, true)
			akid := hexUpper(d.paa.skid)
			b, err := d.opts.CRLStore.Get(t.Context(), dcl.CRLRecords, akid)
			if err != nil {
				t.Fatal(err)
			}
			var crls storedCRLs
			if err := json.Unmarshal(b, &crls); err != nil {
				t.Fatal(err)
			}
			if err := d.opts.CRLStore.Set(t.Context(), dcl.CRLRecords, akid, change(t, d, crls)); err != nil {
				t.Fatal(err)
			}
			d.restartWithoutLedger(t, point)
			d.want(t, false)
		})
	}
}

// TestLedgerWithoutPointsClearsStoredCRLs: that the ledger has no points for an
// issuer is an answer, and the stored lists go with it.
func TestLedgerWithoutPointsClearsStoredCRLs(t *testing.T) {
	t.Parallel()
	d := newDclCrlDates(t)
	point := d.point(t, dclCrlOptions{}, dclCrlRevokedSerial)
	d.serve(t, point)
	d.want(t, true)
	d.serve(t, point)
	d.f.route(d.pointsPath(), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":5,"message":"not found","details":[]}`))
	})
	d.want(t, false)
	d.restartWithoutLedger(t, point)
	d.want(t, false)
}

// TestStoredCRLsBounded: the stored lists used without the ledger are bounded
// as the points of a lookup are.
func TestStoredCRLsBounded(t *testing.T) {
	t.Parallel()
	d := newDclCrlDates(t)
	point := d.point(t, dclCrlOptions{}, dclCrlRevokedSerial)
	d.serve(t, point)
	d.want(t, true)
	crls, ok := d.s.revocations.records.load(t.Context(), hexUpper(d.paa.skid))
	if !ok || len(crls) != 1 {
		t.Fatalf("%d lists stored", len(crls))
	}
	for crl := range maps.Values(maps.Clone(crls)) {
		for i := range maxCRLPointsPerIssuer + 1 {
			crls[fmt.Sprintf("https://crl.test/%03d", i)] = crl
		}
	}
	if err := d.opts.CRLStore.Set(t.Context(), dcl.CRLRecords, hexUpper(d.paa.skid), marshalCRLs(t, crls)); err != nil {
		t.Fatal(err)
	}
	d.restartWithoutLedger(t, point)
	lookup, err := d.s.revocations.fetch(t.Context(), hexUpper(d.paa.skid))
	if err != nil || len(lookup.entries) != maxCRLPointsPerIssuer || lookup.complete {
		t.Fatalf("%d lists used, complete %v, %v; want %d", len(lookup.entries), lookup.complete, err, maxCRLPointsPerIssuer)
	}
}

func marshalCRLs(t *testing.T, crls any) []byte {
	t.Helper()
	b, err := json.Marshal(crls)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
