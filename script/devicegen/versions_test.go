// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/versioninput"
)

// The types of the second version the tests below make of the module's own
// snapshot: DimmableLight has another revision, ScenesManagement optional and
// a server more; OnOffLightSwitch is gone; Gadget came; every other type is
// as it was.
const (
	changedType = "DimmableLight"
	goneType    = "OnOffLightSwitch"
	addedType   = "Gadget"
	keptType    = "OnOffLight"
)

// withLater is the module's first version and a later one, Matter 9.0, that
// change makes of its last snapshot, which every committed package is in.
func withLater(t *testing.T, change func(s map[string]any)) (versions, error) {
	t.Helper()
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := versioninput.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	first, last := inputs[0], inputs[len(inputs)-1]
	var s map[string]any
	if err := json.Unmarshal(last.Snapshot, &s); err != nil {
		t.Fatal(err)
	}
	s["matter"].(map[string]any)["revision"] = "9.0.0"
	change(s)
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	later, err := versioninput.Of("later.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	return newVersions(root, []versioninput.Input{first, later})
}

func deviceTypeOf(s map[string]any, name string) map[string]any {
	for _, d := range s["deviceTypes"].([]any) {
		if d.(map[string]any)["name"] == name {
			return d.(map[string]any)
		}
	}
	return nil
}

func laterTypes(s map[string]any) {
	list := s["deviceTypes"].([]any)
	list = slices.DeleteFunc(list, func(d any) bool { return d.(map[string]any)["name"] == goneType })
	s["deviceTypes"] = append(list, map[string]any{
		"id": 0x7FF0, "name": addedType, "classification": "simple", "revision": 1,
		"effective": map[string]any{"composition": "tree", "requirements": []any{server("OnOff", 6, "M")}},
	})
	d := deviceTypeOf(s, changedType)
	d["revision"] = 99
	eff := d["effective"].(map[string]any)
	reqs := eff["requirements"].([]any)
	for i, r := range reqs {
		if r.(map[string]any)["name"] == "ScenesManagement" {
			reqs[i] = server("ScenesManagement", 98, "O")
		}
		if r.(map[string]any)["name"] == "LevelControl" {
			reqs[i] = server("LevelControl", 8, "O")
		}
	}
	eff["requirements"] = append(reqs, server("BooleanState", 69, "O"))
}

func server(name string, id int, conformance string) map[string]any {
	return map[string]any{
		"element": "serverCluster", "name": name, "id": id, "referent": map[string]any{"id": id, "name": name},
		"conformance": map[string]any{"text": conformance, "ast": map[string]any{"type": conformance}},
	}
}

// laterNames are the committed types and the later version's own.
func laterNames() []string {
	names := append(slices.Clone(committed), addedType)
	slices.Sort(names)
	return names
}

// TestTwoVersions: a type two versions state differently has a complete
// literal for each, one they state alike has one, a type of one version is
// registered there alone, and the shared Go surface is the union.
func TestTwoVersions(t *testing.T) {
	t.Parallel()
	v, err := withLater(t, laterTypes)
	if err != nil {
		t.Fatal(err)
	}
	source := func(name string) string {
		o, err := v.generate(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return string(o.Source)
	}
	registry, err := v.generateRegistry(laterNames())
	if err != nil {
		t.Fatal(err)
	}
	was, is, ok := strings.Cut(string(registry.Source), `case "9.0":`)
	if !ok {
		t.Fatalf("the registry has no case of the later version:\n%.400s", registry.Source)
	}
	reference, err := v.generateReference(laterNames())
	if err != nil {
		t.Fatal(err)
	}
	doc, err := v.generatePackageDoc(laterNames())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, in  string
		has, lack []string
	}{
		{"a changed type", source(changedType), []string{
			"// typeDimmableLight is [DimmableLightType] in Matter 1.6: revision ",
			"// typeDimmableLightV9_0 is [DimmableLightType] in Matter 9.0: revision 99.",
			"// LevelControl is the device's typed LevelControl server, nil until a declaration mounts it;\n// the type mandates it in Matter 1.6 only.",
			"// BooleanState is the device's typed BooleanState server, nil until a declaration mounts it (Matter 9.0).",
			"from parity/schema.json, later.json. DO NOT EDIT.",
		}, []string{"device type, which the module has"}},
		{"a kept type", source(keptType), []string{"// typeOnOffLight is [OnOffLightType] in Matter 1.6, 9.0: revision "}, []string{"typeOnOffLightV9_0"}},
		{"a type that went", source(goneType), []string{"id of the OnOffLightSwitch device type, which the module has in Matter 1.6 only."}, []string{"V9_0"}},
		{"a type that came", source(addedType), []string{"id of the Gadget device type, which the module has in Matter 9.0.", "func typeGadget(p"}, []string{"V9_0"}},
		{"the first version's registry", was, []string{"typeDimmableLight,", "typeOnOffLight,", "typeOnOffLightSwitch,"}, []string{"typeGadget", "V9_0"}},
		{"the later version's registry", is, []string{"typeDimmableLightV9_0,", "typeOnOffLight,", "typeGadget,"}, []string{"typeOnOffLightSwitch,", "typeDimmableLight,"}},
		{"the reference page", string(reference.Source), []string{"### DimmableLight in Matter 9.0", "Matter 9.0.\n\n`device.NewGadget`", "from `later.json`"}, []string{"### OnOffLight in"}},
		{"the package doc", string(doc.Source), []string{"[Gadget] (0x7FF0, Matter 9.0)", "[OnOffLight] (0x0100)"}, nil},
	} {
		for _, want := range c.has {
			if !strings.Contains(c.in, want) {
				t.Errorf("%s lacks %q:\n%.1500s", c.what, want, c.in)
			}
		}
		for _, not := range c.lack {
			if strings.Contains(c.in, not) {
				t.Errorf("%s has %q", c.what, not)
			}
		}
	}
}

// TestTwoVersionsCompile: package device builds with the files of two
// versions in place of its own.
func TestTwoVersionsCompile(t *testing.T) {
	t.Parallel()
	v, err := withLater(t, laterTypes)
	if err != nil {
		t.Fatal(err)
	}
	files, err := v.all(laterNames())
	if err != nil {
		t.Fatal(err)
	}
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	overlay := struct{ Replace map[string]string }{map[string]string{}}
	for _, o := range files {
		path := filepath.Join(dir, o.File)
		if err := os.WriteFile(path, o.Source, 0o600); err != nil {
			t.Fatal(err)
		}
		overlay.Replace[filepath.Join(root, outDir, o.File)] = path
	}
	raw, err := json.Marshal(overlay)
	if err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(list, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-c", "-overlay", list, "-o", os.DevNull, "./device") //nolint:gosec // G204: the go tool on the test's own files
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("package device of two versions: %v\n%s", err, out)
	}
}

// TestCollisions: what one Go identifier cannot say for two versions stops
// the generation, naming the type and both versions.
func TestCollisions(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(s map[string]any)
		want   string
	}{
		"another id": {
			func(s map[string]any) { deviceTypeOf(s, keptType)["id"] = 0x7FF1 },
			"device type OnOffLight is 0x0100 in Matter 1.6 and 0x7FF1 in Matter 9.0",
		},
		"another name on an id": {
			func(s map[string]any) { laterTypes(s); deviceTypeOf(s, addedType)["id"] = 0x0100 },
			"share the id 0x0100",
		},
		"other components": {
			func(s map[string]any) {
				eff := deviceTypeOf(s, "VideoDoorbell")["effective"].(map[string]any)
				eff["requirements"] = slices.DeleteFunc(eff["requirements"].([]any), func(r any) bool { return r.(map[string]any)["name"] == "Camera" })
			},
			"composite VideoDoorbell has the components [Camera Doorbell] in Matter 1.6 and [Doorbell] in Matter 9.0",
		},
		"a cluster package for another id": {
			func(s map[string]any) {
				for _, c := range s["clusters"].([]any) {
					if c := c.(map[string]any); c["name"] == "BooleanState" {
						c["id"] = 0x7FF2
					}
				}
			},
			"share the package booleanstate",
		},
	} {
		v, err := withLater(t, c.change)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		names := committed
		if name == "another name on an id" {
			names = laterNames()
		}
		_, err = v.all(names)
		if name == "a cluster package for another id" {
			_, err = v.generateHostServers()
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
