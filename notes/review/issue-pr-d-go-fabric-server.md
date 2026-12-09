# Host-Issue für go-fabric-server — Migration auf go-fabric mit PR D (Entwurf, nicht angelegt)

Titel: **go-fabric mit PR D: typisierte Kamera-Route (E15), DeviceKey statt Adressen im Bridge-Protokoll (E17), Context auf Fabric.SetLabel**

Gelesen an: go-fabric-server `0a18d37` (Branch `main`, `go.mod`: go-fabric v0.36.1); go-fabric Branch
`wave/2026-12-08-pr-d` (PR D, `CHANGELOG.md` `[Unreleased]`). Zeilen von go-fabric am Stand dieses Branches.

## Warum

go-fabric PR D bricht vor `v1.0.0` ohne Deprecation-Fenster. Für den Server brechen drei Stellen im Code: die rohe
Kamera-Route (`Provider.Send`, `ParseICECandidates`; E15 #53), die Host-Adressen eines Bridged-Geräts
(`device.Options.DeviceAddress`/`ChannelAddress`, `device.HostStatement.DeviceAddress`/`ChannelAddress`; E17 #128) und
`Fabric.SetLabel` ohne Context (#20). Dazu zwei Verhaltensänderungen ohne Compilerfehler (BDBI-Draht, Keystore-Vertrag).

## 1. E15 — typisierte Provider-API (go-fabric e8ab86efe)

### E15 — Warum

go-fabric hat in PR D (Brief D4, E15 #53) die rohe Kamera-Route typisiert: `camera.Provider.Send(ctx, command string, payload json.RawMessage) (any, []string, error)` und `camera.ParseICECandidates(json.RawMessage)` sind entfallen. Der Abgleich eines Client-JSON-Payloads — Schlüssel ohne Rücksicht auf Groß-/Kleinschreibung und Trenner (`canonicalKey`), die Whitelist der vier Kommandonamen, die festen ICE-Server-Schlüssel (`urls`, `username`, `credential`, `caid`), JSON-Typen und `null`-Semantik — ist das Protokoll des Servers (matterjs-server `send_webrtc_provider_command`), nicht das Matter-Datenmodell. Das Modul prüft weiterhin jede Anfrage gegen das generierte Cluster-Modell (Constraints in UTF-8-Bytes, Listenlängen, Zahlenbereiche, Nullable, Pflichtfelder) und lehnt mit `camera.ErrInvalidArgument` ab; Originating-Endpoint, Stream-Feld-Abgleich mit der Cluster-Revision und Registrierung beim Requestor bleiben im Modul.

#### Stellen

go-fabric (nach PR D; Pfade im Modul):

- `controller/camera/provider_route.go:50` `Provider.ProvideOffer(ctx, wpdef.ProvideOfferRequest) (wpdef.ProvideOfferResponse, notices []string, error)`
- `controller/camera/provider_route.go:64` `Provider.SolicitOffer(ctx, wpdef.SolicitOfferRequest) (wpdef.SolicitOfferResponse, error)`
- `controller/camera/provider_route.go:73` `Provider.ProvideAnswer(ctx, wpdef.ProvideAnswerRequest) error`
- `controller/camera/provider_route.go:82` `Provider.ProvideICECandidates(ctx, wpdef.ProvideIceCandidatesRequest) error`
- `controller/camera/provider_arguments.go:404` `checkRequest` (Modellprüfung; Ablehnungstexte nennen Felder mit matter.js-Property-Namen: `iceCandidates[0].sdpMid must be at least 1 characters`, `videoStreams takes 1 to 16 entries`, `iceTransportPolicy must be 1 to 16 characters`)
- `controller/camera/session.go:774` `validateICEServer` (eine ICE-Server-Prüfung für `StartRequest.ICEServers` und die rohe Route)
- `Session.ProvideICECandidates` prüft die Kandidaten jetzt ebenfalls gegen das Modell (leeres `sdpMid` → `ErrInvalidArgument`, nichts gesendet).
- Entfallener JSON-Abgleich zum Portieren: `controller/camera/provider_arguments.go` @ `485bc4010` — `canonicalKey` :111, `iceServerKeys` :127, `rejectUnknownKeys` :133, `toIceServer`/`toIceServers` :150/:215, Konverter `stringConverter`/`listConverter`/`converterFor` :250/:279/:316, `toFields` :512, `toProviderCommandFields` :593, `ParseICECandidates` :718; JSON-Helfer `controller/camera/field_ranges.go` @ `485bc4010` (`toRequiredNumber`, `toBoundedString`, `jsonKind`, `jsonObject`, `jsonArray`).

go-fabric-server @ `0a18d37` (`main`):

- `controllerapi/cmd_camera.go:258-271` `cmdCameraProvideAnswer` → `providerSend(…, "ProvideAnswer", a.payloadOf())`
- `controllerapi/cmd_camera.go:273-292` `providerSend` → `p.Send(ctx, command, payload)` (`:285`), Notices geloggt
- `controllerapi/cmd_camera.go:514-525` `iceCandidates` → `camera.ParseICECandidates` (`:520`)
- `controllerapi/cmd_camera.go:527-555` `cmdCameraProvideICECandidates` (Rohroute `:548`, per Key `sess.ProvideICECandidates` über `candidatesByKey`)
- `controllerapi/cmd_camera.go:558-584` `cmdSendWebRTCProviderCommand` (`command_name` + `payload`)
- `controllerapi/cmd_camera.go:586-605` `providerResponseJSON` (`client.ValueOf`, bleibt nutzbar)
- `controllerapi/cmd_interact.go:397-405` `Provider.EndSession` — unverändert.

#### Port-Form

- Ein Server-eigener Konverter `payload json.RawMessage → wpdef.<Command>Request` je Kommando (der entfallene Abgleich von go-fabric, als Server-Code): Schlüssel ohne Case/Trenner, unbekannte Schlüssel abgelehnt, doppelte Schreibweisen abgelehnt, `originatingEndpointId` verworfen (das Modul setzt ihn ohnehin), `null` auf optionalem, nicht-nullable Feld = nicht gesetzt, ICE-Server-Schlüssel exakt, `urls` als String oder Liste.
- Dispatch nach `command_name` auf `ProvideOffer`/`SolicitOffer`/`ProvideAnswer`/`ProvideICECandidates`; Notices nur aus `ProvideOffer`.
- `camera_provide_ice_candidates`: eigener Konverter für `ice_candidates` → `[]wpdef.ICECandidateStruct`, dann `Provider.ProvideICECandidates` bzw. `Session.ProvideICECandidates`.
- Ergebnis weiter über `client.ValueOf` + `DecodeJSON` rendern (jetzt typisiert statt `any`).
- Fehlerabbildung: `camera.ErrInvalidArgument` → Fehler 8 wie bisher; JSON-Ablehnungen des Server-Konverters ebenfalls 8.

#### Zu portierende Tests

matterjs-server `packages/ws-controller/test/WebRtcProviderArgumentsTest.ts` @ `0bd06f2`, die 17 Fälle, die go-fabric als `left`/`host-server` führt (`script/testparity/matterjsserver_register.json`, Eintrag `WebRtcProviderArgumentsTest.ts`):
"puts the documented ice_servers on the provider command from either route", "accepts every field the command states, and no other", "resolves this API's own snake spelling of a field to it", "refuses originatingEndpointId on a command that states no such field", "refuses an unknown key inside an ice_candidates entry", "requires the members ICECandidateStruct states as mandatory", "bounds an ice_candidates entry's members by the struct's own definition", "refuses a payload that is not an object", "resolves the Python Matter Server spelling to the field it names", "refuses a key that names an Object prototype member", "refuses two spellings of the same field whichever came first", "refuses two spellings of the same field", "requires the fields the command states as mandatory", "keeps null for a nullable field and drops it for an optional one", "refuses null for a mandatory field that is not nullable", "refuses a value whose type the field does not take", "names the key the client sent in the refusal".

Außerdem go-fabric @ `485bc4010` `controller/camera/ice_candidates_parity_matterjsserver_test.go` (ice_candidates-Fälle, `WebRtcProviderArgumentsTest.ts:262-323`) und der JSON-Teil von `controller/camera/provider_arguments_parity_matterjsserver_test.go` und `string_bytes_internal_test.go` (Wire-Pfad) an diesem Commit als Vorlage.

#### Akzeptanzkriterien

- Server baut gegen die go-fabric-Version mit PR D; kein Aufruf von `Provider.Send` oder `camera.ParseICECandidates` mehr.
- `send_webrtc_provider_command` und `camera_provide_ice_candidates` liefern für jeden der 17 portierten Fälle dieselbe Antwort wie vorher (Fehler 8 mit dem bisherigen Wortlaut der JSON-Ablehnung); Modellablehnungen kommen mit dem Wortlaut des Moduls (Property-Namen) — Clients, die den Text auswerten, im CHANGELOG des Servers benannt.
- Notices eines Re-Offers werden weiter geloggt.
- Antworten von ProvideOffer/SolicitOffer rendern unverändert (`webRtcSessionId`, `videoStreamId`, `audioStreamId`).

#### Was host-seitig bleibt

Der gesamte JSON-Abgleich der Server-Kommandos (Schlüssel, Schreibweisen, JSON-Typen, `null`, Kommando-Whitelist) und seine Fehlertexte. Nicht Teil dieses Issues (go-fabric-Folgekandidaten, Variante (b) von A-E15): Owner-Modell (`Owner`/`Key`/`RequestedBy`), snake_case-Wertemengen, Fehlercode-Zuordnung 7/8/102–106, `wire_names.go`.

#### Offene Fragen

- Soll der Server die alten JSON-Ablehnungstexte für Modellverstöße wörtlich halten (dann eigene Vorprüfung) oder die Modultexte durchreichen?

## 2. E17 — DeviceKey statt Adressen (go-fabric 0d7cfdb12, ec0d0aabb)

`device.Options.DeviceAddress`/`ChannelAddress` werden `device.Options.DeviceKey` (`device.Key`, `device.KeyOf(v)` aus
einem beliebigen vergleichbaren Host-Wert; nie gerendert, nie auf dem Draht); `device.HostStatement` behält nur `Name`.

Fundstellen (`0a18d37`):

- `bridgeapi/declare.go:57-58` (`declDevice`), `:73-74` (`canonDevice`) — Protokollfelder `device_address`/`channel_address`
- `bridgeapi/declare.go:201` (Kanonform) und `:225` (`device.Options{…DeviceAddress: d.DeviceAddress, ChannelAddress: d.ChannelAddress}`)
- `bridgeapi/commands.go:508-509`, `:527-536` (`cmdHost` setzt `st.DeviceAddress`/`st.ChannelAddress` im `device.HostStatement`)
- `client/bridge.go:141-142` (`fsclient.HostStatement`), `bridgeapi/inprocess_test.go:386`

Migration: in `:225` `DeviceKey: device.KeyOf(d.DeviceAddress)`, wo mehrere Deklarationen ein physisches Gerät sind
(sonst nichts: ohne Schlüssel ist jedes Gerät sein eigenes, Schlüssel = `StableKey`). Die Laufzeitänderung einer
Adresse über `host` gibt es im Modul nicht mehr — der Server entscheidet über sein Protokoll (offene Frage unten).

Draht (kein Compilerfehler): ein Bridged-Endpoint serviert VendorName, VendorID, ProductName, ProductID und
ProductLabel nur, wenn der Host sie angibt — kein aus der Geräteadresse abgeleiteter Name, kein „Bridged Device",
nicht die IDs des Knotens oder das CSA-Testpaar. Der Server gibt `Vendor: d.Vendor` an (`declare.go:224`); weitere
Felder gibt er je Gerät an, wo Controller sie sehen sollen. Eine angegebene VendorID 0 oder über 0xFFF4 bzw. ProductID
0 lehnt `device.New` jetzt mit `ErrConfiguration` ab. Erreichbarkeit: `bridgeapi/declare.go:243`, `commands.go:544`
nutzen bereits `Device.SetReachable` — unverändert.

## 3. #20 — Context auf `Fabric.SetLabel` (go-fabric 71d0a96a9)

- `controllerapi/cmd_server.go:302` `f.SetLabel(want)` (`f` ist `*commissioner.Fabric`, `controllerapi/backend.go:23`)
  → `f.SetLabel(ctx, want)`.

## 4. D6 — Keystore-Vertrag am Store-Port (go-fabric 0dd033783)

Ein `store.Port` muss eine Identität mit leerem `PrivateKey` annehmen und zurückgeben (`UpsertIdentity`,
`UpdateFabricCredentials`, `GetIdentity`): das ist der Schlüssel eines Host-`contract.OperationalKeystore`. Gemessen:
der Server hat keine eigene `store.Port`-Implementierung (grep `UpsertIdentity`, `store.Port`, `storetest` leer) —
keine Änderung nötig, solange das so bleibt; eine künftige eigene Implementierung prüft sich mit `store/storetest`.

## 5. K10 — Vertrauensmodus (go-fabric ea33be3f2), nur prüfen

`internal/daemon/run.go:1106-1112` (`trustMode`) und `:1119` (`buildTrust = controller.Trust`) kompilieren unverändert:
`attestation.ParseTrustMode`, `None`, `Development` bestehen weiter. Neu: der Nullwert von `TrustMode` ist kein Modus
mehr, und `controller.Trust` lehnt ihn wie jeden unbekannten Modus mit einem Fehler ab; `trustMode` gibt bei einem
Parse-Fehler `mode` mit Fehler zurück, nichts daran baut einen Store. Ein als Zahl gespeicherter `TrustMode` wäre neu
zu lesen (`Development` ist jetzt 1) — im Server nicht gefunden.

## Akzeptanzkriterien (gesamt)

- Der Server baut und testet grün gegen go-fabric mit PR D; kein Aufruf von `Provider.Send`, `camera.ParseICECandidates`,
  `device.Options.DeviceAddress/ChannelAddress`, `HostStatement.DeviceAddress/ChannelAddress`.
- E15: die Kriterien aus Abschnitt 1.
- E17: Deklarationen mit `device_address` gruppieren ihre Geräte wie vorher (eine ConfigurationVersion-Erhöhung
  erreicht alle Endpoints eines Geräts); der Server-CHANGELOG benennt, was aus `device_address`/`channel_address` im
  Protokoll wird, und die BDBI-Attribute, die Controller nicht mehr sehen, wenn ein Client sie nicht angibt.
- `set_default_fabric_label` (`applyLabel`, `cmd_server.go:284`) schreibt das Fabric-Label unter dem Context des Aufrufs.

## Offene Fragen

- E17: Behält das Bridge-Protokoll `device_address` als Gruppierungsschlüssel (auf `device.KeyOf` abgebildet) und
  streicht `channel_address`, oder wird beides durch ein Feld `device_key` ersetzt? Und was antwortet `host` auf eine
  Adressänderung zur Laufzeit (ablehnen oder neu deklarieren)?
