// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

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
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/thread"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/thread-border-router-management-server/ThreadBorderRouterManagementCluster.cpp: the dataset commands and their fail-safe.

// ThreadBorderRouterManagement (0x0452) after connectedhomeip
// src/app/clusters/thread-border-router-management-server/
// ThreadBorderRouterManagementCluster.cpp at 6170af84, cited below by
// line; the port after ThreadBorderRouterManagementDelegate.h there.

// BorderAgentIDLen is kBorderAgentIdLength
// (ThreadBorderRouterManagementDelegate.h:31).
const BorderAgentIDLen = 16

var (
	// ErrNoBorderRouter is a configuration without a [tbrm.BorderRouter].
	ErrNoBorderRouter = errors.New("threadbr: no border router")
	// ErrBorderAgentID is a border agent id that is not
	// [BorderAgentIDLen] bytes: chip's CHIP_ERROR_READ_FAILED
	// (ThreadBorderRouterManagementCluster.cpp:51-54).
	ErrBorderAgentID = errors.New("threadbr: the border agent id is not 16 bytes")
)

// ManagementConfig carries the ThreadBorderRouterManagement server's
// construction parameters.
type ManagementConfig struct {
	// BorderRouter is the border router the server manages; required.
	BorderRouter tbrm.BorderRouter
	// Features is the FeatureMap selection: FeaturePanChange serves
	// SetPendingDatasetRequest (chip reads GetPanChangeSupported,
	// :122-125, :253-256).
	Features tbrm.Feature
	// Logger receives what chip logs (LogErrorOnFailure, :321) and the
	// refreshes that fail; slog.Default when nil. A dataset is never
	// logged.
	Logger *slog.Logger
}

// activation is a SetActiveDatasetRequest whose answer waits for the
// border router: chip's mAsyncCommandHandle, mBreadcrumb and the sequence
// number it was given (:237-243). result is nil once the request's
// exchange is gone (the handle no longer resolves, :281-284).
type activation struct {
	seq        uint32
	breadcrumb *uint64
	result     chan contract.Status
}

// ManagementServer implements [contract.ClusterServer] for
// ThreadBorderRouterManagement: the four commands with chip's checks and
// status codes, the six attributes read from the [tbrm.BorderRouter]. The
// node wires the fail-safe ([ManagementServer.AttachFailSafe],
// [ManagementServer.OnFailSafeExpired],
// [ManagementServer.OnCommissioningComplete]), chip's
// FailSafeContext, BreadCrumbTracker and platform events (:117-136).
type ManagementServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, write veto and
	// SetAttributes over srv.
	specserver.SelfHeld

	srv       *specserver.Server
	br        tbrm.BorderRouter
	panChange bool
	logger    *slog.Logger

	// mu guards failSafe, setBreadcrumb, seq, pending and running.
	mu            sync.Mutex
	failSafe      func() (datatype.FabricIndex, bool)
	setBreadcrumb func(uint64)
	// seq is mSetActiveDatasetSequenceNumber (:239, :306).
	seq uint32
	// pending is the activation whose request waits for its answer.
	pending *activation
	// running cancels the port's SetActiveDataset of the latest
	// activation; the fail-safe's expiry ends it.
	running context.CancelFunc

	// life owns the activations' goroutines: MatterClose cancels the
	// port's SetActiveDataset and waits for it (review #14).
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
// context, which an activation's SetActiveDataset runs under once the
// request that started it is answered.
func (s *ManagementServer) MatterStart(context.Context) error {
	s.life.Start()
	return nil
}

// MatterClose implements [contract.Lifecycle]: it cancels the port's
// SetActiveDataset of a running activation — its completion then answers
// as the port's error does — and waits for it until ctx is done, and the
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
// reads them. The FeatureMap is the selection (:122-125); the attribute
// list the mandatory set (:86-91).
func NewManagement(ctx context.Context, cfg ManagementConfig) (*ManagementServer, error) {
	if cfg.BorderRouter == nil {
		return nil, ErrNoBorderRouter
	}
	s := &ManagementServer{
		br: cfg.BorderRouter, panChange: cfg.Features&tbrm.FeaturePanChange != 0, logger: cfg.Logger,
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
	if s.panChange {
		handlers[tbrm.CmdSetPendingDatasetRequest] = s.setPendingDataset
	}
	srv, err := specserver.New(tbrm.Definition, specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{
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
// which fabric (FailSafeContext::IsFailSafeArmed(accessingFabricIndex),
// :212) and the Breadcrumb an activation writes
// (BreadCrumbTracker::SetBreadCrumb, :288). The node calls it as the
// endpoint joins its topology; it is the one way in, and until it the
// fail-safe reads as disarmed and no Breadcrumb is written.
// SetActiveDatasetRequest needs the fail-safe armed for the accessing
// fabric (:212-215).
func (s *ManagementServer) AttachFailSafe(failSafe func() (datatype.FabricIndex, bool), setBreadcrumb func(uint64)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failSafe, s.setBreadcrumb = failSafe, setBreadcrumb
}

// read is the attribute values the border router serves now (ReadAttribute,
// :32-84). strict, at construction, fails on a name, agent id or version
// the border router does not serve; otherwise those are left out (the
// last value read stays) and the errors returned with the rest.
func (s *ManagementServer) read(ctx context.Context, strict bool) (map[datatype.AttributeID]any, error) {
	values := map[datatype.AttributeID]any{}
	var errs []error
	values[tbrm.AttrBorderRouterName] = s.br.BorderRouterName(ctx) // :41-46
	switch id, err := s.br.BorderAgentID(ctx); {                   // :47-56
	case err != nil:
		errs = append(errs, fmt.Errorf("threadbr: BorderAgentID: %w", err))
	case len(id) != BorderAgentIDLen:
		errs = append(errs, fmt.Errorf("%w: %d bytes", ErrBorderAgentID, len(id)))
	default:
		values[tbrm.AttrBorderAgentId] = slices.Clone(id)
	}
	if v, err := s.br.ThreadVersion(ctx); err != nil { // :57-58
		errs = append(errs, fmt.Errorf("threadbr: ThreadVersion: %w", err))
	} else {
		values[tbrm.AttrThreadVersion] = v
	}
	if strict && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	// A border router that does not answer has its interface down
	// (ADR 0027, Consequences).
	enabled, err := s.br.InterfaceEnabled(ctx) // :59-60
	if err != nil {
		errs = append(errs, fmt.Errorf("threadbr: InterfaceEnabled: %w", err))
	}
	values[tbrm.AttrInterfaceEnabled] = enabled && err == nil
	values[tbrm.AttrActiveDatasetTimestamp] = s.timestamp(ctx, false) // :61-70
	values[tbrm.AttrPendingDatasetTimestamp] = s.timestamp(ctx, true) // :71-80
	return values, errors.Join(errs...)
}

// timestamp is the Active Timestamp sub-TLV of the active or the pending
// dataset (both read GetActiveTimestamp, :65, :75), nil for null when
// there is no dataset, no timestamp, or the border router does not
// answer.
func (s *ManagementServer) timestamp(ctx context.Context, pending bool) any {
	ds, err := s.br.Dataset(ctx, pending)
	if err != nil || ds == nil {
		return nil
	}
	ts, ok := activeTimestamp(ds)
	if !ok {
		return nil
	}
	return ts
}

// activeTimestamp reads a dataset's Active Timestamp as chip's
// OperationalDataset does: framed (Init), then GetActiveTimestamp
// (src/lib/support/ThreadOperationalDataset.cpp:166-200).
func activeTimestamp(ds []byte) (uint64, bool) {
	view, err := thread.NewDatasetView(ds)
	if err != nil {
		return 0, false
	}
	ts, err := view.ActiveTimestamp()
	return ts, err == nil
}

// Refresh reads the border router again and reports what moved. A value
// it does not serve keeps the last one read and its error is returned; a
// border router that does not answer reads InterfaceEnabled false and
// both timestamps null. The host schedules it (chip's delegate reports
// its own changes through AttributeChangeCallback, Delegate.h:48-55).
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
// ThreadBorderRouterManagementCluster.cpp:212 at 6170af84
// (`mFailSafeContext.IsFailSafeArmed(ctx->GetAccessingFabricIndex())`).
func (s *ManagementServer) failSafeArmedFor(ctx context.Context) bool {
	s.mu.Lock()
	failSafe := s.failSafe
	s.mu.Unlock()
	return core.FailSafeArmedFor(failSafe, contract.SubjectOf(ctx))
}

// statusOf is chip's StatusIB(error).mStatus for a port's error: Success
// for nil, the IM status an error carries (a host's contract.StatusError
// or an im.StatusCodeError, [specserver.StatusOf]), FAILURE otherwise.
func statusOf(err error) contract.Status { return specserver.StatusOf(err) }

// answer is a command's error for status, nil for Success.
func answer(status contract.Status, format string, args ...any) error {
	if status == contract.StatusSuccess {
		return nil
	}
	return spec.Errorf(status, format, args...)
}

// getDataset is GetActiveDatasetRequest and GetPendingDatasetRequest
// (:158-207): a session that is not CASE is UNSUPPORTED_ACCESS (:151-154);
// the border router's dataset, the empty one when it has none
// (CHIP_ERROR_NOT_FOUND, :164-169), its error otherwise (:170-173).
func (s *ManagementServer) getDataset(pending bool) specserver.CommandHandler {
	return func(ctx context.Context, _ any) (any, error) {
		if !isCASE(ctx) {
			return nil, spec.Errorf(contract.StatusUnsupportedAccess, "threadbr: the dataset needs a CASE session")
		}
		ds, err := s.br.Dataset(ctx, pending)
		if err != nil {
			return nil, answer(statusOf(err), "threadbr: Dataset: %v", err)
		}
		if ds == nil {
			ds = []byte{}
		}
		return tbrm.DatasetResponse{Dataset: slices.Clone(ds)}, nil
	}
}

// setActiveDataset is SetActiveDatasetRequest (:208-248): a session that
// is not CASE is UNSUPPORTED_ACCESS (:151-154), a disarmed fail-safe
// FAILSAFE_REQUIRED (:212-215), a dataset chip's Init refuses
// INVALID_COMMAND (:217-221), an active dataset with an Active Timestamp
// already configured INVALID_IN_STATE (:223-230), an activation still
// waiting for its answer BUSY (:232-235). Otherwise the sequence number
// advances, the breadcrumb is kept (:237-239) and the border router
// activates the dataset (:242-243); the request is answered when it
// completes ([ManagementServer.complete]) or the fail-safe expires
// (TIMEOUT, [ManagementServer.OnFailSafeExpired]).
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
	if !thread.ValidDataset(req.ActiveDataset) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetActiveDatasetRequest: not an operational dataset")
	}
	if cur, err := s.br.Dataset(ctx, false); err == nil && cur != nil {
		if _, configured := activeTimestamp(cur); configured {
			return nil, spec.Errorf(contract.StatusInvalidInState, "threadbr: an active dataset is configured; use SetPendingDatasetRequest")
		}
	}
	s.mu.Lock()
	if s.pending != nil {
		s.mu.Unlock()
		return nil, spec.Errorf(contract.StatusBusy, "threadbr: an activation is still running")
	}
	s.seq++
	a := &activation{seq: s.seq, breadcrumb: req.Breadcrumb, result: make(chan contract.Status, 1)}
	s.pending = a
	run, cancel := s.life.Detach(ctx)
	if s.running != nil {
		s.running()
	}
	s.running = cancel
	s.mu.Unlock()
	dataset := slices.Clone(req.ActiveDataset)
	if err := s.life.Go(func() {
		defer cancel()
		s.complete(a.seq, s.br.SetActiveDataset(run, dataset))
	}); err != nil {
		// A server closed meanwhile (MatterClose) starts no activation:
		// the request is answered as one Close cancelled.
		cancel()
		s.complete(a.seq, err)
	}
	select {
	case status := <-a.result:
		s.refreshAfter(ctx)
		return nil, answer(status, "threadbr: SetActiveDatasetRequest: %s", status)
	case <-ctx.Done():
		s.abandon(a)
		return nil, ctx.Err()
	}
}

// complete is OnActivateDatasetComplete (:272-295): a completion of an
// earlier sequence number is ignored (:274-277), one whose request is
// gone too (:279-284); a success writes the kept breadcrumb (:286-289),
// and the request is answered with the completion's status (:292-294).
func (s *ManagementServer) complete(seq uint32, err error) {
	s.mu.Lock()
	if s.seq != seq {
		s.mu.Unlock()
		return
	}
	a := s.pending
	s.pending = nil
	setBreadcrumb := s.setBreadcrumb
	s.mu.Unlock()
	if a == nil || a.result == nil {
		return
	}
	if err == nil && a.breadcrumb != nil && setBreadcrumb != nil {
		setBreadcrumb(*a.breadcrumb)
	}
	if err != nil {
		s.logger.Info("threadbr.management.activation_failed", slog.Any("err", err))
	}
	a.result <- statusOf(err)
}

// abandon forgets the request of an activation whose exchange ended: the
// handle no longer resolves (chip's CommandHandler::Handle, :281-284), so
// the completion answers nothing and another request is not BUSY.
func (s *ManagementServer) abandon(a *activation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == a {
		s.pending = nil
	}
}

// OnFailSafeExpired is the kFailSafeTimerExpired event (:301-317): the
// waiting request is taken and the sequence number advanced first, so a
// completion the border router reports while it reverts is ignored
// (:303-307); the border router reverts the activation (:309) and the
// request is answered TIMEOUT (:311-317).
func (s *ManagementServer) OnFailSafeExpired(ctx context.Context) {
	s.mu.Lock()
	a := s.pending
	s.pending = nil
	s.seq++
	running := s.running
	s.running = nil
	s.mu.Unlock()
	if running != nil {
		running()
	}
	if err := s.br.RevertActiveDataset(ctx); err != nil {
		s.logger.WarnContext(ctx, "threadbr.management.revert_failed", slog.Any("err", err))
	}
	if a != nil && a.result != nil {
		a.result <- contract.StatusTimeout
	}
	s.refreshAfter(ctx)
}

// OnCommissioningComplete is the kCommissioningComplete event (:319-322):
// the border router commits the active dataset; a failure is logged
// (LogErrorOnFailure).
func (s *ManagementServer) OnCommissioningComplete(ctx context.Context) {
	if err := s.br.CommitActiveDataset(ctx); err != nil {
		s.logger.WarnContext(ctx, "threadbr.management.commit_failed", slog.Any("err", err))
	}
}

// setPendingDataset is SetPendingDatasetRequest (:249-266): a session
// that is not CASE is UNSUPPORTED_ACCESS (:151-154), a server without
// PanChange UNSUPPORTED_COMMAND (:253-256), a dataset chip's Init refuses
// INVALID_COMMAND (:258-262); the border router's answer otherwise
// (:264-265). The server registers it only with PanChange, so the
// AcceptedCommandList leaves it out without (:101-104).
func (s *ManagementServer) setPendingDataset(ctx context.Context, fields any) (any, error) {
	if !isCASE(ctx) {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "threadbr: SetPendingDatasetRequest needs a CASE session")
	}
	if !s.panChange {
		return nil, spec.Errorf(contract.StatusUnsupportedCommand, "threadbr: SetPendingDatasetRequest needs PanChange")
	}
	req, ok := specserver.RequestOf[tbrm.SetPendingDatasetRequestRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetPendingDatasetRequest payload")
	}
	if !thread.ValidDataset(req.PendingDataset) {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "threadbr: SetPendingDatasetRequest: not an operational dataset")
	}
	err := s.br.SetPendingDataset(ctx, slices.Clone(req.PendingDataset))
	s.refreshAfter(ctx)
	return nil, answer(statusOf(err), "threadbr: SetPendingDataset: %v", err)
}

// isCASE reports whether a request arrived over a CASE session: chip's
// `GetSubjectDescriptor().authMode != Access::AuthMode::kCase` (:151), the
// module's one rule ([caseauth.IsCASE]).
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
	d := s.srv.MatterDescribe()
	return d
}

// The host methods the typed server's Host returns (brief CK-2).
var _ tbrm.Host = (*ManagementServer)(nil)
