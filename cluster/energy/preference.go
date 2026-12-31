// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster/spec"
	ep "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/tlv"
)

// PreferenceChanger is told when a controller selects another entry —
// attrID is CurrentEnergyBalance or CurrentLowPowerModeSensitivity, index
// the entry of the matching list — so the device can act on it and
// persist it (quality "N"); an error refuses the write. chip tells its
// delegate the same way, after the index check
// (EnergyPreferenceCluster.cpp:118-125).
type PreferenceChanger interface {
	ChangePreference(ctx context.Context, attrID datatype.AttributeID, index uint8) error
}

// PreferenceConfig carries the construction parameters.
type PreferenceConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features ep.Feature
	// EnergyBalances (BALA) is fixed: 2 to 10 entries.
	EnergyBalances []ep.BalanceStruct
	// EnergyPriorities (BALA) is fixed: exactly 2 entries.
	EnergyPriorities []ep.EnergyPriorityEnum
	// LowPowerModeSensitivities (LPMS) is fixed: 2 to 10 entries.
	LowPowerModeSensitivities []ep.BalanceStruct
	// CurrentEnergyBalance (BALA) is an index into EnergyBalances.
	CurrentEnergyBalance uint8
	// CurrentLowPowerModeSensitivity (LPMS) is an index into
	// LowPowerModeSensitivities.
	CurrentLowPowerModeSensitivity uint8
	// Changer, optional, is told about a controller's write.
	Changer PreferenceChanger
}

// ErrIndex is a Current… index at or beyond its list's length.
var ErrIndex = errors.New("energy: index outside its list")

// PreferenceServer implements [contract.ClusterServer] for
// EnergyPreference. Everything is the generated server's but one rule:
// a Current… value is an index into its list, so a write at or beyond the
// list's length is CONSTRAINT_ERROR (EnergyPreferenceCluster.cpp:108-116,
// SetCurrentUint8Attribute; the lengths from
// EnergyPreferenceCluster.h:57-58, :69-70).
type PreferenceServer struct {
	*specserver.Elements
	specserver.SelfHeld

	srv     *specserver.Server
	lengths map[datatype.AttributeID]int
	changer PreferenceChanger
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*PreferenceServer)(nil)
	_ contract.ClusterDataVersion      = (*PreferenceServer)(nil)
	_ contract.AttributeChangeNotifier = (*PreferenceServer)(nil)
)

// NewEnergyPreference builds an EnergyPreference server.
func NewEnergyPreference(cfg PreferenceConfig) (*PreferenceServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.PreferenceConfig"); err != nil {
		return nil, err
	}
	s := &PreferenceServer{
		lengths: map[datatype.AttributeID]int{
			ep.AttrCurrentEnergyBalance:           len(cfg.EnergyBalances),
			ep.AttrCurrentLowPowerModeSensitivity: len(cfg.LowPowerModeSensitivities),
		},
		changer: cfg.Changer,
	}
	inst, err := specserver.NewElements(ep.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	initial := map[datatype.AttributeID]any{}
	if inst.Serves(ep.AttrEnergyBalances) {
		initial[ep.AttrEnergyBalances] = spec.List[ep.BalanceStruct](deepcopy.Each(cfg.EnergyBalances))
		initial[ep.AttrEnergyPriorities] = priorityList(slices.Clone(cfg.EnergyPriorities))
		initial[ep.AttrCurrentEnergyBalance] = cfg.CurrentEnergyBalance
	}
	if inst.Serves(ep.AttrLowPowerModeSensitivities) {
		initial[ep.AttrLowPowerModeSensitivities] = spec.List[ep.BalanceStruct](deepcopy.Each(cfg.LowPowerModeSensitivities))
		initial[ep.AttrCurrentLowPowerModeSensitivity] = cfg.CurrentLowPowerModeSensitivity
	}
	for _, id := range []datatype.AttributeID{ep.AttrCurrentEnergyBalance, ep.AttrCurrentLowPowerModeSensitivity} {
		if v, ok := initial[id].(uint8); ok && int(v) >= s.lengths[id] {
			return nil, fmt.Errorf("%w: attribute 0x%04X index %d, list of %d", ErrIndex, id, v, s.lengths[id])
		}
	}
	srv, err := specserver.New(ep.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{
		Sink:    preferenceSink{s},
		Initial: initial,
	})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	return s, nil
}

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// change of CurrentEnergyBalance or CurrentLowPowerModeSensitivity, all or
// nothing — an index into its list, CONSTRAINT_ERROR otherwise, as a
// controller's write ([ErrIndex]). The lists are the configuration's
// ([specserver.ErrNotHeld]). No PreferenceChanger is asked.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *PreferenceServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	for id, v := range values {
		n, ok := s.lengths[id]
		if !ok {
			return fmt.Errorf("%w: energy: EnergyPreference attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
		c, err := s.CheckSet(id, v, nil)
		if err != nil {
			return err
		}
		if index, _ := c.(uint8); int(index) >= n {
			return fmt.Errorf("%w: attribute 0x%04X index %d, list of %d", ErrIndex, id, index, n)
		}
	}
	return s.srv.SetAttributes(ctx, specbase.Values(values))
}

// preferenceSink applies the index rule to a controller's write and tells
// the host.
type preferenceSink struct{ s *PreferenceServer }

// MatterWriteAttribute implements [specserver.Sink]; value is a uint8, the only
// writable attributes being the two indexes.
func (p preferenceSink) MatterWriteAttribute(ctx context.Context, attrID datatype.AttributeID, value any) error {
	index, _ := value.(uint8)
	if n := p.s.lengths[attrID]; int(index) >= n {
		return spec.Errorf(contract.StatusConstraintError, "EnergyPreference: index %d outside a list of %d", index, n)
	}
	if p.s.changer == nil {
		return nil
	}
	if err := p.s.changer.ChangePreference(ctx, attrID, index); err != nil {
		return fmt.Errorf("energy: EnergyPreference write: %w", err)
	}
	return nil
}

// CurrentEnergyBalance returns the selected EnergyBalances index (BALA).
func (s *PreferenceServer) CurrentEnergyBalance() (uint8, bool) {
	v, ok := s.srv.Value(ep.AttrCurrentEnergyBalance)
	n, _ := v.(uint8)
	return n, ok
}

// CurrentLowPowerModeSensitivity returns the selected
// LowPowerModeSensitivities index (LPMS).
func (s *PreferenceServer) CurrentLowPowerModeSensitivity() (uint8, bool) {
	v, ok := s.srv.Value(ep.AttrCurrentLowPowerModeSensitivity)
	n, _ := v.(uint8)
	return n, ok
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *PreferenceServer) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *PreferenceServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *PreferenceServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (s *PreferenceServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a write to one of the two indexes; the definition
// answers every other write and every non-uint8 value.
//
// It names the attributes the generated server's write changed.
func (s *PreferenceServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke answers UNSUPPORTED_COMMAND: the cluster has no commands.
func (s *PreferenceServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return s.srv.MatterInvoke(ctx, cmdID, fields)
}

// priorityList is EnergyPriorities' value: a list of enum8, which the
// generator gives no list type of its own.
type priorityList []ep.EnergyPriorityEnum

// EncodeTLV implements [spec.Encodable].
func (l priorityList) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartArray(tag)
	for _, p := range l {
		enc.PutUint(tlv.AnonymousTag(), uint64(p))
	}
	_ = enc.EndContainer()
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] PreferenceServer wraps, whose lifecycle a type assertion on PreferenceServer
// would not otherwise find.
func (s *PreferenceServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] PreferenceServer wraps, so its quieter attributes' timers end
// with the server.
func (s *PreferenceServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
