// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/internal/diagrecord"
)

// TestOTACutOncePerKey: one cut of a key runs at a time; ends that
// arrive while it runs cut once more after it — never in parallel, never
// lost (wave E review L5).
func TestOTACutOncePerKey(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var (
		mu            sync.Mutex
		calls, active int
		overlap       bool
	)
	rec := &otaRecorder{pending: map[diagrecord.OTAKey]bool{}}
	rec.report = func(context.Context, diagrecord.OTAKey) error {
		mu.Lock()
		calls++
		active++
		overlap = overlap || active > 1
		first := calls == 1
		mu.Unlock()
		started <- struct{}{}
		if first {
			<-release
		}
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	}
	k := diagrecord.OTAKey{Fabric: 1, Node: 0x55}
	rec.cut(k)
	<-started
	rec.cut(k)
	rec.cut(k)
	close(release)
	rec.wg.Wait()
	if calls != 2 || overlap {
		t.Errorf("%d cuts (overlapping %v), want 2 in turn", calls, overlap)
	}
	rec.cut(k)
	rec.wg.Wait()
	if calls != 3 {
		t.Errorf("%d cuts after the run ended, want 3", calls)
	}
}
