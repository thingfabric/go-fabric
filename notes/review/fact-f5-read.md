# Faktnotiz F5-Read — Commit 80a0eb728 (Worktree go-fabric-fix-f5, Branch bc-fix-f5)

Pins gemessen (`git rev-parse HEAD`): matter.js db91886cbe74, connectedhomeip 6170af8461b1.
matter.js-Pfade relativ zu `packages/protocol/src/`, chip relativ zu `src/`. Nichts ausgeführt (kein Testlauf), nur gelesen.

## 1. addExchange (client/exchange/session.go:571-579)

Gemessen
- `handlePeerLoss` (session.go:482-504): `peerLost=true` und `deferredClose = spared && current != nil` unter `s.mu`;
  danach `markClosing`, `reportPeerLost`, Schnappschuss `liveExchanges()`, Abbruch aller außer `current`;
  ohne verschonte Exchange `s.Close()`, sonst `closeIfDeferred()`.
- `addExchange` prüft `closed || released || peerLost` unter demselben `s.mu`. Kein zweites Lock im Spiel
  (`m.mu` wird in `Initiate`/`acceptAs` vor `addExchange` freigegeben, manager.go:851, :1724) -> keine Lock-Reihenfolge.
- `closeIfDeferred` (session.go:531-547): lost -> `s.Close()`; sonst `closeGracefully` -> `CloseSession`.
  Aufgerufen aus `removeExchange` (manager.go:873-877) bei jedem Exchange-Ende und am Ende von `handlePeerLoss`.
- `CloseSession` (manager.go:723-745): `Initiate` nur wenn `!IsPeerLost()`; scheitert `Initiate` (Verlust dazwischen),
  folgt trotzdem `s.Close()` (:744).
- Rollover: `deferClose` (session.go:512-522) setzt nur `deferredClose`, nicht `peerLost` -> `addExchange` nimmt weiter an.
- `acceptAs` (manager.go:1720-1737): `nil` bei Ablehnung; Aufrufer :1281-1285 (return false), :1454-1457 (answerBusy, return),
  :1367-1396 (`dispatch`).
- `dispatch`: `refusesExchanges()` (session.go:426-430) = `closed || released`, OHNE `peerLost`. Bei peer-verlorener
  Session mit verschobenem Schließen: `accept` -> nil, `refusesExchanges()` false, `heldHandshake()` nil,
  -> manager.go:1393-1395 loggt Warn `unsecured_handshake_refused … holds a handshake already` auf einer sicheren
  Session, dann `answerBusy` -> `acceptAs` -> nil -> return. Kein Exchange, keine Antwort; nur falsches Warn-Log.
- Fenster dafür: `route` prüft `IsClosing()` (manager.go:1261, Kanal), `peerLost` wird vor `markClosing` gesetzt
  (session.go:488 vs :492) und Prüfung/accept sind ohnehin nicht atomar.
- `peerProvider` (client/interaction/provider.go:258-266): `ErrSessionClosed` -> `continue` (neu wählen/verbinden),
  wie PeerExchangeProvider.ts:120-122 (frühere Notiz Punkt 5).
- Peer-Loss-Melder: exchange.go:534 (Send), :1126 (Next-Timeout), manager.go:1764 (CloseSession des Peers, danach `x.Close()`).

Gefolgert
- Schnappschuss lückenlos: was vor `peerLost` eingefügt wurde, ist im Schnappschuss; danach abgelehnt.
- CloseSession-Exchange und Rollover unberührt (nur `peerLost` neu; closing allein lässt zu).
- "Nie schließen" nach peer loss nur, wenn die verschonte Exchange nie endet (Aufrufer von Send/Next schließt sie nicht).
  Kein Timer — wie matter.js (deferredClose bis Exchange-Ende; manager.go:1574-1576 nennt das). Kein neuer Pfad durch F5;
  F5 schließt den einzigen, der von außen nachwuchs. Ob jeder Aufrufer seine Exchange schließt: nicht gelesen (unverifiziert).

## 2. Zitate

Gemessen, alle tragen:
- chip `messaging/ExchangeMgr.cpp:115-129` NewContext: `!session->IsActiveSession()` -> `return nullptr` (gilt für
  isInitiator true und false). `transport/SecureSession.h:121` `IsActiveSession() { return mState == State::kActive; }`.
- `session/SessionManager.ts:690` `!session.peerIs(address) || session.isClosing || session.isPeerLost` -> continue.
- `peer/Peer.ts:578-580` newestSession-Skip; `:563` hasSession-Rumpf (`!isClosing && !isPeerLost`).
- `protocol/ExchangeManager.ts:169-180` initiateExchangeForSession ohne Prüfung; `:435-438` Decline bei `session.isClosing`.
- `MessageExchange.ts:369`, `session/Session.ts:129-132`, `:190-192`, `protocol/ExchangeProvider.ts:123-139`.

## 3. L2 client/peer

Gemessen — go-fabric
- `newPeer` einziger Aufrufer set.go:242; `announced` wird set.go:247 nach `peerAdded.Emit` geschlossen, nicht per `defer`.
- `Emit` fängt Panics (`internal/observe/observe.go:64-88`, `Contain` mit recover); `runtime.Goexit` fängt es nicht.
- `addSession` (peer.go:436-439) wartet nur auf `p.announced` — kein `p.ctx`, kein Abbruch.
- Aufrufer `addSession`: nur `Set.Adopt` (set.go:270). Aufrufer `Adopt`: connection.go:1549, commissioner.go:305 (OnSession).
- `OnPeerAdded`-Nutzer: nur controller.go:636, :639. Konsumenten: openccu-loom 62595cf9, go-ha2fabric 6bc53a0,
  go-fabric-ui 316c50c, go-fabric-server 8a76538 — je 0 Treffer `OnPeerAdded`.
- Kommentare behaupten "matter.js's PeerSet emits no per-peer addition": observer.go:109 (Bestand), peer.go:434-435 (neu).

Gemessen — matter.js
- `peer/PeerSet.ts:56` `implements … ObservableSet<Peer>`; `:131-133` `get added() { return this.#peers.added; }`.
- `general/src/util/Set.ts:115-140` `BasicSet.add`: `this.#added?.emit(created)` (:140), nicht awaited, innerhalb `add`.
- `PeerSet.ts:306-312` addKnownPeer: `new Peer`, `#peers.add(peer)`, `return peer`.
- `PeerSet.ts:116-125` #adoptSession: `this.addKnownPeer({...}).sessions.add(session)` — Session erst nach Rückkehr von add.
- `PeerSet.ts:95-102`: PeerSets eigener `added`-Observer hängt `peer.sessions.deleted` an — dasselbe Muster wie controller.go:636.
- `Peer.ts:65` `#sessions = new BasicSet<NodeSession>()`; `Peer.ts:141-186` der `sessions.added`-Observer des Peers.

Gefolgert
- Die Kommentaraussage ist am Pin falsch: PeerSet emittiert `added` je Peer; `OnPeerAdded` ist dessen Spiegel.
- matter.js ordnet durch Konstruktion: `added` läuft synchron in `add`, bevor die adoptierende Session dazukommt;
  einfädig, also kein "anderer Goroutine dazwischen". (Synchrones Dispatch in `Observable.emit` selbst nicht gelesen — unverifiziert.)
- Ein `added`-Observer, der selbst `peer.sessions.add` ruft, ist in matter.js legal und reentrant (kein Warten).
- Kein Weg zu einem nie angekündigten Peer bei normalem Ablauf. Ewiges Warten nur bei: Observer blockiert,
  Observer adoptiert selbst (direkt oder indirekt, z. B. wartet synchron auf einen Handshake, dessen OnSession adoptiert),
  `runtime.Goexit` in einem Observer (z. B. `t.FailNow`).

Fix-Richtung (referenznah, ohne Verklemmung): Zustand sofort, Ereignis gepuffert.
- `addSession` blockiert nie: Session sofort in `p.sessions` (mit Adress-/Parameterfolge unter `p.mu`).
- Der Schwanz ab `p.sessionAdded()` (Emit `session_added`, Start des Closing-Wächters) wird, solange `!p.announced`
  (bool unter `p.mu`), als Eintrag in `p.pendingAdded` gelegt.
- Ankündiger (set.go nach `peerAdded.Emit`, per `defer`): Schleife — Lock; leer -> `announced=true`, Unlock, Ende;
  sonst Stapel nehmen, Unlock, in Reihenfolge ausliefern. Danach `p.start()`.
- Ergebnis: Reihenfolge peerAdded -> sessionAdded garantiert, reentrant wie matter.js, kein Kanal, kein Warten;
  sessionRemoved kann sessionAdded nicht überholen, weil der Wächter erst im Schwanz startet.
