// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package modeselect contains the Matter ModeSelect cluster server
// (0x0050) — the cluster Matter offers for a characteristic that is set
// to one of several predefined, labelled values rather than to a number
// on a continuous scale.
//
// The mode list is host-supplied: a host names its own modes through
// [ModeSource], and this package owns only the Matter projection of
// them. Nothing here knows what a mode means to the device, which is why
// ChangeToMode reaches the host rather than mutating state kept locally.
//
// The cluster's identity is the generated definition (cluster/spec/
// modeselect, ADR 0013): ids, revision, the attribute and command lists of
// the empty feature selection, the write statuses, the ModeOptionStruct /
// SemanticTagStruct / ChangeToModeRequest types and the decoding of
// ChangeToMode. The SupportedModes membership rule and the host port stay
// here.
package modeselect

import (
	"context"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// ClusterID is the ModeSelect cluster identifier.
const ClusterID = msdef.ClusterID

// Attribute IDs.
//
// Mirrors matter.js mode-select-cluster.element.ts:25-50. StartUpMode
// (0x0004, conformance "O") and OnMode (0x0005, conformance "DEPONOFF")
// are named for completeness; this server implements neither, which is
// why it advertises an empty FeatureMap — see [featureMap].
const (
	AttrDescription       = msdef.AttrDescription
	AttrStandardNamespace = msdef.AttrStandardNamespace
	AttrSupportedModes    = msdef.AttrSupportedModes
	AttrCurrentMode       = msdef.AttrCurrentMode
	AttrStartUpMode       = msdef.AttrStartUpMode
	AttrOnMode            = msdef.AttrOnMode
)

// CmdChangeToMode is the only command the cluster defines
// (conformance M).
//
// Mirrors matter.js mode-select-cluster.element.ts:51-54.
const CmdChangeToMode = msdef.CmdChangeToMode

// featureMap is what this server advertises: nothing.
//
// The cluster defines one feature bit, DEPONOFF at constraint "0" → bit
// 0 (mode-select-cluster.element.ts:21-24), and this server leaves it
// clear. DEPONOFF makes OnMode mandatory (conformance "DEPONOFF",
// mode-select-cluster.element.ts:47-50) and couples the cluster to an
// OnOff cluster on the same endpoint. This server implements neither
// OnMode nor StartUpMode, so advertising the bit would promise an
// attribute that is not there. There is deliberately no knob to set it.
const featureMap uint32 = 0

// instance is the definition bound to [featureMap] with no optional
// element declared: the four mandatory attributes and ChangeToMode. The
// selection is conformant, so New has nothing to refuse; the parity test
// holds the server against it (spectest.CheckServer). A definition that
// refused it would be a programming error, reported at init where it is
// made rather than as a nil instance at its first use (R2-P6-err-1468), as
// cluster/measurement's mustInstance does.
var instance = must(specserver.NewElements(msdef.Definition, specserver.Selection{Features: featureMap}))

// must is a construction over the package's fixed selection: an error is
// a programming error, reported where it is made.
func must[T any](v T, err error) T {
	if err != nil {
		panic(fmt.Sprintf("modeselect: the fixed selection: %v", err))
	}
	return v
}

// DescriptionMaxBytes is the Description constraint "max 64"
// (matter.js mode-select-cluster.element.ts:25-28). The bound is applied
// at encode time rather than trusted from the host, because a host
// string longer than the constraint is a wire violation a controller
// sees before anyone reads the host's code.
const DescriptionMaxBytes = 64

// ChangeToModeFieldNewMode is the context tag of the ChangeToMode
// NewMode field (id 0x0, uint8, conformance M).
//
// Mirrors matter.js mode-select-cluster.element.ts:53.
const ChangeToModeFieldNewMode uint8 = 0x00

// SemanticTagStruct is one semantic tag on a mode: a value within a
// namespace, either a standard namespace or the vendor's own (MfgCode, a
// vendor-id). It is the generated struct of mode-select-cluster.element.ts.
type SemanticTagStruct = msdef.SemanticTagStruct

// ModeOptionStruct is one selectable mode: the label a user picks from,
// the mode value ChangeToMode carries, and the semantic tags a client
// can interpret without reading the label. It is the generated struct of
// mode-select-cluster.element.ts. SemanticTags is conformance M, so an
// option with no tags encodes as an empty list, never as an absent field —
// the list being empty is what says "this mode is anonymous".
type ModeOptionStruct = msdef.ModeOptionStruct

// ChangeToModeRequest is the payload of ChangeToMode, the generated
// request struct the bridge decodes it into.
type ChangeToModeRequest = msdef.ChangeToModeRequest

// ModeSource is the narrow host port this server projects.
//
// The host owns every value: the mode list, the current mode, and what
// changing the mode does to the device. The server owns the Matter
// shape of those values and the one rule the spec puts on them — a
// ChangeToMode naming a mode outside SupportedModes is refused.
//
// CurrentMode has no "not observed yet" reading. The attribute is
// conformance M and carries no X quality
// (mode-select-cluster.element.ts:42), so there is no null to report;
// the host names the value a controller should see before it has heard
// from the device.
//
// ChangeToMode owns the southbound urgency of the write it performs:
// the cluster contract carries no priority, so a host whose command
// queue ranks by urgency names the value it wants inside ChangeToMode,
// where the device vocabulary is already in scope.
type ModeSource = msdef.ModeSource

// Config carries the construction parameters for [Server].
type Config struct {
	// Source supplies the mode list and takes ChangeToMode. A nil
	// Source makes every attribute read null and ChangeToMode fail —
	// the server never invents a mode for a device it cannot reach.
	Source ModeSource
}

// Server implements [contract.ClusterServer] for the Matter ModeSelect
// cluster (0x0050).
type Server struct {
	src ModeSource
	// held is the generated store beside the server's own reads: it reads
	// the ModeSource through [modeSource] and carries the typed server's
	// command path ([specserver.InvokeHeld], decision 154).
	held specserver.SelfHeld

	embedded cluster.DataVersionTracker
	// noteMu guards noted and makes a notification's count, the mode it
	// read and its advance of the DataVersion one step.
	noteMu sync.Mutex
	// noted is the last host notification [Server.OnMatterValueChanged]
	// advanced the DataVersion for — their count and the mode it read —,
	// against which a ChangeToMode's change is compared.
	noted modeReading
}

// modeReading is CurrentMode as the source reports it and the count of
// host notifications that had advanced the DataVersion before it was read
// ([Server.noted]).
type modeReading struct {
	mode     uint8
	notified uint64
}

// Compile-time assertions.
var (
	_ contract.ClusterServer          = (*Server)(nil)
	_ contract.ClusterAttributeLister = (*Server)(nil)
	_ contract.ClusterCommandLister   = (*Server)(nil)
	_ contract.ChangeNotifier         = (*Server)(nil)
)

// NewServer constructs a ModeSelect server over cfg.Source.
func NewServer(cfg Config) *Server {
	s := &Server{src: cfg.Source}
	// The selection is the fixed one [instance] was built from.
	srv := must(specserver.New(msdef.Definition, specserver.Selection{Features: featureMap}, specserver.Config{
		Source:   modeSource{s},
		Handlers: map[uint32]specserver.CommandHandler{CmdChangeToMode: s.changeToMode},
	}))
	s.held = specserver.NewSelfHeld(srv)
	return s
}

// modeSource answers the store's reads of the four served attributes from
// the ModeSource, as [Server.MatterRead] does.
type modeSource struct{ s *Server }

// MatterAttribute implements [specserver.Source].
func (m modeSource) MatterAttribute(attrID uint32) (any, bool) {
	switch attrID {
	case AttrDescription, AttrStandardNamespace, AttrSupportedModes, AttrCurrentMode:
		return m.s.MatterRead(attrID)
	}
	return nil, false
}

// SetAttributes implements [specserver.AttributeSetter]: every attribute is the
// ModeSource's — the host changes the mode there and tells the bridge
// through the source's contract.ChangeNotifier ([specserver.ErrNotHeld]).
func (*Server) SetAttributes(values map[uint32]any) error {
	for id := range values {
		return fmt.Errorf("%w: modeselect: attribute 0x%04X is the ModeSource's", specserver.ErrNotHeld, id)
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld]).
func (s *Server) Handle(cmdID uint32, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. ModeSelect defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
func (s *Server) EmitEvent(eventID uint32, data any) error {
	return s.held.EmitEvent(eventID, data)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter] ([specserver.SelfHeld]);
// the served attributes are read-only, so no write reaches it.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID uint32, value any) error) {
	s.held.SetBeforeWrite(fn)
}

// The typed server's optional interfaces.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// tracker returns the server's DataVersion counter.
func (s *Server) tracker() *cluster.DataVersionTracker {
	return &s.embedded
}

// OnMatterValueChanged implements [contract.ChangeNotifier] by
// forwarding the host port's own notifier, bumping the DataVersion
// before each fire so the report the bridge ships carries the
// post-change version. CurrentMode carries quality N
// (mode-select-cluster.element.ts:42) and is the one attribute this
// server reports; without this hop a mode the device changed by itself
// would reach a controller only on its next read. Mirrors the
// forwarding in cluster/measurement/measurement.go
// (ElectricalPowerServer.OnMatterValueChanged). Returns a no-op
// unsubscribe when the port cannot notify.
func (s *Server) OnMatterValueChanged(cb func()) (unsubscribe func()) {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || n == nil {
		return func() {}
	}
	return n.OnMatterValueChanged(func() {
		mode := s.src.CurrentMode()
		s.noteMu.Lock()
		s.noted = modeReading{mode, s.noted.notified + 1}
		s.tracker().Bump()
		s.noteMu.Unlock()
		if cb != nil {
			cb()
		}
	})
}

// Revision returns the cluster revision of the generated definition.
// Reading it rather than restating it is the point: a regeneration moves
// this value, and a hand-written copy would not follow.
func Revision() uint16 { return msdef.Revision }

// MatterClusterID returns 0x0050 (ModeSelect).
func (*Server) MatterClusterID() uint32 { return ClusterID }

// MatterRead resolves the four conformance-M attributes plus the two
// universal globals every cluster server answers itself.
//
// With no host port the four projected attributes read as TLV null.
// Only StandardNamespace carries quality X, so null is not the reading
// the spec asks for on the other three — but the alternative is a
// fabricated Description or a CurrentMode the device never reported,
// and a value invented here is indistinguishable on the wire from one
// the device confirmed.
func (s *Server) MatterRead(attrID uint32) (value any, ok bool) {
	switch attrID {
	case AttrDescription, AttrStandardNamespace, AttrSupportedModes, AttrCurrentMode:
		if s.src == nil {
			return nil, true
		}
		return s.readFromSource(attrID)
	default:
		return instance.ReadGlobal(attrID)
	}
}

// readFromSource projects one host-reported value onto the wire types
// the encoder expects. Only reached with a non-nil port.
func (s *Server) readFromSource(attrID uint32) (any, bool) {
	switch attrID {
	case AttrDescription:
		// BoundedString so the encoder applies the spec's "max 64" at
		// encode time instead of trusting the host's string length.
		return tlv.BoundedString{Value: s.src.ModeDescription(), MaxBytes: DescriptionMaxBytes}, true
	case AttrStandardNamespace:
		// Quality "X F", default null (element :29-32). The datatype
		// `namespace` is enum8 (matter.js namespace.element.ts:13).
		ns, present := s.src.ModeNamespace()
		if !present {
			return nil, true
		}
		return ns, true
	case AttrSupportedModes:
		// A spec.List encodes itself through the generated codec
		// (msdef.ModeOptionStruct.EncodeTLV): smallest-width integers, as
		// matter.js's TlvOfModel writes them.
		return spec.List[ModeOptionStruct](copyModes(s.src.SupportedModes())), true
	case AttrCurrentMode:
		return s.src.CurrentMode(), true
	default:
		return nil, false
	}
}

// copyModes deep-copies the host's mode list, including each option's
// semantic tags. The caller must not be able to mutate host state
// through a value it read.
func copyModes(in []ModeOptionStruct) []ModeOptionStruct {
	out := make([]ModeOptionStruct, len(in))
	for i, opt := range in {
		out[i] = opt
		out[i].SemanticTags = append([]SemanticTagStruct(nil), opt.SemanticTags...)
	}
	return out
}

// invalidCommandErr is a typed [im.StatusCodeError] for a ChangeToMode
// naming a mode outside SupportedModes.
type invalidCommandErr struct{ msg string }

func (e invalidCommandErr) Error() string                 { return e.msg }
func (invalidCommandErr) MatterStatusCode() im.StatusCode { return im.StatusInvalidCommand }

var _ im.StatusCodeError = invalidCommandErr{}

// MatterWrite reports that nothing on this server is writable.
//
// The four implemented attributes all carry access "R V", so a write to
// one is UNSUPPORTED_WRITE; the two writable ones, StartUpMode and OnMode
// ("RW VO"), belong to surfaces this server does not implement, so a write
// to them is UNSUPPORTED_ATTRIBUTE — the attribute is absent, not
// read-only. The definition answers both.
func (*Server) MatterWrite(_ context.Context, attrID uint32, value any) error {
	_, err := instance.ValidateWrite(attrID, value, nil)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (s *Server) MatterWriteChanged(ctx context.Context, attrID uint32, value any) (bool, error) {
	return false, s.MatterWrite(ctx, attrID, value)
}

// MatterInvoke handles ChangeToMode.
//
// A NewMode outside SupportedModes is refused with INVALID_COMMAND, not
// ConstraintError: matter.js raises Status.InvalidCommand from
// ModeSelectServer.ts:88-95 (#assertModeValue), and the spec text is
// explicit — "otherwise, the server shall respond with an
// INVALID_COMMAND status response" (matter.js
// packages/model/src/standard/resources/mode-select-cluster.resource.ts,
// ChangeToMode details).
//
// The request is held to the definition first, then a host's handler
// ([Server.Handle]) or the server's own runs, its response checked
// ([specserver.InvokeHeld], decision 154).
func (s *Server) MatterInvoke(ctx context.Context, cmdID uint32, fields any) (response any, err error) {
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// changeToMode is the server's own ChangeToMode.
func (s *Server) changeToMode(ctx context.Context, fields any) (any, error) {
	req, err := changeToModeRequest(fields)
	if err != nil {
		return nil, err
	}
	if s.src == nil {
		return nil, errNoSource("ChangeToMode")
	}
	if !s.isSupported(req.NewMode) {
		return nil, invalidCommandErr{
			fmt.Sprintf("modeselect: mode %d provided in NewMode is not supported", req.NewMode),
		}
	}
	// The count first, then the mode: a notification between the two is
	// one the reading may already show, compared below with its value.
	s.noteMu.Lock()
	notified := s.noted.notified
	s.noteMu.Unlock()
	before := modeReading{s.src.CurrentMode(), notified}
	if err := s.src.ChangeToMode(ctx, req.NewMode); err != nil {
		// Deliberately no version bump: the device refused, so nothing
		// a subscriber caches has changed.
		return nil, fmt.Errorf("modeselect: ChangeToMode: %w", err)
	}
	// The version advances only when CurrentMode changed. Mirrors matter.js
	// packages/node/src/behaviors/mode-select/ModeSelectServer.ts:66-70 at
	// db021da0 (changeToMode writes state.currentMode) under
	// packages/node/src/behavior/state/managed/Datasource.ts:1456-1457 and
	// :1476-1480 (#noteIfChanged returns for an equal value). The command
	// is one commit, one advance, when CurrentMode now differs from the
	// mode last served under a version of its own: the mode the last host
	// notification since before read — that notification advanced the
	// version for it —, or before's when none fired. A notification that
	// fired before the port changed the mode, for a change of something
	// else, leaves the change to this advance.
	mode := s.src.CurrentMode()
	s.noteMu.Lock()
	last := before
	if s.noted.notified != before.notified {
		last = s.noted
	}
	if mode != last.mode {
		s.tracker().Bump()
	}
	s.noteMu.Unlock()
	return nil, nil
}

// errNoSource reports that the server has no host port to reach.
func errNoSource(what string) error {
	return fmt.Errorf("modeselect: %s has no host port", what)
}

// isSupported reports whether mode is one of the host's SupportedModes.
func (s *Server) isSupported(mode uint8) bool {
	for _, opt := range s.src.SupportedModes() {
		if opt.Mode == mode {
			return true
		}
	}
	return false
}

// changeToModeRequest normalises the decoded command payload. The bridge
// decodes it through the generated definition into a [ChangeToModeRequest]
// (a missing NewMode is INVALID_COMMAND there, as matter.js's request
// schema answers it); the tag map is accepted so an in-process caller can
// invoke the server directly.
func changeToModeRequest(fields any) (ChangeToModeRequest, error) {
	switch v := fields.(type) {
	case ChangeToModeRequest:
		return v, nil
	case *ChangeToModeRequest:
		if v == nil {
			return ChangeToModeRequest{}, invalidCommandErr{"modeselect: ChangeToMode carried no fields"}
		}
		return *v, nil
	case map[uint8]any:
		raw, ok := v[ChangeToModeFieldNewMode]
		if !ok {
			return ChangeToModeRequest{}, invalidCommandErr{
				"modeselect: ChangeToMode is missing the mandatory NewMode field",
			}
		}
		mode, ok := cluster.AsUint8(raw)
		if !ok {
			return ChangeToModeRequest{}, invalidCommandErr{
				fmt.Sprintf("modeselect: ChangeToMode NewMode is %T, want a uint8", raw),
			}
		}
		return ChangeToModeRequest{NewMode: mode}, nil
	default:
		return ChangeToModeRequest{}, invalidCommandErr{
			fmt.Sprintf("modeselect: ChangeToMode expected ChangeToModeRequest or map[uint8]any, got %T", fields),
		}
	}
}

// MatterReportable lists the attributes that change at runtime.
// Description, StandardNamespace and SupportedModes all carry quality F
// (fixed, element :25-40) and never report; CurrentMode carries quality
// N (:42) and does.
func (*Server) MatterReportable() []uint32 { return []uint32{AttrCurrentMode} }

// MatterAttributes implements [contract.ClusterAttributeLister], in
// attribute-ID order.
func (*Server) MatterAttributes() []uint32 { return instance.MatterAttributes() }

// MatterAcceptedCommands implements [contract.ClusterCommandLister].
func (*Server) MatterAcceptedCommands() []uint32 { return instance.MatterAcceptedCommands() }

// MatterGeneratedCommands implements [contract.ClusterCommandLister].
// ChangeToMode has response "status", so the server emits no command of
// its own.
func (*Server) MatterGeneratedCommands() []uint32 { return nil }
