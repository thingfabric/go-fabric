// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetVidVerificationStatementOutcomes holds which refusal comes first,
// what a refused command leaves, and that an accepted one advances the
// DataVersion when a value moved.
func TestSetVidVerificationStatementOutcomes(t *testing.T) {
	t.Parallel()
	statement, short, vvsc := bytes.Repeat([]byte{0x21}, 85), []byte{1}, []byte{1, 2, 3}
	vendor, bad := new(datatype.VendorID(0xFFF2)), new(datatype.VendorID(0))
	held := opcredsdef.SetVidVerificationStatementRequest{VendorId: vendor, VidVerificationStatement: &statement, Vvsc: &vvsc}
	for name, tc := range map[string]struct {
		req   opcredsdef.SetVidVerificationStatementRequest
		icac  bool
		want  contract.Status
		moved uint32
	}{
		"a bad vendor before a short statement":        {opcredsdef.SetVidVerificationStatementRequest{VendorId: bad, VidVerificationStatement: &short}, false, contract.StatusConstraintError, 0},
		"a bad vendor before a VVSC with an ICAC":      {opcredsdef.SetVidVerificationStatementRequest{VendorId: bad, Vvsc: &vvsc}, true, contract.StatusConstraintError, 0},
		"a VVSC with an ICAC before a short statement": {opcredsdef.SetVidVerificationStatementRequest{VidVerificationStatement: &short, Vvsc: &vvsc}, true, contract.StatusInvalidCommand, 0},
		"a short statement keeps the vendor":           {opcredsdef.SetVidVerificationStatementRequest{VendorId: vendor, VidVerificationStatement: &short}, false, contract.StatusConstraintError, 0},
		"the vendor alone":                             {opcredsdef.SetVidVerificationStatementRequest{VendorId: new(datatype.VendorID(0xFFF3))}, false, 0, 1},
		"the vendor as held":                           {opcredsdef.SetVidVerificationStatementRequest{VendorId: vendor}, false, 0, 0},
		"everything as held":                           {held, false, 0, 0},
		"cleared":                                      {opcredsdef.SetVidVerificationStatementRequest{VidVerificationStatement: new([]byte{}), Vvsc: new([]byte{})}, false, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fs := newFakeStore()
			oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
			if err != nil {
				t.Fatal(err)
			}
			_, _, fabric := commissionTestFabric(ctx, t, oc)
			fctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric})
			set := func(req opcredsdef.SetVidVerificationStatementRequest) error {
				_, err := oc.MatterInvoke(fctx, opcredsdef.CmdSetVidVerificationStatement, req)
				return err
			}
			first := held
			if id, err := fs.GetIdentity(ctx, fabric); err != nil || len(id.ICAC) > 0 != tc.icac {
				if err != nil || !tc.icac {
					t.Fatalf("the fabric has an ICAC: %v", err)
				}
				id.ICAC = []byte{1}
				if err := fs.UpsertIdentity(ctx, id); err != nil {
					t.Fatal(err)
				}
				first.Vvsc = nil
			}
			if err := set(first); err != nil {
				t.Fatal(err)
			}
			before, _ := fs.GetFabric(ctx, fabric)
			version := oc.MatterDataVersion()
			err = set(tc.req)
			switch {
			case tc.want == 0 && err != nil:
				t.Fatal(err)
			case tc.want != 0 && vidStatusOf(t, err) != tc.want:
				t.Errorf("status %v, want %v", vidStatusOf(t, err), tc.want)
			}
			if got := uint32(oc.MatterDataVersion() - version); got != tc.moved {
				t.Errorf("DataVersion moved by %d, want %d", got, tc.moved)
			}
			after, _ := fs.GetFabric(ctx, fabric)
			same := after.VendorID == before.VendorID && bytes.Equal(after.VIDVerificationStatement, before.VIDVerificationStatement) && bytes.Equal(after.VVSC, before.VVSC)
			if tc.want != 0 && !same {
				t.Errorf("a refused command left %+v, was %+v", after, before)
			}
		})
	}
}
