// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// cancelRefusingPresenter shows every message and refuses every cancel.
type cancelRefusingPresenter struct{}

func (cancelRefusingPresenter) PresentMessage(context.Context, messagesdef.MessageStruct) error {
	return nil
}

func (cancelRefusingPresenter) CancelMessage(context.Context, []byte) error {
	return errors.New("host refuses the cancel")
}

// lockedBuffer is a bytes.Buffer a slog handler writes from the server's
// take-down goroutine while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestMessagesSetLoggerReceivesTheTakeDownRefusal: the logger
// MessagesConfig.Logger names fabric's removal receives the presenter's
// refused take-down (matter.messages.take_down_refused), not
// slog.Default(). In a synctest bubble: synctest.Wait returns once the
// take-down goroutine is done.
func TestMessagesConfigLoggerReceivesTheTakeDownRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testMessagesConfigLoggerReceivesTheTakeDownRefusal)
}

func testMessagesConfigLoggerReceivesTheTakeDownRefusal(t *testing.T) {
	var out lockedBuffer
	m, err := NewMessages(MessagesConfig{Version: versiontest.Profile(), Presenter: cancelRefusingPresenter{}, Logger: slog.New(slog.NewTextHandler(&out, nil))})
	if err != nil {
		t.Fatal(err)
	}
	id := bytes.Repeat([]byte{7}, 16)
	if err := m.present(context.Background(), 1, messagesdef.PresentMessagesRequestRequest{MessageId: id}); err != nil {
		t.Fatalf("present: %v", err)
	}
	if err := m.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}
	synctest.Wait() // the take-down goroutine has run the refused cancel
	got := out.String()
	if !strings.Contains(got, "matter.messages.take_down_refused") || !strings.Contains(got, "fabric_index=1") {
		t.Errorf("the configured logger got %q, want the take_down_refused line of fabric 1", got)
	}
}

// TestMessagesConfigLoggerNilIsTheDefault: a nil MessagesConfig.Logger
// is slog.Default(), as AccessControl and GeneralDiagnostics have it.
func TestMessagesConfigLoggerNilIsTheDefault(t *testing.T) {
	t.Parallel()
	l := slog.New(slog.DiscardHandler)
	m, err := NewMessages(MessagesConfig{Version: versiontest.Profile(), Presenter: cancelRefusingPresenter{}, Logger: l})
	if err != nil {
		t.Fatal(err)
	}
	if m.logger() != l {
		t.Fatal("logger() is not the configured logger")
	}
	m, err = NewMessages(MessagesConfig{Version: versiontest.Profile(), Presenter: cancelRefusingPresenter{}})
	if err != nil {
		t.Fatal(err)
	}
	if m.logger() != slog.Default() {
		t.Error("a nil Logger is not slog.Default()")
	}
}
