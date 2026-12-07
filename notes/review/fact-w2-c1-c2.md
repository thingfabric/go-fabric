# Fable-Read W2: C1 (E19) und C2 (E16/E20, #166–#168) — Faktennotiz

Stand: `wave-bc` @ 83a7b8752. matter.js am Pin db91886c (`parity/schema.json` → `matter.sourceCommit`, `../matter.js` HEAD
identisch). Maßstab `notes/review/plan-pr-c.md` §1.3, §1.4, §3. Nur gelesen, nichts ausgeführt (keine Tests, keine Guards).
„Pin" = db91886c. Kürzel: `Req.ts` = `packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts`,
`SUM.ts` = `packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts`.

Ergebnis: **0 high, 2 medium, 9 low.** Beide medium sind vorbestehend (kein Regress von C1/C2), liegen aber auf Flächen,
die C2 neu geschnitten hat.

## C1 — Antworten auf die Fragen

- **`RequestorCanConsent` nur mit `CanConsent`:** ja. `cluster/core/ota_requestor_query.go:430-433` setzt das Feld nur bei
  `CanConsent && !LocalConfigDisabled`, sonst bleibt es weg — wie `Req.ts:855`. Weitergereicht unverändert
  `node/ota.go:30`.
- **`RequestUserConsent` nur dann gefragt:** ja. Braucht der Provider Consent und `!CanConsent`, endet der Query vor dem
  Aufruf (`ota_requestor_query.go:333-338`: Provider „no update", Idle/Success) — wie `Req.ts:738-745`. Der einzige Aufruf
  steht dahinter (`:440-443` → `:499-505`), Fehler → Idle/Failure wie `Req.ts:886-898`.
- **Kein Image ohne Applier als angewendet gemeldet:** ja, doppelt. `Config.Validate` (`node/config.go:1107-1109`) und
  `buildOtaRequestor` (`node/ota.go:18-20`) lehnen ab; darunter bleibt mattercores später Pfad: `Applier == nil` →
  Fehler → `inProgress = nil`, Idle mit `ChangeReasonFailure` (`ota_requestor_query.go:934-946`) wie `Req.ts:1273-1281`.
  `VersionApplied` entsteht nur in `handlePreviousUpdateOnStart`, wenn die laufende Version die gemerkte ist (`:956-968`).
- **Mirrors-Kommentare am Pin:** `node/config.go:865-866` (`:1293-1295`, `:1297-1304`) stimmt; `:875-877`
  (`:1376-1381` Default false; `:855`) stimmt; `:882` (`:410`, `:1323`) stimmt. Der Klassenkommentar `Req.ts:142` sagt
  weiter „Default is set to true" — der Code `:1381` (`canConsent = false`) gilt, wie §1.3 festhält.
- **Daemon-Zitat `OtaRequestorTestInstance.ts:65, :327-335`** (`examples/reference-bridge/main.go:578-583`): stimmt.
  `:65` ist `ANNOUNCED_QUERY_DELAY = Millis(250)`, `:335` setzt `announcedUpdateQueryDelay`, `:330-333` begründet es.
  `examples/reference-bridge/ota.go:60-63` (`:166-168`, `requestUserConsent` gibt true) stimmt.

## C2 — Antworten auf die Fragen

- **Session-Bindung an die Route unverändert:** ja. `git diff 13e04e94e..HEAD -- client/exchange/session.go` ist allein
  22f07c9b1: `SetRoute` (`client/exchange/session.go:147-162`) prüft und schreibt wie vorher (nur gültige UDP-Route, nur
  UDP-Session, unter `s.mu`), nur die Benachrichtigung wechselt von einem Zeiger auf `observe.Listeners`. `adoptSource`
  unberührt. `client/handshake/server.go` im selben Bereich gehört f5baf0613 (`SendOptions.OnTransmitted`), nicht C2.
- **Zweiter Beobachter und die Route:** Ein Beobachter bekommt die Route als Wert, nach dem Schreiben, außerhalb von
  `s.mu` (`:155-161`); er kann sie über die Registrierung weder ändern noch den Beobachter des Peers verdrängen (das war
  #166) noch ihn durch eine Panic abbrechen (`internal/observe/observe.go:58-65`, `Contain`). Setzen kann er die Route nur
  über das ohnehin exportierte `SetRoute` — keine neue Fähigkeit.
- **`client/peer` doppelt / gar nicht:** Jede Emission hat genau eine Stelle und eine Liste (`peer.go:409`, `:463`, `:550`,
  `:555`; `set.go:245`, `:304`; `monitor.go:299`, `:310`; `connection.go:1344`); kein zweiter Pfad mehr. „Gar nicht"
  gibt es in drei benannten Fällen: L2 (Fenster bei `OnPeerAdded`), M1 (niemand hört `OnSessionMigrated`), und
  dokumentiert die Sessions eines geschlossenen Peers (`observer.go:112-116`).
- **Beobachter unter einem Lock:** nein. Alle neun Emissionen laufen nach `Unlock` bzw. ohne `p.mu`/`s.mu`/`m.mu`;
  `Listeners.Emit` klont unter dem eigenen Lock und ruft ohne ihn (`observe.go:53-59`). `addSession` ruft
  `OnRouteChanged` unter `p.mu` (`peer.go:441`) — das ist nur `Add`, kein Callback.
- **`Manager.Close` wartet nicht:** Ja, ein vor `Close` eingereihtes Ereignis kann den Host nach der Rückkehr von
  `Controller.Close` erreichen (`controller/internal/updates/observe.go:92-99`, dokumentiert `controller/software_updates.go:31-33`).
  **Nicht sicherheitsrelevant:** ein Consent nach `Close` bleibt im Speicher — `takeConsentSaveLocked` speichert bei
  `m.closed` nicht (`consents.go:141`), `startAnnouncementLocked` tut bei `m.suppress` nichts (`manager.go:2035`), und
  `Close` setzt beides zuerst (`manager.go:596-597`). Siehe L8.
- **`by_design.md:9969`, „matter.js hat kein `onOtaStatusChange` mehr":** am Pin bestätigt — kein Treffer für
  `onOtaStatusChange` im ganzen Checkout (`grep -rn --include='*.ts'`, ohne `node_modules`). Der Eintrag selbst ist aber
  veraltet, siehe M2.

## Befunde

### medium

- **M1 — `client/peer/observer.go:125-132`, `controller/controller.go:639-643`** (vorbestehend, kein C2-Regress).
  `Set.OnSessionMigrated` hat außerhalb der Tests keinen Abonnenten; der Controller schließt nach einer Migration des
  Adressmonitors (`client/peer/monitor.go:297-299`) die Subscriptions des Peers nicht, obwohl der Kommentar matter.js
  `PeerAddressMonitor.ts:244-246` als Vorbild nennt (am Pin gelesen: `:243` setzt die Adresse, `:246`
  `interaction.subscriptions.closeForPeer`). Bei 13e04e94e war `peer.Context.SessionMigrated` im Controller ebenso
  unverdrahtet. Weder `by_design.md` noch `matter_behaviour_findings.md` nennen es. **Unverifiziert:** ob Gos
  Socket-Modell das Schließen entbehrlich macht (matter.js begründet es mit „hand the device our new socket").
  Fix: in `openPeers` `c.peers.OnSessionMigrated(…)` → `c.live.subs` → `CloseForPeer` (wie `controller/ota.go:222-226`),
  mit Test; oder als Lücke in `matter_behaviour_findings.md`.
- **M2 — `notes/parity/by_design.md:1069-1071` und `:9967-9969`** (vorbestehend). `:1071` verankert `transfer_started`
  in „`onOtaStatusChange` (`:1253-1321`)" — die Funktion gibt es am Pin nicht (`SUM.ts:1257-1259` ist
  `requestConsentForUpdate`); `:9967-9969` (`BD-Matter-OTAManager-LegacyStatusPhase`) beschreibt `Manager.OnStatusChange`
  und eine Phase ohne Attempt, die es im Go-Code nicht mehr gibt (kein Treffer `OnStatusChange` unter `controller/`), mit
  „closes at v0.26.0". Fix: `:1071` auf `#reportAttemptStatus` (`SUM.ts:2021-2050`) umstellen; die Zeile `:9967` schließen
  und durch den Eintrag zu Kandidat (c) ersetzen.

### low

- **L1 — `client/peer/peer.go:441`, `:464-465`.** `stopFollow` läuft nur im Worker; lehnt `goWork` ab (Peer zwischen
  `Unlock` `:461` und `goWork` geschlossen, `:239-241`), bleibt der Folge-Beobachter auf der Session registriert. Fix:
  `stopFollow()` aufrufen, wenn `goWork` nicht startet (bool-Rückgabe), oder im Schließpfad des Peers.
- **L2 — `controller/controller.go:639-641`.** Der Reboot-Armer hängt jetzt je Peer in `OnPeerAdded`; bei 13e04e94e war
  es der Set-Hook (`controller.go:544`, `SessionAdded: c.sessionAdded`), der jede Session sah. Im dokumentierten Fenster
  (`observer.go:100-108`: `Adopt` derselben Adresse zwischen `set.go:243-245`) entgeht dem Armer und der Trace die erste
  Session. Fix: `addSession` wartet, bis `peerAdded` für den Peer gelaufen ist, oder das Fenster in `controller.go`
  benennen.
- **L3 — `client/peer/observer.go:61-62`.** `Peer.ts:259-261` ist am Pin der Doc-Kommentar; der Getter `get sessions()`
  steht `:264-266`. `:68` stimmt. Fix: `:264-266`.
- **L4 — `client/peer/observer.go:76-78`, `client/peer/peer.go:371-372`.** `Peer.ts:576-580 at db021da0` ist dort `#save`
  (bei db021da0 gelesen — §1.4s „unverifiziert" ist damit erledigt); am Pin steht `#save` `:566-570`. `:190-195` stimmt am
  Pin. Fix: beim nächsten Anfassen auf den Pin heben.
- **L5 — `client/peer/monitor.go:195-197`.** Der Kommentar nennt noch „the set's SessionMigrated hook"; es ist
  `Set.OnSessionMigrated`.
- **L6 — `node/config.go:876`.** `:739-742` endet vor dem Reset und dem `return` (`Req.ts:743-744`); der Zweig ist
  `:739-745`. Inhaltlich richtig.
- **L7 — `examples/reference-bridge/main.go:578-583`.** Das Zitat deckt die 250 ms; `canConsent: true` des
  Cert-Requestors steht `:337-340` (so schon `by_design.md:2817-2818`). Fix: `:337-340` für `CanConsent` ergänzen.
- **L8 — `controller/internal/updates/observe.go:92-99`.** Nach `Close` laufen alle noch eingereihten Ereignisse; ein
  `AddUpdateConsent` aus so einem Callback meldet Erfolg und ist beim Neustart weg (`consents.go:141`). Fix (optional):
  `close()` leert die Queue, dann überlebt höchstens das eine laufende Ereignis; sonst im `Observe`-Kommentar sagen, dass
  Aufrufe nach `Close` nichts mehr speichern.
- **L9 — `docs/guides/migrating-to-the-facade.md:284`.** Nennt `node.OTAConfig.Harness` als „not public
  (`internal/nodeseam`)"; C1 hat den Harness-Modus ganz entfernt (`CHANGELOG.md:197`). Fix: auf `CanConsent` +
  `AnnouncedUpdateQueryDelay` zeigen.

Notiz ohne Befund: zwei gleichzeitige `SetRoute` können ihre Beobachter in anderer Reihenfolge erreichen als sie
geschrieben haben (`session.go:155-161`, Emission nach `Unlock`); der Peer liest `s.Route()` neu (`peer.go:441`,
`:532-537`) und ist nicht betroffen, ein Beobachter, der das Argument nimmt, schon. War vor C2 gleich.

## Fix vor PR 1

- **M1:** `OnSessionMigrated` im Controller an `Subscriptions.CloseForPeer` hängen — oder die Lücke ins Findings-Register.
- **M2:** `by_design.md:1071` und `:9967-9969` berichtigen (zusammen mit dem Eintrag zu (c)).

## by_design-Fakten (Zeilen am Pin db91886c)

**(a) Applier fehlt → Fehler bei `New` statt in `applyUpdate`.**
- `Req.ts:1293-1295`: Default `applyUpdate` wirft `ImplementationError("To apply the update the applyUpdate() method must
  be implemented.")`. `:1297-1304`: Default `requestUserConsent` wirft ebenso („Seems 'canConsent' is set, but
  requestUserConsent() not implemented. Declining update").
- `Req.ts:1273-1281` (in `#applyPreparedUpdate`): der Wurf wird gefangen, `logger.error`, `updateInProgressDetails = null`,
  `#resetStateToIdle(ChangeReason.Failure)`. matter.js prüft bei der Konstruktion nichts: es lädt herunter, fragt
  ApplyUpdateRequest und scheitert erst beim Anwenden.
- Go: `node.Config.Validate` lehnt `OTA != nil && OTA.Applier == nil` mit `ErrOTAApplierRequired` ab
  (`node/config.go:903-907`, `:1107-1109`). `mattercore.OTARequestorConfig.Applier == nil` bleibt erlaubt und verhält sich
  wie matter.js (`cluster/core/ota_requestor_query.go:499-503`, `:934-946`) — die Abweichung liegt allein in der Fassade.
- Dazu: `canConsent = false` ist Default (`Req.ts:1381`); `node.OTAConfig.CanConsent` übernimmt ihn.

**(b) Update-Manager-`Close` wartet nicht auf die Auslieferung.**
- matter.js stellt synchron zu: `#mutate` (`SUM.ts:550-562`) leert die Outbox, wenn die äußerste Änderung zurückkehrt;
  `#queueEvent` (`:564-569`); `#emitQueuedEvents` (`:571-583`) ruft die Emits nacheinander, ein Listener-Fehler wird
  geloggt, und auf einen asynchronen Listener wird **nicht** gewartet (`:577`,
  `Promise.resolve(result).catch(logListenerError)`). Der Kommentar `:539-548` hält fest, dass `Observable` einen Emit
  beim ersten werfenden Listener abbricht.
- Abbau: `#nodeGoingOffline` (`:296-310`) und `[Symbol.asyncDispose]` (`:2127-2138`) setzen `suppressUpdates`, stoppen
  die Announcements, beenden die Attempts; keiner wartet auf Listener — es gibt nichts Eingereihtes.
- Go: eigene Zustell-Goroutine mit Queue (`controller/internal/updates/observe.go:56-90`); `Close` wartet auf Arbeit und
  Saves (`manager.go:619-620`), dann `obs.close()` ohne Warten (`observe.go:92-99`), damit ein Beobachter den Controller
  aus seinem Callback schließen kann. Folge: vor `Close` eingereihte Ereignisse kommen danach noch an. Gos eigene Form
  (ADR 0025), kein Mirror; die Panic-Isolation je Beobachter weicht von matter.js' Abbruch beim ersten Wurf ab.

**(c) `UpdateStatus` als eigener Ereignistyp.**
- matter.js hat vier Ereignisse: `updateAvailable` (`SUM.ts:2285`), `updateApplying` (`:2298`), `updateDone` (`:2301`),
  `updateFailed` (`:2309`). Kein Status-Ereignis und kein `onOtaStatusChange` am Pin (kein Treffer im Checkout).
- `#reportAttemptStatus` (`SUM.ts:2021-2050`) loggt den Wechsel, setzt den Status am Attempt, kehrt bei
  `suppressUpdates` zurück und emittiert allein bei `Applying` — einmal, `if (!wasApplying)` — `updateApplying`.
- Go meldet jeden Status zusätzlich als `softwareupdate.UpdateStatus` (`controller/softwareupdate/events.go:68-73`):
  `reportAttemptStatusLocked` reiht ihn **vor** der `suppress`-Prüfung ein (`controller/internal/updates/manager.go:1347-1350`),
  `updateAppliedLocked` meldet `Done` mit der Version aus NotifyUpdateApplied (`:2374-2375`), `postStatusLocked`
  (`:2400-2406`). Go-only; zugestellt wie jedes Ereignis, nie auf dem Pfad, der die Nachricht des Knotens empfing.
- Der neue Eintrag ersetzt `BD-Matter-OTAManager-LegacyStatusPhase` (M2).

## Nachlese (Textlesung 2026-12-07, Pin db91886c, Checkout `../matter.js` auf dem Pin)

Abkürzungen: `SUM.ts` = `packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts`,
`Prov.ts` = `packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts`.

**N1 — `BD-Matter-OTAManager-UpdateStatusEvent` (`by_design.md:9968-9970`): hält, eine Präzisierung.**
- Gemessen: Events `SUM.ts:2285`, `:2298`, `:2301`, `:2309` (Klasse `:2280`); `onOtaStatusChange` ohne Treffer in
  `packages/**/*.ts` (ohne `node_modules`, `dist`); `#reportAttemptStatus` `:2021-2050` (Log `:2023-2025`, `setStatus`
  `:2026`, `suppressUpdates` `:2028-2030`, `updateApplying` `:2046-2048`).
- Ungenau: „emits only at `Applying`, once". Zwischen `suppressUpdates` und dem Emit steht `:2031-2034`: ohne
  verknüpften Queue-Eintrag (`#linkAttempt`, bei `Cancelled` `#linkedEntry`) kehrt die Funktion zurück. Ein `Applying`
  eines unverknüpften Attempts emittiert nichts; „once" gilt je Übergang nach `Applying` (`wasApplying` `:2022`), nicht
  je Update (Doc `:2288-2291`: feuert erneut, wenn der Peer nach einem Fehler wieder anwendet).
- Go gemessen: `reportAttemptStatusLocked` reiht vor der `suppress`-Prüfung ein (`manager.go:1347` vor `:1348`);
  `updateAppliedLocked` `:2374`; `postStatusLocked` `:2402-2406`; `providerPorts.ReportAttemptStatus`
  (`provider.go:230-238`) meldet nichts für einen beendeten Attempt oder einen `unless`-Treffer — „every status" heißt
  also: jeden, den der Manager festhält. Test: `controller/ota_e2e_test.go:259`, `:271`, `:388-389`.
- Ersatz für den Satz „`#reportAttemptStatus` (`:2021-2050`) logs … as `updateApplying`.":
  > `#reportAttemptStatus` (`:2021-2050`) logs the change, sets the status on the attempt, returns while `suppressUpdates` is set or when no queued update is linked to the attempt (`:2028-2034`), and emits one event only, `updateApplying`, when a linked attempt becomes `Applying` and was not `Applying` before (`:2046-2048`).
- Ersatz für „The Go manager reports every status in addition as …": „The Go manager reports every status it records
  in addition as …" (Rest unverändert).

**N2 — Absatz `by_design.md:1062-1075`: der neue Verweis hält, die alten Zeilen des Absatzes nicht.**
- `#reportAttemptStatus` `SUM.ts:2021-2050 at db91886c`: hält.
- Falsch am Pin (unbeschriftete Altzeilen): `:1420-1438` ist `#announce`, nicht die Events (`:2280-2309`); `:886` ist
  die `suppressUpdates`-Prüfung in der Abfrage, `:1317` ein `continue`, `:829`/`:878` Leerzeilen, `:1279` das Log in
  `#queueUpdate`, `:1123` ein Kommentarende; `#queueUpdate` ist `:1266-1293`, nicht `:892-920`; `Prov.ts:308-327` ist
  das Ende der QueryImage-Antwort und der Kopf von `applyUpdateRequest`, der BDX-Listener meldet `Downloading` in
  `Prov.ts:271-279`.
- Am Pin gemessen: `updateAvailable` `SUM.ts:1258`; `updateApplying` `:2047`; `updateDone`/`updateFailed` über
  `#dequeue` (`:529-537`, Emit `:535`) aus `:1128` (done) und `:494`, `:1162`, `:1710` (failed), dazu direkt `:1165`.
- Unvollständig: der Absatz zählt vier Go-only-Ereignisse; `status` ist das fünfte.
- Ersatz für den Absatz ab „`softwareupdate.Manager.Observe` mirrors" bis „(`OtaSoftwareUpdateProviderServer.ts:308-327`).":
  > `softwareupdate.Manager.Observe` mirrors the four events of `SoftwareUpdateManager.ts:2280-2309` at `db91886c` (`updateAvailable` :1258, `updateApplying` :2047, `updateDone` and `updateFailed` through `#dequeue` :529-537 from :1128 and from :494/:1162/:1710, `updateFailed` also :1165) and adds two the host needs to drive a UI and matter.js does not emit: `consent_changed` (AddUpdateConsent / RemoveConsent) and `check_finished` (the end of QueryUpdates, with the per-product errors it logged and passed over). Both are marked Go-only in the doc comments. Three more are Go-only too: `queued`, where `#queueUpdate` (`:1266-1293`) adds an entry or gives a queued one a new target, `transfer_started`, at the entry's first `Downloading` as `#reportAttemptStatus` records it (`:2021-2050`), which the provider reports when the node's BDX session starts (`OtaSoftwareUpdateProviderServer.ts:271-279`), and `status` (BD-Matter-OTAManager-UpdateStatusEvent).
- Nebenbefund, nicht Teil des Auftrags: `controller/internal/updates/manager_parity_matterjs_test.go:27`, `:141` nennen
  noch `onOtaStatusChange (SoftwareUpdateManager.ts:1253-1321)`, das es am Pin nicht gibt.

**N3 — `client/peer/observer.go:125-129` (`OnSessionMigrated`): hält nicht für Go.**
- matter.js gemessen: `PeerAddressMonitor.ts:243` setzt `session.channel.networkAddress`, `:244-245` ist der Kommentar
  („Subscriptions still target the old address for device->client reports; close them so they re-establish and hand
  the device our new socket."), `:246` `closeForPeer`; `ClientSubscriptions.ts:163-171` schließt jede Subscription des
  Peers und setzt den Timer neu. Der Setter (`MessageChannel.ts:134-138`) ändert allein die Zieladresse des Kanals.
- Lesart (aus dem Kommentar, nicht weiter gemessen): die „old address" ist die Adresse dieses Clients, wie das Gerät sie
  für seine Reports hält; der neue Subscribe-Austausch gibt ihm die aktuelle. Wo matter.js nach dem Wechsel einen
  anderen Socket nimmt, wurde nicht gelesen (unverifiziert).
- Go gemessen: Registrierung nach (Peer, Subscription-ID) (`client/interaction/subscriptions.go:53`, `:163-171`),
  nichts daran trägt eine Netzadresse; `CloseForPeer` `:193-207`; `controller.sessionMigrated`
  (`controller/controller.go:656-660`). Auf dieser Seite zielt also nichts auf eine alte Adresse.
- Ersatz für den Doc-Kommentar:
  ```go
  // OnSessionMigrated registers fn for every move of a session the address
  // monitor made to another of its peer's addresses. matter.js closes the
  // peer's subscriptions after such a move, to be re-established
  // (PeerAddressMonitor.ts:243-246 at db91886c,
  // ClientSubscriptions.closeForPeer, ClientSubscriptions.ts:163-171); the
  // reason its comment gives is the peer's side: the peer still sends its
  // reports to the address it holds for this client, and the new
  // subscription hands it the current one. Nothing on this side targets
  // an address — a subscription is registered by its peer and its id — so
  // the close serves the peer's reports alone; the controller does it
  // with interaction.Subscriptions.CloseForPeer.
  ```
- Gleiche Altzeile in `client/interaction/subscriptions.go:191-192` (`PeerAddressMonitor.ts:244-246` ohne Pin,
  `:160-171` statt `:163-171`; `:160-162` ist der Doc-Kommentar) — hält, Pin fehlt.
