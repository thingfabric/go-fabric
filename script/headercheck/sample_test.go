// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestDraw: a draw repeats, holds each file once, holds the least number of
// every class or the whole class, and another seed draws other files.
func TestDraw(t *testing.T) {
	t.Parallel()
	byClass := map[fileheader.Class][]string{fileheader.ClassThirdParty: {"never"}}
	for class, n := range map[fileheader.Class]int{
		fileheader.ClassOwn: 900, fileheader.ClassMirrors: 90, fileheader.ClassParallel: 12, fileheader.ClassPortedTest: 5, fileheader.ClassWritten: 300,
	} {
		for i := range n {
			byClass[class] = append(byClass[class], fmt.Sprintf("%s/%03d", class, i))
		}
	}
	got := draw(byClass, 1, 100, 10)
	if again := draw(byClass, 1, 100, 10); !slices.Equal(got, again) {
		t.Error("the same seed draws other files")
	}
	if other := draw(byClass, 2, 100, 10); slices.Equal(got, other) {
		t.Error("another seed draws the same files")
	}
	if len(got) < 100 || len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Errorf("%d files, some of them twice or too few", len(got))
	}
	if slices.Contains(got, "never") {
		t.Error("a third party's file is drawn")
	}
	for _, class := range drawnClasses {
		n := 0
		for _, name := range byClass[class] {
			if slices.Contains(got, name) {
				n++
			}
		}
		if n < min(10, len(byClass[class])) {
			t.Errorf("%s: %d files", class, n)
		}
	}
}
