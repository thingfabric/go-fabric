// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	matterparity "thingfabric.dev/go-fabric/parity"
)

type matterSchemaCC struct {
	Clusters []struct {
		ID       uint32 `json:"id"`
		Name     string `json:"name"`
		Revision uint16 `json:"revision"`
	} `json:"clusters"`
}

func loadSchemaCC(t *testing.T) *matterSchemaCC {
	t.Helper()
	var s matterSchemaCC
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal parity/schema.json: %v", err)
	}
	return &s
}

func findClusterCC(s *matterSchemaCC, id uint32) (revision uint16, found bool) {
	for _, c := range s.Clusters {
		if c.ID == id {
			return c.Revision, true
		}
	}
	return 0, false
}

// TestParityMatterJS_ColorControlClusterRevision pins the ColorControl
// cluster revision against matter.js HEAD so a stale constant fails the
// build before review.
func TestParityMatterJS_ColorControlClusterRevision(t *testing.T) {
	t.Parallel()
	schema := loadSchemaCC(t)
	rev, ok := findClusterCC(schema, uint32(ccdef.ClusterID))
	if !ok {
		t.Fatalf("matter.js schema has no ColorControl cluster (0x%04X)", ccdef.ClusterID)
	}
	if ccdef.Definition(versiontest.Profile()).Revision != rev {
		t.Errorf("ColorControl Revision = %d, want %d (matter.js HEAD)",
			ccdef.Definition(versiontest.Profile()).Revision, rev)
	}
}

// TestParityMatterJS_ColorControlMandatoryAttributes verifies that the
// CT-only ColorControlServer exposes the attributes with conformance M or CT
// (color-control.element.ts); NumberOfPrimaries (M) and the globals are not
// in the list.
func TestParityMatterJS_ColorControlMandatoryAttributes(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	present := make(map[uint32]bool, 16)
	for _, id := range srv.MatterDescribe().Attributes {
		present[uint32(id)] = true
	}
	mandatory := []struct {
		id   uint32
		name string
	}{
		{uint32(ccdef.AttrColorTemperatureMireds), "ColorTemperatureMireds (0x0007)"},
		{uint32(ccdef.AttrColorMode), "ColorMode (0x0008)"},
		{uint32(ccdef.AttrOptions), "Options (0x000F)"},
		{uint32(ccdef.AttrEnhancedColorMode), "EnhancedColorMode (0x4001)"},
		{uint32(ccdef.AttrColorCapabilities), "ColorCapabilities (0x400A)"},
		{uint32(ccdef.AttrColorTempPhysicalMinMireds), "ColorTempPhysicalMinMireds (0x400B)"},
		{uint32(ccdef.AttrColorTempPhysicalMaxMireds), "ColorTempPhysicalMaxMireds (0x400C)"},
		// Conformance "CT" (CoupleColorTempToLevelMinMireds,
		// color-control.element.ts:182-185).
		{uint32(ccdef.AttrCoupleColorTempToLevelMinMireds), "CoupleColorTempToLevelMinMireds (0x400D)"},
		{uint32(ccdef.AttrStartUpColorTemperatureMireds), "StartUpColorTemperatureMireds (0x4010)"},
	}
	for _, m := range mandatory {
		if !present[m.id] {
			t.Errorf("description Attributes missing mandatory %s", m.name)
		}
		_, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(m.id))
		if !ok {
			t.Errorf("MatterRead(0x%04X) returned ok=false for %s", m.id, m.name)
		}
	}
}

// TestParityMatterJS_ColorControlColorCapabilitiesBits verifies that the
// CT-only server advertises exactly the CT capability bit (bit 4 = 0x0010)
// in ColorCapabilities (0x400A) and no HS / XY / EnhancedHue / ColorLoop
// bits: ColorCapabilities states the served features, as matter.js sets it
// from them in initialize (ColorControlServer.ts:409-410).
func TestParityMatterJS_ColorControlColorCapabilitiesBits(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorCapabilities)
	if !ok {
		t.Fatal("MatterRead(ColorCapabilities) returned ok=false")
	}
	caps, ok := raw.(uint16)
	if !ok {
		t.Fatalf("ColorCapabilities expected uint16, got %T", raw)
	}
	const wantCTBit uint16 = 1 << 4
	if caps&wantCTBit == 0 {
		t.Errorf("ColorCapabilities 0x%04X: CT bit (bit 4) not set", caps)
	}
	// No HS, XY, EnhancedHue, or ColorLoop bits.
	const unwantedBits uint16 = (1 << 0) | (1 << 1) | (1 << 2) | (1 << 3)
	if caps&unwantedBits != 0 {
		t.Errorf("ColorCapabilities 0x%04X: non-CT bits set (HS/EnhHS/Loop/XY), CT-only server must not advertise them", caps)
	}
}

// TestParityMatterJS_ColorControlColorModeDefault verifies that the
// CT-only server reports ColorMode = 2 (CT mode) on both ColorMode
// (0x0008) and EnhancedColorMode (0x4001). Matter §3.2.7.10 requires
// ColorMode to reflect the current active color mode; for a CT-only
// device this is always 2.
func TestParityMatterJS_ColorControlColorModeDefault(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	for _, tc := range []struct {
		id   uint32
		name string
	}{
		{uint32(ccdef.AttrColorMode), "ColorMode (0x0008)"},
		{uint32(ccdef.AttrEnhancedColorMode), "EnhancedColorMode (0x4001)"},
	} {
		raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(tc.id))
		if !ok {
			t.Errorf("MatterRead(0x%04X) returned ok=false for %s", tc.id, tc.name)
			continue
		}
		mode, ok := raw.(uint8)
		if !ok {
			t.Errorf("%s expected uint8, got %T", tc.name, raw)
			continue
		}
		const wantCT uint8 = 2
		if mode != wantCT {
			t.Errorf("%s = %d, want %d (CT mode)", tc.name, mode, wantCT)
		}
	}
}

// TestParityMatterJS_ColorControlAcceptedCommands verifies that the
// CT-only server enumerates all four CT-related command IDs so
// AcceptedCommandList (0xFFF9) is correct during commissioning.
func TestParityMatterJS_ColorControlAcceptedCommands(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	got := make(map[uint32]bool)
	for _, id := range srv.MatterDescribe().AcceptedCommands {
		got[uint32(id)] = true
	}
	want := []struct {
		id   uint32
		name string
	}{
		{uint32(ccdef.CmdMoveToColorTemperature), "MoveToColorTemperature (0x0A)"},
		{uint32(ccdef.CmdStopMoveStep), "StopMoveStep (0x47)"},
		{uint32(ccdef.CmdMoveColorTemperature), "MoveColorTemperature (0x4B)"},
		{uint32(ccdef.CmdStepColorTemperature), "StepColorTemperature (0x4C)"},
	}
	for _, w := range want {
		if !got[w.id] {
			t.Errorf("description AcceptedCommands missing %s", w.name)
		}
	}
}

// TestColorControl_FeatureMap_CTOnlyBit4 verifies that the CT-only server
// returns FeatureMap with bit 4 (CT feature) set and the HS and XY bits
// clear: the server lacks the attributes they make mandatory.
func TestColorControl_FeatureMap_CTOnlyBit4(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC) // spec.AttrFeatureMap
	if !ok {
		t.Fatal("MatterRead(FeatureMap 0xFFFC) returned ok=false")
	}
	fm, ok := raw.(uint32)
	if !ok {
		t.Fatalf("FeatureMap expected uint32, got %T", raw)
	}
	const ctBit uint32 = 1 << 4
	if fm&ctBit == 0 {
		t.Errorf("FeatureMap 0x%08X: CT bit (bit 4) not set", fm)
	}
	// No HS (bit 0) or XY (bit 3) bits.
	if fm&(1<<0) != 0 {
		t.Errorf("FeatureMap 0x%08X: HS bit (bit 0) must not be set in CT-only mode", fm)
	}
	if fm&(1<<3) != 0 {
		t.Errorf("FeatureMap 0x%08X: XY bit (bit 3) must not be set in CT-only mode", fm)
	}
}

// TestParityMatterJS_ColorControl_MoveToColorTemperatureCropsToRange verifies
// that MoveToColorTemperature crops the target to [MinMireds, MaxMireds] and
// updates the in-process current value. Mirrors matter.js #transitionTo
// (ColorControlServer.ts:1817-1825), which crops the target to the range
// of the property.
func TestParityMatterJS_ColorControl_MoveToColorTemperatureCropsToRange(t *testing.T) {
	t.Parallel()

	cfg := light.DefaultConfig(versiontest.Profile()) // min=153 max=500
	srv := mustServer(light.New(cfg))
	ctx := context.Background()

	cases := []struct {
		name   string
		target uint16
		want   uint16
	}{
		{"within range → exact", 300, 300},
		{"below min → clamped to min", 100, 153},
		{"above max → clamped to max", 600, 500},
		{"at min boundary", 153, 153},
		{"at max boundary", 500, 500},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv2 := mustServer(light.New(cfg))
			if _, err := invokeWire(ctx, srv2, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: tc.target}); err != nil {
				t.Fatalf("MoveToColorTemperature(%d): %v", tc.target, err)
			}
			v, ok := srv2.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorTemperatureMireds)
			if !ok {
				t.Fatal("ColorTemperatureMireds: ok=false after command")
			}
			if got, _ := v.(uint16); got != tc.want {
				t.Errorf("ColorTemperatureMireds = %d, want %d (target=%d)", got, tc.want, tc.target)
			}
		})
	}
	_ = srv // each case builds a server of its own
}

// TestParityMatterJS_ColorControl_MoveToColorTemperatureTagMapPayload verifies
// the wire payload of MoveToColorTemperature on the bridge's path: decoded
// through the definition, then handed over as the generated request.
func TestParityMatterJS_ColorControl_MoveToColorTemperatureTagMapPayload(t *testing.T) {
	t.Parallel()
	cfg := light.DefaultConfig(versiontest.Profile())
	srv := mustServer(light.New(cfg))
	ctx := context.Background()

	// Tag 0 = ColorTemperatureMireds as uint64 (generic-tag-map encoding);
	// TransitionTime and the two option bitmaps are mandatory as well.
	fields := map[uint8]any{0: uint64(250), 1: uint64(0), 2: uint64(0), 3: uint64(0)}
	if _, err := invokeWire(ctx, srv, ccdef.CmdMoveToColorTemperature, fields); err != nil {
		t.Fatalf("MoveToColorTemperature(tag map): %v", err)
	}
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorTemperatureMireds)
	if !ok {
		t.Fatal("ColorTemperatureMireds: ok=false")
	}
	if got, _ := v.(uint16); got != 250 {
		t.Errorf("ColorTemperatureMireds = %d, want 250", got)
	}
}

// TestColorControl_NoHSXYAttributes verifies that CurrentHue, CurrentSaturation,
// CurrentX, CurrentY are absent from both the description's Attributes() and MatterRead() in
// CT-only mode — they have HS and XY conformance respectively.
func TestColorControl_NoHSXYAttributes(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))

	haveAttrs := make(map[uint32]bool)
	for _, id := range srv.MatterDescribe().Attributes {
		haveAttrs[uint32(id)] = true
	}
	hsXY := []struct {
		id   uint32
		name string
	}{
		{uint32(ccdef.AttrCurrentHue), "CurrentHue (0x0000) — HS conformance"},
		{uint32(ccdef.AttrCurrentSaturation), "CurrentSaturation (0x0001) — HS conformance"},
		{uint32(ccdef.AttrCurrentX), "CurrentX (0x0003) — XY conformance"},
		{uint32(ccdef.AttrCurrentY), "CurrentY (0x0004) — XY conformance"},
	}
	for _, a := range hsXY {
		if haveAttrs[a.id] {
			t.Errorf("description Attributes contains %s but neither HS nor XY feature is set", a.name)
		}
		_, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(a.id))
		if ok {
			t.Errorf("MatterRead(0x%04X) returned ok=true for %s but HS/XY feature absent", a.id, a.name)
		}
	}
}

// TestParityMatterJS_ColorControlStartUpColorTemperatureMireds pins the one
// writable CT attribute: null by default, Manage to write, constraint
// "1 to 65279", nullable (matter.js color-control.element.ts:187-188).
func TestParityMatterJS_ColorControlStartUpColorTemperatureMireds(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	attr := ccdef.AttrStartUpColorTemperatureMireds
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); !ok || v != nil {
		t.Fatalf("initial read = %v, %v; want null", v, ok)
	}
	if got := max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[attr]); got != 4 {
		t.Errorf("MinWritePrivilege = %d, want 4 (Manage, access RW VM)", got)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attr, uint64(250)); err != nil {
		t.Fatalf("write 250: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); v != uint16(250) {
		t.Errorf("after write 250 read %v", v)
	}
	for _, bad := range []any{uint64(0), uint64(65280)} {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attr, bad)
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusConstraintError {
			t.Errorf("write %v = %v, want CONSTRAINT_ERROR", bad, err)
		}
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attr, nil); err != nil {
		t.Fatalf("write null: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); v != nil {
		t.Errorf("after null write read %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrCoupleColorTempToLevelMinMireds); v != uint16(153) {
		t.Errorf("CoupleColorTempToLevelMinMireds = %v, want the physical minimum 153", v)
	}
}
