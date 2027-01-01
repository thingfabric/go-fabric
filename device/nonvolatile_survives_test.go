// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store/memstore"
)

// nvPlace is a nonvolatile attribute a node serves.
type nvPlace struct {
	endpoint  datatype.EndpointNumber
	cluster   datatype.ClusterID
	attribute datatype.AttributeID
}

// nvRun is a node with one device of a type, on the stores of the runs before.
type nvRun struct {
	n       *node.Node
	servers map[nvPlace]contract.ClusterServer
}

func startNVRun(t *testing.T, name string, build func() *device.Device, st *memstore.Store, eps endpoint.Store) *nvRun {
	t.Helper()
	n, err := node.New(t.Context(), node.Config{
		Surface:            device.SurfaceOf(name),
		Commissioning:      node.Commissioning{Passcode: 20202021, Discriminator: 3840, PBKDFIterations: 1000, Salt: []byte("SPAKE2P Key Salt")},
		ProductDescription: node.ProductDescription{VendorID: 0xFFF1, ProductID: 0x8001},
		BasicInformation: node.BasicInformation{
			VendorName: "go-fabric test", ProductName: "test", NodeLabel: "test", SerialNumber: "1",
			HardwareVersion: 1, HardwareVersionString: "1", SoftwareVersion: 1, SoftwareVersionString: "1",
		},
		Store:   node.StorePorts{Credentials: st, Endpoints: eps},
		Logger:  slog.New(slog.DiscardHandler),
		Network: node.Network{Listen: "127.0.0.1:0", PreferIPv4: true, MDNS: node.MDNSAdvertiser{Advertiser: mdns.NewNoop()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	if d := build(); d != nil {
		if err := n.Aggregator().Add(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := &nvRun{n: n, servers: map[nvPlace]contract.ClusterServer{}}
	for _, ep := range n.Bridge().Topology().Endpoints {
		for _, srv := range endpoint.ClusterServers(ep) {
			def := spec.DefinitionsOf(versiontest.Profile()).Cluster(srv.MatterDescribe().ID)
			if def == nil {
				continue
			}
			for i := range def.Attributes {
				a := &def.Attributes[i]
				if _, served := nvValue(srv, a.ID); served && nvKept(a) {
					r.servers[nvPlace{ep.ID, def.ID, a.ID}] = srv
				}
			}
		}
	}
	return r
}

// nvKept reports an attribute the specification has outlive a restart. One of a fabric
// is its store's.
func nvKept(a *spec.Attribute) bool {
	return a.Quality.NonVolatile && a.Access.Fabric != spec.FabricScoped
}

func nvValue(srv contract.ClusterServer, id datatype.AttributeID) (any, bool) {
	return srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
}

func (r *nvRun) values() map[nvPlace]any {
	out := map[nvPlace]any{}
	for p, srv := range r.servers {
		out[p], _ = nvValue(srv, p.attribute)
	}
	return out
}

func nvName(p nvPlace) (string, *spec.Attribute) {
	def := spec.DefinitionsOf(versiontest.Profile()).Cluster(p.cluster)
	a := def.Attribute(p.attribute)
	return def.Name + "." + a.Name, a
}

// otherValues are values of a's type beside now.
func otherValues(a *spec.Attribute, now any) []any {
	out := make([]any, 0, 16)
	switch a.Type.Kind {
	case spec.KindBool:
		out = append(out, true, false)
	case spec.KindUint, spec.KindBitmap:
		for _, v := range []uint64{1, 2, 3, 5, 20, 100, 200, 250, 1000, 5000, 7000} {
			out = append(out, v)
		}
	case spec.KindInt:
		for _, v := range []int64{1, 2, 5, 20, 100, 1000, 2100, 2500, 7000, 16000, -1, -5} {
			out = append(out, v)
		}
	case spec.KindEnum:
		for i := range a.Type.Enum.Values {
			out = append(out, a.Type.Enum.Values[i].Value)
		}
	case spec.KindString:
		out = append(out, "kept", "en-US", "XX")
	case spec.KindBytes:
		out = append(out, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	default: // a list or a struct: nvTakesNoValue
	}
	if a.Quality.Nullable {
		out = append(out, nil)
	}
	return slices.DeleteFunc(out, func(v any) bool { return fmt.Sprint(v) == fmt.Sprint(now) })
}

// nvOutcomes are what became of the nonvolatile attributes.
type nvOutcomes struct {
	mu              sync.Mutex
	survived        map[string]bool
	lost, unchanged map[string]string
}

// run changes every nonvolatile attribute of a device, restarts the node with the device
// declared anew and compares.
func (o *nvOutcomes) run(t *testing.T, name string, build func() *device.Device) {
	t.Helper()
	st, eps := memstore.New(), epmem.New()
	first := startNVRun(t, name, build, st, eps)
	fresh := first.values()
	for p, srv := range first.servers {
		n, a := nvName(p)
		var last error
		for _, v := range otherValues(a, fresh[p]) {
			if last = specserver.SetPatch(t.Context(), srv, specbase.Values{p.attribute: v}); errors.Is(last, specserver.ErrNotHeld) {
				_, last = specserver.RestorePatch(t.Context(), srv, specbase.Values{p.attribute: v})
			}
			if last == nil {
				break
			}
		}
		if got, _ := nvValue(srv, p.attribute); reflect.DeepEqual(got, fresh[p]) {
			o.mu.Lock()
			o.unchanged[n] = fmt.Sprintf("on %s: %v", name, last)
			o.mu.Unlock()
		}
	}
	want := first.values()
	if err := first.n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := startNVRun(t, name, build, st, eps).values()
	o.mu.Lock()
	defer o.mu.Unlock()
	for p, v := range want {
		switch n, _ := nvName(p); {
		case reflect.DeepEqual(v, fresh[p]):
		case reflect.DeepEqual(v, got[p]):
			o.survived[n] = true
		default:
			o.lost[n] = fmt.Sprintf("on %s: %v, then %v, and %v after the restart", name, fresh[p], v, got[p])
		}
	}
}

// What becomes of a nonvolatile attribute in TestNonVolatileSurvives.
const (
	nvSurvives  = "survives the restart"
	nvElsewhere = "starts from its declaration"
	nvUntouched = "takes no value of this test"
	nvUnserved  = "served by no device of this test"
)

// nvListed is the list n stands in; every other attribute survives.
func nvListed(cluster, attribute string) string {
	for what, list := range map[string]map[string][]string{nvElsewhere: nvStartsFromDeclaration, nvUntouched: nvTakesNoValue, nvUnserved: nvServedByNone} {
		if slices.Contains(list[cluster], attribute) {
			return what
		}
	}
	return nvSurvives
}

// nvStartsFromDeclaration are the attributes whose value is not the node's to keep: the
// border router, the Joint Fabric datastore and the configuration state them at every
// start (keptElsewhere and keptElsewhereClusters in node/nonvolatile.go).
var nvStartsFromDeclaration = map[string][]string{
	"ContentLauncher":              {"SupportedStreamingProtocols"},
	"JointFabricDatastore":         {"AnchorNodeId", "AnchorRootCa", "AnchorVendorId", "FriendlyName"},
	"PowerSource":                  {"Order"},
	"ThreadBorderRouterManagement": {"ActiveDatasetTimestamp", "InterfaceEnabled", "PendingDatasetTimestamp"},
}

// nvTakesNoValue are the attributes this test found no second value for: lists and
// structs, those a command or the node's own counters move, and those with one
// supported value in the fixtures. That they survive is not shown here.
var nvTakesNoValue = map[string][]string{
	"ApplicationLauncher":           {"CatalogList"},
	"BasicInformation":              {"ConfigurationVersion", "Location", "NodeLabel"},
	"BooleanStateConfiguration":     {"AlarmsEnabled"},
	"BridgedDeviceBasicInformation": {"ConfigurationVersion", "NodeLabel"},
	"CameraAvStreamManagement":      {"AllocatedAudioStreams", "AllocatedSnapshotStreams", "AllocatedVideoStreams", "MicrophoneVolumeLevel", "StreamUsagePriorities", "Viewport"},
	"ColorControl":                  {"ColorTemperatureMireds"},
	"ContentLauncher":               {"AcceptHeader"},
	"EnergyEvse":                    {"ChargingEnabledUntil", "DischargingEnabledUntil", "MaximumChargeCurrent", "MaximumDischargeCurrent", "MinimumChargeCurrent"},
	"FixedLabel":                    {"LabelList"},
	"GeneralDiagnostics":            {"RebootCount", "TotalOperationalHours"},
	"JointFabricDatastore":          {"AdminList", "EndpointBindingList", "EndpointGroupIdList", "GroupKeySetList", "GroupList", "NodeAclList", "NodeEndpointList", "NodeKeySetList", "NodeList", "Status"},
	"LocalizationConfiguration":     {"ActiveLocale"},
	"OccupancySensing":              {"PhysicalContactOccupiedToUnoccupiedDelay", "PirOccupiedToUnoccupiedDelay", "UltrasonicOccupiedToUnoccupiedDelay"},
	"OperationalCredentials":        {"CommissionedFabrics", "TrustedRootCertificates"},
	"PowerSourceConfiguration":      {"Sources"},
	"PumpConfigurationAndControl":   {"ControlMode", "EffectiveControlMode"},
	"Thermostat":                    {"ControlSequenceOfOperation", "MinSetpointDeadBand"},
	"ThreadNetworkDirectory":        {"PreferredExtendedPanId", "ThreadNetworks"},
	"TimeFormatLocalization":        {"ActiveCalendarType"},
	"UserLabel":                     {"LabelList"},
	"WiFiNetworkManagement":         {"PassphraseSurrogate", "Ssid"},
}

// nvServedByNone are the attributes no device of this test serves: of a cluster or a
// feature the module has no server for or the device types forbid, or one that needs a
// port or a configuration the fixtures do not have. That they survive is not shown here.
var nvServedByNone = map[string][]string{
	"AmbientContextSensing":                           {"HoldTime", "ObjectCountConfig"},
	"BasicInformation":                                {"LocalConfigDisabled"},
	"BridgedDeviceBasicInformation":                   {"LocalConfigDisabled", "Location"},
	"CameraAvSettingsUserLevelManagement":             {"DptzStreams", "MptzPosition", "MptzPresets"},
	"CameraAvStreamManagement":                        {"HdrModeEnabled", "ImageFlipHorizontal", "ImageFlipVertical", "ImageRotation", "ImageRotationDiscreteAngles", "LocalSnapshotRecordingEnabled", "LocalVideoRecordingEnabled", "MicrophoneAgcEnabled", "NightVision", "NightVisionIllum", "SoftLivestreamPrivacyModeEnabled", "SoftRecordingPrivacyModeEnabled", "SpeakerMuted", "SpeakerVolumeLevel", "StatusLightBrightness", "StatusLightEnabled"},
	"DeviceEnergyManagementMode":                      {"CurrentMode", "OnMode", "StartUpMode"},
	"DishwasherMode":                                  {"CurrentMode", "OnMode", "StartUpMode"},
	"EnergyEvseMode":                                  {"OnMode", "StartUpMode"},
	"EnergyPreference":                                {"CurrentEnergyBalance", "CurrentLowPowerModeSensitivity"},
	"GeneralCommissioning":                            {"RecoveryIdentifier", "TcAcceptedVersion", "TcAcknowledgements", "TcAcknowledgementsRequired", "TcMinRequiredVersion", "TcUpdateDeadline"},
	"IcdManagement":                                   {"IcdCounter"},
	"LaundryWasherMode":                               {"CurrentMode", "OnMode", "StartUpMode"},
	"MicrowaveOvenMode":                               {"OnMode", "StartUpMode"},
	"OvenMode":                                        {"CurrentMode", "OnMode", "StartUpMode"},
	"PowerTopology":                                   {"ActiveEndpoints"},
	"PushAvStreamTransport":                           {"CurrentConnections"},
	"RefrigeratorAndTemperatureControlledCabinetMode": {"CurrentMode", "OnMode", "StartUpMode"},
	"RvcCleanMode":                                    {"CurrentMode", "OnMode", "StartUpMode"},
	"RvcRunMode":                                      {"OnMode", "StartUpMode"},
	"Thermostat":                                      {"AcCapacity", "AcCapacityFormat", "AcCompressorType", "AcLouverPosition", "AcRefrigerantType", "AcType", "ActivePresetHandle", "ActiveScheduleHandle", "EmergencyHeatDelta", "OccupiedSetback", "Presets", "RemoteSensing", "Schedules", "SetpointHoldExpiryTimestamp", "ThermostatSuggestions", "UnoccupiedSetback"},
	"TimeSynchronization":                             {"DefaultNtp", "DstOffset", "TimeZone", "TrustedTimeSource"},
	"TlsCertificateManagement":                        {"ProvisionedClientCertificates", "ProvisionedRootCertificates"},
	"TlsClientManagement":                             {"ProvisionedEndpoints"},
	"ValveConfigurationAndControl":                    {"DefaultOpenLevel"},
	"WaterHeaterMode":                                 {"OnMode", "StartUpMode"},
	"WaterTankLevelMonitoring":                        {"LastChangedTime"},
	"WindowCovering":                                  {"CurrentPositionTiltPercent100ths", "CurrentPositionTiltPercentage", "NumberOfActuationsLift", "NumberOfActuationsTilt"},
	"ZoneManagement":                                  {"Sensitivity", "Triggers", "Zones"},
}

// TestNonVolatileSurvives: a nonvolatile attribute that changed has its value after the
// node was started again with the device declared anew, for every device type and, for
// an attribute no fixture serves, a device built to serve it. An attribute this does
// not hold for, or is not shown for, is listed; a listed one that survives is an error.
func TestNonVolatileSurvives(t *testing.T) { //nolint:tparallel // what follows needs the results of the types
	t.Parallel()
	o := &nvOutcomes{survived: map[string]bool{}, lost: map[string]string{}, unchanged: map[string]string{}}
	types := device.Types(versiontest.Profile())
	t.Run("types", func(t *testing.T) {
		for _, ty := range types {
			t.Run(ty.Name, func(t *testing.T) {
				t.Parallel()
				o.run(t, ty.Name, func() *device.Device { return device.BuildFixture(t, ty.Name) })
			})
		}
	})
	defs := spec.DefinitionsOf(versiontest.Profile())
	for id := range versiontest.Profile().Clusters() {
		def := defs.Cluster(id)
		if def == nil {
			continue
		}
		for i := range def.Attributes {
			a := &def.Attributes[i]
			n := def.Name + "." + a.Name
			if !nvKept(a) {
				continue
			}
			var initial []any
			if vs := otherValues(a, "none"); len(vs) > 0 {
				initial = vs[:1]
			}
			for _, ty := range types {
				if o.survived[n] {
					break
				}
				name := ty.Name
				if device.BuildFixture(t, name) != nil && device.BuildServing(t, name, def, a.ID, initial) != nil {
					o.run(t, name, func() *device.Device { return device.BuildServing(t, name, def, a.ID, initial) })
					break
				}
			}
			want := nvSurvives
			switch {
			case o.survived[n]:
			case o.lost[n] != "":
				want = nvElsewhere
			case o.unchanged[n] != "":
				want = nvUntouched
			default:
				want = nvUnserved
			}
			if listed := nvListed(def.Name, a.Name); listed != want {
				t.Errorf("%s: %s, listed as: %s (%s%s)", n, want, listed, o.lost[n], o.unchanged[n])
			}
		}
	}
}
