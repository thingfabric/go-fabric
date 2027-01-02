// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/datatype"
)

// TestOTARequestorFabricDroppedDuringAQueryStaysDropped: when the fabric of the
// provider a query runs against is removed, no way the query ends brings the
// provider back: not into the list of providers, not as the next one to ask, not
// into the store, and what it offered is not applied.
func TestOTARequestorFabricDroppedDuringAQueryStaysDropped(t *testing.T) {
	t.Parallel()
	drop := func(h *otaHarness) {
		if err := h.r.MatterDropFabric(context.Background(), 1); err != nil {
			h.t.Error(err)
		}
	}
	for name, script := range map[string]func(h *otaHarness){
		"the provider is unreachable": func(h *otaHarness) {
			h.provider.answer = func(int) (provdef.QueryImageResponse, error) {
				drop(h)
				return provdef.QueryImageResponse{}, errors.New("the session is gone")
			}
		},
		"it answers Busy": func(h *otaHarness) {
			h.provider.answer = func(int) (provdef.QueryImageResponse, error) {
				drop(h)
				return provdef.QueryImageResponse{Status: provdef.StatusBusy}, nil
			}
		},
		"it answers NotAvailable": func(h *otaHarness) {
			h.provider.answer = func(int) (provdef.QueryImageResponse, error) {
				drop(h)
				return provdef.QueryImageResponse{Status: provdef.StatusNotAvailable}, nil
			}
		},
		"it lets the update apply": func(h *otaHarness) {
			h.provider.apply = func(int) provdef.ApplyUpdateResponse {
				drop(h)
				return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newOtaHarness(t, nil)
				script(h)
				h.addActive(t)
				h.r.performUpdateQuery(context.Background())
				if n := h.activeOf(1); n != 0 {
					t.Errorf("%d active providers of the removed fabric", n)
				}
				if n := h.storedActiveOf(t, 1); n != 0 {
					t.Errorf("%d stored providers of the removed fabric", n)
				}
				if held := h.r.MatterHeldFabrics(); len(held) != 0 {
					t.Errorf("holds the fabrics %v", held)
				}
				h.r.mu.Lock()
				selected, inProgress := h.r.selected, h.r.inProgress
				h.r.mu.Unlock()
				if selected != nil || inProgress != nil {
					t.Errorf("selected %+v, in progress %+v", selected, inProgress)
				}
				if n := appliedBy(h); n != 0 || h.state() != otadef.UpdateStateIdle {
					t.Errorf("applied %d times, state %d", n, h.state())
				}
				_ = h.r.Stop(t.Context())
			})
		})
	}
}

// TestOTARequestorFabricDroppedAfterAnUpdate: an update that was applied is
// reported once the node runs it, but not to a provider of a fabric that was removed
// meanwhile, whose index another fabric may have.
func TestOTARequestorFabricDroppedAfterAnUpdate(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	loc := otadef.ProviderLocation{FabricIndex: 1, ProviderNodeId: datatype.NodeID(testProvider)}
	h.r.inProgress = &updateInProgress{NewSoftwareVersion: 1, Location: &loc, UpdateToken: []byte("token-12345678")}
	h.r.persist(context.Background())
	if err := h.r.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	h.r.inProgress = nil
	if err := h.r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = h.r.work.Wait(context.Background())
	if n := len(h.events.of(uint32(otadef.EventVersionApplied))); n != 1 || len(h.provider.notify) != 0 {
		t.Errorf("%d VersionApplied, %d providers notified; want 1 and 0", n, len(h.provider.notify))
	}
}

// TestOTARequestorRefusedSaveDoesNotApply: an update whose record the store refused
// is not applied, for nothing would report it after the restart; the requestor is
// idle and asks again later.
func TestOTARequestorRefusedSaveDoesNotApply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := &r4RefusingOtaStore{OTARequestorStore: newMemOtaStore()}
		h := newOtaHarness(t, func(c *OTARequestorConfig) { c.Store = st })
		h.addActive(t)
		h.provider.apply = func(int) provdef.ApplyUpdateResponse {
			st.refuse.Store(true)
			return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed}
		}
		h.r.performUpdateQuery(context.Background())
		if n := appliedBy(h); n != 0 {
			t.Errorf("applied %d times", n)
		}
		tr := h.events.transitions()
		if last := tr[len(tr)-1]; last.NewState != otadef.UpdateStateIdle || last.Reason != otadef.ChangeReasonFailure {
			t.Errorf("transitions %v, want Idle for a failure at the end", states(tr))
		}
		if len(h.clock.pending()) != 1 {
			t.Errorf("queries due %v, want one", h.clock.pending())
		}
		// The next query, with a store that works, applies.
		st.refuse.Store(false)
		h.provider.apply = func(int) provdef.ApplyUpdateResponse {
			return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed}
		}
		h.r.performUpdateQuery(context.Background())
		if n := appliedBy(h); n != 1 {
			t.Errorf("applied %d times with a store that works, want once", n)
		}
		_ = h.r.Stop(t.Context())
	})
}

// TestOTARequestorRestartedTwiceReportsOnce: a second Restarted while the report of
// the applied update runs does not report it again.
func TestOTARequestorRestartedTwiceReportsOnce(t *testing.T) {
	t.Parallel()
	h := newOtaHarness(t, nil)
	loc := otadef.ProviderLocation{FabricIndex: 1, ProviderNodeId: datatype.NodeID(testProvider)}
	h.r.inProgress = &updateInProgress{NewSoftwareVersion: 1, Location: &loc, UpdateToken: []byte("token-12345678")}
	h.provider.mu.Lock() // holds the report at the provider
	h.r.Restarted(context.Background())
	h.r.Restarted(context.Background())
	h.provider.mu.Unlock()
	_ = h.r.work.Wait(context.Background())
	if n := len(h.events.of(uint32(otadef.EventVersionApplied))); n != 1 || len(h.provider.notify) != 1 {
		t.Errorf("%d VersionApplied, %d notifications, want one each", n, len(h.provider.notify))
	}
}

// TestOTARequestorFabricDroppedBeforeTheApply: a fabric that goes after its provider
// released the update and before the host has it takes the update with it.
func TestOTARequestorFabricDroppedBeforeTheApply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newOtaHarness(t, nil)
		h.addActive(t)
		h.events.on = func(id uint32, data any) {
			// The state goes to Applying for good once the update is recorded.
			if ev, ok := data.(otadef.StateTransitionEvent); ok && ev.NewState == otadef.UpdateStateApplying && ev.PreviousState == otadef.UpdateStateDelayedOnApply {
				if err := h.r.MatterDropFabric(context.Background(), 1); err != nil {
					t.Error(err)
				}
			}
		}
		h.provider.apply = func(int) provdef.ApplyUpdateResponse {
			return provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: 1}
		}
		done := make(chan struct{})
		go func() { h.r.performUpdateQuery(context.Background()); close(done) }()
		synctest.Wait()
		h.clock.advance(time.Second)
		<-done
		h.r.mu.Lock()
		inProgress := h.r.inProgress
		h.r.mu.Unlock()
		tr := h.events.transitions()
		if n := appliedBy(h); n != 0 || inProgress != nil || h.state() != otadef.UpdateStateIdle || tr[len(tr)-1].Reason != otadef.ChangeReasonFailure {
			t.Errorf("applied %d times, in progress %+v, %v; want nothing applied, Idle for a failure", n, inProgress, states(tr))
		}
		_ = h.r.Stop(t.Context())
	})
}

// TestOTARequestorHoldsWhatADropTakes: the requestor lists the fabric of everything a
// drop of it would take, so that the node finds a fabric removed before a crash.
func TestOTARequestorHoldsWhatADropTakes(t *testing.T) {
	t.Parallel()
	loc := otadef.ProviderLocation{FabricIndex: 3, ProviderNodeId: 0x33}
	for name, set := range map[string]func(r *OTASoftwareUpdateRequestor){
		"an update being applied": func(r *OTASoftwareUpdateRequestor) {
			r.inProgress = &updateInProgress{NewSoftwareVersion: 2, Location: &loc}
		},
		"the provider to ask next": func(r *OTASoftwareUpdateRequestor) { r.selected = &loc },
		"a deferred announcement":  func(r *OTASoftwareUpdateRequestor) { r.announcedDuringQuery = []otaAnnouncement{{fabric: 3}} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newOtaHarness(t, nil)
			set(h.r)
			if got := h.r.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{3}) {
				t.Errorf("holds %v, want 3", got)
			}
			if err := h.r.MatterDropFabric(context.Background(), 3); err != nil {
				t.Fatal(err)
			}
			if got := h.r.MatterHeldFabrics(); len(got) != 0 {
				t.Errorf("holds %v after the drop", got)
			}
		})
	}
}

// appliedBy is how many updates the host was handed.
func appliedBy(h *otaHarness) int {
	h.applier.mu.Lock()
	defer h.applier.mu.Unlock()
	return len(h.applier.applied)
}
