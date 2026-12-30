// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/parity"
)

//go:embed *.json
var files embed.FS

// Versions are the Matter versions in preview, oldest first.
func Versions() []string { return []string{"1.7"} }

// Snapshot returns the snapshot of a version in preview, in the form of
// parity/schema.json: the base with the overlay and the fills merged into it.
func Snapshot(version string) ([]byte, error) {
	overlay, err := read(version, ".json")
	if err != nil {
		return nil, err
	}
	fills, err := read(version, ".fills.json")
	if err != nil {
		return nil, err
	}
	return Merge(parity.SchemaJSON(), overlay, fills)
}

// LoadOverlay reads a version's overlay.
func LoadOverlay(version string) (*Overlay, error) { return load[Overlay](version, ".json") }

// LoadLists reads a version's gaps, withheld and rejected entries.
func LoadLists(version string) (*Lists, error) { return load[Lists](version, ".gaps.json") }

// WithheldFeature is an optional feature of a cluster a preview does not have
// although the XML has it: no device can select it.
type WithheldFeature struct {
	Cluster, Name string
	Bit           uint
	Reason        string
}

// WithheldFeatures are the features among the version's withheld entries, in
// their order.
func WithheldFeatures(version string) ([]WithheldFeature, error) {
	lists, err := LoadLists(version)
	if err != nil {
		return nil, err
	}
	return lists.withheldFeatures(version)
}

func (lists *Lists) withheldFeatures(version string) ([]WithheldFeature, error) {
	var out []WithheldFeature
	for i := range lists.Withheld {
		w := &lists.Withheld[i]
		if w.Kind != "feature" {
			continue
		}
		cluster, name, ok := strings.Cut(w.Path, ".")
		if !ok || w.ID == nil || *w.ID > 31 {
			return nil, fmt.Errorf("preview: the withheld feature %q of Matter %s is not <cluster>.<code> with its bit", w.Path, version)
		}
		out = append(out, WithheldFeature{Cluster: cluster, Name: name, Bit: uint(*w.ID), Reason: w.Reason})
	}
	return out, nil
}

// LoadStamps reads a version's list of files without the expected stamp.
func LoadStamps(version string) (*Stamps, error) { return load[Stamps](version, ".stamps.json") }

// LoadFills reads a version's fills.
func LoadFills(version string) ([]Fill, error) {
	f, err := load[[]Fill](version, ".fills.json")
	if err != nil {
		return nil, err
	}
	return *f, nil
}

func read(version, suffix string) ([]byte, error) {
	if !slices.Contains(Versions(), version) {
		return nil, fmt.Errorf("preview: Matter %s is not in preview (%s)", version, strings.Join(Versions(), ", "))
	}
	return files.ReadFile(version + suffix)
}

func load[T any](version, suffix string) (*T, error) {
	data, err := read(version, suffix)
	if err != nil {
		return nil, err
	}
	out := new(T)
	if err := DecodeStrict(data, out); err != nil {
		return nil, fmt.Errorf("preview: %s%s: %w", version, suffix, err)
	}
	return out, nil
}

// DecodeStrict decodes one JSON value and refuses a key the target does not
// model: dropped, it would be missing from the merged snapshot.
func DecodeStrict(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("preview: more than one JSON value")
	}
	return nil
}

// Encode renders a value as the files of this package are: indented, one line
// feed at the end, and "<", ">" and "&" as they are.
func Encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Base is parity/schema.json as far as a merge touches it; Rest are its other
// top-level keys, unread.
type Base struct {
	Clusters             []*Cluster
	DeviceTypes          []*DeviceType
	GlobalAttributeOrder []uint32
	Rest                 map[string]json.RawMessage
}

// DecodeBase reads a snapshot.
func DecodeBase(data []byte) (*Base, error) {
	b := &Base{}
	if err := json.Unmarshal(data, &b.Rest); err != nil {
		return nil, fmt.Errorf("preview: base: %w", err)
	}
	for key, into := range map[string]any{
		"clusters": &b.Clusters, "deviceTypes": &b.DeviceTypes, "globalAttributeOrder": &b.GlobalAttributeOrder,
	} {
		if err := DecodeStrict(b.Rest[key], into); err != nil {
			return nil, fmt.Errorf("preview: base %s: %w", key, err)
		}
	}
	return b, nil
}

// Merge applies an overlay, then the fills, to a base snapshot and returns the
// snapshot of the overlay's version. An element of the overlay takes the place
// of the base's element of the same id (a data type: of the same name). An
// entry that does not fit the base is an error, never skipped.
func Merge(base, overlay, fills []byte) ([]byte, error) {
	b, err := DecodeBase(base)
	if err != nil {
		return nil, err
	}
	var o Overlay
	if err := DecodeStrict(overlay, &o); err != nil {
		return nil, fmt.Errorf("preview: overlay: %w", err)
	}
	var fl []Fill
	if err := DecodeStrict(fills, &fl); err != nil {
		return nil, fmt.Errorf("preview: fills: %w", err)
	}
	if err := b.apply(&o); err != nil {
		return nil, fmt.Errorf("%w (Matter %s)", err, o.Version)
	}
	for i := range fl {
		if err := b.fill(&fl[i]); err != nil {
			return nil, fmt.Errorf("%w (Matter %s, fill %s)", err, o.Version, fl[i].Key)
		}
	}
	if err := b.checkTypes(); err != nil {
		return nil, fmt.Errorf("%w (Matter %s)", err, o.Version)
	}
	return b.encode(&o)
}

// checkTypes holds every reference to a data type to a definition.
func (b *Base) checkTypes() error {
	var definitions []struct {
		Name      string
		Datatypes []*Datatype
	}
	if raw := b.Rest["definitions"]; raw != nil {
		if err := json.Unmarshal(raw, &definitions); err != nil {
			return fmt.Errorf("preview: base definitions: %w", err)
		}
	}
	types := map[string]bool{}
	for _, d := range definitions {
		for _, dt := range d.Datatypes {
			types[d.Name+"."+dt.Name] = true
		}
	}
	for _, c := range b.Clusters {
		for _, dt := range c.Datatypes {
			types[c.Name+"."+dt.Name] = true
		}
	}
	var errs []error
	var check func(cluster, at string, v *Value)
	check = func(cluster, at string, v *Value) {
		name := v.Type
		if !strings.Contains(name, ".") {
			name = cluster + "." + name
		}
		if v.Scope == "cluster" && !types[name] {
			errs = append(errs, fmt.Errorf("preview: %s has the type %s, which nothing defines", at, v.Type))
		}
		if v.Entry != nil {
			check(cluster, at+"[]", v.Entry)
		}
		for _, f := range v.Fields {
			check(cluster, at+"."+f.Name, f)
		}
	}
	for _, c := range b.Clusters {
		for _, list := range [][]*Element{c.Attributes, c.Commands, c.Events} {
			for _, e := range list {
				check(c.Name, c.Name+"."+e.Name, e.Effective)
			}
		}
		for _, dt := range c.Datatypes {
			for _, f := range dt.Fields {
				check(c.Name, c.Name+"."+dt.Name+"."+f.Name, f)
			}
		}
	}
	return errors.Join(errs...)
}

func (b *Base) encode(o *Overlay) ([]byte, error) {
	var matter map[string]any
	if err := json.Unmarshal(b.Rest["matter"], &matter); err != nil {
		return nil, err
	}
	matter["revision"] = o.Matter.Revision
	matter["specificationVersion"] = o.Matter.SpecificationVersion
	matter["interactionModelRevision"] = o.Matter.InteractionModelRevision
	matter["dataModelRevision"] = o.Matter.DataModelRevision
	out := map[string]any{}
	for k, v := range b.Rest {
		out[k] = v
	}
	out["matter"], out["clusters"], out["deviceTypes"] = matter, b.Clusters, b.DeviceTypes
	return Encode(out)
}

// Cluster is the cluster of that name, nil without one.
func (b *Base) Cluster(name string) *Cluster {
	for _, c := range b.Clusters {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (b *Base) apply(o *Overlay) error {
	for _, r := range o.Removed {
		if err := b.remove(r); err != nil {
			return err
		}
	}
	for _, change := range o.Clusters {
		c := b.Cluster(change.Name)
		switch {
		case change.New && c == nil:
			c = &Cluster{
				ID: change.ID, Name: change.Name, Attributes: []*Element{}, Commands: []*Element{},
				Events: []*Element{}, Features: []*Feature{}, Datatypes: []*Datatype{},
				AttributeOrder: slices.Clone(b.GlobalAttributeOrder),
			}
			b.Clusters = append(b.Clusters, c)
		case change.New:
			return fmt.Errorf("preview: cluster %s is new in the overlay and in the base", change.Name)
		case c == nil || c.ID != change.ID:
			return fmt.Errorf("preview: cluster %s (0x%04X) is not in the base", change.Name, change.ID)
		}
		c.apply(change)
	}
	for _, dt := range o.DeviceTypes {
		i := slices.IndexFunc(b.DeviceTypes, func(d *DeviceType) bool { return d.ID == dt.ID })
		if i < 0 || b.DeviceTypes[i].Name != dt.Name {
			return fmt.Errorf("preview: device type %s (0x%04X) is not in the base", dt.Name, dt.ID)
		}
		dt.Sources = nil
		b.DeviceTypes[i] = dt
	}
	slices.SortFunc(b.Clusters, func(x, y *Cluster) int { return int(x.ID) - int(y.ID) })
	return nil
}

func (c *Cluster) apply(change *ClusterChange) {
	if change.Revision != 0 {
		c.Revision = change.Revision
	}
	if change.Base != "" {
		c.Base = change.Base
	}
	if change.Classification != "" {
		c.Classification = change.Classification
	}
	for _, a := range change.Attributes {
		if !slices.Contains(c.AttributeOrder, a.ID) {
			c.AttributeOrder = insertAttribute(c.AttributeOrder, a.ID)
		}
		a.Sources = nil
	}
	for _, list := range [][]*Element{change.Commands, change.Events} {
		for _, e := range list {
			e.Sources = nil
		}
	}
	for _, f := range change.Features {
		f.Sources = nil
	}
	for _, d := range change.Datatypes {
		d.Sources = nil
	}
	c.Features = replace(c.Features, change.Features, func(f *Feature) string { return fmt.Sprintf("%02d", f.Bit) })
	c.Attributes = replace(c.Attributes, change.Attributes, elementKey)
	c.Commands = replace(c.Commands, change.Commands, elementKey)
	c.Events = replace(c.Events, change.Events, elementKey)
	c.Datatypes = replace(c.Datatypes, change.Datatypes, func(d *Datatype) string { return strings.ToLower(d.Name) })
}

// insertAttribute puts a new attribute into the order a server walks a cluster
// in: behind the last attribute of a lower id, before the global attributes
// that end the list. No source states an order for an attribute matter.js does
// not model; this one is the module's own.
func insertAttribute(order []uint32, id uint32) []uint32 {
	at := -1
	for i, v := range order {
		if v < id && v < firstGlobalAttribute {
			at = i
		}
	}
	if at < 0 {
		// Behind the global attributes the list begins with: a cluster model
		// states FeatureMap and ClusterRevision itself, the others follow its
		// own attributes.
		for at+1 < len(order) && (order[at+1] == 0xFFFD || order[at+1] == 0xFFFC) {
			at++
		}
	}
	return slices.Insert(slices.Clone(order), at+1, id)
}

const firstGlobalAttribute = 0xF000

// elementKey orders the elements of a kind as the base does: by id, a request
// before the response it shares the id with.
func elementKey(e *Element) string {
	return fmt.Sprintf("%08x:%s", e.ID, e.Effective.Direction)
}

// replace puts each entry of changes in place of the entry of the same key,
// or in at its key.
func replace[T any](list, changes []T, key func(T) string) []T {
	for _, ch := range changes {
		k := key(ch)
		i := slices.IndexFunc(list, func(e T) bool { return key(e) == k })
		if i >= 0 {
			list[i] = ch
			continue
		}
		i = slices.IndexFunc(list, func(e T) bool { return key(e) > k })
		if i < 0 {
			i = len(list)
		}
		list = slices.Insert(list, i, ch)
	}
	return list
}

func (b *Base) remove(r Removed) error {
	owner, name, _ := strings.Cut(r.Path, ".")
	missing := fmt.Errorf("preview: removed %s %s is not in the base", r.Kind, r.Path)
	switch r.Kind {
	case "cluster":
		n := len(b.Clusters)
		b.Clusters = slices.DeleteFunc(b.Clusters, func(c *Cluster) bool { return c.Name == owner })
		if len(b.Clusters) == n {
			return missing
		}
		return nil
	case "deviceType":
		n := len(b.DeviceTypes)
		b.DeviceTypes = slices.DeleteFunc(b.DeviceTypes, func(d *DeviceType) bool { return d.Name == owner })
		if len(b.DeviceTypes) == n {
			return missing
		}
		return nil
	}
	c := b.Cluster(owner)
	if c == nil {
		return missing
	}
	count := len(c.Features) + len(c.Attributes) + len(c.Commands) + len(c.Events) + len(c.Datatypes)
	named := func(e *Element) bool { return e.Name == name }
	switch r.Kind {
	case "feature":
		c.Features = slices.DeleteFunc(c.Features, func(f *Feature) bool { return f.Name == name })
	case "attribute":
		for _, a := range c.Attributes {
			if a.Name == name {
				c.AttributeOrder = slices.DeleteFunc(slices.Clone(c.AttributeOrder), func(id uint32) bool { return id == a.ID })
			}
		}
		c.Attributes = slices.DeleteFunc(c.Attributes, named)
	case "command":
		c.Commands = slices.DeleteFunc(c.Commands, named)
	case "event":
		c.Events = slices.DeleteFunc(c.Events, named)
	case "datatype":
		c.Datatypes = slices.DeleteFunc(c.Datatypes, func(d *Datatype) bool { return d.Name == name })
	default:
		return fmt.Errorf("preview: removed %s: unknown kind %q", r.Path, r.Kind)
	}
	if len(c.Features)+len(c.Attributes)+len(c.Commands)+len(c.Events)+len(c.Datatypes) != count-1 {
		return missing
	}
	return nil
}
