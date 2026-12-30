// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package subscription_test

// The single report hook: one [subscription.ReportSender] for every
// report of a manager, and a manager without one that fails visibly
// instead of draining what its subscriptions owe into nothing.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// sentReport is one call of a recording [subscription.ReportSender].
type sentReport struct {
	at     time.Duration
	report subscription.Report
}

// recordingSender records every report it is handed, at now's offset from
// t0, and answers with outcome(report).
type recordingSender struct {
	mu      sync.Mutex
	t0, now time.Time
	got     []sentReport
}

func (r *recordingSender) send(_ context.Context, _ *subscription.Subscription, report subscription.Report) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, sentReport{at: r.now.Sub(r.t0), report: report})
}

func (r *recordingSender) tick(m *subscription.Manager, at time.Duration) {
	r.mu.Lock()
	r.now = r.t0.Add(at)
	r.mu.Unlock()
	subscriptionseam.Of(m).Tick(context.Background(), r.t0.Add(at))
}

func (r *recordingSender) take() []sentReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}

func TestManagerWithoutAReportSenderRefusesSubscriptions(t *testing.T) {
	t.Parallel()
	m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
	if _, err := m.Subscribe(defaultArgs()); !errors.Is(err, subscription.ErrNoReportSender) {
		t.Fatalf("Subscribe without a sender: err = %v, want ErrNoReportSender", err)
	}
	if m.Active() != 0 {
		t.Fatalf("Active() = %d after a refused Subscribe", m.Active())
	}

	wired := newManager(subscription.Config{Version: versiontest.Profile()}, nil)
	sub, err := wired.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe with a sender: %v", err)
	}
	if _, err := m.Restore(sub.PeerSubscription(false), 7, nil); !errors.Is(err, subscription.ErrNoReportSender) {
		t.Fatalf("Restore without a sender: err = %v, want ErrNoReportSender", err)
	}

	m.SetReportSender(subscription.DiscardReports)
	if _, err := m.Subscribe(defaultArgs()); err != nil {
		t.Fatalf("Subscribe once a sender is set: %v", err)
	}
}

func TestReportSenderCarriesEventsAndPathsInOneReport(t *testing.T) {
	t.Parallel()
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	rec := &recordingSender{t0: time.Now()}
	m.SetReportSender(rec.send)
	args := defaultEventArgs()
	attr := mkPath(1, 0x0006, 0x0000)
	args.AttributePaths = []im.ConcreteAttributePath{attr}
	sub, err := m.Subscribe(args)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	sub.TouchLastReport(rec.t0)

	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))
	m.OnAttributeChanged(attr)
	rec.tick(m, 2*time.Second)
	got := rec.take()
	if len(got) != 1 {
		t.Fatalf("reports = %+v, want one", got)
	}
	r := got[0].report
	if len(r.Events) != 1 || len(r.Paths) != 1 || r.Paths[0] != attr || r.KeepAlive || r.Flush {
		t.Fatalf("report = %+v, want the event and the changed path together, neither keep-alive nor flush", r)
	}
	rec.tick(m, 4*time.Second)
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("a second report followed: %+v", got)
	}
}

func TestReportSenderFlush(t *testing.T) {
	t.Parallel()
	m, fire := newEventManager(subscription.Config{Version: versiontest.Profile()})
	rec := &recordingSender{t0: time.Now()}
	m.SetReportSender(rec.send)
	args := defaultEventArgs()
	attr := mkPath(1, 0x0006, 0x0000)
	args.AttributePaths = []im.ConcreteAttributePath{attr}
	if _, err := m.Subscribe(args); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	fire(mkEventFiring(1, 0x003B, 0x01, im.EventPriorityInfo))
	m.OnAttributeChanged(attr)
	m.FlushFabric(context.Background(), args.FabricIndex, 0)
	got := rec.take()
	if len(got) != 1 {
		t.Fatalf("flush reports = %+v, want one", got)
	}
	if r := got[0].report; !r.Flush || r.KeepAlive || len(r.Events) != 1 || len(r.Paths) != 1 {
		t.Fatalf("flush report = %+v, want Flush with the event and the path", r)
	}
}

func TestDetachedSenderDrainsNothing(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError}))
	m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, logger)
	rec := &recordingSender{t0: time.Now()}
	m.SetReportSender(rec.send)
	sub, err := m.Subscribe(defaultArgs())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	sub.TouchLastReport(rec.t0)
	attr := mkPath(1, 0x0006, 0x0000)

	m.SetReportSender(nil)
	m.OnAttributeChanged(attr)
	rec.tick(m, 2*time.Second)
	rec.tick(m, 3*time.Second)
	m.FlushFabric(context.Background(), 1, 0)
	if n := strings.Count(logs.String(), "no ReportSender"); n != 1 {
		t.Fatalf("the missing sender was logged %d times, want once:\n%s", n, logs.String())
	}

	m.SetReportSender(rec.send)
	rec.tick(m, 4*time.Second)
	got := rec.take()
	if len(got) != 1 || len(got[0].report.Paths) != 1 || got[0].report.Paths[0] != attr {
		t.Fatalf("reports = %+v, want the change held while no sender was set", got)
	}
}
