// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	ep0  = testdata + "/pics/ep0.txt"
	ep1  = testdata + "/pics/ep1.txt"
	cam0 = testdata + "/pics-camera-sim/ep0.txt"
	cam9 = testdata + "/pics-camera-sim/ep9.txt"
)

// fixtures is a golden file body with the slices of a state.
func fixtures(golden string, slicesOf map[string]string) state {
	return state{golden: []byte(golden), slices: slicesOf}
}

// TestMerge holds the merge to what an update run needs of it, one row per
// way a copy of the artefacts over the tree goes wrong.
func TestMerge(t *testing.T) {
	t.Parallel()
	const golden = `{"image":"i1","cases":{"A/1":{"steps":1},"B/1":{"steps":1}},"families":{"A":["1"],"B":["1"]},"hostSkipped":{"B/2":"manual"}}`
	base := fixtures(golden, map[string]string{ep0: "zero", ep1: "one", cam0: "cam zero", cam9: "cam nine"})
	with := func(golden string, edit func(m map[string]string)) state {
		s := fixtures(golden, maps.Clone(base.slices))
		if edit != nil {
			edit(s.slices)
		}
		return s
	}
	unchanged := with(golden, nil)

	for name, tc := range map[string]struct {
		ours      state
		groups    []group
		want      state
		conflicts []string
	}{
		"each group's own entries, whatever the order": {
			ours: unchanged,
			groups: []group{
				{"a", with(strings.Replace(golden, `"A/1":{"steps":1}`, `"A/1":{"steps":7}`, 1), func(m map[string]string) { m[ep1] = "one, new" })},
				{"b", with(strings.Replace(golden, `"B/1":{"steps":1}`, `"B/1":{"steps":8}`, 1), func(m map[string]string) { m[cam0] = "cam zero, new" })},
				{"c", unchanged},
			},
			want: with(`{"image":"i1","cases":{"A/1":{"steps":7},"B/1":{"steps":8}},"families":{"A":["1"],"B":["1"]},"hostSkipped":{"B/2":"manual"}}`,
				func(m map[string]string) { m[ep1], m[cam0] = "one, new", "cam zero, new" }),
		},
		"an entry every group measured alike": {
			ours: unchanged,
			groups: []group{
				{"a", with(strings.Replace(golden, `"i1"`, `"i2"`, 1), func(m map[string]string) { m[ep0] = "new" })},
				{"b", with(strings.Replace(golden, `"i1"`, `"i2"`, 1), func(m map[string]string) { m[ep0] = "new" })},
			},
			want: with(strings.Replace(golden, `"i1"`, `"i2"`, 1), func(m map[string]string) { m[ep0] = "new" }),
		},
		"a slice the run no longer has is deleted": {
			ours:   unchanged,
			groups: []group{{"cam", with(golden, func(m map[string]string) { delete(m, cam9) })}, {"b", unchanged}},
			want:   with(golden, func(m map[string]string) { delete(m, cam9) }),
		},
		"a case that failed loses its pass and is carried as failed": {
			ours: unchanged,
			groups: []group{
				{"a", with(`{"image":"i1","cases":{"B/1":{"steps":1}},"families":{"A":["1"],"B":["1"]},"hostSkipped":{"B/2":"manual"},"failed":{"A/1":{"steps":3}}}`, nil)},
				{"b", unchanged},
			},
			want: with(`{"image":"i1","cases":{"B/1":{"steps":1}},"families":{"A":["1"],"B":["1"]},"hostSkipped":{"B/2":"manual"},"failed":{"A/1":{"steps":3}}}`, nil),
		},
		"the last entry of a section leaves no empty section": {
			ours:   unchanged,
			groups: []group{{"b", with(`{"image":"i1","cases":{"A/1":{"steps":1},"B/1":{"steps":1},"B/2":{"steps":4}},"families":{"A":["1"],"B":["1"]}}`, nil)}},
			want:   with(`{"image":"i1","cases":{"A/1":{"steps":1},"B/1":{"steps":1},"B/2":{"steps":4}},"families":{"A":["1"],"B":["1"]}}`, nil),
		},
		"the branch's newer state stays": {
			ours: with(strings.Replace(golden, `"B/1":{"steps":1}`, `"B/1":{"steps":5},"C/1":{"steps":2}`, 1),
				func(m map[string]string) { m[ep0] = "newer"; m[testdata+"/pics/ep2.txt"] = "added"; delete(m, cam9) }),
			groups: []group{{"a", with(strings.Replace(golden, `"A/1":{"steps":1}`, `"A/1":{"steps":7}`, 1), nil)}},
			want: with(`{"image":"i1","cases":{"A/1":{"steps":7},"B/1":{"steps":5},"C/1":{"steps":2}},"families":{"A":["1"],"B":["1"]},"hostSkipped":{"B/2":"manual"}}`,
				func(m map[string]string) { m[ep0] = "newer"; m[testdata+"/pics/ep2.txt"] = "added"; delete(m, cam9) }),
		},
		"applied twice": {
			ours:   with(golden, func(m map[string]string) { m[ep0] = "new"; delete(m, cam9) }),
			groups: []group{{"a", with(golden, func(m map[string]string) { m[ep0] = "new"; delete(m, cam9) })}},
			want:   with(golden, func(m map[string]string) { m[ep0] = "new"; delete(m, cam9) }),
		},
		"two groups disagree": {
			ours: unchanged,
			groups: []group{
				{"a", with(strings.Replace(golden, `"A/1":{"steps":1}`, `"A/1":{"steps":7}`, 1), func(m map[string]string) { m[ep0] = "new" })},
				{"b", with(strings.Replace(golden, `"A/1":{"steps":1}`, `"A/1":{"steps":8}`, 1), func(m map[string]string) { delete(m, ep0) })},
			},
			conflicts: []string{"case A/1: the groups a, b measured it differently", "pics/ep0.txt: the groups a, b measured it differently"},
		},
		"the run and the branch disagree": {
			ours: with(strings.Replace(golden, `"A/1":{"steps":1},`, ``, 1), func(m map[string]string) { m[ep0] = "newer" }),
			groups: []group{
				{"a", with(strings.Replace(golden, `"A/1":{"steps":1}`, `"A/1":{"steps":7}`, 1), func(m map[string]string) { m[ep0] = "new" })},
			},
			conflicts: []string{"case A/1: changed on the branch since the run's commit, and by a", "pics/ep0.txt: changed on the branch since the run's commit, and by a"},
		},
		"a failure in the run against a newer pass on the branch": {
			ours: with(strings.Replace(golden, `"A/1":{"steps":1}`, `"A/1":{"steps":2}`, 1), nil),
			groups: []group{
				{"a", with(strings.Replace(golden, `"families"`, `"failed":{"A/1":{"steps":0}},"families"`, 1), nil)},
			},
			conflicts: []string{"case A/1: changed on the branch since the run's commit, and by a"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := merge(base, tc.ours, tc.groups)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.conflicts, tc.conflicts) {
				t.Fatalf("conflicts %q, want %q", got.conflicts, tc.conflicts)
			}
			if len(tc.conflicts) > 0 {
				if got.golden != nil || got.slices != nil {
					t.Error("a conflicting merge has a result")
				}
				return
			}
			if !maps.Equal(got.slices, tc.want.slices) {
				t.Errorf("slices %v, want %v", got.slices, tc.want.slices)
			}
			if g, w := compact(t, got.golden), compact(t, tc.want.golden); g != w {
				t.Errorf("golden\n%s, want\n%s", g, w)
			}
		})
	}
}

// compact is a golden file without its layout.
func compact(t *testing.T, data []byte) string {
	t.Helper()
	g, err := parseGolden(data)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderGolden(g.units(), g.order)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestGoldenLayout: the committed golden file is what renderGolden writes of
// its entries, so an applied run moves only the lines it measured.
func TestGoldenLayout(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(goldenPath)))
	if err != nil {
		t.Fatal(err)
	}
	if got := compact(t, data); got != string(data) {
		t.Error("rendering the committed golden file's entries does not give the file")
	}
}

// TestRun applies artefacts to a repository: the commit out of the artefact,
// the deletion on disk, and nothing written with a conflict; at 1.7 the same below
// its own directory, with 1.6's fixtures and artefacts beside it left alone.
func TestRun(t *testing.T) {
	t.Parallel()
	for _, v := range []matterVersion{"", "1.7"} {
		t.Run("version "+string(v), func(t *testing.T) { t.Parallel(); testRun(t, v) })
	}
}

func testRun(t *testing.T, v matterVersion) {
	t.Helper()
	const golden = "{\n  \"image\": \"i\",\n  \"cases\": {\n    \"A/1\": {\n      \"steps\": 1\n    }\n  }\n}\n"
	root := t.TempDir()
	write := func(dir, p, content string) {
		t.Helper()
		file := filepath.Join(dir, filepath.FromSlash(v.real(p)))
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...) //nolint:gosec // G204: git with the test's own arguments
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write(root, goldenPath, golden)
	write(root, ep0, "zero")
	write(root, cam9, "cam nine")
	const other = "1.6's"
	beside := []string{filepath.Join(root, filepath.FromSlash(goldenPath)), filepath.Join(root, filepath.FromSlash(ep0))}
	if v != "" {
		for _, file := range beside {
			if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(other), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "the run's commit")
	commit := git("rev-parse", "HEAD")
	write(root, ep1, "one, added after the run started")

	withGoCase := func(golden string) string {
		return strings.TrimSuffix(golden, "\n}\n") + ",\n  \"goCert\": {\n    \"DD/1.1\": {\n      \"steps\": 3\n    }\n  }\n}\n"
	}
	artefacts := func(ep0Text, names string) string {
		dir := t.TempDir()
		// A Go-case group: the golden file alone, at the artefact's top.
		write(dir, v.prefix()+"gocert-dd/"+filepath.Base(goldenPath), withGoCase(golden))
		g := filepath.Join(dir, v.prefix()+"app-camera")
		write(g, goldenPath, strings.Replace(golden, `"steps": 1`, `"steps": 2`, 1))
		write(g, ep0, ep0Text)
		write(g, "docs/certifiability.md", "rendered by the group")
		if names != "" {
			write(g, runPath, `{"commit":"`+names+`"}`)
		}
		// The logs of the run's other jobs lie beside the fixtures.
		write(dir, "chip-families-app-camera/families.log", "log")
		return dir
	}
	apply := func(dir, commit string) (string, error) {
		return run(t.Context(), root, dir, commit, v)
	}

	for name, tc := range map[string]struct{ dir, commit, want string }{
		"no commit named":    {artefacts("zero", ""), "", "do not name the run's commit"},
		"another commit":     {artefacts("zero", commit), strings.Repeat("0", 40), "apply one run at a time"},
		"an unknown commit":  {artefacts("zero", ""), strings.Repeat("0", 40), "not in this repository"},
		"no artefact":        {t.TempDir(), commit, "holds no " + v.prefix()},
		"no directory named": {"", commit, "DIR="},
	} {
		if _, err := apply(tc.dir, tc.commit); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.want)
		}
	}

	write(root, ep0, "zero, newer")
	if _, err := apply(artefacts("zero, measured", commit), ""); err == nil || !strings.Contains(err.Error(), "nothing written") {
		t.Fatalf("a conflict: %v", err)
	}
	if st := git("status", "--porcelain", "--", v.real(goldenPath), v.real(cam9)); st != "" {
		t.Errorf("a conflict wrote %s", st)
	}

	out, err := apply(artefacts("zero", commit), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "removed pics-camera-sim/ep9.txt (app-camera)") || !strings.Contains(out, "set case A/1 (app-camera)") || !strings.Contains(out, "DD/1.1") {
		t.Errorf("the report names neither change:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, v.real(testdata), "pics-camera-sim")); !os.IsNotExist(err) {
		t.Errorf("the emptied variant directory stays: %v", err)
	}
	for p, want := range map[string]string{
		goldenPath: withGoCase(strings.Replace(golden, `"steps": 1`, `"steps": 2`, 1)),
		ep0:        "zero, newer", ep1: "one, added after the run started",
	} {
		if got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(v.real(p)))); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", p, got, err, want)
		}
	}
	for _, file := range beside {
		if got, err := os.ReadFile(file); v != "" && (err != nil || string(got) != other) { //nolint:gosec // the test's own directory
			t.Errorf("%s holds %q (%v), want it left alone", file, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "docs")); !os.IsNotExist(err) {
		t.Error("the group's rendered page was applied")
	}
}

// TestReadGoCaseArtefact: the artefact of a Go-case group has the golden file
// and the run's commit at its top and no slices; it measured the slices as
// little as one that says nothing of them, so none is deleted. One with slices,
// or with an empty golden file, is refused.
func TestReadGoCaseArtefact(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	artefact := func(files map[string]string) string {
		dir := t.TempDir()
		for name, content := range files {
			file := filepath.Join(dir, artefactPrefix+"gocert-dd", filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	golden, runFile := filepath.Base(goldenPath), filepath.Base(runPath)
	named := `{"commit":"` + commit + `"}`

	groups, got, err := readArtefacts(artefact(map[string]string{golden: `{"goCert":{"DD/1.1":{"steps":3}}}`, runFile: named}), "", "")
	if err != nil || got != commit || len(groups) != 1 || groups[0].name != "gocert-dd" || groups[0].slices != nil {
		t.Fatalf("groups %+v at %q: %v", groups, got, err)
	}
	for name, files := range map[string]map[string]string{
		"with slices":          {golden: `{}`, runFile: named, "pics/ep0.txt": "zero"},
		"an empty golden file": {golden: "", runFile: named},
	} {
		if _, _, err := readArtefacts(artefact(files), "", ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestIncompleteArtefact: an artefact of a run that ended while it rewrote
// the slices is refused, not read as a deletion.
func TestIncompleteArtefact(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]state{
		"no golden file":    fixtures("", map[string]string{ep0: "zero"}),
		"no default slices": fixtures("{}", map[string]string{cam0: "cam"}),
	} {
		if s.complete() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
