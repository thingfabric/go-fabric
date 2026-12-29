// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// The rules of chip's AmbientContextSensingCluster.cpp that
// TestAmbientContextSensingCluster.cpp does not reach: the configuration, the
// events, the hold extension, the eviction at the limit, the predicted
// activity checks and the attributes that are the server's.
package sensing_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/spec"
	def "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestAmbientContextConfigRefusals: no detection feature
// (kHumanActivity and the others, AmbientContextSensingCluster.cpp:52-54), a
// SimultaneousDetectionLimit above 10
// (kMaxSimultaneousDetectionLimit, AmbientContextSensingCluster.cpp:409, the model's "1 to 10"),
// a supported list chip's check refuses, a persisted ObjectCountConfig
// without the label its MfgCode needs, and one with the threshold 0.
func TestAmbientContextConfigRefusals(t *testing.T) {
	label := "x"
	for name, cfg := range map[string]sensing.AmbientContextConfig{
		"no feature":    {Version: versiontest.Profile(), Features: def.FeaturePredictedActivity},
		"limit 11":      {Version: versiontest.Profile(), Features: def.FeatureHumanActivity, SimultaneousDetectionLimit: 11},
		"supported AUD": {Version: versiontest.Profile(), Features: def.FeatureHumanActivity, AmbientContextTypeSupported: []def.Semtag{audFall}},
		"config label": {
			Version:           versiontest.Profile(),
			Features:          def.FeatureObjectCounting | def.FeatureObjectIdentification,
			ObjectCountConfig: &def.ObjectCountConfigStruct{CountingObject: mfgTag(datatype.VendorID(testVendor1), nil), ObjectCountThreshold: ptr[uint16](5)},
		},
		"config threshold": {
			Version:           versiontest.Profile(),
			Features:          def.FeatureObjectCounting | def.FeatureObjectIdentification,
			ObjectCountConfig: &def.ObjectCountConfigStruct{CountingObject: mfgTag(datatype.VendorID(testVendor1), &label), ObjectCountThreshold: ptr[uint16](0)},
		},
	} {
		if _, err := sensing.NewAmbientContext(cfg); !errors.Is(err, sensing.ErrAmbientContextConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestAmbientContextConfigValues: the sanitised limits (newHoldTimeLimits,
// AmbientContextSensingCluster.cpp:463-469), a persisted HoldTime outside
// them falls back to HoldTimeDefault (chip's Startup keeps the configured
// mHoldTime then, AmbientContextSensingCluster.cpp:74-85), the configured
// limit and supported list are served.
func TestAmbientContextConfigValues(t *testing.T) {
	c := newACS(t, sensing.AmbientContextConfig{
		Version:  versiontest.Profile(),
		Features: def.FeatureHumanActivity, HoldTimeLimits: limits(0, 5, 900), HoldTime: ptr[uint16](500),
		SimultaneousDetectionLimit: 3, AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: newFake(),
	})
	l := read[def.HoldTimeLimitsStruct](t, c, uint32(def.AttrHoldTimeLimits))
	if *l.HoldTimeMin != 1 || *l.HoldTimeMax != 10 || *l.HoldTimeDefault != 10 {
		t.Errorf("limits %d %d %d, want 1 10 10", *l.HoldTimeMin, *l.HoldTimeMax, *l.HoldTimeDefault)
	}
	if c.HoldTime() != 10 || read[uint8](t, c, uint32(def.AttrSimultaneousDetectionLimit)) != 3 {
		t.Errorf("HoldTime %d", c.HoldTime())
	}
	if len(read[spec.List[def.Semtag]](t, c, uint32(def.AttrAmbientContextTypeSupported))) != 1 {
		t.Error("supported list not served")
	}
	// No counting: neither the counting attributes nor ObjectCount.
	for _, id := range []datatype.AttributeID{def.AttrObjectCountConfig, def.AttrObjectCount, def.AttrObjectIdentified, def.AttrPredictedActivity} {
		if _, ok := c.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); ok {
			t.Errorf("0x%04X served", id)
		}
	}
}

// TestAmbientContextEvents: a new detection emits DetectStarted with its
// tags (SendDetectStartEvent, AmbientContextSensingCluster.cpp:305-308 and
// SendDetectStartEvent, AmbientContextSensingCluster.cpp:578-584), the same one again does not, its expiry emits
// DetectEnded with the start as posix-ms and systime-ms (SendDetectEndEvent,
// AmbientContextSensingCluster.cpp:604-611, and SendDetectEndEvent,
// AmbientContextSensingCluster.cpp:827); an object count emits DetectStarted
// with the counting tag, the reached flag and the count
// (AmbientContextSensingCluster.cpp:586-602) and DetectEnded when it expires
// (AmbientContextSensingCluster.cpp:832-839).
func TestAmbientContextEvents(t *testing.T) {
	clk := newFake()
	start := clk.Now()
	c := newACS(t, sensing.AmbientContextConfig{
		Version:  versiontest.Profile(),
		Features: allFeatures, HoldTimeLimits: limits(10, 300, 20), AmbientContextTypeSupported: supportedArray(), Clock: clk,
	})
	em := &events{}
	c.SetMatterEventEmitter(em)
	c.SetEndpoint(3)
	clk.Advance(2 * time.Second)
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Second)
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	got := em.all()
	if len(got) != 1 || datatype.EventID(got[0].id) != def.EventAmbientContextDetectStarted {
		t.Fatalf("events %v", got)
	}
	ev, _ := got[0].data.(def.AmbientContextDetectStartedEvent)
	if ev.AmbientContextDetected == nil || (*ev.AmbientContextDetected.AmbientContextSensed)[0].Tag != haFall.Tag || ev.ObjectCount != nil {
		t.Errorf("DetectStarted %+v", ev)
	}
	clk.Advance(30 * time.Second)
	got = em.all()
	if len(got) != 2 || datatype.EventID(got[1].id) != def.EventAmbientContextDetectEnded {
		t.Fatalf("events %v", got)
	}
	end, _ := got[1].data.(def.AmbientContextDetectEndedEvent)
	if *end.EventStartTimePos != uint64(start.Add(2*time.Second).UnixMilli()) || *end.EventStartTimeSys != 2000 { //nolint:gosec // positive
		t.Errorf("DetectEnded %d / %d", *end.EventStartTimePos, *end.EventStartTimeSys)
	}

	if _, err := c.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrObjectCountConfig,
		def.ObjectCountConfigStruct{CountingObject: ptr(oiChild), ObjectCountThreshold: ptr[uint16](3)}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetObjectCount(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	if err := c.SetObjectCount(context.Background(), 4); err != nil { // AmbientContextSensingCluster.cpp:394: the same count changes nothing
		t.Fatal(err)
	}
	got = em.all()
	if len(got) != 3 {
		t.Fatalf("events %v", got)
	}
	cnt, _ := got[2].data.(def.AmbientContextDetectStartedEvent)
	if (*cnt.AmbientContextDetected.AmbientContextSensed)[0].Tag != oiChild.Tag || !*cnt.ObjectCountThresholdReached || *cnt.ObjectCount != 4 {
		t.Errorf("count DetectStarted %+v", cnt)
	}
	clk.Advance(21 * time.Second)
	if got = em.all(); len(got) != 4 || datatype.EventID(got[3].id) != def.EventAmbientContextDetectEnded {
		t.Errorf("events %v", got)
	}
	if clk.Pending() != 0 {
		t.Errorf("%d timers armed with nothing held", clk.Pending())
	}
}

// TestAmbientContextHoldExtension: the same detection again keeps its
// start, and its end is the start plus HoldTime, or plus what is left of
// HoldTimeMax when that is less (AmbientContextSensingCluster.cpp:290-304) — chip adds the hold to the
// start, not to now, so a repeated detection does not outlast its first
// hold.
func TestAmbientContextHoldExtension(t *testing.T) {
	clk := newFake()
	c := newACS(t, sensing.AmbientContextConfig{
		Version:  versiontest.Profile(),
		Features: def.FeatureHumanActivity, HoldTimeLimits: limits(10, 300, 20), AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: clk,
	})
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Second)
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil { // 5 + 20 <= 300: end = start + 20
		t.Fatal(err)
	}
	clk.Advance(14 * time.Second)
	if !read[bool](t, c, uint32(def.AttrHumanActivityDetected)) {
		t.Fatal("expired before start + HoldTime")
	}
	clk.Advance(time.Second)
	if read[bool](t, c, uint32(def.AttrHumanActivityDetected)) {
		t.Error("held past start + HoldTime")
	}

	c = newACS(t, sensing.AmbientContextConfig{
		Version:  versiontest.Profile(),
		Features: def.FeatureHumanActivity, HoldTimeLimits: limits(10, 30, 20), AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: clk,
	})
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(15 * time.Second)
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil { // 15 + 20 > 30: hold 30 - 15, end = start + 15 = now
		t.Fatal(err)
	}
	clk.Advance(0)
	if read[bool](t, c, uint32(def.AttrHumanActivityDetected)) {
		t.Error("held although the capped hold has passed")
	}
}

// TestAmbientContextEviction: at SimultaneousDetectionLimit the oldest
// detection makes room, without an end event (AmbientContextSensingCluster.cpp:234-253); the list reads
// newest first (AmbientContextSensingCluster.cpp:309).
func TestAmbientContextEviction(t *testing.T) {
	clk := newFake()
	c := newACS(t, sensing.AmbientContextConfig{
		Version:  versiontest.Profile(),
		Features: allFeatures, SimultaneousDetectionLimit: 2, AmbientContextTypeSupported: supportedArray(), Clock: clk,
	})
	em := &events{}
	c.SetMatterEventEmitter(em)
	for _, d := range []def.Semtag{haFall, oiAdult, audFall} {
		if err := c.AddDetection(context.Background(), detect(d)); err != nil {
			t.Fatal(err)
		}
	}
	list := read[spec.List[def.AmbientContextTypeStruct]](t, c, uint32(def.AttrAmbientContextType))
	if len(list) != 2 || (*list[0].AmbientContextSensed)[0].NamespaceId != def.NamespaceIdentifiedSound {
		t.Fatalf("AmbientContextType %v", list)
	}
	if read[bool](t, c, uint32(def.AttrHumanActivityDetected)) || !read[bool](t, c, uint32(def.AttrAudioContextDetected)) {
		t.Error("detection attributes after the eviction")
	}
	for _, e := range em.all() {
		if datatype.EventID(e.id) == def.EventAmbientContextDetectEnded {
			t.Error("an evicted detection emitted DetectEnded")
		}
	}
	two := detect(haFall, oiAdult)
	if err := c.AddDetection(context.Background(), two); err != nil {
		t.Fatal(err)
	}
	three := []def.Semtag{haFall, oiAdult, audFall}
	if err := c.AddDetection(context.Background(), def.AmbientContextTypeStruct{AmbientContextSensed: &three}); !errors.Is(err, specserver.ErrInvalidValue) { // AmbientContextSensingCluster.cpp:228
		t.Errorf("three tags: %v", err)
	}
	if err := c.AddDetection(context.Background(), def.AmbientContextTypeStruct{}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("no tags: %v", err)
	}
}

// TestAmbientContextObjectCountRefusals: SetObjectCount needs OC and OI
// (AmbientContextSensingCluster.cpp:391) and a count of at least 1 (AmbientContextSensingCluster.cpp:393).
func TestAmbientContextObjectCountRefusals(t *testing.T) {
	c := newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: def.FeatureObjectCounting, Clock: newFake()})
	if err := c.SetObjectCount(context.Background(), 3); !errors.Is(err, sensing.ErrNotSupported) {
		t.Errorf("without OI: %v", err)
	}
	c = newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: def.FeatureObjectCounting | def.FeatureObjectIdentification, Clock: newFake()})
	if err := c.SetObjectCount(context.Background(), 0); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("count 0: %v", err)
	}
}

// TestAmbientContextPredictedActivityRules: CheckPredictedActivity
// (AmbientContextSensingCluster.cpp:864-912) and the list bound (AmbientContextSensingCluster.cpp:490); PredictedActivity needs PRED.
func TestAmbientContextPredictedActivityRules(t *testing.T) {
	c := newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: def.FeatureHumanActivity | def.FeatureObjectCounting | def.FeaturePredictedActivity, Clock: newFake()})
	win := func(start, end uint32, tags []def.Semtag, crowd *uint8) def.PredictedActivityStruct {
		p := def.PredictedActivityStruct{StartTimestamp: &start, EndTimestamp: &end, CrowdCount: crowd, Confidence: ptr[uint8](50)}
		if tags != nil {
			p.AmbientContextType = &tags
		}
		return p
	}
	for name, list := range map[string][]def.PredictedActivityStruct{
		"start at end":       {win(10, 10, nil, nil)},
		"overlap":            {win(10, 20, nil, nil), win(20, 30, nil, nil)},
		"namespace without":  {win(10, 20, []def.Semtag{oiAdult}, nil)},
		"unknown namespace":  {win(10, 20, []def.Semtag{tag(def.Namespace(1), 0)}, nil)},
		"crowd count 0":      {win(10, 20, nil, ptr[uint8](0))},
		"crowd count 255":    {win(10, 20, nil, ptr[uint8](255))},
		"twenty-one windows": make21(),
	} {
		if err := set(c, def.Patch{PredictedActivity: &list}); !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := []def.PredictedActivityStruct{win(10, 20, []def.Semtag{haFall}, ptr[uint8](254)), win(21, 30, nil, nil)}
	if err := set(c, def.Patch{PredictedActivity: &ok}); err != nil {
		t.Fatal(err)
	}
	c = newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: def.FeatureHumanActivity, Clock: newFake()})
	if err := set(c, def.Patch{PredictedActivity: &ok}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("without PRED: %v", err)
	}
}

func make21() []def.PredictedActivityStruct {
	out := make([]def.PredictedActivityStruct, 21)
	for i := range out {
		s, e := uint32(10*i+1), uint32(10*i+5) //nolint:gosec // small
		out[i] = def.PredictedActivityStruct{StartTimestamp: &s, EndTimestamp: &e, Confidence: ptr[uint8](1)}
	}
	return out
}

// TestAmbientContextServerHeld: the detection attributes and the detections
// are the server's, ObjectCount is SetObjectCount's; nothing is stored
// when one value of a set is refused; a controller cannot write the fixed
// or derived attributes; the cluster has no command.
func TestAmbientContextServerHeld(t *testing.T) {
	c := newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: allFeatures, ServeObjectCount: true, Clock: newFake()})
	for name, p := range map[string]def.Patch{
		"HumanActivityDetected": {HumanActivityDetected: ptr(true)},
		"AmbientContextType":    {AmbientContextType: &[]def.AmbientContextTypeStruct{}},
		"ObjectCount":           {ObjectCount: ptr[uint16](2)},
		"Threshold reached":     {ObjectCountThresholdReached: ptr(true)},
	} {
		if err := set(c, p); !errors.Is(err, specserver.ErrNotHeld) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := set(c, def.Patch{HoldTime: ptr[uint16](20), SimultaneousDetectionLimit: ptr[uint8](0)}); err == nil {
		t.Fatal("a limit of 0 stored")
	}
	if c.HoldTime() != sensing.DefaultHoldTimeDefault {
		t.Errorf("HoldTime %d stored beside a refused value", c.HoldTime())
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, id := range []datatype.AttributeID{def.AttrSimultaneousDetectionLimit, def.AttrHumanActivityDetected, def.AttrHoldTimeLimits} {
		if _, err := c.MatterWrite(ctx, id, uint64(1)); statusOf(err) != contract.StatusUnsupportedWrite {
			t.Errorf("write 0x%04X: %v", id, err)
		}
	}
	if _, err := c.MatterInvoke(ctx, 0x00, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("a command: %v", err)
	}
	if _, err := c.MatterWrite(ctx, def.AttrHoldTime, uint64(sensing.DefaultHoldTimeDefault)); err != nil { // AmbientContextSensingCluster.cpp:173
		t.Errorf("the same HoldTime: %v", err)
	}
}

// TestAmbientContextSupportedDuplicates: a tag beyond chip's table counts
// as Unknown (TagToIndex, AmbientContextSensingCluster.cpp:729-743), so it collides with tag 0; a tag in
// the table does not; the list holds 1 to 50 tags (AmbientContextSensingCluster.cpp:214).
func TestAmbientContextSupportedDuplicates(t *testing.T) {
	c := newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: def.FeatureObjectIdentification, Clock: newFake()})
	dup := []def.Semtag{tag(def.NamespaceIdentifiedObject, 0), tag(def.NamespaceIdentifiedObject, 200)}
	if err := set(c, def.Patch{AmbientContextTypeSupported: &dup}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("an unknown tag beside Unknown: %v", err)
	}
	if err := set(c, def.Patch{AmbientContextTypeSupported: &[]def.Semtag{}}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("an empty list: %v", err)
	}
	ok := []def.Semtag{tag(def.NamespaceIdentifiedObject, 0), tag(def.NamespaceIdentifiedObject, 12)}
	if err := set(c, def.Patch{AmbientContextTypeSupported: &ok}); err != nil {
		t.Errorf("two known tags: %v", err)
	}
	if wrapseam.Wrap[def.Server](c).Host() == nil {
		t.Error("no Host")
	}
}

// TestAmbientContextChangeReports: a detection reports the derived
// attributes and moves the DataVersion; Close stops the timer.
func TestAmbientContextChangeReports(t *testing.T) {
	clk := newFake()
	c := newACS(t, sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: def.FeatureHumanActivity, AmbientContextTypeSupported: []def.Semtag{haFall}, Clock: clk})
	var seen []datatype.AttributeID
	c.OnAttributeChange(func(_ context.Context, ch contract.Change) { seen = append(seen, ch.Attributes...) })
	v0 := c.MatterDataVersion()
	if err := c.AddDetection(context.Background(), detect(haFall)); err != nil {
		t.Fatal(err)
	}
	if c.MatterDataVersion() == v0 || len(seen) != 2 || seen[0] != def.AttrHumanActivityDetected || seen[1] != def.AttrAmbientContextType {
		t.Errorf("reported %v", seen)
	}
	c.Close()
	if clk.Pending() != 0 {
		t.Error("timer armed after Close")
	}
}
