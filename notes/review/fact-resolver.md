# Faktennotiz operationaler Resolver (Fable, 2026-12-06)

Gelesen an: matter.js `db91886cb` (HEAD des Checkouts = Pin, `parity/schema.json:7`),
connectedhomeip `6170af8461b` (HEAD), go-fabric `f5992a37b` (Branch
`typed-ids-and-seams`). Alles aus den Zeilen gelesen, nichts ausgeführt. Die
Regression (zweite Auflösung endet erst mit dem Kontext) ist die Messung des
Koordinators, hier nicht wiederholt; der Code erklärt sie (§1, letzter Absatz).
Pfade matter.js relativ zu `packages/`, dns-sd = `general/src/net/dns-sd/`.

## 1. matter.js mit Adressen im Cache: liefert sofort, löst nicht auf

**Urteil: matter.js gibt bekannte Adressen sofort und fragt dafür nicht. Die
Regel "fertig bei der ersten neuen Adresse" gehört zu einer
Hintergrund-Tätigkeit, auf die in matter.js kein Aufrufer wartet.**

- Verbraucher ist `IpService.addressChanges`: "starting with initial set of
  addresses" (`dns-sd/IpService.ts:131`); die erste Runde gibt jede bekannte
  Adresse als `add` aus (`:151-170`), erst danach wartet sie auf Änderung
  (`:194-195`). Der Kommentar `:135` ("If no addresses are present, triggers
  discovery") beschreibt den Status, nicht diese Funktion: `:137-200` startet
  selbst keine Abfrage.
- Aufgelöst wird nur über `IpServiceStatus.#maybeStartResolving`, und nur wenn
  der Dienst **nicht erreichbar** ist **und** ein Verbindungsversuch läuft
  (`dns-sd/IpServiceStatus.ts:152-155`); einziger Aufrufer von
  `IpServiceResolution` ist `:177`.
- Erreichbar wird der Dienst durch jede neu hinzugefügte Adresse
  (`IpService.ts:324-325`) und beim Bau des Peers, wenn eine operationale
  Adresse gespeichert ist (`protocol/src/peer/Peer.ts:119-122`). Unerreichbar
  erst nach einem Fehlschlag: Netzwerkfehler (`protocol/src/peer/PeerConnection.ts:767-771`),
  erste Wiederholung einer Nachricht (`:913-919`), Versuch ohne Session
  (`IpServiceStatus.ts:128-131`).
- `IpServiceResolution` läuft dann **neben** den Versuchen an die bekannten
  Adressen ("we ignore existing addresses", `dns-sd/IpServiceResolution.ts:24`;
  Fertig-Regel `:87-99`). `PeerConnection` wartet nicht auf sie, sondern liest
  `service.addressChanges` (`PeerConnection.ts:199`) und meldet sich nur an
  (`:131`). Ohne entdeckte Adresse versucht es zusätzlich die zuletzt gute
  (`:373-388`, Beschreibung `:65-82`).
- Wiederaufnahme früherer Subscriptions: `peers.addKnownPeer` + `peer.connect`
  (`node/src/behavior/system/subscriptions/SubscriptionsServer.ts:298-309`) —
  derselbe Pfad, also bekannte Adressen zuerst.
- ICD-Check-in: **keine Auflösung**. `resolveAddress` gibt
  `peer.descriptor.operationalAddress` zurück (`node/src/behaviors/icd-management/IcdManagementServer.ts:362-365`,
  Kommentar `:350-352`); ohne Adresse sendet der Sender nicht
  (`protocol/src/icd/IcdCheckInSender.ts:48-57`). Schon erfasst:
  `notes/parity/by_design.md:9997-9999` (BD-Matter-ICD-CheckInAddressLastActive).
- chip zum Vergleich: jede Anfrage ist eine neue Abfrage ohne Cache-Blick
  (`src/lib/address_resolve/AddressResolve_DefaultImpl.cpp:201-214`, auch der
  Check-in: `src/app/icd/server/ICDCheckInSender.cpp:106-111`); fertig, sobald
  nach 200 ms irgendein Ergebnis da ist (`:107-119`; `src/lib/core/CHIPConfig.h:1494-1495`),
  Abbruch nach 45 s (`:121-125`; `CHIPConfig.h:1505`). "Neu" ist dort kein
  Kriterium.

Warum go-fabric hängt: `Names.ResolveOperational` ruft `Service.Resolve`
(`client/discovery/operational.go:78-81`), also die Hintergrund-Funktion als
blockierenden Abruf. Die Records bleiben nach `svc.Close()` bis zum TTL im
Cache (ein Name bleibt, solange er Records hat: `dns-sd/DnssdName.ts:269-285`;
Go `client/discovery/name.go:547`), `existing` ist beim zweiten Aufruf gefüllt
(`operational.go:190-193`), eine unveränderte Antwort meldet nichts
(`IpService.ts:318-320`). Mit dem Cache je Auflösung war `existing` immer leer.

## 2. Formempfehlung: (a)

**Empfehlung (a): `ResolveOperational` gibt die bekannten Adressen des Dienstes
sofort zurück (geordnet wie heute) und ruft `Service.Resolve` nur, wenn keine
da ist.** Beste Architektur, weil es matter.js' Schnitt ist — Abruf = bekannte
Menge zuerst (`IpService.ts:151-170`), Auflösung nur ohne nutzbare Adresse
(`IpServiceStatus.ts:152-155`) — und `Service.Resolve` der unveränderte Spiegel
von `IpServiceResolution` bleibt (`TestOperational_ResolveWaitsForANewAddress`
bleibt richtig). "Gültig" heißt: im Cache, also nicht abgelaufen; mit leerer
Menge ist "neu" = "irgendeine".

Gegen (b): das ist chips Form (§1), nicht matter.js'; sie kostet jeden
ICD-Check-in mindestens eine mDNS-Runde Wachzeit, und "Antwort seit Start, auch
unverändert" ist im gespiegelten Cache kein Ereignis (`IpService.ts:318-320`) —
es bräuchte Mechanik, die matter.js nicht hat.

Was (a) offen lässt (Unterschied zu matter.js, benennen): der Port hat keine
Rückmeldung "unerreichbar". Scheitert CASE an allen bekannten Adressen
(`bridge/case_initiator.go:158-180`), liefert der nächste Aufruf dieselben, bis
der TTL abläuft oder der Peer neu ankündigt (ein vorhandener Name nimmt
Ankündigungen weiter an: `dns-sd/DnssdNames.ts:232-244`; Go-Gegenstück nicht
neu gelesen). matter.js startet an der Stelle die Auflösung neben den Versuchen
(`PeerConnection.ts:767-771`, `:913-919`). Der alte Resolver fragte jedes Mal
neu, hatte die Lücke also nicht.

Folgen im Text, wenn (a) kommt: Doc-Kommentar `operational.go:70-77` ("before a
new address is known"), ein Test "zweite Auflösung auf demselben Cache kehrt
sofort zurück", ein `by_design`-Satz zur fehlenden Unerreichbar-Rückmeldung
(Entscheidung O1).

## 3. Zwei Abweichungen gegenüber dem gelöschten `mdns.OperationalResolver`

**Link-local ohne Zone: keine Änderung, kein `by_design`-Eintrag — discovery
spiegelt matter.js, der alte Resolver wich ab.**

- matter.js hängt die Zone nur an, wenn `sourceIntf` bekannt ist, sonst bleibt
  die Adresse unverändert im Dienst (`IpService.ts:392-408`, Bedingung
  `:398-404`, Rückgabe `:405`). `client/discovery/service.go:581-592` ist das
  zeilengleich.
- chip verwirft eine link-lokale Adresse ebenfalls nicht: das Interface kommt
  aus dem Ergebnis (`AddressResolve_DefaultImpl.cpp:311`), bleibt für LLA
  erhalten (`:133-141`), die Bewertung ist ohne Blick aufs Interface
  `kLinkLocal` (`src/lib/dnssd/IPAddressSorter.cpp:48-50`).
- Alt: verworfen und nicht als Adresse gezählt
  (`mdns/operational_resolver.go:273-276` an `0be15541e^`).
- Folge: eine zonenlose `fe80::` beendet jetzt die Auflösung und steht vorn;
  der Versuch an sie scheitert und die Schleife geht zur nächsten Adresse
  (`case_initiator.go:158-176`). **Ungeprüft:** ob `SourceIntf` in Produktion
  leer sein kann (Socket-Pfad nicht gelesen; in matter.js ist `sourceIntf` am
  Socket ein Pflicht-`string`, `dns-sd/MdnsSocket.ts:310`) und wie das
  Betriebssystem den Versand an eine zonenlose `fe80::` beantwortet.
- Nötig: ein Satz in der Migration `CHANGELOG.md:52` (Verhaltensänderung).

**Adressgrenze 5 statt 16: keine Änderung; der bestehende Eintrag deckt sie.**

- matter.js: keine Grenze je Name (`dns-sd/DnssdName.ts:158`), nur 250
  gestufte Hosts (`dns-sd/DnssdNames.ts:21`, `:141`).
- chip: 5 Adressen je aufgelöstem Knoten (`src/lib/dnssd/Types.h:94`, `:99`;
  `src/platform/BUILD.gn:90`), und je Lookup wird standardmäßig nur das eine
  beste Ergebnis behalten (`CHIPConfig.h:1482-1483`;
  `AddressResolve_DefaultImpl.h:29`, `:40`).
- Die 16 war eine eigene Zahl des alten Resolvers
  (`mdns/operational_resolver.go:142-146` an `0be15541e^`), aus keiner Referenz.
- `notes/parity/by_design.md:9780-9782` (BD-Matter-DnssdCachedAddressesBounded)
  nennt die 5 mit Grund und Guard. Nötig: die Zahl im selben CHANGELOG-Satz.

## 4. Ein Cache je Knoten: kein Einwand, es ist matter.js' Form

- Ein `DnssdNames` je Umgebung: `MdnsService.names` baut es einmal
  (`protocol/src/mdns/MdnsService.ts:101-110`), `PeerSet` nimmt genau dieses
  (`protocol/src/peer/PeerSet.ts:207-211`), jeder Peer baut seinen `IpService`
  darauf (`Peer.ts:108-117`).
- Die Server-Pfade nutzen dasselbe `PeerSet` wie die Client-Rolle:
  Wiederaufnahme `SubscriptionsServer.ts:265`, `:298`; Check-in
  `IcdManagementServer.ts:357`, `:363`.
- Unterschied in der Form, kein Einwand: matter.js hat je Knoten **einen**
  langlebigen `IpService` samt Status; go-fabric legt je Aufruf eine kurzlebige
  zweite Sicht auf den Namen an (`operational.go:79-80`,
  `client/discovery/service.go:210-219`). Daraus folgt die Lücke aus §2, nicht
  aus dem geteilten Cache. Ob `addKnownPeer` einen vorhandenen Peer
  wiederverwendet, ist **nicht gelesen**.

## Offene Owner-Entscheidungen (Empfehlung zuerst)

**O1 — Form von `ResolveOperational`.**
1. **(a) bekannte Adressen sofort, Auflösung nur ohne (Empfehlung):** matter.js'
   Schnitt, behebt die Regression, kleinste Änderung; die fehlende
   Unerreichbar-Rückmeldung wird als `by_design`-Satz geführt.
2. (a) und die Bridge-Pfade (Wiederaufnahme, Check-in) später über den
   Peer-Stack mit langlebigem Dienst und Status: die vollständige
   matter.js-Form und in meinem Urteil die beste Architektur auf Dauer, aber
   eine eigene Welle (ADR 0032), nicht dieser PR. Schließt 1 nicht aus.
3. (b) jede Anfrage neu, fertig bei der ersten Antwort: chips Form, gegen die
   Rangfolge (matter.js modelliert es), teurer je Check-in.

**O2 — zonenlose link-lokale Adresse.**
1. **Behalten wie matter.js (Empfehlung),** CHANGELOG-Satz, und den
   Socket-Pfad einmal lesen, ob `SourceIntf` leer sein kann.
2. In `ResolveOperational` aus dem Ergebnis nehmen (nicht im Cache): eigene
   Regel, braucht einen `by_design`-Eintrag; nur sinnvoll, wenn die Lesung
   zeigt, dass der Fall in Produktion vorkommt.

Keine Entscheidung nötig: Adressgrenze 5 (§3), ein Cache je Knoten (§4).

## Owner-Entscheidungen (2026-12-06, Wizard) — bindend

Stichprobe Koordinator: `IpServiceStatus.ts:152-155`, `IpService.ts:151-160`, `IcdManagementServer.ts:362-365` stimmen.
- **O1:** (a) `ResolveOperational` liefert bekannte, gültige Adressen sofort; `Service.Resolve` nur ohne Adresse.
  by_design-Satz zur fehlenden Unerreichbar-Rückmeldung, Doc `operational.go:70-77`, Test für die zweite Auflösung.
  Langlebiger Dienst mit Status über den Peer-Stack für die Bridge-Pfade: eigene spätere Welle.
- **O2:** zonenlose link-lokale Adresse bleibt wie matter.js; Satz in der CHANGELOG-Migration, Socket-Pfad einmal lesen.
