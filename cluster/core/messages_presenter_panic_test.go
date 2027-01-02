// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
	"testing/synctest"

	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panickingPresenter is a presenter that panics in what is broken, a present after it
// showed the message; shown are the messages on its display.
type panickingPresenter struct {
	present, cancel bool
	shown           map[string]bool
}

func (p *panickingPresenter) PresentMessage(_ context.Context, msg messagesdef.MessageStruct) error {
	p.shown[string(msg.MessageId)] = true
	if p.present {
		panic("the display is broken")
	}
	return nil
}

func (p *panickingPresenter) CancelMessage(_ context.Context, id []byte) error {
	if p.cancel {
		panic("the display is broken")
	}
	delete(p.shown, string(id))
	return nil
}

// TestAPresenterThatPanicsHoldsNoMessage: the presenter's panic reaches the caller, and
// the queue is as after a refusal. The message keeps no slot and no id, its display is
// taken down, and nobody waits for it: the same present and the same cancel are served
// once the presenter works.
func TestAPresenterThatPanicsHoldsNoMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { // a present that waits for the cancel is a deadlock of the bubble
		p := &panickingPresenter{present: true, shown: map[string]bool{}}
		m, err := NewMessages(MessagesConfig{Version: versiontest.Profile(), Presenter: p})
		if err != nil {
			t.Fatal(err)
		}
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		present := func(id byte) error {
			_, err := m.MatterInvoke(ctx, messagesdef.CmdPresentMessagesRequest, flightReq(id))
			return err
		}
		cancel := func(id byte) error {
			_, err := m.MatterInvoke(ctx, messagesdef.CmdCancelMessagesRequest, messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{flightID(id)}})
			return err
		}
		for i := byte(1); i <= messagesMax; i++ {
			if observe.Catch(func() { _ = present(i) }) == nil {
				t.Errorf("the panic of present %d does not reach the caller", i)
			}
		}
		if len(p.shown) != 0 {
			t.Errorf("%d messages are on the display after the panics, want none", len(p.shown))
		}
		p.present = false
		for i := byte(1); i <= messagesMax; i++ {
			if err := present(i); err != nil {
				t.Fatalf("present %d after the panics: %v", i, err)
			}
		}
		p.cancel = true
		if observe.Catch(func() { _ = cancel(1) }) == nil {
			t.Error("the panic of the cancel does not reach the caller")
		}
		if n := len(queuedIDs(m)); n != int(messagesMax) {
			t.Errorf("%d messages queued after a cancel that failed, want %d", n, messagesMax)
		}
		p.cancel = false
		if err := present(1); err != nil {
			t.Errorf("present after the cancel's panic: %v", err)
		}
		if err := cancel(1); err != nil {
			t.Errorf("cancel after the panic: %v", err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if len(m.inFlight) != 0 || m.presenting != 0 {
			t.Errorf("%d messages at the presenter, %d slots held, want none", len(m.inFlight), m.presenting)
		}
	})
}
