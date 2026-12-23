// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"net"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The bubble harness of the external tests: package bridge's
// memnet_bubble_test.go, reduced to what a test outside the package can
// reach. A test that starts a bridge whose socket is not its subject runs
// in a synctest bubble and lets the bridge serve an in-memory network of
// its own, through Config.OpenListener (bridge.SetOpenListener, the
// export_test.go setter for a bridge already built).

// inBubble runs body in a synctest bubble.
func inBubble(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, body)
}

// serveInMemory makes b's Start serve a socket on an in-memory network
// of its own instead of binding a kernel one; b must not be started.
func serveInMemory(t *testing.T, b *bridge.Bridge) {
	t.Helper()
	n := memnet.New(memnet.Options{})
	if !bridge.SetOpenListener(b, func() (*udp.Listener, error) {
		c, err := n.Listen(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, err
		}
		return udp.NewFromConn(c), nil
	}) {
		t.Fatal("the bridge does not serve an in-memory network (started, or TCP incoming)")
	}
}
