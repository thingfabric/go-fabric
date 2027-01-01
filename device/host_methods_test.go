// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/cluster/alarmbase"
	"thingfabric.dev/go-fabric/cluster/appliance"
	"thingfabric.dev/go-fabric/cluster/boolcfg"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/filter"
	"thingfabric.dev/go-fabric/cluster/jointfabric"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/modeselect"
	"thingfabric.dev/go-fabric/cluster/netinfra"
	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/sensing"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	h_login "thingfabric.dev/go-fabric/cluster/spec/accountlogin"
	h_acf "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	h_acs "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	h_basic "thingfabric.dev/go-fabric/cluster/spec/applicationbasic"
	h_launcher "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	h_output "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	h_binding "thingfabric.dev/go-fabric/cluster/spec/binding"
	h_bs "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	h_bsc "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	h_av "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	h_cs "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	h_channel "thingfabric.dev/go-fabric/cluster/spec/channel"
	h_chime "thingfabric.dev/go-fabric/cluster/spec/chime"
	h_ccl "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	h_cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	h_color "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	h_meter "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	h_price "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	h_tariff "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	h_content "thingfabric.dev/go-fabric/cluster/spec/contentcontrol"
	h_launch "thingfabric.dev/go-fabric/cluster/spec/contentlauncher"
	h_dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	h_demm "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	h_dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	h_dwm "thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	h_lock "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	h_eco "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	h_grid "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	h_evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	h_evsem "thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	h_ep "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	h_fan "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	h_fixed "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	h_hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	h_jfa "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	h_jfds "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	h_keypad "thingfabric.dev/go-fabric/cluster/spec/keypadinput"
	h_ldc "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	h_washer "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	h_lwm "thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	h_level "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	h_lowpower "thingfabric.dev/go-fabric/cluster/spec/lowpower"
	h_input "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	h_mp "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	h_mwoc "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	h_mwom "thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	h_ms "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	h_occ "thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	h_onoff "thingfabric.dev/go-fabric/cluster/spec/onoff"
	h_op "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	h_oven "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	h_ovenm "thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	h_pump "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	h_pa "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	h_rfa "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	h_rtcc "thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	h_rvcc "thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	h_rvcop "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	h_rvcr "thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	h_sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	h_smoke "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	h_switch "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	h_target "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	h_ta "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	h_tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	h_thermostat "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	h_tm "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	h_tui "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	h_tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	h_tnd "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	h_tdir "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdirectory"
	h_user "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	h_valve "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	h_wol "thingfabric.dev/go-fabric/cluster/spec/wakeonlan"
	h_whmg "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	h_whm "thingfabric.dev/go-fabric/cluster/spec/waterheatermode"
	h_wp "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	h_wr "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	h_wifi "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement"
	h_wc "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	h_zm "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	switchserver "thingfabric.dev/go-fabric/cluster/switch"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/cluster/threadbr"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// hostCase is one kit server of the device's defaults and the decision on
// each of its exported methods: the ones in its cluster's Host, and
// covered — the ones Set, Get, MarkChanged, OnWrite, Handle<Command> or
// Record<Event> reach, a derivation of what Get reads, or the kit's own
// wiring — and deferred, the host methods whose types live only in the
// kit's package so far or that the facade does not reach yet. A method in
// none fails the test: a new kit method is decided before it ships.
type hostCase struct {
	kit      reflect.Type
	host     *hostSpec // the cluster's Host; nil without one
	covered  []string
	deferred []string
}

// hostSpec is a cluster's Host interface and its typed server's Host
// over a server.
type hostSpec struct {
	typ reflect.Type
	of  func(contract.ClusterServer) any
}

// hostOf is the hostSpec of the cluster whose typed server wrap builds.
func hostOf[H any, S interface{ Host() H }](wrap func(contract.ClusterServer) S) *hostSpec {
	return &hostSpec{typ: reflect.TypeFor[H](), of: func(srv contract.ClusterServer) any {
		return any(wrap(srv).Host()) // a nil Host is a nil any
	}}
}

// kitOf is the reflect type of a kit server.
func kitOf[T contract.ClusterServer]() reflect.Type { return reflect.TypeFor[T]() }

// Set covers every attribute setter and getter of these servers; the
// lists name the kit methods Set / Get reach or that are wiring.
var hostCases = map[uint32]hostCase{
	uint32(h_onoff.ClusterID): {kit: kitOf[*onoff.Server](), covered: []string{"CallLevelPort", "FollowLevel", "OnOff", "Set", "SetAttributesFrom", "SetScenes", "Switch"}},
	uint32(h_level.ClusterID): {kit: kitOf[*levelcontrol.Server](), covered: []string{"SetScenes"}},
	// Binding: Persist is the node's wiring.
	uint32(h_binding.ClusterID): {kit: kitOf[*core.Binding](), host: hostOf[h_binding.Host](wrapseam.Wrap[h_binding.Server, *h_binding.Server]), covered: []string{"Persist", "SetFabricSource"}},
	uint32(h_switch.ClusterID):  {kit: kitOf[*switchserver.Server](), host: hostOf[h_switch.Host](wrapseam.Wrap[h_switch.Server, *h_switch.Server]), covered: []string{"CurrentPosition", "Endpoint", "SetClock"}},
	uint32(h_lock.ClusterID):    {kit: kitOf[*lock.DoorLockServer](), host: hostOf[h_lock.Host](wrapseam.Wrap[h_lock.Server, *h_lock.Server]), covered: []string{"ReportAlarm", "SetLockState", "User"}},
	uint32(h_wc.ClusterID):      {kit: kitOf[*cover.WindowCoveringServer](), covered: []string{"SetCurrentPosition", "SetOperationalStatus", "SetTargetPosition"}},
	// Valve: AttachMatterTime and RequiresMatterTime are the node's wiring.
	// Thermostat: ReevaluateSuggestions is the host's call for its own
	// time source (ThermostatConfig.SuggestionTime), which a declared
	// device leaves at the host clock.
	uint32(h_thermostat.ClusterID): {kit: kitOf[*thermo.ThermostatServer](), host: hostOf[h_thermostat.Host](wrapseam.Wrap[h_thermostat.Server, *h_thermostat.Server]), covered: []string{
		"ActivePresetHandle", "ActiveScheduleHandle", "CurrentSuggestion", "Presets", "ReevaluateSuggestions", "Schedules",
		"SetAbsoluteSetpointLimit", "SetActivePresetHandle", "SetActiveScheduleHandle", "SetLocalTemperature",
		"SetOccupiedCoolingSetpoint", "SetOccupiedHeatingSetpoint", "SetPresets", "SetSchedules",
		"SetSystemMode", "SetTemperatureSetpointHold", "SetThermostatRunningMode", "SetThermostatRunningState",
		"Suggestions",
	}},
	uint32(h_color.ClusterID):  {kit: kitOf[*light.ColorControlServer](), covered: []string{"Color", "Set", "SetColorWriter", "SetScenes", "CallLevelPort", "FollowLevel", "ReportColorTemperatureNow", "SetWriter", "SyncColorTemperatureWithLevel"}},
	uint32(h_eco.ClusterID):    {kit: kitOf[*core.EcosystemInformation](), host: hostOf[h_eco.Host](wrapseam.Wrap[h_eco.Server, *h_eco.Server])},
	uint32(h_fixed.ClusterID):  {kit: kitOf[*specserver.Server]()},
	uint32(h_user.ClusterID):   {kit: kitOf[*specserver.Server]()},
	uint32(h_fan.ClusterID):    {kit: kitOf[*fan.Server]()},
	uint32(h_wifi.ClusterID):   {kit: kitOf[*netinfra.WiFiManagementServer](), host: hostOf[h_wifi.Host](wrapseam.Wrap[h_wifi.Server, *h_wifi.Server]), covered: []string{"HasNetworkCredentials", "SSID"}},
	uint32(h_tdir.ClusterID):   {kit: kitOf[*netinfra.ThreadDirectoryServer](), host: hostOf[h_tdir.Host](wrapseam.Wrap[h_tdir.Server, *h_tdir.Server]), covered: []string{"SetPreferredExtendedPanID"}},
	uint32(h_washer.ClusterID): {kit: kitOf[*appliance.WasherServer](), covered: []string{"NumberOfRinses", "SetNumberOfRinses", "SetSpinSpeedCurrent", "SpinSpeedCurrent"}},
	uint32(h_rfa.ClusterID):    {kit: kitOf[*alarmbase.Server](), host: hostOf[h_rfa.Host](wrapseam.Wrap[h_rfa.Server, *h_rfa.Server]), covered: alarmBaseCovered},
	uint32(h_dwa.ClusterID):    {kit: kitOf[*alarmbase.Server](), host: hostOf[h_dwa.Host](wrapseam.Wrap[h_dwa.Server, *h_dwa.Server]), covered: alarmBaseCovered},
	uint32(h_ta.ClusterID):     {kit: kitOf[*alarmbase.Server](), host: hostOf[h_ta.Host](wrapseam.Wrap[h_ta.Server, *h_ta.Server]), covered: alarmBaseCovered},
	uint32(h_hepa.ClusterID):   {kit: kitOf[*filter.Server](), covered: filterCovered},
	uint32(h_acf.ClusterID):    {kit: kitOf[*filter.Server](), covered: filterCovered},
	uint32(h_bsc.ClusterID):    {kit: kitOf[*boolcfg.Server](), host: hostOf[h_bsc.Host](wrapseam.Wrap[h_bsc.Server, *h_bsc.Server]), covered: []string{"ClearAllAlarms", "SetAlarmsActive", "SetAllEnabledAlarmsActive", "SetCurrentSensitivityLevel", "State"}},
	uint32(h_price.ClusterID):  {kit: kitOf[*energy.CommodityPriceServer](), covered: []string{"CurrentPrice", "SetCurrency", "SetCurrentPrice", "SetForecast", "SetTariffUnit"}},
	uint32(h_evse.ClusterID): {kit: kitOf[*energy.EvseServer](), host: hostOf[h_evse.Host](wrapseam.Wrap[h_evse.Server, *h_evse.Server]), covered: []string{
		"BatteryCapacity", "CircuitCapacity", "FaultState", "MaximumChargeCurrent", "MaximumDischargeCurrent", "SessionID",
		"SetBatteryCapacity", "SetChargeSchedule", "SetCircuitCapacity", "SetStateOfCharge", "SetUserMaximumChargeCurrent",
		"SetVehicleID", "State", "StateOfCharge", "SupplyState", "UserMaximumChargeCurrent",
	}},
	uint32(h_grid.ClusterID):  {kit: kitOf[*energy.GridConditionsServer](), covered: []string{"SetCurrentConditions", "SetForecastConditions", "SetLocalGenerationAvailable"}},
	uint32(h_tui.ClusterID):   {kit: kitOf[*thermo.ThermostatUIServer]()},
	uint32(h_meter.ClusterID): {kit: kitOf[*energy.CommodityMeteringServer](), covered: []string{"MaximumMeteredQuantities", "MeteredQuantity", "MeteredQuantityTimestamp", "SetMaximumMeteredQuantities", "SetMeteredQuantity", "SetMeteredQuantityTimestamp", "SetTariffUnit", "TariffUnit"}},
	// The camera servers (cluster/camera). HoldUnknownSignals is the kit's
	// own (wrdef.Host stays unchanged), not reached through the facade yet.
	uint32(h_wr.ClusterID): {kit: kitOf[*camera.Requestor](), host: hostOf[h_wr.Host](wrapseam.Wrap[h_wr.Server, *h_wr.Server]), covered: []string{"Sessions"}, deferred: []string{"HoldUnknownSignals"}},
	// The Thread border router (cluster/threadbr): BorderRouter is the
	// host's own port, the fail-safe methods the node's wiring.
	uint32(h_tbrm.ClusterID): {kit: kitOf[*threadbr.ManagementServer](), host: hostOf[h_tbrm.Host](wrapseam.Wrap[h_tbrm.Server, *h_tbrm.Server]), covered: []string{
		"AttachFailSafe", "BorderRouter", "OnCommissioningComplete", "OnFailSafeExpired",
	}},
	uint32(h_tnd.ClusterID):   {kit: kitOf[*threadbr.DiagnosticsServer](), host: hostOf[h_tnd.Host](wrapseam.Wrap[h_tnd.Server, *h_tnd.Server])},
	uint32(h_chime.ClusterID): {kit: kitOf[*camera.Chime](), host: hostOf[h_chime.Host](wrapseam.Wrap[h_chime.Server, *h_chime.Server]), covered: []string{"Enabled", "SelectedChime"}},
	uint32(h_av.ClusterID): {kit: kitOf[*camera.AvSettings](), host: hostOf[h_av.Host](wrapseam.Wrap[h_av.Server, *h_av.Server]), covered: []string{
		"MovementState", "NextPresetID", "Position", "Presets", "SetPosition", "Streams",
	}},
	uint32(h_cs.ClusterID): {kit: kitOf[*camera.AvStream](), host: hostOf[h_cs.Host](wrapseam.Wrap[h_cs.Server, *h_cs.Server]), covered: []string{"AudioStreams", "SnapshotStreams", "StreamUsagePriorities", "SupportedStreamUsages", "VideoStreams"}},
	uint32(h_zm.ClusterID): {kit: kitOf[*camera.Zones](), host: hostOf[h_zm.Host](wrapseam.Wrap[h_zm.Server, *h_zm.Server]), covered: []string{"MaxZones", "Sensitivity", "SetSensitivity", "TriggerFor", "TriggerList", "ZoneList"}},
	uint32(h_wp.ClusterID): {kit: kitOf[*camera.Provider](), host: hostOf[h_wp.Host](wrapseam.Wrap[h_wp.Server, *h_wp.Server]), covered: []string{"AttachPeerConnector", "EndLostPeer"}},
	uint32(h_pa.ClusterID): {kit: kitOf[*camera.PushTransport](), host: hostOf[h_pa.Host](wrapseam.Wrap[h_pa.Server, *h_pa.Server]), covered: []string{"AttachTLS", "Close", "Connections"}},
	// AmbientContextSensing (cluster/sensing): HoldTime and
	// ObjectCountConfig are what Get reads.
	// The Joint Fabric servers (cluster/jointfabric): the datastore's
	// getters are what Get reads, OnFabricRemoved and the Attach and
	// fail-safe methods the node's wiring.
	uint32(h_jfds.ClusterID): {kit: kitOf[*jointfabric.Datastore](), host: hostOf[h_jfds.Host](wrapseam.Wrap[h_jfds.Server, *h_jfds.Server]), covered: []string{
		"AdminList", "AnchorNodeID", "AnchorRootCA", "AnchorVendorID", "AttachMatterTime", "AttachNode", "EndpointBindingList", "EndpointGroupIDList", "FriendlyName",
		"GroupKeySetList", "GroupList", "NodeACLList", "NodeEndpointList", "NodeKeySetList", "NodeList", "RequiresMatterTime", "Status",
	}},
	uint32(h_jfa.ClusterID): {kit: kitOf[*jointfabric.Administrator](), host: hostOf[h_jfa.Host](wrapseam.Wrap[h_jfa.Server, *h_jfa.Server]), covered: []string{
		"AttachCommissionerReach", "AttachFailSafe", "AttachNode", "OnCommissioningComplete", "OnFailSafeExpired",
	}},
	uint32(h_acs.ClusterID): {kit: kitOf[*sensing.AmbientContext](), host: hostOf[h_acs.Host](wrapseam.Wrap[h_acs.Server, *h_acs.Server]), covered: []string{"HoldTime", "ObjectCountConfig"}},
	// OccupancySensing (cluster/sensing): HoldTime is what Get reads,
	// Close the quiesce.
	uint32(h_occ.ClusterID): {kit: kitOf[*sensing.Occupancy](), covered: []string{"Close", "HoldTime"}},
	// The media servers: their event helpers are Emit<Event>'s.
	uint32(h_mp.ClusterID):       {kit: kitOf[*media.PlaybackServer](), covered: []string{"EmitStateChanged"}},
	uint32(h_keypad.ClusterID):   {kit: kitOf[*media.KeypadServer]()},
	uint32(h_launch.ClusterID):   {kit: kitOf[*media.ContentLauncherServer]()},
	uint32(h_launcher.ClusterID): {kit: kitOf[*media.AppLauncherServer]()},
	uint32(h_input.ClusterID):    {kit: kitOf[*media.InputsServer]()},
	uint32(h_output.ClusterID):   {kit: kitOf[*media.OutputsServer]()},
	uint32(h_channel.ClusterID):  {kit: kitOf[*media.ChannelsServer]()},
	uint32(h_target.ClusterID):   {kit: kitOf[*media.TargetsServer](), covered: []string{"EmitTargetUpdated"}},
	uint32(h_lowpower.ClusterID): {kit: kitOf[*media.LowPowerServer]()},
	uint32(h_login.ClusterID):    {kit: kitOf[*media.AccountLoginServer](), covered: []string{"EmitLoggedOut"}},
	uint32(h_wol.ClusterID):      {kit: kitOf[*media.WakeOnLanServer]()},
	uint32(h_basic.ClusterID):    {kit: kitOf[*media.AppBasicServer]()},
	uint32(h_content.ClusterID):  {kit: kitOf[*media.ContentControlServer](), covered: []string{"EmitEnteringBlockContentTimeWindow", "EmitRemainingScreenTimeExpired"}},
	uint32(h_pump.ClusterID):     {kit: kitOf[*pump.Server](), covered: []string{"Endpoint", "SupportsControlMode", "SupportsOperationMode"}},
	uint32(h_valve.ClusterID):    {kit: kitOf[*valve.Server](), covered: []string{"AttachMatterTime", "FeatureMap", "RequiresMatterTime"}},
	uint32(h_ms.ClusterID):       {kit: kitOf[*modeselect.Server](), covered: []string{"SetScenes"}},
	uint32(h_sa.ClusterID): {kit: kitOf[*servicearea.Server](), host: hostOf[h_sa.Host](wrapseam.Wrap[h_sa.Server, *h_sa.Server]), covered: []string{
		"SetCurrentArea", "SetEstimatedEndTime", "SetProgress", "SetSelectedAreas", "SetSupportedAreas", "SetSupportedMaps",
	}},
	uint32(h_ccl.ClusterID):  {kit: kitOf[*closure.ControlServer](), covered: []string{"FeatureMap", "ReportError", "SetCurrentLatch", "SetCurrentPosition", "SetCurrentSpeed", "SetEngaged", "SetErrorList", "SetMainState"}},
	uint32(h_cd.ClusterID):   {kit: kitOf[*closure.DimensionServer](), covered: []string{"CurrentState", "SetCurrentState", "SetLimitRange", "SetTargetState", "SetUnitRange", "TargetState"}},
	uint32(h_tc.ClusterID):   {kit: kitOf[*thermo.TemperatureControlServer](), covered: []string{"SetSelectedTemperatureLevel", "SetTemperatureSetpoint"}},
	uint32(h_mwoc.ClusterID): {kit: kitOf[*appliance.MicrowaveServer](), covered: []string{"CookTime", "MaxCookTime", "SetCookTime", "SetPowerSetting", "SetSelectedWattIndex"}},
	uint32(h_mwom.ClusterID): {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_whmg.ClusterID): {kit: kitOf[*energy.WaterHeaterManagementServer](), covered: []string{
		"BoostState", "EndBoost", "SetEstimatedHeatRequired", "SetHeatDemand", "SetTankPercentage", "SetTankVolume", "State",
	}},
	uint32(h_dem.ClusterID): {kit: kitOf[*energy.DeviceEnergyManagementServer](), host: hostOf[h_dem.Host](wrapseam.Wrap[h_dem.Server, *h_dem.Server]), covered: []string{
		"AbsMaxPower", "AbsMinPower", "EsaState", "Forecast", "OptOutState", "PowerAdjustmentCapability", "PowerRangeAdjustment",
		"SetAbsMaxPower", "SetAbsMinPower", "SetEsaState", "SetForecast", "SetOptOutState", "SetPowerAdjustmentCapability",
	}},
	uint32(h_ldc.ClusterID):    {kit: kitOf[*appliance.DryerServer](), covered: []string{"SelectedDrynessLevel", "SetSelectedDrynessLevel"}},
	uint32(h_smoke.ClusterID):  {kit: kitOf[*alarm.Server](), host: hostOf[h_smoke.Host](wrapseam.Wrap[h_smoke.Server, *h_smoke.Server]), covered: []string{"ExpressedStateOf"}},
	uint32(h_tariff.ClusterID): {kit: kitOf[*energy.CommodityTariffServer](), host: hostOf[h_tariff.Host](wrapseam.Wrap[h_tariff.Server, *h_tariff.Server]), covered: []string{"ClearTariff", "UpdateTariff"}},
	uint32(h_ep.ClusterID):     {kit: kitOf[*energy.PreferenceServer](), covered: []string{"CurrentEnergyBalance", "CurrentLowPowerModeSensitivity"}},
	uint32(h_bs.ClusterID):     {kit: kitOf[*measurement.HeldBooleanState]()},
	// The ModeBase derivations (cluster/modebase).
	uint32(h_lwm.ClusterID):   {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_dwm.ClusterID):   {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_rvcr.ClusterID):  {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_rvcc.ClusterID):  {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_ovenm.ClusterID): {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_rtcc.ClusterID):  {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_evsem.ClusterID): {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_whm.ClusterID):   {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_demm.ClusterID):  {kit: kitOf[*modebase.Server](), covered: modeCovered},
	uint32(h_tm.ClusterID):    {kit: kitOf[*modebase.Server](), covered: modeCovered},
	// The OperationalState derivations (cluster/opstate).
	uint32(h_op.ClusterID):    {kit: kitOf[*opstate.Server](), covered: opstateCovered},
	uint32(h_rvcop.ClusterID): {kit: kitOf[*opstate.Server](), covered: opstateCovered},
	uint32(h_oven.ClusterID):  {kit: kitOf[*opstate.Server](), covered: opstateCovered},
}

var (
	alarmBaseCovered = []string{"Latch", "Mask", "SetMask", "SetState", "SetThresholds", "State", "Supported", "Thresholds"}
	// AttachMatterTime and RequiresMatterTime are the node's wiring (issue 445).
	filterCovered  = []string{"AttachMatterTime", "RequiresMatterTime", "SetState", "State"}
	modeCovered    = []string{"Revision", "SetCurrentMode"}
	opstateCovered = []string{"EmitOperationCompletion", "SetCountdownTime", "SetCurrentPhase", "SetOperationalError", "SetOperationalState", "SetPhaseList"}
)

// typedLayer are the interfaces whose methods are the typed layer's and
// the contract's, never a Host's.
var typedLayer = []reflect.Type{
	reflect.TypeFor[contract.TimedStateKeeper](),
	reflect.TypeFor[contract.LockoutKeeper](),
	reflect.TypeFor[contract.StateKeeper](),
	reflect.TypeFor[contract.ClusterServer](),
	reflect.TypeFor[contract.ClusterDataVersion](),
	reflect.TypeFor[contract.ElectricalReadings](),
	reflect.TypeFor[contract.MeasurementSource](),
	reflect.TypeFor[contract.FloatMeasurementSource](),
	reflect.TypeFor[contract.BoolMeasurementSource](),
	reflect.TypeFor[contract.ChangeNotifier](),
	reflect.TypeFor[contract.AttributeChangeNotifier](),
	reflect.TypeFor[contract.AttributeReportNotifier](),
	reflect.TypeFor[contract.Lifecycle](),
	reflect.TypeFor[contract.EventEmitter](),
	reflect.TypeFor[contract.EventReceiver](),
	reflect.TypeFor[contract.EligibilitySource](),
	reflect.TypeFor[contract.SwitchEventEmitter](),
	reflect.TypeFor[contract.SwitchPositionSink](),
	reflect.TypeFor[contract.IdentifyHandler](),
	reflect.TypeFor[contract.EndpointSource](),
	reflect.TypeFor[contract.TestEventTriggerHandler](),
	reflect.TypeFor[specserver.AttributeSetter](),
	reflect.TypeFor[specserver.Restorer](),
	reflect.TypeFor[specserver.CommandRegistrar](),
	reflect.TypeFor[specserver.EventEmitting](),
	reflect.TypeFor[specserver.BeforeWriteSetter](),
	reflect.TypeFor[specserver.ChangeMarker](),
}

// kitMethods are the exported methods of a kit server beyond the typed
// layer, the contract (but for an interface its Host embeds), the methods
// its embedded types bring, and the
// bridge's SetEndpoint.
func kitMethods(kit, host reflect.Type) []string {
	if kit == reflect.TypeFor[*specserver.Server]() {
		return nil // the generated server, whose methods are the typed layer's
	}
	// SetEndpoint is the bridge's; EmitEvent the typed layer's
	// Record<Event>; SettleChanges the dispatcher's.
	skip := map[string]bool{"SetEndpoint": true, "EmitEvent": true, "SettleChanges": true}
	for _, it := range typedLayer {
		if !kit.Implements(it) {
			continue
		}
		for i := range it.NumMethod() {
			name := it.Method(i).Name
			if host != nil {
				if _, inHost := host.MethodByName(name); inHost {
					continue // a contract interface the Host embeds is the Host's
				}
			}
			skip[name] = true
		}
	}
	if elem := kit.Elem(); elem.Kind() == reflect.Struct {
		for i := range elem.NumField() {
			f := elem.Field(i)
			if !f.Anonymous {
				continue
			}
			ft := f.Type
			if ft.Kind() != reflect.Pointer {
				ft = reflect.PointerTo(ft)
			}
			for j := range ft.NumMethod() {
				skip[ft.Method(j).Name] = true
			}
		}
	}
	var out []string
	for i := range kit.NumMethod() {
		if name := kit.Method(i).Name; !skip[name] && !strings.HasPrefix(name, "Matter") {
			out = append(out, name)
		}
	}
	return out
}

// TestEveryKitServerHasItsHostDecided holds every kit server of the
// device's defaults to the decision on its methods: each exported method
// beyond the typed layer and the contract is in its cluster's Host or
// named covered, and nothing else.
func TestEveryKitServerHasItsHostDecided(t *testing.T) {
	t.Parallel()
	for id := range selfHeldDefaults {
		if _, ok := hostCases[uint32(id)]; !ok {
			t.Errorf("cluster 0x%04X: a kit default without a host decision", id)
		}
	}
	for id, c := range hostCases {
		if _, ok := selfHeldDefaults[datatype.ClusterID(id)]; !ok {
			t.Errorf("cluster 0x%04X: decided but not a kit default", id)
		}
		var inHost []string
		if c.host != nil {
			hostType := c.host.typ
			if !c.kit.Implements(hostType) {
				t.Errorf("cluster 0x%04X: %v does not implement %v", id, c.kit, hostType)
			}
			for i := range hostType.NumMethod() {
				inHost = append(inHost, hostType.Method(i).Name)
			}
		}
		var host reflect.Type
		if c.host != nil {
			host = c.host.typ
		}
		got := kitMethods(c.kit, host)
		want := slices.Sorted(slices.Values(slices.Concat(inHost, c.covered, c.deferred)))
		if !slices.Equal(got, want) {
			t.Errorf("cluster 0x%04X (%v): methods %v, decided %v (Host %v)", id, c.kit, got, want, inHost)
		}
	}
}

// TestHostIsTheKitServer: the kit's server implements its cluster's Host,
// so a typed server's Host is the kit's server it is bound to, and nil
// over a host's own server. (A typed server is bound to a built server
// only, one that describes its cluster: the zero kit server is held to
// the Host interface by its type.)
func TestHostIsTheKitServer(t *testing.T) {
	t.Parallel()
	for id, c := range hostCases {
		if c.host == nil {
			continue
		}
		if !c.kit.Implements(c.host.typ) {
			t.Errorf("cluster 0x%04X: the kit's %v does not implement %v", id, c.kit, c.host.typ)
		}
		if got := c.host.of(ownServer{id: id}); got != nil {
			t.Errorf("cluster 0x%04X: Host over a host's own server is %T", id, got)
		}
	}
}

// ownServer is a host's own server: a contract.ClusterServer and nothing
// else.
type ownServer struct{ id uint32 }

func (ownServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (ownServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (ownServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) { return nil, nil }

// MatterDescribe implements [contract.ClusterServer].
func (s ownServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         datatype.ClusterID(s.id),
		Reportable: nil,
	}
}
