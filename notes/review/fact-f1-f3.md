# Faktnotiz F1/F3 (Fable-Lesung, 2026-12-07)

go-fabric wave-bc2 @ a5a328faf; matter.js @ db91886cbe74 (= parity/schema.json sourceCommit); connectedhomeip @ 6170af8461b1.
Nichts ausgeführt (keine Tests, kein Build) — alles unten ist Lesung. „Gemessen" = an der genannten Zeile gelesen; „Gefolgert" = Schluss daraus, nicht gelaufen.

Kurzurteil: **kein high, kein medium.** Vier low (Textpräzision / Konsistenz), Rest none.

## Referenzzeilen (gemessen)

matter.js `packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts`
- :73 `NodeSession.assert(session, "Failsafe may only be armed on a secure session")` — vor dem `try` (:76); NodeSession.assert wirft MatterFlowError (`packages/protocol/src/session/NodeSession.ts:528-531`).
- :82-88 `if (!isFailsafeArmed && windowStatus !== WindowNotOpen && !session.isPase) throw MatterFlowError(...)`; catch → BusyWithOtherAdmin.
- :90-95 extend bei armed; :99 `expiryLengthSeconds === 0` → Success; :101-107 `new ServerNodeFailsafeContext(...)`; :113 `commissioner.beginTimed(failsafe)`; :115 `await failsafe.construction`.
- Zwischen :82 und :113 steht im nicht-armed-Zweig kein `await` → matter.js hat dort kein Fenster.
- :219-269 commissioningComplete; :222 `(NodeSession.is(session) && session.isPase) || GroupSession.is(session)` → InvalidAuthentication; :233 NoFailSafe; :240-246 Fabric-Vergleich (`timedFabric` :240, `!==` :241).
- `packages/protocol/src/common/FailsafeTimer.ts:53-57` Fabric-Mismatch wirft MatterFlowError.
- `packages/protocol/src/common/FailsafeContext.ts`: Fabric in den Speicher `addFabric` :260; `persistFabrics` erst in completeCommission :146; rollback löscht (:278, :314). Kein „pending"-Zustand an Fabric (grep -i pending: FailsafeContext.ts nur ein Kommentartreffer :311, FabricManager.ts 0 Treffer) — negative Aussage, gemessen nur in diesen zwei Dateien.

matter.js `packages/protocol/src/interaction/FabricAccessControl.ts`
- :313 `fabricIndex: FabricIndex.NO_FABRIC` (Startwert des ISD).
- :320-327 PASE-Zweig: `subject.id === UNSPECIFIED_NODE_ID` (:320) → authMode Pase, isCommissioning; `isd.fabricIndex = fabricIndex` nur wenn `!== undefined && !== NO_FABRIC` (:325-327).
- :328-336 Gruppe: ohne Fabric MatterFlowError (:329-331). :337-341 Node/CASE ohne Fabric MatterFlowError.
- :294-299 „should never grant Administer privilege to a Group" (MatterFlowError).
- matter.js kennt für eine Sitzung nur „Fabric" oder „keine Fabric"; einen dritten Zustand „nicht auflösbar" gibt es nicht.

matter.js `packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts`
- NodeSession.assert an :106, :127, :278, :320, :483 (eine Gruppen-Sitzung fällt dort durch den assert); `#failsafeContext`-Getter :603-605 (nur „armed", kein Fabric-Vergleich; UpdateNOC vergleicht :358).

chip `src/app/FailSafeContext.h:76-79` `IsFailSafeArmed(accessingFabricIndex) = IsFailSafeArmed() && MatchesFabricIndex(...)`; :92-96 MatchesFabricIndex — kein Auth-Mode.

matter.js `packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts`
- :1594-1625 #storeConsent (Doc :1589-1593); :1604-1611 `this.internal.consents.set(peerAddress, {peerAddress, vendorId, productId, targetSoftwareVersion, maxBdxBlockSize, bdxAdditionalMrpDelay})` — kein failedAt im neuen Objekt.
- :1148 #failUpdate; :1164-1166 `if (consent.targetSoftwareVersion !== targetSoftwareVersion || consent.failedAt === undefined) queueEvent(updateFailed)`; :1167-1170 setzt failedAt nur beim ersten Fehlschlag.

## 1. M1 Reihenfolge beim Arm — none (ein low am Text, s. 6)

Gemessen: `handleArmFailSafe` general_commissioning.go:637: failSafeHolder (:648) → Lock → settleArmLocked (:672, nur Arm) → judgeAndStartLocked (:689) = judgeArmLocked (:828) → startFailSafeLocked (:834) → judgeArmLocked (:837) → Aufzeichnung (:788 ff.) im selben Halt. startFailSafeLocked (rollback.go:96) gibt g.mu nur in runFailSafeStartingLocked frei, gezählt als Rollback in flight; die Rückkehr hält g.mu wieder, bevor `expiryRollbacksDone` geschlossen wird.
- Bindung an :82-88 vor :101-107: **trägt** (auch :113 für beginTimed im Kommentar :803-808).
- Restfenster: **akzeptabel.** Gefolgert: ein zweiter Arm wartet in settleExpiryLocked auf `done` und bekommt g.mu erst nach der Aufzeichnung des ersten; nur ein Arm aus dem Kontext des Hooks selbst (expiryRollbackKey) wartet nicht, und den fängt das zweite Urteil (b). Was sich im Fenster ändern kann: (i) Fenster öffnet sich → CASE-Arm wird beim zweiten Urteil Busy, hat FailSafeStarting aber schon laufen lassen — die fällige Nachsorge, kein Zustand, den ein Abgewiesener nicht auch einen Moment früher ausgelöst hätte; (ii) Close → errGencommClosed (rollback.go:108); (iii) Disarm (kein settle) → findet nicht armed, No-op.
- fail-open: **keiner gefunden.** Jeder Fehlerpfad endet vor `g.failSafeArmed = true`. Cumulative-Cap-Busy (:771-779) und Start schließen sich aus (gefolgert: jede Disarm-Stelle setzt failSafeCumulativeStarted=false, :707, :1009, :1242, :1306, :1481). Einziger offener Arm: `g.sessions != nil &&` in (a) (:862) — ohne Port kein Fensterurteil; A-3 schließt das für den Bridge-Pfad (s. 5).

## 2. sessionSubject — none; ein low zur Konsistenz

Gemessen: bridge/subject.go:35-44 Null-Subject bei Fabric == FabricIndexUnresolvable, vor der PASE-Sonderstellung. resolveSessionFabric (subscribe.go:3330-3353) liefert Unresolvable nur bei unverdrahtetem Resolver — den Start jetzt ablehnt. node/security.go:636-654: PASE vor AddNOC → (0,true).
Gegen matter.js: :313/:320-327 geben einer PASE-Sitzung ohne Fabric NO_FABRIC und die implizite Admin-Rolle; „nicht auflösbar" gibt es dort nicht. Der Null-Subject ist **Regel des Moduls, strenger, nichts Gespiegeltes** — der Kommentar zitiert dafür auch nichts (richtig so). Ein Text „wie matter.js" trüge nicht; „matter.js kennt nur Fabric oder NO_FABRIC (:313, :325-327)" trägt. Die vorhandenen Zitate :337-341 und :320-327 tragen.
- **low** bridge/subscribe.go:3351 `idx, _ := resolver.FabricFor(sessionID)`: ein verdrahteter Resolver, der (0,false) antwortet, liest als Fabric 0; mit IsPASE=true wird daraus „PASE vor AddNOC" — genau die Behauptung, die subject.go:36-42 ausschließen will. Mit der node-Verdrahtung nicht erreichbar (beide aus demselben sessions.Get; gefolgert), nur mit einem inkonsistenten Host-Lookup. Fix-Richtung: `!ok` → FabricIndexUnresolvable (unbekannte Sitzung ist heute ohnehin Null-Subject, also kein Verhaltenswechsel auf dem legitimen Pfad).

## 3. failSafeHolder / FailSafeArmedFor / CommissioningComplete — none; ein low am Doc

Gemessen: Diff 2a753291c ändert für failSafeHolder nur: Gruppe (vorher Peer mit Fabric ≠ 0 → Halter, jetzt nicht) und ein AuthMode außerhalb des Enums. Internal, Null-Subject, CASE mit Fabric 0 wie vorher.
- opcreds (operational_credentials.go:777-779): Gruppe → FailsafeRequired. matter.js weist die Gruppe an denselben Kommandos per NodeSession.assert ab (:106/:127/:278/:320/:483) → gleiche Richtung, anderer Status, auf dem Draht unerreichbar (Administer, FabricAccessControl.ts:294-299).
- übrige Aufrufer: network_commissioning_thread.go:406, network_commissioning_wifi.go:1188, threadbr/management.go:290 (dort vorher schon isCASE, :337-339). Kein legitimer Aufrufer mit Gruppen-Subject (gefolgert: alle Kommandos Administer bzw. Manage+Timed).
- CommissioningComplete (:1160-1167): `sessFabric == 0 || AuthMode != CASE` → InvalidAuthentication = matter.js :222 (PASE oder GroupSession). **Trägt.**
- ArmFailSafe Nicht-Halter → UnsupportedAccess (:649-651); matter.js: assert :73 → MatterFlowError außerhalb des try. Kein Drahtunterschied (Gate davor).
- **low** general_commissioning.go:1535-1541 Doc von FailSafeArmedFor nennt es chips `IsFailSafeArmed(accessingFabricIndex)`; chip h:76-79 kennt keinen Auth-Mode, eine Gruppe der armierenden Fabric wäre dort „armed". Vorschlag, ein Satz: „Stricter than connectedhomeip for a group subject, which chip judges by its fabric alone (FailSafeContext.h:76-79): a group holds no fail-safe here." Ebenso :1573-1575 „the answers a peer gets are those of the fabric comparison before" gilt für die Gruppe nicht mehr → „a PASE or CASE peer".
- Nebenbei (nicht F1, Drift, low): `GeneralCommissioningServer.ts:216-265` (:1137) ist am Pin :219-269; `:242-247` (:1180) ist :240-246; `OperationalCredentialsServer.ts:602-604` (operational_credentials.go:772) ist :603-605.

## 4. refusesSubject — none

Gemessen: endpoint/dispatcher.go:324-326; sechs Eintritte (:298, :341, :429, :523, :780, :875). Vorher nur AuthModeNone abgewiesen, ein Wert außerhalb des Enums wurde bedient; jetzt nur Peer oder Internal. Kein Referenzzitat am Code, keines nötig.

## 5. Pflicht-Ports und A-3 — none

Gemessen: Start → assembleWithRequiredPorts (bridge.go:1200-1220: missingRequiredPorts :1206, dann reassembleLocked :1217 mit unattachedRootGeneralCommissioning :1766) → erst danach openTransports. **Fail-closed vor dem Socket.**
- Root bedient nur das angehängte Set (endpoint/materialize.go:72-74); bei `len(rootClusters) > 0` ersetzt die Bridge es (bridge.go:1745-1746), und jeder GeneralCommissioning darin hat den Port (AttachRootClusters → attachGeneralCommissioning, pase_close.go:162-169, sonst Fehler). Der Schluss „attached ⇒ Port" **trägt**.
- Legitime Pfade: node verdrahtet alle drei Resolver (node/security.go:636-654), bridgetest ebenso (bridgetest/ports.go:55-73). Ein eigener SessionLookup ohne `…Wired()`-Methode gilt als verdrahtet, wenn er das Interface trägt (subscribe.go:3396-3418). Konsumenten gelesen: openccu-loom 62595cf9, go-ha2fabric 6bc53a0, go-fabric-ui 316c50c, go-fabric-server 8a76538 — kein Treffer für AttachSessionLookup / OperationalSessionLookup / AttachRootClusters / ErrPortMissing (grep über *.go ohne Tests); keiner verdrahtet die Bridge direkt.
- Nicht abgedeckt (none, Host-Defekt): ein Host, der nach Start direkt `PublishClusterServers` auf dem Root der laufenden Topologie ruft; ein GeneralCommissioning auf einem Nicht-Root-Endpunkt.

## 6. Retired-Text — Referenzaussagen tragen; zwei low

- „as matter.js judges it (:82-88) before it builds the context (:101-107)" — **trägt**.
- „matter.js has no row left pending to compare with" — **trägt** als negative Aussage (s. oben; Beleg: FailsafeContext.ts:260 nur im Speicher, :146 persistiert erst beim Complete). Empfehlung: Beleg anhängen: „(the fabric is added in memory, `packages/protocol/src/common/FailsafeContext.ts:260`, and persisted by completeCommission, `:146`)".
- **low** „An arm answered BusyWithOtherAdmin runs no `FailSafeStarting`" gilt für das erste Urteil; ein Arm, der erst beim zweiten Urteil abgewiesen wird, hat den Start laufen lassen. Vorschlag für den Schlusssatz: „The start releases the lock, so the arm is judged again in the hold that records it; an arm refused only there — a window opened or another holder armed while the start ran — has run the start."
- **low** „`judgeArmLocked` before `startFailSafeLocked` in `cluster/core/general_commissioning.go`": startFailSafeLocked steht in general_commissioning_rollback.go:96; die Reihenfolge steht in `judgeAndStartLocked` (general_commissioning.go:827-841). Vorschlag: „— `judgeAndStartLocked` in `cluster/core/general_commissioning.go`".
- „With no window open, the start still runs …": auch ein PASE-Arm bei offenem Fenster läuft durch den Start; genauer „An arm the judgement lets through still runs …". (none/low)
- Test `TestRow_RefusedArmLeavesThePendingRow` (operational_credentials_row_test.go:669-730) prüft Busy, 0 Starts, Zeile bleibt pending, nicht armed; den letzten Arm nur als „nicht OK", nicht als FAILURE/errGencommArmFabricUnsettled (gemessen). Der Text sagt FAILURE — stimmt nach rollback.go:113-115 (gelesen), der Test nagelt es nicht fest.

## 7. F3 — Zitat trägt; :1164-1166 steht nicht im Code

- manager.go:2330-2332 `SoftwareUpdateManager.ts:1604-1611`: **trägt** für „das neue Consent-Objekt hat kein failedAt". Ebenso progress_test.go:373-376. `:1590-1625 (#storeConsent)` (manager.go:2313) trägt (Funktion :1594-1625, Doc davor).
- `:1164-1166` kommt in controller/internal/updates/*.go an HEAD **nicht vor** (grep). Sollte es an storeConsentLocked :2306-2308 („its failure is reported again (#failUpdate)") ergänzt werden: **es trägt** — updateFailed wird gemeldet, wenn die Consent-Version abweicht oder failedAt undefined ist.
- newUpdateLocked (:1194-1210) nennt sich selbst Go-only; matter.js hat dafür kein Gegenstück, und der Kommentar behauptet keines. none.
