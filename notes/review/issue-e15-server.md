# Host-Issue für go-fabric-server (E15 #53) — Text, angelegt in D10

Titel: **controllerapi: send_webrtc_provider_command und camera_provide_ice_candidates auf die typisierte Provider-API von go-fabric (JSON-Abgleich zieht in den Server)**

## Warum

go-fabric hat in PR D (Brief D4, E15 #53) die rohe Kamera-Route typisiert: `camera.Provider.Send(ctx, command string, payload json.RawMessage) (any, []string, error)` und `camera.ParseICECandidates(json.RawMessage)` sind entfallen. Der Abgleich eines Client-JSON-Payloads — Schlüssel ohne Rücksicht auf Groß-/Kleinschreibung und Trenner (`canonicalKey`), die Whitelist der vier Kommandonamen, die festen ICE-Server-Schlüssel (`urls`, `username`, `credential`, `caid`), JSON-Typen und `null`-Semantik — ist das Protokoll des Servers (matterjs-server `send_webrtc_provider_command`), nicht das Matter-Datenmodell. Das Modul prüft weiterhin jede Anfrage gegen das generierte Cluster-Modell (Constraints in UTF-8-Bytes, Listenlängen, Zahlenbereiche, Nullable, Pflichtfelder) und lehnt mit `camera.ErrInvalidArgument` ab; Originating-Endpoint, Stream-Feld-Abgleich mit der Cluster-Revision und Registrierung beim Requestor bleiben im Modul.

## Stellen

go-fabric (nach PR D; Pfade im Modul):

- `controller/camera/provider_route.go:49` `Provider.ProvideOffer(ctx, wpdef.ProvideOfferRequest) (wpdef.ProvideOfferResponse, notices []string, error)`
- `controller/camera/provider_route.go:63` `Provider.SolicitOffer(ctx, wpdef.SolicitOfferRequest) (wpdef.SolicitOfferResponse, error)`
- `controller/camera/provider_route.go:72` `Provider.ProvideAnswer(ctx, wpdef.ProvideAnswerRequest) error`
- `controller/camera/provider_route.go:81` `Provider.ProvideICECandidates(ctx, wpdef.ProvideIceCandidatesRequest) error`
- `controller/camera/provider_arguments.go:387` `checkRequest` (Modellprüfung; Ablehnungstexte nennen Felder mit matter.js-Property-Namen: `iceCandidates[0].sdpMid must be at least 1 characters`, `videoStreams takes 1 to 16 entries`, `iceTransportPolicy must be 1 to 16 characters`)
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

## Port-Form

- Ein Server-eigener Konverter `payload json.RawMessage → wpdef.<Command>Request` je Kommando (der entfallene Abgleich von go-fabric, als Server-Code): Schlüssel ohne Case/Trenner, unbekannte Schlüssel abgelehnt, doppelte Schreibweisen abgelehnt, `originatingEndpointId` verworfen (das Modul setzt ihn ohnehin), `null` auf optionalem, nicht-nullable Feld = nicht gesetzt, ICE-Server-Schlüssel exakt, `urls` als String oder Liste.
- Dispatch nach `command_name` auf `ProvideOffer`/`SolicitOffer`/`ProvideAnswer`/`ProvideICECandidates`; Notices nur aus `ProvideOffer`.
- `camera_provide_ice_candidates`: eigener Konverter für `ice_candidates` → `[]wpdef.ICECandidateStruct`, dann `Provider.ProvideICECandidates` bzw. `Session.ProvideICECandidates`.
- Ergebnis weiter über `client.ValueOf` + `DecodeJSON` rendern (jetzt typisiert statt `any`).
- Fehlerabbildung: `camera.ErrInvalidArgument` → Fehler 8 wie bisher; JSON-Ablehnungen des Server-Konverters ebenfalls 8.

## Zu portierende Tests

matterjs-server `packages/ws-controller/test/WebRtcProviderArgumentsTest.ts` @ `0bd06f2`, die 17 Fälle, die go-fabric als `left`/`host-server` führt (`script/testparity/matterjsserver_register.json`, Eintrag `WebRtcProviderArgumentsTest.ts`):
"puts the documented ice_servers on the provider command from either route", "accepts every field the command states, and no other", "resolves this API's own snake spelling of a field to it", "refuses originatingEndpointId on a command that states no such field", "refuses an unknown key inside an ice_candidates entry", "requires the members ICECandidateStruct states as mandatory", "bounds an ice_candidates entry's members by the struct's own definition", "refuses a payload that is not an object", "resolves the Python Matter Server spelling to the field it names", "refuses a key that names an Object prototype member", "refuses two spellings of the same field whichever came first", "refuses two spellings of the same field", "requires the fields the command states as mandatory", "keeps null for a nullable field and drops it for an optional one", "refuses null for a mandatory field that is not nullable", "refuses a value whose type the field does not take", "names the key the client sent in the refusal".

Außerdem go-fabric @ `485bc4010` `controller/camera/ice_candidates_parity_matterjsserver_test.go` (ice_candidates-Fälle, `WebRtcProviderArgumentsTest.ts:262-323`) und der JSON-Teil von `controller/camera/provider_arguments_parity_matterjsserver_test.go` und `string_bytes_internal_test.go` (Wire-Pfad) an diesem Commit als Vorlage.

## Akzeptanzkriterien

- Server baut gegen die go-fabric-Version mit PR D; kein Aufruf von `Provider.Send` oder `camera.ParseICECandidates` mehr.
- `send_webrtc_provider_command` und `camera_provide_ice_candidates` liefern für jeden der 17 portierten Fälle dieselbe Antwort wie vorher (Fehler 8 mit dem bisherigen Wortlaut der JSON-Ablehnung); Modellablehnungen kommen mit dem Wortlaut des Moduls (Property-Namen) — Clients, die den Text auswerten, im CHANGELOG des Servers benannt.
- Notices eines Re-Offers werden weiter geloggt.
- Antworten von ProvideOffer/SolicitOffer rendern unverändert (`webRtcSessionId`, `videoStreamId`, `audioStreamId`).

## Was host-seitig bleibt

Der gesamte JSON-Abgleich der Server-Kommandos (Schlüssel, Schreibweisen, JSON-Typen, `null`, Kommando-Whitelist) und seine Fehlertexte. Nicht Teil dieses Issues (go-fabric-Folgekandidaten, Variante (b) von A-E15): Owner-Modell (`Owner`/`Key`/`RequestedBy`), snake_case-Wertemengen, Fehlercode-Zuordnung 7/8/102–106, `wire_names.go`.

## Offene Fragen

- Soll der Server die alten JSON-Ablehnungstexte für Modellverstöße wörtlich halten (dann eigene Vorprüfung) oder die Modultexte durchreichen?
