// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package alarm_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/alarm"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// gatedSource answers SmokeCOState; when armed, the next caller takes the
// state it read and waits for release before it returns it.
type gatedSource struct {
	mu      sync.Mutex
	st      smokedef.State
	armed   bool
	entered chan struct{}
	release chan struct{}
}

func (g *gatedSource) SmokeCOState(_ context.Context) smokedef.State {
	g.mu.Lock()
	st, block := g.st, g.armed
	g.armed = false
	g.mu.Unlock()
	if block {
		close(g.entered)
		<-g.release
	}
	return st
}

func (g *gatedSource) set(state smokedef.AlarmStateEnum, arm bool) {
	g.mu.Lock()
	g.st.SmokeState, g.armed = state, arm
	g.mu.Unlock()
}

type orderedEvents struct {
	mu  sync.Mutex
	ids []uint32
}

func (p *orderedEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	p.mu.Lock()
	p.ids = append(p.ids, uint32(event))
	p.mu.Unlock()
}

func (p *orderedEvents) seen() []uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ids)
}

// TestOverlappingRefreshesKeepTheNewestBaseline: a Refresh that read
// Warning and a later one that read Normal overlap; the later one runs
// after the first, so the events follow the device — SmokeAlarm, then
// AllClear — and the baseline ends at Normal, where the next Refresh
// finds nothing to report.
func TestOverlappingRefreshesKeepTheNewestBaseline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := &gatedSource{entered: make(chan struct{}), release: make(chan struct{})}
		srv, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: src, Features: smokedef.FeatureSmokeAlarm})
		if err != nil {
			t.Fatal(err)
		}
		ev := &orderedEvents{}
		srv.SetMatterEventEmitter(ev)
		srv.SetEndpoint(1)
		srv.Refresh(context.Background()) // baseline: Normal
		src.set(smokedef.AlarmStateWarning, true)
		first := make(chan struct{})
		go func() { srv.Refresh(context.Background()); close(first) }() // reads Warning, then stalls
		<-src.entered
		src.set(smokedef.AlarmStateNormal, false) // the alarm cleared
		second := make(chan struct{})
		go func() { srv.Refresh(context.Background()); close(second) }() // the notifier: reads Normal
		synctest.Wait()
		close(src.release)
		<-first
		<-second
		want := []uint32{uint32(smokedef.EventSmokeAlarm), uint32(smokedef.EventAllClear)}
		if got := ev.seen(); !slices.Equal(got, want) {
			t.Fatalf("events %v after both refreshes, want %v (SmokeAlarm, then AllClear)", got, want)
		}
		srv.Refresh(context.Background())
		if got := ev.seen(); !slices.Equal(got, want) {
			t.Errorf("events %v after a further Refresh: the baseline fell back to Warning", got)
		}
	})
}
