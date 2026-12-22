// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"strings"
)

// markdownComposition is a composition body: the changes with their
// delivery, the uses of what they added and removed, and the events.
func markdownComposition(w writer, b *Composition) {
	w("### Composition\n\n%d endpoint(s) at the cut, %d change(s) recorded.\n\n", len(b.Endpoints), len(b.Changes))
	for i := range b.Changes {
		c := &b.Changes[i]
		w("- %s: added %v, removed %v, changed %v; ConfigurationVersion %d → %d\n", clockOf(c.At), c.Added, c.Removed, c.Changed,
			c.ConfigurationVersionBefore, c.ConfigurationVersionAfter)
		for _, d := range c.Delivery {
			w("  - fabric %d: %s", d.FabricIndex, d.State)
			if d.Via != "" {
				w(" by %s at %s", d.Via, clockOf(d.At))
			}
			w(" (%d subscription(s), wildcard %t)\n", d.Subscriptions, d.Wildcard)
		}
		for _, id := range c.Identity {
			w("  - endpoint %d %s: `%s` → `%s`\n", id.Endpoint, id.Kind, id.Before, id.After)
		}
	}
	if len(b.Uses) > 0 {
		w("\n| Endpoint | Fabric | Removed | First | Last | Count | Op |\n| --- | --- | --- | --- | --- | --- | --- |\n")
		for _, u := range b.Uses {
			w("| %d | %d | %t | %s | %s | %d | %s |\n", u.Endpoint, u.FabricIndex, u.Removed, clockOf(u.First), clockOf(u.Last), u.Count, u.Op)
		}
	}
	if len(b.Events) > 0 {
		w("\n<details><summary>Events (%d)</summary>\n\n| Time | Event | Endpoint | Fabric | Detail |\n| --- | --- | --- | --- | --- |\n", len(b.Events))
		for i := range b.Events {
			e := &b.Events[i]
			w("| %s | %s | %d | %d | %s |\n", e.At.UTC().Format("15:04:05.000"), e.Kind, e.Endpoint, e.FabricIndex, cell(fmt.Sprintf("%t %s", e.OK, e.Text)))
		}
		w("\n</details>\n")
	}
	w("\n")
}

// markdownCommand is a command body: the endpoint, the budget and the
// ring's entries.
func markdownCommand(w writer, b *CommandRecord) {
	w("### Commands of endpoint %d\n\nTrigger %s, budget %d ms", b.Endpoint, b.Trigger, b.BudgetMS)
	if !b.Since.IsZero() {
		w(", since %s", clockOf(b.Since))
	}
	if b.Reachable != nil {
		w(", reachable %t", *b.Reachable)
	}
	w(".\n\n")
	if len(b.Entries) == 0 {
		return
	}
	w("| Time | Op | Element | Fabric | Status | Origin | Handler | Payload | Target |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for i := range b.Entries {
		e := &b.Entries[i]
		el := fmt.Sprintf("0x%04X/0x%X %s", e.Cluster, e.Element, e.Name)
		if e.Whole {
			el = "(whole request)"
		}
		payload := ""
		if p := e.Request; p != nil {
			payload = fmt.Sprintf("%s (%d B)", strings.Join(p.Fields, ","), p.Size)
		}
		target := ""
		if t := e.Target; t != nil {
			target = fmt.Sprintf("%s → %s: %s", t.Before, t.Expect, nonEmpty(t.Applied, "-"))
		}
		w("| %s | %s | %s | %d | 0x%02X | %s | %d ms | %s | %s |\n", e.At.UTC().Format("15:04:05.000"), e.Op, cell(el), e.FabricIndex,
			e.Status, e.Origin, e.HandlerMS, cell(payload), cell(target))
	}
	w("\n")
}
