// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/time-format-localization/TimeFormatLocalizationServerTest.ts
// at 2fc8945be. matter.js builds the root with
// TimeFormatLocalizationServer.with("CalendarFormat") over the calendars
// Buddhist, Chinese and Coptic, 24-hour format, Coptic active
// (createEndpoint :57-71), and sets activeCalendarType inside an act; the
// Go form is the server with that configuration and a local MatterWrite of
// ActiveCalendarType. matter.js throws a ConstraintError naming the "in
// supportedCalendarTypes" constraint; the Go assertion is the IM status
// CONSTRAINT_ERROR the runtime answers.
//
// The start-up, write and restart cases (matter.js #4901) run DetectingServer,
// whose detected hour format is 24Hr and detected calendar Gregorian
// (TimeFormatLocalizationServerTest.ts:20-29), with its state set on the root (rootWith TimeFormatLocalizationServerTest.ts:31-33), and write as
// a controller (writeAttribute TimeFormatLocalizationServerTest.ts:46-55). The Go server has no detection of
// its own: the host passes the detected values as HourFormat and
// ActiveCalendarType, so DetectingServer's start is a Go start with 24Hr
// and Gregorian. A write is a MatterWrite on the built server; a restart
// is the host passing back the values OnWrite handed it.
package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	tfldef "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestTimeFormatLocalizationServerParityMatterJS ports the describe
// "TimeFormatLocalizationServer" (TimeFormatLocalizationServerTest.ts:73-97
// at 2fc8945be): the start without CalendarFormat and the two
// createEndpoint cases.
func TestTimeFormatLocalizationServerParityMatterJS(t *testing.T) {
	t.Parallel()
	create := func(t *testing.T) interface {
		MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool)
		MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
	} {
		t.Helper()
		srv, err := core.NewTimeFormatLocalization(core.TimeFormatLocalizationConfig{
			Version:            versiontest.Profile(),
			HourFormat:         new(tfldef.HourFormatV24Hr),
			ActiveCalendarType: new(tfldef.CalendarTypeCoptic),
			SupportedCalendarTypes: []tfldef.CalendarTypeEnum{
				tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeChinese, tfldef.CalendarTypeCoptic,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}

	// TimeFormatLocalizationServerTest.ts:74-78. DetectingServer.with() is the server without CalendarFormat
	// over the detected 24Hr; the Go form is NoFeatures with the host's
	// detected HourFormat. matter.js asserts the hour format; the Go case
	// adds the FeatureMap and the calendar attributes the server leaves out.
	t.Run("starts without the CalendarFormat feature", func(t *testing.T) {
		t.Parallel()
		srv, err := core.NewTimeFormatLocalization(core.TimeFormatLocalizationConfig{Version: versiontest.Profile(), HourFormat: new(tfldef.HourFormatV24Hr), NoFeatures: true})
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrHourFormat); v != uint8(tfldef.HourFormatV24Hr) {
			t.Errorf("HourFormat %v, want 24Hr", v)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); v != uint32(0) {
			t.Errorf("FeatureMap %v (%T), want 0", v, v)
		}
		for _, attr := range []datatype.AttributeID{tfldef.AttrActiveCalendarType, tfldef.AttrSupportedCalendarTypes} {
			if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); ok {
				t.Errorf("attribute 0x%04X served without CalendarFormat: %v", attr, v)
			}
		}
	})

	// TimeFormatLocalizationServerTest.ts:80-85.
	t.Run("accepts valid date formats", func(t *testing.T) {
		t.Parallel()
		srv := create(t)
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrActiveCalendarType, uint8(tfldef.CalendarTypeChinese)); err != nil {
			t.Fatalf("ActiveCalendarType Chinese: %v", err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrActiveCalendarType); v != tfldef.CalendarTypeChinese && v != uint8(tfldef.CalendarTypeChinese) {
			t.Errorf("ActiveCalendarType %v, want Chinese", v)
		}
	})

	// TimeFormatLocalizationServerTest.ts:87-97.
	t.Run("rejects invalid date formats", func(t *testing.T) {
		t.Parallel()
		srv := create(t)
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrActiveCalendarType, uint8(tfldef.CalendarTypeGregorian))
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusConstraintError {
			t.Fatalf("ActiveCalendarType Gregorian: %v, want CONSTRAINT_ERROR", err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrActiveCalendarType); v != tfldef.CalendarTypeCoptic && v != uint8(tfldef.CalendarTypeCoptic) {
			t.Errorf("ActiveCalendarType %v after the refusal, want Coptic", v)
		}
	})
}

// TestTimeFormatLocalizationServerStartParityMatterJS ports the start-up,
// write and restart cases of the describe "TimeFormatLocalizationServer"
// (TimeFormatLocalizationServerTest.ts:99-316 at 2fc8945be) where they have
// a Go subject. An unset ActiveCalendarType (nil) starts at the list's
// first, which is matter.js's start where its detected calendar is not
// listed (:117-123, :160-168). Left: the replacement of a configured
// calendar the list lacks (:146-158) — one the list lacks is refused
// (BD-Matter-Localization-ConfiguredStartValueRefused); the stored-calendar
// cases (:241-260 on node, :262-279 without a node subject); the count of
// detections (:125-137) and the type-level override (:281-293), TypeScript
// mechanisms.
func TestTimeFormatLocalizationServerStartParityMatterJS(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	build := func(t *testing.T, cfg core.TimeFormatLocalizationConfig) *specserver.Server {
		t.Helper()
		srv, err := core.NewTimeFormatLocalization(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	// detecting is DetectingServer's start: 24Hr, Gregorian.
	detecting := func(supported ...tfldef.CalendarTypeEnum) core.TimeFormatLocalizationConfig {
		return core.TimeFormatLocalizationConfig{Version: versiontest.Profile(), HourFormat: new(tfldef.HourFormatV24Hr), ActiveCalendarType: new(tfldef.CalendarTypeGregorian), SupportedCalendarTypes: supported}
	}
	read := func(t *testing.T, srv *specserver.Server, attr datatype.AttributeID) uint8 {
		t.Helper()
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
		if !ok {
			t.Fatalf("no attribute 0x%04X", attr)
		}
		return v.(uint8)
	}
	checkSupported := func(t *testing.T, srv *specserver.Server, want ...tfldef.CalendarTypeEnum) {
		t.Helper()
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrSupportedCalendarTypes)
		if got, w := enum8ListTLV(t, v), wantEnum8List(want...); !slices.Equal(got, w) {
			t.Errorf("SupportedCalendarTypes % X, want % X", got, w)
		}
	}

	// TimeFormatLocalizationServerTest.ts:99-105.
	t.Run("defaults to the detected hour format and calendar, listing the calendar as the only supported type", func(t *testing.T) {
		t.Parallel()
		srv := build(t, detecting())
		if got := read(t, srv, tfldef.AttrHourFormat); got != uint8(tfldef.HourFormatV24Hr) {
			t.Errorf("HourFormat %d, want 24Hr", got)
		}
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeGregorian) {
			t.Errorf("ActiveCalendarType %d, want Gregorian", got)
		}
		checkSupported(t, srv, tfldef.CalendarTypeGregorian)
	})

	// TimeFormatLocalizationServerTest.ts:107-112.
	t.Run("treats an explicitly undefined SupportedCalendarTypes as unset", func(t *testing.T) {
		t.Parallel()
		cfg := detecting()
		cfg.SupportedCalendarTypes = nil
		srv := build(t, cfg)
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeGregorian) {
			t.Errorf("ActiveCalendarType %d, want Gregorian", got)
		}
		checkSupported(t, srv, tfldef.CalendarTypeGregorian)
	})

	// TimeFormatLocalizationServerTest.ts:117-123. matter.js's detected Gregorian is not in the list, so it
	// takes the list's first; the Go server, with no detected value,
	// takes the first of the list for an unset ActiveCalendarType.
	t.Run("starts with a supported calendar when the detected calendar is not in the configured list", func(t *testing.T) {
		t.Parallel()
		cfg := detecting(tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeChinese)
		cfg.ActiveCalendarType = nil
		srv := build(t, cfg)
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeBuddhist) {
			t.Errorf("ActiveCalendarType %d, want Buddhist", got)
		}
		checkSupported(t, srv, tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeChinese)
	})

	// TimeFormatLocalizationServerTest.ts:160-168. matter.js asserts no reset warning; the Go constructor
	// takes no logger and warns about nothing, so the case is the start
	// itself: an unset calendar is no error and no replacement.
	t.Run("logs nothing about a reset on a first start without an ActiveCalendarType", func(t *testing.T) {
		t.Parallel()
		cfg := detecting(tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeChinese)
		cfg.ActiveCalendarType = nil
		if _, err := core.NewTimeFormatLocalization(cfg); err != nil {
			t.Fatalf("start without an ActiveCalendarType: %v", err)
		}
	})

	// TimeFormatLocalizationServerTest.ts:139-144.
	t.Run("builds SupportedCalendarTypes from a configured ActiveCalendarType", func(t *testing.T) {
		t.Parallel()
		cfg := detecting()
		cfg.ActiveCalendarType = new(tfldef.CalendarTypeBuddhist)
		srv := build(t, cfg)
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeBuddhist) {
			t.Errorf("ActiveCalendarType %d, want Buddhist", got)
		}
		checkSupported(t, srv, tfldef.CalendarTypeBuddhist)
	})

	// TimeFormatLocalizationServerTest.ts:170-176.
	t.Run("prefers the detected calendar when it is in the configured list", func(t *testing.T) {
		t.Parallel()
		srv := build(t, detecting(tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeGregorian))
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeGregorian) {
			t.Errorf("ActiveCalendarType %d, want Gregorian", got)
		}
	})

	// TimeFormatLocalizationServerTest.ts:178-188.
	t.Run("rejects a controller write of a calendar outside the supported list with CONSTRAINT_ERROR", func(t *testing.T) {
		t.Parallel()
		srv := build(t, detecting(tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeGregorian))
		if _, err := srv.MatterWrite(ctx, tfldef.AttrActiveCalendarType, uint64(tfldef.CalendarTypeHebrew)); statusOf(err) != contract.StatusConstraintError {
			t.Fatalf("write of Hebrew: %v, want CONSTRAINT_ERROR", err)
		}
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeGregorian) {
			t.Errorf("ActiveCalendarType %d, want Gregorian", got)
		}
	})

	// TimeFormatLocalizationServerTest.ts:190-200.
	t.Run("accepts a controller write of a calendar in the supported list", func(t *testing.T) {
		t.Parallel()
		srv := build(t, detecting(tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeGregorian))
		if _, err := srv.MatterWrite(ctx, tfldef.AttrActiveCalendarType, uint64(tfldef.CalendarTypeBuddhist)); statusOf(err) != contract.StatusSuccess {
			t.Fatalf("write of Buddhist: %v, want SUCCESS", err)
		}
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeBuddhist) {
			t.Errorf("ActiveCalendarType %d, want Buddhist", got)
		}
	})

	// TimeFormatLocalizationServerTest.ts:202-208.
	t.Run("stores HourFormat UseActiveLocale as written", func(t *testing.T) {
		t.Parallel()
		srv := build(t, detecting())
		if _, err := srv.MatterWrite(ctx, tfldef.AttrHourFormat, uint64(tfldef.HourFormatUseActiveLocale)); statusOf(err) != contract.StatusSuccess {
			t.Fatalf("write of UseActiveLocale: %v, want SUCCESS", err)
		}
		if got := read(t, srv, tfldef.AttrHourFormat); got != uint8(tfldef.HourFormatUseActiveLocale) {
			t.Errorf("HourFormat %d, want UseActiveLocale", got)
		}
	})

	// TimeFormatLocalizationServerTest.ts:210-218.
	t.Run("rejects ActiveCalendarType UseActiveLocale while it is not a supported calendar", func(t *testing.T) {
		t.Parallel()
		srv := build(t, detecting())
		if _, err := srv.MatterWrite(ctx, tfldef.AttrActiveCalendarType, uint64(tfldef.CalendarTypeUseActiveLocale)); statusOf(err) != contract.StatusConstraintError {
			t.Fatalf("write of UseActiveLocale: %v, want CONSTRAINT_ERROR", err)
		}
	})

	// TimeFormatLocalizationServerTest.ts:220-239.
	t.Run("keeps written HourFormat and ActiveCalendarType across a restart", func(t *testing.T) {
		t.Parallel()
		cfg := detecting(tfldef.CalendarTypeGregorian, tfldef.CalendarTypeBuddhist)
		stored := cfg
		cfg.OnWrite = func(_ context.Context, attr datatype.AttributeID, v uint8) error {
			switch attr {
			case tfldef.AttrHourFormat:
				stored.HourFormat = new(tfldef.HourFormatEnum(v))
			case tfldef.AttrActiveCalendarType:
				stored.ActiveCalendarType = new(tfldef.CalendarTypeEnum(v))
			}
			return nil
		}
		first := build(t, cfg)
		if _, err := first.MatterWrite(ctx, tfldef.AttrHourFormat, uint64(tfldef.HourFormatV12Hr)); statusOf(err) != contract.StatusSuccess {
			t.Fatalf("write of 12Hr: %v, want SUCCESS", err)
		}
		if _, err := first.MatterWrite(ctx, tfldef.AttrActiveCalendarType, uint64(tfldef.CalendarTypeBuddhist)); statusOf(err) != contract.StatusSuccess {
			t.Fatalf("write of Buddhist: %v, want SUCCESS", err)
		}
		second := build(t, stored)
		if got := read(t, second, tfldef.AttrHourFormat); got != uint8(tfldef.HourFormatV12Hr) {
			t.Errorf("HourFormat after the restart %d, want 12Hr", got)
		}
		if got := read(t, second, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeBuddhist) {
			t.Errorf("ActiveCalendarType after the restart %d, want Buddhist", got)
		}
	})

	// TimeFormatLocalizationServerTest.ts:295-316. The overridden detected formats arrive as the host's
	// configuration.
	t.Run("uses the overridden detected formats of a derived type", func(t *testing.T) {
		t.Parallel()
		srv := build(t, core.TimeFormatLocalizationConfig{
			Version:    versiontest.Profile(),
			HourFormat: new(tfldef.HourFormatV12Hr), ActiveCalendarType: new(tfldef.CalendarTypeBuddhist),
			SupportedCalendarTypes: []tfldef.CalendarTypeEnum{tfldef.CalendarTypeBuddhist},
		})
		if got := read(t, srv, tfldef.AttrHourFormat); got != uint8(tfldef.HourFormatV12Hr) {
			t.Errorf("HourFormat %d, want 12Hr", got)
		}
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeBuddhist) {
			t.Errorf("ActiveCalendarType %d, want Buddhist", got)
		}
	})

	// Go's own: an empty, non-nil list is no configuration, as matter.js's
	// `!supportedCalendarTypes?.length` (TimeFormatLocalizationServer.ts:24
	// at 2fc8945be).
	t.Run("seeds an empty SupportedCalendarTypes with the ActiveCalendarType", func(t *testing.T) {
		t.Parallel()
		cfg := detecting()
		cfg.SupportedCalendarTypes = []tfldef.CalendarTypeEnum{}
		srv := build(t, cfg)
		if got := read(t, srv, tfldef.AttrActiveCalendarType); got != uint8(tfldef.CalendarTypeGregorian) {
			t.Errorf("ActiveCalendarType %d, want Gregorian", got)
		}
		checkSupported(t, srv, tfldef.CalendarTypeGregorian)
	})

	// Go's own (BD-Matter-Localization-ConfiguredStartValueRefused): matter.js
	// takes its detected hour format for an unset one
	// (TimeFormatLocalizationServer.ts:18-20 at 2fc8945be) and its detected
	// calendar for an unset one with an empty list (:24-28); detection is
	// the host's, so both are refused.
	t.Run("refuses an unset HourFormat", func(t *testing.T) {
		t.Parallel()
		cfg := detecting()
		cfg.HourFormat = nil
		if _, err := core.NewTimeFormatLocalization(cfg); !errors.Is(err, core.ErrLocalizationConfig) {
			t.Fatalf("nil HourFormat: %v, want ErrLocalizationConfig", err)
		}
	})
	t.Run("refuses neither an ActiveCalendarType nor SupportedCalendarTypes", func(t *testing.T) {
		t.Parallel()
		cfg := detecting()
		cfg.ActiveCalendarType = nil
		if _, err := core.NewTimeFormatLocalization(cfg); !errors.Is(err, core.ErrLocalizationConfig) {
			t.Fatalf("no calendar: %v, want ErrLocalizationConfig", err)
		}
	})

	// Go's own: without the feature matter.js does not look at calendar state
	// (TimeFormatLocalizationServer.ts:21-23); a calendar configured beside NoFeatures is refused, and
	// HourFormat stays required.
	t.Run("refuses a calendar configured beside NoFeatures", func(t *testing.T) {
		t.Parallel()
		for name, cfg := range map[string]core.TimeFormatLocalizationConfig{
			"ActiveCalendarType":     {Version: versiontest.Profile(), HourFormat: new(tfldef.HourFormatV24Hr), ActiveCalendarType: new(tfldef.CalendarTypeGregorian), NoFeatures: true},
			"SupportedCalendarTypes": {Version: versiontest.Profile(), HourFormat: new(tfldef.HourFormatV24Hr), SupportedCalendarTypes: []tfldef.CalendarTypeEnum{tfldef.CalendarTypeGregorian}, NoFeatures: true},
			"no HourFormat":          {Version: versiontest.Profile(), NoFeatures: true},
		} {
			if _, err := core.NewTimeFormatLocalization(cfg); !errors.Is(err, core.ErrLocalizationConfig) {
				t.Errorf("%s: %v, want ErrLocalizationConfig", name, err)
			}
		}
	})

	// Go's own (BD-Matter-Localization-ConfiguredStartValueRefused): a
	// configured calendar the configured list lacks is refused, where
	// matter.js replaces it (TimeFormatLocalizationServerTest.ts:146-158).
	t.Run("refuses a configured ActiveCalendarType that is not in the configured list", func(t *testing.T) {
		t.Parallel()
		cfg := detecting(tfldef.CalendarTypeBuddhist, tfldef.CalendarTypeGregorian)
		cfg.ActiveCalendarType = new(tfldef.CalendarTypeHebrew)
		if _, err := core.NewTimeFormatLocalization(cfg); !errors.Is(err, core.ErrLocalizationConfig) {
			t.Fatalf("Hebrew of [Buddhist Gregorian]: %v, want ErrLocalizationConfig", err)
		}
	})
}
