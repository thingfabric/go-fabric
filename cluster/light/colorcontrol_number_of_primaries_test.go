// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package light_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
)

// TestColorControlServer_NumberOfPrimaries_Null verifies that
// ColorControlServer.MatterRead for NumberOfPrimaries (0x0010) returns
// (nil, true) — i.e. a null value with present=true. NumberOfPrimaries is
// mandatory per Matter §3.2.7.24 with Quality X (nullable); a CT-only device
// has no primary colours so the spec-correct encoding is null.
func TestColorControlServer_NumberOfPrimaries_Null(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))

	val, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrNumberOfPrimaries)
	if !ok {
		t.Fatal("MatterRead(NumberOfPrimaries 0x0010) returned ok=false; attribute must be present (mandatory, Quality X)")
	}
	if val != nil {
		t.Errorf("MatterRead(NumberOfPrimaries 0x0010) = %v (%T), want nil (null for CT-only)", val, val)
	}
}

// TestColorControlServer_NumberOfPrimaries_InAttributeList verifies that
// NumberOfPrimaries appears in the description's Attributes() so wildcard-reads and
// AttributeList (0xFFFB) enumeration include it.
func TestColorControlServer_NumberOfPrimaries_InAttributeList(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))

	found := slices.Contains(srv.MatterDescribe().Attributes, ccdef.AttrNumberOfPrimaries)
	if !found {
		t.Errorf("description Attributes missing NumberOfPrimaries (0x%04X)", ccdef.AttrNumberOfPrimaries)
	}
}
