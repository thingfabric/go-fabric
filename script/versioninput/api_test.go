// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package versioninput

import (
	"strings"
	"testing"
)

// TestPreviewAPI: the list has what only the files with the previews
// declare, members of a shared type and a whole new package included, and
// nothing unexported and nothing of a test.
func TestPreviewAPI(t *testing.T) {
	t.Parallel()
	released := map[string][]byte{"cluster/a/a_gen.go": []byte("package a\nconst A = 1\ntype T struct{ X int }\ntype I interface{ M() }\nfunc (T) M() {}\n")}
	all := map[string][]byte{
		"cluster/a/a_gen.go": []byte("package a\nconst (\nA = 1\nB = 2\nc = 3\n)\ntype T struct{ X, Y, z int }\ntype I interface{ M(); N() }\n" +
			"func (T) M() {}\nfunc (*T) N() {}\nfunc F() {}\ntype u struct{ Z int }\nfunc (u) G() {}\ntype L[E any] []E\nfunc (L[E]) Len() int { return 0 }\n"),
		"cluster/a/a_gen_test.go": []byte("package a\nfunc TestX() {}\n"),
		"cluster/n/n_gen.go":      []byte("package n\nvar V = 1\n"),
	}
	got, err := PreviewAPI("script/x", all, released)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for line := range strings.Lines(string(got)) {
		if !strings.HasPrefix(line, "#") {
			names = append(names, strings.TrimSpace(line))
		}
	}
	const want = "cluster/a.B cluster/a.F cluster/a.I.N cluster/a.L cluster/a.L.Len cluster/a.T.N cluster/a.T.Y cluster/n cluster/n.V"
	if strings.Join(names, " ") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(names, " "), want)
	}
	if _, err := PreviewAPI("script/x", map[string][]byte{"a/a.go": []byte("no Go")}, nil); err == nil {
		t.Error("a file that does not parse is no error")
	}
	if n := len(WithoutPreviews([]Input{{Line: "1"}, {Line: "2", Overlay: true}})); n != 1 {
		t.Errorf("%d versions without the previews, want 1", n)
	}
}
