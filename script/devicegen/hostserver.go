// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"fmt"
	"go/format"
	"slices"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// generateHostServers renders device/hostserver_gen.go: the table
// device.HostServer resolves a server's cluster id through, one line per
// committed cluster definition under cluster/spec — its Declare with the
// host's server as HostServer. A cluster of the snapshot without a
// committed package has no line; HostServer mounts its server after the
// type's clusters.
func (v versions) generateHostServers() (*output, error) {
	type entry struct {
		id  uint32
		pkg string
	}
	var entries []entry
	seen := map[string]uint32{}
	for _, g := range v {
		here := map[string]bool{}
		for _, c := range g.snap.Clusters {
			pkg := packageName(c.Name)
			if !g.defs[pkg] {
				continue
			}
			prev, ok := seen[pkg]
			if ok && (here[pkg] || prev != c.ID) {
				return nil, fmt.Errorf("clusters 0x%04X and 0x%04X share the package %s", prev, c.ID, pkg)
			}
			if here[pkg] = true; !ok {
				seen[pkg] = c.ID
				entries = append(entries, entry{c.ID, pkg})
			}
		}
	}
	if defs := v[0].defs; len(entries) != len(defs) {
		return nil, fmt.Errorf("%d committed cluster packages, %d of them a snapshot cluster's", len(defs), len(entries))
	}
	slices.SortFunc(entries, func(a, b entry) int { return int(a.id) - int(b.id) })
	var w bytes.Buffer
	w.WriteString(fileheader.FromMatterJS + "\n")
	w.WriteString(v.header(""))
	w.WriteString("package device\n\nimport (\n")
	w.WriteString("\t\"thingfabric.dev/go-fabric/contract\"\n")
	w.WriteString("\t\"thingfabric.dev/go-fabric/datatype\"\n")
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b entry) int {
		switch {
		case a.pkg < b.pkg:
			return -1
		case a.pkg > b.pkg:
			return 1
		}
		return 0
	})
	for _, e := range sorted {
		fmt.Fprintf(&w, "\t%sdef \"thingfabric.dev/go-fabric/cluster/spec/%s\"\n", e.pkg, e.pkg)
	}
	w.WriteString(")\n\n")
	w.WriteString("// hostServers resolves a cluster id to its generated declaration with\n")
	w.WriteString("// the host's server as HostServer ([HostServer]), one entry per\n")
	w.WriteString("// generated cluster package.\n")
	w.WriteString("var hostServers = map[datatype.ClusterID]func(contract.ClusterServer) Declaration{\n")
	for _, e := range entries {
		fmt.Fprintf(&w, "\t%[1]sdef.ClusterID: func(s contract.ClusterServer) Declaration { return %[1]sdef.Declare{HostServer: s} },\n", e.pkg)
	}
	w.WriteString("}\n")
	out, err := format.Source(w.Bytes())
	if err != nil {
		return nil, err
	}
	return &output{File: "hostserver_gen.go", Source: out}, nil
}
