// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package threadbr_test

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/thread"
)

// The subjects of the cases: a CASE session on fabric 1, a PASE session, a
// group message. chip's cases set theirs through ClusterTester's
// SetSubjectDescriptor (ClusterTester.h:432).
func caseCtx() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1122})
}

func paseCtx() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 1})
}

func groupCtx() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 1, Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true}})
}

// statusOf is the IM status err carries; Success for nil, Failure for an
// error that carries none.
func statusOf(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	var sc im.StatusCodeError
	if errors.As(err, &sc) {
		return sc.MatterStatusCode()
	}
	return contract.StatusFailure
}

// chipDataset is the valid dataset of chip's
// TestThreadBorderRouterManagementCluster.cpp:313-318 at 043d5633 (Active
// Timestamp 0, Channel 11, "OpenThread", PAN ID 0xc115).
var chipDataset = []byte{
	0x0e, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x0b, 0x35, 0x06,
	0x00, 0x04, 0x00, 0x1f, 0xff, 0xe0, 0x02, 0x08, 0xde, 0xaa, 0x00, 0xbe, 0xef, 0x00, 0xca, 0xef, 0x07,
	0x08, 0xfd, 0xde, 0xad, 0x00, 0xbe, 0xef, 0x00, 0x00, 0x05, 0x10, 0xb7, 0x28, 0x08, 0x04, 0x85, 0xcf,
	0xc5, 0x25, 0x7f, 0x68, 0x4c, 0x54, 0x9d, 0x6a, 0x57, 0x5e, 0x03, 0x0a, 0x4f, 0x70, 0x65, 0x6e, 0x54,
	0x68, 0x72, 0x65, 0x61, 0x64, 0x01, 0x02, 0xc1, 0x15, 0x04, 0x10, 0xcb, 0x13, 0x47, 0xeb, 0x0c, 0xd4,
	0xb3, 0x5c, 0xd1, 0x42, 0xda, 0x5e, 0x6d, 0xf1, 0x8b, 0x88, 0x0c, 0x04, 0x02, 0xa0, 0xf7, 0xf8,
}

// timestamped is a dataset that carries only an Active Timestamp of ts: what
// chip's MockDelegate::GetDataset builds with SetActiveTimestamp
// (TestThreadBorderRouterManagementCluster.cpp:71-82).
func timestamped(ts uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{0x0e, 0x08}, ts)
}

// pendingDataset is chipDataset with a Pending Timestamp of ts and a Delay
// Timer of 30 s, which a SetPendingDatasetRequest needs.
func pendingDataset(ts uint64) []byte {
	ds := append(slices.Clone(chipDataset), 0x33, 0x08)
	return append(binary.BigEndian.AppendUint64(ds, ts), 0x34, 0x04, 0x00, 0x00, 0x75, 0x30)
}

// withoutTLV is ds without its sub-TLVs of type typ.
func withoutTLV(ds []byte, typ byte) []byte {
	var out []byte
	for i := 0; i < len(ds); i += 2 + int(ds[i+1]) {
		if ds[i] != typ {
			out = append(out, ds[i:i+2+int(ds[i+1])]...)
		}
	}
	return out
}

// fakeBorderRouter is chip's MockDelegate
// (TestThreadBorderRouterManagementCluster.cpp:51-125) as a BorderRouter: the
// name "MockBR", a 16-byte agent id, Thread version 1, the interface enabled,
// an active dataset with Active Timestamp 12345 and an empty pending one; a
// dataset it activated is its active one from then on. deferActivation keeps
// an activation waiting until release or the server ends it, deferPending a
// pending dataset's set alike, holdRevert the revert until it is closed;
// notFound answers no active dataset (CHIP_ERROR_NOT_FOUND).
type fakeBorderRouter struct {
	panics          atomic.Bool // SetActiveDataset panics
	revertPanics    atomic.Bool // RevertActiveDataset panics
	readPanics      atomic.Bool // Dataset panics once an activation returned
	mu              sync.Mutex
	name            string
	agentID         []byte
	agentErr        error
	version         uint16
	enabled         bool
	enabledErr      error
	active, pending []byte
	notFound        bool
	datasetErr      error
	activateErr     error
	pendingErr      error
	deferActivation bool
	started         chan []byte
	release         chan error
	deferPending    bool
	pendingStarted  chan struct{}
	releasePending  chan error
	holdRevert      chan struct{}
	revertErr       error
	reverts         int
	commits         int
	setPending      []byte
	diag            thread.NodeDiagnostics
	diagErr         error
}

func newFake() *fakeBorderRouter {
	return &fakeBorderRouter{
		name: "MockBR", agentID: make([]byte, 16), version: 1, enabled: true,
		active: timestamped(12345), pending: []byte{},
		started: make(chan []byte, 8), release: make(chan error, 1),
		pendingStarted: make(chan struct{}, 8), releasePending: make(chan error, 1),
	}
}

func (f *fakeBorderRouter) BorderRouterName(context.Context) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.name
}

func (f *fakeBorderRouter) BorderAgentID(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.agentID), f.agentErr
}

func (f *fakeBorderRouter) ThreadVersion(context.Context) (uint16, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version, nil
}

func (f *fakeBorderRouter) InterfaceEnabled(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled, f.enabledErr
}

func (f *fakeBorderRouter) Dataset(_ context.Context, pending bool) ([]byte, error) {
	if f.readPanics.Load() && len(f.started) > 0 {
		panic("the driver cannot read")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.datasetErr != nil:
		return nil, f.datasetErr
	case pending:
		return slices.Clone(f.pending), nil
	case f.notFound:
		return nil, nil
	}
	return slices.Clone(f.active), nil
}

func (f *fakeBorderRouter) SetActiveDataset(ctx context.Context, dataset []byte) error {
	f.mu.Lock()
	wait, err := f.deferActivation, f.activateErr
	f.mu.Unlock()
	f.started <- dataset
	if f.panics.Load() {
		panic("the border router's driver")
	}
	if wait {
		select {
		case err = <-f.release:
		case <-ctx.Done():
			// chip's mCompleteOnRevert: the delegate completes the kept
			// callback with CHIP_ERROR_CANCELLED.
			return ctx.Err()
		}
	}
	if err == nil {
		f.set(func(f *fakeBorderRouter) { f.active, f.notFound = dataset, false })
	}
	return err
}

func (f *fakeBorderRouter) CommitActiveDataset(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits++
	return nil
}

func (f *fakeBorderRouter) RevertActiveDataset(context.Context) error {
	if f.revertPanics.Load() {
		panic("the driver is broken")
	}
	f.mu.Lock()
	f.reverts++
	hold, err := f.holdRevert, f.revertErr
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if err == nil {
		f.set(func(f *fakeBorderRouter) { f.active, f.notFound = nil, true })
	}
	return err
}

func (f *fakeBorderRouter) SetPendingDataset(ctx context.Context, dataset []byte) error {
	f.mu.Lock()
	wait, err := f.deferPending, f.pendingErr
	f.setPending = dataset
	f.mu.Unlock()
	f.pendingStarted <- struct{}{}
	if !wait {
		return err
	}
	select {
	case err := <-f.releasePending:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeBorderRouter) counts() (reverts, commits int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reverts, f.commits
}

func (f *fakeBorderRouter) Diagnostics(context.Context) (thread.NodeDiagnostics, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.diag, f.diagErr
}

func (f *fakeBorderRouter) set(fn func(f *fakeBorderRouter)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// breadcrumbs is chip's MockBreadcrumbTracker
// (TestThreadBorderRouterManagementCluster.cpp:127-137).
type breadcrumbs struct {
	mu     sync.Mutex
	value  uint64
	called bool
}

func (b *breadcrumbs) set(v uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.value, b.called = v, true
}

func (b *breadcrumbs) get() (uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.value, b.called
}

// dirtyList is chip's ClusterTester dirty list: the attributes the
// server reported changed.
type dirtyList struct {
	mu  sync.Mutex
	ids []datatype.AttributeID
}

func watch(srv contract.AttributeChangeNotifier) *dirtyList {
	d := &dirtyList{}
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		d.mu.Lock()
		d.ids = append(d.ids, c.Attributes...)
		d.mu.Unlock()
	})
	return d
}

func (d *dirtyList) has(id uint32) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Contains(d.ids, datatype.AttributeID(id))
}

func mustT(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
