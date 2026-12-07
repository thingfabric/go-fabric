// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package interaction

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/im"
)

// TestInvokeBatchResultCarriesItsOutcome: every command of a failed batch
// has the batch's error as its Result's Err, so no Result of a failed
// batch reads as a Success; a suppressed batch returns no Results
// (review #144).
func TestInvokeBatchResultCarriesItsOutcome(t *testing.T) {
	t.Parallel()
	path := im.ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: 2}
	cmds := []CommandRequest{{Path: path}, {Path: path}, {Path: path}}
	res, err := Bind(&recordingProvider{}, Config{}).InvokeBatch(context.Background(), cmds, 2, InvokeOptions{})
	if !errors.Is(err, errRecorded) {
		t.Fatalf("err %v", err)
	}
	if len(res) != len(cmds) {
		t.Fatalf("%d results, want %d", len(res), len(cmds))
	}
	for i, r := range res {
		if !errors.Is(r.Err, errRecorded) {
			t.Errorf("result %d: Err %v, want the batch's error", i, r.Err)
		}
	}
	res, err = Bind(&recordingProvider{}, Config{}).InvokeBatch(context.Background(), cmds, 2, InvokeOptions{SuppressResponse: true})
	if !errors.Is(err, errRecorded) || res != nil {
		t.Fatalf("suppressed: %+v, %v; want no results", res, err)
	}
}
