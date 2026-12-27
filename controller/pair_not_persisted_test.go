// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/store"
)

// recordSavesFail is a client store that refuses the next saves it is
// armed for. Armed with two right before Pair, it refuses both saves of
// the node record Registry.ForDevice creates for the device Pair found:
// the one of the node's build, which the registry only logs, and the one
// of the device's addresses, which ForDevice returns.
type recordSavesFail struct {
	client.Store
	armed  atomic.Int32
	failed atomic.Int32
	id     atomic.Value // string: the node whose save was refused
}

func (s *recordSavesFail) SaveEntries(ctx context.Context, id string, entries map[store.SettingKey]map[uint32][]byte) error {
	if s.armed.Add(-1) >= 0 {
		s.failed.Add(1)
		s.id.Store(id)
		return errors.New("simulated storage failure")
	}
	return s.Store.SaveEntries(ctx, id, entries)
}

// A node record that could not be saved when Pair looks the device up does
// not end the commissioning: Registry.ForDevice returns the node with
// client.ErrNotPersisted, which says the change took effect and the node
// works on, and Pair commissions it (issue 778). Before, Pair took the
// error for the attempt's failure: over discovery the race kept waiting
// for another candidate until its timeout, and at a known address Pair
// returned the save's error for a device it never tried.
func TestPairCommissionsWhenTheNodeRecordWasNotSaved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options func(dev *fabrictest.Device) controller.PairOptions
	}{
		{"over discovery", func(*fabrictest.Device) controller.PairOptions {
			return controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}}
		}},
		{"at a known address", func(dev *fabrictest.Device) controller.PairOptions {
			return controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Address: dev.Addr()}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := &recordSavesFail{}
			site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
				cfg.DCL.Offline = true
				controllerseam.EditRegistry(cfg, func(rc *client.RegistryConfig) {
					st.Store = rc.Store
					rc.Store = st
				})
			})
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			var n *client.Node
			st.armed.Store(2)
			err := site.Run(ctx, func(ctx context.Context) (err error) {
				n, err = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), tc.options(dev))
				return err
			})
			if st.failed.Load() != 2 {
				t.Fatalf("the store refused %d saves, want 2: the case did not happen", st.failed.Load())
			}
			if err != nil {
				t.Fatalf("Pair = %v, want the commissioned node", err)
			}
			if n == nil || !n.IsCommissioned() {
				t.Fatal("Pair returned no commissioned node")
			}
			if id, _ := st.id.Load().(string); id != n.ID() {
				t.Fatalf("the refused save was of node %q, want the paired node %q", id, n.ID())
			}
		})
	}
}
