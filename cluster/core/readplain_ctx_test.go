// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type readPlainCtxKey struct{}

// ctxEcoDir records the readPlainCtxKey value its directory reads see.
type ctxEcoDir struct{ seen []any }

func (d *ctxEcoDir) EcosystemDevices(ctx context.Context) []ecodef.EcosystemDeviceStruct {
	d.seen = append(d.seen, ctx.Value(readPlainCtxKey{}))
	return nil
}

func (d *ctxEcoDir) EcosystemLocations(ctx context.Context) []ecodef.EcosystemLocationStruct {
	d.seen = append(d.seen, ctx.Value(readPlainCtxKey{}))
	return nil
}

// TestEcosystemInformationLocalReadCarriesTheContext pins #814: a local
// read (no request behind it) hands the host's directory the read's
// context, not context.Background().
func TestEcosystemInformationLocalReadCarriesTheContext(t *testing.T) {
	t.Parallel()
	dir := &ctxEcoDir{}
	e := mustNew(NewEcosystemInformation(EcosystemInformationConfig{Version: versiontest.Profile(), Directory: dir}))
	ctx := contract.WithSubject(context.WithValue(context.Background(), readPlainCtxKey{}, "local"), contract.InternalSubject())
	for _, id := range []datatype.AttributeID{ecodef.AttrDeviceDirectory, ecodef.AttrLocationDirectory} {
		if _, ok := e.MatterRead(ctx, id); !ok {
			t.Fatalf("MatterRead(0x%04X) failed", id)
		}
	}
	if len(dir.seen) == 0 {
		t.Fatal("the directory was not read")
	}
	for _, v := range dir.seen {
		if v != "local" {
			t.Fatalf("directory ctx value = %v, want the read's", v)
		}
	}
}
