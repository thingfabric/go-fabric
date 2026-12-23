// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"net"
	"testing"

	"github.com/miekg/dns"
)

// TestStaleTruncatedTimerAnswersNoLaterQuery: a held query's wait timer
// that fired but waits for the responder's lock while the query completes
// must not answer a new truncated query from the same querier, which
// takes the same key (multicast queries carry Id 0) and whose first wait
// has the same per-query generation. The new query stays held, waiting
// for the known answers of its continuation (RFC 6762 §7.2), and is not
// answered from its first part (opus review F5).
func TestStaleTruncatedTimerAnswersNoLaterQuery(t *testing.T) {
	t.Parallel()
	r, w, _ := newBoundFixture()
	querier := &net.UDPAddr{IP: net.ParseIP("192.168.1.50"), Port: 5353}
	first := func() *dns.Msg {
		q := anyQuery(noiseAnswers(3)...)
		q.Truncated = true
		return q
	}
	deliver(t, r, first(), 1, querier)
	key := truncatedKey(first(), 1, querier)
	r.mu.Lock()
	a := r.answers.truncated[key]
	staleGen := a.gen
	r.mu.Unlock()
	if a == nil || staleGen != 1 {
		t.Fatalf("query A held %v at generation %d, want held at 1", a != nil, staleGen)
	}
	// A completes with its continuation and is answered.
	deliver(t, r, queryMsg(nil, fooPTR()), 1, querier)
	expectSent(t, w.take(), 1)
	// B: the same querier's next truncated query, under the same key.
	deliver(t, r, first(), 1, querier)
	expectSent(t, w.take(), 0)
	r.mu.Lock()
	b := r.answers.truncated[key]
	r.mu.Unlock()
	if b == nil || b == a || b.gen != staleGen {
		t.Fatalf("query B held %v (distinct %v) at generation %d, want a new query at %d", b != nil, b != a, b.gen, staleGen)
	}
	// A's timer callback, late.
	r.processTruncated(key, a, staleGen, 1, querier)
	expectSent(t, w.take(), 0)
	r.mu.Lock()
	still := r.answers.truncated[key] == b
	r.mu.Unlock()
	if !still {
		t.Fatal("A's late timer removed query B")
	}
}
