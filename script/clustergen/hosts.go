// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import "slices"

// The host interfaces (brief CK-2, issue #293): the methods of a kit
// server that a host calls and the typed server does not reach — a
// validated host change with its own rule, a state machine input, a
// query of state no attribute carries. They are declared here, next to
// the ports, so that every cluster whose kit server has some gets a Host
// interface in its <cluster>def package and a Server.Host accessor, and
// the kit server implements the interface. What Set, Get, OnChanged,
// OnWrite, MarkChanged, Handle<Command> and Record<Event> already reach
// stays out, as does the bridge's wiring (SetEndpoint). A Host may embed
// a contract interface the kit server implements for host inputs (the
// switch's contract.SwitchPositionSink and contract.SwitchEventEmitter):
// a method line naming the interface embeds it, and the device's decision
// table lists its methods as the Host's. Hand-written: which methods are
// host methods is the server's decision, not the schema's.

// hostDecl is a cluster's Host interface: its doc after the standard
// first line, its method lines (a line starting with "//" is the next
// method's doc), the types they need beyond the generated ones (rendered
// before the interface) and the packages they name.
type hostDecl struct {
	server  string // the kit server, as the doc names it
	doc     []string
	methods []string
	types   []string
	imports []string
}

// alarmBaseHost is the Host of every AlarmBase derivation (cluster/alarmbase).
var alarmBaseHost = hostDecl{
	server: "cluster/alarmbase Server",
	methods: []string{
		"// ResetLatchedAlarms clears alarms from State, latched or not —",
		"// chip's ResetLatchedAlarms; Set's State keeps a latched alarm. An",
		"// alarm outside Supported is refused.",
		"ResetLatchedAlarms(ctx context.Context, alarms uint32) error",
	},
}

// hosts are the clusters whose kit server has host methods.
var hosts = map[string]hostDecl{
	"SmokeCoAlarm": {
		server: "cluster/alarm Server",
		methods: []string{
			"// Refresh reads the StateSource and emits the events its change",
			"// since the previous Refresh calls for — for a source that is no",
			"// contract.ChangeNotifier.",
			"Refresh(ctx context.Context)",
		},
	},
	"RefrigeratorAlarm": alarmBaseHost,
	"DishwasherAlarm":   alarmBaseHost,
	"TemperatureAlarm":  alarmBaseHost,
	"BooleanStateConfiguration": {
		server: "cluster/boolcfg Server",
		methods: []string{
			"// SetSensorFault records a sensor fault: the SensorFault event is",
			"// emitted on every call when the event is in the EventList, and",
			"// the SensorFault attribute, when served, changes with it.",
			"SetSensorFault(ctx context.Context, fault SensorFaultBitmap)",
		},
	},
	"Thermostat": {
		server: "cluster/thermo ThermostatServer",
		methods: []string{
			"// SetMeasuredTemperature records the temperature the host measured,",
			"// in 0.01 °C, nil for none: LocalTemperatureCalibration applies to a",
			"// non-null value before it is served as LocalTemperature, which stays",
			"// null with LocalTemperatureNotExposed.",
			"// A calibrated value outside int16 is refused.",
			"SetMeasuredTemperature(ctx context.Context, t *int16) error",
			"// SetOccupied records the occupancy the host measured (OCC): the",
			"// Occupancy attribute follows, and so do the setpoints in effect.",
			"// Without OCC it is refused.",
			"SetOccupied(ctx context.Context, occupied bool) error",
			"// ActivatePreset activates the preset handle names (nil: none) with",
			"// its setpoints, as the SetActivePresetRequest command does, run as",
			"// the host: a handle that names no stored preset is INVALID_COMMAND,",
			"// and without the Presets feature the call is UNSUPPORTED_COMMAND.",
			"// Otherwise the handle becomes ActivePresetHandle and the setpoints",
			"// of the occupancy in effect take the preset's, clamped to their",
			"// limits; nil clears the handle and moves no setpoint. The moved",
			"// setpoints reach the Sink before they are stored, so the Sink must",
			"// not call back into the server. Set of ActivePresetHandle sets the",
			"// handle alone. The activation is matter.js's setActivePresetRequest",
			"// called by the application, ThermostatServer.ts:540-542 with :512-527",
			"// and :545-556 at effbe2151; the refusal without the feature and the",
			"// Sink order are this module's.",
			"ActivatePreset(ctx context.Context, handle []byte) error",
			"// SetLocalTemperatureChangeThreshold changes the smallest change of",
			"// LocalTemperature, in 0.01 °C, that the LocalTemperatureChange",
			"// event reports (50 unless configured). With the event (TEVT without",
			"// LTNE) a value of 0 or below is refused and the threshold kept; a",
			"// change waiting for the end of the 60 s window is judged against",
			"// the new threshold. matter.js's localTemperatureChangeThreshold",
			"// state, checked on every change, ThermostatServer.ts:2179-2180 and",
			"// :2186-2192 at effbe2151.",
			"SetLocalTemperatureChangeThreshold(threshold int16) error",
		},
	},
	"CameraAvSettingsUserLevelManagement": {
		server: "cluster/camera AvSettings",
		methods: []string{
			"// AddMoveCapableVideoStream adds an allocated stream with its",
			"// default viewport to DPTZStreams; a refused viewport is the error.",
			"AddMoveCapableVideoStream(ctx context.Context, videoStreamID uint16, viewport ViewportStruct) error",
			"// UpdateMoveCapableVideoStream sets a known stream's viewport; an",
			"// unknown stream changes nothing and is the error.",
			"UpdateMoveCapableVideoStream(ctx context.Context, videoStreamID uint16, viewport ViewportStruct) error",
			"// UpdateMoveCapableVideoStreams sets every stream's viewport, after",
			"// the device's default viewport changed.",
			"UpdateMoveCapableVideoStreams(ctx context.Context, viewport ViewportStruct) error",
			"// RemoveMoveCapableVideoStream removes a deallocated stream; an",
			"// unknown one changes nothing and is the error.",
			"RemoveMoveCapableVideoStream(ctx context.Context, videoStreamID uint16) error",
			"// PhysicalMovementComplete reports the end of the movement a",
			"// command started: on success (nil) the target becomes",
			"// MPTZPosition; either way MovementState returns to Idle.",
			"PhysicalMovementComplete(ctx context.Context, err error) error",
		},
	},
	"Chime": {
		server: "cluster/camera Chime",
		methods: []string{
			"// SoundsChanged reports a change of the port's installed sounds:",
			"// InstalledChimeSounds advances its data version and is reported.",
			"SoundsChanged(ctx context.Context) error",
		},
	},
	"CameraAvStreamManagement": {
		server: "cluster/camera AvStream",
		methods: []string{
			"// UpdateVideoStreamRefCount counts the video stream's use by a",
			"// transport up or down; a stream in use is not deallocated.",
			"UpdateVideoStreamRefCount(ctx context.Context, videoStreamID uint16, increment bool) error",
			"// UpdateAudioStreamRefCount counts the audio stream's use up or",
			"// down.",
			"UpdateAudioStreamRefCount(ctx context.Context, audioStreamID uint16, increment bool) error",
			"// UpdateSnapshotStreamRefCount counts the snapshot stream's use up",
			"// or down.",
			"UpdateSnapshotStreamRefCount(ctx context.Context, snapshotStreamID uint16, increment bool) error",
			"// ReusableVideoStreamID is an allocated video stream a request",
			"// can reuse (chip's GetReusableVideoStreamId).",
			"ReusableVideoStreamID(req VideoStreamStruct) (uint16, bool)",
			"// ReusableSnapshotStreamID is an allocated snapshot stream a",
			"// request can reuse (chip's GetReusableSnapshotStreamId).",
			"ReusableSnapshotStreamID(req SnapshotStreamStruct) (uint16, bool)",
			"// ResourceAvailable reports whether a stream of the candidate's",
			"// encoded pixel rate still fits (chip's",
			"// IsResourceAvailableForStreamAllocation).",
			"ResourceAvailable(candidateEncodedPixelRate uint32, encoderRequired bool) bool",
			"// PrivacyModes returns HardPrivacyModeOn,",
			"// SoftRecordingPrivacyModeEnabled and",
			"// SoftLivestreamPrivacyModeEnabled, false where the server does not",
			"// serve one: what a transport checks before it streams.",
			"PrivacyModes() (hard, softRecording, softLivestream bool)",
		},
	},
	"ZoneManagement": {
		server: "cluster/camera Zones",
		methods: []string{
			"// ZoneTriggered emits the ZoneTriggered event the host reports for",
			"// a zone, under the zone's trigger control.",
			"ZoneTriggered(ctx context.Context, zoneID uint16, reason ZoneEventTriggeredReasonEnum) error",
			"// ZoneStopped emits the ZoneStopped event the host reports for a",
			"// zone.",
			"ZoneStopped(ctx context.Context, zoneID uint16, reason ZoneEventStoppedReasonEnum) error",
		},
	},
	"AmbientContextSensing": {
		server: "cluster/sensing AmbientContext",
		methods: []string{
			"// AddDetection records a detection the device made, its tags on",
			"// AmbientContextTypeSupported: a new one is held for HoldTime and",
			"// emits AmbientContextDetectStarted, the same one again keeps its",
			"// start and hold, capped at HoldTimeLimits.HoldTimeMax (chip's",
			"// AddDetection).",
			"AddDetection(ctx context.Context, d AmbientContextTypeStruct) error",
			"// SetObjectCount records the device's object count (OC & OI), held",
			"// for HoldTime against ObjectCountConfig's threshold (chip's",
			"// SetObjectCount).",
			"SetObjectCount(ctx context.Context, count uint16) error",
			"// Close stops the hold-time timer (chip's Shutdown).",
			"Close()",
		},
	},
	"CommodityTariff": {
		server: "cluster/energy CommodityTariffServer",
		methods: []string{
			"// SyncTime is chip's time poll: a delayed tariff whose StartDate",
			"// has come is committed, and the current day, day entry and",
			"// tariff components are derived again at the server's clock. The",
			"// server runs it itself with a SyncInterval.",
			"SyncTime(ctx context.Context) error",
		},
	},
	"DeviceEnergyManagement": {
		server: "cluster/energy DeviceEnergyManagementServer",
		methods: []string{
			"// Close stops the adjustment and pause timers.",
			"Close()",
		},
	},
	"EnergyEvse": {
		server: "cluster/energy EvseServer",
		doc: []string{
			"The charger is a state machine the hardware's inputs drive; the",
			"attributes it computes from them are refused by Set.",
		},
		methods: []string{
			"// SetHardwareState is the hardware's plug and demand state",
			"// (chip's HwSetState): NotPluggedIn, PluggedInNoDemand and",
			"// PluggedInDemand drive the state machine, any other is FAILURE.",
			"SetHardwareState(ctx context.Context, next StateEnum) error",
			"// SetFault records a fault (chip's HwSetFault): Fault is emitted,",
			"// FaultState changes, the state machine enters or leaves Fault;",
			"// the same fault again is FAILURE.",
			"SetFault(ctx context.Context, fault FaultStateEnum) error",
			"// SetMaxHardwareChargeCurrent is the hardware's charge limit in mA",
			"// (chip's HwSetMaxHardwareChargeCurrentLimit).",
			"SetMaxHardwareChargeCurrent(ctx context.Context, mA int64) error",
			"// SetMaxHardwareDischargeCurrent is the hardware's discharge limit",
			"// in mA (chip's HwSetMaxHardwareDischargeCurrentLimit).",
			"SetMaxHardwareDischargeCurrent(ctx context.Context, mA int64) error",
			"// SetCableAssemblyLimit is the cable's limit in mA (chip's",
			"// HwSetCableAssemblyLimit).",
			"SetCableAssemblyLimit(ctx context.Context, mA int64) error",
			"// SetNominalMainsVoltage is the mains voltage in mV (chip's",
			"// HwSetNominalMainsVoltage); below 100 V is CONSTRAINT_ERROR.",
			"SetNominalMainsVoltage(ctx context.Context, mV int64) error",
			"// ReportRFID emits the Rfid event (chip's HwSetRFID).",
			"ReportRFID(ctx context.Context, uid []byte) error",
			"// DiagnosticsComplete returns from DisabledDiagnostics to Disabled",
			"// (chip's HwDiagnosticsComplete); in any other SupplyState it is",
			"// FAILURE.",
			"DiagnosticsComplete(ctx context.Context) error",
			"// HardwareState returns the state the hardware last reported.",
			"HardwareState() StateEnum",
			"// MaxHardwareChargeCurrent returns the hardware charge limit in mA.",
			"MaxHardwareChargeCurrent() int64",
			"// MaxHardwareDischargeCurrent returns the hardware discharge limit",
			"// in mA.",
			"MaxHardwareDischargeCurrent() int64",
			"// CableAssemblyLimit returns the cable's limit in mA.",
			"CableAssemblyLimit() int64",
			"// NominalMainsVoltage returns the mains voltage in mV.",
			"NominalMainsVoltage() int64",
			"// IsPluggedIn reports whether a vehicle is plugged in (chip's",
			"// IsEvsePluggedIn).",
			"IsPluggedIn() bool",
			"// Targets returns the stored charging target schedules.",
			"Targets() []ChargingTargetScheduleStruct",
			"// Close stops the enabled-until timer.",
			"Close()",
		},
	},
	"DoorLock": {
		server: "cluster/lock DoorLockServer",
		methods: []string{
			"// SetDoorState records the door's state (DPS) and emits",
			"// DoorStateChange; DoorOpen and DoorClosed count in DoorOpenEvents",
			"// and DoorClosedEvents when they are served.",
			"SetDoorState(ctx context.Context, state DoorStateEnum) error",
			"// Users returns a copy of the user database.",
			"Users() []store.DoorLockUser",
		},
		imports: []string{"thingfabric.dev/go-fabric/store"},
	},
	"ThreadNetworkDirectory": {
		server: "cluster/netinfra ThreadDirectoryServer",
		methods: []string{
			"// ReloadNetworks re-reads the ThreadNetworkStore after the host",
			"// changed it outside the cluster and reports ThreadNetworks when",
			"// it moved; a preferred network the store no longer holds is",
			"// cleared.",
			"ReloadNetworks(ctx context.Context) error",
		},
	},
	"WiFiNetworkManagement": {
		server: "cluster/netinfra WiFiManagementServer",
		methods: []string{
			"// SetNetworkCredentials stores the network's SSID and passphrase:",
			"// a pair outside chip's limits changes nothing and is refused;",
			"// Ssid and PassphraseSurrogate change with it.",
			"SetNetworkCredentials(ctx context.Context, ssid, passphrase []byte) error",
			"// ClearNetworkCredentials drops the credentials: Ssid and",
			"// PassphraseSurrogate read null.",
			"ClearNetworkCredentials(ctx context.Context) error",
			"// Passphrase returns the stored passphrase, nil without",
			"// credentials.",
			"Passphrase() []byte",
		},
	},
	"ServiceArea": {
		server: "cluster/servicearea Server",
		methods: []string{
			"// RemoveSupportedAreasEntry removes an area and everything that",
			"// names it: it leaves SelectedAreas and Progress, and CurrentArea",
			"// becomes null when it was the area.",
			"RemoveSupportedAreasEntry(ctx context.Context, areaID uint32)",
			"// RemoveSupportedMapsEntry removes a map and the first area that",
			"// lies on it.",
			"RemoveSupportedMapsEntry(ctx context.Context, mapID uint32)",
		},
	},
	"Switch": {
		server: "cluster/switch Server",
		doc: []string{
			"The positions and presses come in through the server's",
			"contract.SwitchPositionSink and contract.SwitchEventEmitter, which",
			"Host embeds.",
		},
		methods: []string{
			"// SwitchPositionSink takes the raw and the decided position.",
			"contract.SwitchPositionSink",
			"// SwitchEventEmitter takes the presses of a momentary switch.",
			"contract.SwitchEventEmitter",
			"// RawPosition returns the last raw position reported, debounced",
			"// or not.",
			"RawPosition() uint8",
			"// SetDebounceDelay sets the debounce delay of a raw position; 0",
			"// decides one at once.",
			"SetDebounceDelay(d time.Duration)",
			"// SetLongPressDelay sets the hold that makes a press long; 0 is",
			"// the default.",
			"SetLongPressDelay(d time.Duration)",
			"// SetMultiPressDelay sets the release that ends a multi-press",
			"// sequence; 0 is the default.",
			"SetMultiPressDelay(d time.Duration)",
			"// ResetState drops what is under way, a position in its debounce, the",
			"// timers and the undelivered results, and begins a new cycle.",
			"ResetState(ctx context.Context)",
		},
		imports: []string{"time"},
	},
	"Binding": {
		server: "cluster/core Binding",
		methods: []string{
			"// Entries returns every fabric's entries, in list order.",
			"Entries() []TargetStruct",
			"// OnChange registers fn to learn, after each committed write, the",
			"// entries one fabric gained (added) and lost (removed), once per",
			"// fabric whose entries changed; it returns the function that",
			"// removes the registration.",
			"OnChange(fn func(ctx context.Context, fabricIndex datatype.FabricIndex, added, removed []TargetStruct)) (stop func())",
		},
	},
	"WebRtcTransportRequestor": {
		server: "cluster/camera Requestor",
		types: []string{
			"// SessionKey is the key of a tracked session: its id with the peer's",
			"// fabric and node, since the id is the provider's choice and another",
			"// provider, or the same one on another fabric, can choose the same.",
			"// Mirrors matter.js WebRtcTransportRequestorServer.ts:407",
			"// (SessionKey) and :396-398 (isSameSession).",
			"type SessionKey struct {",
			"\tID          uint16",
			"\tFabricIndex datatype.FabricIndex",
			"\tPeerNodeID  datatype.NodeID",
			"}",
			"",
			"// KeyOf is the key of a session.",
			"func KeyOf(s WebRTCSessionStruct) SessionKey {",
			"\treturn SessionKey{ID: s.Id, FabricIndex: s.FabricIndex, PeerNodeID: s.PeerNodeId}",
			"}",
		},
		methods: []string{
			"// UpsertSession registers or updates a session the host has with a",
			"// peer, which appears in CurrentSessions; without it the peer's",
			"// signalling for the session is refused, or waits under a hold.",
			"UpsertSession(ctx context.Context, session WebRTCSessionStruct) error",
			"// RemoveSession stops tracking a session, after the host tore its",
			"// stream down; a key no session has changes nothing.",
			"RemoveSession(ctx context.Context, key SessionKey)",
		},
	},
	"WebRtcTransportProvider": {
		server: "cluster/camera Provider",
		methods: []string{
			"// UpsertSession stores or replaces a session of CurrentSessions by",
			"// its id — the host's change of a session the provider signals",
			"// (connectedhomeip WebRTCTransportProviderCluster::UpsertSession).",
			"UpsertSession(ctx context.Context, session WebRTCSessionStruct) error",
			"// RemoveSession drops the session of the id from CurrentSessions;",
			"// an unknown id changes nothing (chip's RemoveSession).",
			"RemoveSession(ctx context.Context, sessionID uint16)",
			"// Sessions returns CurrentSessions, in the order the sessions were",
			"// added: a deep copy, which the caller may change.",
			"Sessions() []WebRTCSessionStruct",
			"// Offer sends the camera's SDP offer for a session SolicitOffer",
			"// opened, as the requestor's Offer command.",
			"Offer(ctx context.Context, sessionID uint16, sdp string) error",
			"// Answer sends the camera's SDP answer to a ProvideOffer, as the",
			"// requestor's Answer command.",
			"Answer(ctx context.Context, sessionID uint16, sdp string) error",
			"// IceCandidates sends the ICE candidates the camera gathered, as",
			"// the requestor's IceCandidates command; an empty list is not sent.",
			"IceCandidates(ctx context.Context, sessionID uint16, candidates []ICECandidateStruct) error",
			"// End ends the session with the reason, as the requestor's End",
			"// command, and takes it out of CurrentSessions.",
			"End(ctx context.Context, sessionID uint16, reason WebRTCEndReasonEnum) error",
		},
	},
	"PushAvStreamTransport": {
		server: "cluster/camera PushTransport",
		methods: []string{
			"// TransportStarted emits PushTransportBegin for a connection the",
			"// host started; an unknown connection is NOT_FOUND",
			"// (connectedhomeip NotifyTransportStarted).",
			"// activationReason is a Command trigger's and required for one; any",
			"// other trigger's event carries none. cmafSessionNumber is the",
			"// session's, nil to ask the port: with it the event is emitted for a",
			"// connection that is gone already.",
			"TransportStarted(ctx context.Context, connectionID uint16, triggerType TransportTriggerTypeEnum, activationReason *TriggerActivationReasonEnum, cmafSessionNumber *uint64) error",
			"// TransportStopped emits PushTransportEnd for a connection the",
			"// host stopped (chip's NotifyTransportStopped).",
			"// cmafSessionNumber is as TransportStarted's.",
			"TransportStopped(ctx context.Context, connectionID uint16, cmafSessionNumber *uint64) error",
		},
	},
	"TlsCertificateManagement": {
		server: "cluster/tls CertificateManagement",
		types: []string{
			"// DependencyChecker answers whether a certificate is still named by",
			"// a provisioned TLS endpoint, which keeps it from being removed",
			"// (INVALID_IN_STATE); the node's TlsClientManagement server is one.",
			"// Mirrors connectedhomeip Tls::CertificateDependencyChecker",
			"// (tls-certificate-management-server/CertificateTable.h:212-237).",
			"type DependencyChecker interface {",
			"\tRootCertificateInUse(fabricIndex datatype.FabricIndex, caid uint16) bool",
			"\tClientCertificateInUse(fabricIndex datatype.FabricIndex, ccdid uint16) bool",
			"}",
		},
		methods: []string{
			"// RootCertificate returns a fabric's root certificate of the id.",
			"RootCertificate(fabricIndex datatype.FabricIndex, caid uint16) (TLSCertStruct, bool)",
			"// ClientCertificate returns a fabric's client certificate of the",
			"// id; ClientCertificate is null until it is provisioned.",
			"ClientCertificate(fabricIndex datatype.FabricIndex, ccdid uint16) (TLSClientCertificateDetailStruct, bool)",
		},
	},
	"TlsClientManagement": {
		server: "cluster/tls ClientManagement",
		methods: []string{
			"// ProvisionedEndpoint returns a fabric's provisioned TLS endpoint",
			"// (connectedhomeip FindProvisionedEndpointByID); the",
			"// PushAvStreamTransport server validates a TLSEndpointID with it.",
			"ProvisionedEndpoint(fabricIndex datatype.FabricIndex, endpointID uint16) (TLSEndpointStruct, bool)",
			"// MutateEndpointReferenceCount counts a use of an endpoint by",
			"// holder up or down; an endpoint in use is not removed (chip's",
			"// MutateEndpointReferenceCount, which names no holder). A holder is",
			"// any name that stays the same across restarts.",
			"MutateEndpointReferenceCount(ctx context.Context, holder string, fabricIndex datatype.FabricIndex, endpointID uint16, delta int8) error",
			"// HoldEndpoints makes uses the whole of holder's share, nil ends it.",
			"// The shares are stored with the endpoints: one lasts until its",
			"// holder states another, its endpoint's fabric leaves, or it is",
			"// ended. The node ends a device's when the device is forgotten",
			"// (node.Aggregator.Forget) or its partition retired, not when it is",
			"// removed; for a holder of its own that never returns the host",
			"// calls HoldEndpoints with nil.",
			"HoldEndpoints(ctx context.Context, holder string, uses []EndpointUse) error",
			"// RootCertificateInUse and ClientCertificateInUse are the",
			"// TlsCertificateManagement server's dependency check.",
			"RootCertificateInUse(fabricIndex datatype.FabricIndex, caid uint16) bool",
			"ClientCertificateInUse(fabricIndex datatype.FabricIndex, ccdid uint16) bool",
		},
		types: []string{
			"// EndpointUse is how often a holder uses one TLS endpoint.",
			"type EndpointUse struct {",
			"\tFabricIndex datatype.FabricIndex",
			"\tEndpointID  uint16",
			"\tCount       uint8",
			"}",
		},
	},
	"ThreadBorderRouterManagement": {
		server: "cluster/threadbr ManagementServer",
		methods: []string{
			"// Refresh reads the border router again and reports what moved;",
			"// the host schedules it.",
			"Refresh(ctx context.Context) error",
		},
	},
	"ThreadNetworkDiagnostics": {
		server: "cluster/threadbr DiagnosticsServer",
		methods: []string{
			"// Refresh reads the border router again and reports what moved.",
			"Refresh(ctx context.Context) error",
		},
	},
	"EcosystemInformation": {
		server: "cluster/core EcosystemInformation",
		methods: []string{
			"// DirectoryChanged tells the server the host's directory moved:",
			"// DeviceDirectory and LocationDirectory change.",
			"DirectoryChanged(ctx context.Context)",
		},
	},
}

// hostInterface renders a cluster's Host interface and the typed server's
// Host accessor; nothing for a cluster without a hosts entry.
func (g *generator) hostInterface(w *writer) {
	h, ok := hosts[g.c.Name]
	if !ok {
		return
	}
	w.p("")
	for _, line := range h.types {
		w.p("%s", line)
	}
	if len(h.types) > 0 {
		w.p("")
	}
	w.p("// Host is the %s kit server's host methods: the ones Set, Get and", g.c.Name)
	w.p("// the typed handlers do not reach (%s).", h.server)
	for _, line := range h.doc {
		w.p("// %s", line)
	}
	w.p("//")
	w.p("// A method that changes the server's state takes the host's ctx first")
	w.p("// and enters it as Set does — its cancellation and deadline stripped,")
	w.p("// every module request value masked — so the change's observers and")
	w.p("// events see the entered context; it is not abortable. An accessor, a")
	w.p("// configuration setter and Close take none.")
	w.p("type Host interface {")
	for _, m := range h.methods {
		w.p("\t%s", g.qualify(m))
	}
	w.p("}")
	w.p("")
	w.p("// Host returns the mounted server's host methods when it implements")
	w.p("// Host — the kit's server does; nil for a server that does not, as the")
	w.p("// generated one and a host's own (Declare.HostServer) normally do not.")
	w.p("func (s *Server) Host() Host {")
	w.p("\th, _ := s.Underlying().(Host)")
	w.p("\treturn h")
	w.p("}")
}

// hostImports are the packages the cluster's ports and Host name beyond
// the generated ones, sorted, each once.
func hostImports(name string) []string {
	imps := slices.Clone(ports[name].imports)
	for _, imp := range hosts[name].imports {
		if !slices.Contains(imps, imp) {
			imps = append(imps, imp)
		}
	}
	slices.Sort(imps)
	return imps
}
