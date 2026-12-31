// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
)

// publicTexts are the public JSON and the public Markdown of r.
func publicTexts(t *testing.T, r *diagreport.Report) (asJSON, markdown string) {
	t.Helper()
	b, err := r.JSON(diagreport.Public)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), r.Markdown(diagreport.Public)
}

// holdsNone fails for every value a rendering of r's public variant holds,
// in any letter case.
func holdsNone(t *testing.T, r *diagreport.Report, values ...string) {
	t.Helper()
	asJSON, md := publicTexts(t, r)
	for name, out := range map[string]string{"JSON": asJSON, "Markdown": md} {
		for _, v := range values {
			if strings.Contains(strings.ToLower(out), strings.ToLower(v)) {
				t.Errorf("the public %s holds %q", name, v)
			}
		}
	}
}

// TestPublicReachEventInterface: an event's interface name is replaced as
// the environment's is, also where the evidence quotes it, and a plain
// kernel name stays.
func TestPublicReachEventInterface(t *testing.T) {
	t.Parallel()
	r := sample()
	r.Kind, r.Pairing = diagreport.KindReachability, nil
	r.Reachability = &diagreport.Reachability{Trigger: diagreport.TriggerOnDemand, Events: []diagreport.ReachEvent{
		{Kind: diagreport.ReachAddressChange, Interface: "enx001122334455", Reason: string(diagreport.ChangeGained)},
		{Kind: diagreport.ReachAddressChange, Interface: "Anna's Wi-Fi", Reason: string(diagreport.ChangeGained)},
		{Kind: diagreport.ReachDNSSDAnnounce, Interface: "eth7", Reach: diagreport.SendReachedAll},
	}}
	r.Diagnosis.Evidence = []string{"This host's interface enx001122334455 gained an address.", "Nothing left on Anna's Wi-Fi."}
	holdsNone(t, r, "001122334455", "Anna")
	if _, md := publicTexts(t, r); !strings.Contains(md, "eth7 all") {
		t.Error("a plain kernel name is gone")
	}
}

// TestPublicAttributeKeys: the value of an attribute stays only as far as
// its key's class says: a node id under any of its keys is one hash, a
// number under a key nobody classified is hidden, and counts, codes, sizes
// and durations of the module's keys stay.
func TestPublicAttributeKeys(t *testing.T) {
	t.Parallel()
	r := sample()
	attr := func(k, v string) diagreport.Attr { return diagreport.Attr{Key: k, Value: v} }
	r.Log[0].Attrs = []diagreport.Attr{
		attr("provider", "1311768467463790320"), attr("check_in_node_id", "1311768467463790320"), attr("node_id", "1311768467463790320"),
		attr("discriminator", "2816"), attr("session_id", "41711"), attr("max_length", "8589934592"), attr("took", "1.5s"), attr("status_code", "404"),
		attr("retained", "true"),
	}
	r.Sections = []diagreport.Section{{Source: "host", Title: "Device", Attrs: []diagreport.Attr{
		attr("serial_number", "48151623"), attr("exposed", "12"), attr("known", "false"), attr("since", "3m0s"),
	}}}
	holdsNone(t, r, "1311768467463790320", "2816", "48151623")
	p := r.Public()
	a := p.Log[0].Attrs
	if a[0].Value != a[2].Value || a[1].Value != a[2].Value || !strings.HasPrefix(a[2].Value, "node-") {
		t.Errorf("one node id has the hashes %q, %q and %q", a[0].Value, a[1].Value, a[2].Value)
	}
	for i, want := range map[int]string{4: "41711", 5: "8589934592", 6: "1.5s", 7: "404", 8: "true"} {
		if a[i].Value != want {
			t.Errorf("%s = %q, want %q", a[i].Key, a[i].Value, want)
		}
	}
	s := p.Sections[0].Attrs
	if s[1].Value != "12" || s[2].Value != "false" || s[3].Value != "3m0s" {
		t.Errorf("host counts %+v", s)
	}
}

// TestPublicFreeTextPatterns: an identifier no field of the report names
// is replaced in free text by its shape.
func TestPublicFreeTextPatterns(t *testing.T) {
	t.Parallel()
	for name, v := range map[string]string{
		"operational instance":         "0A1B2C3D4E5F6071-00000000DEADBEEF",
		"instance in lower case":       "0a1b2c3d4e5f6071-00000000deadbeef",
		"node id":                      "00000000DEADBEEF",
		"node id with prefix":          "0xdeadbeef12",
		"scoped node id":               "@1:1b669deadbeef012",
		"compressed fabric subtype":    "_I0A1B2C3D4E5F6071._sub._matter._tcp",
		"host name":                    "annas-macbook.local",
		"instance under a service":     "annas-lamp._http._tcp.local",
		"discriminator subtype":        "_L2816._sub._matterc._udp.local",
		"interface name":               "wlx001122334455",
		"MAC":                          "00:11:22:33:44:ff",
		"MAC without separators":       "0011223344ff",
		"MAC in groups of four":        "0011.2233.44ff",
		"onboarding code":              "MT:Y.K9042C00KA0648G00",
		"manual code":                  "34970112332",
		"manual code with dashes":      "3497-011-2332",
		"a key in base64":              "q83vEjRWeJCrze8SNFZ4kKvN7xI0VniQq83vEjRWeJA=",
		"mail address":                 "anna@example.org",
		"path":                         "/home/anna/matter.db",
		"Windows path":                 `C:\Users\Anna\matter.db`,
		"node id after its name":       "node 48151623",
		"discriminator after its name": "discriminator 2816",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := sample()
			r.Error = "it failed for " + v + ": no answer"
			secret := v
			for _, keep := range []string{"node ", "discriminator ", "@1:", "_I", "_L", "._sub._matter._tcp", "._sub._matterc._udp.local", "._http._tcp.local", "0x"} {
				secret = strings.ReplaceAll(secret, keep, "")
			}
			asJSON, md := publicTexts(t, r)
			if strings.Contains(asJSON, strings.ReplaceAll(secret, `\`, `\\`)) || strings.Contains(md, secret) {
				t.Errorf("%q stays: %s", v, r.Public().Error)
			}
			if got := r.Public().Error; !strings.HasPrefix(got, "it failed for ") || !strings.HasSuffix(got, ": no answer") {
				t.Errorf("the text around it is gone: %q", got)
			}
		})
	}
	// What a maintainer reads stays as it is.
	for _, keep := range []string{
		"status 0x501, cluster 0xFFF1FC01, session 41711 after 30500 ms",
		"commissioner: step 21.1 at 2026-12-14T10:00:00Z failed 3 times", "HTTP 404 from the ledger", "read 1048576 of 8589934592 bytes",
		"_matterc._udp.local has no record", "linux/amd64, go1.25.5, 1.6.1", "node returned status 5",
	} {
		r := sample()
		r.Error = keep
		if got := r.Public().Error; got != keep {
			t.Errorf("%q became %q", keep, got)
		}
	}
}

// TestPublicQuotedNames: a name an evidence quotes with its special
// characters escaped is replaced as the plain one is.
func TestPublicQuotedNames(t *testing.T) {
	t.Parallel()
	const label = "Anna \"the boss\" \\ büro\u00a0lamp"
	r := sample()
	r.Kind, r.Pairing = diagreport.KindComposition, nil
	r.Composition = &diagreport.Composition{Events: []diagreport.CompEvent{
		{Kind: diagreport.CompLabelWritten, Endpoint: 3, FabricIndex: 1, Text: "Lamp"},
		{Kind: diagreport.CompHostName, Endpoint: 3, Text: label},
	}}
	r.Diagnosis = diagreport.Classify(r)
	if !strings.Contains(strings.Join(r.Diagnosis.Evidence, " "), "Anna") {
		t.Fatalf("no evidence quotes the name: %q", r.Diagnosis.Evidence)
	}
	holdsNone(t, r, "Anna", "boss", "büro")
}

// TestPublicOperationalNames: the compressed fabric id and the node id of
// an instance the report names are replaced where a text states one alone,
// in hex or in decimal, and the host name goes from free text too.
func TestPublicOperationalNames(t *testing.T) {
	t.Parallel()
	r := sample()
	r.Kind, r.Pairing = diagreport.KindReachability, nil
	r.Reachability = &diagreport.Reachability{NodeID: "00000000DEADBEEF", Instance: "0A1B2C3D4E5F6071-00000000DEADBEEF"}
	r.Error = "3735928559 is 0xdeadbeef on 0a1b2c3d4e5f6071, seen by kitchen-pi and KITCHEN-PI.local"
	holdsNone(t, r, "deadbeef", "3735928559", "0A1B2C3D4E5F6071", "kitchen-pi")
	p := r.Public()
	if n := strings.Count(p.Error, p.Reachability.NodeID); n != 2 {
		t.Errorf("the node id has another hash in the text: %q, body %q", p.Error, p.Reachability.NodeID)
	}
}

// TestPublicCandidate: a pairing's public variant holds neither side's
// discriminator, nor a candidate's name, rotating id and pairing
// instruction, also where a text quotes them; the candidate's other keys
// stay.
func TestPublicCandidate(t *testing.T) {
	t.Parallel()
	r := sample()
	c := &r.Pairing.Discovery.Candidates[0]
	c.TXT = map[string]string{"VP": "65521+32768", "DN": "Anna's lamp", "RI": "0400AABBCC", "PI": "hold the red button", "PH": "33", "SII": "5000", "XX": "home"}
	r.Error = `the device "Anna's lamp" (hold the red button) did not answer`
	holdsNone(t, r, "Anna", "red button", "0400AABBCC", "3840", `"XX"`)
	txt := r.Public().Pairing.Discovery.Candidates[0].TXT
	if len(txt) != 3 || txt["VP"] != "65521+32768" || txt["PH"] != "33" || txt["SII"] != "5000" {
		t.Errorf("TXT %v", txt)
	}
}
