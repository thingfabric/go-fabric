// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// The facade cases of matter.js packages/node/test/node/OperationalCertificateUpdateTest.ts
// at effbe2151: what CommissioningClient.updateOperationalCertificate
// (packages/node/src/behavior/system/commissioning/CommissioningClient.ts:519-570)
// does with the node's record — the refusal of an uncommissioned node and
// the fabric index read before the update, stored also when the update
// fails. The update's own cases are ported in
// controller/commissioner/operational_certificate_update_parity_matterjs_test.go;
// these need a record this package can set (client.UpdateRecord), as
// matter.js sets CommissioningClient's state.
package client_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
)

// staleFabricIndex is STALE_FABRIC_INDEX
// (OperationalCertificateUpdateTest.ts:106): no fabric of the device has it,
// so a node that still holds it after an update took no index from that.
const staleFabricIndex = 200

// updateCertificate runs the registry's update of the pair's node.
func (cp *clientPair) updateCertificate(t *testing.T) error {
	t.Helper()
	var uerr error
	cp.run(t, func(ctx context.Context) error {
		uerr = cp.pair.Controller.Registry().UpdateOperationalCertificate(ctx, cp.node, client.CertificateUpdateOptions{})
		return nil
	})
	return uerr
}

// deviceFabricIndex is the device's index of the fabric (deviceFabric).
func (cp *clientPair) deviceFabricIndex(t *testing.T) datatype.FabricIndex {
	t.Helper()
	fs, err := cp.pair.Device.Node().FabricInfos(parityCtx(t))
	if err != nil || len(fs) != 1 {
		t.Fatalf("device fabrics %+v (%v)", fs, err)
	}
	return fs[0].FabricIndex
}

func (cp *clientPair) storeFabricIndex(i uint8) {
	client.UpdateRecord(cp.node, func(r *client.Record) { r.FabricIndexOnPeer = datatype.FabricIndex(i) })
}

// busyBreadcrumb is device.setStateOf(GeneralCommissioningServer,
// {breadcrumb: 7}): the update refuses to arm.
func (cp *clientPair) busyBreadcrumb(t *testing.T) {
	t.Helper()
	if _, err := cp.pair.Device.Node().Root().GeneralCommissioning.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), gencomm.AttrBreadcrumb, uint64(7)); err != nil {
		t.Fatal(err)
	}
}

// warnings records the messages of the warnings logged.
type warnings struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnings) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }

func (w *warnings) Handle(_ context.Context, r slog.Record) error {
	w.mu.Lock()
	w.msgs = append(w.msgs, r.Message)
	w.mu.Unlock()
	return nil
}
func (w *warnings) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnings) WithGroup(string) slog.Handler      { return w }

func (w *warnings) has(msg string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.msgs {
		if m == msg {
			return true
		}
	}
	return false
}

// failingStore fails every save while failing is set — matter.js
// FabricIndexFailingStorage (OperationalCertificateUpdateTest.ts:157-177),
// which fails the write of the fabric index.
type failingStore struct {
	client.Store
	failing atomic.Bool
}

func (s *failingStore) Save(ctx context.Context, id string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	if s.failing.Load() {
		return errors.New("simulated storage failure")
	}
	return s.Store.Save(ctx, id, ep, cluster, values, version)
}

func (s *failingStore) SaveEntries(ctx context.Context, id string, entries map[store.SettingKey]map[uint32][]byte) error {
	if s.failing.Load() {
		return errors.New("simulated storage failure")
	}
	return s.Store.SaveEntries(ctx, id, entries)
}

func TestOperationalCertificateUpdateFacade(t *testing.T) {
	t.Parallel()

	t.Run("throws the update error unchanged when storing the CurrentFabricIndex read before fails", func(t *testing.T) {
		t.Parallel()
		w := &warnings{}
		st := &failingStore{Store: &client.MemoryStore{}}
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{
			Logger:   slog.New(w),
			Registry: func(c *client.RegistryConfig) { c.Store = st },
		}})
		cp.busyBreadcrumb(t)
		idx := cp.deviceFabricIndex(t)
		st.failing.Store(true)
		err := cp.updateCertificate(t)
		st.failing.Store(false)
		var ue *commissioner.CertificateUpdateError
		if !errors.As(err, &ue) || !errors.Is(err, commissioner.ErrCertificateUpdateBusy) || !strings.Contains(err.Error(), "Breadcrumb is 7, a sign that its fail-safe is in use") {
			t.Fatalf("got %v", err)
		}
		if ue.FabricIndexOnPeer != idx {
			t.Fatalf("index %d, want %d", ue.FabricIndexOnPeer, idx)
		}
		if !w.has("matter.controller.client.store_write_failed") {
			t.Fatal("the failed store was not logged")
		}
	})

	t.Run("refuses an uncommissioned node", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		client.UpdateRecord(cp.node, func(r *client.Record) { r.PeerAddress = nil })
		err := cp.updateCertificate(t)
		if !errors.Is(err, client.ErrNotCommissioned) || !strings.Contains(err.Error(), "not commissioned") {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("stores the device's fabric index when none is stored", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		cp.storeFabricIndex(0)
		if err := cp.updateCertificate(t); err != nil {
			t.Fatal(err)
		}
		if got, want := cp.node.Record().FabricIndexOnPeer, cp.deviceFabricIndex(t); got != want {
			t.Fatalf("stored %d, want %d", got, want)
		}
	})

	t.Run("replaces a wrong stored fabric index with the CurrentFabricIndex read before the update", func(t *testing.T) {
		t.Parallel()
		w := &warnings{}
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{Logger: slog.New(w)}})
		cp.storeFabricIndex(staleFabricIndex)
		if err := cp.updateCertificate(t); err != nil {
			t.Fatal(err)
		}
		if got, want := cp.node.Record().FabricIndexOnPeer, cp.deviceFabricIndex(t); got != want {
			t.Fatalf("stored %d, want %d", got, want)
		}
		if !w.has("matter.controller.client.registry.fabric_index_replaced") {
			t.Fatal("no warning of the replaced index")
		}
	})
}

// TestOperationalCertificateUpdateInteractionClose is
// OperationalCertificateUpdateTest.ts:2255-2271: an interaction's Close
// closes only the subscriptions it established, so closing another
// registry-bound interaction with the node's peer — the one
// Commissioner.Interaction hands out — leaves the node's default subscription
// open and its reports flowing.
func TestOperationalCertificateUpdateInteractionClose(t *testing.T) {
	t.Parallel()
	t.Run("closing one interaction leaves the subscriptions of another to the same peer open", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		subs := fabrictestseam.ControllerOf(cp.pair.Controller).Subscriptions()
		before := subs.Active()
		if len(before) == 0 {
			t.Fatal("no active subscription")
		}
		pr := fabrictestseam.ControllerOf(cp.pair.Controller).Peers().Get(*cp.node.Record().PeerAddress)
		if pr == nil {
			t.Fatal("no peer")
		}
		cp.pair.Controller.Commissioner().Interaction(pr).Close(nil)
		cp.settle(t)
		// The same subscription objects stay
		// (OperationalCertificateUpdateTest.ts:2269), not re-established
		// ones.
		after := subs.Active()
		if len(after) != len(before) || !cp.node.SubscriptionActive() {
			t.Fatalf("%d active subscriptions, were %d", len(after), len(before))
		}
		for _, s := range before {
			if !slices.Contains(after, s) {
				t.Fatal("a subscription was replaced")
			}
		}
		if err := cp.pair.Device.Act(func(n *node.Node) error {
			return n.SetNodeLabel(context.Background(), "after another interaction closed")
		}); err != nil {
			t.Fatal(err)
		}
		cp.eventually(t, "the NodeLabel", func() bool {
			v, err := cp.node.Endpoint(0).Cluster(basicinfo.ClusterID).Decoded(basicinfo.AttrNodeLabel)
			s, _ := v.(string)
			return err == nil && s == "after another interaction closed"
		})
	})
}

// TestCertificateUpdateStoresIndexOfFailedUpdate: the index read before an
// update that then fails replaces a stale stored one (matter.js
// expectFabricIndexReported after updateFailure,
// OperationalCertificateUpdateTest.ts:179-183 with
// OperationalCertificateUpdateTest.ts:108-120). It is the stored-index half
// of "arms nothing while Breadcrumb is not 0"
// (OperationalCertificateUpdateTest.ts:879-900); the rest of that case is in
// controller/commissioner.
func TestCertificateUpdateStoresIndexOfFailedUpdate(t *testing.T) {
	t.Parallel()
	cp := newClientPair(t, clientPairOptions{})
	cp.busyBreadcrumb(t)
	cp.storeFabricIndex(staleFabricIndex)
	err := cp.updateCertificate(t)
	var ue *commissioner.CertificateUpdateError
	if !errors.As(err, &ue) || ue.Outcome != commissioner.CertificateUpdatePreviousKept {
		t.Fatalf("got %v", err)
	}
	if got, want := cp.node.Record().FabricIndexOnPeer, cp.deviceFabricIndex(t); got != want || ue.FabricIndexOnPeer != want {
		t.Fatalf("stored %d, reported %d, want %d", got, ue.FabricIndexOnPeer, want)
	}
}
