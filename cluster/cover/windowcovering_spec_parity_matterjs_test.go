// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cover_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestServerMatchesTheGeneratedDefinition holds the server against matter.js
// window-covering-cluster.element.ts (spectest.CheckServer) for each
// position-aware FeatureMap it serves — LF | PA_LF (also when the host
// leaves it zero), TL | PA_TL and both.
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ cfg, want wcdef.Feature }{
		{0, cover.ServedFeatures},
		{cover.ServedFeatures, cover.ServedFeatures},
		{cover.ServedTiltFeatures, cover.ServedTiltFeatures},
		{cover.ServedLiftTiltFeatures, cover.ServedLiftTiltFeatures},
	} {
		srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Type: uint8(wcdef.TypeUnknown), EndProductType: uint8(wcdef.EndProductTypeUnknown), Features: c.cfg})
		if err != nil {
			t.Fatalf("FeatureMap 0x%X: %v", c.cfg, err)
		}
		spectest.CheckServer(t, srv, wcdef.Definition(versiontest.Profile()), uint32(c.want))
	}
}

// TestFeatureMapIsDerivedFromWhatTheServerServes pins the FeatureMaps the
// server serves — every combination of Lift and Tilt, each with or
// without its position-aware feature, as matter.js's WindowCoveringServer
// branches per feature (configStatus, WindowCoveringServer.ts:123-143 at 2fc8945be) —
// and the refusal of the rest with ErrFeatures: AbsolutePosition, a position-aware
// feature without its axis, no axis.
func TestFeatureMapIsDerivedFromWhatTheServerServes(t *testing.T) {
	t.Parallel()
	lf, tl := wcdef.FeatureLift, wcdef.FeatureTilt
	palf, patl := wcdef.FeaturePositionAwareLift, wcdef.FeaturePositionAwareTilt
	tiltType := uint8(wcdef.TypeTiltBlindLift)
	for _, fm := range []wcdef.Feature{lf, lf | palf, tl, tl | patl, lf | tl, lf | palf | tl, lf | tl | patl, lf | palf | tl | patl} {
		cfg := cover.Config{Version: versiontest.Profile(), Features: fm}
		switch {
		case fm&lf != 0 && fm&tl != 0:
			cfg.Type, cfg.EndProductType = tiltType, uint8(wcdef.EndProductTypeInteriorBlind)
		case fm&tl != 0:
			cfg.Type, cfg.EndProductType = uint8(wcdef.TypeShutter), uint8(wcdef.EndProductTypeSwingingShutter)
		}
		if _, err := cover.New(cfg); err != nil {
			t.Errorf("FeatureMap 0x%X: %v", fm, err)
		}
	}
	for _, fm := range []wcdef.Feature{
		palf,
		lf | patl,
		tl | palf,
		cover.ServedLiftTiltFeatures | 1<<3, // AbsolutePosition (bit 3), not in the generated Feature set
	} {
		if _, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: fm, Type: tiltType}); !errors.Is(err, cover.ErrFeatures) {
			t.Errorf("FeatureMap 0x%X: New error %v, want ErrFeatures", fm, err)
		}
	}
}

// TestLiftWithoutPositionAwareness: a Lift-only covering (FeatureMap 0x1)
// serves no position attribute, accepts GoToLiftPercentage, leaves
// LiftPositionAware out of ConfigStatus, and moves by direction —
// UpOrOpen Opening, DownOrClose Closing, StopMotion Stopped — as matter.js's
// WindowCoveringServer does without position awareness
// (WindowCoveringServer.ts:123-127, :384-464, :487-504, :518-560 at
// 2fc8945be).
func TestLiftWithoutPositionAwareness(t *testing.T) {
	t.Parallel()
	srv, err := cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []datatype.AttributeID{wcdef.AttrCurrentPositionLiftPercent100ths, wcdef.AttrTargetPositionLiftPercent100ths, wcdef.AttrCurrentPositionLiftPercentage} {
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a); ok || slices.Contains(srv.MatterDescribe().Attributes, a) {
			t.Errorf("attribute 0x%04X served", a)
		}
	}
	// GoToLiftPercentage is served without position awareness, as
	// matter.js's server implements it for every axis
	// (goToLiftPercentage, WindowCoveringServer.ts:576-592).
	if !slices.Contains(srv.MatterDescribe().AcceptedCommands, wcdef.CmdGoToLiftPercentage) {
		t.Error("GoToLiftPercentage not accepted")
	}
	if st, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrConfigStatus); st.(uint8)&(1<<3) != 0 {
		t.Errorf("ConfigStatus 0x%02X names LiftPositionAware", st)
	}
	status := func() uint8 {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrOperationalStatus)
		return v.(uint8)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, c := range []struct {
		cmd  datatype.CommandID
		want uint8
	}{
		{wcdef.CmdUpOrOpen, 1 | 1<<2},
		{wcdef.CmdStopMotion, 0},
		{wcdef.CmdDownOrClose, 2 | 2<<2},
		{wcdef.CmdStopMotion, 0},
	} {
		if _, err := srv.MatterInvoke(ctx, c.cmd, nil); err != nil {
			t.Fatalf("command 0x%02X: %v", c.cmd, err)
		}
		if got := status(); got != c.want {
			t.Fatalf("after command 0x%02X OperationalStatus 0x%02X, want 0x%02X", c.cmd, got, c.want)
		}
	}
	// GoToLiftPercentage 0 is UpOrOpen, any other value DownOrClose
	// (WindowCoveringServer.ts:586-590 at 2fc8945be).
	for _, c := range []struct {
		pct  uint16
		want uint8
	}{{0, 1 | 1<<2}, {2500, 2 | 2<<2}} {
		if _, err := srv.MatterInvoke(ctx, wcdef.CmdStopMotion, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.MatterInvoke(ctx, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: c.pct}); err != nil {
			t.Fatalf("GoToLiftPercentage(%d): %v", c.pct, err)
		}
		if got := status(); got != c.want {
			t.Fatalf("after GoToLiftPercentage(%d) OperationalStatus 0x%02X, want 0x%02X", c.pct, got, c.want)
		}
	}
}

// TestGoToLiftPercentageTakesTheGeneratedRequest pins the shape the bridge
// hands over, and that a read-only attribute's write is
// UNSUPPORTED_WRITE (matter.js AttributeWriteResponse), an unserved one's
// UNSUPPORTED_ATTRIBUTE.
func TestGoToLiftPercentageTakesTheGeneratedRequest(t *testing.T) {
	t.Parallel()
	srv := mustServer(cover.New(cover.Config{Version: versiontest.Profile()}))
	for _, req := range []any{wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 2500}, &wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 2500}} {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdGoToLiftPercentage, req); err != nil {
			t.Fatalf("GoToLiftPercentage(%T): %v", req, err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrTargetPositionLiftPercent100ths); v != uint16(2500) {
			t.Errorf("TargetPositionLiftPercent100ths = %v, want 2500", v)
		}
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.CmdGoToLiftPercentage, (*wcdef.GoToLiftPercentageRequest)(nil)); err == nil {
		t.Error("GoToLiftPercentage(nil) accepted")
	}
	for attr, want := range map[uint32]contract.Status{
		uint32(wcdef.AttrType):                          contract.StatusUnsupportedWrite,
		uint32(wcdef.AttrCurrentPositionTiltPercentage): contract.StatusUnsupportedAttribute,
	} {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attr), uint8(0))
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != want {
			t.Errorf("write 0x%04X: %v, want status 0x%02X", attr, err, want)
		}
	}
}
