# Faktennotiz PR A Teil 2, Sicherheitspfade B4 und B5-Texte (Fable, 2026-12-06)

Gelesen an: go-fabric `39c399502` (Branch `typed-ids-and-seams`, Diff
`main...HEAD`), matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (HEAD des
Checkouts = Pin), connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20`.
Alles aus den Zeilen gelesen, nichts ausgeführt (kein Test, kein Guard). Die
Spezifikation wurde nicht gelesen. matter.js-Pfade relativ zu `packages/`.
Die migrierten Reader sind als Stichprobe gelesen (OperationalCredentials
ganz, Groupcast, Scenes, GKM); Groups und GeneralCommissioning nur über das
Inventar — dort „laut Inventar, nicht nachgelesen".

## Teil A — Sicherheitspfade B4

### A1 KeySetWrite — hält (ein low)

- Einzige Form ist `gkmdef.KeySetWriteRequest`
  (`cluster/core/group_key_management.go:1114-1143`); der entfallene Zweig
  `core.KeySetWriteRequest` hatte `start1Set=false` und stützte sich auf
  `EpochStartTime1 != 0`. Mit nur der generierten Form ist
  `start1Set = !Null`, die gekürzte Bedingung (`:1178`, `:1188`) ist
  gleichwertig: ein nicht-null Startwert ist immer `start1Set`.
- Null-Regel erhalten: null Key + nicht-null Startzeit (auch 0) →
  INVALID_COMMAND (`:1178-1180`, `:1188-1190`), wie matter.js
  `node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:335-337`,
  `:351-353` (Zeilen gelten am Pin `db91886c`; der Go-Kommentar `:1176-1177`
  nennt `db021da0`).
- **low:** `keySetWriteFields` nimmt nur den Wert (`:1115`,
  `fields.(gkmdef.KeySetWriteRequest)`), alle anderen Handler Wert oder
  Zeiger (`specserver.RequestOf`, `cluster/specserver/selfheld.go:258-269`;
  z. B. KeySetRead `:1425`). `CHANGELOG.md:85` sagt „by value or pointer".
  Szenario: ein Host ruft den Server mit `*gkmdef.KeySetWriteRequest` →
  INVALID_COMMAND (`:1323`). Vom Draht nicht erreichbar. Korrektur:
  `specserver.RequestOf[gkmdef.KeySetWriteRequest](fields)`.
- Nebenbefund, **nicht Teil des Diffs** (Zeilen `:1341-1355` unverändert):
  matter.js destrukturiert die Felder (`GroupKeyManagementServer.ts:294-303`)
  *vor* dem MAX_64BIT_TIME-Nullen (`:308-319`) und prüft danach die lokalen
  Kopien (`:321-353`); das Nullen wirkt nur auf das gespeicherte Objekt.
  Zwei Formen fallen deshalb auseinander: (a) `EpochStartTime0 = MAX` mit
  Key0 — matter.js nimmt an (`:321`, `:324`), Go INVALID_COMMAND (`:1341-1344`,
  `:1165`); (b) Key1 null + `EpochStartTime1 = MAX` — matter.js
  INVALID_COMMAND (`:335-337`), Go nimmt an (`:1345-1349`, `:1178`). Kein
  Eintrag in `by_design.md` oder im Findings-Register gefunden
  (`grep MAX_64BIT_TIME` ohne Treffer). Kandidat für das Findings-Register,
  nicht für diesen PR.
- Korrigiert durch `fact-pr-a-fixes-read.md` Punkt 3: in (a) passiert matter.js
  die Prüfungen und antwortet FAILURE, nichts gespeichert
  (`FabricGroups.ts:144-146`, `CommandInvokeResponse.ts:509-520`); umgesetzt als R7.

### A2 OperationalCredentials (AddNOC, UpdateNOC, CSR, AddTrustedRoot) — hält

- Die Converter (`cluster/core/opcreds_requests.go:30-96`) lesen Feld für
  Feld, was die Hand-Reader auf `main` lasen (`git show
  main:bridge/fields_reader.go:408-530`): ICAC abwesend oder leer = nil
  (`presentBytes`, `:23-28`; vorher `append(nil, empty...)`),
  `IsForUpdateNoc` abwesend = false (`:42`), VID-Verification behält
  „vorhanden, leer" (`:78-91`).
- Status je Fehlform: auf `main` lief für 0x003E schon
  `heldByDefinition` → `DecodeRequest` vor dem Hand-Reader
  (`main:bridge/fields_reader.go:69-73`, `:108ff`); heute derselbe
  `DecodeRequest` in `decodeByDefinition` (`bridge/fields_definition.go:26-49`).
  Falscher Go-Typ → `ok=false` → der Handler antwortet wie vorher.
- AddNOC → Session-Fabric: jetzt Aufruf aus dem Server
  (`cluster/core/operational_credentials.go:2595-2597`), nach allen
  Store-Schreibvorgängen und Hooks, direkt vor der OK-Antwort; kein
  Fehlerpfad dahinter. Spiegelt matter.js
  `node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:277-284`
  (`session.fabric = fabric` für PASE, `:281-284`). Vorher adoptierte die
  Bridge für *jede* `core.NOCResponse` OK auf 0x003E (auch UpdateNOC,
  `main: adoptPASESessionOnAddNOC`); UpdateNOC über PASE adoptierte dabei
  nur den schon gesetzten Index — kein Verhaltensunterschied gefunden.

### A3 AccessControl — hält

Der Diff ist reine Typisierung (`datatype.*`); die einzige Konversion ist
`datatype.FabricIndex(f)` in der Ladeschleife. ReviewFabricRestrictions
decodiert jetzt über die Definition statt als Tag-Map; der Server bedient
kein Kommando, der Pfad wird zuerst beantwortet (laut Inventar
`read-core-readers-inventory.md:104-108`, `im/invoke.go` nicht nachgelesen).

### A4 Migrierte Reader — hält (Stichprobe)

- Groupcast (`cluster/core/groupcast.go:1105-1150`): Key abwesend = nil,
  vorhanden = nicht-nil Kopie; `Endpoints`-Zeiger trägt `HasEndpoints` — wie
  `main:bridge/fields_reader_groupcast.go`.
- Scenes (`cluster/core/scenes_management.go:1345-1391`): RecallScene
  TransitionTime abwesend oder null = nil (`:1374-1377`), wie
  `main:bridge/fields_reader_scenes.go:93`.
- **AddScene ist nicht migriert** — siehe C2. Die Aussage „heute nimmt der
  Branch das Paar mit dem letzten Wert an" trifft an `39c399502` nicht zu.

### A5 `contract`-Capabilities, PASE-Schluss — hält (drei low)

- **Fail-safe-Ende:** `wireFailSafeExpiry` verlangt für jeden Server mit
  Cluster 0x0030 `contract.FailSafeServer`, sonst Fehler
  (`bridge/pase_close.go:108-121`); `AttachRootClusters` gibt ihn zurück,
  bevor `b.rootClusters` gesetzt und publiziert wird
  (`bridge/bridge.go:2320-2343`); `node` bricht ab (`node/node.go:449-451`).
  Fail-closed. Test: `bridge/root_failsafe_capability_test.go:55`. Vorher
  wurde nur `*core.GeneralCommissioning` verdrahtet, ein anderer Server
  still nicht.
- **AdminEntry-Ports:** beide Cluster vorhanden und einer ohne Capability →
  Fehler (`bridge/pase_close.go:149-173`); einer fehlt → nichts zu
  verbinden, wie vorher (`main:bridge/receive.go` `wireAdminEntryEvents`).
  Test: `bridge/admin_entry_events_test.go`.
- **CommissioningComplete:** der Server ruft `ClosePASESessions` in seinen
  Hooks nach `commissioned()` und vor der Antwort
  (`cluster/core/general_commissioning.go:1349-1376`; die Hooks laufen im
  Handler, `:1214-1215`). Reihenfolge wie matter.js
  `protocol/src/common/FailsafeContext.ts:152` (commissioned), `:157`
  (closePaseSession, `:191-196`), aufgerufen aus
  `node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:255`
  vor `:268`. Vorher schloss die Bridge nach dem Handler, ebenfalls vor der
  Antwort — kein neues Fenster.
- **Stempel:** eine Stelle, `bridge/receive_dispatch.go:812`, neben dem
  einzigen `WithInvokeSessionID` (`:797`); kein zweiter Invoke-Pfad setzt
  Session-Kontext ohne die Capability.
- **low 1 — nicht erzwingbar für einen Host-eigenen Server.** Ein
  GeneralCommissioning-Server des Hosts, der `FailSafeServer` erfüllt, aber
  bei CommissioningComplete `ClosePASESessions` nicht ruft, lässt die auf die
  Fabric adoptierte PASE-Session (implizites Administer) offen, bis sie
  abgeräumt wird; der Fail-safe ist dann entschärft, sein Closer läuft nicht
  mehr. Vorher schloss die Bridge für jeden Server, der
  `core.CommissioningCompleteResponse` OK antwortete. Für die eigenen Server
  kein Fenster. Die Form ist entschieden (Plan B4 Punkt 6 iv, matter.js-Form);
  es fehlt die Benennung als „silent" im Port-Katalog: `bridge/bridge.go:130-131`
  sagt „The bridge does all three by itself", was für den ersten Fall nicht
  mehr stimmt. Ersatztext: „The bridge does the last two by itself; the first
  is the server's call — a host's own GeneralCommissioning server that does
  not make it leaves the PASE session open after a completed commissioning
  (silent)." Gleiches gilt für AddNOC/`AdoptFabric` (dort nur
  Funktionsverlust, kein offenes Recht).
- **low 2 — Capability an jedem Kommando.** `CommissioningSession` steht im
  Kontext jedes Invoke jedes Clusters und Endpoints
  (`bridge/receive_dispatch.go:812`); `AdoptFabric` nimmt jeden Index ≠ 0 für
  eine PASE-Session an (`:1448-1466`, `secure/operational/manager.go:1658-1667`
  prüft nichts). Erreichbar nur für In-Prozess-Server (vertrauter Code), nicht
  vom Draht. Enger wäre: nur für Endpoint 0, Cluster 0x0030/0x003E stempeln.
- **low 3 — `CommissioningWindowServer` fehlt still.** `wireCommissioned`
  überspringt einen Server ohne die Capability (`bridge/receive.go:1345-1362`,
  Doc `contract/commissioning.go:74`): das Fenster bleibt nach
  CommissioningComplete bis zu seinem Timeout offen. Wie vorher (nur
  `*core.GeneralCommissioning` wurde verdrahtet); nicht fail-closed, aber
  dokumentiert.
- Unverifiziert: ob ein Root-Endpoint aus dem `Snapshotter` eigene
  Cluster-Server tragen kann, die nicht durch `AttachRootClusters` gehen
  (`bridge/bridge.go:1466-1468` publiziert nur `b.rootClusters`; die
  Assemblierung wurde nicht gelesen).

## Teil B — B5-Texte

### B1 ADR 0034 — hält (zwei Textkorrekturen low)

Jede Referenzangabe am Pin gelesen, alle treffen das genannte Konstrukt:
`ProtocolStatusMessage.ts:10-16`, `:39-48`, `:50-66`;
`SecureChannelStatusMessageSchema.ts:10-14`; `BdxStatusMessageSchema.ts:10-14`
(`false` = ohne Protokolldaten, `:14`); `secure-channel.ts:44-47`;
`SecureChannelProtocol.ts:67-70`; `SessionIntervals.ts:11-34`, `:45-49`, `:63`;
`SessionManager.ts:63-69`, `:59-62`; `IpService.ts:151-170`;
`IpServiceStatus.ts:152-155`; `Channel.ts:13-17`; `Session.ts:50`, `:361`;
`MessageChannel.ts:74`; `MessageCodec.ts:441-443`, `:452-454`, `:492-499`,
`:33`, `:39`, `:44`, `:58`, `:63`, `:226`/`:509`, `:276`/`:511`, `:467`/`:536`,
`:470`/`:541`; `Session.ts:269-270`; `MessageExchange.ts:294`;
`MessageCounter.ts:46`; `OperationalCredentialsServer.ts:277-284`;
`GeneralCommissioningServer.ts:219-255`; `FailsafeContext.ts:152`, `:157`;
`PeerConnection.ts:767-771`, `:913-919`. chip:
`UnsolicitedStatusHandler.cpp:52`, `PairingSession.h:196`, `Constants.h:65-68`,
`AddressResolve_DefaultImpl.cpp:201-214`, `ICDCheckInSender.cpp:106-111`.
Go: `isClose` prüft nur General- und Protokoll-Code
(`bridge/securechannel.go:2904-2906`), wie Entscheidung 1 sagt.

- Kosmetisch: `general.ts:7-60` → `:7-61`, `secure-channel.ts:65-84` →
  `:65-85` (schliessende Klammer).
- **Textkorrektur (low), Entscheidung 3 und „Than before":** „one intervals
  type where there were three" — `client/exchange.Intervals`
  (`client/exchange/mrp.go:46-55`, gleiche drei Felder, die MRP-Zeitwerte
  einer Sitzungsseite) besteht weiter. Ersatz in „What stays": „**The MRP
  timing value.** `client/exchange.Intervals` stays the timing value of one
  side of a session inside the client stack; `sessionparams.Intervals` is
  the one type a role is configured with."
- Unverifiziert: „matter.js's reader throws" bei einem Body unter 8 Bytes
  (`DataReader` nicht gelesen); „and nothing more" bei Entscheidung 6
  (`transport/message/packet.go` gehört zum B0-Read).

### B2 ADR 0013, Amendment 2026-12-06 — hält (eine Textkorrektur)

Modul-eigene Aussagen; die AdministratorCommissioning-Relaxation stimmt
(`AdministratorCommissioningServer.ts:37-43`, Discriminator `:92-97`).

- **Textkorrektur:** letzte Tabellenzeile, „every status unchanged (the ACL,
  ACE, OPCREDS, GRPKEY and GC families pin them)" — der Familienlauf auf
  diesem Branch steht noch aus (`notes/review/wave-plan.md:141-142`, Schritt
  3). Bis dahin: „(the ACL, ACE, OPCREDS, GRPKEY and GC families hold them;
  run for this wave before the pull request)", danach den Lauf nennen.
- Der AddScene-Satz folgt C2.

### B3 `by_design.md`

- **`BD-Matter-Datatype-TransportIDsTyped` (Abschnitt `:738-740`,
  Registerzeile `:246`) — hält.** Alle Zeilen wie in B1; „outside
  `datatype/` … brand only `Type.ts:68`, `Timestamp.ts:17`, `Duration.ts:22`"
  gemessen mit `grep -rn "Branded<" packages/*/src` (drei Treffer ausserhalb
  `datatype/`; andere Brand-Formen nicht gesucht). Die drei Markertexte sind
  Teilstrings ihrer Dateien. Hinweis: `"sessionId: number"` steht zweimal in
  `MessageCodec.ts` (`:39`, `:202`) — der Marker hält, solange eine der beiden
  bleibt.
- **`BD-Matter-TLVPermissive`, neuer Schluss (`:592-603`) — hält.** Wortgleich
  mit dem Ersatztext aus `fact-pr-a2-followup.md` Punkt 1; `TlvNumber.ts:124-131`,
  `:151-156`, `CommandInvokeResponse.ts:554-563`, `:529-535` neu gelesen.
  Textkorrektur low im geänderten Satz `:566-568`: nicht der generierte
  Decoder füllt das Feld, sondern die Bridge davor
  (`bridge/fields_definition.go:88-110` `withFallbacks`, Aufruf `:39`).
  Ersatz: „the bridge adds the omitted field as its fallback, null, before
  the generated LevelControl decoder runs".
- **`BD-Matter-LevelControl-LenientDecoders` (`:3961-4006`) — hält.**
  Geänderte Teile: `CommandInvokeResponse.ts:554-563` ✓; „the removed raw
  decoders answered INVALID_ACTION" ✓ (`main:cluster/wire/levelcontrol.go:214`).
  Unverändert, mitgelesen: `TlvObject.ts:205-251`, `:257-261`, `:236-249`,
  `:398-404`, `TlvOfModel.ts:267`, chip `LevelControlCluster.cpp:371`, `:517`
  gelten am Pin (der Eintrag nennt `db021da0`).
- **`BD-Matter-Commissioning-HandDecoders` (`:4032-4064`) — Textkorrektur.**
  „what matter.js answers to it was not read (unverified)" ist jetzt gelesen
  (C2). Ersatz für `:4049-4050` und die Retire-Klausel:

  > Through the definition such a pair is accepted with its last value, as
  > both references accept it: matter.js's struct decoder overwrites a field
  > it decodes twice (`packages/types/src/tlv/TlvObject.ts:229-233` at
  > `db91886c`; a repeat throws only for a tagged list, `:230-232`, `:393`),
  > and its server counts the members of the decoded pair, two for the
  > attribute id and one value
  > (`packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts:644-655`);
  > connectedhomeip's generated decoder assigns the member again
  > (`zzz_generated/app-common/clusters/ScenesManagement/Structs.ipp:48-66`
  > at `6170af84`; `src/app/data-model/StructDecodeIterator.cpp:24-56` checks
  > no repeat) and its validator counts the populated members
  > (`src/app/clusters/scenes-server/CodegenAttributeValuePairValidator.cpp:52-72`,
  > `:136`). The hand reader's INVALID_COMMAND for that pair is this module's
  > own, stricter than both. […] Retire when AddScene decodes through its
  > definition and the pair is accepted with its last value, as matter.js.

  Zitat `TlvObject.ts:215-217` (`:4060`, auch `bridge/fields_reader.go:107`):
  das Überspringen steht in `:218-219`, richtig ist `:215-220`.
- **`BD-Matter-AdminCommissioning-OpenWindowParams` (`:4007-4030`)** —
  unveränderter Satz mit gewandertem Zitat: `script/clustergen/relaxed.go:71-79`
  → `:94-101` (dort steht jetzt OperationalCredentials).
- **`BD-Matter-PeerPath-TwoStacksOnePath` (`:9623`) — hält.** Neu ist nur der
  Schlusssatz, modul-eigen; die Namen bestehen (`transport/mrp/protocol_status.go:75`,
  `:93`; `secure/sessionparams/intervals.go:19`; `bridge/case_initiator.go:70`;
  `transport/route/route.go:64`; `bridge/conn.go:46`). „one session-intervals
  type": Einschränkung wie in B1.
- **INVALID_COMMAND-Ersatztext** — eingesetzt, hält (siehe TLVPermissive).

## Teil C

### C1 Zitat `:59-62` (`plan-pr-a2.md:108`) — hält, ist `SessionManager.ts`

`protocol/src/session/SessionManager.ts:59-62` ist der Doc-Kommentar über
`assertActiveThreshold`; der Satz, dass SII und SAI uint32 sind und dort mit Absicht keine Grenze haben, steht in `:61`. Zweiter Beleg in der anderen Datei:
`SessionIntervals.ts:51-56` („accepted unbounded", `:53`) — das ist der
Kommentar zu `maxAdvertisedInterval`, den der Plan schon als `:51-56` führt.

Übernommen in den Branch, überall mit `SessionManager.ts` und richtig:
`secure/sessionparams/intervals.go:54`,
`secure/sessionparams/intervals_parity_matterjs_test.go:53`,
`docs/adr/0034-one-transport-seam.md:74` („unbounded there", Bezug
`session/SessionManager.ts` in `:73`). Nur die Notizen
`notes/review/plan-pr-a2.md:108` und `notes/review/wave-plan.md:138` lassen
die Datei offen. Andere `59-62`-Treffer meinen andere Dateien
(`PeerAddress.ts`, `SessionParameters.ts`, ein Testhelfer).

### C2 AddScene, derselbe Wert-Tag zweimal — Befund low (Divergenz, vorbestehend)

- **Branch heute:** unverändert INVALID_COMMAND. AddScene behält den
  Hand-Reader (`bridge/fields_reader.go:65-70`), der beide Vorkommen zählt
  (`bridge/fields_reader_scenes.go:99-109`); der Server lehnt
  `pair.Fields != 1` ab (`cluster/core/scenes_attributes.go:110-112`) und
  antwortet AddSceneResponse mit Status INVALID_COMMAND
  (`cluster/core/scenes_management.go:1148-1152`). Kein Test für die Form.
- **matter.js:** nimmt das Paar mit dem letzten Wert an. Das Request-Schema
  ist `TlvObject` aus dem Modell (`types/src/tlv/TlvOfModel.ts:248-270`,
  `node/src/node/integration/ProtocolService.ts:564`); dessen Decoder
  überschreibt ein doppeltes Feld (`types/src/tlv/TlvObject.ts:233`), nur eine
  Tagged List wirft (`:230-232`, `:393`). `#decodeValueFromAttributeValuePair`
  zählt die definierten Member des decodierten Objekts und verlangt 2
  (`ScenesManagementServer.ts:644-655`) — erfüllt.
- **chip:** nimmt es ebenfalls an. Der generierte Decoder weist das Member
  je Vorkommen neu zu (`Structs.ipp:48-66`), der Iterator prüft keine
  Wiederholung (`StructDecodeIterator.cpp:24-56`), `IsExactlyOneValuePopulated`
  zählt belegte Member (`CodegenAttributeValuePairValidator.cpp:52-72`,
  Aufruf `:136`, aus `SceneHandlerImpl.cpp:62`).
- **Urteil:** der Grund für den verbliebenen Hand-Reader ist eine Strenge,
  die keine Referenz hat. Spiegeln hiesse: AddScene über die Definition
  decodieren (Paar mit letztem Wert angenommen), Hand-Reader und
  `specserver.HandForm`-Pfad für Scenes entfallen, ein Paritätstest für die
  Form. Sonst bleibt der by_design-Eintrag mit dem Ersatztext aus B3 als
  Divergenz. Nur bei einem fehlgeformten Peer sichtbar.

## Falsche oder ungenaue Zitate

| Stelle | steht | richtig (am Pin) |
| --- | --- | --- |
| `notes/parity/by_design.md:4060`, `bridge/fields_reader.go:107` | `TlvObject.ts:215-217` | `:215-220` |
| `notes/parity/by_design.md:4025` | `script/clustergen/relaxed.go:71-79` | `:94-101` |
| `bridge/fields_definition.go:61-62` (nicht im Diff, ohne Pin) | `TlvObject.ts:233-245`, `:393-398` | `:236-249`, `:398-404` |
| `docs/adr/0034-one-transport-seam.md` Entscheidung 1 | `general.ts:7-60`, `secure-channel.ts:65-84` | `:7-61`, `:65-85` |
| `notes/review/plan-pr-a2.md:108`, `wave-plan.md:138` | `:59-62` ohne Datei | `session/SessionManager.ts:59-62` |
| `cluster/core/general_commissioning.go:1366-1373`, `bridge/pase_close.go:203-204`, `cluster/core/group_key_management.go:1176-1177` | Pin `b25ed960` bzw. `db021da0` | Zeilen gelten unverändert an `db91886c`; Pin kann mitgezogen werden |
