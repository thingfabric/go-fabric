// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"

	matterparity "thingfabric.dev/go-fabric/parity"
)

// PinnedMatterJS reads file, a path of the matter.js repository, from the
// git objects of the checkout at $MATTERJS_DIR, at the pin of
// parity/schema.json. It is for a test that compares values of this module
// with values matter.js carries and this tree does not. Without the
// checkout or the pin, missing says what is not there and the test skips;
// under GOFABRIC_MATTERJS_REQUIRED (make pinned-examples-check, in make
// ci-net) that is an error.
func PinnedMatterJS(ctx context.Context, file string) (src []byte, missing string, err error) {
	var s struct {
		Matter struct {
			SourceCommit string `json:"sourceCommit"`
		} `json:"matter"`
	}
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		return nil, "", err
	}
	src, missing, err = readAt(ctx, os.Getenv("MATTERJS_DIR"), s.Matter.SourceCommit, file)
	if missing != "" && os.Getenv("GOFABRIC_MATTERJS_REQUIRED") != "" {
		return nil, "", errors.New("GOFABRIC_MATTERJS_REQUIRED is set, but " + missing)
	}
	return src, missing, err
}

// readAt reads file at commit from the checkout dir. A checkout without the
// commit is missing, a commit without the file an error.
func readAt(ctx context.Context, dir, commit, file string) (src []byte, missing string, err error) {
	if dir == "" {
		return nil, "MATTERJS_DIR is not set", nil
	}
	if err := exec.CommandContext(ctx, "git", "-C", dir, "cat-file", "-e", commit+"^{commit}").Run(); err != nil { //nolint:gosec // a git read of the pinned commit
		return nil, fmt.Sprintf("%s does not hold the commit %q: %v", dir, commit, err), nil
	}
	src, err = exec.CommandContext(ctx, "git", "-C", dir, "show", commit+":"+file).Output() //nolint:gosec // as above
	if err != nil {
		return nil, "", fmt.Errorf("read %s at %s in %s: %w", file, commit, dir, err)
	}
	return src, "", nil
}
