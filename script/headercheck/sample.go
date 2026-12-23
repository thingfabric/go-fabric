// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

const (
	// sampleSize is the number of files drawn from all, whatever their class:
	// with no finding among 300, a share of 1 % is excluded at 95 %.
	sampleSize = 300
	// samplePerClass is the least number of files of each class; what the
	// simple draw leaves short is drawn from the class on top.
	samplePerClass = 30
)

// drawnClasses are the classes a sample is drawn from. Data and third-party files
// have no origin to judge beside the reason in unchecked.tsv.
var drawnClasses = []fileheader.Class{
	fileheader.ClassOwn, fileheader.ClassMirrors, fileheader.ClassParallel, fileheader.ClassPortedTest, fileheader.ClassLayout, fileheader.ClassWritten,
}

// draw is a repeatable sample of the files: size of them all, then more of each
// class that has fewer than perClass among them. The result is sorted.
func draw(byClass map[fileheader.Class][]string, seed uint64, size, perClass int) []string {
	rng := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // G404: a repeatable draw, no secret
	shuffled := func(names []string) []string {
		names = slices.Sorted(slices.Values(names))
		rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		return names
	}
	var all []string
	for _, class := range drawnClasses {
		all = append(all, byClass[class]...)
	}
	all = shuffled(all)
	out := all[:min(size, len(all))]
	drawn := make(map[string]bool, len(out))
	for _, name := range out {
		drawn[name] = true
	}
	for _, class := range drawnClasses {
		names := shuffled(byClass[class])
		have := 0
		for _, name := range names {
			if drawn[name] {
				have++
			}
		}
		for _, name := range names {
			if have >= perClass {
				break
			}
			if !drawn[name] {
				drawn[name] = true
				out = append(out, name)
				have++
			}
		}
	}
	slices.Sort(out)
	return out
}

// runSample prints the files of the sample of seed, without their class: who
// reads them judges it.
func runSample(w *bytes.Buffer, root string, seed uint64) error {
	s, err := readStanding(root)
	if err != nil {
		return err
	}
	byClass := map[fileheader.Class][]string{}
	for _, name := range s.names {
		class := s.class(name)
		byClass[class] = append(byClass[class], name)
	}
	for _, name := range draw(byClass, seed, sampleSize, samplePerClass) {
		fmt.Fprintln(w, name)
	}
	return nil
}
