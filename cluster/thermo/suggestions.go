// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/thermostat/ThermostatServer.ts (matter.js) — pin lifts are followed function by function.

package thermo

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// ThermostatSuggestions (TSUGGEST, "[PRES]"): a controller suggests one of
// the thermostat's presets for a span of time — AddThermostatSuggestion
// with the preset's handle, the Matter epoch second the suggestion takes
// effect (null: now) and its lifetime in minutes —, the thermostat lists
// the suggestions it holds (ThermostatSuggestions, at most
// MaxThermostatSuggestions), picks the one it follows
// (CurrentThermostatSuggestion), switches to its preset and says why when
// it does not (ThermostatSuggestionNotFollowingReason).
//
// This file ports parts of matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts at 2fc8945be
// (#4993; class doc :192-208): the commands (:602-649), the re-evaluation
// (#reevaluateSuggestions and #determineCurrentSuggestion, :2341-2450), the
// timer (#restartSuggestionTimer, :2470-2502), the unique ids
// (#nextSuggestionUniqueId, :2505-2513), the manual override
// (#trackOverrideOnPresetChange, :2308-2332) and the suggestions of a removed
// preset (#reevaluateOnPresetsChange, :2529-2538). Ours, with matter.js's
// protected defaults as the model: the host's own not-following reasons
// arrive through SetAttributes (matter.js's overridable
// suggestionNotFollowingReason, :734-741), the time from the host clock,
// synchronised from 2025 on, or from [ThermostatConfig.SuggestionTime] with
// [ThermostatServer.ReevaluateSuggestions] (matter.js's overridable
// hasSynchronizedTime and public reevaluateThermostatSuggestions, :666-691 at
// 2fc8945be — BD-Matter-Thermostat-Suggestions-Seams (1)). Not ported:
// matter.js's selectThermostatSuggestion seam (:711-717; the earliest
// EffectiveTime, which this server applies), and the back-off of a
// re-evaluation that failed (:69-77, :2485-2493), which is transaction
// machinery with no counterpart here.

// SuggestionStore persists one thermostat endpoint's suggestions —
// matter.js's ThermostatSuggestions, quality N
// (thermostat-cluster.element.ts:271-272 at 2fc8945be), as the TLV
// encoding of the list — and the entry a manual override holds
// (overridden, nil for none): matter.js's OverriddenSuggestionId, a
// stored field of the server's own state, so an override outlasts a
// restart (ThermostatServer.ts:162, :3151-3156 at 2fc8945be). LoadSuggestions
// reports ok=false when nothing was saved; the server then starts with no
// suggestions. store.ThermostatSuggestionStore implements it on the
// module's store.
//
// SaveSuggestions runs on the server's command queue after every change
// of the list or the override — a command, the application's
// SetAttributes, a re-evaluation that prunes or follows — and only when
// one of the two changed; it must not call back into the server, and
// should return in bounded time. A failed save is logged
// (matter.thermostat.suggestions_not_saved) and retried with the next
// change; the state in memory stays.
type SuggestionStore interface {
	LoadSuggestions(ctx context.Context) (suggestions []byte, overridden *uint8, ok bool, err error)
	SaveSuggestions(ctx context.Context, suggestions []byte, overridden *uint8) error
}

const (
	// defaultMaxSuggestions is MaxThermostatSuggestions when the
	// configuration names none: the constraint's minimum, and the
	// reference delegate's kMaxNumberOfThermostatSuggestions
	// (thermostat-suggestions-delegate-impl.h:36 at 043d5633).
	defaultMaxSuggestions = 5
	// minSuggestionMinutes and maxSuggestionMinutes bound
	// ExpirationInMinutes (ThermostatClusterSuggestions.cpp:38-39).
	minSuggestionMinutes = 30
	maxSuggestionMinutes = 1440
	// suggestionHorizon is how far ahead an EffectiveTime may lie: 24 h
	// (ThermostatClusterSuggestions.cpp:194-200).
	suggestionHorizon = 24 * 60 * 60
)

// suggestions is the TSUGGEST state; the server's mu guards it.
type suggestions struct {
	// max is MaxThermostatSuggestions.
	max uint8
	// list is ThermostatSuggestions in the order they were added.
	list []tdef.ThermostatSuggestionStruct
	// current is the unique id of CurrentThermostatSuggestion; has is false
	// for null.
	current uint8
	has     bool
	// hostReason is the device's own reasons for not following the current
	// suggestion (ThermostatSuggestionNotFollowingReasonBitmap), 0 for
	// none; reason the attribute as served, nil for null.
	hostReason uint16
	reason     *uint16
	// timer re-evaluates the suggestions when the current one expires or
	// a later one takes effect; nil when nothing is due.
	timer clock.Timer
	// timerCtx is the context the timer re-evaluates under: the values of
	// the re-evaluation that armed it, entered with its origin kept
	// (hostcall.Enter) — a controller's suggestion command's, the host's
	// handler context among them (node.Config.HandlerContext, issue 810),
	// so a suggestion that takes effect later does not reach the Sink
	// context-less; a host setter's entered context for one it scheduled,
	// ReevaluateSuggestions' included; the no-request context for the one
	// the first or a reassembling SetEndpoint scheduled.
	timerCtx context.Context
	// pending marks a re-evaluation scheduled (scheduleSuggestionReevaluation)
	// that has not started: a re-evaluation already running read the Matter
	// time before it was scheduled, so it leaves the scheduled timer armed
	// instead of replacing it (armSuggestionTimerLocked).
	pending bool
	// quiesced marks the timer MatterClose stopped: the SetEndpoint of
	// a reassembly that puts the server back re-evaluates and arms it.
	quiesced bool
	// lastID is the UniqueID issued last (matter.js
	// internal.lastSuggestionUniqueId, ThermostatServer.ts:2271 at
	// 2fc8945be, seeded with the largest stored id; 0 for none).
	lastID uint8
	// overridden is matter.js's overriddenSuggestionId
	// (ThermostatServer.ts:3156 at 2fc8945be): the entry
	// [ThermostatServer.trackOverrideLocked] marked, which is not followed;
	// overriddenSet is false for none.
	overridden    uint8
	overriddenSet bool
	// setpointWritten marks a SetAttributes with a setpoint for the current
	// occupancy, which scheduled the re-evaluation: matter.js's
	// #setpointChangedInTransaction (ThermostatServer.ts:780-793 at
	// 2fc8945be, the current occupancy's pair :785-792) for the one local
	// change that, in Go, is a transaction. The next re-evaluation reads and
	// clears it.
	setpointWritten bool
	// store persists the list and the override; nil keeps them in memory.
	// saved and savedOverride are what it holds — the last save, or the
	// load —, so a re-evaluation that changed neither saves nothing.
	store         SuggestionStore
	saved         []byte
	savedOverride *uint8
	// restored marks stored entries or an override the start loaded: the
	// first SetEndpoint — the server's assembly into a topology —
	// re-evaluates them, matter.js's re-evaluation as the node comes
	// online (#nodeOnline, ThermostatServer.ts:391-400 at 2fc8945be):
	// expired entries leave, the current one is followed or stays
	// overridden. matter.js re-evaluates there whenever the feature is on,
	// without looking at the list (:397-399);
	// Go skips the evaluation of an empty list without an override, which
	// changes nothing.
	restored bool
}

// seedSuggestions takes the TSUGGEST configuration and the stored
// suggestions. Mirrors matter.js ThermostatServer.ts:2245-2277 at
// 2fc8945be (#setupSuggestions): MaxThermostatSuggestions (0 is 5) below
// its constraint ("min 5") refuses the start with [ErrFeatures]
// (:2250-2255); the stored entries that name no preset are dropped with a
// notice (:2257-2264) and the rest saved; MaxThermostatSuggestions is
// raised to cover the stored entries (:2265-2270, #limitCoveringStored);
// the unique ids continue after the largest stored one (:2271). The
// stored override (OverriddenSuggestionId, :3156) is taken as stored: the
// first re-evaluation ends it unless its entry is current (:2447-2449). A
// store that fails to load or to save the pruned list refuses the start
// with [ErrPresets], as the presets' does. The caller ran seedPresets.
func (s *ThermostatServer) seedSuggestions(cfg ThermostatConfig) error {
	limit := cfg.MaxThermostatSuggestions
	if limit == 0 {
		limit = defaultMaxSuggestions
	}
	if _, err := s.inst.CheckValue(tdef.AttrMaxThermostatSuggestions, limit, nil); err != nil {
		return fmt.Errorf("%w: %w", ErrFeatures, spec.Errorf(contract.StatusConstraintError, "thermo: MaxThermostatSuggestions %d: %w", limit, err))
	}
	s.suggest = suggestions{max: limit, store: cfg.SuggestionStore}
	if s.suggest.store == nil {
		return nil
	}
	ctx := context.Background() // no request: construction
	b, overridden, ok, err := s.suggest.store.LoadSuggestions(ctx)
	if err != nil {
		return fmt.Errorf("%w: load thermostat suggestions: %w", ErrPresets, err)
	}
	if !ok {
		return nil
	}
	stored, err := decodeSuggestions(s.profile, b)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPresets, err)
	}
	kept := slices.DeleteFunc(slices.Clone(stored), func(sg tdef.ThermostatSuggestionStruct) bool { return !s.presetFor(sg.PresetHandle) })
	if dropped := len(stored) - len(kept); dropped > 0 {
		s.logger().InfoContext(ctx, "matter.thermostat.suggestions_dropped",
			slog.Int("count", dropped), slog.String("reason", "stored thermostat suggestions that name no preset"))
	}
	s.suggest.list = kept
	s.suggest.max = s.limitCoveringStored("MaxThermostatSuggestions", limit, len(kept),
		fmt.Sprintf("%d thermostat suggestions are stored", len(kept)))
	for _, sg := range kept {
		s.suggest.lastID = max(s.suggest.lastID, sg.UniqueId)
	}
	if overridden != nil {
		s.suggest.overridden, s.suggest.overriddenSet = *overridden, true
	}
	s.suggest.saved, s.suggest.savedOverride = bytes.Clone(b), cloneOverride(overridden)
	s.suggest.restored = len(kept) > 0 || overridden != nil
	if len(kept) != len(stored) {
		enc := encodeSuggestions(kept)
		if err := s.suggest.store.SaveSuggestions(ctx, enc, cloneOverride(overridden)); err != nil {
			return fmt.Errorf("%w: save thermostat suggestions: %w", ErrPresets, err)
		}
		s.suggest.saved = enc
	}
	return nil
}

// encodeSuggestions is the TLV encoding of a ThermostatSuggestions list a
// [SuggestionStore] keeps.
func encodeSuggestions(list []tdef.ThermostatSuggestionStruct) []byte {
	enc := tlv.NewEncoder()
	spec.List[tdef.ThermostatSuggestionStruct](list).EncodeTLV(enc, tlv.AnonymousTag())
	b, _ := enc.Bytes() // an encoder of a well-formed list does not fail
	return b
}

// decodeSuggestions decodes what encodeSuggestions encoded.
func decodeSuggestions(p *schema.VersionProfile, b []byte) ([]tdef.ThermostatSuggestionStruct, error) {
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		return nil, fmt.Errorf("thermo: decode thermostat suggestions: %w", err)
	}
	v, err := tdef.Definition(p).Attribute(tdef.AttrThermostatSuggestions).Decode(n)
	if err != nil {
		return nil, fmt.Errorf("thermo: decode thermostat suggestions: %w", err)
	}
	list, _ := v.(spec.List[tdef.ThermostatSuggestionStruct])
	return []tdef.ThermostatSuggestionStruct(list), nil
}

// cloneOverride copies a nullable override id.
func cloneOverride(id *uint8) *uint8 {
	if id == nil {
		return nil
	}
	v := *id
	return &v
}

// saveSuggestions saves the list and the override when either differs from
// what the store holds; the log gets a failure, and the save is tried again
// with the next change. The caller holds s.op, which orders the saves.
func (s *ThermostatServer) saveSuggestions(ctx context.Context) {
	s.mu.RLock()
	st := s.suggest.store
	if st == nil {
		s.mu.RUnlock()
		return
	}
	enc := encodeSuggestions(s.suggest.list)
	var overridden *uint8
	if s.suggest.overriddenSet {
		overridden = cloneOverride(&s.suggest.overridden)
	}
	same := bytes.Equal(enc, s.suggest.saved) && equalOverride(overridden, s.suggest.savedOverride)
	s.mu.RUnlock()
	if same {
		return
	}
	if err := s.inCall(ctx, func(ctx context.Context) error { return st.SaveSuggestions(ctx, enc, cloneOverride(overridden)) }); err != nil {
		s.logger().WarnContext(ctx, "matter.thermostat.suggestions_not_saved", slog.String("reason", err.Error()))
		return
	}
	s.mu.Lock()
	s.suggest.saved, s.suggest.savedOverride = enc, overridden
	s.mu.Unlock()
}

// equalOverride compares two nullable override ids.
func equalOverride(a, b *uint8) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// earliestSynchronizedTime is the host clock's first trusted instant: one
// before it is assumed unset. Mirrors matter.js ThermostatServer.ts:67 at
// 2fc8945be (EARLIEST_SYNCHRONIZED_TIME_MS = Date.UTC(2025, 0, 1)).
var earliestSynchronizedTime = time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)

// suggestionTimeOf is the suggestions' time source: configured, else the
// host clock c ([hostSuggestionTime]).
func suggestionTimeOf(configured clock.MatterTime, c clock.Clock) clock.MatterTime {
	if configured != nil {
		return configured
	}
	return hostSuggestionTime(c)
}

// hostSuggestionTime is the suggestions' default time source, the host
// clock c: synchronised once it reads 2025 or later, its value in Matter
// epoch seconds ([clock.MatterTimeOf]). Mirrors matter.js
// ThermostatServer.ts:689-691 at 2fc8945be (hasSynchronizedTime: "Time.nowMs
// >= EARLIEST_SYNCHRONIZED_TIME_MS"), which reads no TimeSynchronization
// cluster; the node's UTCTime has no part in it.
func hostSuggestionTime(c clock.Clock) clock.MatterTime {
	matter := clock.MatterTimeOf(c)
	return func() (uint32, bool) {
		if c.Now().Before(earliestSynchronizedTime) {
			return 0, false
		}
		return matter()
	}
}

// ReevaluateSuggestions re-evaluates the suggestions (TSUGGEST) on the
// command queue, off the caller's goroutine: a suggestion whose
// ExpirationTime the time has passed leaves the list, one whose
// EffectiveTime it reached becomes current, and the timer is armed anew.
// A host calls it when something the suggestions depend on changed that
// the server does not see: its [ThermostatConfig.SuggestionTime] became
// synchronised or moved, or the host clock stepped. Without the
// ThermostatSuggestions feature it changes nothing and is
// [specserver.ErrNotServed]. ctx is the host's, entered as
// [ThermostatServer.SetLocalTemperature] enters it; the re-evaluation runs
// under it.
//
// Mirrors matter.js ThermostatServer.ts:666-671 at 2fc8945be
// (reevaluateThermostatSuggestions, an ImplementationError without the
// feature); matter.js re-evaluates synchronously, Go on the queue, as
// every host-side trigger of a re-evaluation here does.
func (s *ThermostatServer) ReevaluateSuggestions(ctx context.Context) error {
	if s.features&tdef.FeatureThermostatSuggestions == 0 {
		return fmt.Errorf("%w: thermo: ReevaluateSuggestions without the ThermostatSuggestions feature", specserver.ErrNotServed)
	}
	s.scheduleSuggestionReevaluation(ctx) // enters ctx itself
	return nil
}

// matterNow is the suggestions' time in Matter epoch seconds; false while
// it is not synchronised ([ThermostatConfig.SuggestionTime]).
func (s *ThermostatServer) matterNow() (uint32, bool) {
	return s.suggestTime()
}

// readSuggestionLocked reads the four TSUGGEST attributes; false for any
// other. The caller holds s.mu.
func (s *ThermostatServer) readSuggestionLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case tdef.AttrMaxThermostatSuggestions:
		return s.suggest.max, true
	case tdef.AttrThermostatSuggestions:
		return spec.List[tdef.ThermostatSuggestionStruct](cloneSuggestions(s.suggest.list)), true
	case tdef.AttrCurrentThermostatSuggestion:
		if c, ok := s.currentSuggestionLocked(); ok {
			return c, true
		}
		return nil, true
	case tdef.AttrThermostatSuggestionNotFollowingReason:
		if s.suggest.reason == nil {
			return nil, true
		}
		return *s.suggest.reason, true
	}
	return nil, false
}

// cloneSuggestions deep-copies a suggestion list.
func cloneSuggestions(in []tdef.ThermostatSuggestionStruct) []tdef.ThermostatSuggestionStruct {
	out := make([]tdef.ThermostatSuggestionStruct, len(in))
	for i := range in {
		out[i] = in[i].Clone() // the generated deep copy
	}
	return out
}

// currentSuggestionLocked is CurrentThermostatSuggestion; false for null.
// The caller holds s.mu.
func (s *ThermostatServer) currentSuggestionLocked() (tdef.ThermostatSuggestionStruct, bool) {
	if !s.suggest.has {
		return tdef.ThermostatSuggestionStruct{}, false
	}
	for _, sg := range s.suggest.list {
		if sg.UniqueId == s.suggest.current {
			return sg.Clone(), true
		}
	}
	return tdef.ThermostatSuggestionStruct{}, false
}

// Suggestions returns a copy of ThermostatSuggestions.
func (s *ThermostatServer) Suggestions() []tdef.ThermostatSuggestionStruct {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSuggestions(s.suggest.list)
}

// CurrentSuggestion returns CurrentThermostatSuggestion; false for null.
func (s *ThermostatServer) CurrentSuggestion() (tdef.ThermostatSuggestionStruct, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentSuggestionLocked()
}

// suggestionAddRequest normalises the AddThermostatSuggestion payload.
func suggestionAddRequest(fields any) (tdef.AddThermostatSuggestionRequest, error) {
	switch v := fields.(type) {
	case tdef.AddThermostatSuggestionRequest:
		return v, nil
	case *tdef.AddThermostatSuggestionRequest:
		if v != nil {
			return *v, nil
		}
	}
	return tdef.AddThermostatSuggestionRequest{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: AddThermostatSuggestion carried %T", fields)
}

// suggestionRemoveRequest normalises the RemoveThermostatSuggestion payload.
func suggestionRemoveRequest(fields any) (tdef.RemoveThermostatSuggestionRequest, error) {
	switch v := fields.(type) {
	case tdef.RemoveThermostatSuggestionRequest:
		return v, nil
	case *tdef.RemoveThermostatSuggestionRequest:
		if v != nil {
			return *v, nil
		}
	}
	return tdef.RemoveThermostatSuggestionRequest{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: RemoveThermostatSuggestion carried %T", fields)
}

// handleAddThermostatSuggestion is AddThermostatSuggestion. Mirrors
// matter.js ThermostatServer.ts:602-635 at 2fc8945be
// (addThermostatSuggestion): the field constraints first — a preset handle
// longer than 16 bytes or a lifetime outside 30 to 1440 minutes is
// CONSTRAINT_ERROR, matter.js's schema check (:598) —, then a Matter time
// that is not synchronised INVALID_IN_STATE, a handle that names no preset
// NOT_FOUND, a full list RESOURCE_EXHAUSTED (expired entries count) and
// an EffectiveTime more than 24 h ahead INVALID_COMMAND. The suggestion
// takes the next unique id, takes effect at EffectiveTime (null: now) and
// expires ExpirationInMinutes later; the current suggestion is
// re-evaluated and the response carries the id.
func (s *ThermostatServer) handleAddThermostatSuggestion(ctx context.Context, fields any) (any, error) {
	req, err := suggestionAddRequest(fields)
	if err != nil {
		return nil, err
	}
	if len(req.PresetHandle) > presetHandleLength {
		return nil, spec.Errorf(contract.StatusConstraintError, "thermo: PresetHandle of %d bytes, at most %d", len(req.PresetHandle), presetHandleLength)
	}
	if req.ExpirationInMinutes < minSuggestionMinutes || req.ExpirationInMinutes > maxSuggestionMinutes {
		return nil, spec.Errorf(contract.StatusConstraintError, "thermo: ExpirationInMinutes %d outside %d to %d",
			req.ExpirationInMinutes, minSuggestionMinutes, maxSuggestionMinutes)
	}
	now, synced := s.matterNow()
	if !synced {
		return nil, spec.Errorf(contract.StatusInvalidInState, "thermo: the time is not synchronised")
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	known := s.presetFor(req.PresetHandle)
	full := len(s.suggest.list) >= int(s.suggest.max)
	switch {
	case !known:
		s.mu.Unlock()
		return nil, spec.Errorf(contract.StatusNotFound, "thermo: PresetHandle %s names no preset", handleKey(req.PresetHandle))
	case full:
		s.mu.Unlock()
		return nil, spec.Errorf(contract.StatusResourceExhausted, "thermo: %d thermostat suggestions held, the most there may be", s.suggest.max)
	case !req.EffectiveTime.Null && uint64(req.EffectiveTime.Value) > uint64(now)+suggestionHorizon:
		s.mu.Unlock()
		return nil, spec.Errorf(contract.StatusInvalidCommand, "thermo: EffectiveTime %d is more than 24 h after %d", req.EffectiveTime.Value, now)
	}
	// The id is taken against the list as stored, expired entries
	// included; they go after (matter.js ThermostatServer.ts:613, :626 at
	// 2fc8945be, pruning only in the re-evaluation, :2402-2405).
	id := s.nextSuggestionIDLocked()
	_, currentGone := s.removeExpiredLocked(now)
	effective := now
	if !req.EffectiveTime.Null {
		effective = req.EffectiveTime.Value
	}
	s.suggest.list = append(s.suggest.list, tdef.ThermostatSuggestionStruct{
		UniqueId:       id,
		PresetHandle:   bytes.Clone(req.PresetHandle),
		EffectiveTime:  effective,
		ExpirationTime: effective + uint32(req.ExpirationInMinutes)*60,
	})
	s.mu.Unlock()
	ids := []datatype.AttributeID{tdef.AttrThermostatSuggestions}
	if currentGone {
		ids = append(ids, tdef.AttrCurrentThermostatSuggestion)
	}
	s.changes.NotifyFrom(ctx, contract.OriginFrom(ctx), ids...)
	s.reevaluateSuggestions(ctx, nil)
	return tdef.AddThermostatSuggestionResponse{UniqueId: id}, nil
}

// handleRemoveThermostatSuggestion is RemoveThermostatSuggestion. Mirrors
// matter.js ThermostatServer.ts:642-649 at 2fc8945be
// (removeThermostatSuggestion): an id no suggestion carries is NOT_FOUND;
// otherwise the suggestion goes and the current suggestion is
// re-evaluated, which also removes the expired entries. Removing the
// current suggestion nulls it until the re-evaluation chooses again.
func (s *ThermostatServer) handleRemoveThermostatSuggestion(ctx context.Context, fields any) error {
	req, err := suggestionRemoveRequest(fields)
	if err != nil {
		return err
	}
	// The Matter time is a host's callback chain: read before s.mu, as Add
	// and reevaluateSuggestions read it.
	now, synced := s.matterNow()
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	i := slices.IndexFunc(s.suggest.list, func(sg tdef.ThermostatSuggestionStruct) bool { return sg.UniqueId == req.UniqueId })
	if i < 0 {
		s.mu.Unlock()
		return spec.Errorf(contract.StatusNotFound, "thermo: no thermostat suggestion has UniqueID %d", req.UniqueId)
	}
	s.suggest.list = slices.Delete(s.suggest.list, i, i+1)
	currentGone := s.suggest.has && s.suggest.current == req.UniqueId
	if currentGone {
		s.suggest.has = false
	}
	if synced {
		if _, gone := s.removeExpiredLocked(now); gone {
			currentGone = true
		}
	}
	s.mu.Unlock()
	ids := []datatype.AttributeID{tdef.AttrThermostatSuggestions}
	if currentGone {
		ids = append(ids, tdef.AttrCurrentThermostatSuggestion)
	}
	s.changes.NotifyFrom(ctx, contract.OriginFrom(ctx), ids...)
	s.reevaluateSuggestions(ctx, nil)
	return nil
}

// removeExpiredLocked drops every suggestion whose ExpirationTime is at
// or before now (matter.js ThermostatServer.ts:2402 at 2fc8945be) and
// reports whether one went and whether the current one did — it is no
// longer current. The caller holds s.mu.
func (s *ThermostatServer) removeExpiredLocked(now uint32) (removed, currentGone bool) {
	n := len(s.suggest.list)
	s.suggest.list = slices.DeleteFunc(s.suggest.list, func(sg tdef.ThermostatSuggestionStruct) bool {
		if sg.ExpirationTime > now {
			return false
		}
		if s.suggest.has && sg.UniqueId == s.suggest.current {
			s.suggest.has, currentGone = false, true
		}
		return true
	})
	return len(s.suggest.list) != n, currentGone
}

// nextSuggestionIDLocked counts UniqueID up from the last one given out,
// modulo 256, past those in the list, so a just-removed id does not come back
// at once. The list has at most MaxThermostatSuggestions entries, a uint8, so
// the count ends. Mirrors matter.js ThermostatServer.ts:2505-2513 at
// 2fc8945be (#nextSuggestionUniqueId). The caller holds s.mu.
func (s *ThermostatServer) nextSuggestionIDLocked() uint8 {
	held := func(id uint8) bool {
		return slices.ContainsFunc(s.suggest.list, func(sg tdef.ThermostatSuggestionStruct) bool { return sg.UniqueId == id })
	}
	id := s.suggest.lastID + 1
	for held(id) {
		id++
	}
	s.suggest.lastID = id
	return id
}

// reevaluateSuggestions re-evaluates the current suggestion. Mirrors
// matter.js ThermostatServer.ts:2341-2450 at 2fc8945be
// (#reevaluateSuggestions, #determineCurrentSuggestion,
// #setCurrentSuggestion): without a synchronised Matter time
// CurrentThermostatSuggestion and the reason are null, the override stays and
// the timer stops (:2394-2399, :2472-2476); otherwise the expired entries go,
// the current suggestion is the one with the earliest EffectiveTime at or
// before now, the first in the list on a tie (:711-717), and the thermostat
// follows it — activates its preset as SetActivePresetRequest does and moves
// the setpoints (:2433) — unless a reason applies: the host's own reasons or
// OngoingHold while a hold is on (suggestionNotFollowingReason, :734-741),
// else the empty reason for an overridden entry (:2422-2423), which also
// starts with a setpoint the same SetAttributes wrote while the preset is not
// active (:2424-2427). A reason keeps the active preset. Another entry or
// none becoming current ends the override (:2440-2450). The timer runs to the
// next EffectiveTime or ExpirationTime any entry has ahead (:2479-2482). The
// caller holds s.op.
func (s *ThermostatServer) reevaluateSuggestions(ctx context.Context, tx *changetx.Tx) {
	if s.features&tdef.FeatureThermostatSuggestions == 0 {
		return
	}
	// Every change of the list or the override ends in a re-evaluation
	// (the commands, the application's write, an override, a removed
	// preset), which saves them once it is done (SuggestionStore).
	defer s.saveSuggestions(ctx)
	// A scheduled re-evaluation is this one from here on; one scheduled
	// after this point re-reads the time itself.
	s.mu.Lock()
	s.suggest.pending = false
	written := s.suggest.setpointWritten
	s.suggest.setpointWritten = false
	s.mu.Unlock()
	now, synced := s.matterNow()
	s.mu.Lock()
	before, hadBefore := s.suggest.current, s.suggest.has
	if !synced {
		// No current entry and no timer; overridden is kept.
		s.suggest.has = false
		reasonChanged := s.suggest.reason != nil
		s.suggest.reason = nil
		s.armSuggestionTimerLocked(ctx, 0, 0)
		s.mu.Unlock()
		s.notifySuggestionChanges(ctx, tx, false, hadBefore, reasonChanged)
		return
	}
	removed, _ := s.removeExpiredLocked(now)
	follow, reason, wake := s.determineCurrentLocked(now, written)
	currentChanged := hadBefore != s.suggest.has || (s.suggest.has && before != s.suggest.current)
	reasonChanged := !equalReason(s.suggest.reason, reason)
	s.suggest.reason = reason
	s.armSuggestionTimerLocked(ctx, now, wake)
	s.mu.Unlock()

	s.notifySuggestionChanges(ctx, tx, removed, currentChanged, reasonChanged)
	if follow != nil {
		if err := s.activatePreset(ctx, follow); err != nil {
			s.logger().WarnContext(ctx, "matter.thermostat.suggestion_not_followed",
				slog.String("preset_handle", handleKey(follow)), slog.String("reason", err.Error()))
		}
	}
}

// determineCurrentLocked chooses the current suggestion among the entries
// in effect at now, sets it and the override, and returns the preset to
// follow (nil: none), the reason not to follow (nil: null) and the
// earliest EffectiveTime or ExpirationTime still ahead (0: none). written
// is suggest.setpointWritten. Mirrors matter.js ThermostatServer.ts:2407-2450
// at 2fc8945be (#determineCurrentSuggestion, #setCurrentSuggestion), the
// timer's times :2478-2483 (#restartSuggestionTimer). The caller holds
// s.mu.
func (s *ThermostatServer) determineCurrentLocked(now uint32, written bool) (follow []byte, reason *uint16, wake uint32) {
	var current *tdef.ThermostatSuggestionStruct
	soonest := func(t uint32) {
		if t > now && (wake == 0 || t < wake) {
			wake = t
		}
	}
	for i := range s.suggest.list {
		sg := &s.suggest.list[i]
		if sg.EffectiveTime <= now && (current == nil || sg.EffectiveTime < current.EffectiveTime) {
			current = sg
		}
		soonest(sg.EffectiveTime)
		soonest(sg.ExpirationTime)
	}
	if current == nil {
		s.suggest.has = false
		s.suggest.overriddenSet = false
		return nil, nil, wake
	}
	id := current.UniqueId
	presetActive := s.activePresetHandle != nil && bytes.Equal(s.activePresetHandle, current.PresetHandle)
	bits := s.suggest.hostReason
	if s.hold == tdef.TemperatureSetpointHoldSetpointHoldOn {
		bits |= uint16(tdef.ThermostatSuggestionNotFollowingReasonOngoingHold)
	}
	var none uint16
	switch {
	case bits != 0:
		reason = &bits
	case s.suggest.overriddenSet && s.suggest.overridden == id:
		reason = &none
	case !presetActive && written:
		s.suggest.overridden, s.suggest.overriddenSet = id, true
		reason = &none
	}
	s.suggest.current, s.suggest.has = id, true
	if s.suggest.overriddenSet && s.suggest.overridden != id {
		s.suggest.overriddenSet = false
	}
	if reason == nil && !presetActive {
		follow = bytes.Clone(current.PresetHandle)
	}
	return follow, reason, wake
}

// notifySuggestionChanges reports the suggestion attributes a
// re-evaluation changed.
func (s *ThermostatServer) notifySuggestionChanges(ctx context.Context, tx *changetx.Tx, list, current, reason bool) {
	var ids []datatype.AttributeID
	if list {
		ids = append(ids, tdef.AttrThermostatSuggestions)
	}
	if current {
		ids = append(ids, tdef.AttrCurrentThermostatSuggestion)
	}
	if reason {
		ids = append(ids, tdef.AttrThermostatSuggestionNotFollowingReason)
	}
	if len(ids) > 0 {
		changetx.Or(tx, &s.changes).NotifyFrom(ctx, contract.OriginFrom(ctx), ids...)
	}
}

// trackOverrideLocked is matter.js's #trackOverrideOnPresetChange
// (ThermostatServer.ts:2294-2332 at 2fc8945be), run when ActivePresetHandle
// changed to handle: against the current suggestion — or, while none is
// current, the overridden entry — a change to its preset ends the override, a
// change to another value (null included) overrides it, except a setpoint
// write (setpointWrite) during a hold, which belongs to the hold: the last
// re-evaluation's reason carries OngoingHold. It reports whether the override
// changed; the caller then re-evaluates. The caller holds s.mu.
func (s *ThermostatServer) trackOverrideLocked(handle []byte, setpointWrite bool) bool {
	if s.features&tdef.FeatureThermostatSuggestions == 0 {
		return false
	}
	var current *tdef.ThermostatSuggestionStruct
	for i := range s.suggest.list {
		sg := &s.suggest.list[i]
		if (s.suggest.has && sg.UniqueId == s.suggest.current) ||
			(!s.suggest.has && s.suggest.overriddenSet && sg.UniqueId == s.suggest.overridden) {
			current = sg
			break
		}
	}
	if current == nil {
		return false
	}
	matches := handle != nil && bytes.Equal(handle, current.PresetHandle)
	belongsToHold := setpointWrite && s.suggest.reason != nil &&
		*s.suggest.reason&uint16(tdef.ThermostatSuggestionNotFollowingReasonOngoingHold) != 0
	if !matches && belongsToHold {
		return false
	}
	if matches {
		if !s.suggest.overriddenSet {
			return false
		}
		s.suggest.overriddenSet = false
		return true
	}
	if s.suggest.overriddenSet && s.suggest.overridden == current.UniqueId {
		return false
	}
	s.suggest.overridden, s.suggest.overriddenSet = current.UniqueId, true
	return true
}

// reevaluateOnPresetsChange removes the suggestions that name a preset the
// presets no longer carry and re-evaluates. Mirrors matter.js
// ThermostatServer.ts:2529-2538 at 2fc8945be (#reevaluateOnPresetsChange,
// called from the presets' commit, :1776-1778). The caller holds s.op.
func (s *ThermostatServer) reevaluateOnPresetsChange(ctx context.Context, tx *changetx.Tx) {
	if s.features&tdef.FeatureThermostatSuggestions == 0 {
		return
	}
	s.mu.Lock()
	n := len(s.suggest.list)
	currentGone := false
	s.suggest.list = slices.DeleteFunc(s.suggest.list, func(sg tdef.ThermostatSuggestionStruct) bool {
		if s.presetFor(sg.PresetHandle) {
			return false
		}
		if s.suggest.has && sg.UniqueId == s.suggest.current {
			s.suggest.has, currentGone = false, true
		}
		return true
	})
	removed := len(s.suggest.list) != n
	s.mu.Unlock()
	s.notifySuggestionChanges(ctx, tx, removed, currentGone, false)
	s.reevaluateSuggestions(ctx, tx)
}

// presetFor reports whether a stored preset carries handle (matter.js
// #presetFor, ThermostatServer.ts:2515-2519 at 2fc8945be). The caller holds
// s.mu.
func (s *ThermostatServer) presetFor(handle []byte) bool {
	return slices.ContainsFunc(s.presets, func(p tdef.PresetStruct) bool {
		return !p.PresetHandle.Null && bytes.Equal(p.PresetHandle.Value, handle)
	})
}

// equalReason compares two nullable ThermostatSuggestionNotFollowingReason values.
func equalReason(a, b *uint16) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// armSuggestionTimerLocked replaces the suggestion timer with one that
// fires at the Matter epoch second wake (0: none), measured from now on the
// server's clock. The caller holds s.mu.
func (s *ThermostatServer) armSuggestionTimerLocked(ctx context.Context, now, wake uint32) {
	if s.suggest.pending {
		// A re-evaluation was scheduled after this one read the time (a
		// moved Matter time, a hold, a reason): its timer stays, and it
		// arms the next one from the time it reads.
		return
	}
	if s.suggest.timer != nil {
		s.suggest.timer.Stop()
		s.suggest.timer = nil
	}
	if wake == 0 || wake <= now {
		return
	}
	s.suggest.timerCtx = hostcall.Enter(ctx)
	s.suggest.timer = s.clk.AfterFunc(time.Duration(wake-now)*time.Second, observe.Contained(s.logger(), "matter.thermostat.panic", "suggestions", s.suggestionTimerFired))
}

// suggestionTimerFired re-evaluates the suggestions when an entry's
// EffectiveTime or ExpirationTime arrived (matter.js
// #reevaluateSuggestionsOnTimer, ThermostatServer.ts:2365-2379 at
// 2fc8945be). It takes the command queue, as a command does.
func (s *ThermostatServer) suggestionTimerFired() {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	stopped := s.suggest.timer == nil && !s.suggest.pending
	ctx := s.suggest.timerCtx
	s.mu.Unlock()
	if stopped {
		// Stopped after it fired, before it got the queue: MatterClose, or
		// a re-evaluation that found nothing due.
		return
	}
	if ctx == nil {
		ctx = context.Background() // no request: every arming stores one; kept for safety
	}
	s.reevaluateSuggestions(contract.WithOrigin(ctx, contract.OriginCommand), nil)
}

// scheduleSuggestionReevaluation re-evaluates the suggestions on the
// command queue, off the caller's goroutine: the inbound setters take only
// s.mu, so a hold or a not-following reason the host reports — from inside
// the Sink as well — re-evaluates without taking the queue. The
// re-evaluation runs under ctx entered (hostcall.Enter).
func (s *ThermostatServer) scheduleSuggestionReevaluation(ctx context.Context) {
	if s.features&tdef.FeatureThermostatSuggestions == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.suggest.timer != nil {
		s.suggest.timer.Stop()
	}
	s.suggest.pending = true
	s.suggest.timerCtx = hostcall.Enter(ctx)
	s.suggest.timer = s.clk.AfterFunc(0, observe.Contained(s.logger(), "matter.thermostat.panic", "suggestions", s.suggestionTimerFired))
}
