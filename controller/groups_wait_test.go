// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/fabrictest"
)

// heldSends is a group transport whose first datagram stays in SendMulticast
// until release is closed; sending is closed when it is there.
type heldSends struct {
	groupSends
	sending, release chan struct{}
}

func newHeldSends() *heldSends {
	return &heldSends{sending: make(chan struct{}), release: make(chan struct{})}
}

func (s *heldSends) SendMulticast(group net.IP, port int, payload []byte) error {
	select {
	case <-s.release:
	default:
		close(s.sending)
		<-s.release
	}
	return s.groupSends.SendMulticast(group, port, payload)
}

// within is the result of what is done, or an error when it takes a minute.
func within(t *testing.T, done <-chan error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
	defer cancel()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("it does not return")
		return nil
	}
}

// going runs do in a goroutine of its own.
func going(do func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- do() }()
	return done
}

// TestGroupsWaitEndsWithItsContext: a request and List that wait for a Set, and
// a Set that waits for a request, end with their own context.
func TestGroupsWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	const group = 0x0101
	sends := newHeldSends()
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.GroupTransport = sends })
	ctx, g := t.Context(), c.Groups()
	invoke := func(ctx context.Context) error {
		return g.Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{})
	}
	short := func() context.Context {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}

	during := false
	controller.OnGroupPolicyChanged(c, func() {
		if during {
			return
		}
		during = true
		ctx := short()
		if err := within(t, going(func() error { return invoke(ctx) })); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Invoke during Set = %v, want its context's end", err)
		}
		if err := within(t, going(func() error { _, err := g.List(ctx); return err })); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("List during Set = %v, want its context's end", err)
		}
	})
	set := controller.Group{ID: group, KeySet: groupKeySet(5, 1), AddressPolicy: controller.GroupAddressIANA}
	if err := g.Set(ctx, set); err != nil || !during {
		t.Fatalf("Set: %v; waited for: %t", err, during)
	}

	first := going(func() error { return invoke(ctx) })
	<-sends.sending
	other := set
	other.KeySet = groupKeySet(6, 2)
	if err := within(t, going(func() error { return g.Set(short(), other) })); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Set during a request = %v, want its context's end", err)
	}
	// The Set that was given up holds nothing off and wrote nothing.
	listed := make(chan []controller.Group, 1)
	if err := within(t, going(func() error { l, err := g.List(ctx); listed <- l; return err })); err != nil {
		t.Fatal(err)
	}
	if l := <-listed; len(l) != 1 || l[0].KeySet.GroupKeySetID != 5 {
		t.Errorf("after the Set given up: %+v, want the group on key set 5", l)
	}
	close(sends.release)
	if err := within(t, first); err != nil {
		t.Error(err)
	}
}

// TestGroupsSetDoesNotHoldClose: Close returns while a Set waits for a request
// that does not leave; the Set answers ErrClosed once its turn comes.
func TestGroupsSetDoesNotHoldClose(t *testing.T) {
	t.Parallel()
	const group = 0x0101
	sends := newHeldSends()
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.GroupTransport = sends })
	ctx, g := t.Context(), c.Groups()
	if err := g.Set(ctx, controller.Group{ID: group, KeySet: groupKeySet(5, 1)}); err != nil {
		t.Fatal(err)
	}
	request := going(func() error { return g.Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{}) })
	<-sends.sending
	set := going(func() error { return g.Set(ctx, controller.Group{ID: group, KeySet: groupKeySet(6, 2)}) })
	for !controller.GroupsHoldRequests(c) {
		site.Fake().Yield()
	}
	if err := within(t, going(func() error { return site.Run(ctx, c.Close) })); err != nil {
		t.Errorf("Close: %v", err)
	}
	close(sends.release)
	if err := within(t, set); !errors.Is(err, controller.ErrClosed) {
		t.Errorf("Set = %v, want ErrClosed", err)
	}
	_ = within(t, request)
}

// TestGroupsChangeIsBounded: a Set whose database does not answer is given up,
// whatever its context allows, and what waited for it goes on.
func TestGroupsChangeIsBounded(t *testing.T) {
	t.Parallel()
	var db *sql.DB
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { db = cfg.DB })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx) // the one connection
	if err != nil {
		t.Fatal(err)
	}
	g := c.Groups()
	group := controller.Group{ID: 0x0101, KeySet: groupKeySet(5, 1)}
	// Outside of ctx: only the bound of the change ends it.
	if err := site.Fake().Resolve(ctx, func() error { return g.Set(context.WithoutCancel(ctx), group) }); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Errorf("Set = %v (%v), want the end of its time", err, ctx.Err())
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := g.Set(ctx, group); err != nil {
		t.Errorf("Set once the database answers: %v", err)
	}
}

// TestGroupsFailedSetIsInForceAsStored: a Set that fails after the new keys of
// the group's key set were stored leaves the requests with those keys, as after
// a restart.
func TestGroupsFailedSetIsInForceAsStored(t *testing.T) {
	t.Parallel()
	const group = 0x0101
	var db *sql.DB
	sends := &groupSends{}
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { db, cfg.GroupTransport = cfg.DB, sends })
	ctx, g := t.Context(), c.Groups()
	session := func() [2]byte {
		t.Helper()
		if err := g.Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{}); err != nil {
			t.Fatal(err)
		}
		_, session := sends.last(t)
		return session
	}
	if err := g.Set(ctx, controller.Group{ID: group, KeySet: groupKeySet(5, 1)}); err != nil {
		t.Fatal(err)
	}
	before := session()
	lift := refuseMapping(t, db)
	changed := controller.Group{ID: group, KeySet: groupKeySet(5, 2)}
	if err := g.Set(ctx, changed); err == nil {
		t.Fatal("Set succeeded without the mapping")
	}
	lift()
	after := session()
	if err := g.Set(ctx, changed); err != nil {
		t.Fatal(err)
	}
	if want := session(); after != want || after == before {
		t.Errorf("after the failed Set the session is %x, want the stored key's %x (the former is %x)", after, want, before)
	}
}
