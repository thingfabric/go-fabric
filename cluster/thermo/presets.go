// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/thermostat/ThermostatServer.ts (matter.js) — pin lifts are followed function by function.

package thermo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/tlv"
)

// The Presets feature of the Thermostat server: the port of matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts at 2fc8945be —
// the seed and the active-handle check of initialize (:284-309),
// #validatePresetWriteRequest (:1834-1960), #normalizePresets (:1985-2009)
// and #validatePresetCommit (:2016-2064), handleSetActivePresetRequest /
// setActivePresetRequest with #applyPresetSetpoints (:512-556) and the
// Presets accessor over persistedPresets (:3169-3213).

// ErrPresets reports a ThermostatConfig whose presets the server refuses:
// a NumberOfPresets or PresetTypes outside their constraints, configured
// presets the write rules refuse, or a [tdef.PresetStore] that fails to load —
// with TSUGGEST also a [SuggestionStore] that fails to load or to save the
// stored list pruned at the start.
var ErrPresets = errors.New("thermo: preset configuration refused")

// presetHandleLength is the length of a handle the server issues —
// matter.js `entropy.randomBytes(16)` (ThermostatServer.ts:1996 at 2fc8945be).
const presetHandleLength = 16

// EncodePresets is the TLV encoding of a Presets list a [tdef.PresetStore]
// keeps.
func EncodePresets(presets []tdef.PresetStruct) []byte {
	enc := tlv.NewEncoder()
	spec.List[tdef.PresetStruct](presets).EncodeTLV(enc, tlv.AnonymousTag())
	b, _ := enc.Bytes() // an encoder of a well-formed list does not fail
	return b
}

// DecodePresets decodes what [EncodePresets] encoded.
func DecodePresets(p *schema.VersionProfile, b []byte) ([]tdef.PresetStruct, error) {
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return nil, fmt.Errorf("thermo: decode presets: %w", err)
	}
	v, err := tdef.Definition(p).Attribute(tdef.AttrPresets).Decode(n)
	if err != nil {
		return nil, fmt.Errorf("thermo: decode presets: %w", err)
	}
	list, _ := v.(spec.List[tdef.PresetStruct])
	return []tdef.PresetStruct(list), nil
}

// asStatus is the IM status an error carries, if any ([specserver.CarriesStatus]:
// a host's contract.StatusError or an im.StatusCodeError).
func asStatus(err error) (contract.Status, bool) {
	if specserver.CarriesStatus(err) {
		return specserver.StatusOf(err), true
	}
	return 0, false
}

// presetsValue is a Presets value as the server handles it: the bridge
// decodes a write as spec.List, a host may pass a plain slice.
func presetsValue(v any) ([]tdef.PresetStruct, error) {
	switch x := v.(type) {
	case spec.List[tdef.PresetStruct]:
		return []tdef.PresetStruct(x), nil
	case []tdef.PresetStruct:
		return x, nil
	}
	return nil, spec.Errorf(contract.StatusConstraintError, "thermo: Presets value %T is not a list of PresetStruct", v)
}

// handleKey is a handle's map key (matter.js Bytes.toHex).
func handleKey(h []byte) string { return hex.EncodeToString(h) }

// presetName is a preset's name, nil for "no name": absent and null are
// one value (ThermostatServer.ts:1859).
func presetName(p tdef.PresetStruct) *string {
	if p.Name == nil || p.Name.Null {
		return nil
	}
	return &p.Name.Value
}

// presetRules is what the preset validation reads besides the presets:
// the feature selection, the effective setpoint limits, the preset types
// and the count.
type presetRules struct {
	heat, cool       bool
	heatMin, heatMax int
	coolMin, coolMax int
	numberOfPresets  int
	types            []tdef.PresetTypeStruct
	scenarios        *spec.Enum
}

// scenarioName is the PresetScenarioEnum name of a scenario, for
// the messages.
func (r presetRules) scenarioName(sc tdef.PresetScenarioEnum) string {
	values := r.scenarios.Values
	for i := range values {
		if values[i].Value == uint64(sc) {
			return values[i].Name
		}
	}
	return fmt.Sprintf("%d", sc)
}

// presetRules reads the rules from the server's state; the caller holds
// s.mu.
func (s *ThermostatServer) presetRules() presetRules {
	st := &s.setpoints
	r := presetRules{heat: st.heat.served, cool: st.cool.served, numberOfPresets: int(s.numberOfPresets), types: s.presetTypes, scenarios: tdef.PresetScenarioEnumDef(s.profile)}
	if r.heat {
		r.heatMin, r.heatMax = st.heat.effectiveLimits()
	}
	if r.cool {
		r.coolMin, r.coolMax = st.cool.effectiveLimits()
	}
	return r
}

// validatePresetWrite is matter.js #validatePresetWriteRequest
// (ThermostatServer.ts:1834-1959 at 2fc8945be): the checks of a Presets
// write, with old the stored presets (seeding — old undefined — admits the
// handles the application states). It judges the list as it was
// written, always before [normalizePresetCommit] issues a handle. matter.js
// judges a list again in the same transaction once it issued handles, and
// keeps those apart (#presetsIn, ThermostatServer.ts:1818-1829); no list seen
// here carries one. Preset by preset the handle is checked first, then
// the scenario and whether its type takes a name, then the total and
// per-scenario counts, then the duplicate name (:1861-1927), so an unknown
// handle in an over-long list is NOT_FOUND and one more unnamed preset for a
// full scenario RESOURCE_EXHAUSTED.
func (r presetRules) validatePresetWrite(presets, old []tdef.PresetStruct, seeding bool) error {
	oldByHandle := map[string]tdef.PresetStruct{}
	for _, p := range old {
		if !p.PresetHandle.Null {
			oldByHandle[handleKey(p.PresetHandle.Value)] = p
		}
	}
	types := map[tdef.PresetScenarioEnum]tdef.PresetTypeStruct{}
	for _, t := range r.types {
		types[t.PresetScenario] = t
	}
	names := map[tdef.PresetScenarioEnum][]*string{}
	counts := map[tdef.PresetScenarioEnum]int{}
	seen := map[string]bool{}
	for index, p := range presets {
		name := presetName(p)
		builtIn := !p.BuiltIn.Null && p.BuiltIn.Value
		scenario := r.scenarioName(p.PresetScenario)
		if !p.PresetHandle.Null {
			key := handleKey(p.PresetHandle.Value)
			if seen[key] {
				return spec.Errorf(contract.StatusConstraintError, "Duplicate presetHandle %s in new Presets", key)
			}
			oldPreset, known := oldByHandle[key]
			switch {
			case known:
				if !p.BuiltIn.Null && oldPreset.BuiltIn != p.BuiltIn {
					return spec.Errorf(contract.StatusConstraintError, "BuiltIn of preset %s is not the stored one", key)
				}
			case seeding:
				// The configuration's own handles and BuiltIn values.
			default:
				return spec.Errorf(contract.StatusNotFound, "no stored preset has the handle %s, and a new one is written with a null handle", key)
			}
			seen[key] = true
		} else if builtIn {
			return spec.Errorf(contract.StatusConstraintError, "a new preset with BuiltIn true")
		}

		t, ok := types[p.PresetScenario]
		if !ok {
			return spec.Errorf(contract.StatusConstraintError, "No PresetType defined for scenario %s", scenario)
		}
		if name != nil && t.PresetTypeFeatures&tdef.PresetTypeFeaturesSupportsNames == 0 {
			return spec.Errorf(contract.StatusConstraintError, "the preset type of scenario %s takes no name", scenario)
		}
		// Mirrors matter.js ThermostatServer.ts:1904-1916 at 2fc8945be
		// (#validatePresetWriteRequest): the total and the per-scenario
		// count, for this appended preset.
		if index+1 > r.numberOfPresets {
			return spec.Errorf(contract.StatusResourceExhausted, "Number of presets (%d) exceeds NumberOfPresets (%d)", len(presets), r.numberOfPresets)
		}
		if count := counts[p.PresetScenario]; count == int(t.NumberOfPresets) {
			return spec.Errorf(contract.StatusResourceExhausted, "%d presets of scenario %s, its limit is %d", count+1, scenario, t.NumberOfPresets)
		}
		counts[p.PresetScenario]++
		// Null takes part as a name: a scenario holds one unnamed preset
		// (ThermostatServer.ts:1918-1927 at 2fc8945be).
		if slices.ContainsFunc(names[p.PresetScenario], func(n *string) bool { return equalName(n, name) }) {
			return spec.Errorf(contract.StatusConstraintError, "Duplicate preset name %s for scenario %s", nameJSON(name), scenario)
		}
		names[p.PresetScenario] = append(names[p.PresetScenario], name)

		if r.cool {
			if p.CoolingSetpoint == nil {
				return spec.Errorf(contract.StatusConstraintError, "a preset of scenario %s without CoolingSetpoint", scenario)
			}
			if c := int(*p.CoolingSetpoint); c < r.coolMin || c > r.coolMax {
				return spec.Errorf(contract.StatusConstraintError, "CoolingSetpoint %d of a preset of scenario %s outside [%d, %d]", c, scenario, r.coolMin, r.coolMax)
			}
		}
		if r.heat {
			if p.HeatingSetpoint == nil {
				return spec.Errorf(contract.StatusConstraintError, "a preset of scenario %s without HeatingSetpoint", scenario)
			}
			if h := int(*p.HeatingSetpoint); h < r.heatMin || h > r.heatMax {
				return spec.Errorf(contract.StatusConstraintError, "HeatingSetpoint %d of a preset of scenario %s outside [%d, %d]", h, scenario, r.heatMin, r.heatMax)
			}
		}
	}
	return nil
}

func equalName(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// nameJSON is a name as matter.js's JSON.stringify prints it.
func nameJSON(n *string) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprintf("%q", *n)
}

// normalizePresetCommit is matter.js #normalizePresets and
// #validatePresetCommit (ThermostatServer.ts:1985-2009, :2016-2064 at
// 2fc8945be), which the stored write runs one after the other (:1774-1775):
// it issues a handle to every preset lacking one, resolves a null BuiltIn —
// false for a seed or a new preset, the stored preset's value otherwise — and
// refuses the removal of a built-in preset and of the active preset. presets is
// normalised in place.
func normalizePresetCommit(presets, old []tdef.PresetStruct, seeding bool, active []byte) error {
	handles := map[string]bool{}
	for i := range presets {
		p := &presets[i]
		if p.PresetHandle.Null {
			h := make([]byte, presetHandleLength)
			if _, err := rand.Read(h); err != nil {
				return fmt.Errorf("thermo: issue a preset handle: %w", err)
			}
			p.PresetHandle = spec.ValueOf(h)
		}
		handles[handleKey(p.PresetHandle.Value)] = true
		if !p.BuiltIn.Null {
			continue
		}
		p.BuiltIn = spec.ValueOf(false)
		if seeding {
			continue
		}
		for _, o := range old {
			if !o.PresetHandle.Null && bytes.Equal(o.PresetHandle.Value, p.PresetHandle.Value) {
				p.BuiltIn = o.BuiltIn
				break
			}
		}
	}
	newBuiltIn := map[string]bool{}
	for _, p := range presets {
		if !p.BuiltIn.Null && p.BuiltIn.Value {
			newBuiltIn[handleKey(p.PresetHandle.Value)] = true
		}
	}
	for _, o := range old {
		if !o.BuiltIn.Null && o.BuiltIn.Value && !o.PresetHandle.Null && !newBuiltIn[handleKey(o.PresetHandle.Value)] {
			return spec.Errorf(contract.StatusConstraintError, "the built-in preset %s is missing from the write", handleKey(o.PresetHandle.Value))
		}
	}
	// active counts only when old has it (ThermostatServer.ts:2051-2063).
	if active != nil && !handles[handleKey(active)] && slices.ContainsFunc(old, func(o tdef.PresetStruct) bool {
		return !o.PresetHandle.Null && bytes.Equal(o.PresetHandle.Value, active)
	}) {
		return spec.Errorf(contract.StatusInvalidInState, "the active preset %s is missing from the write", handleKey(active))
	}
	return nil
}

// lockPersist takes [ThermostatServer.persist]; unlockPersist releases it.
func (s *ThermostatServer) lockPersist()   { s.persist <- struct{}{} }
func (s *ThermostatServer) unlockPersist() { <-s.persist }

// savePresets hands presets and the active handle to the PresetStore; a
// server without one keeps them in memory only. After construction the
// caller holds persist, read the pair under it and stores what it saved
// before it releases it (R2-P6-store-1501); see [tdef.PresetStore] for what
// that asks of the store.
func (s *ThermostatServer) savePresets(ctx context.Context, presets []tdef.PresetStruct, active []byte) error {
	if s.presetStore == nil {
		return nil
	}
	saved := false
	defer func() { s.presetsBehind = !saved }() // a store that failed or panicked may have taken the pair
	if err := s.inCall(ctx, func(ctx context.Context) error {
		return s.presetStore.SavePresets(ctx, EncodePresets(presets), bytes.Clone(active))
	}); err != nil {
		return fmt.Errorf("thermo: save presets: %w", err)
	}
	// Every caller stores the pair it saved before it releases persist:
	// the store is at memory again.
	saved = true
	return nil
}

// applyPresets validates, normalises, persists and stores presets — the
// stored write of matter.js (persistedPresets$Changing,
// #handlePersistedPresetsChanging, ThermostatServer.ts:1758-1787 at 2fc8945be, then the
// commit). The caller holds s.op; presets are the caller's and are
// normalised in place. local is a local write: with MSCH, a preset a
// stored schedule names cannot be removed (#validatePresetCommit,
// ThermostatServer.ts:2016-2064; its schedules half :2032-2049 at 2fc8945be); an atomic commit checked
// that against its own unit's schedules before ([atomicPresets].changed).
func (s *ThermostatServer) applyPresets(ctx context.Context, tx *changetx.Tx, presets []tdef.PresetStruct, local bool) error {
	s.lockPersist()
	defer s.unlockPersist()
	s.mu.RLock()
	old := s.presets
	active := bytes.Clone(s.activePresetHandle)
	rules := s.presetRules()
	var inUse error
	if local {
		inUse = s.presetsInUseBySchedules(old, presets, s.schedules)
	}
	s.mu.RUnlock()
	if err := rules.validatePresetWrite(presets, old, false); err != nil {
		return err
	}
	if err := normalizePresetCommit(presets, old, false, active); err != nil {
		return err
	}
	if inUse != nil {
		return inUse
	}
	if err := s.savePresets(ctx, presets, active); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.storePresetsLocked(ctx, tx, presets)
	return nil
}

// storePresetsLocked stores presets and queues the change of Presets as a part
// of the host set tx collects, nil outside one; presets of the same encoding are
// none. Presets is computed from persistedPresets, whose change announces it
// (#handlePersistedPresetsChanged, ThermostatServer.ts:1975-1977 at
// 2fc8945be). The caller holds persist and s.mu.
func (s *ThermostatServer) storePresetsLocked(ctx context.Context, tx *changetx.Tx, presets []tdef.PresetStruct) {
	if presetsTLVEqual(s.presets, presets) {
		return
	}
	s.noteStore(ctx, changetx.Or(tx, &s.changes).Locked(&s.mu), contract.OriginFrom(ctx), []datatype.AttributeID{tdef.AttrPresets}, func() { s.presets = presets })
}

// commitPresets applies the presets an atomic write staged, as matter.js's
// commit does: its checks before the transaction commits ($AtomicChanging,
// ThermostatServer.ts:1744-1746, $AtomicChanged, :1967-1969) are
// [atomicPresets].staged's; the stored write then validates, normalises and
// checks them (:1758-1787) — the commit assigns the staged value, which
// the Presets setter stores for a command (:3197-3200,
// AtomicWriteHandler.ts:307), all at 2fc8945be. The caller holds s.op.
func (s *ThermostatServer) commitPresets(ctx context.Context, staged []tdef.PresetStruct) error {
	return s.applyPresets(ctx, nil, deepcopy.Each(staged), false)
}

// SetPresets is a local write of the Presets attribute — matter.js
// `state.presets = …` with a local actor, which stores at once
// (ThermostatServer.ts:3197-3200, hasLocalActor): the presets are
// validated as a controller's would be against the stored ones (a handle
// the device has not issued is NOT_FOUND, counts per type, names only with
// SupportsNames, the setpoints within the limits), new presets get a
// handle, a built-in preset and the active preset cannot be removed, and
// the result is saved to the [tdef.PresetStore] and announced. The error is the
// refusal, with its IM status. presets is not modified. It waits for a
// running write or command; from inside the host's call of one it is
// refused ([ErrInCommand]).
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetPresets(ctx context.Context, presets []tdef.PresetStruct) error {
	if hostcall.InCommand(ctx, s) {
		return ErrInCommand
	}
	return s.setPresets(hostcall.Enter(ctx), nil, presets)
}

// setPresets is [ThermostatServer.SetPresets] as a part of the host set tx collects
// (internal/changetx); nil outside one.
func (s *ThermostatServer) setPresets(ctx context.Context, tx *changetx.Tx, presets []tdef.PresetStruct) error {
	if s.features&tdef.FeaturePresets == 0 {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "thermo: Presets needs the Presets feature")
	}
	defer s.command()()
	if err := s.applyPresets(ctx, tx, deepcopy.Each(presets), true); err != nil {
		return err
	}
	s.reevaluateOnPresetsChange(ctx, tx)
	return nil
}

// Presets returns a copy of the stored presets (matter.js
// persistedPresets).
func (s *ThermostatServer) Presets() []tdef.PresetStruct {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return deepcopy.Each(s.presets)
}

// ActivePresetHandle returns the ActivePresetHandle, nil for null.
func (s *ThermostatServer) ActivePresetHandle() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return bytes.Clone(s.activePresetHandle)
}

// SetActivePresetHandle sets ActivePresetHandle locally (nil for null) — a
// local state change in matter.js, held to the attribute's "max 16" and
// nothing else; it is saved and announced. It waits for a running write or
// command; from inside the host's call of one it is refused
// ([ErrInCommand]).
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetActivePresetHandle(ctx context.Context, handle []byte) error {
	if hostcall.InCommand(ctx, s) {
		return ErrInCommand
	}
	return s.setActivePresetHandle(hostcall.Enter(ctx), nil, handle)
}

// setActivePresetHandle is [ThermostatServer.SetActivePresetHandle] as a part of the host set tx collects
// (internal/changetx); nil outside one.
func (s *ThermostatServer) setActivePresetHandle(ctx context.Context, tx *changetx.Tx, handle []byte) error {
	if s.features&tdef.FeaturePresets == 0 {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "thermo: ActivePresetHandle needs the Presets feature")
	}
	if handle != nil {
		if _, err := s.inst.CheckValue(tdef.AttrActivePresetHandle, handle, nil); err != nil {
			return err
		}
	}
	defer s.command()()
	reevaluate, err := s.storeActiveHandle(ctx, tx, bytes.Clone(handle))
	if reevaluate {
		s.reevaluateSuggestions(ctx, tx)
	}
	return err
}

// ActivatePreset activates the preset handle names (nil: none) with its
// setpoints, as the application's setActivePresetRequest does in
// matter.js: the SetActivePresetRequest command's path, run as the host —
// a handle that names no stored preset is INVALID_COMMAND; otherwise it
// becomes ActivePresetHandle (saved, announced, ActivePresetChange
// emitted when the handle changed) and the setpoints of the occupancy in effect take the preset's,
// each clamped to its limits, and the preset stays active (the moved
// setpoints are the activation's, not a direct write). It is the path a
// followed thermostat suggestion takes too: the moved setpoints reach the
// [Sink] before they are stored. It waits for a running write or command;
// from inside the host's call of one it is refused ([ErrInCommand]). A handle that leaves the current thermostat suggestion's preset
// overrides it. [ThermostatServer.SetActivePresetHandle] sets the handle
// alone. Mirrors matter.js ThermostatServer.ts:540-542 at 2fc8945be
// (setActivePresetRequest: handleSetActivePresetRequest, :512-527, then
// #applyPresetSetpoints, :545-556); the preset staying active is the
// method's documented contract (:494-510).
//
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it; the [Sink] and the [tdef.PresetStore] get the entered context.
func (s *ThermostatServer) ActivatePreset(ctx context.Context, handle []byte) error {
	if hostcall.InCommand(ctx, s) {
		return ErrInCommand
	}
	ctx = hostcall.Enter(ctx)
	if s.features&tdef.FeaturePresets == 0 {
		return spec.Errorf(contract.StatusUnsupportedCommand, "thermo: SetActivePresetRequest needs the Presets feature")
	}
	handle = bytes.Clone(handle) // nil stays null, an empty handle empty
	defer s.command()()
	return s.activatePreset(contract.WithOrigin(ctx, contract.OriginHostSet), nil, handle)
}

// storeActiveHandle saves and stores the active handle under persist, and
// queues the change and, behind it, ActivePresetChange as a part of the host set
// tx collects, nil outside one; it reports whether the change started or ended a
// thermostat suggestion's
// override (trackOverrideLocked): the caller then re-evaluates the
// suggestions, once it holds no persist. The caller holds s.op.
func (s *ThermostatServer) storeActiveHandle(ctx context.Context, tx *changetx.Tx, handle []byte) (reevaluate bool, err error) {
	s.lockPersist()
	defer s.unlockPersist()
	s.mu.RLock()
	presets, stays := s.presets, sameHandle(s.activePresetHandle, handle)
	s.mu.RUnlock()
	if stays {
		return false, nil
	}
	if err := s.savePresets(ctx, presets, handle); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.storeActiveHandleLocked(ctx, tx, handle, false), nil
}

// storeActiveHandleLocked is the store of
// [ThermostatServer.storeActiveHandle] and of
// [ThermostatServer.clearActivePresetOnDirectWrite], whose write of a setpoint
// setpointWrite names. The caller holds persist and s.mu.
func (s *ThermostatServer) storeActiveHandleLocked(ctx context.Context, tx *changetx.Tx, handle []byte, setpointWrite bool) (reevaluate bool) {
	hold, previous := changetx.Or(tx, &s.changes).Locked(&s.mu), s.activePresetHandle
	s.noteStore(ctx, hold, contract.OriginFrom(ctx), []datatype.AttributeID{tdef.AttrActivePresetHandle}, func() {
		s.activePresetHandle = handle
		reevaluate = s.trackOverrideLocked(handle, setpointWrite)
	})
	s.thenEmit(ctx, hold, s.activePresetEvents(previous, handle))
	return reevaluate
}

// clearActivePresetOnDirectWrite clears the active preset after a direct
// (not a command's) setpoint change of the setpoints in effect — matter.js
// #assert(Un)occupied*SetpointChanging (ThermostatServer.ts:1134-1150,
// :1188-1204 at 2fc8945be) through #leavePresetOnSetpointWrite (:748-773):
// a setpoint someone set by hand is no longer the preset's. It takes persist and s.mu, never s.op, so the inbound setters
// may call it while a write waits on the Sink (issue #63); persist keeps
// its save from overtaking a preset write's (R2-P6-store-1501). It
// reports whether the cleared handle started a thermostat suggestion's
// override (trackOverrideLocked): the caller re-evaluates the suggestions
// then — at once when it holds s.op, else scheduled.
func (s *ThermostatServer) clearActivePresetOnDirectWrite(ctx context.Context, tx *changetx.Tx, unoccupied bool) (reevaluate bool) {
	if s.features&tdef.FeaturePresets == 0 {
		return false
	}
	s.lockPersist()
	defer s.unlockPersist()
	s.mu.Lock()
	if s.activePresetHandle == nil || s.occupiedLocked() == unoccupied {
		// Nothing ends; a pair an earlier save left behind is saved now.
		presets, active := s.presets, s.activePresetHandle
		s.mu.Unlock()
		if s.presetsBehind {
			s.catchUpPresets(ctx, presets, active)
		}
		return false
	}
	// The cleared handle is a change of ActivePresetHandle, with its event; the
	// caller tells it once it holds no queue.
	reevaluate = s.storeActiveHandleLocked(ctx, tx, nil, true)
	presets := s.presets
	s.mu.Unlock()
	// The setpoint is already changed, so the preset ends in memory
	// whatever the store answers; a failed save marks the pair behind
	// and the next save of it retries.
	s.catchUpPresets(ctx, presets, nil)
	return reevaluate
}

// catchUpPresets saves the pair memory holds. The write it is saved after stands
// whatever the store does, so a failure and a panic are logged here and go no further.
// The caller holds persist.
func (s *ThermostatServer) catchUpPresets(ctx context.Context, presets []tdef.PresetStruct, active []byte) {
	err := observe.Caught(func() error { return s.savePresets(ctx, presets, active) })
	if err == nil {
		return
	}
	s.logger().WarnContext(ctx, "matter.thermostat.active_preset_not_saved", slog.String("reason", err.Error()))
	observe.LogPanic(s.logger(), "matter.thermostat.panic", "save_presets", err)
}

// presetRequest normalises the SetActivePresetRequest payload: the bridge
// decodes it through the generated definition.
func presetRequest(fields any) (tdef.SetActivePresetRequestRequest, error) {
	switch v := fields.(type) {
	case tdef.SetActivePresetRequestRequest:
		return v, nil
	case *tdef.SetActivePresetRequestRequest:
		if v != nil {
			return *v, nil
		}
	}
	return tdef.SetActivePresetRequestRequest{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: SetActivePresetRequest carried %T", fields)
}

// handleSetActivePresetRequest is matter.js setActivePresetRequest
// (ThermostatServer.ts:540-542 with :512-527 and :545-556 at 2fc8945be): a
// handle that names no stored preset is
// INVALID_COMMAND; otherwise the handle becomes the active one (null
// clears it) and — beyond the specification, as matter.js does — the
// setpoints in effect take the preset's, each clamped to its limits. The
// setpoints move in a command's context: no limit assert, the reconcile
// runs, the active handle stays. With a [Sink] the moved setpoints reach
// it before anything is stored, as SetpointRaiseLower's do.
func (s *ThermostatServer) handleSetActivePresetRequest(ctx context.Context, fields any) error {
	req, err := presetRequest(fields)
	if err != nil {
		return err
	}
	var handle []byte
	if !req.PresetHandle.Null {
		handle = bytes.Clone(req.PresetHandle.Value)
		if handle == nil {
			handle = []byte{}
		}
	}
	defer s.command()()
	return s.activatePreset(ctx, nil, handle)
}

// activatePreset makes handle the active preset (nil: none) as
// SetActivePresetRequest does — the body of
// [ThermostatServer.handleSetActivePresetRequest], which a followed
// thermostat suggestion runs too (suggestions.go), then as a part of the host
// set tx collects; nil outside one. The caller holds s.op.
func (s *ThermostatServer) activatePreset(ctx context.Context, tx *changetx.Tx, handle []byte) error {
	s.mu.RLock()
	var preset *tdef.PresetStruct
	if handle != nil {
		for i := range s.presets {
			p := s.presets[i]
			if !p.PresetHandle.Null && bytes.Equal(p.PresetHandle.Value, handle) {
				preset = &p
				break
			}
		}
	}
	st := s.setpoints
	unoccupied := !s.occupiedLocked()
	s.mu.RUnlock()
	if handle != nil && preset == nil {
		return spec.Errorf(contract.StatusInvalidCommand, "Requested PresetHandle not found")
	}
	s.logger().InfoContext(ctx, "matter.thermostat.active_preset", slog.String("preset_handle", handleKey(handle)))

	if preset != nil {
		next := st
		var set []datatype.AttributeID
		assign := func(heat bool, v *int16) {
			if m := next.mode(heat); m.served && v != nil {
				lo, hi := m.effectiveLimits()
				id := setpointAttr(heat, unoccupied)
				*next.at(id) = min(max(int(*v), lo), hi)
				set = append(set, id)
			}
		}
		assign(true, preset.HeatingSetpoint)
		assign(false, preset.CoolingSetpoint)
		for _, id := range set {
			if err := next.reconcile(id); err != nil {
				return err
			}
		}
		if err := s.applyCommandSetpoints(ctx, tx, st, next, set, "SetActivePresetRequest"); err != nil {
			return err
		}
	}
	// storeActiveHandle queues ActivePresetChange when the handle changed,
	// none for the handle that stays (ThermostatEventsTest.ts:474-483 at
	// 2fc8945be, "generates no event when the handle stays").
	reevaluate, err := s.storeActiveHandle(ctx, tx, handle)
	if err != nil {
		return err
	}
	if reevaluate {
		s.reevaluateSuggestions(ctx, tx)
	}
	return nil
}

// limitCoveringStored returns limit, or required when that is more, and logs
// the change; NumberOfPresets and MaxThermostatSuggestions are read through
// it. Mirrors matter.js ThermostatServer.ts:383-389 at 2fc8945be
// (#limitCoveringStored), applied to NumberOfPresets at :289-294.
func (s *ThermostatServer) limitCoveringStored(name string, limit uint8, required int, found string) uint8 {
	if required <= int(limit) {
		return limit
	}
	raised := uint8(min(required, math.MaxUint8)) //nolint:gosec // clamped to a uint8
	s.logger().Info("matter.thermostat.limit_raised",
		slog.String("attribute", name), slog.Int("value", int(raised)),
		slog.String("reason", fmt.Sprintf("%s is %d but %s", name, limit, found)))
	return raised
}

// seedPresets is matter.js initialize's preset part
// (ThermostatServer.ts:284-309 at 2fc8945be) with the validation its commit
// runs (persistedPresets$Changing with no old value, :1758-1775): the
// stored presets when the PresetStore has them — NumberOfPresets raised to
// cover them — else the configured ones — validated as a seed and
// normalised — saved; then an ActivePresetHandle that matches no preset is
// cleared with a warning.
func (s *ThermostatServer) seedPresets(cfg ThermostatConfig) error {
	ctx := context.Background() // no request: construction
	if v, err := s.inst.CheckValue(tdef.AttrNumberOfPresets, cfg.NumberOfPresets, nil); err != nil {
		return fmt.Errorf("%w: NumberOfPresets: %w", ErrPresets, err)
	} else if n, ok := v.(uint64); ok {
		s.numberOfPresets = uint8(n) //nolint:gosec // a uint8 per CheckValue
	}
	if _, err := s.inst.CheckValue(tdef.AttrPresetTypes, spec.List[tdef.PresetTypeStruct](cfg.PresetTypes), nil); err != nil {
		return fmt.Errorf("%w: PresetTypes: %w", ErrPresets, err)
	}
	s.presetTypes = slices.Clone(cfg.PresetTypes)
	s.presetStore = cfg.PresetStore

	active := bytes.Clone(cfg.ActivePresetHandle)
	var presets []tdef.PresetStruct
	loaded := false
	if s.presetStore != nil {
		b, h, ok, err := s.presetStore.LoadPresets(ctx)
		if err != nil {
			return fmt.Errorf("%w: load: %w", ErrPresets, err)
		}
		if ok {
			if presets, err = DecodePresets(s.profile, b); err != nil {
				return fmt.Errorf("%w: %w", ErrPresets, err)
			}
			active, loaded = bytes.Clone(h), true
			s.numberOfPresets = s.limitCoveringStored("NumberOfPresets", s.numberOfPresets, len(presets), fmt.Sprintf("%d presets are stored", len(presets)))
		}
	}
	if !loaded {
		presets = deepcopy.Each(cfg.Presets)
		if presets == nil {
			presets = []tdef.PresetStruct{}
		}
		if err := s.presetRules().validatePresetWrite(presets, nil, true); err != nil {
			return fmt.Errorf("%w: %w", ErrPresets, err)
		}
		if err := normalizePresetCommit(presets, nil, true, active); err != nil {
			return fmt.Errorf("%w: %w", ErrPresets, err)
		}
	}
	s.presets = presets
	cleared := false
	if active != nil && !slices.ContainsFunc(presets, func(p tdef.PresetStruct) bool {
		return !p.PresetHandle.Null && bytes.Equal(p.PresetHandle.Value, active)
	}) {
		s.logger().WarnContext(ctx, "matter.thermostat.active_preset_cleared",
			slog.String("active_preset_handle", handleKey(active)), slog.String("reason", "no preset has this handle"))
		// The clear is a change of the handle at the start: its event goes
		// out with the start's (ThermostatEventsTest.ts:485-505 at 2fc8945be).
		s.queueStartupEventLocked(tdef.EventActivePresetChange, activePresetChange(active, nil))
		active, cleared = nil, true
	}
	s.activePresetHandle = active
	if !loaded || cleared {
		if err := s.savePresets(ctx, presets, active); err != nil {
			return fmt.Errorf("%w: %w", ErrPresets, err)
		}
	}
	return nil
}
