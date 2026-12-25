// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestHeadercheckPlants: the record has a rate for every kind of plant the
// program makes and every source with a clone, each of 20 plants or more.
func TestHeadercheckPlants(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(plantsFile)))
	if err != nil {
		t.Fatal(err)
	}
	rates, err := parseRates(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, 0, len(textPlants)+len(structurePlants))
	for _, p := range textPlants {
		kinds = append(kinds, p.kind)
	}
	for _, p := range structurePlants {
		kinds = append(kinds, p.kind)
	}
	for _, p := range listPlants {
		kinds = append(kinds, p.kind)
	}
	for _, kind := range kinds {
		for _, src := range []fileheader.Source{fileheader.MatterJS, fileheader.CHIP, fileheader.MatterJSServer} {
			if r := rates[rateKey{kind, src.String()}]; r.of < 20 || r.found > r.of {
				t.Errorf("%s of %s: %d of %d", kind, src, r.found, r.of)
			}
		}
	}
}

// TestHoldRates: a rate that falls is a finding until it is accepted with a
// reason, one that rises until an update writes it.
func TestHoldRates(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	name := filepath.Join(root, filepath.FromSlash(plantsFile))
	if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		t.Fatal(err)
	}
	k, l := rateKey{"kind", "matter.js"}, rateKey{"kind", "connectedhomeip"}
	record := ratesText(map[rateKey]rate{k: {5, 10}, l: {10, 10}})
	for _, tc := range []struct {
		name  string
		now   map[rateKey]rate
		mode  overlapMode
		wrong int
		text  string
	}{
		{"the same", map[rateKey]rate{k: {5, 10}, l: {10, 10}}, overlapMode{}, 0, record},
		{"lower", map[rateKey]rate{k: {4, 10}, l: {10, 10}}, overlapMode{}, 1, record},
		{"lower, an update", map[rateKey]rate{k: {4, 10}, l: {10, 10}}, overlapMode{update: true}, 1, record},
		{"lower, accepted", map[rateKey]rate{k: {4, 10}, l: {10, 10}}, overlapMode{accept: "a lift"}, 0, ratesText(map[rateKey]rate{k: {4, 10}, l: {10, 10}})},
		{"a kind gone", map[rateKey]rate{k: {5, 10}}, overlapMode{update: true}, 1, record},
		{"the same share of more", map[rateKey]rate{k: {6, 12}, l: {10, 10}}, overlapMode{update: true}, 0, ratesText(map[rateKey]rate{k: {6, 12}, l: {10, 10}})},
		{"higher", map[rateKey]rate{k: {6, 10}, l: {10, 10}}, overlapMode{}, 1, record},
		{"higher, an update", map[rateKey]rate{k: {6, 10}, l: {10, 10}}, overlapMode{update: true}, 0, ratesText(map[rateKey]rate{k: {6, 10}, l: {10, 10}})},
	} {
		if err := os.WriteFile(name, []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		wrong, err := holdRates(&out, root, tc.now, tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(name) //nolint:gosec // G304: the test's own file
		if err != nil {
			t.Fatal(err)
		}
		if len(wrong) != tc.wrong || string(raw) != tc.text {
			t.Errorf("%s: %q, want %d; the record is\n%s", tc.name, wrong, tc.wrong, raw)
		}
		if !strings.Contains(out.String(), `no plant of the kind "comment reworded"`) {
			t.Errorf("%s: the output does not say what is not measured:\n%s", tc.name, out.String())
		}
	}
}

// TestRatesOfPlants: plants made from a source are found, those of a kind the
// measures do not see are not, and a written one counts with its kind.
func TestRatesOfPlants(t *testing.T) {
	t.Parallel()
	root, dirs, put, _ := fixture(t)
	const comment = "The window opens once for every peer that asks while the timer of the last one runs out and nobody answered before"
	var ts strings.Builder
	ts.WriteString("// Copyright 2022-2026 Matter.js Authors\n\n\n\n\n/** " + comment + " */\n")
	for i := range 6 {
		fmt.Fprintf(&ts, "export function phase%d(a) {\n    if (a > %d) { throw new Error(\"phase %d is over\"); }\n    for (const b of a.rest%d) { this.settle%d(b, Mode.Kind%d); }\n    return %d;\n}\n",
			i, 100+i, i, i, i, i, 200+i)
	}
	pin := amend(t, dirs[fileheader.MatterJS], "packages/x/src/P.ts", ts.String())
	put("parity/schema.json", `{"matter":{"sourceCommit":"`+pin+`"}}`)
	put(wordedFile, "comment reworded\tmatter.js\tpackages/x/src/P.ts\t6\tEach asking peer gets one opening as long as the previous timer has not expired\n")
	var out bytes.Buffer
	if err := runOverlap(&out, root, dirs, overlapMode{update: true}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(plantsFile)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"comment verbatim\tmatter.js\t1\t1", "comment as a paragraph\tmatter.js\t1\t1", "comment, its first seven words\tmatter.js\t1\t1", "comment, its first six words\tmatter.js\t0\t1",
		"comment, each fifth word another\tmatter.js\t0\t1", "comment reworded\tmatter.js\t0\t1",
		"structure, function by function\tmatter.js\t1\t1", "structure, functions renamed and in another order\tmatter.js\t1\t1",
	} {
		if !strings.Contains(string(raw), want+"\n") {
			t.Errorf("no %q in\n%s", want, raw)
		}
	}
	put(wordedFile, "comment sung\tmatter.js\tpackages/x/src/P.ts\t6\tx\n")
	if err := runOverlap(&bytes.Buffer{}, root, dirs, overlapMode{}); err == nil {
		t.Error("a kind that is none was accepted")
	}
}
