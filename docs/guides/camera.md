# Camera

`cluster/camera` holds the module's servers of the camera surface. The
module holds the state and the rules. The host supplies the media: it
plays the chime, moves the camera, encodes the streams, takes the
snapshots, detects motion in the zones and runs the WebRTC peer
connection. No
media stack, no WebRTC and no TLS live in the module. Each server runs
on a port of its generated declaration (`<cluster>def.Declare`), as the
Thermostat's `SchedulePort` does.

| Cluster | Server | Source of the rules | Port |
| --- | --- | --- | --- |
| WebRtcTransportRequestor (`0x0554`) | `camera.Requestor` | matter.js `WebRtcTransportRequestorServer.ts` | `RequestorPort` (optional) |
| Chime (`0x0556`) | `camera.Chime` | connectedhomeip `ChimeCluster.cpp` (ahead of matter.js) | `ChimePort` |
| CameraAvSettingsUserLevelManagement (`0x0552`) | `camera.AvSettings` | connectedhomeip `CameraAvSettingsUserLevelManagementLogic.cpp` (ahead of matter.js) | `MechanicalPTZ`, `MechanicalPresets`, `DigitalPTZ` |
| CameraAvStreamManagement (`0x0551`) | `camera.AvStream` | connectedhomeip `CameraAVStreamManagementCluster.cpp` (ahead of matter.js) | `VideoStreamPort`, `AudioStreamPort`, `SnapshotStreamPort`, `SnapshotCapturePort` |
| ZoneManagement (`0x0550`) | `camera.Zones` | matter.js `ZoneManagementServer.ts`, `TwoDCartesianGeometry.ts`; the limits and the Sensitivity write are the model's constraints, checked as connectedhomeip's `ZoneManagementCluster.cpp` does | `ZonePort` (optional `LastZoneIDSource`) |
| WebRtcTransportProvider (`0x0553`) | `camera.Provider` | connectedhomeip `WebRTCTransportProviderCluster.cpp` (ahead of matter.js) | `ProviderPort` |
| PushAvStreamTransport (`0x0555`) | `camera.PushTransport` | connectedhomeip `PushAVStreamTransportLogic.cpp` (ahead of matter.js) | `PushTransportPort`, `TLSEndpoints`, `TLSCertificates` |
| TlsCertificateManagement (`0x0801`) | `tls.CertificateManagement` | connectedhomeip `TLSCertificateManagementCluster.cpp` (ahead of matter.js) | `CertificatePort`, `CertificateStore` |
| TlsClientManagement (`0x0802`) | `tls.ClientManagement` | connectedhomeip `TLSClientManagementCluster.cpp` (ahead of matter.js) | `EndpointStore` |

The device kit makes `camera.Requestor` the default of every device that
mounts WebRtcTransportRequestor, such as `device.NewCameraController`.
Chime, CameraAvSettingsUserLevelManagement, CameraAvStreamManagement and
ZoneManagement, WebRtcTransportProvider and PushAvStreamTransport get the
kit's server once the declaration carries their ports; the two
transports check against the device's CameraAvStreamManagement and
ZoneManagement servers. The TLS servers (`cluster/tls`) are node-scoped:
`node.Config.TLS` (`node.TLSConfig`: the `CertificatePort`, the maxima,
the stores) mounts them on endpoint 0, as connectedhomeip serves them,
and hands their lookups to every PushAvStreamTransport whose declaration
names no `TLSEndpoints` or `TLSCertificates` of its own
(`PushTransport.AttachTLS`). Without the port they keep the
generated server, and the kit logs `device.default_server.generated`.

## The signalling model

A camera controller (the requestor) and a camera (the provider) set up a
WebRTC stream. The controller's host starts the stream and registers the
session. After that the camera signals the session on the controller's
WebRtcTransportRequestor:

1. The host calls `Requestor.UpsertSession` with the session it started.
   The session carries the id the provider allocated, the peer's node id
   and endpoint, the fabric, the stream usage and the stream ids. A
   session with the same id, fabric and peer node is replaced.
   `VideoStreamId` and `AudioStreamId` carry the first stream of each
   list, or null.
2. The camera invokes `Offer`, `Answer`, `IceCandidates` and `End`. Each
   command must name a session that the invoking peer holds: the same id,
   on the peer's fabric, from the peer's node. The session is looked up
   by all three, as two providers may use the same id.
3. A held session is handed to the `RequestorPort` with the signal:
   `Offer(session, request)`, `Answer(session, sdp)`,
   `IceCandidates(session, candidates)` or `End(session, reason)`. `End`
   removes the session from `CurrentSessions` first.
4. Any other session answers `NOT_FOUND`. A port that implements
   `RequestorRefusals` is told the signal, the id the peer named and the
   peer.
5. An empty candidate list answers `CONSTRAINT_ERROR`. A peer's empty
   list is refused by the request's schema already.
6. The host calls `Requestor.RemoveSession` when it tears a stream down
   itself.

The camera gives the session its id, and it may signal before its
SolicitOffer or ProvideOffer response reaches the host. A host that
registers the session only after the response holds the provider's
signals meanwhile: `release := Requestor.HoldUnknownSignals(fabricIndex,
peerNodeID)` before it sends the request, `release()` once the
registration succeeded or failed, and before it ends the session at
the provider. While a hold for the peer exists, a signal for a session
the requestor does not track waits for the registration — at most
`camera.EarlySignalHoldTime` (5 s) from its arrival, timed on
`RequestorConfig.Clock` — and is refused as in step 4 when the hold is
released, the time runs out or the bridge quiesces the server. At most 32
signals of one peer wait at once; one more is refused without a wait. A
waiting signal does not hold up the peer's other messages on the same
CASE session. Signals held for one session reach the port in no
particular order once it is registered, as in matter.js: candidates may
arrive before their Offer, and a held End may remove the session before
a held Offer, which is then refused. The module's controller (`controller/camera`) takes no
hold: it registers the session when the response arrives, before the
provider's next message on that session is handled.

A removed fabric's sessions leave `CurrentSessions` when the node removes
the fabric, as matter.js strips a fabric-sensitive list on the fabric's
deletion, and the port's `End` is told of each with UnknownReason, so the
host tears the stream down (`contract.FabricScopedState`).

The four commands are large messages, so a controller sends them over
TCP; the node serves them on the session they arrive on, whatever its
transport. `CurrentSessions` is fabric-sensitive: a peer reads its own
fabric's sessions only.

**The ACL entry.** The camera needs Operate access to the requestor. The
node writes that entry only into the fabrics the host grants through
`node.Config.WebRTCRequestor.GrantFabric`, and into no fabric by default.
At `Start`, after each commissioning and after each successful reassembly
of a started node the node asks `GrantFabric` for each of its fabrics; the
ask after a reassembly runs once the reassembly has released the
Aggregator, so that `GrantFabric` may call the Aggregator. Into each granted one it adds one Operate entry for CASE
with no subject, targeting the requestor's endpoint and cluster, unless the
fabric's ACL holds it already. Without a grant the fabric's administrator
writes the access itself. matter.js's `#nodeOnline` writes the entry into
the first fabric its node's own controller administers; a `Node` has no
controller of its own, so it asks the host. A grant only adds: an entry
written while a grant stood, or by a version that wrote it into the first
fabric, stays when the grant goes, until the fabric's administrator writes
the ACL without it. The node emits no AccessControlEntryChanged event for
the entry, because matter.js emits none for a change without a remote
actor.

### The camera's signals

The camera answers on the same clusters from its side. Once a controller
has opened a session with `SolicitOffer` or `ProvideOffer` and the
`ProviderPort` has returned it, the host signals the controller's
WebRtcTransportRequestor through `camera.Provider`:

- `Provider.Offer(ctx, sessionID, sdp)` sends the camera's offer for a
  session `SolicitOffer` opened (the deferred offer of a camera that was
  in standby, or the offer that follows at once).
- `Provider.Answer(ctx, sessionID, sdp)` sends the answer to a
  `ProvideOffer`.
- `Provider.IceCandidates(ctx, sessionID, candidates)` sends the
  candidates the camera gathered. An empty list is refused with
  `camera.ErrNoICECandidates` before anything is sent; a candidate whose
  `SdpMid` is empty goes as null, as connectedhomeip sends it.
- `Provider.End(ctx, sessionID, reason)` — `reason` a
  `webrtctransportprovider.WebRTCEndReasonEnum` — tells the requestor the camera
  ended the session and removes the session from `CurrentSessions`,
  whether or not the command reached the peer — also on a provider without
  a peer connector, which sends nothing and returns
  `camera.ErrNoPeerConnector`. A removal the table refuses is returned
  with the send's error (`errors.Join`).

Each signal is one `Invoke` of the requestor's command on the session's
peer node and fabric, at the endpoint the session recorded as
`PeerEndpointId` (the `OriginatingEndpointID` of the offer), over a CASE
session the node initiates itself or the newest live one with that peer.
This follows connectedhomeip's camera app
(`examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp`:
`FindOrEstablishSession` on the session's node, then `SendOfferCommand`,
`SendAnswerCommand`, `SendICECandidatesCommand`, `SendEndCommand` at
`originatingEndpointId`); matter.js has no provider logic. The node
attaches the route (`camera.PeerConnector`) to every provider it
assembles, at `Start` and with each assembly, so a camera added to a
running node has it before a controller can offer it a session. A
provider that runs outside a node answers `camera.ErrNoPeerConnector`
until the host attaches a connector with `Provider.AttachPeerConnector`
(`End` still removes the session).

A session id `CurrentSessions` does not hold is `camera.ErrUnknownSession`.
The peer's refusal comes back as an error carrying its status
(`im.StatusCodeError`): `NOT_FOUND` when the requestor holds no session of
that id from this node, `UNSUPPORTED_ACCESS` when its ACL lacks the Operate
entry (the node installs it on its own requestors in the fabrics its
host grants, see above). The signals carry an SDP, so they can exceed one
UDP message (1178 bytes of payload). The node initiates CASE over UDP only
and reuses the newest live session with the peer, of either transport; a
signal that does not fit one message of the session it would go over —
over TCP the connection's largest message, at most the MaxTcpMessageSize
the peer stated — is refused with `camera.ErrPayloadTooLarge` and not sent
(the one name of that error, which the bridge's peer path returns too; a
camera host needs `cluster/camera` alone). connectedhomeip's session setup takes TCP for a
session asked for with `TransportPayloadCapability::kLargePayload` when the
peer advertises a TCP server (`src/transport/SessionManager.h:72-74`,
`EstablishConnection` `src/app/OperationalSessionSetup.cpp:324-329` at `043d5633`), and its
camera app asks for such a session for these signals
(`EstablishCaseSession`, `examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp:1040-1042`). A
controller that reached the camera over TCP leaves the session the signals
need.

## Chime

`ChimePort.InstalledChimeSounds` lists the sounds. The list is read on
every read of `InstalledChimeSounds`, and an error fails the read. When
the list changes, call `Chime.SoundsChanged` to report it.

- **SelectedChime.** A write must name an installed sound, or it answers
  `NOT_FOUND`. The value starts at 0, as in connectedhomeip, and 0 need
  not name a sound.
- **Enabled.** It starts `true`. While it is `false`, `PlayChimeSound`
  succeeds and plays nothing.
- **PlayChimeSound.** A given `ChimeID` must be installed, or the command
  answers `NOT_FOUND`. Without one, `SelectedChime` plays. The port's
  error is the answer: its status (a `contract.StatusError` or an error
  carrying an IM status), or `FAILURE` without one. A sound
  that started emits `ChimeStartedPlaying`.

A write that does not change a value is stored without a report.

## Pan, tilt and zoom

The features are MechanicalPan, MechanicalTilt and MechanicalZoom (MPAN,
MTILT, MZOOM), MechanicalPresets (MPRESETS) and DigitalPTZ (DPTZ). At
least one of MPAN, MTILT, MZOOM and DPTZ is required.

| Feature | Requires | Accepted commands |
| --- | --- | --- |
| MPAN, MTILT, MZOOM | `MechanicalPTZ` | MPTZSetPosition, MPTZRelativeMove |
| MPRESETS | a `MechanicalPTZ` that is a `MechanicalPresets` | MPTZMoveToPreset, MPTZSavePreset, MPTZRemovePreset |
| DPTZ | `DigitalPTZ` | DPTZSetViewport, DPTZRelativeMove |

**Mechanical movement.** The server validates the target first:

- A value needs its feature, or the command answers `INVALID_COMMAND`.
- A value must lie within PanMin…PanMax, TiltMin…TiltMax or 1…ZoomMax,
  or it answers `CONSTRAINT_ERROR`.
- A relative move is held to the limits.
- A camera that is still moving answers `BUSY`.

Then the port starts the movement and returns, and MovementState is
Moving. The host reports the end with `AvSettings.PhysicalMovementComplete`.
On success (`nil`), the target becomes MPTZPosition. Either way,
MovementState returns to Idle. A device that cannot move now refuses
with `BUSY`; this is connectedhomeip's `CanChangeMPTZ`.

**Presets.** Preset ids run from 1 to MaxPresets (default 5). An id
outside that range answers `CONSTRAINT_ERROR`, and an unknown id answers
`NOT_FOUND`. A new preset needs a free slot, or the command answers
`RESOURCE_EXHAUSTED`. A save without an id takes the next free one.

**Digital PTZ.** The host announces the streams that can move:
`AddMoveCapableVideoStream` when a stream is allocated,
`RemoveMoveCapableVideoStream` when it is deallocated, and
`UpdateMoveCapableVideoStreams` when the default viewport changes. A
command for any other stream answers `NOT_FOUND`. `DptzRelativeMove`
returns the viewport it reached, and the stream reports that viewport.

**Limits.** `SetAttributes` with the cluster's `Patch` (`PanMin`,
`PanMax`, `TiltMin`, `TiltMax`, `ZoomMax`) holds each limit to its
constraint and its feature. `SetPosition` records a
position the device reached by itself.

## The stream model

CameraAvStreamManagement keeps the camera's allocated video, audio and
snapshot streams. The host's encoders allocate them; the server decides
whether a request may reach the encoder and keeps the tables a controller
reads.

| Feature | Requires | Accepted commands |
| --- | --- | --- |
| Video (VDO) | `VideoStreamPort` | VideoStreamAllocate, VideoStreamDeallocate; VideoStreamModify with WMARK or OSD |
| Audio (ADO) | `AudioStreamPort` | AudioStreamAllocate, AudioStreamDeallocate |
| Snapshot (SNP) | `SnapshotStreamPort`, `SnapshotCapturePort` | SnapshotStreamAllocate, SnapshotStreamDeallocate, CaptureSnapshot; SnapshotStreamModify with WMARK or OSD |
| — | — | SetStreamPriorities |

At least one of VDO, ADO and SNP is required. WMARK, OSD, ICTL and HDR
need VDO or SNP, and SPKR needs ADO. Of the optional attributes, the
server takes the eight connectedhomeip knows: HardPrivacyModeOn,
NightVisionIllum (needs NV), MicrophoneAGCEnabled (needs ADO),
ImageRotation, ImageFlipHorizontal and ImageFlipVertical (need ICTL, and
ICTL needs one of them), StatusLightEnabled and StatusLightBrightness.

**The capabilities.** The host states them in `Initial`: the encoders
and pixel rate, the sensor, the minimum viewport, the rate-distortion
points, the microphone and speaker, the snapshot capabilities, the
bandwidth and `SupportedStreamUsages`. `StreamUsagePriorities` starts
with the supported usages unless `Initial` names its own list. An
attribute that the definition gives no default starts at
connectedhomeip's value: NightVision On, the speaker and microphone
maximum 254, StatusLightBrightness Medium, the rest 0 or false. Two values follow what
`Initial` states instead: without a `Viewport` it is the whole sensor of
`VideoSensorParams`, and a volume level that is not stated starts within
the stated minimum and maximum.

**Allocation.** The server checks a request before the port sees it, in
connectedhomeip's order:

1. WatermarkEnabled is present exactly with WMARK, and OSDEnabled
   exactly with OSD; otherwise `INVALID_COMMAND`.
2. The usage is Recording, Analysis or LiveView, the codec is known, the
   frame rates, resolutions and bit rates form ranges, the key-frame
   interval is at most 65500, the channels are 1 to 8, the bit depth is
   8, 16, 24 or 32, the quality is 1 to 100; otherwise
   `CONSTRAINT_ERROR`.
3. A video or audio usage must be in `StreamUsagePriorities`; otherwise
   `INVALID_IN_STATE`.
4. A snapshot request must match a `SnapshotCapabilities` entry: the
   codec, a frame rate the entry reaches, the entry's resolution within
   the requested range. Otherwise `DYNAMIC_CONSTRAINT_ERROR`. The entry
   sets the stream's EncodedPixels and HardwareEncoder.

Then the port allocates and returns an id; its error is the answer (its
IM status, or `FAILURE`). A new id adds a stream. An id the server holds
already is a reuse: a video or snapshot stream narrows to the
intersection of both ranges, and an audio stream stays as it is. After a
video allocation the server calls `VideoStreamAllocated` with the stream
as allocated and the action: `StreamNewAllocation`, `StreamModification`
(the ranges narrowed) or `StreamReuse`. That is where the host starts or
restarts the encoder. A port that reuses streams finds the candidate with
`AvStream.ReusableVideoStreamID` or `ReusableSnapshotStreamID`, and
checks the encoder budget with `ResourceAvailable`.

**Modify and deallocate.** An unknown stream answers `NOT_FOUND`. A
stream with a reference count above 0 cannot be deallocated
(`INVALID_IN_STATE`). An Internal video or audio stream is the device's
own (`DYNAMIC_CONSTRAINT_ERROR`). A Modify needs WatermarkEnabled or
OSDEnabled, each with its feature (`INVALID_COMMAND`). A snapshot stream
that rests on a video stream (its capability's RequiresHardwareEncoder is
false), or that no capability matches, is not modifiable
(`INVALID_IN_STATE`).

**Reference counts.** A transport that uses a stream — a WebRTC session,
a push transport — counts it with `UpdateVideoStreamRefCount`,
`UpdateAudioStreamRefCount` or `UpdateSnapshotStreamRefCount`. An unknown
stream is `ErrStreamNotFound`, a count leaving 0 to 255
`ErrStreamRefCount`. Persisted streams start at 0, as in
connectedhomeip.

**Priorities.** `SetStreamPriorities` needs no stream allocated
(`INVALID_IN_STATE`). An unknown usage answers `INVALID_COMMAND`, an
unsupported one `DYNAMIC_CONSTRAINT_ERROR`, a repeated one
`ALREADY_EXISTS`.

**Snapshots.** `CaptureSnapshot` needs an allocated snapshot stream, and
the named one when the request names one (`NOT_FOUND`). The resolution is
at least 1×1 (`CONSTRAINT_ERROR`). Neither SoftLivestreamPrivacyModeEnabled
nor HardPrivacyModeOn may be on (`INVALID_IN_STATE`). An image larger
than `AvStreamConfig.MaxSnapshotSize` — by default the session's 64000
bytes less 100 — answers `RESOURCE_EXHAUSTED`.

**Settings.** A Viewport, written or set, is an area of the sensor, at
least MinViewportResolution large and in the sensor's aspect ratio
to two decimal places; otherwise `CONSTRAINT_ERROR`. A stated one is
held to that in the configuration too (`ErrAvStreamConfig`), so a camera
with video needs `VideoSensorParams` of at least MinViewportResolution. The
volume levels lie between their minimum and maximum, and ImageRotation is at most 359,
as the definition says. The host sets its own changes with
`SetAttributes` (CurrentFrameRate, HardPrivacyModeOn, the levels'
bounds); the allocated streams are the server's.

## The zone model

ZoneManagement keeps the camera's zones and their triggers. The host's
motion detection runs on them and reports what it sees.

| Feature | Accepted commands |
| --- | --- |
| — | CreateOrUpdateTrigger, RemoveTrigger |
| UserDefined (needs TwoDimensionalCartesianZone) | RemoveZone; with TWODCART CreateTwoDCartesianZone, UpdateTwoDCartesianZone |

`ZonesConfig` carries the limits: MaxZones of at least 1,
MaxUserDefinedZones of at least 5 and at most MaxZones with USERDEFINED,
SensitivityMax of 2 to 10, and TwoDCartesianMax, the largest vertex. The
zones and triggers the host persisted arrive in `Zones` and `Triggers`.
`LastZoneID` is the ID the server assigned last, as the host persisted it
with the zones (nil: one more than the highest); a camera built
through the device facade, which cannot set it, has its `ZonePort` answer
it through the optional `camera.LastZoneIDSource`, read once when the
server is built. Zones repeating an ID are refused.

**A zone** has a name of at most 32 characters, a known use, 3 to 12
vertices and an optional colour of 7 or 9 characters; otherwise
`CONSTRAINT_ERROR`. A Focus zone needs FOCUSZONES (`CONSTRAINT_ERROR`).
A new zone needs room among the user-defined zones and among all zones
(`RESOURCE_EXHAUSTED`). Each vertex lies within TwoDCartesianMax
(`DYNAMIC_CONSTRAINT_ERROR`). A zone of the same use and vertices exists
already (`ALREADY_EXISTS`). The polygon must be simple: no repeated
vertex, no triangle of collinear vertices, no two crossing edges
(`DYNAMIC_CONSTRAINT_ERROR`; `camera.ZoneSelfIntersecting`). Then the
server assigns the zone's ID — the one after the last it assigned,
skipping IDs in use, 0 after 0xFFFE — and the port stores the zone under
it; a refusal of the port adds no zone and keeps the last ID.

An update needs a known zone (`NOT_FOUND`), a user-defined one
(`CONSTRAINT_ERROR`), of the 2D Cartesian type
(`DYNAMIC_CONSTRAINT_ERROR`), and a Focus zone needs FOCUSZONES
(`CONSTRAINT_ERROR`). A removal needs a known user-defined zone
without a trigger (`NOT_FOUND`, `CONSTRAINT_ERROR`, `INVALID_IN_STATE`).

**A trigger** has an InitialDuration of at least 1, an
AugmentationDuration of at most the initial one and a MaxDuration of at
least it (`CONSTRAINT_ERROR`). It carries a Sensitivity exactly with
PerZoneSensitivity (`INVALID_COMMAND`), 1 to SensitivityMax
(`CONSTRAINT_ERROR`). Its zone must exist (`NOT_FOUND`) and, when it is a
2D zone, be a Motion zone (`CONSTRAINT_ERROR`). A new trigger goes to
`ZonePort.CreateTrigger`, a known one to `UpdateTrigger`. `RemoveTrigger`
needs a known trigger (`NOT_FOUND`).

**Sensitivity** (without PerZoneSensitivity) is written 1 to
SensitivityMax (`CONSTRAINT_ERROR`); the host sets it with
`Zones.SetSensitivity`.

**Events.** The host reports motion with `Zones.ZoneTriggered(zone,
reason)` and its end with `Zones.ZoneStopped(zone, reason)`.

## The transport model

Both transports check a request against the camera's stream state, a
`camera.StreamSource`. The device's `*camera.AvStream` is one. The rules
are the answers of connectedhomeip's camera app: a stream id must name an
allocated stream, a null id picks the first allocated stream of the
usage (WebRTC also takes another usage's stream when none matches), and
the privacy modes refuse a usage (`INVALID_IN_STATE`: hard privacy every
usage, soft livestream privacy LiveView, soft recording privacy
Recording and Analysis). The host counts the streams a transport uses
with the AvStream's `Update…StreamRefCount`.

**WebRTC offer and answer.** A controller either asks the camera for an
offer (`SolicitOffer`) or sends its own (`ProvideOffer`). The server
checks the constraints (at most 10 ICE servers of at most 10 URLs, the
lengths of the username, credential and transport policy), the privacy
modes, a usage in StreamUsagePriorities (`DYNAMIC_CONSTRAINT_ERROR`),
the stream lists or the deprecated stream ids (not both,
`INVALID_COMMAND`), each stream, and a `turns:` or `stuns:` server
against a known UTCTime (`ProviderConfig.UTCTimeKnown`). For a new
session it then allocates a session id from 0, and calls the
`ProviderPort` with the validated `OfferArgs`. The port returns the
session to store in CurrentSessions, and for a solicited offer whether
the offer is deferred. An error the port returns is the command's
answer: its status when the error carries one (a `contract.StatusError`
— `INVALID_IN_STATE` for a relay that cannot produce an offer of its own
— or an error carrying an IM status), `FAILURE` otherwise. A
`ProvideOffer` naming a session is a re-offer of the invoker's session
(`NOT_FOUND` for another peer's); it passes the same checks, for the
session's usage when it names none, and the port gets the streams the
session uses from then on, its own where the re-offer names none of a
kind. `ProvideAnswer`, `ProvideICECandidates` and `EndSession` name a
session of the invoker's node and fabric; `EndSession` removes the
session whatever the port answers. The host changes a session itself
with `Provider.UpsertSession` and `RemoveSession`.

**A privacy mode that goes on** refuses new offers, re-offers, snapshots and
manual triggers, and ends nothing that runs: the media is the host's. In
`CameraAvStreamManagement().OnChanged` the host

- stops the media of the WebRTC sessions whose usage the mode covers and ends
  each with `Provider.End` and the reason PrivacyMode,
- stops the uploads of the push transports it covers and resumes them, without
  what was recorded meanwhile, when the mode goes off, and
- refuses `SetTransportStatus` to Active with `INVALID_IN_STATE` in its
  `PushTransportPort` while a mode is on.

connectedhomeip's camera app does the same outside its cluster servers
(`PrivacyModesChanged` `webrtc-provider-manager.cpp:1176-1206`, `SetTransportStatus` `push-av-stream-manager.cpp:432-450`
and `:1033-1046` at `043d5633`); the reference daemon shows it
(`examples/reference-bridge/camera.go`, `privacyChanged`).

A removed fabric's sessions end through the port's
`EndSession` with UnknownReason and leave CurrentSessions.

`ProviderConfig.MaxSessions` bounds the sessions, the host's included,
and `ProviderConfig.MaxSessionsPerFabric` those of one fabric; through
the device facade they are the fields of `webrtctransportproviderdef.Declare`. Zero, the
default, bounds neither beyond the session ids. Past a bound the port is
not asked: `ProvideOffer` answers `RESOURCE_EXHAUSTED`, and `SolicitOffer`
is answered with a session id and DeferredOffer false, the session is not
entered in CurrentSessions, and the requestor is sent `End` with
OutOfResources — the pair connectedhomeip's camera app answers at its
bound of 5 ([Limits](limits.md#camera)). The Ends wait behind one sender
in one queue, in which each fabric holds at most the bound, and have no
deadline of their own: the `PeerConnector`'s response timeouts bound them.
The fabric's share full, or no `PeerConnector`, makes `SolicitOffer`
answer `RESOURCE_EXHAUSTED`. A fabric's removal drops its queued Ends.
Sessions the host sets are never refused.

**Eviction at a bound.** By default nothing is evicted. With
`ProviderConfig.EvictIdle` set (`Declare.EvictIdle` through the facade),
a new session at a bound takes the place of the accessing fabric's
entry whose signalling is oldest, once that is at least `EvictIdle`
old: the entry leaves CurrentSessions, the port's `EndSession` and the
requestor's `End` both carry OutOfResources, and the offer goes on to
the port; the eviction stands whatever the port then answers, and the
slot is then free.
Signalling is a session's accepted signalling in either direction — its
commit, an accepted re-offer, `ProvideAnswer` or `ProvideICECandidates`,
and the camera's `Offer`, `Answer` and `IceCandidates`; a host's row
counts from the `UpsertSession` that entered it — a later
`UpsertSession` of the row does not count. Only a new session evicts (a re-offer
never does), one entry per offer, and only when that one makes room: a
table the host's rows hold over the bound is refused as without
eviction. Without a `PeerConnector`, or with the End queue of the
entry's fabric full (the queue is bounded per fabric), the entry goes
without an `End`. Another fabric's entry is never taken
unless `EvictAcrossFabrics` is set (below).

Idle here is signalling-idle, not abandonment: a live view signals
nothing once it is up. With `EvictIdle` set, a fabric at its bound
loses its **oldest established view** to its own next offer once that
view is older than `EvictIdle` — replacement within the fabric, not the
detection of a dead session. A fabric's live views that each re-offer
can take turns evicting each other; the value bounds how often. The
cost of a controller that abandons a view without `EndSession` and
stays on Matter — it is never proven lost — is what the option exists
for. Below 30 s — the time connectedhomeip's camera app gives a new
session to report a connection state — a session still being set up
can be taken; a camera run
against the certification cases keeps 0, or a value longer than the
run.

`ProviderConfig.EvictAcrossFabrics` (`Declare.EvictAcrossFabrics`)
adds a fair share across fabrics; it acts only with `EvictIdle` and
`MaxSessions` set. A fabric's share is `MaxSessions` divided by the
number of fabrics holding an entry, the accessing one included, at
least 1 and at most `MaxSessionsPerFabric`. At `MaxSessions`, a fabric
holding fewer entries than its share takes the place of the
longest-idle entry, idle for `EvictIdle`, of a fabric holding more than
its share; without one, the fabric's own rule above applies. An entry
within its fabric's share is never ended by another fabric. The entries
beyond a share are borrowed, and one of them may be another
administrator's view that is being watched. The share moves with the
fabrics holding entries — commissioned fabrics that hold none do not
count — so a fabric's protected count shrinks when another fabric first
offers; a fabric over its share has the own-fabric rule only and cannot
take a slot back. A fabric whose offer fails after it took another
fabric's entry takes only its own for `EvictIdle`, or until an offer
of it succeeds, so a camera that keeps refusing the fabric ends at
most one view of another fabric per `EvictIdle`. With 8 sessions and 4 per fabric, two fabrics never
cross (the share is 4); a third fabric's offers bring the table to
3, 3 and 2.

**Which evidence is whose.** WebRTC media does not travel over the
Matter session, so a viewer idle on Matter — no subscription, signalling
finished — is still watching. The host's stack owns the peer connection
and is the evidence that a viewer is gone: when the connection fails, the
host ends the session with `Provider.RemoveSession` or `Provider.End`.
The node adds one rule on the Matter plane: when an exchange it opened to
the requestor goes unanswered — a signal of the camera's, say — and no
session with the requestor is left in either of its stacks, it ends that
requestor's sessions through the port's `EndSession` with UnknownReason
(`Provider.EndLostPeer`), as for a removed fabric. That no session is left
is checked once the provider is free of other commands, so a session the
requestor opens meanwhile keeps its streams; a loss that a session in the
other stack cancelled is not remembered. A session closed by the idle
reaper, a closed TCP connection or the controller's CloseSession ends
nothing, and a requestor the camera sends nothing to — a silent
subscriber included — is never detected this way. A host that runs
`camera.Provider` outside a node can call `EndLostPeer` on its own
evidence.

**Push transports.** `AllocatePushTransport` checks, in chip's order: the
fabric's room (4 transports, `PushTransportConfig.MaxPerFabric`), the
transport options (the stream names and counts, the URL length, the
trigger's fields per type, the CMAF segment of 500 to 65500 ms and a
chunk of at most half of it), the TLS endpoint (a provisioned endpoint
of the fabric with a client certificate, `InvalidTLSEndpoint`), the
format (CMAF over CMAF ingest, `InvalidCombination`), the URL (`https`,
a host, a path that ends in `/`, no query or fragment, `InvalidURL`;
`camera.ValidPushURL`), the usage among SupportedStreamUsages
(`InvalidStreamUsage`), the motion zones (unique, within MaxZones, the
camera's zones, `InvalidZone`), the streams, the segment duration against
the key-frame interval (`InvalidOptions`), the bandwidth (the port) and
the pre-roll (`InvalidPreRollLength`). Three of the model's request
constraints are the server's to judge, as chip judges them: an empty
VideoStreams or AudioStreams list counts as no stream field, more than 16
streams is `CONSTRAINT_ERROR`, and a MotionSensitivity on a camera with
PERZONESENS is `INVALID_COMMAND` whatever its value (without PERZONESENS
it must lie in 1 to 10, `CONSTRAINT_ERROR`). The port then allocates the
transport with its `TLSCredentials`, the endpoint and its DER
certificates; without the node's TLS servers or the declaration's
lookups every allocation is InvalidTLSEndpoint. The transport starts inactive; `SetTransportStatus`
activates it, `ManuallyTriggerTransport` triggers an active, not
continuous one. An ExpiryTime deallocates the transport after that many
seconds, as chip counts it; after a restart the time starts anew. The host reports an upload's start and end
with `PushTransport.TransportStarted` and `TransportStopped`, the
PushTransportBegin and PushTransportEnd events; with the CMAF session
number it can report the end of a transport that was deallocated or
expired meanwhile. A removed fabric's transports are set inactive and
deallocated through the port and leave CurrentConnections. Each transport
counts on its TLS endpoint, which the TLS server then does not remove
(`INVALID_IN_STATE`); `ModifyPushTransport` checks the endpoint again and
hands the port its certificates.

**TLS provisioning.** A controller provisions a root certificate
(`ProvisionRootCertificate`), asks for a client CSR (`ClientCSR`; the
`CertificatePort` makes the key and signs the nonce), provisions the
signed client certificate and then a TLS endpoint naming both
(`ProvisionEndpoint`). The certificate server keeps per-fabric tables
with node-wide ids, refuses a duplicate (`ALREADY_EXISTS`), a full
fabric (`RESOURCE_EXHAUSTED`) and a certificate the port judges invalid
(`DYNAMIC_CONSTRAINT_ERROR`), and keeps a certificate an endpoint names
(`INVALID_IN_STATE`); an endpoint a user counts (`MutateEndpointReferenceCount`,
as each push transport does) is not removed (`INVALID_IN_STATE`), and a second
`ProvisionEndpoint` of it keeps the count. Each user has a share under
its own name, a camera under its stable key, stored with the endpoint: it is in
use from the start, before its camera is added again. A camera removed from the
node keeps its share as it keeps its transports; `Aggregator.Forget` ends both.
A host that counts a user of its own ends its share with
`HoldEndpoints(ctx, holder, nil)`. A peer reads the certificate lists with
the certificates only over a session that carries Large Messages (TCP);
over UDP or BLE each entry carries its id and fabric alone, as the
specification requires and chip encodes it
(`BD-Spec-TlsCertificateManagement-LargeMessageFields`). The fingerprint of `Lookup…Certificate` is the
certificate's SHA-256. A removed fabric takes its entries along
(`MatterDropFabric`, `contract.FabricScopedState`). The tables persist through any `store.Settings`
(the node's store) under the device's key.

## Persistence

connectedhomeip persists SelectedChime and Enabled, the camera's
position, presets and DPTZ streams, the allocated streams, the
priorities and the settings of the stream management, and the zone
management's Sensitivity (its zones and triggers are the delegate's).
`store.Port` has no record for them. Instead, every change is reported
through the server's change notification (the typed `OnChanged`). The
host persists the values and hands them back in the declaration's
`Initial` (or `ChimeConfig`, `AvSettingsConfig`, `AvStreamConfig`,
`ZonesConfig`). The push transports are the same: the host persists
CurrentConnections and hands them back in `PushTransportConfig.Connections`
(or the declaration's `Initial`). The TLS tables persist through the
servers' `Store`.

## The controller side

the controller role streams from a Matter camera itself (issue 410):
`controller.Config.Camera` makes the controller serve a Camera Controller
endpoint (`controller.CameraControllerEndpoint`) with a
WebRtcTransportRequestor under its one operational identity — the camera
stores RootNodeID as the session's peer and calls the controller back over
the session the controller opened, or over a CASE session of its own to the
controller's operational record — and `controller/camera` manages the
streams after matterjs-server (`BD-matterjs-server-CameraStreamManagement`
in `notes/parity/by_design.md`):

```go
ctrl, _ := controller.New(ctx, controller.Config{ /* Version, … */
	Camera: &controller.CameraConfig{}, TCP: controller.TCPConfig{Outgoing: true},
})
svc, _ := camera.New(ctx, ctrl, camera.Config{Observer: obs}) // observes ctrl.Registry() until svc.Close
owner := camera.OwnerOf(connID) // who the session belongs to, e.g. a connection
sess, err := svc.StartStream(ctx, camera.StartRequest{
	Node: n, Endpoint: 1, Usage: csdef.StreamUsageLiveView, Offer: &offer,
	Video: camera.DemandVideo(camera.VideoBounds{Codecs: []csdef.VideoCodecEnum{csdef.VideoCodecH264}}),
	Audio: camera.DeclineAudio(), // no audio stream; the zero track would take one when the camera has one
	SessionRef: camera.SessionRef{Owner: owner, Key: "front-door"},
})
for sig := range sess.Signals() { /* Answer, ICECandidates, End */ }
_, _ = sess.Stop()
_ = svc.Release(ctx, owner) // when the owner goes: ends what it still holds; what the camera refuses is tried again
```

Two values of a new video stream are the module's where the request states
none, and a host can set them on `camera.Config`: `KeyFrameInterval`, 4
seconds, and `DefaultMaxFrameRate`, 30 frames per second, which applies when a
start has no `VideoBounds.MaxFrameRate`. A `DefaultMaxFrameRate` the host sets
holds for every window such a start asks for: a camera whose lowest frame rate
is above it refuses all of them, and the start ends with an
`IncompatibleError`, not with a faster stream. A start's own `MaxFrameRate`
replaces it and a `MinFrameRate` raises it. Left at zero, the last window a
start may try reaches from 30 frames per second to the most the camera and the
offer allow. Neither value keeps a start from sharing a stream that is already
running faster. Both have their value because tested cameras need it, so change
them for cameras you know: one that takes a single interval refuses every
stream asked for with another. `camera.New` refuses an interval that is not a
whole number of milliseconds up to 65500 with `ErrInvalidArgument`.

A track is one value — the zero value, `DemandVideo`/`DemandAudio` with
bounds, or `DeclineVideo`/`DeclineAudio` — so a declined and bounded track
cannot be stated; codecs are the cluster's typed enums
(`camera.VideoCodecByName` and its siblings read a host's spelling). A
session's owner is a `camera.Owner`: the zero Owner is no owner, whose
release ends nothing, and `StopByKey` takes a `camera.SessionRef`, the
owner with its own key for the session. A key is its owner's: a start
with a `Key` but no `Owner` is refused, and `StopByKey` of the zero Owner
finds nothing.

The SDP travels over TCP: ProvideOffer and ProvideAnswer are large-message
commands, which the client stack sends over TCP only
(`client/interaction/invoke.go` `inferLargeMessage`), so the controller
needs `TCP.Outgoing` and the camera a TCP server; `camera.New` refuses with
`ErrTCPRequired` otherwise, as matterjs-server runs its controller with TCP.
`Capabilities` reads the camera's features, codecs and allocated streams;
`StartStream` allocates or reuses a stream within the camera's budget
(evicting a lower-priority one when allowed), narrows the SDP to what the
camera can deliver and registers the session with the controller's
requestor; `Snapshot`, `ReleaseStream`, `StopSession`, `Provider` (the raw
commands, one typed method each — `ProvideOffer`, `SolicitOffer`,
`ProvideAnswer`, `ProvideICECandidates`, `EndSession` — every request held
to the cluster's model before it is sent; `CheckProviderRequest` is that
check on its own, sending nothing, for a host that refuses a request when it
arrives, such as ICE candidates it queues behind a session still starting) and `Observer` (a session's end with its cause, an eviction, a
signal no session holds) complete the surface. Typed errors map one-to-one
onto matterjs-server's `camera_*` error codes (`*IncompatibleError`,
`*ExhaustedError`, `*InUseError`, `*NotSupportedError`, `*PrivacyError`,
`ErrInvalidArgument`). The quirks of real cameras matterjs-server records
(`docs/CAMERA_LIMITATIONS.md`) are cited constants of the package.

A camera without a time cannot check the certificate of a `stuns:` or
`turns:` server and refuses the offer. The service then gives it the time and
sends the offer once more: the time and the zone of `controller.Config.Time`,
or, without one, the time of the controller's clock. `camera.Config.SyncTime`
replaces that push.

How large a frame the camera is asked for follows from three things: its
sensor, the level the offer states for the codec, and
`VideoBounds.MaxResolution`. Without a `MaxResolution` the offer's level is a
ceiling, and a browser states a low one: H.264 at level 3.1 ends at 1280x720. A
`MaxResolution` above it takes its place, as in matterjs-server, because
browsers decode more than they offer; the frame rate stays what the offer
allows at its own size. So a host that shows the picture at 1920x1080 states
that, and one that hands the stream to a decoder that ends at the offered level
states no `MaxResolution`, or one within it. The log has
`camera.video.offer_limits_raised` when that happens, and
`camera.video.offer_limits_window` when the offer makes the picture smaller or
slower than the camera and the host allow. What a level allows is
counted by the coded frame, whose sides are whole blocks of 16 (H.264) or 8
(H.265).

*Source: `controller/serve.go`, `controller/camera/service.go`, `session.go`, `manager*.go`, `provider_route.go`, `provider_arguments.go`, `provider_sessions.go`, `session_watch.go`, `errors.go`; `client/interaction/server.go`.*

**The camera's signals on the controller.** The camera's commands reach
the controller's requestor, and `Controller.OnCameraSignal` hands each to
its listeners as a `CameraSignal`: Offer, Answer, ICECandidates and End
with the session they name, which `camera.Service` routes to the
session's `Signals` (or to `Observer.Signal` when there is no such
`Session`). A `Session` holds what its host has not read yet up to 1024
signals and 1 MiB; a camera that signals past that while the host does
not read ends the session (`camera.EndSignalOverflow`, the
[limits page](limits.md) has the row). The requestor answers `NOT_FOUND` to a command whose session
it does not know — chip's camera app only logs a refused Answer and sends
nothing else — so the refusal is logged (`camera.requestor.refused`, with
the command, the session id and the node) and surfaces as
`controller.CameraSignalRefused`, the refused command in
`CameraSignal.Refused`; the service passes it to `Observer.Signal`. A new
session is registered with the requestor when the ProvideOffer or
SolicitOffer response arrives, on the receive path
(`client.InvokeOptions.ResponseArrived`), so an Answer the camera sends
right after the response finds it. A signal that comes ahead of the
response, because the camera signals while it handles the offer or the
response was lost and sent again, is held until the session is registered
(at most `EarlySignalHoldTime`, 5 s, of `cluster/camera`) and refused as
soon as the request fails, unless another request to the same camera is under
way; so is one during a re-offer whose session the requestor lacks.

**A session of the raw route.** A host that passes signals on by session id
needs the id before the first of them, and a camera may signal before
`Provider.ProvideOffer` or `Provider.SolicitOffer` has returned. Both take
`camera.OfferOptions`, whose `SessionOpened` is told the id once, ahead of the
session's first `Observer.Signal`, and not for a re-offer:

```go
resp, notices, err := p.ProvideOffer(ctx, req, camera.OfferOptions{
	SessionOpened: func(_ context.Context, id uint16) { hold.Begin(id) },
})
```

It runs on the receive path, so it must not block and must not call the service
or the node. When the offer fails after it, the session is given up.

**ICE candidates.** `Session.ProvideICECandidates`, and
`Service.ProvideICECandidates` for a session named by its id, send a list of any
length in as many commands as keep each within one UDP message, try every one
and return the first failure. They stop once the session has ended, with
`camera.ErrSessionEnded` if nothing failed before; for an id the service holds
no session for, every command goes out and the camera's answer decides.
`Session.ProvideAnswer` is `camera.ErrSessionEnded` after the end as well.
`Provider.ProvideICECandidates` is the command itself: one invoke over TCP, and
`exchange.ErrMessageTooLarge` for a list that exceeds what the camera takes
there.

**A session left on the camera.** An offer that got no answer, or whose session
could not be ended again, may leave a session that holds its streams. The
service ends it once the camera's CurrentSessions list it.

**The host's JSON.** A host that speaks matterjs-server's JSON to its own
clients takes the names from the package rather than writing them out:
`VideoCodecName` / `VideoCodecByName` (H264, H265, H266, AV1),
`AudioCodecName` / `AudioCodecByName` (OPUS, AAC), `ImageCodecName` /
`ImageCodecByName` (JPEG, HEIC), `StreamUsageName` / `StreamUsageByName`
and `TwoWayTalkSupportName` — a value without a name is its decimal
spelling, a byName matches ignoring case and, for a codec, accepts that
decimal spelling back; a usage takes member names only. Parsing a
client's JSON — its key spellings, its JSON types and nulls — is the
host's: the package takes the generated structs and holds them to the
cluster's model. `client.ValueOf` turns what `Provider.ProvideOffer` or
`Provider.SolicitOffer` returns (a generated response such as
`webrtctransportproviderdef.ProvideOfferResponse`) into a value `client.DecodeJSON` renders. In
`VideoBounds` and `AudioBounds` a nil field is unstated and a stated one is
held to its field's range, so a stated 0 is refused where the model's floor
is 1, as matterjs-server refuses it.

**Testing a host.** `controller/camera/cameratest` is the test camera this
module's own acceptance test runs against: `cameratest.New` builds a camera
device (H.264 video, audio and snapshots, one allocated live-view stream)
on a scripted `cameratest.Port` that answers every offer with a session,
numbers its allocations, records the host's answers, candidates and ends
(`Offers`, `Answered`, `Candidates`, `CandidateCommands`, `Ended`) and refuses an operation on
request (`Refuse`); `AnswerAfterResponse` makes it answer each ProvideOffer
as soon as the offer's response is out, as chip's camera app does
(`AnsweredAfterResponse` reports each such Answer). Bridge `cam.Device()` into a `fabrictest` site, and send
the camera's own signals with `cam.Offer`, `cam.Answer`, `cam.IceCandidates`
and `cam.End` inside `Site.Run` — no import of `cluster/camera`.

*Source: `controller/camera/wire_names.go`, `session.go` (`VideoBounds`, `checkRange`), `cameratest/cameratest.go`; `controller/client/json.go` (`ValueOf`).*

## The ecosystem gate

No host device carries a camera cluster until a live test with Apple Home has
passed. The same rule applies to MSCH. The reference
bridge's default composition carries none of these clusters;
`--camera-sim` adds a simulated Camera and Chime for the camera
certification families only.

For the controller side (issue 410): the gate keeps
applying to host devices that show themselves as a camera. The controller's
requestor (`controller.Config.Camera`, the Camera Controller endpoint the
controller serves under its own identity) is excepted: it is the controller
role, not a device an ecosystem sees, and passes a live test instead — a
stream from a camera that go-ha2fabric relays with its opt-in `CAMERA`
(default off), and chip's camera-app in the harness as the independent
counterpart.
