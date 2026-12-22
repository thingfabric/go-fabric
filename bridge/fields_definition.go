// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// decodeByDefinition decodes a request payload through the registered
// generated definition of its cluster ([spec.Lookup]): the fields
// container, opened by el, is read through its EndContainer, a mandatory
// field a controller in the field omits is given its fallback
// ([requestFallbacks]), and the definition's decoder returns the
// generated request struct or the status matter.js's request schema
// answers the payload with, the server's relaxations included — the
// definition carries them ([spec.Command.DecodeRequest], the relaxation
// table of script/clustergen: DoorLock's request rules, ICD's
// VerificationKey); a command without fields decodes to nil. ok is
// false, and nothing is read, for a cluster or command no registered
// definition decodes.
func decodeByDefinition(path im.CommandPath, dec *tlv.Decoder, el tlv.Element) (fields any, ok bool, err error) {
	def := spec.Lookup(path.ClusterID())
	if def == nil {
		return nil, false, nil
	}
	cmd := def.Command(path.CommandID(), spec.Request)
	if cmd == nil || cmd.Decode == nil {
		return nil, false, nil
	}
	n, err := spec.ReadContainer(dec, el)
	if err != nil {
		return nil, true, fieldsReadError(def.Name+"."+cmd.Name, err)
	}
	fields, err = cmd.DecodeRequest(withFallbacks(path, n))
	if err == nil && len(cmd.Fields) == 0 {
		// A command without fields hands no payload on, whether its
		// CommandFields arrived empty or absent (read as an empty
		// structure, im.UnmarshalInvokeRequestTLV). Mirrors matter.js
		// packages/types/src/tlv/TlvVoid.ts:20-22, :28-29 at effbe2151 (the
		// request schema of a command without fields, TlvNoArguments,
		// decodes to nothing and validates only undefined).
		return nil, true, nil
	}
	return fields, true, err
}

// fallback is the value an omitted mandatory request field decodes as:
// TLV null for a nullable field, an unsigned 0 otherwise.
type fallback struct {
	field uint8
	null  bool
}

// requestFallbacks are the mandatory request fields a controller in the
// field omits, with the value each decodes as. Mirrors matter.js
// packages/types/src/tlv/TlvObject.ts:236-249 at effbe2151 (a mandatory field's
// fallback populates it when the payload omits it) and :398-404 (TlvField
// takes the fallback "when devices omit" the field); matter.js declares
// none for LevelControl, so the entries are the module's interop list
// (notes/parity/by_design.md BD-Matter-LevelControl-LenientDecoders):
// Google Home omits the mandatory-but-nullable TransitionTime (and Rate)
// entirely, and an omitted OptionsMask / OptionsOverride reads as 0, as
// the lenient decoders before read them.
var requestFallbacks = map[commandKey][]fallback{
	{lvldef.ClusterID, lvldef.CmdMoveToLevel}:          {{1, true}, {2, false}, {3, false}},
	{lvldef.ClusterID, lvldef.CmdMoveToLevelWithOnOff}: {{1, true}, {2, false}, {3, false}},
	{lvldef.ClusterID, lvldef.CmdMove}:                 {{1, true}, {2, false}, {3, false}},
	{lvldef.ClusterID, lvldef.CmdMoveWithOnOff}:        {{1, true}, {2, false}, {3, false}},
	{lvldef.ClusterID, lvldef.CmdStep}:                 {{2, true}, {3, false}, {4, false}},
	{lvldef.ClusterID, lvldef.CmdStepWithOnOff}:        {{2, true}, {3, false}, {4, false}},
	{lvldef.ClusterID, lvldef.CmdStop}:                 {{0, false}, {1, false}},
	{lvldef.ClusterID, lvldef.CmdStopWithOnOff}:        {{0, false}, {1, false}},
}

// commandKey names a command of a cluster.
type commandKey struct {
	cluster datatype.ClusterID
	command datatype.CommandID
}

// withFallbacks is n with every omitted field of [requestFallbacks] for
// the command added as its fallback value; n itself is not changed.
func withFallbacks(path im.CommandPath, n spec.Node) spec.Node {
	fbs := requestFallbacks[commandKey{path.ClusterID(), path.CommandID()}]
	if len(fbs) == 0 || n.El.Type != tlv.TypeStructure {
		return n
	}
	present := map[uint32]bool{}
	for _, c := range n.Children {
		if c.El.Tag.Kind == tlv.TagKindContext {
			present[c.El.Tag.Number] = true
		}
	}
	children := append([]spec.Node(nil), n.Children...)
	for _, fb := range fbs {
		if present[uint32(fb.field)] {
			continue
		}
		el := tlv.Element{Tag: tlv.ContextTag(fb.field), Type: tlv.TypeUnsignedInt1}
		if fb.null {
			el.Type, el.IsNull = tlv.TypeNull, true
		}
		children = append(children, spec.Node{El: el})
	}
	n.Children = children
	return n
}
