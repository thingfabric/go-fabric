// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"bytes"
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// policyManager is a manager under policy on a fake clock, its timers'
// check and its query replaced by counters; it is started.
func policyManager(t *testing.T, policy softwareupdate.CheckPolicy, imgs *softwareupdate.Images) (m *Manager, clk *clocktest.Fake, checks, queries *atomic.Int64) {
	t.Helper()
	clk = clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if imgs == nil {
		imgs = softwareupdate.NewImages(softwareupdate.ImagesConfig{})
	}
	m, err := New(Config{Registry: &client.Registry{}, Images: imgs, Clock: clk, UpdateCheck: policy, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	checks, queries = &atomic.Int64{}, &atomic.Int64{}
	m.seams().check = func(context.Context) error {
		checks.Add(1)
		return nil
	}
	m.seams().query = func(context.Context, *client.Node, bool) ([]softwareupdate.PeerUpdate, bool, error) {
		queries.Add(1)
		return nil, true, nil
	}
	m.Start()
	t.Cleanup(m.Close)
	return m, clk, checks, queries
}

// advanceChecks advances clk by d in steps of a minute and waits, after
// each step, for the checks the step started.
func advanceChecks(t *testing.T, m *Manager, clk *clocktest.Fake, d time.Duration) {
	t.Helper()
	for step := time.Duration(0); step < d; step += time.Minute {
		clk.Advance(time.Minute)
		m.work.Wait()
	}
}

// TestCheckPolicyDefaultChecksEvery24Hours: the zero policy runs the first
// check 5 to 10 minutes after Start and then one every 24 hours.
func TestCheckPolicyDefaultChecksEvery24Hours(t *testing.T) {
	t.Parallel()
	m, clk, checks, _ := policyManager(t, softwareupdate.CheckPolicy{}, nil)
	advanceChecks(t, m, clk, 10*time.Minute)
	if got := checks.Load(); got != 1 {
		t.Fatalf("%d checks after 10 minutes, want 1", got)
	}
	advanceChecks(t, m, clk, 24*time.Hour)
	if got := checks.Load(); got != 2 {
		t.Fatalf("%d checks after a further 24 hours, want 2", got)
	}
}

// TestCheckPolicyEvery: CheckEvery sets the period after the first check.
func TestCheckPolicyEvery(t *testing.T) {
	t.Parallel()
	m, clk, checks, _ := policyManager(t, softwareupdate.CheckEvery(time.Hour), nil)
	advanceChecks(t, m, clk, 10*time.Minute+3*time.Hour)
	if got := checks.Load(); got != 4 {
		t.Fatalf("%d checks after 3 h 10 min, want 4", got)
	}
}

// TestCheckPolicyEveryRefusesNonPositive: New refuses CheckEvery of zero
// or a negative period.
func TestCheckPolicyEveryRefusesNonPositive(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, -time.Hour} {
		if _, err := New(Config{Registry: &client.Registry{}, Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{}), UpdateCheck: softwareupdate.CheckEvery(d)}); err == nil {
			t.Fatalf("New with CheckEvery(%v) succeeded, want an error", d)
		}
		if got, want := softwareupdate.CheckEvery(d).String(), "invalid: every "+d.String(); got != want {
			t.Fatalf("CheckEvery(%v).String() = %q, want %q", d, got, want)
		}
		if a, b := softwareupdate.CheckEvery(d), softwareupdate.CheckEvery(d); a != b || a == (softwareupdate.CheckPolicy{}) {
			t.Fatalf("CheckEvery(%v) does not compare by value, or equals the zero value", d)
		}
	}
}

// TestCheckPolicyOnRequestOnly (#706): Start schedules no check, none
// runs across more than 24 hours; QueryUpdates still queries, and an
// explicit CheckForUpdates queries and purges the stored images no node
// needs.
func TestCheckPolicyOnRequestOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	imgs := softwareupdate.NewImages(softwareupdate.ImagesConfig{Logger: quietLog()})
	img, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: 0xfff1, ProductID: 0x8000, SoftwareVersion: 2, SoftwareVersionString: "v2",
		Payload: bytes.Repeat([]byte{0x5A}, 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := imgs.Store(ctx, img, softwareupdate.ModeTest, nil); err != nil {
		t.Fatal(err)
	}
	m, clk, checks, queries := policyManager(t, softwareupdate.CheckOnRequestOnly(), imgs)
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers pending after Start, want none", n)
	}
	advanceChecks(t, m, clk, 25*time.Hour)
	if got := checks.Load(); got != 0 {
		t.Fatalf("%d checks across 25 hours, want 0", got)
	}
	if _, err := m.QueryUpdates(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := queries.Load(); got != 1 {
		t.Fatalf("QueryUpdates queried %d times, want 1", got)
	}
	if got := imgs.Find(ctx, softwareupdate.FindOptions{}); len(got) != 1 {
		t.Fatalf("QueryUpdates purged: %d images left, want 1", len(got))
	}
	if err := m.CheckForUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := queries.Load(); got != 2 {
		t.Fatalf("CheckForUpdates queried %d times in all, want 2", got)
	}
	if got := imgs.Find(ctx, softwareupdate.FindOptions{}); len(got) != 0 {
		t.Fatalf("CheckForUpdates left %d images, want the test image purged", len(got))
	}
	if checks.Load() != 0 || clk.Pending() != 0 {
		t.Fatalf("an explicit check scheduled a periodic one: %d checks, %d timers", checks.Load(), clk.Pending())
	}
}
