// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// errEnv marks a missing clone or commit: exit 2.
var errEnv = errors.New("environment")

// sourceTree is a source at the commit the module follows it at. roots are
// the parts read, those ci.yml's cite-check job checks out.
type sourceTree struct {
	source fileheader.Source
	dir    string
	commit string
	roots  []string
}

// sourceTrees are the three sources: matter.js at the schema pin,
// connectedhomeip at the harness commit, matterjs-server at the commit
// script/testparity's snapshot names.
func sourceTrees(root string, dirs clones) ([]sourceTree, error) {
	var schema struct {
		Matter struct {
			SourceCommit string `json:"sourceCommit"`
		} `json:"matter"`
	}
	if err := readJSON(filepath.Join(root, "parity", "schema.json"), &schema); err != nil {
		return nil, err
	}
	var server struct {
		Commit string `json:"commit"`
	}
	if err := readJSON(filepath.Join(root, filepath.FromSlash(fileheader.ServerTests)), &server); err != nil {
		return nil, err
	}
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile")) //nolint:gosec // G304: fixed path below the module root
	if err != nil {
		return nil, err
	}
	chip := harnessCommit.FindSubmatch(makefile)
	if chip == nil || schema.Matter.SourceCommit == "" || server.Commit == "" {
		return nil, errors.New("parity/schema.json, the Makefile or " + fileheader.ServerTests + " names no commit of its source")
	}
	return []sourceTree{
		{fileheader.MatterJS, dirs[fileheader.MatterJS], schema.Matter.SourceCommit, []string{"examples", "packages", "support"}},
		{fileheader.CHIP, dirs[fileheader.CHIP], string(chip[1]), []string{"examples", "src"}},
		{fileheader.MatterJSServer, dirs[fileheader.MatterJSServer], server.Commit, []string{"packages/custom-clusters", "packages/ws-client", "packages/ws-controller"}},
	}, nil
}

var harnessCommit = regexp.MustCompile(`(?m)^CHIP_TEST_IMAGE_COMMIT\s*\?=\s*([0-9a-f]{40})\s*$`)

func readJSON(name string, into any) error {
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// read calls f with every file of the tree whose comments have a known
// form and returns the number of the others. It reads through git plumbing
// only, so the clone may stand at any commit.
func (t *sourceTree) read(f func(name, text string)) (unread int, err error) {
	args := append([]string{"-C", t.dir, "ls-tree", "-r", "-z", t.commit, "--"}, t.roots...)
	out, err := exec.Command("git", args...).Output() //nolint:gosec,noctx // G204: plumbing on the clone the caller names
	if err != nil {
		return 0, fmt.Errorf("%w: no %s clone with %s at %s: %w", errEnv, t.source, t.commit, t.dir, err)
	}
	var names, shas []string
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		cols := strings.Fields(meta)
		switch {
		case !ok:
		case len(cols) == 3 && cols[1] == "blob" && cols[0] != "120000" && fileheader.IsReadable(name):
			names, shas = append(names, name), append(shas, cols[2])
		default:
			unread++
		}
	}
	if len(names) == 0 {
		return 0, fmt.Errorf("%w: %s has no source file below %v at %s", errEnv, t.dir, t.roots, t.commit)
	}
	cmd := exec.Command("git", "-C", t.dir, "cat-file", "--batch") //nolint:gosec,noctx // G204: plumbing on the clone the caller names
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	if err := readBlobs(bufio.NewReaderSize(pipe, 1<<20), names, f); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return 0, fmt.Errorf("%w: %s: %w", errEnv, t.dir, err)
	}
	return unread, cmd.Wait()
}

// resolve is the commit rev names in the clone.
func (t *sourceTree) resolve(rev string) (string, error) {
	out, err := exec.Command("git", "-C", t.dir, "rev-parse", "--verify", "-q", rev+"^{commit}").Output() //nolint:gosec,noctx // G204: plumbing on the clone the caller names
	if err != nil {
		return "", fmt.Errorf("%w: %s has no commit %s: %w", errEnv, t.dir, rev, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// blob is one file of the tree.
func (t *sourceTree) blob(name string) (string, error) {
	out, err := exec.Command("git", "-C", t.dir, "cat-file", "blob", t.commit+":"+name).Output() //nolint:gosec,noctx // G204: plumbing on the clone the caller names
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", errEnv, t.dir, err)
	}
	return string(out), nil
}

// readBlobs reads the output of git cat-file --batch for names.
func readBlobs(r *bufio.Reader, names []string, f func(name, text string)) error {
	for _, name := range names {
		head, err := r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var sha, kind string
		var size int
		if _, err := fmt.Sscanf(head, "%s %s %d", &sha, &kind, &size); err != nil {
			return fmt.Errorf("%s: git answers %q: %w", name, strings.TrimSpace(head), err)
		}
		body := make([]byte, size+1) // the blob and a newline
		if _, err := io.ReadFull(r, body); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		f(name, string(body[:size]))
	}
	return nil
}
