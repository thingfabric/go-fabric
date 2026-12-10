# Faktnotiz #714 `transfer_progress` und W8b `SetAttributesKept`

Fable-Lesung, 2026-12-07. go-fabric `wave-bc2` @ `9a274fd65`. matter.js-Checkout `../matter.js`
HEAD = `db91886cbe742f28d2d6ae513dfc33988436bf02` = `parity/schema.json:7` (`sourceCommit`), Arbeitsbaum der
gelesenen Dateien unverändert (`git status --short` leer). Alle Zeilen unten mit `sed`/`awk` am Pin gelesen,
soweit nicht „gefolgert" oder „nicht gelesen" dabeisteht.

Abkürzungen: SUM = `packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts`,
PROV = `packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts`,
BDX = `packages/protocol/src/bdx/BdxSession.ts`, DS = `packages/node/src/behavior/state/managed/Datasource.ts`,
TX = `packages/general/src/transaction/Tx.ts`.

## Teil 1 — gemessen am Pin

| Angabe | Am Pin | Urteil |
| --- | --- | --- |
| PROV:281 | `bdxSession.progressInfo.on(() => attempt.touch());` — der Hörer nimmt keine Argumente, die beiden Werte werden nicht gelesen | stimmt |
| PROV:271-279 (`transfer_started`) | `sessionListener` beginnt :271, `this.#reportStatus(attempt, OtaUpdateStatus.Downloading)` :279 | stimmt |
| SUM:211-214 | Doc + `bdxTransferredBytes?: number` (:211-212), Doc + `bdxDataLength?: number` (:214-215) | stimmt knapp; genau `:211-215` |
| SUM:426-427 | `bdxTransferredBytes: status === "in-progress" ? bdxSession?.transferredBytes : undefined,` / `bdxDataLength: … bdxSession?.dataLength …` | stimmt |
| SUM:2280-2311 (Issue) | `export class Events extends EventEmitter {` :2280, schließende `}` :2314. Sechs Observables: `updateAvailable` :2285, `updateApplying` :2298, `updateDone` :2301, `updateFailed` :2309, `announceAsDefaultProvider$Changed` :2311, `announcementInterval$Changed` :2313 | Issue-Bereich zu kurz und nennt nur fünf; richtig `:2280-2314` |
| SUM:2280-2309 (by_design, events.go) | die vier gespiegelten Events enden mit `updateFailed` :2309 | stimmt für „die vier Events" |
| kein progress-Observable in SUM | `grep -n -i progress SUM`: Treffer nur `OTA_PROGRESS_TIMEOUT`, Phase `"progress"`, `lastProgress*`, `bdxTransferredBytes`, `#refreshBdxProgress`, `#resetEntryProgress`, `previousProgressStatus`; kein `Observable` mit progress | stimmt |
| BDX:42 | `#progressInfo = Observable<[bytesTransferred: number, totalBytesLength: number \| undefined]>();` | stimmt |
| BDX:94-96 | `get progressInfo() { return this.#progressInfo; }` | stimmt |
| SUM:1258, :2047, :529-537, :1266-1293, :2021-2050 | `updateAvailable.emit` :1258; `updateApplying.emit` :2047; `#dequeue` :529-537 (emit :535); `#queueUpdate` :1266-1293; `#reportAttemptStatus` :2021-2050 | stimmt |

Zusatz, gemessen: `grep -rn progressInfo packages/node/src` hat genau zwei Nutzer — PROV:281 (verwirft) und
`OtaSoftwareUpdateRequestorServer.ts:980` (`bdx.progressInfo.on(this.internal.updateProgress)`, die
Requestor-Rolle, also das Gerät, das lädt). Auf Protokollebene ist `BdxSession.progressInfo` öffentlich
(BDX:94), die Sitzung reicht `Flow.progressInfo` durch (BDX:177-178).

Nicht gelesen: SUM:1128, :494, :1162, :1710, :1165 (Aufrufer von `#dequeue` im selben Absatz; nicht Teil
des Auftrags, in `notes/review/fact-w2-c1-c2.md:185` schon als Ersatztext geliefert). connectedhomeip: nicht gelesen.

### F1 — `:1420-1438` gegen `:2280-2309`

Gemessen: SUM:1418-1440 am Pin ist `#announce` (`logger.info("Announcing OTA provider …")`,
`announcements.announceOtaProvider`, die Fehlerzweige). Die Events stehen :2280-2314. `:2280-2309` ist richtig.
`:1420-1438` steht im Repo nur noch an vier Stellen (grep über `*.go`, `*.md`):
- `notes/briefs/reports/CK1.md:71` und `notes/briefs/reports/CK1b.md:12` — historische Agentenberichte
  („at the pin they are at :1420-1438"; der damalige Pin, nicht db91886c — welcher, wurde nicht gemessen);
- `notes/review/fact-w2-c1-c2.md:176` — die Faktnotiz, die genau das als falsch am Pin festhält;
- `notes/review/wave-plan.md:428` (A79) — nur als Zeile im grep-Treffer gesehen, Kontext nicht gelesen.
Kein Treffer in Code, `by_design.md`, `CHANGELOG.md`, `docs/`. Kein Handlungsbedarf außer ggf. einem Vermerk in A79.

## Teil 1 — Befunde

1. **`notes/parity/by_design.md:1094-1097` — none (Marker entfernen).** Beide Zeilen tragen. Vorschlag:
   > One more is Go-only (issue #714): `transfer_progress`, throttled, from the BDX session's progress; matter.js's
   > provider subscribes to the session's `progressInfo` only to keep the attempt alive and reads neither value
   > (`OtaSoftwareUpdateProviderServer.ts:281`; the observable, `BdxSession.ts:42`, `:94-96`), its manager has no
   > progress observable (`SoftwareUpdateManager.ts:2280-2314`) and exposes the numbers only through `queuedUpdates`
   > (`:426-427`, the fields `:211-215`). The manager follows …
   Der Klammerzusatz „[lines from issue #714 at `db91886c`, not yet read against the pin]" entfällt.

2. **`notes/parity/by_design.md:1069` — low.** Die Überschrift sagt „two Go-only update events"; der Absatz zählt
   inzwischen sechs (`consent_changed`, `check_finished`, `queued`, `transfer_started`, `status`,
   `transfer_progress`). Vorschlag: „… and the Go-only update events". Gefolgert: ob ein Skript die Überschrift
   wörtlich liest, wurde nicht geprüft (die ID bleibt gleich; `:6987` verweist nur auf die ID).

3. **`CHANGELOG.md:15` — low.** „matter.js has no such event" trägt für den Update-Manager (SUM:2280-2314, grep oben),
   ist aber weiter gefasst als gemessen: matter.js hat auf Protokollebene `BdxSession.progressInfo` (BDX:42, :94).
   Vorschlag: „matter.js's `SoftwareUpdateManager` has no such event; its provider reads the BDX session's progress
   only to keep the attempt alive (issue #714)."

4. **`controller/ota_observe_test.go:58-63` — low (Zitat am falschen Pin, unbeschriftet).** `:308-327` trägt am Pin
   **nicht**: PROV:308-327 am Pin ist das Ende der QueryImage-Antwort und der Kopf von `applyUpdateRequest`.
   Gemessen an `db021da0` (`git show db021da0:…`): `sessionListener` :308, `OtaUpdateStatus.Downloading` :325,
   `#queueUpdate` SUM:892-920, `updateApplying.emit` SUM:1317, `updateDone.emit` SUM:1279 — der ganze Kommentar steht
   also am alten Pin, das „at db021da0" hängt grammatisch nur an `OtaTest.ts:91`. #714 hat „its progress (Go-only)"
   eingefügt und die Altzeilen stehen gelassen. Vorschlag (alle Zeilen am Pin gemessen):
   ```go
   // TestOTAObserveAppliedUpdate: the observer of a queued and applied
   // update — consent, announcement, the BDX download, apply, the applied
   // notification (OtaTest.ts:91 at db021da0) — sees the consent, the
   // update queued (#queueUpdate, SoftwareUpdateManager.ts:1266-1293 at
   // db91886c), its transfer started (the provider's Downloading at the
   // BDX session start, OtaSoftwareUpdateProviderServer.ts:271-279), its
   // progress (Go-only: the provider reads no value, :281), then the
   // update applying and done (SoftwareUpdateManager.ts:2047, and #dequeue
   // :529-537), each for the device's peer and the target.
   ```
   `OtaTest.ts:91 at db021da0` wurde nicht nachgelesen (am Pin ist :91 der Anfang eines Doc-Kommentars); als
   ungeprüft behandeln oder vom Zitatskript prüfen lassen.

5. **Register „Ahead of matter.js" — medium (Regelverstoß gegen den Registerkopf, kein Verhaltensfehler).**
   Gemessen: weder `BD-Matter-ControllerProgressAndUpdateEvents` noch `BD-Matter-OTAManager-UpdateStatusEvent` hat
   eine Zeile in der Tabelle (grep: Treffer nur `:1069`, `:1093`, `:6987`, `:10057`). `transfer_started` und `status`
   haben also **keine** Registerzeile. Vergleichbare modul-eigene Zusätze haben eine
   (`BD-Matter-OTAManager-ConsentsPersist` `:245`, `BD-Matter-ClientNodeEventHistory` `:143`), und der Registerkopf
   sagt „A new ahead-of-matter.js implementation adds its row in the same change" (`:41-42`).
   Urteil: ja, `transfer_progress` bekommt eine Zeile — der Marker PROV:281 ist genau die Zeile, die sich ändert,
   wenn matter.js die Werte nutzt. Vorschlag (Spalten wie `:245`; Marker ist am Pin genau einmal in der Datei, gemessen):

   `| BD-Matter-ControllerProgressAndUpdateEvents | `OtaSoftwareUpdateProviderServer.ts:281` at `db91886c`: the provider subscribes to the BDX session's `progressInfo` only to keep the attempt alive and reads neither value; `SoftwareUpdateManager.Events` (`SoftwareUpdateManager.ts:2280-2314`) has no progress observable, the numbers are pull-only through `queuedUpdates` (`:426-427`) (presence: the listener that drops the values) | `packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts` | `"bdxSession.progressInfo.on(() => attempt.touch());"` | this module's own shape (issue #714; owner's choice of option (b) in go-fabric-ui #108); connectedhomeip not read (unverified) | no |`

   Gefolgert, nicht gemessen: ob `script/aheadcheck` eine Zeile unter einer ID annimmt, deren Eintrag mehrere
   Go-only-Dinge beschreibt, und ob „surface: no" vom Surface-Test so bestätigt wird (ein Controller-Event ändert
   keine Cluster-Listen — Annahme). `make ahead-check` nach dem Eintrag laufen lassen.
   Für `status` / `transfer_started` (Vorbestand, nicht #714): je eine Zeile wäre konsequent; ein tragfähiger Marker
   für `status` wäre SUM:2047 als einziges Emit in `#reportAttemptStatus`
   (`"this.#queueEvent(() => this.events.updateApplying.emit(peerAddress));"` — Eindeutigkeit in der Datei nicht
   gemessen). Als Folgeeinheit, nicht in diesem PR erzwingen.

6. **`controller/softwareupdate/events.go:14` — none.** `:2280-2309`, `:1257-1259`, `:2021-2050`, `:529-537` tragen.
   Der Satz „matter.js emits nothing … when an attempt first reports Downloading" trägt (PROV:279 → SUM:2021-2050
   emittiert nur `updateApplying`, :2046-2048).

## Teil 2 — W8b `SetAttributesKept`

### Gemessen am Pin

- DS:1424-1470 `commit1`: reicht die Werte an den Store (`store?.set(this.#session.transaction, stored)` :1469).
- DS:1475-1489 `commit2`: Doc :1473 „we make the working values canonical and notify listeners"; die Zuweisung
  `this.#internals.values = this.#values;` :1488. Benachrichtigt wird hier nicht.
- DS:1494-1534 `postCommit`: Doc :1492 „Emit "changed" events"; `this.#internals.onChange?.([...changeList])` :1527
  **vor** `emitChanged` (:1530/:1533); das einzelne Emit `event.emit(...params)` :1520.
- DS:1499-1500: „The store may write in its own phase two, and a failure there skips post-commit".
- DS:1539-1550 `rollback`: `this.#values = this.#internals.values;` :1540 — die Arbeitswerte werden verworfen,
  die kanonischen bleiben.
- TX:681-737 `#executeCommit`: `#executeCommit1` dann `#executeCommit2` (:685-689) innerhalb `#finalize` (:727),
  das danach `#reset` ruft (:539/:543) und dort die Sperren freigibt (`releaseLocks` :555); erst dann `succeeded`
  → `#createPostCommitExecutor` (:697-702).

Reihenfolge in matter.js also: an den Store übergeben (Phase 1) → kanonisch (Phase 2) → Sperren frei → `onChange`
→ `$Changed`-Events. Ein abgelehnter Commit wird nie kanonisch.

### Befunde

7. **`cluster/specserver/server.go:677-680` — low.** Alle vier Zeilenangaben tragen (`:1475-1489`, `:1520`,
   `:1539-1540`; die Zuweisung `:1488`). Der Kommentar trägt für die öffentliche Methode in dem, was er sagt:
   Go „gespeichert" entspricht matter.js „kanonisch" (commit2), Go „Hörer" entspricht `postCommit`; die Ordnung
   „Zustand steht, bevor jemand benachrichtigt wird" und „abgelehnt = nie Zustand" ist gespiegelt.
   Was er **nicht** trägt und als öffentliche Doku nicht offen lassen sollte: der `keep`-Schritt selbst hat in
   matter.js kein Gegenstück — ein Behavior liest seinen Zustand aus der Datasource, eine eigene Kopie zwischen
   commit2 und postCommit gibt es nicht —, und matter.js benachrichtigt **nach** Freigabe der Sperren (TX:727,
   :555, :701), während `keep` unter der Sperre läuft. „Mirrors" liest sich sonst als Spiegelung des Hooks.
   Vorschlag:
   ```go
   // The order mirrors matter.js Datasource.ts at db91886c: commit2 makes
   // the committed values canonical (:1475-1489, the assignment :1488)
   // before postCommit emits the change events (:1520), and a refused
   // commit's values never become canonical (rollback, :1539-1540). The
   // keep step itself is this module's: a matter.js behavior reads its
   // state from the Datasource and keeps no copy beside it.
   ```
   Kein Fehler, wenn der Text bleibt; die Kamera-Kommentare (`cluster/camera/provider.go:324-329`, gelesen;
   `requestor.go:315` ff. nur per grep gesehen) tragen unverändert.
   Hinweis, gefolgert: „gespeichert" im Go-Text ist nicht „persistiert". matter.js' Persistenz liegt in Phase 1
   bzw. der Phase 2 des Stores (DS:1469, :1499-1500); die Reihenfolge der Teilnehmer in Phase 2 wurde nicht gemessen.
   Der Kommentar behauptet dazu nichts — so lassen, nicht um eine Persistenz-Aussage erweitern.

8. **`docs/adr/0033…:405-423` (Amendment of 2026-12-07) — none.** Enthält keine Aussage über matter.js oder chip;
   nur Eigentümerentscheidung, Go-Verhalten und drei Testdateien (`tx_stored_order_test.go`, `kept_window_test.go`
   existieren; `kept_order_test.go` ebenfalls). `CHANGELOG.md:28` ebenso ohne Referenzaussage.
   Nicht geprüft: ob das Go-Verhalten die Sätze erfüllt (Code-Review, Opus).
