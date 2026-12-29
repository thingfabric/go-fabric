// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// trackerLog records the attempt tracker's calls and the closer's, in order.
type trackerLog struct {
	mu     sync.Mutex
	events []string
}

func (l *trackerLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *trackerLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

func newTrackedGC(t *testing.T) (*core.GeneralCommissioning, *trackerLog) {
	t.Helper()
	gc, err := core.NewGeneralCommissioning(core.GeneralCommissioningConfig{
		Version:            versiontest.Profile(),
		BasicInformation:   core.NewTestBasicInformation(),
		FailSafeContext:    core.NewTestFailSafe(),
		LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, FailSafeExpiryLengthSeconds: 900,
	})
	if err != nil {
		t.Fatal(err)
	}
	log := &trackerLog{}
	gc.SetFailSafeAttemptTrackerForTest(func(_ context.Context, started bool) {
		if started {
			log.add("start")
		} else {
			log.add("closed")
		}
	})
	gc.SetFailSafeSessionCloserForTest(func(context.Context) []datatype.SessionID {
		log.add("end")
		return nil
	})
	return gc, log
}

func armOver(ctx context.Context, t *testing.T, gc *core.GeneralCommissioning, expiry uint16) {
	t.Helper()
	resp, err := gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: expiry})
	if err != nil {
		t.Fatal(err)
	}
	if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe(%d) = %d", expiry, code)
	}
}

// TestGeneralCommissioning_FailSafeAttemptTracker: the tracker hears every
// start of a fail-safe context — where matter.js
// GeneralCommissioningServer.ts:101-113 at 2fc8945be calls
// DeviceCommissioner.beginTimed — and no extend, before the context's end
// reaches the session closer, and the server's Close.
func TestGeneralCommissioning_FailSafeAttemptTracker(t *testing.T) {
	t.Parallel()
	pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	t.Run("ArmFailSafe starts a context once; an extend starts none", func(t *testing.T) {
		t.Parallel()
		gc, log := newTrackedGC(t)
		armOver(pase, t, gc, 60)
		armOver(pase, t, gc, 120) // extend
		armOver(pase, t, gc, 0)   // ends it
		if got, want := log.get(), []string{"start", "end"}; !slices.Equal(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})

	t.Run("the internal arms start a context once", func(t *testing.T) {
		t.Parallel()
		gc, log := newTrackedGC(t)
		if err := gc.Ctl().ArmOnPaseSession(ctx, 7); err != nil {
			t.Fatal(err)
		}
		if err := gc.Ctl().ArmOnPaseSession(ctx, 7); err != nil { // extend
			t.Fatal(err)
		}
		gc.Ctl().ExpireFailSafe(ctx)
		if err := gc.Ctl().ArmFailSafeFor(ctx, 60, 0); err != nil {
			t.Fatal(err)
		}
		gc.Ctl().ExpireFailSafe(ctx)
		if got, want := log.get(), []string{"start", "end", "start", "end"}; !slices.Equal(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})

	t.Run("Close tells the tracker before the stop's expiry", func(t *testing.T) {
		t.Parallel()
		gc, log := newTrackedGC(t)
		armOver(pase, t, gc, 60)
		if err := gc.Close(ctx); err != nil {
			t.Fatal(err)
		}
		gc.Ctl().ExpireFailSafe(ctx)
		if got, want := log.get(), []string{"start", "closed", "end"}; !slices.Equal(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})

	t.Run("an arm refused over CASE with a window open starts nothing", func(t *testing.T) {
		t.Parallel()
		gc, log := newTrackedGC(t)
		gc.SetIsCommissioningWindowOpenForTest(func() bool { return true })
		resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		if err != nil {
			t.Fatal(err)
		}
		if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorBusyWithOtherAdmin {
			t.Fatalf("ArmFailSafe over CASE = %d, want BusyWithOtherAdmin", code)
		}
		if got := log.get(); len(got) != 0 {
			t.Fatalf("events = %v, want none", got)
		}
	})
}
