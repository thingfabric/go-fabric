// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build linux

package bluez

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestConstructorsEndWithTheirContext: a ctx cancelled while the
// construction reads BlueZ's objects ends newCentral and newPeripheral at
// once with ctx's error, well before their own bounds (review #24, the
// form of wpasupplicant.New).
func TestConstructorsEndWithTheirContext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bound time.Duration
		build func(context.Context, *fakeBus) error
	}{
		{"central", objectsTimeout, func(ctx context.Context, b *fakeBus) error {
			_, err := newCentral(ctx, b, testAdapter)
			return err
		}},
		{"peripheral", peripheralTimeout, func(ctx context.Context, b *fakeBus) error {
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
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("with a cancelled ctx = %v, want context.Canceled", err)
				}
			case <-time.After(tc.bound / 2):
				t.Fatal("the constructor outlived its ctx")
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
	if _, err := NewPeripheral(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("NewPeripheral = %v, want context.Canceled", err)
	}
}
