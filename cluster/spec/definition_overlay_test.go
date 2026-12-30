// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/canonical"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// changedElements are, by cluster, the names of the elements the overlay of
// the next version and its fills change, and the elements it removes.
func changedElements(t *testing.T) (changed map[string]map[string]bool, removed map[string]bool) {
	t.Helper()
	read := func(file string, into any) {
		data, err := os.ReadFile("../../parity/preview/" + versiontest.Next + file)
		if err == nil {
			err = json.Unmarshal(data, into)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	type named struct{ Name string }
	var overlay struct {
		Clusters []struct {
			Name                                              string
			Features, Attributes, Commands, Events, Datatypes []named
		}
		Removed []struct{ Path string }
	}
	var fills []struct{ Cluster, Element string }
	read(".json", &overlay)
	read(".fills.json", &fills)
	changed, removed = map[string]map[string]bool{}, map[string]bool{}
	for i := range overlay.Clusters {
		c := &overlay.Clusters[i]
		changed[c.Name] = map[string]bool{}
		for _, list := range [][]named{c.Features, c.Attributes, c.Commands, c.Events, c.Datatypes} {
			for _, e := range list {
				changed[c.Name][e.Name] = true
			}
		}
	}
	for _, f := range fills {
		if changed[f.Cluster] == nil {
			changed[f.Cluster] = map[string]bool{}
		}
		for part := range strings.SplitSeq(f.Element, ".") {
			changed[f.Cluster][part] = true
		}
	}
	for _, r := range overlay.Removed {
		removed[r.Path] = true
	}
	return changed, removed
}

// typeNames are the names of the types ty is made of.
func typeNames(ty spec.Type) []string {
	out := []string{ty.Name}
	if ty.Entry != nil {
		out = append(out, typeNames(ty.Entry.Type)...)
	}
	if ty.Struct != nil {
		out = append(out, fieldTypes(ty.Struct.Fields)...)
	}
	return out
}

func fieldTypes(fields []spec.Field) []string {
	out := make([]string, 0, len(fields))
	for i := range fields {
		out = append(out, typeNames(fields[i].Type)...)
	}
	return out
}

// TestTheNextVersionDiffersWhereItsOverlaySays: a cluster has a definition of
// its own at the next version, and an element of it differs, exactly where the
// overlay, a fill or a removal names it, itself or a type it is made of.
func TestTheNextVersionDiffersWhereItsOverlaySays(t *testing.T) {
	t.Parallel()
	changed, removed := changedElements(t)
	now, next := spec.DefinitionsOf(versiontest.Profile()), spec.DefinitionsOf(versiontest.NextProfile())
	seen := map[string]bool{}
	for id := range datatype.ClusterID(0x1000) {
		a, b := now.Cluster(id), next.Cluster(id)
		if a == b {
			continue
		}
		if b == nil {
			if !removed[a.Name] {
				t.Errorf("%s is gone, and no removal says so", a.Name)
			}
			continue
		}
		names, ok := changed[b.Name]
		seen[b.Name] = true
		if !ok {
			t.Errorf("%s differs, and the overlay does not name it", b.Name)
			continue
		}
		if a == nil {
			continue
		}
		type element struct {
			text  string
			types []string
		}
		elements := func(c *spec.Cluster) map[string]element {
			out := map[string]element{}
			for i := range c.Features {
				out[c.Features[i].Name] = element{text: canonical.Text(c.Features[i])}
			}
			for i := range c.Attributes {
				out[c.Attributes[i].Name] = element{canonical.Text(c.Attributes[i]), typeNames(c.Attributes[i].Type)}
			}
			for i := range c.Commands {
				out[c.Commands[i].Name] = element{canonical.Text(c.Commands[i]), fieldTypes(c.Commands[i].Fields)}
			}
			for i := range c.Events {
				out[c.Events[i].Name] = element{canonical.Text(c.Events[i]), fieldTypes(c.Events[i].Fields)}
			}
			return out
		}
		was, is := elements(a), elements(b)
		for name, e := range is {
			if was[name].text == e.text {
				continue
			}
			stated := names[name]
			for _, ty := range e.types {
				stated = stated || names[ty] || removedUnder(removed, b.Name, ty)
			}
			if !stated {
				t.Errorf("%s.%s differs, and neither the overlay nor a fill names it", b.Name, name)
			}
		}
		for name := range was {
			if _, there := is[name]; !there && !removedUnder(removed, b.Name, name) {
				t.Errorf("%s.%s is gone, and no removal says so", b.Name, name)
			}
		}
	}
	for name := range changed {
		if !seen[name] {
			t.Errorf("the overlay changes %s, and its definition is the current version's", name)
		}
	}
	if len(seen) == 0 {
		t.Error("no cluster differs: the test compares nothing")
	}
}

// removedUnder reports whether a removal names the element of the cluster or a
// member of it.
func removedUnder(removed map[string]bool, cluster, element string) bool {
	for path := range removed {
		if rest, ok := strings.CutPrefix(path, cluster+"."); ok && strings.Contains("."+rest+".", "."+element+".") {
			return true
		}
	}
	return false
}
