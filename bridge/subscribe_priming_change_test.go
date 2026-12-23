// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/transport/message"
)

// changingOnRead is a root cluster server whose first read — the one the
// Subscribe's priming report makes — changes the attribute it is being
// read for, the way a server's state can move while a priming report is
// collected.
type changingOnRead struct {
	once     sync.Once
	onChange func()
}

func (c *changingOnRead) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != 0 {
		return nil, false
	}
	c.once.Do(c.onChange)
	return false, true
}

// MatterDescribe implements [contract.ClusterServer].
func (c *changingOnRead) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0006, []datatype.AttributeID{0}...)
	d.Reportable = []datatype.AttributeID{0}
	return d
}

func (*changingOnRead) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*changingOnRead) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func changingPath() im.ConcreteAttributePath {
	return im.ConcreteAttributePath{Endpoint: 0, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Attribute: 0, HasAttribute: true}
}

// TestHandleSubscribeRequest_ChangeDuringPrimingReadIsReported pins the
// order of admission and priming read: a change made while the priming
// data is collected reaches the subscriber in its first report after the
// SubscribeResponse. matter.js attaches the subscription's change
// handlers before it reads the initial report
// (packages/node/src/node/server/ServerSubscription.ts:751-759 at
// effbe2151); a bridge that read first and admitted after lost the change
// (the controller-side CI flake "flips requiresAwait when a registered
// DSLS peer switches SIT→LIT at runtime": the device's OperatingMode
// flipped inside the recreated subscription's priming read).
func TestHandleSubscribeRequest_ChangeDuringPrimingReadIsReported(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var (
			mgr      *subscription.Manager
			reported = make(chan []im.ConcreteAttributePath, 4)
		)
		srv := &changingOnRead{}
		srv.onChange = func() { mgr.OnAttributeChanged(changingPath()) }
		b, nw := newStartedBridgeNet(t)
		mustAttachRoot(t, b, []contract.ClusterServer{srv})
		if err := b.Reassemble(context.Background()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		mgr = newSpiedManager(subscription.Config{}, func(_ context.Context, _ *subscription.Subscription, paths []im.ConcreteAttributePath) {
			reported <- paths
		}, nil)
		attachSpied(b, mgr)
		attachPASETestPeer(t, b) // the PASE auth mode, not fabric 0, grants

		peerConn, peerAddr := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 103}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{
			AttributeRequests:  []im.ConcreteAttributePath{changingPath()},
			MinIntervalFloor:   0,
			MaxIntervalCeiling: 60,
		}

		opcodes := answerReportChunks(b, peerConn)
		done := make(chan error, 1)
		go func() {
			done <- b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req)
		}()
		if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeReportData {
			t.Fatalf("first reply opcode = 0x%02X, want ReportData", op)
		}
		if op := nextSubscribeOpcode(t, opcodes); op != im.OpcodeSubscribeResponse {
			t.Fatalf("second reply opcode = 0x%02X, want SubscribeResponse", op)
		}
		if err := <-done; err != nil {
			t.Fatalf("handleSubscribeRequest: %v", err)
		}
		if n := mgr.Active(); n != 1 {
			t.Fatalf("mgr.Active() = %d, want 1", n)
		}

		// The change marked the priming subscription dirty; the first tick
		// past MinInterval reports it.
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		paths, _ := recvWithin(t, reported, 3*time.Second, "the change made during the priming read was not reported: the subscription was admitted after the read")
		if len(paths) != 1 || paths[0] != changingPath() {
			t.Fatalf("reported %v, want the changed path alone", paths)
		}
	})
}

// panickingOnRead is a root cluster server whose read of attribute 0
// panics once armed.
type panickingOnRead struct{ armed atomic.Bool }

func (p *panickingOnRead) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != 0 {
		return nil, false
	}
	if p.armed.Load() {
		panic("test: a cluster server's read panics")
	}
	return false, true
}

// MatterDescribe implements [contract.ClusterServer].
func (p *panickingOnRead) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0006, []datatype.AttributeID{0}...)
	d.Reportable = []datatype.AttributeID{0}
	return d
}

func (*panickingOnRead) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*panickingOnRead) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// TestHandleSubscribeRequest_PanicLeavesNoPrimingSubscription: a
// Subscribe whose handler ends in a panic between the admission and the
// SubscribeResponse — a cluster server's read in the priming report,
// recovered by the transport above the handler — leaves no subscription
// behind. A priming subscription is skipped by the
// KeepSubscriptions=false teardown and by the session replacement, so one
// left there sent nothing and held its place in the fabric's quota until
// its session closed.
func TestHandleSubscribeRequest_PanicLeavesNoPrimingSubscription(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		srv := &panickingOnRead{}
		mustAttachRoot(t, b, []contract.ClusterServer{srv})
		if err := b.Reassemble(context.Background()); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		srv.armed.Store(true)
		mgr := subscription.NewManager(subscription.Config{}, nil)
		attachSpied(b, mgr)
		attachPASETestPeer(t, b)

		_, peerAddr := newSubscribeTestPeer(t, nw)
		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 104}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 2}
		req := im.SubscribeRequest{
			AttributeRequests:  []im.ConcreteAttributePath{changingPath()},
			MaxIntervalCeiling: 60,
		}
		recovered := func() (p any) {
			defer func() { p = recover() }()
			_ = b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req)
			return nil
		}()
		if recovered == nil {
			t.Fatal("the read did not panic: the test checks nothing")
		}
		if n := mgr.Active(); n != 0 {
			t.Fatalf("%d subscriptions left after the handler panicked, want 0", n)
		}
	})
}
