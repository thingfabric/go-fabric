// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/store"
)

// KeptDiagnosticReports is how many reports of each kind the controller
// keeps: the newest, in its store, so they survive a restart — after a
// failed pairing a host is often restarted (concept v14 §D.4).
const KeptDiagnosticReports = 20

// The store keys of the kept reports: the index (the ids, newest first,
// every kind) and one key per report holding its full JSON. A report
// holds no secret, so the keys are plain settings.
const (
	diagReportIndexKey  = "controller.diagreport.index"
	diagReportKeyPrefix = "controller.diagreport.report."
)

// reportKeeper holds the controller's diagnostic reports: per kind the
// newest [KeptDiagnosticReports], newest first, in memory and in the
// store. A successful attempt is kept compact (no messages, no log).
type reportKeeper struct {
	st  *store.Store
	log *slog.Logger

	// saveMu orders the saves: each computes the index it writes under
	// mu inside saveMu, so the stored index is always the last one; mu is
	// never held across store I/O.
	saveMu sync.Mutex
	mu     sync.Mutex
	byKind map[diagreport.Kind][]*diagreport.Report

	listeners observe.Listeners[diagreport.Summary]

	srcMu   sync.Mutex
	sources map[diagreport.Kind][]*diagreport.SectionSource
}

// sectionTimeout bounds a host's section sources for one report.
const sectionTimeout = 2 * time.Second

// sections runs the host's sources for r's kind, each on its own copy of
// r and its own goroutine, bounded by [sectionTimeout]: what a source
// returns after the bound is dropped, and a source that never returns
// leaks its goroutine, logged. A panicking source is logged and adds
// nothing. The sections keep the sources' registration order.
func (k *reportKeeper) sections(ctx context.Context, r *diagreport.Report) []diagreport.Section {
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
			observe.Contain(k.log, "matter.controller.diagreport.observer_panic", "diagnostic_section", func() {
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
			k.log.Warn("matter.controller.diagreport.section_late", slog.String("report", r.ID), slog.Any("err", ctx.Err()))
			return slices.Concat(got...)
		}
	}
	return slices.Concat(got...)
}

// addSource registers src for kind.
func (k *reportKeeper) addSource(kind diagreport.Kind, src diagreport.SectionSource) (remove func()) {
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

func newReportKeeper(st *store.Store, log *slog.Logger) *reportKeeper {
	return &reportKeeper{st: st, log: log, byKind: map[diagreport.Kind][]*diagreport.Report{}}
}

// load reads the kept reports from the store; one that does not read —
// a store error on its key, or JSON that does not parse — is dropped with
// a log line, so one damaged report never stops the controller.
func (k *reportKeeper) load(ctx context.Context) error {
	if k.st == nil {
		return nil
	}
	v, ok, err := k.st.GetSetting(ctx, store.Setting(diagReportIndexKey))
	if err != nil || !ok {
		return err
	}
	var ids []string
	if err := json.Unmarshal([]byte(v), &ids); err != nil {
		k.log.Warn("matter.controller.diagreport.index_unreadable", slog.Any("err", err))
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, id := range ids {
		raw, ok, err := k.st.GetSetting(ctx, store.Setting(diagReportKeyPrefix+id))
		if err != nil {
			k.log.Warn("matter.controller.diagreport.unreadable", slog.String("report", id), slog.Any("err", err))
			continue
		}
		if !ok {
			continue
		}
		r, err := diagreport.Parse([]byte(raw))
		if err != nil {
			k.log.Warn("matter.controller.diagreport.unreadable", slog.String("report", id), slog.Any("err", err))
			continue
		}
		k.byKind[r.Kind] = append(k.byKind[r.Kind], r)
	}
	return nil
}

// add keeps r — compacted when it succeeded — drops the oldest of its
// kind beyond the bound, persists the change and tells the observers.
// A store error is logged: the report stays in memory.
func (k *reportKeeper) add(ctx context.Context, r *diagreport.Report) {
	if r.Outcome == diagreport.OutcomeSucceeded {
		r = r.Compacted()
	}
	k.saveMu.Lock()
	k.mu.Lock()
	list := append([]*diagreport.Report{r}, k.byKind[r.Kind]...)
	var dropped []*diagreport.Report
	if len(list) > KeptDiagnosticReports {
		dropped = list[KeptDiagnosticReports:]
		list = list[:KeptDiagnosticReports:KeptDiagnosticReports]
	}
	k.byKind[r.Kind] = list
	index := k.indexLocked()
	k.mu.Unlock()
	if k.st != nil {
		if err := k.persist(ctx, r, dropped, index); err != nil {
			k.log.Warn("matter.controller.diagreport.not_saved", slog.String("report", r.ID), slog.Any("err", err))
		}
	}
	k.saveMu.Unlock()
	k.listeners.Emit(k.log, "matter.controller.diagreport.observer_panic", "diagnostic_report", r.Summary())
}

// indexLocked is the ids of every kept report, newest first.
func (k *reportKeeper) indexLocked() []string {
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

func (k *reportKeeper) persist(ctx context.Context, r *diagreport.Report, dropped []*diagreport.Report, index []string) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	idx, err := json.Marshal(index)
	if err != nil {
		return err
	}
	if err := k.st.SetSettings(ctx, map[store.SettingKey]string{
		store.Setting(diagReportKeyPrefix + r.ID): string(body),
		store.Setting(diagReportIndexKey):         string(idx),
	}); err != nil {
		return err
	}
	if len(dropped) == 0 {
		return nil
	}
	keys := make([]store.SettingKey, 0, len(dropped))
	for _, d := range dropped {
		keys = append(keys, store.Setting(diagReportKeyPrefix+d.ID))
	}
	return k.st.DeleteSettings(ctx, keys...)
}

// summaries are the kept reports' heads, newest first: of kind, or of
// every kind for "".
func (k *reportKeeper) summaries(kind diagreport.Kind) []diagreport.Summary {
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

// get is a copy of the kept report id.
func (k *reportKeeper) get(id string) (*diagreport.Report, bool) {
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

// DiagnosticReports returns the heads of the diagnostic reports the
// controller keeps, newest first: of kind, or of every kind for "". This
// release records [diagreport.KindPairing]: one report per
// [Controller.Pair] and [Controller.PairDiscovered] that got as far as
// its first step; the newest [KeptDiagnosticReports] of each kind are
// kept in the store and survive a restart, a successful attempt compact.
// None once Close has begun.
func (c *Controller) DiagnosticReports(kind DiagnosticReportKind) []DiagnosticReportSummary {
	if _, ok := c.open(); !ok || c.reports == nil {
		return nil
	}
	return c.reports.summaries(kind)
}

// DiagnosticReport returns a copy of the kept report id, false for an id
// the controller does not keep (or once Close has begun). A failed
// [Controller.Pair] names its report in its error ([diagreport.ReportID]).
// The report is the full variant: no secret, every identifier;
// [diagreport.Report.Public] is the one fit for a public issue.
func (c *Controller) DiagnosticReport(id string) (*DiagnosticReport, bool) {
	if _, ok := c.open(); !ok || c.reports == nil {
		return nil, false
	}
	return c.reports.get(id)
}

// OnDiagnosticReport registers fn for every report the controller keeps
// from now on, with the report's head; [Controller.DiagnosticReport]
// reads the report. fn runs on the goroutine that finished the operation
// — for a pairing, Pair's, before Pair returns — after the report was
// kept; it must not block. A panicking fn is logged
// (matter.controller.diagreport.observer_panic) and the others run. It
// returns the unsubscribe function; once Close has begun it registers
// nothing.
func (c *Controller) OnDiagnosticReport(fn func(DiagnosticReportSummary)) (unsubscribe func()) {
	if _, ok := c.open(); !ok || fn == nil || c.reports == nil {
		return func() {}
	}
	return c.reports.listeners.Add(fn)
}

// AddDiagnosticSection registers src as a source of the host's own
// sections in every report of kind the controller keeps from now on —
// the host's view of the operation (a mapping decision, a channel), which
// the module cannot see (concept v14 §I.3). src runs before the report is
// kept and the observers hear of it, on a copy of the report, bounded by
// 2 s; it returns its sections structured and already free of secrets,
// and the public rendering redacts them again. It returns the function
// that removes src; once Close has begun it registers nothing.
func (c *Controller) AddDiagnosticSection(kind DiagnosticReportKind, src DiagnosticSectionSource) (remove func()) {
	if _, ok := c.open(); !ok || src == nil || c.reports == nil {
		return func() {}
	}
	return c.reports.addSource(kind, src)
}
