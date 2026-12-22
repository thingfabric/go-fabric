// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ble

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// askingClient calls the scanner from every answer it gives, as a client
// does whose answers wait for a lock it holds while it reports to the
// scanner.
type askingClient struct {
	*proxyClient
	ask func()
}

func (a *askingClient) IsPeripheralReachable(address string) bool {
	a.ask()
	return a.proxyClient.IsPeripheralReachable(address)
}

func (a *askingClient) ListeningTime() time.Duration {
	a.ask()
	return a.proxyClient.ListeningTime()
}

// TestScannerAsksTheClientWithoutItsLock: no path of the scanner calls the
// client with the scanner's lock held.
func TestScannerAsksTheClientWithoutItsLock(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	c := &askingClient{proxyClient: newProxy(clock)}
	s := NewScanner(c, ScannerOptions{Clock: clock})
	c.ask = func() { s.Cancel(discovery.ByLongDiscriminator(1)) } // takes the lock
	id := discovery.ByLongDiscriminator(1737)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.discover(addrA, serviceDataA)
		want(t, s.Discovered(id), addrA)
		if d, err := s.Find(ctx, id, time.Second, false); err != nil || len(d) != 1 {
			t.Errorf("Find = %v, %v", d, err)
		}
		d, err := s.FindContinuously(ctx, id, func(context.Context, Device) { cancel() }, 0)
		if err != nil || len(d) != 1 {
			t.Errorf("FindContinuously = %v, %v", d, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the scanner holds its lock while it asks the client")
	}
}
