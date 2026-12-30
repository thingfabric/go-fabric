// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store/memstore"
)

// inside is what a store or a keystore says of itself when it fails.
const inside = "/var/lib/node/matter.db: page 7 of table fabrics: "

var errInside = errors.New(inside + strings.Repeat("detail ", 60))

// checkDebugText holds a NOCResponse to what a controller may be told: a
// text of at most 128 bytes, valid UTF-8, that says nothing of the store.
func checkDebugText(t *testing.T, resp nocResult) {
	t.Helper()
	if resp.StatusCode == opcredsdef.NodeOperationalCertStatusOk {
		t.Fatal("the command succeeded")
	}
	if resp.DebugText == "" || len(resp.DebugText) > 128 || !utf8.ValidString(resp.DebugText) {
		t.Errorf("DebugText of %d bytes: %q", len(resp.DebugText), resp.DebugText)
	}
	if strings.Contains(resp.DebugText, "matter.db") || strings.Contains(resp.DebugText, "detail") {
		t.Errorf("DebugText tells the controller of the store: %q", resp.DebugText)
	}
}

// TestNOCResponseTellsNothingOfTheStore: a NOC command a store or keystore
// failure ends answers with the step that failed, and the failure itself
// goes to the log.
func TestNOCResponseTellsNothingOfTheStore(t *testing.T) {
	t.Parallel()
	server := func(t *testing.T, st core.StoreFacade, ks contract.OperationalKeystore, fabric datatype.FabricIndex) (*core.OperationalCredentials, *bytes.Buffer) {
		t.Helper()
		log := &bytes.Buffer{}
		oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
			Version: versiontest.Profile(),
			Store:   st, Keystore: ks, SupportedFabrics: 5, FailSafe: armedFailSafe(fabric),
			Logger: slog.New(slog.NewTextHandler(log, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		return oc, log
	}
	logged := func(t *testing.T, log *bytes.Buffer) {
		t.Helper()
		if !strings.Contains(log.String(), inside) {
			t.Errorf("the log lacks the failure:\n%s", log)
		}
	}
	for _, op := range []string{"AddFabric", "UpsertIdentity", "UpsertGroupKeySet", "ReplaceACL"} {
		t.Run("AddNOC/"+op, func(t *testing.T) {
			t.Parallel()
			ctx := overPASE(context.Background())
			st := newRowStore(memstore.New())
			oc, log := server(t, st, nil, 0)
			req := prepareAddNOC(ctx, t, oc)
			st.setFault(func(got string) error {
				if got == op {
					return errInside
				}
				return nil
			})
			resp, err := oc.MatterInvoke(ctx, opcredsdef.CmdAddNoc, req)
			if err != nil {
				t.Fatal(err)
			}
			checkDebugText(t, nocAnswer(resp))
			logged(t, log)
		})
	}
	for _, kind := range []error{contract.ErrKeystorePublicKey, contract.ErrKeystoreState, contract.ErrKeystoreFabric, errKeystoreDown} {
		t.Run("AddNOC/"+kind.Error(), func(t *testing.T) {
			t.Parallel()
			ctx := overPASE(context.Background())
			ks := &activateFailingKeystore{opaqueKeystore: &opaqueKeystore{committed: map[datatype.FabricIndex]*ecdsa.PrivateKey{}}, err: fmt.Errorf("%w: %w", errInside, kind)}
			oc, log := server(t, memstore.New(), ks, 0)
			resp, err := oc.MatterInvoke(ctx, opcredsdef.CmdAddNoc, prepareAddNOC(ctx, t, oc))
			if err != nil {
				t.Fatal(err)
			}
			checkDebugText(t, nocAnswer(resp))
			logged(t, log)
		})
	}
	t.Run("UpdateNOC", func(t *testing.T) {
		t.Parallel()
		ctx := overPASE(context.Background())
		st := newRowStore(memstore.New())
		r := newRowRig(t, st, nil)
		idx, root := r.commission(ctx, t)
		r.armOver(ctx, t, idx, 60)
		st.setFault(func(op string) error {
			if op == "UpdateFabricCredentials" {
				return errInside
			}
			return nil
		})
		checkDebugText(t, r.updateNOC(ctx, t, idx, root, testDefaultNodeID))
	})
}

// TestNOCResponseDebugTextFits: a text made of what the request carries is
// cut at the 128 bytes the response may hold, between two characters.
func TestNOCResponseDebugTextFits(t *testing.T) {
	t.Parallel()
	ctx := overPASE(context.Background())
	r := newRowRig(t, newRowStore(memstore.New()), nil)
	first, _ := r.commission(ctx, t)
	second, _ := r.commission(ctx, t)
	// 32 bytes that a quoted form spells with four characters each.
	label := strings.Repeat("\u0001", 32)
	for _, idx := range []datatype.FabricIndex{first, second} {
		admin := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx})
		resp, err := r.oc.MatterInvoke(admin, opcredsdef.CmdUpdateFabricLabel, opcredsdef.UpdateFabricLabelRequest{Label: label})
		if err != nil {
			t.Fatal(err)
		}
		if nr := nocAnswer(resp); idx == second {
			if nr.StatusCode != opcredsdef.NodeOperationalCertStatusLabelConflict {
				t.Fatalf("the label of another fabric: %+v", nr)
			}
			checkDebugText(t, nr)
		}
	}
}
