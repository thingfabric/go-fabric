// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "strings"

// markdownStartup is a startup body.
func markdownStartup(w writer, b *Startup) {
	w("### Start (%s)\n\n", b.Trigger)
	if s := b.Store; s != nil {
		w("- Store: %s, schema version %d", nonEmpty(s.Path, "a handle the host supplied"), s.SchemaVersion)
		if s.LockedBy != 0 {
			w(", locked by process %d", s.LockedBy)
		}
		w("\n")
	}
	if l := b.Listen; l != nil {
		w("- Listen: %s on %s (configured %s)", l.Network, nonEmpty(l.Bound, "not bound"), nonEmpty(l.Configured, "default"))
		if l.V6Only != nil {
			w(", v6only=%t", *l.V6Only)
		}
		w("\n")
	}
	if m := b.MDNS; m != nil {
		w("- DNS-SD: ipv4=%t ipv6=%t", m.IPv4, m.IPv6)
		if m.NoInterface {
			w(", no multicast interface at start")
		}
		if m.BindError != "" {
			w(", bind: %s", oneLine(m.BindError))
		}
		if m.PublishError != "" {
			w(", publish: %s", oneLine(m.PublishError))
		}
		w("\n")
		for _, j := range m.Joins {
			res := "joined"
			if !j.OK {
				res = "refused: " + oneLine(j.Error)
			}
			w("  - join %s %s %s: %s\n", j.Interface, j.Family, j.Group, res)
		}
		sends := make([]string, 0, len(m.Sends))
		for _, s := range m.Sends {
			sends = append(sends, s.Interface+"="+string(s.Reach))
		}
		if len(sends) > 0 {
			w("  - announcements: %s\n", strings.Join(sends, ", "))
		}
	}
	if f := b.Fabrics; f != nil {
		w("- Fabrics: %d of %d loaded", f.Loaded, f.Stored)
		if f.ListError != "" {
			w(", list: %s", oneLine(f.ListError))
		}
		w("\n")
		for _, ff := range f.Failed {
			w("  - fabric %d: %s\n", ff.Index, oneLine(ff.Error))
		}
	}
	if b.Attestation != "" {
		w("- Attestation: %s\n", b.Attestation)
	}
	if c := b.Clock; c != nil {
		w("- Clock: %s, floor %s (%s)\n", at(c.Now), at(c.Floor), c.Source)
	}
	w("\n")
}
