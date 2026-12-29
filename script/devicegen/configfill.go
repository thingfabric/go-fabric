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

// configFill is one configuration struct a default server fills from its
// declaration's Initial ([configs]).
type configFill struct {
	// fn is the generated function's name.
	fn string
	// typ is the struct as device/configfill_gen.go spells it; imp and
	// alias its package's import path and name there, empty for a type of
	// package device.
	typ, imp, alias string
	// clusters are the clusters whose default server fills the struct, by
	// their snapshot names; more than one makes fn take the cluster.
	clusters []string
	// fields are the struct's fields each attribute fills, "Field" for
	// the attribute of the same exported name, "Field=Attribute" where the
	// field spells the attribute's name otherwise.
	fields []string
}

// generateConfigFills renders device/configfill_gen.go: one function per
// entry of [configs] that takes each listed field's attribute from the
// initial values (device's take), so the device maps Initial onto a kit
// server's configuration by a table the generator checks against the
// snapshot, not by matching names at run time.
func (v versions) generateConfigFills() (*output, error) { return v.renderConfigFills(configs) }

// renderConfigFills renders the fill functions of table.
func (v versions) renderConfigFills(table []configFill) (*output, error) {
	imports := map[string]string{"thingfabric.dev/go-fabric/datatype": ""}
	var body bytes.Buffer
	seen := map[string]bool{}
	for _, cf := range table {
		if seen[cf.fn] {
			return nil, fmt.Errorf("configs: %s twice", cf.fn)
		}
		seen[cf.fn] = true
		if err := v.renderConfigFill(&body, cf, imports); err != nil {
			return nil, err
		}
	}
	var w bytes.Buffer
	w.WriteString(fileheader.FromMatterJS + "\n")
	w.WriteString(v.header(" and its configs table"))
	w.WriteString("package device\n\nimport (\n")
	paths := make([]string, 0, len(imports))
	for p := range imports {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		if a := imports[p]; a != "" {
			fmt.Fprintf(&w, "\t%s %q\n", a, p)
		} else {
			fmt.Fprintf(&w, "\t%q\n", p)
		}
	}
	w.WriteString(")\n")
	w.Write(body.Bytes())
	out, err := format.Source(w.Bytes())
	if err != nil {
		return nil, fmt.Errorf("configfill: %w\n%s", err, w.String())
	}
	return &output{File: "configfill_gen.go", Source: out}, nil
}

// renderConfigFill writes cf's fill function to body and adds the
// packages it names to imports; an entry the snapshot does not back is an
// error.
func (v versions) renderConfigFill(body *bytes.Buffer, cf configFill, imports map[string]string) error {
	if len(cf.clusters) == 0 || len(cf.fields) == 0 {
		return fmt.Errorf("configs: %s names no cluster or no field", cf.fn)
	}
	if cf.imp != "" {
		imports[cf.imp] = cf.alias
	}
	type take struct{ field, attr string }
	perCluster := make([][]take, len(cf.clusters))
	defs := make([]string, len(cf.clusters))
	for i, name := range cf.clusters {
		of := v.clustersByName(name)
		if len(of) == 0 {
			return fmt.Errorf("configs: %s: no cluster %s in the snapshot", cf.fn, name)
		}
		pkg := packageName(name)
		if !v[0].defs[pkg] {
			return fmt.Errorf("configs: %s: cluster %s has no committed package", cf.fn, name)
		}
		defs[i] = pkg + "def"
		imports["thingfabric.dev/go-fabric/cluster/spec/"+pkg] = defs[i]
		for _, f := range cf.fields {
			field, attr, _ := strings.Cut(f, "=")
			if attr == "" {
				attr = field
			}
			a := attributeNamed(of, attr)
			if a == nil {
				return fmt.Errorf("configs: %s: field %s names no attribute of %s", cf.fn, field, name)
			}
			perCluster[i] = append(perCluster[i], take{field, exportName(a.Name)})
		}
	}
	clusters := strings.Join(cf.clusters, ", ")
	fmt.Fprintf(body, "\n// %s fills the fields of cfg the %s attributes name\n", cf.fn, clusters)
	body.WriteString("// from initial, each converted to its field's type, and removes each\n")
	body.WriteString("// attribute it took ([take]).\n")
	if len(cf.clusters) == 1 {
		fmt.Fprintf(body, "func %s(cfg *%s, initial map[datatype.AttributeID]any) {\n", cf.fn, cf.typ)
		for _, t := range perCluster[0] {
			fmt.Fprintf(body, "\ttake(initial, %s.Attr%s, &cfg.%s)\n", defs[0], t.attr, t.field)
		}
		body.WriteString("}\n")
		return nil
	}
	fmt.Fprintf(body, "func %s(cfg *%s, cluster datatype.ClusterID, initial map[datatype.AttributeID]any) {\n", cf.fn, cf.typ)
	body.WriteString("\tswitch cluster {\n")
	for i := range cf.clusters {
		fmt.Fprintf(body, "\tcase %s.ClusterID:\n", defs[i])
		for _, t := range perCluster[i] {
			fmt.Fprintf(body, "\t\ttake(initial, %s.Attr%s, &cfg.%s)\n", defs[i], t.attr, t.field)
		}
	}
	body.WriteString("\t}\n}\n")
	return nil
}

// clustersByName is the cluster of the name in each version that has it.
func (v versions) clustersByName(name string) []*cluster {
	var out []*cluster
	for _, g := range v {
		for _, c := range g.snap.Clusters {
			if c.Name == name {
				out = append(out, c)
			}
		}
	}
	return out
}

// attributeNamed is the attribute of the name in the first version of the
// cluster that has it, nil for none.
func attributeNamed(of []*cluster, name string) *element {
	for _, c := range of {
		if a := c.element("attribute", name); a != nil {
			return a
		}
	}
	return nil
}
