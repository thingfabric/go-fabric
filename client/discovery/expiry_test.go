// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// TestRecordAges_AgainstAModel: whatever is added, removed and reclassified,
// the records come out by the time they expire, those of one time in the order
// they were added, and the bound takes the oldest of those no resolution
// observes, then the oldest of the rest.
func TestRecordAges_AgainstAModel(t *testing.T) {
	t.Parallel()
	type entry struct {
		rec              *Record
		resolved         bool
		added, evictedBy int
	}
	epoch := time.Unix(1_800_000_000, 0)
	for seed := range uint64(50) {
		rng := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a test's operations
		var ages recordAges
		var model []*entry
		clock := 0
		for range 400 {
			clock++
			switch op := rng.IntN(6); {
			case op < 3 || len(model) == 0:
				e := &entry{rec: &Record{ExpiresAt: epoch.Add(time.Duration(rng.IntN(20)) * time.Second)}, resolved: rng.IntN(2) == 0, added: clock, evictedBy: clock}
				ages.add(e.rec, e.resolved)
				ages.add(e.rec, !e.resolved) // stays as it is
				model = append(model, e)
			case op == 3:
				i := rng.IntN(len(model))
				ages.remove(model[i].rec)
				ages.remove(model[i].rec)
				model = slices.Delete(model, i, i+1)
			default:
				e, to := model[rng.IntN(len(model))], rng.IntN(2) == 0
				ages.reclassify(e.rec, to)
				if e.resolved != to {
					e.resolved, e.evictedBy = to, clock
				}
			}
			if ages.len() != len(model) {
				t.Fatalf("seed %d: %d records, want %d", seed, ages.len(), len(model))
			}
			if len(model) == 0 {
				if ages.oldest() != nil || !ages.next().IsZero() {
					t.Fatalf("seed %d: a record of none", seed)
				}
				continue
			}
			oldest := slices.MinFunc(model, func(a, b *entry) int {
				if a.resolved != b.resolved {
					if b.resolved {
						return -1
					}
					return 1
				}
				return cmp.Compare(a.evictedBy, b.evictedBy)
			})
			if ages.oldest() != oldest.rec {
				t.Fatalf("seed %d: the bound takes another record than the oldest", seed)
			}
		}
		slices.SortFunc(model, func(a, b *entry) int {
			return cmp.Or(a.rec.ExpiresAt.Compare(b.rec.ExpiresAt), cmp.Compare(a.added, b.added))
		})
		for _, e := range model {
			if !ages.next().Equal(e.rec.ExpiresAt) || ages.takeDue(e.rec.ExpiresAt.Add(-1)) != nil {
				t.Fatalf("seed %d: next at %v, want %v and nothing due before", seed, ages.next(), e.rec.ExpiresAt)
			}
			if ages.takeDue(e.rec.ExpiresAt) != e.rec {
				t.Fatalf("seed %d: the records come out in another order than they expire", seed)
			}
		}
		if ages.len() != 0 || ages.oldest() != nil || ages.takeDue(epoch.Add(time.Hour)) != nil {
			t.Fatalf("seed %d: %d records left", seed, ages.len())
		}
	}
}
