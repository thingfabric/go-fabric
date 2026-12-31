// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAttachCaseHandlerProviderWiresTheEvictionObserver pins that
// AttachCaseHandlerProvider registers [Bridge.ForgetSigma1Replied] as the
// provider's eviction observer — an adapter the provider lets go takes the
// router's record of its handshake with it — and that a detach, a
// replacing attach and Stop remove it again.
func TestAttachCaseHandlerProviderWiresTheEvictionObserver(t *testing.T) {
	t.Parallel()
	key := onExchange(0x51)
	rig := func(t *testing.T) (*Bridge, *PerExchangeCaseProvider) {
		t.Helper()
		b, err := New(wbEmptySnapshotter, newFakeAdvertiser(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b, NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) })
	}
	evict := func(b *Bridge, p *PerExchangeCaseProvider) (recordKept bool) {
		b.mu.Lock()
		b.sc.putRecord(key, sigma1Record{mark: markOfHash([32]byte{0x51})})
		b.mu.Unlock()
		_ = p.Resolve(key)
		p.Forget(key)
		b.mu.Lock()
		defer b.mu.Unlock()
		_, kept := b.sc.recordOf(key)
		return kept
	}

	t.Run("attached", func(t *testing.T) {
		t.Parallel()
		b, p := rig(t)
		b.AttachCaseHandlerProvider(p)
		if evict(b, p) {
			t.Fatal("the record outlived its evicted adapter")
		}
	})
	for _, c := range []struct {
		name    string
		release func(b *Bridge)
	}{
		{"detach", func(b *Bridge) { b.AttachCaseHandlerProvider(nil) }},
		{"replace", func(b *Bridge) {
			b.AttachCaseHandlerProvider(NewPerExchangeCaseProvider(func() *CaseAdapter { return NewCaseAdapter(CaseConfig{}) }))
		}},
		{"Stop", func(b *Bridge) { _ = b.Stop(context.Background()) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b, p := rig(t)
			b.AttachCaseHandlerProvider(p)
			c.release(b)
			if !evict(b, p) {
				t.Fatal("an eviction after the release reached the bridge")
			}
		})
	}
}
