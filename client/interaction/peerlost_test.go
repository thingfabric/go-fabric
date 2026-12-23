// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/im"
)

// TestReadOnPeerLostSessionIsSessionClosed: an interaction started on a
// session whose peer is lost, while the session's close still waits for
// the exchange that observed the loss, fails with an error that is
// exchange.ErrSessionClosed — the exchange manager refuses the exchange
// (BD-Matter-InitiateRefusedOnPeerLostSession) and the interaction hands
// that refusal on unchanged — and the deferred close runs once the
// observing exchange ends.
func TestReadOnPeerLostSessionIsSessionClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScripted(t)
		observer, err := sc.mgr.Initiate(sc.session, im.InteractionModelProtocolID, exchange.Options{})
		if err != nil {
			t.Fatal(err)
		}
		sent := make(chan error, 1)
		go func() {
			sent <- observer.Send(context.Background(), im.OpcodeReadRequest, nil, exchange.SendOptions{})
		}()
		// The peer never acknowledges: the retransmissions run out and the
		// exchange reports the peer lost, sparing itself.
		var sendErr error
	exhaust:
		for range 64 {
			synctest.Wait()
			select {
			case sendErr = <-sent:
				break exhaust
			default:
				sc.clock.Advance(time.Hour)
			}
		}
		if !errors.Is(sendErr, exchange.ErrTransient) {
			t.Fatalf("Send = %v, want the transient peer loss", sendErr)
		}
		if !sc.session.IsPeerLost() || sc.session.IsClosed() {
			t.Fatalf("lost %v closed %v, want lost and not yet closed", sc.session.IsPeerLost(), sc.session.IsClosed())
		}
		c := interaction.Bind(interaction.SessionProvider(sc.mgr, sc.session), interaction.Config{})
		defer c.Close(nil)
		if _, err := c.Read(context.Background(), interaction.ReadRequest{Attributes: []im.ConcreteAttributePath{{Endpoint: 1, Cluster: 6, Attribute: 0}}}); !errors.Is(err, exchange.ErrSessionClosed) {
			t.Fatalf("Read on a lost session = %v, want exchange.ErrSessionClosed", err)
		}
		observer.Close()
		sc.clock.Advance(time.Hour)
		synctest.Wait()
		if !sc.session.IsClosed() {
			t.Fatal("the deferred close did not run once the observing exchange ended")
		}
	})
}
