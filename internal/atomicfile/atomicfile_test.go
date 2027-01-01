// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLeftoversOfAKilledWriterGo: the next writer of a path removes what an
// earlier process left of its own writes to it, and nothing else.
func TestLeftoversOfAKilledWriterGo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image")
	keep := []string{"image.1", "image.part-", "image.part-1a", "image2.part-1", "other"}
	for _, name := range append([]string{"image.part-1", "image.part-4294967295"}, keep...) {
		put(t, filepath.Join(dir, name), "x")
	}
	if err := WriteFile(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	want := append([]string{"image"}, keep...)
	slices.Sort(want)
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

// TestWritersOfOnePath: a writer that starts while another writes the same path
// does not take the other's file for a leftover.
func TestWritersOfOnePath(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "image")
	writers := make([]*File, 3)
	for n := range writers {
		f, err := Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(f, n); err != nil {
			t.Fatal(err)
		}
		writers[n] = f
	}
	for n, f := range writers {
		if err := f.Commit(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != strconv.Itoa(n) {
			t.Fatalf("%q, %v after commit %d", got, err, n)
		}
	}
	if got := names(t, filepath.Dir(path)); !slices.Equal(got, []string{"image"}) {
		t.Fatalf("%v, want the file alone", got)
	}
}

// TestFailedCommitLeavesNoFile: a commit that cannot put the file in its place
// removes what it wrote, and so does a discard.
func TestFailedCommitLeavesNoFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image")
	if err := os.MkdirAll(filepath.Join(path, "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, []byte("new")); err == nil {
		t.Fatal("a directory was replaced")
	}
	f, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.Discard()
	if got := names(t, dir); !slices.Equal(got, []string{"image"}) {
		t.Fatalf("%v, want nothing beside the directory", got)
	}
}

// TestCommitSyncsTheDirectoryLast: the directory is synced once the file is in
// its place, and a file system that has no such sync is no failure.
func TestCommitSyncsTheDirectoryLast(t *testing.T) {
	t.Parallel()
	failed := errors.New("I/O error")
	for _, tc := range []struct{ sync, want error }{
		{nil, nil},
		{failed, failed},
		{&os.PathError{Op: "sync", Err: syscall.EINVAL}, nil},
		{errors.ErrUnsupported, nil},
	} {
		path := filepath.Join(t.TempDir(), "image")
		f, err := Create(path)
		if err != nil {
			t.Fatal(err)
		}
		synced := ""
		f.syncDir = func(dir string) error {
			if _, err := os.Stat(path); err != nil {
				t.Errorf("synced before the rename: %v", err)
			}
			synced = dir
			return tc.sync
		}
		if err := f.Commit(); !errors.Is(err, tc.want) {
			t.Errorf("sync %v: %v, want %v", tc.sync, err, tc.want)
		}
		if synced != filepath.Dir(path) {
			t.Errorf("synced %q, want the file's directory", synced)
		}
	}
}
