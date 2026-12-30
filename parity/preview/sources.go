// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import "slices"

// AllSources are the sources of an overlay, each once, sorted.
func (o *Overlay) AllSources() []string {
	seen := map[string]bool{}
	add := func(s Sources) {
		for _, v := range s {
			seen[v] = true
		}
	}
	add(o.Matter.Sources)
	for _, r := range o.Removed {
		seen[r.Source] = true
	}
	for _, d := range o.DeviceTypes {
		add(d.Sources)
	}
	for _, c := range o.Clusters {
		add(c.Sources)
		for _, f := range c.Features {
			add(f.Sources)
		}
		for _, list := range [][]*Element{c.Attributes, c.Commands, c.Events} {
			for _, e := range list {
				add(e.Sources)
			}
		}
		for _, d := range c.Datatypes {
			add(d.Sources)
		}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}
