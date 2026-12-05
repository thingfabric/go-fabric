// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver

import (
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"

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
// behavior. Its methods carry the names of the contract interfaces they
// answer, so a server can embed it.
type Elements struct {
	def       *spec.Cluster
	features  uint32
	attrs     []datatype.AttributeID
	accepted  []datatype.CommandID
	required  []datatype.CommandID
	generated []datatype.CommandID
	events    []datatype.EventID
}

// NewElements binds def to a feature selection and the optional elements the
// server serves. An element is present when its conformance makes it
// mandatory for the selection, or optional (or conditional on something
// other than features) and declared — the rule ValidatedElements applies
// to a behavior's state and command implementations. Declaring an element
// the selection disallows, or one the cluster does not define, is an
// error rather than a silent drop: the host asked to serve something the
// server will not. A definition whose cluster, attribute, command or event
// id is illegal is refused with every illegal id named ([spec.ErrIllegalID]).
func NewElements(def *spec.Cluster, opts Selection) (*Elements, error) {
	if def == nil {
		return nil, ErrNoDefinition
	}
	if err := checkElementIDs(def); err != nil {
		return nil, err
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
		if c.Conformance.Applicability(ctx) == spec.ApplicabilityMandatory {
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
			inst.events = append(inst.events, e.ID)
		}
	}

	slices.Sort(inst.attrs)
	slices.Sort(inst.accepted)
	slices.Sort(inst.generated)
	slices.Sort(inst.events)
	return inst, nil
}

// resolve decides one element's presence.
func resolve(cluster, kind, name string, c spec.Conformance, ctx spec.FeatureContext, declared bool) (bool, error) {
	switch c.Applicability(ctx) {
	case spec.ApplicabilityMandatory:
		return true, nil
	case spec.ApplicabilityNone:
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

// MatterClusterID implements the cluster id half of [contract.ClusterServer].
func (i *Elements) MatterClusterID() datatype.ClusterID { return i.def.ID }

// FeatureMap returns the FeatureMap.
func (i *Elements) FeatureMap() uint32 { return i.features }

// HasFeature reports whether the feature named name (short name or title)
// is selected.
func (i *Elements) HasFeature(name string) bool {
	f := i.def.Feature(name)
	return f != nil && i.features&f.Mask() != 0
}

// Revision returns the ClusterRevision.
func (i *Elements) Revision() uint16 { return i.def.Revision }

// Context returns the conformance context of the instance's feature
// selection.
func (i *Elements) Context() spec.FeatureContext { return spec.Context(i.def, i.features) }

// MatterAttributes implements [contract.ClusterAttributeLister]: the
// served attributes in id order, globals excluded.
func (i *Elements) MatterAttributes() []datatype.AttributeID {
	return append([]datatype.AttributeID{}, i.attrs...)
}

// Serves reports whether attrID is served.
func (i *Elements) Serves(attrID datatype.AttributeID) bool { return slices.Contains(i.attrs, attrID) }

// MatterReportable lists the served attributes that change: every one but
// those of quality "F" (fixed).
func (i *Elements) MatterReportable() []datatype.AttributeID {
	out := make([]datatype.AttributeID, 0, len(i.attrs))
	for _, id := range i.attrs {
		if !i.def.Attribute(id).Quality.Fixed {
			out = append(out, id)
		}
	}
	return out
}

// MatterAcceptedCommands implements [contract.ClusterCommandLister].
func (i *Elements) MatterAcceptedCommands() []datatype.CommandID {
	return append([]datatype.CommandID{}, i.accepted...)
}

// MatterGeneratedCommands implements [contract.ClusterCommandLister]: the
// responses of the accepted commands.
func (i *Elements) MatterGeneratedCommands() []datatype.CommandID {
	return append([]datatype.CommandID{}, i.generated...)
}

// Accepts reports whether cmdID is an accepted request.
func (i *Elements) Accepts(cmdID datatype.CommandID) bool { return slices.Contains(i.accepted, cmdID) }

// MatterEvents implements [contract.ClusterEventLister].
func (i *Elements) MatterEvents() []datatype.EventID {
	return append([]datatype.EventID{}, i.events...)
}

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

// MinReadPrivilege implements [contract.ClusterAttributeReadPrivilege].
func (i *Elements) MinReadPrivilege(attrID datatype.AttributeID) uint8 {
	if a := i.def.Attribute(attrID); a != nil {
		return uint8(a.Access.ReadPrivilege())
	}
	return uint8(spec.PrivilegeView)
}

// MinWritePrivilege implements [contract.ClusterAttributeWritePrivilege].
func (i *Elements) MinWritePrivilege(attrID datatype.AttributeID) uint8 {
	if a := i.def.Attribute(attrID); a != nil {
		return uint8(a.Access.WritePrivilege())
	}
	return uint8(spec.PrivilegeOperate)
}

// MinInvokePrivilege implements [contract.ClusterCommandInvokePrivilege].
func (i *Elements) MinInvokePrivilege(cmdID datatype.CommandID) uint8 {
	if c := i.def.Command(cmdID, spec.Request); c != nil {
		return uint8(c.Access.WritePrivilege())
	}
	return uint8(spec.PrivilegeOperate)
}

// IsTimed reports whether the request command cmdID needs a timed
// interaction (access "T").
func (i *Elements) IsTimed(cmdID datatype.CommandID) bool {
	c := i.def.Command(cmdID, spec.Request)
	return c != nil && c.Access.Timed
}

// IsTimedCommand implements [contract.TimedCommander] from the definition's
// own model: [Elements.IsTimed]. Every server built on an Elements — a
// [Server], or a hand-written server embedding *Elements — therefore answers
// the IM's timed gate from the generated definition, as matter.js reads
// `limits.timed` from the command's model
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:292-295).
func (i *Elements) IsTimedCommand(cmdID datatype.CommandID) bool { return i.IsTimed(cmdID) }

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
// disallowed (OperationModeEnum Minimum needs SPD). It is the membership
// check matter.js's enum validator makes against the conformant members
// (ValueValidator.createEnumValidator).
func (i *Elements) EnumSupported(e *spec.Enum, v uint64) bool {
	return spec.EnumSupported(e, v, i.Context())
}
