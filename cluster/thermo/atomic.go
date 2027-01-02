// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/thermostat/AtomicWriteHandler.ts (matter.js) — pin lifts are followed function by function.

package thermo

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/observe"
)

// The atomic writes of the Thermostat server: the port of matter.js
// packages/node/src/behaviors/thermostat/AtomicWriteHandler.ts and
// AtomicWriteState.ts at 2fc8945be for this server (matter.js runs one
// handler per node environment; the Thermostat is its only user, so here
// each server holds the states of its own endpoint).

// maxAtomicTimeout is matter.js's MAXIMUM_ALLOWED_TIMEOUT
// (AtomicWriteState.ts:15-16, :51); chip has it for Schedules and a shorter
// one for Presets.
const maxAtomicTimeout = 9 * time.Second

// atomicPeer is the Atomic Writer of a state: matter.js's PeerAddress of
// fabric index and operational node id (AtomicWriteHandler.ts:484-492).
type atomicPeer struct {
	fabricIndex datatype.FabricIndex
	nodeID      datatype.NodeID
}

// atomicWriteState is one atomic write in progress — matter.js
// AtomicWriteState (AtomicWriteState.ts:24-97): its peer, the attributes
// it holds, the timeout (clamped), the values staged so far, and the
// timer that closes it.
type atomicWriteState struct {
	peer     atomicPeer
	attrs    []datatype.AttributeID
	timeout  time.Duration
	deadline time.Time

	// onClosed, when set, runs once, when the state closes — matter.js's
	// `closed` Observable (AtomicWriteState.ts:33-34). It is set before
	// start.
	onClosed func()

	// mu guards closed, deadline, staged and timer.
	mu     sync.Mutex
	staged atomicStaged
	timer  clock.Timer
	closed bool
}

// atomicStaged are the values staged in an atomic write, one list for each
// attribute with the atomic quality; nil where the peer wrote nothing.
type atomicStaged struct {
	presets   []tdef.PresetStruct
	schedules []tdef.ScheduleStruct
}

// newAtomicWriteState builds a state; timeout is the request's, in
// milliseconds (AtomicWriteState.ts:51, :55 `Millis(this.timeout)`).
func newAtomicWriteState(peer atomicPeer, attrs []datatype.AttributeID, timeoutMs uint16) *atomicWriteState {
	return &atomicWriteState{
		peer:    peer,
		attrs:   slices.Clone(attrs),
		timeout: min(time.Duration(timeoutMs)*time.Millisecond, maxAtomicTimeout),
	}
}

// start arms the timeout on clk: once it passes, the state closes
// (AtomicWriteState.ts:70-82). The deadline is kept as well, so a lookup
// after the timeout sees the state closed even before the timer's
// goroutine ran.
func (a *atomicWriteState) start(clk clock.Clock) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.deadline = clk.Now().Add(a.timeout)
	a.timer = clk.AfterFunc(a.timeout, observe.Contained(nil, "matter.thermostat.panic", "atomic_write", a.close))
}

// close ends the state; a second close does nothing, so onClosed runs
// exactly once (AtomicWriteState.ts:84-96).
func (a *atomicWriteState) close() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	if a.timer != nil {
		a.timer.Stop()
	}
	a.mu.Unlock()
	if a.onClosed != nil {
		a.onClosed()
	}
}

// live reports whether the state still holds its attributes at now.
func (a *atomicWriteState) live(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.closed && (a.deadline.IsZero() || now.Before(a.deadline))
}

// stagePresets records the Presets written inside the write
// (AtomicWriteHandler.ts:272).
func (a *atomicWriteState) stagePresets(list []tdef.PresetStruct) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.staged.presets = orEmpty(list)
}

// stageSchedules is stagePresets for Schedules.
func (a *atomicWriteState) stageSchedules(list []tdef.ScheduleStruct) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.staged.schedules = orEmpty(list)
}

// orEmpty is list, an empty one for nil: a list was written.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// snapshot are the values staged so far. A commit judges and
// stores the snapshot it took when it began, so a value the peer stages
// while the commit runs reaches neither its checks nor its store.
func (a *atomicWriteState) snapshot() atomicStaged {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.staged
}

// holds reports whether the state holds attrID.
func (a *atomicWriteState) holds(attrID datatype.AttributeID) bool {
	return slices.Contains(a.attrs, attrID)
}

// atomicWrites is the set of a server's atomic writes in progress —
// matter.js AtomicWriteHandler's #pendingWrites (AtomicWriteHandler.ts:80).
type atomicWrites struct {
	// mu guards states.
	mu     sync.Mutex
	states []*atomicWriteState
}

// add keeps st until it closes (AtomicWriteHandler.ts:235-236).
func (w *atomicWrites) add(st *atomicWriteState) {
	st.onClosed = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.states = slices.DeleteFunc(w.states, func(s *atomicWriteState) bool { return s == st })
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.states = append(w.states, st)
}

// live lists the states still open at now.
func (w *atomicWrites) live(now time.Time) []*atomicWriteState {
	w.mu.Lock()
	all := slices.Clone(w.states)
	w.mu.Unlock()
	return slices.DeleteFunc(all, func(s *atomicWriteState) bool { return !s.live(now) })
}

// forPeer is the state peer holds on this endpoint and cluster
// (AtomicWriteHandler.ts:401-408).
func (w *atomicWrites) forPeer(now time.Time, peer atomicPeer) *atomicWriteState {
	for _, s := range w.live(now) {
		if s.peer == peer {
			return s
		}
	}
	return nil
}

// forAttribute is the state that holds attrID, whoever its peer — matter.js
// #pendingWriteStateForAttribute (AtomicWriteHandler.ts:413-428). An
// attribute a state holds is answered BUSY to every other peer, so there
// is at most one.
func (w *atomicWrites) forAttribute(now time.Time, attrID datatype.AttributeID) *atomicWriteState {
	for _, s := range w.live(now) {
		if s.holds(attrID) {
			return s
		}
	}
	return nil
}

// closeFabric closes the states of fabricIndex's peers — matter.js
// #handleFabricRemoval (AtomicWriteHandler.ts:386-396).
func (w *atomicWrites) closeFabric(fabricIndex datatype.FabricIndex, log *slog.Logger) {
	w.mu.Lock()
	all := slices.Clone(w.states)
	w.mu.Unlock()
	for _, s := range all {
		if s.peer.fabricIndex == fabricIndex {
			log.Debug("matter.thermostat.atomic_write_closed",
				slog.Int("fabric_index", int(fabricIndex)), slog.Uint64("node_id", uint64(s.peer.nodeID)),
				slog.String("reason", "fabric removed"))
			s.close()
		}
	}
}

// closeAll closes every state — matter.js AtomicWriteHandler.close
// (AtomicWriteHandler.ts:92-97), which ThermostatServer's
// [Symbol.asyncDispose] runs (ThermostatServer.ts:3061-3064), both at
// 2fc8945be.
func (w *atomicWrites) closeAll() {
	w.mu.Lock()
	all := slices.Clone(w.states)
	w.mu.Unlock()
	for _, s := range all {
		s.close()
	}
}

// isOperationalNodeID reports whether id is an operational node id
// (0x0000_0000_0000_0001 to 0xFFFF_FFEF_FFFF_FFFF, Matter Core §2.5.5.1;
// matter.js NodeId.isOperationalNodeId).
func isOperationalNodeID(id uint64) bool { return id != 0 && id <= 0xFFFF_FFEF_FFFF_FFFF }

// atomicPeerOf derives the Atomic Writer of the request ctx belongs to —
// matter.js #derivePeerAddress (AtomicWriteHandler.ts:484-492 at 2fc8945be): a remote
// actor whose subject is an operational node, on its fabric. A local
// caller (no Interaction Model request behind ctx), a subject that is no
// peer (one nobody stated, or built by hand without a peer's auth mode), a
// group subject and a PASE session (subject node id 0) have none; the
// fabric is the one Subject.FabricView reads.
func atomicPeerOf(ctx context.Context) (atomicPeer, bool) {
	subject := contract.SubjectOf(ctx)
	if !subject.IsPeer() || subject.IsGroup() {
		return atomicPeer{}, false
	}
	if !isOperationalNodeID(uint64(subject.NodeID)) {
		return atomicPeer{}, false
	}
	fabric, _, _ := subject.FabricView()
	return atomicPeer{fabricIndex: fabric, nodeID: subject.NodeID}, true
}

// handleAtomicRequest is matter.js ThermostatBaseServer.atomicRequest
// (ThermostatServer.ts:3067-3084 at 2fc8945be): BeginWrite, CommitWrite or
// RollbackWrite.
func (s *ThermostatServer) handleAtomicRequest(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[tdef.AtomicRequestRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "thermo: AtomicRequest carried %T", fields)
	}
	switch req.RequestType {
	case tdef.AtomicRequestTypeBeginWrite:
		return s.beginWrite(ctx, req)
	case tdef.AtomicRequestTypeCommitWrite:
		return s.commitWrite(ctx, req)
	case tdef.AtomicRequestTypeRollbackWrite:
		return s.rollbackWrite(ctx, req)
	default:
		// matter.js's request schema refuses a value outside
		// RequestTypeEnum before the handler runs (a ValidationError,
		// ConstraintError).
		return nil, spec.Errorf(contract.StatusConstraintError, "thermo: AtomicRequest RequestType %d is not a RequestTypeEnum value", req.RequestType)
	}
}

// atomicSupported reports whether attrID is an attribute of the server:
// served, or a global attribute (matter.js #validateRequest,
// AtomicWriteHandler.ts:119-122: conformant and present in the state).
func (s *ThermostatServer) atomicSupported(attrID datatype.AttributeID) bool {
	if _, ok := s.inst.ReadGlobal(attrID); ok || isGlobalAttribute(uint32(attrID)) {
		return true
	}
	return s.inst.Serves(attrID)
}

// isGlobalAttribute is GeneratedCommandList … ClusterRevision.
func isGlobalAttribute(id uint32) bool { return id >= 0xFFF8 && id <= 0xFFFD }

// validateAtomicRequest makes the checks whose failure leaves no
// AttributeStatus to answer: an operational peer, at least one attribute,
// every one supported and none twice. Mirrors matter.js #validateRequest
// (AtomicWriteHandler.ts:105-130).
func (s *ThermostatServer) validateAtomicRequest(ctx context.Context, req tdef.AtomicRequestRequest) (atomicPeer, error) {
	// #assertValidPeer (AtomicWriteHandler.ts:494-502): a remote actor on
	// an operational session.
	peer, ok := atomicPeerOf(ctx)
	if !ok || peer.fabricIndex == 0 {
		return atomicPeer{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: AtomicRequest requires an operational session")
	}
	if len(req.AttributeRequests) == 0 {
		return atomicPeer{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: no attribute requests provided")
	}
	seen := map[datatype.AttributeID]bool{}
	for _, attr := range req.AttributeRequests {
		if !s.atomicSupported(attr) {
			return atomicPeer{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: attribute 0x%04X not supported by cluster", attr)
		}
		if seen[attr] {
			return atomicPeer{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: duplicate attribute in attribute requests")
		}
		seen[attr] = true
	}
	return peer, nil
}

// existingAtomicState is matter.js #assertExistingState
// (AtomicWriteHandler.ts:135-158): the state a CommitWrite or RollbackWrite
// addresses, holding exactly the attributes the request names.
func (s *ThermostatServer) existingAtomicState(ctx context.Context, req tdef.AtomicRequestRequest) (*atomicWriteState, error) {
	peer, err := s.validateAtomicRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	st := s.atomic.forPeer(s.clk.Now(), peer)
	if st == nil {
		return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: the peer has no atomic write open")
	}
	if len(st.attrs) != len(req.AttributeRequests) {
		return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: AttributeRequests differs from the open atomic write")
	}
	for _, attr := range st.attrs {
		if !slices.Contains(req.AttributeRequests, attr) {
			return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: AttributeRequests differs from the open atomic write")
		}
	}
	return st, nil
}

// beginWrite is matter.js AtomicWriteHandler.beginWrite
// (AtomicWriteHandler.ts:163-245).
func (s *ThermostatServer) beginWrite(ctx context.Context, req tdef.AtomicRequestRequest) (any, error) {
	peer, err := s.validateAtomicRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	now := s.clk.Now()
	// §7.15.6.4.1 step 1: a peer holding an atomic write on the cluster and
	// endpoint is refused at command level (AtomicWriteHandler.ts:178-184).
	if s.atomic.forPeer(now, peer) != nil {
		return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: the peer already has an atomic write open here")
	}
	if req.Timeout == nil {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "thermo: timeout missing for BeginWrite request")
	}

	// The location of the access check: the endpoint the command runs at
	// (AtomicWriteHandler.ts:195-200).
	path, _ := im.CommandPathFromContext(ctx)
	command := contract.StatusSuccess
	statuses := make([]tdef.AtomicAttributeStatusStruct, 0, len(req.AttributeRequests))
	for _, attr := range req.AttributeRequests {
		status := contract.StatusSuccess
		a := tdef.Definition(s.profile).Attribute(attr)
		writePrivilege := datatype.PrivilegeOperate
		if a != nil {
			writePrivilege = a.Access.WritePrivilege()
		}
		switch {
		case !im.AuthorityAt(ctx, path.Endpoint, tdef.ClusterID, writePrivilege).IsSuccess():
			status = contract.StatusUnsupportedAccess
		case a == nil || !a.Quality.Atomic:
			status = contract.StatusInvalidCommand
		case s.atomic.forAttribute(now, attr) != nil:
			status = contract.StatusBusy
		}
		if status != contract.StatusSuccess {
			command = contract.StatusFailure
		}
		statuses = append(statuses, tdef.AtomicAttributeStatusStruct{AttributeId: attr, StatusCode: status})
	}
	if command != contract.StatusSuccess {
		return tdef.AtomicResponse{StatusCode: command, AttributeStatus: statuses}, nil
	}

	// Nothing is staged until the peer writes: matter.js keeps a pending
	// value only once written and commits only those
	// (AtomicWriteHandler.ts:272, :298-301 at 2fc8945be); the peer reads the
	// stored value until then (MatterRead).
	st := newAtomicWriteState(peer, req.AttributeRequests, *req.Timeout)
	s.atomic.add(st)
	st.start(s.clk)
	timeout := uint16(st.timeout / time.Millisecond) //nolint:gosec // at most maxAtomicTimeout, 9000 ms
	return tdef.AtomicResponse{StatusCode: command, AttributeStatus: statuses, Timeout: &timeout}, nil
}

// rollbackWrite is matter.js AtomicWriteHandler.rollbackWrite
// (AtomicWriteHandler.ts:366-381): the state closes and its staged values
// are dropped.
func (s *ThermostatServer) rollbackWrite(ctx context.Context, req tdef.AtomicRequestRequest) (any, error) {
	st, err := s.existingAtomicState(ctx, req)
	if err != nil {
		return nil, err
	}
	st.close()
	statuses := make([]tdef.AtomicAttributeStatusStruct, 0, len(st.attrs))
	for _, attr := range st.attrs {
		statuses = append(statuses, tdef.AtomicAttributeStatusStruct{AttributeId: attr, StatusCode: contract.StatusSuccess})
	}
	return tdef.AtomicResponse{StatusCode: contract.StatusSuccess, AttributeStatus: statuses}, nil
}

// commitWrite is matter.js AtomicWriteHandler.commitWrite
// (AtomicWriteHandler.ts:279-346 at 2fc8945be): every staged value is
// validated and applied as one unit, in the CommitWrite request's order,
// an attribute the peer did not write reporting SUCCESS; a failure
// discards all of them, and the command reports FAILURE with the reasons
// in the attributes' statuses. The state closes whatever the outcome.
//
// The unit runs in three passes, as matter.js's does: every staged
// attribute's $AtomicChanging and store (AtomicWriteHandler.ts:298-312,
// [atomicValue].staged), then the $AtomicChanged checks of the ones that
// passed (:314-320, changed) — which read the other attributes of the same
// unit as staged — and, only when all passed, the commit
// ([ThermostatServer.commitAll], which undoes the committed attributes when a
// later host port refuses).
func (s *ThermostatServer) commitWrite(ctx context.Context, req tdef.AtomicRequestRequest) (any, error) {
	st, err := s.existingAtomicState(ctx, req)
	if err != nil {
		return nil, err
	}
	defer st.close()
	// Every pass reads the values staged when the commit began: the
	// peer's own Presets or Schedules write is not under s.op and could
	// otherwise replace a value between the checks and the store.
	unit := &atomicUnit{s: s, atomicStaged: st.snapshot()}
	values := make([]atomicValue, len(req.AttributeRequests)) // nil where the peer wrote nothing
	statuses := make([]tdef.AtomicAttributeStatusStruct, len(req.AttributeRequests))
	for i, attr := range req.AttributeRequests {
		values[i] = unit.value(attr)
		statuses[i] = tdef.AtomicAttributeStatusStruct{AttributeId: attr, StatusCode: contract.StatusSuccess}
	}
	run := func(step string, check func(atomicValue) error) bool {
		ok := true
		for i, v := range values {
			if v == nil || statuses[i].StatusCode != contract.StatusSuccess {
				continue
			}
			if err := check(v); err != nil {
				statuses[i].StatusCode = statusOf(err, step+" attribute "+s.atomicAttributeName(statuses[i].AttributeId), s.logger())
				ok = false
			}
		}
		return ok
	}
	staged := run("staging", atomicValue.staged)
	changed := run("validating", atomicValue.changed)
	done := staged && changed && s.commitAll(ctx, values, statuses)
	if done && unit.presets != nil {
		// Once the whole unit committed: a reverted Presets commit leaves
		// the suggestions as they were, as matter.js's rolled-back
		// transaction does (ThermostatServer.ts:1776-1778 at 2fc8945be).
		s.reevaluateOnPresetsChange(ctx, nil)
	}
	command := contract.StatusSuccess
	if !done {
		command = contract.StatusFailure
	}
	return tdef.AtomicResponse{StatusCode: command, AttributeStatus: statuses}, nil
}

// commitAll commits every staged attribute after all checks passed,
// as one unit: a host port that refuses a later attribute (SavePresets,
// CommitSchedules) undoes the attributes already committed — their
// previous value is stored and handed to the port again — and its status
// stands for every attribute. Mirrors matter.js
// packages/node/src/behaviors/thermostat/AtomicWriteHandler.ts:322-334 at
// 2fc8945be: any failure rolls the one transaction back, and the status of
// a failed commit goes to every attribute (AtomicWriteHandlerTest.ts:522-548
// at 2fc8945be, "discards a valid Presets write when the Schedules write
// fails"). A host port that panics has its own attribute undone as well, since it may
// have taken it, and the panic goes on. The caller holds s.op.
func (s *ThermostatServer) commitAll(ctx context.Context, values []atomicValue, statuses []tdef.AtomicAttributeStatusStruct) bool {
	for i, v := range values {
		if v == nil {
			continue
		}
		if err := observe.Caught(func() error { return v.commit(ctx) }); err != nil {
			panicked := err
			undo := values[:i]
			if observe.Panicked(err) {
				undo = values[:i+1]
			}
			code := statusOf(err, "committing attribute "+s.atomicAttributeName(statuses[i].AttributeId), s.logger())
			for j := range statuses {
				statuses[j].StatusCode = code
			}
			for j, committed := range undo {
				if committed == nil {
					continue
				}
				if err := committed.revert(ctx); err != nil {
					if !observe.Panicked(panicked) {
						panicked = err
					}
					s.logger().WarnContext(ctx, "matter.thermostat.atomic_revert_failed",
						slog.String("attribute", s.atomicAttributeName(statuses[j].AttributeId)), slog.String("reason", err.Error()))
				}
			}
			observe.Raise(panicked)
			return false
		}
	}
	return true
}

// atomicUnit is one CommitWrite: the values staged when it began.
type atomicUnit struct {
	s *ThermostatServer
	atomicStaged
	// schedulesStaged reports that the staged Schedules passed their checks:
	// from then on they are the Schedules of the unit's transaction, the
	// stored ones before (persistedSchedules, ThermostatServer.ts:2035-2046
	// at 2fc8945be).
	schedulesStaged bool
}

// atomicValue is the staged value of one attribute on its way through a
// commit.
type atomicValue interface {
	// staged is the attribute's $AtomicChanging and store
	// (AtomicWriteHandler.ts:298-312 at 2fc8945be).
	staged() error
	// changed is the attribute's $AtomicChanged, after every value of the
	// unit was staged (AtomicWriteHandler.ts:314-320).
	changed() error
	// commit stores the value and queues its change; the caller holds s.op.
	commit(ctx context.Context) error
	// revert restores a committed attribute to the value it had before:
	// stored, handed to its host port again and reported. It returns the
	// refusal of the port; the stored value is restored regardless, so the
	// attribute reads what the controller was told is still in force.
	revert(ctx context.Context) error
}

// value is what the unit holds for attr, nil when the peer wrote none.
func (u *atomicUnit) value(attr datatype.AttributeID) atomicValue {
	switch {
	case attr == tdef.AttrPresets && u.presets != nil:
		return &atomicPresets{u: u}
	case attr == tdef.AttrSchedules && u.schedules != nil:
		return &atomicSchedules{u: u}
	}
	return nil
}

// atomicPresets are the unit's Presets; before are the ones its commit
// replaced.
type atomicPresets struct {
	u      *atomicUnit
	before []tdef.PresetStruct
}

// staged validates the presets as staged against the stored ones
// (presets$AtomicChanging, ThermostatServer.ts:1744-1746) and, on a
// normalised copy, refuses a list that removes a built-in or the active
// preset (#validatePresetCommit :2016-2064, which matter.js runs in
// presets$AtomicChanged, :1967-1969).
func (p *atomicPresets) staged() error {
	s := p.u.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	next := deepcopy.Each(p.u.presets)
	if err := s.presetRules().validatePresetWrite(next, s.presets, false); err != nil {
		return err
	}
	return normalizePresetCommit(next, s.presets, false, s.activePresetHandle)
}

// changed refuses, with MSCH, a list that drops a preset a schedule of the
// unit's transaction names (#validatePresetCommit, ThermostatServer.ts
// :2016-2064 at 2fc8945be; its schedules half :2032-2049).
func (p *atomicPresets) changed() error {
	s := p.u.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	schedules := s.schedules
	if p.u.schedulesStaged {
		schedules = p.u.schedules
	}
	return s.presetsInUseBySchedules(s.presets, p.u.presets, schedules)
}

func (p *atomicPresets) commit(ctx context.Context) error {
	p.before = p.u.s.Presets()
	return p.u.s.commitPresets(ctx, p.u.presets)
}

func (p *atomicPresets) revert(ctx context.Context) error {
	s := p.u.s
	s.lockPersist()
	defer s.unlockPersist()
	s.mu.RLock()
	active := bytes.Clone(s.activePresetHandle)
	s.mu.RUnlock()
	// Memory is restored whatever the store answers; a pair it did not
	// take is behind and its next save retries.
	err := observe.Caught(func() error { return s.savePresets(ctx, p.before, active) })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.storePresetsLocked(ctx, nil, p.before)
	return err
}

// atomicSchedules are the unit's Schedules; before are the ones its commit
// replaced.
type atomicSchedules struct {
	u      *atomicUnit
	before []tdef.ScheduleStruct
}

// staged holds the schedules to the attribute's schema and validates them
// again against the stored schedules and the peer's pending Presets
// (schedules$AtomicChanging, ThermostatServer.ts:2554-2564 at 2fc8945be; the
// presets getter, :3169-3195), which are the unit's: a peer holds at most
// one atomic write on the cluster (AtomicWriteHandler.ts:178-185, in
// beginWrite), so the pending value matter.js's getter finds for it
// (pendingValueForAttributeAndPeer, :433-458) is this unit's.
func (c *atomicSchedules) staged() error {
	s := c.u.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, err := s.inst.CheckValue(tdef.AttrSchedules, spec.List[tdef.ScheduleStruct](c.u.schedules), s.readLocked); err != nil {
		return spec.Errorf(contract.StatusConstraintError, "thermo: staged Schedules: %w", err)
	}
	presets := c.u.presets
	if presets == nil {
		presets = s.presets
	}
	if _, err := s.scheduleRules(presets).validateSchedules(s.schedules, c.u.schedules); err != nil {
		return err
	}
	c.u.schedulesStaged = true
	return nil
}

// changed refuses a list that drops a built-in or the active schedule
// (schedules$AtomicChanged, ThermostatServer.ts:2982-2987,
// #validateScheduleCommit :3029-3059, at 2fc8945be).
func (c *atomicSchedules) changed() error {
	s := c.u.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	return validateScheduleCommit(s.schedules, c.u.schedules, s.activeScheduleHandle)
}

func (c *atomicSchedules) commit(ctx context.Context) error {
	c.before = c.u.s.Schedules()
	return c.u.s.commitSchedules(ctx, c.u.schedules)
}

func (c *atomicSchedules) revert(ctx context.Context) (err error) {
	s := c.u.s
	if s.schedulePort != nil {
		err = observe.Caught(func() error {
			return s.inCall(ctx, func(ctx context.Context) error { return s.schedulePort.CommitSchedules(ctx, deepcopy.Each(c.before)) })
		})
	}
	if schedulesTLVEqual(s.Schedules(), c.before) {
		return err
	}
	s.store(ctx, nil, contract.OriginFrom(ctx), tdef.AttrSchedules, func() { s.schedules = c.before })
	return err
}

// atomicAttributeName names an atomic attribute for the log.
func (s *ThermostatServer) atomicAttributeName(attr datatype.AttributeID) string {
	if a := tdef.Definition(s.profile).Attribute(attr); a != nil {
		return a.Name
	}
	return fmt.Sprintf("0x%04X", attr)
}

// statusOf is matter.js's #statusOf (AtomicWriteHandler.ts:353-361): the
// error's Matter status, else FAILURE.
func statusOf(err error, step string, log *slog.Logger) contract.Status {
	if sc, ok := asStatus(err); ok {
		log.Debug("matter.thermostat.atomic_commit_failed", slog.String("step", step), slog.String("reason", err.Error()))
		return sc
	}
	log.Warn("matter.thermostat.atomic_commit_failed", slog.String("step", step), slog.String("reason", err.Error()))
	return contract.StatusFailure
}

// heldByPeer is the atomic write that holds attrID, for the peer of ctx to
// stage its value in: matter.js AtomicWriteHandler.writeAttribute
// (AtomicWriteHandler.ts:251-274) with #assertPendingWriteForAttributeAndPeer
// (:460-482). No atomic write holding the attribute, or a request without an
// Atomic Writer, is INVALID_IN_STATE; another peer's hold is answered
// otherPeer — BUSY for Presets (CHIP and TC-TSTAT-4.2 step 15),
// INVALID_IN_STATE for Schedules (answersBusyToOtherPeer, :54-56
// at 2fc8945be). The caller validates the value against the stored one — the
// attribute's $AtomicChanging — before it stages it.
func (s *ThermostatServer) heldByPeer(ctx context.Context, attrID datatype.AttributeID, otherPeer contract.Status) (*atomicWriteState, error) {
	st := s.atomic.forAttribute(s.clk.Now(), attrID)
	if st == nil {
		return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: the attribute is in no open atomic write")
	}
	peer, ok := atomicPeerOf(ctx)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: the peer has no atomic write open")
	}
	if st.peer != peer {
		return nil, spec.Errorf(otherPeer, "thermo: the attribute is in the open atomic write of another peer")
	}
	return st, nil
}

// stagedByPeer are the values the peer of ctx staged in the atomic write
// that holds attrID, none when it holds none — matter.js
// pendingValueForAttributeAndPeer (AtomicWriteHandler.ts:433-458 at
// 2fc8945be), which the Presets and Schedules getters consult
// (ThermostatServer.ts:3169-3195, :3217-3243).
func (s *ThermostatServer) stagedByPeer(ctx context.Context, attrID datatype.AttributeID) atomicStaged {
	peer, ok := atomicPeerOf(ctx)
	if !ok {
		return atomicStaged{}
	}
	st := s.atomic.forAttribute(s.clk.Now(), attrID)
	if st == nil || st.peer != peer {
		return atomicStaged{}
	}
	return st.snapshot()
}

// MatterDropFabric implements [contract.FabricScopedState], the port the
// node calls on every server when a fabric is removed: the atomic writes
// of fabricIndex's peers close — matter.js AtomicWriteHandler observes
// FabricManager.events.deleting (AtomicWriteHandler.ts:83, :386-396).
// They live in memory only, so it never fails.
func (s *ThermostatServer) MatterDropFabric(_ context.Context, fabricIndex datatype.FabricIndex) error {
	s.atomic.closeFabric(fabricIndex, s.logger())
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// whose peers hold an atomic write open.
func (s *ThermostatServer) MatterHeldFabrics() []datatype.FabricIndex {
	var out []datatype.FabricIndex
	for _, st := range s.atomic.live(s.clk.Now()) {
		if !slices.Contains(out, st.peer.fabricIndex) {
			out = append(out, st.peer.fabricIndex)
		}
	}
	return out
}
