// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// eventTestSource is a StateSource whose LockInvoke outcome is
// configurable, so tests can exercise both the success path (event
// emitted) and the failure path (LockOperationError, no DataVersion bump).
type eventTestSource struct {
	locked    bool
	observed  bool
	invokeErr error
	invoked   []uint32
}

func (s *eventTestSource) IsJammed(_ context.Context) bool { return false }
func (s *eventTestSource) IsLocked(_ context.Context) (locked, observed bool) {
	return s.locked, s.observed
}

func (s *eventTestSource) LockInvoke(_ context.Context, cmdID datatype.CommandID) error {
	s.invoked = append(s.invoked, uint32(cmdID))
	return s.invokeErr
}

// emitCall captures a single MatterEmitEvent invocation.
type emitCall struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

// fakeEventEmitter implements [contract.EventEmitter] and
// records every call for assertion.
type fakeEventEmitter struct {
	calls []emitCall
}

func (f *fakeEventEmitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, eventID datatype.EventID, data any, priority contract.EventPriority) {
	f.calls = append(f.calls, emitCall{endpoint: endpoint, cluster: clusterID, event: eventID, data: data, priority: priority})
}

var errInvokeFailed = errors.New("doorlock: invoke failed")

// newWiredServer returns a DoorLockServer with an emitter and endpoint
// already wired, plus the source and emitter for assertions.
func newWiredServer(t *testing.T, src *eventTestSource, endpoint datatype.EndpointNumber) (*lock.DoorLockServer, *fakeEventEmitter) {
	t.Helper()
	srv := mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: src}))
	emitter := &fakeEventEmitter{}
	srv.SetMatterEventEmitter(emitter)
	srv.SetEndpoint(endpoint)
	return srv, emitter
}

// TestDoorLockServer_EmitLockOperation_LockDoor verifies that a
// successful LockDoor invoke fires exactly one LockOperation event
// (0x02) with LockOperationType=Lock(0), OperationSource=Remote(7),
// and FabricIndex/SourceNode lifted from the invoking context. Mirrors
// matter.js 2fc8945be DoorLockServer.ts:1041 (#actuate ends in
// #completeOperation → #emitLockOperation) and :1289-1301 (payload
// assembly).
func TestDoorLockServer_EmitLockOperation_LockDoor(t *testing.T) {
	t.Parallel()
	src := &eventTestSource{observed: true}
	srv, emitter := newWiredServer(t, src, 7)

	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0xAABB})

	if _, err := srv.MatterInvoke(ctx, lockdef.CmdLockDoor, nil); err != nil {
		t.Fatalf("MatterInvoke(LockDoor): %v", err)
	}

	if len(emitter.calls) != 1 {
		t.Fatalf("emitter.calls = %d, want exactly 1", len(emitter.calls))
	}
	c := emitter.calls[0]
	if c.endpoint != 7 {
		t.Errorf("endpoint = %d, want 7", c.endpoint)
	}
	if c.cluster != lockdef.ClusterID {
		t.Errorf("cluster = 0x%04X, want 0x%04X", c.cluster, lockdef.ClusterID)
	}
	if c.event != lockdef.EventLockOperation {
		t.Errorf("event = 0x%02X, want 0x%02X", c.event, lockdef.EventLockOperation)
	}
	if c.priority != contract.EventPriorityCritical {
		t.Errorf("priority = %v, want MatterEventPriorityCritical", c.priority)
	}

	payload, ok := c.data.(lockdef.LockOperationEvent)
	if !ok {
		t.Fatalf("data type = %T, want lockdef.LockOperationEvent", c.data)
	}
	if payload.LockOperationType != 0 {
		t.Errorf("LockOperationType = %d, want 0 (Lock)", payload.LockOperationType)
	}
	if payload.OperationSource != 7 {
		t.Errorf("OperationSource = %d, want 7 (Remote)", payload.OperationSource)
	}
	if !payload.UserIndex.Null {
		t.Errorf("UserIndex = %v, want null", payload.UserIndex)
	}
	if payload.FabricIndex != spec.ValueOf[datatype.FabricIndex](2) {
		t.Errorf("FabricIndex = %v, want 2", payload.FabricIndex)
	}
	if payload.SourceNode != spec.ValueOf[datatype.NodeID](0xAABB) {
		t.Errorf("SourceNode = %v, want 0xAABB", payload.SourceNode)
	}
	if payload.Credentials != nil {
		t.Errorf("Credentials = %v from a server without the User feature, want none", payload.Credentials)
	}
}

// fabricCtx is the context of a CASE requester on fabric 1 without a
// node subject.
func fabricCtx() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
}

// TestDoorLockServer_EmitLockOperation_OperationTypeMapping verifies the
// LockOperationType wire value: 1, Unlock, for UnlockDoor and for UnboltDoor
// (matter.js 2fc8945be DoorLockServer.ts:208-216, :1024-1025).
func TestDoorLockServer_EmitLockOperation_OperationTypeMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		cmdID  datatype.CommandID
		wantOp lockdef.LockOperationTypeEnum
	}{
		{"UnlockDoor", lockdef.CmdUnlockDoor, 1},
		{"UnboltDoor", lockdef.CmdUnboltDoor, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &eventTestSource{observed: true}
			srv, emitter := newWiredServer(t, src, 1)

			if _, err := srv.MatterInvoke(fabricCtx(), tc.cmdID, nil); err != nil {
				t.Fatalf("MatterInvoke(0x%02X): %v", tc.cmdID, err)
			}
			if len(emitter.calls) != 1 {
				t.Fatalf("emitter.calls = %d, want exactly 1", len(emitter.calls))
			}
			payload, ok := emitter.calls[0].data.(lockdef.LockOperationEvent)
			if !ok {
				t.Fatalf("data type = %T, want lockdef.LockOperationEvent", emitter.calls[0].data)
			}
			if payload.LockOperationType != tc.wantOp {
				t.Errorf("LockOperationType = %d, want %d", payload.LockOperationType, tc.wantOp)
			}
		})
	}
}

// TestDoorLockServer_NoFabricIsUnsupportedAccess verifies that a lock
// command without an accessing fabric (a PASE session before AddNOC) is
// refused with UNSUPPORTED_ACCESS before the source is called, and emits
// no event. Mirrors matter.js 2fc8945be DoorLockServer.ts:1017-1022.
func TestDoorLockServer_NoFabricIsUnsupportedAccess(t *testing.T) {
	t.Parallel()
	for _, cmdID := range []uint32{uint32(lockdef.CmdLockDoor), uint32(lockdef.CmdUnlockDoor), uint32(lockdef.CmdUnboltDoor)} {
		src := &eventTestSource{observed: true}
		srv, emitter := newWiredServer(t, src, 3)
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.CommandID(cmdID), nil)
		if got := statusOf(err); got != contract.StatusUnsupportedAccess {
			t.Errorf("0x%02X: status = %v (%v), want UnsupportedAccess", cmdID, got, err)
		}
		if len(src.invoked) != 0 || len(emitter.calls) != 0 {
			t.Errorf("0x%02X: LockInvoke %v, events %d — want neither", cmdID, src.invoked, len(emitter.calls))
		}
	}
}

// TestDoorLockServer_EmitLockOperation_NoSubjectNode verifies that a
// requester with a fabric but no node subject yields a null SourceNode —
// matter.js 2fc8945be DoorLockServer.ts:943-949 (#sourceNode).
func TestDoorLockServer_EmitLockOperation_NoSubjectNode(t *testing.T) {
	t.Parallel()
	src := &eventTestSource{observed: true}
	srv, emitter := newWiredServer(t, src, 3)

	if _, err := srv.MatterInvoke(fabricCtx(), lockdef.CmdLockDoor, nil); err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	if len(emitter.calls) != 1 {
		t.Fatalf("emitter.calls = %d, want exactly 1", len(emitter.calls))
	}
	payload, ok := emitter.calls[0].data.(lockdef.LockOperationEvent)
	if !ok {
		t.Fatalf("data type = %T, want lockdef.LockOperationEvent", emitter.calls[0].data)
	}
	if payload.FabricIndex != spec.ValueOf[datatype.FabricIndex](1) {
		t.Errorf("FabricIndex = %v, want 1", payload.FabricIndex)
	}
	if !payload.SourceNode.Null {
		t.Errorf("SourceNode = %v, want null", payload.SourceNode)
	}
}

// lockOperationError returns the single LockOperationError payload the
// emitter recorded.
func lockOperationError(t *testing.T, emitter *fakeEventEmitter) lockdef.LockOperationErrorEvent {
	t.Helper()
	if len(emitter.calls) != 1 {
		t.Fatalf("emitter.calls = %d, want exactly 1", len(emitter.calls))
	}
	c := emitter.calls[0]
	if c.event != lockdef.EventLockOperationError || c.priority != contract.EventPriorityCritical {
		t.Fatalf("event 0x%02X priority %v, want LockOperationError (0x03), critical", c.event, c.priority)
	}
	payload, ok := c.data.(lockdef.LockOperationErrorEvent)
	if !ok {
		t.Fatalf("data type = %T, want lockdef.LockOperationErrorEvent", c.data)
	}
	return payload
}

func statusOf(err error) contract.Status {
	var sc im.StatusCodeError
	if errors.As(err, &sc) {
		return sc.MatterStatusCode()
	}
	return 0
}

// TestDoorLockServer_InvokeErrorEmitsLockOperationError verifies that a
// failing LockInvoke emits LockOperationError (OperationError Unspecified,
// the requester's fabric and node) and answers FAILURE — or the error's
// own IM status when it carries one — without a DataVersion bump. Mirrors
// matter.js 2fc8945be DoorLockServer.ts:1033-1038 (hardwareFailureReason
// :1610-1629 picks Unspecified for an error that is not a
// LockOperationFailedError); matter.js answers FAILURE in both cases
// (BD-Matter-DoorLock-HostFailureStatus).
func TestDoorLockServer_InvokeErrorEmitsLockOperationError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want contract.Status
	}{
		{errInvokeFailed, contract.StatusFailure},
		{spec.Errorf(contract.StatusBusy, "busy"), contract.StatusBusy},
	} {
		src := &eventTestSource{observed: true, invokeErr: tc.err}
		srv, emitter := newWiredServer(t, src, 4)
		dvBefore := srv.MatterDataVersion()

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0xAABB})
		_, err := srv.MatterInvoke(ctx, lockdef.CmdUnboltDoor, nil)
		if got := statusOf(err); got != tc.want {
			t.Errorf("%v: status = %v (%v), want %v", tc.err, got, err, tc.want)
		}
		ev := lockOperationError(t, emitter)
		if ev.LockOperationType != lockdef.LockOperationTypeUnlock || ev.OperationSource != lockdef.OperationSourceRemote ||
			ev.OperationError != lockdef.OperationErrorUnspecified {
			t.Errorf("payload = %+v, want Unlock / Remote / Unspecified", ev)
		}
		if !ev.UserIndex.Null || ev.FabricIndex != spec.ValueOf(datatype.FabricIndex(2)) || ev.SourceNode != spec.ValueOf(datatype.NodeID(0xAABB)) {
			t.Errorf("payload = %+v, want UserIndex null, FabricIndex 2, SourceNode 0xAABB", ev)
		}
		if ev.Credentials != nil {
			t.Error("Credentials present, want absent (no USR)")
		}
		if srv.MatterDataVersion() != dvBefore {
			t.Error("DataVersion bumped despite failed invoke")
		}
	}
}

// TestDoorLockServer_NoRemoteLockUnlockRefusesRemoteOperations verifies
// that with OperatingMode NoRemoteLockUnlock (3) every lock command emits
// LockOperationError (Unspecified) and answers FAILURE without calling
// the source. Mirrors matter.js 2fc8945be DoorLockServer.ts:1050-1057
// (#authorize: Privacy or NoRemoteLockUnlock); Privacy is not a supported
// mode here (SupportedOperatingModes 0xFFF6), so it cannot be written.
func TestDoorLockServer_NoRemoteLockUnlockRefusesRemoteOperations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmdID  datatype.CommandID
		wantOp lockdef.LockOperationTypeEnum
	}{
		{lockdef.CmdLockDoor, lockdef.LockOperationTypeLock},
		{lockdef.CmdUnlockDoor, lockdef.LockOperationTypeUnlock},
		{lockdef.CmdUnboltDoor, lockdef.LockOperationTypeUnlock},
	} {
		src := &eventTestSource{observed: true}
		srv, emitter := newWiredServer(t, src, 5)
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lockdef.AttrOperatingMode, uint8(3)); err != nil {
			t.Fatalf("write OperatingMode=3: %v", err)
		}
		_, err := srv.MatterInvoke(fabricCtx(), tc.cmdID, nil)
		if got := statusOf(err); got != contract.StatusFailure {
			t.Errorf("0x%02X: status = %v (%v), want Failure", tc.cmdID, got, err)
		}
		if len(src.invoked) != 0 {
			t.Errorf("0x%02X: LockInvoke called %v, want not called", tc.cmdID, src.invoked)
		}
		ev := lockOperationError(t, emitter)
		if ev.LockOperationType != tc.wantOp || ev.OperationError != lockdef.OperationErrorUnspecified ||
			ev.FabricIndex != spec.ValueOf(datatype.FabricIndex(1)) || !ev.SourceNode.Null {
			t.Errorf("0x%02X: payload = %+v, want type %d, Unspecified, fabric 1, no node", tc.cmdID, ev, tc.wantOp)
		}
	}
}

// TestDoorLockServer_EmitLockOperation_NoEmitterWired verifies that
// MatterInvoke succeeds without panicking when no emitter has been
// wired via [lock.DoorLockServer.SetMatterEventEmitter] — the
// no-op default before the bridge assembles the topology.
func TestDoorLockServer_EmitLockOperation_NoEmitterWired(t *testing.T) {
	t.Parallel()
	src := &eventTestSource{observed: true}
	srv := mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: src}))

	if _, err := srv.MatterInvoke(fabricCtx(), lockdef.CmdLockDoor, nil); err != nil {
		t.Fatalf("MatterInvoke without emitter: %v", err)
	}
}

// TestDoorLockServer_MatterEvents_AdvertisesThreeEvents verifies that
// The description's Events() returns exactly the three conformance-M DoorLock
// event IDs (DoorLockAlarm 0x00, LockOperation 0x02,
// LockOperationError 0x03).
func TestDoorLockServer_MatterEvents_AdvertisesThreeEvents(t *testing.T) {
	t.Parallel()
	srv := mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: &eventTestSource{observed: true}}))

	got := srv.MatterDescribe().Events
	want := map[uint32]bool{
		uint32(lockdef.EventDoorLockAlarm):      true,
		uint32(lockdef.EventLockOperation):      true,
		uint32(lockdef.EventLockOperationError): true,
	}
	if len(got) != len(want) {
		t.Fatalf("description Events = %v (len %d), want %d distinct ids", got, len(got), len(want))
	}
	for _, id := range got {
		if !want[uint32(id)] {
			t.Errorf("description Events contains unexpected id 0x%02X", id)
		}
		delete(want, uint32(id))
	}
	if len(want) != 0 {
		t.Errorf("description Events missing ids: %v", want)
	}
}

// The StateSource operations, recorded as the command each one is.
func (s *eventTestSource) LockDoor(ctx context.Context) error {
	return s.LockInvoke(ctx, lockdef.CmdLockDoor)
}

func (s *eventTestSource) UnlockDoor(ctx context.Context) error {
	return s.LockInvoke(ctx, lockdef.CmdUnlockDoor)
}

func (s *eventTestSource) UnboltDoor(ctx context.Context) error {
	return s.LockInvoke(ctx, lockdef.CmdUnboltDoor)
}
