// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package main keeps the copyright line of the module's files: the
// module's own, followed by the projects the file has portions of
// (matter.js, connectedhomeip, matterjs-server).
//
// # Which line a file carries
//
// script/headercheck/fileheader decides it from the file's comments,
// never from its name:
//
//   - a file script/clustergen or script/devicegen generates is derived
//     from matter.js; the generator writes the line;
//   - a test file that names a test file of a source is derived from it;
//   - a file whose comments state a port of a source, or whose package
//     comment does, is derived from it. A denied statement does not count;
//   - carried.tsv lists the files with portions of a source that do not
//     say so, each with its source file.
//
// TestLicenseHeaderOnEveryGoFile holds every file to its line, offline.
//
// # Modes
//
// Without a flag (`make headers`) the program rewrites the line of every
// tracked file that has one, and the header examples in the documentation.
// It replaces the line in place, so no file's line numbers move. It leaves
// out the rows of carried.tsv another rule has made redundant, and skips
// generated files: their generators write the line. -n prints what would
// change.
//
// -overlap (`make header-check`) measures the comment text the files share
// with their sources instead and holds it to the list and to the ratchet
// overlap.json; -overlap -update (`make header-report`) lowers the ratchet
// (overlap.go, snapshot.go).
//
// Exit status: 0; 1 for a finding of -overlap or a failed run; 2 when a
// source's clone or commit is missing.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

func main() {
	var (
		root    = flag.String("root", ".", "module root")
		dry     = flag.Bool("n", false, "print what would change, change nothing")
		overlap = flag.Bool("overlap", false, "measure the comment text shared with the sources")
		update  = flag.Bool("update", false, "with -overlap: lower the committed snapshot to the measurement")
		matter  = flag.String("matterjs", "../matter.js", "matter.js clone holding the schema pin")
		chip    = flag.String("chip", "../connectedhomeip", "connectedhomeip clone holding the Makefile's CHIP_TEST_IMAGE_COMMIT")
		server  = flag.String("server", "../matterjs-server", "matterjs-server clone")
	)
	flag.Parse()
	var out bytes.Buffer
	var err error
	if *overlap {
		dirs := clones{fileheader.MatterJS: *matter, fileheader.CHIP: *chip, fileheader.MatterJSServer: *server}
		err = runOverlap(&out, *root, dirs, *update)
	} else {
		err = runHeaders(&out, *root, *dry)
	}
	_, _ = out.WriteTo(os.Stdout)
	switch {
	case errors.Is(err, errEnv):
		fmt.Fprintln(os.Stderr, "headercheck:", err)
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "headercheck:", err)
		os.Exit(1)
	}
}

// trackedFiles are the files git tracks below root.
func trackedFiles(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output() //nolint:gosec,noctx // G204: a fixed command on the caller's checkout
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var names []string
	for _, name := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if info, err := os.Lstat(filepath.Join(root, name)); err == nil && info.Mode().IsRegular() {
			names = append(names, name)
		}
	}
	return names, nil
}

// runHeaders rewrites the copyright lines of the tracked files below root.
func runHeaders(w *bytes.Buffer, root string, dry bool) error {
	tracked, err := trackedFiles(root)
	if err != nil {
		return err
	}
	sources, docs := map[string][]string{}, map[string][]string{}
	names := make([]string, 0, len(tracked))
	for _, name := range tracked {
		doc := fileheader.IsDoc(name)
		if !doc && !fileheader.IsSource(name) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // G304: a tracked file
		if err != nil {
			return err
		}
		lines := strings.Split(string(raw), "\n")
		if doc {
			docs[name] = lines
			continue
		}
		if _, _, _, ok := fileheader.Head(lines); ok {
			sources[name] = lines
			names = append(names, name)
		}
	}
	tree, err := fileheader.Read(root, names)
	if err != nil {
		return err
	}
	changed, generated := 0, 0
	perSource := map[string]int{}
	write := func(name string, lines []string) error {
		changed++
		if dry {
			fmt.Fprintln(w, name)
			return nil
		}
		return writeFile(filepath.Join(root, name), strings.Join(lines, "\n"))
	}
	for _, name := range names {
		v := tree.Verdict(name)
		if v.Generated {
			generated++
			continue
		}
		perSource[sourceNames(v.Sources())]++
		if setHead(sources[name], tree.Want(name)) {
			if err := write(name, sources[name]); err != nil {
				return err
			}
		}
	}
	for name, lines := range docs {
		if fileheader.SetExamples(lines) {
			if err := write(name, lines); err != nil {
				return err
			}
		}
	}
	redundant := tree.Redundant()
	for _, r := range redundant {
		fmt.Fprintf(w, "carried.tsv: %s (%s) is redundant\n", r.Path, r.Source)
	}
	if len(redundant) > 0 && !dry {
		name := filepath.Join(root, filepath.FromSlash(fileheader.CarriedFile))
		l, err := fileheader.ReadList(name)
		if err != nil {
			return err
		}
		if err := writeFile(name, l.Without(redundant)); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "%d files with a header, %d of them generated (left to their generators), %d rewritten, documentation included\n",
		len(names), generated, changed)
	for _, s := range sortedKeys(perSource) {
		fmt.Fprintf(w, "  %5d %s\n", perSource[s], s)
	}
	return nil
}

func sourceNames(s fileheader.Sources) string {
	list := s.List()
	if len(list) == 0 {
		return "no source"
	}
	names := make([]string, len(list))
	for i, src := range list {
		names[i] = src.String()
	}
	return strings.Join(names, " + ")
}

// setHead sets the copyright line of a source file and reports a change.
func setHead(lines []string, want string) bool {
	at, leader, line, ok := fileheader.Head(lines)
	if !ok || line == want {
		return false
	}
	lines[at] = leader + want
	return true
}

// writeFile replaces the content of an existing file, its mode kept.
func writeFile(name, content string) error {
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	return os.WriteFile(name, []byte(content), info.Mode().Perm()) //nolint:gosec // G306: the file's own mode
}
