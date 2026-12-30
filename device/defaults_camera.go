// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	avdef "thingfabric.dev/go-fabric/cluster/spec/cameraavsettingsuserlevelmanagement"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The kit's camera servers (cluster/camera): the WebRtcTransportRequestor is the
// default of every device that mounts the cluster — matter.js's
// CameraControllerDevice with WebRtcTransportRequestorServer — and takes its
// RequestorPort when the declaration carries one; Chime and
// CameraAvSettingsUserLevelManagement run on the ports their declarations carry
// and keep the generated server without them. Each takes the values the host
// persisted from the declaration's Initial ([take], configfill_gen.go).
// CameraAvStreamManagement and ZoneManagement run on the ports their declarations
// carry — a stream port per feature, the ZonePort — and keep the generated server
// without them. WebRtcTransportProvider and PushAvStreamTransport run on the
// ProviderPort and PushTransportPort their declarations carry, against the
// device's CameraAvStreamManagement and ZoneManagement servers
// (PushAvStreamTransport is built after them, coupledLast) and the TLS lookups
// its declaration names; the two TLS servers run where the device type lists them
// (RootNode), the certificate server on its CertificatePort, the client server
// over the device's certificate server.

// cameraDefaults are the camera servers ([selfHeldDefaults]).
var cameraDefaults = map[datatype.ClusterID]serverFactory{
	wrdef.ClusterID:    newRequestorServer,
	chimedef.ClusterID: newChimeServer,
	avdef.ClusterID:    newAvSettingsServer,
	csdef.ClusterID:    newAvStreamServer,
	zmdef.ClusterID:    newZonesServer,
	wpdef.ClusterID:    newProviderServer,
	padef.ClusterID:    newPushTransportServer,
}

// newRequestorServer is the module's WebRtcTransportRequestor server
// ([camera.NewRequestor]); Initial.CurrentSessions registers sessions.
func newRequestorServer(b defaultBuild) (contract.ClusterServer, error) {
	cfg := camera.RequestorConfig{Version: b.version, Logger: b.logger}
	if d, ok := b.ports.(wrdef.Declare); ok {
		cfg.Port = d.RequestorPort
	}
	return camera.NewRequestor(cfg)
}

// newChimeServer is the module's Chime server ([camera.NewChime]) on the
// declared ChimePort; SelectedChime and Enabled start from Initial.
func newChimeServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(chimedef.Declare)
	if d.ChimePort == nil {
		return nil, notServed(fmt.Errorf("chime: %w", errNoPort))
	}
	cfg := camera.ChimeConfig{Version: b.version, Port: d.ChimePort}
	if v, ok := b.initial[chimedef.AttrSelectedChime].(uint8); ok {
		cfg.SelectedChime = v
		delete(b.initial, chimedef.AttrSelectedChime)
	}
	if v, ok := b.initial[chimedef.AttrEnabled].(bool); ok {
		cfg.Enabled = &v
		delete(b.initial, chimedef.AttrEnabled)
	}
	return camera.NewChime(cfg)
}

// newAvSettingsServer is the module's CameraAvSettingsUserLevelManagement
// server ([camera.NewAvSettings]) on the declared MechanicalPTZ and
// DigitalPTZ, with the features of the selection; the limits, MaxPresets,
// the position, the presets and the streams start from Initial.
func newAvSettingsServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(avdef.Declare)
	cfg := camera.AvSettingsConfig{
		Version:    b.version,
		Features:   avdef.Feature(b.opts.Features),
		Mechanical: d.MechanicalPTZ, Digital: d.DigitalPTZ,
	}
	fillCameraAvSettingsConfig(&cfg, b.initial)
	srv, err := camera.NewAvSettings(cfg)
	if errors.Is(err, camera.ErrAvSettingsConfig) || errors.Is(err, camera.ErrNoMechanicalPTZ) || errors.Is(err, camera.ErrNoDigitalPTZ) {
		return nil, notServed(err)
	}
	return srv, err
}

// newAvStreamServer is the module's CameraAvStreamManagement server
// ([camera.NewAvStream]) on the declared stream ports, with the features
// and optional attributes of the selection; the persisted streams and
// priorities start from Initial, every other value of Initial is set as
// the server's SetAttributes sets it.
func newAvStreamServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(csdef.Declare)
	cfg := camera.AvStreamConfig{
		Version:  b.version,
		Features: csdef.Feature(b.opts.Features), Attributes: b.opts.Attributes,
		Video: d.VideoStreamPort, Audio: d.AudioStreamPort, Snapshot: d.SnapshotStreamPort, Capture: d.SnapshotCapturePort,
	}
	fillCameraAvStreamConfig(&cfg, b.initial)
	fillAvStreamInitial(&cfg.Initial, b.initial)
	srv, err := camera.NewAvStream(cfg)
	if errors.Is(err, camera.ErrAvStreamConfig) || errors.Is(err, camera.ErrNoStreamPort) {
		return nil, notServed(err)
	}
	return srv, err
}

// newZonesServer is the module's ZoneManagement server ([camera.NewZones])
// on the declared ZonePort; the limits, Sensitivity, the zones and the
// triggers start from Initial.
func newZonesServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(zmdef.Declare)
	if d.ZonePort == nil {
		return nil, notServed(fmt.Errorf("zone management: %w", errNoPort))
	}
	cfg := camera.ZonesConfig{Version: b.version, Features: zmdef.Feature(b.opts.Features), Port: d.ZonePort}
	fillCameraZonesConfig(&cfg, b.initial)
	srv, err := camera.NewZones(cfg)
	if errors.Is(err, camera.ErrZonesConfig) {
		return nil, notServed(err)
	}
	return srv, err
}

// newProviderServer is the module's WebRtcTransportProvider server
// ([camera.NewProvider]) on the declared ProviderPort, against the
// device's CameraAvStreamManagement server, with the declared session
// bounds (issue #590) and the eviction at them (issue #634); a negative
// bound is the server's [camera.ErrNegativeMaxSessions], a negative
// EvictIdle its [camera.ErrNegativeEvictIdle], and either fails the build
// — judged before the port, so it is refused without one too (issue
// #600).
func newProviderServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(wpdef.Declare)
	if d.MaxSessions < 0 || d.MaxSessionsPerFabric < 0 {
		return nil, fmt.Errorf("webrtc transport provider: %w: MaxSessions %d, MaxSessionsPerFabric %d", camera.ErrNegativeMaxSessions, d.MaxSessions, d.MaxSessionsPerFabric)
	}
	if d.EvictIdle < 0 {
		return nil, fmt.Errorf("webrtc transport provider: %w: %v", camera.ErrNegativeEvictIdle, d.EvictIdle)
	}
	if d.ProviderPort == nil {
		return nil, notServed(fmt.Errorf("webrtc transport provider: %w", errNoPort))
	}
	cfg := camera.ProviderConfig{
		Version: b.version,
		Port:    d.ProviderPort, MaxSessions: d.MaxSessions, MaxSessionsPerFabric: d.MaxSessionsPerFabric,
		EvictIdle: d.EvictIdle, EvictAcrossFabrics: d.EvictAcrossFabrics, Logger: b.logger, Clock: b.clock,
	}
	if av, ok := b.sibling(csdef.ClusterID).(*camera.AvStream); ok {
		cfg.Streams = av
	}
	return camera.NewProvider(cfg)
}

// newPushTransportServer is the module's PushAvStreamTransport server
// ([camera.NewPushTransport]) on the declared PushTransportPort, against
// the device's CameraAvStreamManagement and ZoneManagement servers and
// the declared TLS lookups; Initial.CurrentConnections are the persisted
// transports.
func newPushTransportServer(b defaultBuild) (contract.ClusterServer, error) {
	d, _ := b.ports.(padef.Declare)
	if d.PushTransportPort == nil {
		return nil, notServed(fmt.Errorf("push av stream transport: %w", errNoPort))
	}
	cfg := camera.PushTransportConfig{
		Version:  b.version,
		Features: padef.Feature(b.opts.Features), Port: d.PushTransportPort,
		TLSEndpoints: d.TLSEndpoints, TLSCertificates: d.TLSCertificates, TLSHolder: b.key,
		Clock: b.clock,
	}
	if av, ok := b.sibling(csdef.ClusterID).(*camera.AvStream); ok {
		cfg.Streams = av
	}
	if z, ok := b.sibling(zmdef.ClusterID).(*camera.Zones); ok {
		cfg.Zones = z
	}
	// A value of another shape stays for the definition's check to refuse.
	if v, ok := b.initial[padef.AttrCurrentConnections]; ok && spec.Assign(&cfg.Connections, v) {
		delete(b.initial, padef.AttrCurrentConnections)
	}
	return camera.NewPushTransport(cfg)
}
