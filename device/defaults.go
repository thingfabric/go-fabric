// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	acfdef "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	boolcfgdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	meteringdef "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	pricedef "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	dwadef "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	griddef "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	hepadef "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	washerdef "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	rfadef "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	switchdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	tadef "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tuidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	tbrmdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	tnddef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	tdirdef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	wifimgmtdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	switchserver "thingfabric.dev/go-fabric/cluster/switch"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/onoffseam"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/schema"
)

// defaultBuild is what a cluster's default server is built from: the
// definition, the feature and element selection the device type and the
// host make, the initial values, the device's clock, and the servers of the
// device built before it (the endpoint's other clusters a server couples
// to).
type defaultBuild struct {
	// ctx is New's: a factory that reads a host port or the store while
	// it builds the server reads it under ctx.
	ctx context.Context //nolint:containedctx // New's, for the one build call
	// version is the Matter version the device is built at; def the
	// cluster's definition in it.
	version *schema.VersionProfile
	def     *spec.Cluster
	opts    specserver.Selection
	clock   clock.Clock
	sibling func(clusterID datatype.ClusterID) contract.ClusterServer
	// deviceType is the device's type id; key its StableKey, which names
	// what a server persists (a lock's records, a keypad lockout).
	deviceType datatype.DeviceTypeID
	key        string
	// ports is the cluster's typed declaration (<cluster>def.Declare),
	// nil without one; transitions is its Transitions.
	ports       any
	transitions bool
	// initial are the values the server starts with; a factory deletes
	// the ones it consumes as configuration, and the rest are set through
	// the server's SetAttributes.
	initial map[datatype.AttributeID]any
	// logger receives the server's diagnostics ([Options].Logger).
	logger *slog.Logger
	// bind registers a subscription the server holds on a host port:
	// subscribe runs once New built the device and again when a node
	// adds it after a detach, and the unsubscribe it returns runs when
	// the node removes the device or stops, so a refused or removed
	// device leaves none behind. Nil drops the registration.
	bind func(subscribe func() (unsubscribe func()))
}

// serverFactory builds a cluster's default server.
type serverFactory func(b defaultBuild) (contract.ClusterServer, error)

// ErrSelectionNotServed is a selection the cluster's self-held server does
// not serve, wrapping the server's reason. A cluster the host declared —
// a Declare with a port, or with features the kit's server takes without
// one — fails the device's construction with it: the host asked for the
// self-held server. For the device type's default selection the cluster
// keeps the generated server and the kit logs one Info line
// (device.default_server.generated).
var ErrSelectionNotServed = errors.New("device: the self-held server does not serve the selection")

// notServed wraps a self-held server's refusal of the selection.
func notServed(err error) error { return fmt.Errorf("%w: %w", ErrSelectionNotServed, err) }

// selfHeldDefaults is the device kit's list of self-held defaults: every
// cluster for which the module has a server with its own command logic
// that runs on its own state, built here with the device type's feature
// selection and the device's clock — matter.js's default behaviors of the
// generated device files (packages/node/src/devices/dimmable-light.ts:
// 103-116 mounts LevelControlServer, OnOffServer, …; ADR 0018 decision 2:
// the self-held servers are the defaults once they hold their state). Every
// other cluster gets the generated [specserver.Server], its commands
// unimplemented until the host registers them; a self-held server that
// needs a host port to run (a mover, an actuator, a measurement source) is
// a default once the device's declaration carries the port
// (<cluster>def.Declare), and the generated server until then.
//
// A self-held server is the default where it serves the selection the
// device type and the host make — its FeatureMap and every attribute,
// command and event the selection mandates; a selection it does not serve
// (WindowCovering's AbsolutePosition, a LevelControl with Frequency)
// keeps the generated server ([ErrSelectionNotServed]), so no selection
// that built a device before is refused now.
//
// The table is hand-written: each entry maps the selection onto its
// server's own configuration, which no generator knows.
//
// The fabric-scoped clusters, whose generated server [specserver.New]
// refuses ([specserver.ErrFabricScoped]), take the core server here where it
// holds its own state: Binding and EcosystemInformation.
// OtaSoftwareUpdateRequestor has none: its server needs the node's
// connector to reach a provider (node/ota.go), so a device that mounts it —
// OtaRequestor — answers [ErrNoDefaultServer] and the host supplies it
// as the cluster's declared HostServer.
var selfHeldDefaults = joinDefaults(
	kitDefaults, modeDefaults, declaredDefaults, opstateDefaults, sensingDefaults, mediaDefaults, cameraDefaults, jointFabricDefaults,
)

// joinDefaults is every family's factories in one table. A cluster has one
// default, so two families naming the same one is a mistake in the source.
func joinDefaults(families ...map[datatype.ClusterID]serverFactory) map[datatype.ClusterID]serverFactory {
	out := map[datatype.ClusterID]serverFactory{}
	for _, family := range families {
		for id, f := range family {
			if _, twice := out[id]; twice {
				panic(fmt.Sprintf("device: cluster 0x%04X has two default servers", uint32(id)))
			}
			out[id] = f
		}
	}
	return out
}

// kitDefaults are the servers no family's file lists.
var kitDefaults = map[datatype.ClusterID]serverFactory{
	onoffdef.ClusterID:      newOnOffServer,                // OnOff: cluster/onoff, matter.js OnOffServer.ts.
	lvldef.ClusterID:        newLevelControlServer,         // LevelControl: cluster/levelcontrol.New, matter.js LevelControlServer.ts.
	bindingdef.ClusterID:    newBindingServer,              // Binding: cluster/core.Binding, matter.js BindingServer.ts.
	switchdef.ClusterID:     newSwitchServer,               // Switch: cluster/switch, matter.js SwitchServer.ts.
	doorlockdef.ClusterID:   newDoorLockServer,             // DoorLock: cluster/lock, matter.js DoorLockServer.ts.
	wcdef.ClusterID:         newWindowCoveringServer,       // WindowCovering: cluster/cover, matter.js WindowCoveringServer.ts.
	thermostatdef.ClusterID: newThermostatServer,           // Thermostat: cluster/thermo, matter.js ThermostatServer.ts.
	ccdef.ClusterID:         newColorControlServer,         // ColorControl: cluster/light, matter.js ColorControlServer.ts.
	ecodef.ClusterID:        newEcosystemInformationServer, // EcosystemInformation: cluster/core.EcosystemInformation.
	fixedlabeldef.ClusterID: newFixedLabelServer,           // FixedLabel: cluster/core.NewFixedLabel, matter.js FixedLabelServer.ts.
	userlabeldef.ClusterID:  newUserLabelServer,            // UserLabel: cluster/core.NewUserLabel, matter.js UserLabelServer.ts.

	// The servers that run on a host port the declaration carries
	// (defaults_ports.go).
	fandef.ClusterID: newFanControlServer, // FanControl: cluster/fan, matter.js FanControlServer.ts.

	// The network-infrastructure servers after connectedhomeip
	// (defaults_netinfra.go).
	wifimgmtdef.ClusterID: newWiFiManagementServer,  // WiFiNetworkManagement: cluster/netinfra.
	tdirdef.ClusterID:     newThreadDirectoryServer, // ThreadNetworkDirectory: cluster/netinfra, Declare.ThreadNetworkStore.

	// The Thread Border Router servers over the declared BorderRouter
	// (defaults_threadbr.go).
	tbrmdef.ClusterID: newThreadBorderRouterManagementServer, // ThreadBorderRouterManagement: cluster/threadbr, Declare.BorderRouter.
	tnddef.ClusterID:  newThreadNetworkDiagnosticsServer,     // ThreadNetworkDiagnostics: cluster/threadbr, the management server's BorderRouter.

	// The appliance, sensor-configuration and energy servers
	// (defaults_appliance.go).
	washerdef.ClusterID:   newLaundryWasherControlsServer,                          // LaundryWasherControls: cluster/appliance.
	rfadef.ClusterID:      alarmServer,                                             // RefrigeratorAlarm: cluster/alarmbase.
	dwadef.ClusterID:      alarmServer,                                             // DishwasherAlarm: cluster/alarmbase.
	tadef.ClusterID:       alarmServer,                                             // TemperatureAlarm: cluster/alarmbase.
	hepadef.ClusterID:     filterServer(filter.NewHepaFilterMonitoring),            // HepaFilterMonitoring: cluster/filter.
	acfdef.ClusterID:      filterServer(filter.NewActivatedCarbonFilterMonitoring), // ActivatedCarbonFilterMonitoring: cluster/filter.
	boolcfgdef.ClusterID:  newBooleanStateConfigurationServer,                      // BooleanStateConfiguration: cluster/boolcfg.
	pricedef.ClusterID:    newCommodityPriceServer,                                 // CommodityPrice: cluster/energy.
	evsedef.ClusterID:     newEnergyEvseServer,                                     // EnergyEvse: cluster/energy.
	griddef.ClusterID:     newGridConditionsServer,                                 // ElectricalGridConditions: cluster/energy.
	tuidef.ClusterID:      newThermostatUIServer,                                   // ThermostatUserInterfaceConfiguration: cluster/thermo.
	meteringdef.ClusterID: newCommodityMeteringServer,                              // CommodityMetering: cluster/energy.
}

// coupledLast are the defaults built after the device's other servers,
// because they couple to them: LevelControl follows OnOff and moves
// ColorControl's colour temperature; ThreadNetworkDiagnostics reads the
// ThreadBorderRouterManagement server's border router;
// PushAvStreamTransport validates against CameraAvStreamManagement and
// ZoneManagement.
var coupledLast = []datatype.ClusterID{lvldef.ClusterID, tnddef.ClusterID, padef.ClusterID}

// buildOrder returns the indexes of reqs in the order their defaults are
// built: the type's order, the coupled clusters last.
func buildOrder(reqs []ClusterRequirement) []int {
	order := make([]int, 0, len(reqs))
	var last []int
	for i := range reqs {
		if slices.Contains(coupledLast, reqs[i].ID) {
			last = append(last, i)
			continue
		}
		order = append(order, i)
	}
	return append(order, last...)
}

// cluster is the cluster b builds a server of; 0 for a build without a
// definition (a test's).
func (b defaultBuild) cluster() datatype.ClusterID {
	if b.def == nil {
		return 0
	}
	return b.def.ID
}

// newBindingServer is the module's Binding server ([core.NewBinding]), the
// default matter.js mounts where the device type — or Base, for a type
// that would miss it — mandates Binding
// (support/codegen/src/endpoints/RequirementGenerator.ts:143-155, 187-188;
// packages/node/src/devices/on-off-sensor.ts:91 `mandatory: { Identify:
// IdentifyServer, Binding: BindingServer }`; packages/node/src/endpoints/
// base.ts:15-19, 39 BindingServer as the default implementation). It keeps
// its own list and data version.
func newBindingServer(b defaultBuild) (contract.ClusterServer, error) {
	return core.NewBinding(core.BindingConfig{Version: b.version})
}

// newFixedLabelServer is the module's FixedLabel server
// ([core.NewFixedLabel]), empty; the declaration's Initial.LabelList is
// set on it as its labels. Base-optional on every device type (base.go).
func newFixedLabelServer(b defaultBuild) (contract.ClusterServer, error) {
	return core.NewFixedLabel(core.FixedLabelConfig{Version: b.version})
}

// newUserLabelServer is the module's UserLabel server
// ([core.NewUserLabel]): a controller's write is held to the label limit
// (UserLabelServer.ts), the declaration's Initial.LabelList is its first
// list, and a node persists the list under the device's key
// (node/persist.go, persistUserLabels). Base-optional on every device type.
func newUserLabelServer(b defaultBuild) (contract.ClusterServer, error) {
	return core.NewUserLabel(core.UserLabelConfig{Version: b.version})
}

// newEcosystemInformationServer is the module's EcosystemInformation
// server ([core.NewEcosystemInformation]) over empty directories, the state
// matter.js's default server starts with
// (packages/node/src/behaviors/ecosystem-information/
// EcosystemInformationServer.ts:14, no server logic; both attributes are
// lists). A host whose bridged device belongs to an ecosystem supplies its
// own server over its directory as the declared HostServer.
func newEcosystemInformationServer(b defaultBuild) (contract.ClusterServer, error) {
	return core.NewEcosystemInformation(core.EcosystemInformationConfig{Version: b.version, Directory: emptyEcosystem{}})
}

// emptyEcosystem is an ecosystem directory with no devices and no
// locations.
type emptyEcosystem struct{}

func (emptyEcosystem) EcosystemDevices(context.Context) []ecodef.EcosystemDeviceStruct { return nil }

func (emptyEcosystem) EcosystemLocations(context.Context) []ecodef.EcosystemLocationStruct {
	return nil
}

// newOnOffServer is the module's OnOff server ([onoff.New]). A device of
// this layer sits under the Aggregator, so StartUpOnOff is not applied
// (OnOffServer.ts:38, `!this.endpoint.ownerOfType(AggregatorEndpoint)`).
// Its countdown runs on the device's clock, the node's once it is added.
// A declared Sink (onoffdef.Declare) switches the device; the
// declaration's Initial reaches the server through applyInitial.
func newOnOffServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := onoff.Config{
		Version:    b.version,
		Features:   onoffdef.Feature(b.opts.Features),
		Bridged:    true,
		TimeSource: b.clock,
	}
	if d, ok := b.ports.(onoffdef.Declare); ok && d.Sink != nil {
		cfg.Sink = d.Sink
	}
	return onoff.New(cfg)
}

// newLevelControlServer is the module's LevelControl server that holds its
// own level ([levelcontrol.New]), with the endpoint's OnOff and
// ColorControl servers to couple to: its "with On/Off" commands switch
// OnOff, OnOff turning on moves to OnLevel, and the CoupleColorTempToLevel
// option moves the colour temperature — matter.js LevelControlServer's
// couplings (LevelControlServer.ts:144-146, :661-757, :786-797 at
// 2fc8945be). The level changes at once, matter.js's default
// (managedTransitionTimeHandling false, :917), unless the declaration asks for Transitions. A
// declared LevelSource (levelcontroldef.Declare) is the device's level:
// the server drives it instead of holding one. A declared Ramp is a device
// that ramps by itself: the server drives the kit's NativeSource on it. A
// declared LevelWriter is asked for the levels the server holds itself, and is
// refused beside either.
func newLevelControlServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(lvldef.Declare)
	if d.Ramp != nil && d.LevelSource != nil {
		return nil, fmt.Errorf("%w: levelcontrol: Ramp and LevelSource are exclusive", ErrConfiguration)
	}
	if d.Ramp != nil && d.Transitions {
		return nil, fmt.Errorf("%w: levelcontrol: Ramp and Transitions are exclusive", ErrConfiguration)
	}
	if d.LevelWriter != nil && (d.Ramp != nil || d.LevelSource != nil) {
		return nil, fmt.Errorf("%w: levelcontrol: LevelWriter is for the level the server holds and excludes LevelSource and Ramp", ErrConfiguration)
	}
	if d.Ramp != nil {
		d.LevelSource = nativeSource(b, d.Ramp)
	}
	if d.LevelSource != nil {
		return newLevelControlPortServer(b, d)
	}
	// Bridged as onoff.Config is (newOnOffServer): every device the kit
	// builds is added under the Aggregator, where matter.js does not apply
	// StartUpCurrentLevel (LevelControlServer.ts:224).
	cfg := levelcontrol.HeldConfig{Version: b.version, Features: lvldef.Feature(b.opts.Features), LevelWriter: d.LevelWriter, Clock: b.clock, ManageTransitions: b.transitions, Bridged: true}
	cfg.OnOffTransitionTime, cfg.DefaultMoveRate = optionalLevelAttributes(b)
	if srv := b.sibling(onoffdef.ClusterID); srv != nil {
		cfg.OnOff = onOffOf(srv)
	}
	if ct, ok := b.sibling(ccdef.ClusterID).(levelcontrol.ColorTemperatureCoupling); ok {
		cfg.ColorTemperature = ct
	}
	srv, err := levelcontrol.New(cfg)
	if errors.Is(err, levelcontrol.ErrFeatures) {
		return nil, notServed(err)
	}
	return srv, err
}

// newColorControlServer is the module's ColorControl server
// ([light.New]), gated on the endpoint's OnOff for the
// ExecuteIfOff option (ColorControlServer.ts #optionsAllowExecution). Its
// commands apply their target at once, matter.js's default
// (managedTransitionTimeHandling false). Bridged as onoff.Config and
// levelcontrol.HeldConfig are: every device the kit builds is added under
// the Aggregator, where matter.js does not apply
// StartUpColorTemperatureMireds (ColorControlServer.ts:427-431 at
// 2fc8945be, `!this.endpoint.ownerOfType(AggregatorEndpoint)`).
func newColorControlServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := light.Config{Version: b.version, Features: ccdef.Feature(b.opts.Features), Clock: b.clock, ManageTransitions: b.transitions, Bridged: true, Logger: b.logger}
	if srv := b.sibling(onoffdef.ClusterID); srv != nil {
		cfg.OnOff = onOffOf(srv)
	}
	colorConfigFrom(&cfg, b.initial)
	if err := colorPointsFrom(&cfg, b.initial); err != nil {
		return nil, err
	}
	srv, err := light.New(cfg)
	if errors.Is(err, light.ErrColorFeatures) {
		return nil, notServed(err)
	}
	if err != nil {
		return nil, err
	}
	if d, ok := b.ports.(ccdef.Declare); ok {
		if d.ColorTemperatureWriter != nil {
			srv.SetWriter(d.ColorTemperatureWriter)
		}
		if d.ColorWriter != nil {
			srv.SetColorWriter(d.ColorWriter)
		}
	}
	return srv, nil
}

// colorConfigFrom takes the ColorControl configuration the declaration's
// Initial states — the physical colour-temperature range, the coupling
// floor, the colour the light starts with and its mode — into cfg, whose
// fields name them otherwise.
func colorConfigFrom(cfg *light.Config, initial map[datatype.AttributeID]any) {
	for id, dst := range map[datatype.AttributeID]*uint16{
		ccdef.AttrColorTempPhysicalMinMireds: &cfg.MinMireds, ccdef.AttrColorTempPhysicalMaxMireds: &cfg.MaxMireds,
		ccdef.AttrColorTemperatureMireds: &cfg.InitialMireds, ccdef.AttrCoupleColorTempToLevelMinMireds: &cfg.CoupleColorTempToLevelMinMireds,
		ccdef.AttrCurrentX: &cfg.InitialX, ccdef.AttrCurrentY: &cfg.InitialY, ccdef.AttrEnhancedCurrentHue: &cfg.InitialEnhancedHue,
	} {
		if v, ok := consumeMax(initial, id, math.MaxUint16); ok {
			*dst = uint16(v) //nolint:gosec // consumeMax held it to 0xFFFF
		}
	}
	for id, dst := range map[datatype.AttributeID]*uint8{ccdef.AttrCurrentHue: &cfg.InitialHue, ccdef.AttrCurrentSaturation: &cfg.InitialSaturation} {
		if v, ok := consume8(initial, id); ok {
			*dst = v
		}
	}
	// The mode the light starts in: EnhancedColorMode, else ColorMode (the
	// two read the same but for the enhanced hue mode).
	mode, ok := consume8(initial, ccdef.AttrEnhancedColorMode)
	if m, has := consume8(initial, ccdef.AttrColorMode); has && !ok {
		mode, ok = m, true
	}
	if ok {
		m := ccdef.EnhancedColorModeEnum(mode)
		cfg.InitialColorMode = &m
	}
}

// colorPointsFrom takes the colour points the declaration's Initial
// supplies into cfg: a primary is supplied when its X or Y is, its
// Intensity null unless stated; the primaries are numbered without a gap,
// so NumberOfPrimaries counts exactly the PrimaryN the server lists. The
// white point and the colour points follow the same rule.
func colorPointsFrom(cfg *light.Config, initial map[datatype.AttributeID]any) error {
	primaries := [][3]datatype.AttributeID{
		{ccdef.AttrPrimary1X, ccdef.AttrPrimary1Y, ccdef.AttrPrimary1Intensity},
		{ccdef.AttrPrimary2X, ccdef.AttrPrimary2Y, ccdef.AttrPrimary2Intensity},
		{ccdef.AttrPrimary3X, ccdef.AttrPrimary3Y, ccdef.AttrPrimary3Intensity},
		{ccdef.AttrPrimary4X, ccdef.AttrPrimary4Y, ccdef.AttrPrimary4Intensity},
		{ccdef.AttrPrimary5X, ccdef.AttrPrimary5Y, ccdef.AttrPrimary5Intensity},
		{ccdef.AttrPrimary6X, ccdef.AttrPrimary6Y, ccdef.AttrPrimary6Intensity},
	}
	for i, ids := range primaries {
		c, ok := chromaticityFrom(initial, ids)
		if !ok {
			continue
		}
		if len(cfg.Primaries) != i {
			return fmt.Errorf("device: ColorControl: Primary%d without Primary%d", i+1, len(cfg.Primaries)+1)
		}
		cfg.Primaries = append(cfg.Primaries, c)
	}
	x, hasX := consumeMax(initial, ccdef.AttrWhitePointX, math.MaxUint16)
	y, hasY := consumeMax(initial, ccdef.AttrWhitePointY, math.MaxUint16)
	if hasX || hasY {
		cfg.WhitePoint = &light.CIEPoint{X: uint16(x), Y: uint16(y)} //nolint:gosec // consumeMax held both to 0xFFFF
	}
	for ids, dst := range map[[3]datatype.AttributeID]**light.Chromaticity{
		{ccdef.AttrColorPointRx, ccdef.AttrColorPointRy, ccdef.AttrColorPointRIntensity}: &cfg.ColorPointR,
		{ccdef.AttrColorPointGx, ccdef.AttrColorPointGy, ccdef.AttrColorPointGIntensity}: &cfg.ColorPointG,
		{ccdef.AttrColorPointBx, ccdef.AttrColorPointBy, ccdef.AttrColorPointBIntensity}: &cfg.ColorPointB,
	} {
		if c, ok := chromaticityFrom(initial, ids); ok {
			*dst = &c
		}
	}
	return nil
}

// chromaticityFrom consumes the X, Y and Intensity of one colour point
// from initial; ok is false when neither X nor Y is supplied, and an
// Intensity alone stays for the server to refuse as unserved.
func chromaticityFrom(initial map[datatype.AttributeID]any, ids [3]datatype.AttributeID) (light.Chromaticity, bool) {
	x, hasX := consumeMax(initial, ids[0], math.MaxUint16)
	y, hasY := consumeMax(initial, ids[1], math.MaxUint16)
	if !hasX && !hasY {
		return light.Chromaticity{}, false
	}
	c := light.Chromaticity{X: uint16(x), Y: uint16(y)} //nolint:gosec // consumeMax held both to 0xFFFF
	if in, hasIn := consume8(initial, ids[2]); hasIn {
		c.Intensity = &in
	}
	return c, true
}

// newWindowCoveringServer is the module's WindowCovering server
// ([cover.New]): without a mover a command moves the covering at once,
// matter.js's WindowCoveringServer without a handleMovement of its own; a
// declared Mover (windowcoveringdef.Declare) moves the device.
func newWindowCoveringServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := cover.Config{Version: b.version, Features: wcdef.Feature(b.opts.Features), Clock: b.clock, Logger: b.logger}
	if d, ok := b.ports.(wcdef.Declare); ok && d.Mover != nil {
		cfg.Mover = d.Mover
	}
	if b.transitions {
		cfg.MoveStep = coverMoveStep
	}
	// Type and EndProductType are the configuration's; the position the
	// covering starts at is the current and the target position. Without
	// one the position is unknown and reads null, matter.js's default
	// (window-covering-cluster.element.ts:71-72, :75-76 at 2fc8945be).
	fillCoverConfig(&cfg, b.initial)
	if v, ok := consumeMax(b.initial, wcdef.AttrCurrentPositionLiftPercent100ths, math.MaxUint16); ok {
		cfg.InitialPositionPercent100ths = uint16(v) //nolint:gosec // consumeMax held it to 0xFFFF
		delete(b.initial, wcdef.AttrTargetPositionLiftPercent100ths)
	} else {
		cfg.InitialPositionUnknown = true
	}
	if v, ok := consumeMax(b.initial, wcdef.AttrCurrentPositionTiltPercent100ths, math.MaxUint16); ok {
		cfg.InitialTiltPositionPercent100ths = uint16(v) //nolint:gosec // consumeMax held it to 0xFFFF
		delete(b.initial, wcdef.AttrTargetPositionTiltPercent100ths)
	} else {
		cfg.InitialTiltPositionUnknown = true
	}
	srv, err := cover.New(cfg)
	if errors.Is(err, cover.ErrFeatures) {
		return nil, notServed(err)
	}
	return srv, err
}

// coverMoveStep is a travelling movement's step: matter.js's CHIP test
// node moves in six steps of 950 ms (support/chip-testing/src/cluster/
// TestWindowCoveringServer.ts).
const coverMoveStep = 950 * time.Millisecond

// newThermostatServer is the module's Thermostat server ([thermo.NewThermostat]),
// at its default limits and setpoints; a declared Sink
// (thermostatdef.Declare) is told every change it admits. An Initial that
// sets TemperatureSetpointHold or ThermostatRunningState serves it
// (thermo.ThermostatConfig takes both by their attribute names). With
// ThermostatSuggestions the server judges them on the device's clock,
// trusted from 2025 on (thermo.ThermostatConfig.SuggestionTime nil), as
// matter.js's default does.
func newThermostatServer(b defaultBuild) (contract.ClusterServer, error) {
	// The element's defaults: the absolute limits 7 / 30 °C (heat) and
	// 16 / 32 °C (cool), the occupied setpoints 20 and 26 °C (matter.js
	// packages/model/src/standard/elements/thermostat-cluster.element.ts:
	// 44-72) — thermo.DefaultThermostatConfig's.
	cfg := thermo.DefaultThermostatConfig(b.version)
	cfg.Features, cfg.Clock, cfg.Logger = thermostatdef.Feature(b.opts.Features), b.clock, b.logger
	if d, ok := b.ports.(thermostatdef.Declare); ok {
		if d.Sink != nil {
			cfg.Sink = d.Sink
		}
		if d.PresetStore != nil {
			cfg.PresetStore = d.PresetStore
		}
		if d.SchedulePort != nil {
			cfg.SchedulePort = d.SchedulePort
		}
	}
	// The limits, the presets the device ships with (NumberOfPresets,
	// PresetTypes, Presets, ActivePresetHandle) and its schedules
	// (ScheduleTypes, the three counts, Schedules, ActiveScheduleHandle) are
	// the server's configuration; the setpoints it starts with are too, under their
	// Config names.
	fillThermostatConfig(&cfg, b.initial)
	for id, dst := range map[datatype.AttributeID]*int16{
		thermostatdef.AttrOccupiedHeatingSetpoint: &cfg.InitialHeatingSetpoint,
		thermostatdef.AttrOccupiedCoolingSetpoint: &cfg.InitialCoolingSetpoint,
	} {
		if v, ok := b.initial[id].(int16); ok {
			*dst = v
			delete(b.initial, id)
		}
	}
	for id, dst := range map[datatype.AttributeID]**int16{
		thermostatdef.AttrUnoccupiedHeatingSetpoint: &cfg.InitialUnoccupiedHeatingSetpoint,
		thermostatdef.AttrUnoccupiedCoolingSetpoint: &cfg.InitialUnoccupiedCoolingSetpoint,
	} {
		if v, ok := b.initial[id].(int16); ok {
			*dst = &v
			delete(b.initial, id)
		}
	}
	srv, err := thermo.NewThermostat(cfg)
	if errors.Is(err, thermo.ErrFeatures) {
		return nil, notServed(err)
	}
	return srv, err
}

// newDoorLockServer is the module's DoorLock server ([lock.New]): with a
// declared StateSource (doorlockdef.Declare) the lock's actuator moves the
// bolt and reports it, without one the server keeps its own lock state —
// matter.js's DoorLockServer, whose default handleLockOperation moves
// nothing. An empty selection is none, as matter.js's.
func newDoorLockServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := lock.Config{Version: b.version, Features: doorlockdef.Feature(b.opts.Features), Clock: b.clock, Logger: b.logger}
	if d, ok := b.ports.(doorlockdef.Declare); ok {
		if d.StateSource != nil {
			cfg.Source = d.StateSource
		}
		if d.AuthStore != nil {
			cfg.Auth, cfg.AuthKey = d.AuthStore, b.key
		}
	}
	// The lock's capacities and policies (the user and credential counts,
	// the PIN lengths, WrongCodeEntryLimit, AutoRelockTime, …) are its
	// configuration.
	fillLockConfig(&cfg, b.initial)
	srv, err := lock.New(b.ctx, cfg)
	if errors.Is(err, lock.ErrConfig) {
		return nil, notServed(err)
	}
	return srv, err
}

// newSwitchServer is the module's Switch server ([switchserver.New]).
// NumberOfPositions, MultiPressMax and the position it starts at come from
// the declaration's Initial.
func newSwitchServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := switchserver.Config{Version: b.version, Features: switchdef.Feature(b.opts.Features), Clock: b.clock}
	fillSwitchserverConfig(&cfg, b.initial)
	return switchserver.New(cfg)
}

// onOffPort is the endpoint's OnOff server as the On/Off state a
// LevelControl or ColorControl server couples to: read through its
// attribute, switched through its On and Off commands (matter.js's
// coupling calls OnOffServer.on() / off(), LevelControlServer.ts:715, :756
// at 2fc8945be), and followed through its change notification. It works
// over any OnOff server the host mounts.
type onOffPort struct{ srv contract.ClusterServer }

func onOffOf(srv contract.ClusterServer) onOffPort { return onOffPort{srv: srv} }

// OnOff implements [levelcontrol.OnOff] and [light.OnOffState].
func (p onOffPort) OnOff() bool {
	v, _ := p.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnOff)
	on, _ := v.(bool)
	return on
}

// SetOnOff implements [levelcontrol.OnOff]: the On/Off cluster's On or Off
// command logic, as matter.js's coupling calls OnOffServer.on() / off()
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:715,
// :756 at 2fc8945be, #5123) — the server's sink and a host's handler for
// the command run, GlobalSceneControl, OnTime and OffWaitTime follow, a
// change to on or off ends the current scene, and the change is reported
// as [contract.OriginCommand]. It is called only from a "with On/Off"
// command and the transition that command started. A server whose
// features disable the command (On with OFFONLY answers
// UNSUPPORTED_COMMAND) is switched through its [switcher], as matter.js's
// methods run whatever the features (OnOffServer.ts:26 at 2fc8945be).
func (p onOffPort) SetOnOff(ctx context.Context, on bool) error {
	cmd := onoffdef.CmdOff
	if on {
		cmd = onoffdef.CmdOn
	}
	_, err := p.srv.MatterInvoke(ctx, cmd, nil)
	// Not where the status is a level writer's, which the server asked.
	if sw, ok := p.srv.(switcher); ok && specserver.StatusOf(err) == contract.StatusUnsupportedCommand && !onoffseam.ThenOf(ctx).Asked() {
		return sw.Switch(ctx, on)
	}
	return err
}

// SwitchJoined implements [onoffseam.Joiner]: the On or Off logic of
// [onOffPort.SetOnOff], with device in the place of the server's sink. A
// handler the host registered for the command does not run either: it would
// switch the device a second time. A server that is not the module's own has
// no such logic; device runs first and the OnOff attribute follows, as a
// command's change, or by the server's command where the attribute cannot be
// set.
func (p onOffPort) SwitchJoined(ctx context.Context, on bool, device func(ctx context.Context) error) error {
	if srv, ok := p.srv.(switcher); ok {
		asked := false
		err := srv.Switch(onoffseam.With(ctx, func(ctx context.Context) error {
			asked = true
			if device == nil {
				return nil
			}
			return device(ctx)
		}), on)
		if err != nil || asked || device == nil {
			return err
		}
		return device(ctx) // a host's own Switch, which knows no device
	}
	if device != nil {
		if err := device(ctx); err != nil {
			return err
		}
	}
	values := specbase.Values{onoffdef.AttrOnOff: on}
	if srv, ok := p.srv.(originSetter); ok {
		return srv.SetAttributesFrom(ctx, contract.OriginCommand, values)
	}
	if srv, ok := p.srv.(specserver.AttributeSetter); ok {
		return srv.SetAttributes(ctx, values)
	}
	return p.SetOnOff(ctx, on)
}

// originSetter is an OnOff server that reports a set with the origin it is
// given (a held spec server).
type originSetter interface {
	SetAttributesFrom(ctx context.Context, origin contract.Origin, patch specserver.Patch) error
}

// FollowOnOff implements [onoffseam.Follower] over the module's OnOff server.
func (p onOffPort) FollowOnOff(stored func(onoffseam.Switched) (tell func(ctx context.Context))) bool {
	return onoffseam.Follow(p.srv, stored)
}

// FollowLevel implements [levelcontrol.LevelFollower] with the module's OnOff
// server ([onoff.Server.FollowLevel]); a
// host's own server tells its changes by itself.
func (p onOffPort) FollowLevel() (done func()) {
	if f, ok := p.srv.(levelcontrol.LevelFollower); ok {
		return f.FollowLevel()
	}
	return func() {}
}

// CallLevelPort implements [levelcontrol.LevelFollower] as FollowLevel does.
func (p onOffPort) CallLevelPort(ctx context.Context, call func(ctx context.Context) error) error {
	if f, ok := p.srv.(levelcontrol.LevelFollower); ok {
		return f.CallLevelPort(ctx, call)
	}
	return call(ctx)
}

// switcher is an On/Off server that runs the On or Off command's logic
// whatever its features ([onoff.Server.Switch]).
type switcher interface {
	Switch(ctx context.Context, on bool) error
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// over the OnOff server's own notification; a server without one reports
// nothing. cb gets the ctx the OnOff server's notification carries.
func (p onOffPort) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	if n, ok := p.srv.(contract.AttributeChangeNotifier); ok {
		return n.OnAttributeChange(cb)
	}
	return func() {}
}

// applyInitial sets the initial values on a self-held default through its
// [specserver.AttributeSetter] — the device type's defaults and the host's
// declaration's Initial — as a matter.js endpoint starts its behaviors' state with
// them, under the assembly's ctx.
func applyInitial(ctx context.Context, name string, srv contract.ClusterServer, initial map[datatype.AttributeID]any) error {
	if len(initial) == 0 {
		return nil
	}
	setter, ok := srv.(specserver.AttributeSetter)
	if !ok {
		return fmt.Errorf("%s: %w: %T", name, specserver.ErrNotSettable, srv)
	}
	if err := setter.SetAttributes(ctx, specbase.Values(initial)); err != nil {
		return fmt.Errorf("%s: initial values: %w", name, err)
	}
	return nil
}

// checkSelection reports a self-held default that does not advertise the
// selection the device type and the host made: its FeatureMap, the
// attributes, commands and events the selection mandates.
func checkSelection(ctx context.Context, name string, srv contract.ClusterServer, opts specserver.Selection) error {
	if fm, ok := srv.MatterRead(ctx, spec.AttrFeatureMap); ok {
		if got, _ := fm.(uint32); got != opts.Features {
			return notServed(fmt.Errorf("device: %s: the server advertises FeatureMap 0x%X, the selection is 0x%X", name, got, opts.Features))
		}
	}
	desc := srv.MatterDescribe()
	if missing := absent(opts.Attributes, desc.Attributes); len(missing) > 0 {
		return notServed(fmt.Errorf("device: %s: the server does not serve attributes %v the selection mandates", name, missing))
	}
	if missing := absent(opts.Commands, desc.AcceptedCommands); len(missing) > 0 {
		return notServed(fmt.Errorf("device: %s: the server does not accept commands %v the selection mandates", name, missing))
	}
	if missing := absent(opts.Events, desc.Events); len(missing) > 0 {
		return notServed(fmt.Errorf("device: %s: the server does not emit events %v the selection mandates", name, missing))
	}
	return nil
}

// absent are the ids of want that have does not hold.
func absent[T ~uint32](want, have []T) []T {
	var out []T
	for _, id := range want {
		if !slices.Contains(have, id) {
			out = append(out, id)
		}
	}
	return out
}
