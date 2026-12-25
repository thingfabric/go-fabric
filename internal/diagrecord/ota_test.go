// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package diagrecord

import (
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// otaClock is a book's clock a test advances.
type otaClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *otaClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *otaClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestBook(side string) (*OTABook, *otaClock, *[]OTAKey) {
	clk := &otaClock{t: time.Date(2026, time.December, 15, 8, 0, 0, 0, time.UTC)}
	var ended []OTAKey
	return NewOTABook(side, clk.now, func(k OTAKey) { ended = append(ended, k) }), clk, &ended
}

// The requestor side: each signal sequence the cluster/core requestor
// emits for a case, read back as the classifier's verdict.
func TestOTABookRequestorCases(t *testing.T) {
	transition := func(from, to uint8, reason string) pairsignal.Event {
		return pairsignal.Event{Kind: pairsignal.OTAState, From: from, To: to, Cause: reason}
	}
	answered := func(status uint8) pairsignal.Event {
		return pairsignal.Event{Kind: pairsignal.OTARequestorQuery, FabricIndex: 1, PeerNodeID: 0x10, HasStatus: true, Status: status, Version: 1, TargetVersion: 2}
	}
	for _, c := range []struct {
		name  string
		steps []pairsignal.Event
		want  diagreport.Code
		ended bool
	}{
		{"provider unreachable", []pairsignal.Event{
			transition(1, 2, "success"),
			{Kind: pairsignal.OTARequestorQuery, FabricIndex: 1, PeerNodeID: 0x10, Cause: diagreport.ReasonProviderUnreachable, Version: 1, DebugText: "no route"},
			transition(2, 1, "success"),
		}, diagreport.CodeOTAProviderUnreachable, true},
		{"consent impossible", []pairsignal.Event{
			transition(1, 2, "success"), answered(0),
			{Kind: pairsignal.OTARequestorEvent, Cause: diagreport.ReasonConsentImpossible, Version: 2},
			transition(2, 1, "success"),
		}, diagreport.CodeOTAConsentMissing, true},
		{"download stalled", []pairsignal.Event{
			transition(1, 2, "success"), answered(0), transition(2, 4, "success"),
			{Kind: pairsignal.OTADownload, Count: 3, Cause: "timeout", Bytes: 8192, DebugText: "bdx: no message from the peer before the receive's own timeout"},
			{Kind: pairsignal.OTARequestorEvent, Cause: "download-error", Version: 2, Bytes: 8192},
			transition(4, 1, "failure"),
		}, diagreport.CodeOTADownloadStalled, true},
		{"image invalid", []pairsignal.Event{
			transition(1, 2, "success"), answered(0), transition(2, 4, "success"),
			{Kind: pairsignal.OTADownload, Count: 1, Cause: "finished"},
			{Kind: pairsignal.OTARequestorEvent, Cause: "image-invalid", DebugText: "version 3 does not match expected 2"},
			transition(4, 1, "failure"),
		}, diagreport.CodeOTAImageRejected, true},
		{"version unchanged after apply", []pairsignal.Event{
			{Kind: pairsignal.OTARequestorEvent, Cause: "apply-failed-startup", Version: 1, TargetVersion: 2},
		}, diagreport.CodeOTAAppliedVersionUnchanged, true},
		{"applied", []pairsignal.Event{
			{Kind: pairsignal.OTARequestorEvent, Cause: "version-applied", Version: 2, TargetVersion: 2},
		}, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, clk, ended := newTestBook(diagreport.OTASideRequestor)
			for _, e := range c.steps {
				clk.add(time.Second)
				b.Sink(e)
			}
			if got := len(*ended) > 0; got != c.ended {
				t.Fatalf("ended %v, want %v", got, c.ended)
			}
			r := b.Report(OTAKey{}, diagreport.RoleDevice, diagreport.TriggerUpdateEnded, nil, nil, nil)
			if r == nil {
				t.Fatal("no report")
			}
			if r.Diagnosis.Code != c.want {
				t.Errorf("code %q, want %q; evidence %q", r.Diagnosis.Code, c.want, r.Diagnosis.Evidence)
			}
			if c.want != "" && r.Outcome != diagreport.OutcomeFailed {
				t.Errorf("outcome %s", r.Outcome)
			}
			if b.Has(OTAKey{}) {
				t.Error("the record outlived its report")
			}
		})
	}
	// The download error keeps the bytes the session counted, as matter.js's
	// does (bytesTransferred, OtaSoftwareUpdateRequestorServer.ts:1022-1025 at
	// effbe2151).
	b, _, _ := newTestBook(diagreport.OTASideRequestor)
	b.Sink(pairsignal.Event{Kind: pairsignal.OTARequestorEvent, Cause: "download-error", Version: 2, Bytes: 4096})
	rec, _, _ := b.Snapshot(OTAKey{}, nil, nil)
	if e := rec.Events[0]; e.Bytes == nil || *e.Bytes != 4096 {
		t.Errorf("download error %+v", e)
	}
}

// A no-image cycle is no attempt: it ends nothing and keeps only its
// newest query, so the next attempt's report does not carry a day of
// periodic queries.
func TestOTABookNoImageCycleTrims(t *testing.T) {
	b, clk, ended := newTestBook(diagreport.OTASideRequestor)
	for range 5 {
		clk.add(24 * time.Hour)
		b.Sink(pairsignal.Event{Kind: pairsignal.OTAState, From: 1, To: 2})
		b.Sink(pairsignal.Event{Kind: pairsignal.OTARequestorQuery, PeerNodeID: 0x10, FabricIndex: 1, HasStatus: true, Status: 2, Version: 1})
		b.Sink(pairsignal.Event{Kind: pairsignal.OTAState, From: 2, To: 1})
	}
	if len(*ended) != 0 {
		t.Fatalf("a no-image cycle ended %d attempts", len(*ended))
	}
	rec, _, _ := b.Snapshot(OTAKey{}, nil, nil)
	if len(rec.Queries) != 1 || len(rec.States) != 0 {
		t.Errorf("record after five cycles: %d queries, %d states", len(rec.Queries), len(rec.States))
	}
}

// The provider side keeps each requestor apart, takes the manager's
// reason for an answer of no image, ends an attempt on its status only,
// and forgets a removed fabric.
func TestOTABookProviderPeersApart(t *testing.T) {
	b, clk, ended := newTestBook(diagreport.OTASideProvider)
	a, z := OTAKey{Fabric: 1, Node: 0xA}, OTAKey{Fabric: 2, Node: 0xA}
	vid, pid := uint16(0xFFF1), uint16(0x8001)
	b.Sink(pairsignal.Event{Kind: pairsignal.OTALookup, VendorID: vid, ProductID: pid, Version: 1, Cause: "timeout", Duration: 5 * time.Second, Bound: 5 * time.Second, DebugText: "context deadline exceeded"})
	b.Sink(pairsignal.Event{Kind: pairsignal.OTAReason, Cause: pairsignal.OTANoConsent, FabricIndex: 1, PeerNodeID: 0xA})
	b.Sink(pairsignal.Event{Kind: pairsignal.OTAQuery, FabricIndex: 1, PeerNodeID: 0xA, HasStatus: true, Status: 2, Cause: diagreport.ReasonNoImage, Version: 1, VendorID: vid, ProductID: pid})
	b.Sink(pairsignal.Event{Kind: pairsignal.OTAQuery, FabricIndex: 2, PeerNodeID: 0xA, HasStatus: true, Status: 2, Cause: diagreport.ReasonNoImage, Version: 1, VendorID: vid, ProductID: pid})
	ra := b.Report(a, diagreport.RoleController, diagreport.TriggerOnDemand, nil, nil, nil)
	rz := b.Report(z, diagreport.RoleController, diagreport.TriggerOnDemand, nil, nil, nil)
	if ra.Diagnosis.Code != diagreport.CodeOTAConsentMissing {
		t.Errorf("fabric 1: %q, want consent missing", ra.Diagnosis.Code)
	}
	if rz.Diagnosis.Code != diagreport.CodeOTADCLUnreachable || len(rz.OTA.Lookups) != 1 {
		t.Errorf("fabric 2: %q with %d lookups, want the ledger unreachable", rz.Diagnosis.Code, len(rz.OTA.Lookups))
	} else if rz.OTA.Lookups[0].BoundMS != 5000 {
		t.Errorf("lookup bound %d ms, want the signal's 5000", rz.OTA.Lookups[0].BoundMS)
	}
	if ra.OTA.Consent != "none" || rz.OTA.Consent != "" {
		t.Errorf("consent: %q and %q", ra.OTA.Consent, rz.OTA.Consent)
	}
	clk.add(time.Minute)
	b.Status(a, core.OTAUpdateDownloading, 2)
	if len(*ended) != 0 {
		t.Fatal("a running status ended the attempt")
	}
	b.Status(a, core.OTAUpdateCancelled, 2)
	if len(*ended) != 1 || (*ended)[0] != a {
		t.Fatalf("ended %v", *ended)
	}
	b.Forget(2)
	if b.Has(z) || !b.Has(a) {
		t.Error("Forget dropped the wrong fabric")
	}
}

// TestOTAImageURIKeepsNoCredential: a signed download URL keeps its
// scheme, host and path; its user info, query and fragment are never
// recorded, in either variant.
func TestOTAImageURIKeepsNoCredential(t *testing.T) {
	for raw, want := range map[string]string{
		"https://user:pa55@cdn.example.org/fw/v2.bin?X-Amz-Signature=deadbeef&X-Amz-Credential=AKIA#frag": "https://cdn.example.org/fw/v2.bin",
		"bdx://000000000001B669/ota/img.ota": "bdx://000000000001B669/ota/img.ota",
		"https://cdn.example.org/fw?":        "https://cdn.example.org/fw",
		"https://bad host/%zz?sig=1":         "https:",
	} {
		if got := imageURI(raw); got != want {
			t.Errorf("imageURI(%q) = %q, want %q", raw, got, want)
		}
	}
	b := NewOTABook(diagreport.OTASideRequestor, time.Now, nil)
	b.Sink(pairsignal.Event{
		Kind: pairsignal.OTARequestorQuery, PeerNodeID: 1, FabricIndex: 1, Status: 0, HasStatus: true,
		URI: "https://u:secret@cdn.example.org/fw.bin?sig=topsecret", Version: 1,
	})
	r := b.Report(OTAKey{}, diagreport.RoleDevice, diagreport.TriggerOnDemand, nil, nil, nil)
	if r == nil || strings.Contains(r.OTA.ImageURI, "secret") || r.OTA.ImageURI != "https://cdn.example.org/fw.bin" {
		t.Errorf("recorded image URI %+v", r)
	}
}

// TestOTABookRequestorForgetsItsProviderFabric: the requestor's one
// record names its provider's fabric in the record, not in its key; a
// removed fabric drops it, another fabric's removal keeps it.
func TestOTABookRequestorForgetsItsProviderFabric(t *testing.T) {
	b := NewOTABook(diagreport.OTASideRequestor, time.Now, nil)
	b.Sink(pairsignal.Event{Kind: pairsignal.OTARequestorQuery, PeerNodeID: 0x55, FabricIndex: 2, HasStatus: true, Status: 2, Version: 1})
	b.Forget(3)
	if !b.Has(OTAKey{}) {
		t.Fatal("another fabric's removal dropped the record")
	}
	if r := b.Report(OTAKey{}, diagreport.RoleDevice, diagreport.TriggerOnDemand, nil, nil, nil); r == nil || r.OTA.FabricIndex != 2 {
		t.Fatalf("report %+v: want the provider's fabric", r)
	}
	b.Forget(2)
	if b.Has(OTAKey{}) {
		t.Error("the provider's fabric's removal kept the record")
	}
}

// TestOTABookUnknownRequestorCause: a refusal of the requestor's is the reason of
// its last query, spelled as the report spells it; an event the book does not know is
// kept and leaves the reason alone.
func TestOTABookUnknownRequestorCause(t *testing.T) {
	t.Parallel()
	for cause, want := range map[string]string{
		pairsignal.OTARefusedProtocol:   diagreport.ReasonProtocolRemoved,
		pairsignal.OTARefusedIncomplete: diagreport.ReasonResponseIncomplete,
		pairsignal.OTARefusedURINode:    diagreport.ReasonURINodeMismatch,
		pairsignal.OTARefusedVersion:    diagreport.ReasonVersionNotNewer,
		pairsignal.OTARefusedNoConsent:  diagreport.ReasonConsentImpossible,
		"something-new":                 "before",
	} {
		p := NewOTABook(diagreport.OTASideRequestor, time.Now, nil).peerLocked(OTAKey{}, time.Now())
		p.queries.Add(diagreport.OTAQuery{Reason: "before"})
		p.requestorEvent(pairsignal.Event{Kind: pairsignal.OTARequestorEvent, Cause: cause})
		if got := p.queries.Items()[0].Reason; got != want {
			t.Errorf("after %q the query's reason is %q, want %q", cause, got, want)
		}
		if ev := p.events.Items(); len(ev) != 1 || ev[0].Kind != cause {
			t.Errorf("events %+v, want %q", ev, cause)
		}
	}
	if pairsignal.OTAProviderUnreachable != diagreport.ReasonProviderUnreachable {
		t.Error("the requestor and the report spell an unreachable provider differently")
	}
}

// TestOTABookBoundsProducts: a book keeps the lookups of otaProducts products
// and drops the product first looked up longest ago, whether or not it was
// looked up again since.
func TestOTABookBoundsProducts(t *testing.T) {
	b, _, _ := newTestBook(diagreport.OTASideProvider)
	vid := uint16(0xFFF1)
	k := OTAKey{Fabric: 1, Node: 0xA}
	b.Sink(pairsignal.Event{Kind: pairsignal.OTAQuery, FabricIndex: 1, PeerNodeID: 0xA})
	lookUp := func(pid uint16) { b.Sink(pairsignal.Event{Kind: pairsignal.OTALookup, VendorID: vid, ProductID: pid}) }
	kept := func(pid uint16) int {
		rec, _, _ := b.Snapshot(k, &vid, &pid)
		return len(rec.Lookups)
	}
	for pid := range uint16(otaProducts) {
		lookUp(pid)
	}
	lookUp(0)
	if n, m := kept(0), kept(1); n != 2 || m != 1 {
		t.Fatalf("a full book keeps %d lookups of the first product and %d of the second, want 2 and 1", n, m)
	}
	lookUp(otaProducts)
	if n, m, l := kept(0), kept(1), kept(otaProducts); n != 0 || m != 1 || l != 1 {
		t.Fatalf("past its bound the book keeps %d lookups of the first product, %d of the second, %d of the new one; want 0, 1 and 1", n, m, l)
	}
}
