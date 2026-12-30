// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea

import (
	"context"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestHeldServerReadsTheServersState: the specserver.Server a self-held server
// routes its commands through answers its attributes — the peers a
// request's or response's conformance names — from the server's own
// read, not from defaults of its own.
func TestHeldServerReadsTheServersState(t *testing.T) {
	t.Parallel()
	sentinel := struct{ held bool }{true}
	srv, err := newHeld(sa.Definition(versiontest.Profile()), specserver.Selection{}, func(context.Context, datatype.AttributeID) (any, bool) { return sentinel, true },
		func(context.Context, datatype.CommandID, any) (any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, id := range srv.MatterDescribe().Attributes {
		if id >= 0xFFF8 {
			continue // the globals are the instance's
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != any(sentinel) {
			t.Errorf("attribute 0x%04X reads %v, want the server's own value", id, v)
		}
		read++
	}
	if read == 0 {
		t.Fatal("no attribute read")
	}
}

type selectAll struct{}

func (selectAll) SelectAreas(context.Context, []uint32) (sa.SelectAreasStatus, string, error) {
	return 0, "", nil
}

// TestLocalReadIsTheServersReadAsTheModule: the read a server hands its
// held server answers every attribute as the server's own read under
// the internal subject, with the reading operation's ctx.
func TestLocalReadIsTheServersReadAsTheModule(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Selector: selectAll{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	read := 0
	for _, id := range s.MatterDescribe().Attributes {
		if id >= 0xFFF8 {
			continue // the globals are the instance's
		}
		got, gotOK := s.localRead(ctx, id)
		want, wantOK := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), id)
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Errorf("attribute 0x%04X: localRead %v/%v, MatterRead %v/%v", id, got, gotOK, want, wantOK)
		}
		read++
	}
	if read == 0 {
		t.Fatal("no attribute read")
	}
}
