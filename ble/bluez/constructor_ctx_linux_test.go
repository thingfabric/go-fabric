// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux

package bluez

import (
	"context"
	"errors"
	"testing"
)

// TestConstructorsEndWithTheirContext: a ctx cancelled while the
// construction reads BlueZ's objects ends newCentral and newPeripheral
// with ctx's error, not their own bounds' DeadlineExceeded (review #24, the
// form of wpasupplicant.New).
func TestConstructorsEndWithTheirContext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(context.Context, *fakeBus) error
	}{
		{"central", func(ctx context.Context, b *fakeBus) error {
			_, err := newCentral(ctx, b, testAdapter)
			return err
		}},
		{"peripheral", func(ctx context.Context, b *fakeBus) error {
			_, err := newPeripheral(ctx, b, testAdapter, peripheralConfig{})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newFakeBus()
			b.failWith(methodGetManaged, errHang)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- tc.build(ctx, b) }()
			cancel()
			// Past its own bound the constructor would fail with
			// context.DeadlineExceeded instead.
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("with a cancelled ctx = %v, want context.Canceled", err)
			}
		})
	}
}

// TestDialEndsWithAnEndedContext: NewCentral and NewPeripheral with a ctx
// that already ended fail before they reach the system bus.
func TestDialEndsWithAnEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewCentral(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("NewCentral = %v, want context.Canceled", err)
	}
	if _, err := NewPeripheral(ctx, PeripheralOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("NewPeripheral = %v, want context.Canceled", err)
	}
}
