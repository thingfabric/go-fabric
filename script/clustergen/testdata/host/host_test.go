// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package host_test is a test of a program outside this module that brings its
// own cluster definitions: package clusters is generated from custom.json
// beside this file (script/clustergen TestHostGeneratesItsDefinitions).
package host_test

import (
	"encoding/json"
	"os"
	"testing"

	"example.org/host/clusters"
	"example.org/host/clusters/acmelamp"
	"example.org/host/clusters/onoffextension"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// version is the profile of the Matter version the program serves.
var version = func() *schema.VersionProfile {
	p, err := surface.Matter16.Profile()
	if err != nil {
		panic(err)
	}
	return p
}()

// typedByImport is whether importing the packages alone gave their elements
// types, read before the program registers them.
var typedByImport bool

func TestMain(m *testing.M) {
	typedByImport = client.AttributeField(version, acmelamp.ClusterID, acmelamp.AttrMode).Typed() ||
		client.AttributeField(version, onoff.ClusterID, onoffextension.AttrAcmeDimmedLevel).Typed()
	spec.Register(clusters.Definitions()...)
	spec.RegisterExtension(clusters.Extensions()...)
	os.Exit(m.Run())
}

func TestRegisteredByTheHost(t *testing.T) {
	if typedByImport {
		t.Error("the import registered a definition")
	}
	if spec.DefinitionsOf(version).Cluster(acmelamp.ClusterID) != acmelamp.Definition {
		t.Error("the definition is not registered")
	}
	if onoff.Definition(version).Attribute(onoffextension.AttrAcmeDimmedLevel) != nil {
		t.Error("the extension changed the standard definition")
	}
	clusters.Definitions()[0], clusters.Extensions()[0] = nil, nil
	if clusters.Definitions()[0] == nil || clusters.Extensions()[0] == nil {
		t.Error("a list is shared")
	}
}

// TestValues writes and reads values by the names and types of the
// definitions, as JSON and as the generated Go types.
func TestValues(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		value   string
	}{
		{"an enum", acmelamp.ClusterID, acmelamp.AttrMode, `1`},
		{"a list of structs", acmelamp.ClusterID, acmelamp.AttrSteps, `[{"label":"dusk","level":3},{"level":254}]`},
		{"a null", acmelamp.ClusterID, acmelamp.AttrWear, `null`},
		{"an added attribute", onoff.ClusterID, onoffextension.AttrAcmeDimmedLevel, `7`},
	} {
		f := client.AttributeField(version, tc.cluster, tc.attr)
		e, err := client.EncodeJSON(f, json.RawMessage(tc.value))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		v, err := client.ValueOf(e)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got, err := client.DecodeJSON(f, v, client.NameBased); err != nil || string(got) != tc.value {
			t.Errorf("%s: %s, %v; want %s", tc.name, got, err, tc.value)
		}
	}
	v, err := client.ValueOf(acmelamp.PlayRequest{Step: acmelamp.AcmeStepStruct{Level: 9}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.DecodeJSON(client.CommandField(version, acmelamp.ClusterID, acmelamp.CmdPlay), v, client.NameBased)
	if err != nil || string(got) != `{"step":{"level":9}}` {
		t.Errorf("the request is %s, %v", got, err)
	}
	if _, err := client.EncodeJSON(client.AttributeField(version, acmelamp.ClusterID, acmelamp.AttrMode), json.RawMessage(`"x"`)); err == nil {
		t.Error("text was written to an enum")
	}
}
