// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command zapextract writes the overlay of a Matter version in preview,
// parity/preview/<version>.json, from connectedhomeip's ZAP XML at a commit and
// the hand-kept lists beside it (ADR 0039 decision 7). `make
// generate-preview-overlay` runs it; internal/chipdm holds the result to the
// checkout and to the cross-check.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/parity/preview"
	"thingfabric.dev/go-fabric/script/zapextract/zap"
)

func main() {
	root := flag.String("chip", "", "connectedhomeip checkout")
	commit := flag.String("commit", "", "commit the XML is read at")
	version := flag.String("version", "", "Matter version of the overlay")
	dir := flag.String("dir", "parity/preview", "directory of the overlays")
	flag.Parse()
	if err := run(*root, *commit, *version, *dir); err != nil {
		fmt.Fprintln(os.Stderr, "zapextract:", err)
		os.Exit(1)
	}
}

// run writes the overlay only when it merges with the fills into a snapshot.
func run(root, commit, version, dir string) error {
	if root == "" || commit == "" || version == "" {
		return errors.New("-chip, -commit and -version are required")
	}
	res, err := zap.Generate(root, commit, version)
	if err != nil {
		return err
	}
	data, err := preview.Encode(res.Overlay)
	if err != nil {
		return err
	}
	fills, err := os.ReadFile(filepath.Join(dir, version+".fills.json")) //nolint:gosec // a repository file
	if err != nil {
		return err
	}
	if _, err := preview.Merge(parity.SchemaJSON(), data, fills); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, version+".json"), data, 0o644) //nolint:gosec // a committed file
}
