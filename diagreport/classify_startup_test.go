// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

// The startup classifier.

func startReport(outcome diagreport.Outcome, b diagreport.Startup, steps ...diagreport.Step) *diagreport.Report {
	if b.Trigger == "" {
		b.Trigger = diagreport.TriggerStart
	}
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindStartup, Role: diagreport.RoleDevice, Start: reachT0, End: rt(time.Second),
		Outcome: outcome, Startup: &b, Steps: steps,
		Environment: diagreport.Environment{IPv6: true, Multicast: true, Interfaces: []diagreport.Interface{{Name: "eth0", Up: true, Multicast: true}}},
	}
}

func failedStep(name, text string, kinds ...diagreport.ErrorKind) diagreport.Step {
	return diagreport.Step{Name: name, Start: reachT0, Result: diagreport.StepFailed, Error: &diagreport.StepError{Text: text, Kinds: kinds}}
}

func failedStart(name string, kinds ...diagreport.ErrorKind) *diagreport.Report {
	return startReport(diagreport.OutcomeFailed, diagreport.Startup{}, failedStep(name, "the step's error", kinds...))
}

func withFinding(r *diagreport.Report, probe string, code diagreport.Code) *diagreport.Report {
	d := diagreport.Describe(code)
	d.Evidence = []string{"the probe's evidence"}
	r.Findings = append(r.Findings, diagreport.Finding{Probe: probe, Diagnosis: d})
	return r
}

func startupCases() []struct {
	name string
	r    *diagreport.Report
	want diagreport.Code
} {
	type c = struct {
		name string
		r    *diagreport.Report
		want diagreport.Code
	}
	ok := diagreport.Startup{}
	noIPv6 := startReport(diagreport.OutcomeSucceeded, ok)
	noIPv6.Environment.IPv6 = false
	noMulticast := startReport(diagreport.OutcomeSucceeded, ok)
	noMulticast.Environment.Multicast, noMulticast.Environment.IPv6 = false, false
	locked := failedStart(diagreport.StepStore, diagreport.KindStoreLocked)
	locked.Startup.Store = &diagreport.StartStore{LockedBy: 4242}
	return []c{
		{"store locked", locked, diagreport.CodeStoreLocked},
		{"store missing", failedStart(diagreport.StepStore, diagreport.KindStoreMissing), diagreport.CodeStoreMissing},
		{"schema newer", failedStart(diagreport.StepStore, diagreport.KindStoreSchemaNewer), diagreport.CodeStoreSchemaNewer},
		{"corrupt", failedStart(diagreport.StepStore, diagreport.KindStoreCorrupt), diagreport.CodeStoreCorrupt},
		{"foreign keys", failedStart(diagreport.StepStore, diagreport.KindStoreForeignKeysOff), diagreport.CodeStoreForeignKeysOff},
		{"no sealer", failedStart(diagreport.StepStore, diagreport.KindStoreNoSealer), diagreport.CodeStoreSealKeyMissing},
		{"unseal", failedStart(diagreport.StepStore, diagreport.KindStoreUnseal), diagreport.CodeStoreSealKeyMismatch},
		{"open", failedStart(diagreport.StepStore, diagreport.KindStoreOpen), diagreport.CodeStoreOpenFailed},
		{"migration", failedStart(diagreport.StepStore, diagreport.KindStoreMigration), diagreport.CodeStoreMigrationFailed},
		{"port in use", failedStart(diagreport.StepNetwork, diagreport.KindAddressInUse), diagreport.CodePortInUse},
		{"address unavailable", failedStart(diagreport.StepNetwork, diagreport.KindAddressUnavailable), diagreport.CodeListenAddressUnavailable},
		{"bind denied", failedStart(diagreport.StepNetwork, diagreport.KindPermissionDenied), diagreport.CodePortBindDenied},
		{"wiring", failedStart(diagreport.StepWiring, diagreport.KindPortMissing), diagreport.CodeHostWiringIncomplete},
		{"attestation files", failedStart(diagreport.StepAttestation, diagreport.KindAttestationFiles), diagreport.CodeAttestationFilesInvalid},
		{"attestation product", failedStart(diagreport.StepAttestation, diagreport.KindAttestationProduct, diagreport.KindAttestationFiles), diagreport.CodeAttestationProductMismatch},
		{"unclassified", failedStart(diagreport.StepWiring), diagreport.CodeStartFailed},
		{"no ipv6", noIPv6, diagreport.CodeHostNoIPv6},
		{"no multicast interface", noMulticast, diagreport.CodeHostNoMulticastInterface},
		{"joins refused", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{MDNS: &diagreport.StartMDNS{Joins: []diagreport.StartJoin{
			{Interface: "eth0", Family: "ipv6", Error: "setsockopt: no buffer space available"},
		}}}), diagreport.CodeMulticastJoinFailed},
		{"interface not found", withFinding(startReport(diagreport.OutcomeSucceeded, ok), diagreport.ProbeInterfaces, diagreport.CodeInterfaceNotFound), diagreport.CodeInterfaceNotFound},
		{"interface filtered", withFinding(startReport(diagreport.OutcomeSucceeded, ok), diagreport.ProbeInterfaces, diagreport.CodeInterfaceFiltered), diagreport.CodeInterfaceFiltered},
		{"interface no addresses", withFinding(startReport(diagreport.OutcomeSucceeded, ok), diagreport.ProbeInterfaces, diagreport.CodeInterfaceNoAddresses), diagreport.CodeInterfaceNoAddresses},
		{"mdns port", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{MDNS: &diagreport.StartMDNS{BindError: "bind udp4 and udp6 port 5353: in use / in use"}}), diagreport.CodeMDNSPortUnavailable},
		{"mdns publish", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{MDNS: &diagreport.StartMDNS{PublishError: "no address"}}), diagreport.CodeMDNSPublishFailed},
		{"mdns send", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{MDNS: &diagreport.StartMDNS{Sends: []diagreport.StartSend{{Interface: "eth0", Reach: "failed"}}}}), diagreport.CodeMDNSSendFailed},
		{"name conflict", withFinding(startReport(diagreport.OutcomeSucceeded, ok), diagreport.ProbeNameConflict, diagreport.CodeMDNSNameConflict), diagreport.CodeMDNSNameConflict},
		{"self unresolvable", withFinding(startReport(diagreport.OutcomeSucceeded, ok), diagreport.ProbeOwnRecord, diagreport.CodeMDNSSelfUnresolvable), diagreport.CodeMDNSSelfUnresolvable},
		{"no fabric loaded", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{Fabrics: &diagreport.StartFabrics{Stored: 2, Failed: []diagreport.StartFabricFailure{{Index: 1, Error: "x"}, {Index: 2, Error: "y"}}}}), diagreport.CodeFabricLoadFailedAll},
		{"fabric list", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{Fabrics: &diagreport.StartFabrics{ListError: "disk"}}), diagreport.CodeFabricLoadFailedAll},
		{"one fabric", startReport(diagreport.OutcomeSucceeded, diagreport.Startup{Fabrics: &diagreport.StartFabrics{Stored: 2, Loaded: 1, Failed: []diagreport.StartFabricFailure{{Index: 2, Error: "y"}}}}), diagreport.CodeFabricLoadFailed},
		{"incomplete", startReport(diagreport.OutcomeSucceeded, ok, failedStep(diagreport.StepServices, "icd")), diagreport.CodeStartIncomplete},
	}
}

func TestClassifyStartup(t *testing.T) {
	covered := map[diagreport.Code]bool{}
	for _, c := range startupCases() {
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
	all := diagreport.Codes(diagreport.KindStartup)
	for _, code := range diagreport.StartupCodes() {
		if !covered[code] {
			t.Errorf("code %q has no case", code)
		}
		if !slices.Contains(all, code) {
			t.Errorf("%q missing from Codes(startup)", code)
		}
	}
	for _, code := range diagreport.StartupFindingCodes() {
		if d := diagreport.Describe(code); d.Code != code || d.Summary == "" {
			t.Errorf("finding %q has no catalogue entry", code)
		}
	}
	// A start that ran clean has no diagnosis.
	if d := diagreport.Classify(startReport(diagreport.OutcomeSucceeded, diagreport.Startup{})); d.Code != "" {
		t.Errorf("clean start: %+v", d)
	}
	// The busy timeout without the lock is likely, never certain.
	busy := diagreport.Classify(failedStart(diagreport.StepStore, diagreport.KindStoreBusy))
	if busy.Code != diagreport.CodeStoreLocked || !busy.Likely || !strings.HasPrefix(busy.Summary, "Likely:") {
		t.Errorf("busy: %+v", busy)
	}
	// A failed start with no failed step is the collective code.
	bare := startReport(diagreport.OutcomeFailed, diagreport.Startup{})
	bare.Error = "boom"
	if d := diagreport.Classify(bare); d.Code != diagreport.CodeStartFailed {
		t.Errorf("bare failure: %+v", d)
	}
	// Some joins refused is a finding, not the diagnosis.
	partial := startReport(diagreport.OutcomeSucceeded, diagreport.Startup{MDNS: &diagreport.StartMDNS{Joins: []diagreport.StartJoin{
		{Interface: "eth0", Family: "ipv6", OK: true}, {Interface: "docker0", Family: "ipv6", Error: "x"},
	}}})
	if d := diagreport.Classify(partial); d.Code != "" {
		t.Errorf("partial joins: %+v", d)
	}
	// The group sender's want of an interface is a refused join.
	group := startReport(diagreport.OutcomeSucceeded, diagreport.Startup{}, failedStep(diagreport.StepServices, "udp: no interface", diagreport.KindNoMulticastInterface))
	if d := diagreport.Classify(group); d.Code != diagreport.CodeMulticastJoinFailed {
		t.Errorf("group join: %+v", d)
	}
}

// TestStartupPublicLeaksNothing: the store path, the host name, MACs,
// interface names that carry a MAC, a configured listen address and a
// Matter group address do not survive the public variant; kernel-style
// interface names, the unspecified listen address and the mDNS groups do.
func TestStartupPublicLeaksNothing(t *testing.T) {
	const (
		path    = "/home/alice/matter/bridge.db"
		host    = "alice-laptop"
		mac     = "00:11:22:33:44:55"
		macName = "enx001122334455"
		friend  = "Alice's Wi-Fi"
		listen  = "[fd12:3456:789a::42]:5540"
		group   = "ff35:40:fd00::100:fa"
		pid     = 4242
	)
	r := startReport(diagreport.OutcomeFailed, diagreport.Startup{
		Store:  &diagreport.StartStore{Path: path, SchemaVersion: 12, LockedBy: pid},
		Listen: &diagreport.StartListen{Configured: listen, Bound: "[::]:5540", Network: "udp"},
		MDNS: &diagreport.StartMDNS{Joins: []diagreport.StartJoin{
			{Interface: macName, Family: "ipv6", OK: true, Group: "ff02::fb"},
			{Interface: friend, Family: "ipv6", Group: group, Error: "join " + group + " on " + macName + ": refused"},
			{Interface: "eth0", Family: "ipv4", OK: true, Group: "224.0.0.251"},
		}},
		Fabrics: &diagreport.StartFabrics{ListError: "open " + path + ": permission denied"},
	}, failedStep(diagreport.StepStore, `store: open sqlite "`+path+`": permission denied`, diagreport.KindStoreOpen))
	r.Error = `node: open store "` + path + `": permission denied`
	r.Environment.Hostname = host
	r.Environment.Interfaces = append(r.Environment.Interfaces, diagreport.Interface{Name: macName, MAC: mac, Up: true}, diagreport.Interface{Name: friend, Up: true})
	r.Log = []diagreport.LogRecord{{Message: "mdns.responder.join_failed", Attrs: []diagreport.Attr{{Key: "iface", Value: macName}, {Key: "err", Value: "on " + friend}}}}
	r.Diagnosis = diagreport.Classify(r)
	r.Salt = []byte("0123456789abcdef")
	pub := r.Public()
	raw, err := json.Marshal(pub)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{path, "alice", host, mac, "001122334455", friend, "fd12:3456:789a::42", group, "4242"} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(secret)) {
			t.Errorf("public report holds %q", secret)
		}
	}
	if md := pub.Markdown(diagreport.Public); strings.Contains(md, path) || strings.Contains(md, macName) {
		t.Error("public Markdown holds the path or the MAC-named interface")
	}
	s := pub.Startup
	if !strings.HasPrefix(s.Store.Path, "/path-") || !strings.HasSuffix(s.Store.Path, ".db") {
		t.Errorf("store path token %q: want absolute with the extension kept", s.Store.Path)
	}
	if s.Listen.Bound != "[::]:5540" || !strings.HasPrefix(s.MDNS.Joins[0].Interface, "enx") || s.MDNS.Joins[2].Interface != "eth0" {
		t.Errorf("kept fields: %+v %+v", s.Listen, s.MDNS.Joins)
	}
	if s.MDNS.Joins[0].Group != "ff02::fb" || s.MDNS.Joins[2].Group != "224.0.0.251" {
		t.Errorf("well-known groups: %+v", s.MDNS.Joins)
	}
	full := r.Markdown(diagreport.Full)
	for _, want := range []string{"### Start (start)", "locked by process 4242", "join " + macName} {
		if !strings.Contains(full, want) {
			t.Errorf("full Markdown lacks %q", want)
		}
	}
}

// TestReportOf: a report carried by an error is read back through the
// wrapping; an error without one reports none.
func TestReportOf(t *testing.T) {
	r := startReport(diagreport.OutcomeFailed, diagreport.Startup{})
	err := &diagreport.Error{ReportID: "x", Err: errBase, Report: r}
	if got, ok := diagreport.ReportOf(wrap(err)); !ok || got != r {
		t.Fatalf("ReportOf: %v %v", got, ok)
	}
	if _, ok := diagreport.ReportOf(errBase); ok {
		t.Fatal("ReportOf of a bare error")
	}
}

var errBase = errors.New("diagreport_test: base")

func wrap(err error) error { return fmt.Errorf("diagreport_test: wrapped: %w", err) }

// TestStartupPublicLeaksALockedWindowsStore: the text of a refused lock
// on a Windows path — %q doubles its backslashes — names neither the
// path, the user nor the holder's pid in the public variant.
func TestStartupPublicLeaksALockedWindowsStore(t *testing.T) {
	const (
		path = `C:\Users\alice\matter\bridge.db`
		pid  = 4242
	)
	lockText := fmt.Sprintf("store: %q is in use by another instance (pid %d)", path, pid)
	r := startReport(diagreport.OutcomeFailed, diagreport.Startup{
		Store: &diagreport.StartStore{Path: path, SchemaVersion: 12, LockedBy: pid},
	}, failedStep(diagreport.StepStore, lockText, diagreport.KindStoreLocked))
	r.Error = "node: " + lockText
	r.Diagnosis = diagreport.Classify(r)
	r.Salt = []byte("0123456789abcdef")
	pub := r.Public()
	raw, err := json.Marshal(pub)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"alice", `Users\\`, "4242"} {
		if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(secret)) {
			t.Errorf("public report holds %q: %s", secret, raw)
		}
	}
	if s := pub.Startup.Store.Path; !strings.HasPrefix(s, "/path-") || !strings.HasSuffix(s, ".db") {
		t.Errorf("path token %q", s)
	}
	if !strings.Contains(r.Markdown(diagreport.Full), "4242") {
		t.Error("the full variant lost the pid")
	}
}
