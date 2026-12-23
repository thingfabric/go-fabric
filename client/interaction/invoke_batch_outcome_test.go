// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
)

// TestInvokeBatchResultCarriesItsOutcome: every command of a failed batch
// has the batch's error as its Result's Err, so no Result of a failed
// batch reads as a Success; a suppressed batch returns no Results
// (review #144).
func TestInvokeBatchResultCarriesItsOutcome(t *testing.T) {
	t.Parallel()
	toggle := spec.CustomRequest{Cluster: 6, Command: 2}
	cmds := []CommandRequest{{Endpoint: 1, Request: toggle}, {Endpoint: 1, Request: toggle}, {Endpoint: 1, Request: toggle}}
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

// TestInvokeWithoutRequest: an invoke names its command through its
// request, so a nil request — single or in a batch — is ErrNoCommands and
// nothing is sent (review #48).
func TestInvokeWithoutRequest(t *testing.T) {
	t.Parallel()
	c := Bind(&recordingProvider{}, Config{})
	if _, err := c.Invoke(context.Background(), 1, nil, InvokeOptions{}); !errors.Is(err, ErrNoCommands) {
		t.Errorf("Invoke(nil): %v, want ErrNoCommands", err)
	}
	cmds := []CommandRequest{{Endpoint: 1, Request: spec.CustomRequest{Cluster: 6, Command: 2}}, {Endpoint: 1}}
	if _, err := c.InvokeBatch(context.Background(), cmds, 2, InvokeOptions{}); !errors.Is(err, ErrNoCommands) {
		t.Errorf("InvokeBatch with a nil request: %v, want ErrNoCommands", err)
	}
	if got := (CommandRequest{Endpoint: 3, Request: spec.CustomRequest{Cluster: 6, Command: 2}}).Path(); got.Endpoint != 3 || got.Cluster != 6 || got.Command != 2 {
		t.Errorf("Path %+v", got)
	}
}
