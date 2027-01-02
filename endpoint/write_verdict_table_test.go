// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/internal/failsafetest"

	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/boolcfg"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lightpkg "thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/netinfra"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	boolcfgdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lwc "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	ncdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	occdef "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// verdictCase is one writable kit server and a value its attribute does
// not hold when the server is built.
type verdictCase struct {
	// typ is the server's type as the source guard below keys it: its
	// directory under cluster/ and its name.
	typ   string
	root  bool // on the root endpoint, where the server keeps its own version
	build func(t *testing.T) contract.ClusterServer
	attr  datatype.AttributeID
	value any
}

// verdictCases are the hand-written writable kit servers, and
// specserver.Server, whose verdict every generated server and every server that
// delegates to one takes.
func verdictCases() []verdictCase {
	must := func(t *testing.T, srv contract.ClusterServer, err error) contract.ClusterServer {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	return []verdictCase{
		{"core.AccessControl", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Version: versiontest.Profile(), Store: &memACL{}})
			return must(t, s, err)
		}, acldef.AttrAcl, []acldef.AccessControlEntryStruct{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{0x112233}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct]()}}},
		{"core.AccessControl", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Version: versiontest.Profile(), Store: &memACL{}})
			return must(t, s, err)
		}, acldef.AttrExtension, []acldef.AccessControlExtensionStruct{{Data: []byte{0x17, 0x18}}}},
		{"core.GroupKeyManagement", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewGroupKeyManagement(mattercore.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: &memGroupKeys{}})
			return must(t, s, err)
		}, gkmdef.AttrGroupKeyMap, []gkmdef.GroupKeyMapStruct{{GroupId: 0x0100, GroupKeySetId: 1}}},
		{"core.OTASoftwareUpdateRequestor", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewOTASoftwareUpdateRequestor(mattercore.OTARequestorConfig{
				Version:         versiontest.Profile(),
				NodeInformation: func() mattercore.OTANodeInformation { return mattercore.OTANodeInformation{VendorID: 0xFFF1} },
				DownloadDir:     t.TempDir(),
				Logger:          slog.New(slog.DiscardHandler),
			})
			if err == nil {
				t.Cleanup(func() { _ = s.Stop(context.Background()) })
			}
			return must(t, s, err)
		}, otadef.AttrDefaultOtaProviders, spec.List[otadef.ProviderLocation]{{ProviderNodeId: 0xAA}}},
		{"core.BasicInformation", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewBasicInformation(mattercore.BasicInformationConfig{Version: versiontest.Profile(), VendorID: 0x1234, ProductID: 0x5678, NodeLabel: "bridge", VendorName: "go-fabric", ProductName: "bridge"})
			return must(t, s, err)
		}, basicdef.AttrNodeLabel, "lamp"},
		{"core.GeneralCommissioning", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewGeneralCommissioning(mattercore.GeneralCommissioningConfig{Version: versiontest.Profile(), BasicInformation: failsafetest.BasicInformation(t), FailSafeContext: &failsafetest.Role{}})
			return must(t, s, err)
		}, gcdef.AttrBreadcrumb, uint64(7)},
		{"core.NetworkCommissioning", true, func(*testing.T) contract.ClusterServer {
			return mustNew(mattercore.NewNetworkCommissioning(mattercore.NetworkCommissioningConfig{Version: versiontest.Profile()}))
		}, ncdef.AttrInterfaceEnabled, false},
		{"core.WiFiNetworkCommissioning", true, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewWiFiNetworkCommissioning(mattercore.WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: switchingWiFi{}})
			return must(t, s, err)
		}, ncdef.AttrInterfaceEnabled, false},
		{"core.Identify", false, func(*testing.T) contract.ClusterServer {
			return mustNew(mattercore.NewIdentify(mattercore.IdentifyConfig{Version: versiontest.Profile()}))
		}, identifydef.AttrIdentifyTime, uint16(600)},
		{"core.BridgedDeviceBasicInformation", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewBridgedDeviceBasicInformation(mattercore.BridgedConfig{Version: versiontest.Profile(), UniqueID: "u-1", NodeLabel: "lamp"})
			return must(t, s, err)
		}, bdbidef.AttrNodeLabel, "desk"},
		{
			"core.Binding", false, func(*testing.T) contract.ClusterServer { return sourcedBinding() },
			bindingdef.AttrBinding,
			spec.List[bindingdef.TargetStruct]{{Node: new(datatype.NodeID(0x1234)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6))}},
		},
		// boolcfg.Server re-publishes the field after an accepted
		// CurrentSensitivityLevel write: its own verdict.
		{"boolcfg.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := boolcfg.New(boolcfg.Config{Version: versiontest.Profile(), Features: boolcfgdef.FeatureSensitivityLevel, SupportedSensitivityLevels: 3})
			return must(t, s, err)
		}, boolcfgdef.AttrCurrentSensitivityLevel, uint8(2)},
		{"cover.WindowCoveringServer", false, func(*testing.T) contract.ClusterServer {
			return mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 0b101}))
		}, wcdef.AttrMode, uint8(1)},
		{"light.ColorControlServer", false, func(*testing.T) contract.ClusterServer {
			return mustServer(lightpkg.New(lightpkg.Config{Version: versiontest.Profile()}))
		}, ccdef.AttrOptions, uint8(1)},
		{"levelcontrol.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: levelcontroldef.FeatureOnOff})
			return must(t, s, err)
		}, levelcontroldef.AttrOptions, uint8(1)},
		{"thermo.ThermostatServer", false, func(*testing.T) contract.ClusterServer {
			return mustServer(thermo.NewThermostat(thermo.ThermostatConfig{
				Version:  versiontest.Profile(),
				Features: tdef.FeatureHeating, AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000, InitialHeatingSetpoint: 2000,
			}))
		}, tdef.AttrOccupiedHeatingSetpoint, int16(2100)},
		{"valve.Server", false, func(*testing.T) contract.ClusterServer {
			return mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: &heldValve{}}))
		}, valvedef.AttrDefaultOpenDuration, uint32(30)},
		{"fan.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: &heldFan{}, Sequence: fandef.FanModeSequenceOffLowMedHigh, SpeedMax: 3})
			return must(t, s, err)
		}, fandef.AttrFanMode, uint8(fandef.FanModeHigh)},
		{"sensing.Occupancy", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := sensing.NewOccupancy(sensing.OccupancyConfig{Version: versiontest.Profile(), Features: occdef.FeaturePassiveInfrared, Attributes: []datatype.AttributeID{occdef.AttrHoldTime}})
			return must(t, s, err)
		}, occdef.AttrHoldTime, uint16(5)},
		{"appliance.WasherServer", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := appliance.NewLaundryWasherControls(appliance.WasherConfig{
				Version:         versiontest.Profile(),
				Features:        lwc.FeatureRinse,
				SupportedRinses: []lwc.NumberOfRinsesEnum{lwc.NumberOfRinsesNormal, lwc.NumberOfRinsesExtra},
				NumberOfRinses:  lwc.NumberOfRinsesNormal,
			})
			return must(t, s, err)
		}, lwc.AttrNumberOfRinses, uint8(lwc.NumberOfRinsesExtra)},
		{"appliance.DryerServer", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := appliance.NewLaundryDryerControls(appliance.DryerConfig{Version: versiontest.Profile(), SupportedDrynessLevels: []ldc.DrynessLevelEnum{ldc.DrynessLevelLow, ldc.DrynessLevelExtra}})
			return must(t, s, err)
		}, ldc.AttrSelectedDrynessLevel, uint8(ldc.DrynessLevelExtra)},
		{"netinfra.ThreadDirectoryServer", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			mem := netinfra.NewMemoryThreadNetworkStore(0)
			if err := mem.SaveNetwork(context.Background(), threadPanID, threadDataset()); err != nil {
				t.Fatal(err)
			}
			s, err := netinfra.NewThreadDirectory(context.Background(), netinfra.ThreadDirectoryConfig{Version: versiontest.Profile(), Store: mem})
			return must(t, s, err)
		}, tdir.AttrPreferredExtendedPanId, threadPanID},
		{"pump.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			p := func(v int16) *int16 { return &v }
			u := func(v uint16) *uint16 { return &v }
			s, err := pump.New(pump.Config{
				Version:  versiontest.Profile(),
				Source:   &heldPump{},
				Features: pumpdef.FeatureConstantSpeed,
				Limits:   pump.Limits{MaxPressure: p(1000), MaxSpeed: u(3000), MinConstSpeed: u(500), MaxConstSpeed: u(2500)},
			})
			return must(t, s, err)
		}, pumpdef.AttrOperationMode, uint8(pumpdef.OperationModeMaximum)},
		{"alarm.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: &heldAlarm{}, Features: smokedef.FeatureSmokeAlarm, Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel}})
			return must(t, s, err)
		}, smokedef.AttrSmokeSensitivityLevel, uint8(smokedef.SensitivityLow)},
		{"onoff.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, Bridged: true})
			return must(t, s, err)
		}, onoffdef.AttrOnTime, uint16(7)},
		{"specserver.Server", false, func(t *testing.T) contract.ClusterServer {
			t.Helper()
			s, err := mattercore.NewUserLabel(mattercore.UserLabelConfig{Version: versiontest.Profile()})
			return must(t, s, err)
		}, userlabeldef.AttrLabelList, spec.List[userlabeldef.LabelStruct]{{Label: "a", Value: "v"}}},
	}
}

// TestKitWriteVerdictParity: every hand-written writable kit server, served
// through the dispatcher — on a bridged endpoint, whose cluster versions
// the endpoint keeps, or on the root, where the server keeps its own —
// answers a write of a value it does not hold as changed, advancing the
// served DataVersion once, and the same write again as unchanged, leaving
// it. matter.js advances a datasource's version only for a commit that
// changed a value (advanceVersion, Datasource.ts:1672-1673 at 2fc8945be)
// and holds an equal value as no change
// (#noteIfChanged, Datasource.ts:1692-1697). A server that answered unchanged for
// every write would leave its cluster's version where it is for good and
// report none of its writes; this table is what fails then.
func TestKitWriteVerdictParity(t *testing.T) {
	t.Parallel()
	for _, c := range verdictCases() {
		t.Run(c.typ, func(t *testing.T) {
			t.Parallel()
			srv := c.build(t)
			if got := typeKey(srv); got != c.typ {
				t.Fatalf("the case builds %s, not %s", got, c.typ)
			}
			ep := uint16(2)
			eps := []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, {Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}}
			if c.root {
				ep = 0
				root := &Endpoint{Version: versiontest.Profile(), ID: 0}
				root.PublishClusterServers([]contract.ClusterServer{srv})
				eps = []*Endpoint{root}
			}
			d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile(), Endpoints: eps, VendorID: 0xFFF1, ProductID: 0x8000})
			d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}})
			path := concreteAttrPath(datatype.EndpointNumber(ep), srv.MatterDescribe().ID, c.attr)
			for i, want := range []bool{true, false} {
				before, ok := d.CurrentDataVersion(context.Background(), datatype.EndpointNumber(ep), path.Cluster)
				if !ok {
					t.Fatalf("no DataVersion for 0x%04X on endpoint %d", path.Cluster, ep)
				}
				out := im.HandleWrite(caseCtx(false), d, contract.SubjectOf(caseCtx(false)), im.WriteRequest{Writes: []im.AttributeWrite{writeOf(path, c.value)}})
				if len(out.Results) != 1 || out.Results[0].Status != contract.StatusSuccess || out.Results[0].Commit == nil {
					t.Fatalf("write %d of %v: %+v", i+1, c.value, out.Results)
				}
				changed := len(out.Results[0].Commit.Changed) > 0
				after, _ := d.CurrentDataVersion(context.Background(), datatype.EndpointNumber(ep), path.Cluster)
				advances := after - before
				if wantAdv := map[bool]uint32{true: 1, false: 0}[want]; advances != datatype.DataVersion(wantAdv) || changed != want {
					t.Errorf("write %d of %v: DataVersion %d → %d, Commit names %v; want changed %v (%d advance)",
						i+1, c.value, before, after, out.Results[0].Commit.Changed, want, wantAdv)
				}
			}
		})
	}
}

// The two reasons a type that declares MatterWrite needs no verdict
// case. The guard below holds each exempt type's method body to its
// reason.
const (
	// exemptDelegates: the body is `return <recv>.srv.MatterWrite(…)`
	// — the verdict of the generated specserver.Server it wraps, which the table
	// holds.
	exemptDelegates = "delegates to its generated specserver.Server"
	// exemptRefuses: every return of the body names no changed attribute
	// (`return nil, …`) — the server stores no write (it refuses every
	// attribute, or accepts only the value it holds).
	exemptRefuses = "stores no write"
)

// verdictExempt are the types under cluster/ that declare
// MatterWrite and are in no verdict case, each with its reason.
var verdictExempt = map[string]string{
	"alarmbase.Server":                    exemptDelegates,
	"appliance.MicrowaveServer":           exemptDelegates,
	"camera.AvSettings":                   exemptDelegates,
	"camera.AvStream":                     exemptDelegates,
	"camera.Chime":                        exemptDelegates,
	"camera.Provider":                     exemptDelegates,
	"camera.PushTransport":                exemptDelegates,
	"camera.Requestor":                    exemptDelegates,
	"camera.Zones":                        exemptDelegates,
	"closure.ControlServer":               exemptRefuses,
	"closure.DimensionServer":             exemptRefuses,
	"core.Descriptor":                     exemptRefuses,
	"core.DiagnosticLogs":                 exemptRefuses,
	"core.EcosystemInformation":           exemptRefuses,
	"core.GeneralDiagnostics":             exemptRefuses,
	"core.Groupcast":                      exemptRefuses,
	"core.Groups":                         exemptRefuses,
	"core.ICDManagement":                  exemptRefuses,
	"core.Messages":                       exemptRefuses,
	"core.ScenesManagement":               exemptRefuses,
	"core.ThreadNetworkCommissioning":     exemptRefuses,
	"core.TimeSynchronization":            exemptRefuses,
	"energy.CommodityPriceServer":         exemptDelegates,
	"energy.CommodityTariffServer":        exemptDelegates,
	"energy.DeviceEnergyManagementServer": exemptDelegates,
	"energy.EvseServer":                   exemptDelegates,
	"energy.GridConditionsServer":         exemptDelegates,
	"energy.PreferenceServer":             exemptDelegates,
	"energy.WaterHeaterManagementServer":  exemptDelegates,
	"filter.Server":                       exemptDelegates,
	"jointfabric.Administrator":           exemptDelegates,
	"jointfabric.Datastore":               exemptDelegates,
	"measurement.readOnly":                exemptRefuses,
	"modebase.Server":                     exemptRefuses,
	"modeselect.Server":                   exemptRefuses,
	"netinfra.WiFiManagementServer":       exemptDelegates,
	"opstate.Server":                      exemptRefuses,
	"sensing.AmbientContext":              exemptDelegates,
	"servicearea.Server":                  exemptRefuses,
	"thermo.TemperatureControlServer":     exemptRefuses,
	"threadbr.DiagnosticsServer":          exemptDelegates,
	"threadbr.ManagementServer":           exemptDelegates,
	"tls.CertificateManagement":           exemptDelegates,
	"tls.ClientManagement":                exemptDelegates,
	"core.AdministratorCommissioning":     exemptRefuses,
	"core.OperationalCredentials":         exemptRefuses,
}

// TestEveryWriteVerdictIsInTheTable: every type under cluster/ that
// declares MatterWrite is a verdict case or is exempt with its reason, and
// every exempt type still declares it — so a server whose verdict no test
// checks cannot be added unnoticed. Types are keyed by their directory: a
// hand-written package and its generated definition under spec/ share a
// name and must not stand in for each other.
func TestEveryWriteVerdictIsInTheTable(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "cluster")
	declared := map[string]string{} // "dir.Type" → its body's shape
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "MatterWrite" {
				continue
			}
			typ := fn.Recv.List[0].Type
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			if ident, ok := typ.(*ast.Ident); ok {
				declared[filepath.ToSlash(rel)+"."+ident.Name] = bodyShape(fn.Body)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cased := map[string]bool{}
	for _, c := range verdictCases() {
		cased[c.typ] = true
	}
	for typ, shape := range declared {
		reason, exempt := verdictExempt[typ]
		switch {
		case cased[typ] && exempt:
			t.Errorf("%s is a verdict case and exempt: remove it from verdictExempt", typ)
		case !cased[typ] && !exempt:
			t.Errorf("%s declares MatterWrite and is in no verdict case and not exempt", typ)
		case exempt && shape != reason:
			t.Errorf("%s is exempt because it %s, and its MatterWrite does not read so (%q): give it a verdict case", typ, reason, shape)
		}
	}
	for typ := range verdictExempt {
		if _, ok := declared[typ]; !ok {
			t.Errorf("%s is exempt and declares no MatterWrite: remove the entry", typ)
		}
	}
	for typ := range cased {
		if _, ok := declared[typ]; !ok {
			t.Errorf("%s is a verdict case and declares no MatterWrite", typ)
		}
	}
	if len(declared) < 70 {
		t.Fatalf("found %d types declaring MatterWrite under cluster/, expected the kit's servers", len(declared))
	}
}

// bodyShape names a MatterWrite body that is one of the two exempt
// shapes, and "its own verdict" for any other.
func bodyShape(body *ast.BlockStmt) string {
	if body == nil {
		return "its own verdict"
	}
	if len(body.List) == 1 {
		if ret, ok := body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if call, ok := ret.Results[0].(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MatterWrite" {
					if recv, ok := sel.X.(*ast.SelectorExpr); ok && recv.Sel.Name == "srv" {
						return exemptDelegates
					}
				}
			}
		}
	}
	refuses, returns := true, 0
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		returns++
		if len(ret.Results) != 2 {
			refuses = false
			return false
		}
		if id, ok := ret.Results[0].(*ast.Ident); !ok || id.Name != "nil" {
			refuses = false
		}
		return false
	})
	if refuses && returns > 0 {
		return exemptRefuses
	}
	return "its own verdict"
}

// typeKey is srv's type as the source guard keys it.
func typeKey(srv any) string {
	rt := reflect.TypeOf(srv)
	for rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	return strings.TrimPrefix(rt.PkgPath(), "thingfabric.dev/go-fabric/cluster/") + "." + rt.Name()
}

// memACL is a fabric's ACL held in memory.
type memACL struct {
	noACLExtensions
	mu   sync.Mutex
	acls map[uint8][]store.ACLEntry
}

func (m *memACL) ListACL(_ context.Context, f datatype.FabricIndex) ([]store.ACLEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.ACLEntry(nil), m.acls[uint8(f)]...), nil
}

func (m *memACL) ReplaceACL(_ context.Context, f datatype.FabricIndex, e []store.ACLEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.acls == nil {
		m.acls = map[uint8][]store.ACLEntry{}
	}
	m.acls[uint8(f)] = append([]store.ACLEntry(nil), e...)
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*memACL) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return []store.FabricRecord{{FabricIndex: 1}}, nil
}

// memGroupKeys holds a GroupKeyMap in memory; it keeps no key sets.
type memGroupKeys struct {
	mu   sync.Mutex
	maps []store.GroupKeyMapping
}

func (*memGroupKeys) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	return []store.FabricRecord{{FabricIndex: 1}}, nil
}

func (*memGroupKeys) ListGroupTable(context.Context, datatype.FabricIndex) ([]store.GroupTableEntry, error) {
	return nil, nil
}

func (m *memGroupKeys) UpsertGroupKeySet(context.Context, store.GroupKeySet) error { return nil }
func (m *memGroupKeys) GetGroupKeySet(context.Context, datatype.FabricIndex, uint16) (store.GroupKeySet, error) {
	return store.GroupKeySet{}, store.ErrGroupKeySetNotFound
}

func (m *memGroupKeys) ListGroupKeySets(context.Context, datatype.FabricIndex) ([]store.GroupKeySet, error) {
	return nil, nil
}

func (m *memGroupKeys) RemoveGroupKeySet(context.Context, datatype.FabricIndex, uint16) error {
	return nil
}

func (m *memGroupKeys) SetGroupKeyMapping(_ context.Context, g store.GroupKeyMapping) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, h := range m.maps {
		if h.FabricIndex == g.FabricIndex && h.GroupID == g.GroupID {
			m.maps[i] = g
			return nil
		}
	}
	m.maps = append(m.maps, g)
	return nil
}

func (m *memGroupKeys) RemoveGroupKeyMapping(_ context.Context, f datatype.FabricIndex, group datatype.GroupID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, h := range m.maps {
		if h.FabricIndex == f && h.GroupID == group {
			m.maps = append(m.maps[:i], m.maps[i+1:]...)
			return nil
		}
	}
	return nil
}

func (m *memGroupKeys) ReplaceGroupKeyMappings(_ context.Context, f datatype.FabricIndex, mappings []store.GroupKeyMapping) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.maps[:0]
	for _, h := range m.maps {
		if h.FabricIndex != f {
			kept = append(kept, h)
		}
	}
	for _, g := range mappings {
		g.FabricIndex = f
		kept = append(kept, g)
	}
	m.maps = kept
	return nil
}

func (m *memGroupKeys) ListGroupKeyMappings(_ context.Context, f datatype.FabricIndex) ([]store.GroupKeyMapping, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.GroupKeyMapping
	for _, h := range m.maps {
		if h.FabricIndex == f {
			out = append(out, h)
		}
	}
	return out, nil
}

// switchingWiFi is a Wi-Fi driver that switches its interface.
type switchingWiFi struct{}

func (switchingWiFi) ScanNetworks(context.Context, []byte) (status uint8, debugText string, results []contract.WiFiScanResult) {
	return 0, "", nil
}

func (switchingWiFi) ConnectNetwork(context.Context, []byte, []byte) (status uint8, debugText string, errorValue int32) {
	return 0, "", 0
}
func (switchingWiFi) SetInterfaceEnabled(context.Context, bool) error { return nil }

// heldValve is a valve whose DefaultOpenDuration a write sets.
type heldValve struct {
	mu       sync.Mutex
	duration *uint32
}

func (*heldValve) CurrentState(context.Context) (valvedef.ValveStateEnum, bool) {
	return valvedef.ValveStateClosed, true
}
func (*heldValve) TargetState(context.Context) (valvedef.ValveStateEnum, bool) { return 0, false }
func (*heldValve) OpenDuration(context.Context) (uint32, bool)                 { return 0, false }
func (*heldValve) RemainingDuration(context.Context) (uint32, bool)            { return 0, false }
func (v *heldValve) DefaultOpenDuration(context.Context) (uint32, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.duration == nil {
		return 0, false
	}
	return *v.duration, true
}

func (v *heldValve) SetDefaultOpenDuration(_ context.Context, s *uint32) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.duration = s
	return nil
}
func (*heldValve) Open(context.Context, valvedef.OpenRequest) error { return nil }
func (*heldValve) Close(context.Context) error                      { return nil }

// heldFan is a fan whose FanMode a write sets.
type heldFan struct {
	mu sync.Mutex
	st fandef.State
}

func (f *heldFan) FanState(context.Context) fandef.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *heldFan) ApplyFanSettings(_ context.Context, p fandef.Patch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.FanMode != nil {
		f.st.FanMode = *p.FanMode
	}
	return nil
}

// heldPump is a pump whose OperationMode a write sets.
type heldPump struct {
	mu sync.Mutex
	st pumpdef.State
}

func (p *heldPump) PumpState(context.Context) pumpdef.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st
}

func (p *heldPump) SetOperationMode(_ context.Context, m pumpdef.OperationModeEnum) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.st.OperationMode = m
	return nil
}

// heldAlarm is an alarm whose SmokeSensitivityLevel a write sets; it
// starts at Standard.
type heldAlarm struct {
	mu  sync.Mutex
	set bool
	st  smokedef.State
}

func (a *heldAlarm) SmokeCOState(context.Context) smokedef.State {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.set {
		a.st.SmokeSensitivityLevel, a.set = smokedef.SensitivityStandard, true
	}
	return a.st
}

func (a *heldAlarm) SetSmokeSensitivityLevel(_ context.Context, level smokedef.SensitivityEnum) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.SmokeSensitivityLevel, a.set = level, true
	return nil
}

// threadPanID and threadDataset are a stored Thread network, the
// operational dataset connectedhomeip's ThreadNetworkDirectory test
// stores (cluster/netinfra threaddir_chip_test.go dataset).
var threadPanID = []byte{0x39, 0x75, 0x8e, 0xc8, 0x14, 0x4b, 0x07, 0xfb}

func threadDataset() []byte {
	out := []byte{0x0e, 0x08, 0, 0, 0, 0, 0, 0, 0, 1, 0x00, 0x03, 0x00, 0x00, 0x0f, 0x35, 0x04, 0x07, 0xff, 0xf8, 0x00, 0x02, 0x08}
	out = append(out, threadPanID...)
	return append(out,
		0x07, 0x08, 0xfd, 0xf1, 0xf1, 0xad, 0xd0, 0x79, 0x7d, 0xc0,
		0x05, 0x10, 0xf3, 0x66, 0xce, 0xc7, 0xa4, 0x46, 0xba, 0xb9, 0x78, 0xd9, 0x0d, 0x27, 0xab, 0xe3, 0x8f, 0x23,
		0x03, 0x0f, 0x4f, 0x70, 0x65, 0x6e, 0x54, 0x68, 0x72, 0x65, 0x61, 0x64, 0x2d, 0x35, 0x39, 0x33, 0x38,
		0x01, 0x02, 0x59, 0x38,
		0x04, 0x10, 0x3c, 0xa6, 0x7c, 0x96, 0x9e, 0xfb, 0x0d, 0x0c, 0x74, 0xa4, 0xd8, 0xee, 0x92, 0x3b, 0x57, 0x6c,
		0x0c, 0x04, 0x02, 0xa0, 0xf7, 0xf8,
	)
}
