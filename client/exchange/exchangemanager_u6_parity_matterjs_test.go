// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

// A port of matter.js packages/protocol/test/protocol/ExchangeManagerTest.ts
// at 2fc8945be: unicast cases of the controller's Manager — peer loss
// across a wall-clock step, the per-session exchange limit, exchange id
// allocation, routing apart of same-id exchanges, the manager's close,
// and the drops that log nothing above debug. Where matter.js captures
// log levels, the Go test records the Manager's Config.Logger and asserts
// the slog message the Go code logs.

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// emLog keeps every record, at every level.
type emLog struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *emLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *emLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *emLog) WithGroup(string) slog.Handler            { return h }
func (h *emLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

// aboveDebug lists the messages of the records above debug.
func (h *emLog) aboveDebug() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for i := range h.records {
		if r := &h.records[i]; r.Level > slog.LevelDebug {
			out = append(out, r.Level.String()+" "+r.Message)
		}
	}
	return out
}

// count counts the records with message msg.
func (h *emLog) count(msg string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for i := range h.records {
		if h.records[i].Message == msg {
			n++
		}
	}
	return n
}

func newLoggedManager(t *testing.T) (*Manager, *fakeConn, *fakeClock, *emLog) {
	t.Helper()
	rec := &emLog{}
	m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile(), Logger: slog.New(rec)})
	return m, conn, clk, rec
}

// queued counts the messages waiting on x.
func queued(x *Exchange) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.queue)
}

func isDone(x *Exchange) bool {
	select {
	case <-x.Done():
		return true
	default:
		return false
	}
}

// unicastDatagramWith is unicastDatagramWith (ExchangeManagerTest.ts:921-936):
// a unicast header for sessionID with counter 1, the E flag as given, and
// payload after it as given.
func unicastDatagramWith(sessionID datatype.SessionID, payload []byte, extensions bool) []byte {
	h := headerBytes(message.Header{SessionID: sessionID, MessageCounter: 1})
	if extensions {
		h[3] |= 0x20
	}
	return append(h, payload...)
}

func TestExchangeManagerU6PeerLoss(t *testing.T) {
	t.Parallel()
	t.Run("reports the session lost when the clock stepped back since the session was created", func(t *testing.T) {
		t.Parallel()
		m, s, rec, clock := emFailingPeer(t, false)
		clock.StepWall(-time.Hour)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		if err := x.Send(context.Background(), 0, nil, SendOptions{}); !errors.Is(err, ErrNetwork) {
			t.Fatalf("Send = %v", err)
		}
		if !s.IsPeerLost() || rec.count(s) != 1 {
			t.Fatalf("after a backward wall-clock step: lost %v, hooks %d", s.IsPeerLost(), rec.count(s))
		}
		if isDone(x) {
			t.Fatal("the failing exchange was closed by its own peer loss")
		}
		x.Close()
		clock.Advance(time.Hour)
		<-x.Done()
	})
}

func TestExchangeManagerU6ExchangeLimit(t *testing.T) {
	t.Parallel()
	t.Run("closes the least recently active exchange after an older exchange became active again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, clk := newTestManager(t, Config{Version: versiontest.Profile()})
			s, p := newSecurePair(t, m, 10, false)
			xs := make([]*Exchange, 0, MaxConcurrentExchangesPerSession+1)
			for range MaxConcurrentExchangesPerSession {
				x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
				if err != nil {
					t.Fatal(err)
				}
				xs = append(xs, x)
				clk.Advance(time.Millisecond)
			}
			// responseOn (ExchangeManagerTest.ts:983-996): a responder's
			// Check-In on xs[0].
			p.send(t, s.ID(), message.ProtocolHeader{ExchangeID: xs[0].ID(), ProtocolID: mrp.SecureChannelProtocolID, Opcode: uint8(mrp.SCOpcodeIcdCheckIn)}, nil)
			if msg, err := xs[0].Next(context.Background(), ReceiveOptions{}); err != nil || msg.ExchangeID != xs[0].ID() {
				t.Fatalf("Next = %+v, %v", msg, err)
			}
			x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			xs = append(xs, x)
			select {
			case <-xs[1].Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the least recently active exchange (the second) was not closed")
			}
			synctest.Wait()
			for i, x := range xs {
				if i != 1 && isDone(x) {
					t.Errorf("exchange %d closed, want only exchange 1", i)
				}
			}
		})
	})

	t.Run("does not count a closing exchange toward the exchange limit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
			s, _ := newSecurePair(t, m, 11, false)
			xs := make([]*Exchange, 0, MaxConcurrentExchangesPerSession+1)
			for range MaxConcurrentExchangesPerSession {
				x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
				if err != nil {
					t.Fatal(err)
				}
				xs = append(xs, x)
			}
			// An exchange that never sent closes at once; one waiting for
			// its acknowledgement stays closing.
			last := xs[len(xs)-1]
			_ = sendAsync(last, uint8(mrp.SCOpcodeIcdCheckIn), nil, SendOptions{})
			conn.nextOn(t, last)
			last.Close()
			if !last.considerClosed() || isDone(last) {
				t.Fatalf("the last exchange: considerClosed %v, done %v; want closing", last.considerClosed(), isDone(last))
			}
			x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			xs = append(xs, x)
			synctest.Wait()
			for i, x := range xs[:len(xs)-2] {
				if x.considerClosed() {
					t.Errorf("exchange %d closed by the limit", i)
				}
			}
			if isDone(x) {
				t.Error("the new exchange closed")
			}
		})
	})
}

// emWrapped is wrappedCounter (ExchangeManagerTest.ts:1455-1480): three
// unsecured sessions, one exchange open on the first. The second has every
// other id in use, so an exchange there can only take the first's.
func emWrapped(t *testing.T) (m *Manager, second, third *Session, open *Exchange) {
	t.Helper()
	m, _, _ = newTestManager(t, Config{Version: versiontest.Profile()})
	var ss [3]*Session
	for i := range ss {
		s, err := m.NewUnsecuredSession(peerAddr, nil)
		if err != nil {
			t.Fatal(err)
		}
		ss[i] = s
	}
	open, err := m.Initiate(ss[0], mrp.SecureChannelProtocolID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for range 0xFFFF {
		if _, err := m.Initiate(ss[1], mrp.SecureChannelProtocolID, Options{}); err != nil {
			t.Fatal(err)
		}
	}
	return m, ss[1], ss[2], open
}

func TestExchangeManagerU6ExchangeIDs(t *testing.T) {
	t.Parallel()
	t.Run("tries all 65536 ids for the one free id of a session", func(t *testing.T) {
		t.Parallel()
		m, second, third, open := emWrapped(t)
		onThird, err := m.Initiate(third, mrp.SecureChannelProtocolID, Options{})
		if err != nil || onThird.ID() != open.ID() {
			t.Fatalf("on the third session: %v, %v; want id %d", onThird, err, open.ID())
		}
		// The search starts right behind the free id and goes through all
		// 65536 before it is back at it.
		last, err := m.Initiate(second, mrp.SecureChannelProtocolID, Options{})
		if err != nil || last.ID() != open.ID() {
			t.Fatalf("on the second session: %v, %v; want id %d", last, err, open.ID())
		}
	})

	t.Run("refuses to start an exchange when every id is open on the session, before it creates one", func(t *testing.T) {
		t.Parallel()
		m, second, _, open := emWrapped(t)
		last, err := m.Initiate(second, mrp.SecureChannelProtocolID, Options{})
		if err != nil || last.ID() != open.ID() {
			t.Fatalf("Initiate = %v, %v; want id %d", last, err, open.ID())
		}
		openOnSecond := len(second.liveExchanges())
		if x, err := m.Initiate(second, mrp.SecureChannelProtocolID, Options{}); err == nil {
			t.Fatalf("Initiate with every id open = %d, want an error", x.ID())
		}
		if got := len(second.liveExchanges()); got != openOnSecond || openOnSecond != 0x10000 {
			t.Fatalf("%d exchanges on the session after the refusal, %d before; want 65536", got, openOnSecond)
		}
	})
}

// emKeepingHandler is keepingHandler (ExchangeManagerTest.ts:1396-1414):
// a handler that reads its exchange until it closes, and delivered, the
// number of messages each read after the one that opened it.
func emKeepingHandler() (h ProtocolHandler, delivered func() []int) {
	var mu sync.Mutex
	var order []*Exchange
	counts := map[*Exchange]int{}
	h = func(x *Exchange, _ *Message) {
		mu.Lock()
		order = append(order, x)
		counts[x] = 0
		mu.Unlock()
		for {
			if _, err := x.Next(context.Background(), ReceiveOptions{Timeout: time.Hour}); err != nil {
				return
			}
			mu.Lock()
			counts[x]++
			mu.Unlock()
		}
	}
	delivered = func() []int {
		mu.Lock()
		defer mu.Unlock()
		out := make([]int, 0, len(order))
		for _, x := range order {
			out = append(out, counts[x])
		}
		return out
	}
	return h, delivered
}

func TestExchangeManagerU6UnsecuredExchanges(t *testing.T) {
	t.Parallel()
	t.Run("keeps the exchanges of two unsecured sessions with the same exchange id apart", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
			h, delivered := emKeepingHandler()
			m.SetProtocolHandler(mrp.SecureChannelProtocolID, h)
			sigma1 := uint8(mrp.SCOpcodeSigma1)
			unsecuredRequest(m, 1, 1, 1, mrp.SecureChannelProtocolID, sigma1, nil)
			synctest.Wait()
			unsecuredRequest(m, 2, 1, 1, mrp.SecureChannelProtocolID, sigma1, nil)
			synctest.Wait()
			unsecuredRequest(m, 1, 2, 1, mrp.SecureChannelProtocolID, sigma1, nil)
			synctest.Wait()
			// The handler reads the messages after the first: [1, 0] is
			// matter.js's [2, 1] (it counts the first too).
			if got := delivered(); !slices.Equal(got, []int{1, 0}) {
				t.Fatalf("messages read per exchange = %v, want [1 0]", got)
			}
		})
	})

	t.Run("closes the open exchanges when it closes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
			got := make(chan *Exchange, 1)
			h, _ := emKeepingHandler()
			m.SetProtocolHandler(mrp.SecureChannelProtocolID, func(x *Exchange, first *Message) {
				got <- x
				h(x, first)
			})
			unsecuredRequest(m, 1, 1, 1, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), nil)
			x := <-got
			// An exchange this node started on a secure session too.
			s, _ := newSecurePair(t, m, 12, false)
			ours, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if !isDone(x) || !isDone(ours) {
				t.Fatalf("after the manager closed: handler exchange done %v, initiated exchange done %v", isDone(x), isDone(ours))
			}
		})
	})

	t.Run("closes the exchange of an unsolicited message when sending the ack fails", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			conn := &emFailingConn{}
			m, err := NewManager(conn, Config{Version: versiontest.Profile(), Clock: newFakeClock(), Rand: func() float64 { return 0.5 }})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = m.Close(context.Background()) }()
			m.HandleMessage(emUnsecured(1, 7, mrp.SCOpcodeIcdCheckIn, true), peerAddr)
			synctest.Wait()
			if n := conn.sends.Load(); n != 1 {
				t.Errorf("%d sends, want the one ack attempt", n)
			}
			if n := emUnsecuredCount(m); n != 0 {
				t.Errorf("%d unsecured sessions left", n)
			}
		})
	})
}

// emFailingConn counts every send and fails it.
type emFailingConn struct{ sends atomic.Int32 }

func (c *emFailingConn) Send(*net.UDPAddr, []byte) error {
	c.sends.Add(1)
	return errors.New("simulated send failure")
}

func TestExchangeManagerU6Routing(t *testing.T) {
	t.Parallel()
	t.Run("does not deliver a group message to a unicast exchange with the same session and exchange id", func(t *testing.T) {
		t.Parallel()
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, _ := newSecurePair(t, m, 0x0410, false)
		x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		if err != nil {
			t.Fatal(err)
		}
		hdr := headerBytes(message.Header{
			SessionID: 0x0410, MessageCounter: 0x2000, HasSourceNodeID: true, SourceNodeID: 5,
			DestSize: message.DestGroup, DestGroupID: 2, SessionType: message.SessionGroup,
		})
		proto := headerBytes(message.ProtocolHeader{ExchangeID: x.ID(), ProtocolID: mrp.SecureChannelProtocolID, Opcode: uint8(mrp.SCOpcodeIcdCheckIn)})
		m.HandleMessage(slices.Concat(hdr, proto, make([]byte, 16)), peerAddr)
		if n := queued(x); n != 0 {
			t.Fatalf("%d messages delivered to the unicast exchange", n)
		}
		conn.none(t)
	})
}

func TestExchangeManagerU6DropsAtDebug(t *testing.T) {
	t.Parallel()

	t.Run("drops a message for an unknown session at debug level", func(t *testing.T) {
		t.Parallel()
		m, conn, _, rec := newLoggedManager(t)
		newSecurePair(t, m, 100, false)
		m.HandleMessage(unicastDatagramWith(999, make([]byte, 32), false), peerAddr)
		if got := rec.aboveDebug(); len(got) != 0 {
			t.Fatalf("records above debug: %v", got)
		}
		if rec.count("matter.controller.drop") != 1 {
			t.Fatal("no matter.controller.drop line")
		}
		conn.none(t)
	})

	t.Run("drops a response for an exchange that is not open at debug level", func(t *testing.T) {
		t.Parallel()
		m, conn, _, rec := newLoggedManager(t)
		s, p := newSecurePair(t, m, 100, false)
		m.SetProtocolHandler(mrp.SecureChannelProtocolID, func(*Exchange, *Message) {})
		p.send(t, s.ID(), message.ProtocolHeader{ExchangeID: 0x4321, ProtocolID: mrp.SecureChannelProtocolID, Opcode: uint8(mrp.SCOpcodeIcdCheckIn)}, nil)
		if n := rec.count("matter.controller.unsolicited"); n != 1 {
			t.Fatalf("%d unexpected-message lines, want one", n)
		}
		if got := rec.aboveDebug(); len(got) != 0 {
			t.Fatalf("records above debug: %v", got)
		}
		conn.none(t)
	})

	for _, tc := range []struct {
		what     string
		datagram []byte
	}{
		{"a payload shorter than the MIC", unicastDatagramWith(100, make([]byte, 15), false)},
		{"message extensions that leave less than the MIC", unicastDatagramWith(100, slices.Concat([]byte{0x02, 0x00, 0xab, 0xcd}, make([]byte, 15)), true)},
		// matter.js also logs a notice once per session for this one; Go
		// logs no such line (manager.go openSession, Debug "decrypt").
		{"a payload that does not authenticate", unicastDatagramWith(100, make([]byte, 32), false)},
		{"a payload longer than AES-CCM allows", unicastDatagramWith(100, make([]byte, 0x10010), false)},
		{"a header longer than AES-CCM allows", unicastDatagramWith(100, slices.Concat([]byte{0xff, 0xff}, make([]byte, 0xffff), make([]byte, 32)), true)},
	} {
		t.Run("drops a secured unicast message with "+tc.what+" at debug level", func(t *testing.T) {
			t.Parallel()
			m, conn, _, rec := newLoggedManager(t)
			newSecurePair(t, m, 100, false)
			handled := 0
			m.SetProtocolHandler(im.InteractionModelProtocolID, func(*Exchange, *Message) { handled++ })
			m.HandleMessage(tc.datagram, peerAddr)
			if handled != 0 {
				t.Fatal("a handler received the message")
			}
			if got := rec.aboveDebug(); len(got) != 0 {
				t.Fatalf("records above debug: %v", got)
			}
			if rec.count("matter.controller.drop") != 1 {
				t.Fatal("no matter.controller.drop line")
			}
			conn.none(t)
		})
	}

	t.Run("drops a unicast message for an unsupported protocol at debug level", func(t *testing.T) {
		t.Parallel()
		m, conn, _, rec := newLoggedManager(t)
		s, p := newSecurePair(t, m, 100, false)
		handled := 0
		m.SetProtocolHandler(im.InteractionModelProtocolID, func(*Exchange, *Message) { handled++ })
		p.send(t, s.ID(), message.ProtocolHeader{ExchangeID: 0x1234, ProtocolID: 0x7777, Opcode: 0x01}, nil)
		if handled != 0 {
			t.Fatal("a handler received the message")
		}
		if got := rec.aboveDebug(); len(got) != 0 {
			t.Fatalf("records above debug: %v", got)
		}
		if rec.count("matter.controller.unsolicited") != 1 {
			t.Fatal("no matter.controller.unsolicited line")
		}
		conn.none(t)
	})

	t.Run("drops an unsecured message whose payload header is cut short without a warning", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, conn, _, rec := newLoggedManager(t)
			m.SetProtocolHandler(mrp.SecureChannelProtocolID, func(x *Exchange, _ *Message) { x.Close() })
			hdr := headerBytes(message.Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 1})
			m.HandleMessage(append(hdr, 0x01), peerAddr)
			synctest.Wait()
			// matter.js writes the discarded session's end at info level and
			// its case allows it; here nothing logs it.
			for _, r := range rec.aboveDebug() {
				if !strings.HasPrefix(r, "INFO ") {
					t.Errorf("record above info: %s", r)
				}
			}
			if n := emUnsecuredCount(m); n != 0 {
				t.Fatalf("%d unsecured sessions left", n)
			}
			conn.none(t)
		})
	})
}

func TestExchangeManagerU6Delivery(t *testing.T) {
	t.Parallel()
	t.Run("closes the least recently active exchange once a unicast session exceeds its exchange limit", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, clk, rec := newLoggedManager(t)
			s, _ := newSecurePair(t, m, 13, false)
			xs := make([]*Exchange, 0, MaxConcurrentExchangesPerSession+1)
			for range MaxConcurrentExchangesPerSession + 1 {
				x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
				if err != nil {
					t.Fatal(err)
				}
				xs = append(xs, x)
				clk.Advance(time.Millisecond)
			}
			<-xs[0].Done()
			synctest.Wait()
			for i, x := range xs[1:] {
				if isDone(x) {
					t.Errorf("exchange %d closed, want only the first", i+1)
				}
			}
			// One record, at debug: a peer decides how often it is written.
			if n := rec.count("matter.controller.exchange_evicted"); n != 1 {
				t.Errorf("%d eviction lines, want one", n)
			}
			if got := rec.aboveDebug(); len(got) != 0 {
				t.Errorf("records above debug: %v", got)
			}
		})
	})

	t.Run("delivers the next message of an unsecured session to its exchange", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
			h, delivered := emKeepingHandler()
			m.SetProtocolHandler(mrp.SecureChannelProtocolID, h)
			unsecuredRequest(m, 1, 1, 1, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), nil)
			synctest.Wait()
			unsecuredRequest(m, 1, 2, 1, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), nil)
			synctest.Wait()
			// matter.js's [2] counts the first message too.
			if got := delivered(); !slices.Equal(got, []int{1}) {
				t.Fatalf("messages read per exchange = %v, want [1]", got)
			}
		})
	})

	t.Run("keeps an exchange this node initiated apart from a peer exchange with the same id", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// On a secure session: Go's inbound unsecured session takes one
			// handshake exchange only (manager.go route/dispatch, Busy).
			m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
			s, p := newSecurePair(t, m, 14, false)
			got := make(chan *Exchange, 2)
			m.SetProtocolHandler(im.InteractionModelProtocolID, func(x *Exchange, _ *Message) { got <- x })
			ours, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			p.send(t, s.ID(), message.ProtocolHeader{Initiator: true, ExchangeID: ours.ID(), ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReadRequest}, nil)
			theirs := <-got
			if theirs == ours || theirs.ID() != ours.ID() {
				t.Fatalf("the peer's exchange %p id %d, ours %p id %d: want a new exchange with the same id", theirs, theirs.ID(), ours, ours.ID())
			}
			if n := queued(ours); n != 0 {
				t.Fatalf("%d messages reached the exchange this node initiated", n)
			}
		})
	})
}
