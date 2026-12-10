// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package controller

import (
	"testing"

	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPairOptionsReachTheCommissioner holds review C #82: with Edit gone,
// every commissioning setting a caller states is a field of PairOptions,
// and each reaches the commissioner's options; the zero value keeps the
// commissioner's defaults and rejects a failed attestation.
func TestPairOptionsReachTheCommissioner(t *testing.T) {
	t.Parallel()
	var c *Controller
	indoor := gencomm.RegulatoryLocationTypeIndoor
	wifi := &WiFiNetwork{SSID: "lab", Credentials: "secret12"}
	thread := &ThreadNetwork{}
	terms := &TermsAndConditionsAcknowledgement{Version: 2, Acknowledgements: 1}
	opts := PairOptions{
		NodeID: datatype.NodeID(0x1234), RegulatoryLocation: &indoor, RegulatoryCountryCode: "DE",
		WiFi: wifi, Thread: thread, TermsAndConditions: terms, OnAttestationFailure: attestation.Accept(),
	}
	progressed := false
	o := c.pairOptions(20202021, nil, opts, func(PairingStep) { progressed = true })
	switch {
	case o.Passcode != 20202021, o.NodeID != 0x1234, o.RegulatoryLocation != &indoor, o.RegulatoryCountryCode != "DE",
		o.WiFiNetwork != wifi, o.ThreadNetwork != thread, o.TermsAndConditions != terms, o.OnAttestationFailure.OnFailure == nil:
		t.Fatalf("pairOptions = %+v; want every stated field carried", o)
	}
	o.Progress(commissioner.Step{})
	if !progressed {
		t.Fatal("the progress hook was not the commissioner's")
	}
	if got := opts.keptCode(o, 20202021); got != opts.onboardingCode {
		t.Fatalf("keptCode = %q; want the code kept when the passcode is the code's", got)
	}

	zero := c.pairOptions(1, nil, PairOptions{}, nil)
	if zero.NodeID != 0 || zero.RegulatoryLocation != nil || zero.RegulatoryCountryCode != "" {
		t.Fatalf("zero PairOptions = %+v; want the commissioner's defaults", zero)
	}
	if zero.OnAttestationFailure.Decide == nil && zero.OnAttestationFailure.OnFailure == nil {
		t.Fatal("zero PairOptions: no attestation policy; want attestation.Reject()")
	}

	edited := WithCommissioningEdit(PairOptions{onboardingCode: "MT:code"}, func(o *CommissioningOptions) { o.Passcode = 1 })
	if o := c.pairOptions(2, nil, edited, nil); o.Passcode != 1 || edited.keptCode(o, 2) != "" {
		t.Fatalf("the test seam's passcode: %d, kept %q; want 1 and no code kept", o.Passcode, edited.keptCode(o, 2))
	}
}
