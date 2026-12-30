// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	playbackdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	ncdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	thermostatmodedef "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// applianceAt is one declaration of an energy appliance at the version: it has
// a power range adjustment, which only the next version knows.
func applianceAt(t *testing.T, version surface.Version) *device.DeviceEnergyManagement {
	t.Helper()
	decl := demdef.Declare{
		Features: demdef.FeaturePowerForecastReporting | demdef.FeaturePowerRangeAdjustment,
		Initial: demdef.Patch{
			EsaType: new(demdef.ESATypeOther), EsaState: new(demdef.ESAStateOnline),
			PowerRangeAdjustment: new(spec.ValueOf(demdef.PowerRangeAdjustStruct{MinPower: spec.ValueOf(int64(1500)), EndTime: 9})),
		},
		HandlePowerRangeAdjustRequest: func(context.Context, demdef.PowerRangeAdjustRequestRequest) (struct{}, error) {
			return struct{}{}, nil
		},
		HandleCancelPowerRangeAdjustRequest: func(context.Context, demdef.CancelPowerRangeAdjustRequestRequest) (struct{}, error) {
			return struct{}{}, nil
		},
	}
	if version == versiontest.Next {
		// Demanded with the feature, and disallowed without one that adjusts.
		decl.Initial.OptOutState = new(demdef.OptOutStateNoOptOut)
	}
	d, err := device.NewDeviceEnergyManagement(t.Context(), device.Options{
		Surface: surface.Policies{Version: version}, StableKey: device.StringKey("appliance"), Name: "appliance",
	}, decl)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// foreignHost is a host's endpoint whose own servers are of clusters only one
// of the two versions has.
type foreignHost struct{ servers []contract.ClusterServer }

func (foreignHost) MatterDeviceType() datatype.DeviceTypeID { return device.OnOffPlugInUnitID }

func (h foreignHost) MatterClusterServers() []contract.ClusterServer { return h.servers }

func (h foreignHost) Spec() endpoint.Spec {
	return endpoint.Spec{StableKey: endpoint.StringKey("foreign"), DeviceType: device.OnOffPlugInUnitID, FriendlyName: "foreign", Source: h}
}

// bareServer serves its cluster with one attribute and one command.
type bareServer struct {
	id   datatype.ClusterID
	used *bool
}

func (s bareServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: s.id, Attributes: []datatype.AttributeID{1}, AcceptedCommands: []datatype.CommandID{0}}
}

func (s bareServer) MatterRead(_ context.Context, id datatype.AttributeID) (any, bool) {
	return uint8(1), id == 1
}

func (s bareServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	*s.used = true
	return nil, nil
}

func (s bareServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	*s.used = true
	return nil, nil
}

// TestTheNextVersionOnTheWire pairs a node and a controller of the current and
// the next version in every combination. The node serves each cluster by its
// version's definition; the controller reads it by the node's, so the typed
// state has the next version's attribute from a node of that version and the
// zero value from the other. A cluster the node's version does not have is not
// there, and the node's report says so.
func TestTheNextVersionOnTheWire(t *testing.T) {
	t.Parallel()
	versiontest.NextProfile()
	versions := []surface.Version{versiontest.Current, versiontest.Next}
	for _, dv := range versions {
		for _, cv := range versions {
			t.Run("node "+string(dv)+", controller "+string(cv), func(t *testing.T) {
				t.Parallel()
				ctx := testContext(t)
				used := false
				lamp, err := onoff.New(onoff.Config{Version: profileOf(t, dv), Features: onoffdef.FeatureLighting})
				if err != nil {
					t.Fatal(err)
				}
				host := foreignHost{[]contract.ClusterServer{lamp, bareServer{thermostatmodedef.ClusterID, &used}, bareServer{playbackdef.ClusterID, &used}}}
				site := fabrictest.NewSite(t, fabrictest.Options{Version: dv})
				p := site.CommissionedPair(fabrictest.PairOptions{
					Device:     fabrictest.Topology{Bridged: []node.Endpoint{applianceAt(t, dv), host}},
					Controller: fabrictest.ControllerOptions{Version: cv},
				})
				appliance, _ := p.Device.EndpointOf("appliance")
				foreign, ok := p.Device.EndpointOf("foreign")
				if !ok || appliance == 0 {
					t.Fatal("an endpoint is missing")
				}
				profile := profileOf(t, dv)
				checkStatedVersion(ctx, t, p, profile)
				for cluster, ep := range map[datatype.ClusterID]datatype.EndpointNumber{
					opcredsdef.ClusterID: 0, gkmdef.ClusterID: 0, ncdef.ClusterID: 0, basicinfo.ClusterID: 0,
					demdef.ClusterID: appliance, onoffdef.ClusterID: foreign, groupsdef.ClusterID: foreign,
				} {
					checkOnTheWire(ctx, t, p, ep, spec.DefinitionsOf(profile).Cluster(cluster))
				}

				values, err := fabrictest.ReadCluster(ctx, p, appliance, demdef.ClusterID)
				if err != nil {
					t.Fatal(err)
				}
				st, _ := demdef.StateFrom(values)
				if a := st.PowerRangeAdjustment; dv == versiontest.Current && a != nil ||
					dv == versiontest.Next && (a == nil || a.MinPower != spec.ValueOf(int64(1500)) || a.EndTime != 9) {
					t.Errorf("PowerRangeAdjustment %+v", a)
				}
				if st.EsaState != demdef.ESAStateOnline {
					t.Errorf("EsaState %v, want what the device was declared with", st.EsaState)
				}

				if dv == versiontest.Next {
					// It has every cluster of the version before.
					checkHostClusters(ctx, t, p, foreign, nil, []datatype.ClusterID{playbackdef.ClusterID, thermostatmodedef.ClusterID})
					return
				}
				lacking := thermostatmodedef.ClusterID
				checkHostClusters(ctx, t, p, foreign, []datatype.ClusterID{lacking}, []datatype.ClusterID{playbackdef.ClusterID})
				if _, err := fabrictest.Invoke(ctx, p, foreign, spec.CustomRequest{Cluster: lacking, Command: 0}); err == nil || used {
					t.Errorf("a command of cluster 0x%04X: %v, the host's server used: %t", lacking, err, used)
				}
			})
		}
	}
}

// checkOnTheWire holds the global attributes the controller reads to def.
func checkOnTheWire(ctx context.Context, t *testing.T, p *fabrictest.Pair, ep datatype.EndpointNumber, def *spec.Cluster) {
	t.Helper()
	read := func(id datatype.AttributeID) spec.Node {
		t.Helper()
		r, err := fabrictest.Read(ctx, p, client.AttributeAt(ep, def.ID, id))
		if err != nil {
			t.Fatalf("%s 0x%04X: %v", def.Name, id, err)
		}
		return r.Value
	}
	if rev := read(spec.AttrClusterRevision).El.Uint; rev != uint64(def.Revision) {
		t.Errorf("%s at revision %d, want %d", def.Name, rev, def.Revision)
	}
	if f := uint32(read(spec.AttrFeatureMap).El.Uint); f&^def.FeatureMask() != 0 || spec.CheckFeatures(def, f) != nil {
		t.Errorf("%s with FeatureMap 0x%X: %v", def.Name, f, spec.CheckFeatures(def, f))
	}
	for _, n := range read(spec.AttrAttributeList).Children {
		if id := datatype.AttributeID(n.El.Uint); def.Attribute(id) == nil && id < spec.AttrGeneratedCommandList {
			t.Errorf("%s lists attribute 0x%04X, which the node's version does not have", def.Name, id)
		}
	}
	for _, n := range read(spec.AttrAcceptedCommandList).Children {
		if id := datatype.CommandID(n.El.Uint); def.Command(id, spec.Request) == nil {
			t.Errorf("%s accepts command 0x%02X, which the node's version does not have", def.Name, id)
		}
	}
}

// checkHostClusters: of the host's clusters the endpoint serves those its
// node's version has, in the Descriptor's ServerList as in the report, which
// decides the others by the version.
func checkHostClusters(ctx context.Context, t *testing.T, p *fabrictest.Pair, ep datatype.EndpointNumber, lacking, there []datatype.ClusterID) {
	t.Helper()
	values, err := fabrictest.ReadCluster(ctx, p, ep, descriptor.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := descriptor.StateFrom(values)
	for _, id := range there {
		if !slices.Contains(st.ServerList, id) {
			t.Errorf("ServerList %v, want 0x%04X", st.ServerList, id)
		}
	}
	r := p.Device.Node().Surface()
	var decided []datatype.ClusterID
	for _, d := range r.Decisions {
		if d.Endpoint == "foreign" && d.Kind == surface.KindCluster && d.Reason.Code == surface.ReasonAbsentAtVersion {
			decided = append(decided, d.Cluster)
		}
	}
	if !slices.Equal(decided, lacking) {
		t.Errorf("the version decides the clusters %v, want %v", decided, lacking)
	}
	for _, id := range lacking {
		if slices.Contains(st.ServerList, id) {
			t.Errorf("ServerList %v, want none of 0x%04X", st.ServerList, id)
		}
		for _, e := range r.Effective.Endpoints {
			for _, c := range e.Clusters {
				if c.ID == id {
					t.Errorf("the report has cluster 0x%04X on %q", id, e.Key)
				}
			}
		}
	}
}

// TestAWithheldFeatureInTheNodesReport: a device that declares a feature the
// module withholds at the next version is not added, the node's report has the
// reason, and the node serves the rest.
func TestAWithheldFeatureInTheNodesReport(t *testing.T) {
	t.Parallel()
	versiontest.NextProfile()
	ctx := testContext(t)
	site := fabrictest.NewSite(t, fabrictest.Options{Version: versiontest.Next})
	p := site.CommissionedPair(fabrictest.PairOptions{
		Device:     fabrictest.Topology{Bridged: []node.Endpoint{newPlug(t)}},
		Controller: fabrictest.ControllerOptions{Version: versiontest.Next},
	})
	const circuit = ptdef.Feature(1 << 4)
	d, err := device.NewElectricalSensor(ctx, device.Options{
		Surface: surface.Policies{Version: versiontest.Next}, StableKey: device.StringKey("meter"), Name: "meter",
	}, ptdef.Declare{Features: ptdef.FeatureNodeTopology | circuit})
	if !errors.Is(err, surface.ErrWithheld) || !errors.Is(err, spec.ErrFeatureWithheld) || d == nil {
		t.Fatalf("NewElectricalSensor: %v, %v; want the withheld device", d, err)
	}
	if err := p.Device.Node().Aggregator().Add(ctx, d); !errors.Is(err, surface.ErrWithheld) {
		t.Errorf("Add: %v, want ErrWithheld", err)
	}
	r := p.Device.Node().Surface()
	is := func(e surface.Element) bool {
		return e.Endpoint == "meter" && e.Kind == surface.KindFeature && e.Cluster == ptdef.ClusterID && e.ID == uint32(circuit)
	}
	if !slices.ContainsFunc(r.Withheld, is) {
		t.Errorf("the report withholds %+v", r.Withheld)
	}
	if !slices.ContainsFunc(r.Decisions, func(d surface.Decision) bool {
		return is(d.Element) && d.Reason.Code == surface.ReasonWithheldAtVersion && d.Reason.Detail != ""
	}) {
		t.Errorf("no decision with the reason: %+v", r.Decisions)
	}
	if _, ok := p.Device.EndpointOf("meter"); ok {
		t.Error("the withheld device has an endpoint")
	}
}

// TestTheNextVersionKeepsGroupsComplete: at the next Matter version a plug
// serves Groups at revision 4 and accepts every command the definition has
// (notes/parity/by_design.md BD-Matter-Preview17-Groups).
func TestTheNextVersionKeepsGroupsComplete(t *testing.T) {
	t.Parallel()
	profile := versiontest.NextProfile()
	ctx := testContext(t)
	plug, err := device.NewOnOffPlugInUnit(ctx, device.Options{Surface: surface.Policies{Version: versiontest.Next}, StableKey: device.StringKey("plug"), Name: "plug"})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{Version: versiontest.Next})
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{plug}}})
	ep, _ := p.Device.EndpointOf("plug")
	def := groupsdef.Definition(profile)
	if def.Revision != 4 {
		t.Errorf("the definition is at revision %d, want 4", def.Revision)
	}
	checkOnTheWire(ctx, t, p, ep, def)
	accepted, err := fabrictest.Read(ctx, p, client.AttributeAt(ep, def.ID, spec.AttrAcceptedCommandList))
	if err != nil {
		t.Fatal(err)
	}
	for i := range def.Commands {
		c := &def.Commands[i]
		if c.Direction == spec.Request && !slices.ContainsFunc(accepted.Value.Children, func(n spec.Node) bool { return n.El.Uint == uint64(c.ID) }) {
			t.Errorf("Groups does not accept %s", c.Name)
		}
	}
}
