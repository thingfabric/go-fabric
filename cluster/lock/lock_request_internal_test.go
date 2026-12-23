// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock

import (
	"testing"

	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// TestLockRequestReadsBothFormsAndRefusesANilPointer (review of PR A, L3
// of reviewer 3): lockRequest reads a lock command's generated request by
// value and by pointer, and a typed nil pointer is refused INVALID_COMMAND
// instead of dereferenced.
func TestLockRequestReadsBothFormsAndRefusesANilPointer(t *testing.T) {
	t.Parallel()
	pin := []byte("1234")
	for _, fields := range []any{
		lockdef.UnlockWithTimeoutRequest{Timeout: 7, PinCode: &pin},
		&lockdef.UnlockWithTimeoutRequest{Timeout: 7, PinCode: &pin},
	} {
		gotPin, timeout, err := lockRequest(fields)
		if err != nil || gotPin == nil || string(*gotPin) != "1234" || timeout == nil || *timeout != 7 {
			t.Fatalf("lockRequest(%T) = %v, %v, %v", fields, gotPin, timeout, err)
		}
	}
	if pin, timeout, err := lockRequest(nil); err != nil || pin != nil || timeout != nil {
		t.Fatalf("lockRequest(nil) = %v, %v, %v, want nothing", pin, timeout, err)
	}
	for _, fields := range []any{(*lockdef.LockDoorRequest)(nil), (*lockdef.UnlockWithTimeoutRequest)(nil)} {
		if _, _, err := lockRequest(fields); specserver.StatusOf(err) != contract.StatusInvalidCommand {
			t.Fatalf("lockRequest(%T nil) = %v, want INVALID_COMMAND", fields, err)
		}
	}
}
