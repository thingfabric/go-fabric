// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
	"testing/synctest"

	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// panickingPresenter is a presenter that panics in what is broken.
type panickingPresenter struct{ present, cancel bool }

func (p *panickingPresenter) PresentMessage(context.Context, messagesdef.MessageStruct) error {
	if p.present {
		panic("the display is broken")
	}
	return nil
}

func (p *panickingPresenter) CancelMessage(context.Context, []byte) error {
	if p.cancel {
		panic("the display is broken")
	}
	return nil
}

// TestAPresenterThatPanicsHoldsNoMessage: a presenter that panics is one that
// refuses. It keeps no slot of the queue and no id, and nobody waits for it: the same
// present and the same cancel are served once it works.
func TestAPresenterThatPanicsHoldsNoMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { // a present that waits for the cancel is a deadlock of the bubble
		p := &panickingPresenter{present: true}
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
			if present(i) == nil {
				t.Errorf("present %d answers SUCCESS after the panic", i)
			}
		}
		p.present = false
		for i := byte(1); i <= messagesMax; i++ {
			if err := present(i); err != nil {
				t.Fatalf("present %d after the panics: %v", i, err)
			}
		}
		p.cancel = true
		if cancel(1) == nil {
			t.Error("the cancel answers SUCCESS after the panic")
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
