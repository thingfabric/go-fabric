// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command surfacecheck regenerates the surface snapshot: what a controller
// sees of the reference daemon (examples/reference-bridge), composed with
// its default flags and the surface policies of its Matter version alone (ADR 0030), at
// each version the module serves. It
// builds the daemon, runs it with --dump-surface and writes
//
//   - script/surfacecheck/surface.json — the daemon's surface report as
//     --dump-surface prints it: the assembled effective surface of the
//     root, the Aggregator and every endpoint (the clusters the endpoint
//     assembler mounts included), the policies' digest and every
//     decision;
//   - script/surfacecheck/summary.md — the digests, the endpoint and
//     cluster counts, and the clusters per endpoint;
//   - script/surfacecheck/surface-1.7.json and summary-1.7.md — the same of
//     the daemon started with --matter-version 1.7.
//
// `make surface` runs it from the module root; `make surface-check`
// regenerates and fails when one of the files moved. The snapshot is the
// ratchet: every change of what the daemon serves is a review diff in the
// pull request that causes it.
package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/surface"
)

// dir is the snapshot's directory, relative to the module root.
const dir = "script/surfacecheck"

// snapshot is the daemon's surface at one Matter version.
type snapshot struct {
	version surface.Version
	// args are the daemon's flags besides --dump-surface.
	args []string
	// suffix ends the names of the version's files; empty for the version the
	// daemon serves without --matter-version.
	suffix string
}

// snapshots has one entry per version the module serves
// (TestEveryVersionHasASnapshot).
var snapshots = []snapshot{
	{version: surface.Matter16},
	{version: surface.Matter17, args: []string{"--matter-version", string(surface.Matter17)}, suffix: "-1.7"},
}

func (s snapshot) surfaceFile() string { return "surface" + s.suffix + ".json" }
func (s snapshot) summaryFile() string { return "summary" + s.suffix + ".md" }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "surfacecheck:", err)
		os.Exit(1)
	}
}

func run() error {
	scratch, err := os.MkdirTemp("", "surfacecheck-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	goTool := os.Getenv("GO")
	if goTool == "" {
		goTool = "go"
	}
	bin := filepath.Join(scratch, "reference-bridge")
	build := exec.CommandContext(context.Background(), goTool, "build", "-o", bin, "./examples/reference-bridge") //nolint:gosec // G204: the go tool the Makefile names
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("build the reference daemon: %w", err)
	}
	for _, snap := range snapshots {
		if err := snap.write(bin, scratch); err != nil {
			return fmt.Errorf("matter %s: %w", snap.version, err)
		}
	}
	return nil
}

// write runs the daemon bin with the snapshot's flags and writes its files.
func (s snapshot) write(bin, scratch string) error {
	// Run in the scratch directory: the dump opens no store, and nothing
	// it might write lands in the tree.
	dump := exec.CommandContext(context.Background(), bin, append([]string{"--dump-surface"}, s.args...)...) //nolint:gosec // G204: the binary run built
	dump.Dir = scratch
	dump.Stderr = os.Stderr
	out, err := dump.Output()
	if err != nil {
		return fmt.Errorf("reference-bridge --dump-surface: %w", err)
	}
	var rep surface.Report
	if err := json.Unmarshal(out, &rep); err != nil {
		return fmt.Errorf("the dump does not parse: %w", err)
	}
	if rep.Version != s.version {
		return fmt.Errorf("the daemon serves %s", rep.Version)
	}
	if err := os.WriteFile(filepath.Join(dir, s.surfaceFile()), out, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, s.summaryFile()), s.summary(rep), 0o600)
}

// summary renders the human-readable side of the snapshot.
func (s snapshot) summary(rep surface.Report) []byte {
	eff := rep.Effective
	all := append([]surface.Endpoint{eff.Root}, eff.Endpoints...)
	clusters := 0
	for _, ep := range all {
		clusters += len(ep.Clusters)
	}
	digest := eff.Digest()
	var b bytes.Buffer
	b.WriteString("# Surface snapshot summary\n\n")
	command := strings.Join(append([]string{"examples/reference-bridge --dump-surface"}, s.args...), " ")
	fmt.Fprintf(&b, "What a controller sees of the reference daemon (`%s`,\n", command)
	b.WriteString("default flags, surface policies of its Matter version alone). `make surface` regenerates it; `make surface-check`\n")
	b.WriteString("fails when it moved. It is the assembled topology: the clusters the endpoint assembler mounts on a\n")
	b.WriteString("bridged endpoint (Descriptor, BridgedDeviceBasicInformation, Identify, Groups, ScenesManagement,\n")
	b.WriteString("Binding) and the BridgedNode device type are part of it.\n")
	b.WriteString("The effective surface digest is the SHA-256 of the canonical JSON — every id a 0x hex string —\n")
	b.WriteString("without endpoint numbers, so a change of that encoding moves it as well.\n\n")
	b.WriteString("| Metric | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| %s | `%s` |\n", digestLabel, hex.EncodeToString(digest[:]))
	fmt.Fprintf(&b, "| Policies digest | `%s` |\n", hex.EncodeToString(rep.Policies[:]))
	fmt.Fprintf(&b, "| Specification level | %s |\n", rep.Level)
	fmt.Fprintf(&b, "| Endpoints (the root included) | %d |\n", len(all))
	fmt.Fprintf(&b, "| Clusters | %d |\n", clusters)
	fmt.Fprintf(&b, "| Decisions | %d |\n", len(rep.Decisions))
	fmt.Fprintf(&b, "| Withheld | %d |\n\n", len(rep.Withheld))
	b.WriteString("## Clusters per endpoint\n\n| Endpoint | Device types | Clusters |\n|---|---|---|\n")
	for _, ep := range all {
		key := "`" + ep.Key + "`"
		if ep.Key == "" {
			key = "(root)"
		}
		types := make([]string, 0, len(ep.DeviceTypes))
		for _, dt := range ep.DeviceTypes {
			types = append(types, fmt.Sprintf("0x%04X r%d", dt.ID, dt.Revision))
		}
		fmt.Fprintf(&b, "| %s | %s | %d |\n", key, strings.Join(types, ", "), len(ep.Clusters))
	}
	if len(rep.Withheld) > 0 {
		b.WriteString("\n## Withheld\n\n")
		for _, el := range rep.Withheld {
			fmt.Fprintf(&b, "- %s\n", el)
		}
	}
	return b.Bytes()
}

// digestLabel names the summary row that states the effective surface's
// digest; surface_test.go reads it back.
const digestLabel = "Effective surface digest"
