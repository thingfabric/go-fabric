# Faktennotiz PR A Teil 2, Sicherheitspfade 1 (Fable, 2026-12-06)

Gelesen an: go-fabric `39c399502` (`git diff main...HEAD -- <pfad>`), matter.js
`db91886cbe74` (HEAD des Checkouts = Pin), connectedhomeip `6170af8461b1`
(HEAD). Alles aus den Zeilen gelesen, nichts ausgeführt (keine Tests, keine
Guards). Geprüft gegen `notes/review/plan-pr-a2.md` §1.1–§1.5, §3,
`fact-resolver.md`, `fact-pr-a2-followup.md` Punkt 3. matter.js-Pfade relativ
zu `packages/`. Go-Zeilen sind HEAD-Zeilen.

## B0 — `secure/operational` `openFromSigma`, `openFromPase`, `seam.go`

**Verdikt: hält.**

- Der Diff ändert in beiden Funktionen und in `seam.go` nur die Signaturen
  (Typen); Parameterreihenfolge und Rümpfe sind unverändert.
  `openFromSigma(id, stake, fabricIndex, localNodeID, peerNodeID, peerSessionID, …)`
  `secure/operational/manager.go:1288`; `PeerSessionID: peerSessionID` `:1299`,
  `SessionID: id` `:1312`, `installEntryLocked(id, …)` `:1358`.
  `openFromPase` `:1504` → `paseSession(…, peerSessionID, …)` `:1505`,
  `PeerSessionID: peerSessionID` `:1466`, `SessionID: id` `:1510`.
- Seam: `OpenAt` reicht `id` und `peerSessionID` positionsgleich durch
  (`secure/operational/seam.go:29`, `:34`), `OpenEstablishing` `s.ID` und
  `peerSessionID` (`:48`, `:57`).
- Alle Nicht-Test-Aufrufer sind zwischen `main` und HEAD argumentgleich
  (`git grep` beider Stände): `node/security.go:809`, `:1037`, `:1280`, `:1341`.
- Quelle der Peer-ID unverändert: `r.peerSessionID = sigma1.InitiatorSessionID`
  `secure/sigma/protocol.go:867`, `:1151`; `ResponderSessionID: r.sessionID` `:891`;
  PASE `a.peerSessionID = req.InitiatorSessionID` `bridge/handlers.go:362`,
  `ResponderSessionID: a.responderSessionID` `:343`.
- Hinweis (kein Befund): lokale und Peer-ID sind jetzt beide
  `datatype.SessionID`; der Compiler fängt eine Vertauschung weiterhin nicht
  (Owner-Entscheidung O2, Plan §1.2).

## B0 — AAD, Zähler, halbe Pakete (`secure/channel`, `groups/sender.go`, `secure/sigma/protocol.go`)

**Verdikt: hält; eine Abweichung vom Wortlaut der Planfrage (low, kein Fehler).**

- AAD byte-gleich: der Encoder ist nur umbenannt (`Header.Marshal` → `marshal`,
  `transport/message/message.go:197`); die einzigen Rumpfänderungen sind
  Typkonversionen (`uint16(h.SessionID)`, `uint32(h.MessageCounter)`).
  `Session.Encrypt` nimmt die AAD jetzt aus `header.MarshalPacket()`
  (`secure/channel/session.go:239`), das nach den Weigerungen dasselbe
  `h.marshal()` liefert (`transport/message/packet.go:67`). `Header.AAD`
  unverändert bis auf den Namen (`message.go:285-289`).
- Nonce unverändert: `buildNonce` nur Konversionen (`session.go:381-387`);
  `PrivacyNonce` `uint16(sessionID)` (`secure/channel/group.go:136`).
- **Zähler wird bei einem Encoder-Fehler verbraucht:** `Encrypt` zieht den
  Zähler (`session.go:223`) und stempelt ihn in den Header, *bevor*
  `MarshalPacket` scheitern kann (`:239-242`). Das ist ein neuer Fehlerpfad
  (auf `main` konnte `Marshal` nicht scheitern). Sicherheitlich unkritisch: ein
  übersprungener Zähler wiederverwendet keinen Nonce, und matter.js hat dieselbe
  Reihenfolge — Zähler in `protocol/src/protocol/MessageExchange.ts:737-738`,
  `:765`, Encoder erst in `session/NodeSession.ts:310-311`. Kein Paket geht
  halb hinaus (Rückgabe vor `Seal`). Erreichbarkeit in Produktion: nur mit
  einem Header, den `MarshalPacket` ablehnt (Extensions, Gruppe ohne
  Ziel/Quelle, reserviertes DSIZ); dass kein Aufrufer so einen Header baut,
  ist **unverifiziert** (Aufrufer in `bridge/reply.go`, `ackpump.go`,
  `subscribe.go` nicht gelesen).
- Gruppe: `seal` zieht den Gruppenzähler (`groups/sender.go:337`) vor `encode`
  (`:345`); neu kann `ph.MarshalPayload()` scheitern (`:358-361`), der Header
  ist dort ohne Secured Extension gebaut (`:357`), also nicht erreichbar.
  `EncryptGroup` konnte schon auf `main` nach dem Zähler scheitern. Gesendet
  wird erst nach vollständigem Datagramm (`Send` `:316-328`).
- Bridge-Initiator: `sendInitiatedUnsecured` verbraucht den ungesicherten
  Zähler (`bridge/case_initiator.go:548`) vor `payloadBytes`/`packetBytes`
  (`:552-559`) und kehrt bei Fehler vor dem Tracker-Eintrag zurück — nichts
  halb gesendet, nichts verfolgt. `sendCloseSessionReport`: Fehler nach
  `Encrypt` (`bridge/securechannel.go:3073-3086`) → kein Versand; die Session
  wird ohnehin abgebaut.
- `secure/sigma/protocol.go`: der Diff enthält **keine** Header-`Marshal`-Stelle;
  der einzige `Marshal`-Aufruf ist `r.sigma2.Marshal()` (`:1166`), das TLV des
  Sigma2, auf `main` identisch (`:1165`). Die Planzeile („der eine
  `Marshal`-Aufrufer") ist ein Treffer der Heuristik aus §1.3, kein
  Header-Encoder. Übriger Diff: nur Typen.
- Nebenbefund **low** (Typisierung, kein Sicherheitspfad): `keySets` ist als
  `map[datatype.GroupID]*keySet` typisiert (`groups/manager.go:90`), der
  Schlüssel ist aber eine Key-Set-ID — sichtbar an den Konversionen
  `f.keySets[datatype.GroupID(ksID)]` `groups/sender.go:155`,
  `groups/decode.go:272`, `groups/manager.go:343`, `:1013`. Auf `main`
  `map[uint16]*keySet` (`groups/manager.go:89`). Verhalten gleich; der Typ
  behauptet das Falsche (Plan §1.2: „typisiert nach Herkunft, nie nach Namen").

## B0 — `transport/message/packet.go`

**Verdikt: hält.** Zwei Zitate bleiben gemischt gepinnt (low, siehe Liste).

- Rumpf unverändert bis auf `h.marshal()` (`packet.go:67`, `:89`); die
  Weigerungen bestanden schon auf `main`.
- Als Mirror ausgegeben und am Pin belegt: Message Extensions
  (`protocol/src/codec/MessageCodec.ts:451-456`, Wurf `:452-454`), Gruppen-Header
  (`:483-516`, Wurf `:492-499`, Bytes `:500-515`), Secured Extensions
  (`:440-449`, Wurf `:441-443`), `encodePayloadHeader` prüft nichts (`:518-543`).
  Deckt sich mit §1.3.
- Darüber hinaus weigert sich Go bei reserviertem DSIZ (`packet.go:51-53`) und
  bei Unicast mit Ziel-Gruppe (`:60-62`). Beide sind **nicht** als Mirror
  ausgegeben: der Text sagt „matter.js cannot build one" und nennt den
  Decoder als Grund (`:36-39`, `:47-50`). Die Go-Bedingung für Gruppen
  (`DestSize != DestGroup || !HasSourceNodeID`, `:57`) deckt „kein Ziel-Node"
  über das exklusive `DestSize` ab.

## B1 — `handlePase`, `handleCase`, `handleSecureChannelStatusReport`, Adapter

**Verdikt: hält** (Fehler→StatusReport unverändert; CloseSession-Spiegelung korrekt).

- Abbildung unverändert, nur Namen und der Rückgabetyp `mrp.HandshakeReply`:
  PASE-Fehler → `Failure`/`InvalidParam` (`bridge/securechannel.go:1382`),
  CASE-Fehler → `Failure`/`caseFailureProtocolCode(err)` (`:1493`), das
  weiter `NoSharedTrustRoots` oder `InvalidParam` liefert
  (`bridge/handlers.go:1344-1350`); Erfolg `Success`/`Success`
  (`handlers.go:553`, `caseEstablishedReport`). „Keine Antwort" bleibt
  `reply.Payload == nil` (`securechannel.go:1416`, `:1508`).
- Bytes gleich: alt `EncodeStatusReport(general, uint32(SecureChannelProtocolID), code, nil)`
  (`main:transport/mrp/status_report.go:41-48`), neu
  `StatusReport{General, ProtocolID: SecureChannelProtocolID, Protocol}.Encode()`
  mit Vendor 0 (`securechannel.go:2872-2874`, `transport/mrp/protocol_status.go:107-113`).
  Codewerte gleich (`main:status_report.go:15-29` gegen `protocol_status.go:21-62`).
- Decoder: `mrp.DecodeStatusReport` (`protocol_status.go:121-136`) — dieselben
  drei Felder, `ok=false` unter 8 Byte wie zuvor; matter.js
  `protocol/src/protocol/ProtocolStatusMessage.ts:50-66`.
- **CloseSession:** `isClose` = `ok && General == Success && Protocol == CloseSession`
  (`securechannel.go:2902-2905`); `onSecureChannel` ist herausgenommen und
  wird nur noch vom Erfolgsreport des Initiators benutzt
  (`bridge/case_initiator.go:492`). Das ist matter.js:
  `protocol/src/securechannel/SecureChannelProtocol.ts:67` liest nur
  `generalStatus`, `protocolStatus`, `:70` prüft nur diese; und chip:
  `src/protocols/secure_channel/UnsolicitedStatusHandler.cpp:52`. Der
  Initiator-Vergleich ist chip-gleich
  (`src/protocols/secure_channel/PairingSession.h:196`).
- Nur `Success`+`CloseSession` schließt: alles andere, und Session 0, endet im
  Debug-Log (`securechannel.go:2906-2915`); geschlossen wird ausschließlich
  über `reg.Close(requestHdr.SessionID)` (`:2940`). `abortPaseOnStatusReport`
  und `settleAwaitedResume` lesen wie zuvor nur General/Protocol
  (`:2843-2846`, `:1647-1648`).
- Unverifiziert: dass ein Test „CloseSession mit Vendor-ID ≠ 0 schließt"
  existiert (Tests nicht gelesen).

## B1 — `initiateCASE`, Resolver-Verdrahtung

**Verdikt: hält.**

- `initiateCASE` im Diff nur Typen und Log-Konversionen
  (`bridge/case_initiator.go:136-180`): Adressen in Resolver-Reihenfolge
  (`:158`), je weitere Adresse ein frischer Initiator (`:159-165`), Abbruch
  bei beendetem Kontext (`:172-174`), Resolver-Fehler bricht vor dem ersten
  Versuch ab (`:151-155`).
- Resolver = Owner-Entscheidung O1 (a): `Names.ResolveOperational` ruft
  `svc.resolve(ctx, true)` (`client/discovery/operational.go:107-111`);
  `resolve` prüft bekannte Adressen und startet die Auflösung in *einem*
  Schritt auf der Loop (`:54-63`), gibt bekannte sofort zurück (`:66-68`),
  wartet sonst auf `found`, `ctx.Done()` oder das Ende der Loop (`:70-76`) und
  stoppt die Auflösung (`:78-81`). Reihenfolge: `orderedAddresses`
  (`client/discovery/service.go:384-388`). Die Sicht wird aus dem Cache
  gesät (`service.go:198-226`).
- matter.js am Pin: bekannte Adressen zuerst
  `general/src/net/dns-sd/IpService.ts:151-170`; Auflösung nur wenn nicht
  erreichbar und Verbindungsversuch offen `IpServiceStatus.ts:152-155`;
  neue Adresse = erreichbar `IpService.ts:324-325`; Fertig-Regel der
  Auflösung `IpServiceResolution.ts:87-99`. Stimmt mit `fact-resolver.md` §1–§2.
- Verdrahtung: `Node.attachOperationalResolver` zur Start-Zeit
  (`node/client.go:354-371`, Aufruf `node/node.go:1417`); ein vom Host
  angehängter Resolver bleibt (`client.go:355-357`); ohne Cache bleibt der
  Port unbesetzt (fail-closed laut Kommentar `:350-352`, **unverifiziert** am
  Bridge-Code). `node/security.go` hängt keinen Resolver mehr an (`:726-728`).
- Bekannte Lücke, benannt: keine „unerreichbar"-Rückmeldung; ein
  scheiternder Cache-Eintrag kommt wieder, bis sein TTL abläuft
  (`operational.go:101-104`, `by_design` BD-Matter-OperationalResolveKnownFirst —
  Eintrag selbst nicht gelesen).

## B3 — `client/handshake`, `client/exchange/manager.go`

**Verdikt: hält; ein Befund low.**

- `checkStatus` unverändert in der Sache: nur Secure-Channel-StatusReport,
  dann `exchange.CheckStatusReport` (`client/handshake/messenger.go:60-65`),
  das wie auf `main` General und Protocol gegen Success prüft
  (`client/exchange/errors.go:155-164`; `main:client/exchange/errors.go:192-201`).
  `sendStatus` baut denselben Report (`messenger.go:69-72`,
  `server.go:323-326`); Fehlercodes des Servers unverändert (`server.go:297-305`).
- **Session-Bindung an die Route:** jede von einem Handshake erzeugte Session
  nimmt die Route der ungesicherten Session, nicht die Quelle einer
  Nachricht: `Route: c.us.Route()` (`client/handshake/case.go:257`, `:326`),
  `Route: us.Route()` (`pase.go:195`), `Route: x.Session().Route()`
  (`server.go:473`, `:544`). Lokale/Peer-ID: `ID: sessionID`,
  `PeerSessionID: res.PeerSessionID` (`case.go:256-264`), unverändert.
- **Kein Trägerwechsel durch wertgleiche Adresse:**
  - `route.Route` ist ein vergleichbarer Wert mit Transport und
    Verbindungs-ID; UDP(addr) ≠ TCP(addr, id) (`transport/route/route.go`,
    Typ und `UDP`/`TCP`).
  - Der Kanal wird einmal beim Bau der Session gebunden: `m.bind(r)` in
    `NewUnsecuredSession` (`client/exchange/manager.go:340`),
    `newSecureSession` (`:520`), `newInboundSession` (`:1043`). `bind` gibt
    für UDP/BLE nie einen Kanal, für TCP nur den unter genau dieser Route
    angehängten, sonst `ErrUnboundRoute` (`client/exchange/channel.go:104-117`).
    Auf `main` war der Schlüssel ein `*net.UDPAddr`-Zeiger (`channels
    map[*net.UDPAddr]Channel`).
  - Einziger Eingang: `HandleMessage(buf, src route.Route)` (`manager.go:894`);
    `HandleChannelMessage` hängt den Kanal an und ruft ihn mit dessen
    TCP-Route (`channel.go:171-178`); UDP-Aufrufer übergeben
    `route.FromUDPAddr(src)` (`controller/controller.go:788`,
    `node/client.go:163`), BLE die eigene Route (`controller/ble/channel.go:583`).
    `HandleDatagram` existiert nicht mehr (`git grep`).
  - Bewegt wird eine Session nur UDP→UDP: `adoptSource` → `SetRoute`
    (`client/exchange/session.go:186-194`, `:146-163`: Rückkehr, wenn die neue
    Route oder die der Session nicht UDP ist). matter.js gleich:
    `protocol/src/protocol/MessageChannel.ts:155-164` (Setter kehrt zurück,
    wenn einer der beiden Kanäle nicht `udp` ist), Aufruf
    `protocol/src/protocol/ExchangeManager.ts:478-480`.
  - Versand: eine kanalgebundene Session sendet immer auf dem Kanal
    (`channel.go:182-187`); ein `AddressOverride` gilt nur bei gleichem
    Transport (`client/exchange/exchange.go:365-370`); matter.js
    `MessageChannel.ts:118-121`.
  - MRP je Session statt je Manager: `UsesMRP` (`session.go:203-208`);
    `Config.Reliable` entfernt (Diff `manager.go`, ehem. `:93-99`).
- Unverändert und matter.js-gleich (kein Befund): eine ungesicherte Session
  wird über die ephemere Node-ID gefunden, ohne Vergleich der Quellroute
  (`manager.go:994-996`); Antworten gehen an die Route der Session.
- **Befund low — `bind` prüft die Route nicht gegen den Träger des Managers.**
  Belege: `channel.go:108-110` gibt für jede gültige UDP- *und* BLE-Route
  `nil, nil`; `send` ruft dann `m.conn.Send(dest.UDPAddr(), …)` (`:186`), für
  eine BLE-Route mit `nil`-Adresse (`transport/route/route.go` `UDPAddr`).
  Auf `main` legte `Config.Reliable` den Träger je Manager fest. Szenario:
  ein Aufrufer gibt `handshake.PASE` an einem UDP-Manager eine `route.BLE(…)`
  (oder einem BTP-Manager eine UDP-Route): die Session entsteht, `UsesMRP`
  folgt der Route statt dem Träger (BLE-Route am UDP-Socket: kein MRP, Versand
  an `nil`; UDP-Route am BTP-Träger: MRP über BTP). Nur durch einen
  Aufruferfehler erreichbar, nicht vom Draht (eingehende Routen setzt der
  Eingang selbst); Folge ist ein fehlschlagender oder falsch getakteter
  Handshake, kein Schlüssel- oder Bindungsfehler. Wie `Conn.Send` eine
  `nil`-Adresse beantwortet, ist **unverifiziert**.
- Hinweis: `AttachChannel` vergibt auch einem Kanal ohne IP-Gegenstelle eine
  Route (`channel.go:78`, `remoteAddrPort` → Nullwert `:89-97`); sie ist
  ungültig (`Route.IsValid`), `bind` lehnt ab, die Nachricht fällt
  (`manager.go:1043-1047`) — fail-closed.

## `commissioning/`

Kommt im Diff nicht vor: `git diff main...HEAD --name-only -- commissioning`
liefert 0 Dateien. Nichts zu prüfen.

## Zitate — im Diff dieser Dateien neu oder geändert

Am Pin bestätigt (Datei, Zeilen, Konstrukt):

- `transport/message/packet.go`: `MessageCodec.ts:492-499`, `:452-454`,
  `:451-456`, `:483-516`, `:500-515`, `:441-443`, `:440-449`, `:518-543`.
- `bridge/securechannel.go`: `SecureChannelStatusMessageSchema.ts:10-14`;
  `SecureChannelProtocol.ts:67-70`; `UnsolicitedStatusHandler.cpp:52`;
  `PairingSession.h:196`.
- `transport/mrp/protocol_status.go` (neu, von den geprüften Dateien benutzt):
  `general.ts:7-60`; `secure-channel.ts:65`, `:67`, `:70`, `:73`, `:76`, `:79`,
  `:84`; `SecureChannelProtocol.ts:69-70`; `ProtocolStatusMessage.ts:10-16`,
  `:39-48`, `:44-46`, `:50-66`, `:55`, `:57`, `:58`;
  `BdxStatusMessageSchema.ts:10-14`.
- `client/discovery/operational.go`: `IpService.ts:151-170`, `:324-325`;
  `IpServiceStatus.ts:152-155`.
- `transport/route/route.go`, `client/exchange/channel.go`,
  `session.go`: `Session.ts:50`, `:361`, `:368-369`; `MessageChannel.ts:74`;
  `Channel.ts:13-17`; `ServerAddress.ts:52`, `:55`, `:58`, `:62`; `Ble.ts:38`.
- `secure/channel/session.go:236-238` (neuer Satz ohne Zeilen:
  „encodePacketHeader for AAD"): belegt durch `NodeSession.ts:311`, `:319`.

Falsch oder nicht am Pin:

| Go-Stelle | steht | am Pin `db91886c` |
| --- | --- | --- |
| `bridge/securechannel.go:2899` (neu) | `ProtocolStatusMessage.ts:51-67` (Decoder) | `:50-66` (`decodeInternal`; `:67` ist das Klassenende; Plan §1.1 und `protocol_status.go:115` nennen `:50-66`) |
| `client/exchange/manager.go:888` (Zeile im Diff umgebrochen) | `ExchangeManager.ts:220-475 (#receiveMessage)` | `:282-533` (`#onMessage` beginnt `:241`) |
| `client/exchange/session.go:188` (Zeile im Diff geändert) | `MessageChannel.ts:140-147` (Socket-Setter) | `:155-164` (Setter `:155-177`; `:140-147` sind `networkAddressChanged` und `transportChannel`) |
| `client/exchange/exchange.go:71-73` (Zeile im Diff geändert) | `MessageExchange` `:1266-1270`, `:297`, `:488`, `:771-774`, `:953` | `:1370`, `:343`, `:531`, `:828-831`, `:1027` |
| `transport/message/packet.go:38` (unverändert, Plan §1.3 verlangte die Umstellung) | `MessageCodec.ts:231-233 at db021da0` | `:233-235` |
| `transport/message/packet.go:48-49` (unverändert, wie oben) | `MessageCodec.ts:218-221 at db021da0` | `:220-223` |

Unverändert im Diff, beim Lesen aufgefallen (nicht Auftrag, nicht am Pin):
`secure/channel/session.go:231` `NodeSession.ts:218-231` → `encode` steht
`:308-321`; `client/exchange/session.go:182` `ExchangeManager.ts:425-431` →
`:474-480`. Die beiden `db021da0`-Zeilen in `packet.go` wurden am alten Commit
nicht nachgelesen (**unverifiziert**, ob sie dort stimmen).
