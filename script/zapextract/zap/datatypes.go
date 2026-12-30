// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/bits"
	"slices"
	"strconv"

	"thingfabric.dev/go-fabric/parity/preview"
)

// datatypes compares the enums, bitmaps and structs of a cluster.
func (x *extractor) datatypes(c *preview.Cluster, z *zapCluster, ch *preview.ClusterChange) {
	key := func(n *Node) string { return canonical(typeName(c.Name, n.Attr["name"])) }
	find := func(n *Node) int {
		return slices.IndexFunc(c.Datatypes, func(d *preview.Datatype) bool { return canonical(d.Name) == key(n) })
	}
	var fresh []*Node
	for _, n := range z.types {
		if find(n) >= 0 || x.global[key(n)].Type != "" {
			continue
		}
		path := c.Name + "." + n.Attr["name"]
		if x.withheld("datatype", path, true) != nil ||
			!x.accept(Change{Path: path, Aspect: presence, Zap: present, Base: absent, Source: n.Source()}) {
			continue
		}
		d, err := newDatatype(n)
		if err != nil {
			x.errs = append(x.errs, err)
			continue
		}
		c.Datatypes = append(c.Datatypes, d)
		ch.Datatypes = append(ch.Datatypes, d)
		fresh = append(fresh, n)
	}
	for _, n := range z.types {
		i := find(n)
		if i < 0 {
			continue
		}
		d := c.Datatypes[i]
		if slices.Contains(fresh, n) {
			for _, m := range n.Kids {
				// Asked before the member is described, as in fields.
				if x.withheld("field", c.Name+"."+d.Name+"."+elementName(m.Attr["name"]), true) != nil {
					continue
				}
				if v := x.newMember(c, d, m); v != nil {
					d.Fields = append(d.Fields, v)
				}
			}
			if flag(n, "isFabricScoped") {
				d.Fields = append(d.Fields, clone(x.fabricIndex))
				d.Sources["fields.FabricIndex"] = "base"
			}
			continue
		}
		d = clone(d)
		src := preview.Sources{}
		x.members(c, d, n, src)
		if len(src) > 0 {
			src["*"] = "base"
			d.Sources = src
			c.Datatypes[i] = d
			ch.Datatypes = append(ch.Datatypes, d)
		}
	}
}

// datatypesGone offers the removal of the data types the XML's cluster does not
// have. One an element still refers to stays with it: the element is deprecated,
// or the XML uses the encoded type in its place.
func (x *extractor) datatypesGone(c *preview.Cluster, z *zapCluster) {
	seen := map[string]bool{}
	for _, n := range z.types {
		seen[canonical(typeName(c.Name, n.Attr["name"]))] = true
	}
	used := map[string]bool{}
	var see func(v *preview.Value)
	see = func(v *preview.Value) {
		used[v.Type] = true
		if v.Entry != nil {
			see(v.Entry)
		}
		for _, f := range v.Fields {
			see(f)
		}
	}
	for _, list := range [][]*preview.Element{c.Attributes, c.Commands, c.Events} {
		for _, e := range list {
			see(e.Effective)
		}
	}
	for _, d := range c.Datatypes {
		for _, f := range d.Fields {
			see(f)
		}
	}
	for _, d := range slices.Clone(c.Datatypes) {
		if d.Metatype != "enum" && d.Metatype != "bitmap" && d.Metatype != "object" {
			continue // the XML has no element for a named integer or string
		}
		if !seen[canonical(d.Name)] && !used[d.Name] {
			x.gone(c, "datatype", d.Name, nil, z.node)
		}
	}
}

// newDatatype describes a data type only the XML has, without its members.
func newDatatype(n *Node) (*preview.Datatype, error) {
	d := &preview.Datatype{Name: n.Attr["name"], Fields: []*preview.Value{}, Sources: preview.Sources{"*": n.Source()}}
	switch {
	case n.Tag == "struct":
		d.Type, d.Metatype, d.Primitive = "struct", "object", "struct"
	case n.Tag == "enum" && (n.Attr["type"] == "enum8" || n.Attr["type"] == "enum16"):
		d.Type, d.Metatype, d.Primitive = n.Attr["type"], "enum", "uint"+n.Attr["type"][len("enum"):]
	case n.Tag == "bitmap" && (n.Attr["type"] == "bitmap8" || n.Attr["type"] == "bitmap16" || n.Attr["type"] == "bitmap32"):
		width := n.Attr["type"][len("bitmap"):]
		d.Type, d.Metatype, d.Primitive = "map"+width, "bitmap", "uint"+width
	default:
		return nil, fmt.Errorf("%s: <%s> of type %q is not handled", n.Source(), n.Tag, n.Attr["type"])
	}
	return d, nil
}

// members compares the members of a data type both sides have.
func (x *extractor) members(c *preview.Cluster, d *preview.Datatype, n *Node, src preview.Sources) {
	path := c.Name + "." + d.Name
	switch n.Tag {
	case "enum", "bitmap":
		for _, m := range n.All(map[string]string{"enum": "item", "bitmap": "field"}[n.Tag]) {
			v := x.newMember(c, d, m)
			if v == nil {
				continue
			}
			i := slices.IndexFunc(d.Fields, func(f *preview.Value) bool { return sameMember(d, f, v) })
			if i < 0 {
				if x.withheld("field", path+"."+v.Name, true) == nil &&
					x.accept(Change{Path: path + "." + v.Name, Aspect: presence, Zap: present, Base: absent, Source: m.Source()}) {
					d.Fields = append(d.Fields, v)
					src["fields."+v.Name] = m.Source()
				}
				continue
			}
			f := d.Fields[i]
			if canonical(f.Name) != canonical(v.Name) && x.accept(Change{Path: path + "." + f.Name, Aspect: "name", Zap: v.Name, Base: f.Name, Source: m.Source()}) {
				f.Name = v.Name
				src["fields."+v.Name+".name"] = m.Source()
			}
		}
		d.Fields = slices.DeleteFunc(d.Fields, func(f *preview.Value) bool {
			if f.ID == nil {
				return false // a range of values; the XML has single ones
			}
			for _, m := range n.Kids {
				if v := x.newMember(c, d, m); v != nil && (sameMember(d, f, v) || canonical(v.Name) == canonical(f.Name)) {
					return false
				}
			}
			return x.memberGone(path, f, n, src)
		})
	case "struct":
		d.Fields = x.fields(c, path, d.Fields, n.All("item"), n, "", src)
	}
}

// memberGone offers the removal of a member the XML does not have.
func (x *extractor) memberGone(path string, f *preview.Value, n *Node, src preview.Sources) bool {
	text := ""
	if f.Conformance != nil {
		if f.Conformance.Text == "X" || f.Conformance.Text == "D" {
			return false
		}
		text = " " + f.Conformance.Text
	}
	if !x.accept(Change{Path: path + "." + f.Name, Aspect: presence, Zap: absent, Base: present + text, Source: n.Source()}) {
		return false
	}
	src["fields."+f.Name] = n.Source() + " " + absent
	return true
}

// sameMember matches an enum's values by value and a bitmap's bits by their
// bits.
func sameMember(d *preview.Datatype, a, b *preview.Value) bool {
	if d.Metatype == "enum" {
		return a.ID != nil && *a.ID == *b.ID
	}
	return bytes.Equal(compact(a.Constraint), compact(b.Constraint))
}

func compact(raw json.RawMessage) []byte {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	out, _ := json.Marshal(v)
	return out
}

// newMember describes a member only the XML has. Its conformance is left out
// for an enum value and a bit: the XML has no place for it.
func (x *extractor) newMember(c *preview.Cluster, d *preview.Datatype, n *Node) *preview.Value {
	switch {
	case d.Metatype == "enum" && n.Tag == "item":
		v, ok := n.ID("value")
		if !ok {
			x.fail("%s: an enum value without a number", n.Source())
			return nil
		}
		return &preview.Value{ID: u32(v), Name: elementName(n.Attr["name"])}
	case d.Metatype == "bitmap" && n.Tag == "field":
		mask, ok := n.Number("mask")
		if !ok || mask <= 0 {
			x.fail("%s: a bitmap field without a mask", n.Source())
			return nil
		}
		low, width := bits.TrailingZeros64(uint64(mask)), bits.OnesCount64(uint64(mask))
		if mask != (1<<width-1)<<low {
			x.fail("%s: the mask 0x%X has a gap", n.Source(), mask)
			return nil
		}
		con := fmt.Sprintf(`{"text":"%d","value":%d}`, low, low)
		if width > 1 {
			con = fmt.Sprintf(`{"text":"%d to %d","min":%d,"max":%d}`, low, low+width-1, low, low+width-1)
		}
		// The base numbers a bitmap's members by their position.
		return &preview.Value{ID: u32(uint32(len(d.Fields))), Name: elementName(n.Attr["name"]), Constraint: json.RawMessage(con)} //nolint:gosec // the members of one bitmap
	case d.Metatype == "object" && n.Tag == "item":
		return x.newField(c, n)
	}
	return nil
}

func u32(v uint32) *uint32 { return &v }

// fieldID is a member's id: every file with a stamp states it.
func fieldID(n *Node) (uint32, error) {
	for _, attr := range []string{"fieldId", "id"} {
		if v, ok := n.ID(attr); ok {
			return v, nil
		}
	}
	return 0, fmt.Errorf("%s: a field without an id", n.Source())
}

// fields compares the fields of a command, an event or a struct by id.
func (x *extractor) fields(c *preview.Cluster, path string, base []*preview.Value, nodes []*Node, owner *Node, fabric string, src preview.Sources) []*preview.Value {
	out := slices.Clone(base)
	seen := map[uint32]bool{}
	for _, n := range nodes {
		id, err := fieldID(n)
		if err == nil && seen[id] {
			// A list whose ids repeat has none: its fields match nothing.
			return out
		}
		seen[id] = true
	}
	seen = map[uint32]bool{}
	for _, n := range nodes {
		id, err := fieldID(n)
		if err != nil {
			x.errs = append(x.errs, err)
			continue
		}
		seen[id] = true
		i := slices.IndexFunc(out, func(f *preview.Value) bool { return f.ID != nil && *f.ID == id })
		if i < 0 {
			// Before the field is described: its type may be withheld with it.
			if x.withheld("field", path+"."+elementName(n.Attr["name"]), true) != nil {
				continue
			}
			v := x.newField(c, n)
			if v == nil {
				continue
			}
			if fabric != "" && v.Access == nil {
				v.Access = &preview.Access{Fabric: fabric}
			}
			if x.accept(Change{Path: path + "." + v.Name, Aspect: presence, Zap: present, Base: absent, Source: n.Source()}) {
				at := slices.IndexFunc(out, func(f *preview.Value) bool { return f.ID != nil && *f.ID > id })
				if at < 0 {
					at = len(out)
				}
				out = slices.Insert(out, at, v)
				src["fields."+v.Name] = n.Source()
			}
			continue
		}
		f := out[i]
		x.value(c, path+"."+f.Name, f, nil, n, "fields."+f.Name+".", src)
	}
	return slices.DeleteFunc(out, func(f *preview.Value) bool {
		return f.ID != nil && !seen[*f.ID] && f.Name != "FabricIndex" && x.memberGone(path, f, owner, src)
	})
}

// newField describes a field only the XML has. A field the XML calls optional
// is O: whether a condition stands behind it the XML does not say.
func (x *extractor) newField(c *preview.Cluster, n *Node) *preview.Value {
	id, err := fieldID(n)
	if err != nil {
		x.errs = append(x.errs, err)
		return nil
	}
	v, err := x.describe(c, n)
	if err != nil {
		x.errs = append(x.errs, err)
		return nil
	}
	v.ID, v.Name = u32(id), elementName(n.Attr["name"])
	if flag(n, "isFabricSensitive") {
		v.Access = &preview.Access{Fabric: "S"}
	}
	return v
}

// describe is what the XML says of a value: type, entry, conformance, nullable,
// bounds and default.
func (x *extractor) describe(c *preview.Cluster, n *Node) (*preview.Value, error) {
	v, entry, err := x.nodeType(c, n)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", n.Source(), err)
	}
	v.Entry = entry
	v.Conformance = flagConformance(flag(n, "optional"))
	if cn := conformNode(n); cn != nil {
		if v.Conformance, err = conformance(cn); err != nil {
			return nil, err
		}
	}
	if flag(n, "isNullable") {
		v.Quality = map[string]bool{"nullable": true}
	}
	if b := nodeBounds(n, &v); b != (bounds{}) {
		v.Constraint = b.constraint()
	}
	if v.Default, err = nodeDefault(n, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", n.Source(), err)
	}
	return &v, nil
}

// nodeType is the type of an attribute or a member and, of a list, its entry.
func (x *extractor) nodeType(c *preview.Cluster, n *Node) (v preview.Value, entry *preview.Value, err error) {
	name, list := n.Attr["type"], flag(n, "array")
	if name == "array" {
		name, list = n.Attr["entryType"], true
	}
	if v, err = x.typeOf(c, name); err != nil || !list {
		return v, nil, err
	}
	e := v
	v, err = x.typeOf(c, "array")
	return v, &e, err
}

// nodeDefault is a default the XML states, in the snapshot's form.
func nodeDefault(n *Node, v *preview.Value) (json.RawMessage, error) {
	text, ok := n.Attr["default"]
	if !ok {
		return nil, nil
	}
	num, isNumber := n.Number("default")
	switch {
	case v.Metatype == "boolean" && (text == "true" || isNumber && num == 1):
		return json.RawMessage("true"), nil
	case v.Metatype == "boolean" && (text == "false" || isNumber && num == 0):
		return json.RawMessage("false"), nil
	case isNumber && (v.Metatype == "integer" || v.Metatype == "enum" || v.Metatype == "bitmap"):
		return json.RawMessage(strconv.FormatInt(num, 10)), nil
	}
	return nil, fmt.Errorf("the default %q of a value of type %s is not handled", text, v.Type)
}
