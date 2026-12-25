// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package threadbr_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Cases of connectedhomeip's
// TestThreadBorderRouterManagementClusterNew.cpp at 043d5633 that cover the
// commands' answers, the uncommitted dataset and the timestamps, ported by
// meaning and named after their TEST_F. chip's driver is fakeBorderRouter, its
// marker what the fail-safe's expiry then reverts, a held completion a
// call the fake keeps waiting. Among those not ported: the marker's persistence
// (StartupRevertsAMarkerFromBefore, ShutdownDuringRevertKeepsTheMarker,
// PermanentRemove…, …IfTheMarkerCannotBeWritten), which this server does not
// have, and the driver's pushes, which are the host's Refresh here.

const (
	tlvActiveTimestamp  = 0x0e
	tlvMeshLocalPrefix  = 0x07
	tlvPendingTimestamp = 0x33
	tlvDelayTimer       = 0x34
)

// emptyRouter is a border router without an active dataset.
func emptyRouter() *fakeBorderRouter {
	br := newFake()
	br.notFound = true
	return br
}

func setActive(s *threadbr.ManagementServer, ds []byte) contract.Status {
	_, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: ds})
	return st
}

func setPending(s *threadbr.ManagementServer, ds []byte) contract.Status {
	_, st := invoke(s, tbrm.CmdSetPendingDatasetRequest, tbrm.SetPendingDatasetRequestRequest{PendingDataset: ds})
	return st
}

func wantSt(t *testing.T, what string, got, want contract.Status) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func wantTimestamp(t *testing.T, s *threadbr.ManagementServer, id datatype.AttributeID, want any) {
	t.Helper()
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != want {
		t.Errorf("attribute 0x%04X = %v, want %v", id, v, want)
	}
}

func activeOf(t *testing.T, s *threadbr.ManagementServer) []byte {
	t.Helper()
	resp, st := invoke(s, tbrm.CmdGetActiveDatasetRequest, tbrm.GetActiveDatasetRequestRequest{})
	wantSt(t, "GetActiveDatasetRequest", st, contract.StatusSuccess)
	r, _ := resp.(tbrm.DatasetResponse)
	return r.Dataset
}

func holdPending(t *testing.T, s *threadbr.ManagementServer, br *fakeBorderRouter) <-chan contract.Status {
	t.Helper()
	br.set(func(f *fakeBorderRouter) { f.deferPending = true })
	out := invokeAsync(s, tbrm.CmdSetPendingDatasetRequest, tbrm.SetPendingDatasetRequestRequest{PendingDataset: pendingDataset(7)})
	<-br.pendingStarted
	return out
}

func TestDriver_SetActiveRejectsIncompleteDatasets(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	s := newManagement(t, br, 0, true, nil)
	for _, typ := range []byte{tlvActiveTimestamp, tlvMeshLocalPrefix} {
		wantSt(t, "SetActive", setActive(s, withoutTLV(chipDataset, typ)), contract.StatusInvalidCommand)
	}
	wantSt(t, "SetActive with an empty dataset", setActive(s, nil), contract.StatusInvalidCommand)
	if len(br.started) != 0 {
		t.Error("the border router was asked to activate")
	}
}

func TestDriver_SetPendingChecks(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	s := newManagement(t, br, tbrm.FeaturePanChange, false, nil)
	wantSt(t, "SetPending without an active dataset", setPending(s, pendingDataset(7)), contract.StatusInvalidInState)
	br.set(func(f *fakeBorderRouter) { f.notFound = false })
	for _, typ := range []byte{tlvPendingTimestamp, tlvDelayTimer, tlvMeshLocalPrefix} { // the last: SetPendingRejectsIncompleteDatasets
		wantSt(t, "SetPending of an incomplete dataset", setPending(s, withoutTLV(pendingDataset(7), typ)), contract.StatusInvalidCommand)
	}
	if len(br.pendingStarted) != 0 {
		t.Error("the border router was asked to set a pending dataset")
	}
	held := holdPending(t, s, br)
	br.releasePending <- nil
	wantSt(t, "SetPending", awaitStatus(t, held), contract.StatusSuccess)
}

func TestDriver_SetActiveChecks(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	br.deferActivation = true
	s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
	held := invokeAsync(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset})
	awaitStarted(t, br)
	wantSt(t, "SetActive during an activation", setActive(s, chipDataset), contract.StatusBusy)
	wantSt(t, "SetPending during an activation", setPending(s, pendingDataset(7)), contract.StatusBusy)
	br.release <- nil
	wantSt(t, "SetActive", awaitStatus(t, held), contract.StatusSuccess)
	wantSt(t, "SetActive with a configured dataset", setActive(s, chipDataset), contract.StatusInvalidInState)
}

func TestDriver_SetActiveWithAConfiguredDatasetIsInvalidInStateEvenWhileBusy(t *testing.T) {
	t.Parallel()
	br := newFake()
	s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
	held := holdPending(t, s, br)
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusInvalidInState)
	wantSt(t, "a second SetPending", setPending(s, pendingDataset(8)), contract.StatusBusy)
	br.releasePending <- nil
	wantSt(t, "SetPending", awaitStatus(t, held), contract.StatusSuccess)
}

// UnreadableActiveDatasetIsNullAndMakesSetActiveBusy,
// SetActiveReReadsAnUnreadableActiveDataset and
// SetPendingReReadsAnUnreadableActiveDataset.
func TestDriver_UnreadableActiveDataset(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.datasetErr = spec.Errorf(contract.StatusInvalidInState, "not ready")
	s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
	wantTimestamp(t, s, tbrm.AttrActiveDatasetTimestamp, nil)
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusBusy)
	wantSt(t, "SetPending", setPending(s, pendingDataset(7)), contract.StatusBusy)
	br.set(func(f *fakeBorderRouter) { f.datasetErr = nil })
	wantSt(t, "SetActive once readable", setActive(s, chipDataset), contract.StatusInvalidInState)
	wantSt(t, "SetPending once readable", setPending(s, pendingDataset(7)), contract.StatusSuccess)
}

// DatasetsWithoutTimestampReadAsZero and
// PendingDatasetTimestampIsThePendingTimestamp.
func TestDriver_DatasetTimestamps(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.active, br.pending = withoutTLV(chipDataset, tlvActiveTimestamp), chipDataset
	s := newManagement(t, br, 0, true, nil)
	wantTimestamp(t, s, tbrm.AttrActiveDatasetTimestamp, uint64(0))
	wantTimestamp(t, s, tbrm.AttrPendingDatasetTimestamp, uint64(0))
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusInvalidInState)
	br.set(func(f *fakeBorderRouter) { f.pending = pendingDataset(99) })
	mustT(t, s.Refresh(context.Background()))
	wantTimestamp(t, s, tbrm.AttrPendingDatasetTimestamp, uint64(99))
}

func TestDriver_DriverErrorsMapToStatusCodes(t *testing.T) {
	t.Parallel()
	for carried, want := range map[contract.Status]contract.Status{
		contract.StatusInvalidCommand:     contract.StatusInvalidCommand,
		contract.StatusInvalidInState:     contract.StatusInvalidInState,
		contract.StatusBusy:               contract.StatusBusy,
		contract.StatusUnsupportedCommand: contract.StatusFailure,
	} {
		br := emptyRouter()
		br.activateErr, br.pendingErr = spec.Errorf(carried, "driver"), spec.Errorf(carried, "driver")
		s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
		wantSt(t, "SetActive", setActive(s, chipDataset), want)
		br.set(func(f *fakeBorderRouter) { f.notFound = false })
		wantSt(t, "SetPending", setPending(s, pendingDataset(7)), want)
	}
}

// FailedSetActiveKeepsTheMarker, RejectedSetActiveDeletesTheMarker and
// RejectionKeepsTheMarkerOfAnEarlierFailedSetActive: what the expiry reverts
// after a failure, a rejection, and a rejection after a failure.
func TestDriver_FailedActivationIsRevertedARejectedOneIsNot(t *testing.T) {
	t.Parallel()
	failure, rejection := spec.Errorf(contract.StatusFailure, "partly applied"), spec.Errorf(contract.StatusBusy, "not now")
	for name, c := range map[string]struct {
		errs []error
		want int
	}{
		"failed":               {[]error{failure}, 1},
		"rejected":             {[]error{rejection}, 0},
		"rejected after fail":  {[]error{failure, rejection}, 1},
		"rejected, then again": {[]error{rejection, rejection}, 0},
	} {
		br := emptyRouter()
		s := newManagement(t, br, 0, true, nil)
		for _, err := range c.errs {
			br.set(func(f *fakeBorderRouter) { f.activateErr = err })
			setActive(s, chipDataset)
		}
		s.OnFailSafeExpired(context.Background(), 0)
		if reverts, _ := br.counts(); reverts != c.want {
			t.Errorf("%s: %d reverts, want %d", name, reverts, c.want)
		}
	}
}

func TestDriver_ActiveDatasetIsHiddenUntilTheActivationCompletes(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	br.deferActivation = true
	s := newManagement(t, br, 0, true, nil)
	dirty := watch(s)
	held := invokeAsync(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset})
	awaitStarted(t, br)
	// The border router has the dataset before it attached.
	br.set(func(f *fakeBorderRouter) { f.active, f.notFound = chipDataset, false })
	mustT(t, s.Refresh(context.Background()))
	if dirty.has(uint32(tbrm.AttrActiveDatasetTimestamp)) {
		t.Error("the hidden dataset was reported")
	}
	wantTimestamp(t, s, tbrm.AttrActiveDatasetTimestamp, nil)
	if ds := activeOf(t, s); len(ds) != 0 {
		t.Errorf("active dataset %x during the activation, want empty", ds)
	}
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusBusy)
	br.release <- nil
	wantSt(t, "the activation", awaitStatus(t, held), contract.StatusSuccess)
	if !dirty.has(uint32(tbrm.AttrActiveDatasetTimestamp)) || len(activeOf(t, s)) == 0 {
		t.Error("the activated dataset was not shown")
	}
}

func TestDriver_FailSafeExpiryWithoutMarkerDoesNothing(t *testing.T) {
	t.Parallel()
	br := newFake()
	s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
	held := holdPending(t, s, br)
	s.OnFailSafeExpired(context.Background(), 0)
	if reverts, _ := br.counts(); reverts != 0 {
		t.Errorf("%d reverts, want none", reverts)
	}
	br.releasePending <- nil
	wantSt(t, "the held SetPending", awaitStatus(t, held), contract.StatusSuccess)
}

// FailSafeExpiryTimesOutSetActiveAndReverts and
// CommissioningCompleteDuringRevertIsIgnored.
func TestDriver_FailSafeExpiryTimesOutSetActiveAndReverts(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	br.deferActivation, br.holdRevert = true, make(chan struct{})
	bc := &breadcrumbs{}
	s := newManagement(t, br, tbrm.FeaturePanChange, true, bc)
	crumb := uint64(42)
	held := invokeAsync(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &crumb})
	awaitStarted(t, br)
	expired := make(chan struct{})
	go func() { defer close(expired); s.OnFailSafeExpired(context.Background(), 0) }()
	wantSt(t, "the held SetActive", awaitStatus(t, held), contract.StatusTimeout)
	if _, called := bc.get(); called {
		t.Error("a breadcrumb was written")
	}
	wantSt(t, "SetActive while reverting", setActive(s, chipDataset), contract.StatusBusy)
	wantSt(t, "SetPending while reverting", setPending(s, pendingDataset(7)), contract.StatusBusy)
	s.OnFailSafeExpired(context.Background(), 0) // starts no second revert
	s.OnCommissioningComplete(context.Background(), 0)
	close(br.holdRevert)
	<-expired
	if reverts, commits := br.counts(); reverts != 1 || commits != 0 {
		t.Errorf("%d reverts and %d commits, want 1 and 0", reverts, commits)
	}
	br.set(func(f *fakeBorderRouter) { f.deferActivation = false })
	wantSt(t, "SetActive after the revert", setActive(s, chipDataset), contract.StatusSuccess)
}

func TestDriver_FailSafeExpiryFailsHeldSetPending(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusSuccess)
	held := holdPending(t, s, br)
	s.OnFailSafeExpired(context.Background(), 0)
	wantSt(t, "the held SetPending", awaitStatus(t, held), contract.StatusFailure)
	if reverts, _ := br.counts(); reverts != 1 {
		t.Errorf("%d reverts, want 1", reverts)
	}
}

func TestDriver_ActivatedDatasetIsReportedAsGoneWhileReverting(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	s := newManagement(t, br, 0, true, nil)
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusSuccess)
	br.set(func(f *fakeBorderRouter) { f.holdRevert = make(chan struct{}) })
	gone := make(chan struct{}, 1)
	s.OnAttributeChange(func(context.Context, contract.Change) {
		select {
		case gone <- struct{}{}:
		default:
		}
	})
	expired := make(chan struct{})
	go func() { defer close(expired); s.OnFailSafeExpired(context.Background(), 0) }()
	<-gone // a change is reported while the revert is held
	wantTimestamp(t, s, tbrm.AttrActiveDatasetTimestamp, nil)
	if ds := activeOf(t, s); len(ds) != 0 {
		t.Errorf("active dataset %x while reverting, want empty", ds)
	}
	close(br.holdRevert)
	<-expired
}

func TestDriver_FailedClearIsNotRetried(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	br.revertErr = spec.Errorf(contract.StatusFailure, "no")
	s := newManagement(t, br, 0, true, nil)
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusSuccess)
	s.OnFailSafeExpired(context.Background(), 0)
	s.OnFailSafeExpired(context.Background(), 0)
	if reverts, _ := br.counts(); reverts != 1 {
		t.Errorf("%d reverts, want 1", reverts)
	}
	wantTimestamp(t, s, tbrm.AttrActiveDatasetTimestamp, uint64(0))
	wantSt(t, "SetActive over the leftover", setActive(s, chipDataset), contract.StatusInvalidInState)
}

func TestDriver_CommissioningCompleteCommitsOnlyAnUncommittedDataset(t *testing.T) {
	t.Parallel()
	br := emptyRouter()
	s := newManagement(t, br, 0, true, nil)
	s.OnCommissioningComplete(context.Background(), 0)
	if _, commits := br.counts(); commits != 0 {
		t.Errorf("%d commits without an activation", commits)
	}
	wantSt(t, "SetActive", setActive(s, chipDataset), contract.StatusSuccess)
	s.OnCommissioningComplete(context.Background(), 0)
	s.OnCommissioningComplete(context.Background(), 0)
	s.OnFailSafeExpired(context.Background(), 0)
	if reverts, commits := br.counts(); reverts != 0 || commits != 1 {
		t.Errorf("%d reverts and %d commits, want 0 and 1", reverts, commits)
	}
}
