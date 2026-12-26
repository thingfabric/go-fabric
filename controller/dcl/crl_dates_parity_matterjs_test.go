// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

// A port of describe("issue dates") of matter.js
// packages/protocol/test/dcl/DclCrlAuthenticationTest.ts:725-1162 at
// 2fc8945be: when a lookup is made again, which of two CRLs of a distribution
// point is used, what is stored for an issuer and what is reported.

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

// dclCrlDates is the fixture of the group: one ledger, clock and log, over
// which restart starts one store after another.
type dclCrlDates struct {
	f     *fakeDCL
	clock *manualClock
	log   *logRecorder
	opts  CertificateOptions
	paa   dclCrlIssued
	s     *CertificateStore
}

func newDclCrlDates(t *testing.T) *dclCrlDates {
	t.Helper()
	d := &dclCrlDates{f: newFakeDCL(t), clock: newManualClock(), log: &logRecorder{}}
	d.paa = dclCrlIssue(t, "Test PAA", dclCrlIssueOptions{ca: true})
	d.opts = CertificateOptions{Clock: d.clock, Logger: slog.New(d.log)}
	return d
}

// serve starts a store that trusts the PAA, over the ledger's points, in place
// of the one before.
func (d *dclCrlDates) serve(t *testing.T, points ...dclCrlPoint) {
	t.Helper()
	if d.s != nil {
		d.s.Close()
	}
	d.s = dclCrlServeWith(t, d.f, d.opts, d.paa.skid, points, dclCrlPAA(d.paa.der))
}

// daysAgo is daysAgo(days) (DclCrlAuthenticationTest.ts:730 at 2fc8945be).
func (d *dclCrlDates) daysAgo(days int) dclCrlTime {
	return dclCrlAt(d.clock.Now().Add(-time.Duration(days) * 24 * time.Hour))
}

// point is the PAA's distribution point with a CRL of its own signing.
func (d *dclCrlDates) point(t *testing.T, o dclCrlOptions, serials ...string) dclCrlPoint {
	t.Helper()
	return dclCrlPoint{signer: d.paa.der, isPAA: true, crl: d.crl(t, o, serials...)}
}

func (d *dclCrlDates) crl(t *testing.T, o dclCrlOptions, serials ...string) []byte {
	t.Helper()
	if serials == nil {
		serials = []string{}
	}
	return dclCrlBy(t, d.paa.crlSigner(), o, serials...)
}

func (d *dclCrlDates) revoked(t *testing.T) bool {
	t.Helper()
	return dclCrlIsRevoked(t, d.s, d.paa.skid, dclCrlRevokedSerial, nil)
}

func (d *dclCrlDates) want(t *testing.T, want bool) {
	t.Helper()
	dclCrlWant(t, d.revoked(t), want)
}

func (d *dclCrlDates) pointsPath() string {
	return "/dcl/pki/revocation-points/" + hexUpper(d.paa.skid)
}

// unavailable answers a path of the ledger with 503.
func (d *dclCrlDates) unavailable(path string) {
	d.f.route(path, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
}

// TestDclCrlAuthenticationLookupAge: the cases of the group on when a lookup
// is made again and what answers while it cannot be.
func TestDclCrlAuthenticationLookupAge(t *testing.T) {
	t.Parallel()

	t.Run("downloads the CRL again after an hour although it is looked up every 30 minutes", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(2)}))
		d.want(t, false)
		d.f.bytes("/0.crl", d.crl(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
		var answers []bool
		for range 3 {
			d.clock.advance(30 * time.Minute)
			answers = append(answers, d.revoked(t))
		}
		if want := []bool{false, true, true}; !slices.Equal(answers, want) {
			t.Fatalf("revoked after 30, 60 and 90 minutes: %v, want %v", answers, want)
		}
	})

	t.Run("answers from the cached lookup when the lookup made after an hour fails", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{}, dclCrlRevokedSerial))
		d.want(t, true)
		d.unavailable(d.pointsPath())
		d.clock.advance(30 * time.Minute)
		d.want(t, true)
		before := d.f.hit(d.pointsPath())
		d.clock.advance(40 * time.Minute)
		var wg sync.WaitGroup
		answers := make([]bool, 2)
		for i := range answers {
			wg.Go(func() {
				answers[i], _ = d.s.IsRevoked(context.Background(), d.paa.skid, []byte{0x01, 0xAB}, nil)
			})
		}
		wg.Wait()
		if !answers[0] || !answers[1] {
			t.Fatalf("two checks at once: %v, want both revoked", answers)
		}
		if d.f.hit(d.pointsPath()) <= before {
			t.Fatal("the ledger was not asked again after the hour")
		}
		d.clock.advance(10 * time.Minute)
		d.want(t, true)
	})

	t.Run("answers from the newest partial lookup when a later lookup fails", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		at := func(path string, o dclCrlOptions, serials ...string) dclCrlPoint {
			o.distributionPoints = []string{d.f.url(path)}
			p := d.point(t, o, serials...)
			p.path = path
			return p
		}
		d.serve(t, at("/a.crl", dclCrlOptions{thisUpdate: d.daysAgo(2)}), at("/b.crl", dclCrlOptions{}, dclCrlOtherRevoked))
		d.unavailable("/b.crl")
		d.want(t, false)

		d.f.bytes("/a.crl", at("/a.crl", dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial).crl)
		d.want(t, true)

		d.unavailable(d.pointsPath())
		d.want(t, true)
	})
}

// TestRevocationForgetsADeletedIssuer: with an issuer's certificate the last
// lookup goes too, so it no longer answers for a ledger that fails
// (deleteCertificate, DclCertificateService.ts:912-933 at 2fc8945be).
func TestRevocationForgetsADeletedIssuer(t *testing.T) {
	t.Parallel()
	d := newDclCrlDates(t)
	d.serve(t, d.point(t, dclCrlOptions{}, dclCrlRevokedSerial))
	d.want(t, true)
	d.unavailable(d.pointsPath())
	d.clock.advance(time.Hour)
	d.want(t, true)
	d.s.DeleteCertificate(t.Context(), hexUpper(d.paa.skid))
	d.want(t, false)
}
