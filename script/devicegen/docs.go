// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"fmt"
	"go/format"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

const (
	// referenceDir and referenceFile name the generated reference page of
	// the device types, published with the documentation site.
	referenceDir  = "docs/reference"
	referenceFile = "device-types.md"
	specImport    = "thingfabric.dev/go-fabric/cluster/spec/"
)

// typeFunc is the unexported function that states a device type's requirement
// literal in the first version that has it; the exported <Name>Type reads the
// registry, so go doc prints one line per type instead of the literal.
func typeFunc(n string) string { return "type" + n }

// referenceLink is the reference page's section of a device type, as the
// doc comment of its Type names it.
func referenceLink(name string) string {
	return referenceDir + "/" + referenceFile + "#" + strings.ToLower(name)
}

// typedPackages are the committed cluster definitions' packages, sorted.
func (v versions) typedPackages() []string {
	pkgs := make([]string, 0, len(v[0].defs))
	for p := range v[0].defs {
		pkgs = append(pkgs, p)
	}
	slices.Sort(pkgs)
	return pkgs
}

// generatePackageDoc renders device/doc_gen.go: the generated part of the
// package doc — the typed cluster packages by import path and the device
// types by name, so neither list drifts from what is generated. go doc
// appends it to the hand-written part in device/doc.go.
func (v versions) generatePackageDoc(names []string) (*output, error) {
	var w bytes.Buffer
	w.WriteString(fileheader.FromMatterJS + "\n")
	w.WriteString(v.header(""))
	w.WriteString("// # Typed cluster packages\n//\n")
	w.WriteString("// Every cluster with a generated definition has a typed package — its\n")
	w.WriteString("// Declare, State, Patch and Server. The package at\n")
	w.WriteString("// thingfabric.dev/go-fabric/cluster/spec/<pkg> is imported as <pkg>def\n")
	w.WriteString("// (onoffdef for .../cluster/spec/onoff):\n//\n")
	for _, p := range v.typedPackages() {
		fmt.Fprintf(&w, "//   - %s%s\n", specImport, p)
	}
	w.WriteString("//\n// # Device types\n//\n")
	fmt.Fprintf(&w, "// The cluster requirements of each are in %s/%s.\n//\n", referenceDir, referenceFile)
	for _, name := range names {
		of, err := v.models(name)
		if err != nil {
			return nil, err
		}
		note := v.note(of)
		if note != "" {
			note = ", " + note
		}
		fmt.Fprintf(&w, "//   - [%s] (0x%04X%s)\n", exportName(name), *of[0].m.dt.ID, note)
	}
	w.WriteString("package device\n")
	out, err := format.Source(w.Bytes())
	if err != nil {
		return nil, err
	}
	return &output{File: "doc_gen.go", Source: out}, nil
}

// generateReference renders docs/reference/device-types.md: each committed
// device type's identity and the cluster requirements its Type carries.
func (v versions) generateReference(names []string) (*output, error) {
	var w bytes.Buffer
	w.WriteString("<!-- " + strings.TrimSpace(strings.TrimPrefix(v.header(""), "// ")) + " -->\n\n")
	w.WriteString("# Device types\n\n")
	first := v[0].snap.Matter
	fmt.Fprintf(&w, "The %d device types of the `device` package, from the matter.js model at\n", len(names))
	fmt.Fprintf(&w, "`%s` (Matter %s). Each section is what the type's `device.<Name>Type`\n", shortCommit(first.SourceCommit), first.Revision)
	w.WriteString("carries: the server and client clusters matter.js's generator derives,\n")
	w.WriteString("whether the type mandates each, the features it requires and the\n")
	w.WriteString("attributes, commands and events it alters. A cluster with a typed package\n")
	w.WriteString("is declared with that package's `Declare`.\n\n")
	for _, g := range v[1:] {
		fmt.Fprintf(&w, "What Matter %s states otherwise, from `%s`, is under a heading of its own.\n\n", g.line, g.source)
	}
	w.WriteString("`script/devicegen` writes this page; a test fails when it is stale.\n\n")
	for _, name := range names {
		of, err := v.models(name)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&w, "## %s\n\n", name)
		if note := v.note(of); note != "" {
			fmt.Fprintf(&w, "%s.\n\n", note)
		}
		last := ""
		for i, a := range of {
			section := a.g.referenceSection(name, a.m)
			if section == last {
				continue
			}
			if i > 0 {
				fmt.Fprintf(&w, "### %s in Matter %s\n\n", name, a.g.line)
			}
			w.WriteString(section)
			last = section
		}
	}
	src := append(bytes.TrimRight(w.Bytes(), "\n"), '\n')
	return &output{File: referenceFile, Source: src}, nil
}

// referenceSection is what one version states of a device type.
func (g *generator) referenceSection(name string, m *typeModel) string {
	var w bytes.Buffer
	dt := m.dt
	// A type without a constructor is named by its Type accessor.
	ident := "device.New" + exportName(name)
	if noConstructor[name] {
		ident = "device." + exportName(name) + "Type"
	}
	fmt.Fprintf(&w, "`%s` · id `0x%04X` · revision %d · %s · matter.js `%s`",
		ident, *dt.ID, dt.Revision, dt.Classification, matterjsPath(dt))
	if dt.Effective.Base != "" {
		fmt.Fprintf(&w, " · base %s", dt.Effective.Base)
	}
	w.WriteString("\n\n")
	if len(dt.Effective.Conditions) > 0 {
		fmt.Fprintf(&w, "Conditions: %s.\n\n", strings.Join(dt.Effective.Conditions, ", "))
	}
	for _, side := range []struct {
		title  string
		reqs   []*clusterReq
		server bool
	}{{"Server cluster", m.servers, true}, {"Client cluster", m.clients, false}} {
		if len(side.reqs) == 0 {
			continue
		}
		if side.server {
			fmt.Fprintf(&w, "| %s | ID | Conformance | Required | Features | Elements | Declaration |\n", side.title)
			w.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
		} else {
			fmt.Fprintf(&w, "| %s | ID | Conformance | Required |\n", side.title)
			w.WriteString("| --- | --- | --- | --- |\n")
		}
		for _, cr := range side.reqs {
			g.writeReferenceRow(&w, cr, side.server)
		}
		w.WriteString("\n")
	}
	return w.String()
}

// writeReferenceRow is one requirement of the reference page, the facts
// writeRequirement puts into the Type literal.
func (g *generator) writeReferenceRow(w *bytes.Buffer, cr *clusterReq, server bool) {
	c := cr.def
	required := "optional"
	switch {
	case cr.mandatory:
		required = "mandatory"
	case cr.baseMandated:
		required = "mandatory (base)"
	}
	conf := cr.req.Conformance.text()
	if conf == "" {
		conf = "—"
	} else {
		conf = "`" + strings.ReplaceAll(conf, "|", `\|`) + "`"
	}
	fmt.Fprintf(w, "| %s | `0x%04X` | %s | %s", c.Name, c.ID, conf, required)
	if !server {
		w.WriteString(" |\n")
		return
	}
	features := make([]string, 0, len(cr.features))
	for _, f := range cr.features {
		if t := f.Effective.Title; t != "" {
			features = append(features, t+" ("+f.Name+")")
		} else {
			features = append(features, f.Name)
		}
	}
	elements := make([]string, 0, len(cr.elements))
	for _, e := range cr.elements {
		var facts []string
		switch e.presence {
		case "PresenceMandatory":
			facts = append(facts, "mandatory")
		case "PresenceOptional":
			facts = append(facts, "optional")
		}
		if e.hasMin && e.hasMax && e.min == e.max {
			facts = append(facts, "= "+num(e.min))
		} else {
			if e.hasDefault {
				facts = append(facts, "default "+num(e.def))
			}
			if e.hasMin {
				facts = append(facts, "min "+num(e.min))
			}
			if e.hasMax {
				facts = append(facts, "max "+num(e.max))
			}
		}
		elements = append(elements, fmt.Sprintf("%s %s (%s)", e.kind, e.name, strings.Join(facts, ", ")))
	}
	decl := "—"
	if pkg := packageName(c.Name); g.defs[pkg] {
		decl = "`" + pkg + "def.Declare`"
	}
	fmt.Fprintf(w, " | %s | %s | %s |\n", dash(strings.Join(features, ", ")), dash(strings.Join(elements, "; ")), decl)
}

// dash is s, or an em dash for an empty table cell.
func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
