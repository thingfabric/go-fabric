// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command customsnapshot writes parity/custom.json, the snapshot of the
// cluster definitions the module ships for clusters outside the Matter model
// (cluster/custom), and schema/custom_provenance_gen.go with its digest. It is
// the file's only writer, for entries of two origins:
//
//   - "definition": rendered from a hand-written Go definition. One with
//     something the snapshot has no form for here is refused, naming it.
//   - "extract": read from another project's definitions by
//     script/generate-custom-clusters.sh. The Go definition is generated from
//     the entry (script/clustergen).
//
// go generate ./parity renders the definitions again and keeps the extracted
// entries as they are. make generate-custom-clusters replaces those:
//
//	customsnapshot -extract <file> -commit <matterjs-server commit>
package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/custom/unittesting"
	"thingfabric.dev/go-fabric/cluster/spec"
)

// source is a project a definition was read from, at the commit of the read.
type source struct {
	Name       string `json:"name"`
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Licence    string `json:"licence"`
}

// place is where in its source a definition stands.
type place struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Lines string `json:"lines"`
}

// custom is one definition and its place.
type custom struct {
	def *spec.Cluster
	at  place
}

// The sources and the definitions. A commit moves only after the file was read
// again at the new one (notes/parity/pin-lifts.md).
var (
	sources = []source{{
		Name: "matter.js", Repository: "https://github.com/matter-js/matter.js",
		Commit: "2fc8945be5066dea9957abb4d86a361b947fb400", Licence: "Apache-2.0",
	}}
	customs = []custom{{
		def: unittesting.Definition,
		at:  place{Name: "matter.js", Path: "support/chip-testing/src/cert/unit-testing-cluster.ts", Lines: "24-107"},
	}}
)

// The snapshot's form, as script/extract-from-matter-js.ts writes the clusters
// of parity/schema.json.
type (
	access struct {
		RW string `json:"rw"`
	}
	value struct {
		ID        *uint32 `json:"id,omitempty"`
		Name      string  `json:"name,omitempty"`
		Type      string  `json:"type,omitempty"`
		Metatype  string  `json:"metatype,omitempty"`
		Primitive string  `json:"primitive,omitempty"`
		Scope     string  `json:"scope,omitempty"`
		Entry     *value  `json:"entry,omitempty"`
		Access    *access `json:"access,omitempty"`
	}
	attribute struct {
		ID        uint32 `json:"id"`
		Name      string `json:"name"`
		Type      string `json:"type"`
		Access    string `json:"access"`
		Effective value  `json:"effective"`
	}
	datatype struct {
		Name      string  `json:"name"`
		Type      string  `json:"type"`
		Metatype  string  `json:"metatype"`
		Primitive string  `json:"primitive"`
		Fields    []value `json:"fields"`
		Scope     string  `json:"scope"`
	}
	cluster struct {
		ID         uint32      `json:"id"`
		Name       string      `json:"name"`
		Revision   uint16      `json:"revision"`
		FeatureMap uint32      `json:"featureMap"`
		Attributes []attribute `json:"attributes"`
		Commands   []struct{}  `json:"commands"`
		Events     []struct{}  `json:"events"`
		Features   []struct{}  `json:"features"`
		Datatypes  []datatype  `json:"datatypes"`
	}
	// entry is a cluster as the file holds it. What an extracted cluster's
	// source does not state is absent: Revision, and FeatureMap, the default
	// of that attribute. The element lists stay as the extractor wrote them.
	entry struct {
		ID         uint32          `json:"id"`
		Name       string          `json:"name"`
		Origin     string          `json:"origin,omitempty"`
		Class      string          `json:"class,omitempty"`
		Revision   *uint16         `json:"revision,omitempty"`
		FeatureMap *uint32         `json:"featureMap,omitempty"`
		Attributes json.RawMessage `json:"attributes"`
		Commands   json.RawMessage `json:"commands"`
		Events     json.RawMessage `json:"events"`
		Features   json.RawMessage `json:"features"`
		Datatypes  json.RawMessage `json:"datatypes"`
		Source     place           `json:"source"`
	}
	// extension is what a source adds to a standard cluster.
	extension struct {
		ID         uint32          `json:"id"`
		Name       string          `json:"name"`
		Attributes json.RawMessage `json:"attributes"`
		Commands   json.RawMessage `json:"commands"`
		Datatypes  json.RawMessage `json:"datatypes"`
		Source     place           `json:"source"`
	}
	snapshot struct {
		Sources    []source    `json:"sources"`
		Clusters   []entry     `json:"clusters"`
		Extensions []extension `json:"extensions"`
	}
	// extract is the output of script/extract-from-matter-js.ts --custom.
	extract struct {
		MatterCommit string      `json:"matterCommit"`
		Clusters     []entry     `json:"clusters"`
		Extensions   []extension `json:"extensions"`
	}
)

// The origins and classes of an entry.
const (
	originDefinition = "definition"
	originExtract    = "extract"

	classVendor = "vendor" // under a vendor's id
	classTest   = "test"   // under one of the vendor ids for tests
	classDraft  = "draft"  // in the range of the standard clusters, which do not have it
)

// extracted is the project the extracted entries come from.
const extracted = "matterjs-server"

// classOf is the class of a cluster by the vendor id its id begins with.
func classOf(id uint32) (string, error) {
	switch vendor := id >> 16; {
	case vendor == 0:
		return classDraft, nil
	case vendor <= 0xFFF0:
		return classVendor, nil
	case vendor <= 0xFFF4:
		return classTest, nil
	}
	return "", fmt.Errorf("0x%08X: no vendor has the id 0x%04X", id, id>>16)
}

func main() {
	root := flag.String("root", ".", "the module root")
	from := flag.String("extract", "", "an extract that replaces the extracted entries; - reads it from the standard input")
	commit := flag.String("commit", "", "the "+extracted+" commit the extract was read at")
	flag.Parse()
	if err := run(*root, *from, *commit); err != nil {
		fmt.Fprintln(os.Stderr, "customsnapshot:", err)
		os.Exit(1)
	}
}

func run(root, from, commit string) error {
	path := filepath.Join(root, "parity", "custom.json")
	raw, err := os.ReadFile(path) //nolint:gosec // a source file of the module
	if err != nil {
		return err
	}
	held, err := heldEntries(raw)
	if err != nil {
		return err
	}
	if from != "" {
		if from == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(from) //nolint:gosec // the file the caller names
		}
		if err != nil {
			return err
		}
		if held, err = readExtract(raw, commit); err != nil {
			return err
		}
	}
	out, err := render(sources, customs, held)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, out, 0o644); err != nil { //nolint:gosec // a source file of the module
		return err
	}
	return os.WriteFile(filepath.Join(root, "schema", "custom_provenance_gen.go"), provenance(out), 0o644) //nolint:gosec // a source file of the module
}

// heldEntries are the parts of the snapshot raw that are not rendered from a
// Go definition: the extracted clusters and extensions with their source.
func heldEntries(raw []byte) (snapshot, error) {
	var s snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("parity/custom.json: %w", err)
	}
	s.Sources = slices.DeleteFunc(s.Sources, func(src source) bool { return src.Name != extracted })
	s.Clusters = slices.DeleteFunc(s.Clusters, func(c entry) bool { return c.Origin != originExtract })
	return s, nil
}

// readExtract is the extract raw as entries of the snapshot. It was read from
// the source at commit, by the model of the matter.js commit it names, which is
// to be the one the module's own snapshot is of.
func readExtract(raw []byte, commit string) (snapshot, error) {
	var in extract
	if err := json.Unmarshal(raw, &in); err != nil {
		return snapshot{}, fmt.Errorf("the extract: %w", err)
	}
	if want := sources[0].Commit; in.MatterCommit != want {
		return snapshot{}, fmt.Errorf("the extract was made in matter.js at %q, the pin is %s", in.MatterCommit, want)
	}
	if len(commit) != 40 {
		return snapshot{}, fmt.Errorf("-commit %q: want the full commit the extract was read at", commit)
	}
	if len(in.Clusters) == 0 {
		return snapshot{}, errors.New("the extract has no cluster")
	}
	s := snapshot{
		Sources: []source{{
			Name: extracted, Repository: "https://github.com/matter-js/matterjs-server",
			Commit: commit, Licence: "Apache-2.0",
		}},
		Clusters: in.Clusters, Extensions: in.Extensions,
	}
	for i := range s.Clusters {
		c := &s.Clusters[i]
		c.Origin, c.Source.Name = originExtract, extracted
	}
	for i := range s.Extensions {
		s.Extensions[i].Source.Name = extracted
	}
	return s, nil
}

// provenance is the Go file that states the digest of the snapshot.
func provenance(snapshot []byte) []byte {
	return fmt.Appendf(nil, `// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Code generated by script/customsnapshot from parity/custom.json — DO NOT EDIT.
// Run `+"`go generate ./parity`"+` to regenerate.

package schema

// CustomSnapshotSHA256 is the SHA-256 hex digest of parity/custom.json
// (parity.CustomJSON), for a host that pins the definitions it was built with.
const CustomSnapshotSHA256 = "%x"
`, sha256.Sum256(snapshot))
}

// render is the snapshot of defs and of the held entries, by cluster id.
func render(srcs []source, defs []custom, held snapshot) ([]byte, error) {
	s := snapshot{
		Sources:    slices.Concat(srcs, held.Sources),
		Clusters:   slices.Clone(held.Clusters),
		Extensions: held.Extensions,
	}
	for _, d := range defs {
		c, err := renderCluster(d.def)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.def.Name, err)
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		e := entry{Origin: originDefinition, Source: d.at}
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		s.Clusters = append(s.Clusters, e)
	}
	slices.SortStableFunc(s.Clusters, func(a, b entry) int { return cmp.Compare(a.ID, b.ID) })
	for i := range s.Clusters {
		c := &s.Clusters[i]
		if i > 0 && s.Clusters[i-1].ID == c.ID {
			return nil, fmt.Errorf("%s and %s have the id 0x%08X", s.Clusters[i-1].Name, c.Name, c.ID)
		}
		var err error
		if c.Class, err = classOf(c.ID); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Name, err)
		}
	}
	if s.Extensions == nil {
		s.Extensions = []extension{}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(s)
	return out.Bytes(), err
}

var errNoForm = errors.New("the snapshot has no form for it here")

func renderCluster(def *spec.Cluster) (cluster, error) {
	c := cluster{
		ID: uint32(def.ID), Name: def.Name, Revision: def.Revision, Attributes: []attribute{},
		Commands: []struct{}{}, Events: []struct{}{}, Features: []struct{}{}, Datatypes: []datatype{},
	}
	if len(def.Commands) > 0 || len(def.Events) > 0 || len(def.Features) > 0 || def.Base != "" {
		return c, fmt.Errorf("a command, event, feature or base: %w", errNoForm)
	}
	for i := range def.Attributes {
		a := &def.Attributes[i]
		if a.Quality != (spec.Quality{}) || !reflect.ValueOf(a.Constraint).IsZero() || a.Default != nil || a.Secret ||
			a.Access.Read != 0 || a.Access.Write != 0 || a.Access.Timed || a.Access.Fabric != spec.FabricUnaware || a.Conformance.Text != "" {
			return c, fmt.Errorf("%s: a quality, constraint, default, privilege or conformance: %w", a.Name, errNoForm)
		}
		v, err := c.value(a.Type)
		if err != nil {
			return c, fmt.Errorf("%s: %w", a.Name, err)
		}
		v.Access = &access{RW: a.Access.RW.String()}
		c.Attributes = append(c.Attributes, attribute{
			ID: uint32(a.ID), Name: a.Name, Type: a.Type.Name, Access: a.Access.RW.String(), Effective: v,
		})
	}
	return c, nil
}

// metatypes are matter.js's metatype and primitive of a kind; an integer, an
// enum and a list are read from the type itself.
var metatypes = map[spec.Kind][2]string{
	spec.KindBool: {"boolean", "bool"}, spec.KindFloat32: {"float", "single"}, spec.KindFloat64: {"float", "double"},
	spec.KindString: {"string", "string"}, spec.KindBytes: {"bytes", "octstr"},
	spec.KindStruct: {"object", "struct"}, spec.KindList: {"array", "list"},
}

// value is a value of type t; a datatype it names is added to the cluster's.
func (c *cluster) value(t spec.Type) (value, error) {
	v := value{Type: t.Name}
	switch t.Kind {
	case spec.KindUint:
		v.Metatype, v.Primitive = "integer", fmt.Sprintf("uint%d", t.Bits)
	case spec.KindEnum:
		v.Metatype, v.Primitive, v.Scope = "enum", fmt.Sprintf("uint%d", t.Bits), "cluster"
		return v, c.enum(t.Enum)
	case spec.KindStruct:
		v.Metatype, v.Primitive, v.Scope = "object", "struct", "cluster"
		return v, c.structure(t.Struct)
	default:
		m, ok := metatypes[t.Kind]
		if !ok {
			return v, fmt.Errorf("type %s: %w", t.Name, errNoForm)
		}
		v.Metatype, v.Primitive = m[0], m[1]
	}
	if t.Entry != nil {
		entry, err := c.field(t.Entry)
		if err != nil {
			return v, err
		}
		entry.ID = nil
		v.Entry = &entry
	}
	return v, nil
}

func (c *cluster) has(name string) bool {
	for _, d := range c.Datatypes {
		if d.Name == name {
			return true
		}
	}
	return false
}

func (c *cluster) enum(e *spec.Enum) error {
	if c.has(e.Name) {
		return nil
	}
	if len(e.Ranges) > 0 {
		return fmt.Errorf("%s: a range: %w", e.Name, errNoForm)
	}
	d := datatype{Name: e.Name, Type: fmt.Sprintf("enum%d", e.Bits), Metatype: "enum", Primitive: fmt.Sprintf("uint%d", e.Bits), Scope: "cluster"}
	for i := range e.Values {
		v := &e.Values[i]
		d.Fields = append(d.Fields, value{ID: new(uint32(v.Value)), Name: v.Name}) //nolint:gosec // an enum has at most 16 bits
	}
	c.Datatypes = append(c.Datatypes, d)
	return nil
}

func (c *cluster) structure(s *spec.Struct) error {
	if c.has(s.Name) {
		return nil
	}
	d := datatype{Name: s.Name, Type: "struct", Metatype: "object", Primitive: "struct", Scope: "cluster"}
	for i := range s.Fields {
		f, err := c.field(&s.Fields[i])
		if err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		d.Fields = append(d.Fields, f)
	}
	c.Datatypes = append(c.Datatypes, d)
	return nil
}

func (c *cluster) field(f *spec.Field) (value, error) {
	if f.Quality != (spec.Quality{}) || !reflect.ValueOf(f.Constraint).IsZero() || f.Default != nil || f.Secret || f.FabricSensitive || f.Conformance.Text != "" {
		return value{}, fmt.Errorf("field %s: a quality, constraint, default, access or conformance: %w", f.Name, errNoForm)
	}
	v, err := c.value(f.Type)
	v.ID, v.Name = &f.ID, f.Name
	return v, err
}
