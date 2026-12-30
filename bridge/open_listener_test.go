// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/udp"
)

// TestNewRefusesOpenListenerWithTCPIncoming: a listener the host opened
// carries UDP only; the TCP listener binds the UDP socket's port, which
// such a listener does not give it, so New refuses the pair.
func TestNewRefusesOpenListenerWithTCPIncoming(t *testing.T) {
	t.Parallel()
	open := func() (*udp.Listener, error) { return nil, errors.New("not called") }
	_, err := bridge.New(emptySnapshotter, mdns.NewNoop(), bridge.Config{
		Version:      versiontest.Profile(),
		OpenListener: open,
		TCP:          bridge.TCPConfig{Incoming: true},
	}, nil)
	if !errors.Is(err, bridge.ErrOpenListenerWithTCP) {
		t.Fatalf("New(OpenListener, TCP.Incoming) = %v, want ErrOpenListenerWithTCP", err)
	}
}
