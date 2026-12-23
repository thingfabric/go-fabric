// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// This file holds rule 3 across commits: a file keeps the notice of a source
// it had at the commit it is compared with ([atBase]), under another name and
// in a file split off too, until somebody read its code against the source and
// found no portion. The read is a row: "notice" in decided.tsv, "names a test"
// there for a test file, or a comparison of functions in compared.tsv that is
// no portion.

// heldNotices finds the files that lost a notice without such a row.
func heldNotices(root string, tree *fileheader.Tree) ([]string, error) {
	base, err := baseCommit(root)
	if err != nil {
		return nil, err
	}
	had, err := noticesAt(root, base)
	if err != nil {
		return nil, err
	}
	if len(had) == 0 {
		return nil, nil // the notices are introduced
	}
	moved, err := movedSince(root, base)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range moved {
		if !tree.Has(m.now) {
			continue
		}
		for _, s := range had[m.was].Without(tree.Verdict(m.now).Sources()).List() {
			if tree.NoticeEnded(m.now, s) {
				continue
			}
			from := ""
			if m.was != m.now {
				from = " as " + m.was
			}
			out = append(out, fmt.Sprintf("%s has lost the notice of %s, which it had at %.8s%s. Rule 3 of docs/reference/provenance.md: "+
				"give it back by a row of %s, or read the code against the source and give %s the row %s\tnotice\t%s\t<what was read, file:lines, and why it is no portion>",
				m.now, s, base, from, fileheader.KeptFile, fileheader.DecidedFile, m.now, s))
		}
	}
	return out, nil
}

// noticesAt are the sources the copyright lines of the files name at commit.
func noticesAt(root, commit string) (map[string]fileheader.Sources, error) {
	out, err := exec.Command("git", "-C", root, "grep", "-I", "-n", "-z", "-e", fileheader.Portions, commit, "--").Output() //nolint:gosec,noctx // G204: plumbing on the caller's checkout
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil // no line has one
	}
	if err != nil {
		return nil, fmt.Errorf("%w: the notices at %s: %w", errEnv, commit, err)
	}
	had := map[string]fileheader.Sources{}
	for _, l := range strings.Split(string(out), "\n") {
		cols := strings.SplitN(l, "\x00", 3) // commit:path, line, text
		if len(cols) != 3 {
			continue
		}
		at, err := strconv.Atoi(cols[1])
		if err != nil {
			return nil, err
		}
		if s, ok := fileheader.Stated(at, cols[2]); ok {
			had[strings.TrimPrefix(cols[0], commit+":")] = s
		}
	}
	return had, nil
}

// move is a file that changed, by its name then and now.
type move struct{ was, now string }

// movedSince are the files that differ from commit: changed, renamed, or with
// most of the text of another that changed too.
func movedSince(root, commit string) ([]move, error) {
	out, err := exec.Command("git", "-C", root, "diff", "--name-status", "-z", "-M", "-C", commit, "--").Output() //nolint:gosec,noctx // G204: plumbing on the caller's checkout
	if err != nil {
		return nil, fmt.Errorf("%w: the changes since %s: %w", errEnv, commit, err)
	}
	fields := strings.Split(string(bytes.TrimSuffix(out, []byte{0})), "\x00")
	var moved []move
	for i := 0; i+1 < len(fields); i += 2 {
		was, now := fields[i+1], fields[i+1]
		if s := fields[i]; strings.HasPrefix(s, "R") || strings.HasPrefix(s, "C") {
			i++
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("git diff gives %s one name", s)
			}
			now = fields[i+1]
		}
		moved = append(moved, move{was, now})
	}
	return moved, nil
}
