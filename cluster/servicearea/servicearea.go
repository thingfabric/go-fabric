// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/service-area/ServiceAreaServer.ts (matter.js) — pin lifts are followed function by function.

// Package servicearea contains the Matter ServiceArea cluster server
// (0x0150): the areas a robotic vacuum cleaner (or any device that serves
// areas) knows, the maps they lie on, which of them a controller selected,
// where the device is now and how far it got.
//
// The cluster's identity is its generated definition
// (cluster/spec/servicearea, ADR 0013): ids, revision, the structs and
// their codecs, the enums, the feature-dependent attribute list, the
// privileges and the write answers. The rules are those of matter.js
// packages/node/src/behaviors/service-area/ServiceAreaServer.ts
// (ServiceAreaBaseServer) in a hand-written server, the way
// cluster/opstate has OperationalStateServer's: the server holds the
// state, and every setter enforces what that server's reactors enforce —
//
//   - SupportedMaps: MapID and Name unique (#assertSupportedMaps, ServiceAreaServer.ts:75-92);
//   - SupportedAreas: AreaID unique; an area has LocationInfo or
//     LandmarkInfo, and a LocationInfo without a LandmarkInfo beside it
//     is not empty; no two areas of one
//     map with equal AreaInfo; with SupportedMaps non-empty no area has a
//     null MapID, otherwise every area has (#assertSupportedAreas
//     :94-147);
//   - SelectedAreas: supported and unique (#assertSelectedAreas :149-160);
//   - CurrentArea: null or supported; null makes EstimatedEndTime null
//     (#assertCurrentArea :162-172, initialize :53-56);
//   - Progress: AreaIDs unique and supported (#assertProgress :174-185).
//
// A setter that breaks one of these returns an error wrapping
// [ErrInvalidState] and changes nothing, where matter.js throws a
// ValidationError. Each value is also held to the definition's own type
// and constraint (list lengths, string lengths).
//
// SelectAreas answers as matter.js's selectAreas does
// (ServiceAreaServer.ts:196-213): every requested area must be supported
// (UnsupportedArea otherwise, assertSelectServiceArea :215-236), duplicates
// are dropped, and on Success SelectedAreas becomes the selection and — with
// Progress served and a non-empty selection — Progress lists every selected
// area as Pending. The device-side decision matter.js leaves to the
// assertSelectServiceArea extension point (InvalidInMode, InvalidSet) is the
// host's [sa.Selector], asked after the default checks passed, as matter.js's
// own CHIP test device does
// (support/chip-testing/src/cluster/TestServiceAreaServer.ts selectAreas).
//
// SkipArea is optional ("[CurrentArea | Progress]"); matter.js implements
// only its default validation (assertSkipServiceArea,
// ServiceAreaServer.ts:238-255: InvalidAreaList with nothing selected,
// InvalidSkippedArea for an area not selected) and leaves the rest to the
// device, here the host's [sa.Skipper].
//
// EstimatedEndTime has quality Q; its reports follow the shouldEmit matter.js
// installs (initialize, ServiceAreaServer.ts:57-71): a decrease and a change
// from or to 0 or null go out at once, the others through the quiet throttle
// ([cluster.Quieter]).
package servicearea

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/moved"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// DeviceTypeRoboticVacuumCleaner offers ServiceArea (optional) —
// robotic-vacuum-cleaner.element.ts.
const DeviceTypeRoboticVacuumCleaner datatype.DeviceTypeID = 0x0074

// Config carries the construction parameters.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features: any of SELRUN, PROG, MAPS.
	Features sa.Feature
	// Selector decides SelectAreas; required.
	Selector sa.Selector
	// Skipper, optional, accepts SkipArea; it needs CurrentArea served or
	// PROG ("[CurrentArea | Progress]").
	Skipper sa.Skipper

	// SupportedAreas, SupportedMaps (MAPS), SelectedAreas and Progress
	// (PROG) are the initial state.
	SupportedAreas []sa.AreaStruct
	SupportedMaps  []sa.MapStruct
	SelectedAreas  []uint32
	Progress       []sa.ProgressStruct

	// CurrentArea serves the optional CurrentArea attribute; its initial
	// value is InitialCurrentArea (nil: null).
	CurrentArea        bool
	InitialCurrentArea *uint32
	// EstimatedEndTime serves the optional EstimatedEndTime attribute
	// ("[CurrentArea]"); it starts null.
	EstimatedEndTime bool

	// Clock paces the EstimatedEndTime quieter; nil is [clock.System].
	Clock clock.Clock
}

// Errors.
var (
	// ErrNoSelector: Config.Selector is required.
	ErrNoSelector = errors.New("servicearea: a Selector is required")
	// ErrConfig: an optional element is declared without what its
	// conformance needs.
	ErrConfig = errors.New("servicearea: element not allowed by its conformance")
	// ErrInvalidState: a value that breaks one of matter.js's rules or the
	// definition's constraints.
	ErrInvalidState = errors.New("servicearea: value outside the cluster's rules")
)

// Server implements [contract.ClusterServer] for ServiceArea. The lists,
// globals and privileges are the embedded [specserver.Elements]'s.
type Server struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Elements
	cluster.AttributeChanges
	// held routes MatterInvoke through [specserver.InvokeHeld] — the request
	// admitted and the response checked with the server's attributes, a
	// host handler ([Server.Handle]) ahead of the server's own logic; events
	// and veto are the server's.
	held   specserver.SelfHeld
	events specserver.Events
	veto   specserver.WriteVeto
	// op serialises the server's own SelectAreas and SkipArea from the
	// check to the store, so the stored selection is the one the
	// Selector took last. The host setters do not take it, so a Selector or
	// Skipper may call them. A one-slot channel, so that a waiter is
	// durably blocked for a testing/synctest bubble.
	op chan struct{}

	embedded contract.DataVersionTracker
	selector sa.Selector
	skipper  sa.Skipper
	quiet    *cluster.Quieter

	// mu guards areas, current, endOrigin, endTime, maps, progress and
	// selected.
	mu       sync.Mutex
	areas    []sa.AreaStruct
	maps     []sa.MapStruct
	selected []uint32
	current  *uint32
	endTime  *uint32
	progress []sa.ProgressStruct
	// endOrigin is the origin of endTime.
	endOrigin contract.Origin
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.Lifecycle               = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
)

// New builds a ServiceArea server and holds its initial state to the rules,
// in the order matter.js's initialize checks them
// (ServiceAreaServer.ts:37-52).
func New(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "servicearea.Config"); err != nil {
		return nil, err
	}
	if cfg.Selector == nil {
		return nil, ErrNoSelector
	}
	opts := specserver.Selection{Features: uint32(cfg.Features)}
	if cfg.CurrentArea {
		opts.Attributes = append(opts.Attributes, sa.AttrCurrentArea)
	}
	if cfg.EstimatedEndTime {
		// "[CurrentArea]": optional, and only next to CurrentArea.
		if !cfg.CurrentArea {
			return nil, fmt.Errorf("%w: EstimatedEndTime needs CurrentArea", ErrConfig)
		}
		opts.Attributes = append(opts.Attributes, sa.AttrEstimatedEndTime)
	}
	if cfg.Skipper != nil {
		// "[CurrentArea | Progress]".
		if !cfg.CurrentArea && cfg.Features&sa.FeatureProgressReporting == 0 {
			return nil, fmt.Errorf("%w: SkipArea needs CurrentArea or Progress", ErrConfig)
		}
		opts.Commands = []datatype.CommandID{sa.CmdSkipArea}
	}
	if cfg.InitialCurrentArea != nil && !cfg.CurrentArea {
		return nil, fmt.Errorf("%w: InitialCurrentArea without CurrentArea", ErrConfig)
	}
	s := &Server{profile: cfg.Version, selector: cfg.Selector, skipper: cfg.Skipper, op: make(chan struct{}, 1)}
	srv, err := newHeld(sa.Definition(cfg.Version), opts, s.localRead, s.invoke)
	if err != nil {
		return nil, fmt.Errorf("servicearea: %w", err)
	}
	s.Elements, s.held = srv.Elements, specserver.NewSelfHeld(srv)
	s.quiet = &cluster.Quieter{Report: s.reportEndTime, Clock: cfg.Clock}
	if len(cfg.SupportedMaps) > 0 && !s.Serves(sa.AttrSupportedMaps) {
		return nil, fmt.Errorf("%w: SupportedMaps without MAPS", ErrConfig)
	}
	if len(cfg.Progress) > 0 && !s.Serves(sa.AttrProgress) {
		return nil, fmt.Errorf("%w: Progress without PROG", ErrConfig)
	}
	// The rules read the maps and areas the server holds, as matter.js's
	// read this.state; the checks run in initialize's order.
	s.maps, s.areas = slices.Clone(cfg.SupportedMaps), slices.Clone(cfg.SupportedAreas)
	for _, check := range []func() error{
		func() error { return s.checkAreas(cfg.SupportedAreas) },
		func() error { return s.checkMaps(cfg.SupportedMaps) },
		func() error { return s.checkSelected(cfg.SelectedAreas) },
		func() error { return s.checkCurrent(cfg.InitialCurrentArea) },
		func() error { return s.checkProgress(cfg.Progress) },
	} {
		if err := check(); err != nil {
			return nil, err
		}
	}
	s.selected = slices.Clone(cfg.SelectedAreas)
	s.current = clonePtr(cfg.InitialCurrentArea)
	s.progress = deepcopy.Each(cfg.Progress)
	return s, nil
}

// localRead is the server's read as a local actor's, under the reading
// operation's ctx: the held server's request and response checks resolve
// against it.
func (s *Server) localRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), attrID)
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidState}, args...)...)
}

// checkValue holds a value to the definition's type and constraint.
func (s *Server) checkValue(attrID datatype.AttributeID, v any) error {
	if _, err := s.CheckValue(attrID, v, nil); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidState, err)
	}
	return nil
}

// checkMaps is matter.js #assertSupportedMaps (ServiceAreaServer.ts:75-92).
func (s *Server) checkMaps(maps []sa.MapStruct) error {
	if err := s.checkValue(sa.AttrSupportedMaps, spec.List[sa.MapStruct](maps)); err != nil {
		return err
	}
	ids := map[uint32]bool{}
	names := map[string]bool{}
	for _, m := range maps {
		if ids[m.MapId] {
			return invalid("MapID %d is not unique", m.MapId)
		}
		if names[m.Name] {
			return invalid("MapName %q is not unique", m.Name)
		}
		ids[m.MapId], names[m.Name] = true, true
	}
	return nil
}

// checkAreas is matter.js #assertSupportedAreas
// (ServiceAreaServer.ts:94-147), against the maps the server holds.
func (s *Server) checkAreas(areas []sa.AreaStruct) error {
	if err := s.checkValue(sa.AttrSupportedAreas, spec.List[sa.AreaStruct](areas)); err != nil {
		return err
	}
	if len(areas) == 0 {
		return nil
	}
	ids := map[uint32]bool{}
	for _, a := range areas {
		if ids[a.AreaId] {
			return invalid("AreaID %d is not unique", a.AreaId)
		}
		loc, land := a.AreaInfo.LocationInfo, a.AreaInfo.LandmarkInfo
		if loc.Null && land.Null {
			return invalid("area %d has neither LocationInfo nor LandmarkInfo", a.AreaId)
		}
		if !loc.Null && loc.Value.LocationName == "" && loc.Value.FloorNumber.Null && loc.Value.AreaType.Null && land.Null {
			return invalid("the LocationInfo of area %d is empty", a.AreaId)
		}
		ids[a.AreaId] = true
	}
	nullMap, mapIDs := false, map[uint32]bool{}
	for i, a := range areas {
		if a.MapId.Null {
			nullMap = true
		} else {
			mapIDs[a.MapId.Value] = true
		}
		for _, other := range areas[i+1:] {
			if !sameMap(a.MapId, other.MapId) {
				continue
			}
			if sameAreaInfo(a.AreaInfo, other.AreaInfo) {
				return invalid("areas %d and %d have the same AreaInfo", a.AreaId, other.AreaId)
			}
		}
	}
	distinct := len(mapIDs)
	if nullMap {
		distinct++
	}
	if len(s.maps) > 0 {
		if nullMap {
			return invalid("an area without a MapID beside SupportedMaps")
		}
		// Each MapID names a SupportedMaps entry, as connectedhomeip
		// requires (Application Cluster §1.17.5.4.2,
		// ServiceAreaCluster.cpp:506-512 at 043d5633); matter.js judges null or
		// not null only (ServiceAreaServer.ts:137-143 at 2fc8945be).
		for _, a := range areas {
			if !s.mapHeld(a.MapId.Value) {
				return invalid("area %d is on map %d, which SupportedMaps lacks", a.AreaId, a.MapId.Value)
			}
		}
	} else if !nullMap || distinct > 1 {
		return invalid("an area with a MapID, but SupportedMaps is empty")
	}
	return nil
}

// mapHeld reports whether id is a SupportedMaps entry.
func (s *Server) mapHeld(id uint32) bool {
	return slices.ContainsFunc(s.maps, func(m sa.MapStruct) bool { return m.MapId == id })
}

// sameMap is matter.js's `otherArea.mapId !== mapId` negated: null equals
// null.
func sameMap(a, b spec.Nullable[uint32]) bool {
	if a.Null || b.Null {
		return a.Null == b.Null
	}
	return a.Value == b.Value
}

// sameAreaInfo is matter.js's isDeepEqual of two AreaInfo values: a null
// field equals only a null field.
func sameAreaInfo(a, b sa.AreaInfoStruct) bool {
	if a.LocationInfo.Null != b.LocationInfo.Null || a.LandmarkInfo.Null != b.LandmarkInfo.Null {
		return false
	}
	if !a.LocationInfo.Null {
		x, y := a.LocationInfo.Value, b.LocationInfo.Value
		if x.LocationName != y.LocationName || !sameNullable(x.FloorNumber, y.FloorNumber) || !sameNullable(x.AreaType, y.AreaType) {
			return false
		}
	}
	if !a.LandmarkInfo.Null {
		x, y := a.LandmarkInfo.Value, b.LandmarkInfo.Value
		if x.LandmarkTag != y.LandmarkTag || !sameNullable(x.RelativePositionTag, y.RelativePositionTag) {
			return false
		}
	}
	return true
}

func sameNullable[T comparable](a, b spec.Nullable[T]) bool {
	if a.Null || b.Null {
		return a.Null == b.Null
	}
	return a.Value == b.Value
}

// supported reports whether id is a SupportedAreas entry.
func (s *Server) supported(id uint32) bool {
	return slices.ContainsFunc(s.areas, func(a sa.AreaStruct) bool { return a.AreaId == id })
}

// checkSelected is matter.js #assertSelectedAreas
// (ServiceAreaServer.ts:149-160). SelectedAreas is a list[uint32] without a
// length constraint ("desc"): the definition adds nothing to check.
func (s *Server) checkSelected(ids []uint32) error {
	seen := map[uint32]bool{}
	for _, id := range ids {
		if !s.supported(id) {
			return invalid("SupportedAreas has no AreaID %d", id)
		}
		if seen[id] {
			return invalid("AreaID %d is not unique", id)
		}
		seen[id] = true
	}
	return nil
}

// checkCurrent is matter.js #assertCurrentArea
// (ServiceAreaServer.ts:162-172), less the EstimatedEndTime reset the setter
// applies.
func (s *Server) checkCurrent(id *uint32) error {
	if id != nil && !s.supported(*id) {
		return invalid("SupportedAreas has no AreaID %d", *id)
	}
	return nil
}

// checkProgress is matter.js #assertProgress (ServiceAreaServer.ts:174-185).
func (s *Server) checkProgress(progress []sa.ProgressStruct) error {
	if err := s.checkValue(sa.AttrProgress, spec.List[sa.ProgressStruct](progress)); err != nil {
		return err
	}
	seen := map[uint32]bool{}
	for _, p := range progress {
		if seen[p.AreaId] {
			return invalid("AreaID %d is not unique", p.AreaId)
		}
		seen[p.AreaId] = true
		if !s.supported(p.AreaId) {
			return invalid("SupportedAreas has no AreaID %d", p.AreaId)
		}
	}
	return nil
}

func (s *Server) tracker() *contract.DataVersionTracker {
	return &s.embedded
}

// changed bumps the data version and reports attrIDs, made by origin. Inside
// a host set (tx collects, internal/changetx) the version advances once, and
// the listeners are told once, when the set closes tx; nil outside one. The
// listeners see ctx, without the command it may have been handed out for.
func (s *Server) changed(ctx context.Context, origin contract.Origin, tx *changetx.Tx, attrIDs ...datatype.AttributeID) {
	if len(attrIDs) == 0 {
		return
	}
	tx = changetx.Or(tx, &s.AttributeChanges)
	tx.Before(s, s.bump)
	tx.NotifyFrom(hostcall.PastCommand(ctx), origin, attrIDs...)
}

// bump advances the data version once.
func (s *Server) bump() { s.tracker().Bump() }

// reportEndTime is the wire report of EstimatedEndTime when its throttle
// emits: the report listeners are told, of the origin of the change the
// report is of. The data version advanced, and the change listeners were
// told, when the change happened ([Server.SetEstimatedEndTime]):
// EstimatedEndTime is ordinary state in matter.js, whose commit advances the
// version (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673
// at 2fc8945be). ctx is the reported change's ([cluster.Quieter.Report]).
func (s *Server) reportEndTime(ctx context.Context) {
	s.mu.Lock()
	origin := s.endOrigin
	s.mu.Unlock()
	s.ReportFrom(ctx, origin, sa.AttrEstimatedEndTime)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// The description's Reportable lists the attributes whose change is reported at once:
// every served one but EstimatedEndTime, whose quality is Q and whose
// reports go through the quiet throttle.
func (s *Server) describeReportable() []datatype.AttributeID {
	out := make([]datatype.AttributeID, 0, 6)
	for _, id := range s.Elements.MatterDescribe().Attributes {
		if id != sa.AttrEstimatedEndTime {
			out = append(out, id)
		}
	}
	return out
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the attributes whose change is reported at once:
// every served one but EstimatedEndTime, whose quality is Q and whose
// reports go through the quiet throttle.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.Elements.MatterDescribe()
	d.Reportable = s.describeReportable()
	return d
}

// MatterRead resolves an attribute.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.Serves(attrID) {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch attrID {
	case sa.AttrSupportedAreas:
		return spec.List[sa.AreaStruct](slices.Clone(s.areas)), true
	case sa.AttrSupportedMaps:
		return spec.List[sa.MapStruct](slices.Clone(s.maps)), true
	case sa.AttrSelectedAreas:
		return append([]uint32{}, s.selected...), true
	case sa.AttrCurrentArea:
		return nullable(s.current), true
	case sa.AttrEstimatedEndTime:
		return nullable(s.endTime), true
	}
	// Progress, the last attribute Serves admits.
	return spec.List[sa.ProgressStruct](deepcopy.Each(s.progress)), true
}

// nullable is a nullable uint32 in its read form: nil for null.
func nullable(p *uint32) any {
	if p == nil {
		return nil
	}
	return *p
}

// MatterWrite refuses every write: every attribute is read-only, and the
// definition answers each with its status.
func (s *Server) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := s.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	if err := s.veto.Check(ctx, attrID, spec.Stored(sa.Definition(s.profile).Attribute(attrID).Type, v)); err != nil {
		return nil, err
	}
	return nil, nil
}

// MatterInvoke carries out SelectAreas and SkipArea; a host handler
// registered with [Server.Handle] takes the command instead. What the
// device sets on the server with the context it gets here is the command's
// change; a set with another context is the host's own, also while the
// command runs.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("servicearea: command 0x%02X is not supported", cmdID)
	}
	ctx, end := hostcall.ForCommand(ctx, s)
	defer end()
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// invoke is the server's own SelectAreas and SkipArea, which
// [specserver.InvokeHeld] runs when the host registered no handler.
func (s *Server) invoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	s.op <- struct{}{}
	defer func() { <-s.op }()
	if cmdID == sa.CmdSelectAreas {
		req, ok := request[sa.SelectAreasRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "servicearea: SelectAreas fields %T", fields)
		}
		return s.selectAreas(ctx, req.NewAreas)
	}
	// SkipArea, the other command Accepts admits.
	req, ok := request[sa.SkipAreaRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "servicearea: SkipArea fields %T", fields)
	}
	return s.skipArea(ctx, req.SkippedArea)
}

// request takes a generated request by value or by pointer.
func request[T any](fields any) (T, bool) {
	switch f := fields.(type) {
	case *T:
		if f != nil {
			return *f, true
		}
	case T:
		return f, true
	}
	var zero T
	return zero, false
}

// selectAreas is matter.js's selectAreas (ServiceAreaServer.ts:196-213) with
// assertSelectServiceArea (:215-236) and the host's decision.
func (s *Server) selectAreas(ctx context.Context, newAreas []uint32) (any, error) {
	s.mu.Lock()
	var validated []uint32
	for _, id := range newAreas {
		if !s.supported(id) {
			s.mu.Unlock()
			return sa.SelectAreasResponse{
				Status:     sa.SelectAreasStatusUnsupportedArea,
				StatusText: fmt.Sprintf("SupportedAreas has no AreaID %d", id),
			}, nil
		}
		if !slices.Contains(validated, id) {
			validated = append(validated, id)
		}
	}
	s.mu.Unlock()
	status, text, err := s.selector.SelectAreas(ctx, slices.Clone(validated))
	if err != nil {
		return nil, fmt.Errorf("servicearea: SelectAreas: %w", err)
	}
	if status != sa.SelectAreasStatusSuccess {
		return sa.SelectAreasResponse{Status: status, StatusText: text}, nil
	}
	s.mu.Lock()
	// The host's setters take no command lock: re-check the selection on
	// the areas as they are after the port, so a selection never names an
	// area the host removed meanwhile.
	for _, id := range validated {
		if !s.supported(id) {
			s.mu.Unlock()
			return sa.SelectAreasResponse{
				Status:     sa.SelectAreasStatusUnsupportedArea,
				StatusText: fmt.Sprintf("AreaID %d left SupportedAreas while the device took the selection", id),
			}, nil
		}
	}
	before := s.observedLocked()
	s.selected = validated
	if s.Serves(sa.AttrProgress) && len(validated) > 0 {
		progress := make([]sa.ProgressStruct, 0, len(validated))
		for _, id := range validated {
			progress = append(progress, sa.ProgressStruct{AreaId: id, Status: sa.OperationalStatusPending})
		}
		s.progress = progress
	}
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.changed(ctx, contract.OriginCommand, nil, changed...)
	return sa.SelectAreasResponse{Status: sa.SelectAreasStatusSuccess, StatusText: text}, nil
}

// skipArea is matter.js's assertSkipServiceArea
// (ServiceAreaServer.ts:238-255), then the host's Skipper.
func (s *Server) skipArea(ctx context.Context, area uint32) (any, error) {
	s.mu.Lock()
	none, selected := len(s.selected) == 0, slices.Contains(s.selected, area)
	s.mu.Unlock()
	switch {
	case none:
		return sa.SkipAreaResponse{Status: sa.SkipAreaStatusInvalidAreaList}, nil
	case !selected:
		return sa.SkipAreaResponse{
			Status:     sa.SkipAreaStatusInvalidSkippedArea,
			StatusText: fmt.Sprintf("SelectedAreas has no AreaID %d", area),
		}, nil
	}
	status, text, err := s.skipper.SkipArea(ctx, area)
	if err != nil {
		return nil, fmt.Errorf("servicearea: SkipArea: %w", err)
	}
	return sa.SkipAreaResponse{Status: status, StatusText: text}, nil
}

// SetSupportedAreas records the device's area list; it is refused when it
// breaks #assertSupportedAreas.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) SetSupportedAreas(ctx context.Context, areas []sa.AreaStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	s.mu.Lock()
	if err := s.checkAreas(areas); err != nil {
		s.mu.Unlock()
		return err
	}
	before := s.observedLocked()
	s.areas = slices.Clone(areas)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.changed(ctx, origin, nil, changed...)
	return nil
}

// SetSupportedMaps records the device's map list (MAPS); it is refused
// when it breaks #assertSupportedMaps. Every area on a map the new list no
// longer holds is removed with it — and every area when the new list
// empties a list that was not empty (an empty list set on an empty one
// keeps the areas, as chip clears them only when the maps were not
// already empty) — with what follows an area's removal (SelectedAreas, CurrentArea,
// Progress), in one report, as connectedhomeip's ClearSupportedMaps and
// RemoveSupportedMap take the areas along
// (ServiceAreaCluster.cpp:944-947, :964-998 at 043d5633; chip has no
// whole-list setter): every area keeps naming a SupportedMaps entry. The removed
// areas are lost without an error; a host that moves to other maps sets the maps,
// then the areas.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) SetSupportedMaps(ctx context.Context, maps []sa.MapStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	if !s.Serves(sa.AttrSupportedMaps) {
		return fmt.Errorf("%w: SupportedMaps needs MAPS", ErrConfig)
	}
	s.mu.Lock()
	if err := s.checkMaps(maps); err != nil {
		s.mu.Unlock()
		return err
	}
	var gone []uint32
	for _, a := range s.areas {
		if len(maps) == 0 && len(s.maps) > 0 || !a.MapId.Null && !slices.ContainsFunc(maps, func(m sa.MapStruct) bool { return m.MapId == a.MapId.Value }) {
			gone = append(gone, a.AreaId)
		}
	}
	before := s.observedLocked()
	for _, id := range gone {
		s.removeAreaLocked(id)
	}
	s.maps = slices.Clone(maps)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.report(ctx, origin, changed)
	return nil
}

// SetSelectedAreas records a selection the device made; it is refused
// when it breaks #assertSelectedAreas.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) SetSelectedAreas(ctx context.Context, ids []uint32) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	s.mu.Lock()
	if err := s.checkSelected(ids); err != nil {
		s.mu.Unlock()
		return err
	}
	before := s.observedLocked()
	s.selected = slices.Clone(ids)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.changed(ctx, origin, nil, changed...)
	return nil
}

// SetCurrentArea records where the device is; nil is null, which also
// makes EstimatedEndTime null (#assertCurrentArea).
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) SetCurrentArea(ctx context.Context, id *uint32) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	if !s.Serves(sa.AttrCurrentArea) {
		return fmt.Errorf("%w: CurrentArea is not served", ErrConfig)
	}
	s.mu.Lock()
	if err := s.checkCurrent(id); err != nil {
		s.mu.Unlock()
		return err
	}
	before := s.observedLocked()
	s.current = clonePtr(id)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.changed(ctx, origin, nil, changed...)
	if id == nil && s.Serves(sa.AttrEstimatedEndTime) {
		return s.setEstimatedEndTime(ctx, origin, nil, nil)
	}
	return nil
}

// SetEstimatedEndTime records when the device expects to finish the
// current area, in seconds since the Unix epoch; nil is null. The data
// version advances and the change listeners (the host's OnChanged) see the
// change at once; on the wire it
// is reported per matter.js's shouldEmit: at once to or from null or 0 or
// when it decreases, otherwise through the quiet throttle.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable. A report the throttle defers goes out under it as
// well.
func (s *Server) SetEstimatedEndTime(ctx context.Context, t *uint32) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	return s.setEstimatedEndTime(ctx, origin, nil, t)
}

// setEstimatedEndTime is [Server.SetEstimatedEndTime] as a part of the
// host set tx collects (internal/changetx); nil outside one.
func (s *Server) setEstimatedEndTime(ctx context.Context, origin contract.Origin, tx *changetx.Tx, t *uint32) error {
	if !s.Serves(sa.AttrEstimatedEndTime) {
		return fmt.Errorf("%w: EstimatedEndTime is not served", ErrConfig)
	}
	s.mu.Lock()
	old := s.endTime
	if (old == nil) == (t == nil) && (old == nil || *old == *t) {
		s.mu.Unlock()
		return nil
	}
	s.endTime, s.endOrigin = clonePtr(t), origin
	s.mu.Unlock()
	now := old == nil || *old == 0 || t == nil || *t == 0 || *t < *old
	tx = changetx.Or(tx, &s.AttributeChanges)
	tx.Before(s, s.bump)
	tx.ChangedFrom(ctx, origin, sa.AttrEstimatedEndTime)
	// Quieter reports at once for a change from or to null; "now" covers
	// 0 and a decrease as well.
	tx.After(func() { s.quiet.Changed(ctx, now, t == nil) })
	return nil
}

// SetProgress records the device's progress (PROG); it is refused when it
// breaks #assertProgress.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) SetProgress(ctx context.Context, progress []sa.ProgressStruct) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	if !s.Serves(sa.AttrProgress) {
		return fmt.Errorf("%w: Progress needs PROG", ErrConfig)
	}
	s.mu.Lock()
	if err := s.checkProgress(progress); err != nil {
		s.mu.Unlock()
		return err
	}
	before := s.observedLocked()
	s.progress = deepcopy.Each(progress)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.changed(ctx, origin, nil, changed...)
	return nil
}

// RemoveSupportedAreasEntry removes an area and everything that names it: it
// leaves SelectedAreas and Progress, and CurrentArea becomes null when it was
// the area — matter.js removeSupportedAreasEntry
// (ServiceAreaServer.ts:257-270).
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) RemoveSupportedAreasEntry(ctx context.Context, areaID uint32) {
	ctx, origin := changetx.EnterHost(ctx, s)
	s.mu.Lock()
	if len(s.areas) == 0 {
		s.mu.Unlock()
		return
	}
	before := s.observedLocked()
	s.removeAreaLocked(areaID)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.report(ctx, origin, changed)
}

// observedLocked is what the server reports a change of at once. Caller
// holds s.mu; every setter replaces a list, none writes into one.
func (s *Server) observedLocked() moved.State {
	return moved.State{
		{ID: sa.AttrSupportedAreas, V: s.areas},
		{ID: sa.AttrSupportedMaps, V: s.maps},
		{ID: sa.AttrSelectedAreas, V: s.selected},
		{ID: sa.AttrCurrentArea, V: s.current},
		{ID: sa.AttrProgress, V: s.progress},
	}
}

func (s *Server) removeAreaLocked(areaID uint32) {
	s.selected = slices.DeleteFunc(slices.Clone(s.selected), func(id uint32) bool { return id == areaID })
	if s.current != nil && *s.current == areaID {
		s.current = nil
	}
	if s.Serves(sa.AttrProgress) {
		s.progress = slices.DeleteFunc(slices.Clone(s.progress), func(p sa.ProgressStruct) bool { return p.AreaId == areaID })
	}
	s.areas = slices.DeleteFunc(slices.Clone(s.areas), func(a sa.AreaStruct) bool { return a.AreaId == areaID })
}

// report sends one report for the attributes a removal touched, and the
// EstimatedEndTime reset a null CurrentArea brings, under ctx.
func (s *Server) report(ctx context.Context, origin contract.Origin, changed []datatype.AttributeID) {
	s.changed(ctx, origin, nil, changed...)
	if slices.Contains(changed, sa.AttrCurrentArea) && s.Serves(sa.AttrEstimatedEndTime) {
		_ = s.setEstimatedEndTime(ctx, origin, nil, nil) // served: checked above
	}
}

// RemoveSupportedMapsEntry removes a map and every area that lies on it,
// as connectedhomeip's RemoveSupportedMap collects every area on the
// removed map (ServiceAreaCluster.cpp:970-995 at 043d5633), so no area
// names a map that is gone. matter.js removes the first one only
// (removeSupportedMapsEntry, ServiceAreaServer.ts:276-289 at 2fc8945be).
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The call is not
// abortable.
func (s *Server) RemoveSupportedMapsEntry(ctx context.Context, mapID uint32) {
	ctx, origin := changetx.EnterHost(ctx, s)
	s.mu.Lock()
	idx := slices.IndexFunc(s.maps, func(m sa.MapStruct) bool { return m.MapId == mapID })
	if idx < 0 {
		s.mu.Unlock()
		return
	}
	var onMap []uint32
	for _, a := range s.areas {
		if !a.MapId.Null && a.MapId.Value == mapID {
			onMap = append(onMap, a.AreaId)
		}
	}
	before := s.observedLocked()
	for _, id := range onMap {
		s.removeAreaLocked(id)
	}
	s.maps = slices.Delete(slices.Clone(s.maps), idx, idx+1)
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.report(ctx, origin, changed)
}

// The host methods the typed server's Host returns.
var _ sa.Host = (*Server)(nil)

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops, and it disarms the
// EstimatedEndTime throttle's deferred report ([cluster.Quieter.Stop]), the
// one timer the server runs, so it does not report after the bridge let
// the server go. matter.js stops a behaviour's timers on dispose
// (SwitchServer.ts:379-384 at 2fc8945be is the pattern).
func (s *Server) MatterClose(ctx context.Context) error {
	s.quiet.Stop()
	return nil
}

// MatterStart implements [contract.Lifecycle]: Server arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*Server) MatterStart(context.Context) error { return nil }
