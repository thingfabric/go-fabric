# Faktnotiz F5 — neue Exchange auf schließender / peer-verlorener Session

Pins (gemessen, `git rev-parse HEAD`): matter.js db91886cbe74, connectedhomeip 6170af8461b1,
go-fabric wave-bc2 28adf5141. Pfade matter.js relativ zu `packages/protocol/src/`, chip relativ zu `src/`.

## Gemessen — matter.js

1. **Die Exchange-Schicht selbst prüft beim Initiieren nichts.**
   - `protocol/ExchangeManager.ts:169-180` `initiateExchangeForSession`: Id holen, `MessageExchange.initiate`,
     `#addExchange` — keine Prüfung auf `isClosing`/`isClosed`/`isPeerLost`.
   - `protocol/MessageExchange.ts:369` `session.addExchange(this)` ohne Bedingung; in MessageExchange.ts kommt
     `isClosing` nicht vor (grep), nur `isClosed` (:899).
   - `session/Session.ts:129-132` `addExchange`: fügt bedingungslos ein.
   - `session/NodeSession.ts:455-463` `addExchange`: hängt nur den Deferred-Close-Hook an
     (`deferredClose && !hasActiveExchanges` → `close()`).
   - Das ist nötig: `ExchangeManager.ts:790-800` `#sendCloseSession` initiiert die CloseSession-Exchange
     über genau diesen Weg auf einer Session, die schon closing ist (`Session.ts:311` vor `:319`).
2. **Nur eingehende neue Exchanges werden abgelehnt:** `ExchangeManager.ts:435-438`
   (`session.isClosing` → "Declining new exchange because session … is closing", return).
3. **`isClosing`** = `#closing.value || deferredClose` (`Session.ts:190-192`; Doc :188 "Once set this flag
   prevents establishment of new exchanges").
4. **Peer-Close:** `securechannel/SecureChannelProtocol.ts:82` → `NodeSession.ts:406-410` `handlePeerClose`:
   `#isPeerLost = true`, `closedByPeer.emit`, `handlePeerLoss({cause: new PeerInitiatedCloseError(), currentExchange})`
   → `:412-415` → `:450-453` `initiateForceClose` → `Session.ts:331-343`: `initiateClose` (setzt closing, :305-311),
   schließt alle Exchanges außer `currentExchange` mit `context.cause`, für die verschonte `deferredClose = true`;
   `Session.ts:315-317` kehrt zurück, solange `deferredClose && hasActiveExchanges`.
5. **Der Schutz für initiierte Exchanges liegt in der Session-Auswahl, eine Schicht höher:**
   - `session/SessionManager.ts:683-700` `maybeSessionFor`: überspringt `isClosing || isPeerLost` (:690);
     `sessionFor` wirft sonst `SessionClosedError("Not currently connected to …")` (:674-681);
     `ExchangeManager.ts:165-167` `initiateExchange(address)` geht darüber.
   - `peer/Peer.ts:571-589` `newestSession`: überspringt `isClosing || isPeerLost` (:578-580); `hasSession` :562-564.
   - `peer/PeerExchangeProvider.ts:74-143`: ohne Session → neu verbinden (`continue`, :120-122) oder bei
     `requireExistingSession` `throw new SessionClosedError("No existing session to …")` (:115-119).
6. **Fehlertyp:** `SessionClosedError extends MatterError` (`protocol/errors.ts:46-49`, "Thrown for communication
   attempts on closed sessions"). Weitere Quelle: `Session.ts:361-366` (`channel`-Getter nach dem Schließen).
   Abgebrochene laufende Exchanges tragen dagegen die Ursache `PeerInitiatedCloseError`
   (`peer/PeerCommunicationError.ts:81-85`, Transient…).
7. **Lücke auch in matter.js:** `protocol/ExchangeProvider.ts:123-139` `DedicatedChannelExchangeProvider`
   hält eine feste Session und ruft `initiateExchangeForSession` ohne jede Prüfung.

## Gemessen — connectedhomeip

- `messaging/ExchangeMgr.cpp:115-129` `NewContext`: `if (!session->IsActiveSession())` → Log
  "NewContext failed: session … is inactive", `return nullptr` ("Disallow creating exchange on an inactive session").
- `transport/SecureSession.h:121` `IsActiveSession() { return mState == State::kActive; }` — also falsch für
  kDefunct und kPendingEviction (:123-124, :315, :324).
- CloseSession vom Peer: `protocols/secure_channel/UnsolicitedStatusHandler.cpp:52-56` → `MarkForEviction()`;
  `transport/SecureSession.cpp:130-155`: Active/Defunct → kPendingEviction + `NotifySessionReleased()`.
- Aufruferfehler ist kein eigener Typ: `app/ReadClient.cpp:352-353` → `CHIP_ERROR_NO_MEMORY` (Read);
  `:1281-1291` (Subscribe) → `CHIP_ERROR_NO_MEMORY` bei aktiver, sonst `CHIP_ERROR_INCORRECT_STATE`
  ("Trying to subscribe with a defunct session somehow").

## Gemessen — go-fabric (wave-bc2)

- `client/exchange/manager.go:825-856` `Initiate`: prüft `s.IsClosed()`, dann `addExchange`; beide Ablehnungen
  liefern `ErrSessionClosed` (`errors.go:49`).
- `manager.go:722-744` `CloseSession`: `markClosing`, dann `m.Initiate(...)` nur wenn `!s.IsPeerLost()` (:730-731).
  Kommentar :719-721: Initiate lehnt bewusst nur geschlossene Sessions ab, damit die CloseSession-Exchange aufgeht.
- `session.go:481-503`: `peerLost = true` unter `s.mu`, danach Schnappschuss `liveExchanges()`.
  `session.go:554-562` `addExchange` unter demselben `s.mu`, prüft `closed || released`.
- `session.go:533-547` `closeIfDeferred`: bei `lost` direkt `s.Close()`, kein CloseSession.
- `manager.go:1261` (eingehend) lehnt bei `IsClosing()` schon ab — spiegelt ExchangeManager.ts:435-438.
- `bridge/bridgetest/session.go:76` `closed()` = `IsClosed()`; `failure` (:81-90) hängt daran.

## Gefolgert (nicht gemessen)

- matter.js lässt den Fall auf Exchange-Ebene offen (Punkt 1, 7) und schließt ihn in der Auswahl (Punkt 5).
  Ein Halter einer festen Session hat dort dieselbe Lücke; was die neue Exchange dann erlebt (MRP-Ablauf vs.
  Hängen), habe ich nicht verfolgt — unverifiziert.
- Nach Autoritätsreihenfolge entscheidet deshalb chip für den Low-Level-Fall: keine neue Exchange auf nicht
  aktiver Session (ExchangeMgr.cpp:117-127).
- `peerLost` in `addExchange` abzulehnen ist lückenlos gegen den Schnappschuss: beide unter `s.mu`; was vorher
  eingefügt wurde, steht im Schnappschuss, was danach kommt, wird abgelehnt. Die CloseSession-Exchange ist nicht
  betroffen, weil sie für eine verlorene Session nie initiiert wird (manager.go:730, session.go:543-544).
- Eine Prüfung `IsClosing()` in `Initiate` würde ohne internen Sonderweg die CloseSession-Exchange
  (manager.go:731) und den Rollover-Abschluss brechen.
- Ob `client/interaction` den Initiate-Fehler mit `%w` durchreicht, ist nicht gelesen — unverifiziert.

## Empfehlung

1. `addExchange`: `if s.closed || s.released || s.peerLost { return false }` → `Initiate` liefert unverändert
   `ErrSessionClosed`. Zitat: chip ExchangeMgr.cpp:115-129 + SecureSession.h:121 (Verhalten), matter.js
   SessionManager.ts:690 / Peer.ts:578 (dieselbe Regel in der Auswahl), Fehler ≙ SessionClosedError (errors.ts:49).
   Gilt damit auch für `acceptAs` (manager.go:1725) — unschädlich, eingehend ist bei :1261 schon abgelehnt.
2. `bridgetest`: `failure` und die Eingangsprüfungen (`Read` usw.) auf "closing oder lost" statt nur `IsClosed()`
   stellen und zusätzlich `errors.Is(err, exchange.ErrSessionClosed)` abbilden — sonst kommt der neue Fehler roh an,
   solange das verschobene Schließen noch läuft. Entspricht der Auswahlregel aus Punkt 5 für einen Halter einer
   festen Session.
3. Nicht `Initiate` generell auf `IsClosing()` — höchstens später als eigener Schritt mit internem Weg für
   CloseSession; für den Rollover-Fall (deferredClose ohne Verlust) ist die Auswahl-Schicht der matter.js-Ort.
4. by_design-Kandidat: "Initiate lehnt auf peer-verlorener Session ab; matter.js prüft das nur in der Auswahl
   (ExchangeManager.ts:169-180 ohne Prüfung), chip in NewContext" — strenger als matter.js auf Exchange-Ebene,
   gleiches beobachtbares Verhalten über die Peer-Schicht.
