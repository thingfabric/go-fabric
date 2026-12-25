// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package netinfra_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// The subject descriptors of the cases: a CASE session on fabric 1, a PASE
// session, a group message. connectedhomeip's tests hand theirs to
// ClusterTester (SetSubjectDescriptor,
// src/app/server-cluster/testing/ClusterTester.h:432-435).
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

func (d *dirtyList) empty() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.ids) == 0
}

func (d *dirtyList) clear() {
	d.mu.Lock()
	d.ids = nil
	d.mu.Unlock()
}

// clusterAttributes is the cluster's own attributes of its AttributeList:
// chip's IsAttributesListEqualTo adds the globals itself.
func clusterAttributes(srv contract.ClusterServer) []datatype.AttributeID {
	var out []datatype.AttributeID
	for _, id := range srv.MatterDescribe().Attributes {
		if id < 0xF000 {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func mustT(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
