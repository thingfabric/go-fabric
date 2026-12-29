// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"os"
	"testing"
)

// TestRunWritesNothingOnFailure: without a commit, or without a checkout that
// has it, no overlay is written.
func TestRunWritesNothingOnFailure(t *testing.T) {
	dir := t.TempDir()
	for name, args := range map[string][3]string{
		"no commit":          {dir, "", "1.7"},
		"no checkout":        {dir, "0000000000000000000000000000000000000000", "1.7"},
		"no such preview":    {dir, "0000000000000000000000000000000000000000", "0.1"},
		"nothing at all set": {},
	} {
		if err := run(args[0], args[1], args[2], dir); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Errorf("wrote %v, %v", files, err)
	}
}
