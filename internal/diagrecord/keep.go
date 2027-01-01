// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/store"
)

// Kept is how many reports of each kind a keeper holds: the newest, in its
// store, so they survive a restart — after a failed pairing a host is often
// restarted.
const Kept = 20

// Keeper holds a role's diagnostic reports: per kind the newest [Kept],
// newest first, in memory and in the store under its prefix — the index
// (the ids, newest first, every kind) at prefix+"index" and one key per
// report at prefix+"report.<id>" holding its full JSON. A report holds no
// secret, so the keys are plain settings. A successful operation is kept
// compact (no messages, no log).
//
// The index names every report there is a row of, so none is left behind
// unknown: a dropped report's row is deleted before the index without it is
// written, and its id stays in the index while the store refuses to delete it.
type Keeper struct {
	st     store.Settings
	log    *slog.Logger
	prefix string
	// msg is the log message prefix ("matter.controller.diagreport").
	msg string

	// saveMu orders the saves: each computes the index it writes under
	// mu inside saveMu, so the stored index is always the last one; mu is
	// never held across store I/O.
	saveMu sync.Mutex
	// unsaved are the kept reports the store refused, stale the ids of the
	// dropped ones whose row it still has; the next save takes both. saveMu
	// guards them.
	unsaved map[string]*diagreport.Report
	stale   []string

	mu     sync.Mutex
	byKind map[diagreport.Kind][]*diagreport.Report

	listeners observe.Listeners[reportKept]

	srcMu   sync.Mutex
	sources map[diagreport.Kind][]*diagreport.SectionSource
}

// NewKeeper is the keeper of a role whose settings keys begin with prefix
// ("controller.diagreport.") and whose log messages with msg
// ("matter.controller.diagreport"); st nil keeps reports in memory only.
func NewKeeper(st store.Settings, log *slog.Logger, prefix, msg string) *Keeper {
	if log == nil {
		log = slog.Default()
	}
	return &Keeper{st: st, log: log, prefix: prefix, msg: msg, byKind: map[diagreport.Kind][]*diagreport.Report{}}
}

// IndexKey and ReportKey are the store keys of the index and of report id.
func (k *Keeper) IndexKey() store.SettingKey { return store.Setting(k.prefix + "index") }

// ReportKey is the store key of report id.
func (k *Keeper) ReportKey(id string) store.SettingKey {
	return store.Setting(k.prefix + "report." + id)
}

// sectionTimeout bounds a host's section sources for one report.
const sectionTimeout = 2 * time.Second

// Sections runs the host's sources for r's kind, each on its own copy of
// r and its own goroutine, bounded by 2 s: what a source returns after the
// bound is dropped, and a source that never returns leaks its goroutine,
// logged. A panicking source is logged and adds nothing. The sections keep
// the sources' registration order; a reference whose path is not relative
// loses its path ([diagreport.Section.Sanitized]).
func (k *Keeper) Sections(ctx context.Context, r *diagreport.Report) []diagreport.Section {
	k.srcMu.Lock()
	srcs := slices.Clone(k.sources[r.Kind])
	k.srcMu.Unlock()
	if len(srcs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, sectionTimeout)
	defer cancel()
	type result struct {
		i        int
		sections []diagreport.Section
	}
	results := make(chan result, len(srcs)) // buffered: a late source never blocks
	for i, src := range srcs {
		copied := r.Clone()
		go func() {
			var out []diagreport.Section
			observe.Contain(k.log, k.msg+".observer_panic", "diagnostic_section", func() {
				out = (*src)(ctx, copied)
			})
			results <- result{i, out}
		}()
	}
	got := make([][]diagreport.Section, len(srcs))
	for range srcs {
		select {
		case res := <-results:
			got[res.i] = res.sections
		case <-ctx.Done():
			k.log.Warn(k.msg+".section_late", slog.String("report", r.ID), slog.Any("err", ctx.Err()))
			return sanitized(slices.Concat(got...))
		}
	}
	return sanitized(slices.Concat(got...))
}

// sanitized is secs, each [diagreport.Section.Sanitized].
func sanitized(secs []diagreport.Section) []diagreport.Section {
	for i := range secs {
		secs[i] = secs[i].Sanitized()
	}
	return secs
}

// AddSource registers src for kind and returns its removal.
func (k *Keeper) AddSource(kind diagreport.Kind, src diagreport.SectionSource) (remove func()) {
	entry := &src
	k.srcMu.Lock()
	if k.sources == nil {
		k.sources = map[diagreport.Kind][]*diagreport.SectionSource{}
	}
	k.sources[kind] = append(k.sources[kind], entry)
	k.srcMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			k.srcMu.Lock()
			k.sources[kind] = slices.DeleteFunc(k.sources[kind], func(e *diagreport.SectionSource) bool { return e == entry })
			k.srcMu.Unlock()
		})
	}
}

// reportKept is a kept report's head with the context Add was given.
type reportKept struct {
	ctx context.Context //nolint:containedctx // Add's context, delivered with the head
	s   diagreport.Summary
}

// OnReport registers fn for every report kept from now on. ctx is the
// context [Keeper.Add] was given, without its cancellation: the
// operation's whose report was kept.
func (k *Keeper) OnReport(fn func(ctx context.Context, s diagreport.Summary)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return k.listeners.Add(func(r reportKept) { fn(r.ctx, r.s) })
}

// Load reads the kept reports from the store; one that does not read — a
// store error on its key, or JSON that does not parse — is dropped with a
// log line, so one damaged report never stops the role. Its row, and that of a
// report beyond the bound, is deleted with the next save. With an unreadable
// index nothing names the rows any more, so every report's goes here.
func (k *Keeper) Load(ctx context.Context) error {
	if k.st == nil {
		return nil
	}
	v, ok, err := k.st.GetSetting(ctx, k.IndexKey())
	if err != nil || !ok {
		return err
	}
	var ids []string
	if err := json.Unmarshal([]byte(v), &ids); err != nil {
		k.log.Warn(k.msg+".index_unreadable", slog.Any("err", err))
		if err := k.st.DeleteSettingsWithPrefix(ctx, k.prefix+"report."); err != nil {
			k.log.Warn(k.msg+".not_deleted", slog.Any("err", err))
		}
		return nil
	}
	k.saveMu.Lock()
	defer k.saveMu.Unlock()
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, id := range ids {
		raw, ok, err := k.st.GetSetting(ctx, k.ReportKey(id))
		if err != nil {
			k.log.Warn(k.msg+".unreadable", slog.String("report", id), slog.Any("err", err))
			k.stale = append(k.stale, id)
			continue
		}
		if !ok {
			continue
		}
		r, err := diagreport.Parse([]byte(raw))
		if err != nil {
			k.log.Warn(k.msg+".unreadable", slog.String("report", id), slog.Any("err", err))
			k.stale = append(k.stale, id)
			continue
		}
		if len(k.byKind[r.Kind]) == Kept {
			k.stale = append(k.stale, id)
			continue
		}
		k.byKind[r.Kind] = append(k.byKind[r.Kind], r)
	}
	return nil
}

// Add keeps r — compacted when it succeeded — drops the oldest of its kind
// beyond the bound, persists the change and tells the observers. A store
// error is logged: the report stays in memory, and the next save takes it.
func (k *Keeper) Add(ctx context.Context, r *diagreport.Report) {
	if r.Outcome == diagreport.OutcomeSucceeded {
		r = r.Compacted()
	}
	k.saveMu.Lock()
	k.mu.Lock()
	list := append([]*diagreport.Report{r}, k.byKind[r.Kind]...)
	var dropped []*diagreport.Report
	if len(list) > Kept {
		dropped = list[Kept:]
		list = list[:Kept:Kept]
	}
	k.byKind[r.Kind] = list
	index := k.indexLocked()
	k.mu.Unlock()
	if k.st != nil {
		if err := k.persist(ctx, r, dropped, index); err != nil {
			k.log.Warn(k.msg+".not_saved", slog.String("report", r.ID), slog.Any("err", err))
		}
	}
	k.saveMu.Unlock()
	k.listeners.Emit(k.log, k.msg+".observer_panic", "diagnostic_report", reportKept{ctx: context.WithoutCancel(ctx), s: r.Summary()})
}

// indexLocked is the ids of every kept report, newest first.
func (k *Keeper) indexLocked() []string {
	var all []*diagreport.Report
	for _, l := range k.byKind {
		all = append(all, l...)
	}
	slices.SortStableFunc(all, func(a, b *diagreport.Report) int { return b.Start.Compare(a.Start) })
	ids := make([]string, 0, len(all))
	for _, r := range all {
		ids = append(ids, r.ID)
	}
	return ids
}

// persist saves r, the index and what the store refused before, and deletes the
// rows of the dropped reports. The caller holds saveMu.
func (k *Keeper) persist(ctx context.Context, r *diagreport.Report, dropped []*diagreport.Report, index []string) error {
	if k.unsaved == nil {
		k.unsaved = map[string]*diagreport.Report{}
	}
	k.unsaved[r.ID] = r
	for _, d := range dropped {
		delete(k.unsaved, d.ID)
		k.stale = append(k.stale, d.ID)
	}
	var refused error
	if len(k.stale) > 0 {
		keys := make([]store.SettingKey, 0, len(k.stale))
		for _, id := range k.stale {
			keys = append(keys, k.ReportKey(id))
		}
		if refused = k.st.DeleteSettings(ctx, keys...); refused == nil {
			k.stale = nil
		}
	}
	values := make(map[store.SettingKey]string, len(k.unsaved)+1)
	for id, u := range k.unsaved {
		body, err := json.Marshal(u)
		if err != nil {
			delete(k.unsaved, id) // it will never encode
			refused = errors.Join(refused, err)
			continue
		}
		values[k.ReportKey(id)] = string(body)
	}
	idx, err := json.Marshal(append(index, k.stale...))
	if err != nil {
		return err
	}
	values[k.IndexKey()] = string(idx)
	if err := k.st.SetSettings(ctx, values); err != nil {
		return errors.Join(refused, err)
	}
	clear(k.unsaved)
	return refused
}

// Summaries are the kept reports' heads, newest first: of kind, or of
// every kind for "".
func (k *Keeper) Summaries(kind diagreport.Kind) []diagreport.Summary {
	k.mu.Lock()
	defer k.mu.Unlock()
	var all []*diagreport.Report
	for kd, l := range k.byKind {
		if kind == "" || kd == kind {
			all = append(all, l...)
		}
	}
	slices.SortStableFunc(all, func(a, b *diagreport.Report) int { return b.Start.Compare(a.Start) })
	out := make([]diagreport.Summary, 0, len(all))
	for _, r := range all {
		out = append(out, r.Summary())
	}
	return out
}

// Get is a copy of the kept report id.
func (k *Keeper) Get(id string) (*diagreport.Report, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, l := range k.byKind {
		for _, r := range l {
			if r.ID == id {
				return r.Clone(), true
			}
		}
	}
	return nil, false
}
