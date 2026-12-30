// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strconv"

	"thingfabric.dev/go-fabric/parity/preview"
)

// revisionsFile states the revisions connectedhomeip builds with.
const revisionsFile = "src/app/SpecificationDefinedRevisions.h"

// Revisions reads a version's revisions out of the checkout. The file states one
// version; another than the asked one is an error.
func Revisions(root, commit, version string) (preview.Matter, error) {
	data, err := Show(root, commit, revisionsFile)
	if err != nil {
		return preview.Matter{}, err
	}
	return parseRevisions(data, version)
}

func parseRevisions(data []byte, version string) (preview.Matter, error) {
	m := preview.Matter{Revision: version, Sources: preview.Sources{"revision": "derived:specificationVersion"}}
	if !isApache(data) {
		return m, fmt.Errorf("%s: no Apache-2.0 notice in its head", revisionsFile)
	}
	read := func(constant, aspect string) (uint64, error) {
		at := regexp.MustCompile(`\b` + constant + `\s*=\s*(\w+);`).FindSubmatchIndex(data)
		if at == nil {
			return 0, fmt.Errorf("%s: no %s", revisionsFile, constant)
		}
		m.Sources[aspect] = fmt.Sprintf("%s:%s:%d", "file", revisionsFile, bytes.Count(data[:at[0]], []byte("\n"))+1)
		v, err := strconv.ParseUint(string(data[at[2]:at[3]]), 0, 32)
		if err != nil || v > math.MaxInt32 {
			return 0, fmt.Errorf("%s: %s is no revision: %s", revisionsFile, constant, data[at[2]:at[3]])
		}
		return v, nil
	}
	spec, err := read("kSpecificationVersion", "specificationVersion")
	if err != nil {
		return m, err
	}
	im, err := read("kInteractionModelRevision", "interactionModelRevision")
	if err != nil {
		return m, err
	}
	dm, err := read("kDataModelRevision", "dataModelRevision")
	if err != nil {
		return m, err
	}
	m.SpecificationVersion, m.InteractionModelRevision, m.DataModelRevision = uint32(spec), int(im), int(dm) //nolint:gosec // parsed as 32 bits
	if got := fmt.Sprintf("%d.%d", spec>>24, spec>>16&0xFF); got != version {
		return m, fmt.Errorf("%s states Matter %s, not %s", revisionsFile, got, version)
	}
	return m, nil
}
