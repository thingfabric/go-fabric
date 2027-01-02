// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

const absentCluster = datatype.ClusterID(0xFFF1_FC09)

// absentServer is a cluster server whose command and write do not return before
// release is closed or, when it heeds it, the context ends.
type absentServer struct {
	release chan struct{}
	heeds   bool
}

func (*absentServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: absentCluster, Attributes: []datatype.AttributeID{0}, AcceptedCommands: []datatype.CommandID{0}}
}

func (*absentServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return uint16(0), true
}

func (s *absentServer) wait(ctx context.Context) error {
	ended := ctx.Done()
	if !s.heeds {
		ended = nil
	}
	select {
	case <-s.release:
		return nil
	case <-ended:
		return ctx.Err()
	}
}

func (s *absentServer) MatterWrite(ctx context.Context, _ datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return nil, s.wait(ctx)
}

func (s *absentServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, s.wait(ctx)
}

// absentRig serves srv at endpoint 1 and logs into log.
func absentRig(srv *absentServer, log *bytes.Buffer) *TopologyDispatcher {
	d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{
		{Version: versiontest.Profile(), ID: 0},
		{
			Version: versiontest.Profile(), ID: 1, DeviceType: 0x0202, FriendlyName: "C", SourceKey: StringKey("c"),
			Source: deviceTypeSource{dt: 0x0202, servers: []contract.ClusterServer{srv}}, log: slog.New(slog.NewTextHandler(log, nil)),
		},
	}})
	d.SetACLLister(UnenforcedACL{})
	return d
}

// absentCalls are a peer's ways to the server: a command and a write.
var absentCalls = map[string]func(ctx context.Context, d *TopologyDispatcher, subject contract.Subject) contract.Status{
	"command": func(ctx context.Context, d *TopologyDispatcher, subject contract.Subject) contract.Status {
		return d.Invoke(contract.WithSubject(ctx, subject), subject, im.ConcreteCommandPath{Endpoint: 1, Cluster: absentCluster}, nil).Status
	},
	"attribute": func(ctx context.Context, d *TopologyDispatcher, subject contract.Subject) contract.Status {
		res := d.Write(contract.WithSubject(ctx, subject), subject, im.ConcreteAttributePath{Endpoint: 1, Cluster: absentCluster, HasEndpoint: true, HasCluster: true, HasAttribute: true}, im.AttributeValue{Value: uint64(1)})
		if len(res) != 1 {
			return contract.StatusFailure
		}
		return res[0].Status
	},
}

// TestACallThatDoesNotReturn: the turn of a peer's call is taken after [callTurn],
// with a warning that names what was called; a further call is answered BUSY once
// [maxOverdueCalls] of them are out, and runs again when they have returned. The
// node's own call has no bound.
func TestACallThatDoesNotReturn(t *testing.T) {
	t.Parallel()
	for what, call := range absentCalls {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				srv := &absentServer{release: make(chan struct{})}
				var log bytes.Buffer
				d := absentRig(srv, &log)
				start := time.Now()
				var (
					mu    sync.Mutex
					taken []time.Duration
					got   []contract.Status
					calls sync.WaitGroup
				)
				for range maxOverdueCalls {
					calls.Go(func() {
						ctx := sessionturn.With(t.Context(), func() {
							mu.Lock()
							defer mu.Unlock()
							taken = append(taken, time.Since(start))
						})
						status := call(ctx, d, settlePeer)
						mu.Lock()
						defer mu.Unlock()
						got = append(got, status)
					})
				}
				time.Sleep(callTurn)
				synctest.Wait()
				if want := slices.Repeat([]time.Duration{callTurn}, maxOverdueCalls); !slices.Equal(taken, want) {
					t.Errorf("the turns were taken after %v, want %v", taken, want)
				}
				if got := log.String(); strings.Count(got, "matter.endpoint.call.overdue") != maxOverdueCalls ||
					!strings.Contains(got, "endpoint=1 cluster=4294048777 "+what+"=0") {
					t.Errorf("log = %s", got)
				}
				if got := call(t.Context(), d, settlePeer); got != contract.StatusBusy {
					t.Errorf("one more call = %v, want BUSY", got)
				}
				if time.Since(start) != callTurn {
					t.Errorf("one more call waited")
				}

				close(srv.release)
				calls.Wait()
				if want := slices.Repeat([]contract.Status{contract.StatusSuccess}, maxOverdueCalls); !slices.Equal(got, want) {
					t.Errorf("the calls that returned late = %v, want %v", got, want)
				}
				if got := call(t.Context(), d, settlePeer); got != contract.StatusSuccess {
					t.Errorf("a call after they returned = %v, want SUCCESS", got)
				}
			})
		})
	}
}

// TestACallsContextEnds: the context of a peer's call ends after [callLimit], and with it
// a handler that heeds it; the one of the node's own call does not.
func TestACallsContextEnds(t *testing.T) {
	t.Parallel()
	for what, call := range absentCalls {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				srv := &absentServer{release: make(chan struct{}), heeds: true}
				d := absentRig(srv, &bytes.Buffer{})
				start := time.Now()
				if got := call(t.Context(), d, settlePeer); got != contract.StatusFailure || time.Since(start) != callLimit {
					t.Errorf("a peer's call = %v after %v, want FAILURE after %v", got, time.Since(start), callLimit)
				}
				ctx, cancel := context.WithTimeoutCause(t.Context(), 2*callLimit, errors.New("the test's end"))
				defer cancel()
				start = time.Now()
				call(ctx, d, contract.InternalSubject())
				if time.Since(start) != 2*callLimit {
					t.Errorf("the node's own call ended after %v, want its own context's %v", time.Since(start), 2*callLimit)
				}
			})
		})
	}
}

type heldKey struct{}

// TestAReturnedCallHoldsNothing: a peer's calls that returned leave one deadline
// behind, however many they were and although their handler waited on the context,
// and what their messages carried is let go.
func TestAReturnedCallHoldsNothing(t *testing.T) {
	t.Parallel()
	const calls = 1000
	for what, call := range absentCalls {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			srv := &absentServer{release: make(chan struct{}), heeds: true}
			close(srv.release)
			d := absentRig(srv, &bytes.Buffer{})
			clk := clocktest.New(time.Unix(0, 0))
			d.topology.FindByID(1).endpointState().clock = clk
			var released atomic.Int64
			for range calls {
				carried := new([64]byte)
				runtime.AddCleanup(carried, func(struct{}) { released.Add(1) }, struct{}{})
				ctx := sessionturn.OnOverdue(context.WithValue(t.Context(), heldKey{}, carried), func() { _ = carried[0] })
				if got := call(ctx, d, settlePeer); got != contract.StatusSuccess {
					t.Fatalf("a call = %v", got)
				}
			}
			if n := clk.Pending(); n > 1 {
				t.Errorf("%d timers after %d calls that returned, want at most 1", n, calls)
			}
			for range 100 {
				runtime.GC()
				if released.Load() >= calls-1 {
					break
				}
			}
			if n := released.Load(); n < calls-1 {
				t.Errorf("%d of %d messages let go, want all but the one the deadline was made for", n, calls)
			}
			clk.Advance(callLimit)
			if n := clk.Pending(); n != 0 {
				t.Errorf("%d timers after the limit, want none", n)
			}
		})
	}
}

// TestACallsContextLastsOn: what a handler left running under the call's context when
// it returned goes on: it has the message's values, and ends at the limit, or
// with what the call was made under. Calls with different ends
// do not share one.
func TestACallsContextLastsOn(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(0, 0))
	var c callDeadlines
	life, stop := context.WithCancel(t.Context())
	defer stop()
	message := func(life context.Context, n int) context.Context { return context.WithValue(life, heldKey{}, n) }
	first := c.context(message(life, 1), clk)
	clk.Advance(callTurn - time.Second)
	second := c.context(message(life, 2), clk)
	other := c.context(message(t.Context(), 3), clk)
	derived, cancel := context.WithCancel(second)
	defer cancel()
	for n, ctx := range map[int]context.Context{1: first, 2: second, 3: other} {
		if got := ctx.Value(heldKey{}); got != n || ctx.Err() != nil {
			t.Errorf("call %d has the value %v, err %v", n, got, ctx.Err())
		}
	}
	if clk.Pending() != 2 {
		t.Errorf("%d deadlines, want one for each end", clk.Pending())
	}
	stop()
	for name, ctx := range map[string]context.Context{"first": first, "second": second, "derived": derived} {
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Errorf("%s: err %v, want the end of the life it was made under", name, ctx.Err())
		}
	}
	if other.Err() != nil {
		t.Error("a call made under another context ended")
	}
	clk.Advance(callTurn)
	later := c.context(message(t.Context(), 4), clk)
	late, cancelLate := context.WithCancel(other)
	defer cancelLate()
	clk.Advance(callLimit - callTurn)
	for name, ctx := range map[string]context.Context{"other": other, "derived from it": late} {
		<-ctx.Done()
		if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			t.Errorf("%s: cause %v, want its deadline", name, context.Cause(ctx))
		}
	}
	if later.Err() != nil {
		t.Error("a call that began later ended")
	}
}
