// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command fixtures takes the fixtures a CI run rewrote into the working
// tree (`make chiptool-fixtures-apply`).
//
// An update run of .github/workflows/chiptool.yml (update_fixtures) runs the
// certification families in groups, one runner each. Every group uploads an
// artefact chip-fixtures-<group> with the whole of testdata/chip-cases.golden.json
// and of testdata/pics*/: what the group rewrote, and beside it everything it
// did not touch, as it was at the run's commit. Copying the artefacts over the
// tree one after the other therefore takes back what an earlier group measured
// and what the branch gained since, and leaves the files a run deleted.
//
// So each entry is compared with the run's commit. A group measured an entry
// when its artefact differs from that commit there, a missing entry included.
// The entry is taken when the working tree still has the commit's version. It
// is a conflict when two groups measured it differently, or when the working
// tree has changed it since: the run then measured another state than the
// branch has. With a conflict nothing is written.
//
// An entry is one PICS slice, one family's case list, or one case with all the
// golden file says of it (passed, failed, not applicable, skipped by the
// host): a case that failed in the run loses its older pass with the same step.
// docs/certifiability.md is not merged; the make target renders it from the
// result.
//
// A group of the Go cases (job gocert) rewrites only the golden file. Its
// artefact has the files of testdata alone and so, as actions/upload-artifact
// starts one at the directory its files have in common, at the top: the golden
// file and fixture-run.json, and no slices, which that group did not measure.
//
// The run's commit is in the artefact (testdata/fixture-run.json, written by
// the workflow). An artefact without it needs -commit; nothing is assumed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The fixtures, relative to the module root and to an artefact's directory.
const (
	testdata   = "internal/chiptool/testdata"
	goldenPath = testdata + "/chip-cases.golden.json"
	runPath    = testdata + "/fixture-run.json"

	// artefactPrefix opens the name of a group's artefact at Matter 1.6.
	artefactPrefix = "chip-fixtures-"
)

// matterVersion is the Matter version whose fixtures are applied, "" for 1.6. Every
// other version has its fixtures below testdata/<version> and its artefacts
// under a name of their own (.github/workflows/chiptool-1.7.yml); everything
// but the edges to the disk and to git goes by the paths of 1.6.
type matterVersion string

func (v matterVersion) prefix() string {
	if v == "" {
		return artefactPrefix
	}
	return "chip-" + string(v) + "-fixtures-"
}

// real is the path of the version's file or directory p stands for.
func (v matterVersion) real(p string) string {
	if rest, ok := strings.CutPrefix(p, testdata); ok && v != "" {
		return testdata + "/" + string(v) + rest
	}
	return p
}

// fs is fsys with the version's fixtures at the paths of 1.6.
func (v matterVersion) fs(fsys fs.FS) fs.FS { return versionFS{fsys, v} }

type versionFS struct {
	fs.FS
	v matterVersion
}

func (f versionFS) Open(name string) (fs.File, error) { return f.FS.Open(f.v.real(name)) }

var (
	// slicePath is a PICS slice: testdata/pics/ep<N>.txt or
	// testdata/pics-<variant>/ep<N>.txt.
	slicePath = regexp.MustCompile(`^` + testdata + `/pics(-[a-z0-9-]+)?/ep\d+\.txt$`)
	fullHash  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func main() {
	dir := flag.String("dir", "", "the directory `gh run download <run> -D <dir>` filled")
	commit := flag.String("commit", "", "the run's commit, for artefacts without "+runPath)
	matter := flag.String("matter-version", "", "the Matter version of the artefacts and the fixtures (\"1.7\"); empty is 1.6")
	flag.Parse()
	v := matterVersion(*matter)
	if v == "1.6" {
		v = ""
	}
	report, err := run(context.Background(), ".", *dir, *commit, v)
	fmt.Print(report)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixtures:", err)
		os.Exit(1)
	}
}

// run applies the artefacts below dir to the module at root and returns what
// it did, for the reader.
func run(ctx context.Context, root, dir, commit string, v matterVersion) (string, error) {
	if dir == "" {
		return "", errors.New("no artefacts: name the directory of `gh run download <run> -D <dir>` (DIR=)")
	}
	groups, commit, err := readArtefacts(dir, commit, v)
	if err != nil {
		return "", err
	}
	base, err := readCommit(ctx, root, commit, v)
	if err != nil {
		return "", err
	}
	ours, err := readTree(v.fs(os.DirFS(root)))
	if err != nil {
		return "", fmt.Errorf("the working tree: %w", err)
	}
	for i := range groups {
		if groups[i].slices == nil {
			groups[i].slices = base.slices
		}
	}
	res, err := merge(base, ours, groups)
	if err != nil {
		return "", err
	}
	var report strings.Builder
	fmt.Fprintf(&report, "run commit %s, %d group(s)\n", commit, len(groups))
	for _, g := range groups {
		fmt.Fprintf(&report, "  %s: %d entries differ from the run's commit\n", g.name, res.measured[g.name])
	}
	if len(res.conflicts) > 0 {
		return report.String(), fmt.Errorf("%d conflict(s), nothing written; run the families concerned again on the branch's head:\n  %s",
			len(res.conflicts), strings.Join(res.conflicts, "\n  "))
	}
	for _, c := range res.changes {
		report.WriteString("  " + c + "\n")
	}
	fmt.Fprintf(&report, "%d entries applied, %d already in the tree\n", len(res.changes), res.present)
	return report.String(), writeTree(root, ours, res.state, v)
}

// readArtefacts reads every chip-fixtures-<group> directory below dir and
// the commit they were made at.
func readArtefacts(dir, commit string, v matterVersion) ([]group, string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", err
	}
	var groups []group
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), v.prefix())
		if !ok || !e.IsDir() {
			continue
		}
		fsys := v.fs(os.DirFS(filepath.Join(dir, e.Name())))
		s, fsys, err := readArtefact(fsys)
		if err != nil {
			return nil, "", fmt.Errorf("artefact %s: %w", e.Name(), err)
		}
		if commit, err = runCommit(fsys, commit); err != nil {
			return nil, "", fmt.Errorf("artefact %s: %w", e.Name(), err)
		}
		groups = append(groups, group{name: name, state: s})
	}
	if len(groups) == 0 {
		return nil, "", fmt.Errorf("%s holds no %s<group> directory; download the run whole (`gh run download <run> -D <dir>`, without -n)", dir, v.prefix())
	}
	if commit == "" {
		return nil, "", fmt.Errorf("the artefacts do not name the run's commit (%s): give it (COMMIT=, `gh run view <run> --json headSha`)", runPath)
	}
	if !fullHash.MatchString(commit) {
		return nil, "", fmt.Errorf("the run's commit %q is not a full commit hash", commit)
	}
	return groups, commit, nil
}

// readArtefact reads one group's artefact, and returns with its state the file
// system in which its files have the paths of the repository. A Go-case group's
// state has nil slices: it measured none.
func readArtefact(fsys fs.FS) (state, fs.FS, error) {
	golden, err := fs.ReadFile(fsys, path.Base(goldenPath))
	if errors.Is(err, fs.ErrNotExist) {
		s, err := readTree(fsys)
		return s, fsys, err
	}
	if err != nil {
		return state{}, nil, err
	}
	if len(golden) == 0 {
		return state{}, nil, fmt.Errorf("%s is empty", path.Base(goldenPath))
	}
	if dirs, err := fs.Glob(fsys, "pics*"); err != nil || len(dirs) > 0 {
		return state{}, nil, fmt.Errorf("a Go-case artefact with slices (%s): %w", strings.Join(dirs, ", "), errors.Join(errNoGoSlices, err))
	}
	return state{golden: golden}, testdataFS{fsys}, nil
}

// errNoGoSlices: the Go cases read the committed slices and write none.
var errNoGoSlices = errors.New("the Go cases measure no slice")

// testdataFS is an artefact whose top is testdata.
type testdataFS struct{ fs.FS }

func (t testdataFS) Open(name string) (fs.File, error) {
	rel, ok := strings.CutPrefix(name, testdata+"/")
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return t.FS.Open(rel)
}

// runCommit is the commit an artefact names; known is the one known so far,
// which it must equal.
func runCommit(fsys fs.FS, known string) (string, error) {
	data, err := fs.ReadFile(fsys, runPath)
	if errors.Is(err, fs.ErrNotExist) {
		return known, nil
	}
	if err != nil {
		return "", err
	}
	var r struct {
		Commit string `json:"commit"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return "", fmt.Errorf("%s: %w", runPath, err)
	}
	if r.Commit == "" {
		return "", fmt.Errorf("%s names no commit", runPath)
	}
	if known != "" && known != r.Commit {
		return "", fmt.Errorf("made at %s, not at %s: apply one run at a time", r.Commit, known)
	}
	return r.Commit, nil
}

// readTree reads the fixtures of a checkout or an artefact.
func readTree(fsys fs.FS) (state, error) {
	s := state{slices: map[string]string{}}
	golden, err := fs.ReadFile(fsys, goldenPath)
	if err != nil {
		return s, err
	}
	s.golden = golden
	dirs, err := fs.Glob(fsys, testdata+"/pics*")
	if err != nil {
		return s, err
	}
	for _, d := range dirs {
		files, err := fs.ReadDir(fsys, d)
		if err != nil {
			return s, err
		}
		for _, f := range files {
			p := path.Join(d, f.Name())
			if !slicePath.MatchString(p) || !f.Type().IsRegular() {
				return s, fmt.Errorf("%s is no PICS slice", p)
			}
			data, err := fs.ReadFile(fsys, p)
			if err != nil {
				return s, err
			}
			s.slices[p] = string(data)
		}
	}
	return s, s.complete()
}

// readCommit reads the fixtures of a commit out of root's repository.
func readCommit(ctx context.Context, root, commit string, v matterVersion) (state, error) {
	s := state{slices: map[string]string{}}
	git := func(args ...string) ([]byte, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).Output() //nolint:gosec // G204: git with a checked hash and paths git listed
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return out, err
	}
	if _, err := git("cat-file", "-e", commit+"^{commit}"); err != nil {
		return s, fmt.Errorf("the run's commit is not in this repository, fetch its branch: %w", err)
	}
	list, err := git("ls-tree", "-r", "--full-tree", "--name-only", commit, "--", v.real(testdata))
	if err != nil {
		return s, err
	}
	for p := range strings.Lines(string(list)) {
		file := strings.TrimSpace(p)
		p = testdata + strings.TrimPrefix(file, v.real(testdata))
		if p != goldenPath && !slicePath.MatchString(p) {
			continue
		}
		data, err := git("cat-file", "blob", commit+":"+file)
		if err != nil {
			return s, err
		}
		if p == goldenPath {
			s.golden = data
			continue
		}
		s.slices[p] = string(data)
	}
	if err := s.complete(); err != nil {
		return s, fmt.Errorf("commit %s: %w", commit, err)
	}
	return s, nil
}

// complete refuses a state without a golden file or without the default
// composition's slices: a run that ended while it rewrote them would
// otherwise read as one that deleted them.
func (s state) complete() error {
	if len(s.golden) == 0 {
		return errors.New("no " + goldenPath)
	}
	for p := range s.slices {
		if path.Dir(p) == testdata+"/pics" {
			return nil
		}
	}
	return errors.New("no slice below " + testdata + "/pics")
}

// writeTree writes what want changes of have below root.
func writeTree(root string, have, want state, v matterVersion) error {
	at := func(p string) string { return filepath.Join(root, filepath.FromSlash(v.real(p))) }
	for _, p := range sortedKeys(have.slices) {
		if _, ok := want.slices[p]; ok {
			continue
		}
		if err := os.Remove(at(p)); err != nil {
			return err
		}
		// A variant whose slices are all the default's has no directory.
		if rest, err := os.ReadDir(filepath.Dir(at(p))); err == nil && len(rest) == 0 {
			if err := os.Remove(filepath.Dir(at(p))); err != nil {
				return err
			}
		}
	}
	for _, p := range sortedKeys(want.slices) {
		if v, ok := have.slices[p]; ok && v == want.slices[p] {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(at(p)), 0o755); err != nil { //nolint:gosec // G301: a committed fixture directory
			return err
		}
		if err := os.WriteFile(at(p), []byte(want.slices[p]), 0o644); err != nil { //nolint:gosec // G306: a committed fixture
			return err
		}
	}
	if slices.Equal(have.golden, want.golden) {
		return nil
	}
	return os.WriteFile(at(goldenPath), want.golden, 0o644) //nolint:gosec // G306: a committed fixture
}
