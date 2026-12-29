// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

type heldChanger struct{}

func (heldChanger) ChangeToMode(context.Context, uint8) (Status, string, error) {
	return Status(rvcrunmode.ModeChangeStatusSuccess), "", nil
}

// TestStoreReadsTheServersValues: the generated store beside the server
// reads SupportedModes and CurrentMode as the server serves them — the
// peers a request or response check resolves — and nothing else; a
// write changes nothing the server holds.
func TestStoreReadsTheServersValues(t *testing.T) {
	s, err := NewLaundryWasherMode(Config{Version: versiontest.Profile(), Changer: heldChanger{}, SupportedModes: []ModeOption{
		{Label: "Normal", Mode: 0, Tags: []ModeTag{{Value: LaundryTagNormal}}},
		{Label: "Delicate", Mode: 1, Tags: []ModeTag{{Value: LaundryTagDelicate}}},
	}, CurrentMode: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint32{uint32(rvcrunmode.AttrSupportedModes), uint32(rvcrunmode.AttrCurrentMode)} {
		want, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		got, ok := s.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("attribute 0x%04X: the store reads %v (%v), the server %v", id, got, ok, want)
		}
	}
	if _, ok := (modeSource{s}).MatterAttribute(context.Background(), 0xFFF0); ok {
		t.Error("the store's source answers an attribute the server does not serve")
	}
	if changedIDs, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.AttrCurrentMode, uint8(0)); (len(changedIDs) > 0) || err == nil {
		t.Errorf("a write of CurrentMode: changed %v, err %v; want a refusal that changes nothing", (len(changedIDs) > 0), err)
	}
}

// TestHostHandlerAndEvents: a handler registered with Handle runs through
// MatterInvoke, and Handle(nil) hands ChangeToMode back to the server's
// own logic; ModeBase defines no event, so EmitEvent refuses, endpoint and
// emitter set or not.
func TestHostHandlerAndEvents(t *testing.T) {
	s, err := NewRvcRunMode(Config{Version: versiontest.Profile(), Changer: heldChanger{}, SupportedModes: []ModeOption{
		{Label: "Idle", Mode: 0, Tags: []ModeTag{{Value: RvcRunTagIdle}}},
		{Label: "Cleaning", Mode: 1, Tags: []ModeTag{{Value: RvcRunTagCleaning}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := s.Handle(rvcrunmode.CmdChangeToMode, func(context.Context, any) (any, error) { calls++; return rvcrunmode.ChangeToModeResponse{}, nil }); err != nil {
		t.Fatal(err)
	}
	req := rvcrunmode.ChangeToModeRequest{NewMode: 1}
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, req); err != nil || calls != 1 || currentOf(s) != 0 {
		t.Fatalf("ChangeToMode with a host handler: %v, handler calls %d, CurrentMode %d; want the handler and no change", err, calls, currentOf(s))
	}
	if err := s.Handle(rvcrunmode.CmdChangeToMode, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.CmdChangeToMode, req); err != nil || calls != 1 || currentOf(s) != 1 {
		t.Errorf("ChangeToMode after Handle(nil): %v, handler calls %d, CurrentMode %d; want the server's own change to 1", err, calls, currentOf(s))
	}
	veto := errors.New("vetoed")
	s.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { return veto })
	var sce im.StatusCodeError
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrunmode.AttrCurrentMode, uint8(0)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("a write of the read-only CurrentMode: %v, want UNSUPPORTED_WRITE before the veto", err)
	}
	s.SetEndpoint(3)
	s.SetMatterEventEmitter(nil)
	if s.EmitEvent(context.Background(), 0, nil) == nil {
		t.Error("an event ModeBase does not define was emitted")
	}
}

// currentOf reads the server's CurrentMode under its lock.
func currentOf(s *Server) uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}
