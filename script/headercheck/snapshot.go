// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// snapshotFile is the committed measurement. TestHeadercheckRunsOnRatchet
// holds its total, `make header-check` holds it to the tree.
const snapshotFile = "script/headercheck/overlap.json"

// snapshot is the committed measurement, one key per measure.
type snapshot struct {
	// CarriedRuns is the number of carried runs by file; a file without
	// any is not in it.
	CarriedRuns map[string]int `json:"carriedRuns"`
}

func readSnapshot(name string) (snapshot, error) {
	var s snapshot
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", name, err)
	}
	return s, nil
}

func (s snapshot) write(name string) error {
	raw, err := json.MarshalIndent(s, "", "  ") // the keys sorted
	if err != nil {
		return err
	}
	return os.WriteFile(name, append(raw, '\n'), 0o644) //nolint:gosec // G306: a committed file
}

func total(counts map[string]int) int {
	n := 0
	for _, c := range counts {
		n += c
	}
	return n
}

// compare lists the files with more carried runs than the snapshot, which
// are failures, and those with fewer, for which it is stale.
func (s snapshot) compare(counts map[string]int) (rises, drops []string) {
	for _, name := range sortedKeys(counts) {
		if was, now := s.CarriedRuns[name], counts[name]; now > was {
			rises = append(rises, fmt.Sprintf("%s: %d carried runs, the snapshot has %d: a file gets no new one", name, now, was))
		}
	}
	for _, name := range sortedKeys(s.CarriedRuns) {
		if was, now := s.CarriedRuns[name], counts[name]; now < was {
			drops = append(drops, fmt.Sprintf("%s: %d carried runs, the snapshot has %d: run `make header-report` and lower headercheckRunsRatchet", name, now, was))
		}
	}
	return rises, drops
}

// lowered is the snapshot with every file at the lower of its two counts:
// no rise enters it by a run of the program. A rise that has to be taken
// (a file renamed, a source that itself adopted the words at a pin lift)
// is an edit of the snapshot and the ratchet, with its reason in the
// commit.
func (s snapshot) lowered(counts map[string]int) snapshot {
	out := snapshot{CarriedRuns: map[string]int{}}
	for name, was := range s.CarriedRuns {
		if n := min(was, counts[name]); n > 0 {
			out.CarriedRuns[name] = n
		}
	}
	return out
}
