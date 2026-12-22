// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"errors"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// TestCarriesStatusAndStatusOf: the status a port's error answers, as the
// dispatcher classifies it (endpoint classifyError) — a host's
// contract.StatusError by value or pointer, wrapped or not, an
// im.StatusCodeError, FAILURE for any other error and for a host status
// naming Success, Success for nil.
func TestCarriesStatusAndStatusOf(t *testing.T) {
	cluster := uint8(0x42)
	for _, tc := range []struct {
		name    string
		err     error
		carries bool
		status  contract.Status
	}{
		{"nil", nil, false, contract.StatusSuccess},
		{"plain", errors.New("radio timeout"), false, contract.StatusFailure},
		{"spec.Errorf", spec.Errorf(contract.StatusBusy, "busy"), true, contract.StatusBusy},
		{"wrapped spec.Errorf", fmt.Errorf("outer: %w", spec.Errorf(contract.StatusNotFound, "gone")), true, contract.StatusNotFound},
		{"host status by value", contract.StatusError{Status: contract.StatusInvalidInState, Message: "no offer of our own"}, true, contract.StatusInvalidInState},
		{"host status by pointer", &contract.StatusError{Status: contract.StatusConstraintError}, true, contract.StatusConstraintError},
		{"host status wrapped", fmt.Errorf("relay: %w", contract.StatusError{Status: contract.StatusTimeout}), true, contract.StatusTimeout},
		{"host status with cluster status", contract.StatusError{Status: contract.StatusFailure, ClusterStatus: &cluster}, true, contract.StatusFailure},
		{"host status naming Success", contract.StatusError{Status: contract.StatusSuccess}, true, contract.StatusFailure},
		{"nil host status pointer", (*contract.StatusError)(nil), false, contract.StatusFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := specserver.CarriesStatus(tc.err); got != tc.carries {
				t.Fatalf("CarriesStatus(%v) = %v, want %v", tc.err, got, tc.carries)
			}
			if got := specserver.StatusOf(tc.err); got != tc.status {
				t.Fatalf("StatusOf(%v) = %s, want %s", tc.err, got, tc.status)
			}
		})
	}
}
