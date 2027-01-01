// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/transport/udp"
)

// TestASocketClosedUnderTheControllerIsOpenedAgain: a controller whose UDP socket
// is gone says so (NetworkErr) and opens its address again after a pause, instead
// of staying deaf until a restart.
func TestASocketClosedUnderTheControllerIsOpenedAgain(t *testing.T) {
	t.Parallel()
	network := memnet.New(memnet.Options{})
	var mu sync.Mutex
	var opened []*udp.Listener
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	clk := clocktest.New(time.Unix(2_000_000_000, 0))
	cfg := config(openDB(t))
	cfg.Clock, cfg.ManualStart = clk, true
	cfg.OpenListener = func() (*controller.UDPListener, error) {
		mu.Lock()
		defer mu.Unlock()
		c, err := network.Listen(addr)
		if err != nil {
			return nil, err
		}
		addr = c.UDPAddr()
		opened = append(opened, udp.NewFromConn(c))
		return opened[len(opened)-1], nil
	}
	c, err := controller.New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(context.Background()) }()
	if err := c.NetworkErr(); err != nil {
		t.Fatalf("NetworkErr of a serving controller = %v", err)
	}
	was := c.Addr().String()
	_ = opened[0].Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	until := func(what string, done func() bool) {
		t.Helper()
		for !done() {
			if ctx.Err() != nil {
				t.Fatal(what)
			}
			clk.Yield()
		}
	}
	until("the lost socket is not reported", func() bool { return errors.Is(c.NetworkErr(), udp.ErrReceiveStopped) })
	until("the socket is not opened again", func() bool { clk.Advance(time.Second); return c.NetworkErr() == nil })
	if got := c.Addr().String(); got != was {
		t.Errorf("the new socket is at %s, want %s", got, was)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(opened) != 2 {
		t.Errorf("%d sockets opened, want 2", len(opened))
	}
}
