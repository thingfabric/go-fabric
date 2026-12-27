// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package spec_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// TestRegisterExtension: an extension registered again stands once, one of a
// second vendor beside it, and each finds its own elements only.
func TestRegisterExtension(t *testing.T) {
	const cluster datatype.ClusterID = 0x1234_FC0E
	one := &spec.Extension{
		Cluster:    cluster,
		Attributes: []spec.Attribute{{ID: 0x1234_0001, Name: "Level"}},
		Commands: []spec.Command{
			{ID: 0x1234_0002, Name: "Ask", Direction: spec.Request},
			{ID: 0x1234_0002, Name: "Answer", Direction: spec.Response},
		},
	}
	two := &spec.Extension{Cluster: cluster, Attributes: []spec.Attribute{{ID: 0x1235_0001, Name: "Other"}}}
	if got := spec.ExtensionsOf(cluster); len(got) != 0 {
		t.Fatalf("%d extensions before the first", len(got))
	}
	spec.RegisterExtension(one, one)
	spec.RegisterExtension(one, two)
	if got := spec.ExtensionsOf(cluster); len(got) != 2 || got[0] != one || got[1] != two {
		t.Fatalf("registered %v, want the two in their order", got)
	}
	if a := one.Attribute(0x1234_0001); a == nil || a.Name != "Level" {
		t.Errorf("the attribute is %+v", a)
	}
	if a := one.Attribute(0x1235_0001); a != nil {
		t.Errorf("the other extension's attribute is %+v", a)
	}
	if c := one.Command(0x1234_0002, spec.Response); c == nil || c.Name != "Answer" {
		t.Errorf("the response is %+v", c)
	}
	if c := two.Command(0x1234_0002, spec.Request); c != nil {
		t.Errorf("the other extension's command is %+v", c)
	}
}

// TestRegisterExtensionRefuses: an id that could be a standard element's, and
// an element two extensions define, panic and leave the table as it was.
func TestRegisterExtensionRefuses(t *testing.T) {
	const cluster datatype.ClusterID = 0x1234_FC0D
	attr := func(id datatype.AttributeID) *spec.Extension {
		return &spec.Extension{Cluster: cluster, Attributes: []spec.Attribute{{ID: id}}}
	}
	cmd := func(ids ...datatype.CommandID) *spec.Extension {
		x := &spec.Extension{Cluster: cluster}
		for _, id := range ids {
			x.Commands = append(x.Commands, spec.Command{ID: id, Direction: spec.Request})
		}
		return x
	}
	spec.RegisterExtension(attr(0x1234_0000), cmd(0x1234_0000))
	const outside, twice = "manufacturer-specific range", "registered twice"
	for _, tc := range []struct {
		name string
		x    *spec.Extension
		want string
	}{
		{"a standard attribute id", attr(0x0000), outside},
		{"a global attribute id", attr(0xFFFC), outside},
		{"a vendor that is none", attr(0xFFF5_0000), outside},
		{"an attribute suffix too large", attr(0x1234_5000), outside},
		{"a command suffix too large", cmd(0x1234_0100), outside},
		{"an attribute of another extension", attr(0x1234_0000), twice},
		{"a command of another extension", cmd(0x1234_0000), twice},
		{"a command two times in one", cmd(0x1234_0001, 0x1234_0001), twice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if got, _ := recover().(string); !strings.Contains(got, tc.want) {
					t.Errorf("panic %q, want one with %q", got, tc.want)
				}
				if n := len(spec.ExtensionsOf(cluster)); n != 2 {
					t.Errorf("%d extensions after the refusal, want 2", n)
				}
			}()
			spec.RegisterExtension(attr(0x1234_4FFF), tc.x)
		})
	}
}
