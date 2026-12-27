// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// handWritten are the packages below cluster/custom this generator does not
// write.
var handWritten = map[string]bool{"unittesting": true}

// TestCustomPackagesAreCurrent: every generated file below cluster/custom is
// what parity/custom.json gives, the index included, and there is no package
// of a cluster the snapshot does not have.
func TestCustomPackagesAreCurrent(t *testing.T) {
	t.Parallel()
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	custom, err := loadCustom(filepath.Join(root, customPath), testSnapshot(t))
	if err != nil {
		t.Fatal(err)
	}
	outs, err := generateCustom(custom)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, customOutDir)
	generated := map[string]bool{}
	for _, o := range outs {
		generated[o.Package] = true
		for file, want := range o.files() {
			path := filepath.Join(dir, o.Package, file)
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s is stale: run go run ./script/clustergen", path)
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && !generated[e.Name()] && !handWritten[e.Name()] {
			t.Errorf("%s has no entry in %s: remove it", filepath.Join(dir, e.Name()), customPath)
		}
	}
}

// customOf is a custom snapshot of one entry whose cluster has the given
// members beside its id, name and origin.
func customOf(t *testing.T, members string) (*snapshot, error) {
	t.Helper()
	return parseCustom([]byte(`{"sources":[{"name":"p","commit":"0123456789"}],
		"clusters":[{"id":1,"name":"Rendered","origin":"definition"},
		            {"id":305397761,"name":"SomeCluster","origin":"extract"`+members+`}]}`), testSnapshot(t))
}

const customSource = `,"source":{"name":"p","path":"a.ts","lines":"1-2"}`

// TestCustomClusterStatesWhatItsSourceStates: an unstated revision, priority
// and conformance stay unstated, an attribute id with a vendor's prefix is no
// global, and the package registers nothing and serves nothing.
func TestCustomClusterStatesWhatItsSourceStates(t *testing.T) {
	t.Parallel()
	s, err := customOf(t, `,
		"attributes":[{"id":305332224,"name":"level","effective":{"type":"uint8","metatype":"integer","primitive":"uint8"}},
		              {"id":65533,"name":"clusterRevision","effective":{"type":"uint16","metatype":"integer","primitive":"uint16"}}],
		"events":[{"id":0,"name":"seen","effective":{"fields":[]}}]`+customSource)
	if err != nil {
		t.Fatal(err)
	}
	o, err := generate(s, "SomeCluster")
	if err != nil {
		t.Fatal(err)
	}
	if o.Package != "some" || len(o.files()) != 2 {
		t.Errorf("package %q with %d files, want some with a definition and its test", o.Package, len(o.files()))
	}
	src := string(o.Source)
	for _, want := range []string{
		"= 0 // the source states none", "= 0x12330000 // uint8\n", "EventSeen datatype.EventID = 0x00\n",
		"Priority: spec.PriorityUnstated", "without a stated revision", "(a.ts:" + "1-2 at 0123456)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the source lacks %q:\n%s", want, src)
		}
	}
	for _, not := range []string{"func init", "ClusterRevision", "PriorityInfo", "PriorityDebug"} {
		if strings.Contains(src, not) {
			t.Errorf("the source has %q", not)
		}
	}
}

// TestCustomSnapshotRefusals: an entry that cannot say where it comes from
// generates nothing.
func TestCustomSnapshotRefusals(t *testing.T) {
	t.Parallel()
	for want, members := range map[string]string{
		"names no source":  ``,
		"states no commit": `,"source":{"name":"q"}`,
	} {
		if _, err := customOf(t, members); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	for _, raw := range []string{`{`, `{"clusters":[1]}`, `{"clusters":[]}`} {
		if _, err := parseCustom([]byte(raw), testSnapshot(t)); err == nil {
			t.Errorf("%s was read", raw)
		}
	}
	if _, err := loadCustom(filepath.Join(t.TempDir(), "none.json"), nil); err == nil {
		t.Error("a missing snapshot was read")
	}
}
