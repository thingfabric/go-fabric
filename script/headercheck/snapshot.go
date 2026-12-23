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
	"strconv"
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
	// CarriedShort are the runs in comments that are shorter than those:
	// seven to nine words. An exemption takes one out of the record.
	CarriedShort map[string][]recorded `json:"carriedShort"`
	// CarriedTexts are the runs in the string literals of production code,
	// recorded the same way; an exemption takes one out as well.
	CarriedTexts map[string][]recorded `json:"carriedTexts"`
}

// key is one measure of the record: its runs, by the shortest one counted.
type key struct {
	name string
	size int
	of   func(*snapshot) *map[string][]recorded
}

var measures = [...]key{
	{"comments", runWords, func(s *snapshot) *map[string][]recorded { return &s.CarriedRuns }},
	{"comments, seven to nine words long,", shortWords, func(s *snapshot) *map[string][]recorded { return &s.CarriedShort }},
	{"string literals", literalWords, func(s *snapshot) *map[string][]recorded { return &s.CarriedTexts }},
}

// recorded is one carried run as the record states it, without its text.
type recorded struct {
	Hash   string `json:"hash"`
	Words  int    `json:"words"`
	Source string `json:"source"`
	File   string `json:"file"`
	// Windows are the hashes of the consecutive words of the measure's
	// size, [windowDigits] each: they tell a run cut short from another one.
	Windows string `json:"windows"`
	// Reason is why a run was taken into the record after its introduction,
	// At and From are the lines of the comment blocks it stood in then, in
	// the file and in the source file: what a review of the record reads.
	Reason string `json:"reason,omitempty"`
	At     string `json:"at,omitempty"`
	From   string `json:"from,omitempty"`
}

// same reports whether two records state the same measurement.
func (r *recorded) same(o *recorded) bool {
	return r.Hash == o.Hash && r.Words == o.Words && r.Source == o.Source && r.File == o.File && r.Windows == o.Windows
}

// place adds where the run stands to its record, and prints it with its text.
func (r *recorded) place(w *bytes.Buffer, all []run, file string, trees []sourceTree) error {
	i := slices.IndexFunc(all, func(o run) bool { return o.file == file && o.hash() == r.Hash && o.from.file == r.File })
	if i < 0 {
		return fmt.Errorf("%s: no run %s", file, r.Hash)
	}
	r.At = lineRange(all[i].line, all[i].end)
	for t := range trees {
		if trees[t].source != all[i].from.source {
			continue
		}
		text, err := trees[t].blob(r.File)
		if err != nil {
			return err
		}
		blocks := fileheader.Literals(r.File, []byte(text))
		if all[i].size != literalWords {
			comments, err := fileheader.Comments(r.File, []byte(text))
			if err != nil {
				return err
			}
			blocks = fileheader.Runs(comments)
		}
		want := " " + strings.Join(all[i].words[:all[i].size], " ") + " "
		for _, b := range blocks {
			for _, words := range readings(b.Text) {
				if r.From == "" && strings.Contains(" "+strings.Join(words, " ")+" ", want) {
					r.From = lineRange(b.Line, b.End)
				}
			}
		}
	}
	fmt.Fprintf(w, "taken into the record: %s:%s has %d words of %s %s:%s\n    %s\n", file, r.At, r.Words, r.Source, r.File, r.From, strings.Join(all[i].words, " "))
	return nil
}

func lineRange(first, last int) string {
	if first == last {
		return strconv.Itoa(first)
	}
	return fmt.Sprintf("%d-%d", first, last)
}

const windowDigits = 8

func record(r *run) recorded {
	var b strings.Builder
	for i := 0; i+r.size <= len(r.words); i++ {
		b.WriteString(fileheader.HashWords(r.words[i : i+r.size])[:windowDigits])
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
		at := slices.IndexFunc(left, func(o recorded) bool { return o.same(&r) })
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
				r.Reason, r.At, r.From = o.Reason, o.At, o.From
			}
		}
		kept, changed = append(kept, r), true
	}
	return kept, fresh, changed || len(kept) != len(was)
}

// holdRecord compares the runs with the committed record, and the record
// with the one of the commit the branch leaves.
func holdRecord(w *bytes.Buffer, root string, found []run, trees []sourceTree, mode overlapMode) ([]string, error) {
	name := filepath.Join(root, filepath.FromSlash(snapshotFile))
	committed, err := readSnapshot(name)
	if err != nil {
		return nil, err
	}
	base, commit, err := baseSnapshot(root)
	if err != nil {
		return nil, err
	}
	if base == nil {
		fmt.Fprintf(w, "headercheck: %.8s has no record: this is its introduction\n", commit)
	}
	var findings []string
	next, changed := snapshot{}, false
	for _, m := range measures {
		var runs []run
		for i := range found {
			if found[i].size == m.size {
				runs = append(runs, found[i])
			}
		}
		now, was := recordAll(runs), *m.of(&committed)
		n, words := totals(now)
		wasRuns, wasWords := totals(was)
		fmt.Fprintf(w, "headercheck: %d carried runs in %s with %d words in %d files; the record holds %d with %d in %d\n",
			n, m.name, words, len(now), wasRuns, wasWords, len(was))
		// A measure the base does not have is introduced: it states no reasons.
		introduced := base == nil || *m.of(base) == nil
		held, wrong, moved, err := merge(was, now, mode, func(file string, r *recorded) error {
			if introduced {
				return nil
			}
			r.Reason = mode.accept
			return r.place(w, runs, file, trees)
		})
		if err != nil {
			return nil, err
		}
		*m.of(&next) = held
		findings, changed = append(findings, wrong...), changed || moved
	}
	if changed && mode.writes() {
		if err := next.write(name); err != nil {
			return nil, err
		}
		fmt.Fprintf(w, "headercheck: %s written; the ratchets:", snapshotFile)
		for _, m := range measures {
			runs, words := totals(*m.of(&next))
			fmt.Fprintf(w, " {%d, %d}", runs, words)
		}
		fmt.Fprintln(w)
		committed = next
	}
	return append(findings, checkBase(base, committed)...), nil
}

// merge compares every file and returns the record that follows. With
// accept a fresh run enters it as take leaves it.
func merge(committed, now map[string][]recorded, mode overlapMode, take func(file string, r *recorded) error) (next map[string][]recorded, findings []string, changed bool, err error) {
	next = map[string][]recorded{}
	files := sortedKeys(now)
	for _, f := range sortedKeys(committed) {
		if _, ok := now[f]; !ok {
			files = append(files, f)
		}
	}
	for _, f := range files {
		kept, fresh, moved := compare(committed[f], now[f])
		if mode.accept != "" {
			for i := range fresh {
				if err := take(f, &fresh[i]); err != nil {
					return nil, nil, false, err
				}
			}
			kept, moved, fresh = append(kept, fresh...), moved || len(fresh) > 0, nil
		}
		for _, r := range fresh {
			findings = append(findings, fmt.Sprintf("%s has %d words of %s %s (%s) the record does not hold: a file gets no new run and none gets longer",
				f, r.Words, r.Source, r.File, r.Hash))
		}
		if len(kept) > 0 {
			next[f] = kept
		}
		if moved && !mode.writes() {
			findings = append(findings, f+": the record holds text that is gone or stands elsewhere now: run `make header-report` and lower the two ratchets")
		}
		changed = changed || moved
	}
	return next, findings, changed, nil
}

// checkBase finds the runs of the record that the record of the base does
// not hold for the same file and that state no reason: an edit of the
// record by hand passes the measurement, but not this.
func checkBase(base *snapshot, committed snapshot) []string {
	if base == nil {
		return nil
	}
	var out []string
	for _, m := range measures {
		was, now := *m.of(base), *m.of(&committed)
		if was == nil {
			continue
		}
		for _, f := range sortedKeys(now) {
			_, fresh, _ := compare(was[f], now[f])
			for _, r := range fresh {
				if strings.TrimSpace(r.Reason) == "" || r.At == "" || r.From == "" {
					out = append(out, fmt.Sprintf("overlap.json: %s: the run %s in %s is not in the record this branch starts from and states no reason, or not where it stands: `make header-accept` writes both", f, r.Hash, m.name))
				}
			}
		}
	}
	return out
}

// baseSnapshot is the record of the base commit, nil when that has none.
func baseSnapshot(root string) (*snapshot, string, error) {
	raw, base, err := atBase(root, snapshotFile)
	if err != nil || raw == "" {
		return nil, base, err
	}
	s, err := parseSnapshot([]byte(raw))
	return &s, base, err
}

// gitOutput is the output of git in the checkout at root, without the blanks
// around it.
func gitOutput(root string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output() //nolint:gosec,noctx // G204: plumbing on the caller's checkout
	return strings.TrimSpace(string(out)), err
}

// baseCommit is the commit this one is compared with: where it leaves
// origin/main, or, on main itself and in a pull request's shallow merge
// checkout, its first parent.
func baseCommit(root string) (string, error) {
	head, err := gitOutput(root, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("%w: %s has no commit: %w", errEnv, root, err)
	}
	base, err := gitOutput(root, "merge-base", "HEAD", "origin/main")
	if err != nil || base == head {
		if base, err = gitOutput(root, "rev-parse", "--verify", "-q", "HEAD^1"); err != nil {
			return "", fmt.Errorf("%w: neither origin/main nor a parent commit to compare the record with (fetch-depth 2 has one): %w", errEnv, err)
		}
	}
	return base, nil
}

// atBase is the file called name at [baseCommit], "" when that has none.
func atBase(root, name string) (text, commit string, err error) {
	base, err := baseCommit(root)
	if err != nil {
		return "", "", err
	}
	listed, err := gitOutput(root, "ls-tree", "--name-only", base, "--", name)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", errEnv, err)
	}
	if listed == "" {
		return "", base, nil
	}
	if text, err = gitOutput(root, "cat-file", "blob", base+":"+name); err != nil {
		return "", "", fmt.Errorf("%w: %w", errEnv, err)
	}
	return text, base, nil
}
