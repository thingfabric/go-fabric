// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestLookup: the registry finds a generated type by its 32-bit device
// type id and misses an unknown id and one above 0xFFFF.
func TestLookup(t *testing.T) {
	t.Parallel()
	if ty, ok := Lookup(versiontest.Profile(), OnOffPlugInUnitID); !ok || ty.ID != OnOffPlugInUnitID || ty.Name != "OnOffPlugInUnit" {
		t.Fatalf("Lookup(versiontest.Profile(), OnOffPlugInUnit) %v %v", ty, ok)
	}
	for _, id := range []uint32{
		0xFFF1_0001, // manufacturer-specific
		0x0001_010A, // above 0xFFFF: not OnOffPlugInUnit
		0xFFFF_FFFF, // the client view's unknown device type
	} {
		if ty, ok := Lookup(versiontest.Profile(), datatype.DeviceTypeID(id)); ok || ty != nil {
			t.Errorf("Lookup(%#x) = %v", id, ty.Name)
		}
	}
	for _, ty := range Types(versiontest.Profile()) {
		if got, ok := Lookup(versiontest.Profile(), ty.ID); !ok || got.ID != ty.ID || got.Name != ty.Name {
			t.Errorf("Lookup(%#x) misses %s", ty.ID, ty.Name)
		}
	}
}

// TestEveryGeneratedFileIsRegistered: each device/<name>_gen.go that
// declares a device type is in the registry Lookup reads, and the registry
// holds nothing else — as cluster/spec's generated packages register.
func TestEveryGeneratedFileIsRegistered(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	decl := regexp.MustCompile(`(?m)^func type(\w+)\(p \*schema.VersionProfile\) Type \{`)
	var declared []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range decl.FindAllStringSubmatch(string(src), -1) {
			// A version that states the type otherwise has a literal of its
			// own, "V" and the version behind the name.
			if name := m[1]; !regexp.MustCompile(`V\d+_\d+$`).MatchString(name) {
				declared = append(declared, name)
			}
		}
	}
	registered := make([]string, 0, len(typesAt(versiontest.Profile()).all))
	for _, ty := range typesAt(versiontest.Profile()).all {
		registered = append(registered, ty.Name)
	}
	slices.Sort(declared)
	slices.Sort(registered)
	if len(declared) == 0 || !slices.Equal(declared, registered) {
		t.Fatalf("declared %v, registered %v", declared, registered)
	}
}
