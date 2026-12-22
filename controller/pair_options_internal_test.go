// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPairOptionsReachTheCommissioner holds review C #82: with Edit gone,
// every commissioning setting a caller states is a field of PairOptions,
// and each reaches the commissioner's options; the zero value keeps the
// commissioner's defaults and rejects a failed attestation.
func TestPairOptionsReachTheCommissioner(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	c := &Controller{log: log}
	indoor := gencomm.RegulatoryLocationTypeIndoor
	wifi := &WiFiNetwork{SSID: "lab", Credentials: "secret12"}
	thread := &ThreadNetwork{}
	terms := &TermsAndConditionsAcknowledgement{Version: 2, Acknowledgements: 1}
	jf := &JointFabricOptions{}
	timing := &client.Timing{}
	opts := PairOptions{
		NodeID: datatype.NodeID(0x1234), RegulatoryLocation: &indoor, RegulatoryCountryCode: "DE",
		WiFi: wifi, Thread: thread, TermsAndConditions: terms, OnAttestationFailure: attestation.Policy{On: attestation.Accept},
		CATs: []uint32{0xFFFF_0001}, JointFabric: jf, PASETimeout: 7 * time.Second,
		CASEConnectionTimeout: 9 * time.Second, CASEConnectionTiming: timing,
	}
	progressed := false
	o := c.pairOptions(20202021, nil, opts, func(context.Context, PairingStep) { progressed = true })
	switch {
	case o.Passcode != 20202021, o.NodeID != 0x1234, o.RegulatoryLocation != &indoor, o.RegulatoryCountryCode != "DE",
		o.WiFiNetwork != wifi, o.ThreadNetwork != thread, o.TermsAndConditions != terms, o.OnAttestationFailure.On != attestation.Accept,
		len(o.CATs) != 1 || o.CATs[0] != 0xFFFF_0001, o.JointFabric != jf, o.Timeout != 7*time.Second,
		o.CASEConnectionTimeout != 9*time.Second, o.CASEConnectionTiming != timing,
		o.Logger != log:
		t.Fatalf("pairOptions = %+v; want every stated field carried", o)
	}
	o.Progress(context.Background(), commissioner.Step{})
	if !progressed {
		t.Fatal("the progress hook was not the commissioner's")
	}
	if got := opts.keptCode(o, 20202021); got != opts.onboardingCode {
		t.Fatalf("keptCode = %q; want the code kept when the passcode is the code's", got)
	}

	zero := c.pairOptions(1, nil, PairOptions{}, nil)
	if zero.NodeID != 0 || zero.RegulatoryLocation != nil || zero.RegulatoryCountryCode != "" || zero.CATs != nil ||
		zero.JointFabric != nil || zero.Timeout != 0 || zero.CASEConnectionTimeout != 0 || zero.CASEConnectionTiming != nil {
		t.Fatalf("zero PairOptions = %+v; want the commissioner's defaults", zero)
	}
	if zero.OnAttestationFailure.Decide != nil || zero.OnAttestationFailure.On != attestation.Reject {
		t.Fatal("zero PairOptions do not reject a failed attestation")
	}

	edited := WithCommissioningEdit(PairOptions{onboardingCode: "MT:code"}, func(o *CommissioningOptions) { o.Passcode = 1 })
	if o := c.pairOptions(2, nil, edited, nil); o.Passcode != 1 || edited.keptCode(o, 2) != "" {
		t.Fatalf("the test seam's passcode: %d, kept %q; want 1 and no code kept", o.Passcode, edited.keptCode(o, 2))
	}
}

// TestPairRefusesANonOperationalNodeID: a stated PairOptions.NodeID
// outside the operational range is ErrConfiguration before the entry's
// own checks run and before anything is sent (review C #82, note 8).
func TestPairRefusesANonOperationalNodeID(t *testing.T) {
	t.Parallel()
	var c *Controller
	prepared := false
	prepare := func() (pairRequest, error) { prepared = true; return pairRequest{}, errors.New("prepared") }
	for _, id := range []datatype.NodeID{datatype.MaxOperationalNodeID + 1, 0xFFFF_FFFF_FFFF_FFFF} {
		if _, err := c.pair(context.Background(), PairOptions{NodeID: id}, prepare, nil); !errors.Is(err, ErrConfiguration) {
			t.Fatalf("NodeID %#x: %v; want ErrConfiguration", uint64(id), err)
		}
	}
	if prepared {
		t.Fatal("the entry's checks ran before the node id's")
	}
	if _, err := c.pair(context.Background(), PairOptions{NodeID: datatype.MinOperationalNodeID}, prepare, nil); err == nil || errors.Is(err, ErrConfiguration) || !prepared {
		t.Fatalf("operational NodeID: %v; want the entry's own result", err)
	}
}
