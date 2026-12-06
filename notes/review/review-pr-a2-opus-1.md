# Review PR A Teil 2 — Opus 1 (transport, secure, groups, mdns, client, controller, node)

Branch `typed-ids-and-seams`, HEAD 39c399502, Diff `main...HEAD`. Nur gelesen; keine Guard-Läufe
(ci/ci-net/race laut Übergabe grün auf 63d600d59).

## 1. Gelesener Umfang

Vollständig gelesen (nicht-mechanische Hunks):

- `transport/route/route.go` (neu), `transport/mrp/protocol_status.go` (neu), `transport/mrp/{ack,counter,window}.go`,
  `transport/message/{message,packet}.go` (Unexport `marshal`, Zitate), `transport/tcp/conn.go` (`Transport()`).
- `client/exchange/{manager,channel,session,exchange,errors,bdx}.go` — der eine Eingang `HandleMessage`, `bind`,
  `AttachChannel` mit Fehler, `SetRoute`/`adoptSource`, `UsesMRP` ohne Manager-Flag, `dest()` mit Override,
  `seal` mit `MarshalPacket`/`MarshalPayload`, StatusReport auf `mrp`.
- `client/handshake/{messenger,server,case,pase}.go`, `client/peer/{connection,monitor,peer,probe,transport}.go`,
  `client/discovery/operational.go` (`resolve(knownSuffices)`, `Names.ResolveOperational`), `client/interaction/write_chunk.go`.
- `secure/channel/{session,group}.go` (AAD über `MarshalPacket`), `secure/sessionparams/intervals.go`,
  `secure/sigma/tlv.go`, `secure/spake2/wire.go` (Session-ID-Dekodierung), `groups/{sender,manager}.go`.
- `mdns/` (Resolver entfernt; `query_conn_multicast.go` per `diff` byte-gleich zum entfernten Teil von
  `operational_resolver.go:300-400` auf `main` — reine Verschiebung), `mdns/operational_name.go`.
- `controller/ble/channel.go`, `controller/{sessions,tcp,serve}.go`, `controller/commissioner/reconnect_probe.go`,
  `controller/client/{icd,conformance,cluster,properties,record,structure}.go`, `controller/client/sqlstore/sqlstore.go`.
- `node/{client,security,sessions,node,config}.go`, `node/operational_resolver_internal_test.go`.
- Die zwei Flake-Fixes: 425831ed0 (`controller/tcp_replaced_conn_test.go`), d920b3134 (`controller/camera/service.go`
  `newService` + `device_fabrictest_internal_test.go`).

Übersprungen nach Mustererkennung: reine Umtypisierungen `uint8/16/32/64 → datatype.*` in Signaturen, Maps,
Logzeilen (`slog.Uint64(..., uint64(x))`), Testdateien mit `headerBytes`-Helfern, `secure/operational/manager.go`
(nur Signaturen; Lokal/Peer-Reihenfolge der Parameter unverändert benannt — Fable-Read §3 bleibt), `controller/camera/**`
(WebRTC-`sessionID` korrekt `uint16` geblieben, Falle aus plan §1.2 beachtet), `client/interaction/**` außer `write_chunk.go`.

## 2. Befunde

### F1 — low — `client/exchange/channel.go:107-118` (`bind`) mit `manager.go:357-377`, `:557-575`; `channel.go:122-140` (`watchChannel`)

**Aussage:** `bind` liest den Kanal unter `m.mu` und gibt die Sperre frei; die Session wird erst in einer zweiten
`m.mu`-Phase in `m.sessions`/`m.unsecured` eingetragen. Schließt der Kanal dazwischen, sammelt `watchChannel` die
gebundenen Sessions, ohne die neue zu sehen.
**Szenario:** CASE über TCP; der Peer trennt die Verbindung, während `newSecureSession` zwischen `bind` und
Registrierung läuft → die Session ist an einen toten Kanal gebunden, wird nie mit `ErrTransportClosed` geschlossen,
jede Sendung scheitert, der Peer-Layer hält sie bis zum Timeout für nutzbar; `closeChannelIfLast` greift nicht.
Vor dem PR gleich (`channelOf`), also nicht eingeführt — `bind` ist aber genau die Stelle, an der es sich schließen lässt.
**Fix:** Unter der Registrierungssperre erneut prüfen `m.channels[s.route] == s.channel` (sonst `ErrTransportClosed`/
`ErrUnboundRoute`), oder Bindung und Registrierung in eine `m.mu`-Phase legen.

### F2 — low — `client/exchange/channel.go:68-83` (`AttachChannel`), `:87-96` (`remoteAddrPort`)

**Aussage:** Ein TCP-Kanal, dessen `Remote()` weder `*net.TCPAddr` noch `*net.UDPAddr` ist, bekommt
`route.TCP(netip.AddrPort{}, id)` — eine Route, die `IsValid()` verneint. `AttachChannel` gibt sie **ohne Fehler**
zurück und registriert den Kanal; jede Session darauf wird danach von `bind` mit `ErrUnboundRoute` abgewiesen,
ein eingehender Kanal (`HandleChannelMessage`) verliert jede Nachricht mit nur einem Debug-Log.
Vor dem PR band die Identität des `*net.UDPAddr{}` auch ohne Adresse. `Channel` ist öffentliche API.
**Szenario:** Ein Einbetter liefert einen eigenen `exchange.Channel` (Tunnel, Test-Fake) mit eigenem `net.Addr`-Typ →
`AttachChannel` meldet Erfolg, `handshake.CASE` scheitert mit `ErrUnboundRoute`.
**Fix:** In `AttachChannel` die ungültige Route als Fehler zurückgeben (`ErrUnboundRoute: channel remote %v is not an
IP address`) und den Kanal nicht registrieren; Doc von `Channel.Remote` nennt die Anforderung.

### F3 — low — `secure/channel/session.go:223-242` (`Encrypt`); `client/exchange/manager.go:1504-1520` (`seal`, ungesicherter Zweig)

**Aussage:** Der Zähler wird vor `header.MarshalPacket()` verbraucht; scheitert der Encoder, ist der Zähler weg.
plan-pr-a2.md §3 (B0) fragt ausdrücklich „ein Encoder-Fehler lässt keinen Zähler verbraucht". Für Unicast-Header
ist die Weigerung praktisch unerreichbar (keine Extensions, kein Gruppenfeld), daher nur eine Lücke von
Zählerwerten, kein Sicherheitsproblem. Im ungesicherten Zweig von `seal` gilt dasselbe für den globalen Zähler.
**Szenario:** Ein Header mit `DestGroup` auf einer Unicast-Session → `MarshalPacket` lehnt ab, der Sitzungszähler
ist um 1 weiter, kein Paket ging hinaus.
**Fix:** Den Header vor `NextNoRollover` probeweise prüfen (der Zählerwert geht nicht in die Weigerungen ein) oder
die Aussage in §3 als „Zähler darf verbraucht werden" für Fable festhalten. Nebenbei: `seal` kodiert den Header
nach `Encrypt` ein zweites Mal (`manager.go:1531`), `Encrypt` hat ihn als AAD schon kodiert — byte-gleich, nur doppelt.

### F4 — low — `client/exchange/session.go:195-208` (`UsesMRP`), `channel.go:107-112` (`bind`), `exchange.go:364-371` (`dest`)

**Aussage:** Mit dem Wegfall von `Config.Reliable` entscheidet allein die Route über MRP und Ziel. Der Manager
prüft nicht, ob die Route zu seinem `Conn` passt: eine BLE-Route auf dem UDP-Manager ergibt eine Session ohne MRP,
deren Sendungen `Conn.Send(nil, …)` aufrufen (`UDPAddr()` ist nil → `WriteToUDP` meldet fehlende Adresse); eine
UDP-Route auf dem BTP-Manager ergibt MRP über BTP. Ein `AddressOverride` anderen Transports wird still ignoriert.
API-Fehlgebrauch, kein Pfad im Baum löst ihn aus.
**Szenario:** `ble.Channel.Exchanges().NewUnsecuredSession(route.UDP(x), nil)` → PASE über BTP mit MRP-Acks und
Retransmissionen.
**Fix:** Optional: der Manager kennt den Transport seines `Conn` (BTP-`Channel` meldet BLE, `udp.Listener` UDP) und
`bind` weist fremde Transporte mit `ErrUnboundRoute` ab; mindestens Doc an `NewUnsecuredSession`/`SecureSessionConfig.Route`.

### F5 — low — Typverwechslungen im mechanischen Durchzug (genau die Klasse, gegen die A7/E18 typisieren)

- `node/config.go:926` `checkDiscriminator(d datatype.VendorID)`, Aufrufer `node/config.go:959`,
  `node/commissioning.go:661` konvertieren den **Discriminator** nach `datatype.VendorID`.
- `groups/manager.go:90` `keySets map[datatype.GroupID]*keySet`, `:372-375` (`inMap`), `:343`, `:1013`,
  `groups/sender.go:155`, `groups/decode.go:272`: Schlüssel ist die **Key-Set-ID** (`store.GroupKeySet.GroupKeySetID uint16`),
  nicht eine Group-ID; `candidate.keySetID: uint16(id)` (`:387`) konvertiert zurück.
- `controller/client/icd.go:806` `subject = datatype.NodeID(*o.MonitoredSubject)` — ein Monitored Subject kann ein
  CAT-Subject sein, keine Node-ID; das Feld bleibt sonst `uint64`.
**Szenario:** keines zur Laufzeit (Breiten gleich, Konvertierung symmetrisch); der Compiler lässt aber z. B.
`f.keySets[groupID]` zu — eine Group-ID als Key-Set-Schlüssel kompiliert jetzt ohne Konvertierung.
**Fix:** `checkDiscriminator(d uint16)`; `keySets map[uint16]*keySet` (oder ein eigener Key-Set-ID-Typ, falls gewollt);
`subject` als `uint64` lassen.

### F6 — low — `client/exchange/channel.go:29-31` (Kommentar `Channel.Reliable`)

Zitiert noch `Session.ts:355-356`, während `session.go:201-202` und `controller/ble/doc.go` auf `Session.ts:368-369`
umgestellt wurden (plan §1.6). Ebenso `controller/serve.go:383-385` „validated by Sessions.validate" — die Methode
gibt es nicht mehr (`validSessions` → `Intervals.Validate`). Citecheck prüft Bereiche, nicht diese Konsistenz.
**Fix:** Zeile auf `:368-369` (Referenzfrage für Fable: gilt die Zeile am Pin `db91886c`?), Kommentar in `serve.go` anpassen.

### F7 — low — `node/client.go:354-371` (`attachOperationalResolver`), `node/node.go:1416-1421`, `:1709-1711`

**Aussage:** Der Resolver wird erst in `Start` (über `reestablishFormerSubscriptions`) gesetzt, vorher steht der
Noop-Port der Bridge. Die eigene Cache-Instanz wird in `Stop` geschlossen, während die Bridge sie noch hält; ein
CASE-Initiator, der in dem Moment auflöst, bekommt `ErrClosed` (gewollt, aber nicht dokumentiert). Beides ist
plausibel; auffällig ist nur, dass `reestablishFormerSubscriptions` jetzt eine zweite Aufgabe trägt, die im Namen
fehlt — wer den Aufruf später konditional macht (z. B. „nur mit gespeicherten Subscriptions"), verliert den Resolver
für ICD-Check-in und CASE-Initiator stillschweigend.
**Fix:** `attachOperationalResolver()` direkt in `startLocked` vor `reestablishFormerSubscriptions` aufrufen.

### Ohne Befund geprüft (Kurzvermerk)

- Route-Bindung (plan §3 B3): eine wertgleiche UDP-Adresse wählt nie einen Kanal (`bind` gibt für UDP immer `nil`),
  `SetRoute` bewegt nur UDP→UDP, `adoptSource` kann eine TCP- oder BLE-Session nicht umziehen; Test
  `TestRouteBindsTheCarrier` deckt (a)–(e). Positiv: eine TCP-Route ohne Kanal fällt nicht mehr still auf den
  UDP-Socket zurück (vorher `channelOf` → nil), und eine BLE-Session schreibt keine `[::]%ble-…`-Adresse mehr in
  `OperationalAddress` (`peer.go:498-501`).
- Lock-Reihenfolge: `UsesMRP`/`dest` nehmen jetzt `s.mu` unter `x.mu`; die Gegenrichtung `s.mu → x.mu` kommt in
  `session.go` nicht vor.
- StatusReport (#132): Layout, Vendor-Shift, `Data` nur wenn nicht leer; Busy-Erkennung (`peer/connection.go:1801`)
  und CloseSession-Annahme (`manager.go:1725-1733`) unverändert in der Semantik. `StatusReportError.Error()` setzt
  Vendor<<16|Protocol wieder zusammen — Ausgabe byte-gleich zu vorher.
- `sessionparams.Intervals.Apply` statt `controller`-`apply`: alte Semantik „0 behält p" vs. neu „0 = Default";
  da `exchange.DefaultLocalParameters` dieselben Werte trägt (`client/exchange/params.go:17-19`), kein Verhaltensunterschied.
- `Names.ResolveOperational`: Prüfung und Start in einem Loop-Aufruf (kein Fenster), `stop` nur im Resolve-Zweig
  aufgerufen, `svc.Close` per `defer`; Zone link-lokaler Adressen über `netip.Addr` erhalten.
- Flake-Fix d920b3134: Beobachter vor dem Start der Watch gesetzt; übrige `svc.reported =`-Zuweisungen in Tests
  laufen auf Fixtures ohne Watch-Goroutine. Flake-Fix 425831ed0: Lesegoroutine endet mit `other.Close()`; siehe §3.
- `idList`/`rawIDList`/`idListInOrder` generisch mit `~uint32` und `> 0xFFFF_FFFF`-Filter — keine stille Kürzung.

## 3. Testlücken

1. `attachOperationalResolver`: nur `resolverCacheLocked` ist getestet (`node/operational_resolver_internal_test.go:38`).
   Ungetestet: eigener Cache wird bei `Start` geöffnet, in `template.Names` übernommen (ein später gebauter Peer-Stack
   nutzt ihn und schließt ihn nicht), in `Stop` geschlossen; ein vor `Start` vom Host gesetzter Resolver bleibt.
2. F1: kein Test für Kanalschluss zwischen `bind` und Registrierung (mit `afterUnsecuredLookup`-artigem Hook machbar).
3. F2: kein Test für `AttachChannel` mit Nicht-IP-`Remote()`.
4. F3: kein Test, der Zählerstand nach einer Encoder-Weigerung in `Encrypt` festhält (plan §3 fordert die Aussage).
5. F4: kein Test für Override/Route fremden Transports (still ignoriert) und `SetRoute` auf einer BLE-Session.
6. 425831ed0: der Test toleriert jetzt bis zu zwei Weigerungen; eine Regression, bei der der Listener die erste neue
   Verbindung grundlos abweist, bliebe grün. Vorschlag: Weigerungen zählen und loggen (`t.Logf`), damit CI-Läufe
   zeigen, wie oft das Fenster tatsächlich getroffen wird.
7. `client/interaction/write_value_internal_test.go` testet `encodeWrite` direkt mit einem Nicht-`Encodable`; über die
   öffentliche API ist der Pfad unerreichbar (`WriteRequest.Value` ist `spec.Encodable`, nil wird in `write.go:267`
   abgewiesen). Kein Fehler, aber `writeSize` liefert 0 bei Fehler, sodass `attributeDataSize` negativ würde — der
   Test deckt nur das 0, nicht die Planung.

## 4. Fragen an den Owner

Keine Architekturfragen. F4 ist eine Formfrage (soll der Manager den Transport seines `Conn` kennen?) — Empfehlung:
nein für diesen PR, Doc-Satz genügt; die eine Session-Schicht (ADR 0034, „was bleibt") ist der Ort dafür.

## 5. by_design-Kandidaten

- Keiner neu aus diesem Bereich. Referenzfragen für Fable:
  - F3: Verbraucht matter.js beim Encode den Zähler vor `encodePacketHeader` (`NodeSession.ts` encode,
    `MessageCodec.ts:483-516`)? Davon hängt ab, ob F3 ein Mirror oder ein Go-eigener Punkt ist.
  - `handleSecureChannel` (`manager.go:1725-1727`) prüft `ProtocolID` des StatusReports nicht; ob matter.js
    `SecureChannelProtocol.ts:69-70` es tut, ist nicht gelesen (vor dem PR gleich).
