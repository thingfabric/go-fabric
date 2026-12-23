// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPinnedMatterJSWithoutACheckout: no checkout, or one without the pin,
// is missing, and an error where the comparison is required.
func TestPinnedMatterJSWithoutACheckout(t *testing.T) {
	for name, dir := range map[string]string{"unset": "", "no repository": t.TempDir()} {
		t.Setenv("MATTERJS_DIR", dir)
		t.Setenv("GOFABRIC_MATTERJS_REQUIRED", "")
		if src, missing, err := PinnedMatterJS(t.Context(), "package.json"); missing == "" || err != nil || src != nil {
			t.Errorf("%s: %q, missing %q, %v; want it missing", name, src, missing, err)
		}
		t.Setenv("GOFABRIC_MATTERJS_REQUIRED", "1")
		if _, missing, err := PinnedMatterJS(t.Context(), "package.json"); err == nil || missing != "" || !strings.Contains(err.Error(), "GOFABRIC_MATTERJS_REQUIRED") {
			t.Errorf("%s, required: missing %q, %v; want an error", name, missing, err)
		}
	}
}

// TestReadAtReadsTheCommit: the bytes are the commit's, whatever the
// working tree holds, and a file the commit lacks is an error.
func TestReadAtReadsTheCommit(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput() //nolint:gosec // a fixed git invocation
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "a.ts"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("committed")
	git("add", "a.ts")
	git("commit", "-q", "-m", "a")
	commit := git("rev-parse", "HEAD")
	write("changed")
	if src, missing, err := readAt(t.Context(), dir, commit, "a.ts"); string(src) != "committed" || missing != "" || err != nil {
		t.Fatalf("readAt = %q, missing %q, %v", src, missing, err)
	}
	if _, missing, err := readAt(t.Context(), dir, commit, "b.ts"); err == nil || missing != "" {
		t.Fatalf("a file the commit lacks: missing %q, %v; want an error", missing, err)
	}
}
