// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

// The composition and command classifiers (concept v14 §H rows
// `composition` and `command`; notes/reads/2026-12-14-fact-composition-command-report.md
// §A.5, §B.4, §E).

func comp(b diagreport.Composition) *diagreport.Report {
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindComposition, Role: diagreport.RoleDevice, Start: reachT0, End: rt(time.Hour),
		Outcome: diagreport.OutcomeSucceeded, Composition: &b,
	}
}

// change is a change at reachT0 adding endpoint 5 with delivery d.
func change(d ...diagreport.FabricDelivery) diagreport.CompChange {
	return diagreport.CompChange{At: reachT0, Added: []uint16{5}, ConfigurationVersionBefore: 1, ConfigurationVersionAfter: 2, Delivery: d}
}

func delivered(fab uint8, at time.Time) diagreport.FabricDelivery {
	return diagreport.FabricDelivery{FabricIndex: fab, Subscriptions: 1, Wildcard: true, State: diagreport.DeliveryDelivered, Via: "report", At: at}
}

func compCases() []struct {
	name string
	r    *diagreport.Report
	want diagreport.Code
} {
	flaps := make([]diagreport.CompEvent, 0, 6)
	for i := range 6 {
		flaps = append(flaps, diagreport.CompEvent{At: rt(time.Duration(i) * time.Minute), Kind: diagreport.CompReachable, Endpoint: 5, OK: i%2 == 0})
	}
	return []struct {
		name string
		r    *diagreport.Report
		want diagreport.Code
	}{
		{"no subscription", comp(diagreport.Composition{Changes: []diagreport.CompChange{change(diagreport.FabricDelivery{FabricIndex: 1, State: diagreport.DeliveryNoSubscription})}}), diagreport.CodeCompositionNotDelivered},
		{"subscription ended undelivered", comp(diagreport.Composition{Changes: []diagreport.CompChange{change(diagreport.FabricDelivery{FabricIndex: 1, Subscriptions: 1, State: diagreport.DeliveryNotDelivered})}}), diagreport.CodeCompositionNotDelivered},
		{"delivered unused", comp(diagreport.Composition{Changes: []diagreport.CompChange{change(delivered(1, rt(time.Second)))}}), diagreport.CodeCompositionDeliveredUnused},
		{"delivered in use", comp(diagreport.Composition{
			Changes: []diagreport.CompChange{change(delivered(1, rt(time.Second)))},
			Uses:    []diagreport.EndpointUse{{Endpoint: 5, FabricIndex: 1, First: rt(time.Minute), Last: rt(time.Minute), Count: 1, Op: "invoke"}},
		}), diagreport.CodeCompositionInUse},
		{"stale endpoint", comp(diagreport.Composition{
			Changes: []diagreport.CompChange{{At: reachT0, Removed: []uint16{4}, Delivery: []diagreport.FabricDelivery{delivered(1, rt(time.Second))}}},
			Uses:    []diagreport.EndpointUse{{Endpoint: 4, FabricIndex: 1, Removed: true, First: rt(time.Minute), Last: rt(time.Minute), Count: 3, Op: "read"}},
		}), diagreport.CodeStaleEndpointUse},
		{"endpoint reused", comp(diagreport.Composition{Changes: []diagreport.CompChange{{
			At: reachT0, Changed: []uint16{5}, Identity: []diagreport.IdentityChange{{Endpoint: 5, Kind: diagreport.IdentityReused, Before: "lamp-a", After: "lamp-b"}},
			Delivery: []diagreport.FabricDelivery{delivered(1, rt(time.Second))},
		}}}), diagreport.CodeEndpointReused},
		{"unique id changed", comp(diagreport.Composition{Changes: []diagreport.CompChange{{
			At: reachT0, Identity: []diagreport.IdentityChange{{Endpoint: 5, Kind: diagreport.IdentityUniqueID, Before: "uid-1", After: "uid-2"}},
		}}}), diagreport.CodeUniqueIDChanged},
		{"stale name", comp(diagreport.Composition{Events: []diagreport.CompEvent{
			{At: rt(time.Minute), Kind: diagreport.CompLabelWritten, Endpoint: 5, FabricIndex: 2, Text: "Kitchen"},
			{At: rt(2 * time.Minute), Kind: diagreport.CompHostName, Endpoint: 5, Text: "Hallway"},
		}}), diagreport.CodeStaleName},
		{"reachable flapping", comp(diagreport.Composition{Events: flaps}), diagreport.CodeReachableFlapping},
	}
}

func TestClassifyComposition(t *testing.T) {
	covered := map[diagreport.Code]bool{}
	for _, c := range compCases() {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(c.r)
			if d.Code != c.want {
				t.Fatalf("code %q, want %q; evidence %q", d.Code, c.want, d.Evidence)
			}
			if d.Summary == "" || len(d.Evidence) == 0 || d.Responsibility == "" {
				t.Errorf("diagnosis %+v: want a summary, a responsibility and evidence", d)
			}
		})
		covered[c.want] = true
	}
	for _, code := range diagreport.CompositionCodes() {
		if !covered[code] {
			t.Errorf("code %q has no case", code)
		}
		if !slices.Contains(diagreport.Codes(diagreport.KindComposition), code) {
			t.Errorf("%q missing from Codes(composition)", code)
		}
	}
	for _, c := range []diagreport.Code{diagreport.CodeCompositionDeliveredUnused, diagreport.CodeStaleEndpointUse} {
		if !diagreport.Describe(c).Likely {
			t.Errorf("%q not marked likely (fact note §E.3: a closed controller's app is not visible)", c)
		}
	}
	// Quiet: a change still pending, no use expected yet, no fault.
	r := comp(diagreport.Composition{Changes: []diagreport.CompChange{change(diagreport.FabricDelivery{FabricIndex: 1, Subscriptions: 1, State: diagreport.DeliveryPending})}})
	if d := diagreport.Classify(r); d.Code != "" || len(d.Evidence) == 0 {
		t.Errorf("pending change: %+v, want no code with evidence", d)
	}
	// A delivery within the grace is not yet "unused".
	r = comp(diagreport.Composition{Changes: []diagreport.CompChange{change(delivered(1, rt(time.Hour-time.Minute)))}})
	if d := diagreport.Classify(r); d.Code != "" {
		t.Errorf("fresh delivery: %q, want none", d.Code)
	}
	// Five transitions are no flapping.
	r = comp(diagreport.Composition{Events: compCases()[8].r.Composition.Events[:5]})
	if d := diagreport.Classify(r); d.Code != "" {
		t.Errorf("five transitions: %q, want none", d.Code)
	}
}

func cmdReport(b diagreport.CommandRecord) *diagreport.Report {
	if b.BudgetMS == 0 {
		b.BudgetMS = 16000
	}
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindCommand, Role: diagreport.RoleDevice, Start: reachT0, End: rt(time.Hour),
		Outcome: diagreport.OutcomeFailed, Command: &b,
	}
}

func entry(op string, status uint8, origin string) diagreport.CommandEntry {
	return diagreport.CommandEntry{At: rt(time.Minute), Op: op, Cluster: 6, Element: 1, FabricIndex: 1, Status: status, Origin: origin}
}

func cmdCases() []struct {
	name string
	e    diagreport.CommandEntry
	want diagreport.Code
} {
	no := false
	with := func(e diagreport.CommandEntry, f func(*diagreport.CommandEntry)) diagreport.CommandEntry {
		f(&e)
		return e
	}
	return []struct {
		name string
		e    diagreport.CommandEntry
		want diagreport.Code
	}{
		{"acl", entry("invoke", 0x7e, diagreport.OriginACL), diagreport.CodeACLDenied},
		{"timed required", entry("invoke", 0xc6, diagreport.OriginTimed), diagreport.CodeTimedRequired},
		{"timed mismatch", entry("write", 0xc9, diagreport.OriginTimed), diagreport.CodeTimedMismatch},
		{"timed expired", with(entry("invoke", 0x94, diagreport.OriginTimed), func(e *diagreport.CommandEntry) { e.Whole, e.LateByMS = true, 120 }), diagreport.CodeTimedExpired},
		{"path", entry("invoke", 0x81, diagreport.OriginPath), diagreport.CodePathUnknown},
		{"not writable", entry("write", 0x88, diagreport.OriginPath), diagreport.CodeNotWritable},
		{"payload", entry("invoke", 0x85, diagreport.OriginValidation), diagreport.CodePayloadInvalid},
		{"constraint", entry("write", 0x87, diagreport.OriginValidation), diagreport.CodeConstraintRefused},
		{"data version", entry("write", 0x92, diagreport.OriginMessage), diagreport.CodeDataVersionMismatch},
		{"busy", entry("write", 0x9c, diagreport.OriginMessage), diagreport.CodeWriteBusy},
		{"no accessing fabric", entry("invoke", 0x7e, diagreport.OriginMessage), diagreport.CodeNoAccessingFabric},
		{"transport", entry("invoke", 0xd1, diagreport.OriginMessage), diagreport.CodeTransportUnsupported},
		{"interaction busy", with(entry("invoke", 0x9c, diagreport.OriginMessage), func(e *diagreport.CommandEntry) { e.Whole = true }), diagreport.CodeInteractionBusy},
		{"server busy on invoke", entry("invoke", 0x9c, diagreport.OriginServer), diagreport.CodeServerRefused},
		{"server busy on write", entry("write", 0x9c, diagreport.OriginServer), diagreport.CodeWriteBusy},
		{"unrecorded transport", entry("invoke", 0xd1, ""), diagreport.CodeTransportUnsupported},
		{"server", entry("invoke", 0x01, diagreport.OriginServer), diagreport.CodeServerRefused},
		{"host refused", entry("invoke", 0x9c, diagreport.OriginHost), diagreport.CodeHostRefused},
		{"host error", with(entry("invoke", 0x01, diagreport.OriginHost), func(e *diagreport.CommandEntry) { e.HostError = true }), diagreport.CodeHostError},
		{"host slow", with(entry("invoke", 0, ""), func(e *diagreport.CommandEntry) { e.HandlerMS = 20000 }), diagreport.CodeHostSlow},
		{"not applied", with(entry("invoke", 0, ""), func(e *diagreport.CommandEntry) {
			e.Target = &diagreport.CommandTarget{Cluster: 6, Before: "false", Expect: "true", After: "false", Applied: diagreport.AppliedNo}
		}), diagreport.CodeAcceptedNotApplied},
		{"reverted", with(entry("invoke", 0, ""), func(e *diagreport.CommandEntry) {
			e.Target = &diagreport.CommandTarget{Cluster: 6, Before: "false", Expect: "true", After: "false", Changed: true, Applied: diagreport.AppliedReverted}
		}), diagreport.CodeAcceptedThenReverted},
		{"unreachable", with(entry("invoke", 0x01, diagreport.OriginHost), func(e *diagreport.CommandEntry) { e.HostError, e.Reachable = true, &no }), diagreport.CodeDeviceUnreachableCommand},
	}
}

func TestClassifyCommand(t *testing.T) {
	covered := map[diagreport.Code]bool{}
	for _, c := range cmdCases() {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(cmdReport(diagreport.CommandRecord{Endpoint: 3, Entries: []diagreport.CommandEntry{c.e}}))
			if d.Code != c.want {
				t.Fatalf("code %q, want %q; evidence %q", d.Code, c.want, d.Evidence)
			}
			if d.Summary == "" || len(d.Evidence) == 0 || d.Responsibility == "" {
				t.Errorf("diagnosis %+v: want a summary, a responsibility and evidence", d)
			}
		})
		covered[c.want] = true
	}
	// request-not-received: a window asked about with no request in it.
	d := diagreport.Classify(cmdReport(diagreport.CommandRecord{Endpoint: 3, Since: rt(time.Minute)}))
	if d.Code != diagreport.CodeRequestNotReceived || !d.Likely {
		t.Errorf("empty window: %+v, want likely request-not-received", d)
	}
	covered[diagreport.CodeRequestNotReceived] = true
	for _, code := range diagreport.CommandCodes() {
		if !covered[code] {
			t.Errorf("code %q has no case", code)
		}
		if !slices.Contains(diagreport.Codes(diagreport.KindCommand), code) {
			t.Errorf("%q missing from Codes(command)", code)
		}
	}
	// The same status from two layers is two verdicts (fact note §B.1).
	server := diagreport.Classify(cmdReport(diagreport.CommandRecord{Entries: []diagreport.CommandEntry{entry("invoke", 0x9c, diagreport.OriginServer)}}))
	host := diagreport.Classify(cmdReport(diagreport.CommandRecord{Entries: []diagreport.CommandEntry{entry("invoke", 0x9c, diagreport.OriginHost)}}))
	if server.Code == host.Code {
		t.Errorf("BUSY from the server and from the host both %q", server.Code)
	}
	// ACCESS_RESTRICTED names the restriction list first.
	ar := diagreport.Classify(cmdReport(diagreport.CommandRecord{Entries: []diagreport.CommandEntry{entry("invoke", 0x9d, diagreport.OriginACL)}}))
	if ar.Code != diagreport.CodeACLDenied || len(ar.Steps) == 0 || ar.Steps[0].ID != "access-restricted" {
		t.Errorf("restricted: %+v, want acl-denied led by access-restricted", ar)
	}
	// Accepted and applied is nothing to diagnose.
	ok := entry("invoke", 0, "")
	ok.Target = &diagreport.CommandTarget{Before: "false", Expect: "true", After: "true", Changed: true, Applied: diagreport.AppliedYes}
	if d := diagreport.Classify(cmdReport(diagreport.CommandRecord{Entries: []diagreport.CommandEntry{ok}})); d.Code != "" {
		t.Errorf("applied: %q, want none", d.Code)
	}
}

// TestCommandAndCompositionPublicLeakNothing holds the public variant of
// both bodies free of node ids, host keys, UniqueIDs, names, payload
// values and handler texts — in the JSON, the Markdown and the evidence.
func TestCommandAndCompositionPublicLeakNothing(t *testing.T) {
	const (
		subject = "000000000001B669"
		key     = "ccu:LEQ0123456:1"
		uid     = "uid-9f8e7d6c5b4a"
		label   = "Front door lock"
		pin     = "135792468"
		text    = "lock refused: " + label
	)
	c := comp(diagreport.Composition{
		Endpoints: []diagreport.CompEndpoint{{Endpoint: 5, Key: key, UniqueID: uid, NodeLabel: label}},
		Changes: []diagreport.CompChange{{
			At: reachT0, Identity: []diagreport.IdentityChange{{Endpoint: 5, Kind: diagreport.IdentityUniqueID, Before: uid, After: uid + "x"}},
			After: []diagreport.CompEndpoint{{Endpoint: 5, Key: key, UniqueID: uid, NodeLabel: label}},
		}},
		Events: []diagreport.CompEvent{{At: rt(time.Minute), Kind: diagreport.CompHostName, Endpoint: 5, Text: label}},
	})
	e := entry("invoke", 0x01, diagreport.OriginHost)
	e.HostError, e.Subject, e.Text = true, subject, text
	e.Request = &diagreport.PayloadSummary{Fields: []string{"PINCode"}, Size: 12, Hash: "0011223344556677", Value: `{"PINCode":"` + pin + `"}`}
	e.Target = &diagreport.CommandTarget{Before: "false", Expect: "true", After: "false", Applied: diagreport.AppliedNo}
	m := cmdReport(diagreport.CommandRecord{Endpoint: 5, Entries: []diagreport.CommandEntry{e}})
	for _, r := range []*diagreport.Report{c, m} {
		r.Salt = []byte("0123456789abcdef")
		r.Diagnosis = diagreport.Classify(r)
		pub := r.Public()
		raw, err := json.Marshal(pub)
		if err != nil {
			t.Fatal(err)
		}
		md := pub.Markdown(diagreport.Public)
		for _, secret := range []string{subject, key, uid, label, pin, "0011223344556677", "lock refused"} {
			if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(secret)) {
				t.Errorf("%s: public JSON holds %q", r.Kind, secret)
			}
			if strings.Contains(strings.ToLower(md), strings.ToLower(secret)) {
				t.Errorf("%s: public Markdown holds %q", r.Kind, secret)
			}
		}
	}
	pub := m.Public().Command.Entries[0]
	if pub.Request == nil || pub.Request.Size != 12 || !slices.Equal(pub.Request.Fields, []string{"PINCode"}) || pub.Request.Hash == "" {
		t.Errorf("public payload %+v: want field names, size and a hash", pub.Request)
	}
	if pub.Target.Before == pub.Target.Expect || pub.Target.Before != pub.Target.After {
		t.Errorf("public target %+v: want same/different kept readable", pub.Target)
	}
	if md := m.Markdown(diagreport.Full); !strings.Contains(md, "Commands of endpoint 5") {
		t.Error("full Markdown lacks the command section")
	}
	if md := c.Markdown(diagreport.Full); !strings.Contains(md, "### Composition") {
		t.Error("full Markdown lacks the composition section")
	}
}
