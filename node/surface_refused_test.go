// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// syncBuffer is a log sink several goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) count(msg string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Count(s.b.String(), `msg="`+msg+`"`)
}

// announcementRefusingStore refuses the writes of the announcement's settings
// ([announcementKeys]) while refuse is set.
type announcementRefusingStore struct {
	store.Port
	refuse atomic.Bool
}

func (s *announcementRefusingStore) refuses(key store.SettingKey) bool {
	return s.refuse.Load() && slices.ContainsFunc(announcementKeys, func(p string) bool { return strings.HasPrefix(key.Name(), p) })
}

func (s *announcementRefusingStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if s.refuses(key) {
		return errSettingRefused
	}
	return s.Port.SetSetting(ctx, key, value)
}

func (s *announcementRefusingStore) SetSettings(ctx context.Context, values map[store.SettingKey]string) error {
	for key := range values {
		if s.refuses(key) {
			return errSettingRefused
		}
	}
	return s.Port.SetSettings(ctx, values)
}

// TestSurfaceChangeRefused: a changed surface whose write the store refuses
// is announced once — one raise of the endpoint's and of the root's
// ConfigurationVersion, one change in the report, one record in the log —
// however many announcements follow. Each repeats the write, and the one the
// store takes persists the surface with the versions served, so the next start
// finds nothing changed.
func TestSurfaceChangeRefused(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "refused.db"))
	p := surface.Policies{Version: surface.Matter16}
	startRun(t, db, p, nil, thermostat(t, "thermo", false, nil)).stop(t)

	st, log := &announcementRefusingStore{}, &syncBuffer{}
	run := startRun(t, db, p, func(c *node.Config) {
		c.Store = withStore(c.Store, func(f *storeFields) { st.Port = f.Credentials; f.Credentials = st })
		c.Logger = slog.New(slog.NewTextHandler(log, nil))
		st.refuse.Store(true)
	}, thermostat(t, "thermo", true, nil))
	check := func(when string) {
		t.Helper()
		root, own := rootVersion(t, run.n), bridged(t, run.n, "thermo").ConfigurationVersion()
		if root != 2 || own != 2 {
			t.Errorf("%s: ConfigurationVersion %d, the thermostat's %d; want 2 and 2", when, root, own)
		}
		if got := len(run.n.Surface().Changed); got != 1 {
			t.Errorf("%s: %d changes reported, want 1", when, got)
		}
		if got := log.count("surface changed"); got != 1 {
			t.Errorf("%s: %d records of the change, want 1", when, got)
		}
	}
	check("refused at the start")
	for _, key := range []string{"plug:1", "plug:2"} {
		if err := run.n.Aggregator().Add(t.Context(), newPlug(t, key)); err != nil {
			t.Fatal(err)
		}
		check("refused with " + key)
	}
	st.refuse.Store(false)
	if err := run.n.Aggregator().Add(t.Context(), newPlug(t, "plug:3")); err != nil {
		t.Fatal(err)
	}
	check("taken")
	// The plugs' first surfaces, refused too, are written with it.
	want := []string{
		"basic_information.configuration_version",
		"bridged_configuration_version.thermo",
		"bridged_surface_digest.plug:1", "bridged_surface_digest.plug:2", "bridged_surface_digest.plug:3",
		"bridged_surface_digest.thermo",
	}
	written := run.store.take()
	for _, key := range want {
		if n := len(slices.DeleteFunc(slices.Clone(written), func(k string) bool { return k != key })); n != 1 {
			t.Errorf("%s written %d times, want once (all: %v)", key, n, written)
		}
	}
	if err := run.n.Aggregator().Add(t.Context(), newPlug(t, "plug:4")); err != nil {
		t.Fatal(err)
	}
	if got := run.store.take(); !slices.Equal(got, []string{"bridged_surface_digest.plug:4"}) {
		t.Errorf("after the store took the surface, an added plug wrote %v, want its own surface alone", got)
	}
	run.stop(t)

	next := startRun(t, db, p, nil, thermostat(t, "thermo", true, nil), newPlug(t, "plug:1"))
	if got := next.n.Surface().Changed; len(got) != 0 {
		t.Errorf("the next start announced %+v", got)
	}
	if root, own := rootVersion(t, next.n), bridged(t, next.n, "thermo").ConfigurationVersion(); root != 2 || own != 2 {
		t.Errorf("after the next start ConfigurationVersion %d, the thermostat's %d; want 2 and 2", root, own)
	}
}

// TestSurfaceChangedAgainWhileRefused: a second change is a change against
// the surface announced last, not against the one the store still holds, and
// a run whose writes were all refused is announced again by the next start.
func TestSurfaceChangedAgainWhileRefused(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "again.db"))
	p := surface.Policies{Version: surface.Matter16}
	startRun(t, db, p, nil, thermostat(t, "thermo", false, nil)).stop(t)

	st := &announcementRefusingStore{}
	run := startRun(t, db, p, func(c *node.Config) {
		c.Store = withStore(c.Store, func(f *storeFields) { st.Port = f.Credentials; f.Credentials = st })
		st.refuse.Store(true)
	}, thermostat(t, "thermo", true, nil))
	if err := run.n.Aggregator().Replace(context.Background(), endpoint.StringKey("thermo"), thermostat(t, "thermo", false, nil)); err != nil {
		t.Fatal(err)
	}
	changed := run.n.Surface().Changed
	if len(changed) != 2 || changed[1].Before != changed[0].After || changed[1].After != changed[0].Before {
		t.Fatalf("changes %+v, want the change and its reversal", changed)
	}
	if got := rootVersion(t, run.n); got != 3 {
		t.Errorf("ConfigurationVersion %d after two changes, want 3", got)
	}
	run.stop(t)

	next := startRun(t, db, p, nil, thermostat(t, "thermo", true, nil))
	if got := len(next.n.Surface().Changed); got != 1 {
		t.Errorf("%d changes at the next start, want the one the store never took", got)
	}
}
