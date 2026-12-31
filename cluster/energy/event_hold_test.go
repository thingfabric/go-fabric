// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// told records what a server tells, in order; block, when set, holds the first
// event until it is closed.
type told struct {
	mu    sync.Mutex
	order []string
	block chan struct{}
}

func (r *told) note(what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.order = append(r.order, what)
}

func (r *told) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.order)
}

func (r *told) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, id datatype.EventID, _ any, _ contract.EventPriority) {
	r.mu.Lock()
	block := r.block
	r.block = nil
	r.mu.Unlock()
	if block != nil {
		<-block
	}
	r.note(map[datatype.EventID]string{whm.EventBoostStarted: "started", whm.EventBoostEnded: "ended"}[id])
}

// willing is a host that boosts whatever it is asked.
type willing struct{}

func (willing) Boost(context.Context, whm.WaterHeaterBoostInfoStruct) error { return nil }
func (willing) CancelBoost(context.Context) error                           { return nil }

// TestABlockedEventHookHoldsNoRequest: a peer's command whose event waits behind
// a hook of the host that blocks on another goroutine returns, and the wait for
// what it changed ([contract.ChangeSettler]) covers the event and ends with its
// ctx. The events keep the order of the transitions, each behind its change.
func TestABlockedEventHookHoldsNoRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, err := energy.NewWaterHeaterManagement(energy.WaterHeaterConfig{Version: versiontest.Profile(), Booster: willing{}})
		if err != nil {
			t.Fatal(err)
		}
		r := &told{}
		srv.OnAttributeChange(func(context.Context, contract.Change) { r.note("change") })
		srv.SetMatterEventEmitter(r)
		srv.SetEndpoint(2)
		peer := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 2})
		boost := whm.BoostRequest{BoostInfo: whm.WaterHeaterBoostInfoStruct{Duration: 60}}
		if _, err := srv.MatterInvoke(peer, whm.CmdBoost, boost); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		r.mu.Lock()
		r.block = release
		r.mu.Unlock()
		go func() { _ = srv.EndBoost(context.Background()) }() // the host's, whose hook blocks
		synctest.Wait()

		answered := make(chan struct{})
		go func() {
			defer close(answered)
			if _, err := srv.MatterInvoke(peer, whm.CmdBoost, boost); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		select {
		case <-answered:
		default:
			t.Error("the command waits for a hook of another goroutine")
		}
		settle, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		began := time.Now()
		srv.SettleChanges(settle)
		if waited := time.Since(began); waited != 2*time.Second {
			t.Errorf("SettleChanges waited %v with the event untold, want its ctx's 2s", waited)
		}
		close(release)
		srv.SettleChanges(context.Background())
		<-answered
		if got, want := r.list(), []string{"change", "started", "change", "ended", "change", "started"}; !slices.Equal(got, want) {
			t.Errorf("told %v, want %v", got, want)
		}
	})
}

// TestAPanicOfAnEventHookIsNotTheCallers: a hook that panics ends neither the
// host's set nor the events after it.
func TestAPanicOfAnEventHookIsNotTheCallers(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	events := 0
	srv.SetMatterEventEmitter(emitterFunc(func() {
		events++
		if events == 1 {
			panic("the host's hook")
		}
	}))
	srv.SetEndpoint(2)
	c := egc.ElectricalGridConditionsStruct{PeriodStart: 100, GridCarbonLevel: egc.ThreeLevelMedium, LocalCarbonLevel: egc.ThreeLevelLow}
	c.PeriodEnd.Null = true
	for _, set := range []*egc.ElectricalGridConditionsStruct{&c, nil} {
		if err := srv.SetCurrentConditions(context.Background(), set); err != nil {
			t.Fatal(err)
		}
	}
	if events != 2 {
		t.Errorf("%d events emitted, want 2", events)
	}
}

// emitterFunc is an event emitter that hears that there is an event.
type emitterFunc func()

func (f emitterFunc) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	f()
}
