// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"testing"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// TestResponderKeepsItsOwnSessionParameters: a responder states the
// parameters it was built with, whatever the caller does with the value it
// passed or was handed. That Sigma2 carries them is held by
// secure/case_server_parity_test.go.
func TestResponderKeepsItsOwnSessionParameters(t *testing.T) {
	t.Parallel()
	params := sessionparams.Parameters{SessionIdleInterval: 1000, SessionActiveInterval: 200, SessionActiveThreshold: 4000}
	want := params
	r := NewResponder(ResponderConfig{SessionParameters: &params})
	params.SessionIdleInterval = 1
	for range 2 {
		got := r.SessionParameters()
		if got == nil || *got != want {
			t.Fatalf("session parameters %+v, want %+v", got, want)
		}
		got.SessionActiveInterval = 1
	}
}

// TestInitiator_SessionKeys_BeforeComplete verifies that SessionKeys
// returns ok=false before Sigma2/Sigma3 have been processed.
func TestInitiator_SessionKeys_BeforeComplete(t *testing.T) {
	t.Parallel()
	ini := &Initiator{}
	_, ok := ini.SessionKeys()
	if ok {
		t.Error("expected ok=false from Initiator.SessionKeys before complete")
	}
}

// TestResponder_SessionIdentity_BeforeSigma1 verifies that SessionIdentity
// returns ok=false before any Sigma1 has been processed.
func TestResponder_SessionIdentity_BeforeSigma1(t *testing.T) {
	t.Parallel()
	r := &Responder{}
	_, _, ok := r.identityForTest()
	if ok {
		t.Error("SessionIdentity returned ok=true before Sigma1")
	}
}
