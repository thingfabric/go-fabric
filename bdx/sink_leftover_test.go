// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFileSinkRemovesTheLeftoverOfAKilledProcess: a transfer a former process did
// not end left a part of the file; the next transfer to the same path removes it.
func TestFileSinkRemovesTheLeftoverOfAKilledProcess(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "image.ota")
	if err := os.WriteFile(path+".part-1", []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewFileSink(path)
	if _, err := s.Write([]byte("whole")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(nil); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatalf("%v, %v; want the file alone", entries, err)
	}
}
