// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// display is a MessagePresenter that records what it was asked to show.
type display struct {
	shown     []messagesdef.MessageStruct
	cancelled [][]byte
	err       error
}

func (d *display) PresentMessage(_ context.Context, msg messagesdef.MessageStruct) error {
	if d.err != nil {
		return d.err
	}
	d.shown = append(d.shown, msg)
	return nil
}

func (d *display) CancelMessage(_ context.Context, id []byte) error {
	if d.err != nil {
		return d.err
	}
	d.cancelled = append(d.cancelled, id)
	return nil
}

// msgEvents records the events of a Messages server.
type msgEvents struct {
	ids  []datatype.EventID
	data []any
}

func (e *msgEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, data any, _ contract.EventPriority) {
	e.ids, e.data = append(e.ids, event), append(e.data, data)
}

func messageID(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

// msgCtx is a request from fabric f.
func msgCtx(f uint8, filtered bool) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(f), FabricFiltered: filtered})
}

func presentRequest(id []byte, text string) messagesdef.PresentMessagesRequestRequest {
	return messagesdef.PresentMessagesRequestRequest{
		MessageId: id, Priority: messagesdef.MessagePriorityMedium,
		StartTime: spec.Nullable[uint32]{Null: true}, Duration: spec.Nullable[uint64]{Null: true}, MessageText: text,
	}
}

// decodeAndInvoke sends a request through the generated decoder, as the
// bridge does.
func decodeAndInvoke(t *testing.T, m *mattercore.Messages, ctx context.Context, cmdID datatype.CommandID, req spec.Encodable) error { //nolint:revive // ctx after the fixtures reads as the call it stands for
	t.Helper()
	fields, err := messagesdef.Definition(versiontest.Profile()).Command(cmdID, spec.Request).Decode(spectest.Decode(t, spectest.Encode(t, req)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.MatterInvoke(ctx, cmdID, fields)
	return err
}

func newMessages(t *testing.T, features messagesdef.Feature) (*mattercore.Messages, *display, *msgEvents) {
	t.Helper()
	d := &display{}
	m, err := mattercore.NewMessages(mattercore.MessagesConfig{Version: versiontest.Profile(), Presenter: d, Features: features})
	if err != nil {
		t.Fatal(err)
	}
	ev := &msgEvents{}
	m.SetMatterEventEmitter(ev)
	m.SetEndpoint(1)
	return m, d, ev
}

// TestParityMatterJS_MessagesDefinition: the server serves the generated
// definition (messages.element.ts: cluster 0x97 revision 3, :19-21), the
// Messages list fabric-scoped (:31-34, "R F V"), both commands "F O"
// (:65-91), the three events mandatory (:39-63); spectest.CheckServer
// holds the selection to the conformance.
func TestParityMatterJS_MessagesDefinition(t *testing.T) {
	t.Parallel()
	spectest.CheckDefinition(t, versiontest.Profile(), messagesdef.Definition(versiontest.Profile()))
	m, _, _ := newMessages(t, messagesdef.FeatureReceivedConfirmation|messagesdef.FeatureConfirmationResponse)
	if m.MatterDescribe().ID != 0x0097 || messagesdef.Definition(versiontest.Profile()).Revision != 3 {
		t.Fatalf("cluster 0x%04X revision %d", m.MatterDescribe().ID, messagesdef.Definition(versiontest.Profile()).Revision)
	}
	spectest.CheckServer(t, m, messagesdef.Definition(versiontest.Profile()), uint32(messagesdef.FeatureReceivedConfirmation|messagesdef.FeatureConfirmationResponse))
	if a := messagesdef.Definition(versiontest.Profile()).Attribute(messagesdef.AttrMessages); a.Access.Fabric != spec.FabricScoped {
		t.Errorf("Messages access %+v, want fabric-scoped", a.Access)
	}
	if got := m.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{0, 1, 2}) {
		t.Errorf("EventList %v", got)
	}
	// The generated server refuses the fabric-scoped list, which is why
	// this server is core-held.
	if _, err := specserver.New(messagesdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{}); !errors.Is(err, specserver.ErrFabricScoped) {
		t.Errorf("specserver.New: %v, want ErrFabricScoped", err)
	}
}

// TestMessagesPerFabric: each fabric's messages are its own — a
// fabric-filtered read lists the reader's, an unfiltered one and a local
// read every fabric's — after Binding's per-fabric filtering.
func TestMessagesPerFabric(t *testing.T) {
	t.Parallel()
	m, d, ev := newMessages(t, 0)
	before := m.MatterDataVersion()
	got := []datatype.AttributeID{}
	stop := m.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; got = append(got, ids...) })
	defer stop()
	if err := decodeAndInvoke(t, m, msgCtx(1, false), messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(1), "one")); err != nil {
		t.Fatal(err)
	}
	if err := decodeAndInvoke(t, m, msgCtx(2, false), messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(2), "two")); err != nil {
		t.Fatal(err)
	}
	if len(d.shown) != 2 || d.shown[0].FabricIndex != 1 || d.shown[1].FabricIndex != 2 {
		t.Fatalf("shown %+v", d.shown)
	}
	if m.MatterDataVersion() == before || !slices.Contains(got, messagesdef.AttrMessages) {
		t.Errorf("no change reported: version %d → %d, %v", before, m.MatterDataVersion(), got)
	}
	if !slices.Equal(ev.ids, []datatype.EventID{messagesdef.EventMessageQueued, messagesdef.EventMessageQueued}) {
		t.Errorf("events %v", ev.ids)
	}
	v, _ := m.MatterRead(msgCtx(2, true), messagesdef.AttrMessages)
	if l := v.(spec.List[messagesdef.MessageStruct]); len(l) != 1 || l[0].MessageText != "two" {
		t.Errorf("fabric 2 filtered read %+v", l)
	}
	// An unfiltered read lists both, whole; the dispatcher withholds
	// fabric 1's fabric-sensitive fields from the request
	// (TestParityMatterJS_MessagesEntryOfAnotherFabricWithoutSensitiveFields).
	v, _ = m.MatterRead(msgCtx(2, false), messagesdef.AttrMessages)
	if l := v.(spec.List[messagesdef.MessageStruct]); len(l) != 2 {
		t.Errorf("unfiltered read %+v", l)
	}
	local, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages)
	if len(local.(spec.List[messagesdef.MessageStruct])) != 2 {
		t.Errorf("local read %+v", local)
	}
	spectest.RoundTripAttribute(t, messagesdef.Definition(versiontest.Profile()), messagesdef.AttrMessages, local.(spec.List[messagesdef.MessageStruct]))
	// Fabric 2 cannot cancel fabric 1's message.
	if err := decodeAndInvoke(t, m, msgCtx(2, false), messagesdef.CmdCancelMessagesRequest,
		messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{messageID(1)}}); err != nil {
		t.Fatal(err)
	}
	if len(d.cancelled) != 0 {
		t.Errorf("cancelled %v", d.cancelled)
	}
	// The removal contract names both fabrics and drops one of them.
	if got := m.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Errorf("held %v, want [1 2]", got)
	}
	if err := m.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages); len(v.(spec.List[messagesdef.MessageStruct])) != 1 {
		t.Errorf("after dropping fabric 1: %+v", v)
	}
	if got := m.MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{2}) {
		t.Errorf("held after dropping fabric 1 %v, want [2]", got)
	}
	if err := m.MatterDropFabric(context.Background(), 9); err != nil { // no message of that fabric: nothing changes
		t.Error(err)
	}
}

// TestMessagesLifecycle: a presented message joins ActiveMessageIds and
// completes with MessageComplete; a cancelled one leaves the queue; a
// repeated id replaces the queued message
// (examples/tv-app/tv-common/clusters/messages/MessagesManager.cpp:74-88 at
// 043d5633).
func TestMessagesLifecycle(t *testing.T) {
	t.Parallel()
	m, d, ev := newMessages(t, messagesdef.FeatureReceivedConfirmation|messagesdef.FeatureConfirmationResponse|messagesdef.FeatureConfirmationReply)
	ctx := msgCtx(1, true)
	id := messageID(7)
	if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(id, "hello")); err != nil {
		t.Fatal(err)
	}
	if !m.Presented(context.Background(), id) || m.Presented(context.Background(), id) || m.Presented(context.Background(), messageID(9)) {
		t.Fatal("Presented: want true once for a queued id")
	}
	if v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrActiveMessageIds); len(v.([][]byte)) != 1 {
		t.Errorf("ActiveMessageIds %v", v)
	}
	// The same id again: the presented one completes, the new one queues.
	if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(id, "hello again")); err != nil {
		t.Fatal(err)
	}
	if v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages); len(v.(spec.List[messagesdef.MessageStruct])) != 1 || v.(spec.List[messagesdef.MessageStruct])[0].MessageText != "hello again" {
		t.Errorf("Messages %+v", v)
	}
	want := []datatype.EventID{messagesdef.EventMessageQueued, messagesdef.EventMessagePresented, messagesdef.EventMessageComplete, messagesdef.EventMessageQueued}
	if !slices.Equal(ev.ids, want) {
		t.Errorf("events %v, want %v", ev.ids, want)
	}
	m.Presented(context.Background(), id)
	resp, reply := uint32(1), "ok"
	pref := messagesdef.FutureMessagePreferenceAllowed
	if !m.Complete(context.Background(), id, mattercore.MessageOutcome{ResponseID: &resp, Reply: &reply, FutureMessagesPreference: &pref}) || m.Complete(context.Background(), id, mattercore.MessageOutcome{}) {
		t.Fatal("Complete: want true once")
	}
	if v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrActiveMessageIds); len(v.([][]byte)) != 0 {
		t.Errorf("ActiveMessageIds %v after Complete", v)
	}
	// Cancel: a presented message completes, a queued one is dropped.
	_ = decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(1), "a"))
	_ = decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(2), "b"))
	m.Presented(context.Background(), messageID(1))
	n := len(ev.ids)
	if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdCancelMessagesRequest,
		messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{messageID(1), messageID(2), messageID(3)}}); err != nil {
		t.Fatal(err)
	}
	if len(d.cancelled) != 2 || !slices.Equal(ev.ids[n:], []datatype.EventID{messagesdef.EventMessageComplete}) {
		t.Errorf("cancelled %v, events %v", d.cancelled, ev.ids[n:])
	}
	if v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages); len(v.(spec.List[messagesdef.MessageStruct])) != 0 {
		t.Errorf("Messages %+v after the cancel", v)
	}
}

// TestMessagesRefusals: Responses without ConfirmationResponse is
// INVALID_COMMAND (MessagesCluster.cpp:359-363 at 043d5633), a full queue
// RESOURCE_EXHAUSTED, the presenter's failure FAILURE, a session without a
// fabric UNSUPPORTED_ACCESS, a write UNSUPPORTED_WRITE.
func TestMessagesRefusals(t *testing.T) {
	t.Parallel()
	m, d, _ := newMessages(t, 0)
	ctx := msgCtx(1, true)
	req := presentRequest(messageID(1), "x")
	req.Responses = &[]messagesdef.MessageResponseOptionStruct{{MessageResponseId: 1, Label: "OK"}}
	wantCoreStatus(t, decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, req), contract.StatusInvalidCommand)
	for i := range 8 {
		if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(byte(i+1)), "x")); err != nil {
			t.Fatal(err)
		}
	}
	wantCoreStatus(t, decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(9), "x")), contract.StatusResourceExhausted)
	d.err = errors.New("display off")
	wantCoreStatus(t, decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(1), "x")), contract.StatusFailure)
	wantCoreStatus(t, decodeAndInvoke(t, m, ctx, messagesdef.CmdCancelMessagesRequest,
		messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{messageID(1)}}), contract.StatusFailure)
	// A presenter's refusal that names its status — a host's
	// contract.StatusError — answers it (docs/guides/ports.md).
	d.err = contract.StatusError{Status: contract.StatusBusy, Message: "display busy"}
	if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(1), "x")); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("PresentMessages refused with a host status answered %v, want BUSY", err)
	}
	if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdCancelMessagesRequest,
		messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{messageID(1)}}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("CancelMessages refused with a host status answered %v, want BUSY", err)
	}
	d.err = errors.New("display off")
	wantCoreStatus(t, decodeAndInvoke(t, m, msgCtx(0, false), messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(1), "x")), contract.StatusUnsupportedAccess)
	_, err := m.MatterInvoke(ctx, messagesdef.CmdPresentMessagesRequest, "garbage")
	wantCoreStatus(t, err, contract.StatusInvalidCommand)
	_, err = m.MatterInvoke(ctx, messagesdef.CmdCancelMessagesRequest, 42)
	wantCoreStatus(t, err, contract.StatusInvalidCommand)
	_, err = m.MatterInvoke(ctx, 0x05, nil)
	wantCoreStatus(t, err, contract.StatusUnsupportedCommand)
	wantCoreStatus(t, func() error { _, err := m.MatterWrite(ctx, messagesdef.AttrActiveMessageIds, [][]byte{}); return err }(), contract.StatusUnsupportedWrite)
	if _, err := mattercore.NewMessages(mattercore.MessagesConfig{Version: versiontest.Profile()}); !errors.Is(err, mattercore.ErrNilPresenter) {
		t.Errorf("no presenter: %v", err)
	}
	if _, ok := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0042); ok {
		t.Error("an undefined attribute read")
	}
}

func wantCoreStatus(t *testing.T, err error, code contract.Status) {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != code {
		t.Fatalf("error %v, want %s", err, code)
	}
}

// presentWithBareOption encodes a PresentMessagesRequest whose one
// response option carries a MessageResponseId and no Label.
type presentWithBareOption struct {
	messagesdef.PresentMessagesRequestRequest
}

func (p presentWithBareOption) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	spec.PutBytes(enc, tlv.ContextTag(0), p.MessageId)
	spec.PutUint[messagesdef.MessagePriorityEnum](enc, tlv.ContextTag(1), p.Priority)
	spec.PutUint[messagesdef.MessageControlBitmap](enc, tlv.ContextTag(2), p.MessageControl)
	spec.PutNullable(spec.PutUint[uint32])(enc, tlv.ContextTag(3), p.StartTime)
	spec.PutNullable(spec.PutUint[uint64])(enc, tlv.ContextTag(4), p.Duration)
	spec.PutString(enc, tlv.ContextTag(5), p.MessageText)
	enc.StartArray(tlv.ContextTag(6))
	enc.StartStruct(tlv.AnonymousTag())
	spec.PutUint[uint32](enc, tlv.ContextTag(0), 1)
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	_ = enc.EndContainer()
}

// TestMessagesResponseOptionRules pins where connectedhomeip's rules for
// the response options of PresentMessagesRequest are held: in the generated
// decoder, before the server sees the request. chip
// src/app/clusters/messages-server/MessagesCluster.cpp at 043d5633: more than four options
// CONSTRAINT_ERROR (MessagesCluster.cpp:365-367), an option without id or label
// INVALID_COMMAND (MessagesCluster.cpp:375-377), a MessageResponseID below 1 CONSTRAINT_ERROR
// (MessagesCluster.cpp:379-381), a label above 32 CONSTRAINT_ERROR
// (MessagesCluster.cpp:383-386). None of them reaches the presenter.
func TestMessagesResponseOptionRules(t *testing.T) {
	t.Parallel()
	m, d, _ := newMessages(t, messagesdef.FeatureReceivedConfirmation|messagesdef.FeatureConfirmationResponse)
	ctx := msgCtx(1, true)
	with := func(options ...messagesdef.MessageResponseOptionStruct) messagesdef.PresentMessagesRequestRequest {
		req := presentRequest(messageID(1), "x")
		req.Responses = &options
		return req
	}
	if err := decodeAndInvoke(t, m, ctx, messagesdef.CmdPresentMessagesRequest,
		with(messagesdef.MessageResponseOptionStruct{MessageResponseId: 1, Label: strings.Repeat("l", 32)})); err != nil {
		t.Fatalf("an option with id 1 and a 32-byte label: %v", err)
	}
	if len(d.shown) != 1 {
		t.Fatalf("presented %d messages, want 1", len(d.shown))
	}

	five := make([]messagesdef.MessageResponseOptionStruct, 5)
	for i := range five {
		five[i] = messagesdef.MessageResponseOptionStruct{MessageResponseId: uint32(i + 1), Label: "OK"} //nolint:gosec // 1..5
	}
	for _, tc := range []struct {
		name string
		req  spec.Encodable
		want contract.Status
	}{
		{"MessageResponseID 0", with(messagesdef.MessageResponseOptionStruct{MessageResponseId: 0, Label: "OK"}), contract.StatusConstraintError},
		{"a 33-byte label", with(messagesdef.MessageResponseOptionStruct{MessageResponseId: 1, Label: strings.Repeat("l", 33)}), contract.StatusConstraintError},
		{"five options", with(five...), contract.StatusConstraintError},
		{"an option without a label", presentWithBareOption{presentRequest(messageID(2), "x")}, contract.StatusInvalidCommand},
	} {
		_, err := messagesdef.Definition(versiontest.Profile()).Command(messagesdef.CmdPresentMessagesRequest, spec.Request).
			Decode(spectest.Decode(t, spectest.Encode(t, tc.req)))
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != tc.want {
			t.Errorf("%s: the decoder answers %v, want %s", tc.name, err, tc.want)
		}
	}
	if len(d.shown) != 1 {
		t.Errorf("presented %d messages, want the first only", len(d.shown))
	}
}

// TestMessagesTellWhatMoved: a change names the attributes that moved and no
// other, and a CancelMessages of several messages is a change for each: the
// presenter takes each down, called without the server's lock.
func TestMessagesTellWhatMoved(t *testing.T) {
	t.Parallel()
	m, _, _ := newMessages(t, 0)
	var told [][]datatype.AttributeID
	m.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes) })
	step := func(what string, act func() error, want ...[]datatype.AttributeID) {
		t.Helper()
		told = nil
		version := m.MatterDataVersion()
		if err := act(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if moved := int(m.MatterDataVersion() - version); !slices.EqualFunc(told, want, slices.Equal) || moved != len(want) {
			t.Errorf("%s: told %v and advanced by %d, want %v", what, told, moved, want)
		}
	}
	messages, active := messagesdef.AttrMessages, messagesdef.AttrActiveMessageIds
	present := func(id byte) func() error {
		return func() error {
			return decodeAndInvoke(t, m, msgCtx(1, false), messagesdef.CmdPresentMessagesRequest, presentRequest(messageID(id), "text"))
		}
	}
	cancel := func(ids ...[]byte) func() error {
		return func() error {
			return decodeAndInvoke(t, m, msgCtx(1, false), messagesdef.CmdCancelMessagesRequest, messagesdef.CancelMessagesRequestRequest{MessageIds: ids})
		}
	}
	step("queued", present(1), []datatype.AttributeID{messages})
	step("queued, a second", present(2), []datatype.AttributeID{messages})
	step("shown", func() error { m.Presented(t.Context(), messageID(1)); return nil }, []datatype.AttributeID{active})
	step("shown again", func() error { m.Presented(t.Context(), messageID(1)); return nil })
	step("cancelled", cancel(messageID(1), messageID(2)), []datatype.AttributeID{messages, active}, []datatype.AttributeID{messages})
	step("cancelled again", cancel(messageID(1)))
}
