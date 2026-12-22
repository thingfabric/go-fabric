// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestServerBaseAnswersEveryWriteAndInvokeWithItsStatus: an embedded
// ServerBase answers a write UNSUPPORTED_WRITE naming no changed attribute,
// and a command UNSUPPORTED_COMMAND with no response.
func TestServerBaseAnswersEveryWriteAndInvokeWithItsStatus(t *testing.T) {
	t.Parallel()
	var b contract.ServerBase
	changed, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001, uint8(1))
	var se contract.StatusError
	if changed != nil || !errors.As(err, &se) || se.Status != contract.StatusUnsupportedWrite {
		t.Errorf("write: %v, %v; want no change and UNSUPPORTED_WRITE", changed, err)
	}
	resp, err := b.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x02, nil)
	if resp != nil || !errors.As(err, &se) || se.Status != contract.StatusUnsupportedCommand {
		t.Errorf("invoke: %v, %v; want no response and UNSUPPORTED_COMMAND", resp, err)
	}
}
