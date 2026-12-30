// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/localization-configuration/
// LocalizationConfigurationServerTest.ts at 2fc8945be, by meaning.
// matter.js runs EnglishServer, whose detected locale is "en-US" (:16-21),
// sets its state on the root (rootWith :23-25) and writes as a controller
// (writeActiveLocale :27-39). The Go server has no detected locale of its
// own: the host detects it and passes it as ActiveLocale, so a matter.js
// start with only the detected locale is a Go start with ActiveLocale
// "en-US", and a start that knows no locale but the list is one with
// ActiveLocale empty. A write is a MatterWrite on the built server, the
// path the generated runtime runs for a controller's write; a restart is
// the host passing back the locale OnWrite handed it.
package core_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	lcfgdef "thingfabric.dev/go-fabric/cluster/spec/localizationconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestLocalizationConfigurationServerParityMatterJS ports the describe
// "LocalizationConfigurationServer"
// (LocalizationConfigurationServerTest.ts:52-201) where it has a Go
// subject. The refused write (:67-75) is
// TestParityMatterJS_LocalizationConfiguration's. Left: the replacement
// of a configured or stored locale the
// list lacks (:101-110, :152-169, :171-186) and the case that a first
// start warns of no such replacement (:112-118) — the module refuses a
// configured contradictory locale
// (BD-Matter-Localization-ConfiguredStartValueRefused); the
// detected locale overridden by a getter (:188-200), a TypeScript class
// mechanism.
func TestLocalizationConfigurationServerParityMatterJS(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	build := func(t *testing.T, cfg core.LocalizationConfigurationConfig) *specserver.Server {
		t.Helper()
		srv, err := core.NewLocalizationConfiguration(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	check := func(t *testing.T, srv *specserver.Server, active string, supported []string) {
		t.Helper()
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lcfgdef.AttrActiveLocale); v != active {
			t.Errorf("ActiveLocale %v, want %q", v, active)
		}
		if supported == nil {
			return
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lcfgdef.AttrSupportedLocales); !slices.Equal(v.([]string), supported) {
			t.Errorf("SupportedLocales %v, want %q", v, supported)
		}
	}

	// LocalizationConfigurationServerTest.ts:53-58.
	t.Run("defaults to the detected locale and lists it as the only supported locale", func(t *testing.T) {
		t.Parallel()
		check(t, build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "en-US"}), "en-US", []string{"en-US"})
	})

	// LocalizationConfigurationServerTest.ts:60-65.
	t.Run("treats an explicitly undefined SupportedLocales as unset", func(t *testing.T) {
		t.Parallel()
		check(t, build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "en-US", SupportedLocales: nil}), "en-US", []string{"en-US"})
	})

	// LocalizationConfigurationServerTest.ts:77-83.
	t.Run("accepts a controller write of a locale in SupportedLocales", func(t *testing.T) {
		t.Parallel()
		srv := build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "en-US", SupportedLocales: []string{"en-US", "de-DE"}})
		if _, err := srv.MatterWrite(ctx, lcfgdef.AttrActiveLocale, "de-DE"); statusOf(err) != contract.StatusSuccess {
			t.Fatalf("write of de-DE: %v, want SUCCESS", err)
		}
		check(t, srv, "de-DE", nil)
	})

	// LocalizationConfigurationServerTest.ts:85-92. matter.js names the failed constraint "max 35"; the Go
	// constructor refuses the list as a value outside its constraint.
	t.Run("refuses a SupportedLocales entry longer than 35 characters", func(t *testing.T) {
		t.Parallel()
		_, err := core.NewLocalizationConfiguration(core.LocalizationConfigurationConfig{
			Version:      versiontest.Profile(),
			ActiveLocale: "en-US", SupportedLocales: []string{"en-US", strings.Repeat("x", 36)},
		})
		if !errors.Is(err, specserver.ErrInvalidValue) {
			t.Fatalf("a 36-character locale: %v, want specserver.ErrInvalidValue", err)
		}
	})

	// LocalizationConfigurationServerTest.ts:94-99.
	t.Run("builds SupportedLocales from a configured ActiveLocale", func(t *testing.T) {
		t.Parallel()
		check(t, build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "de-DE"}), "de-DE", []string{"de-DE"})
	})

	// LocalizationConfigurationServerTest.ts:120-127. The detected locale "en-US" is not listed, so matter.js
	// starts at the first; a Go host that knows no locale but the list
	// leaves ActiveLocale empty.
	t.Run("starts with a supported locale when the detected locale is not in the configured SupportedLocales", func(t *testing.T) {
		t.Parallel()
		check(t, build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), SupportedLocales: []string{"de-DE", "fr-FR"}}), "de-DE", []string{"de-DE", "fr-FR"})
	})

	// LocalizationConfigurationServerTest.ts:129-133.
	t.Run("prefers the detected locale when it is in the configured SupportedLocales", func(t *testing.T) {
		t.Parallel()
		check(t, build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "en-US", SupportedLocales: []string{"de-DE", "en-US"}}), "en-US", nil)
	})

	// LocalizationConfigurationServerTest.ts:135-150.
	t.Run("keeps a written ActiveLocale across a restart", func(t *testing.T) {
		t.Parallel()
		var stored string
		first := build(t, core.LocalizationConfigurationConfig{
			Version:      versiontest.Profile(),
			ActiveLocale: "en-US", SupportedLocales: []string{"en-US", "de-DE"},
			OnWrite: func(_ context.Context, l string) error { stored = l; return nil },
		})
		if _, err := first.MatterWrite(ctx, lcfgdef.AttrActiveLocale, "de-DE"); statusOf(err) != contract.StatusSuccess {
			t.Fatalf("write of de-DE: %v, want SUCCESS", err)
		}
		second := build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: stored, SupportedLocales: []string{"en-US", "de-DE"}})
		check(t, second, "de-DE", nil)
	})

	// Go's own: an empty, non-nil list is no configuration, as matter.js's
	// `!supportedLocales?.length` (LocalizationConfigurationServer.ts:17
	// at 2fc8945be).
	t.Run("seeds an empty SupportedLocales with the ActiveLocale", func(t *testing.T) {
		t.Parallel()
		check(t, build(t, core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "de-DE", SupportedLocales: []string{}}), "de-DE", []string{"de-DE"})
	})

	// Go's own: with neither a locale nor a list there is nothing to start
	// at — matter.js would take Intl's locale (LocalizationConfigurationServer.ts:35-38), the host's part here.
	t.Run("refuses a configuration with neither ActiveLocale nor SupportedLocales", func(t *testing.T) {
		t.Parallel()
		for _, supported := range [][]string{nil, {}} {
			if _, err := core.NewLocalizationConfiguration(core.LocalizationConfigurationConfig{Version: versiontest.Profile(), SupportedLocales: supported}); !errors.Is(err, core.ErrLocalizationConfig) {
				t.Errorf("SupportedLocales %#v: %v, want ErrLocalizationConfig", supported, err)
			}
		}
	})

	// Go's own (BD-Matter-Localization-ConfiguredStartValueRefused): a
	// configured locale the configured list lacks is refused, where
	// matter.js replaces it (LocalizationConfigurationServerTest.ts:101-110).
	t.Run("refuses a configured ActiveLocale that is not in the configured SupportedLocales", func(t *testing.T) {
		t.Parallel()
		_, err := core.NewLocalizationConfiguration(core.LocalizationConfigurationConfig{Version: versiontest.Profile(), ActiveLocale: "fr-FR", SupportedLocales: []string{"de-DE", "en-US"}})
		if !errors.Is(err, core.ErrLocalizationConfig) {
			t.Fatalf("fr-FR of [de-DE en-US]: %v, want ErrLocalizationConfig", err)
		}
	})
}
