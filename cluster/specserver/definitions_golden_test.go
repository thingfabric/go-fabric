// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	_ "thingfabric.dev/go-fabric/controller/client" // links every generated definition
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// updateDefinitions rewrites the golden files below testdata/ with what the
// code answers now: go test ./cluster/specserver -run Definitions -update-definitions.
var updateDefinitions = flag.Bool("update-definitions", false, "rewrite the golden judgements of the generated definitions")

// golden holds got to testdata/name, line by line.
func golden(t *testing.T, name string, got []string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateDefinitions {
		if err := os.WriteFile(path, []byte(strings.Join(got, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if slices.Equal(got, want) {
		return
	}
	if len(got) != len(want) {
		t.Errorf("%s: %d lines, want %d", name, len(got), len(want))
	}
	for n := range min(len(got), len(want)) {
		if got[n] != want[n] {
			t.Errorf("%s:%d:\n got %s\nwant %s", name, n+1, got[n], want[n])
		}
	}
}

// definitions are the generated definitions, in id order.
func definitions(t *testing.T) []*spec.Cluster {
	t.Helper()
	var out []*spec.Cluster
	for _, id := range slices.Sorted(maps.Keys(maps.Collect(versiontest.Profile().Clusters()))) {
		if def := spec.DefinitionsOf(versiontest.Profile()).Cluster(id); def != nil {
			out = append(out, def)
		}
	}
	if len(out) < 130 {
		t.Fatalf("%d generated definitions are linked, want all", len(out))
	}
	return out
}

// eachConstraint calls visit for every constraint of def with its path.
func eachConstraint(def *spec.Cluster, visit func(path string, c spec.Constraint)) {
	var constraint func(path string, c spec.Constraint)
	constraint = func(path string, c spec.Constraint) {
		visit(path, c)
		if c.Entry != nil {
			constraint(path+"[]", *c.Entry)
		}
		for n := range c.Parts {
			constraint(fmt.Sprintf("%s#%d", path, n), c.Parts[n])
		}
	}
	seen := map[*spec.Struct]bool{}
	var walk func(path string, t spec.Type, c spec.Constraint)
	fields := func(path string, fs []spec.Field) {
		for n := range fs {
			walk(path+"."+fs[n].Name, fs[n].Type, fs[n].Constraint)
		}
	}
	walk = func(path string, t spec.Type, c spec.Constraint) {
		constraint(path, c)
		if t.Entry != nil {
			walk(path+"[]", t.Entry.Type, t.Entry.Constraint)
		}
		if t.Struct != nil && !seen[t.Struct] {
			seen[t.Struct] = true
			fields(def.Name+"."+t.Struct.Name, t.Struct.Fields)
		}
	}
	for n := range def.Attributes {
		walk(def.Name+"."+def.Attributes[n].Name, def.Attributes[n].Type, def.Attributes[n].Constraint)
	}
	for n := range def.Commands {
		fields(def.Name+"."+def.Commands[n].Name, def.Commands[n].Fields)
	}
	for n := range def.Events {
		fields(def.Name+"."+def.Events[n].Name, def.Events[n].Fields)
	}
}

// TestDefinitionsBoundsGolden holds what every bound of the generated
// definitions that is no plain number computes, as a float64 and exactly,
// for three sets of sibling values: each attribute a number of its own,
// each a struct whose every member resolves, and none.
func TestDefinitionsBoundsGolden(t *testing.T) {
	t.Parallel()
	siblings := []struct {
		name string
		read specserver.Siblings
	}{
		{"numbers", func(id datatype.AttributeID) (any, bool) { return uint32(id)*7 + 3, true }},
		{"structs", func(id datatype.AttributeID) (any, bool) {
			return boundMembers{HoldTimeMin: uint16(id) + 11, HoldTimeMax: uint16(id) + 90, MinMeasuredValue: int64(id) - 5, MaxMeasuredValue: int64(id) + 60}, true
		}},
		{"none", nil},
	}
	var out []string
	for _, def := range definitions(t) {
		eachConstraint(def, func(path string, c spec.Constraint) {
			for _, side := range []struct {
				name string
				b    *spec.Bound
			}{{"value", c.Value}, {"min", c.Min}, {"max", c.Max}} {
				if side.b == nil || side.b.IsInt() {
					continue
				}
				line := make([]string, 0, 1+len(siblings))
				line = append(line, fmt.Sprintf("%s %s of %q:", path, side.name, c.Text))
				for _, s := range siblings {
					line = append(line, s.name+"="+specserver.BoundForTests(def, side.b, s.read))
				}
				out = append(out, strings.Join(line, " "))
			}
		})
	}
	golden(t, "bounds.golden", out)
}

// boundMembers has the members the dotted bounds of the definitions name.
type boundMembers struct {
	HoldTimeMin, HoldTimeMax           uint16
	MinMeasuredValue, MaxMeasuredValue int64
}

// names answers a conformance expression's names from two predicates.
type names struct{ defined, supported bool }

func (n names) Defined(string) bool   { return n.defined }
func (n names) Supported(string) bool { return n.supported }

// TestDefinitionsConformanceGolden holds what every conformance
// expression of the snapshot — an element of a generated definition or a
// requirement of a device type — names and answers, each text once.
func TestDefinitionsConformanceGolden(t *testing.T) {
	t.Parallel()
	lines := map[string]bool{}
	for _, def := range definitions(t) {
		specserver.EachConformanceForTests(def, func(c schema.Conformance) { lines[conformanceLine(c)] = true })
	}
	var walk func(rs []schema.DeviceTypeRequirement)
	walk = func(rs []schema.DeviceTypeRequirement) {
		for n := range rs {
			lines[conformanceLine(rs[n].Conformance)] = true
			walk(rs[n].Requirements)
		}
	}
	for _, dt := range versiontest.Profile().BaseDeviceTypes() {
		walk(dt.Requirements)
	}
	for id := range versiontest.Profile().DeviceTypes() {
		if dt, ok := versiontest.Profile().DeviceTypeDefinitionOf(id); ok {
			walk(dt.Requirements)
		}
	}
	golden(t, "conformance.golden", slices.Sorted(maps.Keys(lines)))
}

func conformanceLine(c schema.Conformance) string {
	line := make([]string, 0, 4)
	line = append(line, fmt.Sprintf("%q names %q mandatory %t disallowed %t:", c.Text, c.Names(), c.IsMandatory(), c.IsDisallowed()))
	for _, n := range []names{{false, false}, {true, false}, {true, true}} {
		line = append(line, fmt.Sprintf("%d/%d", c.Applicability(n), c.ApplicabilityDeprecatedOptional(n)))
	}
	// Then with one name alone supported, and with every name but one.
	all := c.Names()
	if len(all) > 1 {
		for _, n := range all {
			alone, others := oneOf{name: n}, oneOf{name: n, others: true}
			line = append(line, fmt.Sprintf("%s:%d/%d !%s:%d/%d", n, c.Applicability(alone), c.ApplicabilityDeprecatedOptional(alone),
				n, c.Applicability(others), c.ApplicabilityDeprecatedOptional(others)))
		}
	}
	return strings.Join(line, " ")
}

// oneOf defines every name and supports name alone, or every other.
type oneOf struct {
	name   string
	others bool
}

func (o oneOf) Defined(string) bool     { return true }
func (o oneOf) Supported(n string) bool { return (n == o.name) != o.others }

// featureSets are the feature selections a definition is judged under:
// none, all, each alone and all but each.
func featureSets(def *spec.Cluster) []uint32 {
	all := def.FeatureMask()
	out := make([]uint32, 0, 2+2*len(def.Features))
	out = append(out, 0, all)
	for n := range def.Features {
		out = append(out, def.Features[n].Mask(), all&^def.Features[n].Mask())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestDefinitionsFieldsGolden holds the refusals of the conformance of
// every struct's, command's and event's fields: under [featureSets], for
// records with none, one, two, all and all but one of the fields present,
// an enum field with each of its values, a number with a small and a large
// one, a struct with its members there and absent, a field null; with and
// without the attributes and the outer names resolved, both to structs where
// the expression reads a member of them. A line has the number of
// judgements and refusals and the digest of all of them.
func TestDefinitionsFieldsGolden(t *testing.T) {
	t.Parallel()
	var out []string
	for _, def := range definitions(t) {
		attributes := func(id datatype.AttributeID) (any, bool) {
			if a := def.Attribute(id); a != nil && a.Type.Struct != nil {
				return members(a.Type.Struct.Fields, id%2 == 0), true
			}
			return uint8(id % 3), true
		}
		outer := func(name string) (any, bool) {
			if c := def.CommandByName(name); c != nil {
				return members(c.Fields, true), true
			}
			return true, true
		}
		specserver.EachStructForTests(def, func(where string, s *spec.Struct) {
			recs := records(s)
			sum, judged, refused := sha256.New(), 0, 0
			for _, features := range featureSets(def) {
				for n, rec := range recs {
					for _, resolved := range []bool{false, true} {
						var peers specserver.Siblings
						var names func(string) (any, bool)
						if resolved {
							peers, names = attributes, outer
						}
						errs := specserver.FieldConformanceForTests(def, features, where, s, rec, peers, names)
						judged++
						refused += len(errs)
						for _, err := range errs {
							fmt.Fprintf(sum, "%X %d %t %v\n", features, n, resolved, err)
						}
					}
				}
			}
			out = append(out, fmt.Sprintf("%s: %d judged, %d refused, %.12x", where, judged, refused, sum.Sum(nil)))
		})
	}
	golden(t, "fields.golden", out)
}

// records are the records of s [TestDefinitionsFieldsGolden] judges: Go
// structs with the generated field names, every field optional and
// nullable.
func records(s *spec.Struct) []any {
	fields := make([]reflect.StructField, 0, len(s.Fields))
	values := make([][]any, 0, len(s.Fields))
	for n := range s.Fields {
		f := &s.Fields[n]
		fields = append(fields, reflect.StructField{Name: specserver.GoFieldNameForTests(f.Name), Type: reflect.TypeFor[*any]()})
		vs := []any{uint8(1), uint8(200)}
		if f.Type.Struct != nil {
			vs = []any{members(f.Type.Struct.Fields, true), members(f.Type.Struct.Fields, false)}
		}
		if f.Type.Enum != nil {
			vs = nil
			for v := range f.Type.Enum.Values {
				vs = append(vs, f.Type.Enum.Values[v].Value)
			}
			for r := range f.Type.Enum.Ranges {
				vs = append(vs, f.Type.Enum.Ranges[r].Min, f.Type.Enum.Ranges[r].Max)
			}
			vs = append(vs, uint64(0xFE))
		}
		values = append(values, vs)
	}
	typ := reflect.StructOf(fields)
	record := func(present func(n int) (any, bool)) any {
		rv := reflect.New(typ).Elem()
		for n := range fields {
			if v, ok := present(n); ok {
				rv.Field(n).Set(reflect.ValueOf(&v))
			}
		}
		return rv.Interface()
	}
	out := []any{record(func(int) (any, bool) { return nil, false })}
	for i := range fields {
		out = append(out,
			record(func(n int) (any, bool) { return values[n][0], n != i }),
			record(func(n int) (any, bool) { return nil, n == i }))
		for _, v := range values[i] {
			out = append(out,
				record(func(n int) (any, bool) { return v, n == i }),
				record(func(n int) (any, bool) {
					if n == i {
						return v, true
					}
					return values[n][0], true
				}))
		}
		for j := i + 1; j < len(fields); j++ {
			out = append(out, record(func(n int) (any, bool) { return values[n][0], n == i || n == j }))
		}
	}
	return out
}

// members is a struct with a field for each of fields: every one true, or
// every one absent.
func members(fields []spec.Field, present bool) any {
	typ := make([]reflect.StructField, 0, len(fields))
	for n := range fields {
		typ = append(typ, reflect.StructField{Name: specserver.GoFieldNameForTests(fields[n].Name), Type: reflect.TypeFor[*bool]()})
	}
	v := reflect.New(reflect.StructOf(typ)).Elem()
	if present {
		for n := range typ {
			v.Field(n).Set(reflect.ValueOf(new(true)))
		}
	}
	return v.Interface()
}

// TestDefinitionsBitsGolden holds which members of every bitmap of the
// generated definitions a value may set, under [featureSets].
func TestDefinitionsBitsGolden(t *testing.T) {
	t.Parallel()
	var out []string
	for _, def := range definitions(t) {
		specserver.EachBitmapForTests(def, func(b *spec.Bitmap) {
			for _, features := range featureSets(def) {
				var refused []string
				for n := range b.Members {
					if err := specserver.BitConformanceForTests(def, features, b, b.Members[n].Mask()); err != nil {
						refused = append(refused, err.Error())
					}
				}
				if len(refused) > 0 {
					out = append(out, fmt.Sprintf("%s.%s 0x%X: %s", def.Name, b.Name, features, strings.Join(refused, "; ")))
				}
			}
		})
	}
	golden(t, "bits.golden", out)
}

// TestDefinitionsDefaultsGolden holds the stored form of every default the
// generated definitions state, "none" where the runtime gives no value.
func TestDefinitionsDefaultsGolden(t *testing.T) {
	t.Parallel()
	var out []string
	for _, def := range definitions(t) {
		specserver.EachDefaultForTests(def, func(where string, stored any, ok bool) {
			if !ok {
				out = append(out, where+": none")
				return
			}
			out = append(out, fmt.Sprintf("%s: %T %+v", where, stored, stored))
		})
	}
	golden(t, "defaults.golden", out)
}
