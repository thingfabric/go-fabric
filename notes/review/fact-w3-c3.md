# Fable-Read C3 (E2, Welle v0.36.0) — Sicherheits-Gegenlesung

Gelesen: Worktree `go-fabric-w3-c3`, `83a7b8752..3a1042865` (7 Commits). Maßstab `plan-pr-c.md` §3 (C3-Zeilen),
Brief C3, C-O7. Nur gelesen, kein Testlauf. Zeilen = Stand `3a1042865`. Kein matter.js-/chip-Zitat neu geprüft
(C3 hat keinen neuen Mirror); die Zitate in den verschobenen Kommentaren sind unverändert übernommen, nicht nachgelesen.

## Urteil je Prüfpunkt

1. **`OnSessionClose`, alle Schließpfade — hält.** Alle 13 Aufrufer von `fireOnSessionClose`
   (`secure/operational/manager.go:1067, 1199, 1408, 1421, 1569, 1799, 1811, 1850, 1867, 1891, 1914, 1978, 2206`)
   gelesen: Close, CloseEntry (establishing-Abbruch), CloseFabric, CloseFabricExcept (NOC-Rotation),
   ClosePASESessions, closePeerLost, reapIdle, Per-Peer-Eviction (OpenFromSigma / openFromSigma /
   CompleteEstablishment), Tabelle-voll-Eviction (`AllocateStake` → `closeEvicted`), verdrängter Belegter
   (openFromSigma / openFromPase), CloseAllGraceful. Jeder entfernt den Eintrag unter `mu` (mit Identitätsprüfung,
   also kein Doppel-Close), schließt die Schlüssel (`Session.Close`) **vor** den Beobachtern und ruft sie nach
   `mu.Unlock`. `observe.Listeners.Emit` (`internal/observe/observe.go:65-72`) liefert an einen Schnappschuss in
   Registrierungsreihenfolge, jeder Aufruf in `Contain` — ein Panic lässt weder die Session halb geschlossen
   (sie ist schon aus der Tabelle, Schlüssel genullt) noch die folgenden Beobachter/Einträge aus; der PASE-Hook ist
   ebenfalls gekapselt (`manager.go:565-568`). Eine Ausnahme beim Lock: L1.
2. **`AttachSessionRegistry` / `SessionClosed` — hält.** `SessionClosed`, `purgeSessionState`, `unbindSessionRoute`
   sind im Code unverändert (Diff `bridge/conn.go` nur Kommentare/Typnamen); TCP-Schließen bei letzter Session
   unverändert (`conn.go:294-303`). Detach, ersetzender Attach und Stop lösen das Abo
   (`securechannel.go:2903-2911, 2945-2953`, `bridge.go:2673`); Generationszähler räumt den Verlierer eines
   Attach-Rennens. Stop löst erst am Ende (defer), die Shutdown-Closes erreichen die Bridge noch. Bridge ist
   single-run (`bridge.go:1213-1216`), also kein Restart ohne Beobachter. Reihenfolge-Test auf Bridge-Ebene vorhanden
   (`session_registry_observer_test.go:59`), auf node-Ebene nicht: L3.
3. **`AttachCaseHandlerProvider` — hält.** Jeder Attach mit Provider registriert `ForgetSigma1Replied`
   (`securechannel.go:252-273`); Detach/Ersatz/Stop entfernen genau die eigene Registrierung; alle fünf
   Evict-Stellen des Providers (`began`, `drop(evict)`, `Forget`, `Reset`, `reapLocked`) gehen über `evicted`.
   Ein geteilter Provider bedient jetzt jede angehängte Bridge (vorher: ein Slot, die letzte gewann) — Verbesserung.
   Rest: L2 (Fenster zwischen Veröffentlichen und Registrieren).
4. **`Start`-Prüfung — fail-closed vor dem Socket, hält; nach Start nicht.** `missingRequiredPorts`
   (`bridge.go:1125-1150`) läuft vor Assembly und Bind (`:1253`), `missingGroupMessaging` nach der Assembly, vor
   `openTransports` (`:1268`); ein abgelehnter Start räumt die Assembly (deferred `clearFailedAssembly`). Der
   Test-Opt-out `requiredPortsUnchecked` ist nur aus `bridge/*_test.go` setzbar
   (`required_ports_helpers_test.go:12`), kein Seam, kein Export. `endpoint.UnenforcedACL`
   (`endpoint/dispatcher.go:146`) ist ein eigener Typ, den man hinschreiben muss; nil-Lister verweigert weiter
   (`pinnableACL(nil)` → nil → CheckACL UnsupportedAccess). Nach Start sind alle sechs Ports per nil-Attach
   entfernbar und ersetzbar: M1.
5. **Capabilities — hält.** `SessionRegistry` trägt `OnSessionClose`, `AttestationChallengeFor`,
   `AdoptFabricIndex`, `Sessions` (`securechannel.go:2805-2830`); ein Host ohne sie kompiliert nicht. Der stille
   Rückfall auf `b.sessions` ist entfernt (`receive_dispatch.go:1523-1529, 1631-1637`). `pase_close.go` schließt PASE
   wie vorher: `listPASESessions` ruft `reg.Sessions()` direkt, Filter `IsPASE && !paseCloseDeferred` unverändert
   (`pase_close.go:292-305`).

## Befunde

### high

keine.

### medium

- **M1 — `bridge/securechannel.go:2901-2917` (`AttachSessionRegistry(nil)`), `bridge/ackpump.go:67`,
  `bridge/subscribe.go:194`: Pflicht gilt nur im Moment von `Start`; danach entfernt ein nil-Attach den Port still.**
  Für ACL, SessionLookup und CASE-Provider ist der abgehängte Zustand fail-closed und im Paketdoc genannt. Für die
  Registry nicht: `listPASESessions` liefert leer (`pase_close.go:296-298`) — eine PASE-Session behält nach
  CommissioningComplete / Fail-Safe-Ende ihr implizites Administer bis zum Reaper —, `AdoptFabric` gibt nil zurück
  (`receive_dispatch.go:1526-1528`, AddNOC „gelingt", Session bleibt ohne Fabric), kein Close erreicht
  `SessionClosed`. AckTracker nil: keine ACKs/Retransmits mehr; SubscriptionManager nil: Subscribe primt ohne Abo.
  Verhalten ist alt, aber C3 nennt die Ports „Pflicht" und das Paketdoc beschreibt den Registry- und
  AckTracker-Detach nicht. *Fix:* nil-Attach der Registry, des AckTrackers und des SubscriptionManagers auf einer
  gestarteten Bridge verweigern (Warn-Log, Port bleibt; analog C-O9 für die Fassade) — oder, wenn der Owner den
  Detach behalten will, die Folgen im Paketdoc je Port nennen und als `by_design` führen. Owner-Entscheidung;
  mindestens die Doc-Variante vor der Integration.

### low

- **L1 — `secure/operational/manager.go:1408`:** `fireOnSessionClose(occupied)` läuft vor `unorder()`, also unter
  `establishMu`, wenn ein nicht-establishing Open einen echten Belegten verdrängt. Mit Stake unmöglich
  (`stakes` verlangt `Session == nil`, `:1212-1215`), erreichbar nur über `sessionseam.OpenAt` (`seam.go:29`,
  stake nil). Ein Beobachter, der dort `OpenFromSigma`/`CompleteEstablishment` ruft, verklemmt; das neue Doc
  (`:352-354`) verspricht „outside the manager's locks". Lage unverändert seit vor C3. *Fix:* den Aufruf hinter
  `unorder()` ziehen (Reihenfolge occupied → superseded → excess prüfen) oder das Doc einschränken.
- **L2 — `bridge/securechannel.go:258-266` und `:2907-2920`:** Provider bzw. Registry werden veröffentlicht, bevor
  der Beobachter registriert ist; eine Eviction / ein Close in dem Fenster erreicht die Bridge nicht (vorher
  setzte der Host `SetOnEvict` vor dem Attach). Nur bei Attach auf laufender Bridge relevant. *Fix:* erst
  `OnEvict`/`OnSessionClose` registrieren, dann unter `mu` veröffentlichen (Verlierer per Generation stoppen).
- **L3 — Reihenfolge Subscriptions → Bridge → Events:** nur generisch auf Bridge-Ebene gepinnt
  (`session_registry_observer_test.go:59`); kein Test hält `node/security.go:678-682` (subs vor Attach,
  `events.closed` danach). Ein erneuter `AttachSessionRegistry` derselben Registry stellt die Bridge ans Ende
  (hinter Events). *Fix:* node-Test, der die drei Schritte an einem Close abliest.
- **L4 — `manager_close_observers_test.go:42-56`:** „on every path" deckt Close, CloseEntry, CloseFabric,
  CloseFabricExcept, ClosePeerLostBefore, CloseAllGraceful; nicht Reaper, Per-Peer-Eviction, Tabelle-voll-Eviction
  (`AllocateStake`), `ClosePASESessions`. Am Code gelesen sind sie korrekt; der Plan nennt Reaper und Eviction
  ausdrücklich. *Fix:* vier Tabellenzeilen ergänzen.
- **L5 — `bridge/bridge.go:1156-1177`:** die GroupMessaging-Pflicht wird nur an der Start-Topologie geprüft; ein
  `Reassemble`, das später einen Groups-Server bringt (der Normalfall einer Bridge, deren Geräte nach Start
  erscheinen), bleibt still fail-closed wie zuvor. *Fix:* in `Reassemble` denselben Check als Fehler oder
  Error-Log; sonst im Doc sagen, dass die Pflicht nur den Start betrifft.
- **L6 — `bridge/bridge.go:1132, 1144`, `securechannel.go:262, 2917`:** `== nil` auf Interface-Ports; ein
  typisierter nil-Zeiger (`(*PerExchangeCaseProvider)(nil)`, `(*operational.Manager)(nil)`) gilt als angehängt
  und führt in `p.OnEvict` / `reg.OnSessionClose` zum nil-Deref-Panic im Attach. Für den CASE-Provider neu (war
  Funktionswert). *Fix:* dokumentieren oder im Attach die beiden Modultypen auf nil prüfen.
- **L7 — `bridge/bridgetest/ports.go:43`:** `AttachRequiredPorts` hängt `endpoint.UnenforcedACL{}` an — der
  Opt-out steckt in einem exportierten Helfer, dessen Name ihn nicht nennt; ein Host, der den Helfer übernimmt,
  läuft ohne ACL-Durchsetzung, ohne `UnenforcedACL` je geschrieben zu haben. Doc nennt es. *Fix:* den Lister als
  Parameter verlangen oder den Helfer deutlich benennen; mindestens ein Satz „nie in Produktion" am Helfer.
- **L8 — Brief C3 Schritt 5 „Noops für Pflicht-Ports entfallen":** `noopSessionLookup` (`receive.go:82`) und
  `noopCaseHandler` (`securechannel.go:121`) bleiben als abgehängter Zustand; beide fail-closed. Abweichung vom
  Wortlaut, sachlich in Ordnung — im Bericht des Briefs als Differenz führen.

Nicht C3, nur gesehen: die Close-Beobachter bekommen die Session-ID, und bei Tabelle-voll-Eviction ist die ID im
Moment des Aufrufs schon neu vergeben (`manager.go:1095-1116`); `SessionClosed(id)` räumt dann nach ID. Unverändert
seit vor C3, hier nicht bewertet.

## Fix vor Integration

- **M1** — Entscheidung des Owners: nil-Attach von Registry / AckTracker / SubscriptionManager nach `Start`
  verweigern, oder Detach behalten und die Folgen (PASE behält Administer, AdoptFabric still nil, kein
  `SessionClosed`) im Paketdoc und in `by_design` festhalten.

## by_design-Kandidaten

- Die Pflicht-Ports sind eine Start-Bedingung, kein Invariant des Laufs (falls M1 als „Detach bleibt" entschieden
  wird) — mit den Folgen je Port.
- GroupMessaging-Pflicht gilt für die Start-Topologie, nicht für ein späteres `Reassemble` (L5), falls nicht
  nachgezogen.
- Der abgehängte Zustand von SessionLookup und CASE-Provider bleibt ein Noop (fail-closed) statt zu entfallen (L8).
