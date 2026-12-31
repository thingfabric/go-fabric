// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package exchange

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// holdingChannel is a connection whose peer stopped reading: a send holds
// until the connection closes.
type holdingChannel struct {
	*fakeChannel
	sending chan struct{}
}

func (c *holdingChannel) Send([]byte) error {
	c.sending <- struct{}{}
	<-c.closed
	return errors.New("closed")
}

// TestCloseSessionDoesNotWaitForAStuckConnection — over a connection that
// takes nothing, a session's close waits [farewellSendTimeout] for the
// CloseSession, and not at all once its context ended; the session has left
// the table then. The connection closes with its last session and frees
// what was held in a send; it stays while another session uses it, also when
// an exchange of the closed one is still held, which ends with the
// connection.
func TestCloseSessionDoesNotWaitForAStuckConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		shared, sending, over bool
		want                  time.Duration
	}{
		{name: "last session", want: farewellSendTimeout},
		{name: "last session, a send under way", sending: true, want: farewellSendTimeout},
		{name: "shared connection", shared: true, want: farewellSendTimeout},
		{name: "shared connection, a send under way", shared: true, sending: true, want: farewellSendTimeout},
		{name: "context ended", over: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _, clk := newTestManager(t, Config{Version: versiontest.Profile()})
			ch := &holdingChannel{fakeChannel: newFakeChannel(5540), sending: make(chan struct{}, 8)}
			s := sessionOn(t, m, 1, ch)
			if tc.shared {
				sessionOn(t, m, 2, ch)
			}
			var held *Exchange
			if tc.sending {
				var err error
				if held, err = m.Initiate(s, im.InteractionModelProtocolID, Options{}); err != nil {
					t.Fatal(err)
				}
				go func() { _ = held.Send(context.Background(), im.OpcodeReadRequest, nil, SendOptions{}) }()
				<-ch.sending
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.over {
				cancel()
			}
			begun := clk.Now()
			if err := clk.Resolve(t.Context(), func() error { m.CloseSession(ctx, s); return nil }); err != nil {
				t.Fatal(err)
			}
			if took := clk.Now().Sub(begun); took != tc.want {
				t.Fatalf("the close took %v, want %v", took, tc.want)
			}
			if !s.IsClosed() || m.Session(1) != nil {
				t.Fatal("the session is still there")
			}
			if ch.isClosed() == tc.shared {
				t.Fatalf("connection closed: %v, shared: %v", ch.isClosed(), tc.shared)
			}
			_ = ch.Close(context.Background())
			if held != nil {
				<-held.done
			}
		})
	}
}
