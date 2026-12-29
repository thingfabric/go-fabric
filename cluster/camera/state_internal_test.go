// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"context"
	"sync/atomic"
	"testing"

	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAfterOpClosedTellsAtOnce: a change made under a holder's ctx after
// the holder told — a ctx kept past its tell — joins no afterOp nobody
// commits; it is told when its own tell runs.
func TestAfterOpClosedTellsAtOnce(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(chimedef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{
		Handlers: map[datatype.CommandID]specserver.CommandHandler{
			chimedef.CmdPlayChimeSound: func(context.Context, any) (any, error) { return nil, nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var told atomic.Int32
	srv.OnAttributeChange(func(context.Context, contract.Change) { told.Add(1) })

	held, tell := holdOp(context.Background())
	tx, txTell := begin(held, srv)
	if err := tx.SetAttributes(contract.OriginCommand, specbase.Values{chimedef.AttrEnabled: false}); err != nil {
		t.Fatal(err)
	}
	txTell()
	if n := told.Load(); n != 0 {
		t.Fatalf("told %d changes under the holder, want none before its tell", n)
	}
	tell()
	if n := told.Load(); n != 1 {
		t.Fatalf("told %d changes at the holder's tell, want 1", n)
	}

	tx, txTell = begin(held, srv) // the holder told already
	if err := tx.SetAttributes(contract.OriginCommand, specbase.Values{chimedef.AttrEnabled: true}); err != nil {
		t.Fatal(err)
	}
	txTell()
	if n := told.Load(); n != 2 {
		t.Fatalf("told %d changes, want the late change told by its own tell", n)
	}
}
