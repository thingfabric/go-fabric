// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/applicationbasic"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestEveryStorePathIsTheState: a store through a promoted path of the
// embedded server — SetAttributesFrom, a Tx — is the state State returns
// and the next command is handed, so the command's commit keeps it
// (issue #768).
func TestEveryStorePathIsTheState(t *testing.T) {
	t.Parallel()
	t.Run("SetAttributesFrom", func(t *testing.T) {
		t.Parallel()
		app := newApp(t)
		hidden := basicdef.ApplicationStatusActiveHidden
		if err := app.SetAttributesFrom(context.Background(), contract.OriginHostSet, basicdef.Patch{Status: &hidden}); err != nil {
			t.Fatal(err)
		}
		if got := app.State(context.Background()).Status; got != hidden {
			t.Errorf("State().Status = %v after SetAttributesFrom, want %v", got, hidden)
		}
	})
	t.Run("Tx then a command", func(t *testing.T) {
		t.Parallel()
		srv, err := media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: &inputs{}, Features: inputdef.FeatureNameUpdates, Initial: inputdef.State{
			InputList: []inputdef.InputInfoStruct{{Index: 1, Name: "a"}, {Index: 2, Name: "b"}}, CurrentInput: 1,
		}})
		if err != nil {
			t.Fatal(err)
		}
		two := uint8(2)
		tx := srv.Begin(context.Background())
		if err := tx.SetAttributes(contract.OriginHostSet, inputdef.Patch{CurrentInput: &two}); err != nil {
			t.Fatal(err)
		}
		tx.Commit()
		if got := srv.State(context.Background()).CurrentInput; got != 2 {
			t.Errorf("State().CurrentInput = %d after a Tx, want 2", got)
		}
		if _, err := invoke(t, srv, inputdef.Definition(versiontest.Profile()), inputdef.CmdRenameInput, inputdef.RenameInputRequest{Index: 1, Name: "z"}); err != nil {
			t.Fatal(err)
		}
		if got := read(t, srv, inputdef.AttrCurrentInput); got != uint8(2) {
			t.Errorf("CurrentInput = %v after the command, want 2: the command was handed a state without the Tx's store", got)
		}
	})
}
