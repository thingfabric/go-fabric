// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// snapshotFile is the committed record of the measurement.
// TestHeadercheckRunsOnRatchet holds its totals, `make header-check` holds it
// to the tree and to the record of the commit the branch leaves.
const snapshotFile = "script/headercheck/overlap.json"

// snapshot is the committed record, one key per measure.
type snapshot struct {
	// CarriedRuns are the carried runs by file; a file without any is not
	// in it.
	CarriedRuns map[string][]recorded `json:"carriedRuns"`
}

// recorded is one carried run as the record states it, without its text.
type recorded struct {
	Hash   string `json:"hash"`
	Words  int    `json:"words"`
	Source string `json:"source"`
	File   string `json:"file"`
	// Windows are the hashes of its [runWords] consecutive words,
	// [windowDigits] each: they tell a run cut short from another one.
	Windows string `json:"windows"`
	// Reason is why a run was taken into the record after its introduction.
	Reason string `json:"reason,omitempty"`
}

const windowDigits = 8

func record(r *run) recorded {
	var b strings.Builder
	for i := 0; i+runWords <= len(r.words); i++ {
		b.WriteString(fileheader.HashWords(r.words[i : i+runWords])[:windowDigits])
	}
	return recorded{Hash: r.hash(), Words: len(r.words), Source: r.from.source.String(), File: r.from.file, Windows: b.String()}
}

func recordAll(found []run) map[string][]recorded {
	out := map[string][]recorded{}
	for i := range found {
		out[found[i].file] = append(out[found[i].file], record(&found[i]))
	}
	return out
}

func readSnapshot(name string) (snapshot, error) {
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return snapshot{}, err
	}
	return parseSnapshot(raw)
}

func parseSnapshot(raw []byte) (snapshot, error) {
	var s snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", snapshotFile, err)
	}
	return s, nil
}

func (s snapshot) write(name string) error {
	raw, err := json.MarshalIndent(s, "", " ") // the keys sorted
	if err != nil {
		return err
	}
	return os.WriteFile(name, append(raw, '\n'), 0o644) //nolint:gosec // G306: a committed file
}

// totals are the runs and their words.
func totals(all map[string][]recorded) (runs, words int) {
	for _, list := range all {
		runs += len(list)
		for _, r := range list {
			words += r.Words
		}
	}
	return runs, words
}

// windowCounts counts the windows of the runs.
func windowCounts(list []recorded) map[string]int {
	out := map[string]int{}
	for _, r := range list {
		for w := range slices.Chunk([]byte(r.Windows), windowDigits) {
			out[string(w)]++
		}
	}
	return out
}

// compare holds the runs of one file, now, to the recorded ones, was. A run
// is the recorded one with its words, or a part of one: its windows are
// taken out of those the unmatched records leave. Any other is fresh.
// kept is the record of the runs that are not fresh; changed is set when it
// is not was.
func compare(was, now []recorded) (kept, fresh []recorded, changed bool) {
	left := slices.Clone(was)
	var rest []recorded
	for _, r := range now {
		at := slices.IndexFunc(left, func(o recorded) bool { return o.Hash == r.Hash && o.Source == r.Source && o.File == r.File })
		if at < 0 {
			rest = append(rest, r)
			continue
		}
		kept = append(kept, left[at])
		left = slices.Delete(left, at, at+1)
	}
	pool := windowCounts(left)
	for _, r := range rest {
		need := windowCounts([]recorded{r})
		part := true
		for w, n := range need {
			part = part && pool[w] >= n
		}
		if !part {
			fresh = append(fresh, r)
			continue
		}
		for w, n := range need {
			pool[w] -= n
		}
		for _, o := range left {
			if o.Reason != "" && strings.Contains(o.Windows, r.Windows) {
				r.Reason = o.Reason
			}
		}
		kept, changed = append(kept, r), true
	}
	return kept, fresh, changed || len(kept) != len(was)
}

// holdRecord compares the runs with the committed record, and the record
// with the one of the commit the branch leaves.
func holdRecord(w *bytes.Buffer, root string, found []run, mode overlapMode) ([]string, error) {
	name := filepath.Join(root, filepath.FromSlash(snapshotFile))
	committed, err := readSnapshot(name)
	if err != nil {
		return nil, err
	}
	base, commit, err := baseSnapshot(root)
	if err != nil {
		return nil, err
	}
	now := recordAll(found)
	runs, words := totals(now)
	wasRuns, wasWords := totals(committed.CarriedRuns)
	fmt.Fprintf(w, "headercheck: %d carried runs with %d words in %d files; the record holds %d with %d in %d\n",
		runs, words, len(now), wasRuns, wasWords, len(committed.CarriedRuns))
	if base == nil {
		fmt.Fprintf(w, "headercheck: %.8s has no record: this is its introduction\n", commit)
	}
	next, findings, changed := merge(committed, now, mode, base != nil)
	if changed && mode.writes() {
		if err := next.write(name); err != nil {
			return nil, err
		}
		runs, words := totals(next.CarriedRuns)
		fmt.Fprintf(w, "headercheck: %s written: headercheckRunsRatchet = %d, headercheckWordsRatchet = %d\n", snapshotFile, runs, words)
		committed = next
	}
	return append(findings, checkBase(base, committed)...), nil
}

// merge compares every file and returns the record that follows. With
// accept a fresh run enters it, with the reason once the record exists on
// the base.
func merge(committed snapshot, now map[string][]recorded, mode overlapMode, introduced bool) (next snapshot, findings []string, changed bool) {
	next.CarriedRuns = map[string][]recorded{}
	files := sortedKeys(now)
	for _, f := range sortedKeys(committed.CarriedRuns) {
		if _, ok := now[f]; !ok {
			files = append(files, f)
		}
	}
	for _, f := range files {
		kept, fresh, moved := compare(committed.CarriedRuns[f], now[f])
		if mode.accept != "" {
			for i := range fresh {
				if introduced {
					fresh[i].Reason = mode.accept
				}
			}
			kept, moved, fresh = append(kept, fresh...), moved || len(fresh) > 0, nil
		}
		for _, r := range fresh {
			findings = append(findings, fmt.Sprintf("%s has %d words of %s %s (%s) the record does not hold: a file gets no new run and none gets longer",
				f, r.Words, r.Source, r.File, r.Hash))
		}
		if len(kept) > 0 {
			next.CarriedRuns[f] = kept
		}
		if moved && !mode.writes() {
			findings = append(findings, f+": the record holds text that is gone or stands elsewhere now: run `make header-report` and lower the two ratchets")
		}
		changed = changed || moved
	}
	return next, findings, changed
}

// checkBase finds the runs of the record that the record of the base does
// not hold for the same file and that state no reason: an edit of the
// record by hand passes the measurement, but not this.
func checkBase(base *snapshot, committed snapshot) []string {
	if base == nil {
		return nil
	}
	var out []string
	for _, f := range sortedKeys(committed.CarriedRuns) {
		_, fresh, _ := compare(base.CarriedRuns[f], committed.CarriedRuns[f])
		for _, r := range fresh {
			if strings.TrimSpace(r.Reason) == "" {
				out = append(out, fmt.Sprintf("overlap.json: %s: the run %s is not in the record this branch starts from and states no reason", f, r.Hash))
			}
		}
	}
	return out
}

// baseSnapshot is the record of the commit this one is compared with: where
// it leaves origin/main, or, on main itself and in a pull request's shallow
// merge checkout, its first parent. It is nil when that commit has none.
func baseSnapshot(root string) (*snapshot, string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output() //nolint:gosec,noctx // G204: plumbing on the caller's checkout
		return strings.TrimSpace(string(out)), err
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s has no commit: %w", errEnv, root, err)
	}
	base, err := git("merge-base", "HEAD", "origin/main")
	if err != nil || base == head {
		if base, err = git("rev-parse", "--verify", "-q", "HEAD^1"); err != nil {
			return nil, "", fmt.Errorf("%w: neither origin/main nor a parent commit to compare the record with (fetch-depth 2 has one): %w", errEnv, err)
		}
	}
	listed, err := git("ls-tree", "--name-only", base, "--", snapshotFile)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", errEnv, err)
	}
	if listed == "" {
		return nil, base, nil
	}
	raw, err := git("cat-file", "blob", base+":"+snapshotFile)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", errEnv, err)
	}
	s, err := parseSnapshot([]byte(raw))
	return &s, base, err
}
