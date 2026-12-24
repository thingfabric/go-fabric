// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// A port of "removes all sessions when removing fabric", matter.js
// packages/protocol/test/fabric/FabricTest.ts:148-210 at effbe2151.
//
// matter.js calls Fabric.delete(currentExchange); the Go removal inside the
// RemoveFabric command is Bridge.EmitFabricRemoved, the session
// registry being the operational manager. The CloseSession each other
// session is told with is TestEmitFabricRemoved_InvokingSessionLast's.

import (
	"context"
	"errors"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/operational"
)

func TestFabricRemoveFromSession(t *testing.T) {
	t.Parallel()

	t.Run("removes all sessions when removing fabric", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			nw := newTestNet()
			dev := startResumeDevice(t, nw, newMemSubscriptionStore(), nil)
			const (
				session1 = uint16(1) // session1 = new NodeSession, FabricTest.ts:157-168
				session2 = uint16(2) // session2 = new NodeSession, FabricTest.ts:171-182; the exchange's session
			)
			for _, sid := range []uint16{session1, session2} {
				if _, err := openAt(dev.sessions, datatype.SessionID(sid), false, resumeFabricIndex, datatype.NodeID(resumeDeviceNode), datatype.NodeID(resumeCtrlNode), 0x8d4b, nil, peerLossKeys(t)); err != nil {
					t.Fatal(err)
				}
			}
			deleted := false
			dev.br.SetOnFabricRemoved(func(idx datatype.FabricIndex) { deleted = idx == resumeFabricIndex })

			after := &im.AfterResponse{}
			ctx := mattercore.WithInvokeSessionID(im.WithAfterResponse(context.Background(), after), datatype.SessionID(session2))
			dev.br.EmitFabricRemoved(ctx, resumeFabricIndex)

			if _, err := dev.sessions.Get(datatype.SessionID(session1)); !errors.Is(err, operational.ErrSessionNotFound) {
				t.Errorf("session 1: %v, want deleted", err)
			}
			// Not destroyed directly: the session of the fabric removal closes
			// once its exchange ends (session2Deleted, FabricTest.ts:206-207).
			if _, err := dev.sessions.Get(datatype.SessionID(session2)); err != nil {
				t.Errorf("session 2 before its exchange ended: %v, want open", err)
			}
			if !deleted {
				t.Error("fabric deleted event not emitted")
			}
			after.Run()
			if _, err := dev.sessions.Get(datatype.SessionID(session2)); !errors.Is(err, operational.ErrSessionNotFound) {
				t.Errorf("session 2 after its exchange: %v, want closed", err)
			}
		})
	})
}
