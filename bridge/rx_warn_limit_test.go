// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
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
