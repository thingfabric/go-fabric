// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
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

// TestPartlyReadAnswersBoundTheStoredCRLs: answers that are never read in full
// collect no endless number of lists. Those that are past their date go, the one
// out of date for longest first; one that is in date stays, whatever the number.
func TestPartlyReadAnswersBoundTheStoredCRLs(t *testing.T) {
	t.Parallel()
	other := uint16(0xFFF2)
	for name, inDate := range map[string]int{"most are out of date": 3, "too many are in date": maxCRLPointsPerIssuer + 5} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			points := []dclCrlPoint{d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(2), nextUpdate: d.daysAgo(-2)}, dclCrlRevokedSerial), d.point(t, dclCrlOptions{})}
			points[1].vid = &other
			d.serve(t, points...)
			d.want(t, true)
			akid := hexUpper(d.paa.skid)
			crls, ok := d.s.revocations.records.load(t.Context(), akid)
			if !ok || len(crls) != 2 {
				t.Fatalf("%d lists stored", len(crls))
			}
			crls = maps.Clone(crls)
			signer := slices.Collect(maps.Values(crls))[0].Signer
			add := func(name string, n int, o dclCrlOptions) {
				for i := range n {
					crls[fmt.Sprintf("https://crl.test/%s/%03d", name, i)] = storedCRL{DER: d.crl(t, o), Signer: signer}
				}
			}
			add("current", inDate, dclCrlOptions{thisUpdate: d.daysAgo(9), nextUpdate: d.daysAgo(-9)})
			add("older", 20, dclCrlOptions{thisUpdate: d.daysAgo(90), nextUpdate: d.daysAgo(80)})
			add("old", maxCRLPointsPerIssuer, dclCrlOptions{thisUpdate: d.daysAgo(90), nextUpdate: d.daysAgo(70)})
			if err := d.opts.CRLStore.Set(t.Context(), dcl.CRLRecords, akid, marshalCRLs(t, crls)); err != nil {
				t.Fatal(err)
			}
			d.serve(t, points...)
			d.unknownVersions(t, 0)
			d.want(t, true)
			left, _ := d.s.revocations.records.load(t.Context(), akid)
			count := map[string]int{}
			for url := range left {
				count[strings.TrimPrefix(path.Dir(url), "https:/crl.test/")]++
			}
			if count["current"] != inDate || count["older"] != 0 || len(left) > max(maxCRLPointsPerIssuer, inDate+1)+1 {
				t.Errorf("%d lists left: %v", len(left), count)
			}
		})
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

const pointsObject = "pkiRevocationDistributionPointsByIssuerSubjectKeyID"

// unknownVersions publishes the ledger's answer for the issuer again, its i-th
// points with a schema version this module does not know.
func (d *dclCrlDates) unknownVersions(t *testing.T, i ...int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, d.f.url(d.pointsPath()), http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := d.f.client().HTTPClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var answer map[string]struct {
		Points        []map[string]any `json:"points"`
		SchemaVersion int              `json:"schemaVersion"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	for _, n := range i {
		answer[pointsObject].Points[n]["schemaVersion"] = 1
	}
	d.f.json(d.pointsPath(), http.StatusOK, answer)
}

// TestUnreadableAnswerKeepsStoredCRLs: an answer of the ledger this module
// cannot read, or reads in part, takes no known revocation back, neither in the
// process that knew it nor after a restart. The points it can read count, the
// ledger is asked again at each check, and an answer that is read in full
// decides alone.
func TestUnreadableAnswerKeepsStoredCRLs(t *testing.T) {
	t.Parallel()
	other := uint16(0xFFF2)
	for name, tc := range map[string]struct {
		change func(t *testing.T, d *dclCrlDates)
		// otherRead says that the second point is read, and its new list with it.
		otherRead bool
	}{
		"no point of a known version": {change: func(t *testing.T, d *dclCrlDates) {
			t.Helper()
			d.unknownVersions(t, 0, 1)
		}},
		"one point of an unknown version": {change: func(t *testing.T, d *dclCrlDates) {
			t.Helper()
			d.unknownVersions(t, 0)
		}, otherRead: true},
		"no object": {change: func(_ *testing.T, d *dclCrlDates) {
			d.f.json(d.pointsPath(), http.StatusOK, map[string]any{})
		}},
		"no list": {change: func(_ *testing.T, d *dclCrlDates) {
			d.f.json(d.pointsPath(), http.StatusOK, map[string]any{pointsObject: map[string]any{"schemaVersion": 0}})
		}},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %t", name, restart), func(t *testing.T) {
				t.Parallel()
				d := newDclCrlDates(t)
				points := []dclCrlPoint{
					d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(2)}, dclCrlRevokedSerial),
					d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(2)}),
				}
				points[1].vid = &other
				d.serve(t, points...)
				d.want(t, true)
				if restart {
					d.serve(t, points...)
				} else {
					d.clock.advance(revocationLifetime)
				}
				d.f.bytes("/1.crl", d.crl(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlOtherRevoked))
				tc.change(t, d)
				for range 3 {
					before := d.f.hit(d.pointsPath())
					d.want(t, true)
					if got := dclCrlIsRevoked(t, d.s, d.paa.skid, dclCrlOtherRevoked, nil); got != tc.otherRead {
						t.Fatalf("revoked by the second list %t, want %t", got, tc.otherRead)
					}
					if d.f.hit(d.pointsPath()) != before+2 {
						t.Fatal("the ledger was not asked again")
					}
				}
				d.s.revocations.records.awaitSaved(t.Context())
				if stored, ok := d.s.revocations.records.load(t.Context(), hexUpper(d.paa.skid)); !ok || len(stored) != 2 {
					t.Fatalf("%d lists stored, want both", len(stored))
				}
				// An answer without points, read in full.
				d.f.json(d.pointsPath(), http.StatusOK, map[string]any{pointsObject: map[string]any{"schemaVersion": 0, "points": []any{}}})
				d.want(t, false)
				if stored, ok := d.s.revocations.records.load(t.Context(), hexUpper(d.paa.skid)); !ok || len(stored) != 0 {
					t.Fatalf("%d lists stored after an answer without points", len(stored))
				}
			})
		}
	}
}

// TestPartlyReadAnswerWithoutTheStore: what the process knew of a point it
// cannot read any more holds although the store gives nothing, and is not
// collected anew with each lookup.
func TestPartlyReadAnswerWithoutTheStore(t *testing.T) {
	t.Parallel()
	other := uint16(0xFFF2)
	d := newDclCrlDates(t)
	points := []dclCrlPoint{d.point(t, dclCrlOptions{}, dclCrlRevokedSerial), d.point(t, dclCrlOptions{})}
	points[1].vid = &other
	d.serve(t, points...)
	d.want(t, true)
	akid := hexUpper(d.paa.skid)
	if err := d.opts.CRLStore.Delete(t.Context(), dcl.CRLRecords, akid); err != nil {
		t.Fatal(err)
	}
	d.clock.advance(revocationLifetime)
	d.unknownVersions(t, 0)
	for range 3 {
		d.want(t, true)
	}
	if n := len(d.s.revocations.last[akid].entries); n != 2 {
		t.Fatalf("%d lists in the lookup, want 2", n)
	}
}
