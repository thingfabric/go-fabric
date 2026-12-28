// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/script/schemaconst"
)

// TestConformanceOpsAreTheSchemas holds the compiled table to the constants of
// package schema, both ways.
func TestConformanceOpsAreTheSchemas(t *testing.T) {
	t.Parallel()
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	want, err := schemaconst.Of(filepath.Join(root, "schema", "conformance.go"), "ConformanceOp")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for op, name := range conformanceOps {
		got[string(op)] = name
	}
	if !maps.Equal(got, want) {
		t.Errorf("the table is %v, the constants are %v", got, want)
	}
}

// TestModelsClustersHaveTheForm: the form a host's cluster is held to is that
// of the clusters of parity/schema.json, which the documentation names as the
// example, so every one of them passes.
func TestModelsClustersHaveTheForm(t *testing.T) {
	t.Parallel()
	var model struct {
		Clusters json.RawMessage `json:"clusters"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &model); err != nil {
		t.Fatal(err)
	}
	if err := listOf("cluster", clusterForm, byID)("clusters", model.Clusters); err != nil {
		t.Error(err)
	}
}

// brokenSnapshots are snapshots of one mistake each and what the refusal says.
// The cluster entries stand in "clusters", the others in "extensions" with the
// id and name of OnOff.
var brokenSnapshots = []struct{ name, cluster, extension, want string }{
	{"a cluster without an id", `{"name":"A"` + customSource + `}`, "", "cluster A: states no id"},
	{"a cluster without a name", `{"id":4294048801` + customSource + `}`, "", "cluster number 1: states no name"},
	{"an unknown key", acme(`"atributes":[]`), "", `cluster Acme: no key "atributes" belongs here`},
	{"a key in capitals", acme(`"Attributes":[]`), "", `no key "Attributes"`},
	{"a null cluster", `null`, "", "cluster number 1: want an object, not null"},
	{"a null list", acme(`"events":null`), "", "cluster Acme: events: want a list, not null"},
	{"a null attribute", acme(`"attributes":[null]`), "", "cluster Acme: attribute number 1: want an object, not null"},
	{"a null datatype", acme(`"datatypes":[null]`), "", "datatype number 1: want an object"},
	{"a null feature", acme(`"features":[null]`), "", "feature number 1: want an object"},
	{"a null field", acme(`"commands":[{"id":0,"name":"go","effective":{"direction":"request","fields":[null]}}]`), "", "command go: effective: field number 1: want an object"},
	{"a null id", acme(`"events":[{"id":null,"name":"seen","effective":{}}]`), "", "event seen: id: want a number"},
	{"an id of 33 bits", acme(`"events":[{"id":4294967296,"name":"seen","effective":{}}]`), "", "event seen: id: want a number"},
	{"an attribute without an id", acme(`"attributes":[{"name":"level","effective":{}}]`), "", "attribute level: states no id"},
	{"an element without a resolved layer", acme(`"attributes":[{"id":1,"name":"level"}]`), "", "attribute level: states no effective"},
	{"a command without a direction", acme(`"commands":[{"id":0,"name":"go","effective":{}}]`), "", "command go: effective: states no direction"},
	{"an unknown direction", acme(`"commands":[{"id":0,"name":"go","effective":{"direction":"up"}}]`), "", "want request or response"},
	{"an unknown quality", acme(`"attributes":[{"id":1,"name":"level","effective":{"quality":{"nulable":true}}}]`), "", `attribute level: effective: quality: no key "nulable"`},
	{"two attributes of one id", acme(`"attributes":[{"id":1,"name":"a","effective":{}},{"id":1,"name":"b","effective":{}}]`), "", "cluster Acme: attribute a and b have the id 0x0001"},
	{"two events of one id", acme(`"events":[{"id":1,"name":"a","effective":{}},{"id":1,"name":"b","effective":{}}]`), "", "event a and b have the id 0x0001"},
	{"two commands of one id and direction", acme(`"commands":[{"id":0,"name":"a","effective":{"direction":"request"}},{"id":0,"name":"b","effective":{"direction":"request"}}]`), "", "command a and b have the id 0x0000 as a request"},
	{"two features of one bit", acme(`"features":[{"bit":1,"name":"A"},{"bit":1,"name":"B"}]`), "", "feature A and B have the bit 1"},
	{"two datatypes of one name", acme(`"datatypes":[{"name":"S","metatype":"object"},{"name":"S","metatype":"object"}]`), "", "datatype S and S have the name S"},
	{"two fields of one id", acme(structOf(`{"id":0,"name":"a","metatype":"boolean"},{"id":0,"name":"b","metatype":"boolean"}`)), "", "datatype S: field a and b have the id 0x0000"},
	{"a field without an id", acme(structOf(`{"name":"a","metatype":"boolean"}`)), "", "datatype S: field a: states no id"},
	{"a field without a type", acme(structOf(`{"id":0,"name":"a"}`)), "", "datatype S: field a: states no metatype"},
	{"a value without an id", acme(`"datatypes":[{"name":"E","metatype":"enum","primitive":"uint8","fields":[{"name":"off"}]}]`), "", "datatype E: value off: states no id"},
	{"a struct that holds itself", acme(structOf(`{"id":0,"name":"next","type":"S","metatype":"object"}`)), "", "struct S holds itself"},
	{"a struct that holds a list of itself", acme(structOf(`{"id":0,"name":"all","type":"list","metatype":"array","entry":{"type":"S","metatype":"object"}}`)), "", "struct S holds itself"},
	{"a package main", acmeAs("Main", ``), "", "Main: a package main cannot be imported"},
	{"a package internal", acmeAs("InternalCluster", ``), "", "a package internal cannot be imported"},
	{"a package of the name of an import", acmeAs("Spec", ``), "", "Spec: a package spec has the name the generated files import"},
	{"a package outside ASCII", acmeAs("Größe", ``), "", `"größe" is no package name`},
	{"an extension with events", "", `"events":[{"id":4294049793,"name":"seen","effective":{}}]`, `extension OnOff: no key "events" belongs here`},
	{"an extension with an id of the standard", "", `"attributes":[{"id":3,"name":"mine","effective":{"metatype":"boolean"}}]`, "attribute mine (0x00000003) has no vendor's prefix"},
	{"an extension with an attribute of the model", "", `"attributes":[{"id":0,"name":"mine","effective":{"metatype":"boolean"}}]`, "the extension of OnOff: attribute mine (0x00000000) is one of the Matter model's"},
	{"an extension with a command of the model", "", `"commands":[{"id":2,"name":"flip","effective":{"direction":"request"}}]`, "command flip (0x00000002) is one of the Matter model's"},
	{"an extension with an illegal attribute id", "", `"attributes":[{"id":4294070272,"name":"mine","effective":{"metatype":"boolean"}}]`, "attribute mine (0xFFF25000) has no legal id"},
	{"an extension with an illegal command id", "", `"commands":[{"id":4294050048,"name":"go","effective":{"direction":"request"}}]`, "command go (0xFFF20100) has no legal id"},
	{"an extension with two of one id", "", `"attributes":[{"id":4294049793,"name":"a","effective":{"metatype":"boolean"}},{"id":4294049793,"name":"b","effective":{"metatype":"boolean"}}]`, "extension OnOff: attribute a and b have the id 0xFFF20001"},
}

// acme is a cluster entry with the given members, structOf a list of datatypes
// with a struct S of the given fields.
func acme(members string) string { return acmeAs("Acme", members) }

func acmeAs(name, members string) string {
	if members != "" {
		members = "," + members
	}
	return `{"id":4294048801,"name":"` + name + `"` + customSource + members + `}`
}

func structOf(fields string) string {
	return `"datatypes":[{"name":"S","metatype":"object","fields":[` + fields + `]}]`
}

// TestBrokenSnapshots: a run on each fails with a message that names the entry,
// and writes nothing.
func TestBrokenSnapshots(t *testing.T) {
	t.Parallel()
	for _, tc := range brokenSnapshots {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			extension := ""
			if tc.extension != "" {
				extension = `{"id":6,"name":"OnOff"` + customSource + "," + tc.extension + `}`
			}
			file := filepath.Join(dir, "custom.json")
			content := `{"sources":[{"name":"p","commit":"0123456789"}],"clusters":[` + tc.cluster + `],"extensions":[` + extension + `]}`
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "out")
			err := run([]string{"-custom", file, "-import", "example.org/host/clusters", "-out", out}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want %q", err, tc.want)
			}
			if _, err := os.Stat(out); err == nil {
				t.Error("the run wrote something")
			}
		})
	}
}

// TestForeignFileStays: a file in the place of a generated one that this
// program did not write is refused, by name, before the first file is written,
// and one it wrote is replaced.
func TestForeignFileStays(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, sub := range []string{"acmelamp", "onoffextension"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	foreign, old := filepath.Join(dir, "onoffextension", definitionFile), filepath.Join(dir, "acmelamp", definitionFile)
	for file, content := range map[string]string{
		foreign: "// Generated by hand, not by thingfabric.dev/go-fabric/script/clustergen.\npackage onoffextension\n",
		old:     "// Code generated by " + toolPath + " from older.json. DO NOT EDIT.\n\npackage acmelamp\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() []string {
		t.Helper()
		var names []string
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				names = append(names, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	before, err := os.ReadFile(old) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	if err := run(hostArgs(dir), io.Discard); err == nil || !strings.Contains(err.Error(), foreign+" was not generated by this program") || strings.Contains(err.Error(), old) {
		t.Errorf("a foreign file: %v", err)
	}
	after, err := os.ReadFile(old) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) || len(files()) != 2 {
		t.Errorf("the refused run wrote: %v", files())
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	if err := run(hostArgs(dir), io.Discard); err != nil {
		t.Error(err)
	}
	if err := run(append(hostArgs(dir), "-check"), io.Discard); err != nil {
		t.Error(err)
	}
}

// TestCheckListsSorted: the files that differ are listed by their paths in
// order, whatever the order of the entries.
func TestCheckListsSorted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for range 5 {
		err := run(append(hostArgs(dir), "-check"), io.Discard)
		if err == nil {
			t.Fatal("an empty directory was up to date")
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != 5 || !slices.IsSorted(lines) {
			t.Fatalf("not five lines in order:\n%s", err)
		}
	}
}
