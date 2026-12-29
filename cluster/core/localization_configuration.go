// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	lcfgdef "thingfabric.dev/go-fabric/cluster/spec/localizationconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// ErrLocalizationConfig rejects a localization configuration (of
// LocalizationConfiguration, TimeFormatLocalization or UnitLocalization)
// whose configured active value is not among its supported ones, that
// lists a temperature unit twice, or that names neither an active locale
// nor a supported one.
var ErrLocalizationConfig = errors.New("core: localization: active value not supported")

// LocalizationConfigurationConfig carries the construction parameters of
// a LocalizationConfiguration server.
type LocalizationConfigurationConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// ActiveLocale is the locale the node starts with: the host's
	// detected locale (matter.js takes Intl's), or the one it persisted
	// from an earlier write. Empty is nothing configured: the first of
	// SupportedLocales. A locale SupportedLocales does not hold is
	// refused.
	ActiveLocale string
	// SupportedLocales lists the locales a controller may choose; empty
	// (nil or zero length) is [ActiveLocale]. One of the two must be
	// given.
	SupportedLocales []string
	// OnWrite, when set, is handed a controller-written ActiveLocale that
	// passed the checks, before it is stored — the host persists it here.
	// An error refuses the write.
	OnWrite func(ctx context.Context, activeLocale string) error
}

// NewLocalizationConfiguration builds a LocalizationConfiguration (0x002B)
// server on the generated definition (cluster/spec/
// localizationconfiguration, ADR 0013).
//
// Mirrors matter.js packages/node/src/behaviors/localization-configuration/
// LocalizationConfigurationServer.ts initialize (:16-33 at 2fc8945be): an
// empty or unset SupportedLocales is seeded with [ActiveLocale], the
// detected locale when none is set (:17-21); an ActiveLocale that is set
// and supported is kept (:22-25); otherwise the detected locale when the
// list holds it, else the list's first (:27-28, :32). The detected locale
// is the host's here — matter.js's detectedLocale getter is an override
// point (:35-38) — and arrives as ActiveLocale, so with ActiveLocale
// empty no detected locale is known and the start is the list's first.
// One rule departs, the same for the three localization servers: matter.js
// replaces a set locale the list lacks, with a warning (:29-31); here a
// configured ActiveLocale is the host's explicit statement, and one the
// list lacks is refused with [ErrLocalizationConfig]
// (notes/parity/by_design.md
// BD-Matter-Localization-ConfiguredStartValueRefused).
//
// A written ActiveLocale that SupportedLocales does not hold is
// CONSTRAINT_ERROR: the attribute's model constraint is
// "in supportedLocales", which matter.js's validator enforces
// (packages/node/src/behavior/state/validation/constraint.ts:157-168 at
// 2fc8945be, packages/model/src/aspects/Constraint.ts test Constraint.ts:164-170) and the
// generated runtime evaluates before the sink sees the value
// (specserver.Elements.ValidateWrite); connectedhomeip answers the same
// (src/app/clusters/localization-configuration-server/
// LocalizationConfigurationCluster.cpp SetActiveLocale LocalizationConfigurationCluster.cpp:123-128,
// IsSupportedLocale LocalizationConfigurationCluster.cpp:172-187, at the harness pin
// 043d5633caf595cf69465d9fe9ae69d58b729ab9).
func NewLocalizationConfiguration(cfg LocalizationConfigurationConfig) (*specserver.Server, error) {
	if err := versiondef.Check(cfg.Version, "core.LocalizationConfigurationConfig"); err != nil {
		return nil, err
	}
	active := cfg.ActiveLocale
	supported := slices.Clone(cfg.SupportedLocales)
	switch {
	case len(supported) == 0 && active == "":
		return nil, fmt.Errorf("%w: LocalizationConfiguration: neither ActiveLocale nor SupportedLocales", ErrLocalizationConfig)
	case len(supported) == 0:
		supported = []string{active}
	case active == "":
		active = supported[0]
	case !slices.Contains(supported, active):
		return nil, fmt.Errorf("%w: LocalizationConfiguration: ActiveLocale %q not in SupportedLocales %q", ErrLocalizationConfig, active, supported)
	}
	srv, err := specserver.New(lcfgdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Sink: localeSink{onWrite: cfg.OnWrite},
		Initial: map[datatype.AttributeID]any{
			lcfgdef.AttrActiveLocale:     active,
			lcfgdef.AttrSupportedLocales: supported,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: LocalizationConfiguration: %w", err)
	}
	return srv, nil
}

// localeSink hands a written ActiveLocale to the host. Membership in
// SupportedLocales is the runtime's "in" constraint, refused before the
// sink is called.
type localeSink struct {
	onWrite func(ctx context.Context, activeLocale string) error
}

// MatterWriteAttribute implements [specserver.Sink]; ActiveLocale is the only
// writable attribute.
func (s localeSink) MatterWriteAttribute(ctx context.Context, _ datatype.AttributeID, value any) error {
	locale, _ := value.(string)
	if s.onWrite != nil {
		if err := s.onWrite(ctx, locale); err != nil {
			return fmt.Errorf("core: LocalizationConfiguration: %w", err)
		}
	}
	return nil
}
