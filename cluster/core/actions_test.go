// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	actionsdef "thingfabric.dev/go-fabric/cluster/spec/actions"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type actionsStub struct {
	actions []actionsdef.ActionStruct
	lists   []actionsdef.EndpointListStruct
	got     []ActionRequest
	err     error
}

func (s *actionsStub) ActionList(context.Context) []actionsdef.ActionStruct { return s.actions }

func (s *actionsStub) EndpointLists(context.Context) []actionsdef.EndpointListStruct { return s.lists }

func (s *actionsStub) HandleAction(_ context.Context, req ActionRequest) error {
	s.got = append(s.got, req)
	return s.err
}

type eventLog struct{ events []uint32 }

func (l *eventLog) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, eventID datatype.EventID, _ any, _ contract.EventPriority) {
	l.events = append(l.events, uint32(eventID))
}

func newActionsStub() *actionsStub {
	return &actionsStub{
		actions: []actionsdef.ActionStruct{
			{ActionId: 0x1001, Name: "Scene", Type: actionsdef.ActionTypeScene, EndpointListId: 0xE001, SupportedCommands: actionsdef.CommandBitsInstantAction | actionsdef.CommandBitsInstantActionWithTransition, State: actionsdef.ActionStateInactive},
			{ActionId: 0x1002, Name: "Wake up", Type: actionsdef.ActionTypeSequence, EndpointListId: 0xE001, SupportedCommands: actionsdef.CommandBitsStartActionWithDuration | actionsdef.CommandBitsDisableActionWithDuration, State: actionsdef.ActionStateInactive},
		},
		lists: []actionsdef.EndpointListStruct{{EndpointListId: 0xE001, Name: "Room 1", Type: actionsdef.EndpointListTypeRoom, Endpoints: []datatype.EndpointNumber{3}}},
	}
}

func TestActionsListsAreTheHosts(t *testing.T) {
	t.Parallel()
	host := newActionsStub()
	for i := range 300 {
		host.lists = append(host.lists, actionsdef.EndpointListStruct{EndpointListId: uint16(i), Name: "x"})
	}
	a, err := NewActions(ActionsConfig{Version: versiontest.Profile(), Host: host})
	if err != nil {
		t.Fatal(err)
	}
	v, _ := a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), actionsdef.AttrActionList)
	if l, ok := v.(spec.List[actionsdef.ActionStruct]); !ok || len(l) != 2 {
		t.Errorf("ActionList = %#v", v)
	}
	v, _ = a.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), actionsdef.AttrEndpointLists)
	if l, ok := v.(spec.List[actionsdef.EndpointListStruct]); !ok || len(l) != actionsMaxListLength {
		t.Errorf("EndpointLists has %d entries, want the first 256", len(v.(spec.List[actionsdef.EndpointListStruct])))
	}
	if _, err := actionsdef.Definition(versiontest.Profile()).Attribute(actionsdef.AttrActionList).Decode(spectest.Decode(t, spectest.Encode(t, spec.List[actionsdef.ActionStruct](host.actions)))); err != nil {
		t.Errorf("ActionList does not decode: %v", err)
	}
	var changed []datatype.AttributeID
	a.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		changed = append(changed, ids...)
	})
	before := a.MatterDataVersion()
	a.ActionListChanged(context.Background())
	a.EndpointListsChanged(context.Background())
	if a.MatterDataVersion() == before || len(changed) != 2 {
		t.Errorf("changes reported %v, data version %d -> %d", changed, before, a.MatterDataVersion())
	}
}

// TestActionsCommandStatuses walks DECODE_AND_VALIDATE (ActionsCluster.cpp
// :152-161): NOT_FOUND for an unknown action, INVALID_COMMAND for a
// command the action does not support or a payload that is not the
// command's, and the host's status otherwise.
func TestActionsCommandStatuses(t *testing.T) {
	t.Parallel()
	host := newActionsStub()
	a, err := NewActions(ActionsConfig{Version: versiontest.Profile(), Host: host})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	invoke := 9 * uint32(1)
	cases := []struct {
		name   string
		cmd    datatype.CommandID
		fields any
		want   contract.Status
	}{
		{"unknown action", actionsdef.CmdInstantAction, actionsdef.InstantActionRequest{ActionId: 0x7777}, contract.StatusNotFound},
		{"unsupported command", actionsdef.CmdStopAction, actionsdef.StopActionRequest{ActionId: 0x1001}, contract.StatusInvalidCommand},
		{"wrong payload", actionsdef.CmdInstantAction, actionsdef.StopActionRequest{ActionId: 0x1001}, contract.StatusInvalidCommand},
		{"no payload", actionsdef.CmdInstantAction, nil, contract.StatusInvalidCommand},
	}
	for _, tc := range cases {
		if _, err := a.MatterInvoke(ctx, tc.cmd, tc.fields); statusOf(err) != tc.want {
			t.Errorf("%s: %v, want status 0x%02X", tc.name, err, tc.want)
		}
	}
	if len(host.got) != 0 {
		t.Fatalf("the host saw a refused command: %+v", host.got)
	}

	if _, err := a.MatterInvoke(ctx, actionsdef.CmdInstantActionWithTransition, actionsdef.InstantActionWithTransitionRequest{ActionId: 0x1001, InvokeId: &invoke, TransitionTime: 30}); err != nil {
		t.Fatalf("supported command refused: %v", err)
	}
	if _, err := a.MatterInvoke(ctx, actionsdef.CmdStartActionWithDuration, actionsdef.StartActionWithDurationRequest{ActionId: 0x1002, Duration: 60}); err != nil {
		t.Fatalf("supported command refused: %v", err)
	}
	if len(host.got) != 2 || *host.got[0].TransitionTime != 30 || *host.got[0].InvokeID != 9 || *host.got[1].Duration != 60 {
		t.Errorf("host saw %+v", host.got)
	}

	host.err = spec.Errorf(contract.StatusBusy, "busy")
	if _, err := a.MatterInvoke(ctx, actionsdef.CmdInstantAction, actionsdef.InstantActionRequest{ActionId: 0x1001}); statusOf(err) != contract.StatusBusy {
		t.Errorf("host status lost: %v", err)
	}
}

// TestActionsRequestShapes maps every request payload to its command.
func TestActionsRequestShapes(t *testing.T) {
	t.Parallel()
	d := uint32(5)
	tt := uint16(2)
	payloads := map[datatype.CommandID]any{
		actionsdef.CmdInstantAction:               actionsdef.InstantActionRequest{ActionId: 1},
		actionsdef.CmdInstantActionWithTransition: actionsdef.InstantActionWithTransitionRequest{ActionId: 1, TransitionTime: tt},
		actionsdef.CmdStartAction:                 actionsdef.StartActionRequest{ActionId: 1},
		actionsdef.CmdStartActionWithDuration:     actionsdef.StartActionWithDurationRequest{ActionId: 1, Duration: d},
		actionsdef.CmdStopAction:                  actionsdef.StopActionRequest{ActionId: 1},
		actionsdef.CmdPauseAction:                 actionsdef.PauseActionRequest{ActionId: 1},
		actionsdef.CmdPauseActionWithDuration:     actionsdef.PauseActionWithDurationRequest{ActionId: 1, Duration: d},
		actionsdef.CmdResumeAction:                actionsdef.ResumeActionRequest{ActionId: 1},
		actionsdef.CmdEnableAction:                actionsdef.EnableActionRequest{ActionId: 1},
		actionsdef.CmdEnableActionWithDuration:    actionsdef.EnableActionWithDurationRequest{ActionId: 1, Duration: d},
		actionsdef.CmdDisableAction:               actionsdef.DisableActionRequest{ActionId: 1},
		actionsdef.CmdDisableActionWithDuration:   actionsdef.DisableActionWithDurationRequest{ActionId: 1, Duration: d},
	}
	for cmd, p := range payloads {
		r, ok := actionRequest(cmd, p)
		if !ok || r.ActionID != 1 || r.Command != cmd {
			t.Errorf("command 0x%02X: %+v (%v)", cmd, r, ok)
		}
		if _, ok := actionRequest(cmd+1, p); ok {
			t.Errorf("command 0x%02X payload accepted for 0x%02X", cmd, cmd+1)
		}
	}
}

func TestActionsEvents(t *testing.T) {
	t.Parallel()
	a, err := NewActions(ActionsConfig{Version: versiontest.Profile(), Host: newActionsStub()})
	if err != nil {
		t.Fatal(err)
	}
	log := &eventLog{}
	a.SetMatterEventEmitter(log)
	a.SetEndpoint(1)
	if err := a.EmitStateChanged(context.Background(), 0x1001, 0, actionsdef.ActionStateActive); err != nil {
		t.Fatal(err)
	}
	if err := a.EmitActionFailed(context.Background(), 0x1001, 0, actionsdef.ActionStateInactive, actionsdef.ActionErrorInterrupted); err != nil {
		t.Fatal(err)
	}
	if len(log.events) != 2 || datatype.EventID(log.events[0]) != actionsdef.EventStateChanged || datatype.EventID(log.events[1]) != actionsdef.EventActionFailed {
		t.Errorf("events = %v", log.events)
	}
}
