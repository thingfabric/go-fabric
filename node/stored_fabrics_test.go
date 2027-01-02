// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/ble/bletest"
	"thingfabric.dev/go-fabric/datatype"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

var errStoreBusy = errors.New("database is locked")

// busyFabrics is a store whose fabric reads fail while it is busy.
type busyFabrics struct {
	store.Port
	mu sync.Mutex
	// list and identity are the reads that fail.
	list     bool
	identity map[datatype.FabricIndex]bool
	reads    int
	// sweep and keys are the two other calls that fail: the removal of a fabric's
	// resumption records and the read of its group key sets.
	sweep, keys bool
	// sweeping runs while the store removes a fabric's resumption records.
	sweeping func()
	// once has the store answer again after the first identity it refused.
	once bool
}

func (s *busyFabrics) set(list bool, identity ...datatype.FabricIndex) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list, s.identity = list, map[datatype.FabricIndex]bool{}
	for _, i := range identity {
		s.identity[i] = true
	}
}

func (s *busyFabrics) identityReads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *busyFabrics) ListFabrics(ctx context.Context) ([]store.FabricRecord, error) {
	s.mu.Lock()
	busy := s.list
	s.mu.Unlock()
	if busy || ctx.Err() != nil {
		return nil, errors.Join(errStoreBusy, ctx.Err())
	}
	return s.Port.ListFabrics(ctx)
}

func (s *busyFabrics) GetIdentity(ctx context.Context, idx datatype.FabricIndex) (store.IdentityRecord, error) {
	s.mu.Lock()
	s.reads++
	busy := s.identity[idx]
	if busy && s.once {
		s.identity = nil
	}
	s.mu.Unlock()
	if busy {
		return store.IdentityRecord{}, errStoreBusy
	}
	return s.Port.GetIdentity(ctx, idx)
}

func (s *busyFabrics) setOther(sweep, keys bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep, s.keys = sweep, keys
}

func (s *busyFabrics) RemoveResumptionsByFabric(ctx context.Context, idx datatype.FabricIndex) error {
	s.mu.Lock()
	busy, sweeping := s.sweep, s.sweeping
	s.mu.Unlock()
	if sweeping != nil {
		sweeping()
	}
	if busy {
		return errStoreBusy
	}
	return s.Port.RemoveResumptionsByFabric(ctx, idx)
}

func (s *busyFabrics) ListGroupKeySets(ctx context.Context, idx datatype.FabricIndex) ([]store.GroupKeySet, error) {
	s.mu.Lock()
	busy := s.keys
	s.mu.Unlock()
	if busy {
		return nil, errStoreBusy
	}
	return s.Port.ListGroupKeySets(ctx, idx)
}

// commissionedStores are the stores of a node two controllers commissioned
// and that stopped.
func commissionedStores(t *testing.T, fabrics int) node.StorePorts {
	t.Helper()
	ports := node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	n := liveNode(t, "stored fabrics", func(cfg *node.Config) { cfg.Store = ports })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for i := range fabrics {
		ctl := newCCFabric(t, datatype.FabricID(0xFAB0+i), datatype.NodeID(0x10+i), "controller")
		if i > 0 {
			if err := n.OpenOwnWindow(ctx, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := ctl.commission(ctx, udpAddrOf(t, n), datatype.NodeID(0x20+i), "stored", otaLivePasscode, 0); err != nil {
			t.Fatalf("commission %d: %v", i, err)
		}
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	return ports
}

// operationalRecords counts the fabrics adv announces the node on.
func operationalRecords(adv *mdns.Noop) int {
	n := 0
	active := adv.Active()
	for i := range active {
		if active[i].ServiceType == mdns.ServiceTypeOperational {
			n++
		}
	}
	return n
}

// startOnBusyStore starts a node on ports whose fabric reads st fails; the
// start is incomplete.
func startOnBusyStore(t *testing.T, st *busyFabrics, ports node.StorePorts, edit func(*node.Config)) (*node.Node, *mdns.Noop, *clocktest.Fake) {
	t.Helper()
	adv, clk := mdns.NewNoop(), clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	cfg := minimalConfig(nil)
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: ports.Endpoints}
	cfg.Network.MDNS = node.MDNSAdvertiser{Advertiser: adv}
	cfg.Clock = clk
	if edit != nil {
		edit(&cfg)
	}
	n := newNode(t, cfg)
	return n, adv, clk
}

// advanceUntil moves clk a second at a time until cond holds, limit at most.
func advanceUntil(clk *clocktest.Fake, limit time.Duration, cond func() bool) bool {
	for range int(limit / time.Second) {
		if cond() {
			return true
		}
		clk.Advance(time.Second)
		clk.Yield()
	}
	return cond()
}

// TestFabricsOfABusyStoreComeBack: a store that could not be read while the node
// started is read again while it runs, and the fabrics are served and announced
// without a restart.
func TestFabricsOfABusyStoreComeBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		busy  func(*busyFabrics)
		first int
	}{
		"the list":     {func(s *busyFabrics) { s.set(true) }, 0},
		"one identity": {func(s *busyFabrics) { s.set(false, 2) }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ports := commissionedStores(t, 2)
			st := &busyFabrics{Port: ports.Credentials}
			n, adv, clk := startOnBusyStore(t, st, ports, nil)
			tc.busy(st)
			if err := n.Start(t.Context()); !errors.Is(err, node.ErrStartIncomplete) || !errors.Is(err, errStoreBusy) {
				t.Fatalf("Start = %v, want ErrStartIncomplete with the store's error", err)
			}
			if got := operationalRecords(adv); got != tc.first {
				t.Fatalf("%d fabrics announced while the store was busy, want %d", got, tc.first)
			}
			// The node goes on asking, also after many refusals.
			if advanceUntil(clk, 5*time.Minute, func() bool { return operationalRecords(adv) != tc.first }) {
				t.Fatal("a fabric was announced while the store was busy")
			}
			st.set(false)
			if !advanceUntil(clk, 10*time.Minute, func() bool { return operationalRecords(adv) == 2 }) {
				t.Fatalf("%d fabrics announced after the store was back, want 2", operationalRecords(adv))
			}
			// Its queries wait on the node's clock.
			report := make(chan *node.DiagnosticReport, 1)
			go func() {
				r, err := n.DiagnoseStartup(t.Context())
				if err != nil {
					t.Error(err)
				}
				report <- r
			}()
			if !advanceUntil(clk, time.Minute, func() bool { return len(report) == 1 }) {
				t.Fatal("the self-test does not end")
			}
			if f := (<-report).Startup.Fabrics; f.Stored != 2 || f.Loaded != 2 {
				t.Errorf("the self-test sees %d of %d fabrics loaded, want 2 of 2", f.Loaded, f.Stored)
			}
			if n.Window().Open {
				t.Error("a node with fabrics opened its own window")
			}
			if err := n.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestAnEmptyFabricListReadLateOpensTheWindow: a node that could not tell
// whether it has a fabric opens its own window once the store says that it has
// none.
func TestAnEmptyFabricListReadLateOpensTheWindow(t *testing.T) {
	t.Parallel()
	ports := node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	st := &busyFabrics{Port: ports.Credentials}
	n, _, clk := startOnBusyStore(t, st, ports, nil)
	st.set(true)
	if err := n.Start(t.Context()); !errors.Is(err, node.ErrStartIncomplete) {
		t.Fatalf("Start = %v, want ErrStartIncomplete", err)
	}
	if n.Window().Open {
		t.Fatal("the window opened on an unread fabric list")
	}
	st.set(false)
	if !advanceUntil(clk, time.Minute, func() bool { return n.Window().Open }) {
		t.Fatal("the window stays closed on a node without a fabric")
	}
}

// TestAFabricWithoutAnIdentityIsNotReadAgain: a cause that no later read changes
// keeps its error and costs no timer.
func TestAFabricWithoutAnIdentityIsNotReadAgain(t *testing.T) {
	t.Parallel()
	ports := node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	if _, err := ports.Credentials.AddFabric(t.Context(), store.FabricRecord{FabricID: 1, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65)}); err != nil {
		t.Fatal(err)
	}
	st := &busyFabrics{Port: ports.Credentials}
	n, _, clk := startOnBusyStore(t, st, ports, nil)
	if err := n.Start(t.Context()); !errors.Is(err, store.ErrIdentityNotFound) {
		t.Fatalf("Start = %v, want ErrIdentityNotFound", err)
	}
	before := st.identityReads()
	advanceUntil(clk, 2*time.Minute, func() bool { return false })
	if got := st.identityReads(); got != before {
		t.Errorf("the identity was read %d times more", got-before)
	}
}

// heldJoin is a radio whose join ends with its context alone: the access point is
// not up yet. began runs once the join waits.
type heldJoin struct {
	contract.WiFiDriver
	began func()
}

func (j heldJoin) ConnectNetwork(ctx context.Context, _, _ []byte) (status uint8, debugText string, errorValue int32) {
	j.began()
	<-ctx.Done()
	return 1, "no access point", 0
}

// TestAJoinThatOutlastsStartKeepsTheFabrics: a start whose context ends while the
// node waits for its access point has its fabrics all the same.
func TestAJoinThatOutlastsStartKeepsTheFabrics(t *testing.T) {
	t.Parallel()
	ports := commissionedStores(t, 1)
	if err := ports.Credentials.SetSetting(t.Context(), store.SecretSetting("netcomm.wifi.networks"), `[{"ssid":"aG9tZQ==","credentials":"c2VjcmV0MTIz"}]`); err != nil {
		t.Fatal(err)
	}
	st := &busyFabrics{Port: ports.Credentials}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, adv, _ := startOnBusyStore(t, st, ports, func(cfg *node.Config) {
		cfg.Network.WiFi = &node.WiFi{Driver: heldJoin{began: cancel}}
	})
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start = %v, want the fabrics loaded ahead of the join", err)
	}
	if ctx.Err() == nil {
		t.Fatal("the start did not wait for the join")
	}
	if got := operationalRecords(adv); got != 1 {
		t.Errorf("%d fabrics announced, want 1", got)
	}
}

// TestAnIdentityUnreadAtAddNOCIsReadAgain: a fabric a commissioner just added is
// reachable once the store answers again, without a restart.
func TestAnIdentityUnreadAtAddNOCIsReadAgain(t *testing.T) {
	t.Parallel()
	st := &busyFabrics{Port: memstore.New()}
	st.set(false, 1)
	n := liveNode(t, "busy at AddNOC", func(cfg *node.Config) {
		cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	})
	st.once = true
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ctl := newCCFabric(t, 0xFAB0, 0x10, "controller")
	if _, err := ctl.commission(ctx, udpAddrOf(t, n), 0x20, "busy", otaLivePasscode, 0); err != nil {
		t.Fatalf("commission: %v", err)
	}
}

// TestRecordsOfAReplacedIdentityAreNotResumedFrom: a resumption record a handshake
// left beside an UpdateNOC is not resumed from, by a peer nor by the client stack,
// neither while the store removes it nor when it refuses to, and goes once the store
// answers again.
func TestRecordsOfAReplacedIdentityAreNotResumedFrom(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ports := commissionedStores(t, 1)
	st := &busyFabrics{Port: ports.Credentials}
	n, _, clk := startOnBusyStore(t, st, ports, func(cfg *node.Config) { cfg.Client = &node.ClientConfig{Listen: "127.0.0.1:0"} })
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	record := func(id byte) []byte {
		t.Helper()
		rec := store.ResumptionRecord{FabricIndex: 1, PeerNodeID: 7, ResumptionID: bytes.Repeat([]byte{id}, 16), SharedSecret: bytes.Repeat([]byte{3}, 32)}
		if err := ports.Credentials.UpsertResumption(ctx, rec); err != nil {
			t.Fatal(err)
		}
		return rec.ResumptionID
	}
	former := record(1)
	unused := func(when string) {
		t.Helper()
		if node.ResumesFrom(n, former) {
			t.Errorf("%s: a peer resumes from the record of the replaced identity", when)
		}
		if node.ClientResumesFrom(n, 1, 7) {
			t.Errorf("%s: the client stack resumes from the record of the replaced identity", when)
		}
	}
	if !node.ResumesFrom(n, former) || !node.ClientResumesFrom(n, 1, 7) {
		t.Fatal("the record is not resumed from before the update")
	}
	st.setOther(true, false)
	st.mu.Lock()
	st.sweeping = func() { unused("while the store removes it") }
	st.mu.Unlock()
	node.FabricUpdated(ctx, n, 1)
	unused("after the store refused")
	st.setOther(false, false)
	if !advanceUntil(clk, 10*time.Minute, func() bool {
		_, err := ports.Credentials.GetResumptionByPeer(ctx, 1, 7)
		return errors.Is(err, store.ErrResumptionNotFound)
	}) {
		t.Fatal("the record of the replaced identity stays stored")
	}
	if !advanceUntil(clk, time.Minute, func() bool { return node.ResumesFrom(n, record(2)) }) {
		t.Error("a record made since the removal is not resumed from")
	}
}

// TestRotatedKeysThatWereNotReadAreReadAgain: a fabric whose key sets were not read
// answers under the key of its AddNOC alone, and under all of them once the store
// answers again.
func TestRotatedKeysThatWereNotReadAreReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ports := commissionedStores(t, 1)
	sets, err := ports.Credentials.ListGroupKeySets(ctx, 1)
	if err != nil || len(sets) != 1 {
		t.Fatalf("key sets %v, %v, want key set 0", sets, err)
	}
	rotated := sets[0]
	rotated.EpochKey1, rotated.EpochStart1 = bytes.Repeat([]byte{9}, 16), rotated.EpochStart0+1
	if err := ports.Credentials.UpsertGroupKeySet(ctx, rotated); err != nil {
		t.Fatal(err)
	}
	st := &busyFabrics{Port: ports.Credentials}
	n, _, clk := startOnBusyStore(t, st, ports, nil)
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := node.DestinationKeys(n, 1); got != 2 {
		t.Fatalf("%d keys, want the AddNOC's and the rotated one", got)
	}
	st.setOther(false, true)
	// What a change of the key sets does when the store does not return them.
	node.ForgetGroupKeys(n, 1)
	if got := node.DestinationKeys(n, 1); got != 1 {
		t.Fatalf("%d keys while the store is busy, want the AddNOC's", got)
	}
	st.setOther(false, false)
	if !advanceUntil(clk, 10*time.Minute, func() bool { return node.DestinationKeys(n, 1) == 2 }) {
		t.Errorf("%d keys after the store is back, want 2", node.DestinationKeys(n, 1))
	}
}

// TestALateFabricListCountsCommittedFabrics: a fabric whose commissioning runs while
// the list is read late does not make the node a commissioned one.
func TestALateFabricListCountsCommittedFabrics(t *testing.T) {
	t.Parallel()
	ports := node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	st := &busyFabrics{Port: ports.Credentials}
	n, _, clk := startOnBusyStore(t, st, ports, nil)
	st.set(true)
	if err := n.Start(t.Context()); !errors.Is(err, node.ErrStartIncomplete) {
		t.Fatalf("Start = %v, want ErrStartIncomplete", err)
	}
	if _, err := ports.Credentials.AddFabric(t.Context(), store.FabricRecord{
		FabricID: 1, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65), Pending: store.FabricPendingAdd,
	}); err != nil {
		t.Fatal(err)
	}
	st.set(false)
	if !advanceUntil(clk, 10*time.Minute, func() bool { return !node.FabricListOwed(n) }) {
		t.Fatal("the list is not read again")
	}
	if node.CountsAsCommissioned(n) {
		t.Error("a fabric that is not committed made the node a commissioned one")
	}
}

// TestBLEComesOnOnceTheFabricsAreKnown: a store that does not say whether the node
// has a fabric keeps its window off the radio, and the window goes on it as soon as
// the store answers.
func TestBLEComesOnOnceTheFabricsAreKnown(t *testing.T) {
	t.Parallel()
	ports := node.StorePorts{Credentials: memstore.New(), Endpoints: epmem.New()}
	st := &busyFabrics{Port: ports.Credentials}
	radio := (&bletest.Peripheral{}).Radio()
	n, _, clk := startOnBusyStore(t, st, ports, func(cfg *node.Config) {
		cfg.Network.GATT = radio
		cfg.Commissioning.WindowOnDemand = true
	})
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	st.set(true)
	if err := n.OpenOwnWindow(t.Context(), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, on := radio.Advertising(); on {
		t.Fatal("the window is on the radio of a node that may have a fabric")
	}
	st.set(false)
	if !advanceUntil(clk, 5*time.Minute, func() bool { _, on := radio.Advertising(); return on }) {
		t.Fatal("the window stays off the radio")
	}
}

// TestALateIdentityTakesUpItsSubscriptions: the subscriptions a fabric's controller
// held are tried as soon as the fabric's identity is read, as at a start, and not
// after the pause a failed attempt leaves.
func TestALateIdentityTakesUpItsSubscriptions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ports := commissionedStores(t, 1)
	row, err := subscription.MarshalPeerSubscription(subscription.PeerSubscription{
		SubscriptionID: 7, FabricIndex: 1, PeerNodeID: 0x10, AttributeRequests: []im.ConcreteAttributePath{{}},
		MaxIntervalCeiling: 60, MaxInterval: 60, SendInterval: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ports.Credentials.SaveServerSubscription(ctx, 7, 1, 0x10, row); err != nil {
		t.Fatal(err)
	}
	st := &busyFabrics{Port: ports.Credentials}
	var attempts atomic.Int32
	n, _, clk := startOnBusyStore(t, st, ports, func(cfg *node.Config) {
		cfg.Logger = slog.New(countLog{message: "matter.subscription.reestablish.retry", n: &attempts})
	})
	st.set(false, 1)
	if err := n.Start(ctx); !errors.Is(err, node.ErrStartIncomplete) {
		t.Fatalf("Start = %v, want ErrStartIncomplete", err)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("%d attempts at the start, want 1", got)
	}
	st.set(false)
	if !advanceUntil(clk, 3*time.Minute, func() bool { return attempts.Load() == 2 }) {
		t.Errorf("%d attempts after the identity was read, want 2", attempts.Load())
	}
}

// countLog counts the records with message.
type countLog struct {
	slog.Handler
	message string
	n       *atomic.Int32
}

func (countLog) Enabled(context.Context, slog.Level) bool { return true }
func (h countLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.message {
		h.n.Add(1)
	}
	return nil
}
func (h countLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h countLog) WithGroup(string) slog.Handler      { return h }
