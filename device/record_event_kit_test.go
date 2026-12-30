// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

type countingEmitter struct{ n int }

func (e *countingEmitter) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	e.n++
}

// TestRecordEventWorksOnEveryMountedKitServer: every server the device
// kit builds with its defaults that lists an event, mounted as the
// bridge mounts it (its emitter, then its endpoint), emits through
// EmitEvent — the call the typed Record<Event> makes — on its endpoint:
// no server answers specserver.ErrNoEvents (no EmitEvent) or
// specserver.ErrNotMounted.
func TestRecordEventWorksOnEveryMountedKitServer(t *testing.T) {
	t.Parallel()
	checked, built := 0, 0
	for _, ty := range device.Types(versiontest.Profile()) {
		dev, err := device.New(context.Background(), ty, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("rec:" + ty.Name), Name: ty.Name, Logger: slog.New(slog.DiscardHandler)}, device.InitialFor(ty.Name)...)
		if err != nil {
			continue // a type whose defaults need a feature selection or a port
		}
		built++
		for _, srv := range dev.Servers() {
			if len(srv.MatterDescribe().Events) == 0 {
				continue
			}
			em := &countingEmitter{}
			if r, ok := srv.(contract.EventReceiver); ok {
				r.SetMatterEventEmitter(em)
			}
			if r, ok := srv.(contract.EndpointReceiver); ok {
				r.SetEndpoint(5)
			}
			checked++
			emitter, ok := srv.(interface {
				EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error
			})
			if !ok {
				t.Errorf("%s: %T (cluster 0x%04X) has no EmitEvent: Record<Event> answers specserver.ErrNoEvents", ty.Name, srv, srv.MatterDescribe().ID)
				continue
			}
			if err := emitter.EmitEvent(context.Background(), srv.MatterDescribe().Events[0], nil); errors.Is(err, specserver.ErrNotMounted) || errors.Is(err, specserver.ErrNoEvents) {
				t.Errorf("%s: %T (cluster 0x%04X) mounted: EmitEvent %v", ty.Name, srv, srv.MatterDescribe().ID, err)
			}
		}
	}
	if built < 60 || checked < 10 {
		t.Fatalf("the walk broke: %d device types built, %d event servers checked", built, checked)
	}
	t.Logf("%d event servers checked over %d device types", checked, built)
}
