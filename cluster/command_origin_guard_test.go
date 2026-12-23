// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// commandFlagExempt are the files under cluster/ that still tell a command's
// change by the server's state, each with the reason.
var commandFlagExempt = map[string]string{
	"levelcontrol/transitions.go": "the host's level port reports a change without a caller (BD-Matter-LevelControl-HandOffOrigin)",
}

// commandFlag is a command's origin read from the server's state instead of
// the change's context: a flag set to the command's origin, or a count of
// running commands asked for one.
var commandFlag = regexp.MustCompile(`\.Store\(u?int32\(contract\.OriginCommand\)\)|\.Load\(\) > 0 \{\n\t+return contract\.OriginCommand`)

// TestNoServerMarksACommandWithAFlag (R2-P6-conc-1509): a server tells the
// change a host makes for a command from any other by the context the command
// handed the host (internal/changetx.EnterHost). A flag or a count in the
// server takes everybody's change for the running command's.
func TestNoServerMarksACommandWithAFlag(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(path)
		if !commandFlag.Match(b) {
			return nil
		}
		seen[rel] = true
		if _, ok := commandFlagExempt[rel]; !ok {
			t.Errorf("%s tells a command's change by the server's state: hand the host internal/hostcall.ForCommand's context and enter its calls with internal/changetx.EnterHost", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range commandFlagExempt {
		if !seen[f] {
			t.Errorf("%s is exempt but no longer marks a command with a flag: delete the entry", f)
		}
	}
}
