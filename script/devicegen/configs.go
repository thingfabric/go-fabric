// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

// configs are the kit servers' configuration structs a device's default
// server fills from its declaration's Initial: each listed field takes
// the value of the attribute it names, converted to the field's type, and
// the attribute leaves Initial. The generator writes one function per
// struct (device/configfill_gen.go); a field that names no attribute of a
// listed cluster is a generator error, and the compiler holds each field
// to the struct. Hand-written: which fields a kit server takes as
// configuration is the server's decision.
var configs = []configFill{
	{
		fn: "fillAlarmInitial", typ: "alarmInitial", imp: "", alias: "",
		clusters: []string{"DishwasherAlarm", "RefrigeratorAlarm", "TemperatureAlarm"},
		fields:   []string{"Latch", "Mask", "State", "Supported"},
	},
	{
		fn: "fillAppBasicState", typ: "media.AppBasicState", imp: "thingfabric.dev/go-fabric/cluster/media", alias: "media",
		clusters: []string{"ApplicationBasic"},
		fields: []string{
			"AllowedVendorList", "Application", "ApplicationName", "ApplicationVersion",
			"ProductID=ProductId", "Status", "VendorID=VendorId", "VendorName",
		},
	},
	{
		fn: "fillApplianceDryerConfig", typ: "appliance.DryerConfig", imp: "thingfabric.dev/go-fabric/cluster/appliance", alias: "appliance",
		clusters: []string{"LaundryDryerControls"},
		fields:   []string{"SelectedDrynessLevel", "SupportedDrynessLevels"},
	},
	{
		fn: "fillApplianceMicrowaveConfig", typ: "appliance.MicrowaveConfig", imp: "thingfabric.dev/go-fabric/cluster/appliance", alias: "appliance",
		clusters: []string{"MicrowaveOvenControl"},
		fields: []string{
			"CookTime", "MaxCookTime", "MaxPower", "MinPower", "PowerSetting", "PowerStep",
			"SelectedWattIndex", "SupportedWatts", "WattRating",
		},
	},
	{
		fn: "fillApplianceWasherConfig", typ: "appliance.WasherConfig", imp: "thingfabric.dev/go-fabric/cluster/appliance", alias: "appliance",
		clusters: []string{"LaundryWasherControls"},
		fields:   []string{"NumberOfRinses", "SpinSpeedCurrent", "SpinSpeeds", "SupportedRinses"},
	},
	{
		fn: "fillApplicationlauncherState", typ: "applicationlauncherdef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher", alias: "applicationlauncherdef",
		clusters: []string{"ApplicationLauncher"},
		fields:   []string{"CatalogList", "CurrentApp"},
	},
	{
		fn: "fillAudiooutputState", typ: "audiooutputdef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/audiooutput", alias: "audiooutputdef",
		clusters: []string{"AudioOutput"},
		fields:   []string{"CurrentOutput", "OutputList"},
	},
	{
		fn: "fillAvStreamInitial", typ: "cameraavstreammanagementdef.Patch", imp: "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement", alias: "cameraavstreammanagementdef",
		clusters: []string{"CameraAvStreamManagement"},
		fields: []string{
			"AllocatedAudioStreams", "AllocatedSnapshotStreams", "AllocatedVideoStreams",
			"CurrentFrameRate", "HardPrivacyModeOn", "HdrModeEnabled", "ImageFlipHorizontal", "ImageFlipVertical",
			"ImageRotation", "ImageRotationDiscreteAngles", "LocalSnapshotRecordingEnabled",
			"LocalVideoRecordingEnabled", "MaxConcurrentEncoders", "MaxContentBufferSize", "MaxEncodedPixelRate",
			"MaxNetworkBandwidth", "MicrophoneAgcEnabled", "MicrophoneCapabilities", "MicrophoneMaxLevel",
			"MicrophoneMinLevel", "MicrophoneMuted", "MicrophoneVolumeLevel", "MinViewportResolution", "NightVision",
			"NightVisionIllum", "NightVisionUsesInfrared", "RateDistortionTradeOffPoints", "SnapshotCapabilities",
			"SoftLivestreamPrivacyModeEnabled", "SoftRecordingPrivacyModeEnabled", "SpeakerCapabilities",
			"SpeakerMaxLevel", "SpeakerMinLevel", "SpeakerMuted", "SpeakerVolumeLevel", "StatusLightBrightness",
			"StatusLightEnabled", "StreamUsagePriorities", "SupportedStreamUsages", "TwoWayTalkSupport",
			"VideoSensorParams", "Viewport",
		},
	},
	{
		fn: "fillBoolcfgConfig", typ: "boolcfg.Config", imp: "thingfabric.dev/go-fabric/cluster/boolcfg", alias: "boolcfg",
		clusters: []string{"BooleanStateConfiguration"},
		fields: []string{
			"AlarmsEnabled", "AlarmsSupported", "CurrentSensitivityLevel", "DefaultSensitivityLevel",
			"SupportedSensitivityLevels",
		},
	},
	{
		fn: "fillCameraAvSettingsConfig", typ: "camera.AvSettingsConfig", imp: "thingfabric.dev/go-fabric/cluster/camera", alias: "camera",
		clusters: []string{"CameraAvSettingsUserLevelManagement"},
		fields: []string{
			"DptzStreams", "MaxPresets", "MptzPosition", "MptzPresets", "PanMax", "PanMin", "TiltMax",
			"TiltMin", "ZoomMax",
		},
	},
	{
		fn: "fillCameraAvStreamConfig", typ: "camera.AvStreamConfig", imp: "thingfabric.dev/go-fabric/cluster/camera", alias: "camera",
		clusters: []string{"CameraAvStreamManagement"},
		fields: []string{
			"AllocatedAudioStreams", "AllocatedSnapshotStreams", "AllocatedVideoStreams",
			"StreamUsagePriorities",
		},
	},
	{
		fn: "fillCameraZonesConfig", typ: "camera.ZonesConfig", imp: "thingfabric.dev/go-fabric/cluster/camera", alias: "camera",
		clusters: []string{"ZoneManagement"},
		fields: []string{
			"MaxUserDefinedZones", "MaxZones", "Sensitivity", "SensitivityMax", "Triggers",
			"TwoDCartesianMax", "Zones",
		},
	},
	{
		fn: "fillChannelState", typ: "channeldef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/channel", alias: "channeldef",
		clusters: []string{"Channel"},
		fields:   []string{"ChannelList", "CurrentChannel", "Lineup"},
	},
	{
		fn: "fillClosureDimensionConfig", typ: "closure.DimensionConfig", imp: "thingfabric.dev/go-fabric/cluster/closure", alias: "closure",
		clusters: []string{"ClosureDimension"},
		fields: []string{
			"CurrentState", "LatchControlModes", "LimitRange", "ModulationType", "Overflow",
			"Resolution", "RotationAxis", "StepValue", "TargetState", "TranslationDirection", "Unit", "UnitRange",
		},
	},
	{
		fn: "fillContentcontrolState", typ: "contentcontroldef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/contentcontrol", alias: "contentcontroldef",
		clusters: []string{"ContentControl"},
		fields: []string{
			"BlockApplicationList", "BlockChannelList", "BlockContentTimeWindow", "BlockUnrated",
			"Enabled", "OnDemandRatingThreshold", "OnDemandRatings", "RemainingScreenTime",
			"ScheduledContentRatingThreshold", "ScheduledContentRatings", "ScreenDailyTime",
		},
	},
	{
		fn: "fillContentlauncherState", typ: "contentlauncherdef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/contentlauncher", alias: "contentlauncherdef",
		clusters: []string{"ContentLauncher"},
		fields:   []string{"AcceptHeader", "SupportedStreamingProtocols"},
	},
	{
		fn: "fillCoverConfig", typ: "cover.Config", imp: "thingfabric.dev/go-fabric/cluster/cover", alias: "cover",
		clusters: []string{"WindowCovering"},
		fields:   []string{"EndProductType", "Type"},
	},
	{
		fn: "fillEnergyDeviceEnergyConfig", typ: "energy.DeviceEnergyConfig", imp: "thingfabric.dev/go-fabric/cluster/energy", alias: "energy",
		clusters: []string{"DeviceEnergyManagement"},
		fields:   []string{"AbsMaxPower", "AbsMinPower", "EsaCanGenerate", "EsaState", "EsaType"},
	},
	{
		fn: "fillEnergyPreferenceConfig", typ: "energy.PreferenceConfig", imp: "thingfabric.dev/go-fabric/cluster/energy", alias: "energy",
		clusters: []string{"EnergyPreference"},
		fields: []string{
			"CurrentEnergyBalance", "CurrentLowPowerModeSensitivity", "EnergyBalances",
			"EnergyPriorities", "LowPowerModeSensitivities",
		},
	},
	{
		fn: "fillEnergyWaterHeaterConfig", typ: "energy.WaterHeaterConfig", imp: "thingfabric.dev/go-fabric/cluster/energy", alias: "energy",
		clusters: []string{"WaterHeaterManagement"},
		fields:   []string{"HeaterTypes"},
	},
	{
		fn: "fillFilterConfig", typ: "filter.Config", imp: "thingfabric.dev/go-fabric/cluster/filter", alias: "filter",
		clusters: []string{"ActivatedCarbonFilterMonitoring", "HepaFilterMonitoring"},
		fields:   []string{"DegradationDirection"},
	},
	{
		fn: "fillLockConfig", typ: "lock.Config", imp: "thingfabric.dev/go-fabric/cluster/lock", alias: "lock",
		clusters: []string{"DoorLock"},
		fields: []string{
			"AutoRelockTime", "CredentialRulesSupport", "DoorState", "ExpiringUserTimeout",
			"LockState", "LockType", "MaxPinCodeLength", "MaxRfidCodeLength", "MinPinCodeLength", "MinRfidCodeLength",
			"NumberOfCredentialsSupportedPerUser", "NumberOfHolidaySchedulesSupported", "NumberOfPinUsersSupported",
			"NumberOfRfidUsersSupported", "NumberOfTotalUsersSupported", "NumberOfWeekDaySchedulesSupportedPerUser",
			"NumberOfYearDaySchedulesSupportedPerUser", "OperatingMode", "RequirePinForRemoteOperation",
			"SupportedOperatingModes", "UserCodeTemporaryDisableTime", "WrongCodeEntryLimit",
		},
	},
	{
		fn: "fillMediainputState", typ: "mediainputdef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/mediainput", alias: "mediainputdef",
		clusters: []string{"MediaInput"},
		fields:   []string{"CurrentInput", "InputList"},
	},
	{
		fn: "fillMediaplaybackState", typ: "mediaplaybackdef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/mediaplayback", alias: "mediaplaybackdef",
		clusters: []string{"MediaPlayback"},
		fields: []string{
			"ActiveAudioTrack", "ActiveTextTrack", "AvailableAudioTracks", "AvailableTextTracks",
			"CurrentState", "Duration", "PlaybackSpeed", "SampledPosition", "SeekRangeEnd", "SeekRangeStart",
			"StartTime",
		},
	},
	{
		fn: "fillPumpLimits", typ: "pump.Limits", imp: "thingfabric.dev/go-fabric/cluster/pump", alias: "pump",
		clusters: []string{"PumpConfigurationAndControl"},
		fields: []string{
			"MaxCompPressure", "MaxConstFlow", "MaxConstPressure", "MaxConstSpeed", "MaxConstTemp",
			"MaxFlow", "MaxPressure", "MaxSpeed", "MinCompPressure", "MinConstFlow", "MinConstPressure",
			"MinConstSpeed", "MinConstTemp",
		},
	},
	{
		fn: "fillSensingAmbientContextConfig", typ: "sensing.AmbientContextConfig", imp: "thingfabric.dev/go-fabric/cluster/sensing", alias: "sensing",
		clusters: []string{"AmbientContextSensing"},
		fields: []string{
			"AmbientContextTypeSupported", "HoldTime", "HoldTimeLimits", "ObjectCountConfig",
			"SimultaneousDetectionLimit",
		},
	},
	{
		fn: "fillSensingOccupancyConfig", typ: "sensing.OccupancyConfig", imp: "thingfabric.dev/go-fabric/cluster/sensing", alias: "sensing",
		clusters: []string{"OccupancySensing"},
		fields:   []string{"HoldTime", "HoldTimeLimits"},
	},
	{
		fn: "fillServiceareaConfig", typ: "servicearea.Config", imp: "thingfabric.dev/go-fabric/cluster/servicearea", alias: "servicearea",
		clusters: []string{"ServiceArea"},
		fields: []string{
			"CurrentArea", "EstimatedEndTime", "Progress", "SelectedAreas", "SupportedAreas",
			"SupportedMaps",
		},
	},
	{
		fn: "fillSwitchserverConfig", typ: "switchserver.Config", imp: "thingfabric.dev/go-fabric/cluster/switch", alias: "switchserver",
		clusters: []string{"Switch"},
		fields:   []string{"CurrentPosition", "MultiPressMax", "NumberOfPositions"},
	},
	{
		fn: "fillTargetnavigatorState", typ: "targetnavigatordef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/targetnavigator", alias: "targetnavigatordef",
		clusters: []string{"TargetNavigator"},
		fields:   []string{"CurrentTarget", "TargetList"},
	},
	{
		fn: "fillThermoTemperatureControlConfig", typ: "thermo.TemperatureControlConfig", imp: "thingfabric.dev/go-fabric/cluster/thermo", alias: "thermo",
		clusters: []string{"TemperatureControl"},
		fields: []string{
			"MaxTemperature", "MinTemperature", "SelectedTemperatureLevel", "Step",
			"SupportedTemperatureLevels", "TemperatureSetpoint",
		},
	},
	{
		fn: "fillThermostatConfig", typ: "thermo.ThermostatConfig", imp: "thingfabric.dev/go-fabric/cluster/thermo", alias: "thermo",
		clusters: []string{"Thermostat"},
		fields: []string{
			"AbsMaxCoolSetpointLimit", "AbsMaxHeatSetpointLimit", "AbsMinCoolSetpointLimit",
			"AbsMinHeatSetpointLimit", "ActivePresetHandle", "ActiveScheduleHandle", "CriticalFreezeProtection",
			"CriticalOverheatProtection", "MaxCoolSetpointLimit",
			"MaxHeatSetpointLimit", "MaxThermostatSuggestions", "MinCoolSetpointLimit", "MinHeatSetpointLimit",
			"MinSetpointDeadBand", "NumberOfPresets", "NumberOfScheduleTransitionPerDay",
			"NumberOfScheduleTransitions", "NumberOfSchedules", "PresetTypes", "Presets", "ScheduleTypes",
			"Schedules", "TemperatureSetpointHold", "ThermostatRunningState",
		},
	},
	{
		fn: "fillValveConfig", typ: "valve.Config", imp: "thingfabric.dev/go-fabric/cluster/valve", alias: "valve",
		clusters: []string{"ValveConfigurationAndControl"},
		fields:   []string{"LevelStep"},
	},
	{
		fn: "fillWakeonlanState", typ: "wakeonlandef.State", imp: "thingfabric.dev/go-fabric/cluster/spec/wakeonlan", alias: "wakeonlandef",
		clusters: []string{"WakeOnLan"},
		fields:   []string{"LinkLocalAddress", "MacAddress"},
	},
}
