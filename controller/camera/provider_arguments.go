// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/webRtcProviderArguments.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// The provider commands a host sends on the raw route ([Provider]).
// EndSession is absent on purpose: stopping a stream owns it, so the
// session records end with it ([Provider.EndSession]). Mirrors
// matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:18-32
// at 9df552b.
const (
	cmdProvideOffer         = "ProvideOffer"
	cmdSolicitOffer         = "SolicitOffer"
	cmdProvideAnswer        = "ProvideAnswer"
	cmdProvideIceCandidates = "ProvideIceCandidates"
)

var providerCommandNames = []string{cmdProvideOffer, cmdSolicitOffer, cmdProvideAnswer, cmdProvideIceCandidates}

// noticeCommands are the provider commands whose method hands notices
// back: the commands the model gives a field gated on another field's
// null (fieldsPastTheirGate). providerContractsAt panics when the model
// gives such a field to another command, so a regenerated model that
// would need a further notice return stops the program at start.
var noticeCommands = []string{cmdProvideOffer}

// fieldCheck holds one stated value to what the model says of its field,
// refusing it with an argumentError that names it name.
type fieldCheck func(n spec.Node, name string) error

// The structs the provider commands carry; a struct without a check panics
// in checkFor when the contracts are built. Mirrors matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:110-117 at
// 9df552b.
const (
	iceServerStruct    = "WebRtcTransportDefinitions.ICEServerStruct"
	iceCandidateStruct = "WebRtcTransportDefinitions.ICECandidateStruct"
)

// originatingEndpointID is exempt from the check, as
// providerSessions.establish writes its own value.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:119-120
// at 9df552b.
const originatingEndpointID = "OriginatingEndpointId"

// propertyName is a model field's name as matter.js spells the property:
// the generated name with its first letter lower-cased. Refusals and
// notices name a field by it.
func propertyName(f *spec.Field) string {
	if f.Name == "" {
		return ""
	}
	return strings.ToLower(f.Name[:1]) + f.Name[1:]
}

// stringCheck holds a string to the length its field states, counted in
// UTF-8 bytes (spec.StringLength): a ceiling with the floor of one
// (matterjs-server
// packages/ws-controller/src/camera/wireArgumentChecks.ts:38-43 at
// 9df552b), or a floor alone. A string whose field states neither is not
// the controller's to judge. The rule follows matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:122-137 at
// 9df552b, which counts UTF-16 code units; the byte as the unit is this
// module's.
func stringCheck(f *spec.Field) fieldCheck {
	if b := f.Constraint.Max; b.IsInt() {
		return func(n spec.Node, name string) error {
			if l := spec.StringLength(n.El.String); l == 0 || int64(l) > b.Int {
				return invalidArguments("%s must be 1 to %d characters", name, b.Int)
			}
			return nil
		}
	}
	if b := f.Constraint.Min; b.IsInt() {
		return func(n spec.Node, name string) error {
			if int64(spec.StringLength(n.El.String)) < b.Int {
				return invalidArguments("%s must be at least %d characters", name, b.Int)
			}
			return nil
		}
	}
	return func(spec.Node, string) error { return nil }
}

// listCheck holds a list to its length and checks every entry by the
// entry's type and the constraint the field states for its entries. The
// length and per-entry rule follows matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:139-160
// at 9df552b; the constraint the field states for its entries is this
// module's addition, and the array type test has no counterpart on an
// encoded request.
func listCheck(f *spec.Field, ice *iceLimits) fieldCheck {
	if f.Type.Entry == nil {
		panic("camera: no entry type in the model for field " + f.Name)
	}
	entry := *f.Type.Entry
	if f.Constraint.Entry != nil {
		entry.Constraint = *f.Constraint.Entry
	}
	checkEntry := checkFor(&entry, ice)
	minLength, maxLength := 0, -1
	if b := f.Constraint.Min; b.IsInt() {
		minLength = int(b.Int)
	}
	if b := f.Constraint.Max; b.IsInt() {
		maxLength = int(b.Int)
	}
	expected := fmt.Sprintf("%d or more entries", minLength)
	if maxLength >= 0 {
		expected = fmt.Sprintf("%d to %d entries", minLength, maxLength)
	}
	return func(n spec.Node, name string) error {
		if len(n.Children) < minLength || (maxLength >= 0 && len(n.Children) > maxLength) {
			return invalidArguments("%s takes %s", name, expected)
		}
		for i, e := range n.Children {
			if err := checkEntry(e, fmt.Sprintf("%s[%d]", name, i)); err != nil {
				return err
			}
		}
		return nil
	}
}

// numberCheck holds a number to its field's range (fieldRangeOf): the
// type's width, narrowed by the constraint the field states.
func numberCheck(f *spec.Field) fieldCheck {
	r := fieldRangeOf(f)
	return func(n spec.Node, name string) error {
		if n.El.Uint < uint64(r.min) || n.El.Uint > uint64(r.max) { //nolint:gosec // G115: a range of an unsigned type, 0 or above
			return invalidArguments("%s must be %s", name, rangeText(r))
		}
		return nil
	}
}

// checkFor is the check of a model field; a field it cannot describe
// panics, which stops the package from loading. The rule follows
// matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:162-186 at
// 9df552b; its boolean type test belongs to the JSON form and has no
// counterpart on an encoded request.
func checkFor(f *spec.Field, ice *iceLimits) fieldCheck {
	switch f.Type.Kind {
	case spec.KindStruct:
		switch f.Type.Name {
		case iceServerStruct:
			// The managed route's check (validateICEServer), so a server
			// is refused alike on either route.
			return func(n spec.Node, name string) error { return ice.validateServer(iceServerOf(n), name) }
		case iceCandidateStruct:
			return structCheck(f, ice)
		default:
			panic(fmt.Sprintf("camera: %s carries the struct %s; name a check for it", f.Name, f.Type.Name))
		}
	case spec.KindList:
		return listCheck(f, ice)
	case spec.KindString:
		return stringCheck(f)
	case spec.KindBool:
		return func(spec.Node, string) error { return nil }
	default:
		return numberCheck(f)
	}
}

// iceServerOf reads an encoded ICEServerStruct back as the struct, its
// members by their field ids (wpdef.ICEServerStructDef).
func iceServerOf(n spec.Node) wpdef.ICEServerStruct {
	var s wpdef.ICEServerStruct
	for _, m := range n.Children {
		switch m.El.Tag.Number {
		case 0:
			for _, u := range m.Children {
				s.Urls = append(s.Urls, u.El.String)
			}
		case 1:
			s.Username = &m.El.String
		case 2:
			s.Credential = &m.El.String
		case 3:
			caid := uint16(m.El.Uint) //nolint:gosec // G115: encoded from a uint16
			s.Caid = &caid
		default:
		}
	}
	return s
}

// fieldContract is what the boundary owes one field. Mirrors
// matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:188-195
// at 9df552b.
type fieldContract struct {
	id        uint32
	property  string
	name      string
	check     fieldCheck
	mandatory bool
	nullable  bool
	// nullGates are the fields that must be null for this one to have a
	// meaning.
	nullGates []string
}

// nullComparedNames reads nullGates out of a conformance such as
// ProvideOffer.StreamUsage's "WebRTCSessionID == null, O" (§11.5.6.3). Only
// comparisons that stand alone or under & are gates.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:197-226
// at 9df552b.
func nullComparedNames(c schema.Conformance, into *[]string) {
	switch c.Op {
	case schema.ConfOtherwise:
		for _, clause := range c.Args {
			nullComparedNames(clause, into)
		}
	case schema.ConfChoice, schema.ConfOptionalIf:
		if len(c.Args) > 0 {
			nullComparedNames(c.Args[0], into)
		}
	case schema.ConfAnd:
		for _, side := range c.Args {
			nullComparedNames(side, into)
		}
	case schema.ConfEq:
		if len(c.Args) == 2 && c.Args[0].Op == schema.ConfName && c.Args[1].Op == schema.ConfValue && c.Args[1].Value == "null" {
			if name := c.Args[0].Name; !slices.Contains(*into, name) {
				*into = append(*into, name)
			}
		}
	default:
	}
}

// isMandatory is matter.js's Conformance.isMandatory: M, or an otherwise
// list whose first M comes before any P (packages/model/src/aspects/Conformance.ts:84-100
// of matter.js at 2fc8945be).
func isMandatory(c schema.Conformance) bool {
	switch c.Op {
	case schema.ConfMandatory:
		return true
	case schema.ConfOtherwise:
		for _, clause := range c.Args {
			switch clause.Op {
			case schema.ConfProvisional:
				return false
			case schema.ConfMandatory:
				return true
			default:
			}
		}
	default:
	}
	return false
}

// fieldsContract is the contract of a command or struct: its fields in
// model order and the one field it leaves to the controller. Mirrors
// matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:228-235
// at 9df552b.
type fieldsContract struct {
	fields  []*fieldContract
	byID    map[uint32]*fieldContract
	skipped uint32
	skips   bool
}

// contractFor builds the contract of fields; skip names a field the
// controller owns, which the contract leaves alone. The rule follows
// matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:237-269 at
// 9df552b; its collision check of canonical keys belongs to the JSON form
// and has no counterpart here, where fields are known by id.
func contractFor(fields []spec.Field, skip string, ice *iceLimits) *fieldsContract {
	c := &fieldsContract{byID: map[uint32]*fieldContract{}}
	for i := range fields {
		f := &fields[i]
		if f.Name == skip {
			c.skipped, c.skips = f.ID, true
			continue
		}
		fc := &fieldContract{
			id:        f.ID,
			property:  propertyName(f),
			name:      f.Name,
			check:     checkFor(f, ice),
			mandatory: isMandatory(f.Conformance),
			nullable:  f.Quality.Nullable,
		}
		nullComparedNames(f.Conformance, &fc.nullGates)
		c.fields = append(c.fields, fc)
		c.byID[f.ID] = fc
	}
	return c
}

// structCheck holds a struct's members to the struct's own contract. The
// rule follows matterjs-server
// packages/ws-controller/src/camera/webRtcProviderArguments.ts:271-278
// at 9df552b; its record type test and its key spelling belong to the
// JSON form.
func structCheck(f *spec.Field, ice *iceLimits) fieldCheck {
	contract := contractFor(f.Type.Struct.Fields, "", ice)
	return func(n spec.Node, name string) error {
		_, err := contract.check(n, name, name+".")
		return err
	}
}

// check holds an encoded struct n to the contract: every member a field
// the contract knows, null only where the field is nullable, every value
// within its field, every mandatory field stated. The result is the
// stated members by field id. subject names the struct in a refusal and
// prefix goes before a member's property name ("" for a command's own
// fields). The rules follow matterjs-server's toFields
// (packages/ws-controller/src/camera/webRtcProviderArguments.ts:280-316
// at 9df552b): a member the contract does not know is refused, null only
// where the field is nullable, every value by its field's check, every
// mandatory field stated. Its key matching, its refusal of a key stated
// twice (:298-301) and its reading of null on an optional non-nullable
// key as unset (:303-305) belong to the JSON form and are the host's.
func (c *fieldsContract) check(n spec.Node, subject, prefix string) (map[uint32]spec.Node, error) {
	stated := make(map[uint32]spec.Node, len(n.Children))
	for _, m := range n.Children {
		id := m.El.Tag.Number
		if c.skips && id == c.skipped {
			continue
		}
		f, ok := c.byID[id]
		if !ok {
			return nil, invalidArguments("%s states field %d, which the model does not", subject, id)
		}
		stated[id] = m
		name := prefix + f.property
		if m.El.Type == tlv.TypeNull {
			if !f.nullable {
				return nil, invalidArguments("%s must not be null", name)
			}
			continue
		}
		if err := f.check(m, name); err != nil {
			return nil, err
		}
	}
	for _, f := range c.fields {
		if _, ok := stated[f.id]; f.mandatory && !ok {
			return nil, invalidArguments("%s requires %s", subject, f.property)
		}
	}
	return stated, nil
}

// requestFields are a provider command's request fields from the
// generated definition of p's version.
func requestFields(p *schema.VersionProfile, name string) []spec.Field {
	return commandFields(wpdef.Definition(p), name)
}

// providerContractsAt are the contracts of the provider commands at p's
// version, whose ICE servers ice bounds.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:318-329
// at 9df552b.
func providerContractsAt(p *schema.VersionProfile, ice *iceLimits) map[string]*fieldsContract {
	contracts := make(map[string]*fieldsContract, len(providerCommandNames))
	for _, name := range providerCommandNames {
		c := contractFor(requestFields(p, name), originatingEndpointID, ice)
		if !slices.Contains(noticeCommands, name) {
			requireNoGates(name, c)
		}
		contracts[name] = c
	}
	return contracts
}

// requireNoGates panics when the contract of the command name, whose
// method hands no notices back, has a field gated on another's null.
func requireNoGates(name string, c *fieldsContract) {
	for _, f := range c.fields {
		if len(f.nullGates) > 0 {
			panic(fmt.Sprintf("camera: the Matter model gates %s.%s on %s; its method hands no notices back", name, f.name, strings.Join(f.nullGates, ", ")))
		}
	}
}

// checkRequest holds req, a request of the provider command name, to the
// command's model — every value within its field's constraint, null only
// where the field is nullable, every mandatory field stated — and words
// the notices of the fields it states past their gate. A refusal is an
// argumentError ([ErrInvalidArgument]). target names the device in
// notices ("" for none). The checks follow matterjs-server's
// toProviderCommandFields (packages/ws-controller/src/camera/webRtcProviderArguments.ts:331-344
// at 9df552b) on the typed request; its JSON key matching is the host's.
func (m *model) checkRequest(name string, req spec.Encodable, target string) ([]string, error) {
	enc := tlv.NewEncoder()
	req.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		return nil, fmt.Errorf("camera: encode %s: %w", name, err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(raw))
	if err != nil {
		return nil, fmt.Errorf("camera: read %s: %w", name, err)
	}
	contract := m.contracts[name]
	stated, err := contract.check(n, name, "")
	if err != nil {
		return nil, err
	}
	return fieldsPastTheirGate(name, contract, stated, target), nil
}

// ProviderRequest is a request of one of the four provider commands a
// host sends on the raw route ([Provider]): ProvideOffer, SolicitOffer,
// ProvideAnswer and ProvideIceCandidates. The command is the request's
// type.
type ProviderRequest interface {
	wpdef.ProvideOfferRequest | wpdef.SolicitOfferRequest | wpdef.ProvideAnswerRequest | wpdef.ProvideIceCandidatesRequest
	spec.Encodable
}

// CheckProviderRequest holds req to its command's model at version, the
// camera's Matter version ([client.Node.Version]), as [Provider]
// and [Session] hold it before they send: every value within its field's
// constraint, null only where the field is nullable, every mandatory
// field stated. It sends nothing and reads no state, so a host can refuse
// a request when it arrives rather than when it is sent — the ICE
// candidates it queues behind a session still starting, held as a
// ProvideIceCandidatesRequest whose WebRtcSessionId is not judged beyond
// its type. A refusal matches [ErrInvalidArgument] and carries the text
// the send would refuse it with. It hands no notices back: those name
// the camera and belong to [Provider.ProvideOffer]. The checks follow
// matterjs-server's toProviderCommandFields
// (packages/ws-controller/src/camera/webRtcProviderArguments.ts:331-344
// at 9df552b), as checkRequest does.
func CheckProviderRequest[R ProviderRequest](version *schema.VersionProfile, req R) error {
	_, _, err := checkProviderRequest(modelAt(version), req, "")
	return err
}

// checkProviderRequest is the one check of a provider request, for the
// command the request's type names: [CheckProviderRequest], [Provider]
// and [Session] all hold a request by it. target names the device in the
// notices ("" for none).
func checkProviderRequest[R ProviderRequest](m *model, req R, target string) (name string, notices []string, err error) {
	switch any(req).(type) {
	case wpdef.ProvideOfferRequest:
		name = cmdProvideOffer
	case wpdef.SolicitOfferRequest:
		name = cmdSolicitOffer
	case wpdef.ProvideAnswerRequest:
		name = cmdProvideAnswer
	default:
		name = cmdProvideIceCandidates
	}
	notices, err = m.checkRequest(name, req, target)
	return name, notices, err
}

// fieldsPastTheirGate tells the host of fields that make no sense in a
// re-offer (§11.5.6.3). They are notices only; the request goes out as it is.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/webRtcProviderArguments.ts:346-373
// at 9df552b.
func fieldsPastTheirGate(name string, contract *fieldsContract, stated map[uint32]spec.Node, target string) []string {
	var notices []string
	for _, gate := range contract.fields {
		gateValue, ok := stated[gate.id]
		if !ok || gateValue.El.Type == tlv.TypeNull {
			continue
		}
		var statedFields []string
		for _, f := range contract.fields {
			if _, ok := stated[f.id]; ok && slices.ContainsFunc(f.nullGates, func(g string) bool { return strings.EqualFold(g, gate.name) }) {
				statedFields = append(statedFields, f.property)
			}
		}
		if len(statedFields) == 0 {
			continue
		}
		them := "them"
		if len(statedFields) == 1 {
			them = "it"
		}
		forTarget := ""
		if target != "" {
			forTarget = " for " + target
		}
		notices = append(notices, fmt.Sprintf(
			"%s%s has %s, and %s is %s. The cluster has %s in requests with a null %s only; the camera may ignore %s, and the controller sends %s unchanged.",
			name, forTarget, strings.Join(statedFields, ", "), gate.property, valueText(gateValue), them, gate.property, them, them))
	}
	return notices
}

// valueText is a gate's value as text: a number, a boolean or a string.
func valueText(n spec.Node) string {
	switch n.El.Type {
	case tlv.TypeBoolFalse, tlv.TypeBoolTrue:
		return strconv.FormatBool(n.El.Bool)
	case tlv.TypeUTF8Str1, tlv.TypeUTF8Str2, tlv.TypeUTF8Str4, tlv.TypeUTF8Str8:
		return n.El.String
	default:
		return strconv.FormatUint(n.El.Uint, 10)
	}
}
