// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"slices"
	"testing"
)

// TestTheLevelOfAServedPreviewIsListed: once a host can name the version in
// preview, its level is the last of [Levels].
func TestTheLevelOfAServedPreviewIsListed(t *testing.T) {
	t.Parallel()
	got := listedLevels(slices.Concat(versionProfiles, unservedProfiles))
	if want := append(Levels(), unservedProfiles[0].Level()); !slices.Equal(got, want) {
		t.Errorf("levels %v, want %v", got, want)
	}
}
