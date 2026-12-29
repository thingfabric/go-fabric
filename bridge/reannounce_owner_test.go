// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// slowReannouncer is an advertiser whose "reconnect" event blocks until
// release closes — a host's advertiser that is slow to take it.
type slowReannouncer struct {
	*mdns.Noop
	entered, release chan struct{}
	returned         atomic.Bool
}

func (a *slowReannouncer) ServiceDisconnected(string, string) {
	close(a.entered)
	<-a.release
	a.returned.Store(true)
}

// TestStopWaitsForTheSessionReannounce pins the bridge as the owner of
// the session re-announce goroutine (ADR 0026 principle 5): Stop returns only
// after the event returned, before the advertiser closes.
func TestStopWaitsForTheSessionReannounce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		adv := &slowReannouncer{Noop: mdns.NewNoop(), entered: make(chan struct{}), release: make(chan struct{})}
		b, err := New(wbEmptySnapshotter, adv, Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		serveInMemory(t, b)
		skipRequiredPortCheck(b)
		if err := b.Start(ctx); err != nil {
			t.Fatal(err)
		}
		b.AnnounceFabric(ctx, 1, [8]byte{0x01}, 0x11)
		b.triggerSessionReannounce(1)
		<-adv.entered
		var stopped atomic.Bool
		done := make(chan error, 1)
		go func() {
			err := b.Stop(ctx)
			stopped.Store(true)
			done <- err
		}()
		synctest.Wait()
		if stopped.Load() {
			t.Fatal("Stop returned while the session re-announce still ran")
		}
		close(adv.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !adv.returned.Load() {
			t.Fatal("Stop returned while the session re-announce still ran")
		}
		b.triggerSessionReannounce(1) // stopped: starts nothing
	})
}
