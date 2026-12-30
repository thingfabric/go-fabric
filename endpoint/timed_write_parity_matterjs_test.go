// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package endpoint

// Per-attribute timed writes, after matter.js
// packages/protocol/src/action/server/AttributeWriteResponse.ts at 2fc8945be:
// a concrete write to an attribute with the timed access quality outside a
// timed interaction answers NeedsTimedInteraction after the writability
// verdict and the access check (:238-254); a wildcard write skips the
// attribute silently (:350-352); inside a timed interaction it is applied.
// connectedhomeip answers a concrete write the same (NeedsTimedInteraction,
// src/app/WriteHandler.cpp:797-801 at 043d5633). No attribute of the
// snapshot at the pin carries the quality (schema/timed_gen.go
// timedWritePaths is empty), so the test marks OnOff.OnTime (0x4001,
// writable) timed through the dispatcher's timedWrite field.

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func TestTimedWriteParity(t *testing.T) {
	t.Parallel()
	const onOff, onTime = uint32(0x0006), uint32(0x4001)
	timedOnTime := func(c datatype.ClusterID, a datatype.AttributeID) bool {
		return c == datatype.ClusterID(onOff) && a == datatype.AttributeID(onTime)
	}
	wildcardEndpoint := im.ConcreteAttributePath{Cluster: datatype.ClusterID(onOff), Attribute: datatype.AttributeID(onTime), HasCluster: true, HasAttribute: true}
	wildcardAttribute := im.ConcreteAttributePath{Endpoint: 2, Cluster: datatype.ClusterID(onOff), HasEndpoint: true, HasCluster: true}
	deny := func(datatype.EndpointNumber, datatype.ClusterID, datatype.AttributeID) contract.Status {
		return contract.StatusUnsupportedAccess
	}
	for _, c := range []struct {
		name      string
		ctx       context.Context
		path      im.ConcreteAttributePath
		authorize im.WriteAuthorizer
		want      []contract.Status // one per result; nil is no result
		applied   bool
	}{
		{"concrete, untimed: NeedsTimedInteraction", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE}), concreteAttrPath(2, datatype.ClusterID(onOff), datatype.AttributeID(onTime)), nil, []contract.Status{contract.StatusNeedsTimedInteraction}, false},
		{"concrete, timed: applied", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Timed: true}), concreteAttrPath(2, datatype.ClusterID(onOff), datatype.AttributeID(onTime)), nil, []contract.Status{contract.StatusSuccess}, true},
		{"concrete, untimed, access denied: the access status first", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE}), concreteAttrPath(2, datatype.ClusterID(onOff), datatype.AttributeID(onTime)), deny, []contract.Status{contract.StatusUnsupportedAccess}, false},
		{"wildcard endpoint, untimed: skipped", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE}), wildcardEndpoint, nil, nil, false},
		{"wildcard attribute, untimed: skipped", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE}), wildcardAttribute, nil, nil, false},
		{"wildcard attribute, timed: applied", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Timed: true}), wildcardAttribute, nil, []contract.Status{contract.StatusSuccess}, true},
		{"the node itself: no timed check, applied", contract.WithSubject(context.Background(), contract.InternalSubject()), concreteAttrPath(2, datatype.ClusterID(onOff), datatype.AttributeID(onTime)), nil, []contract.Status{contract.StatusSuccess}, true},
		{"no subject: refused", context.Background(), concreteAttrPath(2, datatype.ClusterID(onOff), datatype.AttributeID(onTime)), nil, []contract.Status{contract.StatusUnsupportedAccess}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := &recordingServer{id: onOff, attrs: []datatype.AttributeID{datatype.AttributeID(onTime)}}
			d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: recordingSource{srv: srv}}))
			d.timedWrite = &timedWriteTable{isTimed: timedOnTime}
			results := d.WriteAuthorized(c.ctx, contract.SubjectOf(c.ctx), c.path, im.AttributeValue{Value: uint16(5)}, c.authorize)
			if len(results) != len(c.want) {
				t.Fatalf("results %+v, want statuses %v", results, c.want)
			}
			for i, r := range results {
				if r.Status != c.want[i] {
					t.Errorf("result %d: status %v, want %v", i, r.Status, c.want[i])
				}
			}
			if got := recordedWrite(srv.writeCalls, datatype.AttributeID(onTime)); got != c.applied {
				t.Errorf("applied %t, want %t (calls %v)", got, c.applied, srv.writeCalls)
			}
		})
	}
	// Without the injection the pin's table is in force: OnTime is not timed.
	srv := &recordingServer{id: onOff, attrs: []datatype.AttributeID{datatype.AttributeID(onTime)}}
	d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: recordingSource{srv: srv}}))
	if r := d.Write(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE}), contract.Subject{AuthMode: datatype.AuthModeCASE}, concreteAttrPath(2, datatype.ClusterID(onOff), datatype.AttributeID(onTime)), im.AttributeValue{Value: uint16(5)}); len(r) != 1 || r[0].Status != contract.StatusSuccess {
		t.Fatalf("untimed write with the schema's table: %+v, want applied", r)
	}
}
