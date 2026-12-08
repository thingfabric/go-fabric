# read-e15: matterjs-server-Vokabular in controller/camera und controller/client/json.go

Lesende Vermessung, go-fabric HEAD 485bc4010 (Branch wave/2026-12-08-pr-d). Pfade relativ zu `/Users/markus/Documents/GitHub/go-fabric`. Alles mit Datei:Zeile aus dem Code gelesen; was nicht gelesen wurde, ist "unverifiziert". Die matterjs-server-Quelle selbst wurde NICHT gelesen: "matterjs-server-förmig" heißt hier nur "der Code-Kommentar nennt es so".

## 1. Bezeichner / Key / Code

| Bezeichner / Key / Code | Datei:Zeile | Art | matterjs-server-förmig? | Begründung |
| --- | --- | --- | --- | --- |
| `ErrInvalidArgument` (Fehler 8) | controller/camera/field_ranges.go:181-184 | Fehlercode | ja | "ErrInvalidArgument is matterjs-server's error 8"; `argumentError` = "matterjs-server's ServerError.invalidArguments, error 8 on its wire" (:164-166). doc.go:36-37 "[ErrInvalidArgument] onto its error 8". |
| `StackError` (Fehler 7) | controller/camera/manager.go:626-632 | Fehlercode | ja | "matterjs-server's error 7, SDKStackError (WebSocketMessageTypes.ts:94 at 0bd06f2), the 'any other error' a host maps that code onto". Konstruiert via `stackError(...)` (client_io.go:85,205,268; manager_audio.go:172,183). |
| `IncompatibleError` (102) | controller/camera/errors.go:104-124 | Fehlercode | ja | errors.go:14-20: "one per matterjs-server error code 102 to 106". Felder `Reason/Track/Feature/Bound/Device/Requested/DeviceStatus` spiegeln das 102-Payload. |
| `ExhaustedError` (103) | errors.go:159-167 | Fehlercode | ja | dito; Message "Camera has no capacity for this stream" (:169 "matterjs-server's message for error 103"). |
| `ErrStreamInUse` / `InUseError` (104) | errors.go:176, 184-198 | Fehlercode | ja | "Mirrors matterjs-server ... WebSocketMessageTypes.ts:317-324". |
| `NotSupportedError` (105) | errors.go:204-210 | Fehlercode | ja | Message "Endpoint does not support camera streaming" = "matterjs-server's message for error 105" (:209). |
| `PrivacyError` (106) | errors.go:233-251 | Fehlercode | ja | "error 106"; Message "Camera privacy mode is enabled". `DeviceStatus im.StatusCode` ist Matter-Seite. |
| `IncompatibleReason` + `ReasonCodec/Bounds/Feature/Capability/Offer/NoMedia/Level` = "codec","bounds","feature","capability","offer","no_media","level" | errors.go:24-50 | JSON-Name (Reason-Wert) | ja | "spelled as matterjs-server's error-102 payload spells them" (:26). snake_case `no_media` ist Server-Stil. Kein Matter-Datenmodell. |
| `incompatibleMessages` | errors.go:53-61 | Fehlertext | ja | "Mirrors ... WebSocketMessageTypes.ts:147-155". |
| `Track` = "video"/"audio" | errors.go:66-72 | JSON-Name | ja (unverifiziert, ob Server genau so) | kein Kommentar zur Quelle; im 102-Payload benutzt. |
| `BoundField` = "min_resolution","min_frame_rate","min_bit_rate","sample_rate","channel_count" | errors.go:76-85 | JSON-Name | ja | "Mirrors matterjs-server packages/ws-client/src/models/model.ts:766-779". Namen sind Server-Hint-Keys (`min_*`), keine Cluster-Felder. |
| `IncompatibleBound{Field,Requested,Limit}` | errors.go:90-98 | JSON-Name-Struktur | ja | "Mirrors ... model.ts:872-883". Requested/Limit als Text ("1920x1080"). |
| `StreamKind` = "video","audio","snapshot"; `OccupyingStream` | errors.go:135-153 | JSON-Name | ja | "Mirrors ... WebSocketMessageTypes.ts:157-174". |
| `PrivacyMode` = "soft_recording_mode_enabled","soft_livestream_mode_enabled","hard_mode_on" | errors.go:214-228 | JSON-Name | ja | "Mirrors ... model.ts:629-633". Die Cluster-Attribute heißen SoftRecordingPrivacyModeEnabled usw. (:218-226 Kommentar); die snake_case-Werte sind Server-Vokabular. |
| `Mode` = "provide_offer","solicit_offer" | manager_session.go:20-31 | JSON-Name | ja | "spelled as matterjs-server's wire spells them" (:25). Cluster-Kommando heißt ProvideOffer/SolicitOffer. |
| `Provenance` = "allocated","reused","adopted" | manager.go:47-57 | JSON-Name | ja | manager.go:49 "spelled as matterjs-server's wire spells them". |
| `sessionEndCause` Werte "other_connection","camera_restarted","camera_dropped","node_removed","signal_overflow" (+ `EndCause`, `EndOtherOwner`) | types.go:222-237; service.go:108-135 | JSON-Name / Owner | teils ja, unverifiziert pro Wert | `other_connection` ist Server-Begriff (Connection), exportiert als `EndOtherOwner`. Quelle pro Wert nicht gelesen. |
| Owner-Modell: `StartRequest.Owner`/`Key`, `SessionEnd.Owner/Key/RequestedBy`, `Service.StopByKey(owner,key)`, `Service.Release(owner)`, `StopSession(...requestedBy)`, `Provider.EndSession(...requestedBy)`, intern `connectionID`, `clientSessionKey`, `sessionOwner`, `releaseConnection` | session.go:63-71; service.go:138-149, 446, 465, 484; provider_route.go:91-96; registry.go:93-115, 342, 399; manager_session.go:350-405 | Modellannahme | ja | Kein Matter-Konzept: Owner = "who the session belongs to, as the host names it (a connection)" (session.go:63-65). Intern `connectionID` (manager_session.go:405 `s.connectionID == owner`); `StopByKey` "Mirrors ... CameraStreamManager.ts:2213-2230". `client_session_key` (registry.go:342, field_ranges.go:214 "a bound of matterjs-server's own") ist reiner Server-Key; Max 128 (session.go:28). |
| `clientSessionKeyMaxLength = 128`, `jsLength` (UTF-16-Zählung) | session.go:28; field_ranges.go:211-220 | Modellprüfung (Server-Grenze) | ja | field_ranges.go:213-214 "Only a bound of matterjs-server's own (client_session_key) counts it". |
| Snake-Case-Argumentnamen in Fehlertexten: `"ice_candidates"`, `"max_resolution"`, `"command_name must be one of ..."`, `ice_candidates[0] requires sdpMid` | provider_arguments.go:721; session.go:818; provider_route.go:56; provider_arguments.go:713 (Kommentar) | JSON-Name (Refusal-Text) | ja | Namen der Server-Kommandoargumente (camera_provide_ice_candidates, :708-709), nicht Cluster-Feldnamen. |
| `Provider.Send(ctx, command string, payload json.RawMessage)` | provider_route.go:50 | Route | ja | Doc: "Mirrors matterjs-server's send_webrtc_provider_command (docs/websockets_api.md:1868-1900 ...)" (:47-48). Kommandonamen als String, Payload als JSON-Objekt, Rückgabe `(any, notices []string, error)`; `notices` = "what the boundary forwarded unchanged that the camera may ignore" (:45-46), Entsprechung zu Server-Warnungen (provider_arguments.go:578-579). Nicht typisiert. |
| `Provider.EndSession(ctx, wpdef.EndSessionRequest, requestedBy)` | provider_route.go:96 | Route | gemischt | Request ist generiert (Matter), `requestedBy` ist Owner-Modell; "Mirrors ... CameraStreamManager.ts:2303-2321". |
| `Service.Provider(node, endpoint)` | provider_route.go:29 | Route | nein (nur Facade) | liefert `*Provider` für Node/Endpoint. |
| `ParseICECandidates(json.RawMessage)` | provider_arguments.go:707-736 | Route / JSON-Name | ja | "the ice_candidates of matterjs-server's camera_provide_ice_candidates ... Mirrors ... cameraCommands.ts:342-366". Läuft durch denselben Konverter wie Send. |
| `providerCommandName` (cmdProvideOffer ... ), `isProviderCommandName`, `establishesWebRTCSession` | provider_arguments.go:20-50 | Route | ja (Namen = Cluster-Kommandonamen) | "EndSession is absent on purpose: stopping a stream owns it" (:24-25). "Mirrors ... webRtcProviderArguments.ts:18-32/34-50". Die vier Namen sind Matter-Kommandonamen; die Whitelist ist Server-Policy. |
| `canonicalKey` (Case + Trenner ignorieren), `iceServerKeys` = urls,username,credential,caid | provider_arguments.go:105-127 | JSON-Name | ja | "webrtc_session_id matches webRtcSessionId" (:107-108); "matched exactly. Mirrors ... :63-70". Server-Eingabe-Toleranz, kein Matter-Konzept. |
| `originatingEndpointID` (vom Controller gesetzt, Caller-Wert verworfen) | provider_arguments.go:240-244, 660-671 | Modellannahme | ja (Controller-Policy) | "controller-owned: the session layer injects the requestor's own endpoint over any value a caller states"; Mirrors webRtcSessionStreams.ts:237. |
| `wire_names.go`: `VideoCodecName/ByName`, `AudioCodec...`, `ImageCodec...`, `StreamUsageName/ByName`, `TwoWayTalkSupportName`; Tabellen H264/H265/H266/AV1, OPUS/AAC, JPEG/HEIC | wire_names.go:19-164 | JSON-Name | ja | Kommentar :11-13 "a host that speaks matterjs-server's JSON names a codec ... as these do"; "Mirrors ... wireNames.ts:16-31". Enum-Namen weichen von SDP-Schreibweise ab (:15-16). Dezimal-Fallback `byNameOrDecimal` (:85-99); VideoCodecByName/AudioCodecByName sind Erweiterung ("matterjs-server has no video ByName", :112-113, 127-128). |
| `capabilities.go` Typen `Capabilities`, `Privacy`, `VideoCapabilities`, ... | capabilities.go:20-94 | JSON-Name-Struktur | ja | :17 "Mirrors matterjs-server", :125 "CameraStreamManager.ts:969-1034". Felder nicht einzeln geprüft (unverifiziert). |
| Tags `json:"..."` | controller/camera/*.go (nicht-Test) | JSON-Name | nein | Keine `json:"`-Tags im Paket (grep leer). Die snake_case-Werte stehen als String-Konstanten, nicht als Tags. |
| `client.TagBased` / `NameBased`, `Value`, `Encodable`, `ErrJSONValue`, `Field` | controller/client/json.go:20-70 | JSON-Name / Modell | ja (Form), Modell = Matter | json.go:28-34 "The forms are those of matterjs-server's WebSocket API (docs/websockets_api.md ... at a7922e85, the examples under testdata/compat)"; `TagBased` "matterjs-server's form of an attribute value" (:56), `NameBased` "matterjs-server's form of a command's fields and an event's data" (:60). Typisierung kommt aus `cluster/spec` (Matter). |
| `EncodeJSON(f Field, raw)` (json.go:129-150) | controller/client/json.go:119-150 | Modellprüfung | gemischt | Defaults nach "matter.js's MandatoryDefaultValue ... SelectDefaultValue.ts:79-138" (:119-120, Matter-Seite); Form-Beispiel `{"level":128,"transitionTime":10}` ist NameBased (Server-Form); Base64 und camelCase aus der Server-Form (:34-39). Eigentliche Prüfung in `valuejson.Encode` (nicht gelesen, unverifiziert). |
| `ValueOf(e Encodable)` | json.go:151-172 | Route | nein (Hilfsfunktion), erwähnt aber camera | Kommentar :152-154 nennt `camera.Provider.Send's result` als Anwendungsfall: "so a generated struct a call returns ... renders through DecodeJSON". Ist die Brücke von Send-`any` zu JSON. |
| `DecodeJSON(f, v, form)` | json.go:173-181 (Signatur :179) | JSON-Name | ja (Form wie oben) | Rendert nach TagBased/NameBased, siehe :174-178 Kommentar. |

Keine eigenen Fehlercodes 102-106/7/8 als Zahlen im Code: die Zahlen stehen nur in Kommentaren (errors.go:14-20, field_ranges.go:165/181, manager.go:627, doc.go:36-37). Das Paket exportiert Typen, keine numerischen Konstanten; die Zuordnung Code -> Typ macht der Host per `errors.As` (errors.go:19-20).

## 2. provider_arguments.go: je Prüfung

Alle Prüfungen laufen über ein aus dem generierten Modell gebautes `fieldsContract` (`wpdef.Definition` via `commandFields`, provider_arguments.go:562-564, 570-576). Die Namensabgleich-Ebene (Server-Eingabe-Toleranz) liegt davor; die Wert-Prüfung nutzt Constraints/Conformance des Matter-Modells.

| Prüfung | Datei:Zeile | Matter-Modell oder JSON-Namensabgleich |
| --- | --- | --- |
| Kommandoname in 4er-Whitelist | provider_arguments.go:35-41; provider_route.go:56 | Namensabgleich (Whitelist, Server-Policy; EndSession bewusst ausgeschlossen :24-25) |
| `canonicalKey`: Key matcht ohne Case/Trenner | :105-113, 517-526 | Namensabgleich (JSON), Vergleichsbasis = Modell-Feldname (`propertyName` :115-122) |
| Unbekannter Key -> Refusal ("Keys are matched with case and word separators ignored") | :522-526 | Namensabgleich gegen Modellfelder (Modell liefert die Menge, die Regel ist Server-Form) |
| ICE-Server-Keys exakt (urls, username, credential, caid) | :124-144, 156-158 | Namensabgleich; Menge fest codiert (`iceServerKeys`), nicht aus dem Modell abgeleitet (Abgleich mit ICEServerStruct nicht im Code erzwungen, unverifiziert ob Test existiert) |
| Doppelter Key | :527-530 | Namensabgleich (Folge der Kanonisierung) |
| `null` auf optionalem Feld = "unset"; null auf Mandatory ohne Nullable = Fehler | :535-545 | Modell: `f.Quality.Nullable` + `isMandatory(f.Conformance)` (:395-415, 452-453) |
| Pflichtfeld fehlt ("requires X") | :552-556 | Modell: Conformance M / otherwise-Liste (isMandatory :395-415) |
| Zahl: sicher ganzzahlig, im Bereich | :343-347 -> field_ranges.go:205-212 (`toRequiredNumber`); Range aus `fieldRangeOf(f)` (field_ranges.go:35ff) | Modell (Typgrenzen + Constraint min/max); Zusatz `maxSafeInteger` = JS-Grenze (field_ranges.go:187-188), Server-Begrenzung |
| String: Länge 1..max, Byte-Zählung | :250-273; field_ranges.go:222-243 | Modell (Constraint.Max/Min); Zählweise bewusst anders als Server (UTF-8 statt UTF-16, :246-249; field_ranges.go:226-231) |
| Liste: Min/Max-Länge, Eintrags-Konverter | :279-310 | Modell (Constraint, `f.Type.Entry`) |
| Bool | :334-341 | Modell (Kind) |
| Struct nur ICEServerStruct/ICECandidateStruct, sonst panic beim Laden | :316-329 | Modell-Abdeckung (Absicherung gegen neue Structs) |
| ICE-Server: urls 1..`iceServerLimits.maxUrls`, Länge je URL/Username/Credential, caid-Range, Liste 0..maxServers | :150-209, 215-229; Limits field_ranges.go:139-160 | Modell (Constraints aus ICEServerStruct, per `requireField`) |
| Kollision zweier Felder auf einen kanonischen Key -> panic | :444-446 | Namensabgleich (Selbstschutz der Kanonisierung) |
| `originatingEndpointId` aus Payload verworfen und durch Requestor-Endpoint ersetzt | :440-441, 660-671 | Modell-Feld, Policy (Controller-owned) |
| Null-gesteuerte Notices ("states X while Y is Z; camera may ignore") | :366-393, 609-643 | Modell: Conformance `== null` (ProvideOffer.StreamUsage "WebRTCSessionID == null, O", §11.5.6.3 laut Kommentar :367-368); nur Hinweis, keine Ablehnung |
| Dekodierung in generierten Request | :683-705 | Modell (generierte `DecodeTLV`, hält die Constraints ein zweites Mal ein, :256-257 Kommentar) |
| Nicht geprüft in diesem Pfad | – | Cross-Field-Regeln (z.B. SDP-Inhalt, Stream-Verfügbarkeit): liegen in provider_sessions.go/policy_*.go (hier nicht ausgewertet; unverifiziert) |

Fazit: Wert-/Pflicht-/Bereichsprüfung ist echte Modellprüfung (generiertes Cluster-Modell). Namensabgleich ist ausschließlich die Schicht davor: Kanonisierung, Whitelist, ICE-Server-Keys, `ice_candidates`-Name. Die `iceServerKeys`-Liste ist die einzige fest codierte Namensmenge.

## 3. `*_parity_matterjsserver_test.go`

Alle in `controller/camera/` (19 Dateien); `controller/client/` hat keine solche Datei (json_compat_test.go, json_value_of_test.go, nicht parity-benannt). Namensmuster: `Test<Bereich>ParityMatterjsServer`. Zeilen = Funktionsbeginn.

| Datei | Tests (Zeile) | Prüft |
| --- | --- | --- |
| commands_errors_parity_matterjsserver_test.go | ParseStartStreamArgs :90, ParseSnapshotArgs :333, ParseReleaseStreamArgs :380, ToWireCapabilities :408, ToWireStartStreamResult :461, CameraServerErrors :514 (alle `TestCommandsErrors…`) | Server-Kommandoargumente und Wire-Ergebnisse (cameraCommands.ts), Fehlerabbildung 102-106/8. Ziel sind interne Kandidaten; ob alle Funktionen existieren im Go-Paket: Namen sprechen für Port von Server-Funktionen (unverifiziert im Detail). |
| device_io_parity_matterjsserver_test.go | ToCameraState :62, Routing :214, StreamListRead :293 | Geräte-Zugriffsschicht (MatterCameraDeviceIo) |
| ice_candidates_parity_matterjsserver_test.go | ParseICECandidates :26 | `ParseICECandidates` gegen Server-Test (:18-20 "(:262-323)") |
| manager_slice_a_parity_matterjsserver_test.go | GetCapabilities :226, ResolveVideoStream :350, WithEndpointLock :1396, ResolveAudioStream :1449 | Manager Slice A |
| manager_slice_b_parity_matterjsserver_test.go | SessionsTracks :503, TalkbackNotice :805, Talkback :886, Stops :995, EndpointLock :1174, Registry :1303, ReportsInFlight :1648, AnnouncesExactlyOnce :1773, Reports :1839, FailedStarts :2050, Releases :2186, ClientSessionKeys :2431 | Sessions, Owner/Key-Modell (ClientSessionKeys), Stop/Release |
| manager_slice_c_parity_matterjsserver_test.go | SnapshotWithAResolutionTarget :321, Snapshot :387, CameraNotSupported :813, ReleaseStream :836, Leases :891, ReuseBeforeTheDeviceHasReported :1152 | Snapshots, Leases, Fehler 105 |
| manager_slice_d_parity_matterjsserver_test.go | PreferredVideoCodec :212, DeviceCleanupBudget :312, DeviceFeaturesAndPrivacy :600, Overlays :974, AllocateAnsweredWithExistingStream :1294, AllocateAnsweredOutsideBounds :1505, EvictionOrder :1936, StreamListReadAfterExistingStream :2085, DeallocateNotFoundWhileMakingRoom :2106, UntrackedSessionEnds :2173 | Allokation, Privacy (106), Eviction |
| policy_overlay_parity_matterjsserver_test.go | OverlaySupport :34, ResolveOverlays :49, OverlaysMatch :92 | Overlay-Policy |
| policy_sdp_parity_matterjsserver_test.go | ParseSdpVideoConstraintsLimits :118, …Disposition :182, DecodableVideoCodecs :275, MediaRefusal :320, WithoutTalkback :349, AnswerWithinOfferedDirections :436 | SDP-Policy |
| policy_snapshot_parity_matterjsserver_test.go | UsesHardwareEncoder :50, EncodersExhausted :76, SelectSnapshotCapabilities :124, …Target :194, RequestedResolution :249, IsDegradedFromTarget :279, ChooseSnapshotStreamToFree :316, FindAdoptableSnapshotStream :369 | Snapshot-Policy |
| policy_stream_parity_matterjsserver_test.go | ComputeVideoEnvelope :93, PlanBitRateFloor :345, CertificationWindow :405, FindReusableVideoStream :465, SatisfiesVideoCallerBounds :632, FindDegradedVideoStream :674, FreeEncodedPixelRate :740, SatisfiesAudioCallerBounds :786, ChooseEvictionVictim :804, ComputeAudioEnvelope :855 | Stream-Policy |
| policy_stream_search_parity_matterjsserver_test.go | VideoWindowSearchUnservable :94, …Capacity :151, …BitRateFloor :292, …Budget :361, …Certification :455, VideoWindowSearch :540, FirstVideoWindow :594 | Fenstersuche |
| provider_arguments_parity_matterjsserver_test.go | BothRoutes :91, GatedFields :122, Fields :192 (`TestProviderArguments…`) | `toProviderCommandFields` gegen WebRtcProviderArgumentsTest.ts (:190 "describe(toProviderCommandFields) :209-462"): Keys, Pflichtfelder, null-Gates, ICE-Server. Nutzt interne Funktion (provider_arguments_parity_…test.go:56,70,78), nicht `Provider.Send`. |
| provider_sessions_parity_matterjsserver_test.go | Watch :293, Establish :434, Clock :550, Abandon :633 | ProvideOffer/SolicitOffer-Session-Aufbau |
| registry_parity_matterjsserver_test.go | ClientKeys :54, Issued :172, ReportDuringEstablishment :225, ForgetNode :298 | Session-Registry, Owner-Keys |
| service_parity_matterjsserver_test.go | ServiceWiring :56 | Service-Verdrahtung |
| session_streams_parity_matterjsserver_test.go | Resolve :37, Select :68, Trackable :159, Establish :306, RecordedOffers :539, TrackedSessionOf :602 | Streams im Session-Start |
| session_watch_parity_matterjsserver_test.go | SessionWatch :220 | CurrentSessions-Watch |
| signalling_parity_matterjsserver_test.go | Hold :53, Sends :94 | Signalling-Zustellung |
| video_allocate_parity_matterjsserver_test.go | FakeCamera :182, FixedProfiles :240 | Allokation |
| wire_names_parity_matterjsserver_test.go | WireNames :19 | `wire_names.go`-Tabellen |

Nicht-parity, aber relevant für `Provider.Send`: calls_after_close_internal_test.go:48, close_inflight_internal_test.go:35,158,238,263,295, device_fabrictest_internal_test.go:315,343, forget_node_internal_test.go:25 (alle `Send(ctx, "ProvideOffer", payload)`).

## 4. Exportierte API controller/camera

Legende: **[4K]** = betrifft ProvideOffer/SolicitOffer/ProvideAnswer/ProvideIceCandidates.

Kommando-nahe API **[4K]**:
- `type Provider`, provider_route.go:23; `func (*Service) Provider(node, endpoint)`, :29
- `func (*Provider) Send(ctx, command string, payload json.RawMessage) (any, []string, error)`, :50 -- die einzige Methode, die alle vier Kommandos nimmt (Namen als String, :56)
- `func (*Provider) EndSession(...)`, :96 (EndSession, nicht in den vier)
- `func ParseICECandidates(json.RawMessage) ([]wpdef.ICECandidateStruct, error)`, provider_arguments.go:718 [ProvideIceCandidates]
- `func (*Session) ProvideAnswer(ctx, sdp string) error`, session.go:209 [ProvideAnswer]
- `func (*Session) ProvideICECandidates(ctx, []wpdef.ICECandidateStruct) error`, session.go:221 [ProvideIceCandidates]
- `func (*Service) StartStream(ctx, StartRequest) (*Session, error)`, session.go:535; `StartRequest`, :32 (`Offer *string`: ProvideOffer, nil: SolicitOffer, :37-39) [ProvideOffer/SolicitOffer indirekt]; `Mode`/`ModeProvideOffer`/`ModeSolicitOffer`, manager_session.go:20-31
- `Session.Signals()`, session.go:203 (Rückkanal Offer/Answer/ICE)

Übrige exportierte API (nicht [4K]):
- Service: `New` service.go:207, `Close` :291, `Capabilities` :405, `ReleaseStream` :422, `StopSession` :446, `StopByKey` :465, `Release` :484; Fehler `ErrTCPRequired` :29, `ErrNoRequestor` :32, `ErrControllerClosed` :35, `ErrClosed` :37, `ErrServiceInUse` :45; `Config` :77, `Observer` :96, `EndCause` + 7 Konstanten :108-135, `SessionEnd` :141, `Service` :161
- Session/Snapshot: `Session` :169 (`Stop` :255), `VideoBounds` :73, `Overlays` :85, `AudioBounds` :93, `VideoEnvelope` :101, `AudioEnvelope` :112, `BudgetNarrowing` :122, `Lease` :130, `ResolutionTarget` :775, `SnapshotRequest` :780, `Snapshot` :795, `Service.Snapshot` :810 (alle session.go)
- Capabilities: `Capabilities` capabilities.go:20, `Privacy` :36, `VideoCapabilities` :44, `AudioCapabilities` :55, `Limits` :65, `Allocated` :75, `AllocatedVideo` :82, `AllocatedAudio` :88, `AllocatedSnapshot` :94
- Fehler (errors.go): siehe Tabelle 1; `ErrInvalidArgument` field_ranges.go:184; `StackError` manager.go:630
- Sonstiges: `DeviceSession` device_io.go:68, `Provenance` manager.go:47, `StreamEvicted` manager.go:96, `Mode` manager_session.go:20
- wire_names.go: `VideoCodecName/ByName`, `AudioCodecName/ByName`, `ImageCodecName/ByName`, `StreamUsageName/ByName`, `TwoWayTalkSupportName` (:106-162)
- Unterpaket `controller/camera/cameratest` (cameratest.go, 487 Zeilen; Exportliste nicht ausgewertet, unverifiziert); es nutzt `*clustercamera.Provider` (cameratest.go:61,113), das ist die Geräteseite, nicht `camera.Provider`.

Aufrufer von `camera.Provider.Send` (grep über das gesamte Repo, `--include=*.go`):
- Produktionscode: keiner. Nur Definition provider_route.go:50.
- Tests: controller/camera/calls_after_close_internal_test.go:48; close_inflight_internal_test.go:35,158,238,263,295; device_fabrictest_internal_test.go:315,343; forget_node_internal_test.go:25. Alle "ProvideOffer". `Service.Provider(...)` aufgerufen in service_fabrictest_test.go:284, device_fabrictest_internal_test.go:308,338, forget_node_internal_test.go:20.
- `examples/`: kein Import von controller/camera (Import-Grep `controller/camera"` über das Repo ergibt nur controller/camera/*, internal/chiptool/gocert_camera_test.go und script/coverfloor/floors.go). `fabrictest/`: kein Treffer (fabrictest/camera_peer_lost_c5_test.go existiert; ruft kein `Provider.Send` auf, laut grep).
- internal/chiptool/gocert_camera_test.go: importiert das Paket; Treffer `Provider` nur als Text (:381). Ob es `Send` aufruft: kein Treffer im grep, also nein.
- Die vier Schwesterrepos (openccu-loom, go-ha2fabric, go-fabric-ui, go-fabric-server) wurden NICHT gelesen: unverifiziert, ob dort `Send` benutzt wird.
- Ein Test, der ProvideAnswer, SolicitOffer oder ProvideIceCandidates über `Send` schickt, wurde nicht gefunden (grep zeigt nur "ProvideOffer"-Aufrufe); diese Kommandos sind nur über `toProviderCommandFields` (provider_arguments_parity…test.go:56,70,78) abgedeckt.

## 5. Generierte Request/Response-Typen der vier Kommandos

Paket `cluster/spec/webrtctransportprovider/definition_gen.go` (importiert als `wpdef` in provider_arguments.go:15):
- `SolicitOfferRequest` :325 (EncodeTLV :338, DecodeTLV :353); `SolicitOfferResponse` :448 (:456, :466)
- `ProvideOfferRequest` :503 (:518, :535); `ProvideOfferResponse` :646 (:653, :662)
- `ProvideAnswerRequest` :698 (:704, :712); keine Response-Struktur (nur Status)
- `ProvideIceCandidatesRequest` :720 (:726, :734); keine Response-Struktur
- zugehörig: `ICEServerStruct` :191 (:201), `ICECandidateStruct` :263 (:272), `WebRTCSessionStruct` :68, `EndSessionRequest` :758
- Das Cluster-Requestor-Gegenstück liegt in `cluster/spec/webrtctransportrequestor` (nicht ausgewertet).
- Bereits genutzt von `Provider.Send`: `request()` dekodiert in genau diese vier Request-Typen (provider_arguments.go:683-692). Rückgabe von Send ist `any` = `wpdef.ProvideOfferResponse`/`SolicitOfferResponse` oder nil (provider_route.go:44-45). Es gibt keinen typisierten Send-Pfad: der Aufruf geht über Namen-String + JSON-Payload, die generierten Typen sind nur das Dekodierziel.

## Zusammenfassung

1. Server-Vokabular steckt in: Fehlercodes 7/8/102-106 (nur als Typen, Zahlen nur in Kommentaren), snake_case-Wertemengen (Reason, BoundField, PrivacyMode, Mode, Provenance, StreamKind), Owner/Key/connectionID-Modell, wire_names.go (H265/AAC...), `client_session_key` (UTF-16-Grenze), und `client/json.go` (TagBased/NameBased als "matterjs-server's form").
2. `provider_arguments.go` ist zweischichtig: Namensabgleich (canonicalKey, 4er-Whitelist, feste `iceServerKeys`) nach Server-Regel, Wert-/Pflicht-/Bereichsprüfung echt aus dem generierten Modell (Constraint, Conformance, Nullable).
3. `Provider.Send(ctx, string, json.RawMessage) (any, notices, error)` ist die Server-förmige Route (Doc: send_webrtc_provider_command); es gibt keinen Produktionsaufrufer im Repo, nur Tests mit "ProvideOffer"; examples/ und fabrictest/ importieren/rufen es nicht.
4. Generierte Request-Typen für alle vier Kommandos existieren (wpdef definition_gen.go:325/503/698/720), Responses nur für SolicitOffer :448 und ProvideOffer :646; typisiert aufrufbar sind ProvideAnswer/ProvideICECandidates über `Session` (session.go:209,221), die anderen zwei nur über `StartStream`.
5. 19 `*_parity_matterjsserver_test.go` in controller/camera (keine in controller/client); ungelesen/unverifiziert: Schwesterrepos, matterjs-server-Quelle selbst, `valuejson.Encode`, Export von cameratest, Einzelwerte `sessionEndCause`.
