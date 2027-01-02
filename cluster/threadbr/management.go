// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/thread-border-router-management-server/ThreadBorderRouterManagementCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package threadbr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/caseauth"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/thread"
)

// The dataset commands and their fail-safe have the behaviour of connectedhomeip's ThreadBorderRouterManagementCluster.cpp.

// ThreadBorderRouterManagement (0x0452) after connectedhomeip's
// ThreadBorderRouterManagementCluster.cpp at 043d5633; the port after
// src/include/platform/ThreadBorderRouterDriver.h there.

// BorderAgentIDLen is chip's kBorderAgentIdLength.
const BorderAgentIDLen = 16

var (
	// ErrNoBorderRouter is a configuration without a [tbrm.BorderRouter].
	ErrNoBorderRouter = errors.New("threadbr: no border router")
	// ErrBorderAgentID is a border agent id that is not
	// [BorderAgentIDLen] bytes.
	ErrBorderAgentID = errors.New("threadbr: the border agent id is not 16 bytes")
)

// ManagementConfig carries the ThreadBorderRouterManagement server's
// construction parameters.
type ManagementConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// BorderRouter is the border router the server manages; required.
	BorderRouter tbrm.BorderRouter
	// Features is the FeatureMap selection: FeaturePanChange serves
	// SetPendingDatasetRequest
	// (ThreadBorderRouterManagementCluster.cpp:114-117).
	Features tbrm.Feature
	// Logger receives what chip logs and the refreshes that fail; slog.Default
	// when nil. A dataset is never logged.
	Logger *slog.Logger
}

// operationKind is what an [operation] does.
type operationKind uint8

const (
	opSetActive operationKind = iota
	opSetPending
	opRevert
)

// operation is the border router's work in hand, chip's mOp: a
// SetActiveDatasetRequest, a SetPendingDatasetRequest or the revert of an
// uncommitted dataset. One runs at a time.
type operation struct {
	kind operationKind
	// breadcrumb is what a successful activation writes, nil for none.
	breadcrumb *uint64
	// wroteMarker: this activation marked the dataset uncommitted; false
	// when an earlier one had.
	wroteMarker bool
	// cancel ends the port's call; result takes the request's status.
	cancel context.CancelFunc
	result chan contract.Status
}

// ManagementServer implements [contract.ClusterServer] for
// ThreadBorderRouterManagement: the four commands with chip's checks and
// status codes, the six attributes read from the [tbrm.BorderRouter]. The
// node wires the fail-safe ([ManagementServer.AttachFailSafe],
// [ManagementServer.OnFailSafeExpired],
// [ManagementServer.OnCommissioningComplete]).
type ManagementServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, write veto and
	// SetAttributes over srv.
	specserver.SelfHeld

	srv    *specserver.Server
	br     tbrm.BorderRouter
	logger *slog.Logger

	// mu guards failSafe, setBreadcrumb, op, opGen and uncommitted.
	mu            sync.Mutex
	failSafe      func() (datatype.FabricIndex, bool)
	setBreadcrumb func(uint64)
	// op is the operation in flight, nil for none; opGen counts the
	// starts and the ends.
	op    *operation
	opGen uint64
	// uncommitted marks the active dataset as set by a
	// SetActiveDatasetRequest no CommissioningComplete committed: what the
	// fail-safe's expiry reverts. chip persists its marker and reverts at
	// start-up too (Startup,
	// ThreadBorderRouterManagementCluster.cpp:153-162); this one is in
	// memory.
	uncommitted bool

	// life owns the operations' goroutines: MatterClose cancels the
	// port's call and waits for it.
	life serverlife.Life
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*ManagementServer)(nil)
	_ contract.ClusterDataVersion      = (*ManagementServer)(nil)
	_ contract.AttributeChangeNotifier = (*ManagementServer)(nil)
	_ contract.Lifecycle               = (*ManagementServer)(nil)
	_ specserver.AttributeSetter       = (*ManagementServer)(nil)
)

// MatterStart implements [contract.Lifecycle]: it arms the server's own
// context, which the border router's work runs under when the request that
// started it is gone.
func (s *ManagementServer) MatterStart(context.Context) error {
	s.life.Start()
	return nil
}

// MatterClose implements [contract.Lifecycle]: it cancels the port's
// SetActiveDataset or SetPendingDataset in flight — the request is then
// answered as the port's error is — and waits for it until ctx is done, and the
// store's quieter attributes drop a held report
// ([specserver.Server.MatterClose]).
func (s *ManagementServer) MatterClose(ctx context.Context) error {
	return errors.Join(s.life.Close(ctx), s.srv.MatterClose(ctx))
}

// NewManagement builds the ThreadBorderRouterManagement server over
// cfg.BorderRouter and reads the border router once: its name, a border
// agent id of [BorderAgentIDLen] bytes and its Thread version must be
// served ([ErrBorderAgentID], or the port's error), the interface state
// and the two dataset timestamps are read as [ManagementServer.Refresh]
// reads them. The FeatureMap is the selection; the attribute list the
// mandatory set.
func NewManagement(ctx context.Context, cfg ManagementConfig) (*ManagementServer, error) {
	if err := versiondef.Check(cfg.Version, "threadbr.ManagementConfig"); err != nil {
		return nil, err
	}
	if cfg.BorderRouter == nil {
		return nil, ErrNoBorderRouter
	}
	s := &ManagementServer{
		br: cfg.BorderRouter, logger: cfg.Logger,
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	initial, err := s.read(ctx, true)
	if err != nil {
		return nil, err
	}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		tbrm.CmdGetActiveDatasetRequest:  s.getDataset(false),
		tbrm.CmdGetPendingDatasetRequest: s.getDataset(true),
		tbrm.CmdSetActiveDatasetRequest:  s.setActiveDataset,
	}
	if cfg.Features&tbrm.FeaturePanChange != 0 {
		handlers[tbrm.CmdSetPendingDatasetRequest] = s.setPendingDataset
	}
	srv, err := specserver.New(tbrm.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{
		Initial:  initial,
		Handlers: handlers,
	})
	if err != nil {
		return nil, fmt.Errorf("threadbr: %w", err)
	}
	s.Elements, s.SelfHeld, s.srv = srv.Elements, specserver.NewSelfHeld(srv), srv
	return s, nil
}

// BorderRouter is the border router the server manages; the
// ThreadNetworkDiagnostics and NetworkCommissioning servers of the same
// border router read it too (ADR 0027 decision 3).
func (s *ManagementServer) BorderRouter() tbrm.BorderRouter { return s.br }

// AttachFailSafe wires the node's fail-safe: whether it is armed and for
// which fabric, and the Breadcrumb an activation writes. The node calls it as
// the endpoint joins its topology; it is the one way in, and until it the
// fail-safe reads as disarmed and no Breadcrumb is written.
// SetActiveDatasetRequest needs the fail-safe armed for the accessing fabric
// (ThreadBorderRouterManagementCluster.cpp:242).
func (s *ManagementServer) AttachFailSafe(failSafe func() (datatype.FabricIndex, bool), setBreadcrumb func(uint64)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failSafe, s.setBreadcrumb = failSafe, setBreadcrumb
}

// read is the attribute values the border router serves now. strict, at construction, fails on a name, agent id or version
// the border router does not serve; otherwise those are left out (the
// last value read stays) and the errors returned with the rest.
func (s *ManagementServer) read(ctx context.Context, strict bool) (map[datatype.AttributeID]any, error) {
	values := map[datatype.AttributeID]any{}
	var errs []error
	values[tbrm.AttrBorderRouterName] = s.br.BorderRouterName(ctx)
	switch id, err := s.br.BorderAgentID(ctx); {
	case err != nil:
		errs = append(errs, fmt.Errorf("threadbr: BorderAgentID: %w", err))
	case len(id) != BorderAgentIDLen:
		errs = append(errs, fmt.Errorf("%w: %d bytes", ErrBorderAgentID, len(id)))
	default:
		values[tbrm.AttrBorderAgentId] = slices.Clone(id)
	}
	if v, err := s.br.ThreadVersion(ctx); err != nil {
		errs = append(errs, fmt.Errorf("threadbr: ThreadVersion: %w", err))
	} else {
		values[tbrm.AttrThreadVersion] = v
	}
	if strict && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	// A border router that does not answer has its interface down
	// (ADR 0027, Consequences).
	enabled, err := s.br.InterfaceEnabled(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("threadbr: InterfaceEnabled: %w", err))
	}
	values[tbrm.AttrInterfaceEnabled] = enabled && err == nil
	values[tbrm.AttrActiveDatasetTimestamp] = s.timestamp(ctx, false)
	values[tbrm.AttrPendingDatasetTimestamp] = s.timestamp(ctx, true)
	return values, errors.Join(errs...)
}

// timestamp is ActiveDatasetTimestamp or PendingDatasetTimestamp: nil for
// null when there is no such dataset, the border router does not answer or
// the active one is hidden ([ManagementServer.hidesActive]), else the
// dataset's Active, respectively Pending Timestamp, 0 for a dataset that
// carries none.
func (s *ManagementServer) timestamp(ctx context.Context, pending bool) any {
	if !pending && s.hidesActive() {
		return nil
	}
	view, present, err := s.dataset(ctx, pending)
	if err != nil || !present {
		return nil
	}
	read := view.ActiveTimestamp
	if pending {
		read = view.PendingTimestamp
	}
	ts, err := read()
	if err != nil {
		return uint64(0)
	}
	return ts
}

// dataset reads the border router's active or pending dataset; present is
// false when it has none. A dataset that does not frame could not be read.
func (s *ManagementServer) dataset(ctx context.Context, pending bool) (view thread.DatasetView, present bool, err error) {
	ds, err := s.br.Dataset(ctx, pending)
	if err != nil || len(ds) == 0 {
		return thread.DatasetView{}, false, err
	}
	view, err = thread.NewDatasetView(ds)
	return view, err == nil, err
}

// hidesActive reports whether the active dataset is hidden from readers:
// while an activation runs, whose dataset the border router may hold
// before it attached, and while a revert removes one (HidesActiveDataset,
// ThreadBorderRouterManagementCluster.h:190).
func (s *ManagementServer) hidesActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.op != nil && s.op.kind != opSetPending
}

// Refresh reads the border router again and reports what moved. A value
// it does not serve keeps the last one read and its error is returned; a
// border router that does not answer reads InterfaceEnabled false and
// both timestamps null. The host schedules it (chip's driver pushes its
// own changes).
func (s *ManagementServer) Refresh(ctx context.Context) error {
	values, err := s.read(ctx, false)
	if setErr := s.srv.SetAttributes(ctx, specbase.Values(values)); setErr != nil {
		return errors.Join(err, setErr)
	}
	return err
}

// refreshAfter refreshes after a command changed the border router; a
// failure is logged, the command's answer stands.
func (s *ManagementServer) refreshAfter(ctx context.Context) {
	if err := s.Refresh(context.WithoutCancel(ctx)); err != nil {
		s.logger.WarnContext(ctx, "threadbr.management.refresh_failed", slog.Any("err", err))
	}
}

// failSafeArmedFor reports whether the node's fail-safe is armed for the
// accessing fabric of ctx. Mirrors chip
// ThreadBorderRouterManagementCluster.cpp:242 at 043d5633
// (`mFailSafeContext.IsFailSafeArmed(ctx->GetAccessingFabricIndex())`).
func (s *ManagementServer) failSafeArmedFor(ctx context.Context) bool {
	s.mu.Lock()
	failSafe := s.failSafe
	s.mu.Unlock()
	return core.FailSafeArmedFor(failSafe, contract.SubjectOf(ctx))
}

// driverStatus is the status a command answers for the port's error
// (StatusForDriverError, ThreadBorderRouterManagementCluster.cpp:38-57):
// Success for nil, and of the statuses an error can carry (a host's
// contract.StatusError or an im.StatusCodeError, [specserver.StatusOf])
// INVALID_COMMAND for a dataset the border router does not accept,
// INVALID_IN_STATE for one it cannot take in its state and BUSY for one it
// cannot take now; FAILURE for every other error. The three say that the
// border router changed nothing.
func driverStatus(err error) (status contract.Status, rejected bool) {
	if err == nil {
		return contract.StatusSuccess, false
	}
	switch status := specserver.StatusOf(err); status {
	case contract.StatusInvalidCommand, contract.StatusInvalidInState, contract.StatusBusy:
		return status, true
	default:
		return contract.StatusFailure, false
	}
}

// answer is a command's error for status, nil for Success.
func answer(status contract.Status, format string, args ...any) error {
	if status == contract.StatusSuccess {
		return nil
	}
	return spec.Errorf(status, format, args...)
}

// getDataset is GetActiveDatasetRequest and GetPendingDatasetRequest
// (ThreadBorderRouterManagementCluster.cpp:215-236): a session that is not
// CASE is UNSUPPORTED_ACCESS (InvokeCommand, :182-185); the border router's
// dataset, the empty one when it has none and for an active one that is
// hidden, FAILURE when it cannot be read.
func (s *ManagementServer) getDataset(pending bool) specserver.CommandHandler {
	return func(ctx context.Context, _ any) (any, error) {
		if !isCASE(ctx) {
			return nil, spec.Errorf(contract.StatusUnsupportedAccess, "threadbr: the dataset needs a CASE session")
		}
		if !pending && s.hidesActive() {
			return tbrm.DatasetResponse{Dataset: []byte{}}, nil
		}
		ds, err := s.br.Dataset(ctx, pending)
		if err != nil {
			return nil, spec.Errorf(contract.StatusFailure, "threadbr: Dataset: %w", err)
		}
		if ds == nil {
			ds = []byte{}
		}
		return tbrm.DatasetResponse{Dataset: slices.Clone(ds)}, nil
	}
}

// claim starts op unless refuse refuses it, given whether the border router
// has an active dataset a reader sees and whether it is busy — an operation
// runs or its active dataset cannot be read (IsBusy,
// ThreadBorderRouterManagementCluster.h:191). The border router is read
// without the lock; an operation that started or ended meanwhile makes the
// reading stale, and it is taken again. It returns the context the port's
// call runs under.
func (s *ManagementServer) claim(ctx context.Context, op *operation, refuse func(configured, busy bool) error) (context.Context, error) {
	for {
		s.mu.Lock()
		gen := s.opGen
		s.mu.Unlock()
		_, present, err := s.dataset(ctx, false)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.mu.Lock()
		if s.opGen != gen {
			s.mu.Unlock()
			continue
		}
		hidden := s.op != nil && s.op.kind != opSetPending
		if err := refuse(present && !hidden, s.op != nil || err != nil); err != nil {
			s.mu.Unlock()
			return nil, err
		}
		run, cancel := s.life.Detach(ctx)
		op.cancel, op.result = cancel, make(chan contract.Status, 1)
		if op.kind == opSetActive {
			op.wroteMarker, s.uncommitted = !s.uncommitted, true
		}
		s.op = op
		s.opGen++
		s.mu.Unlock()
		return run, nil
	}
}

// run calls the port for op, waits for the answer and returns it. A request
// whose exchange ends is answered nothing; the operation runs on, and other
// requests are BUSY until it is over.
func (s *ManagementServer) run(ctx, run context.Context, op *operation, call func(ctx context.Context) error) (contract.Status, error) {
	if err := s.life.Go(func() {
		defer op.cancel()
		err := errDriverPanicked
		observe.Contain(s.logger, "threadbr.management.panic", "driver", func() { err = call(run) })
		s.complete(run, op, err)
	}); err != nil {
		// A server closed meanwhile (MatterClose) starts nothing: the
		// request is answered as one Close cancelled.
		op.cancel()
		s.complete(run, op, err)
	}
	select {
	case status := <-op.result:
		return status, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// errDriverPanicked is the answer of a port that panicked instead of
// returning: the request fails and the next one is not BUSY.
var errDriverPanicked = errors.New("threadbr: the border router's driver panicked")

// setActiveDataset is SetActiveDatasetRequest (HandleSetActiveDataset,
// ThreadBorderRouterManagementCluster.cpp:239-266), its answers in chip's
// order: a session that is not CASE is UNSUPPORTED_ACCESS (:182-185), a
// disarmed fail-safe FAILSAFE_REQUIRED (:242), a dataset that does not frame
// or is not complete INVALID_COMMAND, a configured active dataset
// INVALID_IN_STATE, an operation in flight or an active dataset that cannot
// be read BUSY. Otherwise the dataset is marked uncommitted and the border
// router activates it; the request is answered when that completes
// ([ManagementServer.complete]) or the fail-safe expires (TIMEOUT,
// [ManagementServer.OnFailSafeExpired]).
func (s *ManagementServer) setActiveDataset(ctx context.Context, fields any) (any, error) {
	if !isCASE(ctx) {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "threadbr: SetActiveDatasetRequest needs a CASE session")
	}
	req, ok := specserver.RequestOf[tbrm.SetActiveDatasetRequestRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetActiveDatasetRequest payload")
	}
	if !s.failSafeArmedFor(ctx) {
		return nil, spec.Errorf(contract.StatusFailsafeRequired, "threadbr: SetActiveDatasetRequest needs the accessing fabric's armed fail-safe")
	}
	if view, err := thread.NewDatasetView(req.ActiveDataset); err != nil || !view.IsComplete() {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetActiveDatasetRequest: not a complete operational dataset")
	}
	op := &operation{kind: opSetActive, breadcrumb: req.Breadcrumb}
	run, err := s.claim(ctx, op, func(configured, busy bool) error {
		switch {
		case configured:
			return spec.Errorf(contract.StatusInvalidInState, "threadbr: an active dataset is configured; use SetPendingDatasetRequest")
		case busy:
			return spec.Errorf(contract.StatusBusy, "threadbr: the border router is busy")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	dataset := slices.Clone(req.ActiveDataset)
	status, err := s.run(ctx, run, op, func(ctx context.Context) error { return s.br.SetActiveDataset(ctx, dataset) })
	if err != nil {
		return nil, err
	}
	return nil, answer(status, "threadbr: SetActiveDatasetRequest: %s", status)
}

// complete ends op with the port's err (OnSetActiveDone, OnSetPendingDone);
// one the fail-safe's expiry took over is ignored. What an activation
// leaves behind depends on its end: on success the breadcrumb, on a refusal
// that changed nothing the mark as it was before, and on every other
// failure the mark it set, so that the fail-safe's expiry reverts whatever
// the border router took over. The attributes are read again before the
// request is answered.
func (s *ManagementServer) complete(ctx context.Context, op *operation, err error) {
	status, rejected := driverStatus(err)
	s.mu.Lock()
	if s.op != op {
		s.mu.Unlock()
		return
	}
	s.op = nil
	s.opGen++
	if rejected && op.wroteMarker {
		s.uncommitted = false
	}
	setBreadcrumb := s.setBreadcrumb
	s.mu.Unlock()
	if err == nil && op.breadcrumb != nil && setBreadcrumb != nil {
		setBreadcrumb(*op.breadcrumb)
	}
	if err != nil {
		s.logger.InfoContext(ctx, "threadbr.management.dataset_not_set", slog.Any("err", err))
	}
	s.refreshAfter(ctx)
	op.result <- status
}

// OnFailSafeExpired is the kFailSafeTimerExpired event
// (ThreadBorderRouterManagementCluster.cpp:381-404). It acts only while a
// dataset is uncommitted and no revert runs yet: the operation in flight is
// cancelled and its completion ignored, its request answered TIMEOUT for an
// activation and FAILURE for a SetPendingDatasetRequest, and the border
// router reverts the activation. A revert that fails is logged and not
// retried.
func (s *ManagementServer) OnFailSafeExpired(ctx context.Context, _ datatype.FabricIndex) {
	s.mu.Lock()
	if !s.uncommitted || s.op != nil && s.op.kind == opRevert {
		s.mu.Unlock()
		return
	}
	ended, revert := s.op, &operation{kind: opRevert}
	s.op = revert
	s.opGen++
	s.mu.Unlock()
	if ended != nil {
		ended.cancel()
		status := contract.StatusTimeout
		if ended.kind == opSetPending {
			status = contract.StatusFailure
		}
		ended.result <- status
	}
	if err := s.srv.SetAttributes(ctx, specbase.Values{tbrm.AttrActiveDatasetTimestamp: nil}); err != nil {
		s.logger.WarnContext(ctx, "threadbr.management.refresh_failed", slog.Any("err", err))
	}
	err := errDriverPanicked
	observe.Contain(s.logger, "threadbr.management.panic", "revert", func() { err = s.br.RevertActiveDataset(ctx) })
	if err != nil {
		s.logger.WarnContext(ctx, "threadbr.management.revert_failed", slog.Any("err", err))
	}
	s.mu.Lock()
	s.op, s.uncommitted = nil, false
	s.opGen++
	s.mu.Unlock()
	s.refreshAfter(ctx)
}

// OnCommissioningComplete is the kCommissioningComplete event
// (ThreadBorderRouterManagementCluster.cpp:406-413): the border router
// commits an uncommitted active dataset; a failure is logged. It does nothing
// during a revert, which takes that dataset away.
func (s *ManagementServer) OnCommissioningComplete(ctx context.Context, _ datatype.FabricIndex) {
	s.mu.Lock()
	if !s.uncommitted || s.op != nil && s.op.kind == opRevert {
		s.mu.Unlock()
		return
	}
	s.uncommitted = false
	s.mu.Unlock()
	if err := s.br.CommitActiveDataset(ctx); err != nil {
		s.logger.WarnContext(ctx, "threadbr.management.commit_failed", slog.Any("err", err))
	}
}

// setPendingDataset is SetPendingDatasetRequest (HandleSetPendingDataset,
// ThreadBorderRouterManagementCluster.cpp:268-290), its answers in chip's
// order: a session that is not CASE is UNSUPPORTED_ACCESS (:182-185), a
// dataset that does not frame, is not complete or lacks the Pending Timestamp
// or the Delay Timer INVALID_COMMAND, an operation in flight or an active
// dataset that cannot be read BUSY, a border router without an active dataset
// INVALID_IN_STATE; the border router's answer otherwise ([driverStatus]).
// The server registers it only with PanChange (:114-117).
func (s *ManagementServer) setPendingDataset(ctx context.Context, fields any) (any, error) {
	if !isCASE(ctx) {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "threadbr: SetPendingDatasetRequest needs a CASE session")
	}
	req, ok := specserver.RequestOf[tbrm.SetPendingDatasetRequestRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetPendingDatasetRequest payload")
	}
	if !validPending(req.PendingDataset) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetPendingDatasetRequest: not a complete pending dataset")
	}
	op := &operation{kind: opSetPending}
	run, err := s.claim(ctx, op, func(configured, busy bool) error {
		switch {
		case busy:
			return spec.Errorf(contract.StatusBusy, "threadbr: the border router is busy")
		case !configured:
			return spec.Errorf(contract.StatusInvalidInState, "threadbr: no active dataset is configured; use SetActiveDatasetRequest")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	dataset := slices.Clone(req.PendingDataset)
	status, err := s.run(ctx, run, op, func(ctx context.Context) error { return s.br.SetPendingDataset(ctx, dataset) })
	if err != nil {
		return nil, err
	}
	return nil, answer(status, "threadbr: SetPendingDatasetRequest: %s", status)
}

// validPending reports whether blob is a complete dataset with a Pending
// Timestamp and a Delay Timer.
func validPending(blob []byte) bool {
	view, err := thread.NewDatasetView(blob)
	if err != nil || !view.IsComplete() {
		return false
	}
	_, tsErr := view.PendingTimestamp()
	_, delayErr := view.DelayTimer()
	return tsErr == nil && delayErr == nil
}

// isCASE reports whether a request arrived over a CASE session: chip's check
// of the subject's AuthMode (ThreadBorderRouterManagementCluster.cpp:182),
// the module's one rule ([caseauth.IsCASE]).
func isCASE(ctx context.Context) bool { return caseauth.IsCASE(ctx) }

// SetAttributes implements [specserver.AttributeSetter]: every attribute is the
// border router's ([specserver.ErrNotHeld] for a value other than the one
// served); [ManagementServer.Refresh] reads them again.
func (s *ManagementServer) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		cur, _ := s.srv.Value(id)
		if !sameValue(cur, values[id]) {
			return fmt.Errorf("%w: threadbr: attribute 0x%04X follows the border router (Refresh)", specserver.ErrNotHeld, id)
		}
	}
	return nil
}

// sameValue compares a stored value with a host's: nil, bytes or a
// comparable scalar.
func sameValue(a, b any) bool {
	if ab, ok := a.([]byte); ok {
		bb, ok := b.([]byte)
		return ok && bytes.Equal(ab, bb)
	}
	if _, ok := b.([]byte); ok {
		return false
	}
	return a == b
}

// --- plumbing -------------------------------------------------------------

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *ManagementServer) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier].
//
// cb gets the context of the change, without its cancellation.
func (s *ManagementServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *ManagementServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead implements [contract.ClusterServer].
func (s *ManagementServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite implements [contract.ClusterServer]: every attribute is
// read-only, which the definition answers.
//
// It names the attributes the generated server's write changed.
func (s *ManagementServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke implements [contract.ClusterServer]: a host's handler
// first ([specserver.SelfHeld.Handle]), then the server's own.
func (s *ManagementServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// MatterDescribe implements [contract.ClusterServer].
func (s *ManagementServer) MatterDescribe() contract.ClusterDescription {
	return s.srv.MatterDescribe()
}

// The host methods the typed server's Host returns.
var _ tbrm.Host = (*ManagementServer)(nil)
