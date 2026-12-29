// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package ble_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// attemptsCentral counts the connections asked of it. outcome says what each
// one, counted from 1, comes to: an error, or nil for bletest's connection.
type attemptsCentral struct {
	ble.Central
	outcome     func(attempt int) error
	hold        bool // a dropped connection never reports its end
	attempts    atomic.Int32
	disconnects atomic.Int32
}

func (c *attemptsCentral) Connect(ctx context.Context, p ble.Peripheral) (ble.Connection, error) {
	n := int(c.attempts.Add(1))
	if c.outcome != nil {
		if err := c.outcome(n); err != nil {
			return nil, err
		}
	}
	conn, err := c.Central.Connect(ctx, p)
	if err != nil {
		return nil, err
	}
	return &countedConn{Connection: conn, c: c}, nil
}

type countedConn struct {
	ble.Connection
	c *attemptsCentral
}

func (c *countedConn) Disconnect() error {
	c.c.disconnects.Add(1)
	if c.c.hold {
		return nil
	}
	return c.Connection.Disconnect()
}

// TestDialAttemptsParityMatterJS ports cases of the describe "openChannel" of
// packages/nodejs-ble/test/NobleBleChannelTest.ts at 2fc8945be by meaning:
// how matter.js opens a BLE channel in three attempts, and what ends them
// early. Not here are the cases of a closed or reopened interface, of a
// peripheral left failed or still reserved, of a connect error raised within
// the call, of a link that drops while connecting, of the abort listener
// removed once the attempts end, and of an abort during the connect, the
// interview or after the channel completed.
func TestDialAttemptsParityMatterJS(t *testing.T) { //nolint:gocognit // one subtest per case
	t.Parallel()
	refused := errors.New("the radio refuses")
	peripheral := func() *bletest.Peripheral { return &bletest.Peripheral{Address: "AA"} }
	dial := func(ctx context.Context, c *attemptsCentral, o ble.DialOptions) (*ble.Channel, error) {
		return ble.Dial(ctx, c, ble.Peripheral{Address: "AA"}, o)
	}

	// NobleBleChannelTest.ts:388-425
	t.Run("a connection that fails is tried three times, the last failure is the cause", func(t *testing.T) {
		t.Parallel()
		last := errors.New("the third one")
		c := &attemptsCentral{Central: bletest.NewCentral(peripheral()), outcome: func(n int) error {
			if n == 3 {
				return last
			}
			return refused
		}}
		if _, err := dial(t.Context(), c, ble.DialOptions{Version: versiontest.Profile()}); !errors.Is(err, last) {
			t.Errorf("Dial = %v, want the third failure", err)
		}
		if n := c.attempts.Load(); n != 3 {
			t.Errorf("%d attempts, want 3", n)
		}
	})

	// NobleBleChannelTest.ts:471-484
	t.Run("the third attempt opens the channel", func(t *testing.T) {
		t.Parallel()
		c := &attemptsCentral{Central: bletest.NewCentral(peripheral()), outcome: func(n int) error {
			if n < 3 {
				return refused
			}
			return nil
		}}
		ch, err := dial(t.Context(), c, ble.DialOptions{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		if n := c.attempts.Load(); n != 3 {
			t.Errorf("%d attempts, want 3", n)
		}
		_ = ch.Close(context.Background())
	})

	// NobleBleChannelTest.ts:532-542
	t.Run("nothing is connected for a caller that is gone", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		c := &attemptsCentral{Central: bletest.NewCentral(peripheral())}
		if _, err := dial(ctx, c, ble.DialOptions{Version: versiontest.Profile()}); !errors.Is(err, context.Canceled) {
			t.Errorf("Dial = %v, want the cancel", err)
		}
		if n := c.attempts.Load(); n != 0 {
			t.Errorf("%d attempts, want none", n)
		}
	})

	// NobleBleChannelTest.ts:544-566
	t.Run("a cancel between two attempts ends them", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &attemptsCentral{Central: bletest.NewCentral(peripheral()), outcome: func(n int) error {
			if n == 2 {
				cancel()
			}
			return refused
		}}
		if _, err := dial(ctx, c, ble.DialOptions{Version: versiontest.Profile()}); !errors.Is(err, context.Canceled) {
			t.Errorf("Dial = %v, want the cancel", err)
		}
		if n := c.attempts.Load(); n != 2 {
			t.Errorf("%d attempts, want 2", n)
		}
	})

	// NobleBleChannelTest.ts:1062-1078
	t.Run("a BTP handshake that fails is dropped and tried again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(0, 0))
			p := peripheral()
			p.Faults.WithholdHandshakeFrom = 1
			c := &attemptsCentral{Central: bletest.NewCentral(p)}
			errc := make(chan error, 1)
			go func() {
				_, err := dial(context.Background(), c, ble.DialOptions{Version: versiontest.Profile(), Clock: clk})
				errc <- err
			}()
			for range 3 {
				synctest.Wait()
				clk.Advance(time.Minute)
			}
			if err := <-errc; !errors.Is(err, ble.ErrHandshakeTimeout) {
				t.Errorf("Dial = %v, want the last handshake's timeout", err)
			}
			if a, d := c.attempts.Load(), c.disconnects.Load(); a != 3 || d != 3 {
				t.Errorf("%d attempts and %d disconnects, want 3 and 3", a, d)
			}
		})
	})

	// NobleBleChannelTest.ts:1080-1096
	t.Run("a link that does not end is not connected again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			clk := clocktest.New(time.Unix(0, 0))
			p := peripheral()
			p.Faults.WithholdHandshakeFrom = 1
			c := &attemptsCentral{Central: bletest.NewCentral(p), hold: true}
			errc := make(chan error, 1)
			go func() {
				_, err := dial(context.Background(), c, ble.DialOptions{Version: versiontest.Profile(), Clock: clk})
				errc <- err
			}()
			for range 3 {
				synctest.Wait()
				clk.Advance(2 * time.Minute)
			}
			if err := <-errc; err == nil {
				t.Error("Dial succeeded")
			}
			if n := c.attempts.Load(); n != 1 {
				t.Errorf("%d attempts, want 1", n)
			}
			p.DropConnections()
		})
	})

	// matter.js ends the attempts at once on a connect timeout
	// (connectTimeout, NobleBleChannel.ts:203-210), on an interview timeout
	// (interviewTimeout, NobleBleChannel.ts:220-233) and on missing Matter
	// characteristics (rejectOnce, NobleBleChannel.ts:438-440).
	t.Run("a failure the central marks is final", func(t *testing.T) {
		t.Parallel()
		c := &attemptsCentral{Central: bletest.NewCentral(peripheral()), outcome: func(int) error { return ble.NotRetried(refused) }}
		_, err := dial(t.Context(), c, ble.DialOptions{Version: versiontest.Profile()})
		if !errors.Is(err, refused) {
			t.Errorf("Dial = %v, want the central's error", err)
		}
		if n := c.attempts.Load(); n != 1 {
			t.Errorf("%d attempts, want 1", n)
		}
	})
}
