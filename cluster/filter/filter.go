// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// Package filter contains one server for the Matter ResourceMonitoring
// cluster family, instantiated for the two derivations the AirPurifier and
// ExtractorHood device types offer: HepaFilterMonitoring (0x0071) and
// ActivatedCarbonFilterMonitoring (0x0072).
//
// It is the first server built on a generated cluster definition from the
// start (cluster/spec/hepafiltermonitoring,
// cluster/spec/activatedcarbonfiltermonitoring; ADR 0013): ids, enums, the
// ReplacementProductStruct and its codec, the feature-dependent attribute
// list, FeatureMap, ClusterRevision, the privileges and the
// LastChangedTime write check all come from the definition. What is left
// here is what matter.js writes by hand — and for this family matter.js
// writes nothing: HepaFilterMonitoringServer and
// ActivatedCarbonFilterMonitoringServer
// (packages/node/src/behaviors/<name>/*Server.ts) add no logic to the
// generated behavior. So this server holds the state as matter.js's
// behavior state does, checks what the host sets against the model
// (ChangeIndication Warning needs WRN, Condition is a percent), and carries
// out ResetCondition as the specification text matter.js ships with it
// describes (resource-monitoring.resource.ts, cluster §2.8.7.1): Condition
// and ChangeIndication go back to the values of a new, usable resource.
package filter

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	carbon "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// State is the cluster's changing state.
type State struct {
	// Condition is the remaining resource in percent (CON).
	Condition uint8
	// ChangeIndication says whether the resource needs changing.
	ChangeIndication hepa.ChangeIndicationEnum
	// InPlaceIndicator says whether a resource is installed.
	InPlaceIndicator bool
	// LastChangedTime is when the resource was last changed, in seconds
	// since the Matter epoch; nil is null ("never set or unknown").
	LastChangedTime *uint32
}

// Resetter is the host port for ResetCondition: the device resets its
// resource tracking (a filter-hours counter, say). On success the server
// resets Condition to 100 and ChangeIndication to Ok.
type Resetter interface {
	ResetCondition(ctx context.Context) error
}

// LastChangedTimeWriter is told when a controller writes LastChangedTime,
// so the host can persist it (quality "N"); an error refuses the write.
type LastChangedTimeWriter interface {
	WriteLastChangedTime(ctx context.Context, t *uint32) error
}

// Config carries the construction parameters.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features hepa.Feature
	// Attributes lists the optional attributes the server serves:
	// InPlaceIndicator and LastChangedTime (writable "RW VO"); every other
	// id is ignored.
	Attributes []datatype.AttributeID
	// Commands lists the optional commands the server accepts:
	// ResetCondition, which needs a Resetter; every other id is ignored.
	Commands []datatype.CommandID
	// DegradationDirection is fixed (quality "F"); served with CON.
	DegradationDirection hepa.DegradationDirectionEnum
	// ReplacementProducts is fixed; served with REP, at most five.
	ReplacementProducts []hepa.ReplacementProductStruct
	// Initial is the state the server starts with.
	Initial State
	// Resetter carries out ResetCondition; required when Commands lists
	// it.
	Resetter Resetter
	// LastChangedTimeWriter, optional, is told about a controller's write.
	LastChangedTimeWriter LastChangedTimeWriter
	// Clock stamps LastChangedTime on ResetCondition; nil is
	// [clock.System].
	Clock clock.Clock
}

// Configuration errors.
var (
	ErrNoResetter   = errors.New("filter: ResetCondition needs a Resetter")
	ErrInvalidValue = errors.New("filter: value outside the cluster's model")
)

// Server implements [contract.ClusterServer] for one ResourceMonitoring
// derivation. Reads, the controller's LastChangedTime write, the command
// dispatch, the data version and the change notifications are the
// generated server's ([specserver.Server]); the lists, globals and privileges
// its embedded [specserver.Elements]'s. What stays here are the cluster's rules:
// the values the host sets, and ResetCondition.
type Server struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Elements
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (typed.go).
	specserver.SelfHeld

	srv *specserver.Server
	cfg Config

	// matterTime is the node's Matter time LastChangedTime is stamped
	// on, attached as the server joins a node's topology (AttachMatterTime);
	// nil reads cfg.Clock.
	matterTime atomic.Pointer[clock.MatterTime]

	// mu guards last.
	mu sync.Mutex
	// last is the state the host set last; it answers State for the
	// fields whose attribute the server does not serve.
	last State
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
)

// NewHepaFilterMonitoring builds a HepaFilterMonitoring (0x0071) server.
func NewHepaFilterMonitoring(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "filter.Config"); err != nil {
		return nil, err
	}
	return newServer(hepa.Definition(cfg.Version), cfg)
}

// NewActivatedCarbonFilterMonitoring builds an
// ActivatedCarbonFilterMonitoring (0x0072) server.
func NewActivatedCarbonFilterMonitoring(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "filter.Config"); err != nil {
		return nil, err
	}
	return newServer(carbon.Definition(cfg.Version), cfg)
}

func newServer(def *spec.Cluster, cfg Config) (*Server, error) {
	opts := specserver.Selection{Features: uint32(cfg.Features)}
	if slices.Contains(cfg.Attributes, hepa.AttrInPlaceIndicator) {
		opts.Attributes = append(opts.Attributes, hepa.AttrInPlaceIndicator)
	}
	if slices.Contains(cfg.Attributes, hepa.AttrLastChangedTime) {
		opts.Attributes = append(opts.Attributes, hepa.AttrLastChangedTime)
	}
	reset := slices.Contains(cfg.Commands, hepa.CmdResetCondition)
	if reset {
		if cfg.Resetter == nil {
			return nil, ErrNoResetter
		}
		opts.Commands = []datatype.CommandID{hepa.CmdResetCondition}
	}
	sc := specserver.Config{}
	if cfg.LastChangedTimeWriter != nil {
		sc.Sink = lastChangedSink{cfg.LastChangedTimeWriter}
	}
	s := &Server{profile: cfg.Version, cfg: cfg}
	if reset {
		sc.Handlers = map[datatype.CommandID]specserver.CommandHandler{hepa.CmdResetCondition: s.resetCondition}
	}
	srv, err := specserver.New(def, opts, sc)
	if err != nil {
		return nil, fmt.Errorf("filter: %w", err)
	}
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	if !s.EnumSupported(hepa.DegradationDirectionEnumDef(cfg.Version), uint64(cfg.DegradationDirection)) {
		return nil, fmt.Errorf("%w: DegradationDirection %d", ErrInvalidValue, cfg.DegradationDirection)
	}
	if err := s.checkProducts(); err != nil {
		return nil, err
	}
	s.cfg.ReplacementProducts = slices.Clone(cfg.ReplacementProducts)
	fixed := map[datatype.AttributeID]any{}
	if s.Serves(hepa.AttrDegradationDirection) {
		fixed[hepa.AttrDegradationDirection] = cfg.DegradationDirection
	}
	if s.Serves(hepa.AttrReplacementProductList) {
		fixed[hepa.AttrReplacementProductList] = spec.List[hepa.ReplacementProductStruct](s.cfg.ReplacementProducts)
	}
	// The initial values go in as a device-side change: the server holds
	// no value before, so this is the one data-version bump construction
	// makes. No request: construction runs before the server is served.
	if err := s.setState(context.Background(), contract.OriginHostSet, cfg.Initial, fixed); err != nil {
		return nil, err
	}
	return s, nil
}

// checkProducts holds ReplacementProductList to its constraints, read from
// the definition: at most five entries ("max 5"), a known identifier type,
// an identifier of at most 20 characters ("max 20"). The definition's
// value check ([specserver.Elements.CheckValue]) holds all three, whether REP
// serves the list or not.
func (s *Server) checkProducts() error {
	if _, err := s.CheckValue(hepa.AttrReplacementProductList, spec.List[hepa.ReplacementProductStruct](s.cfg.ReplacementProducts), nil); err != nil {
		return fmt.Errorf("%w: replacement products: %w", ErrInvalidValue, err)
	}
	return nil
}

// check holds a state to the model: Condition is a percent, and
// ChangeIndication a value the feature selection allows (Warning needs
// WRN), as matter.js's state validation holds a behavior's state.
func (s *Server) check(st State) error {
	switch {
	case st.Condition > 100:
		return fmt.Errorf("%w: Condition %d%% > 100", ErrInvalidValue, st.Condition)
	case !s.EnumSupported(hepa.ChangeIndicationEnumDef(s.profile), uint64(st.ChangeIndication)):
		return fmt.Errorf("%w: ChangeIndication %d", ErrInvalidValue, st.ChangeIndication)
	case st.LastChangedTime != nil && *st.LastChangedTime == math.MaxUint32: // null on the wire
		return fmt.Errorf("%w: LastChangedTime is the null value", ErrInvalidValue)
	}
	return nil
}

// values maps the served attributes of st to their values.
func (s *Server) values(st State) map[datatype.AttributeID]any {
	all := map[datatype.AttributeID]any{
		hepa.AttrCondition:        st.Condition,
		hepa.AttrChangeIndication: st.ChangeIndication,
		hepa.AttrInPlaceIndicator: st.InPlaceIndicator,
		hepa.AttrLastChangedTime:  nil,
	}
	if st.LastChangedTime != nil {
		all[hepa.AttrLastChangedTime] = *st.LastChangedTime
	}
	out := make(map[datatype.AttributeID]any, len(all))
	for id, v := range all {
		if s.Serves(id) {
			out[id] = v
		}
	}
	return out
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb
// gets the change's context, its cancellation stripped.
func (s *Server) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *Server) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// State returns the current state.
func (s *Server) State() State {
	s.mu.Lock()
	st := s.last
	s.mu.Unlock()
	if v, ok := s.srv.Value(hepa.AttrCondition); ok {
		st.Condition, _ = v.(uint8)
	}
	if v, ok := s.srv.Value(hepa.AttrChangeIndication); ok {
		n, _ := v.(uint8)
		st.ChangeIndication = hepa.ChangeIndicationEnum(n)
	}
	if v, ok := s.srv.Value(hepa.AttrInPlaceIndicator); ok {
		st.InPlaceIndicator, _ = v.(bool)
	}
	if v, ok := s.srv.Value(hepa.AttrLastChangedTime); ok {
		st.LastChangedTime = nil
		if t, isTime := v.(uint32); isTime {
			st.LastChangedTime = &t
		}
	}
	return st
}

// SetState records a change the device made — the resource wearing down,
// a filter swapped. It is refused when the state breaks the model.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) SetState(ctx context.Context, st State) error {
	return s.setState(hostcall.Enter(ctx), contract.OriginHostSet, st, nil)
}

// setState holds st to the model and stores it with the extra attribute
// values; the generated server reports the served attributes that
// changed. It cannot refuse what check admits: the definition's own
// checks of these attributes (the percent's "max 100", the enum's
// conformance, the nullable range) are the same ones. The listeners see
// ctx.
func (s *Server) setState(ctx context.Context, origin contract.Origin, st State, extra map[datatype.AttributeID]any) error {
	if err := s.check(st); err != nil {
		return err
	}
	values := s.values(st)
	maps.Copy(values, extra)
	s.mu.Lock()
	s.last = st
	s.mu.Unlock()
	return s.srv.SetAttributesFrom(ctx, origin, specbase.Values(values))
}

// MatterRead resolves an attribute.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a LastChangedTime write, the one writable attribute;
// the definition answers every other write and every value outside the
// nullable epoch-s range.
//
// It names the attributes the generated server's write changed.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// lastChangedSink hands a controller's LastChangedTime write to the host.
type lastChangedSink struct{ w LastChangedTimeWriter }

// MatterWriteAttribute implements [specserver.Sink]. The value is the stored
// form of the nullable epoch-s, a uint32 or nil.
func (l lastChangedSink) MatterWriteAttribute(ctx context.Context, _ datatype.AttributeID, value any) error {
	var t *uint32
	if n, ok := value.(uint32); ok {
		t = &n
	}
	if err := l.w.WriteLastChangedTime(ctx, t); err != nil {
		return fmt.Errorf("filter: LastChangedTime write: %w", err)
	}
	return nil
}

// MatterInvoke dispatches an accepted command; the generated server
// answers any other with UNSUPPORTED_COMMAND.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields) // a host's handler first ([specserver.SelfHeld.Handle])
}

// resetCondition carries out ResetCondition: the host is asked
// first, then Condition goes to its best value and ChangeIndication to
// Ok. The best value is 100 % for a condition that degrades downwards
// and 0 % for one whose value rises as it wears
// (DegradationDirectionEnum Up). The command answers with a status only.
func (s *Server) resetCondition(ctx context.Context, _ any) (any, error) {
	if err := s.cfg.Resetter.ResetCondition(ctx); err != nil {
		return nil, fmt.Errorf("filter: ResetCondition: %w", err)
	}
	st := s.State()
	if s.HasFeature(hepa.FeatureCondition) || s.HasFeature(carbon.FeatureCondition) { // the cluster this server serves
		st.Condition = 100
		if s.cfg.DegradationDirection == hepa.DegradationDirectionUp {
			st.Condition = 0
		}
	}
	st.ChangeIndication = hepa.ChangeIndicationOk
	// A served LastChangedTime takes the time of the reset. Mirrors
	// connectedhomeip
	// src/app/clusters/resource-monitoring-server/ResourceMonitoringCluster.cpp:372-382
	// at 043d5633, in the attribute's epoch-s, seconds since the Matter epoch
	// 2000-01-01 (chip stores its real-time clock's Unix seconds there). A clock before
	// the epoch or past the range leaves it.
	if s.Serves(hepa.AttrLastChangedTime) {
		if t, ok := s.matterNow(); ok {
			st.LastChangedTime = &t
		}
	}
	return nil, s.setState(ctx, contract.OriginCommand, st, nil)
}

// matterNow is the Matter time LastChangedTime takes: the node's, or
// cfg.Clock's outside a node (clock.MatterTimeOf); false before the epoch
// or past the non-null range (MaxUint32 is the null value).
func (s *Server) matterNow() (uint32, bool) {
	mt := clock.MatterTimeOf(s.cfg.Clock)
	if p := s.matterTime.Load(); p != nil {
		mt = *p
	}
	t, ok := mt()
	return t, ok && t != math.MaxUint32
}

// AttachMatterTime hands the server the node's Matter time, which
// ResetCondition stamps LastChangedTime with; nil leaves it unchanged. A
// node calls it as the server joins its topology, with its root
// TimeSynchronization's UTC: connectedhomeip stamps it from the one system
// clock SetUTCTime sets (ResourceMonitoringCluster.cpp:376 at 043d5633,
// GetClock_RealTimeMS), so after SetUTCTime the stamp follows the node's
// UTCTime (issue 445).
func (s *Server) AttachMatterTime(matterTime clock.MatterTime) {
	if matterTime != nil {
		s.matterTime.Store(&matterTime)
	}
}

// MatterTimeChanged does nothing: LastChangedTime is the time of the last
// reset, read when it happens (ResourceMonitoringCluster.cpp:372-382).
func (s *Server) MatterTimeChanged() {}

// RequiresMatterTime is false: without a time ResetCondition leaves
// LastChangedTime as it was, as connectedhomeip does when GetClock_RealTimeMS
// fails (ResourceMonitoringCluster.cpp:376-381).
func (s *Server) RequiresMatterTime() bool { return false }

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] Server wraps, whose lifecycle a type assertion on Server
// would not otherwise find.
func (s *Server) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] Server wraps, so its quieter attributes' timers end
// with the server.
func (s *Server) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
