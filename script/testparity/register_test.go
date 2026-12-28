// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// The tests in this file are the guard on the COMMITTED register, beside a
// few that run the tool's functions on inputs of their own. The guard: the
// snapshot is the pin's, every snapshot path has exactly one entry, every Go
// test an entry names exists, a ported or partial mapping was checked against
// the blob now pinned (an exclusion too), the page is what rendering produces, and the number of
// planned files sits exactly on its ratchet. None of them needs a matter.js
// clone; regenerating the snapshot (make testparity-snapshot) is a pin lift's
// job, and its diff is what tells the next mapping check where to look.
package main

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testparityPlannedRatchet is the number of matter.js test files the
// committed register lists as planned: neither ported, nor in part, nor
// excluded with a class.
//
// It is an exact ratchet, checked in both directions on purpose, like
// reachabilityUnreachedRatchet. Growth has to be justified in the commit that
// raises it — a pin lift that brings new upstream test files does, and says
// so; a DROP has to be locked in by lowering it, so a file ported once cannot
// slide back to planned under a ceiling that was never tightened.
const testparityPlannedRatchet = 2

// testparityPortedRatchet is the number of ported entries, and
// testparityMissingRatchet the number of matter.js it cases the partial
// entries name as missing, summed. With the planned ratchet alone a file
// could leave planned for partial with one Go test, a ported entry drop to
// partial and a missing list grow without a guard firing; these two close
// that. Both are exact, in both directions, as the planned one is: a port
// that removes a missing case or completes a file lowers the missing count
// or raises the ported count in the same commit; a pin lift that adds
// upstream cases, or a re-check that finds a case not covered after all,
// raises the missing count and says why.
const (
	testparityPortedRatchet  = 202
	testparityMissingRatchet = 745
)

// testparityLeftRatchet is the number of left it cases summed over the
// ported and partial entries: the cases that leave missing without a port,
// each with its class and reason. Exact in both directions like the
// others: a case moved from missing to left, or a left case ported after
// all, moves it in the same commit, so a missing list cannot shrink into
// left unseen.
const testparityLeftRatchet = 878

// The matterjs-server register's four ratchets, exact in both directions as
// the matter.js register's are (the comments above give the rules). The tests
// of the vendors' cluster definitions are go-fabric-server's with the
// definitions: five files, and five cases of the extension test (#896).
const (
	serverPlannedRatchet = 0
	serverPortedRatchet  = 29
	serverMissingRatchet = 1
	serverLeftRatchet    = 168
)

// moduleRoot is where the committed artefacts live, seen from this package.
const moduleRoot = "../.."

// mustLoad loads the matter.js register.
func mustLoad(t *testing.T) (*Snapshot, *Register) {
	t.Helper()
	return mustLoadSource(t, matterjsSource)
}

func mustLoadSource(t *testing.T, src *source) (*Snapshot, *Register) {
	t.Helper()
	snap, err := loadSnapshot(filepath.Join(moduleRoot, src.snapshotFile))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := loadRegister(filepath.Join(moduleRoot, src.registerFile))
	if err != nil {
		t.Fatal(err)
	}
	return snap, reg
}

func TestTestparitySnapshotIsThePin(t *testing.T) {
	for _, src := range sources {
		t.Run(src.name, func(t *testing.T) {
			snap, _ := mustLoadSource(t, src)
			commit, err := src.pin(moduleRoot)
			if err != nil {
				t.Fatal(err)
			}
			if snap.Commit != commit {
				t.Fatalf("snapshot is of %s %s, the pin is %s — regenerate the snapshot and re-check every changed file's mapping", src.name, snap.Commit, commit)
			}
			if strings.Join(snap.Roots, ",") != strings.Join(src.roots, ",") {
				t.Errorf("snapshot roots %v, want %v", snap.Roots, src.roots)
			}
			checkSnapshotFiles(t, snap, src.roots)
		})
	}
}

// checkSnapshotFiles holds every snapshot file to the roots: sorted, a blob
// id, a *Test.ts under a root (or a root itself, for a register of files),
// some lines.
func checkSnapshotFiles(t *testing.T, snap *Snapshot, roots []string) {
	t.Helper()
	for i, f := range snap.Files {
		if i > 0 && snap.Files[i-1].Path >= f.Path {
			t.Errorf("snapshot not sorted or duplicate at %s", f.Path)
		}
		if !shaPattern.MatchString(f.SHA) {
			t.Errorf("%s: sha %q", f.Path, f.SHA)
		}
		underRoot := slices.ContainsFunc(roots, func(r string) bool { return f.Path == r || strings.HasPrefix(f.Path, r+"/") })
		if !strings.HasSuffix(f.Path, "Test.ts") || !underRoot {
			t.Errorf("%s: not a *Test.ts under the snapshot roots", f.Path)
		}
		if f.Lines <= 0 {
			t.Errorf("%s: %d lines", f.Path, f.Lines)
		}
	}
}

func TestTestparityRegisterCoversSnapshot(t *testing.T) {
	for _, src := range sources {
		t.Run(src.name, func(t *testing.T) {
			snap, reg := mustLoadSource(t, src)
			if err := reg.check(snap); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTestparityGoReferencesResolve(t *testing.T) {
	funcs := map[string]map[string]string{} // package dir -> Test function names -> exclusion
	for _, src := range sources {
		_, reg := mustLoadSource(t, src)
		for _, e := range reg.Entries {
			for _, ref := range e.Go {
				dir, name, _ := strings.Cut(ref, ":")
				if _, ok := funcs[dir]; !ok {
					funcs[dir] = testFuncs(t, filepath.Join(moduleRoot, filepath.FromSlash(dir)))
				}
				excluded, ok := funcs[dir][name]
				switch {
				case !ok:
					t.Errorf("%s: %s — no func %s in %s/*_test.go", e.Path, ref, name, dir)
				case excluded != "":
					t.Errorf("%s: %s — %s is in %s, which go test on linux/amd64 without build tags does not build", e.Path, ref, name, excluded)
				}
			}
		}
	}
}

// testFuncs parses a package directory's _test.go files and returns its
// top-level Test functions, each with "" when `go test` on CI builds its
// file (linux/amd64, no build tags), else the file and the constraint that
// leaves it out — a ported entry that names a test `make test` never runs
// is no port.
func testFuncs(t *testing.T, dir string) map[string]string {
	t.Helper()
	names := map[string]string{}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Errorf("%s: %v", dir, err)
		return names
	}
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.BuildTags = "linux", "amd64", nil
	fset := token.NewFileSet()
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, ent.Name()), nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			t.Errorf("%s: %v", ent.Name(), err)
			continue
		}
		excluded := ""
		if ok, err := ctx.MatchFile(dir, ent.Name()); err != nil {
			t.Errorf("%s: %v", ent.Name(), err)
		} else if !ok {
			excluded = ent.Name() + " (" + constraint(f) + ")"
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				names[fn.Name.Name] = excluded
			}
		}
	}
	return names
}

// constraint is a file's //go:build line, or its name's GOOS/GOARCH suffix
// when it has none.
func constraint(f *ast.File) string {
	for _, cg := range f.Comments {
		if cg.Pos() > f.Package {
			break
		}
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:build ") {
				return c.Text
			}
		}
	}
	return "its file name's GOOS/GOARCH suffix"
}

func TestTestparityPageIsCurrent(t *testing.T) {
	for _, src := range sources {
		t.Run(src.name, func(t *testing.T) {
			snap, reg := mustLoadSource(t, src)
			if err := reg.check(snap); err != nil {
				t.Skip("register does not match the snapshot; TestTestparityRegisterCoversSnapshot reports it")
			}
			want := renderPage(src, snap, reg)
			got, err := os.ReadFile(filepath.Join(moduleRoot, src.pageFile))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s is stale: run make testparity and commit the result", src.pageFile)
			}
		})
	}
}

func TestTestparityServerRatchets(t *testing.T) {
	_, reg := mustLoadSource(t, serverSource)
	missing, left := 0, 0
	for _, e := range reg.Entries {
		missing += len(e.Missing)
		left += len(e.Left)
	}
	counts := reg.count()
	for _, r := range []struct {
		name         string
		got, ratchet int
	}{
		{"planned files", counts[StatusPlanned], serverPlannedRatchet},
		{"ported files", counts[StatusPorted], serverPortedRatchet},
		{"missing it cases", missing, serverMissingRatchet},
		{"left it cases", left, serverLeftRatchet},
	} {
		if r.got != r.ratchet {
			t.Errorf("matterjs-server register: %d %s, ratchet %d — justify the move and set the ratchet in the same commit", r.got, r.name, r.ratchet)
		}
	}
	if len(reg.Skips) > 0 {
		t.Errorf("matterjs-server register lists %d skips; the module's FixMe skips belong to %s", len(reg.Skips), registerFile)
	}
}

func TestTestparityPlannedRatchet(t *testing.T) {
	_, reg := mustLoad(t)
	got := reg.count()[StatusPlanned]
	switch {
	case got > testparityPlannedRatchet:
		t.Fatalf("%d planned files, ratchet %d: a file went back to planned, or new upstream test files arrived — justify it and raise testparityPlannedRatchet in the same commit", got, testparityPlannedRatchet)
	case got < testparityPlannedRatchet:
		t.Fatalf("%d planned files, ratchet %d: lock the gain in by lowering testparityPlannedRatchet to %d", got, testparityPlannedRatchet, got)
	}
}

func TestTestparityPortedRatchet(t *testing.T) {
	_, reg := mustLoad(t)
	got := reg.count()[StatusPorted]
	switch {
	case got < testparityPortedRatchet:
		t.Fatalf("%d ported files, ratchet %d: a ported file went back to partial, planned or excluded — justify it and lower testparityPortedRatchet in the same commit", got, testparityPortedRatchet)
	case got > testparityPortedRatchet:
		t.Fatalf("%d ported files, ratchet %d: lock the gain in by raising testparityPortedRatchet to %d", got, testparityPortedRatchet, got)
	}
}

func TestTestparityMissingRatchet(t *testing.T) {
	_, reg := mustLoad(t)
	got := 0
	for _, e := range reg.Entries {
		got += len(e.Missing)
	}
	switch {
	case got > testparityMissingRatchet:
		t.Fatalf("%d missing it cases, ratchet %d: a missing list grew — justify it (a pin lift, a case found uncovered) and raise testparityMissingRatchet in the same commit", got, testparityMissingRatchet)
	case got < testparityMissingRatchet:
		t.Fatalf("%d missing it cases, ratchet %d: lock the gain in by lowering testparityMissingRatchet to %d", got, testparityMissingRatchet, got)
	}
}

func TestTestparityLeftRatchet(t *testing.T) {
	_, reg := mustLoad(t)
	got := 0
	for _, e := range reg.Entries {
		got += len(e.Left)
	}
	switch {
	case got > testparityLeftRatchet:
		t.Fatalf("%d left it cases, ratchet %d: cases left without a port — name each one's class and reason in the commit and raise testparityLeftRatchet to %d", got, testparityLeftRatchet, got)
	case got < testparityLeftRatchet:
		t.Fatalf("%d left it cases, ratchet %d: a left case was ported or removed — lower testparityLeftRatchet to %d", got, testparityLeftRatchet, got)
	}
}

func TestTestparityEntryValidation(t *testing.T) {
	sha := strings.Repeat("a", 40)
	ok := []Entry{
		{Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusPartial, Go: []string{"secure/channel:TestY"}, Missing: []string{"m"}, Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusPlanned, Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusPlanned, Until: "M5 phase 23", Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusExcluded, Class: ClassControllerStage, Until: "M4", Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusExcluded, Class: ClassDeviceBLEThread, Until: "M7", Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusExcluded, Class: ClassJSRuntimeOnly, Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusPartial, Go: []string{"im:TestX"}, Missing: []string{"m"}, Left: []Left{{It: "l", Class: ClassSkip, Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
		{Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Left: []Left{{It: "l", Class: ClassByDesign, Reason: "BD-X"}, {It: "k", Class: ClassDeviceBLEThread, Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
	}
	for i, e := range ok {
		if err := e.validate(); err != nil {
			t.Errorf("ok[%d]: %v", i, err)
		}
	}
	bad := map[string]Entry{
		"unknown status":        {Path: "p", Status: "done", Reason: "r", SnapshotSHA: sha},
		"unknown class":         {Path: "p", Status: StatusExcluded, Class: "later", Reason: "r", SnapshotSHA: sha},
		"go on excluded":        {Path: "p", Status: StatusExcluded, Class: ClassJointFabric, Go: []string{"im:TestX"}, Reason: "r", SnapshotSHA: sha},
		"no reason":             {Path: "p", Status: StatusPlanned, SnapshotSHA: sha},
		"no sha":                {Path: "p", Status: StatusPlanned, Reason: "r"},
		"no path":               {Status: StatusPlanned, Reason: "r", SnapshotSHA: sha},
		"ported without go":     {Path: "p", Status: StatusPorted, Reason: "r", SnapshotSHA: sha},
		"ported with missing":   {Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Missing: []string{"m"}, Reason: "r", SnapshotSHA: sha},
		"partial without miss":  {Path: "p", Status: StatusPartial, Go: []string{"im:TestX"}, Reason: "r", SnapshotSHA: sha},
		"malformed go ref":      {Path: "p", Status: StatusPorted, Go: []string{"im.TestX"}, Reason: "r", SnapshotSHA: sha},
		"class on ported":       {Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Class: ClassJSRuntimeOnly, Reason: "r", SnapshotSHA: sha},
		"planned with go":       {Path: "p", Status: StatusPlanned, Go: []string{"im:TestX"}, Reason: "r", SnapshotSHA: sha},
		"stage without until":   {Path: "p", Status: StatusExcluded, Class: ClassControllerStage, Reason: "r", SnapshotSHA: sha},
		"until on js-runtime":   {Path: "p", Status: StatusExcluded, Class: ClassJSRuntimeOnly, Until: "M9", Reason: "r", SnapshotSHA: sha},
		"malformed until":       {Path: "p", Status: StatusPlanned, Until: "later", Reason: "r", SnapshotSHA: sha},
		"until past M19":        {Path: "p", Status: StatusExcluded, Class: ClassControllerStage, Until: "M20", Reason: "r", SnapshotSHA: sha},
		"missing on excluded":   {Path: "p", Status: StatusExcluded, Class: ClassJointFabric, Missing: []string{"m"}, Reason: "r", SnapshotSHA: sha},
		"blank reason (spaces)": {Path: "p", Status: StatusPlanned, Reason: "  ", SnapshotSHA: sha},
		"left also missing":     {Path: "p", Status: StatusPartial, Go: []string{"im:TestX"}, Missing: []string{"m"}, Left: []Left{{It: "m", Class: ClassSkip, Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
		"left without class":    {Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Left: []Left{{It: "l", Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
		"left unknown class":    {Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Left: []Left{{It: "l", Class: "later", Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
		"left without reason":   {Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Left: []Left{{It: "l", Class: ClassSkip, Reason: " "}}, Reason: "r", SnapshotSHA: sha},
		"left without it":       {Path: "p", Status: StatusPorted, Go: []string{"im:TestX"}, Left: []Left{{Class: ClassSkip, Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
		"left on planned":       {Path: "p", Status: StatusPlanned, Left: []Left{{It: "l", Class: ClassSkip, Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
		"left on excluded":      {Path: "p", Status: StatusExcluded, Class: ClassJointFabric, Left: []Left{{It: "l", Class: ClassSkip, Reason: "r"}}, Reason: "r", SnapshotSHA: sha},
	}
	for name, e := range bad {
		if err := e.validate(); err == nil {
			t.Errorf("%s: validate accepted %+v", name, e)
		}
	}
	unsorted := Register{Entries: []Entry{ok[2], ok[2]}}
	if err := unsorted.validate(); err == nil {
		t.Error("validate accepted a duplicate path")
	}
}

func TestTestparityCheckReportsDrift(t *testing.T) {
	sha, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	snap := &Snapshot{Files: []SnapshotFile{{Path: "a", SHA: sha}, {Path: "b", SHA: sha}, {Path: "d", SHA: sha}, {Path: "e", SHA: sha}}}
	reg := &Register{Entries: []Entry{
		{Path: "a", Status: StatusPorted, Go: []string{"im:TestX"}, Reason: "r", SnapshotSHA: other},
		{Path: "b", Status: StatusExcluded, Class: ClassJSRuntimeOnly, Reason: "r", SnapshotSHA: other},
		{Path: "c", Status: StatusPlanned, Reason: "r", SnapshotSHA: sha},
		{Path: "d", Status: StatusPlanned, Reason: "r", SnapshotSHA: other},
	}}
	err := reg.check(snap)
	if err == nil {
		t.Fatal("check accepted a register that does not match the snapshot")
	}
	for _, want := range []string{"a: ported against blob", "re-check the mapping", "b: excluded against blob", "re-check the exclusion", "c: in the register but not in the snapshot", "e: in the snapshot but not in the register"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("check error lacks %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "d: ") {
		t.Errorf("check reported a planned entry's changed blob:\n%v", err)
	}

	// A left row that names a describe is held to the snapshot's describe
	// names; an it-level row is free text.
	snap = &Snapshot{Files: []SnapshotFile{{Path: "a", SHA: sha, Describes: []string{"Top"}}}}
	reg = &Register{Entries: []Entry{{Path: "a", Status: StatusPorted, Go: []string{"im:TestX"}, Left: []Left{
		{It: "free text", Class: ClassSkip, Reason: "r"},
		{It: "Top > it", Class: ClassSkip, Reason: "r"},
		{It: "Gone > it", Class: ClassSkip, Reason: "r"},
	}, Reason: "r", SnapshotSHA: sha}}}
	err = reg.check(snap)
	if err == nil || !strings.Contains(err.Error(), `names describe "Gone"`) {
		t.Errorf("check on left names = %v, want the unknown describe reported", err)
	}
	if err != nil && strings.Count(err.Error(), "names describe") != 1 {
		t.Errorf("check reported %d left names, want 1:\n%v", strings.Count(err.Error(), "names describe"), err)
	}
}

func TestTestparitySnapshotParsing(t *testing.T) {
	ls := "100644 blob " + strings.Repeat("1", 40) + "\tpackages/node/test/b/ZTest.ts\n" +
		"100644 blob " + strings.Repeat("2", 40) + "\tpackages/node/test/b/helper.ts\n" +
		"040000 tree " + strings.Repeat("3", 40) + "\tpackages/node/test/b\n" +
		"100644 blob " + strings.Repeat("4", 40) + "\tpackages/node/test/a/ATest.ts\n"
	files, others, err := parseLsTree([]byte(ls))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "packages/node/test/a/ATest.ts" || files[1].Path != "packages/node/test/b/ZTest.ts" {
		t.Fatalf("parseLsTree = %+v", files)
	}
	// The other .ts blob is handed to noUnnamedTests.
	if len(others) != 1 || others[0].Path != "packages/node/test/b/helper.ts" {
		t.Fatalf("parseLsTree others = %+v", others)
	}
	if _, _, err := parseLsTree([]byte("garbage\n")); err == nil {
		t.Error("parseLsTree accepted a malformed line")
	}

	src := "import x from \"y\";\n" +
		"describe(\"Top one\", () => {\n" +
		"    describe(\"nested\", () => {\n" +
		"        it(\"does\", () => {});\n" +
		"    });\n" +
		"});\n" +
		"describe('single \\'quoted\\'', () => {});\n" +
		"describe.skip(`template`, () => {});\n" +
		"describe(Foo.name, () => {});\n" +
		"describe(\n    \"next line\", () => {});"
	got := topLevelDescribes([]byte(src))
	want := []string{"Top one", `single \'quoted\'`, "template", "Foo.name", "next line"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("topLevelDescribes = %q, want %q", got, want)
	}
	for in, n := range map[string]int{"": 0, "a": 1, "a\n": 1, "a\nb": 2, "a\nb\n": 2} {
		if got := countLines([]byte(in)); got != n {
			t.Errorf("countLines(%q) = %d, want %d", in, got, n)
		}
	}
}

// TestTestparityFixMeSkipsRegistered holds register.json's skips to the
// tree: every Go test whose body calls t.Skip with a "FixMe" message is
// listed, and every listed one still is such a test. A skip that names a
// gap is read later as a fact; the register is where it is reviewed.
func TestTestparityFixMeSkipsRegistered(t *testing.T) {
	_, reg := mustLoad(t)
	listed := map[string]bool{}
	for _, s := range reg.Skips {
		listed[s.Test] = true
	}
	found := fixMeSkips(t, moduleRoot)
	for ref := range found {
		if !listed[ref] {
			t.Errorf("%s skips with a FixMe message but is not in %s skips: port it, delete it, or register it", ref, registerFile)
		}
	}
	for ref := range listed {
		if !found[ref] {
			t.Errorf("%s is in %s skips but is no FixMe-skipped test: remove the row", ref, registerFile)
		}
	}
}

// fixMeSkips walks the module's _test.go files and returns
// "<package dir>:<TestFunc>" for every top-level function that calls
// t.Skip (or Skipf) with a string literal starting "FixMe".
func fixMeSkips(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (n == "testdata" || n == "node_modules" || n == "bin" || strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Skip" && sel.Sel.Name != "Skipf") {
					return true
				}
				arg := call.Args[0]
				for {
					bin, ok := arg.(*ast.BinaryExpr)
					if !ok {
						break
					}
					arg = bin.X
				}
				if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.HasPrefix(strings.Trim(lit.Value, "\"`"), "FixMe") {
					out[filepath.ToSlash(rel)+":"+fn.Name.Name] = true
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTestFuncsNameTheConstraint: a Test function in a file go test does not
// build on CI — a //go:build ignore file, a _darwin file — is reported with
// its constraint, so a register reference into it fails.
func TestTestFuncsNameTheConstraint(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"a_test.go":        "package p\n\nimport \"testing\"\n\nfunc TestBuilt(t *testing.T) {}\n",
		"b_test.go":        "//go:build ignore\n\npackage p\n\nimport \"testing\"\n\nfunc TestIgnored(t *testing.T) {}\n",
		"c_darwin_test.go": "package p\n\nimport \"testing\"\n\nfunc TestDarwin(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := testFuncs(t, dir)
	if got["TestBuilt"] != "" {
		t.Errorf("TestBuilt excluded: %q", got["TestBuilt"])
	}
	if !strings.Contains(got["TestIgnored"], "//go:build ignore") {
		t.Errorf("TestIgnored: %q, want the ignore constraint", got["TestIgnored"])
	}
	if !strings.Contains(got["TestDarwin"], "c_darwin_test.go") {
		t.Errorf("TestDarwin: %q, want its file", got["TestDarwin"])
	}
}

// TestNoUnnamedTestsReadsTheBlobs: a .ts file under the roots whose name
// does not end in Test.ts fails the snapshot when it holds a top-level
// describe, and passes when it holds only a helper.
func TestNoUnnamedTestsReadsTheBlobs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("helper.ts", "export function suite() {\n    describe(\"x\", () => {});\n}\n")
	write("spec.test.ts", "describe(\"y\", () => {});\n")
	var ls []byte
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "a"}, {"ls-tree", "-r", "HEAD"}} {
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		ls = out
	}
	_, others, err := parseLsTree(ls)
	if err != nil {
		t.Fatal(err)
	}
	err = noUnnamedTests(dir, others)
	if err == nil || !strings.Contains(err.Error(), "spec.test.ts") || strings.Contains(err.Error(), "helper.ts") {
		t.Errorf("noUnnamedTests = %v, want spec.test.ts alone", err)
	}
}
