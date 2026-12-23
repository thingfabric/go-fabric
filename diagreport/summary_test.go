// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
)

const summaryNodeID = "00000000DEADBEEF"

// summaryReports is one report of every kind, its body naming what the
// summary's Subject and Trigger take.
func summaryReports() map[string]*diagreport.Report {
	base := func(kind diagreport.Kind) *diagreport.Report {
		return &diagreport.Report{Schema: diagreport.SchemaID, Kind: kind, ID: "r-" + string(kind), Salt: []byte("0123456789abcdef")}
	}
	pairing := base(diagreport.KindPairing)
	pairing.Pairing = &diagreport.Pairing{Input: diagreport.Input{VendorID: u16(0xFFF1), ProductID: u16(0x8000)}}
	commissionee := base(diagreport.KindPairing)
	commissionee.Role = diagreport.RoleDevice
	commissionee.Commissionee = &diagreport.Commissionee{}
	reach := base(diagreport.KindReachability)
	reach.Reachability = &diagreport.Reachability{Trigger: diagreport.TriggerOffline, NodeID: summaryNodeID, Node: "kitchen", FabricIndex: 2}
	comp := base(diagreport.KindComposition)
	comp.Composition = &diagreport.Composition{Trigger: diagreport.TriggerOnDemand}
	cmd := base(diagreport.KindCommand)
	cmd.Command = &diagreport.CommandRecord{Trigger: diagreport.TriggerHostFailure, Endpoint: 0}
	ota := base(diagreport.KindOTA)
	ota.OTA = &diagreport.OTARecord{Trigger: diagreport.TriggerUpdateEnded, Peer: summaryNodeID, FabricIndex: 1, VendorID: u16(0xFFF1), ProductID: u16(0x8001)}
	camera := base(diagreport.KindCamera)
	camera.Camera = &diagreport.CameraSession{Trigger: diagreport.TriggerStartFailed, Node: summaryNodeID, Endpoint: 1}
	startup := base(diagreport.KindStartup)
	startup.Startup = &diagreport.Startup{Trigger: diagreport.TriggerSelfTest}
	return map[string]*diagreport.Report{
		"pairing": pairing, "commissionee": commissionee, "reachability": reach, "composition": comp,
		"command": cmd, "ota": ota, "camera": camera, "startup": startup,
	}
}

func TestSummarySubjectAndTriggerPerKind(t *testing.T) {
	want := map[string]struct {
		trigger string
		subject *diagreport.Subject
	}{
		"pairing":      {},
		"commissionee": {},
		"reachability": {diagreport.TriggerOffline, &diagreport.Subject{NodeID: summaryNodeID, Node: "kitchen", FabricIndex: 2}},
		"composition":  {trigger: diagreport.TriggerOnDemand},
		"command":      {diagreport.TriggerHostFailure, &diagreport.Subject{Endpoint: u16(0)}},
		"ota":          {diagreport.TriggerUpdateEnded, &diagreport.Subject{NodeID: summaryNodeID, FabricIndex: 1}},
		"camera":       {diagreport.TriggerStartFailed, &diagreport.Subject{NodeID: summaryNodeID, Endpoint: u16(1)}},
		"startup":      {trigger: diagreport.TriggerSelfTest},
	}
	for name, r := range summaryReports() {
		s := r.Summary()
		w := want[name]
		if s.Trigger != w.trigger {
			t.Errorf("%s: trigger %q, want %q", name, s.Trigger, w.trigger)
		}
		gotJSON, _ := json.Marshal(s.Subject)
		wantJSON, _ := json.Marshal(w.subject)
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Errorf("%s: subject %s, want %s", name, gotJSON, wantJSON)
		}
	}
	// The JSON names, and an endpoint 0 that stays.
	b, _ := json.Marshal(summaryReports()["command"].Summary())
	if !strings.Contains(string(b), `"subject":{"endpoint":0}`) || !strings.Contains(string(b), `"trigger":"host-failure"`) {
		t.Fatalf("command summary JSON %s", b)
	}
	b, _ = json.Marshal(summaryReports()["reachability"].Summary())
	if !strings.Contains(string(b), `"subject":{"node_id":"00000000DEADBEEF","node":"kitchen","fabric_index":2}`) {
		t.Fatalf("reachability summary JSON %s", b)
	}
	b, _ = json.Marshal(summaryReports()["startup"].Summary())
	if strings.Contains(string(b), `"subject"`) {
		t.Fatalf("startup summary JSON names a subject: %s", b)
	}
	// A body without an identifier gives no subject.
	empty := &diagreport.Report{Kind: diagreport.KindReachability, Reachability: &diagreport.Reachability{Trigger: diagreport.TriggerOnDemand}}
	if s := empty.Summary(); s.Subject != nil {
		t.Fatalf("empty reachability subject %+v", s.Subject)
	}
}

// TestSummaryOfPublicVariantLeaksNoNodeID holds the summary of a public
// report to the public body: the node id is the body's hash, never the
// value.
func TestSummaryOfPublicVariantLeaksNoNodeID(t *testing.T) {
	for name, r := range summaryReports() {
		pub := r.Public()
		s := pub.Summary()
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(b)), strings.ToLower(summaryNodeID)) {
			t.Errorf("%s: public summary leaks the node id: %s", name, b)
		}
		var body string
		switch {
		case pub.Reachability != nil:
			body = pub.Reachability.NodeID
		case pub.OTA != nil:
			body = pub.OTA.Peer
		case pub.Camera != nil:
			body = pub.Camera.Node
		default:
			continue
		}
		if s.Subject == nil || s.Subject.NodeID != body || !strings.HasPrefix(body, "node-") {
			t.Errorf("%s: public subject %+v, body node id %q", name, s.Subject, body)
		}
	}
}
