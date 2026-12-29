// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
)

// versionedRecorder answers every read with Success, records every write
// and reports version as the cluster's current DataVersion.
type versionedRecorder struct {
	testCapabilities

	version uint32
	written int
}

// Version implements [im.Dispatcher].
func (*versionedRecorder) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *versionedRecorder) Read(_ context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	return []ReadResult{{Path: p, Status: contract.StatusSuccess, DataVersion: datatype.DataVersion(d.version), HasDataVersion: true}}
}

func (d *versionedRecorder) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	d.written++
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

func (d *versionedRecorder) Invoke(context.Context, contract.Subject, ConcreteCommandPath, any) InvokeResult {
	return InvokeResult{}
}

func (d *versionedRecorder) CurrentDataVersion(context.Context, datatype.EndpointNumber, datatype.ClusterID) (datatype.DataVersion, bool) {
	return datatype.DataVersion(d.version), true
}

// TestWriteParity_DataVersionZeroIsCompared: a DataVersion that is present is compared whatever its
// value, 0 included — matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts:261-264 at 2fc8945be (`if (version
// !== undefined && version !== cluster.version) … DataVersionMismatch`), connectedhomeip
// src/app/WriteHandler.cpp:817-825 at 043d5633 (`if (aPath.mDataVersion.HasValue())`). A cluster
// whose version is 0 accepts a write that names 0.
func TestWriteParity_DataVersionZeroIsCompared(t *testing.T) {
	t.Parallel()
	// BasicInformation NodeLabel: writable, not timed.
	path := ConcreteAttributePath{Endpoint: 0, HasEndpoint: true, Cluster: 0x0028, HasCluster: true, Attribute: 0x0005, HasAttribute: true}
	for _, c := range []struct {
		name    string
		current uint32
		named   uint32
		want    contract.Status
	}{
		{name: "0 against a non-zero version", current: 0x1234, named: 0, want: contract.StatusDataVersionMismatch},
		{name: "1 against version 0", current: 0, named: 1, want: contract.StatusDataVersionMismatch},
		{name: "0 against version 0", current: 0, named: 0, want: contract.StatusSuccess},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := &versionedRecorder{version: c.current}
			wr := HandleWrite(unchecked(), d, contract.SubjectOf(unchecked()), WriteRequest{Writes: []AttributeWrite{{
				Path: path, Value: AttributeValue{Value: "x"}, DataVersion: datatype.DataVersion(c.named), HasDataVersion: true,
			}}}).Response
			if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != c.want {
				t.Fatalf("responses %+v, want one with %v", wr.Responses, c.want)
			}
			if wantWritten := c.want == contract.StatusSuccess; (d.written == 1) != wantWritten {
				t.Fatalf("written %d times, want written %v", d.written, wantWritten)
			}
		})
	}
}
