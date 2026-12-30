// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// lockedBuffer is a log sink safe for the handler's concurrent writes.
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

func scenesErrServer(t *testing.T, st *core.ScenesState) *core.ScenesManagement {
	t.Helper()
	s, err := core.NewScenesManagement(core.ScenesConfig{
		Version:     versiontest.Profile(),
		State:       st,
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{&sceneOnOff{on: true}} },
		GroupKnown:  func(_ context.Context, _ datatype.FabricIndex, g datatype.GroupID) bool { return g == 0x0101 },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1, 2}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestScenesStoreRefusalReachesTheCaller: a store that refuses the table
// is not silent. A command's refusal answers FAILURE with the
// change undone and is logged at error level with its cause; a fabric
// removal the store refuses returns the cause from MatterDropFabric and
// ForgetFabric (contract.FabricScopedState: the persistence was not
// updated), the removal made in memory; a refused consequence no caller
// returns (the global scene) is logged.
func TestScenesStoreRefusalReachesTheCaller(t *testing.T) {
	t.Parallel()
	refused := errors.New("the store refuses the scene table")
	refuse := false
	var logs lockedBuffer
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{
		Version: versiontest.Profile(),
		Load:    func(context.Context) ([]byte, error) { return nil, nil },
		Save: func(context.Context, []byte) error {
			if refuse {
				return refused
			}
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}))
	s := scenesErrServer(t, st)
	ctx := context.Background()
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 1}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusSuccess {
		t.Fatalf("StoreScene = %v", r.Status)
	}
	s.StoreGlobalScene(ctx, 2)

	refuse = true
	if r := invoke(t, s, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 2}).(scenesdef.StoreSceneResponse); r.Status != contract.StatusFailure {
		t.Fatalf("StoreScene with the store refusing = %v, want FAILURE", r.Status)
	}
	if got := logs.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, refused.Error()) {
		t.Errorf("the refused command was not logged at error level with its cause; got %q", got)
	}

	s.StoreGlobalScene(ctx, 1)
	if got := logs.String(); !strings.Contains(got, "the store refused the global scene") {
		t.Errorf("the refused global scene was not logged; got %q", got)
	}

	if err := s.MatterDropFabric(ctx, 1); !errors.Is(err, refused) {
		t.Errorf("MatterDropFabric with the store refusing = %v, want the store's error", err)
	}
	if err := st.ForgetFabric(2); !errors.Is(err, refused) {
		t.Errorf("ForgetFabric with the store refusing = %v, want the store's error", err)
	}
	if got := s.MatterHeldFabrics(); len(got) != 0 {
		t.Errorf("held after the refused removals %v, want none (made in memory)", got)
	}

	refuse = false
	if err := s.MatterDropFabric(ctx, 1); err != nil {
		t.Errorf("MatterDropFabric with the store taking the owed table = %v", err)
	}
}

// TestScenesUnloadedTableReachesTheCaller: a table the store does not load
// returns the store's cause — MatterStart wraps it, a scene command still
// answers FAILURE, and a fabric removal returns it (the removal is
// pending, applied once the table loads). The cause is logged once per
// failed load.
func TestScenesUnloadedTableReachesTheCaller(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("the scene store is unavailable")
	refuse := true
	var logs lockedBuffer
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{
		Version: versiontest.Profile(),
		Load: func(context.Context) ([]byte, error) {
			if refuse {
				return nil, unavailable
			}
			return []byte(`[{"f":1,"g":257,"s":1}]`), nil
		},
		Save:   func(context.Context, []byte) error { return nil },
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}))
	s := scenesErrServer(t, st)
	ctx := context.Background()

	err := s.MatterStart(ctx)
	if !errors.Is(err, unavailable) {
		t.Fatalf("MatterStart with the load refused = %v, want the store's error", err)
	}
	if n := strings.Count(logs.String(), unavailable.Error()); n != 1 {
		t.Errorf("one failed load logged %d times, want once; got %q", n, logs.String())
	}
	_, err = s.MatterInvoke(fabric1, 0x04, scenesdef.StoreSceneRequest{GroupId: 0x0101, SceneId: 2})
	var se *spec.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusFailure || !errors.Is(err, unavailable) {
		t.Errorf("StoreScene on an unloaded table = %v, want FAILURE wrapping the store's error", err)
	}
	if err := s.MatterDropFabric(ctx, 1); !errors.Is(err, unavailable) {
		t.Errorf("MatterDropFabric on an unloaded table = %v, want the store's error", err)
	}

	refuse = false
	if err := s.MatterStart(ctx); err != nil {
		t.Fatalf("MatterStart once the store loads = %v", err)
	}
	if got := s.MatterHeldFabrics(); len(got) != 0 {
		t.Errorf("held after the pending removal applied %v, want none", got)
	}
}

// TestScenesUndecodableTableIsLogged: a stored table that does not decode
// still loads as empty, and the loss is logged.
func TestScenesUndecodableTableIsLogged(t *testing.T) {
	t.Parallel()
	var logs lockedBuffer
	st := mustNew(core.NewScenesState(core.ScenesStateConfig{
		Version: versiontest.Profile(),
		Load:    func(context.Context) ([]byte, error) { return []byte(`{not a table`), nil },
		Save:    func(context.Context, []byte) error { return nil },
		Logger:  slog.New(slog.NewTextHandler(&logs, nil)),
	}))
	s := scenesErrServer(t, st)
	if err := s.MatterStart(context.Background()); err != nil {
		t.Fatalf("MatterStart over an undecodable table = %v, want nil (loads as empty)", err)
	}
	if got := s.MatterHeldFabrics(); len(got) != 0 {
		t.Errorf("held %v, want none", got)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "does not decode") {
		t.Errorf("the undecodable table was not logged; got %q", got)
	}
}
