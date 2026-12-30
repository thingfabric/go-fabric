// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package schema_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The generator (script/generate_matter_schema.go, //go:build ignore) is
// built once and run over synthetic snapshots in a temporary tree (-root):
// the cases below hold forms parity/schema.json does not carry at the pin,
// which the snapshot tests beside this file therefore cannot reach.
var (
	generatorOnce sync.Once
	generatorBin  string
	generatorErr  error
)

func schemaGenerator(t *testing.T) string {
	t.Helper()
	generatorOnce.Do(func() {
		dir, err := os.MkdirTemp("", "schemagen-")
		if err != nil {
			generatorErr = err
			return
		}
		generatorBin = filepath.Join(dir, "generate_matter_schema")
		out, err := exec.Command("go", "build", "-o", generatorBin, "../script/generate_matter_schema.go").CombinedOutput() //nolint:gosec // G204: the go tool on the module's own generator
		if err != nil {
			generatorErr = err
			generatorBin = string(out)
		}
	})
	if generatorErr != nil {
		t.Fatalf("build the generator: %v\n%s", generatorErr, generatorBin)
	}
	return generatorBin
}

// synthSnapshot is a snapshot of one cluster (id 0x0006, "A") with the
// given attributes and commands, and one device type without requirements.
func synthSnapshot(attributes, commands string) string {
	return synthSnapshotFeatures(attributes, commands, ``)
}

// synthSnapshotFeatures is synthSnapshot with the cluster's features.
func synthSnapshotFeatures(attributes, commands, features string) string {
	return `{"matter":{"revision":"1.6.1","sourceCommit":"0123456789","specificationVersion":17170688,"dataModelRevision":21,"interactionModelRevision":12},
"clusters":[{"id":6,"name":"A","revision":1,"featureMap":0,"classification":"application",
  "attributes":[` + attributes + `],"commands":[` + commands + `],"events":[],"features":[` + features + `],"datatypes":[],"attributeOrder":[65533]}],
"deviceTypes":[{"id":256,"name":"D","classification":"simple","revision":1,"requirements":[],
  "effective":{"composition":"","base":"","conditions":[],"requirements":[]}}],
"baseDeviceTypes":[],"globalDatatypes":[],"definitions":[],"globalAttributeOrder":[65533]}`
}

// runGenerator writes snap into a fresh tree and runs the generator over
// it; it returns the tree and the generator's combined output.
func runGenerator(t *testing.T, snap string) (root, out string, err error) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "parity"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "parity", "schema.json"), []byte(snap), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := exec.Command(schemaGenerator(t), "-root", root, "-inputs", "parity/schema.json").CombinedOutput() //nolint:gosec // G204: the generator built above
	return root, string(b), err
}

func readGenerated(t *testing.T, root, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "schema", name)) //nolint:gosec // G304: the test's own tree
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tableRows returns the lines of the generated map var name.
func tableRows(src, name string) string {
	_, rest, ok := strings.Cut(src, "var "+name+" ")
	if !ok {
		return ""
	}
	head, _, _ := strings.Cut(rest, "\n")
	if strings.HasSuffix(head, "{}") {
		return "" // an empty map
	}
	body, _, _ := strings.Cut(rest, "\n}\n")
	return body
}

// TestGeneratorReadsTheEffectiveDirection: a derived cluster's override of
// a base command states no direction of its own (RvcOperationalState's
// Pause at the pin); its effective layer carries the inherited one. A
// timed or Large Message request command stated so enters the timed and
// Large Message tables as writeInvokeAccessFile's tables take it.
func TestGeneratorReadsTheEffectiveDirection(t *testing.T) {
	t.Parallel()
	root, out, err := runGenerator(t, synthSnapshot(``,
		`{"id":1,"name":"Pause","effective":{"direction":"request","access":{"timed":true,"writePriv":"O"},"quality":{"largeMessage":true}}}`))
	if err != nil {
		t.Fatalf("generator: %v\n%s", err, out)
	}
	if rows := tableRows(readGenerated(t, root, "timed_gen.go"), "timedInvokePaths"); !strings.Contains(rows, "0x01: {}, // Pause") {
		t.Errorf("timedInvokePaths lacks the override without a raw direction:\n%s", rows)
	}
	if rows := tableRows(readGenerated(t, root, "large_message_gen.go"), "largeMessageCommands"); !strings.Contains(rows, "0x01: {}, // Pause") {
		t.Errorf("largeMessageCommands lacks the override without a raw direction:\n%s", rows)
	}
}

// TestGeneratorRefusesARequestWithoutEffectiveLayer: a request command
// without an effective block has no access to generate the timed, Large
// Message or invoke tables from; the generation stops rather than leaving
// the command out.
func TestGeneratorRefusesARequestWithoutEffectiveLayer(t *testing.T) {
	t.Parallel()
	_, out, err := runGenerator(t, synthSnapshot(``, `{"id":1,"name":"Pause","direction":"request"}`))
	if err == nil || !strings.Contains(out, "without an effective block") {
		t.Fatalf("generator: %v, want a refusal of the request without an effective block\n%s", err, out)
	}
}

// TestGeneratorReadsTheEffectiveChangesOmitted: an attribute a derived
// cluster inherits carries no quality string of its own; its effective
// quality states changesOmitted, and the table reads that.
func TestGeneratorReadsTheEffectiveChangesOmitted(t *testing.T) {
	t.Parallel()
	root, out, err := runGenerator(t, synthSnapshot(
		`{"id":2,"name":"Inherited","effective":{"access":{"rw":"R","readPriv":"V"},"quality":{"changesOmitted":true}}}`, ``))
	if err != nil {
		t.Fatalf("generator: %v\n%s", err, out)
	}
	if rows := tableRows(readGenerated(t, root, "attribute_access_gen.go"), "changesOmittedAttributes"); !strings.Contains(rows, "0x0002: {}, // Inherited") {
		t.Errorf("changesOmittedAttributes lacks the inherited attribute:\n%s", rows)
	}
}

// TestGeneratorRefusesAFeatureWithoutAUsableBit: a feature without a bit,
// or with one outside the 32-bit FeatureMap, is refused rather than left
// out of clusterFeatures.
func TestGeneratorRefusesAFeatureWithoutAUsableBit(t *testing.T) {
	t.Parallel()
	for name, feature := range map[string]string{
		"no bit": `{"name":"F","effective":{"title":"Eff"}}`,
		"bit 32": `{"name":"F","bit":32,"effective":{"title":"Eff"}}`,
		"bit -1": `{"name":"F","bit":-1,"effective":{"title":"Eff"}}`,
	} {
		_, out, err := runGenerator(t, synthSnapshotFeatures(``, ``, feature))
		if err == nil || !strings.Contains(out, "A.F") {
			t.Errorf("%s: generator %v, want a refusal naming A.F\n%s", name, err, out)
		}
	}
	root, out, err := runGenerator(t, synthSnapshotFeatures(``, ``, `{"name":"F","bit":31,"effective":{"title":"Eff"}}`))
	if err != nil {
		t.Fatalf("bit 31: %v\n%s", err, out)
	}
	if rows := tableRows(readGenerated(t, root, "devicetype_requirements_gen.go"), "clusterFeatures"); !strings.Contains(rows, `{Name: "F", Bit: 31, Title: "Eff"}`) {
		t.Errorf("clusterFeatures lacks bit 31:\n%s", rows)
	}
}

// TestGeneratorWritesNothingWhenItFails: a generation that fails at a later
// table leaves every file as it was — none of the earlier tables is
// written. The snapshot fails at the attribute order, after the cluster,
// access, timed and invoke tables.
func TestGeneratorWritesNothingWhenItFails(t *testing.T) {
	t.Parallel()
	snap := strings.Replace(synthSnapshot(``, ``), `"globalAttributeOrder":[65533]`, `"globalAttributeOrder":[]`, 1)
	root := t.TempDir()
	for dir, files := range map[string]map[string]string{
		"parity": {"schema.json": snap},
		"schema": {"clusters.go": "old clusters\n"},
	} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o750); err != nil {
			t.Fatal(err)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(root, dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	out, err := exec.Command(schemaGenerator(t), "-root", root, "-inputs", "parity/schema.json").CombinedOutput() //nolint:gosec // G204: the generator built above
	if err == nil || !strings.Contains(string(out), "globalAttributeOrder") {
		t.Fatalf("generator: %v, want the attribute order's refusal\n%s", err, out)
	}
	entries, err := os.ReadDir(filepath.Join(root, "schema"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "clusters.go" {
		t.Errorf("schema/ holds %v after a failed run, want only the old clusters.go", names)
	}
	if got := readGenerated(t, root, "clusters.go"); got != "old clusters\n" {
		t.Errorf("clusters.go was rewritten by a failed run:\n%.200s", got)
	}
}

// TestGeneratorRefusesACommandWithoutADirection: a command whose raw and
// effective layers both state no direction is refused by every writer
// that selects request commands, not skipped — matter.js reads such a
// command as a request (CommandModel.ts:23-25 at 2fc8945be, isRequest is
// "not a response"), so skipping it would leave a timed request out of
// timedInvokePaths.
func TestGeneratorRefusesACommandWithoutADirection(t *testing.T) {
	t.Parallel()
	_, out, err := runGenerator(t, synthSnapshot(``,
		`{"id":1,"name":"Pause","effective":{"access":{"timed":true,"writePriv":"O"}}}`))
	if err == nil || !strings.Contains(out, "A.Pause") || !strings.Contains(out, "direction") {
		t.Fatalf("generator: %v, want a refusal of A.Pause's missing direction\n%s", err, out)
	}
}

// TestGeneratorStatesTheEnumsAndRefusesAnUnknownValue: a device or
// cluster classification and a conformance node type are stated as their
// schema constant; a value the generator does not know stops the
// generation rather than slipping through as a string. A declared
// condition becomes a Condition constant.
func TestGeneratorStatesTheEnumsAndRefusesAnUnknownValue(t *testing.T) {
	t.Parallel()
	base := synthSnapshot(``, ``)
	withCondition := strings.Replace(base, `"conditions":[]`, `"conditions":["Sample"]`, 1)
	root, out, err := runGenerator(t, withCondition)
	if err != nil {
		t.Fatalf("generator: %v\n%s", err, out)
	}
	src := readGenerated(t, root, "devicetype_requirements_gen.go")
	for _, want := range []string{
		`ConditionSample Condition = "Sample"`,
		`Classification: DeviceClassSimple`,
		`Conditions: []Condition{ConditionSample}`,
		`0x0006: ClusterClassApplication, // A`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("devicetype_requirements_gen.go lacks %q", want)
		}
	}
	for name, c := range map[string]struct{ snap, says string }{
		"device classification":  {strings.Replace(base, `"classification":"simple"`, `"classification":"novel"`, 1), "novel"},
		"cluster classification": {strings.Replace(base, `"classification":"application"`, `"classification":"novel"`, 1), "novel"},
		"condition name":         {strings.Replace(base, `"conditions":[]`, `"conditions":["Not an identifier"]`, 1), "identifier"},
		// A condition whose constant would take an identifier the package
		// declares: ConditionLocation beside the type of that name would not
		// compile, so the generator names the clash.
		"condition constant": {strings.Replace(base, `"conditions":[]`, `"conditions":["Location"]`, 1), "already declares"},
		"conformance node": {strings.Replace(base, `"requirements":[]}}]`,
			`"requirements":[{"element":"serverCluster","name":"A","id":6,"conformance":{"text":"?","ast":{"type":"novel"}}}]}}]`, 1), "novel"},
	} {
		if c.snap == base {
			t.Fatalf("%s: the synthetic snapshot did not change", name)
		}
		if _, out, err := runGenerator(t, c.snap); err == nil || !strings.Contains(out, c.says) {
			t.Errorf("%s: generator %v, want a refusal naming %q\n%s", name, err, c.says, out)
		}
	}
}

// laterSnapshot is snap as the snapshot of Matter 1.7.0 from another commit.
func laterSnapshot(snap string) string {
	return strings.NewReplacer(`"1.6.1"`, `"1.7.0"`, `17170688`, `17235968`, `0123456789`, `9876543210`).Replace(snap)
}

// runGeneratorInputs runs the generator over the snapshots, written as
// a.json, b.json and so on, in that order; schema/ starts with an old
// clusters.go.
func runGeneratorInputs(t *testing.T, snaps ...string) (root, out string, err error) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "schema"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "schema", "clusters.go"), []byte("old clusters\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(snaps))
	for i, snap := range snaps {
		names[i] = string(rune('a'+i)) + ".json"
		if err := os.WriteFile(filepath.Join(root, names[i]), []byte(snap), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := exec.Command(schemaGenerator(t), "-root", root, "-inputs", strings.Join(names, ",")).CombinedOutput() //nolint:gosec // G204: the generator built above
	return root, string(b), err
}

// TestGeneratorWritesTheTablesOfTwoVersions: over the snapshots of two
// Matter versions a table the second states otherwise gets a complete
// variable of its own, one it states alike is held once by both profiles,
// and a name only one version has says so.
func TestGeneratorWritesTheTablesOfTwoVersions(t *testing.T) {
	t.Parallel()
	const (
		percent = `{"id":1,"name":"Percent","effective":{"access":{"rw":"RW","readPriv":"V","writePriv":"O"}}}`
		fresh   = `{"id":2,"name":"Fresh","effective":{"access":{"rw":"RW","readPriv":"V","writePriv":"M"}}}`
	)
	first := strings.Replace(synthSnapshot(percent, ``), `"conditions":[]`, `"conditions":["Sample"]`, 1)
	second := strings.NewReplacer(`"revision":1,"featureMap"`, `"revision":2,"featureMap"`, `"conditions":[]`, `"conditions":["Sample","Other"]`).
		Replace(laterSnapshot(synthSnapshot(percent+`,`+fresh, ``)))
	root, out, err := runGeneratorInputs(t, first, second)
	if err != nil {
		t.Fatalf("generator: %v\n%s", err, out)
	}
	clusters, names := readGenerated(t, root, "clusters.go"), readGenerated(t, root, "element_names_gen.go")
	profiles := strings.Join(strings.Fields(readGenerated(t, root, "version_profiles_gen.go")), " ")
	for _, c := range []struct{ what, in, want string }{
		{"the first version's revision", tableRows(clusters, "clusterRevisions"), "0x0006: 1,"},
		{"the second version's revision", tableRows(clusters, "clusterRevisionsV1_7"), "0x0006: 2,"},
		{"the comment of a table of its own", clusters, "// clusterRevisionsV1_7 is [clusterRevisions] of Matter 1.7."},
		{"the first version's names", tableRows(names, "attributeNames"), `"Percent"`},
		{"the second version's names, the shared one", tableRows(names, "attributeNamesV1_7"), `"Percent"`},
		{"the second version's names, the added one", tableRows(names, "attributeNamesV1_7"), `"Fresh"`},
		{"the profile of the first version", profiles, "clusterRevisions: clusterRevisions,"},
		{"the profile of the second version", profiles, "clusterRevisions: clusterRevisionsV1_7,"},
		{"a condition of one version", readGenerated(t, root, "devicetype_requirements_gen.go"), "Matter 1.7"},
		{"the second snapshot's digest", readGenerated(t, root, "schema_provenance_gen.go"), "SchemaSnapshotSHA256V1_7"},
	} {
		if !strings.Contains(c.in, c.want) {
			t.Errorf("%s: no %q in\n%.600s", c.what, c.want, c.in)
		}
	}
	if strings.Contains(tableRows(names, "attributeNames"), "Fresh") {
		t.Error("the first version's table has the second version's attribute")
	}
	if strings.Contains(clusters, "clusterNamesV1_7") || strings.Count(profiles, "clusterNames: clusterNames,") != 2 {
		t.Error("the clusters' names, alike in both versions, are not one table held by both profiles")
	}
}

// TestGeneratorRefusesASecondSnapshot: snapshots that are not ascending
// versions, and a second one that fails, stop the generation by the name of
// what is wrong and leave every file as it was.
func TestGeneratorRefusesASecondSnapshot(t *testing.T) {
	t.Parallel()
	good := synthSnapshot(``, ``)
	for name, c := range map[string]struct {
		snaps []string
		want  string
	}{
		"descending":        {[]string{laterSnapshot(good), good}, "1.6"},
		"one version twice": {[]string{good, good}, "1.6"},
		"a failing table":   {[]string{good, laterSnapshot(strings.Replace(good, `"globalAttributeOrder":[65533]`, `"globalAttributeOrder":[]`, 1))}, "matter 1.7"},
	} {
		root, out, err := runGeneratorInputs(t, c.snaps...)
		if err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: generator %v, want a refusal naming %q\n%s", name, err, c.want, out)
		}
		if got := readGenerated(t, root, "clusters.go"); got != "old clusters\n" {
			t.Errorf("%s: clusters.go was rewritten by a failed run", name)
		}
	}
}
