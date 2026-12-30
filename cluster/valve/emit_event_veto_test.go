// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"

	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/datatype"
)

// TestEmitEventOnTheMountedEndpoint: EmitEvent — the typed Record<Event>
// — answers ErrNotMounted until the bridge gives the server its emitter
// and endpoint, then emits there.
func TestEmitEventOnTheMountedEndpoint(t *testing.T) {
	t.Parallel()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: fullyObservedHost(), Events: []datatype.EventID{valvedef.EventValveFault}}))
	if err := srv.EmitEvent(context.Background(), valvedef.EventValveFault, valvedef.ValveFaultEvent{}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Fatalf("EmitEvent before mounting: %v, want ErrNotMounted", err)
	}
	log := &eventLog{}
	srv.SetMatterEventEmitter(log)
	srv.SetEndpoint(6)
	if err := wrapseam.Wrap[valvedef.Server](srv).RecordValveFault(context.Background(), valvedef.ValveFaultEvent{}); err != nil {
		t.Fatal(err)
	}
	if got := log.all(); len(got) != 1 || got[0].endpoint != 6 {
		t.Errorf("emitted %+v, want one ValveFault on endpoint 6", got)
	}
}

// TestDefaultOpenLevelVetoHearsAChangeOnly: the held DefaultOpenLevel
// reaches no veto, a change does and is refused.
func TestDefaultOpenLevelVetoHearsAChangeOnly(t *testing.T) {
	t.Parallel()
	host := newLevelHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host, Features: valvedef.FeatureLevel, Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel}}))
	refusal := errors.New("no")
	calls := 0
	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { calls++; return refusal })
	held := uint64(host.DefaultOpenLevel(context.Background()))
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrDefaultOpenLevel, held); err != nil || calls != 0 {
		t.Errorf("held level: %v, %d veto calls", err, calls)
	}
	next := uint64(50)
	if next == held {
		next = 60
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrDefaultOpenLevel, next); !errors.Is(err, refusal) {
		t.Errorf("a change: %v, want the veto", err)
	}
}
