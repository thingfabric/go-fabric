# Plan PR A, Teil 2 — E8, E18, A7 (Welle v0.35.0)

Planer: Fable, 2026-12-06. Branch `typed-ids-and-seams`, HEAD beim Planen `006aace37`.
Pins: matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (= `git -C ../matter.js rev-parse HEAD`),
connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20` (= `git -C ../connectedhomeip rev-parse HEAD`).
Bindend: `wave-plan.md` (A1–A7), `architecture-review.md` E8 `:864-875`, E18 `:963-975`.
Form der Briefs: `brief-pr-a1.md` (Lesen / Arbeit je Commit / Guards / Verboten / Report) — Kopf,
„Verboten" und „Report (fest)" wörtlich von dort; unten steht je Brief nur, was abweicht.

Legende: **[M]** = am Pin gelesen (Zeile genannt). **[U]** = unverifiziert, so zu behandeln.
**[D]** = Entwurf des Planers, keine Referenzaussage.

## 1. Faktennotiz (einzige Quelle für Mirrors-Aussagen; Implementierer lesen nicht nach)

matter.js-Pfade relativ zu `packages/`. Was hier fehlt, wird im Report als offene Frage gemeldet.

### 1.1 StatusReport (#132)

- [M] Ein generisches Schema für alle Protokolle: `ProtocolStatusMessage<T>` = `generalStatus`,
  `protocolId`, `vendorId`, `protocolStatus: T`, `protocolData?` — `protocol/src/protocol/ProtocolStatusMessage.ts:10-16`.
- [M] Encode `:39-48`: LE `uint16 generalStatus`, `uint32 (vendorId << 16) | protocolId`, `uint16 protocolStatus`,
  danach `protocolData` nur wenn erlaubt, definiert und nicht leer (`:44-46`).
- [M] Decode `:50-66`: dieselben drei Felder; `protocolData` = Rest, wenn Rest > 0, sonst undefined (`:55`);
  `protocolId = v & 0xffff` (`:57`), `vendorId = v >>> 16` (`:58`). Keine Längenprüfung im Schema selbst
  (ein zu kurzer Body scheitert im `DataReader`) — die `ok=false`-Form bei < 8 Byte ist Go-eigen.
- [M] Zwei Instanzen desselben Schemas: Secure Channel `protocol/src/securechannel/SecureChannelStatusMessageSchema.ts:10-14`
  (`SECURE_CHANNEL_PROTOCOL_ID`, Protokolldaten erlaubt), BDX `protocol/src/bdx/schema/BdxStatusMessageSchema.ts:10-14`
  (`new BdxStatusMessageSchema(BDX_PROTOCOL_ID, false)` — keine Protokolldaten).
- [M] `SECURE_CHANNEL_PROTOCOL_ID = 0x0000` `types/src/protocol/definitions/secure-channel.ts:10`.
- [M] `SecureChannelStatusCode` `secure-channel.ts:65`: `Success 0x0000` `:67`, `NoSharedTrustRoots 0x0001` `:70`,
  `InvalidParam 0x0002` `:73`, `CloseSession 0x0003` `:76`, `Busy 0x0004` `:79`, `GeneralError 0xffff` `:84`.
- [M] `GeneralStatusCode` `types/src/protocol/definitions/general.ts:7-60`: Success 0, Failure 1, BadPrecondition 2,
  OutOfRange 3, BadRequest 4, Unsupported 5, Unexpected 6, ResourceExhausted 7, Busy 8, Timeout 9, Continue 10,
  Aborted 11, InvalidArgument 12, NotFound 13, AlreadyExists 14, PermissionDenied 15, DataLoss 16, MessageTooLarge 17.
- [M] Ein initialer StatusReport wird nur als `Success` + `CloseSession` angenommen:
  `protocol/src/securechannel/SecureChannelProtocol.ts:69-70`, dann `session.handlePeerClose` `:82`;
  gesendet von `SecureChannelMessenger.ts:199-200` (`sendCloseSession`).
- [M] chip: Protokollcodes `src/protocols/secure_channel/Constants.h:79-83` (0x0000–0x0004), `:86` (0xFFFF);
  `enum class GeneralStatusCode : uint16_t` `:91`; `StatusReport(GeneralStatusCode, Protocols::Id, uint16_t)`
  `StatusReport.h:52`. [U] chips Encode-Layout (`StatusReport.cpp`) nicht gelesen — nicht zitieren.
- [M] `SecureMessageType` `secure-channel.ts:12-62` kennt 0x00, 0x01, 0x10, 0x20–0x24, 0x30–0x33, 0x40, 0x50 —
  **kein 0x25**. Go führt `SCOpcodePakeFinished = 0x25` (`transport/mrp/ack.go:38`, kein weiterer Nutzer im
  Nicht-Test-Code). Kandidat fürs Findings-Register, nicht in Teil 2 entscheiden.

### 1.2 Session-, Exchange-, Zähler-IDs (A7)

- [M] Kein Brand: `sessionId: number` `protocol/src/codec/MessageCodec.ts:39`, `messageId: number` `:44`,
  `exchangeId: number` `:58`, `ackedMessageId?: number` `:63`; `abstract id: number; abstract peerSessionId: number`
  `protocol/src/session/Session.ts:269-270`; `readonly #exchangeId: number` `protocol/src/protocol/MessageExchange.ts:294`;
  `protected messageCounter: number` `protocol/src/protocol/MessageCounter.ts:46`.
  `grep -rn "Branded<" packages/{protocol,types,general}/src | grep -v datatype/` → nur `Type.ts:68`,
  `Timestamp.ts:17`, `Duration.ts:22`.
- [M] Breiten auf dem Draht: Session-ID `readUInt16` `MessageCodec.ts:226` / `writeUInt16` `:509`;
  Message Counter `readUInt32` `:276` / `:511`; Exchange-ID `readUInt16` `:467` / `:536`;
  Acked Counter `readUInt32` `:470` / `:541`.
- [M] `UNICAST_UNSECURE_SESSION_ID = 0x0000` `MessageCodec.ts:33` (benutzt `:237`, `UnsecuredSession.ts:74-79`).
- [M] Vergabe: Session `ID_SPACE_UPPER_BOUND = 0xffff` `session/SessionManager.ts:200`, Start
  `(randomUint16 % 0xffff) + 1` `:306`, Fortschritt `(id % upper) + 1` `:649-650` (also 1..0xffff, nie 0);
  Exchange-Zähler startet zufällig `ExchangeManager.ts:807`, läuft `> 0xffff → 0` um `:811-815`;
  `MAX_COUNTER_VALUE_32BIT = 0xffffffff` `MessageCounter.ts:10`.
- [M] Gruppen-Session-ID ist dieselbe Header-Größe (`GroupSession.ts:474`).

Go-Typen [D], je mit der Stelle, an der der Code sie heute verwechseln kann:

| Typ | Breite | Konstante | Fundstelle der Verwechselbarkeit |
| --- | --- | --- | --- |
| `SessionID` | uint16 | `UnsecuredSessionID = 0` (MessageCodec.ts:33) | `bridge/outbound_reliable.go:315` `Track(counter uint32, sessionID, exchangeID uint16, …)`; `transport/mrp/ack.go:117-119` `ExchangeKey{SessionID, ExchangeID uint16}` |
| `ExchangeID` | uint16 | — | dieselben; `bridge/ackpump.go:84` `(exchangeID uint16, counter uint32)` |
| `MessageCounter` | uint32 | — | `bridge/outbound_reliable.go:41-44` `outboundKey{sessionID uint16; counter uint32}`, `:357` `markSent(sessionID uint16, counter uint32, …)`; `ProtocolHeader.AckCounter` (`transport/message/message.go:472`) ist derselbe Raum |

- Kein `PeerSessionID`-Typ (Empfehlung, Owner-Entscheidung O2): die Verwechslung ist real
  (`secure/operational/manager.go:1288` `openFromSigma(id uint16, …, peerSessionID uint16, …)`, `:1504`), aber
  der Draht kennt eine Größe; siehe §4.
- **Falle beim Durchziehen:** `sessionID uint16` in `controller/camera/**` (`registry.go:149`, `types.go:194`
  `webRTCSessionID`) und `cluster/camera/**` ist die WebRTC-Session-ID eines Clusters, **keine** `SessionID`.
  Typisiert wird nach Herkunft des Werts (Header, `secure/*`, Exchange-Manager), nie nach dem Namen.
- Ort (Empfehlung, O1): `datatype/` (eigene Datei `transport.go`). `layers.json`: `datatype` ist foundation-Blatt
  (`only … may: []`), `contract` darf nur `datatype`; die Nutzer liegen von `transport` bis `facade`
  (`im/subscription/manager.go:577`, `cluster/core/operational_credentials.go:264`,
  `cluster/core/general_commissioning.go:432` `SetFailSafeSessionCloser(fn func(ctx) (closed []uint16))`).
  Der letzte ist der Grund: das Contract-Ereignis aus #131 trägt Session-IDs, `contract` kann kein
  `transport/message` importieren.

### 1.3 Header-Encoder (#174)

- [M] `encodePayload` `MessageCodec.ts:440-449`: Secured Extensions → `NotImplementedError` `:441-443`.
- [M] `encodePacket` `:451-456`: Message Extensions → `NotImplementedError` `:452-454`.
- [M] `encodePacketHeader` `:483-516`: Gruppen-Session ohne Ziel-Gruppe, ohne Quell-Node-ID oder mit
  Ziel-Node-ID → `InternalError` `:492-499`; Bytes `:500-515`. `encodePayloadHeader` `:518-543` prüft nichts.
- [M] Decoder-Seite (nur zur Abgrenzung): Unicast mit Ziel-Gruppe `:234`, unsecured ohne Node-ID `:237-239`.
- **Zitate in `transport/message/packet.go` sind gemischt gepinnt** (`:481-488`, `:440-443`, „at db021da0
  :450-452 / :490-496 / :498-513", `:430-432`, `:438-447`). Wer die Datei anfasst, stellt auf die Zeilen oben
  und den Pin `db91886c` um. [U] chip `MessageHeader.cpp:192-195`, `:209-212` nicht neu gelesen — stehen lassen.
- Go-Bestand: `MarshalPayload` ohne Produktionsaufrufer; `MarshalPacket` nur `secure/channel/group.go`.
  Zählung: `grep -rn --include='*.go' -E '\.Marshal\(\)' . | grep -v _test.go` gefiltert auf Header →
  bridge 16 (ackpump 3, reply 3, subscribe 3, case_initiator 2, ota_provider_link 2, securechannel 2, icd 1),
  `client/exchange/manager.go` 3, `groups/sender.go` 1, `secure/channel/session.go` 1, `secure/sigma/protocol.go` 1
  (Heuristik — der Compiler ist nach dem Unexport die Zählung).

### 1.4 SessionIntervals (#173)

- [M] Ein Typ für beide Rollen: `interface SessionIntervals` `protocol/src/session/SessionIntervals.ts:11-34`;
  Auflösung gegen Defaults `:36-42`; Defaults 500 ms / 300 ms / 4 s `:45-49`;
  `SessionParameters extends SessionIntervals` `session/SessionParameters.ts:25`.
- [M] `maxActiveThreshold = Millis(65535)` `:63`; `maxAdvertisedInterval = Hours.one` `:57` gilt nur für die
  DNS-SD-Anzeige (Kommentar `:51-56`).
- [M] Prüfung: `assertActiveThreshold` `session/SessionManager.ts:63-69` wirft `ImplementationError` über 65535 ms;
  aufgerufen im Konstruktor `:305` und im Setter `:454-456`. SII/SAI bewusst unbegrenzt (`session/SessionManager.ts:59-62`).
  Die bestehenden Go-Kommentare nennen „:58-67 … setter :368-377" (`node/sessions.go`) bzw. „SessionManager.ts:58-68"
  (`controller/sessions.go`) — auf die Zeilen hier umstellen.
- Go-eigen (kein Mirror, so benennen): negativ, nicht ganze Millisekunden, über uint32.
- Ort [D]: `secure/sessionparams` (besteht, security-and-storage, von `controller`, `node`, `bridge`, `mdns`-Nutzern
  erreichbar; hält schon `Parameters`). Typ `sessionparams.Intervals`, `Validate() error` (ein `errors.Join` der
  Feldfehler), `Resolved()`, `Apply(*Parameters)`. `node.SessionIntervals`, `controller.SessionIntervals`,
  `bridge.SessionIntervals` werden Aliase.

### 1.5 Resolver (#172)

- [M] Eine Funktion: `IpServiceResolution(service, abort, ipv4)` `general/src/net/dns-sd/IpServiceResolution.ts:26-134`
  — SRV-Abfrage über `solicitor.discover` `:121-122`, A/AAAA je SRV-Ziel ohne Adresse `:53-60`, fertig bei der
  ersten **neuen** Adresse `:87-97`.
- [M] Zeitplan `DnssdSolicitor.DefaultRetries` `general/src/net/dns-sd/DnssdSolicitor.ts:95-100`: 1 s, Jitter 0,2,
  Faktor 2, Maximum 1 h.
- `client/discovery/operational.go` zitiert „0ceb202d …:26-134" — Zeilenbereich gilt auch am Pin; Pin umstellen.
- [U] Ob `client/discovery.Names` beim `node.Start` ohne den übrigen Client-Stack gebaut werden kann (ADR 0032
  Punkt 6: Stack „on demand") — nicht gelesen; B1 klärt es als erstes und meldet, wenn nicht.
- [U] matter.js' Wiederaufnahme früherer Subscriptions (`SubscriptionsServer.ts:298-309` laut ADR 0032) am Pin
  nicht neu gelesen.

### 1.6 Träger je Session (#159)

- [M] `enum ChannelType { UDP="udp", BLE="ble", TCP="tcp" }` `general/src/net/Channel.ts:13-17`;
  `interface Channel<T>` mit `maxPayloadSize`, `isReliable`, `supportsLargeMessages`, `name`, `type` `:24-43`.
- [M] Adresse trägt den Typ: `ServerAddressUdp`/`Tcp` `general/src/net/ServerAddress.ts:52`, `:55`, BLE `:58`,
  Union `:62`.
- [M] Die Session hält ihren Kanal: `#channel?: MessageChannel` `session/Session.ts:50`, `get channel` `:361`,
  `usesMrp = supportsMRP && !channel.isReliable` `:368-369`, `supportsLargeMessages` `:372-373`;
  `MessageChannel.type` `protocol/src/protocol/MessageChannel.ts:74`, `transportChannel` `:145`.
  Also: der Träger ist eine Eigenschaft der Session, nie des Managers (Go heute: `m.reliable`,
  `client/exchange/channel.go:172-181`).

### 1.7 Commissioning-Ereignisse (#131)

- [M] AddNOC setzt die Fabric der PASE-Session **im Server**, über den Kontext:
  `node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:277-284` (`session.fabric = fabric`).
  Go: die Bridge liest dafür die `core.NOCResponse` (`bridge/receive_dispatch.go:1449-1451`).
- [M] CommissioningComplete: `GeneralCommissioningServer.ts:219-255` ruft `failsafeContext.completeCommission()` `:255`;
  dort `commissioned.emit()` `protocol/src/common/FailsafeContext.ts:152` (Observable `:51`, `:110-111`) und
  `closePaseSession` `:157` (`:191-196`). Go: die Bridge liest `core.CommissioningCompleteResponse`
  (`bridge/pase_close.go:184-185`).
- [M] ConfigurationVersion: `BasicInformationServer.ts:122-135`.
- Bestehende Mirrors-Kommentare an den Go-Stellen wandern unverändert mit dem Code.

### 1.8 E8 — Bestand (Messung, keine Referenz)

- `ls cluster/wire/*.go | grep -v _test` → 13 Dateien, 4949 Zeilen mit Tests. Ein generiertes Paket besteht für
  jede davon mit Cluster-Bezug: `onoff`, `levelcontrol`, `doorlock`, `fancontrol`, `closurecontrol`,
  `operationalstate`, `laundrywashermode` (ModeBase), `administratorcommissioning`
  (`for c in …; do test -d cluster/spec/$c; done`); GenericSwitch-Aliase zeigen schon auf `swdef`.
  Ohne Gegenstück: `appcodec.go`, `events.go`, `field_bounds.go`, `doc.go`.
- Nutzung exportierter `wire`-Symbole außerhalb des Pakets (Heuristik: je Symbol `grep -lw "wire\.<Sym>"` über die
  Dateien, die `cluster/wire` importieren; [U] — B2 ersetzt sie im ersten Commit durch `gopls`/Compiler):
  onoff 11/11 ungenutzt, operationalstate 7/8, modebase 9/11, levelcontrol 10/18, closurecontrol 14/47,
  doorlock 3/15 (+11 nur Tests), genericswitch 4/8, admincommissioning 3/17.
- In `cluster/wire` liegen zwei Nicht-Codecs: der Server `AdministratorCommissioning` (`admincommissioning.go:195`,
  792 Zeilen) und die `GenericSwitch*Source`-Ports (`genericswitch.go:30-70`).
- `bridge/fields_reader.go:683-723`: 13 `core`-/`wire`-Fälle vor `spec.ResponsePayload`; dazu
  `bridge/reply.go:1278-1338` (Encode-Switch) und die Groups-/Scenes-/Groupcast-Reader.
- `script/clustergen/clusters.go:203-207` `definitionOnly` = AccessControl, OperationalCredentials,
  GroupKeyManagement; `bridge/fields_definition.go` `handWrittenServers` spiegelt das.
- Entscheidung 168 (`by_design.md` `BD-Matter-LevelControl-LenientDecoders`): die Rohdecoder
  `wire.DecodeMoveToLevel`/`DecodeStep` lesen ein fehlendes TransitionTime als null, wie der Definitionspfad
  (`requestFallbacks`). [U] Ob „E8 kehrt 168 um" nur die Rohdecoder oder auch die Nachsicht meint → O4.
- [U] Ob jeder Hand-Reader (GeneralCommissioning, Groups, Scenes, Groupcast, OpenCommissioningWindow, die drei
  Sicherheitscluster) mit seinen Status über Definition + `script/clustergen/relaxed.go` abbildbar ist — nicht gelesen.

## 2. Schnitt: 6 Briefs, 4 Wellen

Jeder parallele Agent in eigenem Worktree; Integration lokal auf den Wellen-Branch; Bruch außerhalb der eigenen
Pfade: minimal heilen und im Report listen. Alle Opus. Vorarbeit **V (Sonnet)**: `read-consumers-pr-a2.md` — Grep der
vier Konsumenten (Commit je Repo) nach `cluster/wire.*`, `bridge.PaseHandler|CaseHandler`, `mrp.EncodeStatusReport|SCStatus*`,
`exchange.StatusReport|DecodeStatusReport|AttachChannel|NewUnsecuredSession|Session.Addr|SetAddr`, `bdx.StatusReport`,
`handshake.PASE|CASE`, `mdns.OperationalResolver`, `Header.Marshal`, `modebase.*Min|*Max`, `modeselect.DescriptionMaxBytes`,
Re-Exporte von `pump`/`alarm`/`fan`, `core.ProductAppearanceStruct|KeySetWriteRequest|*Response`, `*.SessionIntervals`.

| Welle | Brief | Pfade (exklusiv) | hängt ab von |
| --- | --- | --- | --- |
| 0 | **B0 Fundament** | ganzer Baum (allein) | — |
| 1 | **B1 E18 Geräteseite** | `bridge/**` ohne `fields_*.go`, `reply.go`, `application_values.go`; `bdx/**`, `mdns/**`, `node/sessions.go`, `node/security.go`, `node/config.go` | B0 |
| 1 | **B2 E8 Anwendungscluster** | `cluster/**` ohne `cluster/core/**`; `cluster/wire/**`; `bridge/fields_definition.go`, `bridge/fields_reader.go`, `bridge/reply.go`, `bridge/application_values.go`; `script/clustergen/**` | B0 |
| 1 | **B3 E18 Client-Stack** | `client/**`, `controller/**`, `fabrictest/**`, `bridge/bridgetest/commissioner.go` | B0 |
| 2 | **B4 E8 `core` + #131** | `cluster/core/**`, `contract/**`, `bridge/fields_reader*.go`, `bridge/reply.go`, `bridge/pase_close.go`, `bridge/receive.go`, `bridge/receive_dispatch.go`, `endpoint/materialize.go`, `node/root.go` | B1, B2 integriert |
| 3 | **B5 Abschluss** | ADRs, `notes/parity/**`, `CHANGELOG.md`, `docs/**`, Ratschen | alles |

Warum A7 vor E18: `HandshakeReply`, der Träger, `ExchangeKey` und jede Session-Signatur aus E18 tragen diese IDs;
sonst brechen dieselben Signaturen zweimal. Warum #174 in B0: der Unexport von `Marshal` trifft `bridge/reply.go`
(B2) und `client/exchange` (B3) — nur allein konfliktfrei.

### B0 Fundament (A7, gemeinsame Typen, #174)

Lesen: §1.1–1.4; `datatype/`, `script/archcheck/layers.json`, `transport/message/{message,packet}.go`,
`transport/mrp/{ack,status_report}.go`, `secure/sessionparams/sessionparams.go`, dann was der Compiler nennt.

1. `datatype/transport.go`: `SessionID`, `ExchangeID`, `MessageCounter`, `UnsecuredSessionID` (Ort nach O1);
   Paket-Doc: über matter.js hinaus, mit den Markerzeilen aus §1.2. `datatype_parity_matterjs_test.go`: Breiten
   gegen §1.2. `tlv` bleibt roh.
2. Durchziehen: `message.Header.SessionID/MessageCounter`, `ProtocolHeader.ExchangeID/AckCounter`, `mrp.ExchangeKey`,
   `secure/**`, `im/subscription`, `bridge`, `client/**`, `cluster/core` (Session-Parameter), `node`. Konvertierung nur
   an der Drahtgrenze (binary/TLV, Sigma-/PBKDF-Felder). WebRTC-Falle aus §1.2 beachten. Mehrere Commits nach Schicht.
3. `transport/mrp`: `StatusReport{General GeneralStatusCode; ProtocolID uint16; VendorID datatype.VendorID; Protocol uint16; Data []byte}`,
   `Encode()`, `DecodeStatusReport([]byte) (StatusReport, bool)`, `GeneralStatusCode` (18 Werte), `SecureChannelStatusCode`
   (6 Werte), typisierter `SCOpcode`, `HandshakeReply{Opcode SCOpcode; Payload []byte}` (Nullwert = keine Antwort) —
   **additiv**; alte Namen bleiben bis B1/B3 fertig sind. Parity-Test `protocolstatusmessage_parity_matterjs_test.go`
   (Layout, Vendor-Shift, leere Protokolldaten nicht kodiert) aus §1.1; der Fuzz-Test
   `client/exchange/fuzz_status_report_test.go` bekommt ein Gegenstück in `transport/mrp`.
4. `sessionparams.Intervals` mit `Validate`/`Resolved`/`Apply` (§1.4), additiv; Parity-Test (Defaults, 65535-Grenze,
   SII/SAI unbegrenzt in matter.js / Go-eigene Grenzen getrennt benannt).
5. #174: `Header.Marshal`/`ProtocolHeader.Marshal` unexportiert; jeder Sender über `MarshalPacket`/`MarshalPayload`,
   Fehler behandelt (nicht verschluckt); AAD-Fallback (`Header.AAD`) bleibt intern und byte-gleich. Zitate in
   `packet.go` auf §1.3. Test: jede der drei Weigerungen an mindestens einem Produktionssender.

Guards: `make ci`, `make ci-net`, `make race` voll (B0 ist die Basis aller anderen). CHANGELOG: Breaking je Schritt.

### B1 E18 Geräteseite (#132 Gerät, #122, #173, #172)

Lesen: §1.1, 1.4, 1.5; ADR 0032; `bridge/securechannel.go:50-135`, `:1310-1460`, `:2740-2900`, `bridge/handlers.go`
(`PaseAdapter`, `CaseAdapter`), `bridge/case_initiator.go:60-140`, `bdx/errors.go`, `mdns/operational_resolver.go`,
`client/discovery/operational.go` (nur lesen), `node/sessions.go`, `node/security.go:720-732`, `:1604-1616`.

1. StatusReport: `bridge`, `bdx` auf `mrp.StatusReport`; `decodeStatusReport`, `scStatusProtocolCloseSession`,
   `bdx.EncodeStatusReport/DecodeStatusReport/StatusReport` entfallen (BDX: `Data` nie kodiert, §1.1).
2. `PaseHandler`/`CaseHandler` geben `(mrp.HandshakeReply, error)`; `handlePase`/`handleCase` ohne `handler any`,
   wenn es dabei entfällt.
3. `bridge.SessionIntervals`, `node.SessionIntervals` = Alias auf `sessionparams.Intervals`; die zwei Validierungen weg.
4. Resolver: `mdns.OperationalResolver` samt Retry-Schleife entfällt; `node` hängt `client/discovery` über
   `AttachOperationalResolver` ein; `bridge` importiert kein `client/` (Test: `go list -deps ./bridge | grep client/`
   leer — als archcheck-Regel `forbidden`, wenn noch keine besteht). Die Resolver-Tests wandern als Fälle nach
   `client/discovery` oder werden gegen den Port gefahren; `fabrictest/device.go:270` bleibt (B3-Pfad, nur melden).
5. Am Ende: die alten `mrp`-Namen (`EncodeStatusReport`, `SCStatus*` als bare `uint16`) löschen, **wenn** B3 integriert
   ist — sonst an B5 melden.

Guards: `go build ./... && go vet ./...`, `go test -race -count=1` der berührten Pakete; voller Lauf nach Integration.

### B2 E8 Anwendungscluster und `cluster/wire` (#88, #96, #100, #176)

Lesen: §1.8; ADR 0013 (`:133-175`, Migrationsliste), ADR 0033 (Decision); die Fundstellen der Befunde 88, 96, 100,
176; `cluster/spec/codec.go:432-438`; `script/clustergen/relaxed.go`.

1. Inventar-Commit (`notes/review/read-wire-inventory.md`): je exportiertem `wire`-Symbol generiertes Gegenstück und
   Nutzer (Compiler/`gopls`, nicht grep).
2. `cluster/wire`: IDs, Enums, Request-/Response-Structs und Rohdecoder mit Gegenstück entfallen; es bleiben
   `appcodec.go`, `events.go`, `field_bounds.go` soweit noch gebraucht. `GenericSwitch*Source` → `cluster/switch`.
   `admincommissioning.go` fasst B2 nicht an (B4, O5).
3. Server nehmen nur den generierten Request über `specserver.RequestOf`: `levelcontrol` (`moveToLevelRequestFrom`
   und Geschwister, `generatedValue`), `cover` (`extractPercent100ths`), `light` (`requestOf`/`tagMap`), `lock`, `fan`,
   `closure`, `opstate`, `modebase`, `thermo`, `valve`. Tag-Map-, `[]byte`-, `map[string]any`- und Skalar-Formen weg.
   LevelControl-Nachsicht nach O4. `bridge/fields_reader.go`: der Hand-Fall 0x0008 und die `wire.*`-Response-Fälle weg.
4. Responses tragen ihre ID: `OperationalCommandResponse`, `ChangeToModeResponse` sind die generierten Typen.
5. #100: Zweitnamen in `pump`, `alarm`, `fan` (und was das Inventar sonst findet) löschen; Heimat ist `cluster/spec/<x>`.
6. #176: `modebase` (`SupportedModesMin/Max`, `LabelMaxBytes`, `ModeTagsMin/Max`), `modeselect.DescriptionMaxBytes`,
   `light` (`max*Field`) aus der Definition ableiten wie `modeTagBounds`; trägt die Definition eine Grenze nicht
   zugreifbar, wird `clustergen` erweitert (generieren, nie von Hand nachtragen). Exportierte Limits entfallen.
   Test: MicrowaveOvenMode nimmt 0 Tags an (Grenze aus dem Snapshot, nicht aus dieser Notiz).

Parity: jede betroffene `*parity_matterjs_test.go` zieht auf die generierten Typen; die Tests der Rohdecoder
(`TestRawDecodersRefuseWhatTheGeneratedOnesRefuse` u. a.) werden Fälle des Definitionspfads, keiner entfällt ersatzlos.
`by_design`: `BD-Matter-LevelControl-LenientDecoders` (Rohdecoder-Satz), ADR-0013-Zeilen an B5 melden.

### B3 E18 Client-Stack (#132 Client, #159)

Lesen: §1.1, 1.6; `client/exchange/{channel,errors,manager,session}.go`, `client/handshake/{messenger,server,case,pase}.go`,
`client/peer/connection.go:1603`, `controller/tcp.go:122`, `controller/ble/channel.go:595-637`.

1. StatusReport: `exchange.StatusReport`/`DecodeStatusReport`, `statusCloseSession` entfallen zugunsten `mrp`;
   `handshake.sendStatus/checkStatus` typisiert; `CASEServer.sendAnswer` nimmt `mrp.HandshakeReply`.
2. Träger (Form nach O3) [D]: ein vergleichbarer Werttyp `Route` — Transport, Adresse, Kanal-Kennung — statt
   `*net.UDPAddr`-Identität. Bedingungen: (a) eine wertgleiche UDP-Adresse wählt nie einen Kanal, (b) `Session.Transport()`
   liest die Route der Session, kein Manager-Flag, (c) BLE ohne `"ble-"`-Zone, (d) `AttachChannel` gibt die Route zurück,
   `NewUnsecuredSession`, `SecureSessionConfig`, `handshake.PASE/CASE`, `AddressOverride` nehmen sie, (e) `Channel`
   nennt seinen Transport selbst. Parity-Tests `messagechannel_*`, `tcp_session_binding_parity_matterjs_test.go`
   erweitern: Test für (a), der heute fehlschlägt.
3. `controller.SessionIntervals` = Alias; `controller/sessions.go` verliert Validierung und `apply`.

### B4 E8 `core`, Sicherheitscluster, Commissioning-Ereignisse (#121, #123, #136, #131)

Lesen: §1.7, 1.8; Fundstellen 121, 123, 131, 136; `bridge/fields_reader*.go`, `bridge/reply.go:1270-1340`,
`cluster/core/general_commissioning.go:372-560`, `operational_credentials.go:225-270`, `:780-820`;
`by_design` `BD-Matter-Commissioning-HandDecoders`, `BD-Matter-AdminCommissioning-OpenWindowParams`.

1. #121: jede `core`-Response implementiert `spec.ResponsePayload` (oder ist der generierte Typ);
   `rewriteInvokeResponseCommand` und der Encode-Switch schrumpfen auf den Interface-Fall.
2. #136: `KeySetWrite` nimmt nur `gkmdef.KeySetWriteRequest`; `core.KeySetWriteRequest` und `keySetWriteFields` weg;
   die Null-Regel (`GroupKeyManagementServer.ts:335-337`, `:351-353` — bestehendes Zitat, mitnehmen) bleibt getestet.
3. #123: `ProductAppearance` ist `*basicinformation.ProductAppearanceStruct`, nil = nicht serviert;
   `PrimaryColorAbsent` weg; Test `{Other, Black}` wird serviert.
4. Hand-Reader nach O6: Inventar zuerst (Reader → Definition + Relaxation abbildbar? Status je Fehlform), dann
   migrieren, was abbildbar ist; Nicht-Abbildbares **melden, nicht erzwingen**.
5. `AdministratorCommissioning` nach O5.
6. #131: Capabilities in `contract` [D] statt Assertions auf `*core.X`: (i) Fail-Safe-Sitzungen (`closed []datatype.SessionID`,
   Versuchszähler), (ii) Commissioned / Fenster offen, (iii) ConfigurationVersion erhöhen, (iv) Session-Fabric bei
   AddNOC und PASE-Schluss bei CommissioningComplete als Aufruf **aus dem Server** über den Request-Kontext
   (§1.7), nicht über das Lesen der Response. `wireAdminEntryEvents` (Server ↔ Server) wandert nach `cluster/core`
   oder `node`. Ein Host-eigener GeneralCommissioning-Server erfüllt dieselbe Capability; `Bridge.FailSafeExpired`
   als Zweitweg entfällt, wenn die Capability ihn deckt.

Guards wie B1, dazu `make surface` (Komposition/FeatureMap dürfen sich nicht bewegen; bewegt sich etwas: melden).

### B5 Abschluss

1. **ADR 0034** (Folge zu 0032): ein StatusReport, eine `HandshakeReply`, ein `Intervals`, ein Resolver, ein Träger,
   ein prüfender Encoder, typisierte Transport-IDs; Abschnitt „Better than the others, than before, the right cut";
   was für die eine Session-Schicht bleibt (zwei Session-ID-Räume, `bridge/case_initiator.go`, `connRoute`).
   Referenzsätze nur aus §1. ADR 0032 (Verweis), ADR 0019 Konsequenz 1 (Verweis), `docs/adr/README.md`.
2. **ADR 0013**: Amendment — „What stays" Absatz 2 aufgehoben, Migrationsliste Zeile für Zeile auf den Endstand,
   `definitionOnly` nach O6; nennt die Umkehr von Entscheidung 168 (nach O4).
3. `by_design.md`: Ahead-Zeile A7 (Marker `Session.ts:269-270`, `MessageExchange.ts:294`, `MessageCodec.ts:39/44/58/63`;
   Form wie `script/aheadcheck/register.go` sie verlangt), Zeile „two stacks, one path" nachziehen, E8-Einträge
   (Hand-Decoder, OpenWindowParams, LenientDecoders). Findings: `SCOpcodePakeFinished`, was B4 nicht abbilden konnte.
4. CHANGELOG `[Unreleased]` ordnen (ein Breaking-Block je Entscheidung, Migration aus `read-consumers-pr-a2.md`);
   `docs/`-Seiten mit geänderten Signaturen; `README.md` §API stability falls Pakete entfallen.
5. Ratschen (`cover-check`, `reachability`, citecheck, `apidiff`, testparity, `surface`), dann `make ci`, `make ci-net`,
   `make race` mit Summary-Log. Danach Opus-Review und die Fable-Reads aus §3; erst dann PR A.

## 3. Sicherheitspfade — Fable-Read vor dem Merge

| Brief | Datei / Funktion | Frage |
| --- | --- | --- |
| B0 | `secure/operational/manager.go` `openFromSigma`, `openFromPase`; `secure/operational/seam.go:29-57` | lokale und Peer-`SessionID` nach dem Typisieren an derselben Stelle wie vorher |
| B0 | `secure/channel/session.go` (Header-Stempel, AAD), `secure/channel/group.go`, `groups/sender.go`, `secure/sigma/protocol.go` (der eine `Marshal`-Aufrufer) | AAD byte-gleich; ein Encoder-Fehler lässt keinen Zähler verbraucht und kein Paket halb gesendet zurück |
| B0 | `transport/message/packet.go` | Weigerungen = §1.3, nichts darüber hinaus als Mirror ausgegeben |
| B1 | `bridge/securechannel.go` `handlePase`, `handleCase`, `handleSecureChannelStatusReport`; `bridge/handlers.go` `PaseAdapter.Process*`, `CaseAdapter.Process*` | Fehler → StatusReport-Abbildung unverändert; nur `Success`+`CloseSession` schließt (§1.1) |
| B1 | `bridge/case_initiator.go` `initiateCASE`, `node/security.go` Resolver-Verdrahtung | Adressreihenfolge und Abbruch des neuen Resolvers gegen §1.5 |
| B3 | `client/handshake/{case,pase,server,messenger}.go` `checkStatus`, `sendStatus`; `client/exchange/manager.go` `openSession`, `newInboundSession`, `NewSecureSession` | Session-Bindung an die Route; kein Wechsel des Trägers durch eine wertgleiche Adresse |
| B4 | `cluster/core/group_key_management.go` KeySetWrite; `operational_credentials.go` (AddNOC, UpdateNOC, CSR, AddTrustedRoot); `access_control.go`; jeder migrierte Reader | Status je Fehlform vor/nach; Null-Semantik |
| B4 | `bridge/pase_close.go`, `bridge/receive_dispatch.go` `adoptPASESessionOnAddNOC`, `bridge/receive.go:1310-1380`, die neuen `contract`-Capabilities | fail-closed, wenn ein Server die Capability nicht erfüllt; kein Fenster, in dem PASE-Administer offen bleibt |

`commissioning/` wird von keinem Brief geplant angefasst; meldet der Compiler es, gehört die Stelle in diese Tabelle.

## 4. Risiken und offene Entscheidungen (Owner, als Wizard)

- **O1 Ort der A7-Typen.** (a) **`datatype/`** — empfohlen: einziges Paket, das `contract` nennen darf; die
  Fail-Safe-Capability aus #131 trägt Session-IDs; eine Heimat für alle Matter-Bezeichner. Preis: `datatype` ist
  nicht mehr deckungsgleich mit matter.js' `datatype/` (Paket-Doc sagt es). (b) `transport/message` neben dem Header:
  näher am Draht, aber `contract` bleibt bei `uint16` — die Naht, die A7 schließen soll.
- **O2 `PeerSessionID` als eigener Typ?** (a) **Nein, ein `SessionID`** — empfohlen: der Draht hat ein Feld
  (`Header.SessionID`), jede Sigma-/PBKDF-Grenze bräuchte zwei Umwandlungen, und dort säße der Fehler dann. Die
  Vertauschung lokal/Peer bleibt möglich; sie wird durch benannte Config-Felder statt Positionsparameter entschärft.
  (b) Ja: der Compiler fängt die Vertauschung in `openFromSigma`, kostet Umwandlungen an jeder Handshake-Grenze.
- **O3 Träger (#159): Heimat und Umfang.** (a) **Rollenneutraler Werttyp unter `transport/`, in Teil 2 vom
  Client-Stack vollständig genutzt; `bridge` (`connRoute`) zieht mit der einen Session-Schicht nach** — empfohlen:
  dieselbe Begründung wie E18 selbst (sonst brechen die Client-Signaturen zweimal), ADR 0019 nennt die
  transportneutrale Abstraktion als Ziel. (b) Typ in `client/exchange`: kleiner, aber `bridge` kann ihn nie nennen.
  (c) Auch `bridge` jetzt umstellen: gehört zu E4/PR E, sprengt Teil 2.
- **O4 Entscheidung 168 „umkehren".** (a) **Nur die Rohdecoder entfallen; die Nachsicht (fehlendes TransitionTime/Rate =
  null) bleibt im einen Pfad** — empfohlen: E8 ist ein Vokabular-Schnitt, kein Verhaltenswechsel; der Eintrag bleibt
  eine verzeichnete Abweichung nach chip. (b) Streng wie matter.js (INVALID_COMMAND): Autorität 1, Eintrag entfällt;
  kein Mitschnitt eines Controllers, der das Feld weglässt, ist verzeichnet — das Risiko ist unbekannt, nicht null.
- **O5 `AdministratorCommissioning` aus `cluster/wire`.** (a) **Jetzt nach `cluster/core` (B4)** — empfohlen: ein Server
  ist kein Codec, K3 (#8, PR D) ändert seinen Konstruktor ohnehin, die Konsumenten migrieren einmal. (b) Erst mit
  PR D: `cluster/wire` schrumpft dann in Teil 2 nicht auf das, was E8 sagt.
- **O6 Wie weit „Migrationsliste abschließen" auf dem Sicherheitspfad.** (a) **Alle Requests über die Definition,
  auch AccessControl / OperationalCredentials / GroupKeyManagement und die Hand-Reader (GeneralCommissioning, Groups,
  Scenes, Groupcast, OpenCommissioningWindow), mit Relaxationen in `relaxed.go`** — empfohlen als Architektur (eine
  Form, `handWrittenServers` entfällt), mit Auflagen: B4 sequentiell, Inventar zuerst, Fable-Read, und vor dem PR ein
  `chiptool.yml`-Lauf der Familien ACL, ACE, OPCREDS, GRPKEY, CGEN, G, S, CADMIN. Machbarkeit je Reader ist [U].
  (b) Teil 2 nur #136 (KeySetWrite) und `ResponsePayload`; die übrigen Reader bleiben als benannte Ausnahmen in
  ADR 0013 („abgeschlossen" = jede Zeile hat ihr Endurteil). Weniger Risiko, zwei Formen bleiben genau dort,
  wo ADR 0013 sie am wenigsten wollte.

Risiken ohne Entscheidung: (1) B0 fasst den ganzen Baum an — nichts läuft parallel dazu. (2) #172: die Bridge
löst heute beim `Start` auf; steht der Client-Stack dann noch nicht, braucht `node` einen früh gebauten
`discovery.Names` (B1 meldet). (3) #131 ändert, wer die PASE-Session an die Fabric bindet — der Zeitpunkt relativ zur
Antwort darf sich nicht verschieben (heute nach der Response; matter.js vor dem Antworten, §1.7). (4) chip-tool: kein
Lauf nötig, solange `make surface` still bleibt — außer O6 (a). (5) Zitate mit alten Pins in berührten Dateien
bewegen die citecheck-Ratsche.

## 5. Nicht in Teil 2

- #168 (Review-Zeile 292: `Hooks` vs. `On*`) ist E20 → PR C; nicht zu verwechseln mit Owner-Entscheidung 168.
- E11/E21/E10/E7/E13/E3 und die vier Seam-Gruppen → PR B; E1 (Fassaden-Formen über den Alias hinaus), E20 → PR C;
  K3 (Fail-Safe-Probe Pflichtfeld) → PR D; E4 (`bridge`-Zerlegung, `connRoute`) → PR E.
- #90 (vierfach definierte globale Attribut-IDs, `cluster/globals.go`) — Pass-1-Fund neben E8; nur die
  `wire`-Aliase (`genericswitch.go:84-93`) fallen hier mit.
- #40 (typisierte Spec-Enums, `HasFeature(Feature)`), SubjectID, CaseAuthenticatedTag, FieldID, EntryIndex — nicht A7.
- Die eine Session-Schicht (ein ID-Raum, `case_initiator.go` weg) — ADR 0034 nennt sie als Rest, baut sie nicht.
- Grenzfälle: `schema/{writable,timed,invoke_privilege}.go` bleiben (ADR 0013 „What stays" Absatz 1 gilt weiter);
  `DeviceTypeList`/`BasicCommissioningInfo` behalten ihre Fixed-Width-Encoder (`BD-Matter-FixedWidthStructs`);
  `SCOpcodePakeFinished` nur ins Findings-Register; WebRTC-Session-IDs bleiben `uint16`.
