// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

//go:build ignore

// generate_matter_schema reads the snapshot of every Matter version the module
// serves (script/versioninput; of the first, the matter.js HEAD schema
// snapshot embedded at parity/schema.json) and emits typed Go constant maps
// under schema/. A table two versions state alike is one variable, one that
// differs a variable for each; version_profiles_gen.go gives every version
// its own:
//
//   - clusters.go  — ClusterRevisions, ClusterNames (keyed by datatype.ClusterID)
//   - devicetypes.go — DeviceTypeRevisions, DeviceTypeNames, DeviceTypeServerClusters
//   - attribute_access_gen.go — attributeWritePrivileges (writable attributes
//     whose effective write privilege is above Operate),
//     attributeReadPrivileges (attributes whose effective read privilege is
//     above View), changesOmittedAttributes,
//     fabricScopedWritePaths (writable attributes whose effective access
//     is fabric-scoped or fabric-sensitive) and readOnlyAttributes (every
//     attribute below the global range that matter.js does not let a remote
//     party write)
//   - fabric_scope_gen.go — attributeFabricScopes (every readable attribute
//     whose effective access is fabric-scoped or fabric-sensitive: whether
//     it is sensitive, and the ids of its entry struct's fabric-sensitive
//     fields) and eventScopes (every event: whether it is
//     fabric-sensitive, and its read privilege)
//   - devicetype_requirements_gen.go — deviceTypeDefinitions (each device
//     type's requirement tree, conditions and composition: the device-type
//     layer of the snapshot), baseDeviceTypeDefinitions, clusterFeatures,
//     clusterClassifications, unbindableClusters
//   - timed_gen.go — timedInvokePaths (every request command whose
//     effective access carries "T", the timed-interaction quality) and
//     timedWritePaths (every attribute whose effective access carries it)
//   - large_message_gen.go — largeMessageCommands (every request command
//     whose effective quality carries "L", the Large Message quality)
//   - invoke_access_gen.go — fabricScopedInvokePaths (every request command
//     whose effective access is fabric-scoped, "F") and
//     elevatedInvokePrivileges (every request command whose effective
//     invoke privilege is above Operate)
//   - attribute_order_gen.go — attributeOrder (each cluster's attribute
//     ids ranked in the order matter.js serves them, the snapshot's
//     attributeOrder) and globalAttributeOrder
//   - version_profiles_gen.go — versionProfiles (each served Matter
//     version's profile, from its snapshot's "matter" block, with its tables)
//   - schema_provenance_gen.go — SchemaSnapshotSHA256
//
// It reads the same bytes package parity embeds rather than a second copy of
// the extract, so the generated constants cannot describe a snapshot no test
// validates against.
//
// The generated files carry a DO-NOT-EDIT banner and the module SPDX header.
// Run it through the schema package's go:generate directive:
//
//	go generate ./schema/...
//
// Or directly:
//
//	go run ./script/generate_matter_schema.go
//
// Refreshing the snapshot itself is a separate, manual step — see the usage
// block at the end of script/extract-from-matter-js.ts.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/schemaconst"
	"thingfabric.dev/go-fabric/script/versioninput"
)

// Paths are module-relative; main resolves them against the module root so the
// generator behaves the same run from the root and run by `go generate` with
// the schema package directory as its working directory.
const (
	schemaDir       = "schema"
	clustersFile    = "schema/clusters.go"
	devicetypesFile = "schema/devicetypes.go"
	provenanceFile  = "schema/schema_provenance_gen.go"
	versionFile     = "schema/version_profiles_gen.go"
	accessFile      = "schema/attribute_access_gen.go"
	requirementFile = "schema/devicetype_requirements_gen.go"
	timedFile       = "schema/timed_gen.go"
	largeMsgFile    = "schema/large_message_gen.go"
	namesFile       = "schema/element_names_gen.go"
	orderFile       = "schema/attribute_order_gen.go"
	fabricScopeFile = "schema/fabric_scope_gen.go"
	invokeFile      = "schema/invoke_access_gen.go"
)

// moduleRoot returns the directory holding this module's go.mod, found by
// walking up from this source file. Anchoring on the source rather than on the
// working directory keeps `go generate ./schema/...` (which runs with the
// package directory as cwd) reading and writing the same tree as a run from
// the module root.
func moduleRoot() (string, error) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("runtime.Caller(0) failed: cannot locate the module root")
	}
	dir := filepath.Dir(thisFile)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod found above %s", filepath.Dir(thisFile))
		}
		dir = parent
	}
}

// snapshotCluster mirrors the cluster shape in parity/schema.json.
type snapshotCluster struct {
	ID             uint32              `json:"id"`
	Name           string              `json:"name"`
	Revision       uint16              `json:"revision"`
	FeatureMap     uint32              `json:"featureMap"`
	Attributes     []snapshotAttribute `json:"attributes"`
	Commands       []snapshotCommand   `json:"commands"`
	Events         []snapshotEvent     `json:"events"`
	Features       []snapshotFeature   `json:"features"`
	Classification string              `json:"classification"`
	Bindable       *bool               `json:"bindable"`
	// Datatypes are the cluster's own datatypes: the structs an attribute's
	// list entry names with scope "cluster".
	Datatypes []snapshotDatatype `json:"datatypes"`
	// AttributeOrder is the cluster's attribute ids in the order matter.js
	// serves them in a wildcard read (the extractor's "Order layer").
	AttributeOrder []uint32 `json:"attributeOrder"`
}

// snapshotFeature mirrors one feature of a cluster in parity/schema.json.
type snapshotFeature struct {
	Name string `json:"name"`
	Bit  *int   `json:"bit"`
	// Effective carries the feature's title (matter.js FeatureModel.title).
	Effective *struct {
		Title string `json:"title"`
	} `json:"effective"`
}

// snapshotEvent mirrors one event of a cluster in parity/schema.json.
type snapshotEvent struct {
	ID   uint32 `json:"id"`
	Name string `json:"name"`
	// Effective carries the event's resolved access: its read privilege and
	// its fabric flag ("S" for a fabric-sensitive event).
	Effective *struct {
		Access snapshotAccess `json:"access"`
	} `json:"effective"`
}

// snapshotDatatype mirrors one datatype of parity/schema.json — a cluster's,
// a shared definition's or a global one: its name and, for a struct, its
// fields with their ids and access.
type snapshotDatatype struct {
	Name     string          `json:"name"`
	Metatype string          `json:"metatype"`
	Fields   []snapshotField `json:"fields"`
}

// snapshotField mirrors one field of a struct datatype: its id, its name
// and its access, of which the fabric flag ("S") is read here.
type snapshotField struct {
	ID     uint32 `json:"id"`
	Name   string `json:"name"`
	Access *struct {
		Fabric string `json:"fabric"`
	} `json:"access"`
}

// snapshotDefinition mirrors one shared definition of parity/schema.json
// (WebRtcTransportDefinitions): datatypes several clusters name as
// "<definition>.<datatype>".
type snapshotDefinition struct {
	Name      string             `json:"name"`
	Datatypes []snapshotDatatype `json:"datatypes"`
}

// snapshotAttribute mirrors one attribute of a cluster in parity/schema.json.
type snapshotAttribute struct {
	ID      uint32 `json:"id"`
	Name    string `json:"name"`
	Access  string `json:"access"`
	Quality string `json:"quality"`
	// Effective carries the attribute's resolved access — what matter.js's
	// effectiveAccess answers, a derived cluster's inherited attribute
	// included — field by field (the extractor's accessOut), with the timed
	// quality ("T") as access.timed, as for a command — and its resolved
	// quality, of which the fixed flag ("F") and changesOmitted ("C") are
	// read here.
	Effective *struct {
		Access  snapshotAccess `json:"access"`
		Quality struct {
			Fixed bool `json:"fixed"`
			// ChangesOmitted is the resolved "C" quality: a derived
			// cluster lists an inherited attribute without its quality
			// string, so the raw Quality above may lack it.
			ChangesOmitted bool `json:"changesOmitted"`
		} `json:"quality"`
		// Metatype is the attribute's resolved metatype ("array" for a
		// list) and Entry the datatype of a list's entries, with the scope
		// it is declared in.
		Metatype string `json:"metatype"`
		Entry    *struct {
			Type     string `json:"type"`
			Metatype string `json:"metatype"`
			Scope    string `json:"scope"`
		} `json:"entry"`
	} `json:"effective"`
}

// snapshotAccess mirrors an effective access in parity/schema.json: the
// fields of matter.js's Access the extractor writes (accessOut), each
// absent when matter.js leaves it undefined.
type snapshotAccess struct {
	RW        string `json:"rw"`
	ReadPriv  string `json:"readPriv"`
	WritePriv string `json:"writePriv"`
	Fabric    string `json:"fabric"`
	Timed     bool   `json:"timed"`
}

// String displays the access in the standard Matter syntax, a port of
// matter.js packages/model/src/aspects/Access.ts:193-223 at 2fc8945be
// (Access.toString): rw, the fabric flag, the privileges — once when read and write
// agree — and "T".
func (a snapshotAccess) String() string {
	var parts []string
	if a.RW != "" {
		parts = append(parts, a.RW)
	}
	if a.Fabric != "" {
		parts = append(parts, a.Fabric)
	}
	switch {
	case a.ReadPriv == a.WritePriv:
		if a.ReadPriv != "" {
			parts = append(parts, a.ReadPriv)
		}
	case a.ReadPriv != "":
		parts = append(parts, a.ReadPriv+a.WritePriv)
	default:
		parts = append(parts, a.WritePriv)
	}
	if a.Timed {
		parts = append(parts, "T")
	}
	return strings.Join(parts, " ")
}

// snapshotCommand mirrors one command of a cluster in parity/schema.json:
// its direction and the access and quality of its effective layer, where
// the extractor records the timed quality ("T") as access.timed and the
// Large Message quality ("L") as quality.largeMessage.
type snapshotCommand struct {
	ID        uint32 `json:"id"`
	Name      string `json:"name"`
	Direction string `json:"direction"`
	Effective *struct {
		// Direction is the effective direction: a derived cluster's
		// override of a base command (RvcOperationalState's Pause) states
		// none of its own and inherits the base's here.
		Direction string `json:"direction"`
		// Access is the command's effective access: Fabric "F" for a
		// fabric-scoped command, WritePriv its invoke privilege.
		Access struct {
			Timed     bool   `json:"timed"`
			Fabric    string `json:"fabric"`
			WritePriv string `json:"writePriv"`
		} `json:"access"`
		Quality struct {
			LargeMessage bool `json:"largeMessage"`
		} `json:"quality"`
	} `json:"effective"`
}

// snapshotRequirement mirrors one cluster requirement of a device type in
// parity/schema.json: which cluster the Matter Device Library
// specifies for the type, on which side, and under which conformance.
type snapshotRequirement struct {
	ID          uint32 `json:"id"`
	Name        string `json:"name"`
	Element     string `json:"element"`
	Conformance string `json:"conformance"`
}

// snapshotDeviceType mirrors the deviceType shape in parity/schema.json.
type snapshotDeviceType struct {
	ID             uint32                `json:"id"`
	Name           string                `json:"name"`
	Classification string                `json:"classification"`
	Revision       uint16                `json:"revision"`
	Requirements   []snapshotRequirement `json:"requirements"`
	Effective      *snapshotDTEffective  `json:"effective"`
}

// snapshotDTEffective mirrors a device type's effective layer: what
// matter.js's device type validation reads of it.
type snapshotDTEffective struct {
	Composition  string                  `json:"composition"`
	Base         string                  `json:"base"`
	Conditions   []string                `json:"conditions"`
	Requirements []snapshotDTRequirement `json:"requirements"`
}

// snapshotDTRequirement mirrors one requirement of a device type's
// effective layer, nested requirements included.
type snapshotDTRequirement struct {
	Element     string  `json:"element"`
	Name        string  `json:"name"`
	ID          *uint32 `json:"id"`
	Type        string  `json:"type"`
	Instance    int     `json:"instance"`
	Location    string  `json:"location"`
	Conformance *struct {
		Text string          `json:"text"`
		AST  json.RawMessage `json:"ast"`
	} `json:"conformance"`
	Constraint *struct {
		Text  string          `json:"text"`
		Value json.RawMessage `json:"value"`
		Min   json.RawMessage `json:"min"`
		Max   json.RawMessage `json:"max"`
	} `json:"constraint"`
	Quality  map[string]bool `json:"quality"`
	Referent *struct {
		ID          *uint32 `json:"id"`
		Bit         *uint32 `json:"bit"`
		Name        string  `json:"name"`
		Command     string  `json:"command"`
		Declarer    string  `json:"declarer"`
		Provisional bool    `json:"provisional"`
	} `json:"referent"`
	Requirements []snapshotDTRequirement `json:"requirements"`
}

// snapshotMatter mirrors the revisions parity/schema.json states of the
// specification it models.
type snapshotMatter struct {
	Revision                 string `json:"revision"`
	SpecificationVersion     uint32 `json:"specificationVersion"`
	DataModelRevision        uint16 `json:"dataModelRevision"`
	InteractionModelRevision uint8  `json:"interactionModelRevision"`
}

// snapshot is the top-level structure of parity/schema.json.
type snapshot struct {
	Matter          snapshotMatter       `json:"matter"`
	Clusters        []snapshotCluster    `json:"clusters"`
	DeviceTypes     []snapshotDeviceType `json:"deviceTypes"`
	BaseDeviceTypes []snapshotDeviceType `json:"baseDeviceTypes"`
	// GlobalDatatypes and Definitions are the datatypes a cluster's
	// attribute may name outside its own: the global ones and the shared
	// definitions.
	GlobalDatatypes []snapshotDatatype   `json:"globalDatatypes"`
	Definitions     []snapshotDefinition `json:"definitions"`
	// GlobalAttributeOrder is the order matter.js gives a cluster model
	// that defines no attribute of its own.
	GlobalAttributeOrder []uint32 `json:"globalAttributeOrder"`
}

func main() {
	// -root runs the generator over another tree holding parity/schema.json
	// and schema/ (schema/generator_test.go: a synthetic snapshot); the
	// default is this module. The schema constants the snapshot values are
	// stated as (schema/devicetype_requirements.go, conformance.go) and the identifiers a
	// condition constant must not take are always read from this module,
	// never from -root: they are the generator's vocabulary, not the
	// tree's input.
	rootFlag := flag.String("root", "", "the tree to read parity/schema.json from and write schema/ into (default: this module); the schema constants are read from this module either way")
	inputsFlag := flag.String("inputs", "", "the snapshots to read in place of the served versions', ascending, separated by commas and relative to -root (schema/generator_test.go: a version beside the served one)")
	flag.Parse()
	modRoot, err := moduleRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	if err := loadSchemaConsts(modRoot); err != nil {
		fmt.Fprintf(os.Stderr, "schema constants: %v\n", err)
		os.Exit(1)
	}
	root := *rootFlag
	if root == "" {
		root = modRoot
	}
	if err := os.Chdir(root); err != nil {
		fmt.Fprintf(os.Stderr, "chdir %s: %v\n", root, err)
		os.Exit(1)
	}

	versions, err := readVersions(*inputsFlag)
	if err == nil {
		err = generate(versions)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

// version is one served Matter version: its input and the snapshot in it.
type version struct {
	in   versioninput.Input
	snap snapshot
}

// readVersions reads the snapshots of the served versions, ascending
// (script/versioninput), or those files names, separated by commas. Each is
// sorted for a deterministic output.
func readVersions(files string) ([]version, error) {
	inputs, err := versioninput.Read(".")
	if files != "" {
		inputs, err = nil, nil
		for _, name := range strings.Split(files, ",") {
			raw, rerr := os.ReadFile(name)
			if rerr != nil {
				return nil, rerr
			}
			in, ierr := versioninput.Of(name, raw)
			if ierr != nil {
				return nil, ierr
			}
			inputs = append(inputs, in)
		}
		err = versioninput.Check(inputs)
	}
	if err != nil {
		return nil, err
	}
	fileHeaderTpl = fileHeader(inputs)
	out := make([]version, 0, len(inputs))
	for _, in := range inputs {
		v := version{in: in}
		if err := json.Unmarshal(in.Snapshot, &v.snap); err != nil {
			return nil, fmt.Errorf("parse %s: %w", in.Name, err)
		}
		if len(v.snap.Clusters) == 0 || len(v.snap.DeviceTypes) == 0 {
			return nil, fmt.Errorf("%s appears empty: %d clusters, %d deviceTypes", in.Name, len(v.snap.Clusters), len(v.snap.DeviceTypes))
		}
		sort.Slice(v.snap.Clusters, func(i, j int) bool { return v.snap.Clusters[i].ID < v.snap.Clusters[j].ID })
		sort.Slice(v.snap.DeviceTypes, func(i, j int) bool { return v.snap.DeviceTypes[i].ID < v.snap.DeviceTypes[j].ID })
		out = append(out, v)
	}
	return out, nil
}

// generate renders every file and, once all of them generated, writes those
// that changed.
func generate(versions []version) error {
	conditions, err := conditionConsts(versions)
	if err != nil {
		return err
	}
	tables := versionTables{}
	for _, f := range []struct {
		path string
		// lead is what the versions share, ahead of the tables.
		lead   string
		render func(snapshot) ([]byte, error)
	}{
		{clustersFile, "", clustersTables},
		{devicetypesFile, "", deviceTypesTables},
		{accessFile, "", accessTables},
		{fabricScopeFile, "", fabricScopeTables},
		{timedFile, "", timedTables},
		{largeMsgFile, "", largeMessageTables},
		{invokeFile, "", invokeAccessTables},
		{namesFile, "", namesTables},
		{orderFile, "", orderTables},
		{requirementFile, conditions, requirementsTables},
	} {
		src, err := tables.combine(versions, f.lead, f.render)
		if err == nil {
			err = writeIfChanged(f.path, src)
		}
		if err != nil {
			return fmt.Errorf("write %s: %w", f.path, err)
		}
	}
	if err := writeVersionFile(versions, tables); err != nil {
		return fmt.Errorf("write %s: %w", versionFile, err)
	}
	if err := writeProvenanceFile(versions); err != nil {
		return fmt.Errorf("write %s: %w", provenanceFile, err)
	}
	if err := stagePreviewAPI(versions, conditions); err != nil {
		return fmt.Errorf("write %s: %w", previewList, err)
	}
	if err := os.MkdirAll(schemaDir, 0o755); err != nil {
		return err
	}
	return commitStaged()
}

// previewList names the exported identifiers only a preview version has.
const previewList = versioninput.PreviewAPIDir + "/schema.txt"

// stagePreviewAPI stages the list of the condition constants, the only
// exported identifiers this program takes from a snapshot, that no version but
// a preview declares.
func stagePreviewAPI(versions []version, conditions string) error {
	released, err := conditionConsts(slices.DeleteFunc(slices.Clone(versions), func(v version) bool { return v.in.Overlay }))
	if err != nil {
		return err
	}
	file := func(consts string) map[string][]byte {
		return map[string][]byte{requirementFile: []byte("package schema\n" + consts)}
	}
	list, err := versioninput.PreviewAPI("script/generate_matter_schema.go", file(conditions), file(released))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(versioninput.PreviewAPIDir, 0o755); err != nil {
		return err
	}
	staged = append(staged, stagedFile{path: previewList, content: list})
	return nil
}

// versionTables are the Go variables that hold the tables, by the table's
// name and the version's place.
type versionTables map[string][]string

// combine renders one file of tables: those of the first version as render
// writes them, and of each later one the tables that differ from every
// earlier version's, under the name with the version's suffix. The header names
// the snapshots the file has a table of. Tables that
// agree are one variable; they are compared token by token, comments left
// out.
func (t versionTables) combine(versions []version, lead string, render func(snapshot) ([]byte, error)) ([]byte, error) {
	var out bytes.Buffer
	stated := []versioninput.Input{versions[0].in}
	type held struct{ tokens, variable string }
	known := map[string][]held{}
	for i, v := range versions {
		src, err := render(v.snap)
		if err != nil {
			return nil, fmt.Errorf("matter %s: %w", v.in.Line, err)
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, "", src, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("matter %s: %w", v.in.Line, err)
		}
		if i == 0 {
			out.WriteString(lead)
			out.Write(bytes.TrimPrefix(src, []byte(fileHeaderTpl)))
		}
		for _, d := range file.Decls {
			spec := d.(*ast.GenDecl).Specs[0].(*ast.ValueSpec)
			name := spec.Names[0].Name
			body := src[set.Position(spec.Names[0].End()).Offset:set.Position(d.End()).Offset]
			h := held{tokensOf(body), name}
			at := slices.IndexFunc(known[name], func(k held) bool { return k.tokens == h.tokens })
			switch {
			case at >= 0:
				h = known[name][at]
			case i > 0:
				if stated[len(stated)-1].Line != v.in.Line {
					stated = append(stated, v.in)
				}
				h.variable += versioninput.Suffix(v.in.Line)
				fmt.Fprintf(&out, "\n// %s is [%s] of Matter %s.\nvar %s%s\n", h.variable, name, v.in.Line, h.variable, body)
				known[name] = append(known[name], h)
			default:
				known[name] = append(known[name], h)
			}
			if len(t[name]) != i {
				return nil, fmt.Errorf("table %s is not in every version", name)
			}
			t[name] = append(t[name], h.variable)
		}
	}
	return append([]byte(fileHeader(stated)), out.Bytes()...), nil
}

// tokensOf are the tokens of a piece of Go source, its comments left out.
func tokensOf(src []byte) string {
	var s scanner.Scanner
	set := token.NewFileSet()
	s.Init(set.AddFile("", set.Base(), len(src)), src, nil, 0)
	var b strings.Builder
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return b.String()
		}
		b.WriteString(tok.String() + " " + lit + " ")
	}
}

// fileHeaderTpl opens every generated file; main sets it with the names of
// the snapshots it read.
var fileHeaderTpl string

func fileHeader(inputs []versioninput.Input) string {
	names, head := make([]string, 0, len(inputs)), fileheader.FromMatterJS
	for _, in := range inputs {
		names = append(names, in.Name)
		if in.Overlay {
			head = fileheader.FromMatterJSAndCHIP(fileheader.OverlayNotice)
		}
	}
	return head + `
// Code generated by script/generate_matter_schema.go from
// ` + strings.Join(names, ",\n// ") + ` — DO NOT EDIT.
// Run ` + "`go generate ./schema/...`" + ` to regenerate.

package schema

`
}

func clustersTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)

	// ClusterRevisions
	buf.WriteString("// clusterRevisions maps every cluster ID present in the matter.js HEAD\n")
	buf.WriteString("// schema snapshot to its revision number. Generated from\n")
	buf.WriteString("// parity/schema.json.\n")
	buf.WriteString("var clusterRevisions = map[datatype.ClusterID]uint16{\n")
	for _, c := range snap.Clusters {
		fmt.Fprintf(&buf, "\t0x%04X: %d, // %s\n", c.ID, c.Revision, c.Name)
	}
	buf.WriteString("}\n\n")

	// ClusterNames
	buf.WriteString("// clusterNames maps every cluster ID to its canonical matter.js name.\n")
	buf.WriteString("var clusterNames = map[datatype.ClusterID]string{\n")
	for _, c := range snap.Clusters {
		fmt.Fprintf(&buf, "\t0x%04X: %q,\n", c.ID, c.Name)
	}
	buf.WriteString("}\n")

	return buf.Bytes(), nil
}

func deviceTypesTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)

	// DeviceTypeRevisions
	buf.WriteString("// deviceTypeRevisions maps every device-type ID present in the matter.js\n")
	buf.WriteString("// HEAD schema snapshot to its revision number. Generated from\n")
	buf.WriteString("// parity/schema.json.\n")
	buf.WriteString("var deviceTypeRevisions = map[datatype.DeviceTypeID]uint16{\n")
	for _, dt := range snap.DeviceTypes {
		fmt.Fprintf(&buf, "\t0x%04X: %d, // %s\n", dt.ID, dt.Revision, dt.Name)
	}
	buf.WriteString("}\n\n")

	// DeviceTypeNames
	buf.WriteString("// deviceTypeNames maps every device-type ID to its canonical matter.js name.\n")
	buf.WriteString("var deviceTypeNames = map[datatype.DeviceTypeID]string{\n")
	for _, dt := range snap.DeviceTypes {
		fmt.Fprintf(&buf, "\t0x%04X: %q,\n", dt.ID, dt.Name)
	}
	buf.WriteString("}\n\n")

	// DeviceTypeServerClusters
	buf.WriteString("// deviceTypeServerClusters maps every device-type ID to the cluster IDs the\n")
	buf.WriteString("// Matter Device Library specifies for it as a SERVER cluster, excluding\n")
	buf.WriteString("// those whose conformance is X (disallowed). A cluster absent from a type's\n")
	buf.WriteString("// set may not be mounted as a server on an endpoint of that type: the\n")
	buf.WriteString("// device would be non-conformant, and ecosystems reject it in ways that\n")
	buf.WriteString("// range from ignoring the extra cluster to mis-categorising the whole\n")
	buf.WriteString("// accessory. Clusters the type specifies only as a CLIENT are deliberately\n")
	buf.WriteString("// absent here — a client requirement means the type CONSUMES that cluster\n")
	buf.WriteString("// from another endpoint, not that it may serve it.\n")
	buf.WriteString("//\n")
	buf.WriteString("// Generated from parity/schema.json.\n")
	buf.WriteString("var deviceTypeServerClusters = map[datatype.DeviceTypeID][]datatype.ClusterID{\n")
	for _, dt := range snap.DeviceTypes {
		ids := serverClusterIDs(dt)
		if len(ids) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", dt.ID, dt.Name)
		for _, r := range ids {
			fmt.Fprintf(&buf, "\t\t0x%04X, // %s (%s)\n", r.ID, r.Name, conformanceOrNone(r.Conformance))
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")

	// DeviceTypeMandatoryServerClusters
	buf.WriteString("// deviceTypeMandatoryServerClusters maps every device-type ID to the server\n")
	buf.WriteString("// clusters the Matter Device Library makes unconditionally mandatory for it\n")
	buf.WriteString("// (conformance exactly M), those of the type it derives from included.\n")
	buf.WriteString("// matter.js's `requirements.server.mandatory` differs: it has the type's own\n")
	buf.WriteString("// ones and the servers Base mandates for it, such as Binding. A cluster whose\n")
	buf.WriteString("// conformance carries a condition, a feature or a revision gate is absent:\n")
	buf.WriteString("// whether it applies is the projection's decision, not the schema's.\n")
	buf.WriteString("//\n")
	buf.WriteString("// Generated from parity/schema.json.\n")
	buf.WriteString("var deviceTypeMandatoryServerClusters = map[datatype.DeviceTypeID][]datatype.ClusterID{\n")
	for _, dt := range snap.DeviceTypes {
		var ids []snapshotRequirement
		for _, r := range serverClusterIDs(dt) {
			if strings.TrimSpace(r.Conformance) == "M" {
				ids = append(ids, r)
			}
		}
		if len(ids) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", dt.ID, dt.Name)
		for _, r := range ids {
			fmt.Fprintf(&buf, "\t\t0x%04X, // %s\n", r.ID, r.Name)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")

	return buf.Bytes(), nil
}

// writeVersionFile emits the profile of each version: what its snapshot
// states of itself, and its tables. A revision a snapshot does not state is
// an error.
func writeVersionFile(versions []version, tables versionTables) error {
	names := make([]string, 0, len(tables))
	for name := range tables {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	buf.WriteString("// versionProfiles are the Matter versions the module serves, ascending.\n")
	buf.WriteString("var versionProfiles = []*VersionProfile{\n")
	for i, v := range versions {
		if v.in.Unserved && (i == 0 || !versions[i-1].in.Unserved) {
			buf.WriteString("}\n\n// unservedProfiles are the versions above them the module holds the definitions\n// of and does not serve: only its tests reach them (internal/versionseam).\n")
			buf.WriteString("var unservedProfiles = []*VersionProfile{\n")
		}
		m := v.snap.Matter
		if m.SpecificationVersion == 0 || m.DataModelRevision == 0 || m.InteractionModelRevision == 0 {
			return fmt.Errorf("matter %s: specificationVersion %d, dataModelRevision %d, interactionModelRevision %d: the snapshot states not all of them",
				v.in.Line, m.SpecificationVersion, m.DataModelRevision, m.InteractionModelRevision)
		}
		fmt.Fprintf(&buf, "\t{\n\t\tline: %q,\n", v.in.Line)
		fmt.Fprintf(&buf, "\t\tlevel: %q,\n", m.Revision)
		if v.in.Overlay {
			buf.WriteString("\t\tpreview: true,\n")
		}
		fmt.Fprintf(&buf, "\t\tspecificationVersion: 0x%08X,\n", m.SpecificationVersion)
		fmt.Fprintf(&buf, "\t\tdataModelRevision: %d,\n", m.DataModelRevision)
		fmt.Fprintf(&buf, "\t\tinteractionModelRevision: %d,\n", m.InteractionModelRevision)
		buf.WriteString("\t\ttables: tables{\n")
		for _, name := range names {
			fmt.Fprintf(&buf, "\t\t\t%s: %s,\n", name, tables[name][i])
		}
		buf.WriteString("\t\t},\n\t},\n")
	}
	buf.WriteString("}\n")
	if !versions[len(versions)-1].in.Unserved {
		buf.WriteString("\n// unservedProfiles are the versions the module holds the definitions of and does\n// not serve: none.\nvar unservedProfiles []*VersionProfile\n")
	}
	return writeIfChanged(versionFile, buf.Bytes())
}

// writeProvenanceFile emits the hash of each version's snapshot, which lets a
// test detect a generated table edited without the generator.
func writeProvenanceFile(versions []version) error {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	for i, v := range versions {
		sum := sha256.Sum256(v.in.Snapshot)
		if i > 0 {
			name := "SchemaSnapshotSHA256" + versioninput.Suffix(v.in.Line)
			of := v.in.Name
			if v.in.Overlay {
				of += ", merged into the first"
			}
			fmt.Fprintf(&buf, "\n// %s is [SchemaSnapshotSHA256] of\n// %s.\nconst %s = %q\n", name, of, name, hex.EncodeToString(sum[:]))
			continue
		}
		buf.WriteString("// SchemaSnapshotSHA256 is the SHA-256 hex digest of\n")
		fmt.Fprintf(&buf, "// %s at generation time.\n", v.in.Name)
		buf.WriteString("// The TestMatterSchemaSnapshotHashMatchesEmbedded test recomputes the\n")
		buf.WriteString("// hash at test time and fails when they diverge — catching hand-edits\n")
		buf.WriteString("// to generated constants that did not go through the generator.\n")
		fmt.Fprintf(&buf, "const SchemaSnapshotSHA256 = %q\n", hex.EncodeToString(sum[:]))
	}
	return writeIfChanged(provenanceFile, buf.Bytes())
}

// staged holds the files a run generated, written only once every table
// generated (commitStaged): a failure at a later table must not leave the
// earlier ones regenerated beside stale ones.
var staged []stagedFile

type stagedFile struct {
	path    string
	content []byte
}

// writeIfChanged gofmts content and stages it for path when the result
// differs from what is on disk, keeping file mtimes stable on repeated runs.
//
// The formatting pass is part of the generator rather than a separate step
// after it: the emitted maps rely on gofmt's comment alignment, so a raw write
// would leave the tree failing the formatter gate on an otherwise unchanged
// regeneration.
func writeIfChanged(path string, content []byte) error {
	// A table keyed by a Matter identifier names package datatype; the
	// header cannot know which file does.
	if bytes.Contains(content, []byte("datatype.")) {
		content = bytes.Replace(content, []byte("\npackage schema\n"), []byte("\npackage schema\n\nimport \"thingfabric.dev/go-fabric/datatype\"\n"), 1)
	}
	formatted, err := format.Source(content)
	if err != nil {
		return fmt.Errorf("gofmt %s: %w", path, err)
	}
	content = formatted

	old, err := os.ReadFile(path)
	if err == nil && bytes.Equal(old, content) {
		fmt.Printf("  (unchanged: %s)\n", path)
		return nil
	}
	staged = append(staged, stagedFile{path: path, content: content})
	return nil
}

// commitStaged writes every staged file: each into a temporary file beside
// it first, then all renamed into place, so an interrupted run leaves a
// file old or new, never truncated, and a failed write leaves every file
// as it was.
func commitStaged() error {
	tmps := make([]string, 0, len(staged))
	removeAll := func() {
		for _, tmp := range tmps {
			_ = os.Remove(tmp)
		}
	}
	for _, f := range staged {
		tmp, err := writeTemp(f.path, f.content)
		if err != nil {
			removeAll()
			return fmt.Errorf("write %s: %w", f.path, err)
		}
		tmps = append(tmps, tmp)
	}
	for i, f := range staged {
		if err := os.Rename(tmps[i], f.path); err != nil {
			removeAll()
			return fmt.Errorf("rename %s: %w", f.path, err)
		}
	}
	return nil
}

// writeTemp writes content into a new temporary file in path's directory,
// with the mode of the file at path (0o644 for a new one).
func writeTemp(path string, content []byte) (string, error) {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), mode)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// serverClusterIDs returns dt's server-cluster requirements in ascending ID
// order, dropping those with conformance X — the Device Library's marker for
// "this cluster is disallowed on this device type".
func serverClusterIDs(dt snapshotDeviceType) []snapshotRequirement {
	out := make([]snapshotRequirement, 0, len(dt.Requirements))
	for _, r := range dt.Requirements {
		if r.Element != "serverCluster" || strings.TrimSpace(r.Conformance) == "X" {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// conformanceOrNone renders a requirement's conformance for the generated
// comment; the Descriptor requirement carries none.
func conformanceOrNone(c string) string {
	if strings.TrimSpace(c) == "" {
		return "-"
	}
	return c
}

// writePrivilege is an attribute's write privilege from its effective
// access in the snapshot: 0 for an attribute that is not writable (matter.js
// Access.writable, packages/model/src/aspects/Access.ts:44-46 at 2fc8945be:
// an rw other than "R"), else the level of writePriv — 3 Operate, 4 Manage,
// 5 Administer. A writable attribute whose effective access names no write
// privilege, or one this table does not know, is an error: the generator
// states no privilege the snapshot does not carry.
func writePrivilege(a snapshotAccess) (uint8, error) {
	switch a.RW {
	case "", "R":
		return 0, nil
	case "RW", "R[W]", "W":
	default:
		return 0, fmt.Errorf("effective access rw %q is not one this generator knows", a.RW)
	}
	switch a.WritePriv {
	case "O":
		return 3, nil
	case "M":
		return 4, nil
	case "A":
		return 5, nil
	default:
		return 0, fmt.Errorf("writable (rw %q) with write privilege %q: want O, M or A", a.RW, a.WritePriv)
	}
}

// readPrivilege is an attribute's read privilege from its effective access
// in the snapshot: the level of readPriv — 1 View, 3 Operate, 4 Manage,
// 5 Administer (matter.js Access.readPriv, AccessControl.ts readLevel). An
// attribute whose effective access names no read privilege, or one this
// table does not know, is an error: the generator states no privilege the
// snapshot does not carry.
func readPrivilege(a snapshotAccess) (uint8, error) {
	switch a.ReadPriv {
	case "V":
		return 1, nil
	case "O":
		return 3, nil
	case "M":
		return 4, nil
	case "A":
		return 5, nil
	default:
		return 0, fmt.Errorf("read privilege %q: want V, O, M or A", a.ReadPriv)
	}
}

// privilegeConst names the datatype.Privilege constant of a level
// writePrivilege or readPrivilege returned (1, 3, 4, 5); the generated
// tables state the constant, never the number. A level it does not name
// is an error the caller reports with the element it came from.
func privilegeConst(p uint8) (string, error) {
	switch p {
	case 1:
		return "datatype.PrivilegeView", nil
	case 3:
		return "datatype.PrivilegeOperate", nil
	case 4:
		return "datatype.PrivilegeManage", nil
	case 5:
		return "datatype.PrivilegeAdminister", nil
	default:
		return "", fmt.Errorf("privilege level %d is none the generator derives: want 1, 3, 4 or 5", p)
	}
}

func accessTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	buf.WriteString("// attributeWritePrivileges maps every writable attribute whose matter.js\n")
	buf.WriteString("// write privilege is above Operate (4 Manage, 5 Administer) to that\n")
	buf.WriteString("// privilege. Generated from each attribute's effective access in\n")
	buf.WriteString("// parity/schema.json.\n")
	buf.WriteString("var attributeWritePrivileges = map[datatype.ClusterID]map[datatype.AttributeID]datatype.Privilege{\n")
	// The attribute's own effective access, as timedTables reads it: a
	// derived cluster (BridgedDeviceBasicInformation from BasicInformation,
	// the mode clusters from ModeBase) lists the attributes it inherits
	// without an access string, and matter.js's effectiveAccess — which the
	// extractor records per attribute — is where the base's is resolved.
	// Looking the string up by (id, name) in whichever cluster states one
	// first would take another cluster's privilege as soon as two disagree.
	for _, c := range snap.Clusters {
		var rows []string
		for _, a := range c.Attributes {
			if a.Effective == nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): the snapshot carries no effective layer", c.Name, c.ID, a.Name, a.ID)
			}
			p, err := writePrivilege(a.Effective.Access)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): %w", c.Name, c.ID, a.Name, a.ID, err)
			}
			if p > 3 {
				pc, err := privilegeConst(p)
				if err != nil {
					return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): %w", c.Name, c.ID, a.Name, a.ID, err)
				}
				rows = append(rows, fmt.Sprintf("\t\t0x%04X: %s, // %s %q\n", a.ID, pc, a.Name, a.Effective.Access))
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	buf.WriteString("// attributeReadPrivileges maps every attribute whose matter.js read\n")
	buf.WriteString("// privilege is above View (3 Operate, 4 Manage, 5 Administer) to that\n")
	buf.WriteString("// privilege. Generated from each attribute's effective access in\n")
	buf.WriteString("// parity/schema.json, as attributeWritePrivileges is.\n")
	buf.WriteString("var attributeReadPrivileges = map[datatype.ClusterID]map[datatype.AttributeID]datatype.Privilege{\n")
	for _, c := range snap.Clusters {
		var rows []string
		for _, a := range c.Attributes {
			p, err := readPrivilege(a.Effective.Access)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): %w", c.Name, c.ID, a.Name, a.ID, err)
			}
			if p > 1 {
				pc, err := privilegeConst(p)
				if err != nil {
					return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): %w", c.Name, c.ID, a.Name, a.ID, err)
				}
				rows = append(rows, fmt.Sprintf("\t\t0x%04X: %s, // %s %q\n", a.ID, pc, a.Name, a.Effective.Access))
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	buf.WriteString("// changesOmittedAttributes lists every attribute whose matter.js quality\n")
	buf.WriteString("// carries \"C\" (changesOmitted): a change to it is never reported to a\n")
	buf.WriteString("// subscriber. Generated from the effective quality in parity/schema.json.\n")
	buf.WriteString("var changesOmittedAttributes = map[datatype.ClusterID]map[datatype.AttributeID]struct{}{\n")
	for _, c := range snap.Clusters {
		var rows []string
		for _, a := range c.Attributes {
			// The effective quality, as every other table here reads the
			// effective layer: an inherited attribute carries no quality
			// string of its own.
			if a.Effective == nil {
				return nil, fmt.Errorf("%s.%s: attribute without an effective block: no quality to generate from", c.Name, a.Name)
			}
			if !a.Effective.Quality.ChangesOmitted {
				continue
			}
			row := fmt.Sprintf("\t\t0x%04X: {}, // %s", a.ID, a.Name)
			if a.Quality != "" {
				row += fmt.Sprintf(" %q", a.Quality)
			}
			rows = append(rows, row+"\n")
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	// fabricScopedWritePaths: matter.js's limits.fabricScoped
	// (packages/protocol/src/action/server/AccessControl.ts:524 at 2fc8945be,
	// fabric "F" or "S") on an attribute that is writable — the attributes
	// AttributeWriteResponse.ts:255-258 refuses without an accessing fabric.
	buf.WriteString("// fabricScopedWritePaths lists every writable attribute whose effective\n")
	buf.WriteString("// access in parity/schema.json has an \"F\" or an \"S\": a write\n")
	buf.WriteString("// to it needs an accessing fabric.\n")
	buf.WriteString("var fabricScopedWritePaths = map[datatype.ClusterID]map[datatype.AttributeID]struct{}{\n")
	for _, c := range snap.Clusters {
		var rows []string
		for _, a := range c.Attributes {
			if a.Effective == nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): the snapshot carries no effective layer", c.Name, c.ID, a.Name, a.ID)
			}
			acc := a.Effective.Access
			switch acc.Fabric {
			case "":
				continue
			case "F", "S":
			default:
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): effective access fabric %q is not one this generator knows", c.Name, c.ID, a.Name, a.ID, acc.Fabric)
			}
			p, err := writePrivilege(acc)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): %w", c.Name, c.ID, a.Name, a.ID, err)
			}
			if p == 0 {
				continue
			}
			rows = append(rows, fmt.Sprintf("\t\t0x%04X: {}, // %s %q\n", a.ID, a.Name, acc))
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	// readOnlyAttributes: the complement of matter.js's limits.writable
	// (packages/protocol/src/action/server/AccessControl.ts:523 at 2fc8945be,
	// `access.writable && !fixed`), over every cluster of the snapshot. The
	// ids of the global range are left to the write gate: the snapshot
	// lists FeatureMap and ClusterRevision where a cluster's element file
	// states them and none of the other four, so a table built from it
	// would cover the range in part.
	buf.WriteString("// readOnlyAttributes lists every attribute below the global range\n")
	buf.WriteString("// (0xFFF8) that a remote party may not write: its effective access in\n")
	buf.WriteString("// parity/schema.json is not writable, or its effective quality is fixed\n")
	buf.WriteString("// (\"F\"). The global attributes are read-only on every cluster and are\n")
	buf.WriteString("// answered by AttributeWritable itself.\n")
	buf.WriteString("var readOnlyAttributes = map[datatype.ClusterID]map[datatype.AttributeID]struct{}{\n")
	for _, c := range snap.Clusters {
		var rows []string
		for _, a := range c.Attributes {
			if a.ID >= globalAttributeFirst {
				continue
			}
			if a.Effective == nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): the snapshot carries no effective layer", c.Name, c.ID, a.Name, a.ID)
			}
			p, err := writePrivilege(a.Effective.Access)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): %w", c.Name, c.ID, a.Name, a.ID, err)
			}
			switch {
			case p == 0:
				rows = append(rows, fmt.Sprintf("\t\t0x%04X: {}, // %s %q\n", a.ID, a.Name, a.Effective.Access))
			case a.Effective.Quality.Fixed:
				rows = append(rows, fmt.Sprintf("\t\t0x%04X: {}, // %s %q, fixed\n", a.ID, a.Name, a.Effective.Access))
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")
	out, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, err
	}
	return out, nil
}

// globalAttributeFirst is the first id of the global attribute range
// (GeneratedCommandList 0xFFF8 … ClusterRevision 0xFFFD; matter.js
// packages/model/src/standard/elements/generated-command-list.element.ts:14
// at 2fc8945be).
const globalAttributeFirst = 0xFFF8

// timedTables emits timedInvokePaths: every request command whose
// effective access carries the timed quality ("T", matter.js
// Access.Timed.Required), which matter.js answers NeedsTimedInteraction for
// outside a timed interaction
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:298-301).
// A request command is one whose effective direction is (commandDirection),
// and one without an effective block is an error (errNoEffective).
func timedTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	buf.WriteString("// timedInvokePaths lists every request command whose effective access in\n")
	buf.WriteString("// parity/schema.json carries the timed quality (\"T\"): it may only be\n")
	buf.WriteString("// invoked inside a timed interaction.\n")
	buf.WriteString("var timedInvokePaths = map[datatype.ClusterID]map[datatype.CommandID]struct{}{\n")
	for _, c := range snap.Clusters {
		cmds := slices.Clone(c.Commands)
		sort.Slice(cmds, func(i, j int) bool { return cmds[i].ID < cmds[j].ID })
		var rows []string
		for _, m := range cmds {
			req, err := isRequest(c, m)
			if err != nil {
				return nil, err
			}
			if !req {
				continue
			}
			if m.Effective == nil {
				return nil, errNoEffective(c, m)
			}
			if !m.Effective.Access.Timed {
				continue
			}
			rows = append(rows, fmt.Sprintf("\t\t0x%02X: {}, // %s\n", m.ID, m.Name))
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	// timedWritePaths: matter.js request/Write.ts:202 at 2fc8945be makes a
	// write timed when an attribute's effective access carries the timed
	// quality.
	buf.WriteString("// timedWritePaths lists every attribute whose effective access in\n")
	buf.WriteString("// parity/schema.json carries the timed quality (\"T\"): a client writes\n")
	buf.WriteString("// it inside a timed interaction.\n")
	buf.WriteString("var timedWritePaths = map[datatype.ClusterID]map[datatype.AttributeID]struct{}{\n")
	for _, c := range snap.Clusters {
		attrs := slices.Clone(c.Attributes)
		sort.Slice(attrs, func(i, j int) bool { return attrs[i].ID < attrs[j].ID })
		var rows []string
		for _, a := range attrs {
			if a.Effective == nil || !a.Effective.Access.Timed {
				continue
			}
			rows = append(rows, fmt.Sprintf("\t\t0x%04X: {}, // %s\n", a.ID, a.Name))
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")
	out, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, err
	}
	return out, nil
}

// fabricScopeTables emits attributeFabricScopes and eventScopes, the
// table the dispatcher scopes a request's read by and the event gate reads.
//
// attributeFabricScopes: every readable attribute (an rw other than "W")
// whose effective access names fabric "F" or "S" — matter.js's
// limits.fabricScoped (packages/protocol/src/action/server/AccessControl.ts:524
// at 2fc8945be). A row states whether the attribute itself is "S" and the
// ids of the fields of its list entry's struct whose access is "S". The
// entry struct is looked up where the entry's scope names it: a
// "<definition>.<name>" in the shared definitions, scope "cluster" in the
// cluster's datatypes, else the global datatypes. An attribute that is no
// list of structs, an entry struct the snapshot does not hold, and one
// without a FabricIndex field (id 254) are errors: the generator states no
// scope the snapshot does not carry.
//
// eventScopes: every event of the snapshot, whether its effective access
// is "S" and its read privilege.
func fabricScopeTables(snap snapshot) ([]byte, error) {
	globals := map[string]snapshotDatatype{}
	for _, t := range snap.GlobalDatatypes {
		globals[t.Name] = t
	}
	definitions := map[string]map[string]snapshotDatatype{}
	for _, d := range snap.Definitions {
		m := map[string]snapshotDatatype{}
		for _, t := range d.Datatypes {
			m[t.Name] = t
		}
		definitions[d.Name] = m
	}
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	buf.WriteString("// attributeFabricScopes lists every readable attribute whose effective\n")
	buf.WriteString("// access in parity/schema.json has an \"F\" or an \"S\":\n")
	buf.WriteString("// Sensitive for \"S\", and Fields, the ids of the fields of the\n")
	buf.WriteString("// list entry's struct whose access is \"S\".\n")
	buf.WriteString("var attributeFabricScopes = map[datatype.ClusterID]map[datatype.AttributeID]FabricScope{\n")
	for _, c := range snap.Clusters {
		own := map[string]snapshotDatatype{}
		for _, t := range c.Datatypes {
			own[t.Name] = t
		}
		attrs := slices.Clone(c.Attributes)
		sort.Slice(attrs, func(i, j int) bool { return attrs[i].ID < attrs[j].ID })
		var rows []string
		for _, a := range attrs {
			if a.Effective == nil {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): the snapshot carries no effective layer", c.Name, c.ID, a.Name, a.ID)
			}
			acc := a.Effective.Access
			switch acc.Fabric {
			case "":
				continue
			case "F", "S":
			default:
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): effective access fabric %q is not one this generator knows", c.Name, c.ID, a.Name, a.ID, acc.Fabric)
			}
			if acc.RW == "W" {
				continue
			}
			entry := a.Effective.Entry
			if a.Effective.Metatype != "array" || entry == nil || entry.Metatype != "object" {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): fabric %q on an attribute that is no list of structs", c.Name, c.ID, a.Name, a.ID, acc.Fabric)
			}
			var st snapshotDatatype
			var found bool
			switch def, name, qualified := strings.Cut(entry.Type, "."); {
			case qualified:
				st, found = definitions[def][name]
			case entry.Scope == "cluster":
				st, found = own[entry.Type]
			default:
				st, found = globals[entry.Type]
			}
			if !found {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): entry struct %q (scope %q) is not in the snapshot", c.Name, c.ID, a.Name, a.ID, entry.Type, entry.Scope)
			}
			var fields []string
			hasIndex := false
			for _, f := range st.Fields {
				if f.ID == 254 {
					hasIndex = true
				}
				if f.Access != nil && f.Access.Fabric == "S" {
					fields = append(fields, fmt.Sprintf("0x%02X", f.ID))
				}
			}
			if !hasIndex {
				return nil, fmt.Errorf("%s (0x%04X) attribute %s (0x%04X): entry struct %q has no FabricIndex field (254)", c.Name, c.ID, a.Name, a.ID, entry.Type)
			}
			var fieldsOut []string
			if acc.Fabric == "S" {
				fieldsOut = append(fieldsOut, "Sensitive: true")
			}
			if len(fields) > 0 {
				fieldsOut = append(fieldsOut, "Fields: []uint32{"+strings.Join(fields, ", ")+"}")
			}
			rows = append(rows, fmt.Sprintf("\t\t0x%04X: {%s}, // %s %q, entry %s\n", a.ID, strings.Join(fieldsOut, ", "), a.Name, acc, entry.Type))
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	buf.WriteString("// eventScopes lists every event of parity/schema.json: Sensitive when its\n")
	buf.WriteString("// effective access is fabric-sensitive (\"S\"), and its read privilege —\n")
	buf.WriteString("// 1 View, 3 Operate, 4 Manage, 5 Administer.\n")
	buf.WriteString("var eventScopes = map[datatype.ClusterID]map[datatype.EventID]EventScope{\n")
	for _, c := range snap.Clusters {
		events := slices.Clone(c.Events)
		sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
		var rows []string
		for _, e := range events {
			if e.Effective == nil {
				return nil, fmt.Errorf("%s (0x%04X) event %s (0x%02X): the snapshot carries no effective layer", c.Name, c.ID, e.Name, e.ID)
			}
			acc := e.Effective.Access
			var sensitive string
			switch acc.Fabric {
			case "":
			case "S":
				sensitive = "Sensitive: true, "
			default:
				return nil, fmt.Errorf("%s (0x%04X) event %s (0x%02X): effective access fabric %q is not one this generator knows", c.Name, c.ID, e.Name, e.ID, acc.Fabric)
			}
			p, err := readPrivilege(acc)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) event %s (0x%02X): %w", c.Name, c.ID, e.Name, e.ID, err)
			}
			pc, err := privilegeConst(p)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) event %s (0x%02X): %w", c.Name, c.ID, e.Name, e.ID, err)
			}
			rows = append(rows, fmt.Sprintf("\t\t0x%02X: {%sReadPrivilege: %s}, // %s %q\n", e.ID, sensitive, pc, e.Name, acc))
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")
	out, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, err
	}
	return out, nil
}

// largeMessageTables emits largeMessageCommands: every request command
// whose effective quality carries the Large Message quality ("L", matter.js
// Quality.largeMessage, packages/model/src/aspects/Quality.ts:71), which
// matter.js's client reads to send the invoke over TCP
// (packages/protocol/src/action/client/ClientInteraction.ts:130-146
// inferLargeMessage, which probes the request command's schema). Request
// commands are selected as timedTables selects them.
func largeMessageTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	buf.WriteString("// largeMessageCommands lists every request command whose effective quality\n")
	buf.WriteString("// in parity/schema.json carries the Large Message quality (\"L\"): its\n")
	buf.WriteString("// invoke needs a transport that carries large messages (TCP).\n")
	buf.WriteString("var largeMessageCommands = map[datatype.ClusterID]map[datatype.CommandID]struct{}{\n")
	for _, c := range snap.Clusters {
		cmds := slices.Clone(c.Commands)
		sort.Slice(cmds, func(i, j int) bool { return cmds[i].ID < cmds[j].ID })
		var rows []string
		for _, m := range cmds {
			req, err := isRequest(c, m)
			if err != nil {
				return nil, err
			}
			if !req {
				continue
			}
			if m.Effective == nil {
				return nil, errNoEffective(c, m)
			}
			if !m.Effective.Quality.LargeMessage {
				continue
			}
			rows = append(rows, fmt.Sprintf("\t\t0x%02X: {}, // %s\n", m.ID, m.Name))
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		for _, r := range rows {
			buf.WriteString(r)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")
	out, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, err
	}
	return out, nil
}

// invokeAccessTables emits the two command tables the invoke gates read,
// both from each request command's effective access (the command's
// effective direction, commandDirection):
//
//   - fabricScopedInvokePaths: access fabric "F". A command without an
//     accessing fabric answers UNSUPPORTED_ACCESS (im/invoke.go).
//   - elevatedInvokePrivileges: writePriv "M" (4 Manage) or "A"
//     (5 Administer); "O" is the Operate default and stays out.
//
// A fabric quality other than "F", or a writePriv this table does not know,
// is an error: the generator states no access the snapshot does not carry.
func invokeAccessTables(snap snapshot) ([]byte, error) {
	type row struct {
		id   uint32
		name string
		priv uint8
	}
	type clusterRows struct {
		c      snapshotCluster
		scoped []row
		priv   []row
	}
	var all []clusterRows
	for _, c := range snap.Clusters {
		cmds := slices.Clone(c.Commands)
		sort.Slice(cmds, func(i, j int) bool { return cmds[i].ID < cmds[j].ID })
		cr := clusterRows{c: c}
		for _, m := range cmds {
			req, err := isRequest(c, m)
			if err != nil {
				return nil, err
			}
			if !req {
				continue
			}
			if m.Effective == nil {
				return nil, errNoEffective(c, m)
			}
			acc := m.Effective.Access
			switch acc.Fabric {
			case "":
			case "F":
				cr.scoped = append(cr.scoped, row{id: m.ID, name: m.Name})
			default:
				return nil, fmt.Errorf("%s.%s: command fabric quality %q, want \"F\" or none", c.Name, m.Name, acc.Fabric)
			}
			switch acc.WritePriv {
			case "O":
			case "M":
				cr.priv = append(cr.priv, row{id: m.ID, name: m.Name, priv: 4})
			case "A":
				cr.priv = append(cr.priv, row{id: m.ID, name: m.Name, priv: 5})
			default:
				return nil, fmt.Errorf("%s.%s: command writePriv %q, want O, M or A", c.Name, m.Name, acc.WritePriv)
			}
		}
		all = append(all, cr)
	}
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	buf.WriteString("// fabricScopedInvokePaths lists every request command whose effective\n")
	buf.WriteString("// access in parity/schema.json is fabric-scoped (\"F\"): invoked on a\n")
	buf.WriteString("// session with no accessing fabric it answers UNSUPPORTED_ACCESS.\n")
	buf.WriteString("var fabricScopedInvokePaths = map[datatype.ClusterID]map[datatype.CommandID]struct{}{\n")
	for _, cr := range all {
		if len(cr.scoped) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", cr.c.ID, cr.c.Name)
		for _, r := range cr.scoped {
			fmt.Fprintf(&buf, "\t\t0x%02X: {}, // %s\n", r.id, r.name)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	buf.WriteString("// elevatedInvokePrivileges lists every request command whose effective\n")
	buf.WriteString("// invoke privilege (writePriv) in parity/schema.json is above the Operate\n")
	buf.WriteString("// default: 4 Manage (\"M\") or 5 Administer (\"A\").\n")
	buf.WriteString("var elevatedInvokePrivileges = map[datatype.ClusterID]map[datatype.CommandID]datatype.Privilege{\n")
	for _, cr := range all {
		if len(cr.priv) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", cr.c.ID, cr.c.Name)
		for _, r := range cr.priv {
			pc, err := privilegeConst(r.priv)
			if err != nil {
				return nil, fmt.Errorf("%s (0x%04X) command %s (0x%02X): %w", cr.c.Name, cr.c.ID, r.name, r.id, err)
			}
			fmt.Fprintf(&buf, "\t\t0x%02X: %s, // %s\n", r.id, pc, r.name)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n")
	out, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, err
	}
	return out, nil
}

// requirementsTables emits the device-type layer of the snapshot: every
// device type's requirement tree (deviceTypeDefinitions), the Base device
// type (baseDeviceTypeDefinitions), and the cluster facts device type
// validation reads (clusterFeatures, clusterClassifications,
// unbindableClusters).
func requirementsTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)

	buf.WriteString("// deviceTypeDefinitions holds every device type of the snapshot as\n")
	buf.WriteString("// matter.js's device type validation reads it: its requirement tree in\n")
	buf.WriteString("// declaration order, the conditions it declares, its composition and the\n")
	buf.WriteString("// device type it derives from. Generated from the device types'\n")
	buf.WriteString("// \"effective\" layer in parity/schema.json.\n")
	buf.WriteString("var deviceTypeDefinitions = map[datatype.DeviceTypeID]*DeviceTypeDefinition{\n")
	for _, dt := range snap.DeviceTypes {
		if dt.Effective == nil {
			return nil, fmt.Errorf("device type %s has no effective layer; re-extract the snapshot", dt.Name)
		}
		lit, err := deviceTypeLiteral(dt, true)
		if err != nil {
			return nil, fmt.Errorf("device type %s: %w", dt.Name, err)
		}
		fmt.Fprintf(&buf, "\t0x%04X: %s,\n", dt.ID, lit)
	}
	buf.WriteString("}\n\n")

	buf.WriteString("// baseDeviceTypeDefinitions holds the device types classified \"base\" (the\n")
	buf.WriteString("// Base device type), whose requirements hold for an endpoint whatever\n")
	buf.WriteString("// device type it has. Generated from baseDeviceTypes in parity/schema.json.\n")
	buf.WriteString("var baseDeviceTypeDefinitions = []*DeviceTypeDefinition{\n")
	for _, dt := range snap.BaseDeviceTypes {
		if dt.Effective == nil {
			return nil, fmt.Errorf("base device type %s has no effective layer", dt.Name)
		}
		lit, err := deviceTypeLiteral(dt, false)
		if err != nil {
			return nil, fmt.Errorf("base device type %s: %w", dt.Name, err)
		}
		fmt.Fprintf(&buf, "\t%s,\n", lit)
	}
	buf.WriteString("}\n\n")

	buf.WriteString("// clusterFeatures lists every cluster's features in bit order. Generated\n")
	buf.WriteString("// from the clusters' features in parity/schema.json.\n")
	buf.WriteString("var clusterFeatures = map[datatype.ClusterID][]ClusterFeature{\n")
	for _, c := range snap.Clusters {
		var feats []string
		for _, f := range c.Features {
			// A feature the 32-bit FeatureMap cannot carry is refused, not
			// left out: a missing row would read as a feature the cluster
			// does not define.
			if f.Bit == nil {
				return nil, fmt.Errorf("%s.%s: feature without a bit", c.Name, f.Name)
			}
			if *f.Bit < 0 || *f.Bit > 31 {
				return nil, fmt.Errorf("%s.%s: feature bit %d outside the 32-bit FeatureMap", c.Name, f.Name, *f.Bit)
			}
			title := ""
			if f.Effective != nil {
				title = f.Effective.Title
			}
			feats = append(feats, fmt.Sprintf("{Name: %q, Bit: %d, Title: %q}", f.Name, *f.Bit, title))
		}
		if len(feats) == 0 {
			continue
		}
		fmt.Fprintf(&buf, "\t0x%04X: {%s}, // %s\n", c.ID, strings.Join(feats, ", "), c.Name)
	}
	buf.WriteString("}\n\n")

	buf.WriteString("// clusterClassifications maps every cluster to its effective classification\n")
	buf.WriteString("// (matter.js ClusterModel.effectiveClassification). Generated from\n")
	buf.WriteString("// parity/schema.json.\n")
	buf.WriteString("var clusterClassifications = map[datatype.ClusterID]ClusterClass{\n")
	for _, c := range snap.Clusters {
		if c.Classification == "" {
			continue
		}
		class, ok := clusterClassConst[c.Classification]
		if !ok {
			return nil, fmt.Errorf("cluster %s: classification %q is none this generator knows", c.Name, c.Classification)
		}
		fmt.Fprintf(&buf, "\t0x%04X: %s, // %s\n", c.ID, class, c.Name)
	}
	buf.WriteString("}\n\n")

	buf.WriteString("// unbindableClusters lists the clusters a Binding entry never directs\n")
	buf.WriteString("// (matter.js ClusterModel.effectiveBindable false). Generated from\n")
	buf.WriteString("// parity/schema.json.\n")
	buf.WriteString("var unbindableClusters = map[datatype.ClusterID]struct{}{\n")
	for _, c := range snap.Clusters {
		if c.Bindable != nil && !*c.Bindable {
			fmt.Fprintf(&buf, "\t0x%04X: {}, // %s\n", c.ID, c.Name)
		}
	}
	buf.WriteString("}\n")

	return buf.Bytes(), nil
}

// deviceTypeLiteral renders one device type as a *DeviceTypeDefinition
// literal.
func deviceTypeLiteral(dt snapshotDeviceType, withID bool) (string, error) {
	e := dt.Effective
	var b strings.Builder
	b.WriteString("{")
	if withID {
		fmt.Fprintf(&b, "ID: 0x%04X, ", dt.ID)
	}
	class, ok := deviceClassConst[dt.Classification]
	if !ok {
		return "", fmt.Errorf("classification %q is none this generator knows", dt.Classification)
	}
	fmt.Fprintf(&b, "Name: %q, Classification: %s, Revision: %d, Composition: %q", dt.Name, class, dt.Revision, e.Composition)
	if e.Base != "" {
		fmt.Fprintf(&b, ", Base: %q", e.Base)
	}
	if len(e.Conditions) > 0 {
		names := make([]string, 0, len(e.Conditions))
		for _, c := range e.Conditions {
			names = append(names, conditionConst(c))
		}
		fmt.Fprintf(&b, ",\n\t\tConditions: []Condition{%s}", strings.Join(names, ", "))
	}
	if len(e.Requirements) > 0 {
		reqs, err := requirementsLiteral(e.Requirements, 2)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, ",\n\t\tRequirements: %s", reqs)
	}
	b.WriteString("}")
	return b.String(), nil
}

// requirementsLiteral renders a requirement list as a
// []DeviceTypeRequirement literal, one requirement per line.
func requirementsLiteral(reqs []snapshotDTRequirement, depth int) (string, error) {
	indent := strings.Repeat("\t", depth)
	var b strings.Builder
	b.WriteString("[]DeviceTypeRequirement{\n")
	for _, r := range reqs {
		lit, err := requirementLiteral(r, depth+1)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s\t%s,\n", indent, lit)
	}
	b.WriteString(indent + "}")
	return b.String(), nil
}

var requirementElementConst = map[string]string{
	"serverCluster": "RequirementServerCluster", "clientCluster": "RequirementClientCluster",
	"feature": "RequirementFeature", "attribute": "RequirementAttribute", "command": "RequirementCommand",
	"event": "RequirementEvent", "commandField": "RequirementCommandField",
	"deviceType": "RequirementDeviceType", "condition": "RequirementCondition",
}

var locationConst = map[string]string{"Root": "LocationRoot", "Self": "LocationSelf", "Descendant": "LocationDescendant"}

// deviceClassConst, clusterClassConst and conformanceOpConst name the
// schema constant of every value the snapshot may carry, read from the
// constants themselves in this module's schema/devicetype_requirements.go
// and schema/conformance.go ([loadSchemaConsts]): a value missing there fails the generation, so a
// new value of the snapshot is a decision, not a string that slips through, and no second table
// restates the constants.
var deviceClassConst, clusterClassConst, conformanceOpConst map[string]string

// The hand-written schema files that declare them.
const (
	classConstsFile       = "schema/devicetype_requirements.go"
	conformanceConstsFile = "schema/conformance.go"
)

// loadSchemaConsts reads the three tables from the module at modRoot.
func loadSchemaConsts(modRoot string) error {
	path := filepath.Join(modRoot, classConstsFile)
	var err error
	if deviceClassConst, err = schemaconst.Of(path, "DeviceClass"); err != nil {
		return err
	}
	if clusterClassConst, err = schemaconst.Of(path, "ClusterClass"); err != nil {
		return err
	}
	if conformanceOpConst, err = schemaconst.Of(filepath.Join(modRoot, conformanceConstsFile), "ConformanceOp"); err != nil {
		return err
	}
	schemaDeclared, err = schemaconst.Declared(filepath.Join(modRoot, schemaDir), func(file string) bool {
		return file == filepath.Base(requirementFile)
	})
	return err
}

// schemaDeclared are the top-level identifiers of package schema outside
// the file the condition constants go to: a condition constant must not
// take one of them.
var schemaDeclared map[string]bool

// conditionConst is the schema constant of a declared condition.
func conditionConst(name string) string { return "Condition" + name }

// conditionConsts is the constant block of the conditions the versions'
// device types and Base device types declare, each once, in name order, with
// the versions of one that is not in all of them. A name that is no Go
// identifier fails the generation, as does one whose constant would take an
// identifier package schema already declares ("Location" would be
// ConditionLocation, a type there).
func conditionConsts(versions []version) (string, error) {
	lines := make([]string, 0, len(versions))
	has := map[string][]string{}
	for _, v := range versions {
		lines = append(lines, v.in.Line)
		for _, dt := range append(slices.Clone(v.snap.DeviceTypes), v.snap.BaseDeviceTypes...) {
			if dt.Effective == nil {
				continue
			}
			for _, c := range dt.Effective.Conditions {
				if !token.IsIdentifier(c) {
					return "", fmt.Errorf("device type %s: condition %q is no Go identifier", dt.Name, c)
				}
				if schemaDeclared[conditionConst(c)] {
					return "", fmt.Errorf("device type %s: condition %q: package schema already declares %s", dt.Name, c, conditionConst(c))
				}
				if !slices.Contains(has[c], v.in.Line) {
					has[c] = append(has[c], v.in.Line)
				}
			}
		}
	}
	names := make([]string, 0, len(has))
	for c := range has {
		names = append(names, c)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("// The conditions the snapshot's device types declare, one constant per\n")
	b.WriteString("// name, in name order. Generated from each device type's effective\n")
	b.WriteString("// conditions in parity/schema.json.\n")
	b.WriteString("const (\n")
	for _, c := range names {
		fmt.Fprintf(&b, "\t%s Condition = %q", conditionConst(c), c)
		if note := versioninput.Note(lines, has[c]); note != "" {
			b.WriteString(" // " + note)
		}
		b.WriteString("\n")
	}
	b.WriteString(")\n\n")
	return b.String(), nil
}

// requirementLiteral renders one requirement (and its nested ones).
func requirementLiteral(r snapshotDTRequirement, depth int) (string, error) {
	element, ok := requirementElementConst[r.Element]
	if !ok {
		return "", fmt.Errorf("requirement %s: unknown element %q", r.Name, r.Element)
	}
	parts := []string{"Element: " + element, fmt.Sprintf("Name: %q", r.Name)}
	if r.ID != nil {
		parts = append(parts, fmt.Sprintf("ID: 0x%04X, HasID: true", *r.ID))
	}
	if r.Type != "" {
		parts = append(parts, fmt.Sprintf("Type: %q", r.Type))
	}
	if r.Instance != 0 {
		parts = append(parts, fmt.Sprintf("Instance: %d", r.Instance))
	}
	if r.Location != "" {
		loc, ok := locationConst[r.Location]
		if !ok {
			return "", fmt.Errorf("requirement %s: unknown location %q", r.Name, r.Location)
		}
		parts = append(parts, "Location: "+loc)
	}
	if r.Conformance != nil {
		body, err := schemaConformance(r.Conformance.AST)
		if err != nil {
			return "", fmt.Errorf("requirement %s: %w", r.Name, err)
		}
		parts = append(parts, fmt.Sprintf("Conformance: Conformance{Text: %q, %s}", r.Conformance.Text, body))
	}
	if r.Constraint != nil {
		parts = append(parts, fmt.Sprintf("Constraint: %q", r.Constraint.Text))
		if count := countRange(r.Constraint.Value, r.Constraint.Min, r.Constraint.Max); count != "" {
			parts = append(parts, "Count: "+count)
		}
	}
	if r.Quality["singleton"] {
		parts = append(parts, "Singleton: true")
	}
	if ref := r.Referent; ref != nil {
		rp := []string{"Resolved: true"}
		switch {
		case ref.ID != nil:
			rp = append(rp, fmt.Sprintf("ID: 0x%04X", *ref.ID))
		case ref.Bit != nil:
			rp = append(rp, fmt.Sprintf("ID: %d", *ref.Bit))
		}
		rp = append(rp, fmt.Sprintf("Name: %q", ref.Name))
		if ref.Command != "" {
			rp = append(rp, fmt.Sprintf("Command: %q", ref.Command))
		}
		if ref.Declarer != "" {
			rp = append(rp, fmt.Sprintf("Declarer: %q", ref.Declarer))
		}
		if ref.Provisional {
			rp = append(rp, "Provisional: true")
		}
		parts = append(parts, "Referent: Referent{"+strings.Join(rp, ", ")+"}")
	}
	if len(r.Requirements) > 0 {
		nested, err := requirementsLiteral(r.Requirements, depth)
		if err != nil {
			return "", err
		}
		parts = append(parts, "\n"+strings.Repeat("\t", depth)+"Requirements: "+nested)
	}
	return "{" + strings.Join(parts, ", ") + "}", nil
}

// countRange renders matter.js's RequirementModel.componentCountRange for a
// constraint: an exact number is both bounds, a numeric min / max bounds
// one side; anything else (desc, a reference) bounds nothing.
func countRange(value, minRaw, maxRaw json.RawMessage) string {
	num := func(raw json.RawMessage) (int, bool) {
		if len(raw) == 0 {
			return 0, false
		}
		var n float64
		if err := json.Unmarshal(raw, &n); err != nil || n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	}
	if v, ok := num(value); ok {
		return fmt.Sprintf("CountRange{Set: true, Min: %d, HasMin: true, Max: %d, HasMax: true}", v, v)
	}
	lo, hasLo := num(minRaw)
	hi, hasHi := num(maxRaw)
	if !hasLo && !hasHi {
		return ""
	}
	parts := []string{"Set: true"}
	if hasLo {
		parts = append(parts, fmt.Sprintf("Min: %d, HasMin: true", lo))
	}
	if hasHi {
		parts = append(parts, fmt.Sprintf("Max: %d, HasMax: true", hi))
	}
	return "CountRange{" + strings.Join(parts, ", ") + "}"
}

// schemaConformance renders the fields of one conformance AST node as a
// schema.Conformance literal body (without the braces). The node types are
// matter.js's Conformance.Ast types, each stated as its ConformanceOp constant.
func schemaConformance(raw json.RawMessage) (string, error) {
	var node struct {
		Type  string          `json:"type"`
		Param json.RawMessage `json:"param"`
	}
	if err := json.Unmarshal(raw, &node); err != nil {
		return "", err
	}
	op, ok := conformanceOpConst[node.Type]
	if !ok {
		return "", fmt.Errorf("unknown conformance node %q", node.Type)
	}
	parts := []string{"Op: " + op}
	child := func(r json.RawMessage) (string, error) {
		body, err := schemaConformance(r)
		if err != nil {
			return "", err
		}
		return "{" + body + "}", nil
	}
	switch node.Type {
	case "M", "O", "P", "D", "X", "Z", "empty", "desc":
	case "name":
		var name string
		if err := json.Unmarshal(node.Param, &name); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("Name: %q", name))
	case "value":
		parts = append(parts, fmt.Sprintf("Value: %q", string(node.Param)))
	case "revision":
		var rev int
		if err := json.Unmarshal(node.Param, &rev); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("Rev: %d", rev))
	case "choice":
		var ch struct {
			Name   string          `json:"name"`
			Num    int             `json:"num"`
			OrMore bool            `json:"orMore"`
			OrLess bool            `json:"orLess"`
			Expr   json.RawMessage `json:"expr"`
		}
		if err := json.Unmarshal(node.Param, &ch); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("Choice: &ConformanceChoice{Name: %q, Num: %d, OrMore: %t, OrLess: %t}", ch.Name, ch.Num, ch.OrMore, ch.OrLess))
		e, err := child(ch.Expr)
		if err != nil {
			return "", err
		}
		parts = append(parts, "Args: []Conformance{"+e+"}")
	case "otherwise":
		var terms []json.RawMessage
		if err := json.Unmarshal(node.Param, &terms); err != nil {
			return "", err
		}
		args := make([]string, 0, len(terms))
		for _, t := range terms {
			e, err := child(t)
			if err != nil {
				return "", err
			}
			args = append(args, e)
		}
		parts = append(parts, "Args: []Conformance{"+strings.Join(args, ", ")+"}")
	case "optionalIf", "!":
		e, err := child(node.Param)
		if err != nil {
			return "", err
		}
		parts = append(parts, "Args: []Conformance{"+e+"}")
	case "==", "!=", "|", "^", "&", ".", ">", "<", ">=", "<=":
		var bin struct {
			LHS json.RawMessage `json:"lhs"`
			RHS json.RawMessage `json:"rhs"`
		}
		if err := json.Unmarshal(node.Param, &bin); err != nil {
			return "", err
		}
		l, err := child(bin.LHS)
		if err != nil {
			return "", err
		}
		r, err := child(bin.RHS)
		if err != nil {
			return "", err
		}
		parts = append(parts, "Args: []Conformance{"+l+", "+r+"}")
	default:
		return "", fmt.Errorf("unknown conformance node %q", node.Type)
	}
	return strings.Join(parts, ", "), nil
}

// isRequest reports whether m is a request command by its effective
// direction (commandDirection). A command with no direction in either
// layer is an error, not skipped: matter.js reads it as a request
// (CommandModel.ts:23-25 at 2fc8945be, isRequest is "not a response"), so
// a writer that skipped it would leave a timed, Large Message or elevated
// request out of its table.
func isRequest(c snapshotCluster, m snapshotCommand) (bool, error) {
	switch dir := commandDirection(m); dir {
	case "request":
		return true, nil
	case "response":
		return false, nil
	default:
		return false, fmt.Errorf("%s.%s: command direction %q in both layers: want request or response", c.Name, m.Name, dir)
	}
}

// errNoEffective refuses a request command without an effective block:
// the timed, Large Message and invoke tables would leave it out (fail
// open), so the generation stops instead.
func errNoEffective(c snapshotCluster, m snapshotCommand) error {
	return fmt.Errorf("%s.%s: request command without an effective block: no access to generate from", c.Name, m.Name)
}

// commandDirection is a command's effective direction, its own when the
// effective layer states none. Every table that selects request commands
// reads it: a derived cluster's override of a base command states no
// direction of its own (RvcOperationalState's Pause), so the raw direction
// would leave the override out.
func commandDirection(m snapshotCommand) string {
	if m.Effective != nil && m.Effective.Direction != "" {
		return m.Effective.Direction
	}
	return m.Direction
}

// namesTables writes the attribute, command and event names of every
// cluster of the snapshot (schema.VersionProfile.AttributeName, CommandName,
// ResponseCommandName, EventName), whether or not cluster/spec holds a
// generated definition of the cluster.
func namesTables(snap snapshot) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	type idName struct {
		id   uint32
		name string
	}
	table := func(doc, name, elemType string, elems func(c snapshotCluster) []idName) {
		buf.WriteString(doc)
		fmt.Fprintf(&buf, "var %s = map[datatype.ClusterID]map[datatype.%s]string{\n", name, elemType)
		for _, c := range snap.Clusters {
			list := elems(c)
			if len(list) == 0 {
				continue
			}
			sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
			fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
			for _, e := range list {
				fmt.Fprintf(&buf, "\t\t0x%04X: %q,\n", e.id, e.name)
			}
			buf.WriteString("\t},\n")
		}
		buf.WriteString("}\n\n")
	}
	table("// attributeNames maps every cluster's attribute ids to their matter.js\n// names. Generated from parity/schema.json.\n", "attributeNames", "AttributeID",
		func(c snapshotCluster) []idName {
			out := make([]idName, 0, len(c.Attributes))
			for _, a := range c.Attributes {
				out = append(out, idName{a.ID, a.Name})
			}
			return out
		})
	commands := func(direction string) func(c snapshotCluster) []idName {
		return func(c snapshotCluster) []idName {
			var out []idName
			for _, m := range c.Commands {
				if commandDirection(m) == direction {
					out = append(out, idName{m.ID, m.Name})
				}
			}
			return out
		}
	}
	table("// commandNames maps every cluster's request command ids to their\n// matter.js names. Generated from parity/schema.json.\n", "commandNames", "CommandID", commands("request"))
	table("// responseCommandNames maps every cluster's response command ids to\n// their matter.js names. Generated from parity/schema.json.\n", "responseCommandNames", "CommandID", commands("response"))
	table("// eventNames maps every cluster's event ids to their matter.js names.\n// Generated from parity/schema.json.\n", "eventNames", "EventID",
		func(c snapshotCluster) []idName {
			out := make([]idName, 0, len(c.Events))
			for _, e := range c.Events {
				out = append(out, idName{e.ID, e.Name})
			}
			return out
		})
	return buf.Bytes(), nil
}

// orderTables writes each cluster's attribute order (attributeOrder in
// parity/schema.json) as a rank per attribute id, the ids in that order,
// and the order of a cluster the snapshot does not define
// (globalAttributeOrder). A cluster without an order, or an order that
// names an id twice, ends the run: the generated table must hold the
// order the snapshot states, never one made up for it.
func orderTables(snap snapshot) ([]byte, error) {
	if len(snap.GlobalAttributeOrder) == 0 {
		return nil, fmt.Errorf("snapshot has no globalAttributeOrder")
	}
	var buf bytes.Buffer
	buf.WriteString(fileHeaderTpl)
	ranks := func(indent string, ids []uint32) error {
		seen := make(map[uint32]struct{}, len(ids))
		for i, id := range ids {
			if _, dup := seen[id]; dup {
				return fmt.Errorf("attribute 0x%04X twice in an order", id)
			}
			seen[id] = struct{}{}
			fmt.Fprintf(&buf, "%s0x%04X: %d,\n", indent, id, i)
		}
		return nil
	}
	buf.WriteString("// attributeOrder ranks every cluster's attribute ids in the order\n")
	buf.WriteString("// matter.js serves them in a wildcard read: rank 0 first. Generated from\n")
	buf.WriteString("// each cluster's attributeOrder in parity/schema.json.\n")
	buf.WriteString("var attributeOrder = map[datatype.ClusterID]map[datatype.AttributeID]int{\n")
	for _, c := range snap.Clusters {
		if len(c.AttributeOrder) == 0 {
			return nil, fmt.Errorf("cluster %s (0x%04X) has no attributeOrder", c.Name, c.ID)
		}
		fmt.Fprintf(&buf, "\t0x%04X: { // %s\n", c.ID, c.Name)
		if err := ranks("\t\t", c.AttributeOrder); err != nil {
			return nil, fmt.Errorf("cluster %s: %w", c.Name, err)
		}
		buf.WriteString("\t},\n")
	}
	buf.WriteString("}\n\n")
	buf.WriteString("// globalAttributeOrder ranks the global attributes in the order matter.js\n")
	buf.WriteString("// gives a cluster model that defines no attribute of its own. Generated\n")
	buf.WriteString("// from globalAttributeOrder in parity/schema.json.\n")
	buf.WriteString("var globalAttributeOrder = map[datatype.AttributeID]int{\n")
	if err := ranks("\t", snap.GlobalAttributeOrder); err != nil {
		return nil, err
	}
	buf.WriteString("}\n")
	return buf.Bytes(), nil
}
