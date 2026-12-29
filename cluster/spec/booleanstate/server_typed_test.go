// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package booleanstate_test

import (
	"context"
	"errors"
	"testing"

	booleanstatedef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

type emitted struct {
	endpoint  datatype.EndpointNumber
	clusterID datatype.ClusterID
	eventID   datatype.EventID
	data      any
	priority  contract.EventPriority
}

type recorder struct{ events []emitted }

func (r *recorder) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, eventID datatype.EventID, data any, priority contract.EventPriority) {
	r.events = append(r.events, emitted{endpoint, clusterID, eventID, data, priority})
}

// TestTypedRecord: the typed event goes out through the server's EmitEvent
// on the endpoint it is mounted on, with the definition's priority; an
// event outside the EventList is refused, and a server without EmitEvent
// is refused with ErrNoEvents. (LevelControl, the cluster of the other
// hand-written typed test, defines no event at the matter.js pin.)
func TestTypedRecord(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(booleanstatedef.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(booleanstatedef.FeatureChangeEvent)}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(3)
	s := wrapseam.Wrap[booleanstatedef.Server](srv)
	if err := s.RecordStateChange(context.Background(), booleanstatedef.StateChangeEvent{StateValue: true}); err != nil {
		t.Fatal(err)
	}
	want := emitted{3, booleanstatedef.ClusterID, booleanstatedef.EventStateChange, booleanstatedef.StateChangeEvent{StateValue: true}, srv.EventPriority(booleanstatedef.EventStateChange)}
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Errorf("emitted %+v, want %+v", rec.events, want)
	}

	plain, err := specserver.New(booleanstatedef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	plain.SetMatterEventEmitter(rec)
	plain.SetEndpoint(3)
	if err := wrapseam.Wrap[booleanstatedef.Server](plain).RecordStateChange(context.Background(), booleanstatedef.StateChangeEvent{}); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event outside the EventList: %v", err)
	}
	if err := wrapseam.Wrap[booleanstatedef.Server](struct{ contract.ClusterServer }{srv}).RecordStateChange(context.Background(), booleanstatedef.StateChangeEvent{}); !errors.Is(err, specserver.ErrNoEvents) {
		t.Errorf("a server without EmitEvent: %v", err)
	}
}
