// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/node"
)

// sampleLog collects the probe's verdicts.
type sampleLog struct {
	mu      sync.Mutex
	samples []node.HealthSample
}

func (l *sampleLog) add(s node.HealthSample) {
	l.mu.Lock()
	l.samples = append(l.samples, s)
	l.mu.Unlock()
}

func (l *sampleLog) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.samples)
}

// waitSamples waits (wall clock) until log holds n samples: the probe
// records on its own goroutine.
func waitSamples(t *testing.T, log *sampleLog, n int) {
	t.Helper()
	waitLive(t, "the health samples", func() bool { return log.len() >= n })
}

// The health probe samples the listener at Start and on every interval
// of the node's clock, and Health returns the last verdict.
func TestHealthProbeSamplesOnTheNodesClock(t *testing.T) {
	ctx := context.Background()
	fake := clocktest.New(time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC))
	log := &sampleLog{}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db")))
	cfg.Clock = fake
	cfg.Health = &node.Health{Interval: 10 * time.Second}
	n := newNode(t, cfg)
	n.OnHealthSample(func(_ context.Context, s node.HealthSample) { log.add(s) })
	// The queued variant of the one callback rule (ADR 0025 principle 8)
	// sees the same verdicts on the node's callback goroutine; an
	// unsubscribed callback sees none.
	queued := &sampleLog{}
	n.OnHealthSampleAsync(func(_ context.Context, s node.HealthSample) { queued.add(s) })
	gone := &sampleLog{}
	n.OnHealthSample(func(_ context.Context, s node.HealthSample) { gone.add(s) })()
	if _, ok := n.Health(); ok {
		t.Fatal("a sample before Start")
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitSamples(t, log, 1)
	s, ok := n.Health()
	if !ok || !s.Healthy || !strings.Contains(s.Note, n.LocalAddr()) {
		t.Fatalf("Health() = %+v %v, want healthy on %s", s, ok, n.LocalAddr())
	}
	fake.Advance(10 * time.Second)
	waitSamples(t, log, 2)
	waitSamples(t, queued, 2)
	if gone.len() != 0 {
		t.Errorf("an unsubscribed callback saw %d samples", gone.len())
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	count := log.len()
	fake.Advance(time.Minute)
	if got := log.len(); got != count {
		t.Fatalf("%d samples after Stop, want %d", got, count)
	}
	if s, ok := n.Health(); !ok || !s.Healthy {
		t.Fatalf("Health() after Stop = %+v %v, want the last healthy verdict", s, ok)
	}
}

// The zero Health runs no probe; a negative interval is refused.
func TestHealthProbeOff(t *testing.T) {
	ctx := context.Background()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db"))))
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.Health(); ok {
		t.Fatal("a sample without a probe")
	}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "m.db")))
	cfg.Health = &node.Health{Interval: -time.Second}
	if err := cfg.Validate(); err == nil {
		t.Fatal("a negative Health.Interval validated")
	}
}
