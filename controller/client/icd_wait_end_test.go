// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
)

// writeLabel writes the peer's NodeLabel.
func (p *icdPair) writeLabel(ctx context.Context) error {
	_, err := p.node.Write(ctx, []client.WriteRequest{{Path: client.AttributeAt(0, 0x0028, 0x0005), Value: spec.String("x")}}, client.WriteOptions{})
	return err
}

// heldRequests starts one of every request that is held for p's sleeping
// peer, by name.
func (p *icdPair) heldRequests(t *testing.T) map[string]*started {
	t.Helper()
	ctx := parityCtx(t)
	stay := icddef.StayActiveRequestRequest{StayActiveDuration: 1000}
	held := map[string]*started{
		"AwaitAwake": start(func() error { return p.node.AwaitAwake(ctx) }),
		"Read":       start(func() error { _, err := p.node.Read(ctx, descriptorRead); return err }),
		"Write":      start(func() error { return p.writeLabel(ctx) }),
		"Invoke":     start(func() error { _, err := p.node.Invoke(ctx, 0, stay, client.InvokeOptions{}); return err }),
		"InvokeBatch": start(func() error {
			_, err := p.node.InvokeBatch(ctx, []client.CommandRequest{{Request: stay}}, client.InvokeOptions{})
			return err
		}),
	}
	p.settle(t)
	for name, s := range held {
		if s.done.Load() {
			t.Fatalf("%s was not held: %v", name, s.error())
		}
	}
	return held
}

// TestAHeldRequestIsNotSentOnceNobodyAwaitsThePeer: what waits for a sleeping
// peer whose registration ends, or that is removed, fails, and the device
// gets none of it.
func TestAHeldRequestIsNotSentOnceNobodyAwaitsThePeer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  func(ctx context.Context, t *testing.T, p *icdPair) error
	}{
		{"the registration forgotten", func(ctx context.Context, _ *testing.T, p *icdPair) error { return p.icd().Forget(ctx) }},
		{"the node removed", func(ctx context.Context, _ *testing.T, p *icdPair) error { return p.reg.Forget(ctx, p.node) }},
		{"the table closed", func(_ context.Context, t *testing.T, p *icdPair) error {
			t.Helper()
			p.table(t).Close()
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, cmds := sleepingLITPeer(t)
			held := p.heldRequests(t)
			if err := p.do(t, func(ctx context.Context) error { return c.end(ctx, t, p) }); err != nil {
				t.Fatal(err)
			}
			for name, s := range held {
				p.eventually(t, name+" ended", s.done.Load)
				var gone *client.ICDPeerNotAwaitedError
				if err := s.error(); !errors.As(err, &gone) || gone.Peer.NodeID == 0 {
					t.Errorf("%s ended with %v, want the peer no longer awaited", name, err)
				}
				var asleep *client.ICDPeerAsleepError
				if errors.As(s.error(), &asleep) {
					t.Errorf("%s ended with the error of a peer that slept on", name)
				}
			}
			p.silence(false)
			p.wakeDevice(t)
			p.advance(t, 10*time.Second)
			if w, s := cmds.attributeWrites(), cmds.stayActiveRequests(); w != 0 || s != 0 {
				t.Errorf("the device got %d writes and %d commands, want none", w, s)
			}
		})
	}
}

// TestAHeldRequestGoesToAPeerThatLeftLIT: a peer that left the LIT mode can
// be reached, so what waited for its Check-In goes out.
func TestAHeldRequestGoesToAPeerThatLeftLIT(t *testing.T) {
	t.Parallel()
	p, cmds := sleepingLITPeer(t)
	held := p.heldRequests(t)
	p.silence(false)
	p.wakefulness(t).SetRequiresAwait(false)
	for name, s := range held {
		p.eventually(t, name+" ended", s.done.Load)
		if err := s.error(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if w, s := cmds.attributeWrites(), cmds.stayActiveRequests(); w != 1 || s != 2 {
		t.Errorf("the device got %d writes and %d commands, want 1 and 2", w, s)
	}
}

// TestUnregisterGivenUpLeavesNothingPending: an Unregister whose hold or
// context ends while the peer sleeps fails then, and the peer's next
// Check-In unregisters nothing. Another one starts anew.
func TestUnregisterGivenUpLeavesNothingPending(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		start func(t *testing.T, p *icdPair) *started
		ended func(err error) bool
	}{
		{"its hold", func(t *testing.T, p *icdPair) *started {
			t.Helper()
			s := start(func() error { return p.icd().Unregister(client.WithICDAwaitTimeout(parityCtx(t), 10*time.Second)) })
			p.settle(t)
			p.advance(t, 11*time.Second)
			return s
		}, func(err error) bool {
			var asleep *client.ICDPeerAsleepError
			return errors.As(err, &asleep) && asleep.Timeout == 10*time.Second
		}},
		{"its context", func(t *testing.T, p *icdPair) *started {
			t.Helper()
			ctx, cancel := context.WithCancel(parityCtx(t))
			s := start(func() error { return p.icd().Unregister(ctx) })
			p.settle(t)
			cancel()
			return s
		}, func(err error) bool { return errors.Is(err, context.Canceled) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p, cmds := sleepingLITPeer(t)
			s := c.start(t, p)
			p.eventually(t, "the unregister given up", s.done.Load)
			if err := s.error(); !c.ended(err) {
				t.Fatalf("unregister: %v", err)
			}
			p.silence(false)
			p.wakeDevice(t)
			p.advance(t, time.Second)
			if _, u := cmds.counts(); u != 0 || !p.icd().Registered() || len(p.deviceServerRegistrations(t)) != 1 {
				t.Fatalf("%d UnregisterClient, registered %v: want the registration kept", u, p.icd().Registered())
			}
			if err := p.do(t, func(ctx context.Context) error { return p.icd().Unregister(ctx) }); err != nil {
				t.Fatalf("the next unregister: %v", err)
			}
			if _, u := cmds.counts(); u != 1 || p.icd().Registered() {
				t.Fatalf("%d UnregisterClient, registered %v: want it ended", u, p.icd().Registered())
			}
		})
	}
}

// TestUnregisterGivenUpOnItsWayIsNotRepeated: when the context ends after
// the local clear, the request is given up with the call: no repetition of it
// reaches the device later. The registration is gone here, and the error
// tells that the peer's entry is not known to be.
func TestUnregisterGivenUpOnItsWayIsNotRepeated(t *testing.T) {
	t.Parallel()
	p := newICDPair(t, icdPairOptions{})
	p.register(t, client.ICDRegisterOptions{})
	dev := p.pair.Device.Addr()
	p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !sameUDP(d.To, dev) })
	ctx, cancel := context.WithCancel(parityCtx(t))
	defer cancel()
	s := start(func() error { return p.icd().Unregister(ctx) })
	p.eventually(t, "the local clear", func() bool { return !p.icd().Registered() })
	p.settle(t)
	cancel()
	p.eventually(t, "the unregister given up", s.done.Load)
	if err := s.error(); !errors.Is(err, context.Canceled) {
		t.Fatalf("unregister: %v, want the context's error", err)
	}
	if client.ICDOperating(p.icd()) {
		t.Fatal("an operation is under way after the unregister returned")
	}
	p.site.Net().Filter(nil)
	p.advance(t, time.Minute)
	if _, u := p.commands.counts(); u != 0 || len(p.deviceServerRegistrations(t)) != 1 {
		t.Fatalf("the device got %d UnregisterClient after the call was given up", u)
	}
}

// TestUnregisterCallersHoldOnTheirOwn: two calls share one unregistration;
// one that gives up fails alone, and the other one goes on.
func TestUnregisterCallersHoldOnTheirOwn(t *testing.T) {
	t.Parallel()
	p, cmds := sleepingLITPeer(t)
	short := start(func() error { return p.icd().Unregister(client.WithICDAwaitTimeout(parityCtx(t), 10*time.Second)) })
	p.settle(t)
	long := start(func() error { return p.icd().Unregister(parityCtx(t)) })
	p.settle(t)
	p.advance(t, 11*time.Second)
	p.eventually(t, "the shorter hold over", short.done.Load)
	var asleep *client.ICDPeerAsleepError
	if !errors.As(short.error(), &asleep) {
		t.Fatalf("the shorter hold: %v, want the peer asleep", short.error())
	}
	if long.done.Load() {
		t.Fatalf("the longer hold ended with the shorter one: %v", long.error())
	}
	p.silence(false)
	p.wakeDevice(t)
	p.eventually(t, "the unregister", long.done.Load)
	if _, u := cmds.counts(); long.error() != nil || u != 1 {
		t.Fatalf("unregister: %v with %d UnregisterClient, want one", long.error(), u)
	}
}

// TestUnregisterOfAPeerNobodyAwaits: an Unregister waits as a request does
// and ends with the same answer when the peer's table closes.
func TestUnregisterOfAPeerNobodyAwaits(t *testing.T) {
	t.Parallel()
	p, cmds := sleepingLITPeer(t)
	s := start(func() error { return p.icd().Unregister(parityCtx(t)) })
	p.settle(t)
	p.table(t).Close()
	p.eventually(t, "the unregister ended", s.done.Load)
	var gone *client.ICDPeerNotAwaitedError
	if !errors.As(s.error(), &gone) {
		t.Fatalf("unregister: %v, want the peer no longer awaited", s.error())
	}
	if _, u := cmds.counts(); u != 0 || !p.icd().Registered() {
		t.Fatalf("%d UnregisterClient, registered %v: want neither sent nor cleared", u, p.icd().Registered())
	}
}

// TestUnregisterGoesOnForACallerWhoseHoldEndsWithTheClear: a second caller
// that still waits for the peer when the run clears the registration takes
// the clear for the peer's wake. The run goes on for it when the first caller
// gives up, before the clear or after it.
func TestUnregisterGoesOnForACallerWhoseHoldEndsWithTheClear(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "the first gives up before the clear", false: "the first gives up after the clear"}[before], func(t *testing.T) {
			t.Parallel()
			p, cmds := sleepingLITPeer(t)
			dev := p.pair.Device.Addr()
			p.site.Net().Filter(func(d fabrictest.Datagram) bool { return !sameUDP(d.To, dev) && !sameUDP(d.From, dev) })
			release := client.HoldICDCommits(p.icd())
			defer release()
			p.wakefulness(t).NoteActive()
			ctx, cancel := context.WithCancel(parityCtx(t))
			defer cancel()
			first := start(func() error { return p.icd().Unregister(ctx) })
			p.eventually(t, "the run let go", func() bool { return client.ICDUnregisterGoes(p.icd()) })
			p.eventually(t, "the peer asleep", func() bool { return !p.wakefulness(t).Awake() })
			second := start(func() error { return p.icd().Unregister(parityCtx(t)) })
			p.settle(t)
			if before {
				cancel()
				p.eventually(t, "the first given up", first.done.Load)
			}
			release()
			p.eventually(t, "the local clear", func() bool { return !p.icd().Registered() })
			p.settle(t)
			if second.done.Load() {
				t.Fatalf("the second caller ended with the clear: %v", second.error())
			}
			cancel()
			p.eventually(t, "the first given up", first.done.Load)
			if err := first.error(); !errors.Is(err, context.Canceled) {
				t.Errorf("the first caller: %v, want its context's error", err)
			}
			p.site.Net().Filter(nil)
			p.eventually(t, "the second caller's end", second.done.Load)
			if _, u := cmds.counts(); second.error() != nil || u != 1 {
				t.Fatalf("the second caller: %v with %d UnregisterClient, want one", second.error(), u)
			}
		})
	}
}

// TestNothingIsSentToARemovedNode: a request on a node that was removed is
// refused and does not reach the device, which still has its fabric.
func TestNothingIsSentToARemovedNode(t *testing.T) {
	t.Parallel()
	p := newICDPair(t, icdPairOptions{})
	if err := p.do(t, func(ctx context.Context) error { return p.reg.Forget(ctx, p.node) }); err != nil {
		t.Fatal(err)
	}
	if err := p.do(t, p.writeLabel); !errors.Is(err, client.ErrClosed) {
		t.Errorf("write: %v, want ErrClosed", err)
	}
	p.advance(t, 10*time.Second)
	if w := p.commands.attributeWrites(); w != 0 {
		t.Errorf("the device got %d writes, want none", w)
	}
}
