// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package threadbr_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/datatype"
)

// Further rules of ThreadBorderRouterManagementCluster.cpp at 043d5633,
// beside the ported cases of chip's unit tests.

// ThreadBorderRouterManagementCluster.cpp:244, ThreadBorderRouterManagementCluster.cpp:274: a dataset chip's Init refuses (a TLV past the end) is
// INVALID_COMMAND.
func TestManagementRefusesAnUnframedDataset(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	s := newManagement(t, br, tbrm.FeaturePanChange, true, nil)
	bad := []byte{0x03, 0x05, 'a'}
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: bad}); st != contract.StatusInvalidCommand {
		t.Errorf("SetActiveDatasetRequest = %v, want INVALID_COMMAND", st)
	}
	if _, st := invoke(s, tbrm.CmdSetPendingDatasetRequest, tbrm.SetPendingDatasetRequestRequest{PendingDataset: bad}); st != contract.StatusInvalidCommand {
		t.Errorf("SetPendingDatasetRequest = %v, want INVALID_COMMAND", st)
	}
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, "not a request"); st != contract.StatusInvalidCommand {
		t.Errorf("a foreign payload = %v", st)
	}
	if _, st := invoke(s, tbrm.CmdSetPendingDatasetRequest, "not a request"); st != contract.StatusInvalidCommand {
		t.Errorf("a foreign payload = %v", st)
	}
}

// ThreadBorderRouterManagementCluster.cpp:247: a second activation while one waits is BUSY; once the first
// completes the next is accepted.
func TestManagementIsBusyWhileAnActivationWaits(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound, br.deferActivation = true, true
	s := newManagement(t, br, 0, true, nil)
	first := invokeAsync(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset})
	awaitStarted(t, br)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusBusy {
		t.Errorf("second SetActiveDatasetRequest = %v, want BUSY", st)
	}
	br.release <- spec.Errorf(contract.StatusFailure, "attach failed")
	if st := awaitStatus(t, first); st != contract.StatusFailure {
		t.Errorf("first = %v, want the completion's FAILURE", st)
	}
	br.set(func(f *fakeBorderRouter) { f.deferActivation = false })
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusSuccess {
		t.Errorf("third = %v", st)
	}
}

// ThreadBorderRouterManagementCluster.cpp:38-57: a failed activation writes no breadcrumb and answers FAILURE for
// an error that is none of chip's three rejections, whatever it carries.
func TestManagementAnswersTheActivationsStatus(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want contract.Status
	}{
		{errors.New("plain"), contract.StatusFailure},
		{spec.Errorf(contract.StatusResourceExhausted, "carried"), contract.StatusFailure},
		{spec.Errorf(contract.StatusBusy, "carried"), contract.StatusBusy},
	} {
		br := newFake()
		br.notFound, br.activateErr = true, c.err
		bc := &breadcrumbs{}
		s := newManagement(t, br, 0, true, bc)
		crumb := uint64(7)
		if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &crumb}); st != c.want {
			t.Errorf("%v: %v, want %v", c.err, st, c.want)
		}
		if _, called := bc.get(); called {
			t.Errorf("%v: a breadcrumb was written", c.err)
		}
	}
}

// A driver that panics fails its request, and the next one is not BUSY.
func TestManagementAnswersADriverThatPanics(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	br.panics.Store(true)
	s := newManagement(t, br, 0, true, &breadcrumbs{})
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusFailure {
		t.Errorf("the panic is answered %v, want FAILURE", st)
	}
	br.panics.Store(false)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusSuccess {
		t.Errorf("the next request is answered %v, want SUCCESS", st)
	}
}

// A request whose exchange ended is not answered; its activation runs on
// and holds the next one up (IsBusy,
// ThreadBorderRouterManagementCluster.h:191) until it completes, with its
// breadcrumb.
func TestManagementFinishesAnActivationWhoseExchangeEnded(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound, br.deferActivation = true, true
	bc := &breadcrumbs{}
	s := newManagement(t, br, 0, true, bc)
	ctx, cancel := context.WithCancel(caseCtx())
	crumb := uint64(9)
	done := make(chan error, 1)
	go func() {
		_, err := s.MatterInvoke(ctx, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &crumb})
		done <- err
	}()
	awaitStarted(t, br)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("abandoned request = %v", err)
	}
	next := tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, next); st != contract.StatusBusy {
		t.Errorf("next request while the activation runs = %v, want BUSY", st)
	}
	br.release <- nil
	for deadline := time.Now().Add(waitFor); ; runtime.Gosched() {
		if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, next); st == contract.StatusInvalidInState {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the activation never completed")
		}
	}
	if v, called := bc.get(); !called || v != 9 {
		t.Errorf("breadcrumb %d, %v, want 9", v, called)
	}
}

// ThreadBorderRouterManagementCluster.cpp:225-229: a border router that fails to read the dataset fails the
// request, whatever status its error carries.
func TestManagementGetDatasetFailure(t *testing.T) {
	t.Parallel()
	br := newFake()
	s := newManagement(t, br, 0, false, nil)
	br.set(func(f *fakeBorderRouter) { f.datasetErr = spec.Errorf(contract.StatusBusy, "unreachable") })
	if _, st := invoke(s, tbrm.CmdGetActiveDatasetRequest, tbrm.GetActiveDatasetRequestRequest{}); st != contract.StatusFailure {
		t.Errorf("GetActiveDatasetRequest = %v, want FAILURE", st)
	}
}

// Without PanChange SetPendingDatasetRequest is not accepted
// (mSupportsSetPendingDataset, ThreadBorderRouterManagementCluster.cpp:114-117). The
// border router's refusal answers with its status (StatusForDriverError,
// ThreadBorderRouterManagementCluster.cpp:38-57).
func TestManagementSetPendingDataset(t *testing.T) {
	t.Parallel()
	s := newManagement(t, newFake(), 0, false, nil)
	if _, st := invoke(s, tbrm.CmdSetPendingDatasetRequest, tbrm.SetPendingDatasetRequestRequest{PendingDataset: pendingDataset(7)}); st != contract.StatusUnsupportedCommand {
		t.Errorf("without PanChange = %v, want UNSUPPORTED_COMMAND", st)
	}
	br := newFake()
	br.pendingErr = errors.New("409")
	s = newManagement(t, br, tbrm.FeaturePanChange, false, nil)
	if _, st := invoke(s, tbrm.CmdSetPendingDatasetRequest, tbrm.SetPendingDatasetRequestRequest{PendingDataset: pendingDataset(7)}); st != contract.StatusFailure {
		t.Errorf("refused = %v, want FAILURE", st)
	}
}

// ADR 0027's consequence: Refresh reports what moved, the pending
// dataset's Pending Timestamp is PendingDatasetTimestamp, and a
// border router that stops answering reads InterfaceEnabled false and
// null timestamps while the agent id keeps its last value.
func TestManagementRefresh(t *testing.T) {
	t.Parallel()
	br := newFake()
	s := newManagement(t, br, 0, false, nil)
	dirty := watch(s)
	v0 := s.MatterDataVersion()
	br.set(func(f *fakeBorderRouter) { f.pending = pendingDataset(99) })
	mustT(t, s.Refresh(context.Background()))
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrPendingDatasetTimestamp); v != uint64(99) {
		t.Errorf("PendingDatasetTimestamp = %v", v)
	}
	if !dirty.has(uint32(tbrm.AttrPendingDatasetTimestamp)) || s.MatterDataVersion() == v0 {
		t.Error("the change was not reported")
	}
	br.set(func(f *fakeBorderRouter) {
		f.enabledErr, f.datasetErr, f.agentErr = errors.New("down"), errors.New("down"), errors.New("down")
	})
	if err := s.Refresh(context.Background()); err == nil {
		t.Error("Refresh of a silent border router reported no error")
	}
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrInterfaceEnabled); v != false {
		t.Errorf("InterfaceEnabled = %v, want false", v)
	}
	for _, id := range []datatype.AttributeID{tbrm.AttrActiveDatasetTimestamp, tbrm.AttrPendingDatasetTimestamp} {
		if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != nil {
			t.Errorf("attribute 0x%04X = %v, want null", id, v)
		}
	}
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrBorderAgentId); len(v.([]byte)) != threadbr.BorderAgentIDLen {
		t.Error("the agent id was dropped")
	}
	br.set(func(f *fakeBorderRouter) { f.agentErr, f.agentID = nil, make([]byte, 3) })
	if err := s.Refresh(context.Background()); !errors.Is(err, threadbr.ErrBorderAgentID) {
		t.Errorf("Refresh with a short agent id = %v", err)
	}
	br.set(func(f *fakeBorderRouter) { f.name = "" })
	if err := s.Refresh(context.Background()); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("Refresh with an empty name = %v, want the model's 1 to 63", err)
	}
}

// Construction: a border router is required; one that serves no agent id
// or an empty name is refused.
func TestNewManagementRefusals(t *testing.T) {
	t.Parallel()
	if _, err := threadbr.NewManagement(context.Background(), threadbr.ManagementConfig{Version: versiontest.Profile()}); !errors.Is(err, threadbr.ErrNoBorderRouter) {
		t.Errorf("no border router = %v", err)
	}
	br := newFake()
	br.agentErr = errors.New("down")
	if _, err := threadbr.NewManagement(context.Background(), threadbr.ManagementConfig{Version: versiontest.Profile(), BorderRouter: br}); err == nil {
		t.Error("a border router without an agent id was accepted")
	}
	br = newFake()
	br.name = ""
	if _, err := threadbr.NewManagement(context.Background(), threadbr.ManagementConfig{Version: versiontest.Profile(), BorderRouter: br}); err == nil {
		t.Error("an empty name was accepted")
	}
}

// AttachFailSafe wires the fail-safe after construction; the typed Set
// cannot move an attribute the border router holds.
func TestManagementAttachFailSafeAndSet(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	s := newManagement(t, br, 0, false, nil)
	bc := &breadcrumbs{}
	s.AttachFailSafe(func() (datatype.FabricIndex, bool) { return 1, true }, bc.set)
	crumb := uint64(3)
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset, Breadcrumb: &crumb}); st != contract.StatusSuccess {
		t.Errorf("SetActiveDatasetRequest = %v", st)
	}
	if v, _ := bc.get(); v != 3 {
		t.Errorf("breadcrumb %d", v)
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{tbrm.AttrBorderRouterName: "MockBR"}); err != nil {
		t.Errorf("Set of the served name = %v", err)
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{tbrm.AttrBorderRouterName: "Other"}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set of another name = %v, want ErrNotHeld", err)
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{tbrm.AttrBorderAgentId: []byte{1}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set of another agent id = %v, want ErrNotHeld", err)
	}
	if err := s.SetAttributes(context.Background(), specbase.Values{tbrm.AttrThreadVersion: []byte{1}}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set of bytes for a number = %v, want ErrNotHeld", err)
	}
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tbrm.AttrBorderRouterName, "x"); statusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("a controller's write = %v, want UNSUPPORTED_WRITE", err)
	}
}

// TestManagementCloseEndsARunningActivation: an activation whose request
// was abandoned runs on under the server's own context; MatterClose
// cancels the port's SetActiveDataset, waits for it, and the server
// takes the next activation after its next MatterStart.
func TestManagementCloseEndsARunningActivation(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound, br.deferActivation = true, true
	s := newManagement(t, br, 0, true, &breadcrumbs{})
	if err := s.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(caseCtx())
	done := make(chan error, 1)
	go func() {
		_, err := s.MatterInvoke(ctx, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset})
		done <- err
	}()
	awaitStarted(t, br)
	cancel()
	<-done
	closeCtx, cancelClose := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelClose()
	if err := s.MatterClose(closeCtx); err != nil {
		t.Fatalf("MatterClose: %v, want the activation ended and waited for", err)
	}
	br.set(func(f *fakeBorderRouter) { f.deferActivation = false })
	// Closed until the next MatterStart: a request starts no activation
	// no Close would wait for, and is not BUSY.
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusFailure {
		t.Errorf("request after MatterClose, before MatterStart = %v, want FAILURE", st)
	}
	if err := s.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}); st != contract.StatusSuccess {
		t.Errorf("next request after MatterStart = %v, want accepted", st)
	}
}

// TestManagementEndsARevertThatPanics: a border router that panics when the fail-safe's
// expiry has it take an activation back leaves the next request served, not BUSY.
func TestManagementEndsARevertThatPanics(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	s := newManagement(t, br, 0, true, nil)
	next := tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, next); st != contract.StatusSuccess {
		t.Fatalf("SetActiveDatasetRequest = %v", st)
	}
	br.revertPanics.Store(true)
	func() {
		defer func() { _ = recover() }()
		s.OnFailSafeExpired(context.Background(), 0)
	}()
	br.set(func(f *fakeBorderRouter) { f.active, f.notFound = nil, true })
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, next); st != contract.StatusSuccess {
		t.Errorf("the next request is answered %v, want SUCCESS", st)
	}
}

// TestManagementAnswersAnActivationWhoseReadPanics: a border router that panics when its
// datasets are read after an activation costs that read alone. The request is answered
// for what the activation did, the process goes on and the next request is not BUSY.
func TestManagementAnswersAnActivationWhoseReadPanics(t *testing.T) {
	t.Parallel()
	br := newFake()
	br.notFound = true
	br.readPanics.Store(true)
	s := newManagement(t, br, 0, true, nil)
	next := tbrm.SetActiveDatasetRequestRequest{ActiveDataset: chipDataset}
	ctx, cancel := context.WithTimeout(caseCtx(), 10*time.Second)
	defer cancel()
	if _, err := s.MatterInvoke(ctx, tbrm.CmdSetActiveDatasetRequest, next); err != nil {
		t.Errorf("SetActiveDatasetRequest = %v, want the activation's SUCCESS", err)
	}
	br.readPanics.Store(false)
	br.set(func(f *fakeBorderRouter) { f.active, f.notFound = nil, true })
	if _, st := invoke(s, tbrm.CmdSetActiveDatasetRequest, next); st != contract.StatusSuccess {
		t.Errorf("the next request is answered %v, want SUCCESS", st)
	}
}
