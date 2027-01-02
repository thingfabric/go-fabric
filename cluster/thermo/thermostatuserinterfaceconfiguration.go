// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"thingfabric.dev/go-fabric/cluster/spec"
	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	unitdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// ThermostatUserInterfaceConfiguration (0x0204) is built on its generated
// definition (cluster/spec/thermostatuserinterfaceconfiguration; ADR
// 0013) and served by the generated default server ([specserver.Server], ADR
// 0017): the ids, the enums, the attribute list, ClusterRevision, the
// privileges (TemperatureDisplayMode RW VO, KeypadLockout and
// ScheduleProgrammingVisibility RW VM) and the write answers all come
// from the definition. The one rule matter.js adds is its initialize
// (packages/node/src/behaviors/thermostat-user-interface-configuration/
// ThermostatUserInterfaceConfigurationServer.ts):
//
//   - TemperatureDisplayMode, when the host gives none, is Fahrenheit if
//     the same endpoint's UnitLocalization server reads TemperatureUnit
//     Fahrenheit, else Celsius (ThermostatUserInterfaceConfigurationServer.ts:16-28: it asks its own
//     endpoint for the server). The host
//     hands that server in as [ThermostatUIConfig.UnitLocalization]; it is
//     read once, at construction, as matter.js reads it once at initialize.
//   - KeypadLockout is NoLockout unless the state holds one (:30-32): the
//     configured value ([ThermostatUIConfig.KeypadLockout]), or — with a
//     [tsuic.SettingStore] — the one written before a restart, which persists
//     as matter.js persists the attribute (quality N,
//     thermostat-user-interface-configuration.element.ts).

// ThermostatUIConfig carries the construction parameters.
type ThermostatUIConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// TemperatureDisplayMode is the initial display unit; nil takes it
	// from UnitLocalization, else Celsius, matter.js's fallback.
	TemperatureDisplayMode *tsuic.TemperatureDisplayModeEnum
	// UnitLocalization, optional, is the UnitLocalization (0x002D) server
	// of the same endpoint (core.NewUnitLocalization). When
	// TemperatureDisplayMode is nil and its TemperatureUnit reads
	// Fahrenheit at construction, the display mode starts at Fahrenheit.
	// Mirrors matter.js
	// ThermostatUserInterfaceConfigurationServer.ts:18-27.
	UnitLocalization *specserver.Server
	// ScheduleProgrammingVisibility, when set, serves the optional
	// attribute with this initial value; nil leaves it out.
	ScheduleProgrammingVisibility *tsuic.ScheduleProgrammingVisibilityEnum
	// KeypadLockout is the initial KeypadLockout; nil is NoLockout.
	KeypadLockout *tsuic.KeypadLockoutEnum
	// Settings, optional, persists KeypadLockout: a value stored there
	// replaces KeypadLockout at construction, and every change — a
	// controller's write or the device's own ([ThermostatUIServer.Set]) —
	// is saved; nil keeps it in memory. Every store.Port is one.
	Settings tsuic.SettingStore
	// SettingKey is the key KeypadLockout persists under in Settings;
	// empty is [DefaultKeypadLockoutSetting]. An endpoint of its own needs
	// a key of its own.
	SettingKey string
	// Sink, optional, is told about every controller write the
	// definition admits, before it is stored (the host persists the
	// setting); an error refuses the write.
	Sink specserver.Sink
	// Logger receives the server's diagnostics; nil logs to
	// slog.Default().
	Logger *slog.Logger
}

// DefaultKeypadLockoutSetting is the settings key KeypadLockout persists
// under when [ThermostatUIConfig.SettingKey] is empty.
const DefaultKeypadLockoutSetting = "thermostat_user_interface_configuration.keypad_lockout"

// ThermostatUIServer is the ThermostatUserInterfaceConfiguration server:
// the generated default server with matter.js's initial values. With
// [ThermostatUIConfig.Settings] every store of KeypadLockout — the
// host's Set, SetAttributes, SetAttributesFrom and SetAttributesKept, a
// [specserver.Tx]'s, a controller's write — runs through the server's
// reaction ([specserver.Config.AroundStore]), so none stores it without
// the save.
type ThermostatUIServer struct {
	*specserver.Server
	keypad *keypadSaves
	// log is Config.Logger; nil logs to slog.Default() ([ThermostatUIServer.logger]).
	log *slog.Logger
}

// keypadSaves serialises the saves of KeypadLockout: the host's save in
// [ThermostatUIServer.aroundStore], a controller's save in
// persistingSink, and the check after either store (settleKeypad). No
// store runs under mu: a store tells the change listeners on the
// caller's goroutine, and a listener may save again. saved is the value last written to the
// Settings, "" before the first. mu is a one-slot channel, so that a waiter is durably
// blocked for a testing/synctest bubble.
type keypadSaves struct {
	mu       chan struct{}
	saved    string
	settings tsuic.SettingStore
	key      string
}

// save writes v to the Settings; the caller holds k.mu.
func (k *keypadSaves) save(ctx context.Context, v any) error {
	text := fmt.Sprintf("%d", v)
	if err := k.settings.SetSetting(ctx, store.Setting(k.key), text); err != nil {
		return err
	}
	k.saved = text
	return nil
}

// persistingSink saves a controller's KeypadLockout write before the
// server stores it, after the host's Sink consented; a failed save
// refuses the write, as a failed commit refuses it in matter.js.
type persistingSink struct {
	next   specserver.Sink
	keypad *keypadSaves
}

func (p persistingSink) MatterWriteAttribute(ctx context.Context, attrID datatype.AttributeID, value any) error {
	if p.next != nil {
		if err := p.next.MatterWriteAttribute(ctx, attrID, value); err != nil {
			return err
		}
	}
	if attrID != tsuic.AttrKeypadLockout || p.keypad == nil {
		return nil
	}
	p.keypad.mu <- struct{}{}
	defer func() { <-p.keypad.mu }()
	if err := p.keypad.save(ctx, value); err != nil {
		return spec.Errorf(contract.StatusFailure, "thermostatuserinterfaceconfiguration: save KeypadLockout: %w", err)
	}
	return nil
}

// NewThermostatUserInterfaceConfiguration builds the server. Its initial
// state is matter.js's initialize: TemperatureDisplayMode as configured,
// else from UnitLocalization, else Celsius; KeypadLockout as stored in
// Settings, else as configured, else NoLockout.
func NewThermostatUserInterfaceConfiguration(cfg ThermostatUIConfig) (*ThermostatUIServer, error) {
	if err := versiondef.Check(cfg.Version, "thermo.ThermostatUIConfig"); err != nil {
		return nil, err
	}
	display := tsuic.TemperatureDisplayModeCelsius
	switch {
	case cfg.TemperatureDisplayMode != nil:
		display = *cfg.TemperatureDisplayMode
	case cfg.UnitLocalization != nil:
		// matter.js ThermostatUserInterfaceConfigurationServer.ts:20-24.
		// No request: construction reads the sibling once.
		if v, ok := cfg.UnitLocalization.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), unitdef.AttrTemperatureUnit); ok && v == any(uint8(unitdef.TempUnitFahrenheit)) {
			display = tsuic.TemperatureDisplayModeFahrenheit
		}
	}
	key := cfg.SettingKey
	if key == "" {
		key = DefaultKeypadLockoutSetting
	}
	keypad := tsuic.KeypadLockoutNoLockout
	if cfg.KeypadLockout != nil {
		keypad = *cfg.KeypadLockout
	}
	if cfg.Settings != nil {
		v, ok, err := cfg.Settings.GetSetting(context.Background(), store.Setting(key)) // no request: construction
		if err != nil {
			return nil, fmt.Errorf("thermostatuserinterfaceconfiguration: load KeypadLockout: %w", err)
		}
		if ok {
			n, perr := strconv.ParseUint(v, 10, 8)
			if perr != nil {
				return nil, fmt.Errorf("thermostatuserinterfaceconfiguration: stored KeypadLockout %q: %w", v, perr)
			}
			keypad = tsuic.KeypadLockoutEnum(n)
		}
	}
	initial := map[datatype.AttributeID]any{
		tsuic.AttrTemperatureDisplayMode: display,
		tsuic.AttrKeypadLockout:          keypad,
	}
	var opts specserver.Selection
	if cfg.ScheduleProgrammingVisibility != nil {
		opts.Attributes = []datatype.AttributeID{tsuic.AttrScheduleProgrammingVisibility}
		initial[tsuic.AttrScheduleProgrammingVisibility] = *cfg.ScheduleProgrammingVisibility
	}
	t := &ThermostatUIServer{log: cfg.Logger}
	sc := specserver.Config{Sink: cfg.Sink, Initial: initial}
	if cfg.Settings != nil {
		t.keypad = &keypadSaves{mu: make(chan struct{}, 1), settings: cfg.Settings, key: key}
		sc.Sink = persistingSink{next: cfg.Sink, keypad: t.keypad}
		sc.AroundStore = t.aroundStore
	}
	srv, err := specserver.New(tsuic.Definition(cfg.Version), opts, sc)
	if err != nil {
		return nil, fmt.Errorf("thermostatuserinterfaceconfiguration: %w", err)
	}
	t.Server = srv
	return t, nil
}

// aroundStore is the server's reaction to every store
// ([specserver.Config.AroundStore]); it runs only with Settings.
//
// A device-side store that sets KeypadLockout saves it to the Settings
// first, as a controller's write is saved (persistingSink): a failed save
// refuses the call and nothing is stored. Which of the two the store is,
// the call's path says ([specserver.StoreWrite]: the Sink runs inside
// store), not its origin: a host Set may carry
// [contract.OriginControllerWrite] and still reaches no Sink.
//
// The save slot is not held while the value is stored: the store tells
// the change listeners on the caller's goroutine, and a listener that sets
// or writes KeypadLockout again takes the slot itself. After the store,
// the Settings are brought to the served value under the slot, as after a
// controller's write of KeypadLockout: a controller's write or another Set
// that saved and stored between this call's save and its store leaves the
// Settings at the value served last. When the store refuses the call, the
// same step puts the served KeypadLockout back into the Settings. A failed
// save after a controller's write is logged; the next save of the setting
// corrects it.
func (s *ThermostatUIServer) aroundStore(ctx context.Context, call specserver.StoreCall, save func(keep func(stored specserver.Siblings)) error) error {
	given, ok := call.Values[tsuic.AttrKeypadLockout]
	if !ok {
		return save(nil)
	}
	if call.Path == specserver.StoreWrite {
		// persistingSink saved the write before its store.
		if err := save(nil); err != nil {
			return err
		}
		if serr := s.settleKeypad(ctx); serr != nil {
			s.logger().WarnContext(ctx, "matter.thermostat_ui.keypad_lockout_not_saved", slog.String("reason", serr.Error()))
			observe.LogPanic(s.logger(), "matter.thermostat_ui.panic", "save_keypad_lockout", serr)
		}
		return nil
	}
	v, err := s.CheckSet(tsuic.AttrKeypadLockout, given, specserver.LocalRead(s))
	if err != nil {
		return fmt.Errorf("thermostatuserinterfaceconfiguration: %w", err)
	}
	if err := func() error {
		s.keypad.mu <- struct{}{}
		defer func() { <-s.keypad.mu }()
		return s.keypad.save(ctx, v)
	}(); err != nil {
		return fmt.Errorf("thermostatuserinterfaceconfiguration: save KeypadLockout: %w", err)
	}
	if err := save(nil); err != nil {
		if rerr := s.settleKeypad(ctx); rerr != nil {
			return errors.Join(err, fmt.Errorf("thermostatuserinterfaceconfiguration: restore KeypadLockout: %w", rerr))
		}
		return err
	}
	if serr := s.settleKeypad(ctx); serr != nil {
		s.logger().WarnContext(ctx, "matter.thermostat_ui.keypad_lockout_not_saved", slog.String("reason", serr.Error()))
		observe.LogPanic(s.logger(), "matter.thermostat_ui.panic", "save_keypad_lockout", serr)
	}
	return nil
}

// settleKeypad brings the Settings to the served KeypadLockout when they
// differ from it, under the save slot. The value it follows is served already, so a
// panic of the Settings is an error like their own.
func (s *ThermostatUIServer) settleKeypad(ctx context.Context) error {
	s.keypad.mu <- struct{}{}
	defer func() { <-s.keypad.mu }()
	cur, _ := s.Value(tsuic.AttrKeypadLockout)
	if fmt.Sprintf("%d", cur) == s.keypad.saved {
		return nil
	}
	return observe.Caught(func() error { return s.keypad.save(ctx, cur) })
}

// logger is the server's logger: Config.Logger, the process default when
// nil.
func (s *ThermostatUIServer) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}
