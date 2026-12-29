// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	lcfgdef "thingfabric.dev/go-fabric/cluster/spec/localizationconfiguration"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tfldef "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization"
	unitdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestParityMatterJS_LocalizationConfiguration: SupportedLocales defaults
// to [ActiveLocale] (matter.js LocalizationConfigurationServer.ts:17-21
// at 2fc8945be); a written ActiveLocale outside it is CONSTRAINT_ERROR ("in
// supportedLocales"; chip LocalizationConfigurationCluster.cpp:125-128).
func TestParityMatterJS_LocalizationConfiguration(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	def, err := NewLocalizationConfiguration(LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "de-DE"})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, def, lcfgdef.Definition(versiontest.Profile()), 0)
	if v, _ := def.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lcfgdef.AttrSupportedLocales); !slices.Equal(v.([]string), []string{"de-DE"}) {
		t.Errorf("default SupportedLocales %v", v)
	}

	var written []string
	srv, err := NewLocalizationConfiguration(LocalizationConfigurationConfig{
		Version:      versiontest.Profile(),
		ActiveLocale: "de-DE", SupportedLocales: []string{"de-DE", "en-US"},
		OnWrite: func(_ context.Context, l string) error { written = append(written, l); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lcfgdef.AttrActiveLocale, "en-US"); err != nil {
		t.Fatalf("supported locale: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, lcfgdef.AttrActiveLocale, "fr-FR"); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("unsupported locale: %v, want CONSTRAINT_ERROR", err)
	}
	if _, err := srv.MatterWrite(ctx, lcfgdef.AttrActiveLocale, uint64(1)); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("not a string: %v, want CONSTRAINT_ERROR", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lcfgdef.AttrActiveLocale); v != "en-US" || !slices.Equal(written, []string{"en-US"}) {
		t.Errorf("ActiveLocale %v, persisted %v", v, written)
	}

	for _, cfg := range []LocalizationConfigurationConfig{
		{Version: versiontest.Profile()},
		{Version: versiontest.Profile(), ActiveLocale: "fr-FR", SupportedLocales: []string{"de-DE"}},
	} {
		if _, err := NewLocalizationConfiguration(cfg); !errors.Is(err, ErrLocalizationConfig) {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
	if _, err := NewLocalizationConfiguration(LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "a", SupportedLocales: slices.Repeat([]string{"a"}, 33)}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("33 locales: %v", err)
	}
	refusing, _ := NewLocalizationConfiguration(LocalizationConfigurationConfig{
		Version:      versiontest.Profile(),
		ActiveLocale: "de-DE", SupportedLocales: []string{"de-DE", "en-US"},
		OnWrite: func(context.Context, string) error { return errors.New("no") },
	})
	if _, err := refusing.MatterWrite(ctx, lcfgdef.AttrActiveLocale, "en-US"); err == nil {
		t.Error("host refusal not answered")
	}
}

// TestParityMatterJS_TimeFormatLocalization: the server has CalendarFormat
// (matter.js TimeFormatLocalizationServer.ts:16 at 2fc8945be),
// SupportedCalendarTypes defaults to [ActiveCalendarType] (:24-28), and a
// written ActiveCalendarType outside it is CONSTRAINT_ERROR (chip
// TimeFormatLocalizationCluster.cpp:138-141).
func TestParityMatterJS_TimeFormatLocalization(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	type write struct {
		attr  datatype.AttributeID
		value uint8
	}
	var written []write
	srv, err := NewTimeFormatLocalization(TimeFormatLocalizationConfig{
		Version:    versiontest.Profile(),
		HourFormat: new(tfldef.HourFormatV24Hr), ActiveCalendarType: new(tfldef.CalendarTypeGregorian),
		OnWrite: func(_ context.Context, a datatype.AttributeID, v uint8) error {
			written = append(written, write{a, v})
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, tfldef.Definition(versiontest.Profile()), uint32(tfldef.FeatureCalendarFormat))
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrSupportedCalendarTypes)
	if l, ok := v.(enumList[tfldef.CalendarTypeEnum]); !ok || !slices.Equal(l, enumList[tfldef.CalendarTypeEnum]{tfldef.CalendarTypeGregorian}) {
		t.Errorf("default SupportedCalendarTypes %#v", v)
	}
	enc := tlv.NewEncoder()
	v.(spec.Encodable).EncodeTLV(enc, tlv.AnonymousTag())
	if got, err := enc.Bytes(); err != nil || !slices.Equal(got, []byte{0x16, 0x04, 0x04, 0x18}) {
		t.Errorf("SupportedCalendarTypes TLV % X", got)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tfldef.AttrHourFormat); v != uint8(tfldef.HourFormatV24Hr) {
		t.Errorf("HourFormat %v", v)
	}
	if _, err := srv.MatterWrite(ctx, tfldef.AttrHourFormat, uint64(tfldef.HourFormatV12Hr)); err != nil {
		t.Errorf("HourFormat 12Hr: %v", err)
	}
	// 24Hr after 12Hr: 12Hr is the enum's zero, so only a non-zero value
	// shows the sink reads the stored form.
	if _, err := srv.MatterWrite(ctx, tfldef.AttrHourFormat, uint64(tfldef.HourFormatV24Hr)); err != nil {
		t.Errorf("HourFormat 24Hr: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, tfldef.AttrHourFormat, uint64(7)); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("HourFormat 7: %v, want CONSTRAINT_ERROR", err)
	}
	if _, err := srv.MatterWrite(ctx, tfldef.AttrActiveCalendarType, uint64(tfldef.CalendarTypeGregorian)); err != nil {
		t.Errorf("Gregorian: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, tfldef.AttrActiveCalendarType, uint64(tfldef.CalendarTypeBuddhist)); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("Buddhist, not supported: %v, want CONSTRAINT_ERROR", err)
	}
	// Gregorian is the held ActiveCalendarType: its write reaches no Sink
	// and persists nothing (matter.js observes and stores no equal field,
	// Datasource.ts:1615-1616, :1663-1667 and :1695 at 2fc8945be).
	if want := []write{{tfldef.AttrHourFormat, uint8(tfldef.HourFormatV12Hr)}, {tfldef.AttrHourFormat, uint8(tfldef.HourFormatV24Hr)}}; !slices.Equal(written, want) {
		t.Errorf("persisted %v, want %v", written, want)
	}
	if _, err := NewTimeFormatLocalization(TimeFormatLocalizationConfig{
		Version:    versiontest.Profile(),
		HourFormat: new(tfldef.HourFormatV24Hr), ActiveCalendarType: new(tfldef.CalendarTypeBuddhist), SupportedCalendarTypes: []tfldef.CalendarTypeEnum{tfldef.CalendarTypeGregorian},
	}); !errors.Is(err, ErrLocalizationConfig) {
		t.Errorf("active not supported: %v", err)
	}
	refusing, _ := NewTimeFormatLocalization(TimeFormatLocalizationConfig{Version: versiontest.Profile(), HourFormat: new(tfldef.HourFormatV12Hr), ActiveCalendarType: new(tfldef.CalendarTypeGregorian), OnWrite: func(context.Context, datatype.AttributeID, uint8) error { return errors.New("no") }})
	if _, err := refusing.MatterWrite(ctx, tfldef.AttrHourFormat, uint64(1)); err == nil {
		t.Error("host refusal not answered")
	}
}

// TestParityMatterJS_UnitLocalization: TemperatureUnit defaults to Celsius
// and SupportedTemperatureUnits to [Celsius, Fahrenheit] (matter.js
// UnitLocalizationServer.ts:17-23, :29-31 at 2fc8945be); a written unit
// outside the supported list is CONSTRAINT_ERROR (the "in" constraint,
// unit-localization.element.ts:24-27 at 2fc8945be; chip
// UnitLocalizationCluster.cpp:105-115).
func TestParityMatterJS_UnitLocalization(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var written []unitdef.TempUnitEnum
	srv, err := NewUnitLocalization(UnitLocalizationConfig{
		Version: versiontest.Profile(),
		OnWrite: func(_ context.Context, u unitdef.TempUnitEnum) error { written = append(written, u); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, unitdef.Definition(versiontest.Profile()), uint32(unitdef.FeatureTemperatureUnit))
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), unitdef.AttrTemperatureUnit); v != uint8(unitdef.TempUnitCelsius) {
		t.Errorf("default TemperatureUnit %v", v)
	}
	want := enumList[unitdef.TempUnitEnum]{unitdef.TempUnitCelsius, unitdef.TempUnitFahrenheit}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), unitdef.AttrSupportedTemperatureUnits); !slices.Equal(v.(enumList[unitdef.TempUnitEnum]), want) {
		t.Errorf("default SupportedTemperatureUnits %v", v)
	}
	if _, err := srv.MatterWrite(ctx, unitdef.AttrTemperatureUnit, uint64(unitdef.TempUnitFahrenheit)); err != nil {
		t.Errorf("Fahrenheit: %v", err)
	}
	// Celsius after Fahrenheit: Celsius is the enum's zero, written over a
	// non-zero value.
	if _, err := srv.MatterWrite(ctx, unitdef.AttrTemperatureUnit, uint64(unitdef.TempUnitCelsius)); err != nil {
		t.Errorf("Celsius: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, unitdef.AttrTemperatureUnit, uint64(unitdef.TempUnitKelvin)); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("Kelvin, not supported: %v, want CONSTRAINT_ERROR", err)
	}
	if _, err := srv.MatterWrite(ctx, unitdef.AttrTemperatureUnit, uint64(3)); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("3: %v, want CONSTRAINT_ERROR", err)
	}
	if !slices.Equal(written, []unitdef.TempUnitEnum{unitdef.TempUnitFahrenheit, unitdef.TempUnitCelsius}) {
		t.Errorf("persisted %v", written)
	}

	kelvin := unitdef.TempUnitKelvin
	all, err := NewUnitLocalization(UnitLocalizationConfig{
		Version:                   versiontest.Profile(),
		TemperatureUnit:           &kelvin,
		SupportedTemperatureUnits: []unitdef.TempUnitEnum{unitdef.TempUnitFahrenheit, unitdef.TempUnitCelsius, unitdef.TempUnitKelvin},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := all.MatterWrite(ctx, unitdef.AttrTemperatureUnit, uint64(unitdef.TempUnitCelsius)); err != nil {
		t.Errorf("Celsius of three: %v", err)
	}
	if _, err := NewUnitLocalization(UnitLocalizationConfig{Version: versiontest.Profile(), TemperatureUnit: &kelvin}); !errors.Is(err, ErrLocalizationConfig) {
		t.Errorf("Kelvin of the default two: %v", err)
	}
	// SupportedTemperatureUnits is "2 to 3".
	if _, err := NewUnitLocalization(UnitLocalizationConfig{Version: versiontest.Profile(), SupportedTemperatureUnits: []unitdef.TempUnitEnum{unitdef.TempUnitCelsius}}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("one unit: %v", err)
	}
	refusing, _ := NewUnitLocalization(UnitLocalizationConfig{Version: versiontest.Profile(), OnWrite: func(context.Context, unitdef.TempUnitEnum) error { return errors.New("no") }})
	if _, err := refusing.MatterWrite(ctx, unitdef.AttrTemperatureUnit, uint64(unitdef.TempUnitFahrenheit)); err == nil {
		t.Error("host refusal not answered")
	}
}
