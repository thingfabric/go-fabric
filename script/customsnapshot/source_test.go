// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity"
)

// packageSource is the directory of the package the extract is made from.
const packageSource = "packages/custom-clusters/src"

// notExtracted are the clusters the package declares and the extract leaves
// out, each with where the module has its definition from instead.
var notExtracted = map[uint32]string{
	0xFFF1_FC05: "cluster/custom/unittesting, read from matter.js",
}

var (
	clusterDeclaration = regexp.MustCompile(`@cluster\((0x[0-9a-fA-F_]+)`)
	addedElement       = regexp.MustCompile(`\bid: (0x[0-9a-fA-F_]+)`)
)

// declared are the ids re finds in src, each with its line, from 1.
func declared(t *testing.T, re *regexp.Regexp, src string) map[uint32]int {
	t.Helper()
	ids := map[uint32]int{}
	for i, line := range strings.Split(src, "\n") {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			id, err := strconv.ParseUint(m[1], 0, 32)
			if err != nil {
				t.Fatal(err)
			}
			ids[uint32(id)] = i + 1
		}
	}
	return ids
}

// stated is where the snapshot says an id is declared, and whether a file
// declares it.
type stated struct {
	at   place
	used bool
}

// compareSource is what the snapshot and the files of the package disagree
// about: a declared cluster or added element the snapshot lacks, one it has
// and no file declares, and one whose lines are elsewhere.
func compareSource(t *testing.T, own snapshot, files map[string]string) []string {
	t.Helper()
	var diff []string
	report := func(format string, args ...any) { diff = append(diff, fmt.Sprintf(format, args...)) }
	clusters, elements := map[uint32]*stated{}, map[uint32]*stated{}
	for i := range own.Clusters {
		if c := &own.Clusters[i]; c.Source.Name == extracted {
			clusters[c.ID] = &stated{at: c.Source}
		}
	}
	for i := range own.Extensions {
		x := &own.Extensions[i]
		var added []struct{ ID uint32 }
		if err := json.Unmarshal(x.Attributes, &added); err != nil {
			t.Fatal(err)
		}
		for _, a := range added {
			elements[a.ID] = &stated{at: x.Source}
		}
	}
	for path, src := range files {
		found, have, what := declared(t, clusterDeclaration, src), clusters, "cluster"
		if strings.Contains(path, "/extensions/") {
			found, have, what = declared(t, addedElement, src), elements, "element"
		}
		for id, line := range found {
			if what == "cluster" && notExtracted[id] != "" {
				continue
			}
			s := have[id]
			if s == nil {
				report("%s:%d: the %s 0x%08X is not in the snapshot", path, line, what, id)
				continue
			}
			s.used = true
			var first, last int
			if _, err := fmt.Sscanf(s.at.Lines, "%d-%d", &first, &last); err != nil {
				t.Fatalf("lines %q: %v", s.at.Lines, err)
			}
			if s.at.Path != path || line < first || line > last {
				report("the %s 0x%08X is at %s:%d, the snapshot says %s:%s", what, id, path, line, s.at.Path, s.at.Lines)
			}
		}
	}
	for what, have := range map[string]map[uint32]*stated{"cluster": clusters, "element": elements} {
		for id, s := range have {
			if !s.used {
				report("%s declares no %s 0x%08X", s.at.Path, what, id)
			}
		}
	}
	return diff
}

// TestExtractCoversTheSource holds the snapshot to the files of
// packages/custom-clusters at the matterjs-server pin: every cluster and every
// added element they declare is there, at the lines it is stated to be at, and
// nothing else is. It reads the git objects of the clone at
// $MATTERJS_SERVER_DIR and skips without it; under
// GOFABRIC_MATTERJS_SERVER_REQUIRED (make custom-clusters-check, in make
// ci-net) that is a failure.
func TestExtractCoversTheSource(t *testing.T) {
	var own snapshot
	if err := json.Unmarshal(parity.CustomJSON(), &own); err != nil {
		t.Fatal(err)
	}
	commit := ""
	for _, s := range own.Sources {
		if s.Name == extracted {
			commit = s.Commit
		}
	}
	dir := os.Getenv("MATTERJS_SERVER_DIR")
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).Output() //nolint:gosec // reads of the pinned commit
		return string(out), err
	}
	missing := ""
	if dir == "" {
		missing = "MATTERJS_SERVER_DIR is not set"
	} else if _, err := git("cat-file", "-e", commit+"^{commit}"); err != nil {
		missing = fmt.Sprintf("%s does not hold the commit %q: %v", dir, commit, err)
	}
	if missing != "" {
		if os.Getenv("GOFABRIC_MATTERJS_SERVER_REQUIRED") != "" {
			t.Fatal(missing)
		}
		t.Skipf("not run, no matterjs-server checkout to read: %s; make custom-clusters-check runs it", missing)
	}
	list, err := git("ls-tree", "-r", "--name-only", commit, packageSource)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for path := range strings.Lines(list) {
		path = strings.TrimSpace(path)
		if !strings.HasSuffix(path, ".ts") {
			continue
		}
		if files[path], err = git("show", commit+":"+path); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) < 10 {
		t.Fatalf("read %d files of %s", len(files), packageSource)
	}
	for _, d := range compareSource(t, own, files) {
		t.Error(d)
	}
}

// TestCompareSource: each kind of disagreement is reported.
func TestCompareSource(t *testing.T) {
	t.Parallel()
	const a, x = packageSource + "/clusters/a.ts", packageSource + "/extensions/x.ts"
	own := snapshot{
		Clusters:   []entry{{ID: 0x1234_FC00, Source: place{Name: extracted, Path: a, Lines: "2-3"}}, {ID: 7, Source: place{Name: "matter.js"}}},
		Extensions: []extension{{ID: 0x201, Attributes: json.RawMessage(`[{"id":305396736}]`), Source: place{Name: extracted, Path: x, Lines: "1-2"}}},
	}
	element := fmt.Sprintf("{ id: 0x%08x }", 305396736)
	for want, files := range map[string]map[string]string{
		"":                       {a: "\n@cluster(0x1234fc00)\n", x: element},
		"the snapshot says":      {a: "@cluster(0x1234fc00)", x: element},
		"is not in the snapshot": {a: "\n@cluster(0x1234fc00)\n@cluster(0x1234fc01)", x: element},
		"declares no cluster":    {a: "", x: element},
		"declares no element":    {a: "\n@cluster(0x1234fc00)\n@cluster(0xfff1fc05)", x: ""},
	} {
		got := compareSource(t, own, files)
		if want == "" {
			if len(got) != 0 {
				t.Errorf("an agreeing tree: %v", got)
			}
			continue
		}
		if len(got) != 1 || !strings.Contains(got[0], want) {
			t.Errorf("%v, want one with %q", got, want)
		}
	}
}
