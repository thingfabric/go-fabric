// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// TestControllerStartsWithoutAWrite: a controller whose database is current
// and takes no write, as on a full disk, starts with its stored certificate,
// another label included, reaches its devices and says at Warn what it did
// not store. Its next start on a database that takes writes again makes the
// new key.
func TestControllerStartsWithoutAWrite(t *testing.T) {
	t.Parallel()
	p := newCutPairing(t)
	c := p.open()
	if err := p.pair(c, controller.PairOptions{}); err != nil {
		t.Fatal(err)
	}
	stored := c.Fabric().Identity.NOC
	path := filepath.Join(t.TempDir(), "full.db")
	p.must(func(ctx context.Context) error { return c.SnapshotStore(ctx, path) })
	p.must(c.Close)

	// reach reads from the device of c.
	reach := func(c *controller.Controller) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := c.Nodes()[0].Read(ctx, client.ReadRequest{Attributes: []client.AttributePath{{}}})
			return err
		}
	}
	start := func(pragma ...string) (c *controller.Controller, log *bytes.Buffer) {
		t.Helper()
		log = &bytes.Buffer{}
		p.cfg = p.site.ControllerConfig(fabrictest.ControllerOptions{Label: "renamed"})
		p.cfg.Logger = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelWarn}))
		calls := inflight.Of(p.cfg.Clock)
		db, err := storeseam.Open(path, func(delta int64) { calls.Add(inflight.StoreCalls, delta) }, append(pragma, "journal_mode(WAL)")...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		p.cfg.DB = db
		return p.open(), log
	}
	// renewal is what the start report of c says of the renewal.
	renewal := func(c *controller.Controller) diagreport.Finding {
		t.Helper()
		var rep *controller.DiagnosticReport
		p.must(func(ctx context.Context) (err error) { rep, err = c.DiagnoseStartup(ctx); return err })
		i := slices.IndexFunc(rep.Findings, func(f diagreport.Finding) bool { return f.Probe == diagreport.ProbeCertificateRenewal })
		if i < 0 {
			t.Fatalf("findings %+v say nothing of the renewal", rep.Findings)
		}
		return rep.Findings[i]
	}
	c, log := start("query_only(1)")
	nodes := c.Nodes()
	if len(nodes) != 1 || !bytes.Equal(c.Fabric().Identity.NOC, stored) || c.Fabric().CurrentLabel() != "renamed" {
		t.Fatalf("%d nodes, label %q: want the one node, the stored certificate and the configured label", len(nodes), c.Fabric().CurrentLabel())
	}
	p.must(reach(c))
	if f := renewal(c); f.OK || f.Diagnosis.Code != diagreport.CodeCertificateNotRenewed {
		t.Errorf("the start report says %+v, want the certificate not renewed", f)
	}
	p.must(c.Close)
	for _, want := range []string{"matter.controller.fabric.noc_not_renewed", "matter.controller.fabric.label_save_failed"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("nothing in the log says %s:\n%s", want, log)
		}
	}

	c, log = start()
	if bytes.Equal(c.Fabric().Identity.NOC, stored) || strings.Contains(log.String(), "noc_not_renewed") {
		t.Errorf("the start on a database that takes writes kept the former certificate:\n%s", log)
	}
	if f := renewal(c); !f.OK {
		t.Errorf("the start report says %+v of a renewed certificate", f)
	}
	p.must(reach(c))
	p.must(c.Close)
}

// TestControllerReportsTheEndOfItsRoot: a start within a year of the end of the
// root certificate's validity, or after it, says so in its report.
func TestControllerReportsTheEndOfItsRoot(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "c.db")
	issued := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, s := range []struct {
		days int
		want bool
	}{{0, false}, {9*365 - 1, false}, {9*365 + 1, true}, {11 * 365, true}} {
		site := fabrictest.NewSite(t, fabrictest.Options{Clock: clocktest.New(issued.AddDate(0, 0, s.days))})
		cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
		db, err := controller.OpenDB(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg.DB = db
		if err := site.Run(t.Context(), func(ctx context.Context) error {
			c, err := controller.New(ctx, cfg)
			if err != nil {
				return err
			}
			rep, err := c.DiagnoseStartup(ctx)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(rep.Findings, func(f diagreport.Finding) bool { return f.Probe == diagreport.ProbeCertificates })
			if i < 0 || rep.Findings[i].OK == s.want || s.want && !strings.Contains(strings.Join(rep.Findings[i].Diagnosis.Evidence, ""), "2036-12-29") {
				t.Errorf("after %d days: findings %+v, want the end named: %v", s.days, rep.Findings, s.want)
			}
			return c.Close(ctx)
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestControllerStartsBeforeTheClockIsSet: the certificates of a controller
// whose host does not know the time yet are dated no earlier than this
// release, the root of a first start included, and a later start goes on with
// them.
func TestControllerStartsBeforeTheClockIsSet(t *testing.T) {
	t.Parallel()
	const year = 365 * 24 * time.Hour
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, now := range map[string]time.Time{
		"at 1970": time.Unix(0, 0).Add(time.Hour),
		"at 2003": time.Date(2003, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := fabrictest.NewSite(t, fabrictest.Options{Clock: clocktest.New(now)})
			path := filepath.Join(t.TempDir(), "c.db")
			var root []byte
			for range 2 {
				cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
				db, err := controller.OpenDB(path)
				if err != nil {
					t.Fatal(err)
				}
				cfg.DB = db
				if err := site.Run(t.Context(), func(ctx context.Context) error {
					c, err := controller.New(ctx, cfg)
					if err != nil {
						return err
					}
					if root != nil && !bytes.Equal(root, c.Fabric().CA.RootCert()) {
						t.Error("the second start made another root")
					}
					root = c.Fabric().CA.RootCert()
					for what, raw := range map[string][]byte{"root": root, "node": c.Fabric().Identity.NOC} {
						cert, err := mattercert.Decode(raw)
						if err != nil {
							return err
						}
						from, to := epoch.Add(time.Duration(cert.NotBefore)*time.Second), epoch.Add(time.Duration(cert.NotAfter)*time.Second)
						if from.Before(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)) || to.Sub(from) != 11*year {
							t.Errorf("the %s certificate is valid from %v to %v", what, from, to)
						}
					}
					return c.Close(ctx)
				}); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
