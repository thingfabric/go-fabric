// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package versionseam_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/internal/versionseam"
)

// TestDefinitionLine: a line uses its own definitions, an added preview those
// of the line it states, the last one stated.
func TestDefinitionLine(t *testing.T) {
	t.Parallel()
	const preview = "98.0"
	if got := versionseam.DefinitionLine(preview); got != preview {
		t.Errorf("a line nothing was stated for uses the definitions of %q", got)
	}
	for _, base := range []string{"1.1", "1.2"} {
		versionseam.SetDefinitionLine(preview, base)
		if got := versionseam.DefinitionLine(preview); got != base {
			t.Errorf("the preview uses the definitions of %q, want %q", got, base)
		}
	}
	if got := versionseam.DefinitionLine("1.1"); got != "1.1" {
		t.Errorf("1.1 uses the definitions of %q", got)
	}
}

// TestCommandError: the refusal of a handler reads as the error it carries,
// and is found by what it wraps.
func TestCommandError(t *testing.T) {
	t.Parallel()
	cause := errors.New("no such command")
	err := error(&versionseam.CommandError{Command: 3, Err: cause})
	if err.Error() != cause.Error() || !errors.Is(err, cause) {
		t.Errorf("the refusal reads %q", err)
	}
}
