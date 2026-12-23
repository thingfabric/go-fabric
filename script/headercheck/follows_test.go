// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// followed measures a file of ours against sources by their paths in matter.js.
func followed(t *testing.T, name, src string, sources map[string]string, model any) map[string][]string {
	t.Helper()
	src = strings.ReplaceAll(src, "X:", "X.ts:") // written so that it is no citation of ours
	r := newReference()
	for _, file := range slices.Sorted(func(yield func(string) bool) {
		for k := range sources {
			if !yield(k) {
				return
			}
		}
	}) {
		r.add(fileheader.MatterJS, file, sources[file])
	}
	r.index, r.functions = structure.NewIndex(r.files)
	blocks, err := fileheader.Comments(name, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return r.follows(name, src, blocks, structure.NewOrders([]any{model, r.orders}))
}

// TestFollows: functions that stand for those of a source in their order are a
// part that follows it, by what they cite and by their names.
func TestFollows(t *testing.T) {
	t.Parallel()
	const file = "packages/x/src/X.ts"
	var ts strings.Builder // tideOne begins at line 1, each next one four lines on
	for _, n := range []string{"tideOne", "tideTwo", "tideThree", "tideFour", "tideFive"} {
		fmt.Fprintf(&ts, "function %s(a: number) {\n    a = a + 1;\n    return a;\n}\n", n)
	}
	source := map[string]string{file: ts.String()}
	fn := func(doc, name string) string {
		if doc != "" {
			doc = "// " + name + " is " + doc + ".\n"
		}
		return doc + "func " + name + "() {}\n\n"
	}
	const head = "package a\n\n"
	cited := func(lines ...int) string {
		var b strings.Builder
		b.WriteString(head)
		for i, l := range lines {
			b.WriteString(fn(fmt.Sprintf("the source's (packages/x/src/X:%d)", l), fmt.Sprintf("own%d", i)))
		}
		return b.String()
	}
	model := []any{"TideOne", "TideTwo", "TideThree", "TideFour", "TideFive"}
	for _, tc := range []struct {
		name, src string
		model     any
		want      int
	}{
		{"three in order", cited(1, 6, 10), nil, 3},
		{"two", cited(1, 6), nil, 0},
		{"another order", cited(10, 6, 1), nil, 0},
		{"one function of the source in three", cited(1, 2, 3), nil, 0},
		{"three of four rise", cited(1, 18, 6, 10), nil, 3},
		{"by name", head + "// The rules of X.ts.\n\n" + fn("", "TideOne") + fn("", "tideTwo") + fn("", "tideFour"), nil, 3},
		{"by name, the file not named", head + fn("", "TideOne") + fn("", "tideTwo") + fn("", "tideFour"), nil, 0},
		{"one own function between", head + fn("X:1", "a") + fn("", "b") + fn("X:6", "c") + fn("", "d") + fn("X:10", "e"), nil, 3},
		{"two own functions between", head + fn("X:1", "a") + fn("", "b") + fn("", "c") + fn("X:6", "d") + fn("X:10", "e"), nil, 0},
		{"functions of a lifetime", head + fn("X:1", "New") + fn("X:6", "Start") + fn("X:10", "Close"), nil, 0},
		{"types", head + "// A is X:1.\ntype A int\n\n// B is X:6.\ntype B int\n\n// C is X:10.\ntype C int\n", nil, 0},
		{"tests", head + fn("X:1", "TestA") + fn("X:6", "TestB") + fn("X:10", "TestC"), nil, 0},
		{"the first lines of the body", head + "func a() {\n\t// X:1.\n}\n\nfunc b() {\n\t// X:6.\n}\n\nfunc c() {\n\t// X:10.\n}\n", nil, 3},
		{"the order of the model", cited(1, 5, 9, 13), model, 0},
	} {
		got := followed(t, "a.go", tc.src, source, tc.model)[fileheader.MatterJS.String()+"/"+file]
		if len(got) != tc.want {
			t.Errorf("%s: %q, want %d", tc.name, got, tc.want)
		}
	}
	// The types of messages are an order of the protocol, too.
	source[file] += "enum MessageType {\n    TideOne = 1,\n    TideTwo = 2,\n    TideThree = 3,\n}\n"
	if got := followed(t, "a.go", cited(1, 5, 9), source, nil); len(got) > 0 {
		t.Errorf("the order of the messages counts: %v", got)
	}
	// A script is read by the functions of its language.
	if got := followed(t, "a.mjs", "// After X.ts.\nfunction tideOne() {\n    x();\n}\nfunction tideTwo() {\n    x();\n}\nfunction tideThree() {\n    x();\n}\n", map[string]string{file: ts.String()}, nil); len(got) != 1 {
		t.Errorf("a script follows %v", got)
	}
}

// TestCitations: the lines behind a file, and those that stand alone after it.
func TestCitations(t *testing.T) {
	t.Parallel()
	at := func(cited string) string {
		return map[string]string{"X.ts": "full/X.ts", "a/Y.cpp": "full/Y.cpp"}[cited]
	}
	got := citations(strings.ReplaceAll("as X.ts@10-20, @30 and @40-41 do, a/Y.cpp@7, other.ts@9, @11", "@", ":"), at)
	want := []citation{{"full/X.ts", 10, 20}, {"full/X.ts", 30, 30}, {"full/X.ts", 40, 41}, {"full/Y.cpp", 7, 7}}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
