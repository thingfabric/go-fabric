// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestEveryFabricScopedAttributeIsStamped: an entry of a written fabric-scoped
// list reaches the dispatcher with FabricIndex 0, no fabric, and
// [stampAccessingFabric] sets the writer's before a server runs. So every
// fabric-scoped attribute of the snapshot has to decode to a list the stamp
// reaches, and has to have the scope the dispatcher stamps under.
func TestEveryFabricScopedAttributeIsStamped(t *testing.T) {
	t.Parallel()
	checked := 0
	for cluster, name := range versiontest.Profile().Clusters() {
		scoped := func(yield func(datatype.AttributeID) bool) {
			for id := range datatype.AttributeID(0x5000) { // past every id of the snapshot but the global ones
				if _, ok := versiontest.Profile().AttributeFabricScope(cluster, id); ok && !yield(id) {
					return
				}
			}
		}
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(cluster)
		for id := range scoped {
			if def == nil {
				t.Errorf("%s has a fabric-scoped attribute and no definition here: import its package", name)
				break
			}
			if a := def.Attribute(id); a == nil || !a.Access.Fabric.IsScoped() {
				t.Errorf("%s attribute %#x: fabric-scoped in the schema, not in its definition", name, id)
			}
		}
		if def == nil {
			continue
		}
		for i := range def.Attributes {
			a := &def.Attributes[i]
			if a.Access.Fabric != spec.FabricScoped {
				continue
			}
			checked++
			if _, ok := versiontest.Profile().AttributeFabricScope(cluster, a.ID); !ok {
				t.Errorf("%s.%s: fabric-scoped in its definition, not for the dispatcher", name, a.Name)
			}
			if a.Type.Kind != spec.KindList || a.Decode == nil {
				t.Errorf("%s.%s: not a list with a decoder: the stamp was not shown to reach it", name, a.Name)
				continue
			}
			v, err := a.Decode(spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}})
			if err != nil {
				t.Errorf("%s.%s: the empty list: %v", name, a.Name, err)
				continue
			}
			if list := reflect.TypeOf(v); list.Kind() != reflect.Slice || !stampable(list.Elem()) {
				t.Errorf("%s.%s decodes to %v, whose entries stay of no fabric", name, a.Name, list)
			}
		}
	}
	if checked == 0 {
		t.Error("no fabric-scoped attribute was checked")
	}
}
