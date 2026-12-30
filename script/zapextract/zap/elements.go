// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/parity/preview"
)

// name is an element's name: an attribute of a hand-written file has it as its
// text.
func (n *Node) name() string {
	if v, ok := n.Attr["name"]; ok {
		return v
	}
	return n.Text
}

// elements compares the attributes, commands or events of a cluster and returns
// the version's.
func (x *extractor) elements(c *preview.Cluster, z *zapCluster, ch *preview.ClusterChange, kind string) []*preview.Element {
	base := map[string][]*preview.Element{"attribute": c.Attributes, "command": c.Commands, "event": c.Events}[kind]
	into := map[string]*[]*preview.Element{"attribute": &ch.Attributes, "command": &ch.Commands, "event": &ch.Events}[kind]
	out := slices.Clone(base)
	seen := map[string]bool{}
	for _, n := range z.node.All(kind) {
		if kind == "attribute" && n.Attr["side"] != "server" {
			continue
		}
		id, ok := n.ID("code")
		if !ok {
			x.fail("%s: a %s without a code", n.Source(), kind)
			continue
		}
		direction := ""
		if kind == "command" {
			direction = map[string]string{"client": "request", "server": "response"}[n.Attr["source"]]
		}
		key := func(e *preview.Element) string { return fmt.Sprintf("%d:%s", e.ID, e.Effective.Direction) }
		want := fmt.Sprintf("%d:%s", id, direction)
		seen[want] = true
		i := slices.IndexFunc(out, func(e *preview.Element) bool { return key(e) == want })
		if i < 0 {
			path := c.Name + "." + elementName(n.name())
			if x.withheld(kind, path, true) != nil ||
				!x.accept(Change{Path: path, Aspect: presence, Zap: present, Base: absent, Source: n.Source()}) {
				continue
			}
			e, err := x.newElement(c, n, kind, id, direction)
			if err != nil {
				x.errs = append(x.errs, err)
				continue
			}
			out = append(out, e)
			*into = append(*into, e)
			continue
		}
		e := clone(out[i])
		src := preview.Sources{}
		x.element(c, e, n, kind, src)
		if len(src) > 0 {
			src["*"] = "base"
			e.Sources = src
			out[i] = e
			*into = append(*into, e)
		}
	}
	return slices.DeleteFunc(out, func(e *preview.Element) bool {
		key := fmt.Sprintf("%d:%s", e.ID, e.Effective.Direction)
		if seen[key] || kind == "attribute" && e.ID >= 0xF000 {
			return false
		}
		before := x.goneCount
		x.gone(c, kind, e.Name, e.Effective.Conformance, z.node)
		return x.goneCount > before
	})
}

// element compares an element both sides have.
func (x *extractor) element(c *preview.Cluster, e *preview.Element, n *Node, kind string, src preview.Sources) {
	path := c.Name + "." + e.Name
	change := func(aspect, zap, base string, at *Node) bool {
		if zap == base || !x.accept(Change{Path: path, Aspect: aspect, Zap: zap, Base: base, Source: at.Source()}) {
			return false
		}
		src[aspect] = at.Source()
		return true
	}
	if canonical(n.name()) != canonical(e.Name) && change("name", elementName(n.name()), e.Name, n) {
		e.Name = elementName(n.name())
	}
	v := e.Effective
	switch kind {
	case "attribute":
		x.value(c, path, v, e, n, "", src)
	case "command":
		x.elementConformance(path, e, n, src)
		if v.Direction == "request" {
			response := n.Attr["response"]
			if response == "" {
				response = "status"
			}
			if canonical(response) != canonical(or(v.Response, "status")) && change("response", elementName(response), v.Response, n) {
				v.Response, e.Response = elementName(response), elementName(response)
			}
			want := requestAccess(n)
			for _, a := range []struct {
				aspect    string
				zap, base string
			}{
				{"access.privilege", want.WritePriv, v.Access.WritePriv},
				{"access.timed", strconv.FormatBool(want.Timed), strconv.FormatBool(v.Access.Timed)},
				{"access.fabric", want.Fabric, v.Access.Fabric},
			} {
				if change(a.aspect, a.zap, a.base, n) {
					switch a.aspect {
					case "access.privilege":
						v.Access.ReadPriv, v.Access.WritePriv = want.ReadPriv, want.WritePriv
					case "access.timed":
						v.Access.Timed = want.Timed
					case "access.fabric":
						v.Access.Fabric = want.Fabric
					}
				}
			}
		}
		if large := largeMessage(n); change("quality.largeMessage", strconv.FormatBool(large), strconv.FormatBool(v.Quality["largeMessage"]), n) {
			v.Quality = nil
			if large {
				v.Quality = map[string]bool{"largeMessage": true}
			}
		}
		v.Fields = x.fields(c, path, v.Fields, n.All("arg"), n, fieldFabric(v.Access), src)
	case "event":
		x.elementConformance(path, e, n, src)
		if change("priority", n.Attr["priority"], v.Priority, n) {
			v.Priority, e.Priority = n.Attr["priority"], n.Attr["priority"]
		}
		want := eventAccess(n)
		if change("access", accessText(want), accessText(v.Access), n) {
			v.Access = want
		}
		v.Fields = x.fields(c, path, v.Fields, n.All("field"), n, fieldFabric(v.Access), src)
	}
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// fieldFabric is the fabric mark the base gives every field of a fabric-scoped
// command and of a fabric-sensitive event.
func fieldFabric(a *preview.Access) string {
	if a == nil {
		return ""
	}
	return a.Fabric
}

// elementConformance compares the conformance of a command or an event.
func (x *extractor) elementConformance(path string, e *preview.Element, n *Node, src preview.Sources) {
	if conf := x.nodeConformance(path, e.Effective.Conformance, n, src, "conformance"); conf != nil {
		e.Conformance, e.Effective.Conformance = conf.Text, conf
	}
}

// nodeConformance returns the XML's conformance where it differs. Without a
// conformance element the optional flag is compared, and only with a base that
// is M or O: against a condition the flag says nothing.
func (x *extractor) nodeConformance(path string, base *preview.Conformance, n *Node, src preview.Sources, key string) *preview.Conformance {
	cn := conformNode(n)
	if cn == nil {
		if base == nil || base.Text != "M" && base.Text != "O" {
			return nil
		}
		conf := flagConformance(flag(n, "optional"))
		if !x.conformanceDiffers(path, conf, base, n) {
			return nil
		}
		src[key] = n.Source()
		return conf
	}
	conf, err := conformance(cn)
	if err != nil {
		x.errs = append(x.errs, err)
		return nil
	}
	if !x.conformanceDiffers(path, conf, base, cn) {
		return nil
	}
	src[key] = cn.Source()
	return conf
}

// value compares an attribute (raw is its text layer) or a member of the base
// with the XML's; prefix leads the keys of its sources.
func (x *extractor) value(c *preview.Cluster, path string, v *preview.Value, raw *preview.Element, n *Node, prefix string, src preview.Sources) {
	change := func(aspect, zap, base string, at *Node) bool {
		if zap == base || !x.accept(Change{Path: path, Aspect: aspect, Zap: zap, Base: base, Source: at.Source()}) {
			return false
		}
		src[prefix+aspect] = at.Source()
		return true
	}
	if raw == nil && canonical(n.name()) != canonical(v.Name) && change("name", elementName(n.name()), v.Name, n) {
		v.Name = elementName(n.name())
	}
	t, entry, err := x.nodeType(c, n)
	if err != nil {
		x.fail("%s: %w", n.Source(), err)
		return
	}
	if v.Type != "" && !sameType(v, t) && change("type", t.Type, v.Type, n) {
		v.Type, v.Metatype, v.Primitive, v.Scope, v.Entry = t.Type, t.Metatype, t.Primitive, t.Scope, entry
		if raw != nil {
			raw.Type = t.Type
		}
	}
	if entry != nil && v.Entry != nil && !sameType(v.Entry, *entry) && change("entry", entry.Type, v.Entry.Type, n) {
		v.Entry = entry
	}
	if conf := x.nodeConformance(path, v.Conformance, n, src, prefix+"conformance"); conf != nil {
		v.Conformance = conf
		if raw != nil {
			raw.Conformance = conf.Text
		}
	}
	x.quality(path, v, raw, "nullable", flag(n, "isNullable"), n, change)
	if raw != nil {
		q := n.Kid("quality")
		if q == nil {
			q = n
		}
		x.quality(path, v, raw, "fixed", q.Attr["persistence"] == "fixed", q, change)
		x.quality(path, v, raw, "changesOmitted", flag(q, "changeOmitted"), q, change)
		x.attributeAccess(v, raw, n, change)
	} else if flag(n, "isFabricSensitive") && (v.Access == nil || v.Access.Fabric != "S") && change("access.fabric", "S", "", n) {
		v.Access = &preview.Access{Fabric: "S"}
	}
	con, err := nodeBounds(n, v).changed(v.Constraint)
	if err != nil {
		x.fail("%s: %w", path, err)
	}
	if con != nil && change("constraint", constraintText(con), constraintText(v.Constraint), n) {
		v.Constraint = con
		if raw != nil {
			raw.Constraint = constraintText(con)
		}
	}
	x.defaults(v, raw, n, change)
}

// quality compares one quality of an attribute or a member.
func (x *extractor) quality(path string, v *preview.Value, raw *preview.Element, name string, set bool, at *Node, change func(aspect, zap, base string, at *Node) bool) {
	if !change("quality."+name, strconv.FormatBool(set), strconv.FormatBool(v.Quality[name]), at) {
		return
	}
	if v.Quality == nil {
		v.Quality = map[string]bool{}
	}
	if set {
		v.Quality[name] = true
	} else {
		delete(v.Quality, name)
	}
	if raw != nil {
		text, err := preview.QualityText(v.Quality)
		if err != nil {
			x.fail("%s: %w", path, err)
		}
		raw.Quality = text
	}
}

// defaults compares a default the XML states with a number or a truth value of
// the base, or with none. A default the XML leaves out is no statement.
func (x *extractor) defaults(v *preview.Value, raw *preview.Element, n *Node, change func(aspect, zap, base string, at *Node) bool) {
	if _, ok := n.Attr["default"]; !ok || bytes.HasPrefix(v.Default, []byte("{")) {
		return
	}
	d, err := nodeDefault(n, v)
	if err != nil {
		if v.Default == nil {
			change("default", n.Attr["default"], "", n)
		}
		return
	}
	if !change("default", string(d), string(v.Default), n) {
		return
	}
	v.Default = d
	if raw != nil {
		raw.Default = d
	}
}

// attributeAccess compares whether an attribute is written, and its
// privileges.
func (x *extractor) attributeAccess(v *preview.Value, raw *preview.Element, n *Node, change func(aspect, zap, base string, at *Node) bool) {
	want := attributeAccess(n)
	was := *v.Access
	if (want.RW == "RW") != strings.Contains(was.RW, "W") && change("access.rw", want.RW, was.RW, n) {
		v.Access.RW = want.RW
	}
	if change("access.readPriv", want.ReadPriv, was.ReadPriv, n) {
		v.Access.ReadPriv = want.ReadPriv
	}
	if want.RW == "RW" && change("access.writePriv", want.WritePriv, was.WritePriv, n) {
		v.Access.WritePriv = want.WritePriv
	}
	if *v.Access != was {
		raw.Access = accessText(v.Access)
	}
}

var privilegeLetters = map[string]string{"view": "V", "operate": "O", "manage": "M", "administer": "A"}

// privilege reads the privilege of an operation.
func privilege(n *Node, op, fallback string) string {
	for _, a := range n.All("access") {
		if a.Attr["op"] == op {
			return privilegeLetters[or(a.Attr["privilege"], a.Attr["role"])]
		}
	}
	return fallback
}

// attributeAccess is an attribute's access. The base states a write privilege
// for an attribute that is written, or read with more than View.
func attributeAccess(n *Node) *preview.Access {
	a := &preview.Access{RW: "R", ReadPriv: privilege(n, "read", "V")}
	if flag(n, "writable") {
		a.RW, a.WritePriv = "RW", privilege(n, "write", "O")
	} else if a.ReadPriv != "V" {
		a.WritePriv = a.ReadPriv
	}
	return a
}

// accessText writes an attribute's or event's access as the text layer does.
func accessText(a *preview.Access) string {
	parts := []string{a.RW}
	if a.Fabric != "" {
		parts = append(parts, a.Fabric)
	}
	priv := a.ReadPriv
	if a.WritePriv != "" && a.WritePriv != a.ReadPriv {
		priv += a.WritePriv
	}
	return strings.Join(append(parts, priv), " ")
}

func requestAccess(n *Node) *preview.Access {
	p := privilege(n, "invoke", "O")
	a := &preview.Access{RW: "R", ReadPriv: p, WritePriv: p, Timed: flag(n, "mustUseTimedInvoke")}
	if flag(n, "isFabricScoped") {
		a.Fabric = "F"
	}
	return a
}

func eventAccess(n *Node) *preview.Access {
	a := &preview.Access{RW: "R", ReadPriv: privilege(n, "read", "V")}
	if a.ReadPriv != "V" {
		a.WritePriv = a.ReadPriv
	}
	if flag(n, "isFabricSensitive") {
		a.Fabric = "S"
	}
	return a
}

func largeMessage(n *Node) bool {
	q := n.Kid("quality")
	return q != nil && flag(q, "largeMessage")
}

// newAttribute describes an attribute only the XML has in e.
func (x *extractor) newAttribute(c *preview.Cluster, n *Node, e *preview.Element) (*preview.Element, error) {
	v, err := x.describe(c, n)
	if err != nil {
		return nil, err
	}
	v.Access = attributeAccess(n)
	if q := n.Kid("quality"); q != nil {
		if v.Quality == nil {
			v.Quality = map[string]bool{}
		}
		if q.Attr["persistence"] == "fixed" {
			v.Quality["fixed"] = true
		}
		if flag(q, "changeOmitted") {
			v.Quality["changesOmitted"] = true
		}
	}
	if flag(n, "mustUseAtomicWrite") {
		if v.Quality == nil {
			v.Quality = map[string]bool{}
		}
		v.Quality["atomic"] = true
	}
	if x.fabricScoped(c, v) {
		// The base marks the attribute and its entry.
		v.Access.Fabric, v.Entry.Access = "F", &preview.Access{Fabric: "F"}
	}
	e.Type, e.Conformance, e.Access = v.Type, v.Conformance.Text, accessText(v.Access)
	e.Constraint, e.Default, e.Effective = constraintText(v.Constraint), v.Default, v
	e.Quality, err = preview.QualityText(v.Quality)
	return e, err
}

// newElement describes an element only the XML has.
func (x *extractor) newElement(c *preview.Cluster, n *Node, kind string, id uint32, direction string) (*preview.Element, error) {
	e := &preview.Element{ID: id, Name: elementName(n.name()), Sources: preview.Sources{"*": n.Source()}}
	if kind == "attribute" {
		return x.newAttribute(c, n, e)
	}
	conf := flagConformance(flag(n, "optional"))
	if cn := conformNode(n); cn != nil {
		var err error
		if conf, err = conformance(cn); err != nil {
			return nil, err
		}
	}
	v := &preview.Value{Conformance: conf, Fields: []*preview.Value{}}
	e.Conformance, e.Effective = conf.Text, v
	members := "arg"
	switch {
	case kind == "event":
		members = "field"
		v.Priority, e.Priority = n.Attr["priority"], n.Attr["priority"]
		v.Access = eventAccess(n)
	case direction == "request":
		// The XML names a response command only. Without one the command stays
		// without a response, a form the base has too.
		response := ""
		if r := n.Attr["response"]; r != "" {
			response = elementName(r)
		}
		v.Access, v.Response, e.Response = requestAccess(n), response, response
	case direction == "response":
		// What the base gives every response.
		v.Access = &preview.Access{RW: "RW", ReadPriv: "V", WritePriv: "O"}
		if flag(n, "isFabricScoped") {
			v.Access.Fabric = "F"
		}
	default:
		return nil, fmt.Errorf("%s: a command without a direction", n.Source())
	}
	v.Direction, e.Direction = direction, direction
	if largeMessage(n) {
		v.Quality = map[string]bool{"largeMessage": true}
	}
	for _, m := range n.All(members) {
		f := x.newField(c, m)
		if f == nil {
			continue
		}
		if s := fieldFabric(v.Access); s != "" && f.Access == nil {
			f.Access = &preview.Access{Fabric: s}
		}
		v.Fields = append(v.Fields, f)
	}
	if kind == "event" && v.Access.Fabric == "S" {
		// A fabric-sensitive event ends with the fabric it goes to, as in the
		// base (all of its events but AccountLogin's LoggedOut) and in
		// connectedhomeip's generated events; the XML states the flag alone.
		v.Fields = append(v.Fields, clone(x.fabricIndex))
		e.Sources["fields.FabricIndex"] = "base"
	}
	return e, nil
}

// fabricScoped reports whether an attribute's entries are fabric-scoped: a
// struct with the FabricIndex field.
func (x *extractor) fabricScoped(c *preview.Cluster, v *preview.Value) bool {
	if v.Entry == nil {
		return false
	}
	name := v.Entry.Type
	for _, d := range c.Datatypes {
		if d.Name == name {
			return slices.ContainsFunc(d.Fields, func(f *preview.Value) bool { return f.Name == "FabricIndex" })
		}
	}
	return false
}
