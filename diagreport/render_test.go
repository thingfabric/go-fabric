// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

var update = flag.Bool("update", false, "rewrite the golden reports under testdata/")

// sample is a fixed report of every section: a pairing that failed at
// PASE with an acknowledged, unanswered PBKDFParamRequest.
func sample() *diagreport.Report {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Variant: diagreport.Full, Kind: diagreport.KindPairing, ID: "0123456789abcdef",
		Role: diagreport.RoleController, Start: t0, End: at(30500), Outcome: diagreport.OutcomeFailed,
		Error:   "commissioner: none of the device's addresses completed PASE",
		Failure: kinds(diagreport.KindPASEUnreachable),
		Module:  diagreport.Module{Version: "v0.40.0", GoVersion: "go1.25.5", OS: "linux", Arch: "amd64"},
		Environment: diagreport.Environment{
			IPv6: true, Multicast: true, MDNS: "go-fabric client/discovery", Clock: "system", Hostname: "kitchen-pi",
			Interfaces: []diagreport.Interface{{
				Name: "eth0", MAC: "dc:a6:32:01:02:03", Up: true, Multicast: true,
				Addresses: []diagreport.Address{{IP: "fe80::dea6:32ff:fe01:203", Class: diagreport.ClassLinkLocal}, {IP: "192.168.1.20", Class: diagreport.ClassIPv4Private}},
			}},
		},
		Pairing: &diagreport.Pairing{
			Input: diagreport.Input{Entry: "pair", CodeKind: "qr", Discriminator: u16(3840), VendorID: u16(0xFFF1), ProductID: u16(0x8000), Capabilities: u8(4), Transport: "search", Network: "wifi", WiFiSSID: "HomeNet"},
			Discovery: diagreport.Discovery{Searched: true, DurationMS: 800, Candidates: []diagreport.Candidate{{
				At: at(800), Transport: "ip", Instance: "C0FFEE1234567890", Hostname: "esp-1234.local", Discriminator: u16(3840), CommissioningMode: u8(1),
				Addresses: []diagreport.Address{{IP: "fe80::1", Port: 5540, Class: diagreport.ClassLinkLocal}},
				TXT:       map[string]string{"VP": "65521+32768", "DN": "Anna's lamp", "RI": "0400AABBCC"},
				Result:    "failed", Error: kinds(diagreport.KindPASEUnreachable),
			}}},
		},
		Steps: []diagreport.Step{
			{Number: 2, Sub: 1, Name: "Discovery", Start: t0, DurationMS: 800, Result: diagreport.StepSucceeded},
			{Number: 2, Sub: 2, Name: "PASE", Start: at(800), DurationMS: 29700, Result: diagreport.StepFailed, Error: kinds(diagreport.KindPASEUnreachable)},
		},
		Messages: pbkdf(diagreport.Message{Opcode: 0x10, Name: "StandaloneAck", HasAck: true, AckFor: 7}),
		Log: []diagreport.LogRecord{{At: at(900), Level: "WARN", Message: "matter.controller.commissioning.address_unreachable", Attrs: []diagreport.Attr{
			{Key: "peer", Value: "[fe80::1]:5540"}, {Key: "candidate", Value: "C0FFEE1234567890"}, {Key: "ssid", Value: "HomeNet"},
		}}},
		Fabrics:  []diagreport.Fabric{{Index: 1, FabricID: "0000000000000001", AdminVendorID: 0xFFF1, RootVendorID: 0xFFF1, Ecosystem: "test", Own: true}},
		Sections: []diagreport.Section{{Source: "host", Title: "Mapping", Attrs: []diagreport.Attr{{Key: "entity", Value: "light.kitchen"}, {Key: "address", Value: "192.168.1.30"}}, Text: "mapped as dimmable light on HomeNet"}},
		Salt:     []byte("0123456789abcdef"),
	}
	for i := range r.Messages {
		r.Messages[i].At = at(1000 + i)
	}
	r.Diagnosis = diagreport.Classify(r)
	return r
}

// golden compares got with testdata/name, rewritten under -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the golden file; run go test ./diagreport -update and read the diff:\n%s", name, got)
	}
}

// TestReportJSONGolden holds the schema: the full and the public variant
// of one report of every section, byte for byte, and Parse reads both
// back.
func TestReportJSONGolden(t *testing.T) {
	t.Parallel()
	r := sample()
	if r.Diagnosis.Code != diagreport.CodePASENoResponse {
		t.Fatalf("sample diagnosis %+v", r.Diagnosis)
	}
	for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
		b, err := r.JSON(v)
		if err != nil {
			t.Fatal(err)
		}
		golden(t, "pairing-"+string(v)+".json", append(b, '\n'))
		back, err := diagreport.Parse(b)
		if err != nil || back.Variant != v || back.Kind != diagreport.KindPairing {
			t.Fatalf("%s: parse %v %+v", v, err, back)
		}
	}
	golden(t, "pairing-public.md", []byte(r.Markdown(diagreport.Public)))
}

// TestPublicRedaction: the public variant names no address, network,
// instance, host, MAC, user-chosen name, rotating id or fabric id; it
// keeps the address classes, VID/PID and the ecosystem; one identifier
// hashes to one token wherever it appears; the salt goes.
func TestPublicRedaction(t *testing.T) {
	t.Parallel()
	r := sample()
	p := r.Public()
	b, _ := p.JSON(diagreport.Public)
	md := r.Markdown(diagreport.Public)
	for _, out := range []string{string(b), md} {
		for _, leak := range []string{"fe80::1", "fe80::dea6", "192.168.1", "HomeNet", "C0FFEE1234567890", "esp-1234", "kitchen-pi", "dc:a6:32", "Anna", "0400AABBCC", "0000000000000001", "MDEyMzQ1"} {
			if strings.Contains(out, leak) {
				t.Errorf("the public variant holds %q", leak)
			}
		}
	}
	if p.Salt != nil || p.Variant != diagreport.Public {
		t.Fatalf("salt %v variant %s", p.Salt, p.Variant)
	}
	c := p.Pairing.Discovery.Candidates[0]
	if c.Addresses[0].Class != diagreport.ClassLinkLocal || !strings.HasPrefix(c.Addresses[0].IP, "link-local-") {
		t.Fatalf("candidate address %+v", c.Addresses[0])
	}
	if _, ok := c.TXT["DN"]; ok || c.TXT["VP"] != "65521+32768" {
		t.Fatalf("TXT %v", c.TXT)
	}
	if *p.Pairing.Input.VendorID != 0xFFF1 || p.Fabrics[0].Ecosystem != "test" {
		t.Fatal("VID or ecosystem lost")
	}
	if p.Log[0].Attrs[1].Value != c.Instance {
		t.Fatalf("the instance hashes to %q in the log and %q in discovery", p.Log[0].Attrs[1].Value, c.Instance)
	}
	if !strings.HasPrefix(p.Messages[0].Peer, "link-local-") || !strings.HasSuffix(p.Messages[0].Peer, ":5540") {
		t.Fatalf("message peer %q", p.Messages[0].Peer)
	}
	if !strings.Contains(p.Sections[0].Text, p.Pairing.Input.WiFiSSID) || !strings.HasPrefix(p.Sections[0].Attrs[0].Value, "v-") {
		t.Fatalf("host section %+v", p.Sections[0])
	}
	if again := r.Public(); again.Pairing.Input.WiFiSSID != p.Pairing.Input.WiFiSSID {
		t.Fatal("the hash is not stable within the report")
	}
	other := sample()
	other.Salt = []byte("another salt....")
	if other.Public().Pairing.Input.WiFiSSID == p.Pairing.Input.WiFiSSID {
		t.Fatal("the hash does not depend on the report")
	}
	if r.Pairing.Input.WiFiSSID != "HomeNet" {
		t.Fatal("Public changed the report")
	}
}

// TestMarkdown: the issue text leads with the diagnosis and its steps.
func TestMarkdown(t *testing.T) {
	t.Parallel()
	md := sample().Markdown(diagreport.Full)
	for _, want := range []string{"`pase-no-response`", "### What to try", "PBKDFParamRequest", "### Steps", "| 2.2 | PASE | failed", "### Fabrics", "not visible", "### Mapping (host)", "<details>"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown lacks %q", want)
		}
	}
	ok := sample()
	ok.Outcome, ok.Diagnosis = diagreport.OutcomeSucceeded, diagreport.Diagnosis{}
	if md := ok.Markdown(diagreport.Full); !strings.Contains(md, "**Outcome:** succeeded") || strings.Contains(md, "What to try") {
		t.Fatalf("success markdown:\n%s", md)
	}
}

// TestFit: the size cap drops the middle of the log and the messages,
// keeps the first and the last entries and names the cut.
func TestFit(t *testing.T) {
	t.Parallel()
	r := sample()
	for i := range 20000 {
		r.Log = append(r.Log, diagreport.LogRecord{Message: fmt.Sprintf("record %d", i), Attrs: []diagreport.Attr{{Key: "k", Value: strings.Repeat("v", 40)}}})
		r.Messages = append(r.Messages, diagreport.Message{Opcode: 8, Counter: uint32(i)})
	}
	first, last := r.Log[0].Message, r.Log[len(r.Log)-1].Message
	limit := 512 << 10
	if !r.Fit(limit) {
		t.Fatal("nothing cut")
	}
	b, _ := r.JSON(diagreport.Full)
	if len(b) > limit {
		t.Fatalf("%d bytes after Fit(%d)", len(b), limit)
	}
	if r.Log[0].Message != first || r.Log[len(r.Log)-1].Message != last || len(r.Truncated) == 0 {
		t.Fatalf("cut %+v", r.Truncated)
	}
	if small := sample(); small.Fit(0) {
		t.Fatal("a small report was cut")
	}
	r.NoteTruncated("log", 3)
	r.NoteTruncated("log", 0)
}

// TestCompactSummaryError: a compact copy drops messages and log, the
// summary carries the device, and Error carries the report id through
// errors.Is and errors.As.
func TestCompactSummaryError(t *testing.T) {
	t.Parallel()
	r := sample()
	c := r.Compacted()
	if !c.Compact || c.Messages != nil || c.Log != nil || r.Log == nil {
		t.Fatal("Compacted")
	}
	s := r.Summary()
	if s.ID != r.ID || s.Kind != diagreport.KindPairing || s.Code != diagreport.CodePASENoResponse || *s.VendorID != 0xFFF1 {
		t.Fatalf("summary %+v", s)
	}
	base := context.DeadlineExceeded
	err := fmt.Errorf("wrapped: %w", &diagreport.Error{ReportID: "abc", Err: base})
	if id, ok := diagreport.ReportID(err); !ok || id != "abc" || !errors.Is(err, context.DeadlineExceeded) || err.Error() != "wrapped: "+base.Error() {
		t.Fatalf("ReportID %q %v", id, ok)
	}
	if _, ok := diagreport.ReportID(base); ok {
		t.Fatal("an id on a plain error")
	}
	if _, err := diagreport.Parse([]byte(`{"schema":"other/v9"}`)); err == nil || !strings.Contains(err.Error(), "other/v9") {
		t.Fatalf("Parse of another schema: %v", err)
	}
	if _, err := diagreport.Parse([]byte(`{`)); err == nil {
		t.Fatal("Parse of broken JSON")
	}
	if diagreport.MessageName(0, 0x20) != "PBKDFParamRequest" || diagreport.MessageName(1, 8) != "InvokeRequest" || diagreport.MessageName(2, 1) != "BDX" || diagreport.MessageName(9, 1) != "" {
		t.Fatal("MessageName")
	}
	if diagreport.EcosystemOf(0xFFF2) != "test" || diagreport.EcosystemOf(1) != "" {
		t.Fatal("EcosystemOf")
	}
	var nilReport *diagreport.Report
	if nilReport.Clone() != nil {
		t.Fatal("Clone of nil")
	}
}

// TestFitBeyondLogAndMessages: a report the log and message cuts cannot
// bring under the limit loses its host sections, then its steps' data,
// and one still over the limit says so.
func TestFitBeyondLogAndMessages(t *testing.T) {
	t.Parallel()
	r := sample()
	r.Sections = append(r.Sections, diagreport.Section{Source: "host", Text: strings.Repeat("s", 4000)})
	r.Steps[1].Data = &diagreport.StepData{NetworkDebugText: strings.Repeat("d", 4000)}
	b, _ := r.JSON(diagreport.Full)
	if !r.Fit(len(b) - 3000) {
		t.Fatal("nothing cut")
	}
	if r.Sections != nil || r.Steps[1].Data == nil {
		t.Fatalf("sections %d, step data %v", len(r.Sections), r.Steps[1].Data)
	}
	r = sample()
	if !r.Fit(100) || r.Truncated[len(r.Truncated)-1].Section != "over-limit" || r.Steps[1].Data != nil {
		t.Fatalf("truncated %+v", r.Truncated)
	}
}

// A socket error names IPv4 addresses with their ports
// ("read tcp a.b.c.d:port->…"); the public variant hashes the address
// and keeps the port (go-fabric-server's connection records).
func TestPublicRedaction_IPv4WithPort(t *testing.T) {
	t.Parallel()
	r := sample()
	r.Sections = append(r.Sections, diagreport.Section{
		Source: "host", Title: "Connections",
		Text: "read tcp 10.20.30.40:5580->10.20.30.41:51234: connection reset by peer",
	})
	p := r.Public()
	b, _ := p.JSON(diagreport.Public)
	for _, out := range []string{string(b), r.Markdown(diagreport.Public)} {
		if strings.Contains(out, "10.20.30.4") {
			t.Errorf("the public variant holds an IPv4 address: %s", out)
		}
		if !strings.Contains(out, ":5580-") || !strings.Contains(out, ":51234: connection reset") {
			t.Errorf("the public variant lost the ports: %s", out)
		}
	}
}

// TestFitCameraSignals: a camera report over the limit loses the middle of
// its signals, not the first and the last, before its host sections, and
// names the cut.
func TestFitCameraSignals(t *testing.T) {
	t.Parallel()
	r := sample()
	r.Kind, r.Pairing, r.Camera = diagreport.KindCamera, nil, &diagreport.CameraSession{}
	for i := range 64 {
		r.Camera.Signals = append(r.Camera.Signals, diagreport.CameraSignal{Kind: "answer", SDP: &diagreport.SDPSummary{Length: i, Directions: strings.Fields(strings.Repeat("inactive ", 500))}})
	}
	limit := 256 << 10
	if !r.Fit(limit) {
		t.Fatal("nothing cut")
	}
	b, err := r.JSON(diagreport.Full)
	if err != nil || len(b) > limit {
		t.Fatalf("%d bytes after Fit(%d): %v", len(b), limit, err)
	}
	s := r.Camera.Signals
	if len(s) < 3 || s[0].SDP.Length != 0 || s[len(s)-1].SDP.Length != 63 || r.Sections == nil {
		t.Fatalf("%d signals and %d sections left", len(s), len(r.Sections))
	}
	if last := r.Truncated[len(r.Truncated)-1]; last.Section != "camera.signals" || last.Dropped != 64-len(s) {
		t.Fatalf("truncated %+v", r.Truncated)
	}
}
