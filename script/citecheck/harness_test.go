// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A text that calls a commit "the harness commit" or "the harness pin" means
// the present one, the Makefile's. One of an earlier day says so between the
// words and the commit ("the harness pin of that day, 6170af84").
var (
	harnessNamed = regexp.MustCompile("(?i)\\bharness(?:'s)?(?: image)?(?:'s)?(?: chip)? (?:commit|pin)(?: is)?[ (:,]+(?:connectedhomeip |chip )?[`(]*([0-9a-f]{8,40})\\b")
	lineBreak    = regexp.MustCompile(`\n[ \t]*(?://|#|\*|>)?[ \t]*`)
)

// harnessLog are the texts that record the past as it was written: the
// changelog, the reviews of the pin lifts and the notes of reads.
var harnessLog = regexp.MustCompile(`^(?:CHANGELOG\.md|notes/parity/pin-lifts\.md|notes/reference/.*|script/citecheck/.*)$`)

// otherHarness are the commits text calls the harness commit that are not
// harness.
func otherHarness(text, harness string) []string {
	var out []string
	for _, m := range harnessNamed.FindAllStringSubmatch(lineBreak.ReplaceAllString(text, " "), -1) {
		if !strings.HasPrefix(harness, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

func TestHarnessCommitIsTheMakefiles(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^CHIP_TEST_IMAGE_COMMIT \?= ([0-9a-f]{40})$`).FindSubmatch(makefile)
	if m == nil {
		t.Fatal("the Makefile names no CHIP_TEST_IMAGE_COMMIT")
	}
	files, err := exec.CommandContext(t.Context(), "git", "-C", root, "ls-files", "-z", "--",
		"*.go", "*.md", "*.txt", "*.py", "*.sh", "*.js", "*.ts", "*.yml", "*.yaml", "Makefile").Output()
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for f := range strings.SplitSeq(strings.TrimSuffix(string(files), "\x00"), "\x00") {
		if harnessLog.MatchString(f) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		named += len(harnessNamed.FindAll(b, -1))
		for _, c := range otherHarness(string(b), string(m[1])) {
			t.Errorf("%s calls %s the harness commit; the Makefile's is %.8s: write that one with the lines that hold there, or say which day's it was", f, c, m[1])
		}
	}
	if named == 0 {
		t.Error("no text names the harness commit: the pattern reads nothing")
	}
}

func TestOtherHarness(t *testing.T) {
	t.Parallel()
	const harness = "0123456789abcdef0123456789abcdef01234567"
	for text, want := range map[string]int{
		"at the harness commit `01234567`":                               0,
		"at the harness pin 89abcdef":                                    1,
		"(harness pin `89abcdef`)":                                       1,
		"at the harness\n// commit `89abcdef`":                           1,
		"the harness image's CHIP commit (connectedhomeip\n# 89abcdef,":  1,
		"The harness commit is connectedhomeip `89abcdef`":               1,
		"at the harness pin of that day, `89abcdef`":                     0,
		"lifted from `89abcdef` to the harness commit":                   0,
		"the harness commit; connectedhomeip `89abcdef` is another text": 0,
	} {
		if got := otherHarness(text, harness); len(got) != want {
			t.Errorf("%q: %v, want %d", text, got, want)
		}
	}
}
