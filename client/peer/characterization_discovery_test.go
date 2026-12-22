// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/mdns"
)

// recordQueries returns the questions of every query the harness's cache
// sent since the last call.
func (f *fakeMDNS) recordQueries(t *testing.T) func() [][]string {
	t.Helper()
	f.mu.Lock()
	f.record = true
	f.mu.Unlock()
	return func() [][]string {
		synctest.Wait()
		f.mu.Lock()
		sent := f.sent
		f.sent = nil
		f.mu.Unlock()
		out := make([][]string, 0, len(sent))
		for _, b := range sent {
			m, err := mdns.ParseDNSMessage(b)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			qs := make([]string, 0, len(m.Questions))
			for _, q := range m.Questions {
				qs = append(qs, q.Name+" "+q.Type.String())
			}
			out = append(out, qs)
		}
		return out
	}
}

// TestCharacterization_ConnectFollowsTheCache pins what a connection makes
// of the DNS-SD cache: it asks for the node at once and once for every
// caller, dials the most desirable address of the packet that brings
// several, whatever their order there, and stops asking then.
func TestCharacterization_ConnectFollowsTheCache(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		queries := h.mdns.recordQueries(t)
		p, _ := h.set.For(testAddr)
		if got := queries(); len(got) != 0 {
			t.Fatalf("a peer nobody connects asked %q", got)
		}
		first := connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		second := connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		if got := queries(); len(got) != 1 || !slices.Equal(got[0], []string{h.qname + " SRV", h.qname + " TXT"}) {
			t.Fatalf("two callers asked %q", got)
		}
		h.announceAddrs(t, "2001:db8::1", "fd00::2")
		if got := h.udp.next(t).to.String(); got != addr2 {
			t.Fatalf("the first attempt goes to %s, want %s", got, addr2)
		}
		synctest.Wait()
		h.udp.none(t)
		queries()
		time.Sleep(time.Hour) // the bubble's clock, which the cache runs on here
		if got := queries(); len(got) != 0 {
			t.Fatalf("asked on after an address was known: %q", got)
		}
		p.Close(context.Background())
		for _, res := range []<-chan connectResult{first, second} {
			if r := waitResult(t, res); !errors.Is(r.err, ErrClosed) {
				t.Fatalf("Connect after Close = %v", r.err)
			}
		}
	})
}
