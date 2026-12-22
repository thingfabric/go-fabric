// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"log/slog"

	"thingfabric.dev/go-fabric/internal/diagrecord"
	"thingfabric.dev/go-fabric/store"
)

// KeptDiagnosticReports is how many reports of each kind the controller
// keeps: the newest, in its store, so they survive a restart — after a
// failed pairing a host is often restarted (concept v14 §D.4).
const KeptDiagnosticReports = diagrecord.Kept

// The controller's diagnostic reports are kept under these store keys and
// log messages (internal/diagrecord.Keeper): the index at
// "controller.diagreport.index", each report at
// "controller.diagreport.report.<id>".
const (
	diagReportKeys = "controller.diagreport."
	diagReportLogs = "matter.controller.diagreport"
)

// newReportKeeper is the controller's keeper over st.
func newReportKeeper(st store.Settings, log *slog.Logger) *diagrecord.Keeper {
	return diagrecord.NewKeeper(st, log, diagReportKeys, diagReportLogs)
}

// DiagnosticReports returns the heads of the diagnostic reports the
// controller keeps, newest first: of kind, or of every kind for "". This
// release records [diagreport.KindPairing]: one report per
// [Controller.Pair] and [Controller.PairDiscovered] that got as far as
// its first step — and [diagreport.KindReachability]: per node, on
// demand ([Controller.DiagnoseReachability]) and when a node goes
// offline, leaves the fabric or no longer holds it; the newest [KeptDiagnosticReports] of each kind are
// kept in the store and survive a restart, a successful attempt compact.
// None once Close has begun.
func (c *Controller) DiagnosticReports(kind DiagnosticReportKind) []DiagnosticReportSummary {
	if _, ok := c.open(); !ok || c.reports == nil {
		return nil
	}
	return c.reports.Summaries(kind)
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
	return c.reports.Get(id)
}

// OnDiagnosticReport registers fn for every report the controller keeps
// from now on, with the report's head; [Controller.DiagnosticReport]
// reads the report. fn runs on the goroutine that finished the operation
// — for a pairing, Pair's, before Pair returns — after the report was
// kept; it must not block. A panicking fn is logged
// (matter.controller.diagreport.observer_panic) and the others run. It
// returns the unsubscribe function; once Close has begun it registers
// nothing. ctx is the finished operation's, without its cancellation —
// for a pairing, Pair's.
func (c *Controller) OnDiagnosticReport(fn func(ctx context.Context, s DiagnosticReportSummary)) (unsubscribe func()) {
	if _, ok := c.open(); !ok || fn == nil || c.reports == nil {
		return func() {}
	}
	return c.reports.OnReport(fn)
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
	return c.reports.AddSource(kind, src)
}
