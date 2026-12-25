// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package subscription

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestSessionSubscriptionsChangedHook: the hook fires with the session id
// when a subscription is added on it and again when CloseSession closes it,
// until it is stopped (matter.js SessionManager subscriptionsChanged,
// SessionManager.ts:315-325 at effbe2151; observed in
// SessionsBehavior.ts:55, :76-95). matter.js stays silent for a session that
// is closing (session.isClosing, SessionManager.ts:317-319); here the hook
// fires for that too.
func TestSessionSubscriptionsChangedHook(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{})
	var seen []uint16
	stop := m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
	sub, err := m.Subscribe(SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 5, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
		AttributePaths: []im.ConcreteAttributePath{{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.CloseSession(sub.CurrentSessionID())
	if want := []uint16{5, 5}; !slices.Equal(seen, want) {
		t.Fatalf("hook saw %v, want %v (added, closed)", seen, want)
	}
	stop()
	if _, err := m.Subscribe(SubscribeArgs{
		FabricIndex: 1, PeerNodeID: 0xC0, SessionID: 6, MinIntervalFloor: 1, MaxIntervalCeiling: 10,
		AttributePaths: []im.ConcreteAttributePath{{}},
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Errorf("a detached hook fired: %v", seen)
	}
}

// TestSessionSubscriptionsChangedHookOnRestore: a former subscription
// restored on a session after a restart is a subscription added on it —
// the hook fires for it as for one Subscribe admits.
func TestSessionSubscriptionsChangedHookOnRestore(t *testing.T) {
	t.Parallel()
	m := newTestManager(Config{MaxIntervalCeilingSeconds: 60})
	var seen []uint16
	m.OnSessionSubscriptionsChanged(func(id datatype.SessionID) { seen = append(seen, uint16(id)) })
	if _, err := m.Restore(samplePeerSubscription(), 0x4242, nil); err != nil {
		t.Fatal(err)
	}
	if want := []uint16{0x4242}; !slices.Equal(seen, want) {
		t.Fatalf("hook saw %v after Restore, want %v", seen, want)
	}
}
