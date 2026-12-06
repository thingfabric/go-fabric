# Faktennotiz: Gegenlesung der Review-Fixes von PR A (Fable, 2026-12-06)

Gelesen an: go-fabric `c65cb2ce5` (`git show c65cb2ce5:<pfad>`, `git diff 7a07a1bfc c65cb2ce5`),
matter.js `db91886cb` (HEAD des Checkouts = Pin), connectedhomeip `6170af8461b` (HEAD = Pin).
Alles aus den Zeilen gelesen, **nichts ausgeführt** (kein Test, kein Guard). Die Spezifikation wurde nicht
gelesen. matter.js-Pfade relativ zu `packages/`. Liste: `report-pr-a-fixes.md` §„Liste für Fable zum Nachlesen".

## Zusammenfassung

| # | Punkt | Verdikt |
| --- | --- | --- |
| 1 | `general_commissioning.go` Completion nach `cmd_ok`, Zitate | hält |
| 2 | `bridge/pase_close.go` Zitate | hält |
| 3 | `group_key_management.go` Mirrors-Block | **Befund medium** (Referenzaussage falsch, Fall „Slot 0 am Sentinel") |
| 4 | `TestParityMatterJS_KeySetWriteChecksBeforeTheSentinel` | **Befund medium** (Teilfall a pinnt „accepted", matter.js antwortet FAILURE); Teilfälle b und Pointer halten |
| 5 | `TestParityMatterJS_AddSceneDuplicateValueTag` | hält |
| 6 | `by_design.md` (Closed-Zeile, TLVPermissive, `relaxed.go:94-101`, PeerPath) | hält |
| 7 | `fields_definition_decoders_test.go` | Textkorrektur (`ValidationError.ts:35-38` belegt den Satz nicht) |
| 8 | korrigierte Zitate (8 Dateien) | hält; `client/exchange/session.go:168-171` Textkorrektur (drei Zeilenangaben) |
| 9 | ADR 0034, ADR 0013 | ADR 0034 hält; ADR 0013 Textkorrektur als Folge von 3 |
| 10 | `contract/commissioning.go`, Paket-Doc `bridge/bridge.go` | hält (eine Ergänzung low: Wildcard) |
| V | Verhaltensurteil Sicherheitspfad (Reihenfolge, Stempel, `AdoptFabric`, R2) | hält; kein neues Fenster; zwei low |

## 1 `cluster/core/general_commissioning.go` — hält

- `MatterInvoke` ruft für CommissioningComplete `handleCommissioningComplete`, loggt `cmd_ok`/`cmd_err`
  und führt danach `completed()` aus, vor `return` (`general_commissioning.go:710-747`). `completed` ist
  nur bei Erfolg nicht nil (die Weigerungen und Fehler `:1292`, `:1301`, `:1325`, `:1332`, `:1342`, `:1354` geben `nil` zurück).
  `dispatchCmd` kennt das Kommando nicht mehr; einziger Aufrufer von `handleCommissioningComplete` ist `:721`.
- Reihenfolge in `completed` (`:1380-1409`): Host-Hook, `commissioned()` (Fensterende), `closePASE()`.
- Zitate am Pin: `protocol/src/common/FailsafeContext.ts:138-160` = `completeCommission` (`:138` Kopf, `:160`
  Ende); `:156-157` Schritt 4 mit `closePaseSession`; `:191-196` `closePaseSession` → `initiateForceClose`
  ohne `currentExchange`; `node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:255`
  `await failsafeContext.completeCommission()`, `:268` `return SuccessResponse`. Alle treffen.
- Hinweis (nicht im Diff, ohne Pin): `:1269-1270` nennt `GeneralCommissioningServer.ts:216-265`; die Methode
  steht am Pin `:218-269`.

## 2 `bridge/pase_close.go` — hält

`session/NodeSession.ts:450-453` (`initiateForceClose`, setzt `#isPeerLost`), `session/Session.ts:331-344`
(`initiateForceClose`), `NodeSession.ts:485-504` (`close`, `:503` `registeredSessions.delete`),
`Session.ts:336-342`, `:315-317`, `FailsafeContext.ts:191-196`, `:283` — alle am Pin bestätigt. Der Text zu
`closePASESessionsOnCommissioningComplete` (`pase_close.go:209-229`) stimmt mit dem Code: der Server ruft den
verdrahteten Closer, vor der Antwort.

## 3 und 4 KeySetWrite, MAX_64BIT_TIME — Befund medium

**Die Aussage „An EpochStartTime0 of MAX_64BIT_TIME with EpochKey0 is accepted" ist für matter.js falsch.**
Sie stammt aus meiner Notiz `fact-pr-a2-security-2.md` A1 („matter.js nimmt an (`:321`, `:324`)"); dort war
nur bis `:353` gelesen. Korrektur am Pin:

- `node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:294-303` liest die Felder in Lokale,
  `:308-319` nullt am **Objekt** `groupKeySet` Startzeit und Schlüssel des Slots, `:321-353` prüfen die
  Lokalen. Soweit stimmt der Go-Kommentar.
- Danach: `:360` `withoutMulticastPolicy(groupKeySet)` (das genullte Objekt), `:362-381` Zustand,
  `:384` `await fabric.groups.setFromGroupKeySet(keySet)`.
- `protocol/src/groups/FabricGroups.ts:144-146`: `if (epochKey0 === null) throw new MatterFlowError("EpochKey0 must be set")`.
  `MatterFlowError` ist kein `StatusResponseError` (`general/src/MatterError.ts:185`).
- `protocol/src/action/server/CommandInvokeResponse.ts:509-520`: `status = Status.Failure` (`:512`),
  Rollback der Transaktion (`:516`), `StatusResponseError.of(error)` ist `undefined` → „Unhandled error" (`:519-520`).
- **Ergebnis matter.js für Key0 + EpochStartTime0 = MAX:** die Prüfungen `:321`, `:324` passieren, das Kommando
  antwortet **FAILURE (0x01)**, nichts bleibt gespeichert. Dass der Rollback `state.groupKeySets` umfasst, ist
  aus `:516` gelesen, **nicht ausgeführt**.
- **Go an `c65cb2ce5`:** `validateKeySet` auf den Request-Werten passiert (`group_key_management.go:1346`),
  dann wird Slot 0 genullt (`:1351-1354`) und ein Key-Set **ohne Epoch-Key** gespeichert
  (`:1373-1384` `UpsertGroupKeySet`), Antwort SUCCESS. Folgen (gelesen): `groups.deriveKeySet` liefert
  „has no epoch key" (`groups/manager.go:393-420`), `loadFabric` loggt `groups.keyset.derive_failed` und
  überspringt das Set (`:329-334`); es zählt aber im Budget (`enforceKeySetBudget`) und steht in
  KeySetRead/KeySetReadAllIndices. Ein bestehendes Set gleicher ID wird so durch ein leeres ersetzt.
  Kein Schlüssel wird aus leerem Material abgeleitet (`deriveKeySet` überspringt `len(ek) == 0`) —
  keine Offenlegung, daher medium, nicht high.
- **Vor der Fix-Runde:** INVALID_COMMAND, nichts gespeichert. matter.js: FAILURE, nichts gespeichert. Die
  Fix-Runde hat den Fall also von „anderer Status" zu „anderes Ergebnis und gespeicherter Rest" bewegt.
- chip (nur diese Zeilen gelesen): `src/app/clusters/group-key-mgmt-server/GroupKeyManagementCluster.cpp:284-293`
  prüft null und 0, kein Sentinel; `:435-436` speichert Key 0 mit der Startzeit. Wie chips
  `GroupDataProvider` einen Start MAX behandelt, ist **unverifiziert**.
- **Szenario:** ein Administrator sendet KeySetWrite `{EpochKey0: 16 Byte, EpochStartTime0: 0xFFFFFFFFFFFFFFFF}`
  für eine bestehende Key-Set-ID → SUCCESS, das Set hat danach keinen Schlüssel, Gruppennachrichten dieses
  Sets werden nicht mehr entschlüsselt; matter.js lässt das alte Set stehen und antwortet FAILURE.
- **Was hält:** Teilfall b (Key1 null + EpochStartTime1 = MAX → INVALID_COMMAND, `:335-337`) ✓; der
  Pointer-Teilfall ✓ (`RequestOf`); der geänderte Test in `group_key_management_failure_test.go`
  (Slot 1 und 2 beide am Sentinel mit Schlüsseln → INVALID_COMMAND: `:342-349`, `MAX <= MAX`) ✓; Slot 1 allein
  am Sentinel mit Schlüssel → angenommen, Slot genullt ✓ (`:329`, `:312-315`). `:335-337`, `:351-353`
  am Pin ✓.
- **Urteil:** Lücke, keine gewollte Abweichung. Spiegeln heisst: nach den Prüfungen, wenn die Regel Slot 0
  deaktiviert, FAILURE und nichts speichern. Alternative mit `by_design`-Eintrag: INVALID_COMMAND wie vor der
  Runde (Begründung: matter.js' FAILURE ist ein unbehandelter interner Fehler, Kommentar `FabricGroups.ts:145`
  „checked before, but to make typing happy"). SUCCESS mit gespeichertem leerem Set hat keine Referenz.
  Die Wahl ist eine Owner-Entscheidung.
- **Ersatztext (bei Spiegelung)** für `group_key_management.go:1327-1335`, sinngemäss gleich im Testkommentar,
  `CHANGELOG.md:85` und ADR 0013 (`:332-335`):

  > … and the checks read the locals, as the request carried them (:321-353) — so the rule changes what is
  > stored, never what is checked. A null EpochKey1 with an EpochStartTime1 of MAX_64BIT_TIME is refused
  > (:335-337). An EpochStartTime0 of MAX_64BIT_TIME with EpochKey0 passes the checks (:321, :324) and then
  > fails: the key set it stores has no EpochKey0, the fabric's group manager throws
  > (packages/protocol/src/groups/FabricGroups.ts:144-146), and the invoke answers FAILURE with its
  > transaction rolled back (packages/protocol/src/action/server/CommandInvokeResponse.ts:509-520) — nothing
  > is stored.

  Teilfall a des Tests dann: Status FAILURE, und KeySetRead der ID danach NOT_FOUND (bzw. das alte Set).
  CHANGELOG: „an EpochStartTime0 of MAX_64BIT_TIME with its key is accepted" streichen bzw. durch
  „is FAILURE and stores nothing (it was INVALID_COMMAND)" ersetzen.

## 5 AddScene, doppelter Wert-Tag — hält

- Erwartung des Tests: Decode zu einem Paar mit dem letzten Wert, AddScene SUCCESS, ViewScene liefert 1.
- matter.js: `types/src/tlv/TlvObject.ts:229-233` (`:233` `result[name] = decoded`, Wurf nur bei
  `preserveDataOrdering` `:230-232`, gesetzt in `:393`); `ScenesManagementServer.ts:644-655` zählt die
  definierten Member, verlangt 2 (`:650`). ✓
- chip: `Structs.ipp:48-66` ist `AttributeValuePairStruct::DecodableType::Decode` (Namespace `:32`), weist je
  Vorkommen neu zu; `StructDecodeIterator.cpp:24-56` ohne Wiederholungsprüfung;
  `CodegenAttributeValuePairValidator.cpp:52-72` `IsExactlyOneValuePopulated`, Aufruf `:136`. ✓

## 6 `notes/parity/by_design.md` — hält

- **Closed-Zeile `BD-Matter-Commissioning-HandDecoders` (`:3960`):** `handReader`, `heldByDefinition`,
  `scenesFieldsReader`, `SplitHandForm` haben an `c65cb2ce5` keinen Treffer in `*.go`; `HandForm` nur noch in
  einem Testkommentar (`bridge/fields_reader_core_test.go:51`). Die Referenzangaben sind die aus 5. Die beiden
  Tests existieren (`bridge/scenes_add_duplicate_tag_parity_matterjs_test.go:59`,
  `bridge/core_requests_generated_form_test.go:26`).
- **TLVPermissive (`:567-569`):** „the bridge adds the omitted field as its fallback, null, before the
  generated LevelControl decoder runs" — stimmt mit `bridge/fields_definition.go:39` (`withFallbacks` vor
  `DecodeRequest`), `:88-112`.
- **`script/clustergen/relaxed.go:94-101`:** AdministratorCommissioning-Block (`:94` Kopf, `:98-101` die vier
  Felder). ✓
- **PeerPath (`:9592`):** Satz wie mein Ersatztext; `client/exchange.Intervals` besteht. ✓
- Hinweis: ADR 0033 (`:48`, `:243-244`) und `notes/briefs/678-…` nennen `HandForm`/`SplitHandForm` weiter —
  historische Texte, kein Befund.

## 7 `bridge/fields_definition_decoders_test.go:142-146` — Textkorrektur

- `types/src/tlv/TlvNumber.ts:145-156` = `validate` (`:145-149`) und `validateBoundaries` (`:151-156`,
  wirft `ValidationOutOfBoundsError`). ✓ für „above its width".
- `types/src/common/ValidationError.ts:35-38` ist der Konstruktor von `ValidationDatatypeMismatchError`
  (`Status.InvalidAction`). In mains Test belegte das den zweiten Halbsatz (falscher TLV-Typ →
  INVALID_ACTION); im neuen Kommentar hängt es am CONSTRAINT_ERROR-Satz und belegt ihn nicht. CONSTRAINT_ERROR
  kommt aus `ValidationError.ts:16-26` (Default `errorCode = Status.ConstraintError`, `:20`) und `:29`
  (`ValidationOutOfBoundsError`).
- Ersatz:

  > // A field above its width is CONSTRAINT_ERROR, as before (W3-clucore-08):
  > // matter.js packages/types/src/tlv/TlvNumber.ts:151-156 (validateBoundaries
  > // throws ValidationOutOfBoundsError) and
  > // packages/types/src/common/ValidationError.ts:16-29 at db91886c (a
  > // ValidationError is ConstraintError unless its subclass says otherwise), the
  > // provenance field_bounds_parity_matterjs_test.go
  > // (TestParityMatterJS_DecoderFieldBounds) carried for these cases.

## 8 Korrigierte Zitate — hält; eine Textkorrektur

Am Pin bestätigt (Datei, Zeilen, Konstrukt):

- `bridge/securechannel.go:2899` `protocol/ProtocolStatusMessage.ts:50-66` (`decodeInternal`).
- `client/exchange/manager.go:905` `ExchangeManager.ts:282-533` (`#receiveMessage`, `:282` Kopf, `:533` Ende;
  der Name darf wieder dazu: „(#receiveMessage)").
- `client/exchange/session.go:182` `ExchangeManager.ts:474-480`; `:188` `MessageChannel.ts:155-164`.
- `client/exchange/exchange.go:72-73` `MessageExchange.ts:1370`, `:343`, `:531`, `:828-831`, `:1027` (Werte
  meiner Tabelle aus `fact-pr-a2-security-1.md`; nicht erneut gelesen).
- `transport/message/packet.go:38` `MessageCodec.ts:233-235`; `:48-49` `:220-223`.
- `secure/channel/session.go:231` `NodeSession.ts:308-321` (`encode`).
- `client/exchange/channel.go:30` `Session.ts:368-369` (`usesMrp`).
- `bridge/fields_definition.go:61-62` `TlvObject.ts:236-249`, `:398-404`.

**Textkorrektur `client/exchange/session.go:168-171`** (unverändert, vom Fix-Agenten als offen genannt):

| steht | am Pin |
| --- | --- |
| `ExchangeManager.ts:425-431` | `:474-480 at db91886c` (wie `:182` derselben Datei) |
| `MessageChannel.ts:125-127` (networkAddressChanged) | `:140-142` (Getter) |
| „emitted by the socket setter at :140-161" | `:155-177` (Setter; `emit` in `:175`) |

`Peer.ts:161-163` und `PeerAddressMonitor.ts:138-139` im Nachbarkommentar (`:141`, `:145`) treffen am Pin.

## 9 ADR 0034, ADR 0013

- **ADR 0034 — hält.** `general.ts:7-61`, `secure-channel.ts:65-85` übernommen. Entscheidung 8 beschreibt den
  Code: ein `GeneralCommissioningServer`, `CommissioningSession` nur für OperationalCredentials auf Endpoint 0,
  ein nicht gehaltener Index wird abgelehnt (`bridge/receive_dispatch.go:1450-1454`, `:1487-1494`).
  `GeneralCommissioningServer.ts:219-255`, `FailsafeContext.ts:152`, `:157`,
  `OperationalCredentialsServer.ts:277-284` wie in fact-2 bestätigt. „Than before" und „What stays" tragen den
  MRP-Zeitwert-Satz.
- **ADR 0013 — Textkorrektur als Folge von Punkt 3:** `:332-335` („two the review of the wave aligned with
  matter.js: … KeySetWrite checks its start times before the MAX_64BIT_TIME rule clears a disabled slot") gilt
  erst, wenn der Slot-0-Fall entschieden ist; dann den Satz um das Ergebnis ergänzen (FAILURE bzw. die
  Abweichung). Tabellenzeile `:389`: „chip-tool run 47657946577 on 39c399502" — gemessen (`gh run view`):
  Job „certification families (custom)" success, Commit `39c3995021879d1b…`; welche Familien der Job fuhr,
  steht nur in `wave-plan.md:160`, `:170` (nicht aus dem Job gelesen). Der Lauf liegt **vor** R1/R2/R4/R5;
  für den Stand nach den Fixes steht ein Lauf aus (der Report sagt das selbst). „CGEN" statt „GC" ist richtig.
- Der Amendment-Absatz 2026-11-14 (`:247-257`, `heldByDefinition`) ist historisch und wird im neuen Absatz
  ausdrücklich zurückgenommen („This withdraws …") — kein Befund.

## 10 `contract/commissioning.go`, Paket-Doc `bridge/bridge.go` — hält

- `CommissioningSession`-Doc (`contract/commissioning.go:12-19`) = Code: Stempel nur bei
  `HasEndpoint && Endpoint == 0 && Cluster == 0x3E` (`bridge/receive_dispatch.go:1450-1454`); `AdoptFabric`
  gibt für CASE/keine Session `nil`, für Index 0 oder nicht gelisteten Index `errFabricNotHeld` (`:1487-1494`).
- `GeneralCommissioningServer`-Doc (`:52-78`) = Verdrahtung: Closer und Tracker immer
  (`bridge/pase_close.go:127-133`), Fenster-Hooks nur mit Fenster (`bridge/receive.go:1347-1356`).
- Paket-Doc `bridge/bridge.go:123-136`, `:152-158`, `AttachRootClusters`-Doc `:2318-2330`: beide Prüfungen
  laufen vor der ersten Verdrahtung (`:2332-2347`); der „silent"-Satz für einen Host-Server, der den Closer
  nicht ruft, ist da.
- **Ergänzung low:** `contract/commissioning.go:14-15` „and to no other command" — ein AddNOC mit
  Wildcard-Endpoint bekommt auch für Endpoint 0 keine Session (siehe V, low 1). Vorschlag: „… on endpoint 0,
  addressed by a concrete path — and to no other command (a wildcard-endpoint command gets none) —".

## V Verhaltensurteil Sicherheitspfad — hält, kein neues Fenster

**Reihenfolge gegen matter.js.** matter.js: Fail-safe beendet (`FailsafeContext.ts:143`), Fabrics persistiert
(`:146`), `commissioned.emit()` schliesst das Fenster (`:152`), `closePaseSession` (`:157`), erst danach baut
`GeneralCommissioningServer.ts:268` die Antwort. Go: Commit und Entschärfen unter dem Halt
(`general_commissioning.go:1346-1362`), `cmd_ok`-Log (`:730-732`), Host-Hook, Fensterende, PASE-Schluss
(`:1380-1409`), Antwort. Gleiche Ordnung; die Verlegung hinter das Log fügt zwischen Entschärfen und Schluss
genau einen `slog`-Aufruf ein, alles synchron im selben Goroutine vor `return`.

**Bleibt PASE-Administer offen?**

- Zwischen Entschärfen und Schluss kann ein nebenläufiger Request auf der PASE-Session bedient werden. Das
  Intervall bestand vorher gleich (Hooks liefen in derselben Reihenfolge im Handler) und besteht in matter.js
  ebenso (`await` in `:146`, `:152` vor `:157`). Kein neues Fenster.
- Der Schluss hängt nicht mehr am Kontext: ein CommissioningComplete mit Wildcard-Endpoint läuft über
  `InvokeAuthorized` → `invokeHeld` → `MatterInvoke` (`endpoint/dispatcher.go:857-880`) und führt `completed()`
  aus. Das ist der Gewinn von R1/R2 gegenüber dem Kontext-Stempel.
- Der Schluss hängt nicht an der Adoption: `closePASESessionsOnCommissioningComplete` räumt alle offenen
  PASE-Sessions (`bridge/pase_close.go:230-243`), auch wenn `AdoptFabric` abgelehnt wurde.
- R2 fail-closed: `rootGeneralCommissioning` und `rootAdminEntryLink` prüfen, bevor
  `wireGeneralCommissioning` den ersten Setter ruft und bevor `b.rootClusters` gesetzt wird
  (`bridge/bridge.go:2332-2347`). `wireCommissioned` filtert jetzt auf die Cluster-ID
  (`bridge/receive.go:1352-1355`).
- `AdoptFabric`-Existenzprüfung: `rootHoldsFabric` liest `Fabrics` ungefiltert vom Root-OpCreds und dekodiert
  über die Definition; jeder Fehler ist „nicht gehalten" (`bridge/receive_dispatch.go:1517-1555`) —
  fail-closed. Beim Aufruf aus AddNOC ist die Fabric gespeichert und `o.mu` frei
  (`cluster/core/operational_credentials.go:2548-2566`, `:2595-2599`; `MatterRead` liest `store.ListFabrics`,
  `:1338-1341`). Dass der echte Server dabei einen dekodierbaren Wert liefert, ist gelesen, **nicht
  ausgeführt**; der Test dazu benutzt einen Fake (`bridge/commissioning_session_scope_test.go:80`, `:96`).
  `node:TestCommissioningCompleteOverCASEClosesThePASESession` beweist die Adoption nicht (CASE-Complete
  gelingt auch ohne sie).

**low 1 — AddNOC mit Wildcard-Endpoint wird nicht adoptiert (neue Abweichung).** matter.js setzt
`session.fabric` im Server, gleich über welchen Pfad das Kommando kam
(`OperationalCredentialsServer.ts:281-284`; Wildcard-Invoke `CommandInvokeResponse.ts:131-173`). Go: der
Wildcard-Pfad bekommt keine Session (`bridge/receive_dispatch.go:1441-1443`), AddNOC antwortet OK, der
Fail-safe gehört der neuen Fabric, die PASE-Session bleibt auf Fabric 0. Szenario: ein Commissioner sendet
AddNOC mit Wildcard-Endpoint und danach fabric-gebundene Kommandos über PASE → UNSUPPORTED_ACCESS statt
Erfolg; CASE + CommissioningComplete gelingt. Kein offenes Recht, nur Funktionsverlust; kein bekannter
Commissioner tut das (chip adressiert konkret — **unverifiziert**, nicht gelesen). Kein `by_design`-Eintrag
gefunden. Entweder ein Satz dort (Kandidat) oder der Stempel auch für den Wildcard-Pfad, wenn
`path.Cluster == 0x3E` (OperationalCredentials gibt es nur auf dem Root).

**low 2 — ein Panic im Host-Hook überspringt Fensterende und PASE-Schluss (vorbestehend, nicht aus dieser
Runde).** `completed` ruft `hook(ctx, sessFabric)` vor `commissioned()` und `closePASE()` ohne `defer`
(`general_commissioning.go:1381-1408`); der Fail-safe ist dann schon entschärft, sein Closer läuft nicht mehr.
matter.js ruft keinen Host-Code vor `:157`. Ob der Invoke-Pfad einen Panic abfängt, ist **unverifiziert**
(`recover()` in `endpoint/dispatcher.go`, `im/invoke.go`, `bridge/receive_dispatch.go` ohne Treffer). Härtung:
`closePASE` und `commissioned` per `defer` vor dem Host-Hook registrieren.

Unverändert offen aus fact-2 A5: ob ein Root-Endpoint Server tragen kann, die nicht durch
`AttachRootClusters` gehen (**unverifiziert**, Assemblierung nicht gelesen).

## Für die Register

- `by_design`-Kandidat oder Findings-Eintrag: KeySetWrite Slot 0 am Sentinel (Punkt 3), je nach Entscheidung.
- `by_design`-Kandidat: Wildcard-AddNOC ohne Adoption (V, low 1), falls nicht gestempelt wird.
- Korrektur an `fact-pr-a2-security-2.md` A1 Nebenbefund (a): „matter.js nimmt an" → „passiert die Prüfungen,
  antwortet FAILURE (`FabricGroups.ts:144-146`)".

## Nachlese 3b0be6667

Gelesen an `3b0be6667` (`git show` / `git diff 00b0855b4 3b0be6667`), matter.js `db91886c`. Kurzpfade:
GKMS = `packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts`, FG =
`packages/protocol/src/groups/FabricGroups.ts`. Nichts ausgeführt, alles gelesen.

### N1 R7, Reihenfolge Sentinel gegen Budget — Befund low (Abweichung im Statuscode)

matter.js: Prüfungen GKMS:321-357 → Suche nach bestehender ID :364-367 → bei neuer ID Budgetprüfung :373-380
(`ResourceExhausted`, :376-379) → `push` :381 → erst danach `fabric.groups.setFromGroupKeySet(keySet)` :384, das
bei `epochKey0 === null` wirft (FG:144-146, `MatterFlowError` → FAILURE,
`packages/protocol/src/action/server/CommandInvokeResponse.ts:512`, `:516`). Die Budgetprüfung liegt also **vor**
dem Wurf.

Go: Sentinel-Prüfung `cluster/core/group_key_management.go:1358-1360` vor `enforceKeySetBudget` `:1376`.

Szenario: Fabric am Limit (`MaxGroupKeysPerFabric` erreicht), KeySetWrite mit **neuer** GroupKeySetID,
EpochKey0 gesetzt, EpochStartTime0 = MAX_64BIT_TIME, EpochKey1 null. matter.js: RESOURCE_EXHAUSTED. Go:
FAILURE. In beiden wird nichts gespeichert. Bestehende ID: beide FAILURE (matter.js überspringt das Budget,
:368-370, dann :384) — hier hält die Reihenfolge.

Ersatzreihenfolge in `handleKeySetWrite`: `validateKeySet` → Slots 1/2 nullen → `keySetMu.Lock` →
`enforceKeySetBudget` → **dann** `EpochStartTime0 == max64BitTime` → FAILURE (Unlock) → `UpsertGroupKeySet`.
Ersatztext des Zweig-Kommentars:

    // MAX_64BIT_TIME on EpochStartTime0 would store a key set without
    // EpochKey0: FAILURE with nothing written, after the budget — matter.js
    // answers a new id on a full fabric RESOURCE_EXHAUSTED
    // (GroupKeyManagementServer.ts:373-380) before its group manager sees
    // the set and refuses it (:384, FabricGroups.ts:144-146; see above).

Paritätsfall dazu: volles Fabric + neue ID + Slot 0 am Sentinel → RESOURCE_EXHAUSTED; bestehende ID bei vollem
Fabric + Sentinel → FAILURE.

### N2 Kommentar an `const max64BitTime` (`:1310-1312`) — Textkorrektur

Zwei Fehler: (a) „the corresponding slot is disabled" gilt nur noch für Slot 1 und 2; Slot 0 lässt den
Schreibvorgang scheitern. (b) Die Zeilen `:24,298-309` stimmen am Pin nicht: Konstante GKMS:31, Regel :308-319
(:24 ist eine Import-Zeile). Ersatztext:

    // max64BitTime mirrors matter.js MAX_64BIT_TIME
    // (packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:31
    // at db91886c). An EpochStartTime1 or EpochStartTime2 that carries it
    // disables its slot in the stored key set: start time and key are null
    // (:312-319). On EpochStartTime0 the same rule (:308-311) leaves the
    // key set without EpochKey0, and the write fails
    // ([GroupKeyManagement.handleKeySetWrite]).

Nebenbefund gleiche Stelle, `ipkDefaultEpochStartTime` (`:1315-1318`): `:314-317` ist am Pin falsch, die Prüfung
steht GKMS:324-327. Ersatz: `(GroupKeyManagementServer.ts:324-327)`.

### N3 Referenztexte

- **`group_key_management.go` Mirrors-Block (`:1327-1341`) — hält, eine kleine Textkorrektur.** :291-357,
  :294-303, :308-319, :335-337, :321/:324, FG:144-146, CommandInvokeResponse.ts:509-520 (Catch, Rollback :516,
  Status.Failure :512) stimmen. Korrektur: „the checks read the locals (:321-353)" → `(:321-357)`; die
  TrustFirst-Prüfung (:355-357), Punkt 4 der Liste darunter, liegt ausserhalb des genannten Bereichs. Mit N1
  zusätzlich hinter „and then fails" ergänzen: „— for a new id on a full fabric after the budget's
  RESOURCE_EXHAUSTED (:373-380) —". Präzisierung ohne Textzwang: FAILURE entsteht nur mit EpochKey1 null; mit
  EpochKey1 gesetzt greift :329 (`epochStartTime1 <= epochStartTime0`, gegen MAX immer wahr) → INVALID_COMMAND.
- **FAILURE-Zweig-Kommentar (`:1355-1357`) — Textkorrektur, siehe N1.**
- **`group_key_management_parity_matterjs_test.go:217-230` — hält**, gleiche kleine Korrektur `:321-353` →
  `:321-357`. Die vier Unterfälle prüfen, was der Kommentar sagt (`:236-283`); der Budgetfall aus N1 fehlt.
- **`CHANGELOG.md:85` — hält** (FAILURE ohne Speicherung; INVALID_COMMAND für null EpochKey1 am Sentinel). „it
  was INVALID_COMMAND" für den Vorzustand übernommen aus Punkt 3 dieser Notiz, hier nicht neu gelesen. Kein
  Ersatz nötig; der Budget-Vorrang ist Detail des Kommentars, nicht des CHANGELOG.
- **`CHANGELOG.md:87` — hält.** Stempel für konkreten Pfad und für Wildcard-Endpoint, der auf Endpoint 0
  auflöst: `bridge/receive_dispatch.go:1451-1456`, `:1468-1487`. „after GeneralCommissioning logged its answer
  and before the response goes out": `general_commissioning.go:745` (Aufruf `completed()`), Closure `:1380-1416`.
- **`docs/adr/0013-generated-cluster-definitions.md:335-342` — hält.** Die Folgekorrektur aus Punkt 9 ist
  eingearbeitet.
- **`bridge/receive_dispatch.go` Doc `rootCommissioningDispatcher` (`:1437-1444`) und `InvokeAuthorized`
  (`:1458-1467`) — hält.** matter.js setzt `session.fabric` im Server bei `session.isPase`, ohne Blick auf den
  Pfad (`OperationalCredentialsServer.ts:281-284`). Zwei-Pässe-Aussage gegen den Code: nicht zugelassene
  Endpoints werden übersprungen, nicht beantwortet (`endpoint/dispatcher.go:862`, `:901-905`), Reihenfolge
  aufsteigend (`:849-851`), also Endpoint 0 zuerst, keine doppelten Ergebnisse; `authorize` des Aufrufers je
  Endpoint einmal (`only`, `:1475-1484`). Damit ist V low 1 geschlossen. Nicht gelesen: „chip calls
  SecureSession::AdoptFabricIndex" im Doc von `AdoptFabric` (**unverifiziert**, nicht Teil des Auftrags).
- **`contract/commissioning.go:11-16` — hält** (deckt sich mit `receive_dispatch.go:1452`: Endpoint 0 und
  Cluster OperationalCredentials, sonst kein Stempel).
- **`docs/adr/0034-one-transport-seam.md` Entscheidung 8 (`:120-148`) — hält.**
  `OperationalCredentialsServer.ts:277-284`, `GeneralCommissioningServer.ts:219-255` (Aufruf
  `completeCommission` :255), `FailsafeContext.ts:152` (`commissioned.emit`), `:157` (`closePaseSession`)
  stimmen.
- **`bridge/fields_definition_decoders_test.go:142-148` — hält.** `packages/types/src/tlv/TlvNumber.ts:151-156`
  (`validateBoundaries` wirft `ValidationOutOfBoundsError`), `packages/types/src/common/ValidationError.ts:16-29`
  (Default `Status.ConstraintError` :20, Unterklasse :29). Punkt 7 erledigt.
- **`client/exchange/session.go:166-172` — hält.** `ExchangeManager.ts:474-480` (Zuweisung
  `session.channel.socket = channel` :479), `MessageChannel.ts:140-142` (Getter), `:155-177` (Setter, `emit`
  :175). „survives the socket swap": das Observable gehört dem MessageChannel, der Setter tauscht nur
  `#channel` (:171).
- **`cluster/core/general_commissioning.go` completed-Closure (`:1380-1416`) — hält.** `defer closePASE()` vor
  `defer commissioned()` registriert → Ausführung LIFO: Fensterende, dann PASE-Schluss — die Ordnung von
  `FailsafeContext.ts:152` vor `:157`. Ein Panic im Hook oder in `commissioned` überspringt den PASE-Schluss
  nicht und läuft danach weiter zum Aufrufer; „in that order" ist als Ausführungsordnung richtig. Zitate
  `FailsafeContext.ts:138-160`, `:156-157`, `:191-196`, `GeneralCommissioningServer.ts:255`, `:268` stimmen. V
  low 2 geschlossen.
