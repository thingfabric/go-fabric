// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestUnparsableHeadersWarnOncePerInterval: datagrams of an
// unauthenticated sender whose message header does not parse write one
// Warn line per interval, not one per datagram.
func TestUnparsableHeadersWarnOncePerInterval(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}, logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	src := udpRoute{&net.UDPAddr{IP: net.IPv6loopback, Port: 5540}}
	for range 50 {
		if err := b.dispatch(context.Background(), []byte{0x00, 0x00}, src); err == nil {
			t.Fatal("a two-byte datagram parsed")
		}
	}
	if n := strings.Count(buf.String(), "matter.rx.header"); n != 1 {
		t.Fatalf("%d Warn lines for 50 unparsable datagrams, want 1:\n%s", n, buf.String())
	}
}

// TestUnauthenticatedHandshakeLinesOncePerInterval: the lines a message
// writes that no handshake or window takes — a Sigma1 the
// handler fails, the failure report that lost its place to a newer one, a
// PBKDFParamRequest with no window open — reach their level once per
// interval, and at Debug in between.
func TestUnauthenticatedHandshakeLinesOncePerInterval(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var buf syncBuffer
		n := newTestNet()
		b := startOnLogged(t, n, wbEmptySnapshotter, mdns.NewNoop(), Config{
			Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: newFakeClock(),
		}, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})), nil)
		b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
		b.AttachCaseHandlerProvider(caseHandlerFunc(func(HandshakeKey) CaseHandler {
			return erroringCaseHandler{err: errors.New("the handler's refusal")}
		}))
		peer := newPipelinePeer(t, b, n, 0)
		const sent = 100
		for i := range sent {
			// What the bridge makes of each is its own matter: the lines count.
			peer.nodeID = datatype.NodeID(0x66600000 + i)
			_ = peer.send(mrp.SCOpcodeSigma1, datatype.ExchangeID(0x4000+i), []byte{0x15, byte(i), 0x18}, nil)
			_ = peer.send(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(0x6000+i), []byte{0x15, 0x18}, nil)
		}
		out := buf.String()
		for _, event := range []string{"matter.rx.sc.case_err", "matter.tx.reliable.unsecured_evicted", "matter.rx.sc.pase_window_closed"} {
			if got := strings.Count(out, "msg="+event+" "); got != 1 {
				t.Errorf("%d lines of %s for %d messages, want 1", got, event, sent)
			}
		}
	})
}
