// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
)

// wrappedAdvertiser is a host's decorator of the usual shape: it embeds
// the advertiser it wraps and overrides Publish.
type wrappedAdvertiser struct {
	mdns.Advertiser
	published int
}

func (w *wrappedAdvertiser) Publish(ctx context.Context, svc mdns.Service, event mdns.BroadcastEvent) error {
	w.published++
	return w.Advertiser.Publish(ctx, svc, event)
}

// TestIsEnabled (issue #119): the Responder publishes, Noop does not, a
// wrapper says what the advertiser it wraps says — Enabled is part of the
// contract, so embedding forwards it — and nil is not an advertiser.
func TestIsEnabled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		a    mdns.Advertiser
		want bool
	}{
		"responder":         {mdns.NewResponder(), true},
		"noop":              {mdns.NewNoop(), false},
		"wrapped noop":      {&wrappedAdvertiser{Advertiser: mdns.NewNoop()}, false},
		"wrapped responder": {&wrappedAdvertiser{Advertiser: mdns.NewResponder()}, true},
		"nil":               {nil, false},
	} {
		if got := mdns.IsEnabled(tc.a); got != tc.want {
			t.Errorf("%s: IsEnabled = %v, want %v", name, got, tc.want)
		}
	}
}

// TestNoopTakesTheBroadcastEvents: Noop implements the broadcast events
// empty and reports no failure, so an owner calls them on any advertiser.
func TestNoopTakesTheBroadcastEvents(t *testing.T) {
	t.Parallel()
	n := mdns.NewNoop()
	n.TriggerReannounce(context.Background())
	n.ServiceConnected("x", mdns.ServiceTypeOperational)
	n.ServiceDisconnected("x", mdns.ServiceTypeOperational)
	n.ServiceRetransmission("x", mdns.ServiceTypeOperational)
	if err := n.Err(); err != nil {
		t.Fatalf("Noop.Err() = %v, want nil", err)
	}
	if got := n.Active(); len(got) != 0 {
		t.Fatalf("Noop.Active() = %v after the events, want none", got)
	}
}
