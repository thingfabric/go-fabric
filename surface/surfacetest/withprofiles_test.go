// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surfacetest

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/surface"
)

func TestWithProfiles(t *testing.T) {
	prof := surface.Profile{Name: "synthetic"}
	p := WithProfiles(surface.Policies{Version: surface.Matter16, Profiles: []string{"alexa"}}, prof)
	if !slices.Equal(p.Profiles, []string{"alexa", "synthetic"}) || p.Validate() != nil {
		t.Fatalf("%v %v", p.Profiles, p.Validate())
	}
	if (surface.Policies{Version: surface.Matter16, Profiles: []string{"synthetic"}}).Validate() == nil {
		t.Fatal("an injected profile leaked into the register")
	}
}
