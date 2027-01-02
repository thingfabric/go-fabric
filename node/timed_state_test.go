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
	refuses := s.refuses && (strings.HasSuffix(key.Name(), ".timed") || strings.HasSuffix(key.Name(), ".lockout"))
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

	mu          sync.Mutex
	known, open bool // open: unlocked, or on
	failure     error
	// inside runs in the next call that opens, before the device moves.
	inside       func(ctx context.Context)
	subs         map[int]func(context.Context)
	nextListener int
}

func (h *timedHardware) move(ctx context.Context, open bool) error {
	h.mu.Lock()
	if inside := h.inside; open && inside != nil {
		h.inside = nil
		h.mu.Unlock()
		inside(ctx)
		h.mu.Lock()
	}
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
func (h *timedHardware) LockDoor(ctx context.Context) error          { return h.move(ctx, false) }
func (h *timedHardware) UnlockDoor(ctx context.Context) error        { return h.move(ctx, true) }
func (h *timedHardware) UnboltDoor(ctx context.Context) error        { return h.move(ctx, true) }
func (h *timedHardware) SetOnOff(ctx context.Context, on bool) error { return h.move(ctx, on) }

// timedKind is one of the devices with a state a command limits.
type timedKind struct {
	build   func(t *testing.T, h *timedHardware) node.Endpoint
	cluster datatype.ClusterID
	cmd     datatype.CommandID
	// fields ask for 30 s.
	fields any
	// undo is the command that ends the state.
	undo datatype.CommandID
	// always: the device limits the state itself, whatever began it.
	always bool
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
		cluster: lockdef.ClusterID, cmd: lockdef.CmdUnlockDoor, fields: lockdef.UnlockDoorRequest{}, undo: lockdef.CmdLockDoor, always: true,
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
	// No wall-clock guard (clock.TestSleepRatchet): a state that does not end
	// leaves this receive blocked until go test's -timeout.
	if got := <-r.hw.ended - from; got < d || got > d+time.Second {
		r.t.Fatalf("the state ended after %v, want %v", got, d)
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
				// The same device on the next node: it remembers nothing either, and an
				// open lock with AutoRelockTime has a time of its own.
				r.stop()
				r.hw.mu.Lock()
				r.hw.known, r.hw.open = true, true
				r.hw.mu.Unlock()
				r.start()
				if r.kind.always {
					r.endsAfter(30 * time.Second)
				}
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

// beginHeld sends the command of [timedRig.begin] on a goroutine, which the device
// holds until release is called; done is closed when the command was answered.
func (r *timedRig) beginHeld() (release func(), done <-chan struct{}) {
	r.t.Helper()
	reached, held, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.hw.mu.Lock()
	r.hw.inside = func(context.Context) { close(reached); <-held }
	r.hw.mu.Unlock()
	srv := r.server()
	ctx := contract.WithSubject(context.WithoutCancel(r.t.Context()), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
	go func() {
		defer close(answered)
		if _, err := srv.MatterInvoke(ctx, r.kind.cmd, r.kind.fields); err != nil {
			r.t.Errorf("the held command: %v", err)
		}
	}()
	<-reached
	release = sync.OnceFunc(func() { close(held) })
	r.t.Cleanup(release)
	return release, answered
}

// TestTimedStateOfARunningCommand: the device carries out the command only after
// its server was replaced. The state ends all the same, by the server in place.
func TestTimedStateOfARunningCommand(t *testing.T) {
	t.Parallel()
	replace := func(ctx context.Context, r *timedRig) error {
		return r.n.Aggregator().Replace(ctx, endpoint.StringKey(timedKey), r.kind.build(r.t, r.hw))
	}
	// beside replaces while the device holds the command, and calls swapped once
	// the new server is the one served.
	beside := func(t *testing.T, r *timedRig, swapped func(release, cancel func())) {
		t.Helper()
		before := r.server()
		release, done := r.beginHeld()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		replaced := make(chan error, 1)
		go func() { replaced <- replace(ctx, r) }()
		r.until("the new server", func() bool { return r.server() != before })
		swapped(release, cancel)
		if err := <-replaced; err != nil {
			t.Logf("Replace: %v", err)
		}
		release()
		<-done
	}
	for name, run := range map[string]func(t *testing.T, r *timedRig){
		"while the replacement waits": func(t *testing.T, r *timedRig) {
			t.Helper()
			beside(t, r, func(release, _ func()) { release() })
		},
		"after the replacement gave up waiting": func(t *testing.T, r *timedRig) {
			t.Helper()
			beside(t, r, func(_, cancel func()) { cancel() })
		},
		"replaced by the host inside the command": func(t *testing.T, r *timedRig) {
			t.Helper()
			r.hw.inside = func(ctx context.Context) {
				if err := replace(ctx, r); err != nil {
					t.Error(err)
				}
			}
			r.begin()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachTimed(t, func(t *testing.T, r *timedRig) {
				t.Helper()
				run(t, r)
				if got := r.kept(); got != "30s" {
					t.Errorf("kept %q, want the duration", got)
				}
				r.staysFor(20 * time.Second)
				r.endsAfter(10 * time.Second)
			})
		})
	}
}

// TestStopKeepsTheTimedStateOfARunningCommand: the duration of a command the
// device carries out while the node stops is stored before Stop returns.
func TestStopKeepsTheTimedStateOfARunningCommand(t *testing.T) {
	t.Parallel()
	eachTimed(t, func(t *testing.T, r *timedRig) {
		t.Helper()
		release, done := r.beginHeld()
		stopped := make(chan struct{})
		go func() { defer close(stopped); r.stop() }()
		// The bridge is off the air before it closes the servers.
		r.until("the stop", func() bool {
			// The lock's host is let go of before the servers close; OnOff's has
			// nothing to let go of.
			r.hw.mu.Lock()
			defer r.hw.mu.Unlock()
			return len(r.hw.subs) == 0
		})
		release()
		<-stopped
		if got := r.kept(); got != "30s" {
			t.Errorf("kept %q when Stop returned, want the duration", got)
		}
		<-done
		r.dev = r.kind.build(t, r.hw)
		r.start()
		r.staysFor(25 * time.Second)
		r.endsAfter(5 * time.Second)
	})
}
