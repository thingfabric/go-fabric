// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to support/codegen/src/endpoints/ClusterRequirements.ts (matter.js) — pin lifts are followed function by function.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/schemaconst"
)

// descriptorClusterID is the Descriptor cluster (matter.js
// requirement-coverage.ts:46 DESCRIPTOR_CLUSTER_ID).
const descriptorClusterID = 0x1D

// assemblerMounted are the clusters the endpoint assembler mounts itself
// (endpoint/materialize.go; device/device.go assemblerMounted), so the
// generated types give them no accessor.
var assemblerMounted = map[string]bool{
	"Descriptor": true, "BridgedDeviceBasicInformation": true, "Identify": true,
	"Groups": true, "ScenesManagement": true,
}

// deviceMethods are the methods a generated type promotes from
// device.Device; an accessor may not shadow one.
var deviceMethods = map[string]bool{
	"Type": true, "Server": true, "Servers": true, "AddPart": true, "Parts": true,
	"Spec": true, "OnChanged": true, "OnChangedAsync": true, "MatterDeviceType": true, "MatterClusterServers": true,
	"EndpointNumber": true, "SetReachable": true, "Reachable": true, "Rename": true,
}

// systemEndpointTypes are matter.js's simple device types that are
// generated as endpoints (EndpointFile.ts:17 SYSTEM_ENDPOINT_TYPES).
var systemEndpointTypes = map[string]bool{"BridgedNode": true, "Aggregator": true}

// errRequirementLost is a requirement the specification states that would
// reach no generated artifact — matter.js's reportRequirementLost, which
// fails its build (requirement-coverage.ts:13-24).
var errRequirementLost = errors.New("requirement lost")

// generator derives the device types from one version's snapshot; [versions]
// writes the files. defs holds the clusters whose generated definitions are
// committed under cluster/spec (by package name).
type generator struct {
	// line is the Matter version, source where its snapshot is from.
	line, source string
	snap         *snapshot
	defs         map[string]bool
}

// output is one generated file.
type output struct {
	File   string
	Source []byte
}

// clusterReq is one generated cluster requirement.
type clusterReq struct {
	req          *requirement
	def          *cluster
	mandatory    bool
	baseMandated bool
	features     []*feature
	elements     []elementReq
}

// elementReq is one attribute, command or event alteration.
type elementReq struct {
	kind, name string
	id         uint32
	presence   string
	hasDefault bool
	def        float64
	hasMin     bool
	min        float64
	hasMax     bool
	max        float64
}

// typeModel is everything one device file states.
type typeModel struct {
	dt      *deviceType
	servers []*clusterReq
	clients []*clusterReq
	// components are a composite's mandatory component device types, in
	// the requirements' order (compositeComponents); nil for every other
	// device type.
	components []string
}

// compositeComponents returns the mandatory component device types of a
// composite: a device type whose requirements are device types only — no
// cluster requirement but the Descriptor (VideoDoorbell, FloodlightCamera;
// matter.js generates their files with no behaviours of their own,
// packages/node/src/devices/video-doorbell.ts:28-33,
// packages/node/src/devices/floodlight-camera.ts:31-36 at 2fc8945be).
// matter.js places a component on an endpoint below the composite (DeviceTypeConformance.ts:602-619: only a
// utility device type counts on the composing endpoint itself), and its
// StandardDeviceTypeCorpusTest pins the missing components as "component
// endpoints are the developer's to add"
// (packages/node/test/endpoint/validation/StandardDeviceTypeCorpusTest.ts:307,
// :328-359). Every component must be a committed device type, so the generated
// constructor can take it. nil for any other device type.
func compositeComponents(dt *deviceType, committedTypes map[string]bool) ([]string, error) {
	var out []string
	for _, r := range dt.Effective.Requirements {
		switch r.Element {
		case "serverCluster", "clientCluster":
			if r.ID == nil || *r.ID != descriptorClusterID {
				return nil, nil
			}
		case "deviceType":
			if isMandatory(r.Conformance) {
				out = append(out, r.Name)
			}
		default:
		}
	}
	for _, c := range out {
		if !committedTypes[c] {
			return nil, fmt.Errorf("%s: component device type %s is not committed", dt.Name, c)
		}
	}
	return out, nil
}

// model derives a device type's requirements as matter.js's EndpointFile
// does (support/codegen/src/endpoints/EndpointFile.ts:76-113).
func (g *generator) model(name string) (*typeModel, error) {
	dt := g.snap.deviceType(name)
	if dt == nil {
		return nil, fmt.Errorf("no device type %s in the snapshot", name)
	}
	if dt.ID == nil {
		return nil, fmt.Errorf("%s has no id: the Base device type emits requirements only (EndpointFile.ts:104-109)", name)
	}
	// assertAllKindsHandled (requirement-coverage.ts:68-78): cluster
	// requirements are generated, device-type and condition requirements
	// are model-only (requirement-coverage.ts:41-44) and stay in the
	// schema, where ADR 0016's validation reads them.
	for _, r := range dt.Effective.Requirements {
		switch r.Element {
		case "serverCluster", "clientCluster", "deviceType", "condition":
		default:
			return nil, fmt.Errorf("%s: no generator for its %s requirement %s", name, r.Element, r.Name)
		}
	}
	m := &typeModel{dt: dt}
	var err error
	if m.servers, err = g.side(dt, "server"); err != nil {
		return nil, err
	}
	if m.clients, err = g.side(dt, "client"); err != nil {
		return nil, err
	}
	committedTypes := make(map[string]bool, len(committed))
	for _, c := range committed {
		committedTypes[c] = true
	}
	if m.components, err = compositeComponents(dt, committedTypes); err != nil {
		return nil, err
	}
	return m, nil
}

// side mirrors matter.js's RequirementGenerator constructor
// (RequirementGenerator.ts:133-205) for one side: the device type's
// cluster requirements of that side, plus — for servers — the Base
// servers the type would otherwise lack; unknown clusters fail,
// disallowed and obsolete ones and an unspecialised Descriptor are
// skipped; mandatory ones first.
func (g *generator) side(dt *deviceType, side string) ([]*clusterReq, error) {
	var reqs []*requirement
	for _, r := range dt.Effective.Requirements {
		if r.Element == side+"Cluster" {
			reqs = append(reqs, r)
		}
	}
	baseMandated := map[uint32]bool{}
	if side == "server" {
		missing, err := g.missingBaseServers(dt)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dt.Name, err)
		}
		for _, b := range missing {
			id := *b.ID
			baseMandated[id] = true
			if !slices.ContainsFunc(reqs, func(r *requirement) bool { return r.ID != nil && *r.ID == id }) {
				reqs = append(reqs, b)
			}
		}
	}
	var mandatory, optional []*clusterReq
	for _, r := range reqs {
		def := g.clusterOf(r)
		if def == nil {
			return nil, fmt.Errorf("%w: %s %s requirement for unknown cluster %s", errRequirementLost, dt.Name, side, r.Name)
		}
		if isDisallowed(r.Conformance) || isObsolete(r.Conformance) {
			continue // RequirementGenerator.ts:172-174
		}
		cr := &clusterReq{req: r, def: def}
		if err := g.ingest(dt, cr); err != nil {
			return nil, err
		}
		// The assembler puts a Descriptor on every endpoint. A generated one
		// is for device types with more to say about it
		// (RequirementGenerator.ts:178-183).
		isDescriptor := side == "server" && def.ID == descriptorClusterID
		if isDescriptor && !cr.specialized() {
			continue
		}
		// Mandatory by Base, though the snapshot's requirement has no
		// conformance (RequirementGenerator.ts:187-188).
		if isMandatory(r.Conformance) || isDescriptor || baseMandated[def.ID] {
			cr.mandatory = true
			cr.baseMandated = baseMandated[def.ID]
			mandatory = append(mandatory, cr)
		} else {
			optional = append(optional, cr)
		}
	}
	return append(mandatory, optional...), nil
}

// clusterOf resolves a cluster requirement (RequirementResolver.clusterOf).
func (g *generator) clusterOf(r *requirement) *cluster {
	switch {
	case r.Referent != nil && r.Referent.ID != nil:
		return g.snap.clusterByID(*r.Referent.ID)
	case r.ID != nil:
		return g.snap.clusterByID(*r.ID)
	default:
		return nil
	}
}

// missingBaseServers mirrors RequirementGenerator.ts missingBaseServersOf
// (:71-106): the Base server cluster requirements an endpoint of the type
// would miss, judged with the clusters the type mandates and no parent,
// parts or stated conditions, the Descriptor left out. The structural
// conditions are matter.js's ownStructuralConditionsOf
// (packages/model/src/logic/device-types/ConditionAssertions.ts:590-628).
func (g *generator) missingBaseServers(dt *deviceType) ([]*requirement, error) {
	conds := map[string]bool{}
	switch dt.Classification {
	case "node":
		conds["Node"] = true
	case "application":
		conds["App"] = true
	case "simple":
		conds["App"], conds["Simple"] = true, true
	case "dynamic":
		conds["App"], conds["Dynamic"] = true, true
	default:
	}
	for _, r := range dt.Effective.Requirements {
		if r.Element == "deviceType" {
			conds["Composed"] = true
		}
		if !isMandatory(r.Conformance) {
			continue
		}
		c := g.clusterOf(r)
		if c == nil || c.Classification != "application" {
			continue
		}
		switch r.Element {
		case "serverCluster":
			conds["Server"] = true
		case "clientCluster":
			if c.Bindable == nil || *c.Bindable {
				conds["Client"] = true
			}
		default:
		}
	}
	var out []*requirement
	for _, b := range g.snap.BaseDeviceTypes {
		for _, r := range b.Effective.Requirements {
			if r.Element != "serverCluster" || r.ID == nil || *r.ID == descriptorClusterID {
				continue
			}
			m, err := mandatedUnder(r.Conformance.root(), conds)
			if err != nil {
				return nil, fmt.Errorf("the Base device type %s, requirement %s: %w", b.Name, r.Name, err)
			}
			if m {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// specialized mirrors ClusterRequirements.isSpecialized
// (ClusterRequirements.ts:61-63).
func (cr *clusterReq) specialized() bool { return len(cr.features) > 0 || len(cr.elements) > 0 }

// ingest mirrors ClusterRequirements's constructor
// (ClusterRequirements.ts:65-100).
func (g *generator) ingest(dt *deviceType, cr *clusterReq) error {
	for _, n := range cr.req.Requirements {
		switch n.Element {
		case "feature":
			if err := g.ingestFeature(dt, cr, n); err != nil {
				return err
			}
		case "attribute", "command", "event":
			// This one is the device type's id and revision, which the
			// generated type has anyway (requirement-coverage.ts:48-60
			// isModelCarried).
			if cr.def.ID == descriptorClusterID && n.Element == "attribute" && n.Name == "DeviceTypeList" {
				continue
			}
			if err := g.ingestElement(dt, cr, n); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: %s %s requirement %s nested in cluster %s", errRequirementLost, dt.Name, n.Element, n.Name, cr.def.Name)
		}
	}
	return nil
}

// ingestFeature mirrors ClusterRequirements.ingestFeature
// (ClusterRequirements.ts:102-128): a mandated feature is added; a
// permitted or unstated one is ignored, and so is every other
// disposition, which matter.js only logs.
func (g *generator) ingestFeature(dt *deviceType, cr *clusterReq, n *requirement) error {
	f := cr.def.feature(n.Name)
	if f == nil {
		return fmt.Errorf("%w: %s unknown feature %s for server cluster %s", errRequirementLost, dt.Name, n.Name, cr.def.Name)
	}
	if dispositionOf(n.Conformance, isMandatory(f.Effective.Conformance), int(dt.Revision)) == dispMandate {
		cr.features = append(cr.features, f)
	}
	return nil
}

// ingestElement mirrors ClusterRequirements.ingestElement
// (ClusterRequirements.ts:137-208): Mandate → optional:false, Relax →
// optional:true, the stated default copied, a numeric constraint value →
// min = max = value and default ??= value, else min / max — numeric only
// (requirementBound).
func (g *generator) ingestElement(dt *deviceType, cr *clusterReq, n *requirement) error {
	e := cr.def.element(n.Element, n.Name)
	if e == nil {
		return fmt.Errorf("%w: %s unknown %s %s for server cluster %s", errRequirementLost, dt.Name, n.Element, n.Name, cr.def.Name)
	}
	er := elementReq{kind: n.Element, name: n.Name, id: e.ID}
	switch dispositionOf(n.Conformance, isMandatory(e.Effective.Conformance), int(dt.Revision)) {
	case dispMandate:
		er.presence = "PresenceMandatory"
	case dispRelax:
		er.presence = "PresenceOptional"
	default:
		// Required or not as the cluster has it.
	}
	if len(n.Default) > 0 {
		v, ok := numeric(n.Default)
		if !ok {
			return fmt.Errorf("%s %s.%s: the default %s is not numeric, which the device layer cannot carry", dt.Name, cr.def.Name, n.Name, n.Default)
		}
		er.hasDefault, er.def = true, v
	}
	if c := n.Constraint; c != nil {
		// Mirrors matter.js ClusterRequirements.ingestElement
		// (support/codegen/src/endpoints/ClusterRequirements.ts:169-187 at
		// 2fc8945be): only a numeric value is taken, and min / max are tried
		// when the value gives none — MeterReferencePoint's TariffUnit "kWh |
		// kVAh" is such a non-numeric value at the pin. Other forms are refused
		// here (requirementBound) where matter.js reads them: a boolean
		// numericValue takes as 1 / 0 (FieldValue.ts:219-221), and a string,
		// null or a unit without a scaled type it reads as nothing and then
		// tries min / max; none occurs at the pin.
		where := fmt.Sprintf("%s %s.%s: constraint %q", dt.Name, cr.def.Name, n.Name, c.Text)
		v, ok, err := requirementBound(c.Value)
		if err != nil {
			return fmt.Errorf("%s: value %w", where, err)
		}
		if ok {
			er.hasMin, er.min, er.hasMax, er.max = true, v, true, v
			if !er.hasDefault {
				er.hasDefault, er.def = true, v
			}
		} else {
			if er.min, er.hasMin, err = requirementBound(c.Min); err != nil {
				return fmt.Errorf("%s: min %w", where, err)
			}
			if er.max, er.hasMax, err = requirementBound(c.Max); err != nil {
				return fmt.Errorf("%s: max %w", where, err)
			}
		}
	}
	if er.presence == "" && !er.hasDefault && !er.hasMin && !er.hasMax {
		return nil
	}
	cr.elements = append(cr.elements, er)
	return nil
}

// requirementBound reads one value of a requirement's constraint: a number
// is taken (ok), an absent value and a reference state none, and any
// other form — a unit, an expression, a string — fails rather than
// stating nothing: the generator does not render it.
func requirementBound(raw json.RawMessage) (v float64, ok bool, err error) {
	if len(raw) == 0 {
		return 0, false, nil
	}
	if v, ok := numeric(raw); ok {
		return v, true, nil
	}
	var fv struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &fv) == nil && fv.Type == "reference" {
		return 0, false, nil
	}
	return 0, false, fmt.Errorf("%s: a form the generator does not render", raw)
}

// numeric is matter.js FieldValue.numericValue for a JSON value: a number.
func numeric(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var v float64
	if json.Unmarshal(raw, &v) != nil {
		return 0, false
	}
	return v, true
}

// generate renders one device type's file.
func (v versions) generate(name string) (*output, error) {
	of, err := v.models(name)
	if err != nil {
		return nil, err
	}
	var w bytes.Buffer
	imports := map[string]string{"thingfabric.dev/go-fabric/datatype": ""}
	body, err := v.body(of, imports)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(body, []byte("schema.")) {
		imports["thingfabric.dev/go-fabric/schema"] = ""
	}
	w.WriteString(fileheader.FromMatterJS + "\n")
	w.WriteString(v.header(""))
	w.WriteString("package device\n\nimport (\n")
	paths := make([]string, 0, len(imports))
	for p := range imports {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if alias := imports[p]; alias != "" {
			fmt.Fprintf(&w, "\t%s %q\n", alias, p)
		} else {
			fmt.Fprintf(&w, "\t%q\n", p)
		}
	}
	w.WriteString(")\n\n")
	w.Write(body)
	out, err := format.Source(w.Bytes())
	if err != nil {
		return nil, fmt.Errorf("%s: format: %w\n%s", name, err, w.Bytes())
	}
	return &output{File: snakeName(name) + "_gen.go", Source: out}, nil
}

// matterjsPath is the matter.js file the device type is generated into
// (EndpointFile.ts:35-49).
func matterjsPath(dt *deviceType) string {
	if dt.Classification == "simple" && !systemEndpointTypes[dt.Name] {
		return "packages/node/src/devices/" + strings.ReplaceAll(snakeName(dt.Name), "_", "-") + ".ts"
	}
	spec := dt.Name
	if spec == "RootNode" {
		spec = "Root"
	}
	return "packages/node/src/endpoints/" + strings.ReplaceAll(snakeName(spec), "_", "-") + ".ts"
}

// noConstructor are the device types generated without a New<Type>: the
// root endpoint is the node's ([node.Node.Root]), not a device.
var noConstructor = map[string]bool{"RootNode": true}

// body is a type's file after its imports. What Go declares once — the id, the
// constructor, the accessors — is the union of the versions' statements; the
// requirements are a literal per version.
func (v versions) body(of []typeAt, imports map[string]string) ([]byte, error) {
	dt := of[0].m.dt
	n := exportName(dt.Name)
	var w bytes.Buffer
	note := v.note(of)
	if note != "" {
		note = ", of " + note
	}
	fmt.Fprintf(&w, "// %sID is the id of the %s device type%s.\n", n, dt.Name, note)
	fmt.Fprintf(&w, "const %sID datatype.DeviceTypeID = 0x%04X\n\n", n, *dt.ID)
	fmt.Fprintf(&w, "// %sType returns the %s device type as p's Matter version states it, nil\n", n, dt.Name)
	fmt.Fprintf(&w, "// for a version without it: matter.js's %s;\n", matterjsPath(dt))
	fmt.Fprintf(&w, "// its cluster requirements are listed in %s. It is a copy, as\n", referenceLink(dt.Name))
	w.WriteString("// [Lookup]'s: modifying it changes nothing else.\n")
	fmt.Fprintf(&w, "func %sType(p *schema.VersionProfile) *Type { return typeAt(p, %sID) }\n\n", n, n)
	literals, err := v.literals(of, imports)
	if err != nil {
		return nil, err
	}
	for _, l := range literals {
		if !l.shared {
			fmt.Fprintf(&w, "// %s is [%sType] in Matter %s: revision %d.\n", l.fn, n, l.lines, l.revision)
			fmt.Fprintf(&w, "func %s(p *schema.VersionProfile) Type {\n\treturn %s}\n\n", l.fn, l.source)
		}
	}
	return v.typed(&w, of, imports)
}

// literal is the Type literal of one version's model.
func (g *generator) literal(m *typeModel, imports map[string]string) (string, error) {
	dt := m.dt
	n := exportName(dt.Name)
	var w bytes.Buffer
	w.WriteString("Type{\n")
	fmt.Fprintf(&w, "\tID: %sID, Name: %q, Revision: %d,\n", n, dt.Name, dt.Revision)
	if err := writeTypeFacts(&w, dt); err != nil {
		return "", err
	}
	if len(m.components) > 0 {
		ids := make([]string, len(m.components))
		for i, c := range m.components {
			ids[i] = exportName(c) + "ID"
		}
		fmt.Fprintf(&w, "\tcomponents: []datatype.DeviceTypeID{%s},\n", strings.Join(ids, ", "))
	}
	for _, side := range []struct {
		field string
		reqs  []*clusterReq
	}{{"Servers", m.servers}, {"Clients", m.clients}} {
		if len(side.reqs) == 0 {
			continue
		}
		fmt.Fprintf(&w, "\t%s: []ClusterRequirement{\n", side.field)
		for _, cr := range side.reqs {
			g.writeRequirement(&w, cr, side.field == "Servers", imports)
		}
		w.WriteString("\t},\n")
	}
	w.WriteString("}\n")
	return w.String(), nil
}

// typed writes what the versions share of a type: its Go type, its
// constructor and its accessors.
func (v versions) typed(w *bytes.Buffer, of []typeAt, imports map[string]string) ([]byte, error) {
	dt := of[0].m.dt
	n := exportName(dt.Name)
	if len(of[0].m.components) > 0 {
		if err := writeComposite(w, n, dt.Name, of[0].m.components, imports); err != nil {
			return nil, err
		}
		return w.Bytes(), nil
	}
	fmt.Fprintf(w, "// %s is an endpoint of the %s device type.\n", n, dt.Name)
	fmt.Fprintf(w, "type %s struct{ *Device }\n\n", n)
	// The root endpoint is the node's ([node.Node.Root]), not a device:
	// RootNode has no constructor; its type stays for [Lookup].
	if !noConstructor[dt.Name] {
		fmt.Fprintf(w, "// New%s returns a %s device: its mandatory server clusters and the\n", n, dt.Name)
		w.WriteString("// optional ones declared, each with its default server or the host's —\n")
		fmt.Fprintf(w, "// [FromSpec] with Type %sID (see [New]).\n", n)
		imports["context"] = ""
		fmt.Fprintf(w, "func New%s(ctx context.Context, opts Options, decls ...Declaration) (*%s, error) {\n", n, n)
		fmt.Fprintf(w, "\td, err := FromSpec(ctx, Spec{Type: %sID, Options: opts, Declarations: decls})\n\tif d == nil {\n\t\treturn nil, err\n\t}\n\t// A device the specification level withheld comes with its error ([New]).\n\treturn &%s{d}, err\n}\n", n, n)
	}

	for _, a := range v.accessors(of) {
		cr := a.cr
		acc, ok := of[0].g.accessor(cr)
		if !ok {
			continue
		}
		// The typed server's package: the definition's, "def" alias.
		imports[acc.Import] = acc.Alias
		method := exportName(cr.def.Name)
		if deviceMethods[method] {
			return nil, fmt.Errorf("%s: accessor %s shadows a Device method", dt.Name, method)
		}
		fmt.Fprintf(w, "\n// %s is the device's typed %s server%s.\n", method, cr.def.Name, a.doc)
		fmt.Fprintf(w, "func (d *%s) %s() %s { return accessor[%s.Server](d.Device) }\n", n, method, acc.Type, acc.Alias)
	}
	return w.Bytes(), nil
}

// writeComposite writes a composite's device and its constructor: the
// composite endpoint with each mandatory component as a part
// ([Device.AddPart]), one parameter per component, and an accessor per
// component. A component the host leaves nil is a composition error.
func writeComposite(w *bytes.Buffer, n, name string, components []string, imports map[string]string) error {
	imports["fmt"] = ""
	imports["context"] = ""
	params := make([]string, len(components))
	fields := make([]string, len(components))
	for i, c := range components {
		cn := exportName(c)
		if deviceMethods[cn] {
			return fmt.Errorf("%s: component accessor %s shadows a Device method", name, cn)
		}
		fields[i] = lowerFirst(cn)
		params[i] = fmt.Sprintf("%s *%s", fields[i], cn)
	}
	fmt.Fprintf(w, "// %s is an endpoint of the %s device type, a composite: its\n", n, name)
	fmt.Fprintf(w, "// mandatory components (%s) are its parts, endpoints below it.\n", strings.Join(components, ", "))
	fmt.Fprintf(w, "type %s struct {\n\t*Device\n", n)
	for i, c := range components {
		fmt.Fprintf(w, "\t%s *%s\n", fields[i], exportName(c))
	}
	w.WriteString("}\n\n")
	fmt.Fprintf(w, "// New%s returns a %s device with its mandatory components as\n", n, name)
	w.WriteString("// its parts, in this order: matter.js places a component on an endpoint\n")
	w.WriteString("// below the composite (DeviceTypeConformance.ts candidatesOf). Each\n")
	w.WriteString("// component must be given; further parts join with [Device.AddPart].\n")
	w.WriteString("// The components move all or none: a refused one leaves each where it\n")
	w.WriteString("// was.\n")
	fmt.Fprintf(w, "func New%s(ctx context.Context, opts Options, %s, decls ...Declaration) (*%s, error) {\n", n, strings.Join(params, ", "), n)
	conds := make([]string, len(fields))
	parts := make([]string, len(fields))
	kv := make([]string, len(fields))
	for i, f := range fields {
		conds[i] = f + " == nil"
		parts[i] = f + ".Device"
		kv[i] = f + ": " + f
	}
	fmt.Fprintf(w, "\tif %s {\n", strings.Join(conds, " || "))
	fmt.Fprintf(w, "\t\treturn nil, fmt.Errorf(\"%%w: %s needs its components %s\", ErrComposition)\n\t}\n", name, strings.Join(components, " and "))
	fmt.Fprintf(w, "\td, err := newOfSpec(ctx, Spec{Type: %sID, Options: opts, Declarations: decls})\n\tif d == nil {\n\t\treturn nil, err\n\t}\n\tif err != nil {\n\t\t// Withheld by the specification level ([New]): no parts.\n\t\treturn &%s{Device: d}, err\n\t}\n", n, n)
	// All or none: a refused component leaves every component where it was.
	fmt.Fprintf(w, "\tif err := d.addParts(%s); err != nil {\n\t\treturn nil, err\n\t}\n", strings.Join(parts, ", "))
	fmt.Fprintf(w, "\treturn &%s{Device: d, %s}, nil\n}\n", n, strings.Join(kv, ", "))
	for i, c := range components {
		cn := exportName(c)
		fmt.Fprintf(w, "\n// %s is the device's %s component.\n", cn, c)
		fmt.Fprintf(w, "func (d *%s) %s() *%s { return d.%s }\n", n, cn, cn, fields[i])
	}
	return nil
}

// writeCompositeTest writes a composite's constructor test: refused without
// its components and without a StableKey; built from components made by
// their own constructors, with each component its part and accessor.
func writeCompositeTest(w *bytes.Buffer, n, name string, components []string) {
	nils := strings.TrimSuffix(strings.Repeat("nil, ", len(components)), ", ")
	fmt.Fprintf(w, "\tif _, err := New%s(t.Context(), testOptions(%q), %s); err == nil {\n\t\tt.Error(\"%s: constructed without its components\")\n\t}\n", n, name, nils, name)
	fmt.Fprintf(w, "\t{\n")
	vars := make([]string, len(components))
	for i, c := range components {
		cn := exportName(c)
		vars[i] = lowerFirst(cn)
		fmt.Fprintf(w, "\t\t%s, err := New%s(t.Context(), testOptions(%q), testWith(t, %q)...)\n\t\tif err != nil {\n\t\t\tt.Fatalf(\"%s: component %s: %%v\", err)\n\t\t}\n", vars[i], cn, name+"/"+c, c, name, c)
	}
	args := strings.Join(vars, ", ")
	fmt.Fprintf(w, "\t\tif _, err := New%s(t.Context(), Options{Surface: testSurface}, %s); err == nil {\n\t\t\tt.Error(\"%s: constructed without a StableKey\")\n\t\t}\n", n, args, name)
	fmt.Fprintf(w, "\t\td, err := New%s(t.Context(), testOptions(%q), %s, testWith(t, %q)...)\n\t\tif err != nil {\n\t\t\tt.Fatalf(\"%s: %%v\", err)\n\t\t}\n", n, name, args, name, name)
	fmt.Fprintf(w, "\t\tif d.Type().ID != %sID {\n\t\t\tt.Errorf(\"%s: type %%v\", d.Type().Name)\n\t\t}\n", n, name)
	fmt.Fprintf(w, "\t\tif parts := d.Parts(); len(parts) != %d", len(components))
	for i, v := range vars {
		fmt.Fprintf(w, " || parts[%d] != %s.Device", i, v)
	}
	fmt.Fprintf(w, " {\n\t\t\tt.Errorf(\"%s: parts %%v\", parts)\n\t\t}\n", name)
	for i, c := range components {
		fmt.Fprintf(w, "\t\tif d.%s() != %s {\n\t\t\tt.Error(\"%s: %s accessor\")\n\t\t}\n", exportName(c), vars[i], name, c)
	}
	w.WriteString("\t}\n")
}

// lowerFirst lower-cases s's first letter: a parameter or field name.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// accessor returns the Go type of a server cluster's typed accessor, when
// the generated type gets one: not for a cluster the assembler mounts, and
// only for a cluster with a committed definition, whose typed server
// (<pkg>def.Server) wraps any server of the cluster — the generated one or
// a self-held one.
func (g *generator) accessor(cr *clusterReq) (serverType, bool) {
	if assemblerMounted[cr.def.Name] {
		return serverType{}, false
	}
	if pkg := packageName(cr.def.Name); g.defs[pkg] {
		return typedServer(pkg), true
	}
	return serverType{}, false
}

func (g *generator) writeRequirement(w *bytes.Buffer, cr *clusterReq, server bool, imports map[string]string) {
	c := cr.def
	fmt.Fprintf(w, "\t\t{\n\t\t\tID: 0x%04X, Name: %q", c.ID, c.Name)
	if t := cr.req.Conformance.text(); t != "" {
		fmt.Fprintf(w, ", Conformance: %q", t)
	}
	w.WriteString(",\n")
	if cr.mandatory {
		w.WriteString("\t\t\tMandatory: true,\n")
	}
	if cr.baseMandated {
		w.WriteString("\t\t\tBaseMandated: true,\n")
	}
	if len(cr.features) > 0 {
		var mask uint32
		names := make([]string, 0, len(cr.features))
		for _, f := range cr.features {
			mask |= 1 << *f.Bit // at most 31 (snapshot.check)
			names = append(names, f.Name)
		}
		fmt.Fprintf(w, "\t\t\tFeatures: 0x%X, FeatureNames: []string{%s},\n", mask, quoteList(names))
	}
	if len(cr.elements) > 0 {
		w.WriteString("\t\t\tElements: []ElementRequirement{\n")
		for _, e := range cr.elements {
			fmt.Fprintf(w, "\t\t\t\t{Element: %s, Name: %q, ID: 0x%04X", elementConst(e.kind), e.name, e.id)
			if e.presence != "" {
				fmt.Fprintf(w, ", Presence: %s", e.presence)
			}
			if e.hasDefault {
				fmt.Fprintf(w, ", HasDefault: true, Default: %s", num(e.def))
			}
			if e.hasMin {
				fmt.Fprintf(w, ", HasMin: true, Min: %s", num(e.min))
			}
			if e.hasMax {
				fmt.Fprintf(w, ", HasMax: true, Max: %s", num(e.max))
			}
			w.WriteString("},\n")
		}
		w.WriteString("\t\t\t},\n")
	}
	if server && g.defs[packageName(c.Name)] {
		pkg := packageName(c.Name)
		alias := pkg + "def"
		imports["thingfabric.dev/go-fabric/cluster/spec/"+pkg] = alias
		fmt.Fprintf(w, "\t\t\tDefinition: %s.Definition(p),\n", alias)
	}
	w.WriteString("\t\t},\n")
}

func num(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

func quoteList(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = strconv.Quote(s)
	}
	return strings.Join(q, ", ")
}

// writeTypeFacts writes a Type literal's classification, composition, base
// and declared conditions, each as its schema constant.
func writeTypeFacts(w *bytes.Buffer, dt *deviceType) error {
	consts, err := schemaConsts()
	if err != nil {
		return err
	}
	class, ok := consts.deviceClass[dt.Classification]
	if !ok {
		return fmt.Errorf("device type %s: classification %q is none this generator knows", dt.Name, dt.Classification)
	}
	fmt.Fprintf(w, "\tClassification: schema.%s, Composition: %s,\n", class, compositionConst(dt.Effective.Composition))
	if dt.Effective.Base != "" {
		fmt.Fprintf(w, "\tBase: %q,\n", dt.Effective.Base)
	}
	if len(dt.Effective.Conditions) > 0 {
		conds := make([]string, len(dt.Effective.Conditions))
		for i, c := range dt.Effective.Conditions {
			name, ok := consts.condition[c]
			if !ok {
				return fmt.Errorf("device type %s: condition %q has no schema.Condition constant", dt.Name, c)
			}
			conds[i] = "schema." + name
		}
		fmt.Fprintf(w, "\tConditions: []schema.Condition{%s},\n", strings.Join(conds, ", "))
	}
	return nil
}

// schemaTables are the schema constants a device file names, keyed by the
// snapshot value: the DeviceClass constants (schema/devicetype_requirements.go)
// and the Condition constants script/generate_matter_schema.go states
// (schema/devicetype_requirements_gen.go). They are read from those files,
// so this generator keeps no table of its own and a value without a constant
// fails the generation.
type schemaTables struct {
	deviceClass, condition map[string]string
}

// schemaConsts reads [schemaTables] once, from this module's schema package.
var schemaConsts = sync.OnceValues(func() (schemaTables, error) {
	root, err := moduleRoot()
	if err != nil {
		return schemaTables{}, err
	}
	var t schemaTables
	if t.deviceClass, err = schemaconst.Of(filepath.Join(root, "schema", "devicetype_requirements.go"), "DeviceClass"); err != nil {
		return schemaTables{}, err
	}
	if t.condition, err = schemaconst.Of(filepath.Join(root, "schema", "devicetype_requirements_gen.go"), "Condition"); err != nil {
		return schemaTables{}, err
	}
	return t, nil
})

func compositionConst(c string) string {
	if c == "full-family" {
		return "schema.CompositionFullFamily"
	}
	return "schema.CompositionTree"
}

func elementConst(kind string) string {
	switch kind {
	case "attribute":
		return "schema.RequirementAttribute"
	case "command":
		return "schema.RequirementCommand"
	default:
		return "schema.RequirementEvent"
	}
}

func shortCommit(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// generateRegistry renders device/types_gen.go: every committed type of each
// version, by id.
func (v versions) generateRegistry(names []string) (*output, error) {
	entries, err := v.registry(names)
	if err != nil {
		return nil, err
	}
	var w bytes.Buffer
	w.WriteString(fileheader.FromMatterJS + "\n")
	w.WriteString(v.header(""))
	w.WriteString("package device\n\n")
	w.WriteString("import (\n\t\"thingfabric.dev/go-fabric/internal/versiondef\"\n\t\"thingfabric.dev/go-fabric/schema\"\n)\n\n")
	w.WriteString("// committedTypes are the generated device types of p's Matter version, by id.\n")
	w.WriteString("func committedTypes(p *schema.VersionProfile) []func(*schema.VersionProfile) Type {\n")
	w.WriteString("\tswitch versiondef.Line(p, \"the device types\") {\n")
	for i, g := range v {
		fmt.Fprintf(&w, "\tcase %q:\n\t\treturn []func(*schema.VersionProfile) Type{\n", g.line)
		for _, e := range entries {
			if e.fns[i] != "" {
				fmt.Fprintf(&w, "\t\t\t%s,\n", e.fns[i])
			}
		}
		w.WriteString("\t\t}\n")
	}
	w.WriteString("\t}\n\treturn nil\n}\n\n")
	// The node's index of its set's keys reads a device's Spec once and
	// keeps it (deviceseam.OwnSpec, issue #694): only a type whose Spec is
	// the Device's own may be indexed, and the switch names each, checked
	// by the compiler.
	w.WriteString("// ownSpec reports whether ep is a *Device or one of the generated device\n")
	w.WriteString("// types, whose Spec is the embedded Device's ([deviceseam.OwnSpec]).\n")
	w.WriteString("func ownSpec(ep any) bool {\n\tswitch ep.(type) {\n\tcase *Device")
	for _, e := range entries {
		fmt.Fprintf(&w, ",\n\t\t*%s", e.name)
	}
	w.WriteString(":\n\t\treturn true\n\t}\n\treturn false\n}\n")
	out, err := format.Source(w.Bytes())
	if err != nil {
		return nil, err
	}
	return &output{File: "types_gen.go", Source: out}, nil
}

// writeTypesTest writes the test that holds every type's function to the
// registry.
func writeTypesTest(w *bytes.Buffer, names []string) {
	w.WriteString("// TestGeneratedTypes holds every type's function to the registry in each\n")
	w.WriteString("// Matter version: the type of the id, or none in a version without it.\n")
	w.WriteString("func TestGeneratedTypes(t *testing.T) {\n\tt.Parallel()\n")
	w.WriteString("\tfor _, p := range schema.VersionProfiles() {\n")
	w.WriteString("\t\tfor id, typeOf := range map[datatype.DeviceTypeID]func(*schema.VersionProfile) *Type{\n")
	for _, name := range names {
		n := exportName(name)
		fmt.Fprintf(w, "\t\t\t%sID: %sType,\n", n, n)
	}
	w.WriteString("\t\t} {\n")
	w.WriteString("\t\t\tif want, ok := Lookup(p, id); (typeOf(p) != nil) != ok || !reflect.DeepEqual(typeOf(p), want) {\n")
	w.WriteString("\t\t\t\tt.Errorf(\"the type of 0x%04X in Matter %s is not the registry's\", id, p.Line())\n")
	w.WriteString("\t\t\t}\n\t\t}\n\t}\n}\n")
}

// generateTest renders device/types_gen_test.go: each generated
// constructor refusing a device without a StableKey, and called with the
// options a host gives a device of the type (the hand-written testWith);
// where it constructs, each accessor is read: a mandatory cluster's is
// mounted, an optional one's is the device's server for the cluster; and
// the device as data (FromSpec with the type's id and the same
// declarations) is the same device, or refused with the same error. A type
// is tested in the first version that has it, as that version states it.
func (v versions) generateTest(names []string) (*output, error) {
	var w bytes.Buffer
	w.WriteString(fileheader.FromMatterJS + "\n")
	w.WriteString(v.header(""))
	w.WriteString("package device\n\nimport (\n\t\"reflect\"\n\t\"testing\"\n\n\t\"thingfabric.dev/go-fabric/datatype\"\n\t\"thingfabric.dev/go-fabric/schema\"\n)\n\n")
	w.WriteString("// TestGeneratedConstructorsAndAccessors calls every generated constructor\n")
	w.WriteString("// with a host's options (testWith); a device that constructs has every\n")
	w.WriteString("// mandatory accessor mounted. Which types refuse, and why, is\n")
	w.WriteString("// TestEveryTypeConstructsAndConforms's. FromSpec with the type's id and\n")
	w.WriteString("// the same declarations builds the same device (sameDevice), or refuses\n")
	w.WriteString("// it with the same error.\n")
	w.WriteString("func TestGeneratedConstructorsAndAccessors(t *testing.T) {\n\tt.Parallel()\n")
	for _, name := range names {
		of, err := v.models(name)
		if err != nil {
			return nil, err
		}
		g, m := of[0].g, of[0].m
		n := exportName(name)
		if len(m.components) > 0 {
			writeCompositeTest(&w, n, name, m.components)
			continue
		}
		// A type without a generated constructor is built through the
		// test's own (newRootNode, hand-written beside testWith).
		ctor := "New" + n
		if noConstructor[name] {
			ctor = "new" + n
		}
		fmt.Fprintf(&w, "\tif _, err := %s(t.Context(), Options{Surface: testSurface}); err == nil {\n\t\tt.Error(\"%s: constructed without a StableKey\")\n\t}\n", ctor, name)
		fmt.Fprintf(&w, "\tif d, err := %s(t.Context(), testOptions(%q), testWith(t, %q)...); err == nil {\n", ctor, name, name)
		fmt.Fprintf(&w, "\t\tif d.Type().ID != %sID {\n\t\t\tt.Errorf(\"%s: type %%v\", d.Type().Name)\n\t\t}\n", n, name)
		for _, cr := range m.servers {
			if _, ok := g.accessor(cr); !ok {
				continue
			}
			method := exportName(cr.def.Name)
			if cr.mandatory {
				fmt.Fprintf(&w, "\t\tif s := d.%s(); s == nil || s.Underlying() != d.Server(0x%04X) {\n\t\t\tt.Error(\"%s: mandatory %s not mounted\")\n\t\t}\n", method, cr.def.ID, name, cr.def.Name)
			} else {
				fmt.Fprintf(&w, "\t\tif s, srv := d.%s(), d.Server(0x%04X); (s == nil) != (srv == nil) || s != nil && s.Underlying() != srv {\n\t\t\tt.Error(\"%s: optional %s is not the device's server\")\n\t\t}\n", method, cr.def.ID, name, cr.def.Name)
			}
		}
		fmt.Fprintf(&w, "\t\tif s, err := FromSpec(t.Context(), Spec{Type: %sID, Options: testOptions(%q), Declarations: testWith(t, %q)}); err != nil {\n\t\t\tt.Errorf(\"%s: FromSpec: %%v\", err)\n\t\t} else {\n\t\t\tsameDevice(t, %q, s, d.Device)\n\t\t}\n", n, name, name, name, name)
		fmt.Fprintf(&w, "\t} else if _, serr := FromSpec(t.Context(), Spec{Type: %sID, Options: testOptions(%q), Declarations: testWith(t, %q)}); serr == nil || serr.Error() != err.Error() {\n\t\tt.Errorf(\"%s: FromSpec refuses with %%v, %s with %%v\", serr, err)\n\t} else if !refusesFixture(%q) {\n\t\tt.Errorf(\"%s: %%v\", err)\n\t}\n", n, name, name, name, ctor, name, name)
	}
	w.WriteString("}\n\n")
	writeTypesTest(&w, names)
	out, err := format.Source(w.Bytes())
	if err != nil {
		return nil, fmt.Errorf("format: %w\n%s", err, w.Bytes())
	}
	return &output{File: "types_gen_test.go", Source: out}, nil
}
