// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package versioninput is the ordered list of the snapshots the module's
// definitions are generated from, one per Matter version (ADR 0039): the
// one place a generator learns which versions there are. A generator names
// no version; an entry's line and level are what its snapshot states.
package versioninput

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/parity/preview"
)

// Input is one version's snapshot, in the form of parity/schema.json.
type Input struct {
	// Name is where the snapshot is from, for a generated file's header.
	Name string
	// Line is the version as a host names it, the first two numbers of the
	// snapshot's revision; Level the whole revision.
	Line, Level string
	// Snapshot is the snapshot's JSON.
	Snapshot []byte
	// Overlay is set when Name is an overlay (parity/preview) and the snapshot
	// the matter.js one with it merged in: the version is a preview (ADR 0039
	// decision 10), and what it changes has portions of connectedhomeip.
	Overlay bool
	// Unserved is set for a version whose definitions are generated and which
	// no host can name yet: only the module's tests reach it
	// (internal/versionseam).
	Unserved bool
	// Withheld are the features an overlay leaves out although its source has
	// them, by cluster: the version's definition names them, so that a device
	// that selects one is refused with the reason.
	Withheld map[string][]preview.WithheldFeature
}

// sources are the versions' snapshots, ascending. An entry reads the bytes
// of its snapshot below the module root; one made of several files merges
// them there.
var sources = []struct {
	name     string
	read     func(root string) ([]byte, error)
	overlay  bool
	unserved bool
}{
	{name: base, read: file(base)},
	{name: overlay("1.7"), read: merged("1.7"), overlay: true, unserved: true},
}

// base is the matter.js snapshot.
const base = "parity/schema.json"

func overlay(line string) string { return "parity/preview/" + line + ".json" }

// merged reads the base with the overlay and the fills of line merged into it.
func merged(line string) func(string) ([]byte, error) {
	return func(root string) ([]byte, error) {
		var parts [3][]byte
		for i, path := range []string{base, overlay(line), "parity/preview/" + line + ".fills.json"} {
			raw, err := file(path)(root)
			if err != nil {
				return nil, err
			}
			parts[i] = raw
		}
		return preview.Merge(parts[0], parts[1], parts[2])
	}
}

func file(path string) func(string) ([]byte, error) {
	return func(root string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, path)) //nolint:gosec // a file of the module
	}
}

// Read returns the inputs of the module at root, ascending.
func Read(root string) ([]Input, error) {
	out := make([]Input, 0, len(sources))
	for _, s := range sources {
		raw, err := s.read(root)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.name, err)
		}
		in, err := Of(s.name, raw)
		if err != nil {
			return nil, err
		}
		in.Overlay, in.Unserved = s.overlay, s.unserved
		if s.overlay {
			withheld, err := preview.WithheldFeatures(in.Line)
			if err != nil {
				return nil, err
			}
			in.Withheld = map[string][]preview.WithheldFeature{}
			for _, w := range withheld {
				in.Withheld[w.Cluster] = append(in.Withheld[w.Cluster], w)
			}
		}
		out = append(out, in)
	}
	return out, Check(out)
}

// Of is the input of one snapshot; a snapshot that states no revision with
// a line is an error.
func Of(name string, snapshot []byte) (Input, error) {
	var head struct {
		Matter struct {
			Revision string `json:"revision"`
		} `json:"matter"`
	}
	if err := json.Unmarshal(snapshot, &head); err != nil {
		return Input{}, fmt.Errorf("%s: %w", name, err)
	}
	numbers := strings.Split(head.Matter.Revision, ".")
	if _, err := parse(head.Matter.Revision); err != nil || len(numbers) < 2 {
		return Input{}, fmt.Errorf("%s: matter.revision %q names no version", name, head.Matter.Revision)
	}
	return Input{Name: name, Line: strings.Join(numbers[:2], "."), Level: head.Matter.Revision, Snapshot: snapshot}, nil
}

// Check refuses a list that is empty or not ascending by line.
func Check(in []Input) error {
	if len(in) == 0 {
		return errors.New("no snapshot to generate from")
	}
	for i := 1; i < len(in); i++ {
		a, errA := parse(in[i-1].Line)
		b, errB := parse(in[i].Line)
		if err := errors.Join(errA, errB); err != nil {
			return err
		}
		if a[0] > b[0] || a[0] == b[0] && a[1] >= b[1] {
			return fmt.Errorf("%s (Matter %s) stands before %s (Matter %s): the inputs are ascending, one a line", in[i-1].Name, in[i-1].Line, in[i].Name, in[i].Line)
		}
	}
	return nil
}

func parse(version string) ([]int, error) {
	parts := strings.Split(version, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%q is no version", version)
		}
		out[i] = n
	}
	return out, nil
}

// Suffix is line as the tail of a Go identifier: "V1_6".
func Suffix(line string) string { return "V" + strings.ReplaceAll(line, ".", "_") }

// Note says which of the lines an identifier belongs to, "" for one of
// every line: "Matter 1.7" for one that came with a line and stayed,
// "Matter 1.6 only" for one that left.
func Note(lines, has []string) string {
	if len(has) == len(lines) || len(has) == 0 {
		return ""
	}
	if has[len(has)-1] == lines[len(lines)-1] && len(has) == len(lines)-indexOf(lines, has[0]) {
		return "Matter " + has[0]
	}
	return "Matter " + strings.Join(has, ", ") + " only"
}

func indexOf(lines []string, line string) int {
	for i, l := range lines {
		if l == line {
			return i
		}
	}
	return -1
}
