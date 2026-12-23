// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package btp

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// newWireCentral is a central with segments of 20 bytes and the given window,
// whose writes are recorded.
func newWireCentral(t *testing.T, window uint8, cb Callbacks) (s *Session, clk *fakeClock) {
	t.Helper()
	clk = newFakeClock()
	s, err := NewCentral(EncodeHandshakeResponse(HandshakeResponse{Version: 4, ATTMTU: MinimumATTMTU, WindowSize: window}),
		cb, MinimumATTMTU, Options{TimeSource: clk})
	if err != nil {
		t.Fatal(err)
	}
	return s, clk
}

func takeAny([]byte) error { return nil }

// TestSession_WireBytes is one conversation, packet by packet: the segments of
// a message, what the window holds back, the reserved last place, the
// acknowledgement a segment carries and the one that goes alone.
func TestSession_WireBytes(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, clk := newWireCentral(t, 4, Callbacks{
		Write:      func(b []byte) error { rec.add(b); return nil },
		Disconnect: noDisconnect(t), Message: takeAny,
	})
	seen := 0
	wrote := func(step string, want ...string) {
		t.Helper()
		if got := rec.len() - seen; got != len(want) {
			t.Fatalf("%s: %d packets, want %d", step, got, len(want))
		}
		for _, w := range want {
			if got := rec.at(seen); !bytes.Equal(got, unhex(t, strings.ReplaceAll(w, " ", ""))) {
				t.Fatalf("%s: packet % x, want % x", step, got, unhex(t, strings.ReplaceAll(w, " ", "")))
			}
			seen++
		}
	}
	in := func(step, packet string) {
		t.Helper()
		if err := s.HandleIncoming(unhex(t, strings.ReplaceAll(packet, " ", ""))); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}

	msg := make([]byte, 80)
	for i := range msg {
		msg[i] = byte(i)
	}
	if err := s.Send(msg); err != nil {
		t.Fatal(err)
	}
	wrote("the first segment carries the handshake's ack, the fourth place stays free",
		"09 00 00 5000 000102030405060708090a0b0c0d0e",
		"02 01 0f101112131415161718191a1b1c1d1e1f20",
		"02 02 2122232425262728292a2b2c2d2e2f303132")
	in("a stand-alone ack of 0 to 1", "08 01 01")
	wrote("the ack goes with the next segment, the last one follows",
		"0a 01 03 333435363738393a3b3c3d3e3f40414243",
		"06 04 4445464748494a4b4c4d4e4f")
	in("ack of all", "08 04 02")
	wrote("three places left: no ack yet")
	in("a message", "05 03 0100 aa")
	wrote("two places left: the ack goes at once", "08 03 05")
	in("ack of the ack", "08 05 04")
	wrote("again three left")
	clk.Advance(SendAckTimeout)
	wrote("the send-ack timer", "08 04 06")
	if err := s.Send([]byte{0xbb}); err != nil {
		t.Fatal(err)
	}
	wrote("a whole message in one segment", "05 07 0100 bb")
	s.Suspend()
}

// TestSession_IdleTimer: a central closes [ConnIdleTimeout] after its last
// data segment; the acknowledgements the two sides go on exchanging do not
// keep the session.
func TestSession_IdleTimer(t *testing.T) {
	t.Parallel()
	var disconnects int
	rec := &recorder{}
	s, clk := newWireCentral(t, 8, Callbacks{
		Write:      func(b []byte) error { rec.add(b); return nil },
		Disconnect: func() error { disconnects++; return nil },
		Message:    takeAny,
	})
	var peer uint8
	// pass lets n send-ack timeouts go by; in each the peer acknowledges what
	// was written.
	pass := func(n int) {
		t.Helper()
		for range n {
			clk.Advance(SendAckTimeout - time.Second)
			peer++
			if err := s.HandleIncoming([]byte{headerAckMsg, uint8(rec.len() - 1), peer}); err != nil { //nolint:gosec // a few packets
				t.Fatal(err)
			}
			clk.Advance(time.Second)
		}
	}
	const steps = int(ConnIdleTimeout / SendAckTimeout)
	send := func() {
		t.Helper()
		if err := s.Send([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	pass(steps - 1)
	send() // starts the time again
	pass(steps - 1)
	clk.Advance(SendAckTimeout - time.Second)
	if isClosed(s) {
		t.Fatal("closed before the idle timeout")
	}
	if rec.len() < steps {
		t.Fatalf("%d packets, want acknowledgements all along", rec.len())
	}
	clk.Advance(time.Second)
	if !isClosed(s) || disconnects != 1 || s.closeReason() != "" {
		t.Fatalf("closed %v, %d disconnects, reason %q", isClosed(s), disconnects, s.closeReason())
	}
}

// TestSession_Ends: what each way to end leaves — the error of the call that
// met it, the reason, one Disconnect, [Session.Closed] closed, and a session
// that sends and takes nothing more.
func TestSession_Ends(t *testing.T) {
	t.Parallel()
	boom, drop := errors.New("boom"), errors.New("drop")
	gone := errors.Join(ErrDisconnected, boom)
	bad := []byte{headerAckMsg, 0, 9}
	whole := []byte{headerBeginSegment | headerEndSegment, 1, 1, 0, 0xaa}
	send := func(s *Session, _ *fakeClock) error { return s.Send([]byte{1}) }
	take := func(b []byte) func(*Session, *fakeClock) error {
		return func(s *Session, _ *fakeClock) error { return s.HandleIncoming(b) }
	}
	wait := func(d time.Duration) func(*Session, *fakeClock) error {
		return func(_ *Session, clk *fakeClock) error { clk.Advance(d); return nil }
	}
	for name, c := range map[string]struct {
		window                     uint8
		write, message, disconnect error
		do                         func(*Session, *fakeClock) error
		want                       error
		reason                     CloseReason
	}{
		"a data write fails":                      {window: 8, write: boom, do: send, want: boom, reason: CloseIndicateFailed},
		"a data write fails, so does the end":     {window: 8, write: boom, disconnect: drop, do: send, want: boom, reason: CloseIndicateFailed},
		"the peer is gone at a data write":        {window: 8, write: gone, do: send, reason: CloseRemoteDisconnected},
		"an ack at once fails":                    {window: 3, write: boom, do: take(whole), want: boom, reason: CloseIndicateFailed},
		"the peer is gone at an ack":              {window: 3, write: gone, do: take(whole), reason: CloseRemoteDisconnected},
		"the ack of the send-ack timer fails":     {window: 8, write: boom, do: wait(SendAckTimeout), reason: CloseIndicateFailed},
		"the message is refused":                  {window: 8, message: boom, do: take(whole), want: boom, reason: CloseProtocolError},
		"a packet breaks the protocol":            {window: 8, do: take(bad), reason: CloseProtocolError},
		"a packet breaks it, the end fails":       {window: 8, disconnect: drop, do: take(bad), want: drop, reason: CloseProtocolError},
		"a packet is cut short":                   {window: 8, do: take([]byte{headerAckMsg}), want: ErrTruncated, reason: CloseProtocolError},
		"no acknowledgement comes":                {window: 8, do: wait(SendAckTimeout + AckTimeout), reason: CloseAckTimeout},
		"this side closes and the connection too": {window: 8, disconnect: drop, do: func(s *Session, _ *fakeClock) error { return s.Close() }, want: drop},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			writes, disconnects := 0, 0
			var s *Session
			s, clk := newWireCentral(t, c.window, Callbacks{
				Write:   func([]byte) error { writes++; return c.write },
				Message: func([]byte) error { return c.message },
				Disconnect: func() error {
					disconnects++
					if isClosed(s) {
						t.Error("Closed was closed before the connection was dropped")
					}
					return c.disconnect
				},
			})
			if err := c.do(s, clk); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
				t.Errorf("the call returned %v, want %v", err, c.want)
			}
			if !isClosed(s) || disconnects != 1 || s.closeReason() != c.reason {
				t.Errorf("closed %v, %d disconnects, reason %q; want closed, 1, %q", isClosed(s), disconnects, s.closeReason(), c.reason)
			}
			written := writes
			var fe *FlowError
			if err := s.Send([]byte{1}); !errors.As(err, &fe) {
				t.Errorf("Send after the end: %v, want a FlowError", err)
			}
			if err := s.HandleIncoming(whole); err != nil {
				t.Errorf("HandleIncoming after the end: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Errorf("Close after the end: %v", err)
			}
			clk.Advance(2 * ConnIdleTimeout)
			if writes != written || disconnects != 1 {
				t.Errorf("after the end: %d writes and %d disconnects more", writes-written, disconnects-1)
			}
		})
	}
}

// TestSession_CallbacksMayCallTheSession: every callback runs without the
// session's lock, so each may use the session it was called by.
func TestSession_CallbacksMayCallTheSession(t *testing.T) {
	t.Parallel()
	var s *Session
	rec := &recorder{}
	use := func() {
		_ = s.Stalled()
		_ = s.closeReason()
		s.OnStall(nil)
	}
	s, clk := newWireCentral(t, 8, Callbacks{
		Write: func(b []byte) error {
			use()
			if rec.add(b) == 1 {
				return s.Send([]byte{2}) // goes out after this write
			}
			return nil
		},
		Disconnect: func() error { use(); return s.Close() },
		Message:    func([]byte) error { use(); return s.Send([]byte{3}) },
	})
	if err := s.Send([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := s.HandleIncoming([]byte{headerBeginSegment | headerEndSegment, 1, 1, 0, 0xaa}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"0d 00 00 0100 01", "05 01 0100 02", "0d 01 02 0100 03"} {
		if i >= rec.len() || !bytes.Equal(rec.at(i), unhex(t, strings.ReplaceAll(want, " ", ""))) {
			t.Fatalf("%d packets, packet %d is not %s", rec.len(), i, want)
		}
	}
	clk.Advance(AckTimeout)
	if !isClosed(s) {
		t.Fatal("not closed")
	}
}
