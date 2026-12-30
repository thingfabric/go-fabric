// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package specjson_test

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/specjson"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

const (
	addedAttr    datatype.AttributeID = 0x1234_0001
	addedCommand datatype.CommandID   = 0x1234_0002
	lostCommand  datatype.CommandID   = 0x1234_0003
)

func onOffExtension() *spec.Extension {
	u8 := spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}
	return &spec.Extension{
		Cluster: onoffdef.ClusterID, Name: onoffdef.Name,
		Attributes: []spec.Attribute{{ID: addedAttr, Name: "AcmeLevel", Type: u8}},
		Commands: []spec.Command{
			{ID: addedCommand, Name: "AcmeAsk", Direction: spec.Request, Response: "AcmeAnswer", Fields: []spec.Field{{ID: 0, Name: "Question", Type: u8}}},
			{ID: addedCommand, Name: "AcmeAnswer", Direction: spec.Response, Fields: []spec.Field{{ID: 0, Name: "Answer", Type: u8}}},
			{ID: lostCommand, Name: "AcmeLost", Direction: spec.Request, Response: "Nowhere"},
		},
	}
}

// TestExtensionElementsAreTyped: an element a vendor adds to a standard cluster
// is unknown until its extension is registered, and typed from then on, while
// the cluster's definition does not have it.
func TestExtensionElementsAreTyped(t *testing.T) {
	if _, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, addedAttr); !errors.Is(err, specjson.ErrUnknown) {
		t.Fatalf("before the registration: %v, want ErrUnknown", err)
	}
	x := onOffExtension()
	spec.RegisterExtension(x)
	spec.RegisterExtension(x, x)
	if n := len(spec.ExtensionsOf(onoffdef.ClusterID)); n != 1 {
		t.Errorf("registered three times: %d extensions, want 1", n)
	}
	f, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, addedAttr)
	if err != nil || f.Type.Name != "uint8" || f.ID != uint32(addedAttr) {
		t.Errorf("the attribute: %+v, %v", f, err)
	}
	req, resp, err := specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, addedCommand)
	if err != nil || req == nil || resp == nil || req.Type.Struct.Fields[0].Name != "Question" || resp.Type.Struct.Fields[0].Name != "Answer" {
		t.Errorf("the command: %+v, %+v, %v", req, resp, err)
	}
	if f, err := specjson.ResponseField(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, addedCommand); err != nil || f.Type.Struct.Fields[0].Name != "Answer" {
		t.Errorf("the response: %+v, %v", f, err)
	}
	req, _, err = specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, lostCommand)
	var miss *specjson.UnknownError
	if !errors.As(err, &miss) || miss.Kind != specjson.KindResponse || req == nil {
		t.Errorf("a response nobody defines: %+v, %v", req, err)
	}
	var level uint8
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, addedAttr, []byte("7"), &level); err != nil || level != 7 {
		t.Errorf("unmarshalled %d, %v", level, err)
	}

	def := spec.DefinitionsOf(versiontest.Profile()).Cluster(onoffdef.ClusterID)
	if def != onoffdef.Definition(versiontest.Profile()) || def.Attribute(addedAttr) != nil || def.Command(addedCommand, spec.Request) != nil {
		t.Error("the extension changed the cluster's definition")
	}
	if a, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, onoffdef.AttrOnOff); err != nil || a.Type.Name != "bool" {
		t.Errorf("a standard attribute: %+v, %v", a, err)
	}
	if _, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, addedAttr+1); !errors.Is(err, specjson.ErrUnknown) {
		t.Errorf("an attribute no extension has: %v", err)
	}
}

// TestExtensionAccepts: the bounds of the manufacturer-specific range, and a
// request answered with a response the cluster has already.
func TestExtensionAccepts(t *testing.T) {
	spec.RegisterExtension(&spec.Extension{
		Cluster: groupsdef.ClusterID, Name: groupsdef.Name,
		Attributes: []spec.Attribute{{ID: 0x0001_0000, Name: "Lowest"}, {ID: 0xFFF4_4FFF, Name: "Highest"}},
		Commands: []spec.Command{
			{ID: 0x0001_0000, Name: "Lowest", Direction: spec.Request, Response: "AddGroupResponse"},
			{ID: 0xFFF4_00FF, Name: "Highest", Direction: spec.Request, Response: "status"},
		},
	})
	want, err := specjson.ResponseField(spec.DefinitionsOf(versiontest.Profile()), groupsdef.ClusterID, groupsdef.CmdAddGroupResponse)
	if err != nil {
		t.Fatal(err)
	}
	_, resp, err := specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), groupsdef.ClusterID, 0x0001_0000)
	if err != nil || resp == nil || resp.Name != want.Name || len(resp.Type.Struct.Fields) != len(want.Type.Struct.Fields) {
		t.Errorf("the cluster's response: %+v, %v", resp, err)
	}
	if req, resp, err := specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), groupsdef.ClusterID, 0xFFF4_00FF); err != nil || req == nil || resp != nil {
		t.Errorf("a request answered with a status: %+v, %+v, %v", req, resp, err)
	}
}

// TestDefinitionBeforeExtension: an attribute the cluster's definition has is
// read by the definition, whatever an extension says of its id, by every
// lookup alike.
func TestDefinitionBeforeExtension(t *testing.T) {
	const cluster, attribute = datatype.ClusterID(0x1234_FC20), datatype.AttributeID(0x1234_0001)
	spec.Register(&spec.Cluster{ID: cluster, Name: "Acme", Attributes: []spec.Attribute{
		{ID: attribute, Name: "Level", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}},
	}})
	spec.RegisterExtension(&spec.Extension{Cluster: cluster, Name: "Acme", Attributes: []spec.Attribute{
		{ID: attribute, Name: "Level", Type: spec.Type{Name: "string", Kind: spec.KindString}},
	}})
	f, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), cluster, attribute)
	if err != nil || f.Type.Name != "uint8" {
		t.Errorf("the field: %+v, %v", f, err)
	}
	var level uint8
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), cluster, attribute, []byte("7"), &level); err != nil || level != 7 {
		t.Errorf("unmarshalled %d, %v", level, err)
	}
}

// TestExtensionsHaveOneReader: only this package reads the registered
// extensions, so no server is decoded, checked or stored by one.
func TestExtensionsHaveOneReader(t *testing.T) {
	t.Parallel()
	readers := map[string]bool{}
	root := filepath.Join("..", "..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // a source file of the module
		if err == nil && strings.Contains(string(src), "ExtensionsOf(") {
			readers[filepath.ToSlash(filepath.Dir(strings.TrimPrefix(path, root+string(filepath.Separator))))] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"cluster/spec": true, "cluster/spec/specjson": true}; !maps.Equal(readers, want) {
		t.Errorf("read in %v, want %v", readers, want)
	}
}
