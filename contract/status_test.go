// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"errors"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestStatusErrorText: the text names the status, the cluster status when
// set and the message, and a wrapped StatusError is found by errors.As by
// value.
func TestStatusErrorText(t *testing.T) {
	t.Parallel()
	cs := uint8(0x42)
	for _, c := range []struct {
		err  contract.StatusError
		want string
	}{
		{contract.StatusError{Status: contract.StatusTimeout}, "matter status 0x94"},
		{contract.StatusError{Status: 0x01, ClusterStatus: &cs}, "matter status 0x01, cluster status 0x42"},
		{contract.StatusError{Status: 0x87, Message: "out of range"}, "matter status 0x87: out of range"},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("Error() %q, want %q", got, c.want)
		}
	}
	var v contract.StatusError
	if !errors.As(fmt.Errorf("x: %w", contract.StatusError{Status: 0x9C}), &v) || v.Status != 0x9C {
		t.Fatal("a wrapped value is not found")
	}
}

// TestStatusString: each spelled label, and the default branch.
func TestStatusString(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code contract.Status
		want string
	}{
		{contract.StatusSuccess, "Success"},
		{contract.StatusFailure, "Failure"},
		{contract.StatusUnsupportedAttribute, "UnsupportedAttribute"},
		{contract.StatusUnsupportedCommand, "UnsupportedCommand"},
		{contract.StatusUnsupportedCluster, "UnsupportedCluster"},
		{contract.StatusUnsupportedEndpoint, "UnsupportedEndpoint"},
		{contract.StatusUnsupportedWrite, "UnsupportedWrite"},
		{contract.StatusUnsupportedRead, "UnsupportedRead"},
		{contract.StatusInvalidAction, "InvalidAction"},
		{contract.StatusInvalidCommand, "InvalidCommand"},
		{contract.StatusConstraintError, "ConstraintError"},
		{contract.StatusResourceExhausted, "ResourceExhausted"},
		{contract.StatusBusy, "Busy"},
		{contract.StatusTimeout, "Timeout"},
		{contract.Status(0xEE), "Status(0xEE)"}, // default branch
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			got := tc.code.String()
			if got != tc.want {
				t.Errorf("Status(0x%02X).String() = %q, want %q", uint8(tc.code), got, tc.want)
			}
		})
	}
}

// TestStatusIsSuccess: only 0x00 is success.
func TestStatusIsSuccess(t *testing.T) {
	t.Parallel()
	if !contract.StatusSuccess.IsSuccess() {
		t.Error("StatusSuccess.IsSuccess() = false")
	}
	for _, s := range []contract.Status{contract.StatusFailure, contract.StatusConstraintError, contract.Status(0xFF)} {
		if s.IsSuccess() {
			t.Errorf("%s.IsSuccess() = true", s)
		}
	}
}
