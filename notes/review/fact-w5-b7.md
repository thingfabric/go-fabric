# Fact note W5 / B7 „IM-Subject" — Sicherheits- und Referenz-Gegenlesung

Gelesen: Worktree `go-fabric-w5-b7`, `56b049d74..fd375f0b6` (Go-Zeilen unten am HEAD `fd375f0b6`), nur Nicht-Test-Code
der genannten Sicherheitspfade; die Testmigration nicht.
matter.js am Pin `db91886c` (`parity/schema.json:7` = HEAD von `../matter.js`), connectedhomeip `6170af84` (= HEAD von
`../connectedhomeip`).
**Nichts ausgeführt** (keine Tests, kein chip-tool): alles unten ist gelesen. „Gemessen" heißt: an der genannten Zeile
gelesen. „Gefolgert" und „nicht geprüft" stehen so da.

Kurzurteil: **kein high. Ein medium (M1, Dokumentations-/Vertragsaussage, kein Netzweg), sechs low.** Kein Netzweg
erzeugt ein Internal- oder Null-Subject, das an ACL oder Fabric-Filter vorbeikommt; Gate-Reihenfolge und Status-Codes
sind für Netzanfragen unverändert.

## 1. Internal / Null-Subject auf einem Netzweg — fail-open?

**Ergebnis: nein. Schwere none.**

Wo ein Subject aus dem Netz entsteht (gemessen, vollständig per `grep AuthMode` über Nicht-Test-Code):

| Stelle | Erzeugt |
| --- | --- |
| `bridge/subject.go:23-35` `sessionSubject` | Null-Subject für Session 0, sonst CASE, PASE wenn `resolveSessionPASE` |
| `bridge/group_messaging.go:340-345` | `AuthModeGroup` mit `msg.FabricIndex`, Gruppe, `msg.LocalNodeID` |
| `bridge/subscription_reestablish.go:281-288` | `AuthModeCASE` aus dem persistierten Datensatz (persistiert wird nur Nicht-PASE mit Fabric 1..254 und NodeID ≠ 0, `subscription_persistence.go`) |
| `client/interaction/server.go:220-233` `requestSubject` | `AuthModeCASE`; davor weist `handler.go:77-82` Fabric 0 ab |

`contract.InternalSubject()` entsteht nur an lokalen Stellen: `bridge/bridge.go:1995` (Reassemble, `withoutValues`),
`bridge/receive_dispatch.go:1318` (`readCluster`, Snapshot, nie ausgeliefert), `:1543` (`rootHoldsFabric`),
`bridge/subscribe.go:3195, 3476, 3632, 3760` (Vergleichswerte von quiet/Event-Beobachtern), `node/served.go:134`,
dazu Server-Selbstlesungen in `cluster/`, `endpoint/`, `device/`, `node/`. Keiner dieser Werte wird als Antwort an
einen Peer gereicht; die Subscription-Reports lesen über `readAuthorizedResults` mit `target.subject` neu
(`bridge/subscribe.go:601-617`, `:1022`).

Abweisung von Internal und Null an jedem IM-Gate (gemessen):

| Gate | Beleg |
| --- | --- |
| zentrale Prüfung | `im/fabric_context.go:36-41` `checkSubjectACL`: `!IsPeer() || !HasAccessingFabric` → UNSUPPORTED_ACCESS, bevor der Checker gefragt wird |
| Read | `im/read_expansion.go:418-423` (Authority im ctx), `:485-487` (je Ergebnis); nur `IsPASE()` überspringt |
| Write | `im/write.go:380` `aclActive := !pase`; konkret `:494-496`, Wildcard über `authorizeWildcard` `:406-410`; ohne `AuthorizingWriter` und mit aktivem Gate fail-closed (unverändert) |
| Invoke | `im/invoke.go:911-914` (konkret), `:971-974` (Wildcard), `AuthorityAt`-Closure `:725-729` |
| Events | `im/read.go:845-851` `allowsAt`, `:884-895` `AuthorizeEventReports` |
| Gruppe | `im/group.go:109`, `:253` (`!IsGroup()` → nichts verarbeitet); `groupAuthorizer` → `checkSubjectACL` |
| Dispatcher | `endpoint/dispatcher.go:324-326` `refusesSubject` weist nur `AuthModeNone` ab (Internal wird bedient — gewollt, der lokale Akteur liest über den Dispatcher); `CheckACL` `:1688-1697` weist None **und** Internal ab |
| Bridge-Subscribe | `bridge/subscribe.go:629` (`readResultAuthorizer`), `:666` (`withReadAuthority`), `bridge/subscribe_dispatch.go:158-162` (`readDenialStatus`) — je `!IsPeer()` → verweigert |

Gefolgert: Der Dispatcher überschreibt den ctx-Stempel an jedem Eingang mit dem Parameter (`contract.WithSubject(ctx,
subject)` in `Read`, `AttributePathStatus`, `ReadAtEndpoint`, `WriteAuthorized`, `Invoke`, `InvokeAuthorized`), ein
liegengebliebener Internal-Stempel im ctx erreicht über den Dispatcher also keinen Server. Die Bridge-Schritte, die
das Subject aus dem ctx lesen (`applyWriteHeld` `write_hold.go:526`, `deferReportsFor` `receive_dispatch.go:1650`,
`readAuthorizedResults`), bekommen `writeCtx` / `invokeCtx` / `readCtx` mit gestempeltem Subject
(`receive_dispatch.go:624, 639, 809, 817`); fehlt der Stempel, ist es das Null-Subject und wird abgewiesen.

Testlücke (low, **L1**): `im/zero_subject_test.go:74` prüft Internal nur an `checkSubjectACL`. Kein Test hält, dass
`HandleReadRequest` / `HandleWrite` / `HandleInvokeRequest` / `AuthorizeEventReports` und `bridge.readResultAuthorizer`
ein **Internal**-Subject abweisen — genau die Eigenschaft, die den Dispatcher (der Internal bedient) vom IM-Gate
trennt. Fix: die Null-Subject-Tests je Gate um `contract.InternalSubject()` als zweiten Fall erweitern.

## 2. Subject-Bildung gegen matter.js / chip; PASE-Grant

**Ergebnis: stimmt überein, PASE-Grant unverändert. Schwere none, zwei low.**

Gemessen an den Referenzen:

- matter.js `packages/protocol/src/interaction/FabricAccessControl.ts:307-350` (`#getIsdFromMessage`): fehlendes
  Subject → Fehler „ACL checks require an authorized subject" (:317-319); `subject.id === UNSPECIFIED_NODE_ID` → PASE,
  `isCommissioning = true`, Fabric übernommen falls vorhanden (:320-327); Gruppe → Fabric Pflicht, AuthMode Group nur
  bei `hasValidMapping` (:328-336); Node → CASE, Fabric Pflicht, `subject.id` plus `catSubjects` (:337-348).
  Impliziter Administer: `:190-192` (`authMode === Pase && isCommissioning`), unabhängig vom Fabric-Index.
- matter.js `packages/protocol/src/session/NodeSession.ts:270-275` (`subjectFor`): `peerNodeId` + CATs als NodeIds.
- chip `src/access/AccessControl.cpp:431-440`: `authMode == kPase` → `CHIP_NO_ERROR` vor jeder Eintragsprüfung.
  `src/access/SubjectDescriptor.h:30-49`, `src/access/AuthMode.h:28-35`, `src/transport/GroupSession.h:51-58`
  (Gruppe: `kGroup`, Subject = Gruppen-ID, Fabric der Session).

go-fabric:

- PASE: `bridge/subject.go:28-30` setzt PASE allein aus `resolveSessionPASE` (`bridge/subscribe.go:3413-3426`,
  unverändert), mit dem Fabric der Session (0 vor AddNOC, das adoptierte danach). Grant: `IsPASE()` an den im-Gates,
  `endpoint/dispatcher.go:1690-1691`. Basis: `im.IsPASEFromContext(ctx)`, gestempelt aus demselben Resolver
  (`withSessionAuthMode`, entfernt). **Bedingung identisch zur Basis** und zu matter.js :190 / chip :434. Der
  fabric-scoped Write-/Invoke-Riegel ohne Fabric (`HasAccessingFabric`, `im/invoke.go:984`) gilt für PASE weiter.
- CASE: Fabric aus `resolveSessionFabric`, NodeID/CATs aus `resolveSessionSubject`, LocalNodeID aus `localNodeIDFor`
  — dieselben drei Resolver wie die Basis, jetzt an einer Stelle.
- Gruppe: Fabric, Gruppe, `HasValidMapping`, Endpunkte, LocalNodeID aus `groups.Message`; `checkGroupACL` bekommt
  `subject.Group` (`endpoint/dispatcher.go:1730-1751`), vorher aus dem ctx. Gleich.

Befunde:

- **L2 — `bridge/subject.go:27`, low.** Jede Session ≠ 0, die nicht PASE ist, wird `AuthModeCASE` genannt — auch eine
  unbekannte Session und eine, deren Fabric oder NodeID der Resolver nicht liefert (Fabric 0/255, NodeID 0). Kein
  fail-open: Fabric 0/255 scheitert an `checkSubjectACL`, und NodeID 0 trifft nur Einträge mit leerer Subject-Liste
  (`endpoint/dispatcher.go:1869-1872, 1890`), wie in der Basis. Aber das Etikett ist eine Konvention, kein gelesener
  Wert; matter.js wirft für CASE ohne Fabric (:339-341), chip lässt den Deskriptor leer
  (`SubjectDescriptor.h:35-36`, „kNone if no access"). Fix: `sessionSubject` gibt das Null-Subject zurück, wenn die
  Session nicht PASE ist und Fabric nicht in 1..254 liegt oder NodeID 0 ist; dann ist „CASE" eine Aussage.
  `caseauth.IsCASE` (`internal/caseauth/caseauth.go:22-25`) verlangt `Fabric != 0` — 255 ginge durch; mit dem Fix
  erledigt, sonst dort `im.HasAccessingFabric`-gleich prüfen (Zustand wie Basis, kein neuer Fehler).
- **L3 — `client/interaction/server.go:220-233`, low, teils nicht geprüft.** `requestSubject` setzt CASE fest und
  stützt sich auf `handler.go:77` (`FabricIndex() == 0` abgewiesen). Ob eine PASE-Session der Client-Seite je einen
  Fabric-Index ≠ 0 trägt, habe ich **nicht geprüft**; wenn ja, liefe sie als CASE mit NodeID 0 (wie in der Basis, die
  dort ebenfalls keine PASE-Marke setzte). Fix: im Handler zusätzlich `PeerNodeID() == 0` abweisen (wie
  `client/interaction/provider.go:162` es schon tut).

## 3. Gate-Reihenfolge und Status-Codes gegen `56b049d74`

**Ergebnis: für Netzanfragen unverändert. Schwere none.**

Gemessen am Diff je Datei:

- `im/invoke.go` `concrete` (:899-963) und `wildcardTarget` (:969-991): Reihenfolge ACL → Pfad → (unverändert
  dazwischen) → fabric-scoped ohne Fabric → Timed bleibt; geändert sind nur die Bedingungen `g.hasACL`,
  `g.hasPathChecker`, `g.hasTimed`, `g.hasPrivProvider` (entfallen, weil `im.Dispatcher` die Capabilities einbettet)
  und `g.timedKnown` / `g.largeKnown` (entfallen). Bridge und Client stempelten Timed und LargeMessage in der Basis
  bei jedem Invoke (`WithTimedInteraction`, `WithLargeMessageSession`, entfernt aus `receive_dispatch.go` und
  `client/interaction/server.go`), `known` war dort also immer wahr.
- `im/write.go`: `aclActive := !pase` (vorher `hasACL && !pase`, `hasACL` war konstant wahr über `aclCheckerOf`);
  `otherNode` ohne `hasLocalNodeID` — die Bridge stempelte LocalNodeID bei jedem Write (auch 0); `reachesWriteGates`
  ohne `known`. Status-Codes und Reihenfolge der Antworten unverändert.
- `im/read_expansion.go`: der `deniedReads`-Wrapper und `denyingACL` entfallen (ein Dispatcher ohne `ACLChecker`
  kompiliert nicht mehr); `prepare()` fragt `AttributePathStatus` jetzt immer — für `TopologyDispatcher` wie zuvor.
- `im/group.go`: `TimedRequestMismatch`, `InvalidAction`, `NeedsTimedInteraction`, `UnsupportedEndpoint`, `Busy`
  an denselben Stellen; `groupAuthorizer` ruft `checkSubjectACL` statt `CheckACL(…, 0, nil, …)` mit vorgeschaltetem
  `HasAccessingFabric` — gleiche Wirkung.
- `endpoint/dispatcher.go`: neu ist allein `refusesSubject` vor allem anderen in `Read`, `AttributePathStatus`,
  `ReadAtEndpoint`, `WriteAuthorized`, `Invoke`, `InvokeAuthorized` — trifft nur `AuthModeNone`, das kein Netzweg
  erzeugt (§1; Session 0 trägt kein IM). `CheckACL` :1688-1705: PASE → Success, None/Internal → UNSUPPORTED_ACCESS,
  dann Fabric 0/255 → verweigert, wie Basis. Timed-Write-Prüfung :624 an derselben Stelle.
- `bridge/subscribe.go`, `subscribe_dispatch.go`: dieselben Verweigerungen, `!hasACL` ersetzt durch `!IsPeer()`.

Verhaltensänderungen, die **nur lokale Aufrufer** treffen (kein Netzweg), siehe §5.

## 4. Gruppen-Handler mit Nicht-Gruppen-Subject → SUCCESS ohne Verarbeitung

**Ergebnis: vertretbar und gleich der Basis; die Kommentare sagen etwas anderes. Schwere low (L4).**

- Gemessen: `im/group.go:109-111` und `:253-255` geben `StatusSuccess` zurück (`Processed` bleibt false), die Basis tat
  dasselbe für einen fehlenden Gruppen-Stempel (`!ok || !canInvoke` bzw. `!ok || !canWrite`).
- Der Status geht nie aufs Kabel (eine Gruppennachricht wird nicht beantwortet); er erreicht nur das Debug-Log
  `matter.rx.group` (`bridge/group_messaging.go:383-386`), und `invokeOutcomeEvents` meldet nichts ohne `Processed`
  (`:420-422`).
- chip: `src/app/CommandHandlerImpl.cpp:696-738` — eine Gruppen-Invoke, deren Endpunkte die Prüfung nicht bestehen
  (`ValidateCommandCanBeDispatched`, :718-722, „keep trying the rest of the paths"), endet mit `Status::Success`;
  einen harten Fehler für „kein Gruppen-Subject" gibt es nicht, weil der Deskriptor dort aus der Session kommt
  (`GroupSession.h:51-58`). matter.js ebenso: der Gruppenzweig hängt an `Subject.isGroup(this.session.subject)`
  (`CommandInvokeResponse.ts:136`, `AttributeWriteResponse.ts:132`). Keine Referenz modelliert den Fall; er ist ein
  Aufruferfehler dieses Moduls.
- **L4 — `im/group.go:77-78` und `:169-170`, low.** Die Doc-Kommentare sagen „any other subject … is refused with
  UnsupportedAccess", der Code antwortet Success. Empfehlung (beste Form): den Code dem Kommentar angleichen —
  `GroupInvokeReport{Status: StatusUnsupportedAccess}` bzw. `StatusUnsupportedAccess`, `Processed` false —, weil der
  Fall seit `GroupDispatcher` der einzige verbliebene stille ist und im Log sonst wie eine verarbeitete Nachricht
  aussieht. Kabelverhalten bleibt gleich; `im/zero_subject_test.go:57-66` und die CHANGELOG-Zeile („a group handler
  processes nothing") passen mit. Mindestens aber: Kommentare korrigieren.

## 5. Lokale Zugriffe: eingeschränkte Sicht, Timed/LargeMessage, LocalNodeID

**Ergebnis: keine Regression auf einem Netzweg. Ein medium zur Aussage „fehlender Stempel = eingeschränkte Sicht".**

- **M1 — medium (Vertragsaussage falsch, kein Netzweg; gelesen, nicht ausgeführt).** Das Null-Subject hat
  `FabricFiltered == false`. Ein Server, den ein Host direkt mit bloßem Kontext liest, bedient damit die
  **ungefilterte** Anfrage-Lesung, und die ist für die Kern-Server das ganze, unmaskierte Listenbild:
  - `cluster/core/binding.go:299-303`: `!filtered` → `readPlain` (alle Bindings aller Fabrics);
  - `cluster/core/operational_credentials.go:1477-1479`: `!filtered || fabricIndex == 0` → `readPlain` (Fabrics und
    NOCs aller Fabrics, NOCs sind fabric-sensitive);
  - `cluster/core/access_control.go:776-783`: `default` → `unfilteredFabrics(ctx, 0)` → jede Fabric, die der Store kennt
    (`:870-879`).
  Das Maskieren fabric-sensitiver Felder einer ungefilterten Lesung ist Sache des Dispatchers
  (`endpoint/dispatcher.go:1154-1183` `fabricScopeFor`), den der direkte Aufruf umgeht — und der Dispatcher weist das
  Null-Subject ohnehin ab. Damit stimmen drei Aussagen nicht: `contract/subject.go:166-171` („shows no entry and
  withholds every fabric-sensitive field"), die CHANGELOG-Migration `CHANGELOG.md:279` („an empty list") und die
  Welle-Beschreibung „fehlender Stempel heißt eingeschränkte Sicht". Die **Schreibseite** hält (ACL
  `access_control.go:957-966` → UNSUPPORTED_ACCESS, Binding `binding.go:417-420`). Sicherheitswirkung gegenüber der
  Basis: keine (dort sah der bloße Kontext ebenfalls alles); aber die fail-closed-Eigenschaft, auf die sich Hosts und
  spätere Reviews berufen werden, besteht auf der Leseseite nicht.
  Fix: an einer Stelle, nicht je Server — z. B. `contract.Subject`-Methode `ScopedView() (fabric, filtered, internal)`,
  die für jedes Subject, das weder Peer noch Internal ist, `filtered = true` liefert, und die Server lesen
  `filtered/fabric/request` nur noch darüber (ersetzt die elf Zeilen
  `subject.FabricFiltered, subject.Fabric, !subject.IsInternal()`). Dazu ein Test je Kern-Server: bloßer Kontext liest
  ACL, Extension, Binding, Fabrics, NOCs leer. Erst dann stimmen Doc und CHANGELOG.
- Timed / LargeMessage immer angegeben (none): die drei Netzaufrufer setzen beide bei Invoke, Timed bei Write
  (`bridge/receive_dispatch.go:623, 800, 804`; `client/interaction/server.go:220-233`); Read/Subscribe tragen false,
  dort wird keines gelesen. Ein Drittaufrufer von `im.HandleInvokeRequest`, der früher nichts stempelte, bekommt jetzt
  für ein Timed-Kommando NEEDS_TIMED_INTERACTION und für ein Large-Message-Kommando die Ablehnung — strenger, im
  CHANGELOG als Signaturbruch genannt.
- Endpoint-Timed-Write nur für Peers (none): `endpoint/dispatcher.go:535` `timedKnown := subject.IsPeer()`; Basis:
  `known` nur wenn gestempelt, lokale Aufrufer stempelten nicht. Gruppe: `subject.Timed = false`
  (`im/group.go:260`) statt `WithTimedInteraction(ctx, false)` — gleich.
- LocalNodeID immer verglichen (none für Netzwege): Bridge stempelte LocalNodeID in der Basis bei Read, Write,
  Subscribe und Gruppen-Write immer (auch 0 für PASE ohne Fabric). Neu verglichen wird nur dort, wo die Basis nicht
  stempelte: `subjectRefusedEveryPath` (`bridge/subscribe.go:898`, Expansion mit `target.subject`) — ein
  Subscription-Pfad, der einen fremden Knoten nennt, liefert dort jetzt UnsupportedNode bzw. nichts. **Nicht geprüft**,
  ob `notServed` (`:904`) UnsupportedNode als „nicht bedient" zählt; falls nicht, ginge so ein Pfad in die
  „refused"-Zählung ein. Solche Pfade begründen schon beim Priming keine Subscription, daher low (**L5**): einen Fall
  in den vorhandenen reads-nothing-Tests ergänzen oder `notServed` um UnsupportedNode erweitern.
- **L6 — `endpoint/dispatcher.go:2108-2111` `appendListValue`, low (Verhaltensänderung, lokal).** Basis: die
  Lesung des aktuellen Werts lief immer als Anfrage, gefiltert auf den Fabric aus dem ctx (0 für einen lokalen
  Schreiber). Jetzt bleibt ein Internal-Subject Internal (nur `FabricFiltered = true` wird gesetzt, das die Server bei
  Internal nicht lesen): ein lokaler List-Append über den Dispatcher hängt an die Einträge **aller** Fabrics an und
  schreibt das Ganze als lokalen Write. Gefolgert: das ist für den lokalen Akteur das richtigere Verhalten (vorher
  wäre an eine leere Liste angehängt und die Liste ersetzt worden), aber es ist eine nicht genannte Änderung und ohne
  Test. Für Peers unverändert. Fix: ein Test „lokaler Append behält die Einträge der anderen Fabrics" und ein Satz
  im Kommentar von `appendListValue`.

## 6. by_design-Kandidat „AuthModeInternal als lokaler Akteur"

**Es gibt die matter.js-Stelle; der Kandidat ist enger zu fassen. Schwere none (Zitat-Befund low).**

- matter.js modelliert den lokalen Akteur (gemessen):
  `packages/protocol/src/action/server/AccessControl.ts:203-209` — `LocalActorSession = { fabric?: undefined;
  subject?: undefined }`, Kommentar „A local actor session has no authenticated subject and access controls are
  bypassed"; `:38-42` `hasLocalActor`: `session?.subject === undefined`; die Umgehungen `:251, 259, 267, 279, 321,
  343, 359, 375, 393, 401, 407, 414, 460, 488`; Timed nur für Remote (`:295, :306`). Knotenseite:
  `packages/node/src/behavior/context/server/LocalActorContext.ts:27`. Die ACL-Prüfung selbst lehnt ein fehlendes
  Subject ab: `FabricAccessControl.ts:317-319`.
- chip: `src/access/AuthMode.h:31` `kInternalDeviceAccess` („Not part of an external interaction"),
  `src/data-model-providers/codegen/CodegenDataModelProvider_Write.cpp:136-141` (interner Write mit weniger Prüfung).
- Also: „lokaler Akteur umgeht Zugriffskontrolle, liest ungefiltert" ist **gespiegelt**, kein by_design-Eintrag.
  Die bewusste Abweichung ist die Form: bei matter.js **ist** das fehlende Subject der lokale Akteur (`:38-42`, auch
  eine fehlende Session zählt), hier ist das fehlende Subject niemand und wird abgewiesen; der lokale Akteur muss
  sich nennen. Das folgt chip (`SubjectDescriptor.h:35-36` `authMode = kNone`, „kNone if no access"; `AuthMode.h:31`
  als eigener Wert). Vorschlag für den Eintrag: „BD-Matter-MissingSubjectIsNoOne — matter.js AccessControl.ts:38-42,
  :203-209 liest ein fehlendes Subject als lokalen Akteur; go-fabric liest es als AuthModeNone und weist es ab, der
  lokale Akteur ist AuthModeInternal (chip AuthMode.h:31, SubjectDescriptor.h:35-36). Grund: in Go ist der fehlende
  Stempel der Nullwert jedes vergessenen Arguments; als lokaler Akteur gelesen wäre er fail-open." Der Eintrag ist
  erst nach M1 ganz wahr (Leseseite).
- **L7 — `contract/subject.go:84`, low.** „Subject.Group (Subject.ts:9)": Zeile 9 ist die Union
  `export type Subject = Subject.Node | Subject.Group`; das Interface `Group` mit `id`, `hasValidMapping`, `endpoints`
  steht `Subject.ts:40-45`. Fix: Zitat auf `:40-45` stellen. Die übrigen neuen Zitate in `contract/subject.go` habe
  ich nachgezählt und sie treffen: `AccessControl.ts:162-201` (:173, :179, :184, :189, :200), `:206-209`,
  `SubjectDescriptor.h:30-49` (:33, :36, :41, :44), `AuthMode.h:28-35`, `AccessControl.cpp:434-440`.

## Befundliste

| ID | Stelle | Schwere | Kurz |
| --- | --- | --- | --- |
| M1 | `cluster/core/{binding.go:299-303, operational_credentials.go:1477-1479, access_control.go:776-783}`, `contract/subject.go:166-171`, `CHANGELOG.md:279` | medium | Bloßer Kontext (Null-Subject, `FabricFiltered=false`) liest fabric-scoped Listen ganz; „eingeschränkte Sicht" gilt nur für Writes. Kein Netzweg. |
| L1 | `im/zero_subject_test.go` | low | Kein Test, dass die im-Handler und Bridge-Gates ein Internal-Subject abweisen |
| L2 | `bridge/subject.go:27`, `internal/caseauth/caseauth.go:24` | low | „CASE" als Default für alles Nicht-PASE; Fabric 255 besteht `IsCASE` (wie Basis) |
| L3 | `client/interaction/server.go:220`, `handler.go:77` | low | CASE fest gesetzt; PeerNodeID 0 nicht abgewiesen (PASE-mit-Fabric clientseitig nicht geprüft) |
| L4 | `im/group.go:77-78, 109, 169-170, 253` | low | Kommentar „refused with UnsupportedAccess", Code Success; angleichen |
| L5 | `bridge/subscribe.go:898-905` | low | LocalNodeID jetzt in der reads-nothing-Expansion verglichen; `notServed` für UnsupportedNode nicht geprüft |
| L6 | `endpoint/dispatcher.go:2108-2111` | low | Lokaler List-Append liest jetzt alle Fabrics (Änderung, ungetestet, unerwähnt) |
| L7 | `contract/subject.go:84` | low | Zitat `Subject.ts:9` → `:40-45` |

Fragen 1-3: none. Frage 4: vertretbar (L4). Frage 5: M1, L5, L6. Frage 6: matter.js-Stelle vorhanden
(`AccessControl.ts:203-209`, `:38-42`); Eintrag als Abweichung der Form, nicht des Verhaltens.

## Nachlese (Fixes `fd375f0b6..116b5d17c`, gelesen am HEAD `116b5d17c`)

Gelesen: nur der Diff der genannten Pfade plus die Aufrufer, die er berührt. **Nichts ausgeführt** (kein Test, kein
chip-tool). „Gemessen" = an der Zeile gelesen; „gefolgert" und „nicht geprüft" stehen so da. Referenzen: matter.js
`db91886c` (= HEAD `../matter.js`), connectedhomeip `6170af84` (= HEAD `../connectedhomeip`).

Kurzurteil: **M1, L1–L7 geschlossen. Kein neues fail-open. Ein neuer medium (N1, fail-closed-Regression auf dem
CASE-Netzweg für Hosts ohne Subject-Resolver, aus dem L2-Fix), zwei low (N2, N3), eine Notiz (N4).**

### Frage 1 — sind die Befunde geschlossen?

| ID | Urteil | Beleg (gemessen) |
| --- | --- | --- |
| M1 | geschlossen | `contract/subject.go:152-168` `FabricView`: Internal → `(0,false,false)`, Peer → `(Fabric, FabricFiltered, true)`, sonst `(0,true,true)`. Umgestellt: `cluster/core/access_control.go:761, 768`, `binding.go:300`, `operational_credentials.go:1452`, `group_key_management.go:883`, `groupcast.go:365`, `scenes_management.go:852`, `icd_management.go:944`, `messages.go:251`, `ecosystem_information.go:138`, `ota_software_update_requestor.go:503`, `cluster/camera/{provider.go:874, pushtransport.go:1098, requestor.go:410}`. Tests `cluster/core/missing_subject_read_test.go` (Acl, Binding, Fabrics, NOCs, CurrentFabricIndex, je mit Internal-Gegenprobe), `contract/subject_test.go:66-92`. Doc `contract/subject.go:184-190` und CHANGELOG-Migration stimmen jetzt mit dem Code. Rest: N2, N4. |
| L1 | geschlossen | `im/zero_subject_test.go:25` führt `InternalSubject()` in der Fallliste von Read/Write/Invoke/Gruppe/Events (`:29-107`); `bridge/zero_subject_test.go:36-53` für `readResultAuthorizer`, `withReadAuthority`, `readDenialStatus`. |
| L2 | geschlossen (mit Nebenwirkung N1) | `bridge/subject.go:34-41`; `internal/caseauth/caseauth.go:24` `Fabric.IsValid()` (`datatype/datatype.go:50`: 1..254); Tests `bridge/zero_subject_test.go:74`, `caseauth_test.go:30`. |
| L3 | geschlossen | `client/interaction/handler.go:79`; der Verweis auf `provider.go` trifft (`client/interaction/provider.go:161-166`). Jede CASE-Sitzung der Client-Seite setzt `PeerNodeID` (`client/handshake/case.go:190, 199, 262, 331`, `server.go:372, 478, 549`) — gefolgert: keine gültige CASE-Sitzung wird abgewiesen. |
| L4 | geschlossen (Mindestvariante: Kommentare, Code bleibt Success) | `im/group.go:77-80, 109-113, 174-175, 256-258`. Zitat siehe Frage 3. |
| L5 | geschlossen durch Test | `bridge/subscribe_reads_nothing_test.go` `TestSubjectReadsNothingCountsNoPathOfAnotherNode` (konkret und Wildcard, mit Kontrolle). `notServed` selbst ist unverändert; dass der Test grün ist, habe ich nicht ausgeführt. |
| L6 | geschlossen | Kommentar `endpoint/dispatcher.go:2101-2105`, Test `endpoint/append_fabric_scope_test.go` `TestLocalListAppendKeepsEveryFabricsEntries`. Durch `FabricView` gilt es jetzt auch für die Server, die vorher `subject.FabricFiltered` roh lasen (Groupcast, Scenes, GroupKeyManagement, AuxiliaryACL): Internal bleibt ungefiltert, was immer `appendListValue` setzt. |
| L7 | geschlossen | `contract/subject.go:84` → `Subject.ts:40-45`; am Pin gelesen (`packages/protocol/src/action/server/Subject.ts:40-45`, Interface `Group`). |

### Frage 2 — neues fail-open, Regression auf einem Netzweg, leere interne Lesung?

**Kein fail-open** (gemessen): alle drei Änderungen an der Subject-Bildung verengen (`sessionSubject` gibt häufiger das
Null-Subject, `IsCASE` weist 255 ab, der Client-Handler weist NodeID 0 ab); `FabricView` zeigt keinem Subject mehr als
vorher.

**PASE bleibt** (gemessen): `bridge/subject.go:30-34` — die Prüfung steht hinter `!s.IsPASE()`; eine PASE-Sitzung mit
Fabric 0 (vor AddNOC) und NodeID 0 behält `AuthModePASE`. `FabricView` gibt für PASE `(Fabric, FabricFiltered, true)`,
also dasselbe Tripel wie vor dem Fix; der AddNOC-Pfad liest `SubjectOf(ctx).Fabric` roh
(`operational_credentials.go:790, 952, 1125, 2002`), unberührt.

**Gültige CASE-Sitzung über `node`** (gemessen): `node/security.go:635-647` verdrahtet Fabric- und Subject-Resolver;
der Subject-Resolver liefert `entry.Session.PeerNodeID()`, das der Sitzungsmanager aus dem Handshake setzt
(`secure/operational/manager.go:1338, 1506, 2246`). Gefolgert: ≠ 0 für jede etablierte CASE-Sitzung, auch die
wiederaufgenommene. Die vier Konsumenten bauen kein eigenes `SessionLookup` (grep `NewOperationalSessionLookup`,
`WithSubjectResolver`, `SubjectFor(`: kein Treffer in `openccu-loom` @ `62595cf9`, `go-ha2fabric` @ `6bc53a0`,
`go-fabric-ui` @ `316c50c`, `go-fabric-server` @ `8a76538`) — sie sind nicht betroffen.

- **N1 — medium (fail-closed-Regression auf dem CASE-Netzweg; gelesen, nicht ausgeführt).**
  `SessionSubjectResolver` ist eine **optionale** Fähigkeit des `SessionLookup` (`bridge/handlers.go:1618-1627`:
  „Returning (_, _, false) … the ACL gate then matches only ACEs whose Subjects list is empty"; ebenso
  `bridge/subscribe.go:3359-3366`). Ohne sie liefert `resolveSessionSubject` `(0, nil)`
  (`bridge/subscribe.go:3375-3378`; `OperationalSessionLookup.SubjectFor` ohne Closure `bridge/handlers.go:1797-1800`),
  und seit dem L2-Fix macht `bridge/subject.go:34` daraus das Null-Subject: **jede** CASE-Anfrage einer solchen Bridge
  wird mit UNSUPPORTED_ACCESS abgewiesen. Vor dem Fix lief sie als CASE mit NodeID 0 und traf die ACEs mit leerer
  Subject-Liste — das dokumentierte Verhalten. Betroffen, gemessen: `bridge/bridgetest/ports.go:54-72`
  (`AttachRequiredPortsUnenforcedACL`, öffentliche API, „wired as a host without the node facade wires them") verdrahtet
  Fabric- und PASE-Resolver, **keinen** Subject-Resolver — mit diesen Ports wird jetzt keine CASE-Anfrage mehr bedient,
  obwohl `UnenforcedACL` „grants every operational request" verspricht (`ports.go:33-35`). Ebenso jeder Host mit
  eigenem `SessionLookup` ohne die Fähigkeit. Kein Test deckt es: die Aufrufer des Helfers
  (`bridge/required_ports_test.go`, `bridge/bridgetest/*_test.go`, `endpoint/pending_commit_g10_test.go`) — ob einer
  eine CASE-Anfrage fährt, **nicht geprüft**. Im CHANGELOG nicht genannt (der Diff ändert dort nur die M1-Zeile).
  Fix (beste Form): die Fähigkeit wird Pflicht — `Start` weist ein `SessionLookup` ohne verdrahteten Subject-Resolver
  mit einem `ErrPortMissing`-Fehler ab (wie `FabricResolutionWired`, `bridge/subscribe.go:3342`), der Fehler fällt
  dann beim Start an und nicht als stille Verweigerung jeder Anfrage; `bridgetest/ports.go` verdrahtet
  `WithSubjectResolver`; die Doc-Kommentare `handlers.go:1618-1624`, `:1701-1704`, `subscribe.go:3359-3366` und die
  Portliste in `bridge/bridge.go` sagen „Pflicht"; CHANGELOG-Zeile (Bruch für Hosts mit eigenem Lookup); ein Test
  „CASE-Read über `AttachRequiredPortsUnenforcedACL` wird bedient". Mindestens: Helfer verdrahten, Kommentare und
  CHANGELOG richtigstellen. Eine Pflicht-Port-Entscheidung ist keine Lockerung, also keine Owner-Frage; sie gehört
  unter „Angenommene Entscheidungen".
- Status auf dem Netzweg für die neu als Null-Subject geführten Sitzungen (Fabric 0/255 ohne PASE): vorher
  UNSUPPORTED_ACCESS aus `checkSubjectACL`, jetzt UNSUPPORTED_ACCESS aus `!IsPeer()` an denselben Gates
  (`im/fabric_context.go:36-41`) — gefolgert gleich; je Gate nicht einzeln nachgerechnet.

**Interne Lesungen** (gemessen, grep `readScoped(|readFabrics(|matterReadWithCtx(|auxiliaryACLRead(` und
`context.Background()` in den umgestellten Servern): Der Fix ändert nur das Tripel für Subjects, die weder Peer noch
Internal sind, und dort nur `filtered` (false → true) — `request` war für das Null-Subject schon vorher true. Die
bare-Kontext-Aufrufer der betroffenen Funktionen sind umgestellt: `group_key_management.go:272`
(`dropMappingsToKeySet0`, einziger Aufrufer von `readFabrics` außerhalb von `matterReadWithCtx`), `:733` (`readPlain`),
`scenes_management.go:818` (`readPlain`). `loadHeld`/`markTableHeld` (`group_key_management.go:269, 273, 281-313`)
listen über den Store, nicht über `readFabrics`. `access_control.go:696, 720` (`localListRead`, `auxiliaryACLRead(…,
true)`), `groupcast.go:356`, `ecosystem_information.go:132` gehen mit festen Argumenten am Subject vorbei.
`general_diagnostics.go:548` liest `.Fabric` roh (0), unverändert. Die übrigen `context.Background()`-Stellen
(`MatterDropFabric`, `removeScenesFor…`, `fabricRemoved`, `settleOwed…`) rufen keine der umgestellten Lesungen —
gefolgert aus der Aufruferliste, die Rümpfe nicht einzeln gelesen. **Keine fälschlich leere interne Lesung gefunden.**
Nicht geprüft: Aufrufer außerhalb von `cluster/core` und `cluster/camera`, die `MatterRead` eines dieser Server mit
bloßem Kontext rufen (der grep über `.MatterRead(` im Nicht-Test-Code zeigt nur Durchreichungen des eigenen ctx und
`endpoint/dispatcher.go:1106, 2117`, beide gestempelt).

- **N2 — low.** „Every server reads that view through one method" (CHANGELOG-Migration; `contract/subject.go:152-153`
  „the one reading every server applies") stimmt nicht ganz: `cluster/tls/certificates.go:878`,
  `cluster/tls/client.go:517` und `cluster/jointfabric/datastore.go:997` lesen weiter `subject.Fabric,
  !subject.IsInternal()` roh. Für den bloßen Kontext ist das Ergebnis gleich (Fabric 0 → kein Eintrag bzw.
  `admits(ctx, 0)`); nur ein handgebautes `Subject{Fabric: n}` ohne AuthMode sähe dort Fabric n, wo `FabricView` 0
  sagt (`contract/subject_test.go:84`, Fall „none with a fabric"). Kein Netzweg. Fix: die drei Stellen auf
  `FabricView` stellen, oder den Satz auf „die Kern- und Kamera-Server" verengen.

### Frage 3 — by_design, Kommentare, Zitate

Alle am Pin nachgelesen, alle treffen (gemessen):

| Zitat im Diff | Am Pin |
| --- | --- |
| `bridge/subject.go:37-38` matter.js `FabricAccessControl.ts:337-341` | `:337` `else if (Subject.isNode(subject))`, `:339-341` wirft „Case session must be associated with a fabric" |
| `bridge/subject.go:39` chip `SubjectDescriptor.h:35-36` | `:35` „Holds AuthMode of subject(s), kNone if no access.", `:36` `AuthMode authMode = AuthMode::kNone;` |
| `im/group.go:80, 113` chip `CommandHandlerImpl.cpp:696-738` | Schleife über die Mappings, `:718-722` „keep trying the rest of the paths", `:738` `return Status::Success;` |
| `contract/subject.go:84` `Subject.ts:40-45` | Interface `Group` (`kind`, `id`, `hasValidMapping`, `endpoints`) |
| `by_design.md` `AccessControl.ts:38-42`, `:203-209` | `hasLocalActor` … `session?.subject === undefined`; Kommentar wörtlich „A local actor session has no authenticated subject and access controls are bypassed", Typ `:206-209` |
| `by_design.md` chip `SubjectDescriptor.h:35-36`, `AuthMode.h:31` | wie oben; `:31` `kInternalDeviceAccess = 1 << 4, // Not part of an external interaction` |

Der Eintrag `BD-Matter-MissingSubjectIsNoOne` (`notes/parity/by_design.md:1854-1862`) entspricht dem Vorschlag aus §6:
Abweichung der Form, Verhalten des lokalen Akteurs gespiegelt, Grund fail-open des Nullwerts; die Leseseite ist mit
M1 jetzt wahr. Der L4-Kommentar gibt die Notiz richtig wieder (chip endet mit Success, keine Referenz modelliert den
Fall).

- **N3 — low (Kommentar).** `bridge/subject.go:35-39` begründet beide Bedingungen (kein Fabric, kein Peer-Knoten) mit
  zwei Zitaten, die nur die erste tragen. Für NodeID 0 sagt matter.js etwas anderes: `subject.id ===
  UNSPECIFIED_NODE_ID` ist dort der PASE-Zweig (`FabricAccessControl.ts:320-327`, §2 dieser Notiz). Dass go-fabric
  PASE aus der Sitzung liest und NodeID 0 ohne PASE abweist, ist strenger und richtig, aber kein „wie matter.js".
  Fix: ein Halbsatz „the missing peer node is this module's own condition: matter.js reads node id 0 as the PASE
  subject (:320-327), here PASE comes from the session".
- **N4 — Notiz.** Der Log-Schlüssel `matter.controller.interaction.served_request_without_fabric`
  (`client/interaction/handler.go:80`) deckt jetzt auch „ohne Peer-Knoten". Kein Extension-Fall in
  `missing_subject_read_test.go` (gleicher Zweig wie Acl, `access_control.go:764-768`); GroupKeyMap, Scenes,
  Groupcast, ICD, Messages ohne eigenen Bare-Kontext-Test — durch `contract/subject_test.go` an der einen Stelle
  gehalten.

### Befundliste Nachlese

| ID | Stelle | Schwere | Kurz |
| --- | --- | --- | --- |
| N1 | `bridge/subject.go:34`, `bridge/handlers.go:1618-1627, 1797-1800`, `bridge/bridgetest/ports.go:54-72` | medium | L2-Fix macht den optionalen Subject-Resolver faktisch zur Pflicht: ohne ihn wird jede CASE-Anfrage abgewiesen (fail-closed); Testhelfer, Doc und CHANGELOG sagen es nicht |
| N2 | `cluster/tls/certificates.go:878`, `cluster/tls/client.go:517`, `cluster/jointfabric/datastore.go:997`, CHANGELOG | low | „every server … one method" stimmt für drei Stellen nicht; kein Netzweg |
| N3 | `bridge/subject.go:35-39` | low | Zitate tragen nur die Fabric-Bedingung; NodeID 0 ist bei matter.js der PASE-Zweig |
| N4 | `client/interaction/handler.go:80`, `missing_subject_read_test.go` | Notiz | Log-Schlüssel, Extension-Testfall |
