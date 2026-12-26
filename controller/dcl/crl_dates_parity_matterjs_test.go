// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

// A port of describe("issue dates") of matter.js
// packages/protocol/test/dcl/DclCrlAuthenticationTest.ts:725-1162 at
// 2fc8945be: when a lookup is made again, which of two CRLs of a distribution
// point is used, what is stored for an issuer and what is reported.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/dcl"
)

// dclCrlDates is the fixture of the group: one ledger, clock and log, over
// which serve starts one store after another; what one stored of the CRLs the
// next one finds.
type dclCrlDates struct {
	f     *fakeDCL
	clock *manualClock
	log   *logRecorder
	opts  CertificateOptions
	paa   dclCrlIssued
	s     *CertificateStore

	writes *dclCrlWrites
	// unsaved makes want return with the answer, before its CRLs are stored.
	unsaved bool
}

// dclCrlWrites records every write to the CRL store, as "set crls" or
// "delete crlLookups" (recordCrlWrites, DclCrlAuthenticationTest.ts:971-994 at
// 2fc8945be).
type dclCrlWrites struct {
	dcl.CRLStore

	mu  sync.Mutex
	ops []string
}

func (w *dclCrlWrites) record(op string, ns dcl.CRLNamespace) {
	w.mu.Lock()
	w.ops = append(w.ops, op+" "+string(ns))
	w.mu.Unlock()
}

func (w *dclCrlWrites) Set(ctx context.Context, ns dcl.CRLNamespace, key string, value []byte) error {
	w.record("set", ns)
	return w.CRLStore.Set(ctx, ns, key, value)
}

func (w *dclCrlWrites) Delete(ctx context.Context, ns dcl.CRLNamespace, key string) error {
	w.record("delete", ns)
	return w.CRLStore.Delete(ctx, ns, key)
}

// take is what was written since the last call.
func (w *dclCrlWrites) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	ops := w.ops
	w.ops = nil
	return ops
}

func newDclCrlDates(t *testing.T) *dclCrlDates {
	t.Helper()
	d := &dclCrlDates{f: newFakeDCL(t), clock: newManualClock(), log: &logRecorder{}}
	d.paa = dclCrlIssue(t, "Test PAA", dclCrlIssueOptions{ca: true})
	d.writes = &dclCrlWrites{CRLStore: &dcl.MemoryCRLStore{}}
	d.opts = CertificateOptions{Clock: d.clock, Logger: slog.New(d.log), CRLStore: d.writes}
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
	if !d.unsaved {
		d.s.revocations.records.awaitSaved(t.Context())
	}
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
		answers := make([]bool, 0, 3)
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

// TestDclCrlAuthenticationCRLTimes: the cases of the group on the form of a
// CRL's times.
func TestDclCrlAuthenticationCRLTimes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		field, text string
		options     func(dclCrlTime) dclCrlOptions
	}{
		{"thisUpdate", "250101000000", func(at dclCrlTime) dclCrlOptions { return dclCrlOptions{thisUpdate: at} }},
		{"nextUpdate", "260101000000", func(at dclCrlTime) dclCrlOptions { return dclCrlOptions{nextUpdate: at} }},
	} {
		t.Run("does not parse a CRL whose "+tc.field+" is not in an RFC 5280 form", func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			malformed := tc.options(dclCrlTime{raw: tc.text + "+"})
			if _, err := parseCRL(d.crl(t, malformed), nil); err == nil || !strings.Contains(err.Error(), "is no time") {
				t.Fatalf("err = %v, want the time refused", err)
			}
			// The point is ignored, not asked again: another download ends the
			// same way.
			d.serve(t, d.point(t, malformed, dclCrlRevokedSerial))
			d.want(t, false)
			d.want(t, false)
			if n := d.f.hit("/0.crl"); n != 1 {
				t.Fatalf("%d downloads, want 1", n)
			}
			if !d.log.has("is malformed") {
				t.Fatalf("no line says the CRL is malformed: %s", d.log.all())
			}
		})
	}

	t.Run("ignores a CRL without thisUpdate (RFC 5280 §5.1.2.4)", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		none := dclCrlTime{none: true}
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: none, nextUpdate: none}, dclCrlRevokedSerial))
		d.want(t, false)
		if !d.log.has("no thisUpdate") {
			t.Fatalf("no line says that thisUpdate is missing: %s", d.log.all())
		}
	})
}

// TestDclCrlAuthenticationNewestCRL: the cases of the group on which of the
// downloaded CRL and the one accepted before is used.
func TestDclCrlAuthenticationNewestCRL(t *testing.T) {
	t.Parallel()

	// newer revokes the serial, older was issued before it and does not.
	newer := func(t *testing.T, d *dclCrlDates) dclCrlPoint {
		t.Helper()
		return d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
	}
	older := func(t *testing.T, d *dclCrlDates) dclCrlPoint {
		t.Helper()
		return d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(30)})
	}

	t.Run("keeps the CRL accepted before when an older one is downloaded later", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, newer(t, d))
		d.want(t, true)
		d.serve(t, older(t, d))
		d.want(t, true)
	})

	t.Run("uses a download issued before an accepted CRL that is dated in the future", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(-10), nextUpdate: d.daysAgo(-40)}))
		d.want(t, false)
		d.serve(t, newer(t, d))
		d.want(t, true)
	})

	t.Run("uses the CRL accepted before when the download is rejected", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, newer(t, d))
		d.want(t, true)
		tampered := older(t, d)
		tampered.dataDigest = "AAAA"
		d.serve(t, tampered)
		d.want(t, true)
	})

	t.Run("keeps the CRL accepted before while the signer of its distribution point is refused", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, newer(t, d))
		d.want(t, true)
		untrusted := newer(t, d)
		untrusted.signer = dclCrlIssue(t, "Untrusted PAA", dclCrlIssueOptions{ca: true}).der
		d.serve(t, untrusted)
		d.want(t, false)
		d.serve(t, older(t, d))
		d.want(t, true)
	})

	t.Run("uses the CRL accepted before while its distribution point is unreachable", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, newer(t, d))
		d.want(t, true)
		d.serve(t, newer(t, d))
		d.unavailable("/0.crl")
		d.want(t, true)
		d.serve(t, older(t, d))
		d.want(t, true)
	})

	t.Run("uses a downloaded CRL issued at the same time as the one accepted before", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}))
		d.want(t, false)
		d.serve(t, newer(t, d))
		d.want(t, true)
	})

	t.Run("uses a downloaded CRL issued after the one accepted before", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, older(t, d))
		d.want(t, false)
		d.serve(t, newer(t, d))
		d.want(t, true)
	})

	t.Run("stores a newer CRL from the same distribution point", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, older(t, d))
		d.want(t, false)
		d.serve(t, newer(t, d))
		d.want(t, true)
		d.serve(t, older(t, d))
		d.want(t, true)
	})

	t.Run("uses the downloaded CRL when the one accepted before no longer passes the checks", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		single := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)})
		single.path = "/a.crl"
		d.serve(t, single)
		d.want(t, false)
		// With a second point the first is a partition, and its CRL has to name
		// its URL (step 7.2); the stored one does not.
		partition := func(path string, serials ...string) dclCrlPoint {
			p := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(30), distributionPoints: []string{d.f.url(path)}}, serials...)
			p.path = path
			return p
		}
		d.serve(t, partition("/a.crl", dclCrlRevokedSerial), partition("/b.crl"))
		d.want(t, true)
	})
}

// TestDclCrlAuthenticationStoredCRLs: the cases of the group on what is stored
// for an issuer, when it is written and when it is removed.
func TestDclCrlAuthenticationStoredCRLs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		description string
		listNone    func(t *testing.T, d *dclCrlDates)
	}{
		{"lists no distribution point", func(t *testing.T, d *dclCrlDates) { t.Helper(); d.serve(t) }},
		{"answers not found", func(t *testing.T, d *dclCrlDates) {
			t.Helper()
			d.serve(t)
			d.f.json(d.pointsPath(), http.StatusNotFound, map[string]any{"code": 5, "message": "rpc error: not found", "details": []any{}})
		}},
	} {
		t.Run("forgets the CRLs of an issuer once the DCL "+tc.description, func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			point := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
			d.serve(t, point)
			d.want(t, true)
			tc.listNone(t, d)
			d.want(t, false)
			d.serve(t, point)
			d.unavailable("/0.crl")
			d.want(t, false)
		})
	}

	// newer revokes the serial, older was issued before it and does not; both
	// are due long after the cases end.
	newer := func(t *testing.T, d *dclCrlDates) dclCrlPoint {
		t.Helper()
		return d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1), nextUpdate: d.daysAgo(-400)}, dclCrlRevokedSerial)
	}
	older := func(t *testing.T, d *dclCrlDates) dclCrlPoint {
		t.Helper()
		return d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(30), nextUpdate: d.daysAgo(-400)})
	}

	for _, tc := range []struct {
		verb string
		days int
		kept bool
	}{{"keeps", 179, true}, {"removes", 181, false}} {
		t.Run(fmt.Sprintf("%s the CRLs of an issuer not looked up for %d days", tc.verb, tc.days), func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			before := older(t, d)
			d.serve(t, newer(t, d))
			d.want(t, true)
			d.clock.advance(time.Duration(tc.days) * 24 * time.Hour)
			d.serve(t, before)
			d.want(t, tc.kept)
		})
	}

	// matter.js asks every 30 minutes; here twice a day, the second time from
	// the cache.
	t.Run("keeps the CRLs of an issuer looked up from the cache for 181 days", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		before := older(t, d)
		d.serve(t, newer(t, d))
		for range 181 {
			d.want(t, true)
			d.clock.advance(30 * time.Minute)
			d.want(t, true)
			d.clock.advance(24*time.Hour - 30*time.Minute)
		}
		if err := d.s.Update(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		d.serve(t, before)
		d.want(t, true)
	})

	t.Run("writes the CRLs of an issuer only when they changed", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{}, dclCrlRevokedSerial))
		d.want(t, true)
		d.clock.advance(2 * time.Hour)
		d.want(t, true)
		if got, want := d.writes.take(), []string{"set crlLookups", "set crls"}; !slices.Equal(got, want) {
			t.Fatalf("writes %v, want %v", got, want)
		}
		d.clock.advance(24 * time.Hour)
		d.want(t, true)
		if got, want := d.writes.take(), []string{"set crlLookups"}; !slices.Equal(got, want) {
			t.Fatalf("writes a day later %v, want %v", got, want)
		}
		d.s.DeleteCertificate(t.Context(), hexUpper(d.paa.skid))
		if got, want := d.writes.take(), []string{"delete crls", "delete crlLookups"}; !slices.Equal(got, want) {
			t.Fatalf("writes of the deletion %v, want %v", got, want)
		}
	})

	t.Run("writes nothing for an issuer without CRLs", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t)
		d.want(t, false)
		d.clock.advance(2 * time.Hour)
		d.want(t, false)
		if got := d.writes.take(); len(got) != 0 {
			t.Fatalf("writes %v, want none", got)
		}
	})

	t.Run("removes the CRLs of an issuer together with its certificate", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, newer(t, d))
		d.want(t, true)
		d.s.DeleteCertificate(t.Context(), hexUpper(d.paa.skid))
		d.serve(t, older(t, d))
		d.want(t, false)
	})
}

// TestDclCrlAuthenticationReports: the cases of the group on what is logged: a
// condition is a warning (matter.js's notice) the first time and a debug line
// after that.
func TestDclCrlAuthenticationReports(t *testing.T) {
	t.Parallel()
	const pastLifetime = 2 * time.Hour

	levels := func(lines []logLine) []slog.Level {
		ls := make([]slog.Level, 0, len(lines))
		for _, l := range lines {
			ls = append(ls, l.level)
		}
		return ls
	}
	wantLevels := func(t *testing.T, lines []logLine, want ...slog.Level) {
		t.Helper()
		if got := levels(lines); !slices.Equal(got, want) {
			t.Fatalf("levels %v, want %v: %v", got, want, lines)
		}
	}

	t.Run("does not warn on the first lookup of an issuer", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		// A current CRL: a past next update is a warning here, a notice there.
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1), nextUpdate: d.daysAgo(-30)}, dclCrlRevokedSerial))
		d.want(t, true)
		d.log.mu.Lock()
		defer d.log.mu.Unlock()
		for _, l := range d.log.lines {
			if l.level >= slog.LevelWarn {
				t.Errorf("warned: %v", l)
			}
		}
	})

	for _, tc := range []struct {
		description string
		dates       func(d *dclCrlDates) dclCrlOptions
		want        string
	}{
		{"whose next update is past", func(d *dclCrlDates) dclCrlOptions {
			return dclCrlOptions{thisUpdate: d.daysAgo(60), nextUpdate: d.daysAgo(30)}
		}, "was due"},
		{"without nextUpdate", func(d *dclCrlDates) dclCrlOptions {
			return dclCrlOptions{thisUpdate: d.daysAgo(1), nextUpdate: dclCrlTime{none: true}}
		}, "names no next update"},
		{"issued in the future", func(d *dclCrlDates) dclCrlOptions {
			return dclCrlOptions{thisUpdate: d.daysAgo(-1), nextUpdate: d.daysAgo(-30)}
		}, "still to come"},
	} {
		t.Run("reports a CRL "+tc.description+" as a notice once", func(t *testing.T) {
			t.Parallel()
			d := newDclCrlDates(t)
			d.serve(t, d.point(t, tc.dates(d), dclCrlRevokedSerial))
			d.want(t, true)
			d.clock.advance(pastLifetime)
			d.want(t, true)
			lines := d.log.named("dcl.revocation.outdated")
			wantLevels(t, lines, slog.LevelWarn, slog.LevelDebug)
			if !strings.Contains(lines[0].text, tc.want) {
				t.Fatalf("%q does not say %q", lines[0].text, tc.want)
			}
		})
	}

	t.Run("reports a rejected distribution point as a notice once", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{withoutSignature: true}, dclCrlRevokedSerial))
		d.want(t, false)
		d.clock.advance(pastLifetime)
		d.want(t, false)
		lines := d.log.named("dcl.revocation.point_failed")
		wantLevels(t, lines, slog.LevelWarn, slog.LevelDebug)
		if !strings.Contains(lines[0].text, "Ignoring revocation point") {
			t.Fatalf("%q", lines[0].text)
		}
	})

	t.Run("reports an unreachable distribution point as a notice once", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{}, dclCrlRevokedSerial))
		d.unavailable("/0.crl")
		d.want(t, false)
		d.want(t, false)
		lines := d.log.named("dcl.revocation.point_failed")
		wantLevels(t, lines, slog.LevelWarn, slog.LevelDebug)
		if !strings.Contains(lines[0].text, "Failed to process revocation point") || !d.log.has("503") {
			t.Fatalf("%q", lines[0].text)
		}
	})

	t.Run("reports the use of the CRL accepted before again after a download succeeded in between", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		point := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
		d.serve(t, point)
		d.want(t, true)
		for _, available := range []bool{false, false, true, false} {
			d.clock.advance(pastLifetime)
			if available {
				d.f.route("/0.crl", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(point.crl) })
			} else {
				d.unavailable("/0.crl")
			}
			d.want(t, true)
		}
		wantLevels(t, d.log.named("dcl.revocation.fallback"), slog.LevelWarn, slog.LevelDebug, slog.LevelWarn)
	})

	t.Run("does not report a current CRL", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1), nextUpdate: d.daysAgo(-30)}, dclCrlRevokedSerial))
		d.want(t, true)
		wantLevels(t, d.log.named("dcl.revocation.outdated"))
	})

	// This module's own: the older download, once for each list served.
	t.Run("an older CRL is reported once for its issue date", func(t *testing.T) {
		t.Parallel()
		d := newDclCrlDates(t)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
		d.want(t, true)
		first := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(30)}).crl
		second := d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(20)}).crl
		for _, crl := range [][]byte{first, first, second} {
			d.f.route("/0.crl", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(crl) })
			d.clock.advance(pastLifetime)
			d.want(t, true)
		}
		wantLevels(t, d.log.named("dcl.revocation.older"), slog.LevelWarn, slog.LevelDebug, slog.LevelWarn)
	})
}

// TestDclCrlAuthenticationConcurrentUpdates: "runs one certificate update for
// concurrent update calls". The ledger holds the first listing back until the
// second call waits.
func TestDclCrlAuthenticationConcurrentUpdates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testDclCrlConcurrentUpdates)
}

func testDclCrlConcurrentUpdates(t *testing.T) {
	d := newBubbleCRLs(t, &dcl.MemoryCRLStore{})
	d.serve(t)
	const roots = "/dcl/pki/root-certificates"
	before := d.f.hit(roots)
	asked, answer := make(chan struct{}, 2), make(chan struct{})
	d.f.route(roots, func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		<-answer
		_, _ = w.Write([]byte(`{"approvedRootCertificates":{"schemaVersion":0,"certs":[]}}`))
	})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { errs[0] = d.s.Update(t.Context(), true) })
	<-asked
	wg.Go(func() { errs[1] = d.s.Update(t.Context(), true) })
	synctest.Wait() // the second call waits
	close(answer)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("updates: %v", errs)
	}
	if n := d.f.hit(roots) - before; n != 1 {
		t.Fatalf("%d listings of the roots, want 1", n)
	}
}

// TestUpdateOutlivesTheCallerItJoined: a call that joined an update whose caller
// gave up runs its own.
func TestUpdateOutlivesTheCallerItJoined(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testUpdateOutlivesTheCallerItJoined)
}

func testUpdateOutlivesTheCallerItJoined(t *testing.T) {
	d := newBubbleCRLs(t, &dcl.MemoryCRLStore{})
	d.serve(t)
	const roots = "/dcl/pki/root-certificates"
	asked := make(chan struct{})
	d.f.route(roots, func(_ http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
	})
	first, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	errs := make([]error, 3)
	var wg sync.WaitGroup
	wg.Go(func() { errs[0] = d.s.Update(first, false) })
	<-asked
	wg.Go(func() { errs[1] = d.s.Update(t.Context(), false) })
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	errs[2] = d.s.Update(gone, false)
	synctest.Wait() // the second call waits
	d.f.json(roots, http.StatusOK, map[string]any{"approvedRootCertificates": map[string]any{"schemaVersion": 0, "certs": []any{}}})
	giveUp()
	wg.Wait()
	if !errors.Is(errs[0], context.Canceled) || errs[1] != nil || !errors.Is(errs[2], context.Canceled) {
		t.Fatalf("updates: %v; want canceled, none, canceled", errs)
	}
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
