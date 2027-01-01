// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

// The host's observers (node.Config.Observers, issue #58), each proven to
// run after the facade's own handler for its event: what the facade's
// handler did is checked from inside the observer.

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
)

// commissionableRecord returns the discriminator and CM of the published
// commissionable record, ok false without one.
func commissionableRecord(adv *mdns.Noop) (discriminator, mode uint64, ok bool) {
	services := adv.Active()
	for i := range services {
		svc := &services[i]
		if svc.ServiceType != mdns.ServiceTypeCommissionable {
			continue
		}
		for _, txt := range svc.TXT {
			switch txt.Key {
			case "D":
				discriminator, _ = strconv.ParseUint(txt.Value, 10, 16)
			case "CM":
				mode, _ = strconv.ParseUint(txt.Value, 10, 8)
			}
		}
		return discriminator, mode, true
	}
	return 0, 0, false
}

// hasOperationalRecord reports whether an operational record is published.
func hasOperationalRecord(adv *mdns.Noop) bool {
	services := adv.Active()
	for i := range services {
		if services[i].ServiceType == mdns.ServiceTypeOperational {
			return true
		}
	}
	return false
}

// TestObserversOnCommissioning: a commissioning fires OnFabricAdded with
// the fabric AddNOC installed — after the facade announced its operational
// record — and then OnCommissioningComplete with the same fabric index.
func TestObserversOnCommissioning(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}

	var (
		mu     sync.Mutex
		events []string
		added  node.FabricInfo
		recAt  bool
		doneAt uint8
	)
	cfg.Observers.OnFabricAdded = func(_ context.Context, info node.FabricInfo) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, "added")
		added = info
		recAt = hasOperationalRecord(adv)
	}
	cfg.Observers.OnCommissioningComplete = func(_ context.Context, fabricIndex datatype.FabricIndex) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, "complete")
		doneAt = uint8(fabricIndex)
	}
	n := newNode(t, cfg)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	opts := commissionerOptions()
	opts.Advertiser = adv
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), opts)
	if _, err := c.Commission(context.Background()); err != nil {
		t.Fatalf("Commission: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0] != "added" || events[1] != "complete" {
		t.Fatalf("observer events %v, want [added complete]", events)
	}
	if added.FabricIndex != c.FabricIndex() || added.FabricID != testFabricID || added.NodeID != testNodeID {
		t.Errorf("OnFabricAdded %+v, want index %d fabric 0x%X node 0x%X", added, c.FabricIndex(), testFabricID, testNodeID)
	}
	if added.CompressedFabricID != c.CompressedFabricID() {
		t.Errorf("OnFabricAdded compressed id %X, want %X", added.CompressedFabricID, c.CompressedFabricID())
	}
	if len(added.RootPublicKey) != 65 || added.RootPublicKey[0] != 0x04 {
		t.Errorf("OnFabricAdded root public key %X, want an uncompressed P-256 point", added.RootPublicKey)
	}
	if !recAt {
		t.Error("OnFabricAdded ran before the facade announced the operational record")
	}
	if datatype.FabricIndex(doneAt) != c.FabricIndex() {
		t.Errorf("OnCommissioningComplete fabric index %d, want %d", doneAt, c.FabricIndex())
	}
}

// TestObserverOnFabricRemoved: RemoveFabric fires OnFabricRemoved with the
// removed fabric's identity after the facade's cleanup — when the observer
// runs, the fabric and its ACL are gone from the store, the operational
// record is withdrawn and the node's own window is open again.
func TestObserverOnFabricRemoved(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}

	var ref atomic.Pointer[node.Node]
	type seen struct {
		info    node.FabricInfo
		fabrics int
		acl     int
		record  bool
	}
	removed := make(chan seen, 1)
	cfg.Observers.OnFabricRemoved = func(_ context.Context, info node.FabricInfo) {
		n := ref.Load()
		ctx := context.Background()
		fabrics, _ := n.FabricInfos(ctx)
		acl, _ := n.Store().ListACL(ctx, info.FabricIndex)
		removed <- seen{info: info, fabrics: len(fabrics), acl: len(acl), record: hasOperationalRecord(adv)}
	}
	n := newNode(t, cfg)
	ref.Store(n)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	opts := commissionerOptions()
	opts.Advertiser = adv
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), opts)
	s, err := c.Commission(context.Background())
	if err != nil {
		t.Fatalf("Commission: %v", err)
	}
	if acl, err := n.Store().ListACL(context.Background(), c.FabricIndex()); err != nil || len(acl) == 0 {
		t.Fatalf("ACL before RemoveFabric = %+v, %v; want the commissioner's entry", acl, err)
	}
	if status, err := c.RemoveFabric(context.Background(), s); err != nil || status != 0 {
		t.Fatalf("RemoveFabric = %d, %v", status, err)
	}
	var got seen
	select {
	case got = <-removed:
	case <-time.After(5 * time.Second):
		t.Fatal("OnFabricRemoved did not run")
	}
	if got.info.FabricIndex != c.FabricIndex() || got.info.FabricID != testFabricID || got.info.NodeID != testNodeID || got.info.CompressedFabricID != c.CompressedFabricID() || len(got.info.RootPublicKey) != 65 {
		t.Errorf("OnFabricRemoved %+v, want the removed fabric's identity", got.info)
	}
	if got.fabrics != 0 || got.acl != 0 {
		t.Errorf("when OnFabricRemoved ran: %d fabrics, %d ACL entries; want the facade's cleanup done", got.fabrics, got.acl)
	}
	if got.record {
		t.Error("when OnFabricRemoved ran the operational record was still published")
	}
	// The own window reopens once the node is idle — after the observer,
	// once the removing session has closed (reopenWhenIdle).
	waitRecord(t, adv, "own window after the last fabric", func(_, mode uint64, ok bool) bool { return ok && mode == 1 })
}

// TestObserverOnWindowTransition: the node's own window opening at Start
// and its revocation each fire OnWindowTransition once, after the facade
// published (then withdrew) the commissionable record. A panicking
// observer does not stop the facade.
func TestObserverOnWindowTransition(t *testing.T) {
	t.Parallel()
	adv := mdns.NewNoop()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}

	type seen struct {
		snap   node.WindowSnapshot
		record bool
	}
	var calls atomic.Int32
	transitions := make(chan seen, 4)
	cfg.Observers.OnWindowTransition = func(_ context.Context, snap node.WindowSnapshot) {
		_, _, record := commissionableRecord(adv)
		transitions <- seen{snap: snap, record: record}
		if calls.Add(1) == 1 {
			panic("observer panic")
		}
	}
	n := newNode(t, cfg)
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := n.Bridge().CommissioningWindow().RevokeWindow(context.Background()); err != nil {
		t.Fatalf("RevokeWindow: %v", err)
	}

	next := func() seen {
		t.Helper()
		select {
		case s := <-transitions:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("OnWindowTransition did not run")
			return seen{}
		}
	}
	opened := next()
	if !opened.snap.Open || !opened.snap.Own || opened.snap.CommissioningMode != 1 || opened.snap.Discriminator != 3840 {
		t.Errorf("open transition %+v, want the own window, CM=1, discriminator 3840", opened.snap)
	}
	if opened.snap.Administrator.Status != admdef.CommissioningWindowStatusWindowNotOpen {
		t.Errorf("open transition administrator status %d, want WindowNotOpen for the own window", opened.snap.Administrator.Status)
	}
	if !opened.record {
		t.Error("OnWindowTransition (open) ran before the facade published the commissionable record")
	}
	closed := next()
	if closed.snap.Open || closed.snap.CommissioningMode != 0 || closed.snap.Discriminator != 0 {
		t.Errorf("close transition %+v, want closed, no record", closed.snap)
	}
	if closed.record {
		t.Error("OnWindowTransition (close) ran before the facade withdrew the commissionable record")
	}
	select {
	case s := <-transitions:
		t.Errorf("a third transition %+v", s.snap)
	case <-time.After(100 * time.Millisecond):
	}
}

// ObserveAsync queues every hook on the node's callback goroutine, in
// event order (ADR 0025 principle 8): a hook that blocks holds up neither
// the window transition nor the next event's dispatch.
func TestObserveAsyncQueuesInOrder(t *testing.T) {
	t.Parallel()
	n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db"))))
	ctx := context.Background()
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	seen := make(chan bool, 4)
	unsubscribe := n.ObserveAsync(node.Observers{OnWindowTransition: func(_ context.Context, s node.WindowSnapshot) {
		<-release
		seen <- s.Open
	}})
	defer unsubscribe()
	// Both transitions return while the first hook still blocks.
	if err := n.CloseWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.OpenOwnWindow(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	close(release)
	for i, want := range []bool{false, true} {
		select {
		case got := <-seen:
			if got != want {
				t.Fatalf("transition %d open=%v, want %v", i, got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("transition %d not delivered", i)
		}
	}
}

// TestObserversContext: every observer gets a context first. The hooks of a
// controller's request (AddNOC, CommissioningComplete) get the request's
// context without its cancellation, the hooks no request caused (a session
// the table opened, a window transition) the node's run values — both carry
// the HandlerContext hook's values — and a hook queued by ObserveAsync gets
// the event's context entered, the host's values kept.
func TestObserversContext(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.HandlerContext = stamped
	var (
		mu  sync.Mutex
		got = map[string]context.Context{}
	)
	record := func(event string, ctx context.Context) {
		mu.Lock()
		defer mu.Unlock()
		if _, seen := got[event]; !seen {
			got[event] = ctx
		}
	}
	// The session opens after the Success that lets the commissioner go on.
	var openedOnce sync.Once
	opened := make(chan struct{})
	cfg.Observers = node.Observers{
		OnFabricAdded:           func(ctx context.Context, _ node.FabricInfo) { record("fabric_added", ctx) },
		OnCommissioningComplete: func(ctx context.Context, _ datatype.FabricIndex) { record("commissioning_complete", ctx) },
		OnSessionOpened: func(ctx context.Context, _ node.SessionInfo) {
			record("session_opened", ctx)
			openedOnce.Do(func() { close(opened) })
		},
		OnWindowTransition: func(ctx context.Context, _ node.WindowSnapshot) { record("window_transition", ctx) },
	}
	n := newNode(t, cfg)
	queued := make(chan context.Context, 1)
	var endedEarly atomic.Bool
	n.ObserveAsync(node.Observers{OnFabricAdded: func(ctx context.Context, _ node.FabricInfo) {
		select {
		case queued <- ctx:
			endedEarly.Store(ctx.Err() != nil)
		default:
		}
	}})
	if err := n.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(t.Context()); err != nil {
		t.Fatalf("Commission: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	select {
	case <-opened:
	case <-waitCtx.Done():
		t.Error("no session opened")
	}
	// Stop returns once every queued call ran.
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, event := range []string{"fabric_added", "commissioning_complete", "session_opened", "window_transition"} {
		ctx, ok := got[event]
		switch {
		case !ok:
			t.Errorf("%s: no call", event)
		case surfaceOf(ctx) != "matter":
			t.Errorf("%s: surface %q, want the hook's %q", event, surfaceOf(ctx), "matter")
		case ctx.Done() != nil:
			t.Errorf("%s: the context can be cancelled", event)
		}
	}
	select {
	case ctx := <-queued:
		// A queued call's context ends with a stop that gives up on it, not
		// before.
		if surfaceOf(ctx) != "matter" || endedEarly.Load() {
			t.Errorf("queued fabric_added: surface %q, ended %t; want %q, not ended", surfaceOf(ctx), endedEarly.Load(), "matter")
		}
	default:
		t.Error("queued fabric_added: no call")
	}
}
