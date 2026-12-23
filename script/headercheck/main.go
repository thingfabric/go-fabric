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
//   - a file one of the generators writes from an extract of matter.js's
//     model names matter.js; the generator writes the line;
//   - a test file that names a test file of a source names the source;
//   - a file whose comments state a port, or whose package comment does,
//     names the source stated. A denied statement does not count;
//   - a test file with a test that a register of script/testparity records as
//     the port of a source's test file names the source;
//   - carried.tsv lists the files with portions of a source that do not
//     say so, each with its source file;
//   - kept.tsv lists the files that keep the notice of a comment that no
//     longer states a port.
//
// What none of them decides fails: a sentence with a verb of taking over and a
// source the file does not name, and a production file annotated line by line,
// or declaration by declaration, with a source's lines. The port is then
// stated, or decided.tsv gets a row that says what was read. licences.tsv
// holds the licence of every project the comments name: a port of one whose
// licence is not accepted always fails.
//
// works.tsv lists every work the tree refers to, documents included, and how
// it is compared with the module's text and code.
//
// The notice is the one in the header of the source file named: notices.tsv
// records them, chip.tsv the connectedhomeip files of each file with
// portions of it.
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
// overlap.json, the texts of string literals the same way, the structure of
// the files to parallel.tsv (pairs.go, script/headercheck/structure), the lists
// they have in the order of a source to lists.tsv (lists.go), and notices.tsv to
// the headers of the sources. It measures itself as well: plants
// made from the sources give the rate at which each kind of takeover is found,
// and plants.tsv holds it (plants.go). -overlap -update (`make header-report`)
// lowers the ratchet and writes the notices; -accept (`make header-accept
// REASON=…`) takes a new run into the record with its reason and prints it with
// the lines it stands in on both sides (overlap.go, snapshot.go).
//
// -upstream REV measures against REV of every clone, the heads of the sources,
// and reports what the next lift of the pins would bring (the weekly job of
// matterjs-pin.yml).
//
// -compared (`make compared FROM=…`) takes the final rows of a table of reads
// into compared.tsv and brings the notices, the lines and the lists into step
// (compared.go).
//
// -ledger prints what is open: the state of every check of every tracked
// file, computed offline from the tree and the records (ledger.go).
//
// -structures (`make structure-list`) lists the files that declare the
// structure of a source file, with the reason and how much the source moves
// (structures.go).
//
// -spectext (`make spectext-check`, `make spectext-report`) compares the
// tracked text with that of the Matter specification, which is not in the
// repository (spectext.go). -sense (`make spectext-sense`) lists the clauses
// close to one of its sentences that nobody read (specsense.go).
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
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

func main() {
	var (
		root    = flag.String("root", ".", "module root")
		dry     = flag.Bool("n", false, "print what would change, change nothing")
		overlap = flag.Bool("overlap", false, "measure the comment text shared with the sources")
		ledger  = flag.Bool("ledger", false, "print the open cells of the ledger and the totals; with -n every cell")
		list    = flag.Bool("structures", false, "print the files that declare the structure of a source file, tab-separated")
		reason  = flag.String("reason", "", "with -structures: only the declarations whose reason contains this text")
		sample  = flag.Uint64("sample", 0, "print the files of the sample of this seed (above 0), for a read that judges them")
		spec    = flag.Bool("spectext", false, "compare the tracked text with the specification's, whose text files $"+specEnv+" names")
		sense   = flag.Bool("sense", false, "list the clauses close to a sentence of the specification that nobody read; needs $"+specEnv+" too")
		from    = flag.String("compared", "", "write compared.tsv from the final rows of this table of reads")
		at      = flag.String("upstream", "", "measure against this revision of every clone and report what the next lift brings; writes nothing")
		update  = flag.Bool("update", false, "with -overlap: write the notices and take what is gone out of the record; with -spectext: write the record; with -sense: the clauses listed are read")
		accept  = flag.String("accept", "", "with -overlap: also take new runs into the record, with this reason")
		matter  = flag.String("matterjs", "../matter.js", "matter.js clone holding the schema pin")
		chip    = flag.String("chip", "../connectedhomeip", "connectedhomeip clone holding the Makefile's CHIP_TEST_IMAGE_COMMIT")
		server  = flag.String("server", "../matterjs-server", "matterjs-server clone")
	)
	flag.Parse()
	var out bytes.Buffer
	var err error
	dirs := clones{fileheader.MatterJS: *matter, fileheader.CHIP: *chip, fileheader.MatterJSServer: *server}
	switch {
	case *from != "":
		err = importCompared(&out, *root, dirs, *from)
	case *at != "":
		err = runUpstream(&out, *root, dirs, *at)
	case *ledger:
		err = runLedger(&out, *root, *dry)
	case *list:
		err = runStructures(&out, *root, dirs, *reason)
	case *sample != 0:
		err = runSample(&out, *root, *sample)
	case *spec:
		err = runSpecText(&out, *root, os.Getenv(specEnv), *update)
	case *sense:
		err = runSense(&out, *root, os.Getenv(specEnv), *update)
	case *overlap:
		err = runOverlap(&out, *root, dirs, overlapMode{update: *update, accept: *accept})
	default:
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

// runHeaders rewrites the copyright lines of the tracked files below root.
func runHeaders(w *bytes.Buffer, root string, dry bool) error {
	tracked, err := fileheader.Tracked(root)
	if err != nil {
		return err
	}
	tree, err := fileheader.ReadTracked(root, tracked)
	if err != nil {
		return err
	}
	sources, docs := map[string][]string{}, map[string][]string{}
	names := make([]string, 0, len(tracked))
	for _, name := range tracked {
		page := strings.HasSuffix(name, ".md")
		if !tree.Has(name) || page && !fileheader.IsDoc(name) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // G304: a tracked file
		if err != nil {
			return err
		}
		lines := strings.Split(string(raw), "\n")
		if page {
			docs[name] = lines
		} else if _, _, _, ok := fileheader.Head(lines); ok {
			sources[name] = lines
			names = append(names, name)
		}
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
		want, err := tree.Want(name)
		if err != nil {
			fmt.Fprintf(w, "%s: %v\n", name, err)
			continue
		}
		if setHead(sources[name], want) {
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
	if raw, err := os.ReadFile(filepath.Join(root, fileheader.NoticesPage)); err != nil { //nolint:gosec // G304: a file of the checkout
		return err
	} else if page, stale, err := tree.SetTable(string(raw)); err != nil {
		return err
	} else if stale {
		if err := write(fileheader.NoticesPage, strings.Split(page, "\n")); err != nil {
			return err
		}
	}
	if err := dropRedundant(w, root, tree, dry); err != nil {
		return err
	}
	fmt.Fprintf(w, "%d files with a header, %d of them generated (left to their generators), %d rewritten, documentation included\n",
		len(names), generated, changed)
	for _, s := range sortedKeys(perSource) {
		fmt.Fprintf(w, "  %5d %s\n", perSource[s], s)
	}
	if dry {
		return nil
	}
	cov, wrong, err := fileheader.CheckHeaders(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s\n", cov)
	if len(wrong) > 0 {
		fmt.Fprintf(w, "%d left for TestLicenseHeaderOnEveryGoFile: a generated file's line is its generator's, a file without a line needs one\n", len(wrong))
	}
	return nil
}

// dropRedundant removes the rows of the committed list another rule covers.
func dropRedundant(w *bytes.Buffer, root string, tree *fileheader.Tree, dry bool) error {
	redundant := tree.Redundant()
	for _, r := range redundant {
		fmt.Fprintf(w, "carried.tsv: %s (%s) is redundant\n", r.Path, r.Source)
	}
	if len(redundant) == 0 || dry {
		return nil
	}
	name := filepath.Join(root, filepath.FromSlash(fileheader.CarriedFile))
	l, err := fileheader.ReadList(name)
	if err != nil {
		return err
	}
	return writeFile(name, l.Without(redundant))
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
