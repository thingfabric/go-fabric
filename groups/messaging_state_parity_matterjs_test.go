// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package groups

// The describe "receptionStateFor" of matter.js
// packages/protocol/test/groups/MessagingStateTest.ts at effbe2151: the
// reception state of group messages per source node and key. The describes
// "storage" and "legacy group data counter migration" are not ported.
//
// matter.js MessagingState.receptionStateFor is the Manager's
// receptionWindow in Go.

import (
	"testing"
)

func TestMessagingStateReceptionStateFor(t *testing.T) {
	t.Parallel()

	t.Run("returns a stable instance per (source node, key)", func(t *testing.T) {
		t.Parallel()
		m, _ := newTestManager(t)
		key := opKey{1, 2, 3} // `key`, MessagingStateTest.ts:12, padded to a key's length
		first := window(m, key[:], 1)
		if window(m, key[:], 1) != first {
			t.Error("receptionStateFor(1, key) returned a new instance")
		}
		if window(m, key[:], 2) == first {
			t.Error("receptionStateFor(2, key) returned the instance of node 1")
		}
	})
}
