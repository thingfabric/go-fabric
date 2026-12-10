// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package im_test

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// TestContractStatusesAreTheEngines (R2-P5-apidev-15): the statuses
// contract names for a host are the engine's values. The privileges were
// checked here too until #33 made datatype.Privilege the one type.
func TestContractStatusesAreTheEngines(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		contract uint8
		engine   im.StatusCode
	}{
		{"Failure", contract.StatusFailure, im.StatusFailure},
		{"InvalidCommand", contract.StatusInvalidCommand, im.StatusInvalidCommand},
		{"ConstraintError", contract.StatusConstraintError, im.StatusConstraintError},
		{"UnsupportedWrite", contract.StatusUnsupportedWrite, im.StatusUnsupportedWrite},
		{"ResourceExhausted", contract.StatusResourceExhausted, im.StatusResourceExhausted},
		{"NotFound", contract.StatusNotFound, im.StatusNotFound},
		{"Busy", contract.StatusBusy, im.StatusBusy},
		{"InvalidInState", contract.StatusInvalidInState, im.StatusInvalidInState},
		{"Timeout", contract.StatusTimeout, im.StatusTimeout},
	} {
		if im.StatusCode(c.contract) != c.engine {
			t.Errorf("contract.Status%s = %#x, im's is %#x", c.name, c.contract, uint8(c.engine))
		}
	}
}
