// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build chiptool

package chiptool

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// matterVersionEnv names the Matter version a run has ("1.6", "1.7"): the
// reference daemon's (--matter-version), the Go controllers' and the version
// of the fixtures the run is held to or rewrites. Unset is 1.6.
const matterVersionEnv = "GOFABRIC_MATTER_VERSION"

// runVersion is the version of this run.
func runVersion(tb testing.TB) surface.Version {
	tb.Helper()
	v := surface.Matter16
	if s := os.Getenv(matterVersionEnv); s != "" {
		v = surface.Version(s)
	}
	if _, err := v.Profile(); err != nil {
		tb.Fatalf("%s: %v", matterVersionEnv, err)
	}
	return v
}

// runProfile is what that version states.
func runProfile(tb testing.TB) *schema.VersionProfile {
	tb.Helper()
	p, err := runVersion(tb).Profile()
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

// requireFixtures ends a run that would hold its cases to fixtures its version
// does not have.
func requireFixtures(tb testing.TB, v surface.Version) {
	tb.Helper()
	if _, err := os.Stat(goldenPath(v)); errors.Is(err, fs.ErrNotExist) {
		tb.Fatalf("no family run is recorded at Matter %s (%s): the first one writes the fixtures, with -update-chip-cases", v, goldenPath(v))
	}
}
