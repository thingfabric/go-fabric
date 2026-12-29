// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"strings"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestBridgedBasicInformationDeclaration: New takes a
// BridgedDeviceBasicInformation declaration's Initial and hands it to the
// assembler (Spec), copied; everything else the declaration carries, an
// attribute the assembler owns, and a fact stated twice (Options.Name
// beside NodeLabel) are refused.
func TestBridgedBasicInformationDeclaration(t *testing.T) {
	t.Parallel()
	serial, label := "SN-1", "Desk"
	d, err := New(context.Background(), OnOffLightType(versiontest.Profile()), testOptions("lamp-sn"), bdbidef.Declare{Initial: bdbidef.Patch{SerialNumber: &serial}})
	if err != nil {
		t.Fatal(err)
	}
	serial = "changed"
	if got := d.Spec().BridgedBasicInformation.SerialNumber; got == nil || *got != "SN-1" {
		t.Errorf("Spec SerialNumber %v, want the declared SN-1", got)
	}
	opts := testOptions("lamp-label")
	opts.Name = ""
	d, err = New(context.Background(), OnOffLightType(versiontest.Profile()), opts, &bdbidef.Declare{Initial: bdbidef.Patch{NodeLabel: &label}})
	if err != nil {
		t.Fatal(err)
	}
	if s := d.Spec(); s.FriendlyName != "Desk" || s.BridgedBasicInformation.NodeLabel == nil {
		t.Errorf("Spec FriendlyName %q, NodeLabel %v; want the declared label", s.FriendlyName, s.BridgedBasicInformation.NodeLabel)
	}
	reach := true
	named := testOptions("lamp-twice")
	named.Name = "Lamp"
	for name, tc := range map[string]struct {
		opts Options
		decl bdbidef.Declare
		want string
	}{
		"Features":     {testOptions("a"), bdbidef.Declare{Features: 1}, "Initial only"},
		"OnWrite":      {testOptions("b"), bdbidef.Declare{OnWrite: func(context.Context, bdbidef.State, datatype.AttributeID) error { return nil }}, "Initial only"},
		"Reachable":    {testOptions("c"), bdbidef.Declare{Initial: bdbidef.Patch{Reachable: &reach}}, "not the declaration's"},
		"stated twice": {named, bdbidef.Declare{Initial: bdbidef.Patch{NodeLabel: &label}}, "one fact twice"},
	} {
		_, err := New(context.Background(), OnOffLightType(versiontest.Profile()), tc.opts, tc.decl)
		if !errors.Is(err, ErrConfiguration) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrConfiguration naming %q", name, err, tc.want)
		}
	}
}

// TestBridgedUniqueIDDeclaration: New takes a UniqueID the host states and
// hands a copy to the assembler; an empty one and one over 32 bytes are
// refused.
func TestBridgedUniqueIDDeclaration(t *testing.T) {
	t.Parallel()
	declare := func(uid *string) (*Device, error) {
		return New(context.Background(), OnOffLightType(versiontest.Profile()), testOptions("lamp-uid"), bdbidef.Declare{Initial: bdbidef.Patch{UniqueId: uid}})
	}
	uid := "the device's own"
	d, err := declare(&uid)
	if err != nil {
		t.Fatal(err)
	}
	uid = "changed"
	if got := d.Spec().BridgedBasicInformation.UniqueId; got == nil || *got != "the device's own" {
		t.Errorf("Spec UniqueId %v, want the declared one", got)
	}
	for _, bad := range []string{"", strings.Repeat("u", 33)} {
		if _, err := declare(&bad); !errors.Is(err, ErrConfiguration) || !strings.Contains(err.Error(), "UniqueId") {
			t.Errorf("UniqueID %q: %v, want ErrConfiguration naming it", bad, err)
		}
	}
}
