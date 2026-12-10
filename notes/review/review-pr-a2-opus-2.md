# Review PR A Teil 2 — Opus, Reviewer 2 (bridge, im, endpoint, contract, datatype, commissioning, store, cluster/core)

Branch `typed-ids-and-seams`, HEAD `39c399502`. Nur gelesen; keine Guard-Läufe (laut Brief grün auf `63d600d59`).
Keine Aussage unten über matter.js oder chip ist von mir an der Referenz geprüft: Stellen, an denen ein Befund
davon abhängt, sind als **Referenzfrage für Fable** markiert.

## 1. Gelesener Umfang

- Schnitt: `main...HEAD` umfasst auch PR A Teil 1 (bereits reviewt, `e549312de`). Gelesen habe ich vor allem
  `006aace37..HEAD` (Teil 2) und die Muster aus Teil 1 nur dort, wo Teil 2 auf ihnen aufsetzt.
- Notizen: `notes/review/plan-pr-a2.md` §2 (B0–B5), `notes/review/wave-plan.md` ab „Übergabe nach PR A Teil 2“,
  `notes/review/read-core-readers-inventory.md` vollständig.
- `contract/`: `commissioning.go` + Test (neu), `doc.go`, die Signaturänderungen (`accessing_fabric.go`,
  `change*.go`, `dataversion.go`, `fabric*.go`, `matter.go`); `script/archcheck/layers.json` (`only`-Regel für `contract`).
- `bridge/`: `pase_close.go` (ganz), `bridge.go` (Paketdoku :120–175, `AttachRootClusters` :2305–2345,
  `setPartsListProvider`), `receive_dispatch.go` :780–830 und :1430–1475 (`commissioningSession`),
  `receive.go` :1315–1360 (`wireCommissioned`, ConfigurationVersion), `securechannel.go` (Diff ganz;
  :2865–2960 StatusReport/CloseSession eingehend, :3004–3090 CloseSession ausgehend), `case_initiator.go`
  (Diff), `handlers.go` (Diff), `reply.go` (Diff Teil 2), `fields_reader.go` (ganz), `frame.go`,
  `session_map.go`, Diffs von `ackpump.go`, `outbound_reliable.go`, `conn.go`, `subscribe.go`.
  Gegenüberstellung mit `006aace37`: `adoptPASESessionOnAddNOC`, `wireCommissioned`, `encodeScenesResponse`,
  `encodeGroupKeySetStruct`.
- `cluster/core/`: `opcreds_requests.go`, `responses.go`, `administrator_commissioning.go` (per `diff` gegen
  `cluster/wire/admincommissioning.go` an `006aace37`: reiner Umzug, nur Präfix der Fehlertexte geändert),
  Diffs von `operational_credentials.go` (AddNOC-Ende :2560–2600, Sperren), `general_commissioning.go`
  (CommissioningComplete-Abschluss :1340–1385, ArmFailSafe/SetRegulatoryConfig-Konverter),
  `general_commissioning_tc.go`, `group_key_management.go` (KeySetWrite), `groupcast.go` :1093–1150,
  `scenes_management.go` (`scenesRequest`), `basic_information.go` (#123).
- `endpoint/materialize.go` (Teil 2), `im/subscription` (Teil 2, mechanisch), `datatype/transport.go`.
- Tests: `contract/commissioning_test.go`, `cluster/core/commissioning_session_test.go`,
  `bridge/root_failsafe_capability_test.go`, `bridge/admin_entry_events_test.go`,
  `bridge/pase_close_commissioning_complete_test.go`, `bridge/fabric_removed_sessions_test.go` :59–100,
  `bridge/fields_reader_core_test.go` (Testnamen), Commit `3a1896b03` (CloseSession).
- Mechanisch übersprungen nach dem ersten Muster: `uint8/uint16/uint32` → `datatype.*` in Signaturen, Maps,
  Konstanten; `(uint8, []byte, error)` → `mrp.HandshakeReply`; `EncodeStatusReport` → `secureChannelReport`;
  `Marshal()` → `packetBytes`/`payloadBytes`. `store/`, `commissioning/` und `endpoint/dispatcher.go` haben in
  Teil 2 keine Änderung außer Typen.

Geprüft und ohne Befund: die neuen `core`-Response-Encoder sind byte-gleich mit dem gelöschten Switch in
`bridge/reply.go`/`fields_reader_*.go` (GKM, Szenen, Groups — Feld für Feld verglichen);
`SceneStatusResponse.ResponseCommand` liefert die Request-ID, alle drei Konstruktoren setzen `Command`
(`scenes_management.go:1132`, `:1189`, `:1227`); `mrp.DecodeStatusReport` hat dieselbe Längengrenze (8 Byte) wie
das gelöschte `decodeStatusReport`; Sigma3-/Pake3-Erfolgsprüfung unverändert (Protokoll-ID ignoriert wie vorher);
der Initiator prüft weiterhin die volle Protokoll-ID (`case_initiator.go:492`, `onSecureChannel`);
`KeySetWrite`-Null-Regel ist nach dem Wegfall von `core.KeySetWriteRequest` äquivalent (die Bedingung
`|| EpochStartTime != 0` war nur für den Hand-Typ nötig); ICAC leer = keins (`opcreds_requests.go:22-28`),
VVS/VVSC leer-aber-vorhanden bleibt vorhanden (`:78-91`); `ProductAppearance` wird geklont (`clonePtr`) und
`{Other, Black}` jetzt serviert; `SetRegulatoryConfig`: CountryCode kommt jetzt echt an, die Definition hält ihn
auf genau 2 (`cluster/spec/generalcommissioning/definition_gen.go:226`, `DecodeStringIn(2, 2)`), also kein neuer
Draht-Ausgang; `AdoptFabric` läuft unter `nocMu`, nimmt aber nur `b.mu.RLock` und den Blatt-Lock von
`operational.Manager.AdoptFabricIndex` (`secure/operational/manager.go:1658-1667`) — dieselbe Lage wie der
`onFabricInstalled`-Hook davor.

## 2. Befunde

### M1 — medium — `bridge/receive_dispatch.go:812`, `:1448-1466`; `contract/commissioning.go:20-31`

**Aussage.** Die Session-Fähigkeit `contract.CommissioningSession` wird jedem Kommando jedes Clusters auf jedem
Endpoint in den Kontext gelegt, und `AdoptFabric(fabric)` nimmt einen beliebigen Fabric-Index. Vorher war die
Adoption an Cluster `0x003E` und eine `core.NOCResponse` mit Status OK und `FabricIndex != 0` gebunden
(`006aace37:bridge/receive_dispatch.go`, `adoptPASESessionOnAddNOC`). Die Autorität hat sich also von „die
Bridge entscheidet anhand der AddNOC-Antwort“ auf „jeder Server, der den Kontext sieht, darf die PASE-Session auf
jeden Fabric setzen und alle PASE-Sessions schließen“ verbreitert.

**Fehlerszenario.** Ein Host-Server (bridged Endpoint, beliebiger Cluster) ruft — aus Versehen, z. B. weil er den
Kontext an eine Hilfsfunktion weiterreicht, die für den Root-Server geschrieben ist — `AdoptFabric(2)` während eines
Kommandos über die PASE-Session. Die PASE-Session (implizites Administer) hat danach Fabric 2 als accessing fabric
und liest/schreibt fabric-scoped Daten von Fabric 2, ohne dass Fabric 2 in diesem Fail-Safe installiert wurde. Ein
zweiter Aufruf setzt eine bereits adoptierte Session auf einen anderen Fabric um. `ClosePASESessions()` aus einem
beliebigen Server beendet eine laufende Inbetriebnahme.

**Fix-Vorschlag.** Eins von beiden (oder beides): (a) `WithCommissioningSession` nur für Kommandos auf Endpoint 0
der Cluster `0x003E`/`0x0030` stempeln (der Dispatcher kennt den Pfad); (b) `commissioningSession.AdoptFabric`
verweigert, wenn die Session schon einen Fabric hat oder `fabric` nicht der Fabric ist, auf den der Fail-Safe
gerade umgestempelt wurde (der Server ruft `rearmFailSafeForFabric(idx)` unmittelbar vorher,
`operational_credentials.go:2574`). Test: ein Server auf Endpoint 1 ruft `AdoptFabric` → keine Wirkung.

### M2 — medium — `bridge/pase_close.go:108-121`, `bridge/receive.go:1345-1360`, `cluster/core/general_commissioning.go:1374-1376`

**Aussage.** Die drei Pflichten eines GeneralCommissioning-Servers zum Ende einer Inbetriebnahme sind unterschiedlich
abgesichert: der Fail-Safe-Closer ist fail-closed (`AttachRootClusters` verweigert einen Server ohne
`contract.FailSafeServer`), aber das Fensterende (`contract.CommissioningWindowServer`) und das Schließen der
PASE-Sessions nach erfolgreichem CommissioningComplete (`CommissioningSession.ClosePASESessions`, nur durch
Kooperation des Servers) sind fail-open. `wireCommissioned` prüft zudem keine Cluster-ID (anders als
`wireFailSafeExpiry` und die ConfigurationVersion-Suche `receive.go:1322`).

**Fehlerszenario.** Ein Host bringt einen eigenen GeneralCommissioning-Server mit, der `FailSafeServer`
implementiert (sonst kommt er nicht durch), aber weder `CommissioningWindowServer` noch den Aufruf von
`ClosePASESessions`. Nach CommissioningComplete ist der Fail-Safe entwaffnet (Closer läuft dort nie), die
PASE-Session behält das implizite Administer bis zum Reaper, und das Fenster bleibt bis zum Timeout offen
(der Kommentar in `general_commissioning.go:1356-1361` nennt genau das Risiko: „admit a second, unintended fabric“).
Keine Regression gegenüber `main` (dort griff beides nur für `*core.GeneralCommissioning`), aber der neue
Vertrag behauptet „a host's own server alike“ und hält das nur für ein Drittel.

**Fix-Vorschlag.** Eine Fähigkeit statt drei: `contract.FailSafeServer` um `SetOnCommissioned`/`SetIsCommissioningWindowOpen`
erweitern (oder `CommissioningWindowServer` bei vorhandenem GC ebenso verlangen) und den PASE-Schluss bei Complete
über einen von der Bridge verdrahteten Callback (`SetCommissioningCompleteCloser`) statt über den Kontext führen —
dann ist er ebenso prüfbar wie der Fail-Safe-Closer. Alternativ den Vertrag in `contract/commissioning.go` und
`AttachRootClusters`-Doku ehrlich als „kooperativ“ benennen. → Frage an den Owner (§4).

### L1 — low — `bridge/bridge.go:2320-2327`, `bridge/pase_close.go:108-121`

**Aussage.** „One that does not is an error, and nothing is attached“ stimmt nicht ganz: `wireFailSafeExpiry`
verdrahtet Closer und Tracker in den GC-Server, bevor `wireAdminEntryEvents` scheitern kann.

**Fehlerszenario.** `AttachRootClusters([gc, opcredsOhneHook, ac])` liefert einen Fehler, `rootClusters` bleibt leer,
aber `gc` trägt jetzt `b.failSafeSessionsClosed`/`b.trackFailSafeAttempt` dieser Bridge. Nutzt der Host denselben
`gc` anderswo (zweite Bridge im Test, Retry mit anderer Liste), schließt dessen Fail-Safe die PASE-Sessions der
ersten Bridge und zählt Fehlversuche dort.

**Fix-Vorschlag.** Erst beide Prüfungen (Typ-Assertions) ohne Seiteneffekt, dann verdrahten.

### L2 — low — `cluster/core/group_key_management.go:1115`

**Aussage.** `KeySetWrite` nimmt nur `gkmdef.KeySetWriteRequest` als Wert; alle anderen migrierten Reader in
`cluster/core` nehmen Wert oder Zeiger über `specserver.RequestOf` (Inventar: „only the generated type (value or
pointer, `specserver.RequestOf`)“).

**Fehlerszenario.** Ein Host ruft `MatterInvoke(ctx, 0x00, &gkmdef.KeySetWriteRequest{…})` → INVALID_COMMAND,
während `KeySetRead` mit Zeiger funktioniert.

**Fix-Vorschlag.** `specserver.RequestOf[gkmdef.KeySetWriteRequest](fields)`; ebenso
`general_commissioning_tc.go:152-158` auf `RequestOf` vereinheitlichen (dort von Hand nachgebaut, gleiche Wirkung).

### L3 — low — `contract/doc.go:11-12`, `CLAUDE.md:80`

**Aussage.** Beide sagen „stdlib only“ / „depends on nothing else in this module“; `contract` importiert jetzt
`datatype` (gewollt, `script/archcheck/layers.json:18`, ADR 0034). Die Paketdoku ist damit falsch, und
CLAUDE.md beschreibt die Regel veraltet.

**Fix-Vorschlag.** `contract/doc.go`: „imports the standard library and `datatype` only“ mit Verweis auf die
archcheck-Regel; CLAUDE.md-Satz gleichziehen.

### L4 — low — `bridge/bridge.go:148-154` (Paketdoku, Portliste)

**Aussage.** Der Eintrag „AttachRootClusters, then AttachAggregatorClusters“ nennt weder den neuen Fehler-Rückgabewert
noch die Fail-closed-Bedingungen (GC ohne `contract.FailSafeServer`, OpCreds/AccessControl ohne
`AdminEntrySource`/`AdminEntryReporter`); nur die SessionRegistry-Passage (:125-131) wurde nachgezogen. Der Brief
verlangt, dass die Paketdoku je Port sagt, was ein Auslassen kostet und ob es fail-closed ist.

**Fix-Vorschlag.** Den Eintrag um „returns an error and attaches nothing when …“ ergänzen.

### L5 — low — `notes/review/read-core-readers-inventory.md:96`, `:111-113`

**Aussage.** Das Inventar führt AddScene als „mappable, edge reported“ und zählt „35 mappable“; der Code behält für
AddScene den Hand-Reader (`bridge/fields_reader.go:57-70`, `cluster/core/scenes_management.go:1344-1346`), gerade
wegen der Doppel-Tag-Kante. Das Inventar ist als Messung an `caf892f23` datiert, wird aber im Code als Quelle zitiert.

**Fix-Vorschlag.** Eine Zeile „Entscheidung nach dem Inventar: AddScene bleibt hand-gelesen (Grund …)“ anhängen.

### L6 — low — Tests ignorieren den neuen Fehler von `AttachRootClusters`

`bridge/pase_close_failsafe_expiry_test.go:82`, `pase_close_rollback_test.go:82`, `pase_close_at_once_test.go:140`,
`pase_close_commissioning_complete_test.go:137`, `commissioning_attempt_limit_parity_matterjs_test.go:65`,
`host_without_facade_test.go:89`, `secure_harness_test.go:179` u. a. rufen `b.AttachRootClusters(...)` ohne den
Fehler zu prüfen. Heute harmlos (Kern-Server erfüllen die Ports); wird ein Fixture-Server später ersetzt, hängt der
Test still nichts an und prüft womöglich nichts mehr. Fix: ein Test-Helfer `mustAttachRoot(t, b, …)`.

## 3. Testlücken

1. **M1:** kein Test, dass ein Server außerhalb von OpCreds/Endpoint 0 die PASE-Session nicht umsetzen kann, und
   keiner, dass eine bereits adoptierte Session nicht auf einen zweiten Fabric wandert
   (`bridge/fabric_removed_sessions_test.go:89-96` prüft nur Session 0, CASE und PASE-Ja).
2. **„Vor der Antwort“ nicht gemessen:** `pase_close_commissioning_complete_test.go:168` behauptet „The close precedes
   the response“, prüft aber erst nach `b.dispatch(...)` — `dispatch` führt auch `im.AfterResponse` aus, bevor es
   zurückkehrt, also bestünde der Test auch, wenn der Schluss wieder nach der Antwort liefe. Ein Recorder, der beim
   Senden der InvokeResponse den Zustand der PASE-Session festhält, würde es messen.
3. `TestAttachRootClustersConnectsTheAdminEntry` (`admin_entry_events_test.go:63-98`) deckt nur die fehlende
   `AdminEntrySource`; der Zweig „AccessControl ohne `AdminEntryReporter`“ (`pase_close.go:167-170`) ist ungetestet,
   ebenso „nur einer der beiden Cluster vorhanden → kein Fehler“.
4. L1: kein Test, dass ein abgelehntes `AttachRootClusters` keinen Server verdrahtet hat
   (`root_failsafe_capability_test.go:58-63` prüft nur `len(b.rootClusters)`).
5. `wireCommissioned` mit einem Host-GC, der `CommissioningWindowServer` implementiert (die Fähigkeit ist neu; die
   vorhandenen Tests benutzen `*core.GeneralCommissioning`).
6. L2: kein Test für `KeySetWrite` mit Zeiger-Request.

## 4. Fragen an den Owner

1. **M2 — Form der GC-Fähigkeit.** Empfehlung: *eine* Fähigkeit `contract.FailSafeServer` (o. ä. umbenannt), die
   Closer, Tracker, Fensterende und den Complete-Closer trägt, von `AttachRootClusters` fail-closed geprüft —
   ein Host-Server erfüllt dann den ganzen Vertrag oder wird abgelehnt; der Kontextweg für „Complete schließt
   PASE“ entfällt. Alternative: drei Fähigkeiten wie jetzt, aber als kooperativ dokumentiert.
2. **M1 — Reichweite der Session-Fähigkeit.** Empfehlung: nur Endpoint 0 / Cluster 0x3E und 0x30 bekommen sie, und
   `AdoptFabric` prüft den Fail-Safe-Fabric (geringste Autorität, wie vorher die Antwortprüfung); Alternative:
   jedem Kommando, aber mit der Fabric-Prüfung.
3. AdminEntry-Ports in `bridge` (`AdminEntrySource`/`AdminEntryReporter`), Commissioning-Ports in `contract`:
   bewusst wegen `store.ACLEntry`. Soll `contract` eine eigene ACL-Eintragsform bekommen (stdlib + `datatype`), damit
   alle Root-Fähigkeiten an einem Ort stehen? Empfehlung: nein für diese Welle, als Folge-Issue erfassen.

## 5. by_design-Kandidaten

- **PASE-Schluss bei CommissioningComplete vor der Antwort, ohne CloseSession** (`pase_close.go` Kommentar zu
  `closePASESessionsOnCommissioningComplete`; vorher 100 ms nach der Antwort). Falls matter.js das so tut, ist es
  keine Divergenz; sonst Eintrag. **Referenzfrage für Fable:** wartet
  `GeneralCommissioningServer.ts` (zitiert `:255` vor `:268`) wirklich `completeCommission` inkl. PASE-Schluss ab,
  bevor die Antwort gebaut wird, und schließt `closePaseSession` ohne CloseSession?
- **AddNOC-Adoption im Handler, vor der Antwort** (vorher danach). **Referenzfrage für Fable:** setzt
  `OperationalCredentialsServer.addNoc` `session.fabric` vor dem Rückgabewert (Zitat im Kommentar
  `operational_credentials.go:2585-2594` ohne Zeilen/Pin)?
- **CloseSession unabhängig von Vendor-/Protokoll-ID** (`securechannel.go:2895-2903`, Commit `3a1896b03`).
  **Referenzfrage für Fable:** `SecureChannelProtocol.ts:67-70` @ db91886c und
  `UnsolicitedStatusHandler.cpp:52` @ 6170af84 lesen wirklich nur General- und Protokoll-Code?
- **ICAC „vorhanden, aber leer“ = kein ICAC** (`opcreds_requests.go:20-28`, aus dem alten Hand-Reader übernommen).
  **Referenzfrage für Fable:** was tut matter.js `addNoc` mit `icacValue` = leere Bytes?
- **AddScene: doppelter Wert-Tag → INVALID_COMMAND** (Hand-Reader bleibt). Bereits als offene Fable-Frage in
  `wave-plan.md` notiert; ohne Test.
- **KeySetWrite / SetTCAcknowledgements nehmen generierte Requests nicht einheitlich** — kein by_design, sondern
  L2 beheben.
