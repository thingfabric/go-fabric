// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to support/codegen/src/chipdm/load-data-model.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to support/codegen/src/chipdm/translate-conformance.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to support/codegen/src/chipdm/translate-constraint.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to support/codegen/src/chipdm/translate-aspects.ts (matter.js) — pin lifts are followed function by function.

package chipdm

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The CHIP data model XML, read the way matter.js reads it
// (support/codegen/src/chipdm/load-data-model.ts, translate-conformance.ts,
// translate-constraint.ts, translate-aspects.ts, values.ts). Only what the
// comparison uses is kept: no summaries, no revision history, no PICS codes.

// xmlNode is a generic element of a data model document.
type xmlNode struct {
	XMLName  xml.Name
	Attrs    []xml.Attr `xml:",any,attr"`
	Children []*xmlNode `xml:",any"`
	Text     string     `xml:",chardata"`
}

func (n *xmlNode) tag() string { return n.XMLName.Local }

func (n *xmlNode) attr(name string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value, true
		}
	}
	return "", false
}

func (n *xmlNode) str(name string) string {
	v, _ := n.attr(name)
	return v
}

func (n *xmlNode) children(names ...string) []*xmlNode {
	if len(names) == 0 {
		return n.Children
	}
	var out []*xmlNode
	for _, c := range n.Children {
		if slices.Contains(names, c.tag()) {
			out = append(out, c)
		}
	}
	return out
}

func (n *xmlNode) child(names ...string) *xmlNode {
	for _, c := range n.Children {
		if slices.Contains(names, c.tag()) {
			return c
		}
	}
	return nil
}

// num is matter.js xml.ts num: an absent attribute is nil, a non-numeric
// one an error.
func (n *xmlNode) num(name string) (*uint32, error) {
	v, ok := n.attr(name)
	if !ok {
		return nil, nil
	}
	parsed, err := strconv.ParseUint(strings.TrimSpace(v), 0, 32)
	if err != nil {
		return nil, fmt.Errorf("<%s %s=%q> is not numeric", n.tag(), name, v)
	}
	return u32(uint32(parsed)), nil
}

// asInt narrows a parsed XML number to int. The numbers that take this path
// are revisions and choice counts; a value past the int32 range is not one a
// data model states, and int is 32 bits wide on some platforms, so it is held
// at the bound instead of wrapping.
func asInt(v uint32) int {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(v)
}

// maybeNum is matter.js xml.ts maybeNum: a non-numeric value (a "code"
// naming a feature) is no number rather than an error.
func (n *xmlNode) maybeNum(name string) *uint32 {
	v, err := n.num(name)
	if err != nil {
		return nil
	}
	return v
}

func (n *xmlNode) boolean(name string) (bool, error) {
	v, ok := n.attr(name)
	if !ok {
		return false, nil
	}
	switch v {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("<%s %s=%q> is not boolean", n.tag(), name, v)
}

func parseXMLDocument(data []byte, filename string) (*xmlNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var root xmlNode
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	// Anything but white space and comments after the root is malformed.
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filename, err)
		}
		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, fmt.Errorf("%s: content after the root element", filename)
			}
		default:
			return nil, fmt.Errorf("%s: content after the root element", filename)
		}
	}
	return &root, nil
}

// xmlLoader accumulates one data model directory.
type xmlLoader struct {
	model Model
	// idsOnly: a device type whose requirements do not load is kept with
	// its id and name (the level cross-check reads presence only, from
	// data model versions the full loader was not written for).
	idsOnly bool
}

func (l *xmlLoader) uncompared(aspect string, n int) {
	if n == 0 {
		return
	}
	if l.model.Uncompared == nil {
		l.model.Uncompared = map[string]int{}
	}
	l.model.Uncompared[aspect] += n
}

// addFile reads one XML file of the clusters, device_types or globals
// directory. Namespace files are not compared (the snapshot carries no
// semantic namespaces) and are not passed here.
func (l *xmlLoader) addFile(dir, filename string, data []byte) error {
	root, err := parseXMLDocument(data, filename)
	if err != nil {
		return err
	}
	switch dir {
	case "clusters":
		clusters, err := loadCluster(root, filename)
		if err != nil {
			return err
		}
		for _, c := range clusters {
			if c.ID == nil {
				l.model.BaseClusters = append(l.model.BaseClusters, c)
			} else {
				l.model.Clusters = append(l.model.Clusters, c)
			}
		}
	case "device_types":
		dt, err := loadDeviceType(root, filename)
		if err != nil && l.idsOnly {
			dt, err = deviceTypeID(root, filename)
		}
		if err != nil {
			return err
		}
		l.model.DeviceTypes = append(l.model.DeviceTypes, dt)
	case "globals":
		for _, node := range root.Children {
			if node.tag() == "command" {
				// Global commands (AtomicRequest, AtomicResponse) are compared
				// neither here nor in matter.js, whose model has them per
				// cluster (load-data-model.ts globalCommands).
				l.uncompared("global commands", 1)
				continue
			}
			dt, err := loadDatatype(node)
			if err != nil {
				return fmt.Errorf("%s: %w", filename, err)
			}
			l.model.Globals = append(l.model.Globals, dt)
		}
	default:
		return fmt.Errorf("%s: unknown data model directory %q", filename, dir)
	}
	return nil
}

// finish orders the model deterministically.
func (l *xmlLoader) finish() *Model {
	m := &l.model
	slices.SortFunc(m.Clusters, func(a, b *Cluster) int { return int(*a.ID) - int(*b.ID) })
	slices.SortFunc(m.BaseClusters, func(a, b *Cluster) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(m.DeviceTypes, func(a, b *DeviceType) int {
		switch {
		case a.ID == nil && b.ID == nil:
			return strings.Compare(a.Name, b.Name)
		case a.ID == nil:
			return -1
		case b.ID == nil:
			return 1
		}
		return int(*a.ID) - int(*b.ID)
	})
	slices.SortFunc(m.Globals, func(a, b *Element) int { return strings.Compare(a.Name, b.Name) })
	return m
}

var clusterSuffix = regexp.MustCompile(`\s*Cluster$`)

// loadCluster mirrors load-data-model.ts loadCluster: a file defines one
// cluster, a family sharing one definition, or a base cluster without id.
func loadCluster(root *xmlNode, filename string) ([]*Cluster, error) {
	if root.tag() != "cluster" {
		return nil, fmt.Errorf("%s: root element is <%s>, expected <cluster>", filename, root.tag())
	}
	revision := 1
	if r, err := root.num("revision"); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	} else if r != nil {
		revision = asInt(*r)
	}
	template := Cluster{Revision: revision}
	if cl := root.child("classification"); cl != nil {
		template.Classification = clusterClassification(cl)
		template.Base = cl.str("baseCluster")
	}

	var err error
	if template.Features, err = collect(root, "features", []string{"feature"}, loadFeature); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	if template.Attributes, err = collect(root, "attributes", []string{"attribute"}, loadValue); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	if template.Commands, err = collect(root, "commands", []string{"command"}, loadCommand); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	if template.Events, err = collect(root, "events", []string{"event"}, loadEvent); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	if template.Datatypes, err = collect(root, "dataTypes", nil, loadDatatype); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}

	var identities []*xmlNode
	if ids := root.child("clusterIds"); ids != nil {
		identities = ids.children("clusterId")
	}
	var instances []*Cluster
	for _, identity := range identities {
		id, err := identity.num("id")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filename, err)
		}
		if id == nil {
			continue
		}
		name, ok := identity.attr("name")
		if !ok {
			return nil, fmt.Errorf("%s: <clusterId> has no name", filename)
		}
		c := template
		c.ID, c.Name = id, name
		c.Provisional = identity.child("provisionalConform") != nil
		instances = append(instances, &c)
	}
	if len(instances) > 0 {
		return instances, nil
	}
	// The entry without an id has the base's name. Without such an entry it is
	// the root's, less "Cluster".
	base := template
	switch {
	case len(identities) > 0:
		name, ok := identities[0].attr("name")
		if !ok {
			return nil, fmt.Errorf("%s: <clusterId> has no name", filename)
		}
		base.Name = name
	default:
		name, ok := root.attr("name")
		if !ok {
			return nil, fmt.Errorf("%s: <cluster> has no name", filename)
		}
		base.Name = clusterSuffix.ReplaceAllString(name, "")
	}
	return []*Cluster{&base}, nil
}

// clusterClassification mirrors load-data-model.ts clusterClassificationOf.
func clusterClassification(cl *xmlNode) string {
	role := cl.str("role")
	if role == "utility" {
		if strings.EqualFold(cl.str("scope"), "node") {
			return "node"
		}
		return "endpoint"
	}
	return role
}

func collect(parent *xmlNode, wrapper string, names []string, load func(*xmlNode) (*Element, error)) ([]*Element, error) {
	container := parent.child(wrapper)
	if container == nil {
		return nil, nil
	}
	var out []*Element
	for _, node := range container.children(names...) {
		e, err := load(node)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func nameOf(n *xmlNode) (string, error) {
	name, ok := n.attr("name")
	if !ok {
		return "", fmt.Errorf("<%s> has no name", n.tag())
	}
	return name, nil
}

func loadFeature(n *xmlNode) (*Element, error) {
	name, ok := n.attr("code")
	if !ok {
		var err error
		if name, err = nameOf(n); err != nil {
			return nil, err
		}
	}
	e := &Element{Name: name}
	bit, err := n.num("bit")
	if err != nil {
		return nil, err
	}
	if bit != nil {
		e.Constraint = strconv.FormatUint(uint64(*bit), 10)
	}
	if e.Conformance, err = translateConformance(n); err != nil {
		return nil, fmt.Errorf("feature %s: %w", name, err)
	}
	return e, nil
}

// loadValue mirrors load-data-model.ts loadValue (attributes, fields,
// struct-like data types).
func loadValue(n *xmlNode) (*Element, error) {
	name, err := nameOf(n)
	if err != nil {
		return nil, err
	}
	id, err := n.num("id")
	if err != nil {
		return nil, err
	}
	if id == nil {
		id = n.maybeNum("code")
	}
	e := &Element{ID: id, Name: name, Type: n.str("type")}
	if entry := n.child("entry"); entry != nil {
		e.EntryType = entry.str("type")
	}
	if e.Conformance, err = translateConformance(n); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if e.Constraint, err = translateConstraint(n); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if e.Access, err = translateAccess(n); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if e.Quality, err = translateQuality(n); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	_, typed := n.attr("type")
	e.Undescribed = !typed && n.child("access") == nil && n.child("deprecateConform") != nil
	if d, ok := n.attr("default"); ok {
		e.Default = translateValue(d)
	}
	for _, f := range n.children("field") {
		field, err := loadValue(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		e.Fields = append(e.Fields, field)
	}
	return e, nil
}

func loadCommand(n *xmlNode) (*Element, error) {
	e, err := loadValue(n)
	if err != nil {
		return nil, err
	}
	// No direction means that this is a derived cluster's and the base has it,
	// so it stays open (load-data-model.ts loadCommand).
	switch d, ok := n.attr("direction"); {
	case !ok:
	case d == "responseFromServer":
		e.Direction = "response"
	default:
		e.Direction = "request"
	}
	switch r := n.str("response"); r {
	case "", "N":
	case "Y":
		e.Response = "status"
	default:
		e.Response = r
	}
	return e, nil
}

func loadEvent(n *xmlNode) (*Element, error) {
	e, err := loadValue(n)
	if err != nil {
		return nil, err
	}
	e.Priority = n.str("priority")
	return e, nil
}

// loadDatatype mirrors load-data-model.ts loadDatatype.
func loadDatatype(n *xmlNode) (*Element, error) {
	switch n.tag() {
	case "enum":
		e, err := loadValue(n)
		if err != nil {
			return nil, err
		}
		e.Kind = "enum"
		for _, item := range n.children("item") {
			name, err := nameOf(item)
			if err != nil {
				return nil, err
			}
			id, err := item.num("value")
			if err != nil {
				return nil, err
			}
			conf, err := translateConformance(item)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", e.Name, name, err)
			}
			e.Fields = append(e.Fields, &Element{ID: id, Name: name, Conformance: conf})
		}
		return e, nil
	case "bitmap":
		e, err := loadValue(n)
		if err != nil {
			return nil, err
		}
		e.Kind = "bitmap"
		for _, bf := range n.children("bitfield") {
			name, err := nameOf(bf)
			if err != nil {
				return nil, err
			}
			field := &Element{Name: name}
			bit, err := bf.num("bit")
			if err != nil {
				return nil, err
			}
			if bit != nil {
				field.Constraint = strconv.FormatUint(uint64(*bit), 10)
			}
			if field.Conformance, err = translateConformance(bf); err != nil {
				return nil, fmt.Errorf("%s.%s: %w", e.Name, name, err)
			}
			e.Fields = append(e.Fields, field)
		}
		return e, nil
	case "struct", "number", "typedef":
		e, err := loadValue(n)
		if err != nil {
			return nil, err
		}
		e.Kind = n.tag()
		return e, nil
	}
	return nil, fmt.Errorf("unsupported data type element <%s>", n.tag())
}

// deviceTypeID reads a device type's id and name only.
func deviceTypeID(root *xmlNode, filename string) (*DeviceType, error) {
	name, err := nameOf(root)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	id, err := root.num("id")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	return &DeviceType{ID: id, Name: name}, nil
}

func loadDeviceType(root *xmlNode, filename string) (*DeviceType, error) {
	if root.tag() != "deviceType" {
		return nil, fmt.Errorf("%s: root element is <%s>, expected <deviceType>", filename, root.tag())
	}
	name, err := nameOf(root)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	id, err := root.num("id")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	dt := &DeviceType{ID: id, Name: name, Revision: 1}
	if r, err := root.num("revision"); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	} else if r != nil {
		dt.Revision = asInt(*r)
	}
	if cl := root.child("classification"); cl != nil {
		dt.Classification = cl.str("class")
		dt.Superset = cl.str("superset")
	}
	if clusters := root.child("clusters"); clusters != nil {
		for _, c := range clusters.children("cluster") {
			req, err := loadClusterRequirement(c)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filename, err)
			}
			dt.Requirements = append(dt.Requirements, req)
		}
	}
	if conds := root.child("conditions"); conds != nil {
		for _, c := range conds.children("condition") {
			name, err := nameOf(c)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filename, err)
			}
			dt.Conditions = append(dt.Conditions, name)
		}
	}
	if reqs := root.child("conditionRequirements"); reqs != nil {
		for _, declarer := range reqs.children("deviceType") {
			owner, err := nameOf(declarer)
			if err != nil {
				return nil, fmt.Errorf("%s: condition requirements: %w", filename, err)
			}
			for _, c := range declarer.children("conditionRequirement") {
				cr, err := loadConditionRequirement(owner, c)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", filename, err)
				}
				dt.ConditionRequirements = append(dt.ConditionRequirements, cr)
			}
		}
	}
	if err := loadComposition(dt, root); err != nil {
		return nil, fmt.Errorf("%s: %w", filename, err)
	}
	for _, c := range root.Children {
		switch c.tag() {
		case "revisionHistory", "classification", "clusters", "conditions", "conditionRequirements", "composedDeviceTypes":
		default:
			// An element this loader does not read would be neither
			// compared nor counted.
			return nil, fmt.Errorf("%s: <deviceType> child <%s> is not read", filename, c.tag())
		}
	}
	return dt, nil
}

// loadComposition reads <composedDeviceTypes>: each <deviceType deviceTypeId
// deviceTypeName> is a requirement of side "deviceType" whose Clusters are
// its <clusterRequirements>; CHIP states no conformance or constraint of the
// contained type itself. A <cluster> directly below <composedDeviceTypes>
// restates one of the device type's own <clusters> requirements and must
// equal it; anything else fails the load.
func loadComposition(dt *DeviceType, root *xmlNode) error {
	own := dt.Requirements
	for _, block := range root.children("composedDeviceTypes") {
		for _, n := range block.Children {
			switch n.tag() {
			case "cluster":
				req, err := loadClusterRequirement(n)
				if err != nil {
					return fmt.Errorf("composed device types: %w", err)
				}
				if !slices.ContainsFunc(own, func(o *Requirement) bool { return reflect.DeepEqual(o, req) }) {
					return fmt.Errorf("composed device types: <cluster id=%#x side=%s> is none of the device type's own cluster requirements", req.ID, req.Side)
				}
			case "deviceType":
				req, err := loadContainedDeviceType(n)
				if err != nil {
					return fmt.Errorf("composed device types: %w", err)
				}
				dt.Requirements = append(dt.Requirements, req)
			default:
				return fmt.Errorf("composed device types: <%s> is not read", n.tag())
			}
		}
	}
	return nil
}

// loadContainedDeviceType reads one <deviceType> of <composedDeviceTypes>.
func loadContainedDeviceType(n *xmlNode) (*Requirement, error) {
	name := n.str("deviceTypeName")
	if name == "" {
		return nil, errors.New("<deviceType> has no deviceTypeName")
	}
	id, err := n.num("deviceTypeId")
	if err != nil {
		return nil, err
	}
	if id == nil {
		return nil, fmt.Errorf("<deviceType deviceTypeName=%q> has no deviceTypeId", name)
	}
	req := &Requirement{ID: *id, Name: name, Side: "deviceType"}
	for _, c := range n.Children {
		if c.tag() != "clusterRequirements" {
			return nil, fmt.Errorf("contained device type %s: <%s> is not read", name, c.tag())
		}
		for _, cl := range c.Children {
			if cl.tag() != "cluster" {
				return nil, fmt.Errorf("contained device type %s: <%s> is not read", name, cl.tag())
			}
			r, err := loadClusterRequirement(cl)
			if err != nil {
				return nil, fmt.Errorf("contained device type %s: %w", name, err)
			}
			// A cluster requirement of a contained device type states no
			// side (all 14 at 043d5633, data_model/1.6.1). Its side is
			// left empty, not supplied: the comparison keys these rows on
			// the cluster id and does not compare a side.
			if _, stated := cl.attr("side"); !stated {
				r.Side = ""
			}
			req.Clusters = append(req.Clusters, r)
		}
	}
	return req, nil
}

// loadConditionRequirement reads one <conditionRequirement> of the device
// type named owner, which declares the condition.
func loadConditionRequirement(owner string, n *xmlNode) (*ConditionRequirement, error) {
	name, err := nameOf(n)
	if err != nil {
		return nil, fmt.Errorf("condition requirement of %s: %w", owner, err)
	}
	conf, err := translateConformance(n)
	if err != nil {
		return nil, fmt.Errorf("condition requirement %s.%s: %w", owner, name, err)
	}
	constraint, err := translateConstraint(n)
	if err != nil {
		return nil, fmt.Errorf("condition requirement %s.%s: %w", owner, name, err)
	}
	return &ConditionRequirement{DeviceType: owner, Name: name, Conformance: conf, Constraint: constraint}, nil
}

// elementRequirementKinds are the element requirements a cluster
// requirement nests, by wrapper and element tag (matter.js
// load-data-model.ts loadClusterRequirement).
var elementRequirementKinds = []struct{ wrapper, element string }{
	{"features", "feature"},
	{"attributes", "attribute"},
	{"commands", "command"},
	{"events", "event"},
}

// loadElementRequirement is load-data-model.ts loadRequirement for a
// feature, attribute, command or event requirement: named by its name, or
// a feature by its code, with the id or code it states.
func loadElementRequirement(element string, n *xmlNode) (*ElementRequirement, error) {
	name := n.str("name")
	if name == "" {
		name = n.str("code")
	}
	if name == "" {
		return nil, fmt.Errorf("<%s> requirement has no name", element)
	}
	r := &ElementRequirement{Element: element, Name: name}
	if element != "feature" {
		id, err := n.num("id")
		if err != nil {
			return nil, err
		}
		if id == nil {
			if id, err = n.num("code"); err != nil {
				return nil, err
			}
		}
		r.ID = id
	}
	var err error
	if r.Conformance, err = translateConformance(n); err != nil {
		return nil, fmt.Errorf("%s requirement %s: %w", element, name, err)
	}
	if r.Constraint, err = translateConstraint(n); err != nil {
		return nil, fmt.Errorf("%s requirement %s: %w", element, name, err)
	}
	return r, nil
}

// loadClusterRequirement reads a cluster requirement with its quality and
// its nested feature / attribute / command / event requirements.
func loadClusterRequirement(n *xmlNode) (*Requirement, error) {
	name, err := nameOf(n)
	if err != nil {
		return nil, err
	}
	id, err := n.num("id")
	if err != nil {
		return nil, err
	}
	if id == nil {
		return nil, fmt.Errorf("cluster requirement %s has no id", name)
	}
	// A cluster requirement of <clusters> states its side; any value but
	// server or client is an error, not a server. One that states none is
	// read as server here; loadContainedDeviceType takes that back for a
	// contained type's rows, which state none.
	side := n.str("side")
	switch side {
	case "", "server":
		side = "server"
	case "client":
	default:
		return nil, fmt.Errorf("cluster requirement %s: side %q", name, side)
	}
	conf, err := translateConformance(n)
	if err != nil {
		return nil, fmt.Errorf("cluster requirement %s: %w", name, err)
	}
	quality, err := translateQuality(n)
	if err != nil {
		return nil, fmt.Errorf("cluster requirement %s: %w", name, err)
	}
	req := &Requirement{ID: *id, Name: name, Side: side, Conformance: conf, Quality: quality}
	for _, kind := range elementRequirementKinds {
		w := n.child(kind.wrapper)
		if w == nil {
			continue
		}
		for _, e := range w.children(kind.element) {
			er, err := loadElementRequirement(kind.element, e)
			if err != nil {
				return nil, fmt.Errorf("cluster requirement %s: %w", name, err)
			}
			req.Elements = append(req.Elements, er)
		}
	}
	return req, nil
}

// --- translate-conformance.ts ----------------------------------------------

var conformanceFlags = map[string]string{
	"mandatoryConform":   opMandatory,
	"optionalConform":    opOptional,
	"provisionalConform": opProvisional,
	"deprecateConform":   opDeprecated,
	"disallowConform":    opDisallowed,
	"obsoleteConform":    opObsolete,
	"describedConform":   opDesc,
}

var conformanceOperators = map[string]string{
	"andTerm":            opAnd,
	"orTerm":             opOr,
	"equalTerm":          opEQ,
	"notEqualTerm":       opNE,
	"greaterTerm":        opGT,
	"greaterOrEqualTerm": opGTE,
	"lessTerm":           opLT,
	"lessOrEqualTerm":    opLTE,
}

func isConformanceTag(tag string) bool {
	_, ok := conformanceFlags[tag]
	return ok || tag == "otherwiseConform"
}

// translateConformance distinguishes a missing conformance, nil, from one that
// is there and empty.
func translateConformance(n *xmlNode) (*Conf, error) {
	var defs []*xmlNode
	for _, c := range n.Children {
		if isConformanceTag(c.tag()) {
			defs = append(defs, c)
		}
	}
	switch len(defs) {
	case 0:
		return nil, nil
	case 1:
		return conformanceOf(defs[0])
	}
	return nil, fmt.Errorf("<%s> has %d conformance definitions", n.tag(), len(defs))
}

func conformanceOf(n *xmlNode) (*Conf, error) {
	if n.tag() == "otherwiseConform" {
		out := &Conf{Op: opOtherwise}
		for _, c := range n.Children {
			sub, err := conformanceOf(c)
			if err != nil {
				return nil, err
			}
			out.Args = append(out.Args, sub)
		}
		return out, nil
	}
	flag, ok := conformanceFlags[n.tag()]
	if !ok {
		return nil, fmt.Errorf("unsupported conformance element <%s>", n.tag())
	}
	exprs := n.Children
	if len(exprs) > 1 {
		return nil, fmt.Errorf("<%s> has %d expressions", n.tag(), len(exprs))
	}
	var c *Conf
	switch {
	case len(exprs) == 0:
		c = &Conf{Op: flag}
	case flag == opMandatory:
		// "M" with a condition is written as the condition.
		e, err := expressionOf(exprs[0])
		if err != nil {
			return nil, err
		}
		c = e
	case flag == opOptional:
		e, err := expressionOf(exprs[0])
		if err != nil {
			return nil, err
		}
		c = &Conf{Op: opOptionalIf, Args: []*Conf{e}}
	default:
		return nil, fmt.Errorf("<%s> with a condition in it", n.tag())
	}
	return withChoice(n, c)
}

func withChoice(n *xmlNode, c *Conf) (*Conf, error) {
	name, ok := n.attr("choice")
	if !ok {
		return c, nil
	}
	lo, err := n.num("min")
	if err != nil {
		return nil, err
	}
	hi, err := n.num("max")
	if err != nil {
		return nil, err
	}
	if lo != nil && hi != nil && *lo != *hi {
		return nil, fmt.Errorf("choice %s with a minimum, %d, and a maximum, %d", name, *lo, *hi)
	}
	num := 1
	switch {
	case lo != nil:
		num = asInt(*lo)
	case hi != nil:
		num = asInt(*hi)
	}
	more, err := n.boolean("more")
	if err != nil {
		return nil, err
	}
	return &Conf{
		Op: opChoice, Args: []*Conf{c}, Choice: name, ChoiceNum: num,
		OrMore: more,
		// matter.js translate-conformance.ts withChoice: only a maximum
		// without a minimum is "or less".
		OrLess: hi != nil && lo == nil,
	}, nil
}

func expressionOf(n *xmlNode) (*Conf, error) {
	if rev, ok, err := revisionOf(n); err != nil || ok {
		return rev, err
	}
	if op, ok := conformanceOperators[n.tag()]; ok {
		if len(n.Children) < 2 {
			return nil, fmt.Errorf("<%s> has %d operands", n.tag(), len(n.Children))
		}
		var acc *Conf
		for _, c := range n.Children {
			e, err := expressionOf(c)
			if err != nil {
				return nil, err
			}
			if acc == nil {
				acc = e
				continue
			}
			acc = &Conf{Op: op, Args: []*Conf{acc, e}}
		}
		return acc, nil
	}
	switch n.tag() {
	case "notTerm":
		if len(n.Children) != 1 {
			return nil, fmt.Errorf("<notTerm> has %d operands", len(n.Children))
		}
		e, err := expressionOf(n.Children[0])
		if err != nil {
			return nil, err
		}
		return &Conf{Op: opNot, Args: []*Conf{e}}, nil
	case "feature", "attribute", "command", "event", "field", "cluster", "condition", "deviceType":
		name, err := confName(n)
		if err != nil {
			return nil, err
		}
		return &Conf{Op: opName, Atom: name}, nil
	case "status":
		name, err := confName(n)
		if err != nil {
			return nil, err
		}
		return &Conf{Op: opName, Atom: statusName(name)}, nil
	case "enum":
		v, ok := n.attr("value")
		if !ok {
			return nil, errors.New("chipdm: <enum> in conformance has no value")
		}
		return &Conf{Op: opName, Atom: v}, nil
	case "literal", "number", "value":
		if name, ok := n.attr("name"); ok {
			return &Conf{Op: opName, Atom: name}, nil
		}
		text := valueText(n)
		if text == "" {
			return nil, fmt.Errorf("<%s> in conformance has no value", n.tag())
		}
		return &Conf{Op: opValue, Atom: text}, nil
	}
	return nil, fmt.Errorf("unsupported conformance expression element <%s>", n.tag())
}

// revisionOf picks out conformance on ClusterRevision, in CHIP's XML a term
// "revision >= n" (translate-conformance.ts revisionOf).
func revisionOf(n *xmlNode) (*Conf, bool, error) {
	if n.tag() != "greaterOrEqualTerm" || len(n.Children) != 2 {
		return nil, false, nil
	}
	for _, c := range n.Children {
		if c.tag() != "revision" {
			return nil, false, nil
		}
	}
	if v := n.Children[0].str("value"); v != "current" {
		return nil, false, fmt.Errorf("unsupported revision comparison against %q", v)
	}
	rev, err := n.Children[1].num("value")
	if err != nil {
		return nil, false, err
	}
	if rev == nil {
		return nil, false, errors.New("chipdm: revision conformance without a revision")
	}
	return &Conf{Op: opRevision, Rev: asInt(*rev)}, true, nil
}

func confName(n *xmlNode) (string, error) {
	if v, ok := n.attr("name"); ok {
		return v, nil
	}
	if v, ok := n.attr("code"); ok {
		return v, nil
	}
	return "", fmt.Errorf("<%s> in conformance has no name", n.tag())
}

// statusName is translate-conformance.ts statusNameOf: SUCCESS → Success.
func statusName(name string) string {
	parts := strings.Split(name, "_")
	for i, p := range parts {
		if p != "" {
			parts[i] = p[:1] + strings.ToLower(p[1:])
		}
	}
	return strings.Join(parts, "")
}

// valueText is xml.ts value: the value attribute, else the trimmed text.
func valueText(n *xmlNode) string {
	if v, ok := n.attr("value"); ok {
		return v
	}
	return strings.TrimSpace(n.Text)
}

// --- translate-constraint.ts ------------------------------------------------

// constraintAST is matter.js's Constraint.Ast, with each bound already in
// matter.js's value notation.
type constraintAST struct {
	desc     bool
	value    string
	min, max string
	in       string
	cpMax    string
	entry    *constraintAST
	parts    []*constraintAST
}

func (c *constraintAST) set(key string) bool {
	switch key {
	case "desc":
		return c.desc
	case "value":
		return c.value != ""
	case "min":
		return c.min != ""
	case "max":
		return c.max != ""
	case "cpMax":
		return c.cpMax != ""
	}
	return false
}

// serialize is matter.js Constraint.serialize.
func (c *constraintAST) serialize() string {
	if len(c.parts) > 0 {
		out := make([]string, len(c.parts))
		for i, p := range c.parts {
			out[i] = p.serialize()
		}
		return strings.Join(out, ", ")
	}
	if c.entry != nil {
		return c.atom() + "[" + c.entry.serialize() + "]"
	}
	if c.cpMax != "" {
		return c.atom() + "{" + c.cpMax + "}"
	}
	return c.atom()
}

func (c *constraintAST) atom() string {
	switch {
	case c.desc:
		return "desc"
	case c.value != "":
		return c.value
	case c.min != "" && c.max != "":
		return c.min + " to " + c.max
	case c.min != "":
		return "min " + c.min
	case c.max != "":
		return "max " + c.max
	case c.in != "":
		return "in " + c.in
	}
	return "all"
}

// translateConstraint renders CHIP's constraint of an element in matter.js's
// notation; "" when CHIP states none.
func translateConstraint(n *xmlNode) (string, error) {
	defs := n.children("constraint")
	var entryDefs []*xmlNode
	if entry := n.child("entry"); entry != nil {
		entryDefs = entry.children("constraint") // every one, as the element's own
	}
	if len(defs) == 0 && len(entryDefs) == 0 {
		return "", nil
	}
	ast := &constraintAST{}
	for _, d := range defs {
		part, err := constraintPart(d)
		if err != nil {
			return "", err
		}
		ast = combineConstraint(ast, part)
	}
	for i, d := range entryDefs {
		part, err := constraintPart(d)
		if err != nil {
			return "", err
		}
		if i == 0 {
			ast.entry = part
			continue
		}
		ast.entry = combineConstraint(ast.entry, part)
	}
	return ast.serialize(), nil
}

// combineConstraint is translate-constraint.ts combine: sibling constraints
// on different aspects merge, on the same aspect they are alternatives.
func combineConstraint(ast, addition *constraintAST) *constraintAST {
	if ast.parts != nil {
		return &constraintAST{parts: append(ast.parts, addition)}
	}
	conflict := false
	for _, key := range []string{"desc", "value", "min", "max", "cpMax"} {
		if addition.set(key) && ast.set(key) {
			conflict = true
		}
	}
	if addition.in != "" && ast.in != "" {
		conflict = true
	}
	if conflict {
		return &constraintAST{parts: []*constraintAST{ast, addition}}
	}
	merged := *ast
	if addition.desc {
		merged.desc = true
	}
	for _, kv := range []struct {
		dst *string
		src string
	}{
		{&merged.value, addition.value},
		{&merged.min, addition.min},
		{&merged.max, addition.max},
		{&merged.in, addition.in},
		{&merged.cpMax, addition.cpMax},
	} {
		if kv.src != "" {
			*kv.dst = kv.src
		}
	}
	return &merged
}

func constraintPart(n *xmlNode) (*constraintAST, error) {
	ast := &constraintAST{}
	for _, bound := range n.Children {
		switch bound.tag() {
		case "desc":
			ast.desc = true
		case "allowed":
			v, err := boundOf(bound)
			if err != nil {
				return nil, err
			}
			ast.value = v
		case "between", "countBetween", "lengthBetween":
			from, to := bound.child("from"), bound.child("to")
			if from != nil && to != nil {
				lo, err := boundOf(from)
				if err != nil {
					return nil, err
				}
				hi, err := boundOf(to)
				if err != nil {
					return nil, err
				}
				ast.min, ast.max = lo, hi
				continue
			}
			operands := bound.Children
			lower, hasLower := bound.attr("value")
			switch {
			case hasLower && len(operands) == 1:
				hi, err := constraintExpression(operands[0])
				if err != nil {
					return nil, err
				}
				ast.min, ast.max = translateValue(lower).Text, hi
			case len(operands) == 2:
				lo, err := constraintExpression(operands[0])
				if err != nil {
					return nil, err
				}
				hi, err := constraintExpression(operands[1])
				if err != nil {
					return nil, err
				}
				ast.min, ast.max = lo, hi
			default:
				return nil, fmt.Errorf("<%s> has %d bounds", bound.tag(), len(operands))
			}
		case "min", "minCount", "minLength":
			v, err := boundOf(bound)
			if err != nil {
				return nil, err
			}
			ast.min = v
		case "max", "maxCount", "maxLength":
			v, err := boundOf(bound)
			if err != nil {
				return nil, err
			}
			ast.max = v
		case "maxCodePoints":
			v, err := bound.num("value")
			if err != nil {
				return nil, err
			}
			if v != nil {
				ast.cpMax = strconv.FormatUint(uint64(*v), 10)
			}
		default:
			return nil, fmt.Errorf("unsupported constraint element <%s>", bound.tag())
		}
	}
	return ast, nil
}

// boundOf is a value attribute or one nested expression.
func boundOf(n *xmlNode) (string, error) {
	if v, ok := n.attr("value"); ok {
		return translateValue(v).Text, nil
	}
	if len(n.Children) != 1 {
		return "", fmt.Errorf("<%s> has %d operands", n.tag(), len(n.Children))
	}
	return constraintExpression(n.Children[0])
}

var constraintOperations = map[string]string{"add": "+", "subtract": "-", "multiply": "*", "divide": "/"}

func constraintExpression(n *xmlNode) (string, error) {
	return constraintExpr(n, false)
}

// constraintExpr renders a bound expression as matter.js Constraint.ts
// serializeValue does: a nested arithmetic expression is parenthesized.
func constraintExpr(n *xmlNode, inExpr bool) (string, error) {
	switch n.tag() {
	case "attribute", "field", "feature", "constant":
		name, err := confName(n)
		if err != nil {
			return "", fmt.Errorf("constraint: %w", err)
		}
		path := []string{name}
		for _, c := range n.Children {
			seg, err := confName(c)
			if err != nil {
				return "", fmt.Errorf("constraint: %w", err)
			}
			path = append(path, seg)
		}
		return strings.Join(path, "."), nil
	case "literal", "number", "value", "enum", "bitmap", "status":
		text := valueText(n)
		if text == "" {
			return "", fmt.Errorf("<%s> in constraint has no value", n.tag())
		}
		return translateValue(text).Text, nil
	case "compute":
		opNode := n.child("operation")
		op := ""
		if opNode != nil {
			op = constraintOperations[strings.TrimSpace(opNode.Text)]
		}
		if op == "" {
			return "", errors.New("chipdm: unsupported constraint operation")
		}
		left, right := n.child("left"), n.child("right")
		if left == nil || right == nil {
			return "", errors.New("chipdm: <compute> lacks an operand")
		}
		lhs, err := nestedBound(left)
		if err != nil {
			return "", err
		}
		rhs, err := nestedBound(right)
		if err != nil {
			return "", err
		}
		out := lhs + " " + op + " " + rhs
		if inExpr {
			out = "(" + out + ")"
		}
		return out, nil
	case "maxOf", "minOf":
		var args []string
		for _, c := range n.Children {
			a, err := constraintExpr(c, false)
			if err != nil {
				return "", err
			}
			args = append(args, a)
		}
		return n.tag() + "(" + strings.Join(args, ", ") + ")", nil
	}
	return "", fmt.Errorf("unsupported constraint expression element <%s>", n.tag())
}

func nestedBound(n *xmlNode) (string, error) {
	if v, ok := n.attr("value"); ok {
		return translateValue(v).Text, nil
	}
	if len(n.Children) != 1 {
		return "", fmt.Errorf("<%s> has %d operands", n.tag(), len(n.Children))
	}
	return constraintExpr(n.Children[0], true)
}

// --- translate-aspects.ts ----------------------------------------------------

var privileges = map[string]string{"view": "V", "operate": "O", "manage": "M", "admin": "A"}

// accessAttrs are the attributes of <access> translateAccess reads.
var accessAttrs = []string{"read", "write", "fabricSensitive", "fabricScoped", "readPrivilege", "writePrivilege", "invokePrivilege", "timed"}

// translateAccess returns nil when CHIP states no access.
func translateAccess(n *xmlNode) (*Access, error) {
	def := n.child("access")
	if def == nil {
		return nil, nil
	}
	for _, a := range def.Attrs {
		if a.Name.Space == "" && !slices.Contains(accessAttrs, a.Name.Local) {
			return nil, fmt.Errorf("unsupported access %q", a.Name.Local)
		}
	}
	read, err := def.boolean("read")
	if err != nil {
		return nil, err
	}
	write, hasWrite := def.attr("write")
	a := &Access{}
	switch {
	case read && write == "optional":
		a.Rw = "R[W]"
	case read && write == "true":
		a.Rw = "RW"
	case read:
		a.Rw = "R"
	case write == "true":
		a.Rw = "W"
	case hasWrite && write != "false":
		return nil, fmt.Errorf("unsupported write access %q", write)
	}
	sensitive, err := def.boolean("fabricSensitive")
	if err != nil {
		return nil, err
	}
	scoped, err := def.boolean("fabricScoped")
	if err != nil {
		return nil, err
	}
	switch {
	case sensitive:
		a.Fabric = "S"
	case scoped:
		a.Fabric = "F"
	}
	invoke, err := privilege(def, "invokePrivilege")
	if err != nil {
		return nil, err
	}
	if a.ReadPriv, err = privilege(def, "readPrivilege"); err != nil {
		return nil, err
	}
	if a.ReadPriv == "" {
		a.ReadPriv = invoke
	}
	if a.WritePriv, err = privilege(def, "writePrivilege"); err != nil {
		return nil, err
	}
	if a.WritePriv == "" {
		a.WritePriv = invoke
	}
	if a.Timed, err = def.boolean("timed"); err != nil {
		return nil, err
	}
	return a, nil
}

func privilege(n *xmlNode, attr string) (string, error) {
	v, ok := n.attr(attr)
	if !ok {
		return "", nil
	}
	p, ok := privileges[v]
	if !ok {
		return "", fmt.Errorf("unsupported privilege %q", v)
	}
	return p, nil
}

var qualities = []struct{ attr, flag string }{
	{"nullable", "nullable"},
	{"scene", "scene"},
	{"changeOmitted", "changesOmitted"},
	{"quieterReporting", "quieter"},
	{"largeMessage", "largeMessage"},
	{"singleton", "singleton"},
	{"diagnostics", "diagnostics"},
	{"atomicWrite", "atomic"},
}

var persistence = map[string]string{"nonVolatile": "nonvolatile", "fixed": "fixed"}

// qualityNotTranslated is the one <quality> attribute the loader knows and
// does not translate: "reportable", which the older data models the level
// cross-check reads state (data_model/1.4) and 1.6.1 does not; the
// comparison normalizes the snapshot's P quality (quality-reportable).
const qualityNotTranslated = "reportable"

// translateQuality returns nil when CHIP states no quality, and the sorted
// flags otherwise (an empty, non-nil set when it states only false flags).
func translateQuality(n *xmlNode) ([]string, error) {
	def := n.child("quality")
	if def == nil {
		return nil, nil
	}
	// An attribute outside the table would read as "not stated" on both
	// sides once the snapshot lacks it too.
	for _, a := range def.Attrs {
		if a.Name.Space == "" && a.Name.Local != "persistence" && a.Name.Local != qualityNotTranslated &&
			!slices.ContainsFunc(qualities, func(q struct{ attr, flag string }) bool { return q.attr == a.Name.Local }) {
			return nil, fmt.Errorf("unsupported quality %q", a.Name.Local)
		}
	}
	out := []string{}
	for _, q := range qualities {
		set, err := def.boolean(q.attr)
		if err != nil {
			return nil, err
		}
		if set {
			out = append(out, q.flag)
		}
	}
	if p, ok := def.attr("persistence"); ok {
		flag, ok := persistence[p]
		if !ok {
			return nil, fmt.Errorf("unsupported quality persistence %q", p)
		}
		out = append(out, flag)
	}
	slices.Sort(out)
	return out, nil
}

// --- values.ts -----------------------------------------------------------------

// translateValue is values.ts translateValue: null, booleans and numbers are
// literals, anything else a reference.
func translateValue(text string) *Value {
	switch text {
	case "null":
		return &Value{Kind: "null", Text: "null"}
	case "true", "false":
		return &Value{Kind: "bool", Text: text}
	}
	if n, ok := parseNumber(text); ok {
		return &Value{Kind: "number", Text: n}
	}
	return &Value{Kind: "reference", Text: text}
}
