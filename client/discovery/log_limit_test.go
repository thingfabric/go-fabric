// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

// atLevel counts the lines of msg at Info or above, and those below.
func (l *recordedLog) atLevel(msg string) (shown, debug int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.records {
		switch r := &l.records[i]; {
		case r.Message != msg:
		case r.Level >= slog.LevelInfo:
			shown++
		default:
			debug++
		}
	}
	return shown, debug
}

// TestNames_LinesAboutPacketsAreBounded: however many records of a kind the
// packets bring, the log has ten lines a minute about them at their level and
// the rest at Debug, and the first line of the next minute has their number.
func TestNames_LinesAboutPacketsAreBounded(t *testing.T) {
	t.Parallel()
	const event = "matter.discovery.srv_unavailable"
	var log recordedLog
	n, _, clk := testNames(t)
	n.logger = slog.New(&log)
	packet := func(round int) {
		rrs := make([]dns.RR, 50)
		for i := range rrs {
			rrs[i] = srvRR(fmt.Sprintf("%016X-%016X._matter._tcp.local", round, i), "h.local", 0, 120, true)
		}
		deliver(t, n, 7, rrs)
	}
	for round := range 10 {
		packet(round)
	}
	if shown, debug := log.atLevel(event); shown != logBurst || debug != 500-logBurst {
		t.Fatalf("%d lines shown and %d at Debug, want %d and %d", shown, debug, logBurst, 500-logBurst)
	}
	clk.Advance(logInterval)
	packet(10)
	if shown, _ := log.atLevel(event); shown != 2*logBurst {
		t.Fatalf("%d lines shown after a minute, want %d", shown, 2*logBurst)
	}
	counts := map[string]int{}
	for _, m := range log.messages(event) {
		counts[m["suppressed_since_last"]]++
	}
	if counts["490"] != 1 || len(counts) != 2 {
		t.Fatalf("suppressed_since_last has %v, want 490 on one line", counts)
	}
}

// TestLogLimiter_EventsAreCountedApart: a burst of one event leaves another its
// lines, and an interval without one has no count.
func TestLogLimiter_EventsAreCountedApart(t *testing.T) {
	t.Parallel()
	var l logLimiter
	for range 2 * logBurst {
		l.allow("a", time.Second)
	}
	if ok, suppressed := l.allow("b", time.Second); !ok || suppressed != 0 {
		t.Errorf("the first line of another event: %v, %d suppressed", ok, suppressed)
	}
	if ok, suppressed := l.allow("a", time.Second+logInterval); !ok || suppressed != logBurst {
		t.Errorf("the first line of the next interval: %v, %d suppressed, want %d", ok, suppressed, logBurst)
	}
	if ok, suppressed := l.allow("a", 2*time.Second+2*logInterval); !ok || suppressed != 0 {
		t.Errorf("the interval after it: %v, %d suppressed, want none", ok, suppressed)
	}
}

// TestSolicitor_LinesAboutAQueryThatFailsAreBounded: a query that cannot be sent
// is retried for as long as the search runs, and the log does not grow with it.
func TestSolicitor_LinesAboutAQueryThatFailsAreBounded(t *testing.T) {
	t.Parallel()
	var log recordedLog
	n, _, _ := testNames(t)
	n.logger = slog.New(&log)
	name := n.Get("a..b.local")
	for range 3 * logBurst {
		n.solicitor.query([]*pendingSolicitation{{name: name, types: []mdns.DNSType{mdns.DNSTypeA}}})
	}
	if shown, _ := log.atLevel("matter.discovery.solicit"); shown != logBurst {
		t.Fatalf("%d lines shown, want %d", shown, logBurst)
	}
}
