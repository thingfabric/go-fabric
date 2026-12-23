// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package camera contains the servers of the camera surface (milestone 6,
// concept v10 §C waves 26-A1 to 26-A3): the signalling side of a WebRTC
// stream, the chime, the camera's pan, tilt and zoom, its streams, its
// zones and its transports.
//
//   - [Requestor] serves WebRtcTransportRequestor (0x0554) after matter.js's
//     WebRtcTransportRequestorServer
//     (packages/node/src/behaviors/web-rtc-transport-requestor/
//     WebRtcTransportRequestorServer.ts at effbe2151): the session table, the
//     peer's identity checks on Offer, Answer, IceCandidates and End, the
//     hold of a provider's signals that arrive before their session is
//     registered, and the signalling handed to the host's [wrdef.RequestorPort].
//   - [Chime] serves Chime (0x0556) and [AvSettings] serves
//     CameraAvSettingsUserLevelManagement (0x0552). matter.js serves both
//     with the generated behaviour only (ChimeServer.ts,
//     CameraAvSettingsUserLevelManagementServer.ts at effbe2151), so their
//     rules are connectedhomeip's at the harness commit 043d5633
//     (src/app/clusters/chime-server/ChimeCluster.cpp,
//     src/app/clusters/camera-av-settings-user-level-management-server/
//     CameraAvSettingsUserLevelManagementLogic.cpp), cited by line; the
//     Ahead-of-matter.js register in notes/parity/by_design.md lists them.
//   - [AvStream] serves CameraAvStreamManagement (0x0551) after
//     connectedhomeip as well (src/app/clusters/
//     camera-av-stream-management-server/CameraAVStreamManagementCluster.cpp
//     at 043d5633): the allocated streams behind a port per encoder and the
//     capture, reference-counted for the transports.
//   - [Zones] serves ZoneManagement (0x0550) after matter.js
//     (packages/node/src/behaviors/zone-management/ZoneManagementServer.ts
//     and TwoDCartesianGeometry.ts at effbe2151): the zones and triggers
//     behind the [zmdef.ZonePort], the zone IDs the server assigns
//     ([ZonesConfig].LastZoneID or the port's [LastZoneIDSource]), the
//     polygon rules ([ZoneSelfIntersecting]); the configuration limits and
//     the Sensitivity write are the model's constraints, checked as
//     connectedhomeip's ZoneManagementCluster.cpp does.
//   - [Provider] serves WebRtcTransportProvider (0x0553) and [PushTransport]
//     serves PushAvStreamTransport (0x0555), the camera's two transports, after
//     connectedhomeip (src/app/clusters/webrtc-transport-provider-server/
//     WebRTCTransportProviderCluster.cpp, push-av-stream-transport-server/
//     PushAVStreamTransportLogic.cpp at 043d5633): the WebRTC sessions and
//     the push connections, each request checked against the camera's
//     [StreamSource] and, for a push transport, its [ZoneSource] and the
//     node's TLS servers (cluster/tls, node.Config.TLS) before the host's [wpdef.ProviderPort] or
//     [padef.PushTransportPort] runs it. The camera's own signals to the
//     requestor — [Provider.Offer], [Provider.Answer], [Provider.IceCandidates],
//     [Provider.End] — follow the camera app's provider manager
//     (examples/camera-app/linux/src/clusters/webrtc-provider/
//     webrtc-provider-manager.cpp at 043d5633) over the [PeerConnector] the
//     node attaches.
//
// Each server is built on its generated definition (cluster/spec/…, ADR
// 0013) and the generated server ([specserver.Server]); its port is the
// generated one (<cluster>def.Declare), aliased here. The module holds the
// state and the rules and no media stack: the host plays the sound, moves
// the camera and runs the WebRTC peer connection (concept v10 §D).
//
// Persistence: chip persists SelectedChime and Enabled
// (ChimeCluster.cpp:83-104, :221-223, :233-235) and the camera's position,
// presets and DPTZ streams (CameraAvSettingsUserLevelManagementLogic.cpp:
// 139-338), the allocated streams, the priorities and the settings of the
// stream management (CameraAVStreamManagementCluster.cpp:1363-1962) and
// the Sensitivity of the zone management (ZoneManagementCluster.cpp:
// 147-177; its zones and triggers are the delegate's). Here the node
// persists them: its persister keeps every nonvolatile attribute of a
// server the module built, writable or not, and gives it back before the
// endpoint is served — the allocated streams and the push transports
// through the servers' RestoreAttributes (specserver.Restorer), the
// streams' reference counts at 0. The zones and triggers are the
// ZonePort's, as chip's are the delegate's. A host that builds these
// servers without the node persists them itself and hands them back
// through the declaration's Initial and the configurations' allocated
// streams and connections.
package camera
