// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// reportingDisplay is a MessagePresenter that reports what becomes of a
// message from inside PresentMessage, as a display that shows a message at
// once does, then answers err.
type reportingDisplay struct {
	srv      *mattercore.Messages
	report   func(srv *mattercore.Messages, ctx context.Context, id []byte) bool
	err      error
	reported []bool
}

func (d *reportingDisplay) PresentMessage(ctx context.Context, msg messagesdef.MessageStruct) error {
	d.reported = append(d.reported, d.report(d.srv, ctx, msg.MessageId))
	return d.err
}

func (d *reportingDisplay) CancelMessage(context.Context, []byte) error { return nil }

func newReportingMessages(t *testing.T, d *reportingDisplay) *msgEvents {
	t.Helper()
	m, err := mattercore.NewMessages(mattercore.MessagesConfig{Version: versiontest.Profile(), Presenter: d})
	if err != nil {
		t.Fatal(err)
	}
	ev := &msgEvents{}
	m.SetMatterEventEmitter(ev)
	m.SetEndpoint(1)
	d.srv = m
	return ev
}

// TestMessagesReportFromInsidePresentMessage: the host's Presented and
// Complete while its PresentMessage still runs are taken and applied
// once the message is queued — Presented makes the message active with
// one MessagePresented, Complete takes it out of the queue again — and a
// present the presenter refuses applies nothing to a new id, and applies
// to the queued message when it re-presents one.
func TestMessagesReportFromInsidePresentMessage(t *testing.T) {
	t.Parallel()
	read := func(m *mattercore.Messages, attr datatype.AttributeID) any {
		v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
		return v
	}
	id := messageID(5)

	t.Run("presented", func(t *testing.T) {
		t.Parallel()
		d := &reportingDisplay{report: (*mattercore.Messages).Presented}
		ev := newReportingMessages(t, d)
		if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "now")); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(d.reported, []bool{true}) {
			t.Fatalf("Presented from inside PresentMessage answered %v, want true", d.reported)
		}
		if v := read(d.srv, messagesdef.AttrActiveMessageIds).([][]byte); len(v) != 1 {
			t.Fatalf("ActiveMessageIds %v, want the message", v)
		}
		want := []datatype.EventID{messagesdef.EventMessageQueued, messagesdef.EventMessagePresented}
		if !slices.Equal(ev.ids, want) {
			t.Fatalf("events %v, want %v", ev.ids, want)
		}
		if d.srv.Presented(context.Background(), id) {
			t.Fatal("a second Presented of the active message answered true")
		}
	})

	t.Run("complete", func(t *testing.T) {
		t.Parallel()
		d := &reportingDisplay{report: func(m *mattercore.Messages, _ context.Context, id []byte) bool {
			return m.Presented(context.Background(), id) && m.Complete(context.Background(), id, mattercore.MessageOutcome{})
		}}
		ev := newReportingMessages(t, d)
		if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "brief")); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(d.reported, []bool{true}) {
			t.Fatalf("the reports from inside PresentMessage answered %v, want true", d.reported)
		}
		if v := read(d.srv, messagesdef.AttrMessages).(spec.List[messagesdef.MessageStruct]); len(v) != 0 {
			t.Fatalf("Messages %+v, want the completed message gone", v)
		}
		want := []datatype.EventID{messagesdef.EventMessageQueued, messagesdef.EventMessagePresented, messagesdef.EventMessageComplete}
		if !slices.Equal(ev.ids, want) {
			t.Fatalf("events %v, want %v", ev.ids, want)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		d := &reportingDisplay{report: (*mattercore.Messages).Presented, err: errors.New("display off")}
		ev := newReportingMessages(t, d)
		if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "never")); err == nil {
			t.Fatal("a refused present succeeded")
		}
		if v := read(d.srv, messagesdef.AttrActiveMessageIds).([][]byte); len(v) != 0 {
			t.Fatalf("ActiveMessageIds %v after a refused present", v)
		}
		if len(ev.ids) != 0 {
			t.Fatalf("events %v after a refused present, want none", ev.ids)
		}
		if d.srv.Presented(context.Background(), id) {
			t.Fatal("Presented of a refused message answered true afterwards")
		}
	})

	// A re-present of the active id: the report from inside its
	// PresentMessage is the new message's, not the queued one's.
	for _, complete := range []bool{false, true} {
		t.Run(map[bool]string{false: "re-present presented", true: "re-present complete"}[complete], func(t *testing.T) {
			t.Parallel()
			d := &reportingDisplay{report: func(*mattercore.Messages, context.Context, []byte) bool { return true }}
			ev := newReportingMessages(t, d)
			if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "old")); err != nil {
				t.Fatal(err)
			}
			if !d.srv.Presented(context.Background(), id) {
				t.Fatal("Presented of the queued message answered false")
			}
			d.report = func(m *mattercore.Messages, _ context.Context, id []byte) bool {
				ok := m.Presented(context.Background(), id)
				if complete {
					ok = ok && m.Complete(context.Background(), id, mattercore.MessageOutcome{})
				}
				return ok
			}
			n := len(ev.ids)
			if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "new")); err != nil {
				t.Fatal(err)
			}
			if !d.reported[len(d.reported)-1] {
				t.Fatal("the reports from inside the re-present answered false")
			}
			msgs := read(d.srv, messagesdef.AttrMessages).(spec.List[messagesdef.MessageStruct])
			active := read(d.srv, messagesdef.AttrActiveMessageIds).([][]byte)
			want := []datatype.EventID{messagesdef.EventMessageComplete, messagesdef.EventMessageQueued, messagesdef.EventMessagePresented}
			if complete {
				want = append(want, messagesdef.EventMessageComplete)
				if len(msgs) != 0 || len(active) != 0 {
					t.Fatalf("Messages %+v, active %v: want the new message completed", msgs, active)
				}
			} else if len(msgs) != 1 || msgs[0].MessageText != "new" || len(active) != 1 {
				t.Fatalf("Messages %+v, active %v: want the new message active", msgs, active)
			}
			if !slices.Equal(ev.ids[n:], want) {
				t.Fatalf("events %v, want %v", ev.ids[n:], want)
			}
		})
	}

	// A re-present the presenter refuses: the display kept showing the
	// queued message, so the host's Complete from inside the refused
	// PresentMessage completes that message rather than being dropped.
	t.Run("re-present refused, complete of the old", func(t *testing.T) {
		t.Parallel()
		d := &reportingDisplay{report: func(*mattercore.Messages, context.Context, []byte) bool { return true }}
		ev := newReportingMessages(t, d)
		if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "old")); err != nil {
			t.Fatal(err)
		}
		if !d.srv.Presented(context.Background(), id) {
			t.Fatal("Presented of the queued message answered false")
		}
		d.report = func(m *mattercore.Messages, _ context.Context, id []byte) bool {
			return m.Complete(context.Background(), id, mattercore.MessageOutcome{})
		}
		d.err = errors.New("display busy")
		n := len(ev.ids)
		if err := decodeAndInvoke(t, d.srv, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "new")); err == nil {
			t.Fatal("a refused re-present succeeded")
		}
		if !d.reported[len(d.reported)-1] {
			t.Fatal("Complete from inside the refused re-present answered false")
		}
		msgs := read(d.srv, messagesdef.AttrMessages).(spec.List[messagesdef.MessageStruct])
		active := read(d.srv, messagesdef.AttrActiveMessageIds).([][]byte)
		if len(msgs) != 0 || len(active) != 0 {
			t.Fatalf("Messages %+v, active %v: want the old message completed", msgs, active)
		}
		want := []datatype.EventID{messagesdef.EventMessageComplete}
		if !slices.Equal(ev.ids[n:], want) {
			t.Fatalf("events %v, want %v", ev.ids[n:], want)
		}
	})

	t.Run("not at the presenter", func(t *testing.T) {
		t.Parallel()
		d := &reportingDisplay{report: (*mattercore.Messages).Presented}
		newReportingMessages(t, d)
		if d.srv.Presented(context.Background(), id) || d.srv.Complete(context.Background(), id, mattercore.MessageOutcome{}) {
			t.Fatal("a report of an id neither queued nor at the presenter answered true")
		}
	})
}
