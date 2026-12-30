// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
)

// TestMessagesRefusesAnotherFabricsID: a PresentMessagesRequest whose
// MessageID another fabric's message holds is refused ALREADY_EXISTS, and
// that message stays queued and presented — no MessageComplete for it,
// nothing shown. The accessing fabric's own id still replaces its own
// message.
func TestMessagesRefusesAnotherFabricsID(t *testing.T) {
	t.Parallel()
	m, d, ev := newMessages(t, 0)
	id := messageID(5)
	if err := decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "from fabric 1")); err != nil {
		t.Fatal(err)
	}
	if !m.Presented(context.Background(), id) {
		t.Fatal("Presented")
	}
	shown, events := len(d.shown), len(ev.ids)
	err := decodeAndInvoke(t, m, msgCtx(2, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "from fabric 2"))
	wantCoreStatus(t, err, contract.StatusAlreadyExists)
	if len(d.shown) != shown || len(ev.ids) != events {
		t.Errorf("refused present reached the presenter (%d) or emitted %v", len(d.shown)-shown, ev.ids[events:])
	}
	v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages)
	if l := v.(spec.List[messagesdef.MessageStruct]); len(l) != 1 || l[0].FabricIndex != 1 || l[0].MessageText != "from fabric 1" {
		t.Errorf("Messages %+v", l)
	}
	if a, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrActiveMessageIds); len(a.([][]byte)) != 1 {
		t.Errorf("ActiveMessageIds %v", a)
	}
	// The owner's own replace is unchanged.
	if err := decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "again")); err != nil {
		t.Fatal(err)
	}
	v, _ = m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages)
	if l := v.(spec.List[messagesdef.MessageStruct]); len(l) != 1 || l[0].MessageText != "again" {
		t.Errorf("Messages %+v after the owner's replace", l)
	}
}

// blockingDisplay holds every PresentMessage until release is closed.
type blockingDisplay struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	shown   [][]byte
}

func (b *blockingDisplay) PresentMessage(_ context.Context, msg messagesdef.MessageStruct) error {
	b.entered <- struct{}{}
	<-b.release
	b.mu.Lock()
	b.shown = append(b.shown, msg.MessageId)
	b.mu.Unlock()
	return nil
}

func (b *blockingDisplay) CancelMessage(context.Context, []byte) error { return nil }

// TestMessagesRefusesAnIDAnotherFabricIsPresenting: while fabric 1's
// present of an id runs at the presenter, fabric 2's present of the same
// id is refused before it reaches the presenter.
func TestMessagesRefusesAnIDAnotherFabricIsPresenting(t *testing.T) {
	t.Parallel()
	b := &blockingDisplay{entered: make(chan struct{}, 2), release: make(chan struct{})}
	m, err := core.NewMessages(core.MessagesConfig{Version: versiontest.Profile(), Presenter: b})
	if err != nil {
		t.Fatal(err)
	}
	id := messageID(6)
	done := make(chan error, 1)
	go func() {
		done <- decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "one"))
	}()
	<-b.entered
	second := make(chan error, 1)
	go func() {
		second <- decodeAndInvoke(t, m, msgCtx(2, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "two"))
	}()
	select {
	case err := <-second:
		wantCoreStatus(t, err, contract.StatusAlreadyExists)
		close(b.release)
	case <-b.entered:
		t.Error("fabric 2's present reached the presenter")
		close(b.release)
		<-second
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.shown) != 1 || !bytes.Equal(b.shown[0], id) {
		t.Errorf("shown %v", b.shown)
	}
	v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages)
	if l := v.(spec.List[messagesdef.MessageStruct]); len(l) != 1 || l[0].FabricIndex != 1 || !slices.Equal(l[0].MessageId, id) {
		t.Errorf("Messages %+v", l)
	}
}

// gatedDisplay blocks PresentMessage or CancelMessage while its gate for
// the call is set, and records the cancels.
type gatedDisplay struct {
	mu                    sync.Mutex
	holdPresent, holdCanc bool
	entered               chan struct{}
	release               chan struct{}
	cancelled             [][]byte
}

func (g *gatedDisplay) wait(hold bool) {
	if hold {
		g.entered <- struct{}{}
		<-g.release
	}
}

func (g *gatedDisplay) PresentMessage(context.Context, messagesdef.MessageStruct) error {
	g.mu.Lock()
	hold := g.holdPresent
	g.mu.Unlock()
	g.wait(hold)
	return nil
}

func (g *gatedDisplay) CancelMessage(_ context.Context, id []byte) error {
	g.mu.Lock()
	hold := g.holdCanc
	g.cancelled = append(g.cancelled, id)
	g.mu.Unlock()
	g.wait(hold)
	return nil
}

// TestMessagesPresentOfARemovedFabricIsNotQueued: a present whose fabric is
// removed while the presenter has it is not queued under the removed index;
// the presenter is told to take it down and the request answers
// UNSUPPORTED_ACCESS.
func TestMessagesPresentOfARemovedFabricIsNotQueued(t *testing.T) {
	t.Parallel()
	g := &gatedDisplay{holdPresent: true, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m, err := core.NewMessages(core.MessagesConfig{Version: versiontest.Profile(), Presenter: g})
	if err != nil {
		t.Fatal(err)
	}
	id := messageID(8)
	done := make(chan error, 1)
	go func() {
		done <- decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "x"))
	}()
	<-g.entered
	if err := m.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}
	close(g.release)
	wantCoreStatus(t, <-done, contract.StatusUnsupportedAccess)
	if v, _ := m.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), messagesdef.AttrMessages); len(v.(spec.List[messagesdef.MessageStruct])) != 0 {
		t.Errorf("Messages %+v queued under a removed fabric", v)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.cancelled) != 1 || !bytes.Equal(g.cancelled[0], id) {
		t.Errorf("presenter cancels %v, want the shown id", g.cancelled)
	}
}

// TestMessagesCancelHoldsTheID: while a fabric's cancel of an id runs at
// the presenter, another fabric cannot present that id — even when the host
// completed it in the meantime — so the cancel never takes the other
// fabric's display down.
func TestMessagesCancelHoldsTheID(t *testing.T) {
	t.Parallel()
	g := &gatedDisplay{entered: make(chan struct{}, 1), release: make(chan struct{})}
	m, err := core.NewMessages(core.MessagesConfig{Version: versiontest.Profile(), Presenter: g})
	if err != nil {
		t.Fatal(err)
	}
	id := messageID(9)
	if err := decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "x")); err != nil {
		t.Fatal(err)
	}
	m.Presented(context.Background(), id)
	g.mu.Lock()
	g.holdCanc = true
	g.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		done <- decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdCancelMessagesRequest, messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{id}})
	}()
	<-g.entered
	m.Complete(context.Background(), id, core.MessageOutcome{})
	err = decodeAndInvoke(t, m, msgCtx(2, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "y"))
	close(g.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantCoreStatus(t, err, contract.StatusAlreadyExists)
}

// stagedDisplay holds PresentMessage until presentGo closes and
// CancelMessage until cancelGo closes, signalling each entry.
type stagedDisplay struct {
	presentIn, cancelIn chan struct{}
	presentGo, cancelGo chan struct{}
}

func (d *stagedDisplay) PresentMessage(context.Context, messagesdef.MessageStruct) error {
	d.presentIn <- struct{}{}
	<-d.presentGo
	return nil
}

func (d *stagedDisplay) CancelMessage(context.Context, []byte) error {
	d.cancelIn <- struct{}{}
	<-d.cancelGo
	return nil
}

// TestMessagesRemovedPresentHoldsTheIDUntilItsCancel: a present whose
// fabric was removed keeps its id until the presenter's cancel of it
// returned, so another fabric's present of that id meanwhile is refused
// and not taken down by that cancel.
func TestMessagesRemovedPresentHoldsTheIDUntilItsCancel(t *testing.T) {
	t.Parallel()
	d := &stagedDisplay{presentIn: make(chan struct{}, 2), cancelIn: make(chan struct{}, 2), presentGo: make(chan struct{}), cancelGo: make(chan struct{})}
	m, err := core.NewMessages(core.MessagesConfig{Version: versiontest.Profile(), Presenter: d})
	if err != nil {
		t.Fatal(err)
	}
	id := messageID(10)
	done := make(chan error, 1)
	go func() {
		done <- decodeAndInvoke(t, m, msgCtx(1, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "x"))
	}()
	<-d.presentIn
	if err := m.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}
	close(d.presentGo)
	<-d.cancelIn
	second := make(chan error, 1)
	go func() {
		second <- decodeAndInvoke(t, m, msgCtx(2, true), messagesdef.CmdPresentMessagesRequest, presentRequest(id, "y"))
	}()
	select {
	case err := <-second:
		wantCoreStatus(t, err, contract.StatusAlreadyExists)
	case <-d.presentIn:
		t.Error("fabric 2's present reached the presenter while fabric 1's cancel of the id ran")
	}
	close(d.cancelGo)
	wantCoreStatus(t, <-done, contract.StatusUnsupportedAccess)
}
