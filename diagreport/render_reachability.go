// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"strings"
	"time"
)

// markdownReachability is a reachability body: the peer, its
// subscriptions and the record's events.
func markdownReachability(w writer, b *Reachability) {
	w("### Peer\n\nTrigger %s, fabric %d, node %s, reachable %t", b.Trigger, b.FabricIndex, nonEmpty(b.NodeID, "?"), b.Reachable)
	if b.State != "" {
		w(", state %s", b.State)
	}
	if !b.Started.IsZero() {
		w(", started %s", b.Started.UTC().Format(time.RFC3339))
	}
	w(".")
	if b.Instance != "" {
		w(" Instance `%s`.", b.Instance)
	}
	if icd := b.ICD; icd != nil {
		w(" ICD: LIT %t, registered %t, check-in missed %t.", icd.LIT, icd.Registered, icd.CheckInMissed)
	}
	w("\n\n")
	if len(b.Subscriptions) > 0 {
		w("| Subscription | Min/Max (requested) | Established | Last report | Ended | Reason |\n| --- | --- | --- | --- | --- | --- |\n")
		for i := range b.Subscriptions {
			s := &b.Subscriptions[i]
			w("| %d | %d/%d s (%d) | %s | %s | %s | %s |\n", s.ID, s.MinIntervalS, s.MaxIntervalS, s.RequestedMaxS,
				clockOf(s.Established), clockOf(s.LastReport), clockOf(s.Ended), cell(s.EndReason))
		}
		w("\n")
	}
	if len(b.Events) > 0 {
		w("<details><summary>Events (%d)</summary>\n\n| Time | Event | Fabric | Detail |\n| --- | --- | --- | --- |\n", len(b.Events))
		for i := range b.Events {
			e := &b.Events[i]
			w("| %s | %s | %d | %s |\n", e.At.UTC().Format("15:04:05.000"), e.Kind, e.FabricIndex, cell(eventDetail(e)))
		}
		w("\n</details>\n\n")
	}
}

// clockOf is t as a time of day, "-" for zero.
func clockOf(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("15:04:05")
}

// eventDetail is an event's fields in one line.
func eventDetail(e *ReachEvent) string {
	var parts []string
	add := func(format string, args ...any) { parts = append(parts, fmt.Sprintf(format, args...)) }
	if e.Reason != "" {
		add("%s", e.Reason)
	}
	if e.Session != 0 {
		add("session %d", e.Session)
	}
	if e.Subscription != 0 {
		add("subscription %d", e.Subscription)
	}
	if e.AccessingFabric != 0 {
		add("by fabric %d", e.AccessingFabric)
	}
	if e.VendorID != nil {
		add("vendor 0x%04X", *e.VendorID)
	}
	if e.Status != nil {
		add("status %d/%d", e.Status.General, e.Status.Code)
	}
	if e.Peer != "" {
		add("%s", e.Peer)
	}
	if e.Interface != "" || e.Reach != "" {
		add("%s %s", e.Interface, e.Reach)
	}
	if e.Instance != "" {
		add("%s", e.Instance)
	}
	if e.Count != 0 {
		add("count %d", e.Count)
	}
	if e.OK {
		add("ok")
	}
	if e.Text != "" {
		add("%s", e.Text)
	}
	return strings.Join(parts, ", ")
}
