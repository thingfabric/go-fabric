// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestReportedFieldNamesExist: every name the flow asks a reported struct
// for is a field of the struct's definition. A renamed field would
// otherwise read as absent, with no error at build or run time.
func TestReportedFieldNamesExist(t *testing.T) {
	t.Parallel()
	defs := map[string]*spec.Struct{
		"flow.go:def":      gencomm.BasicCommissioningInfoDef(versiontest.Profile()),
		"jcm.go:fabricDef": opcredsdef.FabricDescriptorStructDef(versiontest.Profile()),
		"jcm.go:nocDef":    opcredsdef.NOCStructDef(versiontest.Profile()),
	}
	call := regexp.MustCompile(`\bfield(?:Uint\[[^\]]+\]|Bytes)?\((\w+), \w+, "(\w+)"\)`)
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, file := range files {
		if name := file.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range call.FindAllStringSubmatch(string(src), -1) {
				calls++
				def := defs[name+":"+m[1]]
				if def == nil {
					t.Errorf("%s reads field %q of %s, which this test does not know", name, m[2], m[1])
					continue
				}
				if !slices.ContainsFunc(def.Fields, func(f spec.Field) bool { return f.Name == m[2] }) {
					t.Errorf("%s: %s has no field %q", name, def.Name, m[2])
				}
			}
		}
	}
	if calls < 10 {
		t.Errorf("found %d reads of reported fields, want at least the 10 known", calls)
	}
}
