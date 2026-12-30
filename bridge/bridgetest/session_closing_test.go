// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridgetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/route"
)

// discardConn takes every datagram and answers none.
type discardConn struct{}

func (discardConn) Send(*net.UDPAddr, []byte) error { return nil }

// lostSessionFixture is a Session over a CASE-like session of a manager
// on a fake clock, and that clock.
func lostSessionFixture(t *testing.T, id uint16) (*Session, *exchange.Manager, *clocktest.Fake) {
	t.Helper()
	clk := clocktest.New(time.Unix(3_000_000, 0))
	mgr, err := exchange.NewManager(discardConn{}, exchange.Config{Version: versiontest.Profile(), Clock: clk, Rand: func() float64 { return 0.5 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })
	s, err := mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID: datatype.SessionID(id), Route: route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540}), FabricIndex: 1,
		Channel: channel.Config{
			EncryptKey: bytes.Repeat([]byte{0x11}, 16), DecryptKey: bytes.Repeat([]byte{0x22}, 16),
			LocalNodeID: 0x1111, PeerNodeID: 0x2222, PeerSessionID: 0x7101,
		},
		PeerParameters: exchange.PeerParameters(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &Commissioner{tb: t, mgr: mgr, sessions: map[*exchange.Session]*Session{}}
	w := &Session{c: c, s: s, reports: make(chan *Report, 1), ix: interaction.Bind(interaction.SessionProvider(mgr, s), interaction.Config{})}
	t.Cleanup(func() { w.ix.Close(nil) })
	return w, mgr, clk
}

// TestSessionLostWhileItsCloseWaitsIsClosed: a session lost to its peer,
// whose close still waits for the exchange that observed the loss, counts
// as closed — a call fails with ErrSessionClosed instead of the exchange
// manager's refusal arriving raw, the rule matter.js applies in choosing
// a session (Peer.ts:578-580 at 2fc8945be) — and an
// exchange.ErrSessionClosed from client/interaction maps onto
// ErrSessionClosed on a session that is still open
// (BD-Matter-InitiateRefusedOnPeerLostSession).
func TestSessionLostWhileItsCloseWaitsIsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, mgr, clk := lostSessionFixture(t, 0x0101)
		observer, err := mgr.Initiate(w.s, im.InteractionModelProtocolID, exchange.Options{})
		if err != nil {
			t.Fatal(err)
		}
		sent := make(chan error, 1)
		go func() {
			sent <- observer.Send(context.Background(), im.OpcodeReadRequest, nil, exchange.SendOptions{})
		}()
		var sendErr error
	exhaust:
		for range 64 {
			synctest.Wait()
			select {
			case sendErr = <-sent:
				break exhaust
			default:
				clk.Advance(time.Hour)
			}
		}
		if !errors.Is(sendErr, exchange.ErrTransient) {
			t.Fatalf("Send = %v, want the transient peer loss", sendErr)
		}
		if !w.s.IsPeerLost() || w.s.IsClosed() {
			t.Fatalf("lost %v closed %v, want lost and not yet closed", w.s.IsPeerLost(), w.s.IsClosed())
		}
		if !w.closed() {
			t.Fatal("a lost session whose close waits is not closed")
		}
		if _, err := w.Read(context.Background(), im.ConcreteAttributePath{Endpoint: 1, Cluster: 6}); !errors.Is(err, ErrSessionClosed) {
			t.Fatalf("Read = %v, want ErrSessionClosed", err)
		}
		observer.Close()
		clk.Advance(time.Hour)
		synctest.Wait()
		if !w.s.IsClosed() {
			t.Fatal("the deferred close did not run")
		}
	})
	t.Run("refusal on an open session", func(t *testing.T) {
		w, _, _ := lostSessionFixture(t, 0x0102)
		if w.closed() {
			t.Fatal("an open session is closed")
		}
		refused := fmt.Errorf("interaction: %w", exchange.ErrSessionClosed)
		if err := w.failure(refused); !errors.Is(err, ErrSessionClosed) || !errors.Is(err, exchange.ErrSessionClosed) {
			t.Fatalf("failure = %v, want both ErrSessionClosed", err)
		}
	})
}
