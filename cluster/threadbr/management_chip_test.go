// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package threadbr_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/datatype"
)

// A port of connectedhomeip
// src/app/clusters/thread-border-router-management-server/tests/
// TestThreadBorderRouterManagementCluster.cpp at 6170af84, by
// meaning, one test per TEST_F (all 22): chip's MockDelegate is
// fakeBorderRouter, its FailSafeContext the FailSafe function (armed for the CASE fabric 1), its
// BreadCrumbTracker breadcrumbs, and the platform events the server's
// OnFailSafeExpired and OnCommissioningComplete. A delegate that defers
// its completion is an activation the fake keeps waiting. What the cluster's
// rewrite before 043d5633 changed is in management_driver_chip_test.go.

const waitFor = 5 * time.Second

func newManagement(t *testing.T, br *fakeBorderRouter, features tbrm.Feature, armed bool, bc *breadcrumbs) *threadbr.ManagementServer {
	t.Helper()
	s, err := threadbr.NewManagement(context.Background(), threadbr.ManagementConfig{BorderRouter: br, Features: features})
	mustT(t, err)
	var crumb func(uint64)
	if bc != nil {
		crumb = bc.set
	}
	s.AttachFailSafe(func() (datatype.FabricIndex, bool) { return 1, armed }, crumb)
	return s
}

// invoke runs a command on a CASE session.
func invoke(s *threadbr.ManagementServer, cmd datatype.CommandID, req any) (any, contract.Status) {
	resp, err := s.MatterInvoke(caseCtx(), cmd, req)
	return resp, statusOf(err)
}

// invokeAsync starts a command that waits for its activation.
func invokeAsync(s *threadbr.ManagementServer, cmd datatype.CommandID, req any) <-chan contract.Status {
	out := make(chan contract.Status, 1)
	go func() {
		_, st := invoke(s, cmd, req)
		out <- st
	}()
	return out
}

func awaitStatus(t *testing.T, ch <-chan contract.Status) contract.Status {
	t.Helper()
	select {
	case st := <-ch:
		return st
	case <-time.After(waitFor):
		t.Fatal("the request was not answered")
		return 0
	}
}

func awaitStarted(t *testing.T, br *fakeBorderRouter) []byte {
	t.Helper()
	select {
	case ds := <-br.started:
		return ds
	case <-time.After(waitFor):
		t.Fatal("the border router was not asked to activate")
		return nil
	}
}

// :156-165.
func TestThreadBorderRouterManagementCluster_TestReadClusterRevision(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, false, nil)
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); v != tbrm.Revision {
		t.Errorf("ClusterRevision = %v, want %d", v, tbrm.Revision)
	}
}

// :167-176: the attribute list is the mandatory set.
func TestThreadBorderRouterManagementCluster_TestAttributesList(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, false, nil)
	want := []datatype.AttributeID{
		tbrm.AttrBorderRouterName, tbrm.AttrBorderAgentId, tbrm.AttrThreadVersion,
		tbrm.AttrInterfaceEnabled, tbrm.AttrActiveDatasetTimestamp, tbrm.AttrPendingDatasetTimestamp,
	}
	for _, id := range want {
		if !slices.Contains(s.MatterDescribe().Attributes, id) {
			t.Errorf("attribute 0x%04X not listed", id)
		}
	}
}

// :178-184.
func TestThreadBorderRouterManagementCluster_TestGeneratedCommandsList(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, false, nil)
	if got := s.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{tbrm.CmdDatasetResponse}) {
		t.Errorf("GeneratedCommandList = %v", got)
	}
}

// :186-215.
func TestThreadBorderRouterManagementCluster_TestReadAttributes(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, false, nil)
	for id, want := range map[datatype.AttributeID]any{
		tbrm.AttrBorderRouterName:       "MockBR",
		tbrm.AttrThreadVersion:          uint16(1),
		tbrm.AttrInterfaceEnabled:       true,
		tbrm.AttrActiveDatasetTimestamp: uint64(12345),
	} {
		if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != want {
			t.Errorf("attribute 0x%04X = %v (%T), want %v", id, v, v, want)
		}
	}
	if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrBorderAgentId); !ok || len(v.([]byte)) != threadbr.BorderAgentIDLen {
		t.Errorf("BorderAgentID = %v", v)
	}
	if v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrPendingDatasetTimestamp); !ok || v != nil {
		t.Errorf("PendingDatasetTimestamp = %v, want null", v)
	}
}

// :217-225: an agent id of 10 bytes fails. chip fails the read; this
// server reads the border router at construction and refuses it then.
func TestThreadBorderRouterManagementCluster_TestReadBorderAgentID_InvalidLength(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.agentID = make([]byte, 10)
	_, err := threadbr.NewManagement(context.Background(), threadbr.ManagementConfig{BorderRouter: br})
	if !errors.Is(err, threadbr.ErrBorderAgentID) {
		t.Errorf("NewManagement = %v, want ErrBorderAgentID", err)
	}
}

// :227-236.
func TestThreadBorderRouterManagementCluster_TestReadBorderAgentID_ValidLength(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrBorderAgentId); len(v.([]byte)) != 16 {
		t.Errorf("BorderAgentID of %d bytes", len(v.([]byte)))
	}
}

// :238-247.
func TestThreadBorderRouterManagementCluster_TestFeatureMap_PanChangeSupported(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, false, nil)
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(tbrm.FeaturePanChange) {
		t.Errorf("FeatureMap = %v", v)
	}
}

// :249-265.
func TestThreadBorderRouterManagementCluster_TestFeatureMap_PanChangeNotSupported(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(0) {
		t.Errorf("FeatureMap = %v", v)
	}
}

// :267-278.
func TestThreadBorderRouterManagementCluster_TestGetActiveDatasetRequest(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	resp, st := invoke(s, tbrm.CmdGetActiveDatasetRequest, tbrm.GetActiveDatasetRequestRequest{})
	if st != contract.StatusSuccess {
		t.Fatalf("GetActiveDatasetRequest = %v", st)
	}
	if ds := resp.(tbrm.DatasetResponse).Dataset; len(ds) != 10 {
		t.Errorf("DatasetResponse = %x", ds)
	}
}

// :280-291.
func TestThreadBorderRouterManagementCluster_TestGetPendingDatasetRequest(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	resp, st := invoke(s, tbrm.CmdGetPendingDatasetRequest, tbrm.GetPendingDatasetRequestRequest{})
	if st != contract.StatusSuccess {
		t.Fatalf("GetPendingDatasetRequest = %v", st)
	}
	if _, ok := resp.(tbrm.DatasetResponse); !ok {
		t.Errorf("response %T", resp)
	}
}

// :293-315: no active dataset, the fail-safe armed, a valid dataset and a
// breadcrumb: the activation completes and the request succeeds.
func TestThreadBorderRouterManagementCluster_TestSetActiveDatasetRequest(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	bc := &breadcrumbs{}
	s := newManagement(t, br, 0, true, bc)
	one := uint64(1)
	_, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &one})
	if st != contract.StatusSuccess {
		t.Fatalf("SetActiveDatasetRequest = %v", st)
	}
	if got := awaitStarted(t, br); !slices.Equal(got, chipDataset) {
		t.Errorf("activated %x", got)
	}
	if v, called := bc.get(); !called || v != 1 {
		t.Errorf("breadcrumb %d, %v", v, called)
	}
}

// :317-335.
func TestThreadBorderRouterManagementCluster_TestSetPendingDatasetRequest(t *testing.T) {
	t.Parallel()
	br := newFake()
	s := newManagement(t, br, tbrm.FeaturePanChange, false, nil)
	_, st := invoke(s, tbrm.CmdSetPendingDatasetRequest, tbrm.SetPendingDatasetRequestRequest{PendingDataset: pendingDataset(7)})
	if st != contract.StatusSuccess {
		t.Fatalf("SetPendingDatasetRequest = %v", st)
	}
	if !slices.Equal(br.setPending, pendingDataset(7)) {
		t.Errorf("pending %x", br.setPending)
	}
}

// :337-347.
func TestThreadBorderRouterManagementCluster_TestAcceptedCommandsList_PanChangeSupported(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, false, nil)
	want := []datatype.CommandID{tbrm.CmdGetActiveDatasetRequest, tbrm.CmdGetPendingDatasetRequest, tbrm.CmdSetActiveDatasetRequest, tbrm.CmdSetPendingDatasetRequest}
	if got := s.MatterDescribe().AcceptedCommands; !slices.Equal(got, want) {
		t.Errorf("AcceptedCommandList = %v, want %v", got, want)
	}
}

// :349-359.
func TestThreadBorderRouterManagementCluster_TestAcceptedCommandsList_PanChangeNotSupported(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	want := []datatype.CommandID{tbrm.CmdGetActiveDatasetRequest, tbrm.CmdGetPendingDatasetRequest, tbrm.CmdSetActiveDatasetRequest}
	if got := s.MatterDescribe().AcceptedCommands; !slices.Equal(got, want) {
		t.Errorf("AcceptedCommandList = %v, want %v", got, want)
	}
}

// :361-375.
func TestThreadBorderRouterManagementCluster_TestSetActiveDatasetRequestFailsafeRequired(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	one := uint64(1)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{Breadcrumb: &one}); st != contract.StatusFailsafeRequired {
		t.Errorf("SetActiveDatasetRequest = %v, want FAILSAFE_REQUIRED", st)
	}
}

// :377-390, with an activation to revert: at 043d5633 an expiry without one
// does nothing (TestDriver_FailSafeExpiryWithoutMarkerDoesNothing).
func TestThreadBorderRouterManagementCluster_TestFailSafeTimerExpired(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	s := newManagement(t, br, 0, true, nil)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusSuccess {
		t.Fatalf("SetActiveDatasetRequest = %v", st)
	}
	s.OnFailSafeExpired(context.Background(), 0)
	if reverts, _ := br.counts(); reverts != 1 {
		t.Errorf("RevertActiveDataset called %d times, want 1", reverts)
	}
}

// :392-420: the activation waits, the fail-safe expires, the border router
// reports its cancelled activation: the cluster ignores it and answers
// TIMEOUT, and writes no breadcrumb.
func TestThreadBorderRouterManagementCluster_TestFailSafeExpiryRespondsTimeoutWhenDelegateCompletesInRevert(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound, br.deferActivation = true, true
	bc := &breadcrumbs{}
	s := newManagement(t, br, 0, true, bc)
	crumb := uint64(42)
	answer := invokeAsync(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &crumb})
	awaitStarted(t, br)
	s.OnFailSafeExpired(context.Background(), 0)
	if st := awaitStatus(t, answer); st != contract.StatusTimeout {
		t.Errorf("SetActiveDatasetRequest = %v, want TIMEOUT", st)
	}
	if _, called := bc.get(); called {
		t.Error("a breadcrumb was written")
	}
}

// :422-444.
func TestThreadBorderRouterManagementCluster_TestBreadcrumbHandling(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound, br.deferActivation = true, true
	bc := &breadcrumbs{}
	s := newManagement(t, br, 0, true, bc)
	crumb := uint64(42)
	answer := invokeAsync(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &crumb})
	awaitStarted(t, br)
	br.release <- nil // the asynchronous completion (:438-439)
	if st := awaitStatus(t, answer); st != contract.StatusSuccess {
		t.Errorf("SetActiveDatasetRequest = %v", st)
	}
	if v, called := bc.get(); !called || v != 42 {
		t.Errorf("breadcrumb %d, %v, want 42", v, called)
	}
}

// :446-465: a session that is not CASE is UNSUPPORTED_ACCESS; chip's
// AuthMode kNone, here PASE and a group message too.
func TestThreadBorderRouterManagementCluster_TestGetActiveDatasetRequestRequiresCASE(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), tbrm.FeaturePanChange, true, nil)
	for name, ctx := range map[string]context.Context{"none": context.Background(), "PASE": paseCtx(), "group": groupCtx()} {
		for _, cmd := range []datatype.CommandID{tbrm.CmdGetActiveDatasetRequest, tbrm.CmdGetPendingDatasetRequest, tbrm.CmdSetActiveDatasetRequest, tbrm.CmdSetPendingDatasetRequest} {
			if _, err := s.MatterInvoke(ctx, cmd, nil); statusOf(err) != contract.StatusUnsupportedAccess {
				t.Errorf("%s: command 0x%02X = %v, want UNSUPPORTED_ACCESS", name, cmd, err)
			}
		}
	}
}

// :467-482.
func TestThreadBorderRouterManagementCluster_TestGetActiveDatasetRequestNotFoundReturnsEmpty(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	s := newManagement(t, br, 0, false, nil)
	resp, st := invoke(s, tbrm.CmdGetActiveDatasetRequest, tbrm.GetActiveDatasetRequestRequest{})
	if st != contract.StatusSuccess {
		t.Fatalf("GetActiveDatasetRequest = %v", st)
	}
	if ds := resp.(tbrm.DatasetResponse).Dataset; ds == nil || len(ds) != 0 {
		t.Errorf("DatasetResponse = %x, want empty", ds)
	}
}

// :484-507.
func TestThreadBorderRouterManagementCluster_TestSetActiveDatasetRequestInvalidInState(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, true, nil)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusInvalidInState {
		t.Errorf("SetActiveDatasetRequest = %v, want INVALID_IN_STATE", st)
	}
}

// :509-522, with an activation to commit.
func TestThreadBorderRouterManagementCluster_TestCommissioningComplete(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	s := newManagement(t, br, 0, true, nil)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusSuccess {
		t.Fatalf("SetActiveDatasetRequest = %v", st)
	}
	s.OnCommissioningComplete(context.Background(), 0)
	if _, commits := br.counts(); commits != 1 {
		t.Errorf("CommitActiveDataset called %d times, want 1", commits)
	}
}

// TestThreadBorderRouterManagementCluster_FailsafeOfAnotherFabric pins
// SetActiveDatasetRequest under a fail-safe armed for another fabric:
// FAILSAFE_REQUIRED, as chip ThreadBorderRouterManagementCluster.cpp:242
// at 043d5633 asks `IsFailSafeArmed(ctx->GetAccessingFabricIndex())`.
func TestThreadBorderRouterManagementCluster_FailsafeOfAnotherFabric(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	s.AttachFailSafe(func() (datatype.FabricIndex, bool) { return 2, true }, nil) // caseCtx is fabric 1
	one := uint64(1)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{Breadcrumb: &one}); st != contract.StatusFailsafeRequired {
		t.Errorf("SetActiveDatasetRequest under fabric 2's fail-safe = %v, want FAILSAFE_REQUIRED", st)
	}
}
