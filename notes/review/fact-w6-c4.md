# Fact note W6 / C4 „Fassaden-Notausgang" — Sicherheits- und Referenz-Gegenlesung, mit B7 N1, by_design N3, C5-Einzelfrage

Gelesen: Haupt-Repo `go-fabric`, Branch `wave-bc2`, HEAD `bcd151626`; Diff `198b4f8ad..bcd151626` nur der genannten
Pfade (Nicht-Test-Code), Go-Zeilen unten am HEAD. Basis für „unverändert": `73fbfbbb5` ist Vorfahr von `198b4f8ad`
(`git merge-base --is-ancestor`), verglichen wurde gegen `198b4f8ad`.
matter.js am Pin `db91886c` (`parity/schema.json:7` = HEAD von `../matter.js`), connectedhomeip `6170af84` (= HEAD von
`../connectedhomeip`).
**Nichts ausgeführt** (kein Test, kein chip-tool, kein Build): alles unten ist gelesen. „Gemessen" = an der Zeile
gelesen; „gefolgert" und „nicht geprüft" stehen so da.

Kurzurteil: **kein high, kein medium. Teil 1: Verhalten und Reihenfolge unverändert, sieben low (drei davon
Zitate/Kommentare). Teil 2: N1 geschlossen. Teil 3: ein falscher Pfad, eine schwache chip-Begründung (beide low).
Teil 4: kein Wire-Befund; Ursache generisch in `specserver`, nicht PowerTopology (low).**

## Teil 1 — C4 Sicherheitspfade

### (a) Arm / Expiry / Commit / Rollback gegen die Basis und gegen matter.js

**Ergebnis: unverändert. Schwere none.**

| Pfad | Basis `198b4f8ad` | HEAD | Urteil |
| --- | --- | --- | --- |
| Start eines frischen Kontexts | `settleArmLocked` → `startFailSafeLocked` → `onFailSafeStarting` (node: `SetOnFailSafeStarting(opCreds.PrepareFreshFailSafe)`) | `general_commissioning_rollback.go:246` → `:96-116` → `failSafeCtx.FailSafeStarting`; `node/root.go:805-810` ruft `PrepareFreshFailSafe` | gleich; nur die nil-Abfrage des Hooks entfällt (Rolle ist Pflicht, `general_commissioning.go:269-271`) |
| Post-Arm-Hook | `onFailSafeArmed`, nach dem Entsperren, nur `!extending` | entfernt (`general_commissioning.go:814-822`, `:1330-1338`) | in Produktion nie verdrahtet: `git grep OnFailSafeArmed\|SetOnFailSafeArmed 73fbfbbb5` trifft außerhalb von `general_commissioning.go` nur zwei Tests und einen Kommentar. Kein Verhalten entfällt. |
| CASE-Steal | `isCommissioningWindowOpen != nil && …()` unter `g.mu` | `g.sessions != nil && g.sessions.CommissioningWindowOpen()` (`general_commissioning.go:672`) unter `g.mu` | gleich; die Quelle ist jetzt das Fenster zum Fragezeitpunkt (`bridge/pase_close.go:148-151`) statt des bei der Verdrahtung gebundenen `w.IsOpen` |
| Expiry | `host(ctx, fi)` → `hostWith(ctx, e)` → `closer(ctx)` | `role.FailSafeExpired(ctx, e)` → `sessions.CloseFailSafeSessions(ctx)` (`general_commissioning.go:392-403`) | gleich. `node/root.go:829-841`: OpCreds-Rollback → Teilnehmer → Wi-Fi-Liste — dieselbe Folge wie `wireFailSafeHooks` plus Wi-Fi-Erweiterung der Basis |
| Commit | `failSafeCommit` oder `complete(nil)` | `role.FailSafeCommit` (`general_commissioning.go:1052-1054`); `node/root.go:815-824`: `without` → `complete(nil)`, Wi-Fi → `wifiFailSafeCommit`, sonst `CommitFailSafe` | gleich (drei Fälle wie die Basis) |
| Nach CommissioningComplete | `defer closePASE(); defer commissioned()` | `defer sessions.CloseCommissioningSessions(); defer sessions.EndCommissioning()` (`general_commissioning.go:1205-1208` (Aufrufe `:1206-1207`)) | gleich (LIFO): Callbacks → Fenster endet → PASE-Sitzungen |
| Attempt-Tracker | `tracker(ctx, true)` im frischen Arm, `tracker(ctx, false)` in `Close`, beide unter `g.mu` | `TrackFailSafeAttempt` an denselben zwei Stellen (`:368-370`, `:871-874`; Aufrufe `:369`, `:873`) | gleich |
| `pasesClosed` | `failSafeSessionCloser != nil` | `g.sessions != nil` (`general_commissioning_rollback.go:48`, `:270`) | gleich, solange Closer und Tracker gemeinsam verdrahtet waren (Bridge: ja, `wireGeneralCommissioning` der Basis setzte alle drei) |
| AddNOC-Re-stamp | `rearm(idx)` wenn nicht nil | `o.failSafe.SetCurrentFabric(idx)` unbedingt (`operational_credentials.go:2519`) | gleich für die node (war verdrahtet); die nil-Variante („PASE-Fenster bleibt Fabric 0") gibt es nicht mehr |
| UpdateNOC | `failSafe == nil` → FailsafeRequired; sonst armed / Fabric-Vergleich | `failSafe.FailSafeFabric()` armed → Fabric-Vergleich (`:2668`, `:2709`) | gleich |

Gegen matter.js am Pin (gemessen):

- `GeneralCommissioningServer.ts:82-88`: CASE + Fenster offen + nicht armed → BusyWithOtherAdmin. `:90-95` extend,
  `:99` Expiry 0 unarmed → Success ohne Wirkung, `:101-107` `new ServerNodeFailsafeContext`, `:113`
  `commissioner.beginTimed(failsafe)`, `:115` `await failsafe.construction`.
- `FailsafeContext.ts:48` `#rootCertSet = false`, `:61` frischer `FabricBuilder` in der Construction, `:69-74`
  `FailsafeTimer`. Der frische Zustand eines neuen Kontexts entsteht also **mit dem Objekt**, nicht in einem Hook nach
  dem Arm.
- `FailsafeContext.ts:138-160` completeCommission: `:152` `commissioned.emit()` (→ `DeviceCommissioner.ts:164`
  `endCommissioning`), `:157` `closePaseSession`, `:159` `close`. go-fabric: Fenster endet, dann PASE — gleich.
- `DeviceCommissioner.ts:160-175` beginTimed hält das Fenster beim Start fest, zählt beim Destroy;
  `:181-184` zählt nur, wenn es noch dasselbe Fenster ist. go-fabric `bridge/pase_close.go:59-69, 77-87` — gleich.

**Zur Frage „läuft die Arbeit eines frischen Arms jetzt in `FailSafeStarting` vor dem Festhalten, und entspricht das
matter.js?"**

- Ja, sie läuft vor dem Festhalten (`settleArmLocked` → `startFailSafeLocked` vor `g.failSafeArmed = true`,
  `general_commissioning.go:658-662` vor `:793`; `armFailSafeFor` ebenso). Das war in der Produktion schon an der
  Basis so; C4 entfernt nur den ungenutzten zweiten Weg.
- matter.js hat **keinen** Schritt „Rollback von Liegengebliebenem beim Start": ein neuer Kontext ist durch seine
  Konstruktion leer, der alte hat beim Schließen zurückgerollt. `PrepareFreshFailSafe` vor dem Arm ist die
  Go-Entsprechung des leeren neuen Objekts plus go-fabrics eigene Nachsorge für einen Rollback, der nicht landete
  (review II, R2-P2-dr-noc-04). In der **Wirkung** gleich (gefolgert): nach dem Arm sieht kein NOC-Kommando Zustand
  eines früheren Kontexts.
- Eine Ordnungsdifferenz, unverändert seit der Basis, Schwere none: go-fabric führt `FailSafeStarting` **vor** dem
  Urteil aus (`startFailSafeLocked`-Doc, `general_commissioning_rollback.go:80-83`: „an arm refused afterwards, as a
  CASE arm while a window is open is, has run it too"); matter.js urteilt zuerst (`:82-88`) und erzeugt dann (`:101`).
  Im entwaffneten Zustand ist nur Liegengebliebenes eines gescheiterten Rollbacks zu räumen — CSRRequest, AddNOC,
  AddTrustedRootCertificate verlangen den Fail-Safe (`operational_credentials.go:767-770`) —, also ohne sichtbare
  Wirkung auf einen abgewiesenen Arm (gefolgert). Ob `by_design.md` das führt: **nicht geprüft**.
- Rollback-Reihenfolge gegen matter.js (`FailsafeContext.ts:276-283`: Fabric löschen, dann PASE schließen, dann
  Netzwerkzustand `:301`): go-fabric schließt die PASE-Sitzungen **nach** der ganzen Rolle (Wi-Fi-Liste
  eingeschlossen). Unverändert gegenüber der Basis, hier nicht neu beurteilt.

### (b) Race / Ordnung

- **`attemptWindow.Load()` ohne `b.mu` — none.** `atomic.Pointer` (`bridge/bridge.go:805`), geschrieben zusammen mit
  `commissioningWindow` unter `b.mu` (`:2455-2456`). Die fünf Port-Methoden nehmen kein `b.mu`
  (`bridge/pase_close.go:128-155`; `failSafeSessionsClosed` nimmt es nur kurz in `paseSessionsCloser`, außerhalb von
  `g.mu`). Unter `g.mu` laufen nur `TrackFailSafeAttempt` und `CommissioningWindowOpen`, beide → `w.mu.RLock`
  (`commissioning_window.go:385-396`). Gegenrichtung `w.mu` → `g.mu`: `OpenWindow` und `RevokeWindow` lesen Checker
  und Expirer unter `RLock` und rufen sie danach (`:753-755`, `:940-942`) — gemessen an diesen zwei Stellen; die
  übrigen `w.mu.Lock`-Abschnitte habe ich nur an der Sperrliste gesehen, nicht ihre Rümpfe (gefolgert: kein ABBA).
  Dieselbe Sperrfolge bestand an der Basis (`isCommissioningWindowOpen = w.IsOpen` unter `g.mu`).
- **Abo-Panic-Containment — none.** `fabricLeaving`, `fabricChanged` über `fabricHooks.emit`
  (`cluster/core/fabric_hooks.go:47-49`), `adminEntryInstalled` über `observe.Listeners.Emit`
  (`internal/observe/observe.go:64-88`): Kopie der Liste unter der Sperre, Aufruf ohne Sperre, `recover` je Callback.
  Folge gegenüber der Basis: ein Panic im Leaving-Callback bricht `RemoveFabric` nicht mehr ab (die Zeilen gehen
  trotzdem, `operational_credentials.go:2955-2957`), einer im Admin-Entry-Callback AddNOC nicht mehr (Re-stamp
  `:2519` läuft). Beides die sicherere Richtung. `NotifyAdminEntryInstalled` ist selbst best-effort
  (`access_control.go:1628-1633`), der Verlust ist eine Logzeile.
- **Einmaliges Attach — none, zwei low (R1, R2).** `AttachCommissioningSessions` (`general_commissioning.go:339-354`):
  nil → Fehler, erster Port bleibt, derselbe → No-op, anderer → `ErrCommissioningSessionsAttached`.
  `commissioningSessions{b}` ist vergleichbar (ein Zeiger). `AttachRootClusters` (`bridge/bridge.go:2530-2571`):
  Fähigkeitsprüfungen, dann Port, dann Admin-Entry (neu registriert, danach das alte gestoppt — keine Lücke, kurz
  doppelt; vor `Start` ohne Belang).
  - **R1 — low.** `switch g.sessions { case s: … }` vergleicht zwei Interface-Werte; haben beide denselben
    dynamischen, **nicht vergleichbaren** Typ (ein Host-Port als Struct mit Func- oder Slice-Feld), ist das ein
    Laufzeit-Panic (Go-Spezifikation, Vergleich von Interface-Werten). Die Bridge ist nicht betroffen. Fix: im
    Vertrag (`contract/commissioning.go:58-66`) „der Port muss vergleichbar sein (Zeiger oder vergleichbarer Struct)"
    oder den Vergleich mit `reflect.TypeOf(s).Comparable()` absichern und sonst als „anderer Port" antworten.
  - **R2 — low (Doc).** `attachGeneralCommissioning` (`bridge/pase_close.go:161-168`) hängt bei mehreren
    GeneralCommissioning-Servern nacheinander an; scheitert der zweite, hält der erste den Port schon — „On an error
    nothing is attached" (`bridge/bridge.go:2527-2529`) stimmt dann nicht. Praktisch nur mit zwei GC-Servern auf dem
    Root. Fix: Satz auf „no server is published" verengen.
- **R3 — low (Härtung, unverändert seit der Basis).** `failSafeExpiryHooksLocked` ruft die Rolle und danach den
  Closer ohne `defer` (`general_commissioning.go:396-402`). Die Rolle der node führt Host-Code aus: die
  Fail-Safe-Teilnehmer der Topologie, ohne Containment (`node/failsafe.go:84-88`). Ein Panic dort überspringt
  `CloseFailSafeSessions` — die PASE-Sitzungen behielten ihr implizites Administer über das Ende des Fail-Safe
  hinaus (falls der Panic weiter oben gefangen wird; auf dem Timer-Goroutine **nicht geprüft**). Fix: den Closer per
  `defer` laufen lassen, oder die Teilnehmer in `observe.Contain`. Kein C4-Rückschritt.

### (c) Kann ein Host Rollback / Fail-Safe der Fassade noch ersetzen oder umgehen?

**Ersetzen: nein (gemessen).** Die Rolle ist Konstruktorparameter ohne Setter (`general_commissioning.go:269-271,
:307-309`); `FailSafeControl` entsteht an genau einer Stelle (`git grep 'FailSafeControl{'` im Nicht-Test-Code:
`general_commissioning.go:309`), hat nur unexportierte Felder, und die node hält es unexportiert
(`node/root.go:98-102`, kein Accessor in `node/*.go`). `SetFailSafe`, `SetOnFailSafeExpiry`, `SetFailSafeCommit`,
`SetOnFailSafeStarting`, `SetFailSafeSessionCloser`, `SetOnCommissioned`, `SetIsCommissioningWindowOpen` sind fort;
der Port ist nach dem ersten Attach fest.

**Umgehen: ja, über das, was A66 nach C6 schiebt — und zwei Wege, die A66 nicht nennt.**

- **H1 — low (bekannt, A66).** Über `Node.Root()`: `OperationalCredentials.CommitFailSafe(ctx, func(commit){ commit(ctx) })`
  committet die Pending-Zeile ohne CommissioningComplete (`operational_credentials.go:897-907`; danach findet der
  Ablauf des Fail-Safe nichts mehr zum Zurückrollen — gefolgert aus `commitLocked` `:920-946`);
  `OnFailSafeExpiry`, `PrepareFreshFailSafe`, `ClearPendingState` rollen mitten im Fail-Safe zurück. Über
  `Node.Bridge().CommissioningWindow()`: `SetFailSafeExpirer(nil)`, `SetFailSafeChecker(nil)`
  (`bridge/commissioning_window.go:242-256`).
- **H2 — low (nicht in A66).** `Node.Bridge().AttachCommissioningWindow(nil)` oder mit einem anderen Fenster ist
  nach `Start` nicht fest (`bridge/bridge.go:2444-2461`, keine `requiredPortFixedLocked`-Abfrage): danach ist
  `CommissioningWindowOpen()` false (CASE-Steal-Riegel aus), `EndCommissioning()` ein No-op (das alte Fenster bleibt
  nach CommissioningComplete offen) und die Fehlversuchszählung stumm (`bridge/pase_close.go:60-66`). An der Basis
  ebenso (`wireCommissioned(roots, nil)`), also kein Rückschritt.
- **H3 — low (nicht in A66).** `GeneralCommissioning.Close` ist exportiert (`general_commissioning.go:867`): ein Host,
  der es am Root-Server ruft, beendet den Ablauf-Wächter; ein scharfer Fail-Safe läuft dann nicht mehr per Timer ab
  (erst der nächste Befehl, der `settleExpiryLocked` erreicht, räumt ihn).
- **H4 — low (Doc).** `Node.Root`-Doc (`node/node.go:1884-1891`): der erste Satz „The commissioning's safety is not
  among what a host can replace" ist weiter als das, was bis C6 gilt (H1–H3); der Schlusssatz „offer no setter that
  replaces a hook the facade wired" stimmt. Fix: den ersten Satz auf Rolle, Control und Port verengen und auf A66/C6
  verweisen; H2 und H3 in die C6-Liste aufnehmen.

### Zitate und Kommentare im C4-Diff

- **Z1 — low.** `cluster/core/failsafe_context.go:126` und `operational_credentials.go:612`: „chip
  OperationalCredentialsCluster.cpp:526 SetAddNocCommandInvoked". Am 6170af84 steht `SetAddNocCommandInvoked` in
  `src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp:558`; `:526` ist
  `VerifyOrExit(err == CHIP_NO_ERROR, errorStatus = Status::Failure)`. (Die vier `IsFailSafeArmed`-Zeilen `:341, :472,
  :640, :760` treffen.)
- **Z2 — low.** Ebenda `:127` / `:613`: „matter.js FailsafeContext.ts:252-260". Am Pin ist der Re-stamp
  `packages/protocol/src/common/FailsafeContext.ts:255-264` (`#associatedFabric = …build(…)` `:255-259`, `addFabric`
  `:260`, `this.#failsafe.associatedFabric = …` `:262-264`); `:252-253` ist das Ende des FabricConflict-Wurfs.
- **Z3 — low.** `general_commissioning.go:817`: „GeneralCommissioningServer.ts:90-100 at db021da0 creates a new
  ServerNodeFailsafeContext". Am Pin db91886c: extend `:90-95`, neuer Kontext `:101-107`, `beginTimed` `:113` — also
  `:90-116 at db91886c`. `operational_credentials.go:249`: „FailsafeContext.ts:271-274, :310" (Revert löscht ohne
  Leave) — am Pin `:276-279` und `:313-315`. `bridge/pase_close.go:146`: „(9397828d, #4602)" ist ein Commit-Verweis;
  die Zeilen am Pin sind `GeneralCommissioningServer.ts:82-88`.
- Treffen am Pin (gemessen): `FailsafeContext.ts:39` (Klasse), `ServerNodeFailsafeContext.ts:16` (Klasse), `:36`
  (`env.set(FailsafeContext, this)`), `FailsafeContext.ts:138-160`, `:191-196`, `:281-283`,
  `DeviceCommissioner.ts:156-176`, `:164`, `GeneralCommissioningServer.ts:101-113`, `:82-90`.
  Nicht geprüft: `DeviceCommissioner.ts:361-374`, `Fabric.ts:447-457`, `GeneralCommissioningServer.ts:255/:268`,
  `CommissioningWindowManager.cpp`-Zeilen (alles verschobener Bestandstext).
- **K1 — low (veraltete Kommentare).** `general_commissioning_rollback.go:80` „runs onFailSafeStarting" und `:93-94`
  „or no hook is wired" (die Rolle ist Pflicht); `general_commissioning.go:1259` „before the post-arm hook";
  `:1342` „onFailSafeExpired"; `operational_credentials.go:764` „Nil port: always" (es gibt keinen nil-Port mehr).

## Teil 2 — B7 N1 (A55)

**Ergebnis: geschlossen. Schwere none.**

- `Start` weist ab (gemessen): `bridge/bridge.go:1207-1211` (`:1209`) — Lookup vorhanden und `!subjectResolutionWired` →
  `ErrSessionSubjectResolverMissing` (`:345`, wrappt `ErrPortMissing`). `subjectResolutionWired`
  (`bridge/subscribe.go:3387-3395`): kein `SubjectFor` → false; Adapter mit `SubjectResolutionWired()` → dessen
  Antwort (`bridge/handlers.go:1701-1703`: Closure gesetzt); sonst true. Nach `Start` ist der Lookup fest
  (`bridge/receive.go:100-102`, `ErrRequiredPortFixed`).
- Jede CASE-Sitzung mit verdrahtetem Resolver wird bedient (gemessen/gefolgert): `resolveSessionSubject`
  (`subscribe.go:3368-3381`) liefert für einen verdrahteten Lookup dasselbe wie vor A55; `sessionSubject`
  (`bridge/subject.go:25-45`) ist unverändert. Die zwei Erbauer im Nicht-Test-Code verdrahten:
  `node/security.go:620, 642`, `bridge/bridgetest/ports.go:55, 67-72` (`PeerNodeID()`, `PeerCATs()`).
- Test: `bridge/required_ports_test.go:123-172` (`TestStartRequiresTheSessionSubjectResolver`: beide
  Abweisungsfälle und „the helper's lookup, a CASE read served") — gelesen, **nicht ausgeführt**.
- CHANGELOG `:289` nennt den Bruch mit Migration; Doc `handlers.go:1618-1628`, Portliste `bridge.go:70-74` sagen
  „Pflicht".
- Restfälle, beide fail-closed, Schwere none: ein Host-Lookup mit eigenem `SubjectFor`, der `ok=false` oder NodeID 0
  liefert, besteht `Start` und wird je Anfrage abgewiesen (dokumentiert, `handlers.go:1623-1626`);
  `WithSubjectResolver(nil)` nach `Start` am selben Adapter entdrahtet ihn (und ist ein ungeschützter Schreibzugriff
  auf `l.subjectFor`) — Missbrauch der Builder-Methode, kein Netzweg.

## Teil 3 — `BD-Matter-NonPASEZeroNodeIsNoOne` (`notes/parity/by_design.md:1866-1874`)

Gegen §Nachlese N3 und §2 von `notes/review/fact-w5-b7.md` und gegen die Zeilen am Pin:

- Inhalt stimmt (gemessen): `FabricAccessControl.ts:320-327` ist der PASE-Zweig für `subject.id ===
  UNSPECIFIED_NODE_ID`; `:337-341` wirft für einen Node-Subject ohne Fabric. „Fabric-Bedingung gespiegelt,
  NodeID-Bedingung außerhalb von PASE eigene, strengere Regel" ist N3. Go-Pfade treffen (`bridge/subject.go:34-45`,
  `internal/caseauth`, `client/interaction/handler.go`).
- **T1 — low (Zitatpfad, vor dem PR zu beheben).** `:1870` nennt
  `packages/protocol/src/action/server/FabricAccessControl.ts`. Die Datei gibt es am Pin nicht
  (`git ls-files | grep FabricAccessControl.ts` → nur `packages/protocol/src/interaction/FabricAccessControl.ts`;
  unter `action/server/` liegt `Subject.ts`). Meine Notiz §2 nennt `interaction/`. Zeilen und Aussage stimmen.
- **T2 — low (chip-Beleg zu schwach).** „in line with connectedhomeip leaving the descriptor at `kNone`
  (`SubjectDescriptor.h:35-36`)" belegt nur den Vorgabewert. Was chip mit dem Fall tut, steht in
  `src/transport/SecureSession.cpp:158-186`: CASE nur bei `IsOperationalNodeId(mPeerNodeId)` (`:161-168`), und das
  schließt 0 aus (`src/lib/core/NodeId.h:61-64`, `aNodeId != kUndefinedNodeId`); PASE nur bei einer PAKE-Key-Id
  (`:169-180`); alles andere `VerifyOrDie(false)` (`:181-184`). Vorschlag: „connectedhomeip names a session CASE only
  for an operational peer node id, which excludes 0 (`src/transport/SecureSession.cpp:161-168`,
  `src/lib/core/NodeId.h:61-64`), and otherwise leaves the descriptor at `kNone` (`SubjectDescriptor.h:35-36`)".
- „A non-PASE session with node id 0 does not arise there as a separate case" — richtig als Lesung von `:320-348`
  (es gibt keinen Zweig; jede Id 0 ist dort PASE). „Owner decision 2026-12-07 (wizard, B7 N3)" — **nicht
  nachprüfbar** für mich.

## Teil 4 — C5: Schreiben auf FeatureMap (0xFFFC) bei PowerTopology

**Ergebnis: auf dem Draht UNSUPPORTED_WRITE, wie beide Referenzen; die gemessene `UnsupportedAttribute` kommt
(gefolgert) aus einem direkten `MatterWrite` am Server. Ursache generisch in `cluster/specserver`, nicht in
PowerTopology. Schwere low, kein Netzweg.**

Referenzen (gemessen):

- matter.js `packages/protocol/src/action/server/AttributeWriteResponse.ts:234-236` (`attribute === undefined ||
  !cluster.type.attributes[attribute.id]` → UnsupportedAttribute), `:238-240` (`!limits.writable` → UnsupportedWrite).
  Die Globals sind Mitglieder des Cluster-Typs: `packages/node/src/node/integration/ProtocolService.ts:457-532`
  läuft über alle Attribut-Mitglieder, behandelt die globalen Ids eigens (`:484-491`) und trägt jedes in
  `attributes[id]` ein (`:532`), mit `limits` aus dem Modell (`:509-511`). Dass `limits.writable` für FeatureMap
  false ist, ist gefolgert (Zugriff „R V" im Modell), nicht an einer Zeile gelesen. → **UnsupportedWrite**.
- chip `src/app/WriteHandler.cpp:782-788` (Attribut nicht gefunden → UnsupportedAttribute), `:790-791`
  (`GetWritePrivilege()` leer → UnsupportedWrite). Die Globals stehen in der Attributliste mit leerem
  Schreibprivileg (`src/app/server-cluster/DefaultServerCluster.cpp:55-66` für AcceptedCommandList und
  AttributeList gelesen; die FeatureMap-Zeile darüber **nicht gelesen**, gefolgert gleich). → **UnsupportedWrite**.

go-fabric (gemessen):

- Wire-Pfad: `endpoint/dispatcher.go:595-599` in `WriteAuthorized` (`:522`, der einzige Schreibpfad; einziger
  `srv.MatterWrite`-Aufruf `:1441`): `isGlobalAttribute` (`:2085`, 0xFFF8–0xFFFD) → auf konkretem Pfad
  `StatusUnsupportedWrite`, auf Wildcard übersprungen, **bevor** der Server gefragt wird. Kein Server sieht einen
  Netz-Write auf ein Global.
- Server-Pfad: `PowerTopologyServer.MatterWrite` (`cluster/measurement/measurement.go:1950-1952`) → `refuseWrite`
  (`definitions.go:95-100`) → `specserver.Elements.ValidateWrite` (`cluster/specserver/write.go:51-58`):
  `i.def.Attribute(attrID)` sucht nur in `Cluster.Attributes` (`cluster/spec/model.go:451-458`), und die generierte
  Definition führt keine Globals (`cluster/spec/powertopology/definition_gen.go`: kein `0xFFF…`-Eintrag; die Globals
  kommen über `ReadGlobal`, `specserver/instance.go:259-`). Also `a == nil` → `StatusUnsupportedAttribute` (`:54`).
  Das trifft jeden Server, der über `ValidateWrite` schreibt, nicht nur PowerTopology; PowerTopology fällt nur auf,
  weil es außer den Globals nichts bedient. Unverändert seit der Basis (`198b4f8ad:measurement.go:1819-1821`).
- Wo der Implementierer gemessen hat, weiß ich nicht; über den Dispatcher kann es nicht gewesen sein (gefolgert).

Fix-Vorschlag (eine Stelle): `Elements.ValidateWrite` antwortet für die globalen Ids (0xFFF8–0xFFFD) mit
`StatusUnsupportedWrite`, bevor es die Definition fragt — dann stimmt auch `definitions.go:83-86` („a served attribute
is read-only, so UNSUPPORTED_WRITE") für die bedienten Globals. Dazu ein Tabellentest in `cluster/specserver`. Kein
by_design-Eintrag nötig; ohne den Fix bleibt es eine Inkonsistenz nur für lokale Aufrufer.

## Befundliste

| ID | Stelle | Schwere | Kurz |
| --- | --- | --- | --- |
| — | Teil 1 (a) | none | Arm/Expiry/Commit/Rollback und ihre Reihenfolge unverändert; Post-Arm-Hook war in Produktion nie verdrahtet; `FailSafeStarting` vor dem Arm entspricht in der Wirkung matter.js' neuem Kontextobjekt |
| R1 | `cluster/core/general_commissioning.go:345-353` | low | Interface-Vergleich des Ports panikt bei gleichem, nicht vergleichbarem Typ |
| R2 | `bridge/pase_close.go:161-168`, `bridge/bridge.go:2527-2529` | low | Teil-Attach bei mehreren GC-Servern widerspricht „nothing is attached" |
| R3 | `cluster/core/general_commissioning.go:396-402`, `node/failsafe.go:84-88` | low | Panic in der Rolle (Host-Teilnehmer) überspringt den PASE-Close; unverändert seit Basis |
| H1 | `operational_credentials.go:897`, `commissioning_window.go:242-256` | low | bekannte Rest-Umgehungen (A66 → C6) |
| H2 | `bridge/bridge.go:2444-2461` | low | `AttachCommissioningWindow` nach Start nicht fest: Riegel, Fensterende, Zählung abschaltbar — fehlt in A66 |
| H3 | `cluster/core/general_commissioning.go:867` | low | exportiertes `Close` hält den Ablauf-Wächter an — fehlt in A66 |
| H4 | `node/node.go:1884-1891` | low | erster Satz der `Root`-Doc weiter als bis C6 wahr |
| Z1 | `failsafe_context.go:126`, `operational_credentials.go:612` | low | chip `:526` → `:558` |
| Z2 | `failsafe_context.go:127`, `operational_credentials.go:613` | low | matter.js `:252-260` → `:255-264` |
| Z3 | `general_commissioning.go:817`, `operational_credentials.go:249`, `bridge/pase_close.go:146` | low | Zeilen/Pin veraltet (`:90-116 at db91886c`; `:276-279, :313-315`; `:82-88`) |
| K1 | `general_commissioning_rollback.go:80, 93-94`, `general_commissioning.go:1259, 1342`, `operational_credentials.go:764` | low | Kommentare nennen entfernte Hooks / nil-Port |
| — | Teil 2 (N1) | none | geschlossen: Start weist ab, verdrahtete CASE-Sitzungen bedient |
| T1 | `notes/parity/by_design.md:1870` | low | Pfad `action/server/FabricAccessControl.ts` existiert nicht; richtig `interaction/` |
| T2 | `notes/parity/by_design.md:1872` | low | chip-Beleg: `SecureSession.cpp:161-168` + `NodeId.h:61-64` statt nur Vorgabewert |
| P1 | `cluster/specserver/write.go:51-55` | low | Global-Write direkt am Server → UnsupportedAttribute; auf dem Draht UNSUPPORTED_WRITE (`endpoint/dispatcher.go:595-599`) wie matter.js und chip |
