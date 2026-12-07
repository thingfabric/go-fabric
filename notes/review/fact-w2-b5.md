# Fakt-Notiz W2 / B5 — Sicherheits-Gegenlesung (Fable, 2026-12-07)

Gelesen: Worktree `../go-fabric-w2-b5`, `git log d85ba94e8..HEAD` (10 Commits, HEAD bc0018a7b). Maßstab
`plan-pr-b.md` §1.4 (:74-85), §3 (:348-363). matter.js am Pin db91886c (`parity/schema.json:7`), Checkout-HEAD = Pin.
Zeilen ohne Präfix beziehen sich auf den Worktree.

**Nicht gefunden:** Die Owner-Entscheidungen zu B5 stehen nicht am Dateiende von `notes/review/wave-plan.md`
(weder Hauptrepo noch Worktree; `grep 2026-12-07` leer). Gelesen wurden sie nur aus den Commit-Texten e333c28be,
c5ce6fa4d, 3591cfda1. Ob diese die Entscheidungen vollständig wiedergeben: **unverifiziert**.

**Ergebnis: 0 high, 0 medium, 9 low.** §3-Zeilen B5 sind erfüllt.

## 1. EnsureEntry — hält

Gemessen (`cluster/core/access_control.go`):

- `:1681-1682` `writeMu` über Fabric lesen (`:1687`), ACL lesen (`:1695`), vergleichen (`:1700`), speichern (`:1704`)
  — dieselbe Sperre wie der Controller-Write (`:1171-1172`, Lesen `:1181`, Speichern `:1191`).
- Fehlende oder `FabricPendingAdd`-Fabric: `(false, nil)`, kein Schreiben (`:1691-1693`). Store ohne Fabric-Liste:
  Fehler, kein Schreiben (`:1683-1686`) — strenger als `fabricGone` (`:946-949`, weist dort nichts ab).
- Kein `AccessControlEntryChanged`: die Funktion fasst den Emitter nicht an. Kein Callback unter der Sperre
  (`markACLHeld` `:1707` ist intern). `dataVersion.Bump()` nach Freigabe (`:1671-1674`).
- Gleichwertig zum Stand davor (`d85ba94e8:node/local_acl.go` + `NotifyLocalEntryInstalledOn`), nur in einem Schritt.
- Verlieren/Doppeln zwischen Prüfen und Speichern: nein — beide Schreiber lesen unter `writeMu`. Ein Controller-
  Replace-All **nach** EnsureEntry entfernt den Eintrag, wenn seine Liste ihn nicht enthält (letzter Schreiber
  gewinnt, wie matter.js `setStateOf` gegen einen Write).
- Gleichheit: `aclEntryStruct` normalisiert leere/nil Subjects und Targets (`access_control_auxiliary.go:438`, `:441`);
  beide Stores stempeln FabricIndex und Position neu (`store/acl.go:86-87`, `memstore.go:558`,
  `storetest.go:484`). Der Rundlauf Store → Vergleich ist stabil, **kein wiederholtes Anhängen** für die Einträge des
  Knotens (keine Subjects, ein Target).

| # | Stelle | Schwere | Befund | Fix-Vorschlag |
| --- | --- | --- | --- | --- |
| L1 | `endpoint/dispatcher.go:700-710` gegen `access_control.go:1171` | low | Ein Listen-Append des Controllers liest die Liste (`appendListValue`) **vor** `writeMu` und schreibt dann die ganze Liste; ein EnsureEntry dazwischen geht verloren (fail-closed: der Operate-Eintrag fehlt bis zum nächsten Start/CommissioningComplete). Nicht von B5 eingeführt. | Append unter `writeMu` zusammenführen (Server-seitiger Append-Pfad) oder als bekannte Lücke in `matter_behaviour_findings.md`. |
| L2 | `access_control.go:1704` | low | Keine Prüfung gegen `AccessControlEntriesPerFabric` (Controller-Pfad `:1064`); nach 4 Controller-Einträgen hält die Fabric 5–6, das Attribut nennt 4, ein Zurückschreiben der gelesenen Liste antwortet ResourceExhausted. Wie vorher und wie matter.js (lokaler Akteur kehrt vor der Zählung zurück, s. by_design-Fakten). | So lassen und im Doc-Kommentar sagen; oder Eintrag des Knotens aus der Zählung ausnehmen. Owner-/Fable-Frage für B9, kein Blocker. |
| L3 | `access_control.go:1665-1669` | low | Öffentliche API prüft nur `FabricIndex.IsValid()`: AuthMode PASE, Group+Administer, Subjects/Targets über den Grenzen werden gespeichert und von `CheckACL` ausgewertet. Der Host ist vertrauenswürdig, aber die Regeln 4–12 (`:1036-1052`) gelten für ihn nicht. | Dieselbe semantische Prüfung wie der Write-Pfad (ohne Längengrenze) oder den Satz „ungeprüft, lokaler Akteur" in den Doc-Kommentar. |
| L4 | `access_control.go:1700` | low | Vergleich ist reihenfolgeabhängig in Subjects/Targets (`reflect.DeepEqual`); ein Host-Eintrag mit umsortierten Subjects wird als neu angehängt. Für die Knoten-Einträge ohne Wirkung; Wachstum höchstens ein Eintrag je abweichender Form und Aufruf. | Doc-Satz „Reihenfolge zählt" genügt. |
| L5 | `access_control.go:1671-1674` | low | Kein `changes.Notify` für `Acl` (nur der Drop meldet, `:597`): ob ein Abonnent von `Acl` den lokalen Eintrag ohne weiteren Anlass berichtet bekommt, bleibt **[U]** wie in §1.4; unverändert gegenüber vorher. | In B9 klären (matter.js `acl$Changed` feuert bei `setStateOf`); ggf. Findings-Register. |

## 2. Observer — hält

Gemessen:

- Knoten zuerst: `node/node.go:531-532` (FabricRemoved/Updated), `node/root.go:340` (CommissioningComplete),
  `node/commissioning.go:145` (Fenster, Fenster erzeugt `:111`) — alle in `New`, Stop-Funktion verworfen; Server
  werden vom Knoten selbst gebaut (`root.go:232`, `:266`, `:749`). `observe.Listeners.Emit` läuft in
  Registrierreihenfolge über eine Kopie, jeder Callback einzeln in `Contain` (`internal/observe/observe.go`).
- Sicherheitsrelevantes Aufräumen liegt vollständig im ersten Callback (`node.go:1109` → `fabricRemoved` `:882`:
  `dropFabricState`, `caseIDs.forget`, `forgetClientPeers`, `WithdrawFabric`, `EmitFabricRemovedContext`); der
  Gruppen-Zustand wird vor dem Emit serverintern gemeldet (`operational_credentials.go:1025`). Ein Host-Callback
  (Panic oder Blockade) läuft danach und kann es weder verhindern noch abbestellen.
- Emit ohne Server-Sperre: RemoveFabric `:3049`, Rollback `:1028`, `:1137`, CommissioningComplete
  `general_commissioning.go:1409` (nach `g.mu.Unlock()`), Fenster `bridge/commissioning_window.go:1304`.
  **Ausnahme** UpdateNOC `:2838` unter `nocMu` (`:2688-2690`) — dokumentiert an `OnFabricUpdated` (`:803-809`),
  unverändert gegenüber dem alten Hook.

| # | Stelle | Schwere | Befund | Fix-Vorschlag |
| --- | --- | --- | --- | --- |
| L6 | `operational_credentials.go:2838` unter `nocMu` | low | Ein Host-Callback, der in RemoveFabric/PrepareFreshFailSafe/CommitFailSafe/OnFailSafeExpiry zurückruft, verklemmt; einer, der blockiert, hält `nocMu` und damit AddNOC und den Fail-Safe-Rollback (`:1152`) auf. Vorher genauso (ein Host-Slot), jetzt beliebig viele. | Kein Blocker. Sauberer: unter `nocMu` nur den Knoten-Callback, die Host-Callbacks nach der Freigabe (im `defer` `:2689-2692`) — Formfrage für den Owner. |
| L7 | `general_commissioning.go:1397-1409` | low | Fensterende (`commissioned`) und PASE-Löschen (`closePASE`) sind hinter **alle** Callbacks deferiert; ein blockierender Host-Callback hält Fenster und PASE-Session offen, bis deren eigene Timer greifen, und die Antwort zurück. Panic ist gedeckt, Blockade nicht. Vorher genauso. | Knoten-Callback, dann Fensterende + PASE-Löschen, dann Host-Callbacks; oder Doc-Satz „darf nicht blockieren". |
| L8 | `node/node.go:1287-1290` mit `operational_credentials.go:1027-1029` | low | Der Knoten-Callback selbst läuft jetzt in `Contain`: paniert sein Aufräumen bei einem Laufzeit-Rollback, wird das geschuldete Ereignis trotzdem quittiert (`ack` nach `hooks`), das „mindestens einmal" deckt den Fall nicht mehr. Der Start-Pfad ruft direkt (`node.go:1235`) und quittiert bei Panic nicht. Nur bei einem Modulfehler erreichbar. | `owedFabricEvent` quittiert nur, wenn der erste Callback nicht paniert hat (Rückgabe aus `emit`), oder so lassen und im Kommentar `:1278-1286` sagen. |

## 3. Stop / Start — hält

Gemessen:

- `bridge.Stop`: Subscriptions, PASE, sichere Sessions und BLE enden vor allem anderen (`bridge.go:2563-2566`),
  Listener schließen vor den Waits (`:2641-2646`); ein abgeschnittener Wait wird gesammelt, der Rest des Abbaus
  läuft (`:2649-2690`), dann `ErrStopIncomplete` (`:2692-2694`). Nichts Sicherheitsrelevantes bleibt offen; übrig
  sein kann ein Handler-Goroutine mit beendetem Kontext.
- `node.stopLocked`: `stopParts` (PASE, Reaper, Subscriptions, Client-Stacks) davor; bei `ErrStopIncomplete` wird
  `stopped` gesetzt, alles Weitere läuft, nur der eigene Store bleibt offen; das nächste Stop schließt ihn.
- `Start`: unverändertes Verhalten, nur sichtbar. Fabric-Liste nicht lesbar → keine CASE-Identität, kein Fenster
  (`switch … case err != nil`), `commissioned=false`; Identität einer Fabric nicht geladen → kein CASE, kein
  Record für sie; keine geladen → kein Fenster. Der Knoten antwortet auf nichts, was er nicht kann: fail-closed.
  `started` wird gesetzt, Stop nimmt ihn herunter. `Run` läuft weiter und loggt (Owner laut 3591cfda1).
- **Nicht gelesen:** `reestablishFormerSubscriptions` für eine Fabric ohne geladene Identität, `ICDManagement.Start`
  — **unverifiziert**, von B5 nicht berührt.

| # | Stelle | Schwere | Befund | Fix-Vorschlag |
| --- | --- | --- | --- | --- |
| L9 | `node/node.go:1677-1683` `stopLocked` (zweites Stop → `closeOwnedDB` ohne erneuten Wait); `node/groupsend.go:56-70` | low | (a) Das zweite Stop schließt den Store, ohne zu prüfen, ob der Handler inzwischen fertig ist — dokumentiert („the host asked again"), aber nicht gemessen. (b) `servesGroups` liest die Topologie beim Start; ein Groups-Server, der später per Reassemble kommt, hat den fehlenden Sende-Socket nur im Log. | (a) so lassen oder im zweiten Stop den Handler-Wait wiederholen; (b) Doc-Satz an `ErrStartIncomplete`. |

## Fix vor Integration

Keiner (kein high, kein medium).

## by_design-Fakten (Zeilen am Pin db91886c)

1. **Gleichheit in EnsureEntry.** matter.js vergleicht sieben Einzelfelder: `fabricIndex`, `privilege`, `authMode`,
   `subjects?.length === 0`, `targets?.length === 1`, `targets[0].endpoint`, `targets[0].cluster`
   (`WebRtcTransportRequestorServer.ts:157-166`); `targets[0].deviceType` wird nicht verglichen. Angehängt wird mit
   `subjects: []` (`:170-176`), geschrieben über `setStateOf` (`:178`). Go vergleicht die ganze Struktur
   (`access_control.go:1699-1700`), also zusätzlich `DeviceType == nil`. Ein Target mit Endpoint **und** DeviceType
   weist Gos Write-Pfad ab (Regel 11, Kommentar `:1051`), für Controller-geschriebene Listen fallen beide Mengen zusammen.
   Go behandelt nil und leer gleich (`access_control_auxiliary.go:438`, `:441`). matter.js setzt beim
   Controller-Write leere `subjects`/`targets` auf `null` (`AccessControlServer.ts:183-190`); ob das im Zustand so
   stehen bleibt und `subjects?.length === 0` dann einen zurückgeschriebenen Eintrag verfehlt: **unverifiziert**
   (nur die Zuweisung gelesen). Sicherheitlich unbedenklich: die strengere Gleichheit kann höchstens einen
   zusätzlichen Operate-Eintrag anhängen, nie eine Berechtigung weiten.
   Dazu: lokaler Akteur kehrt nach der AuxiliaryType-Weigerung zurück (`AccessControlServer.ts:149-156`), **vor**
   der Zählung gegen `accessControlEntriesPerFabric` (`:178-181`) — die Längengrenze gilt in matter.js für den
   lokalen Eintrag nicht (deckt L2). Kein Ereignis: `:286-302` (TODO `:296-297`).
2. **Panic im commissioning-complete-Callback enthalten.** matter.js' `BasicObservable` fängt den Fehler eines
   Observers und gibt ihn an `handleError` (`packages/general/src/util/Observable.ts:357-362`), dessen Vorgabe ihn
   weiterwirft (`:229-231`); ein eigener Handler ist Konstruktor-Option (`:209-212`). Go enthält und loggt jeden
   Callback einzeln (`internal/observe`, `fabric_hooks.go:46-48`). Das ist eine Abweichung von der Vorgabe; ob das
   konkrete matter.js-Ereignis (`failsafeContext.commissioned`, im Go-Kommentar `DeviceCommissioner.ts:164`) einen
   eigenen Fehler-Handler trägt: **nicht gelesen**. Der Kommentar `node/node.go` (Observable.ts `:55`, `:70` „at
   db021da0") trifft am Pin db91886c zu (`on` `:55`, `off` `:70`), nennt aber den alten Pin → L8 der W1-Notiz
   (Zitat-Pins, B9).
3. **ErrStartIncomplete.** Keine matter.js-Zeile gelesen; der neue Code macht dazu auch keine Mirrors-Aussage
   (die vorhandenen Zitate an der Fenster-Entscheidung, `CommissioningServer.ts:266-273 at b25ed960`, sind
   unverändert und nicht von B5). Als Fakt belegt ist nur die Go-Seite: fail-closed je Schritt, s. Abschnitt 3.
   Ein by_design-Eintrag braucht hier einen eigenen Fable-Read von matter.js' Start (`ServerNode`/`NodeLifecycle`)
   — **offen für B9**.
