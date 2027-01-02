// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

// Structure: parallel to examples/fabric-sync/bridge/CommissionerControlDelegate.cpp (connectedhomeip) — pin lifts are followed function by function.

package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	commctrldef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/commissioner-control-server/CommissionerControlCluster.cpp: the checks of a request;
//   - examples/fabric-sync/bridge/CommissionerControlDelegate.cpp: the steps of a commissioning;
//   - examples/fabric-sync/bridge/CommissionerControlDelegate.h: the names of the steps.

// The window a CommissionNode answer asks the client to open — the
// parameters connectedhomeip's fabric-sync bridge hands out
// (examples/fabric-sync/bridge/CommissionerControlDelegate.cpp:33-35 and
// GetCommissioningWindowParams :154-175 at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9): 1000 PBKDF iterations, a
// 300-second window, a random salt of kSpake2p_Max_PBKDF_Salt_Length
// (32) bytes.
const (
	CommissionerControlIterations    uint32 = 1000
	CommissionerControlWindowTimeout uint16 = 300
	commissionerControlSaltLength           = 32
)

// How long a [CommissionerControl] server holds its one request while it waits
// for somebody, where the config states no length. Both are the length of the
// commissioning window the server asks the client to open
// ([CommissionerControlWindowTimeout]), the longest time the cluster's exchange
// has: a person decides about the request as a person acts within a window, and a
// client that waits for the result answers it well within that time, its own
// answer to CommissionNode being due in two minutes at most. So a request nobody
// goes on with holds the slot for ten minutes at the most, and one that is
// carried through for a quarter of an hour.
const (
	DefaultApprovalTimeout  = time.Duration(CommissionerControlWindowTimeout) * time.Second
	DefaultApprovalValidity = time.Duration(CommissionerControlWindowTimeout) * time.Second
)

// NoApprovalLimit is the ApprovalTimeout or ApprovalValidity of a
// [CommissionerControlConfig] without an end, where 0 takes the default. Any
// negative length means the same.
const NoApprovalLimit time.Duration = -1

// CommissioningApprovalRequest is one RequestCommissioningApproval —
// connectedhomeip's CommissioningApprovalRequest (src/app/clusters/
// commissioner-control-server/Delegate.h:30-38): the command's fields and
// the CASE subject and fabric it came from.
type CommissioningApprovalRequest struct {
	RequestID    uint64
	VendorID     datatype.VendorID
	ProductID    uint16
	ClientNodeID datatype.NodeID
	FabricIndex  datatype.FabricIndex
	// Label is the request's optional label, at most 64 bytes.
	Label *string
}

// Matches reports whether a commissionable node advertising vendorID and
// productID (0 when its advertisement states none) may be the node the
// request asked to have commissioned — connectedhomeip's
// SetUpCodePairer::NodeMatchesCurrentFilter (src/controller/
// SetUpCodePairer.cpp:700-744, the two comparisons SetUpCodePairer.cpp:715-729,
// IdIsPresent SetUpCodePairer.cpp:695-698), which the fabric-sync bridge's
// commissioner applies to the request's vendor and product
// (examples/fabric-sync/admin/FabricAdmin.cpp:88-113): an id absent on
// either side does not filter.
func (r CommissioningApprovalRequest) Matches(vendorID datatype.VendorID, productID uint16) bool {
	const notAvailable = 0 // SetUpCodePairer.h:280-281 kNotAvailable
	if r.VendorID != notAvailable && vendorID != notAvailable && r.VendorID != vendorID {
		return false
	}
	return r.ProductID == notAvailable || productID == notAvailable || r.ProductID == productID
}

// CommissioningApprover is the host's approval of a request — the
// "method indicated by the manufacturer" that connectedhomeip's CCTRL
// cases wait for (src/python_testing/TC_CCTRL_2_2.py:148, TC_CCTRL_2_2.py:236-238). It is
// asked asynchronously, after the command was answered SUCCESS.
type CommissioningApprover interface {
	// Approve decides req. An error is reported as a FAILURE result.
	Approve(ctx context.Context, req CommissioningApprovalRequest) (approved bool, err error)
}

// ReverseCommissioning is what the host's commissioner needs to
// commission the client's node through the window the client opens:
// connectedhomeip's CommissioningWindowPasscodeParams and the request's
// vendor and product (CommissionerControlDelegate.cpp:186-193). Passcode
// is the one the window's verifier was derived from; it is never sent.
type ReverseCommissioning struct {
	Request              CommissioningApprovalRequest
	Passcode             uint32
	Discriminator        uint16
	Iterations           uint32
	Salt                 []byte
	CommissioningTimeout time.Duration
	// ResponseTimeout is CommissionNode's ResponseTimeoutSeconds: how long
	// the client was given to open the window.
	ResponseTimeout time.Duration
}

// ReverseCommissioner commissions the client's node — the fabric-sync
// bridge's FabricAdminDelegate::CommissionRemoteBridge
// (examples/fabric-sync/admin/FabricAdmin.cpp:79-128): discover the node by
// rc.Discriminator (filtering with rc.Request.Matches), open PASE with
// rc.Passcode and commission it onto the host's fabric. It runs after the
// ReverseOpenCommissioningWindow answer has left; its ctx ends with the
// window.
type ReverseCommissioner interface {
	CommissionNode(ctx context.Context, rc ReverseCommissioning) error
}

// CommissionerControlConfig configures a [CommissionerControl] server.
type CommissionerControlConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Approver approves requests. Required.
	Approver CommissioningApprover
	// Commissioner commissions an approved client's node. Required.
	Commissioner ReverseCommissioner
	// SupportedDeviceCategories is the SupportedDeviceCategories
	// attribute; fabric-sync sets FabricSynchronization
	// (CommissionerControlDelegate.cpp:240-245).
	SupportedDeviceCategories commctrldef.SupportedDeviceCategoryBitmap
	// ApprovalTimeout bounds the Approver's decision; past it the result is
	// TIMEOUT and the slot is free, whether or not Approve has returned. 0 is
	// [DefaultApprovalTimeout], [NoApprovalLimit] waits for the Approver: one
	// that never returns then holds the node's one request slot until the
	// request's fabric is removed or the node restarts.
	ApprovalTimeout time.Duration
	// ApprovalValidity is how long an approved request waits for the client's
	// CommissionNode. The server holds one request for the node: while it does,
	// every RequestCommissioningApproval, of any client and any fabric, answers
	// FAILURE, and nothing replaces it. The slot is freed by the approving
	// client's CommissionNode, by the end of ApprovalValidity, by the removal of
	// the request's fabric, or by a restart; a CommissionNode past the end
	// answers FAILURE. 0 is [DefaultApprovalValidity], [NoApprovalLimit] never
	// expires it.
	ApprovalValidity time.Duration
	// Rand mints the passcode, discriminator and salt; nil is
	// crypto/rand.
	Rand io.Reader
	// Clock is the clock of ApprovalValidity, ApprovalTimeout and the
	// CommissioningTimeout. Nil is [clock.System].
	Clock clock.Clock
	// Logger receives the server's log; nil discards it.
	Logger *slog.Logger
}

// ccStep is the delegate's state — CommissionerControlDelegate::Step
// (CommissionerControlDelegate.h:50-58), with the asynchronous approval
// the reference delegate does not need between idle and waiting.
type ccStep uint8

const (
	ccIdle ccStep = iota
	ccApproving
	ccWaitCommissionNode
	ccStartCommissionNode
)

// CommissionerControl is a CommissionerControl (0x0751) server: the
// generated server with connectedhomeip's command handling, the
// reference of ADR 0020 stage 6 — matter.js has none
// (packages/node/src/behaviors/commissioner-control/
// CommissionerControlServer.ts:14, an empty class at 2fc8945be).
//
// Mirrors connectedhomeip CommissionerControlCluster.cpp at the harness
// pin 043d5633caf595cf69465d9fe9ae69d58b729ab9 and the
// fabric-sync bridge's delegate, CommissionerControlDelegate.cpp:
//
//   - RequestCommissioningApproval over anything but CASE is
//     UNSUPPORTED_ACCESS (CommissionerControlCluster.cpp:141-148); otherwise the request is taken
//     when no other is open (CommissionerControlDelegate.cpp:77, FAILURE when one is) and answered
//     SUCCESS (HandleRequestCommissioningApproval, CommissionerControlCluster.cpp:175), the Approver asked asynchronously and its
//     decision reported in a CommissioningRequestResult event with the
//     request id, the client's node id, the fabric index and SUCCESS,
//     FAILURE or TIMEOUT (CommissionerControlDelegate.cpp:79-83, CommissionerControlDelegate.cpp:117).
//   - CommissionNode checks ResponseTimeoutSeconds (30 to 120,
//     CONSTRAINT_ERROR, CommissionerControlCluster.cpp:189-194 — the generated decoder does), then
//     CASE (UNSUPPORTED_ACCESS, CommissionerControlCluster.cpp:196-201), then that an approved
//     request waits, from the same client, with the same id (FAILURE,
//     CommissionerControlDelegate.cpp:139-145, the statuses TC_CCTRL_2_2.py:185-191 and TC_CCTRL_2_2.py:252-259 (`InteractionModelError`)
//     expect); it answers ReverseOpenCommissioningWindow with a window
//     the server minted (CommissionerControlDelegate.cpp:154-175) and then hands the commissioning to
//     the ReverseCommissioner (CommissionerControlCluster.cpp:217-226), the state reset after it
//     (CommissionerControlDelegate.cpp:200-201).
type CommissionerControl struct {
	*specserver.Server

	cfg  CommissionerControlConfig
	log  *slog.Logger
	rand io.Reader
	now  func() time.Time

	// mu guards approvedAt, closed, endpoint, gen, request, step, stop and
	// work.
	mu         sync.Mutex
	endpoint   datatype.EndpointNumber
	step       ccStep
	request    CommissioningApprovalRequest
	approvedAt time.Time
	// gen counts the requests taken and dropped: work whose request is no
	// longer the current one neither reports nor changes the state. stop
	// cancels the current request's work.
	gen    uint64
	stop   context.CancelFunc
	closed bool
	ctx    context.Context
	cancel context.CancelFunc
	work   serverlife.Life
}

var _ contract.FabricScopedState = (*CommissionerControl)(nil)

var (
	errNilApprover     = errors.New("core: an approver is required")
	errNilCommissioner = errors.New("core: a commissioner is required")
)

// NewCommissionerControl builds a CommissionerControl server.
func NewCommissionerControl(cfg CommissionerControlConfig) (*CommissionerControl, error) {
	if err := versiondef.Check(cfg.Version, "core.CommissionerControlConfig"); err != nil {
		return nil, err
	}
	if cfg.Approver == nil {
		return nil, fmt.Errorf("core: CommissionerControl: %w", errNilApprover)
	}
	if cfg.Commissioner == nil {
		return nil, fmt.Errorf("core: CommissionerControl: %w", errNilCommissioner)
	}
	cfg.ApprovalTimeout = cmp.Or(cfg.ApprovalTimeout, DefaultApprovalTimeout)
	cfg.ApprovalValidity = cmp.Or(cfg.ApprovalValidity, DefaultApprovalValidity)
	c := &CommissionerControl{cfg: cfg, log: cfg.Logger, rand: cfg.Rand, now: clock.Or(cfg.Clock).Now}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	if c.rand == nil {
		c.rand = rand.Reader
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		commctrldef.CmdRequestCommissioningApproval: c.requestCommissioningApproval,
		commctrldef.CmdCommissionNode:               c.commissionNode,
	}
	srv, err := specserver.New(commctrldef.Definition(cfg.Version), specserver.Selection{
		Commands: []datatype.CommandID{commctrldef.CmdRequestCommissioningApproval, commctrldef.CmdCommissionNode},
	}, specserver.Config{
		Handlers: handlers,
		Initial:  map[datatype.AttributeID]any{commctrldef.AttrSupportedDeviceCategories: cfg.SupportedDeviceCategories},
	})
	if err != nil {
		return nil, fmt.Errorf("core: CommissionerControl: %w", err)
	}
	c.Server = srv
	return c, nil
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it when it mounts the server.
func (c *CommissionerControl) SetEndpoint(endpoint datatype.EndpointNumber) {
	c.mu.Lock()
	c.endpoint = endpoint
	c.mu.Unlock()
	c.Server.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// Close cancels a running approval or commissioning and waits for it,
// bounded by ctx. An approval ends at once: the [CommissioningApprover]
// call is not waited for. A commissioning ends when the
// [ReverseCommissioner]'s CommissionNode returns on its cancelled context;
// when ctx ends first, Close returns ctx's error and the call still runs
// (ADR 0026 principle 5). Idempotent: a later Close waits again.
func (c *CommissionerControl) Close(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	if err := c.work.Wait(ctx); err != nil {
		return fmt.Errorf("core: CommissionerControl: close: a commissioning still runs: %w", err)
	}
	return nil
}

// caseSubject is chip's GetNodeId (CommissionerControlCluster.cpp:30-39): the CASE subject of the request,
// 0 for PASE or a group.
func caseSubject(ctx context.Context) datatype.NodeID {
	if contract.SubjectOf(ctx).IsPASE() {
		return 0
	}
	if group := contract.SubjectOf(ctx).IsGroup(); group {
		return 0
	}
	nodeID := contract.SubjectOf(ctx).NodeID
	return nodeID
}

func requestFields[T any](fields any) (T, bool) {
	switch v := fields.(type) {
	case *T:
		if v != nil {
			return *v, true
		}
	case T:
		return v, true
	}
	var zero T
	return zero, false
}

// requestCommissioningApproval is chip's HandleRequestCommissioningApproval
// (CommissionerControlCluster.cpp:132-176) with its delegate's HandleCommissioningApprovalRequest (CommissionerControlDelegate.cpp:72-130).
func (c *CommissionerControl) requestCommissioningApproval(ctx context.Context, fields any) (any, error) {
	req, ok := requestFields[commctrldef.RequestCommissioningApprovalRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CommissionerControl: RequestCommissioningApproval payload %T", fields)
	}
	clientNodeID := caseSubject(ctx)
	if clientNodeID == 0 {
		c.log.WarnContext(ctx, "matter.commissioner_control.approval_not_case",
			slog.String("message", "the approval request came over no CASE session: UNSUPPORTED_ACCESS"))
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "CommissionerControl: RequestCommissioningApproval needs a CASE session")
	}
	fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
	request := CommissioningApprovalRequest{
		RequestID: req.RequestId, VendorID: req.VendorId, ProductID: req.ProductId,
		ClientNodeID: clientNodeID, FabricIndex: fabricIndex, Label: req.Label,
	}
	actx, release := c.detach(ctx)
	c.mu.Lock()
	c.expireLocked()
	if c.closed || c.step != ccIdle {
		c.mu.Unlock()
		release()
		return nil, spec.Errorf(contract.StatusFailure, "CommissionerControl: a commissioning request is open already")
	}
	c.gen++
	gen := c.gen
	c.step, c.request, c.stop = ccApproving, request, release
	// Under mu, so a Close that has set closed waits for it.
	_ = c.work.Go(func() { // never closed: Go refuses nothing
		c.log.InfoContext(actx, "matter.commissioner_control.approval_requested", slog.Uint64("request_id", request.RequestID),
			slog.Uint64("client_node_id", uint64(request.ClientNodeID)), slog.Int("fabric_index", int(request.FabricIndex)),
			slog.Int("vendor_id", int(request.VendorID)), slog.Int("product_id", int(request.ProductID)))
		c.approve(actx, release, gen, request)
	})
	c.mu.Unlock()
	return nil, nil
}

// detach is the context of work a command starts that outlives it: the
// request's values — the host's handler context among them (#814) —
// without its cancellation, ended by the server's own context (Close).
// The work calls the returned cancel when it ends. It is entered
// (hostcall.Enter): nothing it calls reads the request's subject — the
// requesting controller travels in the request struct, as chip's delegate
// receives only that (Delegate.h:62, Delegate.h:98 at 043d5633).
func (c *CommissionerControl) detach(req context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(hostcall.Enter(req))
	stop := context.AfterFunc(c.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

// approve asks the Approver and reports its decision; ctx is
// [CommissionerControl.detach]'s, gen the request's. A request dropped
// meanwhile ([CommissionerControl.MatterDropFabric]) has no result.
func (c *CommissionerControl) approve(ctx context.Context, release context.CancelFunc, gen uint64, request CommissioningApprovalRequest) {
	defer release()
	if c.cfg.ApprovalTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithTimeout(ctx, c.cfg.Clock, c.cfg.ApprovalTimeout)
		defer cancel()
	}
	type decision struct {
		approved bool
		err      error
	}
	done := make(chan decision, 1)
	go func() {
		// A panic of the host's Approver approves nothing.
		d := decision{err: errors.New("core: CommissionerControl: the Approver panicked")}
		observe.Contain(c.log, "matter.commissioner_control.panic", "approve", func() {
			approved, err := c.cfg.Approver.Approve(ctx, request)
			d = decision{approved, err}
		})
		done <- d
	}()
	status := contract.StatusFailure
	var d decision
	select {
	case d = <-done:
	case <-ctx.Done():
		status = contract.StatusTimeout
	}
	// Close ends the approval without a result, whichever case the select
	// took: an Approver that returns at once on the cancel makes both
	// ready, and a decision that raced Close is not reported either.
	if c.ctx.Err() != nil {
		c.reset(gen)
		return
	}
	if status != contract.StatusTimeout {
		switch {
		case d.err != nil:
			c.log.WarnContext(ctx, "matter.commissioner_control.approval_failed", slog.Uint64("request_id", request.RequestID), slog.Any("err", d.err))
		case d.approved:
			status = contract.StatusSuccess
		}
	}
	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return
	}
	if status == contract.StatusSuccess {
		c.step, c.approvedAt = ccWaitCommissionNode, c.now()
	} else {
		c.step, c.request = ccIdle, CommissioningApprovalRequest{}
	}
	c.mu.Unlock()
	if err := c.EmitEvent(ctx, commctrldef.EventCommissioningRequestResult, commctrldef.CommissioningRequestResultEvent{
		RequestId: request.RequestID, ClientNodeId: request.ClientNodeID, StatusCode: status, FabricIndex: request.FabricIndex,
	}); err != nil && !errors.Is(err, specserver.ErrNotMounted) { // not in the topology: no event log
		c.log.WarnContext(ctx, "matter.commissioner_control.event_failed", slog.Any("err", err))
	}
	// After the event, so that whoever waits for this line finds the event
	// already emitted.
	c.log.InfoContext(ctx, "matter.commissioner_control.approval_result", slog.Uint64("request_id", request.RequestID), slog.Int("status", int(status)))
}

// reset is chip's ResetDelegateState (CommissionerControlDelegate.cpp:47-70)
// for the request gen; it leaves a later one alone.
func (c *CommissionerControl) reset(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == gen {
		c.resetLocked()
	}
}

func (c *CommissionerControl) resetLocked() {
	c.step, c.request, c.approvedAt = ccIdle, CommissioningApprovalRequest{}, time.Time{}
}

// expireLocked frees the slot of an approved request past ApprovalValidity and
// reports whether it did. Whoever looks at the slot calls it first, so no timer
// runs for it. The caller holds mu.
func (c *CommissionerControl) expireLocked() bool {
	if c.step != ccWaitCommissionNode || c.cfg.ApprovalValidity < 0 || c.now().Sub(c.approvedAt) <= c.cfg.ApprovalValidity {
		return false
	}
	c.resetLocked()
	return true
}

// MatterDropFabric implements [contract.FabricScopedState]: the open request
// of a fabric that is gone is dropped, and an approval or a commissioning
// that runs for it is cancelled. No CommissioningRequestResult follows: its
// one reader is gone.
func (c *CommissionerControl) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	c.mu.Lock()
	if c.step == ccIdle || c.request.FabricIndex != fabricIndex {
		c.mu.Unlock()
		return nil
	}
	c.gen++
	stop := c.stop
	c.resetLocked()
	c.mu.Unlock()
	stop()
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabric of
// the open request.
func (c *CommissionerControl) MatterHeldFabrics() []datatype.FabricIndex {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	if c.step == ccIdle {
		return nil
	}
	return []datatype.FabricIndex{c.request.FabricIndex}
}

// commissionNode is chip's HandleCommissionNode (CommissionerControlCluster.cpp:178-236).
func (c *CommissionerControl) commissionNode(ctx context.Context, fields any) (any, error) {
	req, ok := requestFields[commctrldef.CommissionNodeRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "CommissionerControl: CommissionNode payload %T", fields)
	}
	// The generated decoder holds ResponseTimeoutSeconds to 30-120
	// (CommissionerControlCluster.cpp:189-194); a payload built in process is checked here.
	if req.ResponseTimeoutSeconds < 30 || req.ResponseTimeoutSeconds > 120 {
		return nil, spec.Errorf(contract.StatusConstraintError, "CommissionerControl: invalid responseTimeoutSeconds %d", req.ResponseTimeoutSeconds)
	}
	clientNodeID := caseSubject(ctx)
	if clientNodeID == 0 {
		c.log.WarnContext(ctx, "matter.commissioner_control.commission_not_case",
			slog.String("message", "the request to commission came over no CASE session: UNSUPPORTED_ACCESS"))
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "CommissionerControl: CommissionNode needs a CASE session")
	}
	fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
	request, gen, err := c.validateCommissionNode(clientNodeID, fabricIndex, req.RequestId)
	if err != nil {
		return nil, err
	}
	rc, resp, err := c.windowParams(request, time.Duration(req.ResponseTimeoutSeconds)*time.Second)
	if err != nil {
		c.reset(gen)
		return nil, spec.Errorf(contract.StatusFailure, "CommissionerControl: window parameters: %w", err)
	}
	cctx, release := c.detach(ctx)
	c.mu.Lock()
	if c.closed || c.gen != gen {
		c.mu.Unlock()
		release()
		return nil, spec.Errorf(contract.StatusFailure, "CommissionerControl: closed, or the request's fabric is gone")
	}
	c.stop = release
	_ = c.work.Go(func() { c.commission(cctx, release, gen, rc) })
	c.mu.Unlock()
	return resp, nil
}

// validateCommissionNode is chip's ValidateCommissionNodeCommand (CommissionerControlDelegate.cpp:132-152):
// an approved request waits, from the same client, with the same id. The
// client is compared with its fabric — connectedhomeip compares the node
// id alone and marks the move to a ScopedNodeId as TODO(#35627)
// (CommissionerControlDelegate.h:40). A request past ApprovalValidity is
// dropped.
func (c *CommissionerControl) validateCommissionNode(clientNodeID datatype.NodeID, fabricIndex datatype.FabricIndex, requestID uint64) (request CommissioningApprovalRequest, gen uint64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.step != ccWaitCommissionNode {
		return CommissioningApprovalRequest{}, 0, spec.Errorf(contract.StatusFailure, "CommissionerControl: no approved request waits")
	}
	if c.request.ClientNodeID != clientNodeID || c.request.FabricIndex != fabricIndex {
		return CommissioningApprovalRequest{}, 0, spec.Errorf(contract.StatusFailure, "CommissionerControl: CommissionNode from another client than the request")
	}
	if c.request.RequestID != requestID {
		return CommissioningApprovalRequest{}, 0, spec.Errorf(contract.StatusFailure, "CommissionerControl: unknown request id 0x%016X", requestID)
	}
	if c.expireLocked() {
		return CommissioningApprovalRequest{}, 0, spec.Errorf(contract.StatusFailure, "CommissionerControl: the approval of request 0x%016X expired", requestID)
	}
	c.step = ccStartCommissionNode
	return c.request, c.gen, nil
}

// windowParams is chip's GetCommissioningWindowParams (CommissionerControlDelegate.cpp:154-175): the
// iterations and window timeout, a random salt, and the PAKE verifier of
// a passcode — minted here at random, with a random discriminator, where
// the example bridge uses the fixed test values 20202021 and 3840
// (CommissionerControlDelegate.cpp:33-36).
func (c *CommissionerControl) windowParams(request CommissioningApprovalRequest, responseTimeout time.Duration) (ReverseCommissioning, commctrldef.ReverseOpenCommissioningWindowResponse, error) {
	salt := make([]byte, commissionerControlSaltLength)
	if _, err := io.ReadFull(c.rand, salt); err != nil {
		return ReverseCommissioning{}, commctrldef.ReverseOpenCommissioningWindowResponse{}, err
	}
	passcode, discriminator, err := c.mintPasscode()
	if err != nil {
		return ReverseCommissioning{}, commctrldef.ReverseOpenCommissioningWindowResponse{}, err
	}
	vc, err := spake2.NewVerifierContext(passcode, salt, int(CommissionerControlIterations))
	if err != nil {
		return ReverseCommissioning{}, commctrldef.ReverseOpenCommissioningWindowResponse{}, err
	}
	l, err := vc.L.Bytes()
	if err != nil {
		return ReverseCommissioning{}, commctrldef.ReverseOpenCommissioningWindowResponse{}, err
	}
	verifier := append(vc.W0.FillBytes(make([]byte, spake2.VerifierW0Size)), l...)
	rc := ReverseCommissioning{
		Request: request, Passcode: passcode, Discriminator: discriminator, Iterations: CommissionerControlIterations,
		Salt: salt, CommissioningTimeout: time.Duration(CommissionerControlWindowTimeout) * time.Second, ResponseTimeout: responseTimeout,
	}
	return rc, commctrldef.ReverseOpenCommissioningWindowResponse{
		CommissioningTimeout: CommissionerControlWindowTimeout, PakePasscodeVerifier: verifier,
		Discriminator: discriminator, Iterations: CommissionerControlIterations, Salt: salt,
	}, nil
}

// mintPasscode draws a setup passcode ([setup.RandomPasscode]) and a
// 12-bit discriminator.
func (c *CommissionerControl) mintPasscode() (passcode uint32, discriminator uint16, err error) {
	if passcode, err = setup.RandomPasscode(c.rand); err != nil {
		return 0, 0, err
	}
	var b [2]byte
	if _, err := io.ReadFull(c.rand, b[:]); err != nil {
		return 0, 0, err
	}
	return passcode, binary.BigEndian.Uint16(b[:]) & 0x0FFF, nil
}

// commission is chip's HandleCommissionNode (CommissionerControlDelegate.cpp:177-204), scheduled after the
// response (CommissionerControlCluster.cpp:217-226): the host commissions the client's node; the
// state is reset whatever the outcome.
func (c *CommissionerControl) commission(ctx context.Context, release context.CancelFunc, gen uint64, rc ReverseCommissioning) {
	defer release()
	defer c.reset(gen)
	ctx, cancel := clock.WithTimeout(ctx, c.cfg.Clock, rc.CommissioningTimeout)
	defer cancel()
	err := errors.New("core: CommissionerControl: the Commissioner panicked")
	observe.Contain(c.log, "matter.commissioner_control.panic", "commission", func() { err = c.cfg.Commissioner.CommissionNode(ctx, rc) })
	if err != nil {
		c.log.WarnContext(ctx, "matter.commissioner_control.commission_failed", slog.Uint64("request_id", rc.Request.RequestID), slog.Any("err", err),
			slog.String("message", "the client's node was not commissioned"))
		return
	}
	c.log.InfoContext(ctx, "matter.commissioner_control.commissioned", slog.Uint64("request_id", rc.Request.RequestID))
}
