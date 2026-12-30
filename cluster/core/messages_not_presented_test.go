// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"reflect"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestMessagesNotPresentedByVersion: a message the host reports as not
// presented stays or leaves the queue as the host says; from Matter 1.7 on
// MessageNotPresented goes to the message's fabric. A message shown already
// and an unknown one change nothing.
func TestMessagesNotPresentedByVersion(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"1.6", "1.7"} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			m, err := mattercore.NewMessages(mattercore.MessagesConfig{Version: versiontest.Of(line), Presenter: &display{}})
			if err != nil {
				t.Fatal(err)
			}
			ev := &msgEvents{}
			m.SetMatterEventEmitter(ev)
			m.SetEndpoint(1)
			expect := func(what string, reported, want bool, queued int, events ...messagesdef.MessageNotPresentedEvent) {
				t.Helper()
				if reported != want {
					t.Errorf("%s: answered %v, want %v", what, reported, want)
				}
				v, _ := m.MatterRead(contract.WithSubject(t.Context(), contract.InternalSubject()), messagesdef.AttrMessages)
				if got := len(v.(spec.List[messagesdef.MessageStruct])); got != queued {
					t.Errorf("%s: %d messages queued, want %d", what, got, queued)
				}
				var got []messagesdef.MessageNotPresentedEvent
				for _, data := range ev.data {
					if e, ok := data.(messagesdef.MessageNotPresentedEvent); ok {
						if e.EventFabric() != e.FabricIndex {
							t.Errorf("%s: the event goes to fabric %d, want %d", what, e.EventFabric(), e.FabricIndex)
						}
						got = append(got, e)
					}
				}
				if line == "1.6" {
					events = nil
				}
				if !reflect.DeepEqual(got, events) {
					t.Errorf("%s: events %+v, want %+v", what, got, events)
				}
				ev.ids, ev.data = nil, nil
			}
			held, dropped := messageID(1), messageID(2)
			for _, id := range [][]byte{held, dropped} {
				if err := decodeAndInvoke(t, m, msgCtx(3, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "muted")); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			expect("held back", m.NotPresented(ctx, held, false), true, 2, messagesdef.MessageNotPresentedEvent{MessageId: held, FabricIndex: 3})
			expect("dropped", m.NotPresented(ctx, dropped, true), true, 1, messagesdef.MessageNotPresentedEvent{MessageId: dropped, RemovedFromQueue: true, FabricIndex: 3})
			expect("dropped again", m.NotPresented(ctx, dropped, true), false, 1)
			expect("shown after all", m.Presented(ctx, held), true, 1)
			expect("shown already", m.NotPresented(ctx, held, true), false, 1)
		})
	}
}

// TestMessagesNotPresentedFromInsidePresentMessage: the report a muted display
// makes while the server hands it the message counts once the message is
// queued; one after Presented counts nothing.
func TestMessagesNotPresentedFromInsidePresentMessage(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		report func(*mattercore.Messages, context.Context, []byte) bool
		want   []any
		answer bool
	}{
		"dropped": {
			func(m *mattercore.Messages, ctx context.Context, id []byte) bool {
				return m.NotPresented(ctx, id, true)
			},
			[]any{messagesdef.MessageQueuedEvent{MessageId: messageID(7), FabricIndex: 1}, messagesdef.MessageNotPresentedEvent{MessageId: messageID(7), RemovedFromQueue: true, FabricIndex: 1}},
			true,
		},
		"held back, then shown": {
			func(m *mattercore.Messages, ctx context.Context, id []byte) bool {
				return m.NotPresented(ctx, id, false) && m.Presented(ctx, id)
			},
			[]any{messagesdef.MessageQueuedEvent{MessageId: messageID(7), FabricIndex: 1}, messagesdef.MessageNotPresentedEvent{MessageId: messageID(7), FabricIndex: 1}, messagesdef.MessagePresentedEvent{MessageId: messageID(7), FabricIndex: 1}},
			true,
		},
		"shown, then not": {
			func(m *mattercore.Messages, ctx context.Context, id []byte) bool {
				return m.Presented(ctx, id) && m.NotPresented(ctx, id, true)
			},
			[]any{messagesdef.MessageQueuedEvent{MessageId: messageID(7), FabricIndex: 1}, messagesdef.MessagePresentedEvent{MessageId: messageID(7), FabricIndex: 1}},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &reportingDisplay{report: c.report}
			m, err := mattercore.NewMessages(mattercore.MessagesConfig{Version: versiontest.Of("1.7"), Presenter: d})
			if err != nil {
				t.Fatal(err)
			}
			ev := &msgEvents{}
			m.SetMatterEventEmitter(ev)
			d.srv = m
			if err := decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(7), "muted")); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ev.data, c.want) || d.reported[0] != c.answer {
				t.Errorf("answered %v, events %+v; want %v and %+v", d.reported, ev.data, c.answer, c.want)
			}
		})
	}
}
