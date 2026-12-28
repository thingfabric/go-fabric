// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Command clustergen generates cluster definitions from the resolved layer
// of parity/schema.json (the matter.js model extract): one package per
// cluster under cluster/spec/, holding the cluster's ids, typed enums,
// bitmaps and structs with their TLV codecs, the command and event
// payloads, the spec.Cluster definition the cluster/spec runtime works from,
// and a generated test that holds the definition against the snapshot and
// round-trips every codec.
//
// Its counterpart is matter.js support/codegen: matter.js generates its
// cluster types (packages/types/src/clusters) from the model and writes its
// behaviors by hand; so does this module. See
// docs/adr/0013-generated-cluster-definitions.md.
//
// Usage, from the module root (make generate-matter-schema runs it):
//
//	go run ./script/clustergen            # regenerate the committed clusters
//	go run ./script/clustergen -all -out DIR
//	                                      # every cluster into DIR
//
// A host that brings the definitions of clusters outside the Matter model
// generates them with the same program, from a snapshot of its own
// (docs/reference/custom-clusters.md), as a tool of its go.mod:
//
//	go get -tool thingfabric.dev/go-fabric/script/clustergen
//	go tool clustergen -custom custom.json -out clusters -import example.org/host/clusters -header header.txt
//	                                      # one package per entry below clusters, and package clusters, their list
//	go tool clustergen -check …           # the same arguments: fail when a file differs, write nothing
//
// The committed set is every cluster of the snapshot (committed and
// definitionOnly in clusters.go): a definition and a generated server for
// each, a definition and a typed state only for a cluster a hand-written
// server of this module serves (ADR 0013, amendment of 2026-10-25).
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

const (
	snapshotPath = "parity/schema.json"
	outDir       = "cluster/spec"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "clustergen:", err)
		os.Exit(1)
	}
}

// run is main without the process: it parses args, generates and writes.
func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("clustergen", flag.ContinueOnError)
	fs.SetOutput(stdout)
	all := fs.Bool("all", false, "generate every cluster in the snapshot")
	out := fs.String("out", "", "output directory (default: cluster/spec of this module)")
	var host hostRun
	host.flags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if host.snapshot != "" {
		if *all {
			return errors.New("-all is for the clusters of the matter.js model, not with -custom")
		}
		host.out = *out
		return host.run(stdout)
	}
	if host.importPath != "" || host.header != "" || host.check {
		return errors.New("-import, -header and -check belong to -custom")
	}
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	snap, err := loadSnapshot(filepath.Join(root, snapshotPath))
	if err != nil {
		return err
	}
	dir := *out
	if dir == "" {
		dir = filepath.Join(root, outDir)
	}
	names := slices.Concat(committed, definitionOnly)
	if *all {
		names = sortedClusterNames(snap)
	}
	return emit(stdout, dir, snap, names)
}

// emit generates the named clusters and writes their packages into dir.
// Every cluster is generated before the first file is written, as
// devicegen does: a cluster that fails leaves the tree as it was, not the
// clusters before it regenerated and the rest stale.
func emit(stdout io.Writer, dir string, snap *snapshot, names []string) error {
	outs := make([]*output, 0, len(names))
	for _, name := range names {
		o, err := generate(snap, name)
		if err != nil {
			return err
		}
		outs = append(outs, o)
	}
	return writeAll(stdout, dir, outs)
}

// writeAll writes the packages of outs into dir.
func writeAll(stdout io.Writer, dir string, outs []*output) error {
	for _, o := range outs {
		changed, err := write(dir, o)
		if err != nil {
			return err
		}
		if changed {
			_, _ = fmt.Fprintf(stdout, "wrote %s\n", filepath.Join(dir, o.Package))
		}
	}
	return nil
}

// write puts one package's files in place, touching only files whose
// content changed.
func write(dir string, o *output) (changed bool, err error) {
	pkgDir := filepath.Join(dir, o.Package)
	if err := os.MkdirAll(pkgDir, 0o750); err != nil {
		return false, err
	}
	for name, content := range o.files() {
		path := filepath.Join(pkgDir, name)
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, content) { //nolint:gosec // a path below the output directory this tool writes

			continue
		}
		if err := writeAtomic(path, content); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// writeAtomic replaces path with content through a temporary file beside
// it and a rename, so an interrupted write leaves the old file or the new
// one, never a truncated one. The file keeps the mode of the one it
// replaces, 0o644 for a new one.
func writeAtomic(path string, content []byte) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), mode)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// moduleRoot returns the directory holding this module's go.mod, found from
// this source file so `go generate` and a run from the root agree.
func moduleRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("runtime.Caller failed: cannot locate the module root")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above %s: the program reads files of its own module, so it runs where that is and is not built with -trimpath", file)
		}
		dir = parent
	}
}
