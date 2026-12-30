// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"fmt"

	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// The endpoint assembler mounts Identify on every bridged endpoint and
// keeps its IdentifyTime countdown; the device carries the host's handlers
// of its two commands and hands them to the assembler's server
// ([contract.IdentifyHandler]). An identifydef.Declare on a device states
// those handlers — HandleIdentify and HandleTriggerEffect — and how the
// device identifies itself, Initial.IdentifyType, which the assembler's
// server serves ([endpoint.Spec.IdentifyType]; None when not stated);
// [Device.Identify] registers or replaces the handlers at run time.
//
// matter.js's application overrides IdentifyServer's identify and
// triggerEffect (packages/node/src/behaviors/identify/IdentifyServer.ts:145-147,
// :157-180 at 2fc8945be) and states identifyType in the behavior's initial
// state, which initialize keeps (:37-39).

var _ contract.IdentifyHandler = (*Device)(nil)

// declareIdentify takes an identifydef.Declare: its command handlers and
// its Initial.IdentifyType, and nothing the assembler's server could not
// honour — IdentifyTime is the server's countdown, never a declaration's.
func (s *settings) declareIdentify(d Declaration, decl specserver.ClusterDeclaration) error {
	var o identifydef.Declare
	switch v := d.(type) {
	case identifydef.Declare:
		o = v
	case *identifydef.Declare:
		o = *v // a typed nil is refused before (declare)
	}
	if o.OnWrite != nil || decl.Server != nil || decl.HasFeatures || o.Initial.IdentifyTime != nil || decl.KitOnly ||
		len(decl.Elements.Attributes)+len(decl.Elements.Events) > 0 {
		return fmt.Errorf("%w: the endpoint assembler mounts Identify (0x0003) itself; its declaration takes HandleIdentify, HandleTriggerEffect and Initial.IdentifyType only", ErrConfiguration)
	}
	if t := o.Initial.IdentifyType; t != nil {
		if *t > identifydef.IdentifyTypeActuator {
			return fmt.Errorf("%w: Identify IdentifyType %d is not an IdentifyTypeEnum value", ErrConfiguration, *t)
		}
		s.identifyType = *t
	}
	for _, c := range decl.Elements.Commands {
		if c != identifydef.CmdIdentify && c != identifydef.CmdTriggerEffect {
			return fmt.Errorf("%w: Identify has no command 0x%02X", ErrConfiguration, c)
		}
	}
	if decl.Attach != nil {
		s.identify = append(s.identify, decl.Attach)
	}
	return nil
}

// newIdentifyHandlers builds the holder of the device's Identify handlers:
// a generated Identify server that is never mounted, whose commands are
// unimplemented until a handler is installed.
func newIdentifyHandlers(s *settings) (*specserver.Server, error) {
	srv, err := specserver.New(identifydef.Definition(s.version), specserver.Selection{Commands: []datatype.CommandID{identifydef.CmdTriggerEffect}}, specserver.Config{Unimplemented: true})
	if err != nil {
		return nil, err
	}
	for _, attach := range s.identify {
		if err := attach(srv); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrConfiguration, err)
		}
	}
	return srv, nil
}

// Identify is the device's Identify handlers, typed: HandleIdentify and
// HandleTriggerEffect install (or with nil remove) the host's handler of
// the controller's Identify and TriggerEffect commands on the Identify
// server the endpoint assembler mounts for the device. It is not that
// server: IdentifyTime and its countdown stay the assembler's, and a write
// veto (OnWrite) is not honoured.
func (d *Device) Identify() *identifydef.Server {
	if d.identify == nil {
		return nil
	}
	s, _ := wrapseam.Of[identifydef.Server](d.identify, nil)
	return s
}

// MatterIdentify implements [contract.IdentifyHandler]: the host's
// HandleIdentify, when installed.
func (d *Device) MatterIdentify(ctx context.Context, identifyTime uint16) error {
	if d.identify == nil || !d.identify.Handles(identifydef.CmdIdentify) {
		return nil
	}
	_, err := d.identify.MatterInvoke(ctx, identifydef.CmdIdentify, identifydef.IdentifyRequest{IdentifyTime: identifyTime})
	return err
}

// MatterTriggerEffect implements [contract.IdentifyHandler]: the host's
// HandleTriggerEffect, when installed.
func (d *Device) MatterTriggerEffect(ctx context.Context, effectIdentifier, effectVariant uint8) error {
	if d.identify == nil || !d.identify.Handles(identifydef.CmdTriggerEffect) {
		return nil
	}
	_, err := d.identify.MatterInvoke(ctx, identifydef.CmdTriggerEffect, identifydef.TriggerEffectRequest{
		EffectIdentifier: identifydef.EffectIdentifierEnum(effectIdentifier), EffectVariant: identifydef.EffectVariantEnum(effectVariant),
	})
	return err
}
