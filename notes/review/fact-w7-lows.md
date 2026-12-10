# Fact note W7-lows — Sicherheits- und Referenz-Gegenlesung (A76), mit der offenen Frage „adoptierte PASE-Sitzung"

Gelesen: Worktree `go-fabric-w7-lows`, Branch `bc-w7-lows`, Diff `efc9c4e1f..4daf4b4d1`, gezielt je Pfad
(`contract/subject.go`, `cluster/core/general_commissioning.go`, `operational_credentials.go`,
`network_commissioning_wifi.go`, `network_commissioning_thread.go`, `same_port.go`, `cluster/threadbr/management.go`,
`bridge/bridge.go`). Go-Zeilen am HEAD `4daf4b4d1`. matter.js am Pin `db91886c` (= HEAD von `../matter.js`,
gemessen), connectedhomeip `6170af84` (= HEAD von `../connectedhomeip`, gemessen).
**Ausgeführt** (im Worktree, gemeinsamer GOCACHE, alle `ok`): `go test -count=1 ./contract/`;
`./cluster/core/ -run 'AccessingFabric|FailSafe|NonPeer|SamePort|ArmFailSafe|CSRRequest|Identify'`;
`./bridge/ -run 'AttachCommissioningWindow|RequiredPort|CommissioningWindow'`;
`./cluster/threadbr/ ./device/ ./endpoint/ -run 'FailSafe|Identify'`. Kein `-race`, kein chip-tool, kein `make ci`.
„Gemessen" = an der Zeile gelesen oder vom Test gezeigt; „gefolgert" und „nicht geprüft" stehen so da.

Kurzurteil: **kein high, kein medium.** R1', H2', A60-R, I1, I2, N4 geschlossen; N1 geschlossen bis auf einen noch
schmaleren Rest (N1', low). Kein Netzpfad antwortet anders als an `efc9c4e1f`. Kein neues fail-open. Teil 2: die
Regel (a) in ArmFailSafe weicht von matter.js **und** chip ab (beide fragen den Auth-Modus), CSRRequest weicht von
matter.js ab und deckt sich mit chip; beides Bestand, nicht eingetragen. Empfehlung: **angleichen**.

## Teil 1, Frage 1 — Befunde aus `fact-w7-c6.md`

| Befund | Stand | Beleg (gemessen) |
| --- | --- | --- |
| R1' | geschlossen | `cluster/core/same_port.go`: `reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable()` nach dem Typvergleich |
| H2' | geschlossen | `bridge/bridge.go:2470-2481`: nil → `ErrNilCommissioningWindow`, anderes Fenster → `ErrCommissioningWindowAttached`, dasselbe → No-op ohne Anfassen, ab Start `ErrRequiredPortFixed` |
| N1 | geschlossen, **Rest N1' low** | derselbe erste `switch`: das erneute Attach des angehängten Fensters kehrt vor jeder Verdrahtung zurück |
| A60-R | geschlossen | `contract/subject.go:164-169` (`AccessingFabric`), `general_commissioning.go:1510-1516` (`failSafeHolder`), `:1491-1498` (`FailSafeArmedFor(port, Subject)`), `:647-650` (ArmFailSafe), `operational_credentials.go:777-779`, `:1973-1977`, wifi `:1187-1189`, thread `:402-407`, `threadbr/management.go:286-291`. `git grep 'SubjectOf(…).Fabric'` im Nicht-Test-Code am HEAD: 0 Treffer |
| I1 | geschlossen | `contract/identify.go:18-19` „(:93-107, :134-139 at db91886c)", `cluster/core/identify.go:432-433` „:58-59, :109-115 at db91886c". `contract/identify.go:26` trägt weiter „:54, :58 at db021da0" — **nicht geprüft** |
| I2 | geschlossen (Reichweite) | `endpoint/spec.go:165-173`, `endpoint/types.go:157-163, :377-378, :671-680`, `endpoint/assembler.go:387, :461, :521-525`, `device/device.go:53-54, :1054`, `device/identify.go:47-49`, `node/config.go:181-188`, `node/node.go:491`. Nur die Durchreichung gelesen, die Rümpfe (Restore, Topologie-Commit, `setIdentifyType` schließt ein ersetztes Identify) **nicht geprüft** |
| N4 | geschlossen | `grep SetFabricCounter cluster/core/administrator_commissioning.go`: kein Treffer |
| N5 | überwiegend geschlossen, nicht einzeln beurteilt | die in `fact-w7-c6.md` genannten Zeilen in `operations.md`, `persistence.md`, `ports.md`, README, `main.go`, `persist.go`, `fabrictest/device.go`: kein Treffer mehr für die alten Namen. `docs/guides/migrating-to-the-facade.md:416, :430, :482, :583, :879, :962-965` nennen `Store.Path`, `Store.DB`, `Config.Advertiser`, `Network.MDNS.Off` weiter — ob das Versionsgeschichte (richtig) oder Zielangabe (veraltet) ist, **nicht geprüft** |

- **N1' — low (Rest).** `bridge/bridge.go:2512-2534`: der zweite `switch` unter `b.mu.Lock` prüft
  `requiredPortFixedLocked()` **vor** `b.commissioningWindow == w`. Zwei gleichzeitige Erst-Attaches **desselben**
  Fensters, einer gewinnt, `Start` beginnt, der andere nimmt das Schloss: Fall „fixed" → der Rückweg `:2532-2533`
  setzt `setSessionOwner(nil)` und `setStateChanged(nil)` auf dem inzwischen **angehängten** Fenster. Der Kommentar
  `:2530-2531` („w is not the attached window (that case returned above)") stimmt für diesen Zweig nicht. Folge wie
  N1: ein Revoke schlösse die PASE-Sitzungen nicht über die Bridge, WindowStatus-Änderungen würden nicht gemeldet
  (gefolgert, nicht ausgeführt). Drei-Wege-Race, nur Host-Aufruf. Fix: unter dem Schloss
  `same := b.commissioningWindow == w` lesen und den Rückweg nur bei `!same` gehen (oder den Fall `== w` an die erste
  Stelle des `switch` setzen).

## Teil 1, Frage 2 — antwortet ein Netzpfad anders als an `efc9c4e1f`?

**Ergebnis: nein (gefolgert aus den gemessenen Zeilen). Schwere none.**

- Subjects auf dem Draht (gemessen, `bridge/subject.go:25-47`): PASE (Fabric 0 oder nach AddNOC X), CASE mit Fabric
  in 1..254 und Peer-NodeID, sonst der Null-Subject. Gruppen-Subjects entstehen in `im/group.go` (**nicht gelesen**);
  mit Fabric X liefert `failSafeHolder` (X, true) wie der Fabric-Vergleich zuvor.
- Für PASE und CASE liefert `AccessingFabric` genau `s.Fabric` (`contract/subject.go:165-168`), `failSafeHolder`
  dasselbe mit ok=true (`general_commissioning.go:1510-1516`: abgewiesen nur Nicht-Peer oder Fabric 0 ohne PASE).
  Jede der umgestellten Stellen liest also denselben Wert wie zuvor.
- **`ArmFailSafe` → UnsupportedAccess (`general_commissioning.go:647-650`) ist auf dem Draht nicht erreichbar:** der
  Invoke-Pfad läuft vor dem Server durch `im.checkSubjectACL` (`im/fabric_context.go:36-41`: `!subject.IsPeer() ||
  !HasAccessingFabric(…)` → UnsupportedAccess; PASE-Ausnahme laut `im/invoke.go:708-712`, deren Zeile **nicht
  gelesen**) und `TopologyDispatcher.CheckACL` (`endpoint/dispatcher.go:1688-1708`: default → UnsupportedAccess).
  Der Null-Subject bekam also schon vorher UnsupportedAccess, nur eine Schicht früher. Der neue Zweig ist die
  Antwort auf den direkten Aufruf (`MatterInvoke` aus dem Prozess); vorher armte dort der Null-Subject als PASE.
- Referenzen für „keine Sitzung": matter.js `GeneralCommissioningServer.ts:135-137` `assertRemoteActor` →
  `ImplementationError` (`packages/protocol/src/action/server/AccessControl.ts:27-33`), `:73`
  `NodeSession.assert(session, "Failsafe may only be armed on a secure session")` → `MatterFlowError`
  (`NodeSession.ts:528-532`), außerhalb des `try` `:76`; welchen IM-Status das ergibt, **nicht gelesen** — matter.js
  erreicht den Server ohne sichere Sitzung nicht (`im/fabric_context.go:30` zitiert `InteractionServer.ts:161`,
  **hier nicht nachgelesen**). chip: leerer SubjectDescriptor wird vom Access-Check abgewiesen (zitiert in
  `im/fabric_context.go:26-29`, **hier nicht nachgelesen**). UnsupportedAccess ist damit der Status der eigenen
  ACL-Schicht, kein gespiegelter Server-Status; als Antwort auf den direkten Aufruf stimmig.
- CSRRequest (`operational_credentials.go:1973-1977`): für PASE mit Fabric 0 wie zuvor InvalidCommand. Der
  Null-Subject bekam zuvor InvalidCommand, jetzt FailsafeRequired über `failSafeRequired` (`:2009-2012`) — nur
  direkter Aufruf, weiter abgewiesen.

## Teil 1, Frage 3 — neues fail-open?

**Keines gefunden. Schwere none.** `FailSafeArmedFor` liest Nicht-Halter als „nicht gescharft" (`:1493-1495`), also
FAILSAFE_REQUIRED an allen fünf Lesestellen; `AccessingFabric` gibt Nicht-Peers Fabric 0, das jede
`== 0`-Abweisung (UpdateNOC `:2726-2729`, UpdateFabricLabel, Gruppe A) trifft — strenger als zuvor, wo ein
gebauter `Subject{AuthMode: None, Fabric: X}` als X galt. `AttachCommissioningWindow` verweigert jetzt Ersatz und
Detach. `AttachCommissioningWindow(nil)` ruft im Modul und in den vier Konsumenten nur noch der Test
(`bridge/attach_window_once_internal_test.go:28`, `bridge_hooks_test.go:136, :149`); `FailSafeArmedFor` und
`AttachCommissioningWindow`: 0 Treffer in openccu-loom @62595cf9, go-ha2fabric @6bc53a0, go-fabric-ui @316c50c,
go-fabric-server @8a76538.

- **Z1 — low (Zitat).** `operational_credentials.go:1963`: „OperationalCredentialsServer.ts:127-131" ohne Pin; am
  Pin steht die Prüfung in `:128-130` (`:126` session, `:127` assert). `general_commissioning.go:679` „:82-90": die
  Bedingung ist `:82-86`, mit throw `:82-88`. `contract/subject.go:153` (`CommandHandler.h:182`) und
  `general_commissioning.go:1486` (`FailSafeContext.h:76-79, :92-96`) treffen (gemessen).

## Teil 2 — PASE-Sitzung nach AddNOC (trägt Fabric X)

**Referenzen (gemessen):**

| | ArmFailSafe, Regel (a) | CSRRequest mit IsForUpdateNOC |
| --- | --- | --- |
| matter.js | `GeneralCommissioningServer.ts:82-86`: `!isFailsafeArmed && windowStatus !== WindowNotOpen && !session.isPase` → Busy. `isPase` = `peerNodeId === UNSPECIFIED_NODE_ID` (`NodeSession.ts:197-199`), vom Fabric unabhängig; AddNOC setzt `session.fabric = fabric` auf der PASE-Sitzung (`OperationalCredentialsServer.ts:281-284`) — sie bleibt PASE | `OperationalCredentialsServer.ts:128-130`: `isForUpdateNoc && session.isPase` → InvalidCommand, **vor** der Fail-Safe- und der „NOC schon gelaufen"-Prüfung (`:132-139`) |
| chip | `GeneralCommissioningCluster.cpp:424-425`: `!IsFailSafeArmed() && IsCommissioningWindowOpen() && subjectDescriptor.authMode == kCase` → Busy. Auth-Modus, nicht Fabric; AddNOC adoptiert den Fabric auf die PASE-Sitzung (`OperationalCredentialsCluster.cpp:543-546`) | `OperationalCredentialsCluster.cpp:334, :339`: `fabricInfo != nullptr` über `GetAccessingFabricIndex` (`:96-100`) — **Fabric**, nicht Auth-Modus; danach `:341` FailsafeRequired, `:342` ConstraintError |
| go-fabric | `general_commissioning.go:686`: `sessFabric != 0` → adoptierte PASE zählt als „nicht PASE" → Busy | `operational_credentials.go:1975`: `IsPASE() && sessFabric == 0`; adoptierte PASE geht weiter → `:2018-2021` ConstraintError |

Die Zeilen des Implementierers treffen in der Sache: `session.isPase` steht in `GeneralCommissioningServer.ts:85`
und `OperationalCredentialsServer.ts:128`.

**Unterschied im Ergebnis:**

- **CSRRequest:** adoptierte PASE + IsForUpdateNOC → matter.js InvalidCommand, chip und go-fabric ConstraintError.
  In allen dreien abgewiesen (nach AddNOC ist jede CSRRequest abgewiesen); es unterscheidet sich nur der Status.
- **ArmFailSafe (a):** adoptierte PASE, Fail-Safe **nicht** gescharft, Fenster offen → matter.js und chip scharfen,
  go-fabric antwortet BusyWithOtherAdmin. Der Zustand ist im Normalablauf nicht erreichbar (**gefolgert**): solange
  die Sitzung adoptiert ist, ist der Fail-Safe gescharft; Ablauf und Disarm schließen die PASE-Sitzungen
  (`general_commissioning.go:401`, `CloseFailSafeSessions`), CommissioningComplete schließt sie und beendet das
  Fenster (`bridge/pase_close.go:138-156`). Ob ein Rennen (Anfrage zwischen Rollback und Schließen) ihn herstellt,
  **nicht geprüft**; `settleArmLocked` (`general_commissioning_rollback.go:196-209`) ist laut Doc dafür da, Rumpf
  **nicht gelesen**. Regeln (b)/(c) sind unberührt: nach AddNOC trägt der Fail-Safe X (`setCurrentFabric`,
  `general_commissioning.go:1450-1456`; matter.js `FailsafeContext.ts:263`), die Sitzung X — Re-Arm und Disarm über
  die adoptierte PASE passen wie in beiden Referenzen.
- An `efc9c4e1f` war beides schon so (`sessFabric != 0` unverändert; CSRRequest für PASE-mit-Fabric unverändert):
  **Bestand, keine Regression des Diffs.**

**`by_design.md`:** kein Eintrag. `grep -n adopt notes/parity/by_design.md` (Worktree): 30 Treffer, keiner zu einer
PASE-Sitzung nach AddNOC in ArmFailSafe oder CSRRequest; `grep 'isPase|after AddNOC|sessFabric'` in `by_design.md`
und `matter_behaviour_findings.md`: nur `:888` und `:7491`, beide anderes Thema.

**Sicherheitswirkung eines Angleichens:**

- CSRRequest → `req.IsForUpdateNOC && subject.IsPASE()`: **weder lockerer noch strenger** — abgewiesen wie zuvor,
  nur früher (vor `resolveAttestation`, `:2004`, also ohne den Host-Provider zu rufen) und mit matter.js' Status.
- ArmFailSafe (a) → `!subject.IsPASE()` statt `sessFabric != 0`: nimmt **eine** Abweisung zurück, die keine der
  beiden Referenzen hat, in einem Zustand, der im Normalablauf nicht vorkommt. Die Eigenschaft, die (a) schützt —
  eine **CASE**-Sitzung nimmt dem PASE-Commissioner bei offenem Fenster den Fail-Safe nicht —, bleibt wörtlich
  erhalten; CASE und Gruppe werden weiter abgewiesen (Gruppe: chip `authMode == kCase` ließe sie durch, matter.js
  `!isPase` nicht; `!IsPASE()` ist matter.js' Form). Die PASE-Sitzung hält ohnehin das implizite Administer. Mein
  Urteil: keine Lockerung einer Sicherheitseigenschaft, sondern das Ende einer nicht eingetragenen Abweichung von
  matter.js auf einem Sicherheitspfad.

**Verdikt: angleichen, beide Stellen, auf den Auth-Modus.** Gründe: (1) matter.js entscheidet, wo es modelliert,
auch den Status; chip stützt (a) zusätzlich. (2) Der Diff selbst setzt die Regel „ob PASE, sagt `IsPASE`, nie
Fabric 0" (`contract/subject.go:157-158`) — die zwei Stellen sind die letzten, die ihr widersprechen. (3) Als
by_design wäre es eine bewusste Abweichung von matter.js auf einem Sicherheitspfad ohne Gegenwert.
Umsetzung:
- `general_commissioning.go:686`: `!g.failSafeArmed && !subject.IsPASE() && g.sessions != nil && …` (Subject neben
  `failSafeHolder` halten); Kommentar `:681-684` auf „`session.isPase` (`:85`), chip `authMode == kCase`
  (`GeneralCommissioningCluster.cpp:424-425`)" kürzen.
- `operational_credentials.go:1975`: `req.IsForUpdateNOC && subject.IsPASE()`; Kommentar `:1968-1972` entsprechend.
  Das ist dann matter.js, **nicht** chip (dort ConstraintError) — kein by_design nötig, da matter.js gewinnt.
- Tests/Parity: adoptierter PASE-Subject (`AuthModePASE`, Fabric X) — ArmFailSafe bei offenem Fenster ohne
  Fail-Safe → kein Busy aus (a); CSRRequest(IsForUpdateNOC) → InvalidCommand; CASE bei offenem Fenster weiter Busy.
- Im Wellenplan als angenommene Entscheidung führen (Frage, Optionen, Wahl, Grund, Umkehr gering). Ob das als
  „kritisch" (Sicherheitspfad) dem Owner vorzulegen ist, entscheidet der Koordinator; meine Einordnung steht oben.

## Nicht geprüft

Die 20 übrigen `AccessingFabric`-Lesestellen außerhalb der genannten Dateien (nur per `grep` gezählt, Muster
`x, _ := …AccessingFabric()`); `im/group.go`, `im/invoke.go`, `im/write.go`; die Rümpfe von I2; alle Tests bis auf
ihren Lauf; CHANGELOG; Snapshots (`script/citecheck`, `script/reachability`); `-race`.
