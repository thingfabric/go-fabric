// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
)

// The committed outcome of the construct check (constructs.go), held by
// ratchets as the other artefacts are. constructs.json is what the three
// commits followed answer; `make cite-check` regenerates it, in CI too.
// constructs-earlier.json adds what needs more than CI's clones hold: the
// citations at other commits, the comparison with the commits followed before
// (MIXED-PIN) and the names no file is given for; `make cite-report` writes
// it, and the ratchet reads the committed list, as with stale.json.

// constructRow is one finding of an artefact.
type constructRow struct {
	Class     string `json:"class"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Citation  string `json:"citation"`
	Construct string `json:"construct,omitempty"`
	Right     string `json:"right,omitempty"`
}

type constructArtefact struct {
	// NamesNothing counts, by code, test and docs, the citations with lines
	// at the commits followed whose sentence names no construct.
	NamesNothing map[string]int `json:"namesNothing,omitempty"`
	Findings     []constructRow `json:"findings"`
}

const (
	constructsFile        = "constructs.json"
	constructsEarlierFile = "constructs-earlier.json"
)

// gatedClasses are the classes of finding the ratchets hold at none.
var gatedClasses = []string{classElsewhere, classNowhere, classEmpty, classMixed}

// writeConstructs judges the citations of root and writes the artefact to
// dir.
func writeConstructs(root string, from sources, dir string) error {
	run, done, err := judgeAll(root, from)
	defer done()
	if err != nil {
		return err
	}
	name, a := constructsFile, constructArtefact{NamesNothing: run.counts[classNothing], Findings: []constructRow{}}
	if !from.pinsOnly {
		name, a.NamesNothing = constructsEarlierFile, nil
		if err := run.lookUp(); err != nil {
			return err
		}
	}
	run.sort()
	for i := range run.findings {
		if f := &run.findings[i]; slices.Contains(gatedClasses, f.class) {
			a.Findings = append(a.Findings, constructRow{Class: f.class, File: f.file, Line: f.line, Citation: f.citation, Construct: f.construct, Right: f.right})
		}
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), append(data, '\n'), 0o644) //nolint:gosec // G306: a committed artefact
}
