// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/parity/preview"
)

// newCluster is a cluster only the XML has, and the cluster of the base with the
// same base cluster its other aspects are from. The name is the module's; the
// fills state the shared base with its source.
//
// The XML does not state a cluster's classification, so it is inherited along the
// base clusters, as matter.js does (packages/model/src/models/ClusterModel.ts:63-69,
// effectiveClassification): class is what the base cluster states, and classAt
// the line of matter.js with it.
type newCluster struct{ name, sibling, class, classAt string }

var newClusters = map[uint32]newCluster{
	0x0063: {
		name: "ThermostatMode", sibling: "LaundryWasherMode",
		class: "application", classAt: "packages/model/src/standard/elements/mode-base.element.ts:19",
	},
	0x0434: {
		name: "SmokeConcentrationMeasurement", sibling: "CarbonMonoxideConcentrationMeasurement",
		class: "application", classAt: "packages/model/src/standard/elements/concentration-measurement.element.ts:18",
	},
}

// standardIDs is the end of the ids the specification gives: the XML has
// clusters and device types of its own above.
const standardIDs = 0x7FFF

// newClusters adds the clusters only the XML has; one that is neither in the
// table nor withheld is an error.
func (x *extractor) newClusters() {
	ids := make([]uint32, 0, len(x.clusters))
	for id := range x.clusters {
		if id <= standardIDs && !slices.ContainsFunc(x.base.Clusters, func(c *preview.Cluster) bool { return c.ID == id }) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		z := x.clusters[id]
		if x.withheldID("cluster", id, elementName(z.node.Kid("name").Text)) {
			continue
		}
		def, ok := newClusters[id]
		if !ok {
			x.unlisted("cluster", elementName(z.node.Kid("name").Text), z.node)
			continue
		}
		sibling := x.base.Cluster(def.sibling)
		template := clone(sibling)
		template.ID, template.Name = id, def.name
		x.fresh = true
		ch := &preview.ClusterChange{ID: id, Name: def.name, New: true, Sources: preview.Sources{"*": z.node.Source()}}
		made := x.cluster(template, z, ch)
		x.fresh = false
		if made == nil {
			continue
		}
		from := "base:" + def.sibling
		// The base cluster is a fill: the XML does not name it.
		ch.Classification, ch.Revision = def.class, made.Revision
		ch.Sources["base"], ch.Sources["classification"] = "fill:"+def.name+".base", "matterjs:"+def.classAt
		for _, f := range made.Features {
			f.Sources = whole(f.Sources, from)
		}
		for _, list := range [][]*preview.Element{made.Attributes, made.Commands, made.Events} {
			for _, e := range list {
				e.Sources = whole(e.Sources, from)
			}
		}
		for _, d := range made.Datatypes {
			d.Sources = whole(d.Sources, from)
		}
		ch.Features, ch.Attributes, ch.Commands, ch.Events, ch.Datatypes = made.Features, made.Attributes, made.Commands, made.Events, made.Datatypes
		x.out.Clusters = append(x.out.Clusters, ch)
	}
}

// unlisted offers a whole cluster or device type only the XML has. The lists
// have to reject it: lifting one takes a decision, not the extractor.
func (x *extractor) unlisted(kind, name string, n *Node) {
	if x.accept(Change{Path: name, Aspect: presence, Zap: present, Base: absent, Source: n.Source()}) && !x.in.Survey {
		x.fail("%s: the %s %s is neither lifted nor withheld nor rejected", n.Source(), kind, name)
	}
}

// whole makes the sources of an element complete: what it does not name is the
// sibling's.
func whole(s preview.Sources, from string) preview.Sources {
	if s == nil {
		s = preview.Sources{}
	}
	if s["*"] == "" || s["*"] == "base" {
		s["*"] = from
	}
	return s
}

// withheldID reports whether the lists withhold an element only the XML has;
// the entry states its id and the XML's name.
func (x *extractor) withheldID(kind string, id uint32, name string) bool {
	w := x.withheld(kind, name, true)
	if w == nil {
		return false
	}
	if w.ID == nil || *w.ID != id {
		x.fail("withheld: %s %s has the id 0x%04X in the XML", kind, name, id)
	}
	return true
}

// deviceTypes compares the device types and puts in, whole, each that
// differs.
func (x *extractor) deviceTypes(files []*File) {
	names := map[uint32]string{}
	for _, c := range x.base.Clusters {
		if x.withheld("cluster", c.Name, false) == nil {
			names[c.ID] = c.Name
		}
	}
	for _, c := range x.out.Clusters {
		names[c.ID] = c.Name
	}
	for _, f := range files {
		for _, n := range f.Root.All("deviceType") {
			id, err := strconv.ParseUint(n.Kid("deviceId").Text, 0, 32)
			if err != nil {
				x.fail("%s: deviceId: %w", n.Source(), err)
				continue
			}
			if id > standardIDs {
				continue
			}
			i := slices.IndexFunc(x.base.DeviceTypes, func(d *preview.DeviceType) bool { return uint64(d.ID) == id })
			if i < 0 {
				if name := elementName(n.Kid("typeName").Text); !x.withheldID("deviceType", uint32(id), name) {
					x.unlisted("device type", name, n)
				}
				continue
			}
			d := x.base.DeviceTypes[i]
			if x.withheld("deviceType", d.Name, false) == nil {
				x.deviceType(clone(d), n, names)
			}
		}
	}
}

// deviceType compares one device type. The XML's cluster entry has two flags per
// side: whether the cluster is there and whether that is locked. Present and
// locked is mandatory, neither is optional; the other two are no statement, nor
// is "optional" against a condition of the base. The clusters the Base device type
// has are not looked at: the XML repeats them for every device type. Binding is
// one of them: the Base device type requires it of every simple client, which
// the XML writes out at most of these, not at each.
func (x *extractor) deviceType(d *preview.DeviceType, n *Node, names map[uint32]string) {
	e := &deviceEdit{x: x, d: d, src: preview.Sources{}, names: names}
	if rev := n.Kid("revision"); rev != nil && e.change(d.Name, "revision", rev.Text, strconv.Itoa(d.Revision), rev, "revision") {
		d.Revision, _ = strconv.Atoi(rev.Text)
		e.deviceTypeList()
	}
	for _, inc := range n.Kid("clusters").All("include") {
		id, ok := x.byName[inc.Attr["cluster"]]
		if !ok || id > standardIDs || x.baseRequirement(id) {
			continue
		}
		server := e.side(inc, id, "server")
		if r := e.side(inc, id, "client"); server == nil {
			server = r
		}
		if server != nil {
			e.features(inc, server)
		}
	}
	e.withheld()
	if len(e.src) == 0 {
		return
	}
	e.src["*"] = "base"
	d.Sources = e.src
	x.out.DeviceTypes = append(x.out.DeviceTypes, d)
}

// deviceEdit is a device type under comparison.
type deviceEdit struct {
	x     *extractor
	d     *preview.DeviceType
	src   preview.Sources
	names map[uint32]string // the version's clusters
}

func (e *deviceEdit) change(path, aspect, zap, base string, at *Node, key string) bool {
	if zap == base || !e.x.accept(Change{Path: path, Aspect: aspect, Zap: zap, Base: base, Source: at.Source()}) {
		return false
	}
	e.src[key] = at.Source()
	return true
}

// deviceTypeList puts the revision into the entry the base states as the default
// of Descriptor's DeviceTypeList.
func (e *deviceEdit) deviceTypeList() {
	for _, r := range e.d.Effective.Requirements {
		for _, q := range r.Requirements {
			if r.Name != "Descriptor" || q.Name != "DeviceTypeList" || q.Default == nil {
				continue
			}
			var list []map[string]int
			if err := json.Unmarshal(q.Default, &list); err != nil || len(list) == 0 || list[0]["deviceType"] != int(e.d.ID) {
				e.x.fail("%s: the default of DeviceTypeList is not understood", e.d.Name)
				return
			}
			list[0]["revision"] = e.d.Revision
			q.Default, _ = json.Marshal(list)
			e.src["requirements.Descriptor.DeviceTypeList.default"] = "derived:revision"
			return
		}
	}
	e.x.fail("%s: the base states no default of DeviceTypeList", e.d.Name)
}

// side compares the requirement of a cluster on one side and returns it, nil
// without one.
func (e *deviceEdit) side(inc *Node, id uint32, side string) *preview.Requirement {
	here, locked := flag(inc, side), flag(inc, side+"Locked")
	state := ""
	switch {
	case here && locked:
		state = "M"
	case !here && !locked:
		state = "O"
	}
	element := side + "Cluster"
	for _, r := range e.d.Effective.Requirements {
		if r.Element != element || r.ID == nil || *r.ID != id {
			continue
		}
		plain := r.Conformance != nil && (r.Conformance.Text == "M" || r.Conformance.Text == "O" || strings.HasPrefix(r.Conformance.Text, "P,"))
		path := e.d.Name + "." + r.Name + " (" + side + ")"
		if state != "" && plain && e.change(path, "conformance", state, r.Conformance.Text, inc, "requirements."+r.Name+".conformance") {
			r.Conformance = flagConformance(state == "O")
			for _, raw := range e.d.Requirements {
				if raw.ID == id && raw.Element == element {
					raw.Conformance = state
				}
			}
		}
		return r
	}
	if state == "" {
		return nil
	}
	name := e.names[id]
	if name == "" && slices.ContainsFunc(e.x.in.Lists.Withheld, func(w preview.Withheld) bool { return w.Kind == "cluster" && w.ID != nil && *w.ID == id }) {
		e.requirementWithheld(id, state)
		return nil
	}
	if name == "" {
		e.x.unlisted("requirement", e.d.Name+"."+elementName(inc.Attr["cluster"])+" ("+side+")", inc)
		return nil
	}
	if !e.change(e.d.Name+"."+name+" ("+side+")", presence, state, absent, inc, "requirements."+name) {
		return nil
	}
	r := &preview.Requirement{
		Element: element, Name: name, ID: u32(id), Conformance: flagConformance(state == "O"),
		Referent: &preview.Referent{ID: u32(id), Name: name},
	}
	// Behind the other clusters, before the composed device types.
	at := len(e.d.Effective.Requirements)
	for at > 0 && !strings.HasSuffix(e.d.Effective.Requirements[at-1].Element, "Cluster") {
		at--
	}
	e.d.Effective.Requirements = slices.Insert(e.d.Effective.Requirements, at, r)
	at = slices.IndexFunc(e.d.Requirements, func(q *preview.RawRequirement) bool { return q.ID > id })
	if at < 0 {
		at = len(e.d.Requirements)
	}
	e.d.Requirements = slices.Insert(e.d.Requirements, at, &preview.RawRequirement{ID: id, Name: name, Element: element, Conformance: state})
	return r
}

// features compares the feature requirements of a cluster.
func (e *deviceEdit) features(inc *Node, r *preview.Requirement) {
	list := inc.Kid("features")
	if list == nil {
		return
	}
	for _, n := range list.All("feature") {
		cn := conformNode(n)
		if cn == nil {
			e.x.fail("%s: a feature requirement without a conformance", n.Source())
			continue
		}
		conf, err := conformance(cn)
		if err != nil {
			e.x.errs = append(e.x.errs, err)
			continue
		}
		code := n.Attr["code"]
		path := e.d.Name + "." + r.Name + " (" + strings.TrimSuffix(r.Element, "Cluster") + ")." + code
		i := slices.IndexFunc(r.Requirements, func(q *preview.Requirement) bool {
			return q.Element == "feature" && canonical(q.Name) == canonical(code)
		})
		if i >= 0 {
			if e.x.conformanceDiffers(path, conf, r.Requirements[i].Conformance, n) {
				r.Requirements[i].Conformance = conf
				e.src["requirements."+r.Name+"."+code+".conformance"] = n.Source()
			}
			continue
		}
		if !e.change(path, presence, conf.Text, absent, n, "requirements."+r.Name+"."+code) {
			continue
		}
		bit, known := e.featureBit(*r.ID, code)
		if !known {
			e.x.fail("%s: %s has no feature %s", n.Source(), r.Name, code)
			continue
		}
		r.Requirements = append(r.Requirements, &preview.Requirement{
			Element: "feature", Name: code, Conformance: conf, Referent: &preview.Referent{Name: code, Bit: &bit},
		})
		for _, c := range descend(cn, "condition") {
			e.condition(c)
		}
	}
}

// featureBit finds a feature in the version's cluster.
func (e *deviceEdit) featureBit(id uint32, code string) (int, bool) {
	var lists [][]*preview.Feature
	for _, c := range e.x.out.Clusters {
		if c.ID == id {
			lists = append(lists, c.Features)
		}
	}
	for _, c := range e.x.base.Clusters {
		if c.ID == id {
			lists = append(lists, c.Features)
		}
	}
	for _, list := range lists {
		for _, f := range list {
			if f.Name == code {
				return f.Bit, true
			}
		}
	}
	return 0, false
}

// condition declares a condition a new feature requirement depends on and no
// device type of the base has: the XML names a condition only where it is used,
// so the device type that uses it states it.
func (e *deviceEdit) condition(n *Node) {
	name := n.Attr["name"]
	if e.x.condition(name) || slices.Contains(e.d.Effective.Conditions, name) {
		return
	}
	if e.change(e.d.Name+"."+name, "condition", present, absent, n, "conditions."+name) {
		e.d.Effective.Conditions = append(slices.Clone(e.d.Effective.Conditions), name)
	}
}

// requirementWithheld holds an optional requirement of a withheld cluster to
// the lists: the entry of the cluster names the device type.
func (e *deviceEdit) requirementWithheld(id uint32, state string) {
	if e.x.in.Survey {
		return
	}
	for i := range e.x.in.Lists.Withheld {
		w := &e.x.in.Lists.Withheld[i]
		if w.Kind != "cluster" || w.ID == nil || *w.ID != id {
			continue
		}
		if state == "O" && slices.Contains(w.OptionalFor, e.d.Name) {
			e.x.usedOptional[w.Path+" "+e.d.Name] = true
			return
		}
		e.x.fail("device type %s requires the withheld cluster %s (%s) and is not listed with it", e.d.Name, w.Path, state)
		return
	}
	e.x.fail("device type %s requires the cluster 0x%04X, which the version does not have", e.d.Name, id)
}

// withheld takes out the optional requirements of a cluster the base has and the
// lists withhold.
func (e *deviceEdit) withheld() {
	keep := func(r *preview.Requirement) bool {
		if r.ID == nil || !strings.HasSuffix(r.Element, "Cluster") || e.names[*r.ID] != "" {
			return true
		}
		state := "M"
		if r.Conformance != nil && r.Conformance.Text == "O" {
			state = "O"
		}
		e.requirementWithheld(*r.ID, state)
		e.src["requirements."+r.Name] = "withheld"
		e.d.Requirements = slices.DeleteFunc(e.d.Requirements, func(q *preview.RawRequirement) bool {
			return q.ID == *r.ID && q.Element == r.Element
		})
		return false
	}
	e.d.Effective.Requirements = slices.DeleteFunc(e.d.Effective.Requirements, func(r *preview.Requirement) bool { return !keep(r) })
}

// condition reports whether a device type of the base declares a condition.
func (x *extractor) condition(name string) bool {
	return slices.ContainsFunc(slices.Concat(x.base.DeviceTypes, x.baseTypes), func(d *preview.DeviceType) bool {
		return slices.ContainsFunc(d.Effective.Conditions, func(c string) bool { return canonical(c) == canonical(name) })
	})
}

// baseRequirement reports whether the Base device type states a cluster.
func (x *extractor) baseRequirement(id uint32) bool {
	return slices.ContainsFunc(x.baseTypes, func(d *preview.DeviceType) bool {
		return slices.ContainsFunc(d.Effective.Requirements, func(r *preview.Requirement) bool { return r.ID != nil && *r.ID == id })
	})
}

// descend finds the nodes of a tag anywhere below a node.
func descend(n *Node, tag string) []*Node {
	out := n.All(tag)
	for _, k := range n.Kids {
		out = append(out, descend(k, tag)...)
	}
	return out
}
