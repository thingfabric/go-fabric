// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package btp

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// message is a central's Matter message in one segment that acknowledges
// the handshake response.
func message(t *testing.T, payload ...byte) []byte {
	t.Helper()
	return mustEncode(t, Packet{
		Header:  Header{HasAckNumber: true, IsBeginningSegment: true, IsEndingSegment: true},
		Payload: Payload{AckNumber: u8(0), SequenceNumber: 0, MessageLength: u16(uint16(len(payload))), SegmentPayload: payload}, //nolint:gosec // a few bytes
	})
}

// TestAcceptEndIsReportedOnceWithItsReason: whatever ends a connection, its
// end is one event, it names the first cause, and the session closes with it.
func TestAcceptEndIsReportedOnceWithItsReason(t *testing.T) {
	for name, tc := range map[string]struct {
		session bool
		end     func(t *testing.T, clk *fakeClock, f *fakeGATT, o *opened)
		want    CloseReason
	}{
		"no handshake in time": {false, func(_ *testing.T, clk *fakeClock, _ *fakeGATT, _ *opened) { clk.Advance(ConnRspTimeout) }, CloseHandshakeTimeout},
		"the subscription ends": {true, func(_ *testing.T, _ *fakeClock, f *fakeGATT, _ *opened) {
			f.unsubscribe()
			f.unsubscribe()
		}, CloseCentralUnsubscribed},
		"the link drops": {true, func(_ *testing.T, _ *fakeClock, f *fakeGATT, _ *opened) {
			f.goneOnce.Do(func() { close(f.gone) })
		}, CloseRemoteDisconnected},
		"this side closes": {true, func(t *testing.T, _ *fakeClock, _ *fakeGATT, o *opened) {
			t.Helper()
			if err := o.conn(t).Close(); err != nil {
				t.Error(err)
			}
		}, CloseAppClosed},
		"no acknowledgement": {true, func(_ *testing.T, clk *fakeClock, _ *fakeGATT, _ *opened) { clk.Advance(AckTimeout) }, CloseAckTimeout},
		"a sequence number out of order": {true, func(t *testing.T, _ *fakeClock, f *fakeGATT, _ *opened) {
			t.Helper()
			f.write(mustEncode(t, Packet{
				Header:  Header{IsBeginningSegment: true, IsEndingSegment: true},
				Payload: Payload{SequenceNumber: 7, MessageLength: u16(1), SegmentPayload: []byte{1}},
			}))
		}, CloseProtocolError},
	} {
		t.Run(name, func(t *testing.T) {
			clk, f, o, rec := newFakeClock(), newFakeGATT(), &opened{}, &btpEvents{}
			if err := Accept(f, o.open, Options{TimeSource: clk, Observer: rec}); err != nil {
				t.Fatal(err)
			}
			if tc.session {
				f.write(handshakeRequest(100))
				f.subscribe(100)
			}
			tc.end(t, clk, f, o)
			waitFor(t, func() bool { return len(rec.closed()) > 0 })
			f.unsubscribe() // too late to be an end of its own
			if got := rec.closed(); !slices.Equal(got, []CloseReason{tc.want}) {
				t.Errorf("ends %v, want one %q", got, tc.want)
			}
			if tc.session {
				select {
				case <-o.conn(t).Closed():
				default:
					t.Error("the end is reported and the session is open")
				}
			}
		})
	}
}

// TestAcceptWriteWaitsForTheSession: a message the central sends while the
// handshake response still waits for its confirmation is not refused, but
// reaches the receiver once open returned it.
func TestAcceptWriteWaitsForTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, o := acceptFake(t, newFakeClock())
		defer f.unsubscribe() // ends the connection's goroutine
		hold := make(chan struct{})
		f.mu.Lock()
		f.hold = hold
		f.mu.Unlock()
		f.write(handshakeRequest(100))
		subscribed, written := make(chan struct{}), make(chan struct{})
		go func() { defer close(subscribed); f.subscribe(100) }()
		synctest.Wait()
		if got := len(f.indicated()); got != 1 {
			t.Fatalf("%d indications, want the handshake response", got)
		}
		go func() { defer close(written); f.write(message(t, 1, 2)) }()
		synctest.Wait()
		select {
		case <-written:
			t.Fatal("the write returned before there was a session for it")
		default:
		}
		close(hold)
		<-subscribed
		<-written
		o.mu.Lock()
		defer o.mu.Unlock()
		if len(o.msgs) != 1 || !slices.Equal(o.msgs[0], []byte{1, 2}) {
			t.Fatalf("messages %x, want the one written while the session began", o.msgs)
		}
	})
}

// TestAcceptWriteBesideTheSubscription: a message written while the
// subscription arrives is refused, when it came first, or reaches the
// receiver open returned; it never finds the session without its receiver.
// The other writes contend for the server's lock, so that the message's
// write is held up wherever it lets go of it.
func TestAcceptWriteBesideTheSubscription(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for round := range 400 {
			var refused atomic.Int32
			log := slog.New(countRefusals{&refused})
			f, delivered := newFakeGATT(), make(chan struct{}, 1)
			err := Accept(f, func(*Conn) func([]byte) {
				time.Sleep(time.Microsecond) // the receiver is late: every write is done, or waits
				return func([]byte) { delivered <- struct{}{} }
			}, Options{TimeSource: newFakeClock(), Logger: log})
			if err != nil {
				t.Fatal(err)
			}
			f.write(handshakeRequest(100))
			msg := message(t, 1)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for range 32 {
				wg.Go(func() { <-start; f.write(handshakeRequest(100)) })
			}
			wg.Go(func() { <-start; f.write(msg) })
			wg.Go(func() { <-start; f.subscribe(100) })
			close(start)
			wg.Wait()
			if got := int(refused.Load()) + len(delivered); got != 1 {
				t.Fatalf("round %d: the message was refused %d times and delivered %d times, want one of them once", round, refused.Load(), len(delivered))
			}
			f.unsubscribe()
		}
	})
}

// countRefusals counts the C1 writes a server refused.
type countRefusals struct{ n *atomic.Int32 }

func (countRefusals) Enabled(context.Context, slog.Level) bool { return true }

func (c countRefusals) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "matter.btp.c1_refused" {
		c.n.Add(1)
	}
	return nil
}

func (c countRefusals) WithAttrs([]slog.Attr) slog.Handler { return c }

func (c countRefusals) WithGroup(string) slog.Handler { return c }

// TestAcceptWaitingWriteEndsWithTheConnection: a write that waits for a
// session is let go when the connection ends without one.
func TestAcceptWaitingWriteEndsWithTheConnection(t *testing.T) {
	clk := newFakeClock()
	f, o := acceptFake(t, clk)
	f.mu.Lock()
	f.hold = make(chan struct{})
	f.mu.Unlock()
	f.write(handshakeRequest(100))
	go f.subscribe(100)
	waitFor(t, func() bool { return len(f.indicated()) == 1 })
	written := make(chan struct{})
	go func() { defer close(written); f.write(message(t, 1)) }()
	clk.Advance(ConnRspTimeout)
	select {
	case <-written:
	case <-deadline(t).Done():
		t.Fatal("the write still waits after the connection ended")
	}
	if o.count() != 0 {
		t.Fatal("a session was opened")
	}
}

// TestAcceptOpenMayCloseTheConnection: open runs outside the server's lock,
// so the owner that wants no session closes it there, and the end is
// reported as this side's.
func TestAcceptOpenMayCloseTheConnection(t *testing.T) {
	f, rec := newFakeGATT(), &btpEvents{}
	err := Accept(f, func(c *Conn) func([]byte) {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		waitFor(t, func() bool { return len(rec.closed()) == 1 })
		return nil
	}, Options{TimeSource: newFakeClock(), Observer: rec})
	if err != nil {
		t.Fatal(err)
	}
	f.write(handshakeRequest(100))
	f.subscribe(100)
	if got := rec.closed(); !slices.Equal(got, []CloseReason{CloseAppClosed}) || !f.isGone() {
		t.Fatalf("ends %v, gone %v; want one %q", got, f.isGone(), CloseAppClosed)
	}
}
