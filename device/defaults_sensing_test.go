// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/sensing"
	acsdef "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// acsType is ContactSensor with AmbientContextSensing as an optional
// server: no device type at the pin lists the cluster, so the kit's
// default is exercised on a type that does.
func acsType() *Type {
	t := *ContactSensorType(versiontest.Profile())
	t.Servers = append(slices.Clone(t.Servers), ClusterRequirement{
		ID: acsdef.ClusterID, Name: acsdef.Name, Conformance: "O", Definition: acsdef.Definition(versiontest.Profile()),
	})
	return &t
}

// acsHA is a HumanActivity selection with a supported tag and a persisted
// HoldTime.
func acsHA() acsdef.Declare {
	hold := uint16(30)
	sup := []acsdef.Semtag{{NamespaceId: acsdef.NamespaceIdentifiedHumanActivity, Tag: 1}}
	sup[0].MfgCode.Null = true
	return acsdef.Declare{Features: acsdef.FeatureHumanActivity, Initial: acsdef.Patch{HoldTime: &hold, AmbientContextTypeSupported: &sup}}
}

// sensingCases are the TestSelfHeldDefaults cases of cluster/sensing.
func sensingCases() []struct {
	cluster datatype.ClusterID
	build   func() (*Device, error)
	want    any
} {
	return []struct {
		cluster datatype.ClusterID
		build   func() (*Device, error)
		want    any
	}{
		{acsdef.ClusterID, func() (*Device, error) { return New(context.Background(), acsType(), testOptions("acs"), acsHA()) }, (*sensing.AmbientContext)(nil)},
		{occdef.ClusterID, func() (*Device, error) {
			return New(context.Background(), OccupancySensorType(versiontest.Profile()), testOptions("occ"), withFeatures(occdef.ClusterID, uint32(occdef.FeaturePassiveInfrared)))
		}, (*sensing.Occupancy)(nil)},
	}
}

// TestAmbientContextKit: the kit's server takes Initial as its
// configuration and reaches its Host through the typed server; a
// selection without a detection feature is refused (the model's O.a+); on a type that does not list the cluster the host mounts the
// server as its HostServer.
func TestAmbientContextKit(t *testing.T) {
	d, err := New(context.Background(), acsType(), testOptions("acs"), acsHA())
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := d.Server(acsdef.ClusterID).(*sensing.AmbientContext)
	if srv == nil || srv.HoldTime() != 30 {
		t.Fatalf("server %T, HoldTime from Initial", d.Server(acsdef.ClusterID))
	}
	host := wrapseam.Wrap[acsdef.Server](srv).Host()
	tags := []acsdef.Semtag{{MfgCode: srv.ObjectCountConfig().CountingObject.MfgCode, NamespaceId: acsdef.NamespaceIdentifiedHumanActivity, Tag: 1}}
	if err := host.AddDetection(context.Background(), acsdef.AmbientContextTypeStruct{AmbientContextSensed: &tags}); err != nil {
		t.Fatal(err)
	}
	if !wrapseam.Wrap[acsdef.Server](srv).Get(context.Background()).HumanActivityDetected {
		t.Error("not detected")
	}

	if _, err := New(context.Background(), acsType(), testOptions("acs-pred"), acsdef.Declare{Features: acsdef.FeaturePredictedActivity}); err == nil {
		t.Error("PRED alone accepted")
	}

	own, err := sensing.NewAmbientContext(sensing.AmbientContextConfig{Version: versiontest.Profile(), Features: acsdef.FeatureSoundIdentification})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(own.Close)
	d, err = New(context.Background(), ContactSensorType(versiontest.Profile()), testOptions("acs-host"), acsdef.Declare{HostServer: own})
	if err != nil {
		t.Fatal(err)
	}
	if d.Server(acsdef.ClusterID) != own {
		t.Error("the HostServer not mounted")
	}
}

// TestOccupancyKit: the OccupancySensor's default server is the kit's
// OccupancySensing (cluster/sensing.Occupancy) — the reference daemon's
// declaration: PIR with OccupancyEvent, HoldTime and its limits from
// Initial as configuration, the PIR delay alias served and reading
// HoldTime; a selection without a detector type is refused (the model's
// O.a+).
func TestOccupancyKit(t *testing.T) {
	hold := uint16(10)
	limits := occdef.HoldTimeLimitsStruct{HoldTimeMin: 1, HoldTimeMax: 300, HoldTimeDefault: hold}
	d, err := New(context.Background(), OccupancySensorType(versiontest.Profile()), testOptions("occ"), occdef.Declare{
		Features: occdef.FeaturePassiveInfrared | occdef.FeatureOccupancyEvent,
		Initial:  occdef.Patch{HoldTime: &hold, HoldTimeLimits: &limits, PirOccupiedToUnoccupiedDelay: &hold},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := d.Server(occdef.ClusterID).(*sensing.Occupancy)
	if srv == nil || srv.HoldTime() != 10 {
		t.Fatalf("server %T, HoldTime from Initial", d.Server(occdef.ClusterID))
	}
	for _, id := range []datatype.AttributeID{occdef.AttrHoldTime, occdef.AttrHoldTimeLimits, occdef.AttrPirOccupiedToUnoccupiedDelay} {
		if !slices.Contains(srv.MatterDescribe().Attributes, id) {
			t.Errorf("attribute 0x%04X not served", id)
		}
	}
	st := wrapseam.Wrap[occdef.Server](srv).Get(context.Background())
	if st.HoldTimeLimits != limits || st.PirOccupiedToUnoccupiedDelay != 10 || st.OccupancySensorType != occdef.OccupancySensorTypeEnumPir {
		t.Errorf("state %+v", st)
	}
	if !slices.Contains(srv.MatterDescribe().Events, occdef.EventOccupancyChanged) {
		t.Errorf("events %v lack OccupancyChanged", srv.MatterDescribe().Events)
	}
	if _, err := New(context.Background(), OccupancySensorType(versiontest.Profile()), testOptions("occ-none"), occdef.Declare{Features: occdef.FeatureOccupancyEvent}); err == nil {
		t.Error("OccupancyEvent alone accepted")
	}
}
