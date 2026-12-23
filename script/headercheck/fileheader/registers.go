// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// registerFiles are script/testparity's registers: each records, for every
// test file of a source, the Go tests that port it. A file with such a test
// has portions of the source's test file, whether its comments say so or not.
var registerFiles = [SourceCount]string{
	MatterJS:       "script/testparity/register.json",
	MatterJSServer: "script/testparity/matterjsserver_register.json",
}

// Registers are the read registers: the source test files by the Go test, as
// "<package directory>:<function>".
type Registers struct {
	files map[string]origins
	found map[string]bool
}

// ReadRegisters reads the registers of the module at root.
func ReadRegisters(root string) (*Registers, error) {
	r := &Registers{files: map[string]origins{}, found: map[string]bool{}}
	for s, name := range registerFiles {
		if name == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: a file of the checkout
		if err != nil {
			return nil, err
		}
		if err := r.add(Source(s), raw); err != nil { //nolint:gosec // G115: an index of the array of sources
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return r, nil
}

func (r *Registers) add(s Source, raw []byte) error {
	var doc struct {
		Entries []struct {
			Path string   `json:"path"`
			Go   []string `json:"go"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for _, e := range doc.Entries {
		for _, test := range e.Go {
			o := r.files[test]
			o[s] = append(o[s], e.Path)
			r.files[test] = o
		}
	}
	return nil
}

// testNames are the names of the test functions among the lines of a file.
func testNames(lines []string) []string {
	var out []string
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(l, "func Test"); ok {
			if name, _, ok := strings.Cut(rest, "("); ok {
				out = append(out, "Test"+name)
			}
		}
	}
	return out
}

// tests are the source test files the tests of the file called name are
// recorded for.
func (r *Registers) tests(name string, tests []string) origins {
	var out origins
	for _, test := range tests {
		key := path.Dir(name) + ":" + test
		files, ok := r.files[key]
		if !ok {
			continue
		}
		r.found[key] = true
		for s := range files {
			out[s] = append(out[s], files[s]...)
		}
	}
	return out
}

// unfound are the recorded Go tests no file read holds.
func (r *Registers) unfound() []string {
	var out []string
	for _, test := range slices.Sorted(maps.Keys(r.files)) {
		if !r.found[test] {
			out = append(out, fmt.Sprintf("the registers of script/testparity record %s, and no test file holds it", test))
		}
	}
	return out
}
