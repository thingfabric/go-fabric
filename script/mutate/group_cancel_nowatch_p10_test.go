// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux || darwin

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestGoTestDeadlineKillsTheGroupWithoutWatchdogP10S (P10S-sup-7502): with
// the watchdog off (maxRSS 0), goTest's deadline still takes the run's
// whole process group down, not only the go tool. The "go" here is a
// script on PATH that starts a child holding the output pipe; the child,
// left alive, would keep cmd.Wait blocked until it ends on its own and
// leave its marker file. A timeout of -57s puts goTest's deadline
// (timeout + 60s) three seconds out; the child's start marker proves it
// ran before the deadline. Red at 6f8dcf61e: goTest returned only after
// the child wrote its end marker.
func TestGoTestDeadlineKillsTheGroupWithoutWatchdogP10S(t *testing.T) {
	bin := t.TempDir()
	dir := t.TempDir()
	started, marker := filepath.Join(dir, "child-started"), filepath.Join(dir, "child-finished")
	script := "#!/bin/sh\n(touch '" + started + "'; sleep 10; touch '" + marker + "') &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil { //nolint:gosec // an executable test script
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	verdict, note := goTest(t.TempDir(), "overlay.json", nil, -57*time.Second, 0)
	if verdict != "KILLED" || note != "timeout" {
		t.Errorf("verdict %q note %q, want KILLED timeout", verdict, note)
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("the go tool's child did not start before the deadline: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the go tool's child ran to its end (stat %v): the deadline killed only the go tool, and Wait waited for the child", err)
	}
}
