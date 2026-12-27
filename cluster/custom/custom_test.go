// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package custom_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/custom"
	"thingfabric.dev/go-fabric/cluster/custom/aqaraambientsensingconfiguration"
	"thingfabric.dev/go-fabric/cluster/custom/aqaralighting"
	"thingfabric.dev/go-fabric/cluster/custom/draftelectricalmeasurement"
	"thingfabric.dev/go-fabric/cluster/custom/heimansound"
	"thingfabric.dev/go-fabric/cluster/custom/heimantemperaturehumidity"
	"thingfabric.dev/go-fabric/cluster/custom/ikeavalvecalibration"
	"thingfabric.dev/go-fabric/cluster/custom/thermostatextension"
	"thingfabric.dev/go-fabric/cluster/custom/yeelightbasic"
	"thingfabric.dev/go-fabric/cluster/custom/yeelightbasicconfig"
	"thingfabric.dev/go-fabric/cluster/custom/yeelightcubecontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	_ "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	_ "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// registeredByImport are the definitions that importing the packages alone put
// into the process's registry, read before a test registers any.
var registeredByImport []string

// untypedBefore is whether an added element was untyped before the test
// registered its extension.
var untypedBefore bool

func TestMain(m *testing.M) {
	for _, def := range custom.Definitions() {
		if spec.Lookup(def.ID) != nil {
			registeredByImport = append(registeredByImport, def.Name)
		}
	}
	for _, x := range custom.Extensions() {
		if len(spec.ExtensionsOf(x.Cluster)) > 0 {
			registeredByImport = append(registeredByImport, "the extension of "+x.Name)
		}
	}
	untypedBefore = !client.AttributeField(thermostatextension.ClusterID, thermostatextension.AttrAppleAdaptiveTemperatureEnabled).Typed()
	spec.Register(custom.Definitions()...)
	spec.RegisterExtension(custom.Extensions()...)
	os.Exit(m.Run())
}

// TestRegisteredByTheHost: importing every definition registers none, and the
// one call registers them all.
func TestRegisteredByTheHost(t *testing.T) {
	t.Parallel()
	if len(registeredByImport) > 0 {
		t.Errorf("registered by the import: %v", registeredByImport)
	}
	defs := custom.Definitions()
	if !slices.IsSortedFunc(defs, func(a, b *spec.Cluster) int { return int(int64(a.ID) - int64(b.ID)) }) {
		t.Error("the definitions are not in the order of their ids")
	}
	for _, def := range defs {
		if spec.Lookup(def.ID) != def {
			t.Errorf("%s is not registered", def.Name)
		}
	}
	defs[0] = nil
	if custom.Definitions()[0] == nil {
		t.Error("the slice is shared")
	}
}

// TestExtensions: the elements added to a standard cluster are typed once the
// host registers the extension, and the cluster's own definition, which a
// server is held to, does not have them.
func TestExtensions(t *testing.T) {
	t.Parallel()
	if !untypedBefore {
		t.Error("an added attribute was typed before its extension was registered")
	}
	exts := custom.Extensions()
	if len(exts) != 2 {
		t.Fatalf("%d extensions, want 2", len(exts))
	}
	for _, x := range exts {
		if !slices.Contains(spec.ExtensionsOf(x.Cluster), x) {
			t.Errorf("the extension of %s is not registered", x.Name)
		}
		def := spec.Lookup(x.Cluster)
		if def == nil {
			t.Fatalf("%s: the standard definition is not linked", x.Name)
		}
		for i := range x.Attributes {
			a := &x.Attributes[i]
			if !client.AttributeField(x.Cluster, a.ID).Typed() {
				t.Errorf("%s is untyped", a.Name)
			}
			if def.Attribute(a.ID) != nil {
				t.Errorf("the definition of %s has %s", def.Name, a.Name)
			}
		}
	}
	exts[0] = nil
	if custom.Extensions()[0] == nil {
		t.Error("the slice is shared")
	}
}

// TestNoInitBelowThePackage: no file below cluster/custom has an init, which
// would register a definition without the host.
func TestNoInitBelowThePackage(t *testing.T) {
	t.Parallel()
	files := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "init" {
				t.Errorf("%s has an init", path)
			}
		}
		return nil
	})
	if err != nil || files <= len(custom.Definitions()) {
		t.Fatalf("read %d files, %v", files, err)
	}
}

// TestValuesThroughJSON: a value of every data type the definitions use goes
// from JSON through its TLV form and back, as a controller's embedder writes
// and reads it.
func TestValuesThroughJSON(t *testing.T) {
	t.Parallel()
	zones := aqaraambientsensingconfiguration.Definition.Attribute(aqaraambientsensingconfiguration.AttrZones)
	bitmask := strings.Repeat("A", 52) + "AA=="
	zone := `{"zoneBitmask":"` + bitmask + `","zoneId":3,"zoneProximityDetectionEnable":true,"zoneType":1}`
	for _, tc := range []struct {
		name    string
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		value   string
	}{
		{"bool", yeelightbasicconfig.ClusterID, yeelightbasicconfig.AttrLanControl, `true`},
		{"uint8", aqaraambientsensingconfiguration.ClusterID, aqaraambientsensingconfiguration.AttrInstallAngle, `45`},
		{"uint32", yeelightbasic.ClusterID, yeelightbasic.AttrYeelightId, `4294967295`},
		{"uint64", yeelightbasicconfig.ClusterID, yeelightbasicconfig.AttrMicMusicEffectId, `9007199254740993`},
		{"int16", heimantemperaturehumidity.ClusterID, heimantemperaturehumidity.AttrTemperatureOffset, `-5`},
		{"int32", draftelectricalmeasurement.ClusterID, draftelectricalmeasurement.AttrActivePower, `-70000`},
		{"single", aqaralighting.ClusterID, aqaralighting.AttrLightingCurvePower, `1.5`},
		{"string", yeelightbasic.ClusterID, yeelightbasic.AttrSoftwareVersionString, `"1.12"`},
		{"percent", heimansound.ClusterID, heimansound.AttrVolumePercent, `70`},
		{"named enum", heimansound.ClusterID, heimansound.AttrVolumeLevel, `2`},
		{"enum without names", ikeavalvecalibration.ClusterID, ikeavalvecalibration.AttrCalibrationStatus, `1`},
		{"nullable, null", aqaralighting.ClusterID, aqaralighting.AttrCurrentEffectId, `null`},
		{"list of enums without names", yeelightcubecontrol.ClusterID, yeelightcubecontrol.AttrCubeTopology, `[2,2,0]`},
		{"list of endpoints", aqaralighting.ClusterID, aqaralighting.AttrEndpointList, `[1,2]`},
		{"list of structs", aqaraambientsensingconfiguration.ClusterID, aqaraambientsensingconfiguration.AttrZones, `[` + zone + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := client.AttributeField(tc.cluster, tc.attr)
			if !f.Typed() {
				t.Fatal("the attribute is untyped")
			}
			e, err := client.EncodeJSON(f, json.RawMessage(tc.value))
			if err != nil {
				t.Fatal(err)
			}
			v, err := client.ValueOf(e)
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.DecodeJSON(f, v, client.NameBased)
			if err != nil || string(got) != tc.value {
				t.Errorf("%s, %v; want %s", got, err, tc.value)
			}
			if _, err := spec.DecodeAttribute(spec.Lookup(tc.cluster), tc.attr, v); err != nil {
				t.Errorf("the definition does not decode it: %v", err)
			}
		})
	}
	if zones == nil || zones.Type.Entry == nil || zones.Type.Entry.Type.Struct == nil {
		t.Fatal("zones is no list of structs")
	}
}
