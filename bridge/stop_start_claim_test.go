// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// sensorListeners is how many callbacks a started bridge holds on the
// source of one bridged measurement endpoint: the endpoint's own
// ([Bridge.rewireMeasurementListeners]) and the one of the cluster server
// that hands its source's notifier on.
const sensorListeners = 2

// countingSensor is a temperature source that counts the callbacks the
// bridge has registered with it and not unregistered. Its server reads it
// on every read and registers no callback of its own but hands the bridge's
// on, so every callback counted is the bridge's.
type countingSensor struct{ live atomic.Int32 }

func (*countingSensor) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementTemperature
}

func (*countingSensor) MatterFloatValue(context.Context) (float64, bool) { return 20, true }

func (s *countingSensor) OnMatterValueChanged(func(context.Context)) func() {
	s.live.Add(1)
	var once sync.Once
	return func() { once.Do(func() { s.live.Add(-1) }) }
}

// heldPaseHandler keeps the handler of a PBKDFParamRequest running until
// it is released: a handler in flight, which Stop waits for.
type heldPaseHandler struct {
	noopPaseHandler
	entered, release chan struct{}
}

func (h heldPaseHandler) ProcessPBKDFParamRequest([]byte) (mrp.HandshakeReply, error) {
	close(h.entered)
	<-h.release
	return mrp.HandshakeReply{}, ErrPaseHandlerMissing
}

// TestStartDuringStopIsRefused: a Stop that is still waiting for the
// handlers in flight has not stopped the bridge, and a Start in that
// window is refused — with ErrStopped since a bridge is single-run
// (R2-P2-stop-05), with ErrAlreadyStarted before. Before review II Stop gave the
// start claim back first and went on to tear down afterwards — the host's
// value and switch listeners, the advertiser, the servers' transitions,
// the commissioning window's timer — so a Start in between had the run it
// had just wired taken apart under it: it served, but no value change
// reached a subscriber until the next Reassemble (R2-P0-rv-A06).
func TestStartDuringStopIsRefused(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := &countingSensor{}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, nw := newStartedBridgeWithSnapshotterNet(t, func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("temp"), DeviceType: 0x0302,
				FriendlyName: "Temperature", Measurement: src,
			}}}})
		})
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{}, nil))
		if got := src.live.Load(); got != sensorListeners {
			t.Fatalf("%d listeners on the started bridge, want %d", got, sensorListeners)
		}

		// A handler in flight: Stop waits for it.
		held := heldPaseHandler{entered: make(chan struct{}), release: make(chan struct{})}
		b.attachSharedPaseHandler(held)
		peer := memPeer(t, nw)
		hdr := message.Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
		proto := message.ProtocolHeader{Initiator: true, Opcode: uint8(mrp.SCOpcodePBKDFParamRequest), ExchangeID: 7, ProtocolID: mrp.SecureChannelProtocolID}
		if _, err := peer.WriteToUDP(append(headerBytes(hdr), headerBytes(proto)...), bridgeUDPAddr(t, b)); err != nil {
			t.Fatalf("send: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		select {
		case <-held.entered:
		case <-ctx.Done():
			t.Fatal("the handler never ran")
		}

		// Stop cancels the serve context on its way into the wait for the
		// handler, which is still running.
		serving := b.handlerContext()
		stopped := make(chan error, 1)
		go func() { stopped <- b.Stop(ctx) }()
		select {
		case <-serving.Done():
		case <-ctx.Done():
			t.Fatal("Stop never cancelled the serve context")
		}

		skipRequiredPortCheck(b)
		startErr := b.Start(ctx)
		close(held.release)
		if err := <-stopped; err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if !errors.Is(startErr, ErrStopped) {
			b.mu.RLock()
			started := b.started
			b.mu.RUnlock()
			t.Errorf("Start while Stop was waiting: %v, want ErrStopped (the bridge is started: %v, with %d host listeners)", startErr, started, src.live.Load())
		}
		if got := src.live.Load(); got != 0 {
			t.Errorf("%d host listeners registered after Stop returned, want 0", got)
		}
		// Once Stop has returned the claim is free again.
		if b.startClaim.Load() {
			t.Error("the start claim is still held after Stop returned")
		}
	})
}
