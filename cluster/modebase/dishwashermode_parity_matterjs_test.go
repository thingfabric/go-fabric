// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package modebase_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestParityMatterJS_DishwasherModeServer ports matter.js
// packages/node/test/behaviors/dishwasher-mode/DishwasherModeServerTest.ts
// at 2fc8945be, "starts with the first supported mode when the
// stored CurrentMode is no longer supported". matter.js restarts the node on
// the same storage with other SupportedModes; the module stores no mode,
// so the stored value is the CurrentMode the host read from the first
// server and hands to the second ([modebase.Config].CurrentMode).
func TestParityMatterJS_DishwasherModeServer(t *testing.T) {
	t.Parallel()
	modes := func(numbers ...uint8) []modebase.ModeOption {
		out := make([]modebase.ModeOption, 0, len(numbers))
		// matter.js tags every mode Normal; the module refuses two modes
		// with the same tag set (the ModeBase text, package doc), so the
		// modes after the first carry Heavy as well.
		for i, n := range numbers {
			mt := tags(modebase.DishwasherTagNormal)
			if i > 0 {
				mt = tags(modebase.DishwasherTagNormal, modebase.DishwasherTagHeavy)
			}
			out = append(out, modebase.ModeOption{Label: fmt.Sprintf("Mode %d", n), Mode: n, Tags: mt})
		}
		return out
	}

	first, err := modebase.NewDishwasherMode(modebase.Config{Version: versiontest.Profile(), Changer: &changer{}, SupportedModes: modes(0, 1), CurrentMode: 0})
	if err != nil {
		t.Fatal(err)
	}
	if r := change(t, first, 1); r.Status != 0 {
		t.Fatalf("ChangeToMode 1: status %d, want Success", r.Status)
	}
	stored := current(first)
	if stored != 1 {
		t.Fatalf("CurrentMode %d after ChangeToMode 1, want 1", stored)
	}

	var log bytes.Buffer
	second, err := modebase.NewDishwasherMode(modebase.Config{
		Version: versiontest.Profile(),
		Changer: &changer{}, SupportedModes: modes(0, 2), CurrentMode: stored,
		Logger: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	if err != nil {
		t.Fatalf("a stored CurrentMode no longer supported refused the server: %v", err)
	}
	if got := current(second); got != 0 {
		t.Errorf("CurrentMode %d, want the first supported mode 0", got)
	}
	if n := strings.Count(log.String(), "is not in SupportedModes"); n != 1 {
		t.Errorf("%d warnings of the replaced mode, want 1: %q", n, log.String())
	}
}
