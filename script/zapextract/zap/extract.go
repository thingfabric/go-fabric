// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/parity"
	"thingfabric.dev/go-fabric/parity/preview"
)

// Input is what an overlay is made of.
type Input struct {
	Version string
	Tree    *Tree

	// Base is parity/schema.json.
	Base []byte

	// Matter are the version's revisions ([Revisions]).
	Matter preview.Matter

	Stamps *preview.Stamps
	Lists  *preview.Lists

	// Survey leaves the lists' completeness unchecked: an element only the XML
	// has and no list names is a change, not an error.
	Survey bool
}

// Change is a value of the XML that differs from the base's, or an element only
// one of the two has. Path and Aspect are those of [preview.Rejected].
type Change struct {
	Path, Aspect string
	Zap, Base    string
	Source       string
}

func (c Change) String() string {
	return fmt.Sprintf("%s %s: zap %q, base %q (%s)", c.Path, c.Aspect, c.Zap, c.Base, c.Source)
}

// Result is an extraction's outcome.
type Result struct {
	Overlay *preview.Overlay

	// Changes are the changes that went into the overlay, in its order.
	Changes []Change

	// Rejected are the entries of the lists that were met.
	Rejected []preview.Rejected

	// UnusedTypes are the entries of the type tables no element needed.
	UnusedTypes []string
}

// present and absent are the values of the aspect "presence".
const (
	presence = "presence"
	present  = "present"
	absent   = "absent"
)

type extractor struct {
	in      Input
	base    *preview.Base
	builtin map[string]preview.Value // the base's unscoped types by name
	global  map[string]preview.Value // the global data types by canonical name

	// fabricIndex is the member every fabric-scoped struct of the base ends
	// with; the XML writes "isFabricScoped" for it.
	fabricIndex *preview.Value

	clusters map[uint32]*zapCluster
	byName   map[string]uint32 // the XML's cluster names

	// baseTypes are the base's device types the others build on.
	baseTypes []*preview.DeviceType

	// fresh is set while a cluster only the XML has is made from its sibling.
	fresh bool

	usedRejected map[int]bool
	usedWithheld map[int]bool
	usedOptional map[string]bool // "<cluster> <device type>" of a withheld requirement
	usedTypes    map[string]bool // entries of typeNames and clusterTypes

	out       *preview.Overlay
	changes   []Change
	goneCount int
	errs      []error
}

// zapCluster is a cluster of the XML with the data types its files give it.
type zapCluster struct {
	node  *Node
	types []*Node
}

// Extract makes the overlay. An entry of the lists that nothing uses is an
// error, as is anything the extractor has no rule for.
func Extract(in Input) (*Result, error) {
	x := &extractor{
		in: in, clusters: map[uint32]*zapCluster{}, byName: map[string]uint32{},
		usedRejected: map[int]bool{}, usedWithheld: map[int]bool{}, usedOptional: map[string]bool{}, usedTypes: map[string]bool{},
	}
	var err error
	if x.base, err = preview.DecodeBase(in.Base); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(x.base.Rest["baseDeviceTypes"], &x.baseTypes); err != nil {
		return nil, fmt.Errorf("baseDeviceTypes: %w", err)
	}
	files, err := in.Tree.Supply(in.Stamps)
	if err != nil {
		return nil, err
	}
	if err := x.indexBase(); err != nil {
		return nil, err
	}
	if err := x.indexFiles(files); err != nil {
		return nil, err
	}
	x.out = &preview.Overlay{
		Version: in.Version,
		Source: preview.OverlaySource{
			Repository: Repository, Commit: in.Tree.Commit, Path: Dir, Stamp: in.Stamps.Expected, Base: "parity/schema.json",
		},
		Matter: in.Matter, Clusters: []*preview.ClusterChange{}, DeviceTypes: []*preview.DeviceType{}, Removed: []preview.Removed{},
	}
	x.withheldOfBase()
	for _, c := range x.base.Clusters {
		if z := x.clusters[c.ID]; z != nil && x.withheld("cluster", c.Name, false) == nil {
			x.cluster(c, z, nil)
		}
	}
	x.newClusters()
	x.deviceTypes(files)
	for i := range in.Lists.Rejected {
		if r := in.Lists.Rejected[i]; !x.usedRejected[i] && !in.Survey {
			x.fail("rejected: %s %s (zap %q) is no value of the XML that differs from the base's", r.Path, r.Aspect, r.Zap)
		}
	}
	for i := range in.Lists.Withheld {
		if w := in.Lists.Withheld[i]; !x.usedWithheld[i] {
			x.fail("withheld: %s %s is no element the overlay would have", w.Kind, w.Path)
		}
		for _, d := range in.Lists.Withheld[i].OptionalFor {
			if !in.Survey && !x.usedOptional[in.Lists.Withheld[i].Path+" "+d] {
				x.fail("withheld: %s has no optional requirement of %s", d, in.Lists.Withheld[i].Path)
			}
		}
	}
	if err := errors.Join(x.errs...); err != nil {
		return &Result{Overlay: x.out, Changes: x.changes}, err
	}
	slices.SortStableFunc(x.out.Clusters, func(a, b *preview.ClusterChange) int { return int(a.ID) - int(b.ID) })
	out := &Result{Overlay: x.out, Changes: x.changes, UnusedTypes: x.unusedTypes()}
	for i, r := range in.Lists.Rejected {
		if x.usedRejected[i] {
			out.Rejected = append(out.Rejected, r)
		}
	}
	return out, nil
}

func (x *extractor) fail(format string, args ...any) {
	x.errs = append(x.errs, fmt.Errorf(format, args...))
}

// indexBase collects the types of the base.
func (x *extractor) indexBase() error {
	x.builtin, x.global = map[string]preview.Value{}, map[string]preview.Value{}
	var globals []*preview.Datatype
	if err := json.Unmarshal(x.base.Rest["globalDatatypes"], &globals); err != nil {
		return fmt.Errorf("globalDatatypes: %w", err)
	}
	for _, d := range globals {
		v := preview.Value{Type: d.Name, Metatype: d.Metatype, Primitive: d.Primitive, Scope: "global"}
		x.builtin[d.Name], x.global[canonical(d.Name)] = v, v
	}
	var definitions []struct {
		Name      string
		Datatypes []*preview.Datatype
	}
	if err := json.Unmarshal(x.base.Rest["definitions"], &definitions); err != nil {
		return fmt.Errorf("definitions: %w", err)
	}
	for _, def := range definitions {
		for _, d := range def.Datatypes {
			// A cluster of the base refers to them with this name and scope.
			x.global[canonical(d.Name)] = preview.Value{Type: def.Name + "." + d.Name, Metatype: d.Metatype, Primitive: d.Primitive, Scope: "cluster"}
		}
	}
	var see func(v *preview.Value)
	see = func(v *preview.Value) {
		if v == nil {
			return
		}
		if v.Scope == "" && v.Type != "" {
			x.builtin[v.Type] = preview.Value{Type: v.Type, Metatype: v.Metatype, Primitive: v.Primitive}
		}
		if strings.Contains(v.Type, ".") {
			// A type of another cluster, or of the shared definitions.
			x.global[canonical(v.Type)] = preview.Value{Type: v.Type, Metatype: v.Metatype, Primitive: v.Primitive, Scope: v.Scope}
		}
		see(v.Entry)
		for _, f := range v.Fields {
			see(f)
		}
	}
	for _, c := range x.base.Clusters {
		for _, list := range [][]*preview.Element{c.Attributes, c.Commands, c.Events} {
			for _, e := range list {
				see(e.Effective)
			}
		}
		for _, d := range c.Datatypes {
			for _, f := range d.Fields {
				see(f)
				if f.ID != nil && *f.ID == 254 && f.Conformance.Text == "M" {
					x.fabricIndex = f
				}
			}
		}
	}
	return nil
}

// indexFiles collects the XML's clusters and their data types.
func (x *extractor) indexFiles(files []*File) error {
	for _, f := range files {
		for _, n := range f.Root.All("cluster") {
			code := n.Kid("code")
			if code == nil {
				continue
			}
			id, err := strconv.ParseUint(code.Text, 0, 32)
			if err != nil {
				return fmt.Errorf("%s: cluster code: %w", n.Source(), err)
			}
			if x.clusters[uint32(id)] != nil {
				return fmt.Errorf("%s: cluster 0x%04X is defined twice", n.Source(), id)
			}
			x.clusters[uint32(id)] = &zapCluster{node: n}
			x.byName[n.Kid("name").Text] = uint32(id)
		}
	}
	for _, f := range files {
		for _, tag := range []string{"enum", "bitmap", "struct"} {
			for _, n := range f.Root.All(tag) {
				for _, k := range n.All("cluster") {
					if id, ok := k.ID("code"); ok && x.clusters[id] != nil {
						c := x.clusters[id]
						c.types = append(c.types, n)
					}
				}
			}
		}
	}
	return nil
}

// accept records a change, unless the lists reject it.
func (x *extractor) accept(ch Change) bool {
	for i, r := range x.in.Lists.Rejected {
		if r.Path == ch.Path && r.Aspect == ch.Aspect && r.Zap == ch.Zap {
			x.usedRejected[i] = true
			return false
		}
	}
	x.changes = append(x.changes, ch)
	return true
}

// withheld finds an entry of the withheld list; mark counts it as used.
func (x *extractor) withheld(kind, path string, mark bool) *preview.Withheld {
	for i := range x.in.Lists.Withheld {
		if w := &x.in.Lists.Withheld[i]; w.Kind == kind && w.Path == path {
			if mark {
				x.usedWithheld[i] = true
			}
			return w
		}
	}
	return nil
}

// withheldOfBase removes the clusters and device types of the base the lists
// withhold.
func (x *extractor) withheldOfBase() {
	for _, c := range x.base.Clusters {
		if x.withheld("cluster", c.Name, true) != nil {
			x.out.Removed = append(x.out.Removed, preview.Removed{Kind: "cluster", Path: c.Name, Source: "withheld"})
		}
	}
	for _, d := range x.base.DeviceTypes {
		if x.withheld("deviceType", d.Name, true) != nil {
			x.out.Removed = append(x.out.Removed, preview.Removed{Kind: "deviceType", Path: d.Name, Source: "withheld"})
		}
	}
}

// clone copies a value of the base before it is changed.
func clone[T any](v *T) *T {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // a value just decoded encodes
	}
	out := new(T)
	if err := json.Unmarshal(data, out); err != nil {
		panic(err)
	}
	return out
}

// cluster compares a cluster of the base with the XML's and adds what differs.
// fresh is the entry of a new cluster, whose template c is; nil otherwise.
func (x *extractor) cluster(c *preview.Cluster, z *zapCluster, fresh *preview.ClusterChange) *preview.Cluster {
	ch := &preview.ClusterChange{ID: c.ID, Name: c.Name}
	if fresh != nil {
		ch = fresh
	}
	rev, src := revision(z.node)
	if rev == 0 {
		x.fail("%s: no ClusterRevision", z.node.Source())
		return nil
	}
	next := clone(c)
	// Data types first: the elements refer to them, the new ones too.
	x.datatypes(next, z, ch)
	x.features(next, z, ch)
	next.Attributes = x.elements(next, z, ch, "attribute")
	next.Commands = x.elements(next, z, ch, "command")
	next.Events = x.elements(next, z, ch, "event")
	x.datatypesGone(next, z)
	if rev != c.Revision && x.withheld("revision", c.Name, true) == nil && (fresh != nil || x.accept(Change{
		Path: c.Name, Aspect: "revision", Zap: strconv.Itoa(rev), Base: strconv.Itoa(c.Revision), Source: src,
	})) {
		next.Revision = rev
		ch.Revision = rev
		if ch.Sources == nil {
			ch.Sources = preview.Sources{}
		}
		ch.Sources["revision"] = src
		x.revisionAttribute(next, ch, rev)
	}
	if fresh == nil && (ch.Revision != 0 || len(ch.Features)+len(ch.Attributes)+len(ch.Commands)+len(ch.Events)+len(ch.Datatypes) > 0) {
		x.out.Clusters = append(x.out.Clusters, ch)
	}
	return next
}

// revision reads a cluster's ClusterRevision.
func revision(n *Node) (rev int, source string) {
	for _, g := range n.All("globalAttribute") {
		if code, _ := g.Number("code"); code == 0xFFFD {
			v, _ := g.Small("value")
			return v, g.Source()
		}
	}
	return 0, ""
}

// revisionAttribute puts the revision into the ClusterRevision attribute, whose
// default the base states it as.
func (x *extractor) revisionAttribute(c *preview.Cluster, ch *preview.ClusterChange, rev int) {
	for i, a := range c.Attributes {
		if a.ID != 0xFFFD {
			continue
		}
		a = clone(a)
		value := json.RawMessage(strconv.Itoa(rev))
		a.Default, a.Effective.Default = value, value
		a.Sources = preview.Sources{"*": "base", "default": "derived:revision"}
		c.Attributes[i] = a
		ch.Attributes = append(ch.Attributes, a)
		return
	}
	x.fail("cluster %s states no ClusterRevision attribute in the base", c.Name)
}

func (x *extractor) features(c *preview.Cluster, z *zapCluster, ch *preview.ClusterChange) {
	seen := map[int]bool{}
	var nodes []*Node
	if list := z.node.Kid("features"); list != nil {
		nodes = list.All("feature")
	}
	for _, n := range nodes {
		bit, ok := n.Small("bit")
		cn := conformNode(n)
		if !ok || cn == nil {
			x.fail("%s: a feature without a bit or a conformance", n.Source())
			continue
		}
		seen[bit] = true
		conf, err := conformance(cn)
		if err != nil {
			x.errs = append(x.errs, err)
			continue
		}
		i := slices.IndexFunc(c.Features, func(f *preview.Feature) bool { return f.Bit == bit })
		if i < 0 {
			path := c.Name + "." + n.Attr["code"]
			if w := x.withheld("feature", path, true); w != nil {
				if w.ID == nil || int64(*w.ID) != int64(bit) {
					x.fail("withheld: the feature %s is bit %d (%s)", path, bit, n.Source())
				}
				continue
			}
			if !x.accept(Change{Path: path, Aspect: presence, Zap: present, Base: absent, Source: n.Source()}) {
				continue
			}
			f := &preview.Feature{Name: n.Attr["code"], Bit: bit, Conformance: conf.Text, Sources: preview.Sources{"*": n.Source()}}
			f.Effective.Title, f.Effective.Conformance = elementName(n.Attr["name"]), conf
			c.Features = append(c.Features, f)
			ch.Features = append(ch.Features, f)
			continue
		}
		f := clone(c.Features[i])
		path := c.Name + "." + f.Name
		src := preview.Sources{}
		if canonical(n.Attr["code"]) != canonical(f.Name) && x.accept(Change{Path: path, Aspect: "name", Zap: n.Attr["code"], Base: f.Name, Source: n.Source()}) {
			f.Name, src["name"] = n.Attr["code"], n.Source()
		}
		if x.conformanceDiffers(path, conf, f.Effective.Conformance, cn) {
			f.Conformance, f.Effective.Conformance, src["conformance"] = conf.Text, conf, cn.Source()
		}
		if len(src) > 0 {
			src["*"] = "base"
			f.Sources = src
			c.Features[i] = f
			ch.Features = append(ch.Features, f)
		}
	}
	for _, f := range slices.Clone(c.Features) {
		if !seen[f.Bit] {
			x.gone(c, "feature", f.Name, f.Effective.Conformance, z.node)
		}
	}
}

// conformanceDiffers compares two conformances and offers the difference.
func (x *extractor) conformanceDiffers(path string, zap, base *preview.Conformance, n *Node) bool {
	zk, err1 := conformanceKey(zap)
	bk, err2 := conformanceKey(base)
	if err := errors.Join(err1, err2); err != nil {
		x.fail("%s: %w", path, err)
		return false
	}
	if zk == bk {
		return false
	}
	text := ""
	if base != nil {
		text = base.Text
	}
	return x.accept(Change{Path: path, Aspect: "conformance", Zap: zap.Text, Base: text, Source: n.Source()})
}

// gone offers the removal of an element the XML's cluster does not have. An
// element the base states as deprecated or disallowed is no change: the XML
// leaves those out in every version.
func (x *extractor) gone(c *preview.Cluster, kind, name string, conf *preview.Conformance, n *Node) {
	if conf != nil && (conf.Text == "X" || conf.Text == "D") {
		return
	}
	text := ""
	if conf != nil {
		text = " " + conf.Text
	}
	if !x.accept(Change{Path: c.Name + "." + name, Aspect: presence, Zap: absent, Base: present + text, Source: n.Source()}) {
		return
	}
	x.goneCount++
	if !x.fresh {
		x.out.Removed = append(x.out.Removed, preview.Removed{Kind: kind, Path: c.Name + "." + name, Source: n.Source() + " " + absent})
	}
	switch kind {
	case "feature":
		c.Features = slices.DeleteFunc(c.Features, func(f *preview.Feature) bool { return f.Name == name })
	case "datatype":
		c.Datatypes = slices.DeleteFunc(c.Datatypes, func(d *preview.Datatype) bool { return d.Name == name })
	}
}

// flag reads a boolean attribute.
func flag(n *Node, name string) bool { return strings.EqualFold(n.Attr[name], "true") }

// Generate makes the overlay of a version in preview from a checkout and the
// committed lists.
func Generate(root, commit, version string) (*Result, error) {
	in, err := Load(root, commit, version)
	if err != nil {
		return nil, err
	}
	return Extract(in)
}

// Load collects what [Extract] needs.
func Load(root, commit, version string) (Input, error) {
	in := Input{Version: version, Base: parity.SchemaJSON()}
	var err error
	if in.Tree, err = Read(root, commit); err != nil {
		return in, err
	}
	if in.Matter, err = Revisions(root, commit, version); err != nil {
		return in, err
	}
	if in.Stamps, err = preview.LoadStamps(version); err != nil {
		return in, err
	}
	in.Lists, err = preview.LoadLists(version)
	return in, err
}
