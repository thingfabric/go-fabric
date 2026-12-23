# Faktnotiz: die neun medium-Befunde aus dem Opus-Review von PR 2

Stand: go-fabric a76c59c1f, matter.js db91886cb, connectedhomeip 6170af8461b (alle drei per `git rev-parse` gelesen).
Konsumenten für C-3 gegriffen bei: openccu-loom 62595cf9, go-ha2fabric 6bc53a0, go-fabric-ui 316c50c, go-fabric-server 8a76538.

**Gemessen** = von mir ausgeführt (Sondentest per `go test -overlay` oder Sondenmodul im Scratchpad) oder als Zeile gelesen.
**Gefolgert** = aus dem Code abgeleitet, nicht ausgeführt.

| Befund | Urteil | Schwere |
| --- | --- | --- |
| A-1 | bestätigt, kein fail-open | medium bleibt |
| A-2 | bestätigt (gefolgert) | eher low |
| B-1 | bestätigt (gemessen) | medium bleibt |
| B-2 | bestätigt (gemessen) | medium bleibt, unterer Rand |
| C-1 | bestätigt (gemessen) | medium bleibt, unterer Rand |
| C-2 | bestätigt (gemessen), nicht im Repo auslösbar | low |
| C-3 | bestätigt (gemessen), Fix (a) falsch | low |
| C-4 | bestätigt (gemessen) | medium bleibt |
| C-5 | Szenario teils falsch, Rest bestätigt | low |

---

## A-1 Pflicht-Ports: Fabric- und PASE-Resolver

**Urteil:** bestätigt. Schwere medium bleibt. Kein fail-open.

Gemessen (gelesen):
- `bridge/bridge.go:1218-1222` prüft nur `ErrSessionLookupMissing` und `subjectResolutionWired`.
- `FabricResolutionWired` wird außer in `bridge/subscribe.go:3342` nirgends gefragt (`git grep`). `Start` fragt es nicht.
- Ohne Fabric-Resolver liefert `resolveSessionFabric` 255 (`subscribe.go:3344-3354`).
- `sessionSubject` verwirft 255 nur für Nicht-PASE (`bridge/subject.go:35`). Ein PASE-Subject behält `Fabric: 255`.
- `AccessingFabric` gibt dafür (255, true) zurück (`contract/subject.go:164-169`), `failSafeHolder` ebenso (`cluster/core/general_commissioning.go:1513-1519`). ArmFailSafe nimmt 255 als Halter (`:648`).
- Der Doc-Satz `bridge/handlers.go:1688-1691` ist falsch: `CheckACL` verweigert Fabric 0 ohne PASE (`endpoint/dispatcher.go:1698-1707`).
- `node/security.go:636,648` verdrahtet beide Resolver. Betroffen ist nur ein Host, der die Bridge direkt verdrahtet.

Gefolgert:
- Kein fail-open. Der Administer-Grant hängt am Auth-Modus PASE (`dispatcher.go:1689-1691`), nicht an der Fabric. CASE mit 255 wird verweigert (`dispatcher.go:1698`).
- Ohne PASE-Resolver wird jede PASE-Sitzung zum Null-Subject, die Inbetriebnahme scheitert.
- Die Folge ist fail-closed ohne Diagnose, plus ein falscher Fabric-Index 255 in den Servern. Nicht ausgeführt.

Referenz:
- matter.js `packages/protocol/src/interaction/FabricAccessControl.ts:320-327`: Ein PASE-Subject bekommt nur dann einen Fabric-Index, wenn die Sitzung einen hat, sonst bleibt `NO_FABRIC` (`:313`).
- `:189-191`: Der implizite Grant hängt an `authMode === Pase && isCommissioning`.
- `packages/protocol/src/common/FailsafeContext.ts:58`: Der Fail-Safe bindet an `session.fabric`. Vor AddNOC ist das bei PASE `undefined`.
- `packages/protocol/src/common/FailsafeTimer.ts:53`: Der Re-Arm vergleicht die Fabric-Indizes.
- `packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:83-87, 91-95`: CASE darf bei offenem Fenster nicht scharf schalten; `extend` bekommt `session.fabric`.
- matter.js kennt kein „Fabric unbekannt“. 255 ist ein Go-eigener Wert.

Fix-Richtung: Der Vorschlag ist richtig, mit einer Präzisierung.
1. `missingRequiredPorts` verlangt `SessionFabricResolver` samt `FabricResolutionWired()` und `SessionPASEResolver`. Je ein eigener Sentinel wie `ErrSessionSubjectResolverMissing`, jeder wrappt `ErrPortMissing`.
2. `OperationalSessionLookup` trägt `IsPASE` unbedingt. Es braucht also ein `PASEResolutionWired()` nach dem Muster der beiden anderen.
3. `sessionSubject` gibt bei `Fabric == FabricIndexUnresolvable` auch für PASE das Null-Subject zurück. Nicht auf 0 normalisieren: 0 behauptet „vor AddNOC“, bekannt ist nur „nicht auflösbar“.
4. Doc-Satz `handlers.go:1688-1691` korrigieren, Test in `required_ports_test.go`.

---

## A-2 TimeSynchronization: MatterClose gegen runLocked

**Urteil:** bestätigt, aber nur gefolgert. Schwere eher low.

Gemessen (gelesen):
- `MatterClose` gibt `t.mu` frei, bevor es `t.life.Close` ruft (`cluster/core/time_synchronization_features.go:715-720`).
- `runLocked` setzt `started`, ruft `life.Start()` und `life.Detach(ctx)` (`:703-706`).
- `Life.Close` nullt den Kontext erst in seinem eigenen Aufruf (`internal/serverlife/serverlife.go:92-95`).
- `MatterClose` wird nur für einen Server gerufen, den die Topologie nicht mehr trägt (`bridge/bridge.go:3143-3153`).
- TimeSynchronization nutzt `life.Go` nicht (grep: nur `Start`, `Detach`, `Close`).

Gefolgert:
- In der Lücke hängt `lifeCtx` am alten Kontext, den `Close` danach abbricht. Ergebnis: `started == true` mit totem `lifeCtx`.
- Das Fenster liegt zwischen zwei Anweisungen. Es braucht einen laufenden Befehl an einen Server, der gerade aus der Topologie fällt.
- Die Folge trifft nur das Speichern in `settleLocked` aus dem Timer. Der Zustand im Speicher bleibt richtig.
- Nebenwirkung: Der Übergangstimer bleibt an einem geschlossenen Server scharf.

Referenz: keine. Der Lebenszyklus ist Go-eigen.

Fix-Richtung: Der Vorschlag (`Cancel()` unter `t.mu`, Warten außerhalb) ist richtig. Kleinster Fix hier: `t.life.Close(ctx)` in `MatterClose` unter `t.mu` rufen. Das ist sicher, weil der Server kein `life.Go` nutzt und die Lock-Reihenfolge `t.mu → life.mu` in `runLocked` schon besteht. Wird C-4 ohnehin umgebaut, die Teilung dort mitnehmen. Regressionstest mit Haken zwischen Unlock und Close.

---

## B-1 Fortschritt ohne `transfer_started` nach Retarget

**Urteil:** bestätigt. Schwere medium bleibt.

Gemessen (eigener Overlay-Test `fable-ov/zz_fable_test.go`, `TestFableRetargetAfterFail`):
- Ereignisfolge `[queued transfer_started failed queued transfer_progress]`.
- Der Eintrag steht danach auf `target=3 ended=false started=true`.
- `retargetLocked` setzt nur `progressEnded` und `progressAt` zurück (`controller/internal/updates/manager.go:1187`).

Referenz:
- matter.js `SoftwareUpdateManager.ts:487-507` (`#retarget`) entspricht dem Go-Code.
- matter.js kennt nur `updateAvailable`, `updateApplying`, `updateDone`, `updateFailed` (`:2285-2309`). `transfer_started` und `transfer_progress` sind Go-eigen; matter.js gibt hier nichts vor.
- Verletzt wird der eigene Vertrag in `controller/softwareupdate/events.go:29, :86`.

Fix-Richtung: Der Vorschlag ist richtig. In `retargetLocked` beim Versionswechsel auch `e.transferStarted = false`. Den Kommentar an `transferStarted` (`manager.go:331-333`) anpassen: Ein Retry derselben Version lässt die Marke, ein neues Ziel löscht sie.

---

## B-2 Kein Fortschritt nach erneuter Zustimmung zur selben Version

**Urteil:** bestätigt. Schwere medium bleibt, am unteren Rand (Go-eigene Beobachtbarkeit).

Gemessen (`TestFableReconsentSameVersion`):
- Nach dem Fehlschlag: `failed=true ended=true`.
- Nach der neuen Zustimmung: `failed=false ended=true started=true phase=queued`.
- Nach Downloading und Fortschritt: `phase=progress`, Ereignisse unverändert `[queued transfer_started failed]`.
- `failedAt` wird nur durch den Ersatz der Zustimmung leer (`manager.go:2298`; grep über `failedAt`). Der Ablauf der Retention löscht die Zustimmung. Der im Review genannte zweite Ort „Ablauf der Retention“ existiert also nicht.

Hinweis zur Sonde des Reviews: `ov/zz_review_test.go` in der abgelegten Fassung läuft nicht durch. Sie wendet das Update an, der Eintrag ist danach weg, `isFailedLocked(nil)` panict unter `m.mu`, das Cleanup hängt. Die berichtete Zeile stammt aus einer früheren Fassung. Der Befund selbst ist mit meiner Sonde gemessen.

Referenz:
- matter.js `:2305-2307`: ein Fehlschlag wird je Zustimmung einmal gemeldet.
- `#storeConsent` legt die Zustimmung ohne `failedAt` neu an (`:1604-1611`).
- `#failUpdate` meldet dann wieder (`:1164-1166`).
- Eine neue Zustimmung ist bei matter.js also ein neuer Meldezyklus, auch für dieselbe Version. Das Schweigen beim Retry des Knotens unter derselben Zustimmung (A79) bleibt richtig.

Fix-Richtung: Der Vorschlag ist richtig, an einem Ort. `storeConsentLocked` merkt sich vor dem Ersetzen, ob die alte Zustimmung `failedAt` trug. Wenn ja und die Version gleich ist: `progressEnded`, `progressAt`, `transferStarted` zurücksetzen und `UpdateQueued` senden, wenn der Eintrag nicht in `phaseProgress` ist. Offen für den Implementierer: Der Eintrag ist in `phaseProgress`, weil der Knoten selbst wiederholt, während die neue Zustimmung kommt. Mein Vorschlag: Marken zurücksetzen, kein `queued`; das nächste Downloading meldet `transfer_started`.

---

## C-1 `HeldBooleanState.aroundStore`: Deadlock beim Rückschreiben

**Urteil:** bestätigt. Schwere medium bleibt, am unteren Rand (laut Review schon auf main, Auslöser selten, aber harter Hang gegen eine Doku-Zusage).

Gemessen:
- Sonde `probe/held_test.go`, `TestHeldListenerWriteback`: Timeout nach 2 s. Dass die Blockade auf `setMu` liegt, ist aus dem Code gefolgert.
- `aroundStore` hält `setMu` über `store()` (`cluster/measurement/booleanstate_held.go:73-78`).
- `store()` benachrichtigt synchron (`cluster/specserver/server.go:933-951`).
- Die Doku sagt Wiedereintritt zu (`server.go:152-154`).

Referenz: matter.js `packages/node/src/behaviors/boolean-state/BooleanStateServer.ts:21-28`. Das Event entsteht als Reaktion auf `stateValue$Changed`, mit dem Wert der Änderung. Eine Sperre über Speichern und Benachrichtigen gibt es dort nicht.

Fix-Richtung: Die Richtung des Reviews stimmt, lässt aber eine Lücke. Die Reaktion kann heute keinen `keep`-Schritt mitgeben: `store` ist `func() error`, `keep` gehört dem Aufrufer (`server.go:753-757`). Konkret:
1. specserver gibt der Reaktion einen Schritt unter dem Server-Lock zwischen Speichern und Benachrichtigung, z. B. `store func(keep func()) error`. Vor 1.0 ist der Signaturbruch erlaubt; das ist eine angenommene Entscheidung für den Wellenplan.
2. In diesem Schritt hängt `HeldBooleanState` den gespeicherten Wert an eine Warteschlange.
3. Nach `store()` leert es die Warteschlange unter einem eigenen Mutex, der nie über `store()` gehalten wird. Ein Set aus dem Listener leert dann zuerst das Event des äußeren Sets, die Reihenfolge bleibt.
4. Doku von `AroundStore` ergänzen: kein Lock über `store` halten, das ein Listener- oder Sink-Pfad nimmt. Regressionstest mit Rückschreiben.

---

## C-2 `AroundStore` gibt `nil` zurück, ohne zu speichern

**Urteil:** bestätigt. Schwere low statt medium. Kein fail-open im Sicherheitssinn.

Gemessen:
- Sonde `TestAroundStoreSilentRefusal`: `Set err=<nil>, StateValue=<nil>`.
- `around` prüft nicht, ob `store` gerufen wurde (`server.go:763-775`).
- Die Doku von `MatterWrite` beschreibt den Fall sogar als gültig: „one the reaction refuses without an error changes nothing“.
- Beide Reaktionen im Repo lösen es nicht aus. `booleanstate_held.go:69-87` ruft `store` immer. `thermostatuserinterfaceconfiguration.go:219-252` gibt auf jedem Pfad ohne `store` einen Fehler zurück.

Gefolgert: Betroffen ist nur ein fremder Wrapper mit fehlerhafter Reaktion. Dann SUCCESS auf dem Draht ohne Speichern.

Referenz: keine. Go-eigene API; A78 sagt „ohne Aufruf = Ablehnung“ (`notes/review/wave-plan.md:421`).

Fix-Richtung: Der Vorschlag ist richtig. `around` hält fest, ob `store` gerufen wurde und mit welchem Fehler. Nicht gerufen und `nil`: `errNotStored`. Fehler von `store`, aber `nil` von der Reaktion: der Fehler von `store`. Den Satz in der Doku von `MatterWrite` mitziehen.

---

## C-3 Thermostat-UI: `SetAttributesFrom(OriginControllerWrite)` überspringt das Speichern

**Urteil:** bestätigt. Schwere low statt medium. Fix-Variante (a) des Reviews ist falsch.

Gemessen:
- Sonde `TestThermoOriginBypass`: mit `OriginControllerWrite` `err=<nil>`, KeypadLockout 1, nicht persistiert, nur das Warn-Log.
- Der Zweig steht in `cluster/thermo/thermostatuserinterfaceconfiguration.go:224-232`.
- specserver prüft die Origin nicht (`server.go:706-708`).
- Im Repo ruft niemand diesen Server so. Bei den vier Konsumenten trifft `OriginControllerWrite` außerhalb von Tests nur `go-fabric-server/bridgeapi/commands.go:50`, ein `case` und kein Store-Aufruf.

Warum (a) falsch ist (gemessen, gelesen): Die Set-Pfade tragen `OriginControllerWrite` im Modul legitim. `cluster/sensing/occupancy.go:302` ruft `setHoldTime(nil, h, OriginControllerWrite)`, das über `:356`, `:455` und `cluster/sensing/hostset.go:16-20` in `srv.SetAttributesFrom(origin, …)` oder `tx.SetAttributes` endet. Dasselbe Muster nennt `cluster/core/binding.go:464`. Eine Ablehnung dieser Origin in `SetAttributesFrom`, `SetAttributesKept` und `Tx.*` bricht diese Server.

Referenz: keine neue. Der Kommentar an `persistingSink` (`:117-119`) nennt matter.js nur allgemein.

Fix-Richtung: Variante (b). Die Reaktion erfährt die Pfadart von specserver, nicht aus der Origin, z. B. ein Feld „Write: der Sink läuft in `store`“. Nur dann verlässt sich Thermo auf `persistingSink`; jeder andere Pfad speichert vorher. Mit C-1 und C-2 ist das eine gemeinsame Änderung an der `AroundStore`-Signatur.

---

## C-4 `serverlife`: `Wait` gegen `Go`

**Urteil:** bestätigt. Schwere medium bleibt.

Gemessen:
- Sonde `lifeprobe` mit `go test -race`: `WARNING: DATA RACE`, `life.go:84` (Wait) gegen `:111` (wg.Wait).
- `lifeprobe/life.go` ist bis auf die Paketzeile gleich `internal/serverlife/serverlife.go` (diff leer).
- Erreichbar über `jointfabric.Datastore.Wait` (`cluster/jointfabric/datastore.go:522`).

Gefolgert:
- `sync.WaitGroup` verlangt, dass ein `Add` bei Zähler 0 vor `Wait` passiert.
- Im Betrieb kann „WaitGroup is reused before previous Wait has returned“ panicken, wenn während eines `Wait` der Zähler auf 0 fällt und sofort ein neuer Push startet. Nicht ausgelöst.
- `Close` ist nicht betroffen: Es nimmt den WaitGroup unter `l.mu` aus dem Feld, danach gibt es kein `Add` mehr auf ihm.

Referenz: keine. Go-eigen.

Fix-Richtung: Der Vorschlag ist richtig; die einfachste Form: je Generation ein Zähler und ein Kanal `idle` unter `l.mu`. `Go` zählt hoch und legt `idle` an. Das Ende zählt herunter und schließt `idle` bei 0. `Wait` und `Close` lesen den Kanal unter `l.mu` und warten im `select` mit `ctx`. Das spart auch die Hilfs-Goroutine in `wait()`. Den Doc-Satz von `Wait` anpassen: es wartet, bis keine Arbeit mehr läuft. Test mit `-race`, Wait und Go parallel. Die Teilung für A-2 passt in denselben Umbau.

---

## C-5 levelcontrol: FQ → `ErrFeatures` auf dem Port-Pfad

**Urteil:** Schwere low statt medium. Das Szenario des Reviews stimmt in einem Punkt nicht.

Gemessen (eigener Overlay-Test `fable-ov2/zz_fable_test.go`, `NewDimmableLight` mit deklariertem FQ):
- Port + FQ: Das Gerät scheitert. `ErrConfiguration=true`, `ErrSelectionNotServed=false`, `levelcontrol.ErrFeatures=true`.
- Held + FQ: Das Gerät scheitert ebenfalls. `ErrConfiguration=false`, `ErrSelectionNotServed=true`, `levelcontrol.ErrFeatures=true`.

Der Satz „Held-Pfad: der generierte Server bleibt“ gilt also nicht für eine deklarierte Auswahl. `device/device.go:497-503`: Ein deklarierter Cluster scheitert auch mit `notServed`. Der generierte Server bleibt nur bei der Standardauswahl des Gerätetyps, und die erreicht den Port-Pfad nicht, weil er eine `Declare` braucht.

Gefolgert (main nicht ausgeführt): Auch auf main scheiterte Port + FQ. Dort maskierte der Server FQ (`cfg.Features & (featureMap | FeatureLighting)`), und `checkSelection` meldete die FeatureMap-Abweichung als `notServed` (`device/defaults.go:646-650`). Geändert hat sich nur die Fehleridentität: vorher `ErrSelectionNotServed`, jetzt `ErrConfiguration`. Das widerspricht der Doku von `ErrSelectionNotServed` (`device/defaults.go:100-106`).

Referenz:
- matter.js `packages/node/src/behaviors/level-control/LevelControlServer.ts:51`: `LevelControlBehavior.with(OnOff, Lighting)`, ohne FQ. In der Datei kommt „frequency“ nicht vor (grep ohne Treffer).
- `packages/model/src/standard/elements/level-control.element.ts:26`: FQ mit Konformität `P`.
- chip `src/app/clusters/level-control/codegen/level-control.cpp:207-208`: die Frequenz ist auskommentiert.
- `BD-Matter-LevelControl-NoFrequency` (`notes/parity/by_design.md:962-977`) gilt am Pin. Der Eintrag nennt für die Element-Zeile noch `862ad75f`; Zeile 26 und `:51` stimmen auch bei db91886c.
- Der Eintrag sagt „refuses the feature (`ErrFeatures`)“. `ErrFeatures` passt dazu, stilles Verwerfen passte nicht. Sein Halbsatz „the device kit keeps the generated server for a LevelControl with FQ“ gilt nur für die Standardauswahl.

Fix-Richtung: Der Vorschlag ist richtig, aber aus anderem Grund. `newLevelControlPortServer` wandelt `levelcontrol.ErrFeatures` in `notServed`, damit beide Pfade die dokumentierte Fehleridentität tragen. Das Gerät scheitert weiter, und das ist richtig, weil der Host FQ deklariert hat. Tests für die drei Ablehnungen in `cluster/levelcontrol` und ein Kit-Test „Port + FQ → `ErrSelectionNotServed`“. Den Halbsatz im by_design-Eintrag kann Opus präzisieren.

---

## Sonden

- `/private/tmp/claude-501/s/956966672729/scratchpad/fable-ov/` (B-1, B-2), Log `fable-b2.log` daneben.
- `/private/tmp/claude-501/s/956966672729/scratchpad/fable-ov2/` (C-5).
- Wiederverwendet: `probe/` (C-1, C-2, C-3) und `lifeprobe/` (C-4) des Reviews.
- Im Repo nichts geschrieben; `git status` ist leer.
