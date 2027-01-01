// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// timedKey is the stable key of the device under test.
const timedKey = "timed"

// timedStore is a store that can refuse the settings of the timed states.
type timedStore struct {
	*memstore.Store
	mu      sync.Mutex
	refuses bool
}

func (s *timedStore) refuse(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuses = on
}

func (s *timedStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	s.mu.Lock()
	refuses := s.refuses && strings.HasSuffix(key.Name(), ".timed")
	s.mu.Unlock()
	if refuses {
		return errors.New("the store takes no write")
	}
	return s.Store.SetSetting(ctx, key, value)
}

// timedHardware is the real device behind the endpoint: a lock or a plug. It
// outlives the node. ended hears when the limit's end reached it.
type timedHardware struct {
	clk   *clocktest.Fake
	ended chan time.Duration

	mu           sync.Mutex
	known, open  bool // open: unlocked, or on
	failure      error
	subs         map[int]func(context.Context)
	nextListener int
}

func (h *timedHardware) move(open bool) error {
	h.mu.Lock()
	err := h.failure
	if err == nil {
		h.known, h.open = true, open
	}
	h.mu.Unlock()
	if !open {
		h.ended <- h.clk.Monotonic()
	}
	return err
}

// state is the host's knowledge of the device changing, told.
func (h *timedHardware) state(known, open bool) {
	h.mu.Lock()
	h.known, h.open = known, open
	subs := make([]func(context.Context), 0, len(h.subs))
	for _, fn := range h.subs {
		subs = append(subs, fn)
	}
	h.mu.Unlock()
	for _, fn := range subs {
		fn(context.Background())
	}
}

func (h *timedHardware) OnMatterValueChanged(fn func(context.Context)) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[int]func(context.Context){}
	}
	id := h.nextListener
	h.nextListener++
	h.subs[id] = fn
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs, id)
	}
}

func (h *timedHardware) IsJammed(context.Context) bool { return false }
func (h *timedHardware) IsLocked(context.Context) (locked, observed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.open, h.known
}
func (h *timedHardware) LockDoor(context.Context) error            { return h.move(false) }
func (h *timedHardware) UnlockDoor(context.Context) error          { return h.move(true) }
func (h *timedHardware) UnboltDoor(context.Context) error          { return h.move(true) }
func (h *timedHardware) SetOnOff(_ context.Context, on bool) error { return h.move(on) }

// timedKind is one of the devices with a state a command limits.
type timedKind struct {
	build   func(t *testing.T, h *timedHardware) node.Endpoint
	cluster datatype.ClusterID
	cmd     datatype.CommandID
	// fields ask for 30 s.
	fields any
	// undo is the command that ends the state.
	undo datatype.CommandID
}

func timedOptions() device.Options {
	return device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(timedKey), Name: timedKey}
}

var timedKinds = map[string]timedKind{
	"UnlockWithTimeout": {
		build: func(t *testing.T, h *timedHardware) node.Endpoint {
			t.Helper()
			d, err := device.NewDoorLock(t.Context(), timedOptions(), lockdef.Declare{StateSource: h})
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
		cluster: lockdef.ClusterID, cmd: lockdef.CmdUnlockWithTimeout, fields: lockdef.UnlockWithTimeoutRequest{Timeout: 30}, undo: lockdef.CmdLockDoor,
	},
	"AutoRelockTime": {
		build: func(t *testing.T, h *timedHardware) node.Endpoint {
			t.Helper()
			relock := uint32(30)
			d, err := device.NewDoorLock(t.Context(), timedOptions(), lockdef.Declare{StateSource: h, Initial: lockdef.Patch{AutoRelockTime: &relock}})
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
		cluster: lockdef.ClusterID, cmd: lockdef.CmdUnlockDoor, fields: lockdef.UnlockDoorRequest{}, undo: lockdef.CmdLockDoor,
	},
	"OnWithTimedOff": {
		build: func(t *testing.T, h *timedHardware) node.Endpoint {
			t.Helper()
			d, err := device.NewOnOffPlugInUnit(t.Context(), timedOptions(), onoffdef.Declare{Sink: h})
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
		cluster: onoffdef.ClusterID, cmd: onoffdef.CmdOnWithTimedOff, fields: onoffdef.OnWithTimedOffRequest{OnTime: 300}, undo: onoffdef.CmdOff,
	},
}

// timedRig is a node serving the device on a fake clock, and its store.
type timedRig struct {
	t    *testing.T
	kind timedKind
	clk  *clocktest.Fake
	st   *timedStore
	eps  endpoint.Store
	hw   *timedHardware
	n    *node.Node
	dev  node.Endpoint
}

func newTimedRig(t *testing.T, kind timedKind) *timedRig {
	t.Helper()
	clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	r := &timedRig{
		t: t, kind: kind, clk: clk, st: &timedStore{Store: memstore.New()}, eps: epmem.New(),
		hw: &timedHardware{clk: clk, ended: make(chan time.Duration, 16)},
	}
	r.dev = kind.build(t, r.hw)
	r.start()
	return r
}

// start runs a new node over the store with the rig's device.
func (r *timedRig) start() {
	r.t.Helper()
	cfg := minimalConfig(nil)
	cfg.Clock = r.clk
	cfg.Store = node.StorePorts{Credentials: r.st, Endpoints: r.eps}
	r.n = newNode(r.t, cfg)
	if err := r.n.Aggregator().Add(r.t.Context(), r.dev); err != nil {
		r.t.Fatal(err)
	}
	if err := r.n.Start(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *timedRig) stop() {
	r.t.Helper()
	if err := r.n.Stop(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// restart is the process ending and coming back after downtime: a new device
// declaration on a new node, whose host knows the state of the device or not yet.
func (r *timedRig) restart(downtime time.Duration, known, open bool) {
	r.t.Helper()
	r.stop()
	r.clk.Advance(downtime)
	r.hw.mu.Lock()
	r.hw.known, r.hw.open = known, open
	r.hw.mu.Unlock()
	r.dev = r.kind.build(r.t, r.hw)
	r.start()
}

func (r *timedRig) server() contract.ClusterServer {
	r.t.Helper()
	ep, ok := endpointOf(r.t, r.n, timedKey)
	if !ok {
		r.t.Fatal("the device is not served")
	}
	srv, ok := nvServer(r.t, r.n, ep, r.kind.cluster).(contract.ClusterServer)
	if !ok {
		r.t.Fatal("no cluster server")
	}
	return srv
}

func (r *timedRig) invoke(cmd datatype.CommandID, fields any) {
	r.t.Helper()
	ctx := contract.WithSubject(r.t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
	if _, err := r.server().MatterInvoke(ctx, cmd, fields); err != nil {
		r.t.Fatal(err)
	}
}

// begin sends the command that limits the state to 30 s.
func (r *timedRig) begin() { r.t.Helper(); r.invoke(r.kind.cmd, r.kind.fields) }

// kept is the stored duration.
func (r *timedRig) kept() string {
	r.t.Helper()
	v, _, err := r.st.GetSetting(r.t.Context(), store.Setting(fmt.Sprintf("nonvolatile.%s.%04x.timed", timedKey, r.kind.cluster)))
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

// until waits for what a goroutine of the server does.
func (r *timedRig) until(what string, cond func() bool) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); r.clk.Yield() {
		if time.Now().After(end) {
			r.t.Fatalf("waited for %s", what)
		}
	}
}

// endsAfter moves the clock until the limit's end reached the device, which has
// to be d from now.
func (r *timedRig) endsAfter(d time.Duration) {
	r.t.Helper()
	from := r.clk.Monotonic()
	r.clk.Advance(d + time.Second)
	select {
	case at := <-r.hw.ended:
		if got := at - from; got < d || got > d+time.Second {
			r.t.Fatalf("the state ended after %v, want %v", got, d)
		}
	case <-time.After(10 * time.Second):
		r.t.Fatalf("the state did not end within %v", d)
	}
}

// staysFor moves the clock by d, in which nothing may reach the device.
func (r *timedRig) staysFor(d time.Duration) {
	r.t.Helper()
	r.clk.Advance(d)
	r.clk.Yield()
	select {
	case <-r.hw.ended:
		r.t.Fatalf("the state was ended within %v", d)
	default:
	}
}

// eachTimed runs fn for every kind of timed state.
func eachTimed(t *testing.T, fn func(t *testing.T, r *timedRig)) {
	t.Helper()
	for name, kind := range timedKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, newTimedRig(t, kind))
		})
	}
}

// TestTimedStateEnds is the control of the cases below.
func TestTimedStateEnds(t *testing.T) {
	t.Parallel()
	eachTimed(t, func(t *testing.T, r *timedRig) {
		t.Helper()
		r.begin()
		r.staysFor(10 * time.Second)
		r.endsAfter(20 * time.Second)
	})
}

// TestTimedStateEndsAfterAReplacement: the device put in the place of another
// one takes over the time left.
func TestTimedStateEndsAfterAReplacement(t *testing.T) {
	t.Parallel()
	eachTimed(t, func(t *testing.T, r *timedRig) {
		t.Helper()
		r.begin()
		for range 2 {
			r.staysFor(10 * time.Second)
			if err := r.n.Aggregator().Replace(t.Context(), endpoint.StringKey(timedKey), r.kind.build(t, r.hw)); err != nil {
				t.Fatal(err)
			}
		}
		if got := r.kept(); got != "30s" {
			t.Errorf("kept %q after the replacement, want the whole duration", got)
		}
		r.endsAfter(10 * time.Second)
	})
}

// TestTimedStateEndsAfterARestart: a state that still holds after the start ends
// the whole duration later, however long the node was down.
func TestTimedStateEndsAfterARestart(t *testing.T) {
	t.Parallel()
	eachTimed(t, func(t *testing.T, r *timedRig) {
		t.Helper()
		r.begin()
		for range 2 {
			r.staysFor(20 * time.Second)
			r.restart(time.Hour, true, true)
		}
		r.staysFor(25 * time.Second)
		r.endsAfter(5 * time.Second)
		r.staysFor(time.Hour)
		if got := r.kept(); got != "" {
			t.Errorf("kept %q after the end, want nothing", got)
		}
	})
}

// TestTimedLockWaitsForTheState: a lock whose state the host learns only after
// the start is locked the whole duration after that, and not before.
func TestTimedLockWaitsForTheState(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]bool{"still unlocked": true, "locked meanwhile": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTimedRig(t, timedKinds["UnlockWithTimeout"])
			r.begin()
			r.restart(time.Minute, false, false)
			r.staysFor(time.Hour)
			if got := r.kept(); got != "30s" {
				t.Fatalf("kept %q while the state is unknown, want the duration", got)
			}
			r.hw.state(true, open)
			if open {
				r.until("the relock to be armed", func() bool { return r.armed(30 * time.Second) })
				r.endsAfter(30 * time.Second)
				return
			}
			r.until("the duration to be dropped", func() bool { return r.kept() == "" })
			r.hw.state(true, true) // unlocked by hand
			r.staysFor(time.Hour)
		})
	}
}

// armed reports a timer due d from now.
func (r *timedRig) armed(d time.Duration) bool {
	return slices.Contains(r.clk.Armed(), d)
}

// TestTimedStateDropped: what ends the state, or takes the device away, leaves
// nothing a later start would end again.
func TestTimedStateDropped(t *testing.T) {
	t.Parallel()
	for name, drop := range map[string]func(t *testing.T, r *timedRig){
		"the command that ends it": func(_ *testing.T, r *timedRig) { r.invoke(r.kind.undo, nil); <-r.hw.ended },
		"the host": func(t *testing.T, r *timedRig) {
			t.Helper()
			r.hw.state(true, false)
			if srv, ok := r.server().(interface {
				Set(ctx context.Context, on bool)
			}); ok {
				srv.Set(t.Context(), false)
			}
		},
		"a removed endpoint": func(t *testing.T, r *timedRig) {
			t.Helper()
			if err := r.n.Aggregator().Remove(t.Context(), endpoint.StringKey(timedKey)); err != nil {
				t.Fatal(err)
			}
		},
		"a factory reset": func(t *testing.T, r *timedRig) {
			t.Helper()
			if err := r.n.FactoryReset(t.Context()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachTimed(t, func(t *testing.T, r *timedRig) {
				t.Helper()
				r.begin()
				if got := r.kept(); got != "30s" {
					t.Fatalf("kept %q, want the duration", got)
				}
				drop(t, r)
				r.until("the duration to be dropped", func() bool { return r.kept() == "" })
				// The same device on the next node: it remembers nothing either.
				r.stop()
				r.hw.mu.Lock()
				r.hw.known, r.hw.open = true, true
				r.hw.mu.Unlock()
				r.start()
				r.staysFor(time.Hour)
			})
		})
	}
}

// TestTimedStateOfARefusingStore: a store that takes no write fails no command,
// and the duration is stored once it takes writes again.
func TestTimedStateOfARefusingStore(t *testing.T) {
	t.Parallel()
	eachTimed(t, func(t *testing.T, r *timedRig) {
		t.Helper()
		r.st.refuse(true)
		r.begin()
		if got := r.kept(); got != "" {
			t.Fatalf("kept %q by a store that refuses", got)
		}
		r.st.refuse(false)
		r.restart(0, true, true)
		r.endsAfter(30 * time.Second)
	})
}
