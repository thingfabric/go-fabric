// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestSubscribeAdmittedAtTheQuotaLogsNoRefusal: a SubscribeRequest the
// bridge admits at its fabric's quota, in the place of the fabric's oldest
// subscription, is not logged as a refusal of the subscription manager —
// the first, refused attempt is the step before the eviction, not an
// outcome.
func TestSubscribeAdmittedAtTheQuotaLogsNoRefusal(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logs syncBuffer
		b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"},
			slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		nw := newTestNet()
		serveOn(t, b, nw)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		skipRequiredPortCheck(b)
		if err := b.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = b.Stop(stopCtx)
		})
		mustAttachRoot(t, b, []contract.ClusterServer{&panickingOnRead{}})
		if err := b.Reassemble(ctx); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 1}, nil)
		b.AttachSubscriptionManager(mgr)
		attachPASETestPeer(t, b)

		path := im.ConcreteAttributePath{Endpoint: 0, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Attribute: 0, HasAttribute: true}
		req := im.SubscribeRequest{AttributeRequests: []im.ConcreteAttributePath{path}, KeepSubscriptions: true, MaxIntervalCeiling: 60}
		peerConn, peerAddr := newSubscribeTestPeer(t, nw)
		opcodes := answerReportChunks(b, peerConn)
		for i := range 2 {
			hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: datatype.MessageCounter(200 + i)}
			proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: datatype.ExchangeID(10 + i)}
			done := make(chan error, 1)
			go func() { done <- b.handleSubscribeRequest(ctx, inbound{src: peerAddr, hdr: hdr, proto: proto}, req) }()
			if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeReportData {
				t.Fatalf("subscription %d: first reply opcode = 0x%02X, want ReportData", i+1, op)
			}
			if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeSubscribeResponse {
				t.Fatalf("subscription %d: second reply opcode = 0x%02X, want SubscribeResponse", i+1, op)
			}
			if err := <-done; err != nil {
				t.Fatalf("subscription %d: handleSubscribeRequest: %v", i+1, err)
			}
		}
		if n := mgr.Active(); n != 1 {
			t.Fatalf("mgr.Active() = %d, want 1 (the second admitted in the first's place)", n)
		}
		for line := range strings.SplitSeq(logs.String(), "\n") {
			if strings.Contains(line, "matter.rx.im.subscribe.manager") && strings.Contains(line, "level=WARN") {
				t.Errorf("a subscription admitted at the quota logged a refusal: %s", line)
			}
		}
	})
}
