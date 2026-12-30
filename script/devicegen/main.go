// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Command devicegen generates the device layer's device types from the
// resolved layer of parity/schema.json (the matter.js model extract): one
// file per device type in scope under device/, holding the type's id,
// its [device.Type] in each Matter version with the cluster requirements
// matter.js's generator derives, a constructor and the typed accessors of its default
// servers — plus device/types_gen.go, the registry of every generated
// type, device/types_gen_test.go, which calls every constructor and
// accessor, device/doc_gen.go, the package doc with the lists of typed
// cluster packages and device types, docs/reference/device-types.md, the
// requirement tables of every type (docs.go). The device-type name is
// schema.VersionProfile.DeviceTypeName's; the module keeps no second label table.
//
// It reads the snapshot of each served Matter version (script/versioninput),
// ascending, and names none itself (versions.go): a device type is one Go
// type and one constructor, and one complete requirement literal per version,
// written once for versions that state it alike.
//
// Its counterpart is matter.js support/codegen/src/endpoints: matter.js
// generates packages/node/src/devices and packages/node/src/endpoints from
// the model (EndpointFile.ts, RequirementGenerator.ts,
// ClusterRequirements.ts); so does this module. See
// docs/adr/0018-device-layer-and-node-facade.md.
//
// Usage, from the module root (make generate-matter-schema runs it after
// clustergen, whose committed definitions it references):
//
//	go run ./script/devicegen            # regenerate device/*_gen.go
//	go run ./script/devicegen -out DIR   # into DIR instead (the reference
//	                                     # page too)
//
// The committed set is the device types in scope (committed in
// devicetypes.go): every snapshot device type, 91/91. excluded, empty
// now, is where a snapshot device type taken out of scope is listed with
// its reason.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"

	"thingfabric.dev/go-fabric/script/versioninput"
)

const (
	outDir  = "device"
	specDir = "cluster/spec"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "devicegen:", err)
		os.Exit(1)
	}
}

// run is main without the process: it parses args, generates and writes.
func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("devicegen", flag.ContinueOnError)
	fs.SetOutput(stdout)
	out := fs.String("out", "", "output directory (default: device of this module)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	inputs, err := versioninput.Read(root)
	if err != nil {
		return err
	}
	g, err := newVersions(root, inputs)
	if err != nil {
		return err
	}
	dir := *out
	if dir == "" {
		dir = filepath.Join(root, outDir)
	}
	files, err := g.all(committed)
	if err != nil {
		return err
	}
	ref, err := g.generateReference(committed)
	if err != nil {
		return err
	}
	rdir := filepath.Join(root, referenceDir)
	if *out != "" {
		rdir = *out
	}
	if err := writeAll(stdout, dir, files...); err != nil {
		return err
	}
	if err := writeAll(stdout, rdir, ref); err != nil || *out != "" {
		return err
	}
	list, err := previewAPI(root, inputs, files)
	if err != nil {
		return err
	}
	return writeAll(stdout, filepath.Join(root, versioninput.PreviewAPIDir), list)
}

// previewAPI is the list of the exported identifiers of files, the files of
// inputs, that only a preview version has.
func previewAPI(root string, inputs []versioninput.Input, files []*output) (*output, error) {
	g, err := newVersions(root, versioninput.WithoutPreviews(inputs))
	if err != nil {
		return nil, err
	}
	// The packages of the clusters a preview adds are none of the released
	// versions'.
	known := map[string]bool{}
	for _, v := range g {
		for _, c := range v.snap.Clusters {
			known[packageName(c.Name)] = true
		}
	}
	maps.DeleteFunc(g[0].defs, func(pkg string, _ bool) bool { return !known[pkg] })
	released, err := g.api(committed)
	if err != nil {
		return nil, err
	}
	var by [2]map[string][]byte
	for i, list := range [][]*output{files, released} {
		by[i] = map[string][]byte{}
		for _, o := range list {
			by[i][outDir+"/"+o.File] = o.Source
		}
	}
	text, err := versioninput.PreviewAPI("script/devicegen", by[0], by[1])
	return &output{File: "devices.txt", Source: text}, err
}

// writeAll creates dir and writes every file into it, naming each one it
// changed on stdout.
func writeAll(stdout io.Writer, dir string, files ...*output) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for _, o := range files {
		changed, err := write(dir, o)
		if err != nil {
			return err
		}
		if changed {
			_, _ = fmt.Fprintf(stdout, "wrote %s\n", filepath.Join(dir, o.File))
		}
	}
	return nil
}

// newVersions parses the versions' snapshots and notes which cluster
// definitions are committed under cluster/spec.
func newVersions(root string, inputs []versioninput.Input) (versions, error) {
	defs := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(root, specDir))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// A package with a generated server (server_gen.go): its Declare,
		// State, Patch and Server. A definition-only package (state_gen.go,
		// a cluster a hand-written core server serves, ADR 0013 amendment
		// of 2026-10-25) is no typed package of a device.
		if _, err := os.Stat(filepath.Join(root, specDir, e.Name(), "server_gen.go")); err == nil {
			defs[e.Name()] = true
		}
	}
	out := make(versions, 0, len(inputs))
	for _, in := range inputs {
		snap, err := parseSnapshot(in.Snapshot)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", in.Name, err)
		}
		out = append(out, &generator{line: in.Line, source: in.Name, overlay: in.Overlay, snap: snap, defs: defs})
	}
	return out, nil
}

// all generates every file of the named device types.
func (v versions) all(names []string) ([]*output, error) {
	files, err := v.api(names)
	if err != nil {
		return nil, err
	}
	fills, err := v.generateConfigFills()
	if err != nil {
		return nil, err
	}
	return append(files, fills), nil
}

// api generates the files of the named device types that export an
// identifier: all but the config fills, whose table names attributes a
// released version need not have.
func (v versions) api(names []string) ([]*output, error) {
	var files []*output
	for _, name := range names {
		o, err := v.generate(name)
		if err != nil {
			return nil, err
		}
		files = append(files, o)
	}
	reg, err := v.generateRegistry(names)
	if err != nil {
		return nil, err
	}
	test, err := v.generateTest(names)
	if err != nil {
		return nil, err
	}
	doc, err := v.generatePackageDoc(names)
	if err != nil {
		return nil, err
	}
	hosts, err := v.generateHostServers()
	if err != nil {
		return nil, err
	}
	return append(files, reg, test, doc, hosts), nil
}

// write puts one file in place, touching it only when its content changed.
func write(dir string, o *output) (changed bool, err error) {
	path := filepath.Join(dir, o.File)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, o.Source) { //nolint:gosec // a path below the output directory this tool writes
		return false, nil
	}
	if err := writeAtomic(path, o.Source); err != nil {
		return false, err
	}
	return true, nil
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
			return "", fmt.Errorf("no go.mod above %s", file)
		}
		dir = parent
	}
}
