// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package requiredchecks

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// autoMergeRule matches the condition of the step that queues a pull request:
// two lists, both of which have to hold the pull request's value.
var autoMergeRule = regexp.MustCompile(`(?m)^        if: >-\n` +
	`          contains\(fromJSON\('(\[[^']*\])'\), steps\.meta\.outputs\.package-ecosystem\) &&\n` +
	`          contains\(fromJSON\('(\[[^']*\])'\), steps\.meta\.outputs\.update-type\)\n` +
	`        run: gh pr merge --auto --squash "\$PR_URL"$`)

// TestAutoMergeLeavesActionsToAPerson: Dependabot's updates of the Go modules
// are queued for auto-merge, those of GitHub Actions and every major one are
// not. The ecosystems are named as in Dependabot's branches
// (dependabot/github_actions/...), which is where dependabot/fetch-metadata
// reads its output package-ecosystem from.
func TestAutoMergeLeavesActionsToAPerson(t *testing.T) {
	src := workflowFiles(t)["dependabot-auto-merge.yml"]
	if n := strings.Count(src, "gh pr merge"); n != 1 {
		t.Fatalf("%d merge commands, want the one with the condition", n)
	}
	m := autoMergeRule.FindStringSubmatch(src)
	if m == nil {
		t.Fatal("the merge step's condition is not the two lists this test reads")
	}
	var ecosystems, updates []string
	for i, list := range []*[]string{&ecosystems, &updates} {
		if err := json.Unmarshal([]byte(m[i+1]), list); err != nil {
			t.Fatalf("%s: %v", m[i+1], err)
		}
	}
	if !slices.Contains(ecosystems, "go_modules") {
		t.Errorf("ecosystems %q lack go_modules", ecosystems)
	}
	for _, e := range ecosystems {
		if e == "" || strings.Contains(e, "action") {
			t.Errorf("ecosystem %q is queued", e)
		}
	}
	if want := []string{"version-update:semver-minor", "version-update:semver-patch"}; !slices.Equal(updates, want) {
		t.Errorf("update types %q, want %q", updates, want)
	}
}
