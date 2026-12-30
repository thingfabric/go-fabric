// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// hostServer is a host's own cluster server.
type hostServer struct {
	id      uint32
	changed func()
}

func (*hostServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (*hostServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*hostServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (h *hostServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(h.id),
		Reportable: []datatype.AttributeID{0, 1},
	}
}

func (h *hostServer) OnMatterValueChanged(fn func(context.Context)) func() {
	cb := func() { fn(context.Background()) }
	h.changed = cb
	return func() { h.changed = nil }
}

var _ contract.ChangeNotifier = (*hostServer)(nil)

// TestFeatureSelection: a selection must pass the cluster's feature
// conformance and keep the features the device type mandates
// (OnOffServer.with("Lighting"), src/devices/dimmable-light.ts:52).
func TestFeatureSelection(t *testing.T) {
	t.Parallel()
	opts := testOptions("lamp")
	// Leaving out the mandated Lighting feature is refused, naming it.
	_, err := NewDimmableLight(context.Background(), opts, withFeatures(onoffdef.ClusterID, uint32(onoffdef.FeatureDeadFrontBehavior)))
	if !errors.Is(err, ErrConfiguration) || !strings.Contains(err.Error(), "OnOff feature LT") {
		t.Errorf("selection without LT: %v", err)
	}
	// A selection the cluster's conformance forbids is refused.
	_, err = NewDimmableLight(context.Background(), opts, withFeatures(onoffdef.ClusterID, uint32(onoffdef.FeatureLighting|onoffdef.FeatureOffOnly)))
	if !errors.Is(err, spec.ErrFeatureSelection) {
		t.Errorf("LT|OFFONLY: %v", err)
	}
	// A legal superset is accepted and served.
	d, err := NewDimmableLight(context.Background(), opts, withFeatures(onoffdef.ClusterID, uint32(onoffdef.FeatureLighting|onoffdef.FeatureDeadFrontBehavior)))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := d.OnOff().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(onoffdef.FeatureLighting|onoffdef.FeatureDeadFrontBehavior) {
		t.Errorf("FeatureMap %v", v)
	}
	// The mandated features alone, by default.
	d, err = NewDimmableLight(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := d.LevelControl().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(levelcontroldef.FeatureOnOff|levelcontroldef.FeatureLighting) {
		t.Errorf("LevelControl FeatureMap %v", v)
	}
	// A mandatory-with-extension cluster takes the host's selection.
	if _, err := NewSmokeCoAlarm(context.Background(), testOptions("alarm"), withFeatures(0x005C, 1)); err != nil {
		t.Errorf("SmokeCoAlarm with SMOKE: %v", err)
	}
}

// TestWithServerReplacesTheDefault: a host server takes the cluster's
// place; the typed accessor answers nil for a server of another type.
func TestWithServerReplacesTheDefault(t *testing.T) {
	t.Parallel()
	own := &hostServer{id: uint32(onoffdef.ClusterID)}
	d, err := NewDimmableLight(context.Background(), testOptions("lamp"), withServer(own))
	if err != nil {
		t.Fatal(err)
	}
	if d.Server(onoffdef.ClusterID) != own || d.OnOff().Underlying() != own {
		t.Error("the host's OnOff server is not mounted in place of the default")
	}
	if d.LevelControl() == nil {
		t.Error("the default LevelControl went missing")
	}
	if n := len(d.Servers()); n != 2 || !slices.Equal(serverIDs(d.MatterClusterServers()), []datatype.ClusterID{0x0006, 0x0008}) {
		t.Errorf("servers %v", serverIDs(d.Servers()))
	}
	// An optional cluster the host supplies is mounted.
	lc := &hostServer{id: uint32(levelcontroldef.ClusterID)}
	l, err := NewOnOffLight(context.Background(), testOptions("l"), withServer(lc))
	if err != nil || l.Server(levelcontroldef.ClusterID) != lc {
		t.Errorf("optional host LevelControl: %v", err)
	}
}

func serverIDs(servers []contract.ClusterServer) []datatype.ClusterID {
	out := make([]datatype.ClusterID, 0, len(servers))
	for _, s := range servers {
		out = append(out, s.MatterDescribe().ID)
	}
	return out
}

// TestOptionsRefused: options the type does not allow.
func TestOptionsRefused(t *testing.T) {
	t.Parallel()
	opts := testOptions("x")
	for name, tc := range map[string]struct {
		ty   *Type
		opts Options
		with []Declaration
		want string
	}{
		"nil type":         {nil, opts, nil, "no device type"},
		"no key":           {OnOffLightType(versiontest.Profile()), Options{Surface: surface.Policies{Version: surface.Matter16}}, nil, "needs a StableKey"},
		"nil server":       {OnOffLightType(versiontest.Profile()), opts, []Declaration{mountServer(nil)}, "HostServer(nil)"},
		"declared cluster": {OnOffLightType(versiontest.Profile()), opts, []Declaration{mountServer(&hostServer{id: 6})}, "declare it, onoffdef.Declare{HostServer"},
		"foreign cluster":  {OnOffLightType(versiontest.Profile()), opts, []Declaration{withOptional(0x0201)}, "no server cluster requirement for cluster 0x0201"},
		"assembler's":      {OnOffLightType(versiontest.Profile()), opts, []Declaration{withServer(&hostServer{id: 0x0003})}, "mounts Identify (0x0003) itself"},
		"features of host": {OnOffLightType(versiontest.Profile()), opts, []Declaration{withServer(&hostServer{id: 6}), withFeatures(6, 1)}, "Features for cluster 0x0006"},
		"initial of host":  {OnOffLightType(versiontest.Profile()), opts, []Declaration{withServer(&hostServer{id: 6}), withInitial(6, nil)}, "Initial for cluster 0x0006"},
		"bad initial":      {OnOffLightType(versiontest.Profile()), opts, []Declaration{withInitial(6, map[datatype.AttributeID]any{0: uint8(7)})}, "OnOff"},
		"no definition":    {RootNodeType(versiontest.Profile()), opts, nil, "no generated definition"},
	} {
		_, err := New(context.Background(), tc.ty, tc.opts, tc.with...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// A nil Declaration is ignored.
	if _, err := newWith(OnOffLightType(versiontest.Profile()), opts, nil); err != nil {
		t.Error(err)
	}
}

// TestOptionalClusterWithItsAlterations: LevelControl is optional on an
// OnOffLight and not mounted by default (src/devices/on-off-light.ts:111, 126-131);
// opted in, it carries the features the type mandates
// (src/devices/on-off-light.ts:83-91) and the host's initial values.
func TestOptionalClusterWithItsAlterations(t *testing.T) {
	t.Parallel()
	d, err := NewOnOffLight(context.Background(), testOptions("l"))
	if err != nil {
		t.Fatal(err)
	}
	if d.LevelControl() != nil {
		t.Fatal("LevelControl mounted by default")
	}
	d, err = NewOnOffLight(context.Background(), testOptions("l"), levelcontroldef.Declare{},
		withInitial(levelcontroldef.ClusterID, map[datatype.AttributeID]any{levelcontroldef.AttrCurrentLevel: uint8(42)}))
	if err != nil {
		t.Fatal(err)
	}
	lc := d.LevelControl()
	for attr, want := range map[datatype.AttributeID]any{
		levelcontroldef.AttrCurrentLevel: uint8(42),
		spec.AttrFeatureMap:              uint32(levelcontroldef.FeatureOnOff | levelcontroldef.FeatureLighting),
	} {
		if v, _ := lc.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); v != want {
			t.Errorf("attribute 0x%04X = %v (%T), want %v", attr, v, v, want)
		}
	}
	// MinLevel and MaxLevel ("Rev >= v7, O") are mandatory at the
	// definition's revision 7 (cluster/spec resolves the revision
	// condition), so the defaults OnOffLight states for them apply
	// (on-off-light.ts: minLevel 1, maxLevel 254).
	for attr, want := range map[datatype.AttributeID]any{
		levelcontroldef.AttrMinLevel: uint8(1),
		levelcontroldef.AttrMaxLevel: uint8(254),
	} {
		if !slices.Contains(lc.Underlying().MatterDescribe().Attributes, attr) {
			t.Errorf("attribute 0x%04X not served", attr)
		}
		if v, _ := lc.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); v != want {
			t.Errorf("attribute 0x%04X = %v (%T), want %v", attr, v, v, want)
		}
	}
}

// TestDimmableLightServesMinAndMaxLevel: a default DimmableLight serves
// MinLevel 1 and MaxLevel 254, as matter.js's DimmableLightDevice does
// (dimmable-light.ts alterations; LevelControlServer.ts:114-121 sets both at
// initialisation, as revision 7 of the cluster has them mandatory).
func TestDimmableLightServesMinAndMaxLevel(t *testing.T) {
	t.Parallel()
	d, err := NewDimmableLight(context.Background(), testOptions("d"))
	if err != nil {
		t.Fatal(err)
	}
	lc := d.LevelControl()
	for attr, want := range map[datatype.AttributeID]any{
		levelcontroldef.AttrMinLevel: uint8(1),
		levelcontroldef.AttrMaxLevel: uint8(254),
	} {
		if v, _ := lc.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); v != want {
			t.Errorf("attribute 0x%04X = %v (%T), want %v", attr, v, v, want)
		}
	}
}

// TestElementAlterationsApply: an element a requirement makes mandatory is
// served, and its stated default is its initial value
// (ClusterRequirements.ts:151-176).
func TestElementAlterationsApply(t *testing.T) {
	t.Parallel()
	ty := &Type{Version: versiontest.Profile(), ID: 0xFFF0, Name: "Synthetic", Servers: []ClusterRequirement{{
		ID: levelcontroldef.ClusterID, Name: "LevelControl", Mandatory: true, Features: 0x3, FeatureNames: []string{"OO", "LT"},
		Elements: []ElementRequirement{
			{Element: schema.RequirementAttribute, Name: "MinLevel", ID: uint32(levelcontroldef.AttrMinLevel), Presence: PresenceMandatory, HasDefault: true, Default: 1},
			{Element: schema.RequirementAttribute, Name: "MaxLevel", ID: uint32(levelcontroldef.AttrMaxLevel), Presence: PresenceMandatory, HasDefault: true, Default: 254},
			{Element: schema.RequirementCommand, Name: "MoveToClosestFrequency", ID: uint32(levelcontroldef.CmdMoveToClosestFrequency), Presence: PresenceOptional},
			{Element: schema.RequirementEvent, Name: "None", ID: 0, Presence: PresenceUnchanged},
		},
		Definition: levelcontroldef.Definition(versiontest.Profile()),
	}}}
	d, err := New(context.Background(), ty, testOptions("s"))
	if err != nil {
		t.Fatal(err)
	}
	lc := d.Server(levelcontroldef.ClusterID)
	if v, _ := lc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), levelcontroldef.AttrMinLevel); v != uint8(1) {
		t.Errorf("MinLevel %v (%T)", v, v)
	}
	if v, _ := lc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), levelcontroldef.AttrMaxLevel); v != uint8(254) {
		t.Errorf("MaxLevel %v", v)
	}
	// A mandated element the feature selection disallows is refused.
	ty.Servers[0].Elements = append(ty.Servers[0].Elements,
		ElementRequirement{Element: schema.RequirementCommand, Name: "X", ID: 0x7F, Presence: PresenceMandatory},
		ElementRequirement{Element: schema.RequirementEvent, Name: "Y", ID: 0x7F, Presence: PresenceMandatory})
	if _, err := New(context.Background(), ty, testOptions("s")); !errors.Is(err, specserver.ErrUnknownElement) {
		t.Errorf("unknown mandated command: %v", err)
	}
}

// TestOnChangedFiresOnSet: OnChanged reaches the server's own change
// notification (events.onOff.onOff$Changed in matter.js).
func TestOnChangedFiresOnSet(t *testing.T) {
	t.Parallel()
	d, err := NewOnOffLight(context.Background(), testOptions("l"))
	if err != nil {
		t.Fatal(err)
	}
	var got [][]datatype.AttributeID
	stop := d.OnChanged(onoffdef.ClusterID, func(_ context.Context, change contract.Change) { ids := change.Attributes; got = append(got, ids) })
	_ = d.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(true)})
	if len(got) != 1 || !slices.Equal(got[0], []datatype.AttributeID{onoffdef.AttrOnOff}) {
		t.Errorf("notified %v", got)
	}
	stop()
	_ = d.OnOff().Set(context.Background(), onoffdef.Patch{OnOff: new(false)})
	if len(got) != 1 {
		t.Error("notified after unsubscribe")
	}
	// A ChangeNotifier server reports every attribute it reports.
	own := &hostServer{id: uint32(onoffdef.ClusterID)}
	h, err := NewOnOffLight(context.Background(), testOptions("h"), withServer(own))
	if err != nil {
		t.Fatal(err)
	}
	var ids []datatype.AttributeID
	h.OnChanged(onoffdef.ClusterID, func(_ context.Context, change contract.Change) { a := change.Attributes; ids = a })
	own.changed()
	if !slices.Equal(ids, []datatype.AttributeID{0, 1}) {
		t.Errorf("ChangeNotifier ids %v", ids)
	}
	// A cluster the device does not mount never fires.
	h.OnChanged(0x0201, func(context.Context, contract.Change) { t.Error("fired") })()
}

// TestParts: a part must be a component the type names; BridgedNode hosts
// any; cycles are refused; Spec carries parts recursively.
func TestParts(t *testing.T) {
	t.Parallel()
	light, _ := NewOnOffLight(context.Background(), testOptions("light"))
	ps, err := NewPowerSource(context.Background(), testOptions("ps"), withFeatures(0x002F, 1))
	if err != nil {
		t.Fatal(err)
	}
	// A simple device type that states no component refuses a part.
	if err := light.AddPart(ps.Device); !errors.Is(err, ErrComposition) {
		t.Errorf("OnOffLight took a PowerSource part: %v", err)
	}
	alarm, err := NewSmokeCoAlarm(context.Background(), testOptions("alarm"), withFeatures(0x005C, 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := alarm.AddPart(ps.Device); err != nil {
		t.Fatal(err)
	}
	if err := alarm.AddPart(ps.Device); err != nil || len(alarm.Parts()) != 1 {
		t.Errorf("a second add: %v, %d parts", err, len(alarm.Parts()))
	}
	if err := alarm.AddPart(nil); !errors.Is(err, ErrComposition) {
		t.Error("nil part accepted")
	}
	if err := alarm.AddPart(alarm.Device); !errors.Is(err, ErrComposition) {
		t.Error("self as part accepted")
	}
	// DimmableLight derives from OnOffLight; neither names a component.
	dim, _ := NewDimmableLight(context.Background(), testOptions("dim"))
	if err := dim.AddPart(light.Device); !errors.Is(err, ErrComposition) {
		t.Error("DimmableLight took a part")
	}
	node, err := NewBridgedNode(context.Background(), testOptions("node"))
	if err != nil {
		t.Fatal(err)
	}
	if err := node.AddPart(light.Device); err != nil {
		t.Errorf("BridgedNode refused an application part: %v", err)
	}
	if err := light.AddPart(node.Device); !errors.Is(err, ErrComposition) {
		t.Error("a cycle was accepted")
	}

	s := alarm.Spec()
	if len(s.Parts) != 1 || s.Parts[0].DeviceType != PowerSourceID || s.Parts[0].Source != ps.Device {
		t.Errorf("parts %+v", s.Parts)
	}
}

// TestSpec: Options map onto endpoint.Spec, and the device is the
// endpoint's source.
func TestSpec(t *testing.T) {
	t.Parallel()
	d, err := NewOnOffPlugInUnit(context.Background(), Options{
		Surface:   surface.Policies{Version: surface.Matter16},
		StableKey: endpoint.StringKey("k"), Name: "Plug", Vendor: "ACME", DeviceKey: KeyOf("dev-1"),
		Conditions: []string{"Active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.SetReachable(context.Background(), false)
	s := d.Spec()
	if s.StableKey != endpoint.StringKey("k") || s.FriendlyName != "Plug" || s.VendorName != "ACME" ||
		s.DeviceKey != KeyOf("dev-1") || s.Availability() || s.NodeLabel != "" ||
		!slices.Equal(s.DeviceConditions, []string{"Active"}) || s.DeviceType != OnOffPlugInUnitID {
		t.Errorf("spec %+v", s)
	}
	if s.Source != d.Device || d.MatterDeviceType() != OnOffPlugInUnitID {
		t.Error("the device is not the spec's source")
	}
	// The NodeLabel is the node's (it persists a Rename and a controller's
	// write); before the device is added Rename changes the name only.
	d.Rename(context.Background(), "Kitchen")
	if s := d.Spec(); s.FriendlyName != "Kitchen" || s.NodeLabel != "" {
		t.Errorf("after Rename: name %q, label %q", s.FriendlyName, s.NodeLabel)
	}
	topo := assemble(t, d.Device)
	if len(topo.Bridged()) != 1 || len(violationsOf(topo)) != 0 {
		t.Errorf("assembled %d endpoints, violations %v", len(topo.Bridged()), violationsOf(topo))
	}
}

// TestTypeLookups covers the registry and the requirement lookups.
func TestTypeLookups(t *testing.T) {
	t.Parallel()
	if ty, ok := Lookup(versiontest.Profile(), DimmableLightID); !ok || ty.ID != DimmableLightID {
		t.Error("Lookup(versiontest.Profile(), uint32(DimmableLight))")
	}
	if _, ok := Lookup(versiontest.Profile(), datatype.DeviceTypeID(0xFFFF)); ok {
		t.Error("Lookup(versiontest.Profile(), uint32(0xFFFF))")
	}
	if typesAt(versiontest.Profile()).byName["Nope"] != nil {
		t.Error("typesAt(versiontest.Profile()).byName[Nope]")
	}
	r, ok := DimmableLightType(versiontest.Profile()).Server(levelcontroldef.ClusterID)
	if !ok {
		t.Fatal("no LevelControl requirement")
	}
	if _, ok := DimmableLightType(versiontest.Profile()).Server(0x0201); ok {
		t.Error("Thermostat requirement on a light")
	}
	if e, ok := r.Element(schema.RequirementAttribute, uint32(levelcontroldef.AttrMinLevel)); !ok || e.Default != 1 {
		t.Errorf("MinLevel %+v", e)
	}
	if _, ok := r.Element(schema.RequirementCommand, uint32(levelcontroldef.AttrMinLevel)); ok {
		t.Error("command 2 found")
	}
	if got := featureNames(&ClusterRequirement{FeatureNames: []string{"A"}}, 1); !slices.Equal(got, []string{"A"}) {
		t.Errorf("featureNames without definition %v", got)
	}
}

// TestTypedDefault covers each attribute kind a numeric default converts
// to.
func TestTypedDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind spec.Kind
		v    float64
		want any
		ok   bool
	}{
		{spec.KindUint, 3, uint64(3), true},
		{spec.KindUint, -1, nil, false},
		{spec.KindInt, -3, int64(-3), true},
		{spec.KindFloat64, 1.5, 1.5, true},
		{spec.KindBool, 1, nil, false},
	} {
		got, ok := typedDefault(&spec.Attribute{Type: spec.Type{Kind: tc.kind}}, tc.v)
		if got != tc.want || ok != tc.ok {
			t.Errorf("kind %d %v: %v %v", tc.kind, tc.v, got, ok)
		}
	}
	if _, ok := typedDefault(nil, 1); ok {
		t.Error("nil attribute")
	}
}

// TestFeatureMasksMatchTheDefinitions: every generated mandated-feature
// mask is the features named, through the definition's Feature list.
func TestFeatureMasksMatchTheDefinitions(t *testing.T) {
	t.Parallel()
	for _, ty := range Types(versiontest.Profile()) {
		for _, r := range ty.Servers {
			if r.Definition == nil {
				continue
			}
			var mask uint32
			for _, name := range r.FeatureNames {
				f := r.Definition.Feature(name)
				if f == nil {
					t.Errorf("%s %s: no feature %s", ty.Name, r.Name, name)
					continue
				}
				mask |= f.Mask()
			}
			if mask != r.Features {
				t.Errorf("%s %s: Features 0x%X, the names say 0x%X", ty.Name, r.Name, r.Features, mask)
			}
			if r.Definition.ID != r.ID {
				t.Errorf("%s %s: definition of 0x%04X", ty.Name, r.Name, r.Definition.ID)
			}
		}
	}
}

// descriptorClientList reads the assembled Descriptor ClientList of the
// endpoint whose source is d.
func descriptorClientList(t *testing.T, topo *endpoint.Topology, d *Device) []datatype.ClusterID {
	t.Helper()
	for _, ep := range topo.Endpoints {
		if ep.Source != contract.EndpointSource(d) {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			if srv.MatterDescribe().ID == 0x001D {
				v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
				l, ok := v.([]datatype.ClusterID)
				if !ok {
					t.Fatalf("ClientList reads %T, want []datatype.ClusterID", v)
				}
				return l
			}
		}
	}
	t.Fatal("no Descriptor for the device")
	return nil
}

// TestClientListCarriesTheMandatoryClientClusters: the device type's
// mandatory client clusters reach the Descriptor's ClientList
// (MutableEndpoint.ts:53-61, DescriptorServer.ts:289-295) — OtaRequestor's
// OtaSoftwareUpdateProvider, Doorbell's Chime; a type with only optional
// clients declares none.
func TestClientListCarriesTheMandatoryClientClusters(t *testing.T) {
	t.Parallel()
	ota, err := NewOtaRequestor(context.Background(), testOptions("ota"), withServer(&hostServer{id: 0x002A}))
	if err != nil {
		t.Fatal(err)
	}
	bell, err := NewDoorbell(context.Background(), testOptions("bell"))
	if err != nil {
		t.Fatal(err)
	}
	light, _ := NewOnOffLight(context.Background(), testOptions("light"))
	if got := ota.Spec().ClientClusters; !slices.Equal(got, []datatype.ClusterID{0x0029}) {
		t.Errorf("OtaRequestor ClientClusters %v", got)
	}
	if light.Spec().ClientClusters != nil {
		t.Error("OnOffLight declares a client cluster")
	}
	topo := assemble(t, ota.Device, bell.Device, light.Device)
	for d, want := range map[*Device][]datatype.ClusterID{ota.Device: {0x0029}, bell.Device: {0x0556}, light.Device: nil} {
		if got := descriptorClientList(t, topo, d); !slices.Equal(got, want) {
			t.Errorf("%s ClientList %v, want %v", d.Type().Name, got, want)
		}
	}
}

// TestDefaultSelectionKeepsTheClusterMandatedFeatures: EnergyEvse's PREF
// ("M" in the cluster) is in its default selection, so the type constructs
// with defaults.
func TestDefaultSelectionKeepsTheClusterMandatedFeatures(t *testing.T) {
	t.Parallel()
	d, err := NewEnergyEvse(context.Background(), testOptions("evse"), req("EnergyEvse")...)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := d.EnergyEvse().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(evsedef.FeatureChargingPreferences) {
		t.Errorf("EnergyEvse FeatureMap %v", v)
	}
}

// TestWithElements: optional attributes of a default server are served,
// the cluster is mounted; features in it, or a host server for the
// cluster, are refused.
func TestWithElements(t *testing.T) {
	t.Parallel()
	el := withElements(epmdef.ClusterID, specserver.Selection{Attributes: []datatype.AttributeID{epmdef.AttrVoltage}})
	d, err := NewElectricalSensor(context.Background(), testOptions("s"), req("ElectricalSensor", feat(0x009C, ptdef.FeatureNodeTopology), acPower, el,
		withElements(epmdef.ClusterID, specserver.Selection{Attributes: []datatype.AttributeID{epmdef.AttrActiveCurrent}}))...)
	if err != nil {
		t.Fatal(err)
	}
	epm := d.ElectricalPowerMeasurement()
	if s := epm.Underlying().(*specserver.Server); !s.Serves(epmdef.AttrVoltage) || !s.Serves(epmdef.AttrActiveCurrent) {
		t.Error("the elements opted in are not served")
	}
	if _, err := NewElectricalSensor(context.Background(), testOptions("s"), req("ElectricalSensor", feat(0x009C, ptdef.FeatureNodeTopology),
		withElements(epmdef.ClusterID, specserver.Selection{Features: 2}))...); !errors.Is(err, ErrConfiguration) {
		t.Errorf("features through WithElements: %v", err)
	}
	if _, err := NewElectricalSensor(context.Background(), testOptions("s"), req("ElectricalSensor", feat(0x009C, ptdef.FeatureNodeTopology),
		withServer(&hostServer{id: uint32(epmdef.ClusterID)}), el)...); !errors.Is(err, ErrConfiguration) {
		t.Errorf("WithElements with a host server: %v", err)
	}
}
