// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package outbox

import (
	"slices"
	"testing"
)

// TestAQueueThatIsNeverEmptyDoesNotGrow: a call that adds the next one keeps the
// queue from running empty; its capacity follows the calls that wait and not the
// ones that ran, and their order stays.
func TestAQueueThatIsNeverEmptyDoesNotGrow(t *testing.T) {
	t.Parallel()
	const waiting, calls = 5, 20000
	var (
		q    Queue
		ran  []int
		most int
		add  func(i int)
	)
	add = func(i int) {
		q.Add(func() {
			ran = append(ran, i)
			most = max(most, cap(q.entries))
			if i+waiting < calls {
				add(i + waiting)
			}
		})
	}
	for i := range waiting {
		add(i)
	}
	q.Deliver(false)
	if len(ran) != calls || !slices.IsSorted(ran) {
		t.Errorf("%d calls ran, in order %v; want %d in order", len(ran), slices.IsSorted(ran), calls)
	}
	if most > 8*waiting {
		t.Errorf("%d places for %d waiting calls", most, waiting)
	}
}
