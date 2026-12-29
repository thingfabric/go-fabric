// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// cancelAwareContact is a contact source that honours its caller's ctx,
// as a per-read provider may, and hands its notifications the ctx the
// test names.
type cancelAwareContact struct {
	mu sync.Mutex
	cb func(context.Context)
}

func (*cancelAwareContact) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementContact
}

func (*cancelAwareContact) MatterBoolValue(ctx context.Context) (value, observed bool) {
	if ctx.Err() != nil {
		return false, false
	}
	return true, true
}

func (s *cancelAwareContact) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	s.cb = cb
	s.mu.Unlock()
	return func() {}
}

func (s *cancelAwareContact) notify(ctx context.Context) {
	s.mu.Lock()
	cb := s.cb
	s.mu.Unlock()
	cb(ctx)
}

// TestCancelledHostNotificationKeepsStateValue: a host notification is a
// host call — its cancellation does not reach the held BooleanState's
// read of the source.
func TestCancelledHostNotificationKeepsStateValue(t *testing.T) {
	t.Parallel()
	s := &cancelAwareContact{}
	h, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{Version: versiontest.Profile(), Source: s})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.MatterStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, _ := h.Value(bsdef.AttrStateValue)
	if before != true {
		t.Fatalf("StateValue %v after start, want true", before)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.notify(ctx)
	if after, _ := h.Value(bsdef.AttrStateValue); after != before {
		t.Errorf("a cancelled host notification moved StateValue %v -> %v", before, after)
	}
}
