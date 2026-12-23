// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"slices"
	"strconv"
	"testing"
)

// TestCameraSignalListenersRunInOrder: the callbacks of OnCameraSignal run
// in the order they were registered, whatever their number, and one that
// panics does not keep the signal from the others.
func TestCameraSignalListenersRunInOrder(t *testing.T) {
	t.Parallel()
	c := &Controller{served: &served{}}
	var got []string
	want := make([]string, 0, 12)
	for i := range 12 {
		tag := strconv.Itoa(i)
		c.OnCameraSignal(func(context.Context, CameraSignal) {
			got = append(got, tag)
			if i == 3 {
				panic("boom")
			}
		})
		want = append(want, tag)
	}
	c.OnCameraSignal(func(context.Context, CameraSignal) { t.Error("an unsubscribed callback ran") })()
	c.served.emit(t.Context(), CameraSignal{})
	if !slices.Equal(got, want) {
		t.Fatalf("ran %v, want %v", got, want)
	}
}
