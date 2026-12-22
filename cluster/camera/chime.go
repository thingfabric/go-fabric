// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2025 Project CHIP Authors, Apache-2.0.

package camera

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/chime-server/ChimeCluster.cpp: the steps of PlayChimeSound.

// ErrNoChimePort reports a Chime built without its port.
var ErrNoChimePort = errors.New("camera: Chime needs a ChimePort")

// ChimeConfig carries the construction parameters of a [Chime].
type ChimeConfig struct {
	// Port is the device's chime; required.
	Port chimedef.ChimePort
	// SelectedChime is the value the host persisted; chip starts at 0
	// (ChimeCluster.h:95), which need not name an installed sound.
	SelectedChime uint8
	// Enabled is the value the host persisted; nil starts enabled, as chip
	// does (ChimeCluster.h:96).
	Enabled *bool
}

// Chime implements [contract.ClusterServer] for Chime: the installed sounds
// are the port's, read on every read of InstalledChimeSounds; SelectedChime
// and Enabled are held here and accept a controller's write; PlayChimeSound
// plays through the port and emits ChimeStartedPlaying. The rules are
// connectedhomeip's ChimeCluster.cpp at 043d5633 (matter.js's ChimeServer
// is the generated behaviour).
type Chime struct {
	*specserver.Elements
	specserver.SelfHeld

	srv  *specserver.Server
	port chimedef.ChimePort

	// mu guards endpoint, selected and enabled.
	mu       sync.Mutex
	endpoint datatype.EndpointNumber
	selected uint8
	enabled  bool
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Chime)(nil)
	_ contract.ClusterDataVersion      = (*Chime)(nil)
	_ contract.AttributeChangeNotifier = (*Chime)(nil)
	_ contract.EventReceiver           = (*Chime)(nil)
	_ specserver.AttributeSetter       = (*Chime)(nil)
	_ specserver.CommandRegistrar      = (*Chime)(nil)
	_ specserver.EventEmitting         = (*Chime)(nil)
)

// NewChime builds a Chime server on cfg.Port. FeatureMap is 0 and the
// attributes are the mandatory three (ChimeCluster.cpp:75-81, :113-114).
func NewChime(cfg ChimeConfig) (*Chime, error) {
	if cfg.Port == nil {
		return nil, ErrNoChimePort
	}
	c := &Chime{port: cfg.Port, selected: cfg.SelectedChime, enabled: true}
	if cfg.Enabled != nil {
		c.enabled = *cfg.Enabled
	}
	handlers := map[datatype.CommandID]specserver.CommandHandler{chimedef.CmdPlayChimeSound: c.playChimeSound}
	srv, err := specserver.New(chimedef.Definition, specserver.Selection{}, specserver.Config{
		Handlers: handlers, Source: chimeSounds{c}, Sink: chimeSink{c},
	})
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	c.srv, c.Elements, c.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values{chimedef.AttrSelectedChime: c.selected, chimedef.AttrEnabled: c.enabled}); err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	return c, nil
}

// SelectedChime returns the selected chime.
func (c *Chime) SelectedChime() uint8 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.selected
}

// Enabled reports whether the chime plays.
func (c *Chime) Enabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

// SoundsChanged reports a change of the port's installed sounds:
// InstalledChimeSounds advances its data version and is reported. ctx is
// the host's: entered (internal/hostcall.Enter), the change's observers
// see it, and the call is not abortable.
func (c *Chime) SoundsChanged(ctx context.Context) error {
	return c.srv.MarkChanged(hostcall.Enter(ctx), chimedef.AttrInstalledChimeSounds)
}

// isSupportedChimeID reports whether the port has an installed sound of
// id, asking the port under ctx. Mirrors chip ChimeCluster.cpp:175-193
// (IsSupportedChimeID).
func (c *Chime) isSupportedChimeID(ctx context.Context, id uint8) bool {
	sounds, err := c.port.InstalledChimeSounds(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(sounds, func(s chimedef.ChimeSoundStruct) bool { return s.ChimeId == id })
}

// chimeSounds serves InstalledChimeSounds from the port, read on every
// read; an error, or a list the attribute's schema refuses, fails the
// read. Mirrors chip ChimeCluster.cpp:119-121, :137-173
// (EncodeSupportedChimeSounds).
type chimeSounds struct{ c *Chime }

// MatterAttribute implements [specserver.Source].
// The port is asked under the read's ctx.
func (s chimeSounds) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != chimedef.AttrInstalledChimeSounds {
		return nil, false
	}
	sounds, err := s.c.port.InstalledChimeSounds(ctx)
	if err != nil {
		return nil, false
	}
	if sounds == nil {
		sounds = []chimedef.ChimeSoundStruct{}
	}
	list := spec.List[chimedef.ChimeSoundStruct](sounds)
	if _, err := s.c.CheckSet(attrID, list, nil); err != nil {
		return nil, false
	}
	return list, true
}

// chimeSink carries out a write of SelectedChime or Enabled after the
// definition's checks. SelectedChime must name an installed sound
// (NOT_FOUND), checked before an unchanged value is a no-op; the
// unchanged value of either is stored without a report. Mirrors chip
// ChimeCluster.cpp:195-238 (WriteAttribute, SetSelectedChime,
// SetEnabled).
type chimeSink struct{ c *Chime }

// MatterWriteAttribute implements [specserver.Sink].
func (k chimeSink) MatterWriteAttribute(ctx context.Context, attrID datatype.AttributeID, value any) error {
	c := k.c
	switch attrID {
	case chimedef.AttrSelectedChime:
		id, _ := value.(uint8)
		if !c.isSupportedChimeID(ctx, id) { // :218
			return spec.Errorf(contract.StatusNotFound, "Chime: SelectedChime %d is not installed", id)
		}
		c.mu.Lock()
		c.selected = id
		c.mu.Unlock()
	case chimedef.AttrEnabled:
		on, _ := value.(bool)
		c.mu.Lock()
		c.enabled = on
		c.mu.Unlock()
	}
	return nil
}

// SetAttributes implements [specserver.AttributeSetter]: the host's own change
// of SelectedChime (an installed sound, as a write requires) or Enabled;
// InstalledChimeSounds is the port's ([specserver.ErrNotHeld]). All or nothing.
// ctx is the host's, entered as [Chime.SoundsChanged] enters it; the
// port is asked under it.
func (c *Chime) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids := slices.Sorted(maps.Keys(values))
	checked := make(map[datatype.AttributeID]any, len(ids))
	for _, id := range ids {
		if id == chimedef.AttrInstalledChimeSounds {
			return fmt.Errorf("%w: camera: InstalledChimeSounds is the ChimePort's", specserver.ErrNotHeld)
		}
		v, err := c.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		if id == chimedef.AttrSelectedChime {
			if sel, _ := v.(uint8); !c.isSupportedChimeID(ctx, sel) {
				return fmt.Errorf("%w: camera: SelectedChime %d is not installed", specserver.ErrInvalidValue, sel)
			}
		}
		checked[id] = v
	}
	c.mu.Lock()
	if v, ok := checked[chimedef.AttrSelectedChime]; ok {
		c.selected, _ = v.(uint8)
	}
	if v, ok := checked[chimedef.AttrEnabled]; ok {
		c.enabled, _ = v.(bool)
	}
	c.mu.Unlock()
	return c.srv.SetAttributes(ctx, specbase.Values(checked))
}

// playChimeSound carries out PlayChimeSound: nothing plays while the chime
// is disabled, and the command succeeds; a ChimeID must name an installed
// sound (NOT_FOUND), otherwise SelectedChime plays; the port's refusal is
// the answer, and a sound that started emits ChimeStartedPlaying. Mirrors
// chip ChimeCluster.cpp:258-303 (HandlePlayChimeSound,
// GenerateChimeStartedPlayingEvent).
func (c *Chime) playChimeSound(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[chimedef.PlayChimeSoundRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "Chime: PlayChimeSound payload %T", fields)
	}
	c.mu.Lock()
	enabled, id := c.enabled, c.selected
	c.mu.Unlock()
	if !enabled { // :263-266
		return nil, nil
	}
	if req.ChimeId != nil { // :271-280
		if !c.isSupportedChimeID(ctx, *req.ChimeId) {
			return nil, spec.Errorf(contract.StatusNotFound, "Chime: ChimeID %d is not installed", *req.ChimeId)
		}
		id = *req.ChimeId
	}
	if err := c.port.PlayChimeSound(ctx, id); err != nil { // :282
		return nil, portError("PlayChimeSound", err)
	}
	if c.Emits(chimedef.EventChimeStartedPlaying) { // :283-287
		_ = c.srv.EmitEvent(ctx, chimedef.EventChimeStartedPlaying, chimedef.ChimeStartedPlayingEvent{ChimeId: id})
	}
	return nil, nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (c *Chime) MatterDataVersion() datatype.DataVersion { return c.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets the change\'s context
// without its cancellation.
func (c *Chime) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return c.srv.OnAttributeChange(cb)
}

// MatterRead resolves an attribute.
func (c *Chime) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return c.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a write of SelectedChime or Enabled.
//
// It names the attributes the generated server's write changed.
func (c *Chime) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return c.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches PlayChimeSound; a host's handler runs in its
// place ([specserver.SelfHeld.Handle]).
func (c *Chime) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &c.SelfHeld, cmdID, fields)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (c *Chime) SetMatterEventEmitter(emitter contract.EventEmitter) {
	c.srv.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (c *Chime) SetEndpoint(endpoint datatype.EndpointNumber) {
	c.mu.Lock()
	c.endpoint = endpoint
	c.mu.Unlock()
	c.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// portError maps a port's refusal onto the answer: an error naming its
// status by type ([specserver.CarriesStatus] — a host's contract.StatusError or
// an im.StatusCodeError) passes through as is, any other answers FAILURE.
func portError(what string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "camera: %s refused: %w", what, err)
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] Chime wraps, whose lifecycle a type assertion on Chime
// would not otherwise find (decision A35).
func (c *Chime) MatterStart(ctx context.Context) error { return c.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] Chime wraps, so its quieter attributes' timers end
// with the server (decision A35).
func (c *Chime) MatterClose(ctx context.Context) error { return c.srv.MatterClose(ctx) }
