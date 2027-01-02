// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"encoding/json"
	"errors"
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
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "role.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(context.Background(), db, nil); err != nil {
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
	k := NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 2 * Kept {
		wg.Go(func() { k.Add(ctx, keptReport(i)) })
	}
	wg.Wait()
	kept := k.Summaries("")
	if len(kept) != Kept {
		t.Fatalf("kept %d", len(kept))
	}
	raw, ok, err := st.GetSetting(ctx, k.IndexKey())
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
		if _, ok, err := st.GetSetting(ctx, k.ReportKey(id)); err != nil || !ok {
			t.Fatalf("report %s orphaned by the index: %v %v", id, ok, err)
		}
	}
	again := NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	if err := again.Load(ctx); err != nil || len(again.Summaries("")) != Kept {
		t.Fatalf("reload %d, %v", len(again.Summaries("")), err)
	}
}

// TestReportKeeperSkipsAnUnreadableReport: a stored report that does not
// parse is skipped with a log line; the role starts with the rest.
func TestReportKeeperSkipsAnUnreadableReport(t *testing.T) {
	t.Parallel()
	st := keeperStore(t)
	ctx := context.Background()
	good, _ := json.Marshal(keptReport(1))
	if err := st.SetSettings(ctx, map[store.SettingKey]string{
		store.Setting("role.diagreport.index"):      `["bad","r01"]`,
		store.Setting("role.diagreport.report.bad"): "{",
		store.Setting("role.diagreport.report.r01"): string(good),
	}); err != nil {
		t.Fatal(err)
	}
	k := NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	if err := k.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if s := k.Summaries(""); len(s) != 1 || s[0].ID != "r01" {
		t.Fatalf("loaded %+v", s)
	}
	k.Add(ctx, keptReport(2))
	if _, ok, err := st.GetSetting(ctx, store.Setting("role.diagreport.report.bad")); ok || err != nil {
		t.Errorf("the unreadable report stays beside an index that does not name it: %v, %v", ok, err)
	}
	if s := k.Summaries(""); len(s) != 2 {
		t.Errorf("kept %+v, want two", s)
	}
}

// With an index that does not read no report is found again, and none stays
// in the store; the next one is kept as ever.
func TestReportKeeperDropsTheReportsOfAnUnreadableIndex(t *testing.T) {
	t.Parallel()
	st := keeperStore(t)
	ctx := t.Context()
	old, neighbour := store.Setting("role.diagreport.report.r01"), store.Setting("role.diagreport.other")
	if err := st.SetSettings(ctx, map[store.SettingKey]string{
		store.Setting("role.diagreport.index"): `["r01"`, old: "{}", neighbour: "x",
	}); err != nil {
		t.Fatal(err)
	}
	k := NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	if err := k.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.GetSetting(ctx, old); ok || err != nil {
		t.Errorf("a report nothing names stays in the store: %v, %v", ok, err)
	}
	if _, ok, err := st.GetSetting(ctx, neighbour); !ok || err != nil {
		t.Errorf("another key went with it: %v, %v", ok, err)
	}
	k.Add(ctx, keptReport(2))
	again := NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	if err := again.Load(ctx); err != nil || len(again.Summaries("")) != 1 {
		t.Errorf("after the next report: %v, %+v", err, again.Summaries(""))
	}
}

// TestReportKeeperSectionSources: a source that ignores its context is
// cut off at the bound and its late result dropped; a panicking source
// adds nothing; the others' sections arrive in registration order.
func TestReportKeeperSectionSources(t *testing.T) {
	t.Parallel()
	k := NewKeeper(nil, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	release := make(chan struct{})
	defer close(release)
	k.AddSource(diagreport.KindPairing, func(context.Context, *diagreport.Report) []diagreport.Section {
		return []diagreport.Section{{Title: "first"}}
	})
	k.AddSource(diagreport.KindPairing, func(context.Context, *diagreport.Report) []diagreport.Section {
		<-release // ignores its context
		return []diagreport.Section{{Title: "late"}}
	})
	k.AddSource(diagreport.KindPairing, func(context.Context, *diagreport.Report) []diagreport.Section {
		panic("host bug")
	})
	k.AddSource(diagreport.KindPairing, func(_ context.Context, r *diagreport.Report) []diagreport.Section {
		r.ID = "changed" // its own copy
		return []diagreport.Section{{Title: "last"}}
	})
	r := keptReport(1)
	start := time.Now()
	got := k.Sections(context.Background(), r)
	if took := time.Since(start); took < sectionTimeout || took > sectionTimeout+5*time.Second {
		t.Fatalf("took %v", took)
	}
	if len(got) != 2 || got[0].Title != "first" || got[1].Title != "last" || r.ID != "r01" {
		t.Fatalf("sections %+v, id %s", got, r.ID)
	}
}

// TestBounded: the first KeepHead and the last KeepTail entries are kept,
// the middle counted.
func TestBounded(t *testing.T) {
	t.Parallel()
	var b Bounded[int]
	for i := range KeepHead + KeepTail + 10 {
		b.Add(i)
	}
	items := b.Items()
	if b.Dropped != 10 || items[0] != 0 || items[len(items)-1] != KeepHead+KeepTail+9 || items[KeepHead] != KeepHead+10 {
		t.Fatalf("bounded dropped %d, items %d…%d", b.Dropped, items[0], items[len(items)-1])
	}
}

// TestReportKeeperSectionRefSanitized: a source's reference whose path
// is not relative reaches the report without the path, a relative one
// unchanged.
func TestReportKeeperSectionRefSanitized(t *testing.T) {
	t.Parallel()
	k := NewKeeper(nil, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	k.AddSource(diagreport.KindCommand, func(context.Context, *diagreport.Report) []diagreport.Section {
		return []diagreport.Section{
			{Title: "abs", Ref: &diagreport.SectionRef{ID: "h1", Path: "https://evil.example/x"}},
			{Title: "rel", Ref: &diagreport.SectionRef{ID: "h2", Path: "reports/h2"}},
		}
	})
	r := keptReport(1)
	r.Kind = diagreport.KindCommand
	got := k.Sections(context.Background(), r)
	if len(got) != 2 || got[0].Ref == nil || got[0].Ref.Path != "" || got[0].Ref.ID != "h1" ||
		got[1].Ref == nil || got[1].Ref.Path != "reports/h2" {
		t.Fatalf("sections %+v %+v", got[0].Ref, got[1].Ref)
	}
}

// TestReportKeeperOnReport: an observer gets every report kept from then
// on, with Add's values and without its cancellation; a nil fn registers
// nothing, and the unsubscribe stops the delivery.
func TestReportKeeperOnReport(t *testing.T) {
	t.Parallel()
	k := NewKeeper(nil, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
	k.OnReport(nil)() // registers nothing; its unsubscribe is a no-op
	type key struct{}
	var (
		ids  []string
		vals []any
		done []bool
	)
	stop := k.OnReport(func(ctx context.Context, s diagreport.Summary) {
		ids = append(ids, s.ID)
		vals = append(vals, ctx.Value(key{}))
		done = append(done, ctx.Done() != nil)
	})
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "host"))
	cancel()
	k.Add(ctx, keptReport(1))
	stop()
	k.Add(context.Background(), keptReport(2))
	if len(ids) != 1 || ids[0] != "r01" || vals[0] != "host" || done[0] {
		t.Fatalf("ids %v, values %v, cancellable %v", ids, vals, done)
	}
}

// refusingSettings refuses the writes, or the deletions alone.
type refusingSettings struct {
	store.Settings
	writes, deletes bool
	unread          store.SettingKey
}

func (s *refusingSettings) GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error) {
	if key == s.unread {
		return "", false, errRefused
	}
	return s.Settings.GetSetting(ctx, key)
}

func (s *refusingSettings) DeleteSettingsWithPrefix(ctx context.Context, prefix string) error {
	if s.deletes {
		return errRefused
	}
	return s.Settings.DeleteSettingsWithPrefix(ctx, prefix)
}

var errRefused = errors.New("store full")

func (s *refusingSettings) SetSettings(ctx context.Context, v map[store.SettingKey]string) error {
	if s.writes {
		return errRefused
	}
	return s.Settings.SetSettings(ctx, v)
}

func (s *refusingSettings) DeleteSettings(ctx context.Context, keys ...store.SettingKey) error {
	if s.writes || s.deletes {
		return errRefused
	}
	return s.Settings.DeleteSettings(ctx, keys...)
}

// TestReportKeeperAfterARefusedSave: the save after one the store refused leaves
// the rows of exactly the kept reports, also when a restart comes between a
// refused deletion and that save.
func TestReportKeeperAfterARefusedSave(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ writes, deletes, restart bool }{
		"every write refused":             {writes: true},
		"the deletion refused":            {deletes: true},
		"the deletion refused, a restart": {deletes: true, restart: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			inner := keeperStore(t)
			st := &refusingSettings{Settings: inner}
			k := NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
			const all = Kept + 2
			for i := range Kept {
				k.Add(ctx, keptReport(i))
			}
			st.writes, st.deletes = c.writes, c.deletes
			k.Add(ctx, keptReport(Kept))
			st.writes, st.deletes = false, false
			if c.restart {
				k = NewKeeper(st, slog.New(slog.DiscardHandler), "role.diagreport.", "matter.role.diagreport")
				if err := k.Load(ctx); err != nil {
					t.Fatal(err)
				}
				if got := k.Summaries(""); len(got) != Kept || got[0].ID != keptReport(Kept).ID {
					t.Fatalf("loaded %d reports, the first %s", len(got), got[0].ID)
				}
			}
			k.Add(ctx, keptReport(Kept+1))
			for i := range all {
				_, stored, err := inner.GetSetting(ctx, k.ReportKey(keptReport(i).ID))
				if err != nil {
					t.Fatal(err)
				}
				if want := i >= all-Kept; stored != want {
					t.Errorf("report %d stored: %v, want %v", i, stored, want)
				}
			}
		})
	}
}

// TestReportKeeperLoadsPastAStoreThatFails: a row that cannot be read costs its report
// alone, an index that cannot be read is the caller's to know, and reports nothing
// names that cannot be deleted do not stop the role.
func TestReportKeeperLoadsPastAStoreThatFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	inner := keeperStore(t)
	st := &refusingSettings{Settings: inner}
	keeper := func() *Keeper {
		return NewKeeper(st, nil, "role.diagreport.", "matter.role.diagreport")
	}
	k := keeper()
	for i := range 2 {
		k.Add(ctx, keptReport(i))
	}
	st.unread = k.ReportKey(keptReport(0).ID)
	again := keeper()
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if s := again.Summaries(""); len(s) != 1 || s[0].ID != keptReport(1).ID {
		t.Errorf("loaded %+v, want the report that reads", s)
	}
	st.unread = k.IndexKey()
	if err := keeper().Load(ctx); !errors.Is(err, errRefused) {
		t.Errorf("Load without the index = %v, want the store's error", err)
	}
	st.unread, st.deletes = nil, true
	if err := inner.SetSetting(ctx, k.IndexKey(), "["); err != nil {
		t.Fatal(err)
	}
	damaged := keeper()
	if err := damaged.Load(ctx); err != nil || len(damaged.Summaries("")) != 0 {
		t.Errorf("Load of a damaged index = %v, %+v; want no report", err, damaged.Summaries(""))
	}
}
