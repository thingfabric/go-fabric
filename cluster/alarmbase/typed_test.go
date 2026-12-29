// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package alarmbase_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
	dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func alarm[T any](v T) *T { return &v }

// TestTypedAlarmBaseServer drives the self-held DishwasherAlarm server
// through its typed server: Set follows chip's SetMask / SetState and emits
// Notify, Supported is fixed, a host handler replaces Reset, an event the
// cluster defines goes out, and every attribute is read-only.
func TestTypedAlarmBaseServer(t *testing.T) {
	t.Parallel()
	srv, err := alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{
		Version:  versiontest.Profile(),
		Features: dwa.FeatureReset, Supported: 0x3, Latch: 0x1, Commands: []datatype.CommandID{dwa.CmdModifyEnabledAlarms},
	})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
	s := wrapseam.Wrap[dwa.Server](srv)
	var changed [][]datatype.AttributeID
	defer s.OnChanged(func(_ context.Context, _ dwa.State, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids)
	})()

	if err := s.Set(context.Background(), dwa.Patch{Mask: alarm(dwa.AlarmBitmap(0x3)), State: alarm(dwa.AlarmBitmap(0x1))}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.Mask != 0x3 || st.State != 0x1 || st.Supported != 0x3 {
		t.Errorf("state %+v", st)
	}
	if len(changed) == 0 || len(em.events) != 1 || em.events[0].event != dwa.EventNotify {
		t.Errorf("changes %v, events %+v", changed, em.events)
	}
	// All or nothing: a State outside the Mask leaves the Mask.
	if err := s.Set(context.Background(), dwa.Patch{Mask: alarm(dwa.AlarmBitmap(0x1)), State: alarm(dwa.AlarmBitmap(0x2))}); !errors.Is(err, alarmbase.ErrNotSupported) || s.Get(context.Background()).Mask != 0x3 {
		t.Errorf("a refused patch: %v, Mask %v", err, s.Get(context.Background()).Mask)
	}
	if err := s.Set(context.Background(), dwa.Patch{Supported: alarm(dwa.AlarmBitmap(0x7))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Supported: %v", err)
	}

	var resets []dwa.ResetRequest
	if err := s.HandleReset(func(_ context.Context, req dwa.ResetRequest) (struct{}, error) {
		resets = append(resets, req)
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdReset, &dwa.ResetRequest{Alarms: 0x1}); err != nil {
		t.Fatal(err)
	}
	if len(resets) != 1 || s.Get(context.Background()).State != 0x1 {
		t.Errorf("host Reset saw %v, State %v (the server's own Reset ran)", resets, s.Get(context.Background()).State)
	}
	if err := s.HandleReset(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdReset, dwa.ResetRequest{Alarms: 0x1}); err != nil || s.Get(context.Background()).State != 0 {
		t.Errorf("handed back: %v, State %v", err, s.Get(context.Background()).State)
	}

	srv.SetEndpoint(7) // Record<Event> emits on the endpoint the server is mounted on
	if err := s.RecordNotify(context.Background(), dwa.NotifyEvent{Active: 0x1}); err != nil {
		t.Fatal(err)
	}
	if last := em.events[len(em.events)-1]; last.endpoint != 7 || last.event != dwa.EventNotify {
		t.Errorf("event %+v", last)
	}
	if err := s.OnWrite(func(context.Context, dwa.State, datatype.AttributeID) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.AttrMask, uint64(1)); err == nil {
		t.Error("a write of the read-only Mask succeeded")
	}
}
