// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CHIPFile lists, for every file with portions of connectedhomeip, the
// source files and the copyright years their headers state together.
const CHIPFile = "script/headercheck/chip.tsv"

// CHIPRow is one row of [CHIPFile].
type CHIPRow struct {
	// Years is a year or a range, "" when no source file states one.
	Years string
	Files []string
}

// CHIPSources is the read [CHIPFile], by path.
type CHIPSources map[string]CHIPRow

func (c CHIPSources) paths() []string { return slices.Sorted(maps.Keys(c)) }

// ReadCHIPSources reads the list of the module at root.
func ReadCHIPSources(root string) (CHIPSources, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(CHIPFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseCHIPSources(string(raw))
}

var yearSpan = regexp.MustCompile(`^(\d{4}(-\d{4})?|none)$`)

// ParseCHIPSources reads rows of path, years ("none" when the source files
// state none) and the source files, separated by commas; the three are
// separated by tabs.
func ParseCHIPSources(text string) (CHIPSources, error) {
	out := CHIPSources{}
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || !yearSpan.MatchString(cols[1]) || cols[2] == "" {
			return nil, fmt.Errorf("%s:%d: want path, years and source files, separated by tabs", CHIPFile, i+1)
		}
		if _, ok := out[cols[0]]; ok {
			return nil, fmt.Errorf("%s:%d: %s is there twice", CHIPFile, i+1, cols[0])
		}
		out[cols[0]] = CHIPRow{Years: strings.TrimSuffix(cols[1], "none"), Files: strings.Split(cols[2], ",")}
	}
	return out, nil
}

// chipNotice is the copyright line of a connectedhomeip file, with a year,
// a range or several of them.
var (
	chipNotice = regexp.MustCompile(`Copyright \(c\) ([\d ,-]+) Project CHIP Authors`)
	year       = regexp.MustCompile(`\d{4}`)
)

// CHIPYears are the years, "" for none, the headers of the given source
// texts state together, from the first to the last.
func CHIPYears(texts []string) string {
	first, last := 0, 0
	for _, text := range texts {
		m := chipNotice.FindStringSubmatch(text[:min(len(text), 1000)])
		if m == nil {
			continue
		}
		for _, y := range year.FindAllString(m[1], -1) {
			n, err := strconv.Atoi(y)
			if err != nil {
				continue
			}
			if first == 0 || n < first {
				first = n
			}
			last = max(last, n)
		}
	}
	switch first {
	case 0:
		return ""
	case last:
		return strconv.Itoa(first)
	}
	return fmt.Sprintf("%d-%d", first, last)
}
