// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Copyright 2014-2017 Nest Labs, Inc, Apache-2.0.

package ble_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/btp"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// echo is a peripheral that answers every unsecured Matter message with
// one on the same exchange, as a responder, carrying the payload back.
func echo(t *testing.T, got chan<- message.ProtocolHeader) *bletest.Peripheral {
	t.Helper()
	return &bletest.Peripheral{
		Address: "11:22:33:44:55:66", Discriminator: 3840, VendorID: 0xFFF1, ProductID: 0x8001, ATTMTU: 100,
		Serve: func(conn *btp.Conn) (func([]byte), func()) {
			var counter datatype.MessageCounter = 7
			return func(msg []byte) {
				hdr, hl, err := message.UnmarshalHeader(msg)
				if err != nil {
					t.Error(err)
					return
				}
				proto, pl, err := message.UnmarshalProtocolHeader(msg[hl:])
				if err != nil {
					t.Error(err)
					return
				}
				got <- proto
				counter++
				rh := message.Header{MessageCounter: counter, DestSize: message.DestNodeID, DestNodeID: hdr.SourceNodeID}
				rp := message.ProtocolHeader{NeedsAck: true, Opcode: uint8(mrp.SCOpcodePBKDFParamResponse), ExchangeID: proto.ExchangeID, ProtocolID: proto.ProtocolID}
				out := append(headerBytes(rh), headerBytes(rp)...)
				_ = conn.Send(append(out, msg[hl+pl:]...))
			}, nil
		},
	}
}

func TestDialRunsExchangesWithoutMRP(t *testing.T) {
	got := make(chan message.ProtocolHeader, 4)
	p := echo(t, got)
	central := bletest.NewCentral(p)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ch, err := ble.Dial(ctx, central, ble.Peripheral{Address: p.Address}, ble.DialOptions{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Peripheral().Address != p.Address || ch.Conn().Session().FragmentSize() != 97 || ch.Route() != route.BLE(p.Address) {
		t.Fatalf("channel %v %d %v", ch.Peripheral(), ch.Conn().Session().FragmentSize(), ch.Route())
	}
	s, err := ch.Exchanges().NewUnsecuredSession(ch.Route(), nil)
	if err != nil {
		t.Fatal(err)
	}
	x, err := ch.Exchanges().Initiate(s, mrp.SecureChannelProtocolID, exchange.Options{})
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 300) // several BTP segments
	payload[299] = 0x5a
	if err := x.Send(ctx, uint8(mrp.SCOpcodePBKDFParamRequest), payload, exchange.SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if proto := <-got; proto.NeedsAck || proto.HasAck {
		t.Fatalf("request over BTP asks for MRP: %+v", proto)
	}
	msg, err := x.Next(ctx, exchange.ReceiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if mrp.SCOpcode(msg.Opcode) != mrp.SCOpcodePBKDFParamResponse || len(msg.Payload) != 300 || msg.Payload[299] != 0x5a || msg.RequiresAck {
		t.Fatalf("response %+v", msg)
	}
	if err := ch.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("not closed")
	}
	if !errors.Is(ch.ClosedCause(), btp.ErrDisconnected) {
		t.Fatal("the channel's close cause is no disconnect")
	}
}

// silent is a connection whose peripheral never answers the handshake.
type silent struct {
	gone chan struct{}
	once sync.Once
}

func (s *silent) ATTMTU() int                                     { return 0 }
func (s *silent) WriteC1(context.Context, []byte) error           { return nil }
func (s *silent) SubscribeC2(context.Context, func([]byte)) error { return nil }
func (s *silent) UnsubscribeC2(context.Context) error             { return nil }
func (s *silent) ReadC3(context.Context) ([]byte, error)          { return nil, errors.New("none") }
func (s *silent) Disconnected() <-chan struct{}                   { return s.gone }
func (s *silent) Disconnect() error {
	s.once.Do(func() { close(s.gone) })
	return nil
}

// silentCentral connects to a silent peripheral, a new link each time; dropped
// says that every link is down as it opens.
type silentCentral struct {
	conn     *silent
	connects int
	dropped  bool
}

func (c *silentCentral) SetDiscoveryCallback(func(ble.Peripheral, []byte)) {}
func (c *silentCentral) StartScanning(context.Context) error               { return nil }
func (c *silentCentral) StopScanning(context.Context) error                { return nil }
func (c *silentCentral) Connect(context.Context, ble.Peripheral) (ble.Connection, error) {
	c.connects++
	if c.connects > 1 && !c.dropped {
		c.conn = &silent{gone: make(chan struct{})}
	}
	return c.conn, nil
}

func TestDialHandshakeTimeoutAndDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := clocktest.New(time.Unix(0, 0))
		c := &silentCentral{conn: &silent{gone: make(chan struct{})}}
		errc := make(chan error, 1)
		go func() {
			_, err := ble.Dial(context.Background(), c, ble.Peripheral{Address: "x"}, ble.DialOptions{Version: versiontest.Profile(), Clock: clock})
			errc <- err
		}()
		// The handshake of each attempt arms its response timeout; nothing
		// answers, so it expires once the clock passes btp.ConnRspTimeout.
		for range 3 {
			synctest.Wait() // the handshake has armed what it waits on
			if !slices.Contains(clock.Armed(), btp.ConnRspTimeout) {
				t.Fatalf("no %v handshake timeout armed (armed %v)", btp.ConnRspTimeout, clock.Armed())
			}
			clock.Advance(btp.ConnRspTimeout)
		}
		if err := <-errc; !errors.Is(err, ble.ErrHandshakeTimeout) {
			t.Fatalf("Dial = %v", err)
		}
		// A connection that drops during the handshake.
		c2 := &silentCentral{conn: &silent{gone: make(chan struct{})}, dropped: true}
		_ = c2.conn.Disconnect()
		if _, err := ble.Dial(context.Background(), c2, ble.Peripheral{Address: "y"}, ble.DialOptions{Version: versiontest.Profile()}); !errors.Is(err, btp.ErrDisconnected) {
			t.Fatalf("Dial on a dropped connection = %v", err)
		}
		// An unknown peripheral.
		if _, err := ble.Dial(context.Background(), bletest.NewCentral(), ble.Peripheral{Address: "z"}, ble.DialOptions{Version: versiontest.Profile()}); !errors.Is(err, bletest.ErrUnknownPeripheral) {
			t.Fatalf("Dial to an unknown peripheral = %v", err)
		}
	})
}

func TestChannelClosesWhenPeripheralDrops(t *testing.T) {
	got := make(chan message.ProtocolHeader, 4)
	p := echo(t, got)
	central := bletest.NewCentral(p)
	ch, err := ble.Dial(context.Background(), central, ble.Peripheral{Address: p.Address}, ble.DialOptions{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	// The central's own BTP session ends, and the channel with it.
	_ = ch.Conn().Session().Close()
	select {
	case <-ch.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the channel did not close")
	}
}

// TestRenegotiationBoundsItsGATTCalls covers the bounds matter.js puts on
// the renegotiation's GATT calls (packages/nodejs-ble/src/NobleBleChannel.ts:581,
// :604-608 at 2fc8945be): a peripheral that vanished without a disconnect
// event leaves the unsubscribe or the handshake write pending, and the
// renegotiation fails within the bound, closing the channel.
func TestRenegotiationBoundsItsGATTCalls(t *testing.T) {
	payload := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99}
	small := []byte{0xaa, 0xbb}
	cases := []struct {
		name  string
		fault func(*bletest.Faults)
		bound time.Duration
	}{
		{"an unsubscribe that never completes", func(f *bletest.Faults) { f.HangUnsubscribeC2From = 1 }, ble.DisconnectTimeout},
		{"a handshake write that never completes", func(f *bletest.Faults) { f.HangHandshakeWriteFrom = 2 }, btp.ConnRspTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock := clocktest.New(time.Unix(0, 0))
				peer := newStallPeer(btp.MinimumATTMTU)
				tc.fault(&peer.p.Faults)
				ch := peer.dial(t, clock)
				stall(t, clock, ch, peer, payload)
				parked := parkSend(ch, small)
				synctest.Wait()
				if isClosed(ch.Closed()) {
					t.Fatal("the channel closed before the bound")
				}
				if !slices.Contains(clock.Armed(), tc.bound) {
					t.Fatalf("no %v bound armed (armed %v)", tc.bound, clock.Armed())
				}
				clock.Advance(tc.bound)
				synctest.Wait()
				if !isClosed(ch.Closed()) {
					t.Fatal("the channel stayed open after the bound")
				}
				if err := <-parked; !errors.Is(err, btp.ErrDisconnected) {
					t.Fatalf("the parked send = %v", err)
				}
			})
		})
	}
}

// recorder is a log handler that keeps each record's message.
type recorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	r.msgs = append(r.msgs, rec.Message)
	r.mu.Unlock()
	return nil
}

func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func (r *recorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.msgs)
}

// answering is a connection whose peripheral answers the handshake; it
// keeps the C2 handler, as a GATT stack can still call it after the
// unsubscribe.
type answering struct {
	silent
	mu sync.Mutex
	on func([]byte)
}

func (a *answering) SubscribeC2(_ context.Context, on func([]byte)) error {
	a.mu.Lock()
	a.on = on
	a.mu.Unlock()
	resp := btp.EncodeHandshakeResponse(btp.HandshakeResponse{Version: 4, ATTMTU: btp.MinimumATTMTU, WindowSize: 4})
	go on(resp)
	return nil
}

func (a *answering) indicate(data []byte) {
	a.mu.Lock()
	on := a.on
	a.mu.Unlock()
	on(data)
}

// answeringConnCentral connects every peripheral over conn.
type answeringConnCentral struct {
	silentCentral
	conn *answering
}

func (c *answeringConnCentral) Connect(context.Context, ble.Peripheral) (ble.Connection, error) {
	return c.conn, nil
}

// TestCloseWaitsForTheRenegotiation: a renegotiation in flight — its
// handshake write hanging — has ended when Close returns (ADR 0026
// principle 5): Close ends the channel's life, which the handshake runs
// under, and waits for the renegotiation's goroutine.
func TestCloseWaitsForTheRenegotiation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := clocktest.New(time.Unix(0, 0))
		peer := newStallPeer(btp.MinimumATTMTU)
		peer.p.Faults.HangHandshakeWriteFrom = 2
		rec := &recorder{}
		ch, err := ble.Dial(t.Context(), bletest.NewCentral(peer.p), ble.Peripheral{Address: peer.p.Address},
			ble.DialOptions{Version: versiontest.Profile(), Clock: clock, Logger: slog.New(rec)})
		if err != nil {
			t.Fatal(err)
		}
		stall(t, clock, ch, peer, []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99})
		synctest.Wait()
		_ = ch.Close(context.Background())
		if !slices.Contains(rec.seen(), "matter.ble.renegotiation_ended_by_close") {
			t.Errorf("Close returned before the renegotiation ended (log %q)", rec.seen())
		}
	})
}

// TestCloseDetachesTheC2Handler: data on C2 after Close reaches no
// session — matter.js's close detaches the handler
// (packages/nodejs-ble/src/NobleBleChannel.ts:1012 at 2fc8945be).
func TestCloseDetachesTheC2Handler(t *testing.T) {
	conn := &answering{silent: silent{gone: make(chan struct{})}}
	rec := &recorder{}
	ch, err := ble.Dial(t.Context(), &answeringConnCentral{conn: conn}, ble.Peripheral{Address: "x"},
		ble.DialOptions{Version: versiontest.Profile(), Clock: clocktest.New(time.Unix(0, 0)), Logger: slog.New(rec)})
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	conn.indicate([]byte{0x05, 0x00, 0x00, 0x00})
	msgs := rec.seen()
	if !slices.Contains(msgs, "matter.ble.c2_after_detach") || slices.Contains(msgs, "matter.btp.rx_inactive") {
		t.Fatalf("C2 data after Close reached the session: %v", msgs)
	}
}

// TestSessionCloseEndsTheChannelBeforeTheGATTRelease: a BTP session that
// closes on its own (its ack or idle timer, a peripheral gone silent)
// ends the channel at once, while the C2 unsubscribe still waits on the
// dead link — matter.js's disconnect callback starts the unsubscribe and
// the disconnect without awaiting them
// (packages/nodejs-ble/src/NobleBleChannel.ts:790-807 at 2fc8945be), so
// the channel reports its loss and a send in that window reads as
// channel loss, not as a bare BTP flow error.
func TestSessionCloseEndsTheChannelBeforeTheGATTRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := clocktest.New(time.Unix(0, 0))
		peer := newStallPeer(btp.MinimumATTMTU)
		peer.p.Faults.HangUnsubscribeC2From = 1
		ch := peer.dial(t, clock)
		closed := make(chan error, 1)
		go func() { closed <- ch.Conn().Session().Close() }()
		synctest.Wait() // the session's close is in the unsubscribe
		if !slices.Contains(clock.Armed(), ble.DisconnectTimeout) {
			t.Fatalf("no %v unsubscribe bound armed (armed %v)", ble.DisconnectTimeout, clock.Armed())
		}
		if !isClosed(ch.Closed()) {
			t.Fatal("the channel is still open while the GATT release waits")
		}
		if err := ch.Send(nil, []byte{0x01}); !errors.Is(err, ble.ErrChannelClosed) {
			t.Fatalf("Send during the GATT release = %v, want ErrChannelClosed", err)
		}
		clock.Advance(ble.DisconnectTimeout)
		if err := <-closed; err != nil {
			t.Fatalf("session Close = %v", err)
		}
	})
}

// sized is a peripheral that answers a Matter message with one of total
// bytes on the same exchange.
func sized(t *testing.T, total int) *bletest.Peripheral {
	t.Helper()
	return &bletest.Peripheral{
		Address: "11:22:33:44:55:77", Discriminator: 3840, VendorID: 0xFFF1, ProductID: 0x8001, ATTMTU: 247,
		Serve: func(conn *btp.Conn) (func([]byte), func()) {
			return func(msg []byte) {
				hdr, hl, err := message.UnmarshalHeader(msg)
				if err != nil {
					t.Error(err)
					return
				}
				proto, _, err := message.UnmarshalProtocolHeader(msg[hl:])
				if err != nil {
					t.Error(err)
					return
				}
				rh := message.Header{MessageCounter: 9, DestSize: message.DestNodeID, DestNodeID: hdr.SourceNodeID}
				rp := message.ProtocolHeader{Opcode: uint8(mrp.SCOpcodePBKDFParamResponse), ExchangeID: proto.ExchangeID, ProtocolID: proto.ProtocolID}
				out := append(headerBytes(rh), headerBytes(rp)...)
				// Past Conn.Send's 1232-byte cap: the session takes up to
				// the 16-bit declared length, as a hostile peer sends.
				if err := conn.Session().Send(append(out, make([]byte, total-len(out))...)); err != nil {
					t.Error(err)
				}
			}, nil
		},
	}
}

// TestInboundMessageAboveTheDatagramBoundEndsTheChannel: a reassembled
// BTP message above the module's datagram bound is not delivered — the
// BTP session closes and the channel ends, as connectedhomeip refuses a
// message larger than its reassembly buffer with
// CHIP_ERROR_INBOUND_MESSAGE_TOO_BIG (src/ble/BtpEngine.cpp:312-314,
// BtpEngine.cpp:329-331 at 043d5633); one at the bound is delivered.
func TestInboundMessageAboveTheDatagramBoundEndsTheChannel(t *testing.T) {
	for _, tc := range []struct {
		total     int
		delivered bool
	}{{2048, true}, {2049, false}} {
		p := sized(t, tc.total)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ch, err := ble.Dial(ctx, bletest.NewCentral(p), ble.Peripheral{Address: p.Address}, ble.DialOptions{Version: versiontest.Profile()})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		s, err := ch.Exchanges().NewUnsecuredSession(ch.Route(), nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		x, err := ch.Exchanges().Initiate(s, mrp.SecureChannelProtocolID, exchange.Options{})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if err := x.Send(ctx, uint8(mrp.SCOpcodePBKDFParamRequest), []byte{1}, exchange.SendOptions{}); err != nil {
			cancel()
			t.Fatal(err)
		}
		if tc.delivered {
			msg, err := x.Next(ctx, exchange.ReceiveOptions{})
			if err != nil || mrp.SCOpcode(msg.Opcode) != mrp.SCOpcodePBKDFParamResponse {
				t.Fatalf("%d bytes: response %+v, %v", tc.total, msg, err)
			}
			_ = ch.Close(context.Background())
		} else {
			select {
			case <-ch.Closed():
			case <-ctx.Done():
				t.Fatalf("%d bytes: the channel did not end", tc.total)
			}
			nctx, ncancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			msg, err := x.Next(nctx, exchange.ReceiveOptions{})
			ncancel()
			if err == nil {
				t.Fatalf("%d bytes: delivered %+v", tc.total, msg)
			}
		}
		cancel()
	}
}

// TestCloseWithAnExpiredContextReleases (#739, ADR 0026 principle 5): a Close
// whose ctx is already done releases the channel all the same — its life
// ended, the manager, the BTP session and the GATT connection closed, as
// the peripheral's C2 unsubscribe and the central's disconnect show —
// and returns without waiting: nil when nothing was left to wait for,
// else an error wrapping ctx's. The renegotiation in flight ends on the
// life Close ended, and synctest.Test fails on a goroutine left behind.
func TestCloseWithAnExpiredContextReleases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := clocktest.New(time.Unix(0, 0))
		peer := newStallPeer(btp.MinimumATTMTU)
		peer.p.Faults.HangHandshakeWriteFrom = 2
		rec := &recorder{}
		central := &disconnectCentral{Central: bletest.NewCentral(peer.p)}
		ch, err := ble.Dial(t.Context(), central, ble.Peripheral{Address: peer.p.Address},
			ble.DialOptions{Version: versiontest.Profile(), Clock: clock, Logger: slog.New(rec)})
		if err != nil {
			t.Fatal(err)
		}
		stall(t, clock, ch, peer, []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99})
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := ch.Close(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Close with an expired ctx = %v, want nil or context.Canceled", err)
		}
		select {
		case <-ch.Closed():
		default:
			t.Fatal("Close with an expired ctx left the channel open")
		}
		if got := peer.p.Observed().Unsubscribes; got != 1 {
			t.Errorf("the peripheral saw %d C2 unsubscribes, want 1", got)
		}
		if !central.disconnected.Load() {
			t.Error("Close with an expired ctx left the GATT connection up")
		}
		synctest.Wait()
		if !slices.Contains(rec.seen(), "matter.ble.renegotiation_ended_by_close") {
			t.Errorf("the renegotiation did not end on the closed life (log %q)", rec.seen())
		}
	})
}

// disconnectCentral is a central whose connections record their
// Disconnect: what the peripheral side of bletest does not observe.
type disconnectCentral struct {
	ble.Central
	disconnected atomic.Bool
}

func (c *disconnectCentral) Connect(ctx context.Context, p ble.Peripheral) (ble.Connection, error) {
	conn, err := c.Central.Connect(ctx, p)
	if err != nil {
		return nil, err
	}
	return &disconnectRecorder{Connection: conn, c: c}, nil
}

// disconnectRecorder is a connection of disconnectCentral.
type disconnectRecorder struct {
	ble.Connection
	c *disconnectCentral
}

func (r *disconnectRecorder) Disconnect() error {
	r.c.disconnected.Store(true)
	return r.Connection.Disconnect()
}

// TestCloseReleasesBeforeItWaitsForAHandler (#739, ADR 0026 principle 5): Close
// with a live ctx releases the channel — the BTP session closed, which
// unsubscribes C2, the GATT connection dropped, Closed fired — before it
// waits for a handler of the exchange manager that blocks in host code;
// only Close's return waits for that handler. A Close that waited first
// would hold the link for as long as the host code blocks.
func TestCloseReleasesBeforeItWaitsForAHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := clocktest.New(time.Unix(0, 0))
		peer := newStallPeer(btp.MinimumATTMTU)
		central := &disconnectCentral{Central: bletest.NewCentral(peer.p)}
		ch, err := ble.Dial(t.Context(), central, ble.Peripheral{Address: peer.p.Address}, ble.DialOptions{Version: versiontest.Profile(), Clock: clock})
		if err != nil {
			t.Fatal(err)
		}
		entered, unblock := make(chan struct{}), make(chan struct{})
		ch.Exchanges().SetCheckInReceiver(func([]byte) bool {
			close(entered)
			<-unblock // host code that blocks
			return false
		})
		// An ICD Check-In the peer opens: its handler runs on a goroutine
		// of the manager, which the manager's Close waits for.
		hdr := message.Header{MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 0xBBBB}
		proto := message.ProtocolHeader{Initiator: true, Opcode: uint8(mrp.SCOpcodeIcdCheckIn), ExchangeID: 0x5001, ProtocolID: mrp.SecureChannelProtocolID}
		ch.Exchanges().HandleMessage(append(append(headerBytes(hdr), headerBytes(proto)...), 0x01), ch.Route())
		<-entered

		closed := make(chan error, 1)
		go func() { closed <- ch.Close(context.Background()) }()
		synctest.Wait()
		if !isClosed(ch.Closed()) {
			t.Error("Closed has not fired while the handler blocks")
		}
		if got := peer.p.Observed().Unsubscribes; got != 1 {
			t.Errorf("the peripheral saw %d C2 unsubscribes while the handler blocks, want 1", got)
		}
		if !central.disconnected.Load() {
			t.Error("the GATT connection is still up while the handler blocks")
		}
		select {
		case err := <-closed:
			t.Fatalf("Close returned %v before the handler did", err)
		default:
		}
		close(unblock)
		if err := <-closed; err != nil {
			t.Fatalf("Close = %v", err)
		}
	})
}
