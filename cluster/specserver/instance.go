// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/contract"
)

// Configuration errors [NewElements] reports; each wraps one of these.
var (
	// ErrNoDefinition: New was handed a nil definition.
	ErrNoDefinition = errors.New("specserver: no cluster definition")
	// ErrUnknownElement: a declared attribute, command or event the
	// cluster does not define (or a response command declared as
	// accepted).
	ErrUnknownElement = errors.New("specserver: element not defined by the cluster")
	// ErrDisallowed: a declared element whose conformance disallows it for
	// the feature selection.
	ErrDisallowed = errors.New("specserver: element disallowed by its conformance")
	// ErrUnstated: the definition leaves out what a server puts on the wire,
	// the cluster's revision or the priority of an event it has
	// ([spec.PriorityUnstated]). A host that serves such a cluster states them
	// in a copy of the definition.
	ErrUnstated = errors.New("specserver: the definition does not state it")
	// ErrIllegalBound: a constraint whose bound is an expression no value can
	// be held to — a node without an operation, or with the wrong operands.
	ErrIllegalBound = errors.New("specserver: illegal bound expression")
)

// Selection is what the host declares beyond the definition.
type Selection struct {
	// Features is the FeatureMap.
	Features uint32
	// Attributes lists the optional attributes the server serves; the
	// mandatory ones (for the feature selection) are served regardless.
	Attributes []datatype.AttributeID
	// Commands lists the optional request commands the server accepts.
	Commands []datatype.CommandID
	// Events lists the optional events the server emits.
	Events []datatype.EventID
}

// Elements is a definition bound to a feature selection and the optional
// elements a server serves: matter.js's ValidatedElements for one
// behavior. Its description ([Elements.MatterDescribe]) is the one the
// contract asks a server for, so a server can embed it.
type Elements struct {
	def       *spec.Cluster
	features  uint32
	attrs     []datatype.AttributeID
	accepted  []datatype.CommandID
	required  []datatype.CommandID
	generated []datatype.CommandID
	events    []datatype.EventID
	// desc is the description built from the above once, at construction.
	desc contract.ClusterDescription
}

// NewElements binds def to a feature selection and the optional elements the
// server serves. An element is present when its conformance makes it
// mandatory for the selection, or optional (or conditional on something
// other than features) and declared — the rule ValidatedElements applies
// to a behavior's state and command implementations. Declaring an element
// the selection disallows, or one the cluster does not define, is an
// error rather than a silent drop: the host asked to serve something the
// server will not. A definition whose cluster, attribute, command or event
// id is illegal is refused with every illegal id named ([spec.ErrIllegalID]),
// and one with a bound that is no expression with [ErrIllegalBound]: such a
// bound has no number and would admit every value. One that leaves out its
// revision, or the priority of an event the server has, is [ErrUnstated].
func NewElements(def *spec.Cluster, opts Selection) (*Elements, error) {
	if def == nil {
		return nil, ErrNoDefinition
	}
	if err := checkElementIDs(def); err != nil {
		return nil, err
	}
	if err := checkBounds(def); err != nil {
		return nil, err
	}
	if def.Revision == 0 {
		return nil, fmt.Errorf("%w: %s, its revision", ErrUnstated, def.Name)
	}
	if err := spec.CheckFeatures(def, opts.Features); err != nil {
		return nil, err
	}
	ctx := spec.Context(def, opts.Features)
	inst := &Elements{def: def, features: opts.Features}

	for _, id := range opts.Attributes {
		if def.Attribute(id) == nil {
			return nil, fmt.Errorf("%w: %s attribute 0x%04X", ErrUnknownElement, def.Name, id)
		}
	}
	for ai := range def.Attributes {
		a := &def.Attributes[ai]
		present, err := resolve(def.Name, "attribute", a.Name, a.Conformance, ctx, slices.Contains(opts.Attributes, a.ID))
		if err != nil {
			return nil, err
		}
		if present {
			inst.attrs = append(inst.attrs, a.ID)
		}
	}

	for _, id := range opts.Commands {
		if def.Command(id, spec.Request) == nil {
			return nil, fmt.Errorf("%w: %s request command 0x%02X", ErrUnknownElement, def.Name, id)
		}
	}
	for ci := range def.Commands {
		c := &def.Commands[ci]
		if c.Direction != spec.Request {
			continue
		}
		present, err := resolve(def.Name, "command", c.Name, c.Conformance, ctx, slices.Contains(opts.Commands, c.ID))
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		inst.accepted = append(inst.accepted, c.ID)
		if c.Conformance.Applicability(ctx) == schema.ApplicabilityMandatory {
			inst.required = append(inst.required, c.ID)
		}
		if resp := def.ResponseOf(c); resp != nil && !slices.Contains(inst.generated, resp.ID) {
			inst.generated = append(inst.generated, resp.ID)
		}
	}

	for _, id := range opts.Events {
		if def.Event(id) == nil {
			return nil, fmt.Errorf("%w: %s event 0x%02X", ErrUnknownElement, def.Name, id)
		}
	}
	for ei := range def.Events {
		e := &def.Events[ei]
		present, err := resolve(def.Name, "event", e.Name, e.Conformance, ctx, slices.Contains(opts.Events, e.ID))
		if err != nil {
			return nil, err
		}
		if present {
			if e.Priority > spec.PriorityCritical {
				return nil, fmt.Errorf("%w: %s, the priority of event %s", ErrUnstated, def.Name, e.Name)
			}
			inst.events = append(inst.events, e.ID)
		}
	}

	slices.Sort(inst.attrs)
	slices.Sort(inst.accepted)
	slices.Sort(inst.generated)
	slices.Sort(inst.events)
	inst.desc = inst.describe()
	return inst, nil
}

// resolve decides one element's presence.
func resolve(cluster, kind, name string, c schema.Conformance, ctx schema.FeatureContext, declared bool) (bool, error) {
	switch c.Applicability(ctx) {
	case schema.ApplicabilityMandatory:
		return true, nil
	case schema.ApplicabilityNone:
		if declared {
			return false, fmt.Errorf("%w: %s %s %s (%q)", ErrDisallowed, cluster, kind, name, c.Text)
		}
		return false, nil
	default:
		return declared, nil
	}
}

// Definition returns the cluster definition.
func (i *Elements) Definition() *spec.Cluster { return i.def }

// FeatureMap returns the FeatureMap.
func (i *Elements) FeatureMap() uint32 { return i.features }

// HasFeature reports whether f — the cluster's generated Feature constant
// (onoff.FeatureLighting) — is selected; with several bits, whether any
// of them is. A Feature of another cluster is never selected.
func (i *Elements) HasFeature(f spec.FeatureBit) bool {
	return f.FeatureCluster() == i.def.ID && i.features&f.FeatureMask() != 0
}

// Revision returns the ClusterRevision.
func (i *Elements) Revision() uint16 { return i.def.Revision }

// Context returns the conformance context of the instance's feature
// selection.
func (i *Elements) Context() schema.FeatureContext { return spec.Context(i.def, i.features) }

// MatterDescribe returns the description the definition and the feature
// selection give the cluster ([contract.ClusterDescription]): the served
// attributes in id order, globals excluded; the accepted requests and
// their responses; the events; the served attributes that change — every
// one but those of quality "F" (fixed) — as reportable; the privileges the
// definition gives each served element above View (read) and Operate
// (write, invoke); the timed requests of the definition; and the fabric
// scope of each attribute the definition scopes. It is built once, at construction.
func (i *Elements) MatterDescribe() contract.ClusterDescription { return i.desc }

// describe builds [Elements.MatterDescribe]'s value.
func (i *Elements) describe() contract.ClusterDescription {
	d := contract.ClusterDescription{
		ID:                i.def.ID,
		Attributes:        slices.Clip(slices.Clone(i.attrs)),
		AcceptedCommands:  slices.Clip(slices.Clone(i.accepted)),
		GeneratedCommands: slices.Clip(slices.Clone(i.generated)),
		Events:            slices.Clip(slices.Clone(i.events)),
	}
	for _, id := range i.attrs {
		a := i.def.Attribute(id)
		if !a.Quality.Fixed {
			d.Reportable = append(d.Reportable, id)
		}
		if p := a.Access.ReadPrivilege(); p > datatype.PrivilegeView {
			if d.ReadPrivilege == nil {
				d.ReadPrivilege = map[datatype.AttributeID]datatype.Privilege{}
			}
			d.ReadPrivilege[id] = p
		}
		if p := a.Access.WritePrivilege(); a.Access.Writable() && p > datatype.PrivilegeOperate {
			if d.WritePrivilege == nil {
				d.WritePrivilege = map[datatype.AttributeID]datatype.Privilege{}
			}
			d.WritePrivilege[id] = p
		}
	}
	d.Reportable = slices.Clip(d.Reportable)
	for ai := range i.def.Attributes {
		id := i.def.Attributes[ai].ID
		if scope, ok := i.fabricScope(id); ok {
			if d.FabricScopes == nil {
				d.FabricScopes = map[datatype.AttributeID]contract.FabricScope{}
			}
			d.FabricScopes[id] = scope
		}
	}
	for _, id := range i.events {
		e := i.def.Event(id)
		access := contract.EventAccess{FabricSensitive: e.Access.Fabric == spec.FabricSensitive}
		if p := e.Access.ReadPrivilege(); p > datatype.PrivilegeView {
			access.ReadPrivilege = p
		}
		if access != (contract.EventAccess{}) {
			if d.EventAccess == nil {
				d.EventAccess = map[datatype.EventID]contract.EventAccess{}
			}
			d.EventAccess[id] = access
		}
	}
	for _, id := range i.accepted {
		c := i.def.Command(id, spec.Request)
		if p := c.Access.WritePrivilege(); p > datatype.PrivilegeOperate {
			if d.InvokePrivilege == nil {
				d.InvokePrivilege = map[datatype.CommandID]datatype.Privilege{}
			}
			d.InvokePrivilege[id] = p
		}
	}
	for ci := range i.def.Commands {
		if c := &i.def.Commands[ci]; c.Direction == spec.Request && c.Access.Timed {
			d.TimedCommands = append(d.TimedCommands, c.ID)
		}
	}
	d.TimedCommands = slices.Clip(d.TimedCommands)
	return d
}

// Serves reports whether attrID is served.
func (i *Elements) Serves(attrID datatype.AttributeID) bool { return slices.Contains(i.attrs, attrID) }

// Accepts reports whether cmdID is an accepted request.
func (i *Elements) Accepts(cmdID datatype.CommandID) bool { return slices.Contains(i.accepted, cmdID) }

// Emits reports whether eventID is in EventList.
func (i *Elements) Emits(eventID datatype.EventID) bool { return slices.Contains(i.events, eventID) }

// ReadGlobal answers FeatureMap (uint32) and ClusterRevision (uint16); it
// reports false for any other attribute. The dispatcher synthesises the
// four list globals from the lister methods.
func (i *Elements) ReadGlobal(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap:
		return i.features, true
	case spec.AttrClusterRevision:
		return i.def.Revision, true
	}
	return nil, false
}

// IsTimed reports whether the request command cmdID needs a timed
// interaction (access "T").
func (i *Elements) IsTimed(cmdID datatype.CommandID) bool {
	c := i.def.Command(cmdID, spec.Request)
	return c != nil && c.Access.Timed
}

// EventPriority returns the priority matter.js declares for eventID; Info
// for an event the cluster does not define.
func (i *Elements) EventPriority(eventID datatype.EventID) contract.EventPriority {
	if e := i.def.Event(eventID); e != nil {
		return contract.EventPriority(e.Priority)
	}
	return contract.EventPriorityInfo
}

// EnumSupported reports whether v is a value of e the feature selection
// allows: defined, or inside one of e's ranges, and its conformance not
// disallowed (OperationModeEnum Minimum needs SPD). matter.js checks the
// membership in createEnumValidator
// (packages/node/src/behavior/state/validation/ValueValidator.ts:162-185) and the
// member's conformance in addEnumMemberValidation
// (conformance-compiler.ts:762-862, both at 2fc8945be).
func (i *Elements) EnumSupported(e *spec.Enum, v uint64) bool {
	return spec.EnumSupported(e, v, i.Context())
}
