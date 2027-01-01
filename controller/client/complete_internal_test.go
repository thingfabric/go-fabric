// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/commissioner"
)

// TestCompletionError: only a response with an error code says that the device
// is not on the fabric. A status may follow its commit, so it leaves that open
// as silence does, and one without a fail-safe has nothing left to take back.
func TestCompletionError(t *testing.T) {
	t.Parallel()
	addr := PeerAddress{FabricIndex: 1, NodeID: 0x42}
	lost := errors.New("no answer")
	for _, tc := range []struct {
		name                          string
		code                          gencomm.CommissioningErrorEnum
		err                           error
		kept, unconfirmed, commission bool
	}{
		{name: "ok", kept: true},
		{name: "no fail-safe", code: gencomm.CommissioningErrorNoFailSafe, kept: true},
		{name: "an error code", code: gencomm.CommissioningErrorInvalidAuthentication, commission: true},
		{name: "a status", err: &interaction.StatusError{Status: contract.StatusFailure}, unconfirmed: true, commission: true},
		{name: "no answer", err: lost, unconfirmed: true},
	} {
		err := completionError(addr, tc.code, "", tc.err)
		var ue *commissioner.UnconfirmedError
		if got := errors.As(err, &ue); got != tc.unconfirmed || got && ue.Address != addr {
			t.Errorf("%s: unconfirmed %v, want %v: %v", tc.name, got, tc.unconfirmed, err)
		}
		if errors.Is(err, commissioner.ErrCommissioning) != tc.commission || tc.err != nil && !errors.Is(err, tc.err) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if (err == nil) != tc.kept {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
