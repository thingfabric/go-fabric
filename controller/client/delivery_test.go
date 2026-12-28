// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
)

// TestDeliveryOfALITPeer: a registered LIT peer that sleeps holds a request:
// the limit is the one a Read under the same context fails with, the
// expected Check-In the client's own. Awake, it is sent to at once.
func TestDeliveryOfALITPeer(t *testing.T) {
	t.Parallel()
	p := litOperatingPair(t)
	icdReRegister(t, p)
	p.eventually(t, "the peer asleep", func() bool { w := p.wakefulness(t); return w != nil && w.RequiresAwait() && !w.Awake() })
	d := p.node.Delivery(context.Background())
	due, _ := p.icd().NextExpectedCheckIn()
	if d.Kind != client.DeliverHeld || d.Limit != p.wakefulness(t).NextCheckInWithin() || !d.CheckIn.Equal(due) {
		t.Fatalf("asleep: %+v, want held to the next Check-In %v", d, due)
	}
	ctx := client.WithICDAwaitTimeout(parityCtx(t), 7*time.Second)
	if d := p.node.Delivery(ctx); d.Kind != client.DeliverHeld || d.Limit != 7*time.Second {
		t.Errorf("asleep with a wait of 7 s: %+v", d)
	}
	var asleep *client.ICDPeerAsleepError
	if err := p.do(t, func(rctx context.Context) error {
		_, err := p.node.Read(client.WithICDAwaitTimeout(rctx, 7*time.Second), descriptorRead)
		return err
	}); !errors.As(err, &asleep) || asleep.Timeout != 7*time.Second {
		t.Errorf("the read ended with %v, want the peer asleep for the 7 s Delivery told", err)
	}
	asleep = nil
	if err := p.do(t, func(rctx context.Context) error {
		return p.node.AwaitAwake(client.WithICDAwaitTimeout(rctx, 7*time.Second))
	}); !errors.As(err, &asleep) || asleep.Timeout != 7*time.Second {
		t.Errorf("AwaitAwake ended with %v, want the peer asleep for the same 7 s", err)
	}
	p.wakefulness(t).NoteActive()
	if err := p.node.AwaitAwake(context.Background()); err != nil {
		t.Errorf("AwaitAwake of an awake peer: %v", err)
	}
	if d := p.node.Delivery(context.Background()); d.Kind != client.DeliverNow || d.Limit <= 0 {
		t.Errorf("awake: %+v, want sent now, bounded", d)
	}
}

// TestDeliveryOfASleepyPeer: an ICD the controller holds nothing for is sent
// to at once and may answer late; the limit takes it as idle, and adds the
// connection timeout when there is no session. A node that does not sleep
// is sent to at once.
func TestDeliveryOfASleepyPeer(t *testing.T) {
	t.Parallel()
	off := client.CommissionOptions{AutoSubscribe: client.AutoSubscribeOff}
	// One site at a time (quietSite): the subtests run one after the other.
	t.Run("a SIT peer", func(t *testing.T) {
		t.Parallel()
		cfg := icdLITConfig(false)
		cfg.Mode = node.ICDModeSIT
		p := newICDPair(t, icdPairOptions{cfg: cfg, commission: off})
		d := p.node.Delivery(context.Background())
		if d.Kind != client.DeliverSleepy || !d.CheckIn.IsZero() || d.Limit <= 0 {
			t.Fatalf("%+v, want sleepy with a bound and no Check-In", d)
		}
		peer := fabrictestseam.ControllerOf(p.pair.Controller).Peers().Get(p.peerAddr(t))
		if err := p.do(t, func(ctx context.Context) error { peer.Disconnect(ctx, context.Canceled); return nil }); err != nil {
			t.Fatal(err)
		}
		if gone := p.node.Delivery(context.Background()); gone.Kind != client.DeliverSleepy || gone.Limit < d.Limit+time.Minute {
			t.Errorf("without a session: %+v, want the connection timeout on top of %v", gone, d.Limit)
		}
	})
	t.Run("a node that does not sleep", func(t *testing.T) {
		t.Parallel()
		p := newICDPair(t, icdPairOptions{noICD: true, commission: off})
		if d := p.node.Delivery(context.Background()); d.Kind != client.DeliverNow || d.Limit <= 0 {
			t.Errorf("%+v, want sent now, bounded", d)
		}
	})
}

// TestDeliveryWithoutAPeer: a node that is not commissioned has no bound,
// and every kind has its name.
func TestDeliveryWithoutAPeer(t *testing.T) {
	t.Parallel()
	n, err := client.NewNode(context.Background(), client.NodeConfig{ID: "peer1"})
	if err != nil {
		t.Fatal(err)
	}
	if d := n.Delivery(context.Background()); d != (client.Delivery{Kind: client.DeliverNow}) {
		t.Errorf("not commissioned: %+v", d)
	}
	for k, want := range map[client.DeliveryKind]string{0: "unknown", client.DeliverNow: "now", client.DeliverHeld: "held", client.DeliverSleepy: "sleepy"} {
		if k.String() != want {
			t.Errorf("%d: %q, want %q", k, k.String(), want)
		}
	}
}
