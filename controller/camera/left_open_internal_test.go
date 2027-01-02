// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"errors"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/controller/client"
)

// TestLeftOpenOfACommandNeverSent: an error that says the camera was never
// sent the command leaves nothing open; any other one without an answer does.
func TestLeftOpenOfACommandNeverSent(t *testing.T) {
	t.Parallel()
	for _, err := range []error{&client.PeerUnreachableError{}, &client.ICDPeerAsleepError{}, &client.ICDPeerNotAwaitedError{}, client.ErrNotCommissioned, client.ErrClosed} {
		if leftOpen(fmt.Errorf("offer: %w", err)) {
			t.Errorf("%T leaves the command open, want it never sent", err)
		}
	}
	if !leftOpen(errors.New("no answer")) {
		t.Error("an unanswered command is not left open")
	}
}
