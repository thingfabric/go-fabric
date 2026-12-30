// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/script/versioninput"
)

// The versions (ADR 0039). A package declares one set of Go types, the union
// of what the Matter versions state, keyed by name: the union generator
// writes them from the merged snapshots ([mergeSnapshots]). Each version has
// a definition of its own, complete and never derived from another's; the
// version's generator writes it from the version's snapshot. Literals that
// are equal in two versions are written once.
//
// A type's EncodeTLV and DecodeTLV hold only what every version that has the
// type states of it. A payload a version reads otherwise — by its fields,
// their presence or their bounds — gets a decoder of that version's, named
// by the version's definition, and so does every payload that contains it.

// version is one Matter version's snapshot.
type version struct {
	line string
	snap *snapshot
	// overlay is set for the matter.js snapshot with an overlay merged in.
	overlay bool
}

// loadVersions parses the inputs.
func loadVersions(in []versioninput.Input) ([]version, error) {
	out := make([]version, 0, len(in))
	for _, i := range in {
		s, err := parseSnapshot(i.Snapshot)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i.Name, err)
		}
		s.name = i.Name
		for name, withheld := range i.Withheld {
			c := s.cluster(name)
			if c == nil {
				return nil, fmt.Errorf("%s: a feature of %s is withheld, which the version does not have", i.Name, name)
			}
			c.withheld = withheld
		}
		out = append(out, version{line: i.Line, snap: s, overlay: i.Overlay})
	}
	return out, nil
}

// versioned is a generator's part in a package of several versions.
type versioned struct {
	// lines are the versions, ascending.
	lines []string
	// gens are the generators of the versions that have the cluster, by
	// line.
	gens map[string]*generator
	// union generates the package's Go types.
	union *generator
	// sources are the names of the snapshots the package's definitions are
	// from; overlaid is set when an overlay is one of them.
	sources  []string
	overlaid bool
	// descriptors are the descriptor literals by their variable.
	descriptors map[string]string
}

// have are the lines that have the cluster, ascending.
func (v *versioned) have() []string {
	return slices.DeleteFunc(slices.Clone(v.lines), func(l string) bool { return v.gens[l] == nil })
}

// union is the merged snapshot of versions; a single version's own.
type unionSnapshot struct {
	versions []version
	merged   *snapshot
}

func mergeSnapshots(vs []version) (*unionSnapshot, error) {
	u := &unionSnapshot{versions: vs, merged: vs[0].snap}
	if len(vs) == 1 {
		return u, nil
	}
	m := &merger{}
	for _, v := range vs {
		m.lines = append(m.lines, v.line)
	}
	out := &snapshot{name: vs[0].snap.name, Matter: vs[0].snap.Matter}
	out.Clusters = m.clusters(vs, func(s *snapshot) []*cluster { return s.Clusters })
	out.Definitions = m.clusters(vs, func(s *snapshot) []*cluster { return s.Definitions })
	out.GlobalDatatypes = m.datatypes("globalDatatypes", present(vs, func(v version) ([]*datatype, bool) { return v.snap.GlobalDatatypes, true }))
	u.merged = out
	return u, errors.Join(m.errs...)
}

// sourcesOf are the names of the snapshots that state the cluster, those left
// out that state it as an earlier one does, and whether an overlay is one.
func (u *unionSnapshot) sourcesOf(name string) (names []string, overlaid bool) {
	var stated []*cluster
	for _, v := range u.versions {
		c := v.snap.cluster(name)
		if c == nil || slices.ContainsFunc(stated, func(s *cluster) bool { return sameJSON(s.raw, c.raw) }) {
			continue
		}
		stated, names, overlaid = append(stated, c), append(names, v.snap.name), overlaid || v.overlay
	}
	return names, overlaid
}

// lines are the versions' lines.
func (u *unionSnapshot) lines() []string {
	out := make([]string, 0, len(u.versions))
	for _, v := range u.versions {
		out = append(out, v.line)
	}
	return out
}

// at is one version's statement of something.
type at[T any] struct {
	line string
	v    T
}

// present are the versions of which get holds something.
func present[T any](vs []version, get func(version) (T, bool)) []at[T] {
	var out []at[T]
	for _, v := range vs {
		if x, ok := get(v); ok {
			out = append(out, at[T]{v.line, x})
		}
	}
	return out
}

// merger makes the union of the versions' statements. The first version
// that states an element gives the text of its comment, so a later version
// moves no comment of an earlier one's; what two versions must not differ in
// is an error.
type merger struct {
	lines []string
	errs  []error
}

func (m *merger) fail(format string, args ...any) {
	m.errs = append(m.errs, fmt.Errorf(format, args...))
}

// joined pairs what the versions state by key, in the order of the first
// version that states each: a later version's additions follow the element
// they follow there.
func joinedBy[T any, K comparable](of []at[[]T], key func(T) K) [][]at[T] {
	var order []K
	byKey := map[K][]at[T]{}
	for _, v := range of {
		after := -1
		for _, x := range v.v {
			k := key(x)
			if _, ok := byKey[k]; ok {
				after = slices.Index(order, k)
			} else {
				after++
				order = slices.Insert(order, after, k)
			}
			byKey[k] = append(byKey[k], at[T]{v.line, x})
		}
	}
	out := make([][]at[T], 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out
}

func linesOf[T any](of []at[T]) []string {
	out := make([]string, 0, len(of))
	for _, v := range of {
		out = append(out, v.line)
	}
	return out
}

// note is the version note of an element the lines of state, among the ones
// that could: "" when all of them do.
func (m *merger) note(of []string) string { return versioninput.Note(m.lines, of) }

func (m *merger) clusters(vs []version, get func(*snapshot) []*cluster) []*cluster {
	of := present(vs, func(v version) ([]*cluster, bool) { return get(v.snap), true })
	joined := joinedBy(of, func(c *cluster) string { return c.Name })
	out := make([]*cluster, 0, len(joined))
	for _, same := range joined {
		out = append(out, m.cluster(same))
	}
	return out
}

func (m *merger) cluster(of []at[*cluster]) *cluster {
	first := of[0].v
	out := *first
	// The package's doc states the versions of the cluster; an element's note
	// is one among those.
	defer func(all []string) { m.lines = all }(m.lines)
	m.lines = linesOf(of)
	for _, v := range of[1:] {
		if v.v.ID != first.ID {
			m.fail("cluster %s: Matter %s gives it the id 0x%04X, Matter %s 0x%04X", first.Name, of[0].line, first.ID, v.line, v.v.ID)
		}
		if v.v.Base != first.Base {
			m.fail("cluster %s: Matter %s derives it from %q, Matter %s from %q", first.Name, of[0].line, first.Base, v.line, v.v.Base)
		}
	}
	elements := func(kind string, get func(*cluster) []*element, space func(*element) string) []*element {
		return m.elements(first.Name, kind, lists(of, get), space)
	}
	none := func(*element) string { return "" }
	out.Attributes = elements("attribute", func(c *cluster) []*element { return c.Attributes }, none)
	out.Commands = elements("command", func(c *cluster) []*element { return c.Commands }, func(e *element) string { return e.Effective.Direction })
	out.Events = elements("event", func(c *cluster) []*element { return c.Events }, none)
	out.Features = m.features(first.Name, lists(of, func(c *cluster) []*feature { return c.Features }))
	out.Datatypes = m.datatypes(first.Name, lists(of, func(c *cluster) []*datatype { return c.Datatypes }))
	return &out
}

func lists[C, T any](of []at[C], get func(C) []T) []at[[]T] {
	out := make([]at[[]T], 0, len(of))
	for _, v := range of {
		out = append(out, at[[]T]{v.line, get(v.v)})
	}
	return out
}

// oneToOne reports a name with two ids and, unless names may share an id, an
// id with two names. An element with a second name would be a second field
// of one value.
func oneToOne[T any](m *merger, owner, kind string, of []at[[]T], name, id func(T) string, shared bool) {
	ids, names := map[string]at[string]{}, map[string]at[string]{}
	for _, v := range of {
		for _, x := range v.v {
			n, i := name(x), id(x)
			if held, ok := ids[n]; ok && held.v != i {
				m.fail("%s: %s %s is %s in Matter %s and %s in Matter %s", owner, kind, n, held.v, held.line, i, v.line)
			} else if !ok {
				ids[n] = at[string]{v.line, i}
			}
			if held, ok := names[i]; ok && held.v != n && !shared {
				m.fail("%s: %s %s is named %s in Matter %s and %s in Matter %s", owner, kind, i, held.v, held.line, n, v.line)
			} else if !ok {
				names[i] = at[string]{v.line, n}
			}
		}
	}
}

func (m *merger) elements(owner, kind string, of []at[[]*element], space func(*element) string) []*element {
	key := func(e *element) string { return e.Name + space(e) }
	oneToOne(m, owner, kind, of, key, func(e *element) string { return strings.TrimSpace(space(e) + fmt.Sprintf(" 0x%02X", e.ID)) }, false)
	joined := joinedBy(of, key)
	out := make([]*element, 0, len(joined))
	for _, same := range joined {
		first := same[0].v
		e, eff := *first, *first.Effective
		e.note = m.note(linesOf(same))
		what := kind + " " + e.Name
		eff.value = *m.value(lists(same, func(e *element) []*value { return []*value{&e.Effective.value} }))
		eff.Fields = m.fields(owner, what, lists(same, func(e *element) []*value { return e.Effective.Fields }))
		if kind == "attribute" {
			// An inline struct's fields: the value's ([parseSnapshot]).
			eff.value.Fields = eff.Fields
		}
		e.Effective = &eff
		out = append(out, &e)
	}
	return out
}

// value is the union of one value's statements, each a list of one.
func (m *merger) value(of []at[[]*value]) *value {
	out := *of[0].v[0]
	for _, v := range of[1:] {
		x := v.v[0]
		if !isMandatory(x.Conformance) {
			out.optional = true
		}
		if !reflect.DeepEqual(x.Constraint, out.Constraint) {
			out.Constraint = nil
		}
	}
	if entries := entriesOf(of); len(entries) == len(of) {
		out.Entry = m.value(entries)
	}
	return &out
}

func entriesOf(of []at[[]*value]) []at[[]*value] {
	var out []at[[]*value]
	for _, v := range of {
		if e := v.v[0].Entry; e != nil {
			out = append(out, at[[]*value]{v.line, []*value{e}})
		}
	}
	return out
}

// fields are the union of a struct's or a payload's fields. A field a
// version that has the payload lacks is optional.
func (m *merger) fields(owner, what string, of []at[[]*value]) []*value {
	owner += "." + what
	typed := make([]at[[]*value], 0, len(of))
	for _, v := range of {
		// A member without an id or a type carries nothing ([generator.fields]).
		typed = append(typed, at[[]*value]{v.line, slices.DeleteFunc(slices.Clone(v.v), func(x *value) bool { return x.Metatype == "" || x.ID == nil })})
	}
	oneToOne(m, owner, "field", typed, func(x *value) string { return x.Name }, func(x *value) string { return strconv.FormatUint(uint64(*x.ID), 10) }, false)
	joined := joinedBy(typed, func(x *value) string { return x.Name })
	out := make([]*value, 0, len(joined))
	for _, same := range joined {
		f := m.value(lists(same, func(x *value) []*value { return []*value{x} }))
		if len(same) < len(of) {
			f.optional = true
		}
		if len(f.Fields) > 0 {
			f.Fields = m.fields(owner, f.Name, lists(same, func(x *value) []*value { return x.Fields }))
		}
		f.note = m.note(linesOf(same))
		out = append(out, f)
	}
	return out
}

func (m *merger) features(owner string, of []at[[]*feature]) []*feature {
	oneToOne(m, owner, "feature", of, featureTitle, func(f *feature) string { return fmt.Sprintf("bit %d", *f.Bit) }, true)
	joined := joinedBy(of, featureTitle)
	out := make([]*feature, 0, len(joined))
	for _, same := range joined {
		f := *same[0].v
		f.note = m.note(linesOf(same))
		out = append(out, &f)
	}
	return out
}

func (m *merger) datatypes(owner string, of []at[[]*datatype]) []*datatype {
	joined := joinedBy(of, func(d *datatype) string { return d.Name })
	out := make([]*datatype, 0, len(joined))
	for _, same := range joined {
		d := *same[0].v
		for _, v := range same[1:] {
			if v.v.Metatype != d.Metatype || v.v.Primitive != d.Primitive {
				m.fail("%s.%s: its Go type differs: %s %s in Matter %s, %s %s in Matter %s", owner, d.Name, d.Metatype, d.Primitive, same[0].line, v.v.Metatype, v.v.Primitive, v.line)
			}
			if !sameJSON(v.v.raw, d.raw) {
				d.raw = nil // equal to no base's: [generator.sameAsBase]
			}
		}
		d.note = m.note(linesOf(same))
		members := lists(same, func(d *datatype) []*value { return d.Fields })
		if d.Metatype == "object" {
			d.Fields = m.fields(owner, d.Name, members)
		} else {
			d.Fields = m.members(owner+"."+d.Name, d.Metatype, members)
		}
		out = append(out, &d)
	}
	return out
}

// members are the union of an enum's or a bitmap's members, whose names are
// constants: one name has one value, and two names may share one.
func (m *merger) members(owner, metatype string, of []at[[]*value]) []*value {
	number := func(x *value) string {
		if metatype == "bitmap" {
			bit, width, _ := bitsOf(x.Constraint)
			return fmt.Sprintf("bit %d, width %d", bit, width)
		}
		if x.ID == nil {
			return "a range"
		}
		return fmt.Sprintf("value %d", *x.ID)
	}
	name := func(x *value) string { return x.Name }
	oneToOne(m, owner, "constant", of, name, number, true)
	joined := joinedBy(of, name)
	out := make([]*value, 0, len(joined))
	for _, same := range joined {
		x := *same[0].v
		x.note = m.note(linesOf(same))
		out = append(out, &x)
	}
	return out
}

// checkTypes refuses an element whose Go type differs between two versions:
// the union has one type for a name.
func (v *versioned) checkTypes() error {
	var errs []error
	held := map[string]at[string]{}
	typed := func(what, line string, f *fieldInfo) {
		own := wireType(f)
		first, ok := held[what]
		if !ok {
			held[what] = at[string]{line, own}
		} else if first.v != own {
			errs = append(errs, fmt.Errorf("%s: its Go type is %s in Matter %s and %s in Matter %s", what, first.v, first.line, own, line))
		}
	}
	for _, line := range v.have() {
		g := v.gens[line]
		for _, a := range g.attributes() {
			typed("attribute "+a.Name, line, &fieldInfo{t: g.attrType[a.ID], nullable: a.Effective.Quality["nullable"]})
		}
		for _, p := range g.structs() {
			for _, f := range p.fields {
				typed(p.what+" field "+f.name, line, f)
			}
		}
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errors.Join(errs...)
}

// wireType is a field's Go type with the shape it is encoded in.
func wireType(f *fieldInfo) string {
	return fmt.Sprintf("%s (%s of %d bits)", f.goType(), f.t.kind, f.t.bits)
}

// structs are the package's structs and payloads, by their Go name.
func (g *generator) structs() []*payload {
	var out []*payload
	for _, di := range g.dataList {
		if di.kind == kindStruct {
			out = append(out, &payload{goName: di.goName, what: di.dt.Name, fields: di.fields})
		}
	}
	return slices.Concat(out, g.anon, g.payloads)
}

// adopt gives the version's fields the Go form the union declares: a field
// one version requires and another does not is optional in the one type.
func (v *versioned) adopt() {
	union := map[string][]*fieldInfo{}
	for _, p := range v.union.structs() {
		union[p.goName] = p.fields
	}
	for _, line := range v.have() {
		for _, p := range v.gens[line].structs() {
			for _, f := range p.fields {
				if i := slices.IndexFunc(union[p.goName], func(u *fieldInfo) bool { return u.name == f.name }); i >= 0 {
					f.optional, f.goName = union[p.goName][i].optional, union[p.goName][i].goName
				}
			}
		}
	}
}

// decoders decides which structs a version decodes otherwise than
// DecodeTLV does, and names the version's decoder of each. Two versions
// that read a struct alike share it.
func (v *versioned) decoders() []decoder {
	shared := map[string]string{}
	for _, p := range v.union.structs() {
		shared[p.goName] = strings.Join(v.union.binds(p), "\n")
	}
	var out []decoder
	named := map[string]string{}
	for _, line := range v.have() {
		g := v.gens[line]
		g.decoderOf = map[string]string{}
		all := map[string]*payload{}
		for _, p := range g.structs() {
			all[p.goName] = p
		}
		settled := map[string]bool{}
		var settle func(p *payload)
		settle = func(p *payload) {
			if settled[p.goName] {
				return
			}
			settled[p.goName] = true
			for _, inner := range contained(p.fields) {
				if q := all[inner]; q != nil {
					settle(q)
				}
			}
			text := strings.Join(g.binds(p), "\n")
			if text == shared[p.goName] {
				return
			}
			key := p.goName + "\n" + text
			name, ok := named[key]
			if !ok {
				name = "decode" + strings.ReplaceAll(p.goName, ".", "") + "At" + versioninput.Suffix(line)
				named[key] = name
				out = append(out, decoder{name: name, goName: p.goName, what: p.what, line: line, binds: g.binds(p)})
			}
			g.decoderOf[p.goName] = name
		}
		for _, p := range g.structs() {
			settle(p)
		}
	}
	return out
}

// contained are the Go names of the structs fields hold, through lists.
func contained(fields []*fieldInfo) []string {
	var out []string
	for _, f := range fields {
		t := f.t
		for t.kind == kindList && t.elem != nil {
			t = t.elem.t
		}
		if t.kind == kindStruct {
			out = append(out, t.goType)
		}
	}
	return out
}

// decoder is a version's own decoder of a struct.
type decoder struct {
	name, goName, what, line string
	binds                    []string
}

func (d decoder) write(w *writer) {
	w.p("// %s decodes %s as Matter %s states it.", d.name, d.goName, d.line)
	w.p("func %s(n spec.Node) (%s, error) {", d.name, d.goName)
	w.p("\tvar v %s", d.goName)
	w.p("\terr := spec.DecodeFields(n, %q,", d.what)
	for _, l := range d.binds {
		w.p("\t\t%s", l)
	}
	w.p("\t)")
	w.p("\treturn v, err")
	w.p("}")
	w.p("")
}

// texts names the literals and functions the versions state by their text:
// equal ones share the name of the first, a second one carries its version.
type texts struct {
	names map[string]string
	taken map[string]bool
}

func newTexts() *texts { return &texts{names: map[string]string{}, taken: map[string]bool{}} }

// name is the name of the text under base in line, and whether it is new.
func (t *texts) name(base, line, text string) (name string, fresh bool) {
	key := base + "\n" + text
	if n, ok := t.names[key]; ok {
		return n, false
	}
	name = base
	if t.taken[base] {
		name += versioninput.Suffix(line)
	}
	t.names[key], t.taken[base] = name, true
	return name, true
}

// byVersion is the generated function that chooses a version's literal.
func (v *versioned) byVersion(w *writer) {
	params := make([]string, 0, len(v.lines))
	for _, l := range v.lines {
		params = append(params, "at"+versioninput.Suffix(l))
	}
	w.p("// byVersion is the value of p's Matter version, nil for one that has none.")
	w.p("func byVersion[T any](p *schema.VersionProfile, %s *T) (at *T) {", strings.Join(params, ", "))
	w.p("\tswitch versiondef.Line(p, \"the definition of \"+Name) {")
	for i, l := range v.lines {
		w.p("\tcase %q:", l)
		w.p("\t\tat = %s", params[i])
	}
	w.p("\t}")
	w.p("\treturn at")
	w.p("}")
	w.p("")
}

// accessor writes the exported function that returns the versions' values of
// one name: vars are their variables by line, "" for a version without.
func (v *versioned) accessor(w *writer, name, typ string, doc []string, vars map[string]string) {
	args := make([]string, 0, len(v.lines)+1)
	args = append(args, "p")
	for _, l := range v.lines {
		if n := vars[l]; n != "" {
			args = append(args, n)
		} else {
			args = append(args, "nil")
		}
	}
	for _, d := range doc {
		w.p("// %s", d)
	}
	w.p("func %s(p *schema.VersionProfile) *%s { return byVersion(%s) }", name, typ, strings.Join(args, ", "))
	w.p("")
}

// revisions are the cluster's revisions, by version where there are several.
func (v *versioned) revisions() string {
	have := v.have()
	first := v.gens[have[0]].c.Revision
	if len(have) == len(v.lines) && !slices.ContainsFunc(have, func(l string) bool { return v.gens[l].c.Revision != first }) {
		return fmt.Sprintf("revision %d", first)
	}
	parts := make([]string, 0, len(have))
	for _, l := range have {
		parts = append(parts, fmt.Sprintf("%d in Matter %s", v.gens[l].c.Revision, l))
	}
	return "revision " + strings.Join(parts, ", ")
}

// describe names every version's descriptor variables: the literals of a
// datatype the versions state alike have one, so a struct's literal, which
// names its members' descriptors, is compared with theirs settled.
func (v *versioned) describe() {
	v.descriptors = map[string]string{}
	names := newTexts()
	for _, line := range v.have() {
		g := v.gens[line]
		var settle func(di *dataInfo)
		var inner func(fields []*fieldInfo)
		inner = func(fields []*fieldInfo) {
			for _, f := range fields {
				t := f.t
				for t.kind == kindList && t.elem != nil {
					t = t.elem.t
				}
				switch {
				case t.dt == nil || t.dt.def != "":
				case g.data[t.dt.dt.Name] == t.dt:
					settle(t.dt)
				default:
					inner(t.dt.fields)
				}
			}
		}
		settle = func(di *dataInfo) {
			if g.descriptorOf[di.dt.Name] != "" {
				return
			}
			inner(di.fields)
			text := g.descriptorLiteral(di)
			name, _ := names.name("def"+exportName(di.dt.Name), line, text)
			g.descriptorOf[di.dt.Name] = name
			v.descriptors[name] = text
		}
		for _, di := range g.dataList {
			settle(di)
		}
	}
}

// writeDescriptor writes the versions' descriptors of the datatype di
// declares, and under exported the function that chooses among them.
func (v *versioned) writeDescriptor(w *writer, di *dataInfo, exported string) {
	vars := map[string]string{}
	var written []string
	for _, line := range v.have() {
		g := v.gens[line]
		own := g.data[di.dt.Name]
		if own == nil {
			continue
		}
		name := g.descriptorOf[di.dt.Name]
		vars[line] = name
		if !slices.Contains(written, name) {
			written = append(written, name)
			w.p("var %s = %s", name, v.descriptors[name])
			w.p("")
		}
	}
	if exported != "" {
		typ := map[kind]string{kindEnum: "spec.Enum", kindBitmap: "spec.Bitmap", kindStruct: "spec.Struct"}[di.kind]
		v.accessor(w, exported, typ, []string{fmt.Sprintf("%s describes %s in the Matter version of p.", exported, di.dt.Name)}, vars)
	}
}

// definitions writes the versions' definitions, the function that chooses
// among them and the package's init.
func (v *versioned) definitions(w *writer) {
	names, vars := newTexts(), map[string]string{}
	for _, line := range v.have() {
		text := v.gens[line].definitionLiteral()
		name, fresh := names.name("definition", line, text)
		vars[line] = name
		if fresh {
			w.p("var %s = %s", name, text)
			w.p("")
		}
	}
	v.accessor(w, "Definition", "spec.Cluster", []string{
		fmt.Sprintf("Definition is the %s cluster in the Matter version of p, nil for a", v.union.c.Name),
		"version without the cluster. It panics without p.",
	}, vars)
	v.byVersion(w)
	w.p("func init() { spec.RegisterVersions(ClusterID, Definition) }")
}
