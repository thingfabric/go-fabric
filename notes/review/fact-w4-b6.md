# Fact note W4 / B6 „Server-Vertrag" — Sicherheits- und Referenz-Gegenlesung

Gelesen: Worktree `go-fabric-w4-b6`, `433723880..aa0183dbd` (Go-Zeilen unten am HEAD `aa0183dbd`).
matter.js am Pin `db91886c` (`parity/schema.json:7` = HEAD von `../matter.js`), connectedhomeip `6170af84`.
Nichts ausgeführt (keine Tests, kein chip-tool); alles unten ist gelesen, Abgeleitetes ist als solches markiert.

## 1. Sicherheitspfade

**Ergebnis: kein Pfad lockert eine Prüfung gegenüber `433723880`. Kein high, kein medium.**

Geprüft, je bis zum Funktionsende:

| Pfad | Urteil | Beleg |
| --- | --- | --- |
| Privileg-`max` (`MinRead/Write/InvokePrivilege`) | gleich streng: Modell-Floor aus `schema.*`, Beschreibung hebt nur per `max`; fehlender Map-Eintrag = Modellwert | `endpoint/dispatcher.go:1478-1590`; alt `MinXPrivilege`-Interface ebenfalls nur `max` |
| Privileg-Absenkung für nicht gelistete Elemente (View bzw. `min(want, Operate)`) | unkritisch, weil jeder Weg das Element vor dem Server ablehnt: Read `:1073`, Write `:580`, Invoke `:770`, Gruppen-/Wildcard-Invoke `:904` | strenger als vorher (alt erreichte ein Kommando eines Servers ohne Lister `MatterInvoke`) |
| `IsTimedCommand` | **strenger**: Schema-Tabelle ODER `TimedCommands`; vorher ersetzte ein `TimedCommander` die Tabelle und konnte ein Modell-Timed-Kommando freigeben | `:1592-1604` |
| `readOne` / `fabricScopeFor` | Scope für Standard-Attribute allein aus der Schema-Tabelle, unabhängig von Beschreibung und Server-Antwort; fehlende `FabricScopes` wirkt nur bei Vendor-Clustern/-Attributen (wie zuvor ohne `FabricScopeDeclarer`) | `:1113-1143` |
| `fabricScopedReadFailed`, `cluster.ScopedReadFailed` | fail-closed; `contract.AccessingFabric` ist derselbe Schlüssel wie `im.LookupFabricFilter` | `:1161-1169`, `cluster/scoped_read.go:23-26`, `im/fabric_context.go:58-61` |
| `appendListValue` / `writersEntries` | Vertrauen in den gefilterten Read jetzt über `FilteredRead` statt Typ-Assertion; alle 18 früheren `FabricScopedReader` setzen es; Encodable-Einträge werden weiter vom Dispatcher selbst gefiltert; ohne Flag FAILURE | `:2056-2143`; die fünf schreibbaren F-Listen des Snapshots Binding, Acl, Extension, DefaultOtaProviders, GroupKeyMap filtern nach ctx; die sechste, GroupKeyManagement.GroupcastAdoption (Konformanz `P, GCAST`), nennt `cluster/core/group_key_management.go` nicht — nicht gelistet, also vor dem Server abgelehnt |
| `Invoke`, `InvokeAuthorized`, `commandTargets`, `CommandPathStatus` | AcceptedCommands-Gate vor jedem Server-Aufruf | `:758-783`, `:849-926` |
| `readAllowed` (`ReadAccess`) | unverändert; Datastore hält zusätzlich `withheld` im eigenen Read | `:384-393`, `cluster/jointfabric/datastore.go:995-1039` |
| `writeOne` | `changed` eines verweigerten Writes wird verworfen (`err != nil` kehrt vor der Auswertung zurück) | `:1394-1410` |
| `specserver.Elements.describe` | Privilegien/Timed/Scopes aus der generierten Definition, einmal bei Konstruktion | `cluster/specserver/instance.go:194-243` |
| core `MatterRead`/`readScoped`/`readPlain` (ACL, OpCreds, GKM, Groupcast, Binding), Datastore | Muster `readScoped → ScopedReadFailed → readPlain` entspricht dem alten Dispatcher-Ablauf; kein früherer `MatterReadFiltered`-Aufrufer wurde zu einem `context.Background()`-Read | alle `MatterRead(context.Background(), …)` in `bridge/`, `endpoint/`, `node/`, `device/` waren schon vorher ungefilterte `MatterRead(attr)` |
| `device/initial.go:answersRead` | unverändert in der Wirkung (`FilteredRead` statt Assertion) | `:231-241` |
| `bridge.reconcileQuiescers` | kein Sicherheitsbezug; siehe L2 | `bridge/bridge.go:3013-3069` |

Antwort auf die Kernfrage: Eine unvollständige oder fehlende Beschreibung kann für Cluster des Snapshots weder ein
Privileg senken noch ein Timed-Kommando ohne Timed erlauben noch einen Fabric-Scope entfernen — die drei Tabellen
(`schema.AttributeReadPrivilege`/`…WritePrivilege`/`InvokePrivilege`, `schema.IsTimedInvoke`,
`schema.AttributeFabricScope`) sind der Boden. Für Vendor-Cluster ist die Beschreibung die einzige Quelle (wie vorher
die optionalen Interfaces). Ein fehlendes `ReadAccess` öffnet den Read (wie vorher ein fehlender `ReadAccessDeclarer`),
ist aber jetzt ein Feld des Werts und geht bei Einbettung nicht mehr still verloren.

### Befunde (alle low)

- **L1 — `endpoint/dispatcher.go:1101`, low.** Ein gelistetes, nicht fabric-scoped Attribut mit `(nil,false)` antwortet
  weiter UNSUPPORTED_ATTRIBUTE; weder matter.js noch chip tun das (siehe §2), und nach Entscheidung 3 ist „gelistet,
  aber kein Wert" ein Serverfehler. Fix: FAILURE für jedes gelistete Nicht-Global-Attribut — Verhaltensänderung, als
  eigene Entscheidung, nicht in B6 nebenbei.
- **L2 — `bridge/bridge.go:3033`, low.** `contract.Lifecycle` bleibt eine Typ-Assertion; ein Wrapper mit benanntem Feld
  statt Einbettung verliert sie still (Timer laufen nach dem Ausbau weiter) — genau die E21-Klasse (b), das Inventar
  führt sie als (c). Fix: entweder `quiescecheck` auf Wrapper-Typen ausdehnen oder im ADR 0036 als bewusste Ausnahme
  begründen.
- **L3 — `cluster/core/{access_control.go:1438,operational_credentials.go:1772,group_key_management.go:1271,groupcast.go:457}`, low (nicht gemessen).**
  Diese `MatterDescribe` bauen Slices und Maps bei jedem Aufruf; der Dispatcher ruft `MatterDescribe()` je Attribut
  mehrfach und in `MinReadPrivilege` für jeden Server des Endpunkts (`dispatcher.go:1484-1486`). Fix: Wert einmal bauen
  (wie `Elements.desc`), bei ACL je `auxiliaryEnabled`-Zustand.
- **L4 — `contract/description.go:98-99`, low.** Der Timed-Beleg steht „at db021da0", der Pin ist `db91886c`; am Pin
  nicht nachgelesen. Fix: Zeile am Pin prüfen und umstellen.

## 2. Entscheidung 13 — `(nil,false)` auf fabric-scoped Attribut → FAILURE für jeden Server

**Verdikt: richtig, näher an beiden Referenzen als vorher.**

- chip: Existenz kommt aus den Metadaten (`src/app/reporting/Engine.cpp:147-148`, `:163`, `ValidateAttributeIsReadable`
  `:92-105` → UnsupportedAttribute nur ohne Eintrag). Scheitert danach `ReadAttribute` (`:184`), wird der Fehler als
  Status **dieses Pfads** kodiert (`:498`), und jeder Nicht-IM-Fehler ist `Status::Failure`
  (`src/protocols/interaction_model/StatusCode.cpp:41-63`, `:62`).
- matter.js: ein Attribut des Cluster-Typs wird ohne weitere Existenzprüfung gelesen
  (`packages/protocol/src/action/server/AttributeReadResponse.ts:264-267`, Wert `:300-308`); ein Read, der wirft, endet
  als `Status.Failure` für die ganze Interaktion (`packages/protocol/src/interaction/InteractionMessenger.ts:426-459`).
  Unter Wildcard wird ein Attribut ohne Wert übersprungen (`AttributeReadResponse.ts:419-423`). Dass ein
  `undefined`-Wert im konkreten Read beim Kodieren wirft, ist **abgeleitet** (z. B. `packages/types/src/tlv/TlvArray.ts:68`
  `value.forEach`), nicht ausgeführt.
- Keine der beiden antwortet UNSUPPORTED_ATTRIBUTE für ein vorhandenes Attribut. Granularität wie chip (Pfad), nicht wie
  matter.js (Interaktion) — das steht schon im Kommentar `dispatcher.go:1155-1160`.

## 3. Entscheidung 3 — nicht gelistetes Attribut → UNSUPPORTED_ATTRIBUTE ohne Server-Read

**Verdikt: vereinbar, es ist das Verhalten beider.**

- matter.js: `if (attribute === undefined || !cluster.type.attributes[attribute.id]) addStatus(UnsupportedAttribute)` vor
  jedem Zustands-Read (`AttributeReadResponse.ts:264-267`); Wildcard `:400-402`.
- chip: `finder.Find(path)` auf den Metadaten, ohne Eintrag UnsupportedAttribute, `ReadAttribute` wird nicht gerufen
  (`Engine.cpp:147-148`, `:163-166`, `:92-99`).
- Nebenbefund (unverändert durch B6, nicht B6-Umfang): matter.js prüft View **vor** den Existenzstatus (`:249-252` vor
  `:255-267`), chip ebenso (`Engine.cpp:159` vor `:163`); `AttributePathStatus` antwortet Endpoint/Cluster-Existenz vor
  der Zugriffsprüfung (`dispatcher.go:328-335` vor `:348`). Nicht gegen `433723880` verglichen, ob das schon ein
  Register-Eintrag ist.

## 4. #116 TimeSynchronization — LocalTime-Buchführung im Read

Fakten:

- matter.js hat keine Serverlogik: `packages/node/src/behaviors/time-synchronization/TimeSynchronizationServer.ts:14`
  ist die leere Unterklasse (Datei 14 Zeilen). chip ist die Autorität (Register `BD-chip-TimeSynchronization-Features`).
- chip macht die Buchführung **im Read**: `TimeSynchronizationCluster.cpp:306-315` (`LocalTime::Id` → `GetLocalTime`),
  `:874-911`; darin `UpdateDSTOffsetState` (`:951-1007`) mit `ClearDSTOffset` (`:988`, Store `:827`, Event `:828`) und
  `StoreDSTOffset` (`:1002`), `UpdateTimeZoneState` (`:913-949`) mit `StoreTimeZone` (`:944`), Events `:889`, `:908`.
  chip hat **keinen Timer** für die Übergänge; außerhalb des Reads laufen die Updates nur in den Kommandos
  (`:637`, `:708`, `:1189-1239`). Ein DST-Übergang wird bei chip also erst beim nächsten LocalTime-Read bemerkt und
  gemeldet.
- chip lädt beim **Startup**, nicht im Konstruktor (`:333-353`). Go lädt im Konstruktor
  (`cluster/core/time_synchronization_features.go:165-180`); der Read-Pfad ist `:424-457`.
- CSA-Fall `TC_TIMESYNC_2_11.py:145-149`, `:155-161`, `:167-173` liest LocalTime und wartet dann auf DSTStatus über eine
  vorher abonnierte Queue (`:118-122`). Ein früher (per Timer) gesendetes Ereignis läge schon in der Queue —
  **abgeleitet**, nicht gelaufen.

**Verdikt: Buchführung vom Lesepfad nehmen, keine by_design-Ausnahme vom Vertrag.**

- Laden nach `MatterStart(ctx)` (wie chip `Startup`), der Konstruktor bleibt ohne I/O.
- Der Read rechnet rein aus dem Speicher: aktiver TZ-/DST-Eintrag zum Zeitpunkt „jetzt", ohne Listen zu kürzen, zu
  speichern oder Ereignisse zu senden.
- Kürzen, Speichern und die drei Ereignisse (TimeZoneStatus, DSTStatus, DSTTableEmpty) macht ein Timer unter dem
  servereigenen Context, in `MatterStart` auf den nächsten Übergang gestellt (kleinstes `validAt`/`validStarting`/
  `validUntil`) und nach jedem `SetTimeZone`/`SetDSTOffset`/`SetUTCTime` neu gestellt; `MatterClose` hält ihn an. Beim
  Feuern neu bewerten statt der Dauer zu trauen (Uhrsprung).
- Das ist die bessere Architektur: Ereignisse zum Übergang statt zum nächsten Read, kein Seiteneffekt auf dem Lesepfad,
  genau der Zweck von `contract.Lifecycle`. Es ist eine Abweichung von chip im Zeitpunkt (früher, nie später) und gehört
  als Satz in `BD-chip-TimeSynchronization-Features`.
- Vor der Umsetzung zu prüfen (nicht gelesen): die übrigen `TC_TIMESYNC_2_*`-Fälle und
  `tests/TestTimeSynchronizationCluster.cpp` auf eine Erwartung „kein Ereignis vor dem Read".

## 5. Abweichungen vom Brief

- **Beschreibung zur Laufzeit aus `specserver.Elements` statt von `clustergen`: bessere Architektur.** Die Beschreibung
  hängt von der Feature- und Attributauswahl der Instanz ab (`instance.go:194-243` liest `i.attrs`, `i.accepted`,
  `i.events`); ein generierter Wert müsste die Konformitätsauswertung im generierten Code wiederholen. Quelle bleibt die
  generierte Definition, gebaut wird einmal bei Konstruktion — „generieren, nie von Hand" ist in der Sache erfüllt.
  Rest: die handgeschriebenen Beschreibungen in `cluster/core` (L3) wiederholen Modellwerte, die der Schema-Boden ohnehin
  erzwingt.
- **`MatterStart`/`MatterClose` statt `Start`/`Close`: bessere Architektur.** Die Capability wird per Assertion erkannt
  (`bridge.go:3033`); `Start(ctx) error`/`Close(ctx) error` erfüllt ein Host-Typ zufällig, und die Bridge riefe sie bei
  jedem Reconcile wiederholt. Das Präfix ist das der übrigen Vertragsmethoden. Kein Referenzfakt, reine Go-Form.

## Fix vor Integration (nur high/medium)

Keiner.

## by_design-Fakten (Pin-Zeilen)

- Entscheidung 3: matter.js `AttributeReadResponse.ts:264-267` (`db91886c`); chip `Engine.cpp:147-148`, `:163-166`,
  `:92-99` (`6170af84`). Kein Eintrag nötig — Gleichstand.
- Entscheidung 13: chip `Engine.cpp:184`, `:498`, `StatusCode.cpp:62`; matter.js `InteractionMessenger.ts:426-459`,
  `AttributeReadResponse.ts:419-423`. Abweichung von matter.js nur in der Granularität (Pfad statt Interaktion).
- #116: matter.js `TimeSynchronizationServer.ts:14`; chip `TimeSynchronizationCluster.cpp:306-315`, `:874-911`,
  `:913-949` (Store `:944`), `:951-1007` (Store `:988`, `:1002`), `:824-828`, Startup `:333-353`. Neuer Satz in
  `BD-chip-TimeSynchronization-Features`, sobald der Timer umgesetzt ist: Übergänge per Timer statt im Read.
- `IsTimedCommand`: Go ist jetzt Tabelle ODER Liste (`dispatcher.go:1592-1604`); der matter.js-Beleg in
  `description.go:98-99` ist am Pin noch zu lesen (L4).
