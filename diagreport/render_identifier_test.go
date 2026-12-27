// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/diagreport"
)

// TestMarkdownIdentifier: the input line of a pairing by identifier and
// passcode names the identifier; the public variant hashes an instance id
// in the line and in every text that names it.
func TestMarkdownIdentifier(t *testing.T) {
	t.Parallel()
	line := func(in diagreport.Input) string {
		in.Entry, in.Transport, in.Network = "pair-passcode", "search", "none"
		r := &diagreport.Report{Kind: diagreport.KindPairing, Pairing: &diagreport.Pairing{Input: in}}
		_, rest, _ := strings.Cut(r.Markdown(diagreport.Full), "| Input | ")
		got, _, _ := strings.Cut(rest, " |")
		return got
	}
	for want, in := range map[string]diagreport.Input{
		"any commissionable device": {Identifier: "any"},
		"instance ABCDEF0123456789": {Identifier: "instance", Instance: "ABCDEF0123456789"},
		"device type 0x0100":        {Identifier: "device-type", DeviceType: new(uint32(0x100))},
		"discriminator 15 (short)":  {Identifier: "short-discriminator", Discriminator: u16(15), ShortDiscriminator: true},
		"VID 0xFFF1":                {Identifier: "vendor", VendorID: u16(0xFFF1)},
		"VID/PID 0xFFF1/0x8001":     {Identifier: "vendor", VendorID: u16(0xFFF1), ProductID: u16(0x8001)},
		"PID 0x8001":                {Identifier: "product", ProductID: u16(0x8001)},
	} {
		if got := line(in); got != "pair-passcode, "+want+", transport search, network none" {
			t.Errorf("input line %q, want it to name %q", got, want)
		}
	}
	const instance = "ABCDEF0123456789"
	r := &diagreport.Report{
		Kind: diagreport.KindPairing, Salt: []byte("a salt"), Error: "nothing found for " + instance,
		Pairing: &diagreport.Pairing{Input: diagreport.Input{Identifier: "instance", Instance: instance}},
	}
	p := r.Public()
	if !strings.HasPrefix(p.Pairing.Input.Instance, "instance-") || p.Error != "nothing found for "+p.Pairing.Input.Instance {
		t.Fatalf("public input %+v, error %q", p.Pairing.Input, p.Error)
	}
	if r.Pairing.Input.Instance != instance {
		t.Fatal("the full report lost its instance id")
	}
}
