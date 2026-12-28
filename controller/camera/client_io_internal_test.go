// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/datatype"
)

// TestClientIOTimePush: without a host push, the time pushed to a camera
// that refused an offer for its clock is SetUTCTime on its root endpoint,
// the controller's clock in microseconds since the Matter epoch with its
// source, Admin. A camera that declines it, and a clock before the fabric's
// start, are errors: the offer is not sent again.
func TestClientIOTimePush(t *testing.T) {
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	var got tsdef.SetUtcTimeRequest
	var where target
	io := &clientIO{clk: clocktest.New(at), link: &scriptedLink{send: func(_ context.Context, t target, cluster datatype.ClusterID, command datatype.CommandID, fields spec.Encodable) (any, error) {
		if cluster == tsdef.ClusterID && command == tsdef.CmdSetUtcTime {
			got, where = fields.(tsdef.SetUtcTimeRequest), t
		}
		return nil, nil
	}}}
	if err := io.syncTime(context.Background(), 5); err != nil {
		t.Fatal(err)
	}
	us, _ := clock.MatterMicros(at)
	if where != (target{nodeID: 5}) || got.UtcTime != us || got.Granularity != tsdef.GranularityMillisecondsGranularity || got.TimeSource == nil || *got.TimeSource != tsdef.TimeSourceAdmin {
		t.Errorf("pushed %+v to %+v", got, where)
	}
	got = tsdef.SetUtcTimeRequest{}
	io.floor = at.Add(time.Second)
	if err := io.syncTime(context.Background(), 5); !errors.Is(err, timesync.ErrClock) || got.UtcTime != 0 {
		t.Errorf("a clock before the floor: %v, pushed %+v", err, got)
	}
	io.floor = time.Time{}
	declined := uint8(tsdef.StatusCodeTimeNotAccepted)
	io.link = &scriptedLink{send: func(context.Context, target, datatype.ClusterID, datatype.CommandID, spec.Encodable) (any, error) {
		return nil, &interaction.StatusError{Status: contract.StatusFailure, ClusterStatus: &declined, Received: true}
	}}
	if err := io.syncTime(context.Background(), 5); !errors.Is(err, errTimeDeclined) {
		t.Errorf("a camera that declines: %v", err)
	}
}

// TestClientIOAbandon: a session given up and not ended leaves the
// requestor's table, and the next batch end sweeps its endpoint again.
func TestClientIOAbandon(t *testing.T) {
	f := newPSFixture()
	f.batch()
	_ = f.upsert(context.Background(), trackedSession(func(s *wrdef.WebRTCSessionStruct) { s.Id = 9 }))
	f.svc.m.provider.abandon(sessionKey{target{datatype.NodeID(psCamera), datatype.EndpointNumber(psEndpoint)}, 9})
	if len(f.sessions()) != 0 {
		t.Errorf("requestor %+v", f.sessions())
	}
}
