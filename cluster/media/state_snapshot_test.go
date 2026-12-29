// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestStateIsOneStore: State reads the attributes one store left, never
// one attribute from a host set and its sibling from the set before. The
// host flips InputList and CurrentInput together, one SetAttributes each
// time, between two states whose CurrentInput is the length of the list;
// a state read attribute by attribute mixes them.
func TestStateIsOneStore(t *testing.T) {
	t.Parallel()
	list := func(n int) []inputdef.InputInfoStruct {
		out := make([]inputdef.InputInfoStruct, n)
		for i := range out {
			out[i] = inputdef.InputInfoStruct{Index: uint8(i + 1), Name: "in"}
		}
		return out
	}
	short, long := list(1), list(5)
	srv, err := media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: &inputs{}, Initial: inputdef.State{InputList: short, CurrentInput: 1}})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			l, cur := short, uint8(1)
			if i%2 == 1 {
				l, cur = long, uint8(5)
			}
			if err := srv.SetAttributes(context.Background(), inputdef.Patch{InputList: &l, CurrentInput: &cur}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	defer func() { close(stop); wg.Wait() }()
	for range 20000 {
		st := srv.State(context.Background())
		if int(st.CurrentInput) != len(st.InputList) {
			t.Fatalf("State() = %d inputs with CurrentInput %d: a state no store left", len(st.InputList), st.CurrentInput)
		}
	}
}
