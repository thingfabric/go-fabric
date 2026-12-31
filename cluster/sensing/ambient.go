// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/ambient-context-sensing-server/AmbientContextSensingCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package sensing

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	def "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/ambient-context-sensing-server/AmbientContextSensingCluster.cpp: the checks and the event history.

// chip's defaults and bounds (AmbientContextSensingDelegate.h:30-46).
const (
	// DefaultSimultaneousDetectionLimit, DefaultCountThreshold and the
	// hold-time defaults are chip's vendor defaults
	// (AmbientContextSensingDelegate.h:30-34).
	DefaultSimultaneousDetectionLimit uint8  = 5
	DefaultCountThreshold             uint16 = 5
	DefaultHoldTimeMin                uint16 = 10
	DefaultHoldTimeMax                uint16 = 300
	DefaultHoldTimeDefault            uint16 = 50

	maxACSensed                   = 2
	maxACTypeSupported            = 50
	maxSimultaneousDetectionLimit = 10
	minObjectCount                = 1
	maxSemanticTagLabelLength     = 64
	maxPredictedACType            = 100
	maxPredictedActivity          = 20
	minCrowdCount                 = 1
	maxCrowdCount                 = 254
)

// The tag counts of chip's namespace tables
// (AmbientContextSensingCluster.cpp:703-727): a tag beyond them counts as
// Unknown (tag 0) in the duplicate check, as TagToIndex returns 0 for a tag
// it does not find (:730-743).
var namespaceTagCount = map[def.Namespace]uint8{
	def.NamespaceIdentifiedObject:        13,
	def.NamespaceIdentifiedSound:         22,
	def.NamespaceIdentifiedHumanActivity: 10,
}

// Errors of the host's inputs.
var (
	// ErrAmbientContextConfig reports a configuration the cluster's model
	// refuses.
	ErrAmbientContextConfig = errors.New("sensing: AmbientContextSensing configuration outside the cluster's model")
	// ErrNotSupported is chip's CHIP_ERROR_INCORRECT_STATE: an input the
	// feature selection or the supported list does not cover.
	ErrNotSupported = errors.New("sensing: not supported by the AmbientContextSensing selection")
)

// AmbientContextConfig carries the construction parameters of an
// [AmbientContext]; the attribute-named fields are the values the host
// persisted or fixed (the declaration's Initial).
type AmbientContextConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap: at least one of HA, OC, OI and AUD.
	// chip takes its SensorFusion alone too
	// (AmbientContextSensingCluster.cpp:52-54), which the model lacks.
	Features def.Feature
	// ServeObjectCount serves the optional ObjectCount attribute (OC & OI;
	// chip's OptionalAttributeSet, AmbientContextSensingCluster.h:76).
	ServeObjectCount bool
	// HoldTimeLimits is fixed; nil is chip's {10, 300, 50}
	// (AmbientContextSensingCluster.h:68-72). It is sanitised as chip's
	// SetHoldTimeLimits does (AmbientContextSensingCluster.cpp:458-486).
	HoldTimeLimits *def.HoldTimeLimitsStruct
	// HoldTime is the value the host persisted; nil starts at
	// HoldTimeLimits.HoldTimeDefault, and so does a value outside the limits:
	// chip keeps its start value when SetHoldTime refuses the stored one
	// (Startup, AmbientContextSensingCluster.cpp:74-85; SetHoldTime,
	// :440-443). chip's start value is
	// a configured hold time held to the limits (:56); here it is
	// HoldTimeDefault.
	HoldTime *uint16
	// ObjectCountConfig is the value the host persisted (OC & OI); nil is
	// chip's {IdentifiedObject, Unknown, threshold 5}
	// (AmbientContextSensingCluster.h:60-66).
	ObjectCountConfig *def.ObjectCountConfigStruct
	// SimultaneousDetectionLimit is fixed; zero is chip's 5
	// (AmbientContextSensingCluster.h:153).
	SimultaneousDetectionLimit uint8
	// AmbientContextTypeSupported is the supported list, checked as
	// [AmbientContext.SetAttributes] checks it; nil starts empty, as chip
	// does until SetAmbientContextTypeSupported.
	AmbientContextTypeSupported []def.Semtag
	// Clock is the device's clock: the hold-time expiry and the event
	// timestamps; nil is the system clock.
	Clock clock.Clock
}

// detection is one entry of chip's mAmbientContextTypeList
// (AmbientContextSensed, AmbientContextSensingDelegate.h:48-56).
type detection struct {
	info       def.AmbientContextTypeStruct
	start, end time.Time
	startEpoch uint64 // posix-ms
}

// acState is the server's state; mutations work on a copy and commit it
// whole.
type acState struct {
	supported  []def.Semtag
	detections []detection // the newest first, as chip's PushFront
	predicted  []def.PredictedActivityStruct
	sdl        uint8
	holdTime   uint16
	limits     [3]uint16 // min, max, default
	occ        def.ObjectCountConfigStruct
	count      uint16
	countStart time.Time
	countEnd   time.Time
	countEpoch uint64
	// The detection attributes (UpdateDetectionAttributes).
	human, object, audio, reached bool
}

// clone is a deep copy of st: every list, pointer and nested value is the
// copy's own, each generated value copied by its generated Clone, so a
// mutation that works on the copy and is not committed leaves st as it
// was.
func (st acState) clone() acState {
	st.supported = deepcopy.Each(st.supported)
	if st.detections != nil {
		ds := make([]detection, len(st.detections))
		for i, d := range st.detections {
			d.info = d.info.Clone()
			ds[i] = d
		}
		st.detections = ds
	}
	st.predicted = deepcopy.Each(st.predicted)
	st.occ = st.occ.Clone()
	return st
}

// event is an event a mutation emits once it is committed.
type event struct {
	id   datatype.EventID
	data any
}

// AmbientContext implements [contract.ClusterServer] for
// AmbientContextSensing: the detections with their hold time on the device's
// clock, the detection attributes derived from them, the object count against
// its threshold, the supported list and the predicted activity — chip's
// AmbientContextSensingCluster.cpp. HoldTime and ObjectCountConfig accept a
// controller's write.
type AmbientContext struct {
	*specserver.Elements
	specserver.SelfHeld

	srv   *specserver.Server
	clock clock.Clock
	boot  time.Time // the systime epoch of EventStartTimeSys

	// mu guards endpoint, st, timer and gen.
	mu       sync.Mutex
	endpoint datatype.EndpointNumber
	st       acState
	timer    clock.Timer
	gen      uint64
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*AmbientContext)(nil)
	_ contract.Lifecycle               = (*AmbientContext)(nil)
	_ contract.ClusterDataVersion      = (*AmbientContext)(nil)
	_ contract.AttributeChangeNotifier = (*AmbientContext)(nil)
	_ contract.EventReceiver           = (*AmbientContext)(nil)
	_ specserver.AttributeSetter       = (*AmbientContext)(nil)
	_ specserver.EventEmitting         = (*AmbientContext)(nil)
	_ def.Host                         = (*AmbientContext)(nil)
)

// sourced are the attributes the server answers from its state; HoldTime
// and ObjectCountConfig, which a controller writes, are the generated
// server's stored values, kept equal to the state.
var sourced = []datatype.AttributeID{
	def.AttrHumanActivityDetected, def.AttrObjectIdentified, def.AttrAudioContextDetected,
	def.AttrAmbientContextType, def.AttrAmbientContextTypeSupported, def.AttrObjectCountThresholdReached,
	def.AttrObjectCount, def.AttrSimultaneousDetectionLimit, def.AttrHoldTimeLimits, def.AttrPredictedActivity,
}

// NewAmbientContext builds an AmbientContextSensing server. Mirrors chip
// AmbientContextSensingCluster.cpp:48-89 (the constructor and Startup) and
// :181-208 (the attribute list, which the generated definition's
// conformance yields).
func NewAmbientContext(cfg AmbientContextConfig) (*AmbientContext, error) {
	if err := versiondef.Check(cfg.Version, "sensing.AmbientContextConfig"); err != nil {
		return nil, err
	}
	f := cfg.Features
	if f&(def.FeatureHumanActivity|def.FeatureObjectCounting|def.FeatureObjectIdentification|def.FeatureSoundIdentification) == 0 {
		return nil, fmt.Errorf("%w: none of HA, OC, OI, AUD", ErrAmbientContextConfig)
	}
	opts := specserver.Selection{Features: uint32(f), Attributes: servedAttributes(f, cfg.ServeObjectCount)}
	counting := f&def.FeatureObjectCounting != 0 && f&def.FeatureObjectIdentification != 0
	if f&(def.FeatureHumanActivity|def.FeatureObjectIdentification|def.FeatureSoundIdentification) != 0 || counting {
		opts.Events = []datatype.EventID{def.EventAmbientContextDetectStarted, def.EventAmbientContextDetectEnded}
	}
	c := &AmbientContext{clock: clock.Or(cfg.Clock)}
	c.boot = c.clock.Now()
	st := acState{sdl: DefaultSimultaneousDetectionLimit, occ: defaultObjectCountConfig()}
	st.limits = [3]uint16{DefaultHoldTimeMin, DefaultHoldTimeMax, DefaultHoldTimeDefault}
	if cfg.HoldTimeLimits != nil {
		st.limits = sanitizeLimits(*cfg.HoldTimeLimits)
	}
	st.holdTime = st.limits[2]
	if cfg.HoldTime != nil && *cfg.HoldTime >= st.limits[0] && *cfg.HoldTime <= st.limits[1] {
		st.holdTime = *cfg.HoldTime
	}
	if cfg.SimultaneousDetectionLimit != 0 {
		if err := checkSDL(cfg.SimultaneousDetectionLimit); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrAmbientContextConfig, err)
		}
		st.sdl = cfg.SimultaneousDetectionLimit
	}
	c.st = st
	srv, err := specserver.New(def.Definition(cfg.Version), opts, specserver.Config{Source: acSource{c}, Sink: acSink{c}})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAmbientContextConfig, err)
	}
	c.srv, c.Elements, c.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	if cfg.AmbientContextTypeSupported != nil {
		if err := c.checkSupported(cfg.AmbientContextTypeSupported); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrAmbientContextConfig, err)
		}
		c.st.supported = deepcopy.Each(cfg.AmbientContextTypeSupported)
	}
	if cfg.ObjectCountConfig != nil && counting {
		if _, err := srv.CheckSet(def.AttrObjectCountConfig, *cfg.ObjectCountConfig, nil); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrAmbientContextConfig, err)
		}
		if err := checkLabel(*cfg.ObjectCountConfig); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrAmbientContextConfig, err)
		}
		c.st.occ = cfg.ObjectCountConfig.Clone() // the server's own copy, not the host's pointees
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(c.storedValues(c.st))); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAmbientContextConfig, err)
	}
	return c, nil
}

// servedAttributes is chip's attribute list
// (AmbientContextSensingCluster.cpp:181-208): every element of the cluster is
// provisional, so the model makes each optional ("P, M" is optional,
// matter.js Conformance.ts computeApplicability) and the server opts in what
// chip serves for the feature selection — the three mandatory ones, the
// detection attributes of HA, OI and AUD, the counting ones of OC & OI
// (ObjectCount when asked for), PredictedActivity of PRED. chip's
// SensorFusionSupported (:204) is not in the model.
func servedAttributes(f def.Feature, objectCount bool) []datatype.AttributeID {
	ha, oi, aud := f&def.FeatureHumanActivity != 0, f&def.FeatureObjectIdentification != 0, f&def.FeatureSoundIdentification != 0
	counting := f&def.FeatureObjectCounting != 0 && oi
	attrs := []datatype.AttributeID{def.AttrSimultaneousDetectionLimit, def.AttrHoldTime, def.AttrHoldTimeLimits}
	for _, a := range []struct {
		on bool
		id datatype.AttributeID
	}{
		{ha, def.AttrHumanActivityDetected},
		{oi, def.AttrObjectIdentified},
		{aud, def.AttrAudioContextDetected},
		{ha || oi || aud, def.AttrAmbientContextType},
		{ha || oi || aud, def.AttrAmbientContextTypeSupported},
		{counting, def.AttrObjectCountThresholdReached},
		{counting, def.AttrObjectCountConfig},
		{counting && objectCount, def.AttrObjectCount},
		{f&def.FeaturePredictedActivity != 0, def.AttrPredictedActivity},
	} {
		if a.on {
			attrs = append(attrs, a.id)
		}
	}
	return attrs
}

// defaultObjectCountConfig is chip's mObjectCountConfig default
// (AmbientContextSensingCluster.h:60-66, :155-161): the Unknown identified
// object, threshold 5.
func defaultObjectCountConfig() def.ObjectCountConfigStruct {
	threshold := DefaultCountThreshold
	return def.ObjectCountConfigStruct{
		CountingObject:       &def.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: def.NamespaceIdentifiedObject},
		ObjectCountThreshold: &threshold,
	}
}

// sanitizeLimits is chip's SetHoldTimeLimits sanitising
// (AmbientContextSensingCluster.cpp:463-469): min at least 1, max at least
// max(10, min), default clamped into them.
func sanitizeLimits(l def.HoldTimeLimitsStruct) [3]uint16 {
	lo, hi, dflt := deref(l.HoldTimeMin), deref(l.HoldTimeMax), deref(l.HoldTimeDefault)
	lo = max(1, lo)
	hi = max(10, lo, hi)
	dflt = min(max(dflt, lo), hi)
	return [3]uint16{lo, hi, dflt}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// storedValues are the attributes the generated server stores: HoldTime
// and, when served, ObjectCountConfig.
func (c *AmbientContext) storedValues(st acState) map[datatype.AttributeID]any {
	v := map[datatype.AttributeID]any{def.AttrHoldTime: st.holdTime}
	if c.Serves(def.AttrObjectCountConfig) {
		v[def.AttrObjectCountConfig] = st.occ.Clone()
	}
	return v
}

// attr is the value of a sourced attribute in st. Mirrors chip ReadAttribute
// (AmbientContextSensingCluster.cpp:120-158) with ReadAmbientContextType
// (:563-576), ReadAmbientContextTypeSupported (:549-561) and
// ReadPredictedActivity (:914-924).
func attr(st *acState, id datatype.AttributeID) any {
	switch id {
	case def.AttrHumanActivityDetected:
		return st.human
	case def.AttrObjectIdentified:
		return st.object
	case def.AttrAudioContextDetected:
		return st.audio
	case def.AttrAmbientContextType:
		list := spec.List[def.AmbientContextTypeStruct]{}
		if len(st.supported) > 0 {
			for _, d := range st.detections {
				list = append(list, d.info.Clone())
			}
		}
		return list
	case def.AttrAmbientContextTypeSupported:
		return spec.List[def.Semtag](deepcopy.Each(st.supported))
	case def.AttrObjectCountThresholdReached:
		return st.reached
	case def.AttrObjectCount:
		return st.count
	case def.AttrSimultaneousDetectionLimit:
		return st.sdl
	case def.AttrHoldTimeLimits:
		lo, hi, dflt := st.limits[0], st.limits[1], st.limits[2]
		return def.HoldTimeLimitsStruct{HoldTimeMin: &lo, HoldTimeMax: &hi, HoldTimeDefault: &dflt}
	case def.AttrPredictedActivity:
		return spec.List[def.PredictedActivityStruct](deepcopy.Each(st.predicted))
	}
	return nil
}

// acSource answers the sourced attributes from the state.
type acSource struct{ c *AmbientContext }

// MatterAttribute implements [specserver.Source].
func (s acSource) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	if !slices.Contains(sourced, attrID) {
		return nil, false
	}
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return attr(&s.c.st, attrID), true
}

// acSink carries out a controller's write of ObjectCountConfig or HoldTime
// after the definition's checks; the generated server stores the value and
// reports it. Mirrors chip WriteAttribute
// (AmbientContextSensingCluster.cpp:160-179).
type acSink struct{ c *AmbientContext }

// MatterWriteAttribute implements [specserver.Sink].
func (k acSink) MatterWriteAttribute(_ context.Context, attrID datatype.AttributeID, value any) error {
	c := k.c
	c.mu.Lock()
	defer c.mu.Unlock()
	switch attrID {
	case def.AttrObjectCountConfig:
		cfg, _ := value.(def.ObjectCountConfigStruct)
		if err := c.checkObjectCountConfig(&c.st, cfg); err != nil {
			return err
		}
		c.st.occ = cfg.Clone()
	case def.AttrHoldTime:
		h, _ := value.(uint16)
		if h == c.st.holdTime { // the same value is a success
			return nil
		}
		if err := checkHoldTime(&c.st, h); err != nil {
			return err
		}
		c.st.holdTime = h
	}
	return nil
}

// constraint answers a write, or a host input, with CONSTRAINT_ERROR.
func constraint(format string, args ...any) error {
	return spec.Errorf(contract.StatusConstraintError, "AmbientContextSensing: "+format, args...)
}

// checkHoldTime is chip's SetHoldTime bound
// (AmbientContextSensingCluster.cpp:440-456).
func checkHoldTime(st *acState, h uint16) error {
	if h < st.limits[0] || h > st.limits[1] {
		return constraint("HoldTime %d outside %d..%d", h, st.limits[0], st.limits[1])
	}
	return nil
}

// checkObjectCountConfig is chip's SetObjectCountConfig
// (AmbientContextSensingCluster.cpp:323-387): the threshold at least 1; a
// standard tag in the IdentifiedObject namespace and on the supported list; a
// manufacturer tag with a label; a label of at most 64 characters.
func (c *AmbientContext) checkObjectCountConfig(st *acState, cfg def.ObjectCountConfigStruct) error {
	if deref(cfg.ObjectCountThreshold) < minObjectCount {
		return constraint("ObjectCountThreshold below %d", minObjectCount)
	}
	tag := deref(cfg.CountingObject)
	if tag.MfgCode.Null {
		if tag.NamespaceId != def.NamespaceIdentifiedObject {
			return constraint("CountingObject namespace %d is not IdentifiedObject", tag.NamespaceId)
		}
		if !slices.ContainsFunc(st.supported, func(s def.Semtag) bool { return s.Tag == tag.Tag && s.NamespaceId == tag.NamespaceId }) {
			return constraint("CountingObject tag %d is not in AmbientContextTypeSupported", tag.Tag)
		}
	}
	return checkLabel(cfg)
}

// checkLabel is chip's label rule (AmbientContextSensingCluster.cpp:347-359):
// a manufacturer tag has a label, and a label is at most 64 characters.
func checkLabel(cfg def.ObjectCountConfigStruct) error {
	tag := deref(cfg.CountingObject)
	if !tag.MfgCode.Null && tag.Label == nil {
		return constraint("CountingObject with a MfgCode needs a Label")
	}
	if tag.Label != nil && !tag.Label.Null && len(tag.Label.Value) > maxSemanticTagLabelLength {
		return constraint("CountingObject Label longer than %d", maxSemanticTagLabelLength)
	}
	return nil
}

// checkSDL is chip's SetSimultaneousDetectionLimit bound
// (AmbientContextSensingCluster.cpp:409) with the model's minimum ("1 to
// 10").
func checkSDL(n uint8) error {
	if n < 1 || n > maxSimultaneousDetectionLimit {
		return constraint("SimultaneousDetectionLimit %d outside 1..%d", n, maxSimultaneousDetectionLimit)
	}
	return nil
}

// invalid is chip's CHIP_ERROR_INVALID_ARGUMENT for a host input.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: sensing: "+format, append([]any{specserver.ErrInvalidValue}, args...)...)
}

// checkSupported is chip's SetAmbientContextTypeSupported check
// (AmbientContextSensingCluster.cpp:210-223) with CheckInputSupportedType
// (:751-798): every tag in a namespace whose feature is selected, none twice,
// 1 to 50 of them.
func (c *AmbientContext) checkSupported(list []def.Semtag) error {
	seen := map[[2]uint8]bool{}
	for _, t := range list {
		enabled := t.NamespaceId == def.NamespaceIdentifiedHumanActivity && c.HasFeature(def.FeatureHumanActivity) ||
			t.NamespaceId == def.NamespaceIdentifiedObject && c.HasFeature(def.FeatureObjectIdentification) ||
			t.NamespaceId == def.NamespaceIdentifiedSound && c.HasFeature(def.FeatureSoundIdentification)
		if !enabled {
			return invalid("AmbientContextTypeSupported tag %d/%d outside the selected features", t.NamespaceId, t.Tag)
		}
		idx := t.Tag
		if idx >= namespaceTagCount[t.NamespaceId] { // TagToIndex
			idx = 0
		}
		key := [2]uint8{uint8(t.NamespaceId), idx}
		if seen[key] {
			return invalid("AmbientContextTypeSupported tag %d/%d twice", t.NamespaceId, t.Tag)
		}
		seen[key] = true
	}
	if len(list) == 0 || len(list) > maxACTypeSupported {
		return invalid("AmbientContextTypeSupported of %d tags, want 1..%d", len(list), maxACTypeSupported)
	}
	return nil
}

// checkPredicted is chip's SetPredictedActivity bound
// (AmbientContextSensingCluster.cpp:490) and CheckPredictedActivity
// (:864-912): windows in order, each start before its end and after the
// previous end; tags only in selected namespaces; a crowd count in 1..254
// under OC.
func (c *AmbientContext) checkPredicted(list []def.PredictedActivityStruct) error {
	if len(list) > maxPredictedActivity {
		return invalid("PredictedActivity of %d entries, want at most %d", len(list), maxPredictedActivity)
	}
	var last uint32
	for i, p := range list {
		start, end := deref(p.StartTimestamp), deref(p.EndTimestamp)
		if start >= end {
			return invalid("PredictedActivity %d starts at %d, not before its end %d", i, start, end)
		}
		if last >= start {
			return invalid("PredictedActivity %d starts at %d, not after the previous end %d", i, start, last)
		}
		last = end
		if p.AmbientContextType != nil {
			tags := *p.AmbientContextType
			if len(tags) > maxPredictedACType {
				return invalid("PredictedActivity %d has %d tags", i, len(tags))
			}
			for _, t := range tags {
				var ok bool
				switch t.NamespaceId {
				case def.NamespaceIdentifiedObject:
					ok = c.HasFeature(def.FeatureObjectIdentification)
				case def.NamespaceIdentifiedSound:
					ok = c.HasFeature(def.FeatureSoundIdentification)
				case def.NamespaceIdentifiedHumanActivity:
					ok = c.HasFeature(def.FeatureHumanActivity)
				default:
				}
				if !ok {
					return invalid("PredictedActivity %d tag %d/%d outside the selected features", i, t.NamespaceId, t.Tag)
				}
			}
		}
		if c.HasFeature(def.FeatureObjectCounting) && p.CrowdCount != nil {
			if n := *p.CrowdCount; n < minCrowdCount || n > maxCrowdCount {
				return invalid("PredictedActivity %d CrowdCount %d outside %d..%d", i, n, minCrowdCount, maxCrowdCount)
			}
		}
	}
	return nil
}

// errStale ends a mutation that has nothing to do (a superseded timer).
var errStale = errors.New("sensing: stale")

// mutate runs fn on a copy of the state, commits it, re-arms the hold-time
// timer (chip's UpdateEventTimeout, AmbientContextSensingCluster.cpp:669-701)
// and then reports the attributes that changed and emits the events fn
// collected, in order, under ctx — the host call's, or the one the timer was
// armed under.
func (c *AmbientContext) mutate(ctx context.Context, fn func(st *acState, events *[]event) error) error {
	return c.mutateIn(ctx, nil, fn)
}

// mutateIn is [AmbientContext.mutate] as a part of the host set tx
// collects: the stores are told when the set closes
// tx.
func (c *AmbientContext) mutateIn(ctx context.Context, tx *specserver.Tx, fn func(st *acState, events *[]event) error) error {
	c.mu.Lock()
	before := c.st
	next := c.st.clone()
	var events []event
	if err := fn(&next, &events); err != nil {
		c.mu.Unlock()
		if errors.Is(err, errStale) {
			return nil
		}
		return err
	}
	c.st = next
	c.rearmLocked(ctx)
	var marked []datatype.AttributeID
	for _, id := range sourced {
		if c.Serves(id) && !reflect.DeepEqual(attr(&before, id), attr(&next, id)) {
			marked = append(marked, id)
		}
	}
	stored := c.storedValues(next)
	c.mu.Unlock()

	_ = setIn(ctx, c.srv, tx, contract.OriginHostSet, attrs(stored)) // equal values report nothing
	if len(marked) > 0 {
		_ = markIn(ctx, c.srv, tx, marked...)
	}
	for _, e := range events {
		if c.Emits(e.id) {
			_ = c.srv.EmitEvent(ctx, e.id, e.data)
		}
	}
	return nil
}

// rearmLocked arms the timer at the earliest end of a detection or of the
// object count, or stops it when there is none (UpdateEventTimeout,
// AmbientContextSensingCluster.cpp:669-701; FindEarliestEndTimestamp,
// :842-862). The expiry runs under ctx entered (hostcall.Enter): the arming
// change's host values, none of its request's.
func (c *AmbientContext) rearmLocked(ctx context.Context) {
	c.gen++
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	var earliest time.Time
	for _, d := range c.st.detections {
		if earliest.IsZero() || d.end.Before(earliest) {
			earliest = d.end
		}
	}
	if c.st.count > 0 && (earliest.IsZero() || c.st.countEnd.Before(earliest)) {
		earliest = c.st.countEnd
	}
	if earliest.IsZero() {
		return
	}
	gen, armed := c.gen, hostcall.Enter(ctx)
	c.timer = c.clock.AfterFunc(max(earliest.Sub(c.clock.Now()), 0), observe.Contained(nil, "matter.sensing.panic", "ambient_context", func() { c.timerFired(armed, gen) }))
}

// timerFired removes the expired detections and the expired object count and
// updates the detection attributes. Mirrors chip TimerFired
// (AmbientContextSensingCluster.cpp:518-529) and RemoveExpiredItems
// (:812-840).
func (c *AmbientContext) timerFired(ctx context.Context, gen uint64) {
	_ = c.mutate(ctx, func(st *acState, events *[]event) error {
		if gen != c.gen || (len(st.detections) == 0 && st.count == 0) {
			return errStale
		}
		now := c.clock.Now()
		kept := st.detections[:0]
		for _, d := range st.detections {
			if d.end.After(now) {
				kept = append(kept, d)
				continue
			}
			*events = append(*events, c.endEvent(d.startEpoch, d.start))
		}
		st.detections = kept
		if st.count > 0 && !st.countEnd.After(now) {
			st.count = 0
			*events = append(*events, c.endEvent(st.countEpoch, st.countStart))
			st.countStart, st.countEnd = time.Time{}, time.Time{}
		}
		updateDetections(st)
		return nil
	})
}

// endEvent is AmbientContextDetectEnded (chip SendDetectEndEvent,
// AmbientContextSensingCluster.cpp:604-611): the start as posix-ms and as
// systime-ms.
func (c *AmbientContext) endEvent(epoch uint64, start time.Time) event {
	sys := uint64(max(start.Sub(c.boot).Milliseconds(), 0)) //nolint:gosec // non-negative, systime-ms
	return event{def.EventAmbientContextDetectEnded, def.AmbientContextDetectEndedEvent{EventStartTimePos: &epoch, EventStartTimeSys: &sys}}
}

// epochMS is the posix-ms of t (chip's delegate GetEpochNow).
func epochMS(t time.Time) uint64 { return uint64(max(t.UnixMilli(), 0)) } //nolint:gosec // non-negative

// updateDetections derives the four detection attributes from the detections
// and the object count. Mirrors chip UpdateDetectionAttributes
// (AmbientContextSensingCluster.cpp:620-666).
func updateDetections(st *acState) {
	st.human, st.object, st.audio = false, false, false
	for _, d := range st.detections {
		for _, t := range deref(d.info.AmbientContextSensed) {
			switch t.NamespaceId {
			case def.NamespaceIdentifiedHumanActivity:
				st.human = true
			case def.NamespaceIdentifiedObject:
				st.object = true
			case def.NamespaceIdentifiedSound:
				st.audio = true
			default: // another namespace detects nothing here
			}
		}
	}
	st.reached = st.count >= deref(st.occ.ObjectCountThreshold)
}

// sameDetection is chip's CompareAmbientContextSensed
// (AmbientContextSensingCluster.cpp:531-547): the same namespaces and tags in
// the same order.
func sameDetection(a, b def.AmbientContextTypeStruct) bool {
	x, y := deref(a.AmbientContextSensed), deref(b.AmbientContextSensed)
	return slices.EqualFunc(x, y, func(p, q def.Semtag) bool { return p.NamespaceId == q.NamespaceId && p.Tag == q.Tag })
}

// AddDetection records a detection the device made: one or two tags, each on
// the supported list. A new detection is held for HoldTime and emits
// AmbientContextDetectStarted; the same detection again moves to the front
// and keeps its start, its end the start plus HoldTime or plus what is left
// of HoldTimeLimits.HoldTimeMax, whichever is less (chip adds the hold to the
// start, AmbientContextSensingCluster.cpp:304, so it does not outlast the
// first hold). At SimultaneousDetectionLimit the oldest detections make room.
// Mirrors chip AddDetection (:225-321) with IsSupportedEvent (:800-810) and
// SendDetectStartEvent (:578-584).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (c *AmbientContext) AddDetection(ctx context.Context, d def.AmbientContextTypeStruct) error {
	ctx = hostcall.Enter(ctx)
	tags := deref(d.AmbientContextSensed)
	if len(tags) == 0 || len(tags) > maxACSensed {
		return invalid("a detection of %d tags, want 1..%d", len(tags), maxACSensed)
	}
	return c.mutate(ctx, func(st *acState, events *[]event) error {
		for _, t := range tags {
			if !slices.ContainsFunc(st.supported, func(s def.Semtag) bool { return s.NamespaceId == t.NamespaceId && s.Tag == t.Tag }) {
				return fmt.Errorf("%w: tag %d/%d is not in AmbientContextTypeSupported", ErrNotSupported, t.NamespaceId, t.Tag)
			}
		}
		if n := len(st.detections); n >= int(st.sdl) { // the oldest go, without an end event
			st.detections = st.detections[:int(st.sdl)-1]
		}
		var item detection
		existing := slices.IndexFunc(st.detections, func(x detection) bool { return sameDetection(x.info, d) })
		now := c.clock.Now()
		var hold time.Duration
		if existing < 0 {
			info := d.Clone()
			cl := deepcopy.Each(tags)
			info.AmbientContextSensed = &cl
			item = detection{info: info, start: now, startEpoch: epochMS(now)}
			hold = time.Duration(st.holdTime) * time.Second
		} else {
			item = st.detections[existing]
			st.detections = slices.Delete(st.detections, existing, existing+1)
			elapsed := now.Sub(item.start).Truncate(time.Second)
			ht, limit := time.Duration(st.holdTime)*time.Second, time.Duration(st.limits[1])*time.Second
			switch {
			case elapsed+ht <= limit:
				hold = ht
			case elapsed < limit:
				hold = limit - elapsed
			}
		}
		item.end = item.start.Add(hold)
		if existing < 0 {
			info := item.info
			*events = append(*events, event{def.EventAmbientContextDetectStarted, def.AmbientContextDetectStartedEvent{AmbientContextDetected: &info}})
		}
		st.detections = slices.Insert(st.detections, 0, item)
		updateDetections(st)
		return nil
	})
}

// SetObjectCount records the device's object count (OC & OI), at least 1: it
// is held for HoldTime, ObjectCountThresholdReached follows the threshold,
// and AmbientContextDetectStarted carries the count; the same count again
// changes nothing. Mirrors chip SetObjectCount
// (AmbientContextSensingCluster.cpp:389-405) and SendDetectStartEvent
// (:586-602).
//
// ctx is the host's, entered as [AmbientContext.AddDetection] enters it.
func (c *AmbientContext) SetObjectCount(ctx context.Context, count uint16) error {
	ctx = hostcall.Enter(ctx)
	if !c.HasFeature(def.FeatureObjectCounting) || !c.HasFeature(def.FeatureObjectIdentification) {
		return fmt.Errorf("%w: ObjectCount needs OC and OI", ErrNotSupported)
	}
	if count < minObjectCount {
		return invalid("ObjectCount %d below %d", count, minObjectCount)
	}
	return c.mutate(ctx, func(st *acState, events *[]event) error {
		if st.count == count {
			return errStale
		}
		now := c.clock.Now()
		st.count, st.countStart, st.countEnd, st.countEpoch = count, now, now.Add(time.Duration(st.holdTime)*time.Second), epochMS(now)
		updateDetections(st)
		tag := deref(st.occ.CountingObject)
		tags := []def.Semtag{{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: tag.NamespaceId, Tag: tag.Tag}}
		reached := st.reached
		*events = append(*events, event{def.EventAmbientContextDetectStarted, def.AmbientContextDetectStartedEvent{
			AmbientContextDetected: &def.AmbientContextTypeStruct{AmbientContextSensed: &tags}, ObjectCountThresholdReached: &reached, ObjectCount: &count,
		}})
		return nil
	})
}

// SetAttributes implements [specserver.AttributeSetter]: the host's change of
// the configuration attributes, each under chip's rule — HoldTimeLimits
// sanitised and HoldTime reset to its default when outside them
// (SetHoldTimeLimits, AmbientContextSensingCluster.cpp:458-486), HoldTime
// within the limits (SetHoldTime, :440-456), AmbientContextTypeSupported
// (:210-223), ObjectCountConfig (:323-387), SimultaneousDetectionLimit with
// the newest detections kept (:407-438) and PredictedActivity (:488-498). The
// detections and the attributes derived from them are the server's
// ([specserver.ErrNotHeld]); ObjectCount is [AmbientContext.SetObjectCount].
// All or nothing, in that order. ctx is the host's, entered as
// [AmbientContext.AddDetection] enters it.
func (c *AmbientContext) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		if !c.Serves(id) {
			return fmt.Errorf("%w: AmbientContextSensing 0x%04X", specserver.ErrNotServed, id)
		}
		switch id {
		case def.AttrHoldTimeLimits, def.AttrHoldTime, def.AttrAmbientContextTypeSupported,
			def.AttrObjectCountConfig, def.AttrSimultaneousDetectionLimit, def.AttrPredictedActivity:
		default:
			return fmt.Errorf("%w: sensing: AmbientContextSensing 0x%04X is the server's", specserver.ErrNotHeld, id)
		}
	}
	// One set, one commit: the stores collect in tx, told once when the
	// set closes it.
	tx := c.srv.Begin(ctx)
	defer tx.Commit()
	return c.mutateIn(ctx, tx, func(st *acState, _ *[]event) error {
		for _, id := range []datatype.AttributeID{
			def.AttrHoldTimeLimits, def.AttrHoldTime, def.AttrAmbientContextTypeSupported,
			def.AttrObjectCountConfig, def.AttrSimultaneousDetectionLimit, def.AttrPredictedActivity,
		} {
			v, ok := values[id]
			if !ok {
				continue
			}
			if err := c.set(st, id, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// set applies one configuration attribute to st.
func (c *AmbientContext) set(st *acState, id datatype.AttributeID, v any) error {
	host := func(err error) error { return fmt.Errorf("%w: %w", specserver.ErrInvalidValue, err) }
	switch id {
	case def.AttrHoldTimeLimits:
		l, ok := v.(def.HoldTimeLimitsStruct)
		if !ok {
			return invalid("HoldTimeLimits %T", v)
		}
		st.limits = sanitizeLimits(l)
		if st.holdTime < st.limits[0] || st.holdTime > st.limits[1] {
			st.holdTime = st.limits[2]
		}
	case def.AttrHoldTime:
		h, ok := v.(uint16)
		if !ok {
			return invalid("HoldTime %T", v)
		}
		if err := checkHoldTime(st, h); err != nil {
			return host(err)
		}
		st.holdTime = h
	case def.AttrAmbientContextTypeSupported:
		list, ok := listOf[def.Semtag](v)
		if !ok {
			return invalid("AmbientContextTypeSupported %T", v)
		}
		if err := c.checkSupported(list); err != nil {
			return err
		}
		st.supported = deepcopy.Each(list)
	case def.AttrObjectCountConfig:
		cfg, ok := v.(def.ObjectCountConfigStruct)
		if !ok {
			return invalid("ObjectCountConfig %T", v)
		}
		if err := c.checkObjectCountConfig(st, cfg); err != nil {
			return host(err)
		}
		st.occ = cfg.Clone()
	case def.AttrSimultaneousDetectionLimit:
		n, ok := v.(uint8)
		if !ok {
			return invalid("SimultaneousDetectionLimit %T", v)
		}
		if err := checkSDL(n); err != nil {
			return host(err)
		}
		st.sdl = n
		if len(st.detections) > int(n) { // the oldest go, without an end event
			st.detections = st.detections[:n]
			updateDetections(st)
		}
	case def.AttrPredictedActivity:
		list, ok := listOf[def.PredictedActivityStruct](v)
		if !ok {
			return invalid("PredictedActivity %T", v)
		}
		if err := c.checkPredicted(list); err != nil {
			return err
		}
		st.predicted = deepcopy.Each(list)
	}
	return nil
}

// listOf reads a list in its stored form (spec.List) or as a slice.
func listOf[T spec.Encodable](v any) ([]T, bool) {
	switch l := v.(type) {
	case spec.List[T]:
		return l, true
	case []T:
		return l, true
	}
	return nil, false
}

// HoldTime returns the hold time in seconds.
func (c *AmbientContext) HoldTime() uint16 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.holdTime
}

// ObjectCountConfig returns a copy of the object count configuration: a
// change to it does not reach the server.
func (c *AmbientContext) ObjectCountConfig() def.ObjectCountConfigStruct {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.occ.Clone()
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (c *AmbientContext) MatterDataVersion() datatype.DataVersion { return c.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (c *AmbientContext) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return c.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (c *AmbientContext) SettleChanges(ctx context.Context) { c.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (c *AmbientContext) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return c.srv.MatterRead(ctx, attrID)
}

// MatterWrite applies a write of ObjectCountConfig or HoldTime.
//
// It names the attributes the generated server's write changed.
func (c *AmbientContext) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return c.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke answers every command: the cluster has none.
func (c *AmbientContext) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &c.SelfHeld, cmdID, fields)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (c *AmbientContext) SetMatterEventEmitter(emitter contract.EventEmitter) {
	c.srv.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (c *AmbientContext) SetEndpoint(endpoint datatype.EndpointNumber) {
	c.mu.Lock()
	c.endpoint = endpoint
	c.mu.Unlock()
	c.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
}

// Close is [AmbientContext.MatterClose].
func (c *AmbientContext) Close() { _ = c.MatterClose(context.Background()) }

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. Its detections, the object
// count and what is derived of them end, without an
// AmbientContextDetectEnded: the timer that would end them is stopped, and
// a server that comes back must not show what it saw before it left. The
// settings and the supported types stay. Mirrors connectedhomeip
// src/app/clusters/ambient-context-sensing-server/AmbientContextSensingCluster.cpp:91-118
// at 043d5633 (Shutdown), which clears the supported types as well: its
// application sets them again at the start.
func (c *AmbientContext) MatterClose(ctx context.Context) error {
	return c.mutate(ctx, func(st *acState, _ *[]event) error {
		st.detections, st.predicted = nil, nil
		st.count, st.countStart, st.countEnd = 0, time.Time{}, time.Time{}
		st.human, st.object, st.audio, st.reached = false, false, false, false
		return nil
	})
}

// MatterStart implements [contract.Lifecycle]: AmbientContext arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*AmbientContext) MatterStart(context.Context) error { return nil }
