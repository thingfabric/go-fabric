// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec

import (
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// Extension are the attributes and commands a vendor adds to a standard
// cluster, under ids that begin with the vendor's. It stands beside the
// cluster's definition and never changes it: what [DefinitionsOf] answers, the
// definition's own element lists and everything a server is held to stay as
// they are, in every Matter version. A
// controller reads and writes the added elements by their types once the
// extension is registered ([RegisterExtension]).
type Extension struct {
	// Cluster is the id of the cluster the elements are added to.
	Cluster datatype.ClusterID
	// Name is the cluster's name.
	Name       string
	Attributes []Attribute
	Commands   []Command
}

// Attribute returns the added attribute with id, or nil.
func (x *Extension) Attribute(id datatype.AttributeID) *Attribute {
	if i := slices.IndexFunc(x.Attributes, func(a Attribute) bool { return a.ID == id }); i >= 0 {
		return &x.Attributes[i]
	}
	return nil
}

// Command returns the added command with id in direction dir, or nil. The
// direction is needed because an id can stand for both of a pair.
func (x *Extension) Command(id datatype.CommandID, dir Direction) *Command {
	if i := slices.IndexFunc(x.Commands, func(c Command) bool { return c.ID == id && c.Direction == dir }); i >= 0 {
		return &x.Commands[i]
	}
	return nil
}

// extensions are the registered extensions by cluster, in the order they were
// registered. A list is replaced, never changed.
var extensions = struct {
	sync.RWMutex
	of map[datatype.ClusterID][]*Extension
}{of: map[datatype.ClusterID][]*Extension{}}

// RegisterExtension adds extensions to the process's table. As with [Register],
// registering the same extension again is a no-op, and what cannot be meant is
// a programming error and panics: an id outside the manufacturer-specific
// range, which could hide an element of the standard cluster, and an element
// another extension of the cluster has already. Several extensions of one
// cluster stand side by side. A panic leaves the table as it was.
func RegisterExtension(exts ...*Extension) {
	extensions.Lock()
	defer extensions.Unlock()
	next := map[datatype.ClusterID][]*Extension{}
	for _, x := range exts {
		held, ok := next[x.Cluster]
		if !ok {
			held = slices.Clone(extensions.of[x.Cluster])
		}
		if slices.Contains(held, x) {
			continue
		}
		x.check(held)
		next[x.Cluster] = append(held, x)
	}
	for id, list := range next {
		extensions.of[id] = list
	}
}

// ExtensionsOf returns the registered extensions of cluster. The slice is not
// to be changed.
func ExtensionsOf(cluster datatype.ClusterID) []*Extension {
	extensions.RLock()
	defer extensions.RUnlock()
	return extensions.of[cluster]
}

// check panics when x has an element it may not add beside held.
func (x *Extension) check(held []*Extension) {
	refuse := func(kind string, id uint32, name, why string) {
		panic(fmt.Sprintf("spec: extension of %s (0x%04X): %s %s (0x%08X) %s", x.Name, x.Cluster, kind, name, id, why))
	}
	const (
		outside = "is not in the manufacturer-specific range"
		twice   = "is registered twice"
	)
	for i := range x.Attributes {
		a := &x.Attributes[i]
		if VendorPrefix(uint32(a.ID)) == 0 || CheckAttributeID(a.ID) != nil {
			refuse("attribute", uint32(a.ID), a.Name, outside)
		}
		if x.Attribute(a.ID) != a || slices.ContainsFunc(held, func(h *Extension) bool { return h.Attribute(a.ID) != nil }) {
			refuse("attribute", uint32(a.ID), a.Name, twice)
		}
	}
	for i := range x.Commands {
		c := &x.Commands[i]
		if VendorPrefix(uint32(c.ID)) == 0 || CheckCommandID(c.ID) != nil {
			refuse("command", uint32(c.ID), c.Name, outside)
		}
		if x.Command(c.ID, c.Direction) != c || slices.ContainsFunc(held, func(h *Extension) bool { return h.Command(c.ID, c.Direction) != nil }) {
			refuse("command", uint32(c.ID), c.Name, twice)
		}
	}
}
