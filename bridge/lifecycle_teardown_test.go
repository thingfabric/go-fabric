// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/internal/paritytest"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/udp"
)

// closeCountingAdvertiser is a Noop advertiser that counts its Close calls.
type closeCountingAdvertiser struct {
	*mdns.Noop
	closed atomic.Int32
}

func (a *closeCountingAdvertiser) Close() error {
	a.closed.Add(1)
	return a.Noop.Close()
}

// quiesceCounter is a root cluster server that counts its closes and
// starts; closeErr is what its MatterClose returns.
type quiesceCounter struct {
	quiesced, started atomic.Int32
	closeErr          error
}

func (*quiesceCounter) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (*quiesceCounter) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*quiesceCounter) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (q *quiesceCounter) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0xFFF1FC10)
	return d
}

func (q *quiesceCounter) MatterClose(context.Context) error {
	q.quiesced.Add(1)
	return q.closeErr
}

func (q *quiesceCounter) MatterStart(context.Context) error {
	q.started.Add(1)
	return nil
}

// doneWatchingContext closes asked the first time its Done channel is
// asked for: a wait on the context has begun.
type doneWatchingContext struct {
	context.Context
	once  sync.Once
	asked chan struct{}
}

func (c *doneWatchingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.asked) })
	return c.Context.Done()
}

// withBridgedEndpoint is the empty fleet plus one bridged endpoint, 2.
func withBridgedEndpoint(ctx context.Context) (*endpoint.Topology, error) {
	topo, err := wbEmptySnapshotter(ctx)
	if err != nil {
		return nil, err
	}
	topo.Endpoints = append(topo.Endpoints, &endpoint.Endpoint{ID: 2})
	return topo, nil
}

// TestReassembleInstallsTheNewestSnapshot: two Reassembles overlap, the
// first holding its snapshot while the second is called. The topology live
// afterwards is the one the Snapshotter returned last — before, the second
// swapped in first and the first, older snapshot replaced it and stayed
// live (review II, R2-P6-conc-0603).
func TestReassembleInstallsTheNewestSnapshot(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var calls atomic.Int32
		firstSnapped, releaseFirst := make(chan struct{}), make(chan struct{})
		var last atomic.Pointer[endpoint.Topology]
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			topo, err := wbEmptySnapshotter(ctx)
			last.Store(topo)
			if calls.Add(1) == 2 { // the first Reassemble; 1 is Start's
				close(firstSnapped)
				<-releaseFirst
			}
			return topo, err
		}
		b, err := New(snap, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		serveInMemory(t, b)
		skipRequiredPortCheck(b)
		if err := b.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })

		firstDone, secondDone := make(chan error, 1), make(chan error, 1)
		go func() { firstDone <- b.Reassemble(context.Background()) }()
		<-firstSnapped
		second := &doneWatchingContext{Context: context.Background(), asked: make(chan struct{})}
		go func() { secondDone <- b.Reassemble(second) }()
		// Serialised, the second waits for the first's assembly — it asks for
		// its context's Done channel to wait on; unserialised, it runs to its
		// end beside the first.
		select {
		case <-second.asked:
		case err := <-secondDone:
			secondDone <- err
		}
		close(releaseFirst)
		for _, done := range []chan error{firstDone, secondDone} {
			if err := <-done; err != nil {
				t.Fatalf("Reassemble: %v", err)
			}
		}
		if got, want := b.Topology(), last.Load(); got != want {
			t.Error("the live topology is not the snapshot taken last: an older snapshot replaced a newer one")
		}
		if got := calls.Load(); got != 3 {
			t.Errorf("snapshots taken = %d, want 3", got)
		}
	})
}

// TestReassembleWaitsForTheAssemblyUntilItsContextEnds: a Reassemble that
// finds another in progress waits for it no longer than its context.
func TestReassembleWaitsForTheAssemblyUntilItsContextEnds(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var calls atomic.Int32
		firstSnapped, releaseFirst := make(chan struct{}), make(chan struct{})
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			if calls.Add(1) == 2 {
				close(firstSnapped)
				<-releaseFirst
			}
			return wbEmptySnapshotter(ctx)
		}
		b, err := New(snap, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		serveInMemory(t, b)
		skipRequiredPortCheck(b)
		if err := b.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })
		firstDone := make(chan error, 1)
		go func() { firstDone <- b.Reassemble(context.Background()) }()
		<-firstSnapped
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := b.Reassemble(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Reassemble beside one in progress, context done: %v, want context.Canceled", err)
		}
		close(releaseFirst)
		if err := <-firstDone; err != nil {
			t.Fatalf("first Reassemble: %v", err)
		}
		if got := calls.Load(); got != 2 {
			t.Errorf("snapshots taken = %d, want 2 (the refused Reassemble takes none)", got)
		}
	})
}

// TestAttachedDescriptorGetsTheLivePartsList: the root's and the
// Aggregator's Descriptor serve the bridge's live PartsList whether the
// host attaches them before Start or after it — before, a Descriptor
// attached after Start kept its static, empty list (review II,
// R2-P6-api-0604) — and a provider the host attached stays.
func TestAttachedDescriptorGetsTheLivePartsList(t *testing.T) {
	t.Parallel()
	descriptor := func(t *testing.T, deviceType datatype.DeviceTypeID) *mattercore.Descriptor {
		t.Helper()
		d, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: deviceType, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D}})
		if err != nil {
			t.Fatalf("NewDescriptor: %v", err)
		}
		return d
	}
	type endpointCase struct {
		name       string
		deviceType datatype.DeviceTypeID
		attach     func(*Bridge, []contract.ClusterServer)
		provide    func(*Bridge, func() []datatype.EndpointNumber) bool
		want       []datatype.EndpointNumber
	}
	endpoints := []endpointCase{
		{"root", 0x0016, func(b *Bridge, s []contract.ClusterServer) { _ = b.AttachRootClusters(s) }, (*Bridge).AttachRootPartsListProvider, []datatype.EndpointNumber{1, 2}},
		{"Aggregator", 0x000E, (*Bridge).AttachAggregatorClusters, (*Bridge).AttachAggregatorPartsListProvider, []datatype.EndpointNumber{2}},
	}
	for _, ep := range endpoints {
		for _, afterStart := range []bool{false, true} {
			for _, hostProvider := range []bool{false, true} {
				name := ep.name + "/attached before Start"
				if afterStart {
					name = ep.name + "/attached after Start"
				}
				if hostProvider {
					name += "/with the host's provider"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					inBubble(t, func(t *testing.T) {
						b, err := New(withBridgedEndpoint, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
						if err != nil {
							t.Fatalf("New: %v", err)
						}
						serveInMemory(t, b)
						d := descriptor(t, ep.deviceType)
						attach := func() {
							ep.attach(b, []contract.ClusterServer{d})
							if hostProvider && !ep.provide(b, func() []datatype.EndpointNumber { return []datatype.EndpointNumber{42} }) {
								t.Fatal("the host's provider was not installed")
							}
						}
						if !afterStart {
							attach()
						}
						skipRequiredPortCheck(b)
						if err := b.Start(context.Background()); err != nil {
							t.Fatalf("Start: %v", err)
						}
						t.Cleanup(func() { _ = b.Stop(context.Background()) })
						if afterStart {
							attach()
						}
						want := ep.want
						if hostProvider {
							want = []datatype.EndpointNumber{42}
						}
						v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
						got, _ := v.([]datatype.EndpointNumber)
						if !ok || !slices.Equal(got, want) {
							t.Errorf("PartsList = %v (ok %v), want %v", v, ok, want)
						}
					})
				})
			}
		}
	}
}

// TestStopOfAnUnstartedBridgeClosesWhatItHolds: Stop on a bridge never
// started, or whose Start failed, withdraws the records the host published
// on its advertiser, closes the advertiser once, and closes the
// commissioning window, which opens no more — before, it returned before
// any of that and the dead bridge kept a commissionable record on the link
// and an open window (review II, R2-P6-fsm-0605).
func TestStopOfAnUnstartedBridgeClosesWhatItHolds(t *testing.T) {
	t.Parallel()
	for _, failedStart := range []bool{false, true} {
		name := "never started"
		if failedStart {
			name = "Start failed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				adv := &closeCountingAdvertiser{Noop: mdns.NewNoop()}
				cfg := Config{Listen: "127.0.0.1:0"}
				if failedStart {
					cfg.OpenListener = refusedListener
				}
				b, err := New(wbEmptySnapshotter, adv, cfg, nil)
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				w := NewCommissioningWindow(CommissioningWindowConfig{})
				b.AttachCommissioningWindow(w)
				ctx := context.Background()
				if err := b.AnnounceCommissioning(ctx, CommissioningAdvertisement{Discriminator: 3840, VendorID: 0xFFF1, ProductID: 0x8000, CommissioningMode: 1}); err != nil {
					t.Fatalf("AnnounceCommissioning: %v", err)
				}
				if err := w.OpenOwnWindow(ctx, time.Hour); err != nil {
					t.Fatalf("OpenOwnWindow: %v", err)
				}
				if failedStart {
					skipRequiredPortCheck(b)
					if err := b.Start(ctx); err == nil {
						t.Fatal("Start on a refused listener succeeded")
					}
				}
				for range 2 {
					if err := b.Stop(ctx); err != nil {
						t.Fatalf("Stop: %v", err)
					}
				}
				if got := adv.closed.Load(); got != 1 {
					t.Errorf("advertiser Close calls after two Stops = %d, want 1", got)
				}
				if active := adv.Active(); len(active) != 0 {
					t.Errorf("records still published after Stop: %d", len(active))
				}
				if w.IsOpen() {
					t.Error("the commissioning window is open after Stop")
				}
				if err := w.OpenOwnWindow(ctx, time.Hour); !errors.Is(err, ErrStopped) {
					t.Errorf("OpenOwnWindow after Stop: %v, want ErrStopped", err)
				}
			})
		})
	}
}

// TestFailedStartTakesItsAssemblyBack: a Start that fails after its initial
// assembly leaves no topology or dispatcher installed, quiesces the servers
// it assembled, and leaves the device-type validator with no record of the
// topology it never served, in the mode the host set — before, Topology()
// and Dispatcher() returned the assembled tree and the validator held its
// violations as reported (review II, R2-P6-api-0606).
func TestFailedStartTakesItsAssemblyBack(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{OpenListener: refusedListener}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	q := &quiesceCounter{}
	mustAttachRoot(t, b, []contract.ClusterServer{q})
	b.SetDeviceTypeValidation(endpoint.DeviceTypeValidationWarn)
	skipRequiredPortCheck(b)
	if err := b.Start(context.Background()); err == nil {
		t.Fatal("Start on a refused listener succeeded")
	}
	if b.Topology() != nil {
		t.Error("Topology() after a failed Start is not nil")
	}
	if b.Dispatcher() != nil {
		t.Error("Dispatcher() after a failed Start is not nil")
	}
	if got := b.DeviceTypeViolations(); len(got) != 0 {
		t.Errorf("DeviceTypeViolations after a failed Start = %d, want none recorded", len(got))
	}
	if mode := b.deviceTypeValidator().Mode(); mode != endpoint.DeviceTypeValidationWarn {
		t.Errorf("validation mode after a failed Start = %v, want warn", mode)
	}
	if got := q.quiesced.Load(); got == 0 {
		t.Error("a server of the failed Start's assembly was not quiesced")
	}
}

// TestStopLeavesNoPASECloseTimer: no PASE close of the bridge runs on a
// timer, so none stays armed on its clock after Stop (review II,
// R2-P6-fsm-0615) — before, a CommissioningComplete armed one for a grace
// after its response. The CommissioningComplete close is done before Stop,
// inside the command; a close deferred to a response sent after Stop runs
// when the response is out, at once, on no timer.
func TestStopLeavesNoPASECloseTimer(t *testing.T) {
	t.Parallel()
	t.Run("CommissioningComplete before Stop", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, mgr, clk := paseCloseBridge(t)
			after := &im.AfterResponse{}
			b.closePASESessionsOnCommissioningComplete()
			if got := openPASESessions(mgr); got != 0 {
				t.Fatalf("PASE sessions after CommissioningComplete = %d, want 0", got)
			}
			after.Run()
			if got := clk.Pending(); got != 0 {
				t.Fatalf("timers armed after the response = %d, want 0", got)
			}
			if err := b.Stop(context.Background()); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if got := clk.Pending(); got != 0 {
				t.Errorf("timers armed after Stop = %d, want 0", got)
			}
		})
	})
	t.Run("response sent after Stop", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, mgr, clk := paseCloseBridge(t)
			after := &im.AfterResponse{}
			ctx := im.WithAfterResponse(context.Background(), after)
			var closings atomic.Int32
			if ids := b.closePASESessions(ctx, func([]datatype.SessionID) { closings.Add(1) }); len(ids) != 1 {
				t.Fatalf("closePASESessions named %v, want one session", ids)
			}
			if err := b.Stop(context.Background()); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			after.Run()
			if got := clk.Pending(); got != 0 {
				t.Errorf("timers armed after Stop = %d, want 0", got)
			}
			if got, open := closings.Load(), openPASESessions(mgr); got != 1 || open != 0 {
				t.Errorf("after the response: %d closes run, %d PASE sessions open; want 1 and 0", got, open)
			}
		})
	})
}

// TestStrictValidationSetAfterStartJudgesEveryEndpointAsAdded pins what
// [Bridge.SetDeviceTypeValidation] states for a call after Start: the new
// validator knows no endpoint, so the next Reassemble judges every endpoint
// as an addition and strict refuses the violations of endpoints already
// served (review II, R2-P6-api-0611).
func TestStrictValidationSetAfterStartJudgesEveryEndpointAsAdded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		serveInMemory(t, b)
		skipRequiredPortCheck(b)
		if err := b.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })
		if len(b.DeviceTypeViolations()) == 0 {
			t.Fatal("the served topology violates nothing: the scenario needs a violation on a served endpoint")
		}
		served := b.Topology()
		b.SetDeviceTypeValidation(endpoint.DeviceTypeValidationStrict)
		var refusal *endpoint.DeviceTypeConformanceError
		if err := b.Reassemble(context.Background()); !errors.As(err, &refusal) {
			t.Fatalf("Reassemble of the unchanged topology under strict set after Start: %v, want a DeviceTypeConformanceError", err)
		}
		if b.Topology() != served {
			t.Error("the refused topology replaced the served one")
		}
	})
}

// TestReassembleQueuedAcrossStopTakesNoSnapshot: a Reassemble that waited
// for the assembly slot while a Stop ended the run returns ErrNotStarted
// without calling the host's Snapshotter (review II, R2-P6-conc-0603).
func TestReassembleQueuedAcrossStopTakesNoSnapshot(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var calls atomic.Int32
		firstSnapped, releaseFirst := make(chan struct{}), make(chan struct{})
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			if calls.Add(1) == 2 { // the first Reassemble; 1 is Start's
				close(firstSnapped)
				<-releaseFirst
			}
			return wbEmptySnapshotter(ctx)
		}
		b, err := New(snap, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		serveInMemory(t, b)
		skipRequiredPortCheck(b)
		if err := b.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		firstDone, secondDone := make(chan error, 1), make(chan error, 1)
		go func() { firstDone <- b.Reassemble(context.Background()) }()
		<-firstSnapped
		second := &doneWatchingContext{Context: context.Background(), asked: make(chan struct{})}
		go func() { secondDone <- b.Reassemble(second) }()
		<-second.asked // waiting for the slot
		if err := b.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		close(releaseFirst)
		for i, done := range []chan error{firstDone, secondDone} {
			if err := <-done; !errors.Is(err, ErrNotStarted) {
				t.Errorf("Reassemble %d across Stop: %v, want ErrNotStarted", i+1, err)
			}
		}
		if got := calls.Load(); got != 2 {
			t.Errorf("snapshots taken = %d, want 2 (the queued Reassemble takes none)", got)
		}
	})
}

// refusedListener is a listener factory that fails, as a bind does on an
// address the host does not have: Start fails at its socket without asking
// the system resolver, whose state a lookup inside a synctest bubble would
// tie to that bubble (net/dnsclient_unix.go, resolverConfig.init).
func refusedListener() (*udp.Listener, error) {
	return nil, errors.New("listen: address not available")
}

// TestStopReportsAServerCloseError (B6, E3): Start starts a served
// server's [contract.Lifecycle]; Stop closes it, and an error of its
// MatterClose makes Stop return ErrStopIncomplete joined with it, after
// the teardown ran.
func TestStopReportsAServerCloseError(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveInMemory(t, b)
	stuck := errors.New("background work still running")
	q := &quiesceCounter{closeErr: stuck}
	mustAttachRoot(t, b, []contract.ClusterServer{q})
	skipRequiredPortCheck(b)
	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if q.started.Load() == 0 {
		t.Error("Start did not start the served server")
	}
	err = b.Stop(context.Background())
	if !errors.Is(err, ErrStopIncomplete) || !errors.Is(err, stuck) {
		t.Fatalf("Stop with a server whose close failed = %v, want ErrStopIncomplete joined with it", err)
	}
	if q.quiesced.Load() == 0 {
		t.Error("Stop did not close the server")
	}
}

// TestAttachRootClustersAfterStartReconcilesTheReplacedServers pins
// finding A-6 of the PR 2 review: an AttachRootClusters on a running
// bridge closes the root servers it replaced — no topology serves them any
// more, so Stop would not — and starts the ones it put on the root; a
// server it keeps is started again, never closed.
func TestAttachRootClustersAfterStartReconcilesTheReplacedServers(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveInMemory(t, b)
	old, kept, fresh := &quiesceCounter{}, &quiesceCounter{}, &quiesceCounter{}
	mustAttachRoot(t, b, []contract.ClusterServer{old, kept})
	skipRequiredPortCheck(b)
	if err := b.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background()) })
	mustAttachRoot(t, b, []contract.ClusterServer{kept, fresh})
	if n := old.quiesced.Load(); n != 1 {
		t.Errorf("the replaced server was closed %d time(s), want once", n)
	}
	if n := kept.quiesced.Load(); n != 0 {
		t.Errorf("the kept server was closed %d time(s), want none", n)
	}
	if n := fresh.started.Load(); n != 1 {
		t.Errorf("the new server was started %d time(s), want once", n)
	}
	if err := b.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if n := old.quiesced.Load(); n != 1 {
		t.Errorf("Stop closed the replaced server again: %d closes", n)
	}
	if n := fresh.quiesced.Load(); n != 1 {
		t.Errorf("Stop closed the new server %d time(s), want once", n)
	}
}

// TestAttachRootClustersBeforeStartStartsNothing: before Start the attach
// reconciles nothing — Start does.
func TestAttachRootClustersBeforeStartStartsNothing(t *testing.T) {
	t.Parallel()
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	q := &quiesceCounter{}
	mustAttachRoot(t, b, []contract.ClusterServer{q})
	mustAttachRoot(t, b, []contract.ClusterServer{&quiesceCounter{}})
	if q.started.Load() != 0 || q.quiesced.Load() != 0 {
		t.Fatalf("an attach before Start started (%d) or closed (%d) a server", q.started.Load(), q.quiesced.Load())
	}
}
