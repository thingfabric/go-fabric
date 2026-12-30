// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

// A port of matter.js packages/node/test/node/PaseBleChannelCloseTest.ts at
// 2fc8945be (#4908, #4922): no PASE session outlives its commissioning
// channel, whether the channel goes during PASE, while the session is being
// made, or in the commissioning flow. SilentBleChannel there is losingChannel
// here, and ForwardingBleChannel, whose device is behind TCP, is
// forwardingChannel, whose device is a node behind UDP on loopback.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/btp"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// errBLEGone is the test channels' ClosedCause: like ble.ErrChannelClosed
// (matter.js BleChannelClosedError) it wraps btp.ErrDisconnected.
var errBLEGone = fmt.Errorf("test: BLE channel closed: %w", btp.ErrDisconnected)

// losingChannel is a BLE link that is gone with the first message sent on it
// (SilentBleChannel, PaseBleChannelCloseTest.ts:35-62).
type losingChannel struct {
	mgr       *exchange.Manager
	closed    chan struct{}
	loseOnce  sync.Once
	lostAt    atomic.Int64
	closes    atomic.Int32
	closedAt  atomic.Int64
	closeOnce sync.Once
}

func (c *losingChannel) Send(*net.UDPAddr, []byte) error {
	c.loseOnce.Do(func() {
		c.lostAt.Store(time.Now().UnixNano())
		c.closeOnce.Do(func() { close(c.closed) })
	})
	return nil
}
func (c *losingChannel) Exchanges() *exchange.Manager { return c.mgr }
func (c *losingChannel) Route() route.Route           { return route.BLE("test") }
func (c *losingChannel) Closed() <-chan struct{}      { return c.closed }
func (c *losingChannel) ClosedCause() error           { return errBLEGone }
func (c *losingChannel) PeripheralAddress() string    { return "" }
func (c *losingChannel) Close(context.Context) error {
	c.closedAt.CompareAndSwap(0, time.Now().UnixNano())
	c.closes.Add(1)
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

// forwardingChannel is a [Channel] to a real node, by UDP, so PASE succeeds;
// the test says when the link is lost (ForwardingBleChannel,
// PaseBleChannelCloseTest.ts:64-112).
type forwardingChannel struct {
	mgr       *exchange.Manager
	peer      *net.UDPAddr
	closed    chan struct{}
	closeOnce sync.Once
}

func (c *forwardingChannel) Exchanges() *exchange.Manager { return c.mgr }
func (c *forwardingChannel) Route() route.Route           { return route.FromUDPAddr(c.peer) }
func (c *forwardingChannel) Closed() <-chan struct{}      { return c.closed }
func (c *forwardingChannel) ClosedCause() error           { return errBLEGone }
func (c *forwardingChannel) PeripheralAddress() string    { return "" }
func (c *forwardingChannel) loseLink()                    { c.closeOnce.Do(func() { close(c.closed) }) }

func (c *forwardingChannel) Close(context.Context) error {
	c.loseLink()
	return nil
}

func newForwardingChannel(t *testing.T, peer *net.UDPAddr, onInbound func(c *forwardingChannel, b []byte)) *forwardingChannel {
	t.Helper()
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := exchange.NewManager(l, exchange.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	c := &forwardingChannel{mgr: mgr, peer: peer, closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.Serve(ctx, func(b []byte, src *net.UDPAddr) {
			mgr.HandleMessage(b, route.FromUDPAddr(src))
			if onInbound != nil {
				onInbound(c, b)
			}
		})
	}()
	t.Cleanup(func() {
		_ = mgr.Close(context.Background())
		cancel()
		<-served
	})
	return c
}

// paseStatusReport reports a datagram that is the device's StatusReport on
// the unsecured session — the end of a successful PASE.
func paseStatusReport(b []byte) bool {
	hdr, n, err := message.UnmarshalHeader(b)
	if err != nil || hdr.SessionID != 0 {
		return false
	}
	proto, _, err := message.UnmarshalProtocolHeader(b[n:])
	return err == nil && proto.ProtocolID == 0 && proto.Opcode == 0x40
}

// channelCommissioner is a commissioner whose context is a peer-less UDP
// manager: the commissioning runs over the channel.
func channelCommissioner(t *testing.T) (*Commissioner, *Fabric) {
	t.Helper()
	authority, err := ca.New(context.Background(), ca.Config{})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := NewFabric(context.Background(), authority, FabricConfig{FabricID: 7, RootNodeID: 1, VendorID: 0xFFF1})
	if err != nil {
		t.Fatal(err)
	}
	udpMgr, err := exchange.NewManager(&blackhole{closed: make(chan struct{})}, exchange.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udpMgr.Close(context.Background()) })
	return &Commissioner{cfg: Context{Exchanges: udpMgr, Clock: clock.System{}}, log: discard()}, fabric
}

// commissionOverForwarding commissions a node on loopback over a
// forwardingChannel and reports the PASE step's outcome.
func commissionOverForwarding(t *testing.T, onInbound func(c *forwardingChannel, b []byte), afterPASE func(c *forwardingChannel)) (StepPhase, error) {
	t.Helper()
	_, addr := startNode(t, nil, "127.0.0.1:0")
	ch := newForwardingChannel(t, addr, onInbound)
	ctl := newController(t, discovery.NewNames(newFakeMDNS(), discard()), "127.0.0.1:0")
	c, fabric := ctl.com, ctl.fabric
	if afterPASE != nil {
		c.afterPASE = func() { afterPASE(ch) }
	}
	var pase atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := c.Commission(ctx, Options{
		Fabric: fabric, Passcode: nodePasscode, NodeID: datatype.NodeID(commissionedNode), Channel: ch, Timeout: 20 * time.Second,
		Progress: func(_ context.Context, s Step) {
			if s.Name == StepPASE && s.Phase != StepStarted {
				pase.Store(int32(s.Phase))
			}
		},
	})
	return StepPhase(pase.Load()), err
}

func TestPaseBleChannelClose(t *testing.T) {
	t.Parallel()

	t.Run("ends the PASE session as soon as its BLE channel closes and fails after the channel is released", func(t *testing.T) {
		t.Parallel()
		ch := &losingChannel{closed: make(chan struct{})}
		mgr, err := exchange.NewManager(ch, exchange.Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = mgr.Close(context.Background()) }()
		ch.mgr = mgr
		c, fabric := channelCommissioner(t)
		// matter.js gives PASE 90 s; the caller's bound here is 10 s, so a
		// PASE that waits for the device fails on it instead.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err = c.Commission(ctx, Options{OnAttestationFailure: unjudged, Fabric: fabric, Passcode: 20202021, Channel: ch, Timeout: 90 * time.Second})
		if !errors.Is(err, errBLEGone) {
			t.Fatalf("Commission: %v, want the channel's close as the cause", err)
		}
		wantUnreached(t, err)
		if lost, closedAt := ch.lostAt.Load(), ch.closedAt.Load(); closedAt == 0 || time.Duration(closedAt-lost) >= 5*time.Second {
			t.Fatalf("the channel was released %v after its loss", time.Duration(closedAt-lost))
		}
		if n := ch.closes.Load(); n != 1 {
			t.Fatalf("channel closed %d times before the failure", n)
		}
	})

	t.Run("does not use a PASE session whose BLE channel closed while the session was created", func(t *testing.T) {
		t.Parallel()
		// The link goes once PASE returned the session and the watch during
		// PASE ended (Commissioner.afterPASE) — matter.js loses it in
		// sessions.added (PaseBleChannelCloseTest.ts:229-233), as deterministic: the check after PASE
		// must refuse the session.
		phase, err := commissionOverForwarding(t, nil, (*forwardingChannel).loseLink)
		if !errors.Is(err, errBLEGone) {
			t.Fatalf("Commission: %v, want the channel's close as the cause", err)
		}
		wantUnreached(t, err)
		if phase != StepFailed {
			t.Fatalf("PASE step %v, want failed: the commissioner used a session whose channel had closed", phase)
		}
	})

	t.Run("closes the PASE session when its BLE channel closes during the commissioning flow", func(t *testing.T) {
		t.Parallel()
		var pased atomic.Bool
		var once sync.Once
		phase, err := commissionOverForwarding(t, func(c *forwardingChannel, b []byte) {
			if paseStatusReport(b) {
				pased.Store(true)
				return
			}
			// The first datagram of the flow's: the link goes.
			if pased.Load() {
				once.Do(c.loseLink)
			}
		}, nil)
		if phase != StepSucceeded {
			t.Fatalf("PASE step %v, want succeeded", phase)
		}
		if !errors.Is(err, errBLEGone) {
			t.Fatalf("Commission: %v, want the channel's close as the cause", err)
		}
	})
}

// wantUnreached fails unless err says that the device was not reached: an
// address that failed for good, a BLE one included, is the last retryable
// error of the connection (CommissioningConnection.ts:180-183, :238-243 at
// 2fc8945be), and a commission reports that as a PeerCommunicationError
// (ControllerCommissioner.ts:425-430).
func wantUnreached(t *testing.T, err error) {
	t.Helper()
	var pe *PeerCommunicationError
	var pr *PairRetransmissionLimitReachedError
	if !errors.As(err, &pe) || !errors.As(err, &pr) {
		t.Fatalf("Commission: %v, want a PeerCommunicationError around a PairRetransmissionLimitReachedError", err)
	}
}

// TestPaseOverChannelFailureClass: over a channel PASE fails with the classes
// it fails with over an address. Only the caller's cancel and a wrong passcode
// are reported as they are.
func TestPaseOverChannelFailureClass(t *testing.T) {
	t.Parallel()
	silent := func(t *testing.T) Channel {
		t.Helper()
		ch := &losingChannel{closed: make(chan struct{})}
		ch.loseOnce.Do(func() {}) // the link stays; nothing answers
		mgr, err := exchange.NewManager(ch, exchange.Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mgr.Close(context.Background()) })
		ch.mgr = mgr
		return ch
	}
	t.Run("the PASE budget ran out", func(t *testing.T) {
		t.Parallel()
		c, fabric := channelCommissioner(t)
		_, err := c.Commission(t.Context(), Options{OnAttestationFailure: unjudged, Fabric: fabric, Passcode: 20202021, Channel: silent(t), Timeout: 50 * time.Millisecond})
		wantUnreached(t, err)
	})
	t.Run("the caller canceled", func(t *testing.T) {
		t.Parallel()
		c, fabric := channelCommissioner(t)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := c.Commission(ctx, Options{OnAttestationFailure: unjudged, Fabric: fabric, Passcode: 20202021, Channel: silent(t), Timeout: 90 * time.Second})
		var pe *PeerCommunicationError
		if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pe) {
			t.Fatalf("Commission: %v, want the caller's own reason", err)
		}
	})
	t.Run("a wrong passcode", func(t *testing.T) {
		t.Parallel()
		_, addr := startNode(t, nil, "127.0.0.1:0")
		c, fabric := channelCommissioner(t)
		_, err := c.Commission(t.Context(), Options{OnAttestationFailure: unjudged, Fabric: fabric, Passcode: nodePasscode + 1, Channel: newForwardingChannel(t, addr, nil), Timeout: 20 * time.Second})
		var pe *PeerCommunicationError
		if !errors.Is(err, handshake.ErrPasscodeMismatch) || errors.As(err, &pe) {
			t.Fatalf("Commission: %v, want ErrPasscodeMismatch as it is", err)
		}
	})
}
