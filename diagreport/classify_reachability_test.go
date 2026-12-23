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

// reachT0 is the record's start in the table below.
var reachT0 = time.Date(2026, time.December, 14, 10, 0, 0, 0, time.UTC)

// rt is reachT0 plus d.
func rt(d time.Duration) time.Time { return reachT0.Add(d) }

// reach is a reachability report of role over body b, ending an hour
// after reachT0, on a host with IPv6.
func reach(role diagreport.Role, b diagreport.Reachability, findings ...diagreport.Finding) *diagreport.Report {
	if b.Started.IsZero() {
		b.Started = reachT0
	}
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindReachability, Role: role, Start: reachT0, End: rt(time.Hour),
		Outcome: diagreport.OutcomeFailed, Reachability: &b, Findings: findings,
		Environment: diagreport.Environment{IPv6: true, Multicast: true, Interfaces: []diagreport.Interface{{Name: "eth0", Up: true, Multicast: true}}},
		Fabrics:     []diagreport.Fabric{{Index: 1, AdminVendorID: 0x1349, Ecosystem: diagreport.EcosystemOf(0x1349)}, {Index: 2, AdminVendorID: 0x6006, Ecosystem: diagreport.EcosystemOf(0x6006)}},
	}
}

func failedProbe(probe string) diagreport.Finding { return diagreport.Finding{Probe: probe} }

func sc(code uint16) *diagreport.StatusReport {
	return &diagreport.StatusReport{General: 1, Code: code}
}

// nodeBody is fabric 1's record with a subscription that ended at +10m
// for reason.
func nodeBody(reason string, extra ...diagreport.ReachEvent) diagreport.Reachability {
	es := make([]diagreport.ReachEvent, 0, 4+len(extra))
	es = append(es, []diagreport.ReachEvent{
		{At: rt(0), Kind: diagreport.ReachStarted},
		{At: rt(time.Minute), Kind: diagreport.ReachSessionOpened, FabricIndex: 1, Session: 7},
		{At: rt(time.Minute), Kind: diagreport.ReachSubscriptionEstablished, FabricIndex: 1, Session: 7, Subscription: 9},
		{At: rt(10 * time.Minute), Kind: diagreport.ReachSubscriptionEnded, FabricIndex: 1, Session: 7, Subscription: 9, Reason: reason},
	}...)
	es = append(es, extra...)
	slices.SortStableFunc(es, func(a, b diagreport.ReachEvent) int { return a.At.Compare(b.At) })
	return diagreport.Reachability{FabricIndex: 1, FabricPresent: true, QueriesObservable: true, Events: es}
}

// reachCases is a case per reachability code of both roles.
func reachCases() []struct {
	name string
	r    *diagreport.Report
	want diagreport.Code
} {
	dev, ctl := diagreport.RoleDevice, diagreport.RoleController
	noV6 := reach(dev, nodeBody(diagreport.EndSessionClosed))
	noV6.Environment.IPv6 = false
	ctlNoV6 := reach(ctl, diagreport.Reachability{State: "reconnecting"})
	ctlNoV6.Environment.IPv6 = false
	vendor := uint16(0x6006)
	churn := nodeBody("")
	for i := range 3 {
		churn.Events = append(churn.Events, diagreport.ReachEvent{At: rt(55*time.Minute + time.Duration(i)*time.Second), Kind: diagreport.ReachSessionClosed, FabricIndex: 1, Reason: diagreport.CloseEvictedPerPeer})
	}
	churn.Reachable = true
	return []struct {
		name string
		r    *diagreport.Report
		want diagreport.Code
	}{
		// The device side.
		{"removed by other admin", reach(dev, diagreport.Reachability{FabricIndex: 1, Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachFabricRemoved, FabricIndex: 1, AccessingFabric: 2, VendorID: &vendor, Reason: "command"}}}), diagreport.CodeFabricRemoved},
		{"rolled back", reach(dev, diagreport.Reachability{FabricIndex: 1, Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachFabricRolledBack, FabricIndex: 1}}}), diagreport.CodeFabricRolledBack},
		{"noc updated", reach(dev, nodeBody(diagreport.EndSessionClosed, diagreport.ReachEvent{At: rt(10 * time.Minute), Kind: diagreport.ReachSessionClosed, FabricIndex: 1, Session: 7, Reason: diagreport.CloseNOCUpdated})), diagreport.CodeFabricNOCUpdated},
		{"sigma1 unknown fabric", reach(dev, nodeBody(diagreport.EndSessionClosed, diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(1)})), diagreport.CodeSigma1UnknownFabric},
		{"case rejected by us", reach(dev, nodeBody(diagreport.EndSessionClosed, diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(2), Text: "certificate expired"})), diagreport.CodeCASERejectedByUs},
		{"controller silent", reach(dev, nodeBody(diagreport.EndReportUnacknowledged)), diagreport.CodeControllerSilent},
		{"resolving not connecting", reach(dev, nodeBody(diagreport.EndReportUnacknowledged,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachDNSSDQuery, FabricIndex: 1},
			diagreport.ReachEvent{At: rt(30 * time.Minute), Kind: diagreport.ReachDNSSDQuery, FabricIndex: 1})), diagreport.CodeControllerResolvingNotConnecting},
		{"handshake not completing", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachSigma1},
			diagreport.ReachEvent{At: rt(21 * time.Minute), Kind: diagreport.ReachSigma1})), diagreport.CodeHandshakeNotCompleting},
		{"session churn", reach(dev, churn), diagreport.CodeControllerSessionChurn},
		{"session evicted", reach(dev, nodeBody(diagreport.EndSessionClosed, diagreport.ReachEvent{At: rt(10 * time.Minute), Kind: diagreport.ReachSessionClosed, FabricIndex: 1, Session: 7, Reason: diagreport.CloseEvictedTableFull})), diagreport.CodeSessionEvicted},
		{"node restarted", reach(dev, diagreport.Reachability{FabricIndex: 1, FabricPresent: true, Events: []diagreport.ReachEvent{{At: rt(0), Kind: diagreport.ReachStarted}}}), diagreport.CodeNodeRestarted},
		{"refused by peer", reach(dev, nodeBody(diagreport.EndPeerRefused)), diagreport.CodeSubscriptionRefusedByPeer},
		{"announce missing", reach(dev, nodeBody(diagreport.EndSessionClosed, diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachAddressChange, Interface: "eth0", Reason: string(diagreport.ChangeGained)})), diagreport.CodeMDNSAnnounceMissing},
		{"send failed", reach(dev, nodeBody(diagreport.EndSessionClosed, diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachDNSSDAnnounce, FabricIndex: 1, Interface: "eth0", Reach: "failed"})), diagreport.CodeMDNSSendFailed},
		{"self unresolvable", reach(dev, nodeBody(diagreport.EndSessionClosed), failedProbe(diagreport.ProbeOwnRecord)), diagreport.CodeMDNSSelfUnresolvable},
		{"device no ipv6", noV6, diagreport.CodeHostNoIPv6},
		// The controller side.
		{"left fabric", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachPeerEvent, Reason: "leave", OK: true}}}), diagreport.CodePeerLeftFabric},
		{"not on fabric", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(1)}}}), diagreport.CodePeerNotOnFabric},
		{"peer closed session", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachPeerClosedSession}}}), diagreport.CodePeerClosedSession},
		{"not advertising", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachRecordDisappeared}}}), diagreport.CodePeerNotAdvertising},
		{"no response", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachCASEUnresponsive}}}), diagreport.CodePeerNoResponse},
		{"address changed", reach(ctl, diagreport.Reachability{Reachable: true, Events: []diagreport.ReachEvent{
			{At: rt(time.Minute), Kind: diagreport.ReachProbe, Reason: diagreport.ProbeAddressChange, Peer: "[fd00::2]:5540", OK: true},
			{At: rt(2 * time.Minute), Kind: diagreport.ReachSessionOpened},
		}}), diagreport.CodePeerAddressChanged},
		{"restarted", reach(ctl, diagreport.Reachability{Reachable: true, Events: []diagreport.ReachEvent{
			{At: rt(time.Minute), Kind: diagreport.ReachPeerLost},
			{At: rt(2 * time.Minute), Kind: diagreport.ReachSessionOpened},
			{At: rt(3 * time.Minute), Kind: diagreport.ReachPeerEvent, Reason: "startup", OK: true},
		}}), diagreport.CodePeerRestarted},
		{"session lost", reach(ctl, diagreport.Reachability{Reachable: true, Events: []diagreport.ReachEvent{
			{At: rt(time.Minute), Kind: diagreport.ReachSessionClosed, Reason: "lost"},
			{At: rt(time.Minute), Kind: diagreport.ReachPeerLost},
			{At: rt(2 * time.Minute), Kind: diagreport.ReachSessionOpened},
		}}), diagreport.CodeSessionLost},
		{"rejected by peer", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(2)}}}), diagreport.CodeCASERejectedByPeer},
		{"busy", reach(ctl, diagreport.Reachability{Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(4)}, {At: rt(2 * time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(4)}}}), diagreport.CodePeerBusy},
		{"route missing", reach(ctl, diagreport.Reachability{}, failedProbe(diagreport.ProbeRoute)), diagreport.CodeIPv6RouteMissing},
		{"icd asleep", reach(ctl, diagreport.Reachability{ICD: &diagreport.ReachICD{LIT: true, Registered: true}}), diagreport.CodeICDAsleep},
		{"icd check-in missed", reach(ctl, diagreport.Reachability{ICD: &diagreport.ReachICD{LIT: true, Registered: true, CheckInMissed: true}}), diagreport.CodeICDCheckInMissed},
		{"icd not registered", reach(ctl, diagreport.Reachability{ICD: &diagreport.ReachICD{LIT: true}}), diagreport.CodeICDNotRegistered},
		{"retry pending", reach(ctl, diagreport.Reachability{State: "reconnecting"}), diagreport.CodeRetryPending},
		{"controller no ipv6", ctlNoV6, diagreport.CodeHostNoIPv6},
		{"controller self unresolvable", reach(ctl, diagreport.Reachability{}, failedProbe(diagreport.ProbeOwnRecord)), diagreport.CodeMDNSSelfUnresolvable},
	}
}

// TestClassifyReachability classifies a record per code of both roles
// and holds the table to the code lists: every node and controller code
// has a case.
func TestClassifyReachability(t *testing.T) {
	covered := map[diagreport.Role]map[diagreport.Code]bool{diagreport.RoleDevice: {}, diagreport.RoleController: {}}
	for _, c := range reachCases() {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(c.r)
			if d.Code != c.want {
				t.Fatalf("code %q, want %q; evidence %q", d.Code, c.want, d.Evidence)
			}
			if d.Summary == "" || len(d.Evidence) == 0 {
				t.Errorf("diagnosis %+v: want a summary and evidence", d)
			}
		})
		covered[c.r.Role][c.want] = true
	}
	for role, codes := range map[diagreport.Role][]diagreport.Code{
		diagreport.RoleDevice: diagreport.NodeReachabilityCodes(), diagreport.RoleController: diagreport.ControllerReachabilityCodes(),
	} {
		for _, code := range codes {
			if !covered[role][code] {
				t.Errorf("%s code %q has no case", role, code)
			}
		}
	}
	if n, c := len(diagreport.NodeReachabilityCodes()), len(diagreport.ControllerReachabilityCodes()); n != 16 || c != 17 {
		t.Errorf("%d node and %d controller codes, want 16 and 17 (concept v14 §7.7)", n, c)
	}
}

// TestReachabilityCatalogue holds every reachability code and finding to
// a catalogue entry and the "likely" verdicts to their mark.
func TestReachabilityCatalogue(t *testing.T) {
	all := slices.Concat(diagreport.NodeReachabilityCodes(), diagreport.ControllerReachabilityCodes(), diagreport.ReachabilityFindingCodes())
	if len(diagreport.ReachabilityFindingCodes()) != 3 {
		t.Errorf("findings %v, want 3", diagreport.ReachabilityFindingCodes())
	}
	codes := diagreport.Codes(diagreport.KindReachability)
	for _, c := range all {
		d := diagreport.Describe(c)
		if d.Summary == "" || d.Responsibility == "" {
			t.Errorf("%q: no catalogue entry (%+v)", c, d)
		}
		if !slices.Contains(codes, c) {
			t.Errorf("%q missing from Codes(reachability)", c)
		}
	}
	for _, c := range []diagreport.Code{diagreport.CodeControllerResolvingNotConnecting, diagreport.CodePeerNotAdvertising, diagreport.CodePeerNoResponse, diagreport.CodeSessionLost} {
		if !diagreport.Describe(c).Likely {
			t.Errorf("%q not marked likely", c)
		}
	}
	if diagreport.Describe(diagreport.CodeFabricRemoved).Likely {
		t.Error("fabric-removed marked likely")
	}
}

// TestClassifyReachabilityReachable: a node whose fabric has a live
// subscription has nothing to diagnose; a reachability report without a
// body is an internal error.
func TestClassifyReachabilityReachable(t *testing.T) {
	b := nodeBody("")
	b.Reachable = true
	r := reach(diagreport.RoleDevice, b)
	r.Outcome = diagreport.OutcomeSucceeded
	if d := diagreport.Classify(r); d.Code != "" {
		t.Errorf("reachable: code %q", d.Code)
	}
	r.Reachability = nil
	if d := diagreport.Classify(r); d.Code != diagreport.CodeInternal {
		t.Errorf("no body: code %q", d.Code)
	}
}

// TestClassifyReachabilityEcosystem names the remover's ecosystem and the
// self-removal.
func TestClassifyReachabilityEcosystem(t *testing.T) {
	self := reach(diagreport.RoleDevice, diagreport.Reachability{FabricIndex: 1, Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachFabricRemoved, FabricIndex: 1, AccessingFabric: 1, Reason: "command"}}})
	d := diagreport.Classify(self)
	if d.Code != diagreport.CodeFabricRemoved || !strings.Contains(strings.Join(d.Evidence, " "), "removed itself") {
		t.Errorf("self removal: %+v", d)
	}
	local := reach(diagreport.RoleDevice, diagreport.Reachability{FabricIndex: 1, Events: []diagreport.ReachEvent{{At: rt(time.Minute), Kind: diagreport.ReachFabricRemoved, FabricIndex: 1, Reason: "local"}}})
	if d := diagreport.Classify(local); !strings.Contains(strings.Join(d.Evidence, " "), "without a RemoveFabric") {
		t.Errorf("local removal: %+v", d)
	}
}

// TestReachabilityPublicLeaksNothing holds the public variant to the
// secrets rule (concept v14 §5): the operational instance name, the node
// ids, the remover's node id and the addresses never appear in it.
func TestReachabilityPublicLeaksNothing(t *testing.T) {
	const (
		instance = "5B7D20E4A1936CF8-1E94C3705DA62B8F"
		nodeID   = "1E94C3705DA62B8F"
		remover  = "000000000001B669"
		addr     = "fd12:3456:789a::42"
		query    = "[fd12:3456:789a::43]:5353"
	)
	b := diagreport.Reachability{
		FabricIndex: 1, NodeID: nodeID, Instance: instance,
		Addresses:     []diagreport.Address{{IP: addr, Port: 5540, Class: diagreport.ClassULA}},
		Subscriptions: []diagreport.ReachSubscription{{ID: 9, Peer: remover}},
		Events: []diagreport.ReachEvent{
			{At: rt(time.Minute), Kind: diagreport.ReachFabricRemoved, FabricIndex: 1, AccessingFabric: 2, NodeID: remover},
			{At: rt(time.Minute), Kind: diagreport.ReachDNSSDQuery, FabricIndex: 1, Instance: instance + "._matter._tcp.local", Peer: query},
			{At: rt(time.Minute), Kind: diagreport.ReachContact, Peer: "[" + addr + "]:5540", Text: "dial udp [" + addr + "]:5540: network is unreachable"},
			// Free text that prints the identifiers in another case.
			{At: rt(2 * time.Minute), Kind: diagreport.ReachCASEFailed, Text: "no fabric for node " + strings.ToLower(nodeID) + " at " + strings.ToLower(instance) + "._matter._tcp.local"},
		},
	}
	r := reach(diagreport.RoleDevice, b, diagreport.Finding{Probe: diagreport.ProbeOwnRecord, Diagnosis: diagreport.Diagnosis{
		Evidence: []string{"no answer for " + strings.ToLower(instance) + "._matter._tcp.local from node " + strings.ToLower(remover)},
	}})
	r.Salt = []byte("0123456789abcdef")
	pub := r.Public()
	raw, err := json.Marshal(pub)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{instance, nodeID, remover, addr, "fd12:3456:789a::43"} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(secret)) {
			t.Errorf("public report holds %q in some case", secret)
		}
	}
	md := pub.Markdown(diagreport.Public)
	for _, secret := range []string{instance, nodeID, remover, addr} {
		if strings.Contains(md, secret) {
			t.Errorf("public Markdown holds %q", secret)
		}
	}
	if !strings.Contains(r.Markdown(diagreport.Full), "fabric-removed") {
		t.Error("Markdown lacks the timeline's fabric-removed event")
	}
}

// TestClassifyReachabilityAttribution holds the device-side handshake
// verdicts to the fabric they are about: a Sigma1 or a rejection of
// another fabric says nothing of this one, one no fabric can be named for
// is weighed only while no other fabric connected and is then likely, and
// one this fabric's controller caused is stated plainly.
func TestClassifyReachabilityAttribution(t *testing.T) {
	dev := diagreport.RoleDevice
	other := diagreport.ReachEvent{At: rt(25 * time.Minute), Kind: diagreport.ReachSessionOpened, FabricIndex: 2, Session: 30}
	cases := []struct {
		name       string
		r          *diagreport.Report
		want       diagreport.Code
		wantLikely bool
	}{
		{"own rejection", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachCASEFailed, FabricIndex: 1, Status: sc(2)})), diagreport.CodeCASERejectedByUs, false},
		{"own sigma1s", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachSigma1, FabricIndex: 1},
			diagreport.ReachEvent{At: rt(21 * time.Minute), Kind: diagreport.ReachSigma1, FabricIndex: 1})), diagreport.CodeHandshakeNotCompleting, false},
		{"unattributed unknown fabric", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(1)})), diagreport.CodeSigma1UnknownFabric, true},
		{"unknown fabric while another fabric connected", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachCASEFailed, Status: sc(1)}, other)), diagreport.CodeControllerSilent, false},
		{"other fabric's sigma1s", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachSigma1, FabricIndex: 2},
			diagreport.ReachEvent{At: rt(21 * time.Minute), Kind: diagreport.ReachSigma1, FabricIndex: 2})), diagreport.CodeControllerSilent, false},
		{"other fabric's rejection", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachCASEFailed, FabricIndex: 2, Status: sc(2)})), diagreport.CodeControllerSilent, false},
		{"unattributed sigma1s while another fabric connected", reach(dev, nodeBody(diagreport.EndSessionClosed,
			diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachSigma1},
			diagreport.ReachEvent{At: rt(21 * time.Minute), Kind: diagreport.ReachSigma1}, other)), diagreport.CodeControllerSilent, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(c.r)
			if d.Code != c.want || d.Likely != c.wantLikely {
				t.Fatalf("code %q likely %v, want %q likely %v; evidence %q", d.Code, d.Likely, c.want, c.wantLikely, d.Evidence)
			}
		})
	}
}

// TestClassifyReachabilityRestartNeedsTheFabricBeforeStart: a fabric
// that no controller connected to since the start is a restart only when
// the device held it before it started; one added since is new.
func TestClassifyReachabilityRestartNeedsTheFabricBeforeStart(t *testing.T) {
	held := reach(diagreport.RoleDevice, diagreport.Reachability{FabricIndex: 1, FabricPresent: true, Events: []diagreport.ReachEvent{{At: rt(0), Kind: diagreport.ReachStarted}}})
	if d := diagreport.Classify(held); d.Code != diagreport.CodeNodeRestarted {
		t.Fatalf("held fabric: code %q, want %q", d.Code, diagreport.CodeNodeRestarted)
	}
	added := reach(diagreport.RoleDevice, diagreport.Reachability{FabricIndex: 1, FabricPresent: true, Events: []diagreport.ReachEvent{
		{At: rt(0), Kind: diagreport.ReachStarted},
		{At: rt(time.Minute), Kind: diagreport.ReachFabricAdded, FabricIndex: 1, AccessingFabric: 1},
	}})
	if d := diagreport.Classify(added); d.Code == diagreport.CodeNodeRestarted {
		t.Fatalf("fabric added since the start: code %q, want no restart", d.Code)
	}
}

// TestClassifyReachabilityEvictionAtTheEnd: the close at the
// subscription's end decides, not a later ordinary close of the fabric.
func TestClassifyReachabilityEvictionAtTheEnd(t *testing.T) {
	r := reach(diagreport.RoleDevice, nodeBody(diagreport.EndSessionClosed,
		diagreport.ReachEvent{At: rt(10 * time.Minute), Kind: diagreport.ReachSessionClosed, FabricIndex: 1, Session: 7, Reason: diagreport.CloseEvictedTableFull},
		diagreport.ReachEvent{At: rt(10*time.Minute + 500*time.Millisecond), Kind: diagreport.ReachSessionClosed, FabricIndex: 1, Session: 8}))
	if d := diagreport.Classify(r); d.Code != diagreport.CodeSessionEvicted {
		t.Fatalf("code %q, want %q; evidence %q", d.Code, diagreport.CodeSessionEvicted, d.Evidence)
	}
}

// TestClassifyReachabilityAddressChange: only an interface that gained an
// address and was not announced on is mdns-announce-missing; a loss, and
// a gain announced on that interface, are not.
func TestClassifyReachabilityAddressChange(t *testing.T) {
	change := func(direction diagreport.AddressChange) diagreport.ReachEvent {
		return diagreport.ReachEvent{At: rt(20 * time.Minute), Kind: diagreport.ReachAddressChange, Interface: "eth0", Reason: string(direction)}
	}
	announce := func(iface string) diagreport.ReachEvent {
		return diagreport.ReachEvent{At: rt(20*time.Minute + time.Second), Kind: diagreport.ReachDNSSDAnnounce, Interface: iface, Reach: "all"}
	}
	for _, c := range []struct {
		name    string
		events  []diagreport.ReachEvent
		missing bool
	}{
		{"lost, goodbyes only", []diagreport.ReachEvent{change(diagreport.ChangeLost), {At: rt(20*time.Minute + time.Second), Kind: diagreport.ReachDNSSDGoodbye, Interface: "eth0", Reach: "all"}}, false},
		{"lost, nothing", []diagreport.ReachEvent{change(diagreport.ChangeLost)}, false},
		{"gained, announced there", []diagreport.ReachEvent{change(diagreport.ChangeGained), announce("eth0")}, false},
		{"gained, announced elsewhere", []diagreport.ReachEvent{change(diagreport.ChangeGained), announce("wlan0")}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(reach(diagreport.RoleDevice, nodeBody(diagreport.EndSessionClosed, c.events...)))
			if (d.Code == diagreport.CodeMDNSAnnounceMissing) != c.missing {
				t.Fatalf("code %q, want missing %v; evidence %q", d.Code, c.missing, d.Evidence)
			}
		})
	}
}

// TestClassifyReachabilityRecoveredIncident: a StartUp of an incident the
// node recovered from earlier does not explain the last one.
func TestClassifyReachabilityRecoveredIncident(t *testing.T) {
	r := reach(diagreport.RoleController, diagreport.Reachability{Reachable: true, Events: []diagreport.ReachEvent{
		{At: rt(time.Minute), Kind: diagreport.ReachSessionOpened},
		{At: rt(2 * time.Minute), Kind: diagreport.ReachPeerEvent, Reason: "startup", OK: true},
		{At: rt(30 * time.Minute), Kind: diagreport.ReachSessionClosed, Reason: "lost"},
		{At: rt(30 * time.Minute), Kind: diagreport.ReachPeerLost},
		{At: rt(31 * time.Minute), Kind: diagreport.ReachSessionOpened},
	}})
	if d := diagreport.Classify(r); d.Code != diagreport.CodeSessionLost {
		t.Fatalf("code %q, want %q; evidence %q", d.Code, diagreport.CodeSessionLost, d.Evidence)
	}
}
