// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// SetRegulatoryConfig's CountryCode after matter.js
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:140-217
// at 2fc8945be (setRegulatoryConfig). matter.js has no device-side test for it; the cases are
// this module's own.
package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// servedLocation is the Location b serves.
func servedLocation(t *testing.T, b *core.BasicInformation) string {
	t.Helper()
	v, _ := b.MatterRead(t.Context(), basicdef.AttrLocation)
	s, ok := v.(tlv.BoundedString)
	if !ok {
		t.Fatalf("Location reads as %T", v)
	}
	return s.Value
}

func TestSetRegulatoryConfigCountryCodeParityMatterJS(t *testing.T) {
	t.Parallel()
	const (
		ok      = gencommdef.CommissioningErrorOk
		refused = gencommdef.CommissioningErrorValueOutsideRange
	)
	for _, tc := range []struct {
		name      string
		refuse    bool
		whitelist []string
		held      string
		code      string
		want      gencommdef.CommissioningErrorEnum
		location  string
	}{
		{name: "a code becomes the Location", held: "XX", code: "NL", want: ok, location: "NL"},
		{name: "XX leaves the Location", held: "DE", code: "XX", want: ok, location: "DE"},
		{name: "change refused", refuse: true, held: "XX", code: "NL", want: refused, location: "XX"},
		{name: "change refused, the code held", refuse: true, held: "DE", code: "DE", want: ok, location: "DE"},
		{name: "change refused, XX", refuse: true, held: "DE", code: "XX", want: ok, location: "DE"},
		{name: "on the whitelist", whitelist: []string{"DE", "NL"}, held: "XX", code: "NL", want: ok, location: "NL"},
		{name: "not on the whitelist", whitelist: []string{"DE"}, held: "XX", code: "NL", want: refused, location: "XX"},
		{name: "the code held, not on the whitelist", whitelist: []string{"DE"}, held: "NL", code: "NL", want: ok, location: "NL"},
		{name: "XX held, not on the whitelist", whitelist: []string{"DE"}, held: "XX", code: "XX", want: ok, location: "XX"},
		{name: "XX not on the whitelist, another held", whitelist: []string{"DE"}, held: "DE", code: "XX", want: refused, location: "DE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := core.NewTestBasicInformation()
			if err := b.RestoreLocation(tc.held); err != nil {
				t.Fatal(err)
			}
			gc := newGencomm(t, core.GeneralCommissioningConfig{
				Version:          versiontest.Profile(),
				BasicInformation: b, LocationCapability: gencommdef.RegulatoryLocationTypeIndoorOutdoor,
				RefuseCountryCodeChange: tc.refuse, CountryCodeWhitelist: tc.whitelist,
			})
			var stored []string
			b.SetOnPersistentWrite(func(_ context.Context, _, location string) error { stored = append(stored, location); return nil })
			var origins []contract.Origin
			b.OnAttributeChange(func(_ context.Context, c contract.Change) { origins = append(origins, c.Origin) })

			ctx := contract.WithOrigin(contract.WithSubject(t.Context(), contract.InternalSubject()), contract.OriginCommand)
			resp, err := gc.MatterInvoke(ctx, gencommdef.CmdSetRegulatoryConfig, gencommdef.SetRegulatoryConfigRequest{
				NewRegulatoryConfig: gencommdef.RegulatoryLocationTypeIndoor, CountryCode: tc.code, Breadcrumb: 7,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := resp.(gencommdef.SetRegulatoryConfigResponse); got.ErrorCode != tc.want {
				t.Errorf("answered %+v, want error code %d", got, tc.want)
			}
			if got := servedLocation(t, b); got != tc.location {
				t.Errorf("Location %q, want %q", got, tc.location)
			}
			moved := tc.location != tc.held
			if moved != (len(stored) == 1 && stored[0] == tc.location) || (!moved && len(stored) != 0) {
				t.Errorf("stored %q, moved %v", stored, moved)
			}
			if moved != (len(origins) == 1 && origins[0] == contract.OriginCommand) || (!moved && len(origins) != 0) {
				t.Errorf("reported with origins %v, moved %v", origins, moved)
			}
			breadcrumb, _ := gc.MatterRead(ctx, gencommdef.AttrBreadcrumb)
			if want := map[bool]uint64{true: 7, false: 0}[tc.want == ok]; breadcrumb != want {
				t.Errorf("Breadcrumb %v, want %d", breadcrumb, want)
			}
		})
	}
}

// TestSetRegulatoryConfigStoreRefusesTheLocation: a store that does not take
// the Location fails the command, and nothing of it is set — in matter.js
// the command is one transaction.
func TestSetRegulatoryConfigStoreRefusesTheLocation(t *testing.T) {
	t.Parallel()
	b := core.NewTestBasicInformation()
	errStore := errors.New("store")
	b.SetOnPersistentWrite(func(context.Context, string, string) error { return errStore })
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: b, LocationCapability: gencommdef.RegulatoryLocationTypeIndoorOutdoor})
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	if _, err := gc.MatterInvoke(ctx, gencommdef.CmdSetRegulatoryConfig, gencommdef.SetRegulatoryConfigRequest{
		NewRegulatoryConfig: gencommdef.RegulatoryLocationTypeIndoor, CountryCode: "NL", Breadcrumb: 7,
	}); !errors.Is(err, errStore) {
		t.Fatalf("answered %v, want the store's error", err)
	}
	if got := servedLocation(t, b); got != "XX" {
		t.Errorf("Location %q, want XX", got)
	}
	if v, _ := gc.MatterRead(ctx, gencommdef.AttrRegulatoryConfig); v != gencommdef.RegulatoryLocationTypeIndoorOutdoor {
		t.Errorf("RegulatoryConfig %v, want it as it was", v)
	}
	if v, _ := gc.MatterRead(ctx, gencommdef.AttrBreadcrumb); v != uint64(0) {
		t.Errorf("Breadcrumb %v, want 0", v)
	}
}

// TestResetLocation: the reset returns to the Location the server was built
// with, whatever was restored or written since, and stores it.
func TestResetLocation(t *testing.T) {
	t.Parallel()
	b := core.NewTestBasicInformation()
	if err := b.RestoreLocation("NL"); err != nil {
		t.Fatal(err)
	}
	var stored []string
	b.SetOnPersistentWrite(func(_ context.Context, _, location string) error { stored = append(stored, location); return nil })
	if err := b.ResetLocation(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := servedLocation(t, b); got != "XX" || len(stored) != 1 || stored[0] != "XX" {
		t.Fatalf("Location %q, stored %q, want XX in both", got, stored)
	}
}
