// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/store"
)

// keeperStore is a migrated store on a fresh database.
func keeperStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return store.New(db)
}

func keptReport(i int) *diagreport.Report {
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindPairing, ID: fmt.Sprintf("r%02d", i),
		Start: time.Unix(int64(1000+i), 0).UTC(), Outcome: diagreport.OutcomeFailed,
	}
}

// TestReportKeeperConcurrentSaves: saves racing each other leave the
// stored index equal to the kept set — no report the index names is
// missing, and a reload finds the bound's newest.
func TestReportKeeperConcurrentSaves(t *testing.T) {
	t.Parallel()
	st := keeperStore(t)
	k := newReportKeeper(st, slog.New(slog.DiscardHandler))
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 2 * KeptDiagnosticReports {
		wg.Go(func() { k.add(ctx, keptReport(i)) })
	}
	wg.Wait()
	kept := k.summaries("")
	if len(kept) != KeptDiagnosticReports {
		t.Fatalf("kept %d", len(kept))
	}
	raw, ok, err := st.GetSetting(ctx, store.Setting(diagReportIndexKey))
	if err != nil || !ok {
		t.Fatalf("index %v %v", ok, err)
	}
	var index []string
	if err := json.Unmarshal([]byte(raw), &index); err != nil {
		t.Fatal(err)
	}
	if len(index) != len(kept) {
		t.Fatalf("index %d ids, kept %d", len(index), len(kept))
	}
	for i, id := range index {
		if id != kept[i].ID {
			t.Fatalf("index %v, kept %+v", index, kept)
		}
		if _, ok, err := st.GetSetting(ctx, store.Setting(diagReportKeyPrefix+id)); err != nil || !ok {
			t.Fatalf("report %s orphaned by the index: %v %v", id, ok, err)
		}
	}
	again := newReportKeeper(st, slog.New(slog.DiscardHandler))
	if err := again.load(ctx); err != nil || len(again.summaries("")) != KeptDiagnosticReports {
		t.Fatalf("reload %d, %v", len(again.summaries("")), err)
	}
}

// TestReportKeeperSkipsAnUnreadableReport: a stored report that does not
// parse is skipped with a log line; the controller starts with the rest.
func TestReportKeeperSkipsAnUnreadableReport(t *testing.T) {
	t.Parallel()
	st := keeperStore(t)
	ctx := context.Background()
	good, _ := json.Marshal(keptReport(1))
	if err := st.SetSettings(ctx, map[store.SettingKey]string{
		store.Setting(diagReportIndexKey):          `["bad","r01"]`,
		store.Setting(diagReportKeyPrefix + "bad"): "{",
		store.Setting(diagReportKeyPrefix + "r01"): string(good),
	}); err != nil {
		t.Fatal(err)
	}
	k := newReportKeeper(st, slog.New(slog.DiscardHandler))
	if err := k.load(ctx); err != nil {
		t.Fatal(err)
	}
	if s := k.summaries(""); len(s) != 1 || s[0].ID != "r01" {
		t.Fatalf("loaded %+v", s)
	}
}

// TestReportKeeperSectionSources: a source that ignores its context is
// cut off at the bound and its late result dropped; a panicking source
// adds nothing; the others' sections arrive in registration order.
func TestReportKeeperSectionSources(t *testing.T) {
	t.Parallel()
	k := newReportKeeper(nil, slog.New(slog.DiscardHandler))
	release := make(chan struct{})
	defer close(release)
	k.addSource(diagreport.KindPairing, func(context.Context, *diagreport.Report) []diagreport.Section {
		return []diagreport.Section{{Title: "first"}}
	})
	k.addSource(diagreport.KindPairing, func(context.Context, *diagreport.Report) []diagreport.Section {
		<-release // ignores its context
		return []diagreport.Section{{Title: "late"}}
	})
	k.addSource(diagreport.KindPairing, func(context.Context, *diagreport.Report) []diagreport.Section {
		panic("host bug")
	})
	k.addSource(diagreport.KindPairing, func(_ context.Context, r *diagreport.Report) []diagreport.Section {
		r.ID = "changed" // its own copy
		return []diagreport.Section{{Title: "last"}}
	})
	r := keptReport(1)
	start := time.Now()
	got := k.sections(context.Background(), r)
	if took := time.Since(start); took < sectionTimeout || took > sectionTimeout+5*time.Second {
		t.Fatalf("took %v", took)
	}
	if len(got) != 2 || got[0].Title != "first" || got[1].Title != "last" || r.ID != "r01" {
		t.Fatalf("sections %+v, id %s", got, r.ID)
	}
}
