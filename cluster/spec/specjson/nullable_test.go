// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specjson_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/specjson"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestUnmarshalAttributeIntoNullable: a nullable attribute decodes into
// the field type of the generated Patch, spec.Nullable[T] — a value as
// ValueOf, JSON null as NullOf — so a host that fills a Patch from JSON
// needs no list of the nulls.
func TestUnmarshalAttributeIntoNullable(t *testing.T) {
	t.Parallel()
	for data, want := range map[string]spec.Nullable[onoffdef.StartUpOnOffEnum]{
		`2`:    spec.ValueOf(onoffdef.StartUpOnOffToggle),
		`null`: spec.NullOf[onoffdef.StartUpOnOffEnum](),
	} {
		var got spec.Nullable[onoffdef.StartUpOnOffEnum]
		if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), onoffdef.ClusterID, onoffdef.AttrStartUpOnOff, []byte(data), &got); err != nil {
			t.Errorf("%s: %v", data, err)
			continue
		}
		if got != want {
			t.Errorf("%s: %+v, want %+v", data, got, want)
		}
	}
}
