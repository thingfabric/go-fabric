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
  Unter Wildcard wird ein Attribut ohne Wert übersprungen (`AttributeReadResponse.ts:420-425`). Dass ein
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
  `AttributeReadResponse.ts:420-425`. Abweichung von matter.js nur in der Granularität (Pfad statt Interaktion).
- #116: matter.js `TimeSynchronizationServer.ts:14`; chip `TimeSynchronizationCluster.cpp:306-315`, `:874-911`,
  `:913-949` (Store `:944`), `:951-1007` (Store `:988`, `:1002`), `:824-828`, Startup `:333-353`. Neuer Satz in
  `BD-chip-TimeSynchronization-Features`, sobald der Timer umgesetzt ist: Übergänge per Timer statt im Read.
- `IsTimedCommand`: Go ist jetzt Tabelle ODER Liste (`dispatcher.go:1592-1604`); der matter.js-Beleg in
  `description.go:98-99` ist am Pin noch zu lesen (L4).

## Nachlese (HEAD `3d2e4f674`: A34 `b893cd975`, A37 `0c6bca0a2`)

Gelesen, nichts ausgeführt. Korrektur an dieser Notiz: die matter.js-Zeilen des Wildcard-Überspringens sind
`AttributeReadResponse.ts:420-425` (oben berichtigt; im ersten Bericht stand `:419-423`).

### N1 — by_design `BD-chip-TimeSynchronization-Features` (A37-Absatz) und R2-P6-store-1266

- **chip-Fakten: halten.** `:306-315`, `:874-911`, `:951-1007`, `:1002`, `:988`, `:824-828`, `:913-949`, `:944`, `:889`,
  `:908`, `:333-353` stimmen am `6170af84`; „kein Timer, außerhalb des Reads nur die Kommandos" stimmt (Aufrufer von
  `UpdateDSTOffsetState`/`UpdateTimeZoneState`: `:637`, `:708`, `:883`, `:887`, `:1189-1239`).
- **R2-P6-store-1266: hält.** `:936` (validAt = 0 vor dem Store), `:940-945`, `:998-1004`, `:944`, `:1002` stimmen.
- **Befund N1a, medium — letzter Satz („settled at `MatterStart`, before the bridge attaches the event emitter, so they
  store but emit nothing").** Nach dem Code nicht belegt, siehe N2: der Emitter wird beim Zusammenbau gesetzt, vor dem
  Start. Ersatztext, **erst nach dem Test aus N2 einsetzen**: „Transitions passed while the server did not run are
  settled at `MatterStart`. The bridge attaches the event emitter while it assembles the topology, before it starts
  the servers, so their events are emitted then; chip emits them at the first LocalTime read after its start."
- **Befund N1b, low — „never later than chip's read would bring them".** Gilt nur bei stetig laufender Uhr: der Timer
  wartet eine Dauer; ein Sprung der Host-Uhr, der keine Änderung der Knoten-UTC ist (`adoptLocked` läuft nicht), wird
  erst beim nächsten Feuern gesehen. Ersatz: „…never later than chip's read would bring them while the clock runs
  steadily; a step of the host clock that is no change of the node's UTC is seen when the timer next fires, at most
  24 h later."

### N2 — Ereignisse der Abrechnung beim Start

**Die Prämisse hält nach dem Code nicht; kein Verlust durch die Reihenfolge.** `reassembleLocked` setzt den Emitter für
jeden Server der neuen Topologie beim Zusammenbau (`bridge/bridge.go:1711-1730`, `SetMatterEventEmitter` `:1728`), danach
kommt der Tausch (`:1768-1769`) und erst dann `reconcileQuiescers` (`:1824`) mit `MatterStart` (`:3065`); das
`SetMatterEventEmitter(b)` in `reconcileQuiescers` (`:3072`) ist ein Wiedersetzen. `TimeSynchronization.emit` braucht nur
den Emitter (`specserver.Events.Emit`, `cluster/specserver/selfheld.go:131-143`, Endpoint fest 0). Einziger
`MatterStart`-Aufrufer in Produktion ist `bridge.go:3065`. **Nicht ausgeführt** — ob `Bridge.MatterEmitEvent` zu diesem
Zeitpunkt aufzeichnet, habe ich nicht gelesen.

- Gegen chip: chip hat den Events-Generator schon im `Startup` (`TimeSynchronizationCluster.h:251-254`) und sendet dort
  selbst (`ClearDSTOffset` im Startup `:348-351` → `:824-828`); verpasste Übergänge meldet es beim ersten LocalTime-Read
  nach dem Start (`:874-911`). Ein Server, der beim Start nichts senden kann, wäre also ein Verlust gegenüber chip.
- Die `TC_TIMESYNC_*`-Fälle enthalten keinen Neustart-Schritt (grep `reboot|restart` ohne die Kopfzeilen der Runner:
  kein Treffer) — die Fälle bemerken es nicht, ein Controller nach einem echten Neustart schon.
- **Fix (medium, weil eine Register-Aussage daran hängt):** ein In-Prozess-Test über die Bridge — gespeicherte DST-Liste
  mit abgelaufenem `validUntil`, Knoten-UTC bekannt, Start, erwartet DSTTableEmpty bzw. DSTStatus im Ereignisprotokoll.
  Besteht er: N1a-Ersatztext einsetzen. Fällt er: in `reconcileQuiescers` Emitter (und `SetEndpoint`) **vor**
  `MatterStart` setzen — das ist chips Vertrag (`:251-254`) —, nicht die Startabrechnung aufschieben.
- Der ältere Satz davor (`by_design.md:6962-6963`, „no DSTTableEmpty at startup, since the emitter attaches after
  construction") beschrieb das Laden im Konstruktor; mit dem Laden in `MatterStart` neu prüfen (nicht gelesen).

### N3 — A34 bei Wildcard-Reads

- matter.js: jeder Pfad mit fehlendem Endpoint, Cluster **oder** Attribut ist ein Wildcard
  (`AttributeReadResponse.ts:89-90`), auch mit konkretem Endpoint (`:192-198` → `readEndpointForWildcard`); ein
  gelistetes Attribut ohne Wert wird dort **übersprungen** (`:420-425`).
- chip: der fehlgeschlagene `ReadAttribute` wird auch für einen expandierten Pfad als Status kodiert
  (`Engine.cpp:490-498`); `mExpanded` wird nur bei der ACL-Ablehnung gelesen (`:82-85`).
- Go: übersprungen nur bei Wildcard-**Endpoint** (`endpoint/dispatcher.go`, `readAt`:
  `if wildcardEndpoint && res.Status != im.StatusSuccess`); mit konkretem Endpoint und Wildcard-Cluster/-Attribut geht
  der Status hinaus. Diese Form bestand schon bei `433723880` (`:470`, damals UNSUPPORTED_ATTRIBUTE bzw. FAILURE des
  Scoped-Reads); A34 ändert dort nur den Code. Der Satz der Commit-Nachricht „wildcard reads still skip both" stimmt
  für diese Pfade nicht.
- **Verdikt: überspringen** — matter.js modelliert den Fall und ist die erste Autorität; chips FAILURE ist die
  Abweichung, die ein `by_design`-Satz nennt. **Schwere low** (vorbestehende Form). Fix: die Bedingung auf
  „Pfad nicht voll konkret" stellen (`!concrete` statt `wildcardEndpoint`), ein Testfall konkreter Endpoint +
  Wildcard-Attribut, CHANGELOG-Zeile von A34 prüfen.

### N4 — Stichprobe Timer (`cluster/core/time_synchronization_features.go`)

**Doppelt: nein.** `settleLocked` ist zustandsbasiert und nach dem ersten Lauf wirkungslos (nach dem Schnitt `Active`,
nach dem Nullen des Offsets `Stopped`, nach dem Leeren `Invalid`, `validAt` = 0); `armTransitionLocked` hält den alten
Timer an, bevor es einen setzt; `onTransition` und `adoptLocked`/die Kommandos laufen unter `t.mu`, ein schon gefeuerter
Timer nach `SetUTCTime` rechnet nur noch einmal wirkungslos ab und stellt neu. Zu frühes Feuern rechnet nichts ab und
stellt auf den Rest. Die 24-h-Grenze gilt nur, solange ein Übergang aussteht; ohne ausstehenden Übergang gibt es
keinen Timer (richtig so).

**Nie: drei Kanten, alle low.**

- **N4a.** Scheitert der DST-Store (`updateDSTOffsetStateLocked` → `Invalid`), kehrt `settleLocked` vor der
  Zeitzonen-Abrechnung zurück, hat aber `settledAt = now` gesetzt: ein Zeitzonen-Übergang bis dahin wird vom Timer nicht
  mehr angefasst, bis eine Liste oder die UTC sich ändert. chip holt ihn beim nächsten Read nach (DST ist dann
  `kActive`). Fix: `settledAt` nur setzen, wenn der Lauf nicht an einem Store-Fehler endete, oder nach einem
  Store-Fehler mit kurzer Frist neu stellen.
- **N4b.** Sprung der Host-Uhr ohne `adoptLocked`: die Abrechnung kommt bis zur gestellten Dauer (höchstens 24 h) zu
  spät; der Read stimmt sofort. Siehe N1b.
- **N4c.** Ohne `MatterStart` (Host oder Test ohne Bridge) lädt der Server den Speicher nicht und stellt nie einen
  Timer; `contract.Lifecycle` sagt „usable before MatterStart … arms itself on first use". Ein Kommando vor dem Start
  schreibt außerdem in einen Zustand, den `loadLocked` beim Start überschreibt. Fix: in den Kommandos und in
  `adoptLocked` bei `!loaded` laden und bei `!started` starten, oder den Satz im Vertrag für diesen Server einschränken.

Mit leerer DST-Liste bleibt die Zeitzone unabgerechnet (`settleLocked` kehrt bei `Invalid` zurück) — das ist chips
Verhalten (`:883-884` vor `:887`), kein Befund.

## Nachlese 2 (Worktree `go-fabric-w4-fix`, Branch `bc-w4-fix`, HEAD `b19c1079c`)

Gelesen; ausgeführt nur `go test -count=1 ./bridge -run TestTimeSyncStartSettlementReachesTheEventLog` (ok) und
`go test -count=1 ./im -run TestAttributeExpansionStatusOnlyForConcretePath` (ok).

### A39 — „die Leitung überspringt schon jeden nicht-konkreten Pfad": hält

Mein Befund N3 war für die Leitung falsch: ich hatte nur `readAt` gelesen. Jeder Read, der hinausgeht, läuft über
`im.AttributeExpansion` — `HandleReadRequest` (`im/read_expansion.go:435`), das Priming (`bridge/subscribe_dispatch.go:139`,
`bridge/subscribe.go:930`) — und die lässt einen Nicht-Erfolg eines nicht voll konkreten Pfads aus
(`im/read_expansion.go:248`; die Zeile bestand schon vor A39, der Commit `8cbb98a46` ändert Test, Register und
CHANGELOG). Die laufenden Berichte lassen jeden Nicht-Erfolg aus (`bridge/subscribe.go:1067`). Die übrigen sechs
`dispatcher.Read`-Aufrufer (`im/write.go:746`, `im/wildcard_path_flags.go:122`, `bridge/subscribe_dispatch.go:948`,
`bridge/subscribe.go:976`, `bridge/bridge.go:1995`, `bridge/receive_dispatch.go:1334`) werten den Status intern aus und
geben keinen hinaus. Den Status von `readAt` sieht nur `node/served.go:132`.

### (1) `BD-chip-WildcardReadSkipsFailedAttribute`: hält, eine Ergänzung (low)

Referenzzeilen stimmen (`AttributeReadResponse.ts:89-90`, `:192-198`, `:420-425`; `Engine.cpp:490-498`). „A read or
subscription … `im.AttributeExpansion` hands out a status for a fully concrete path alone" deckt die laufenden Berichte
nicht, die nicht über die Expansion gehen. Ersatz für den Satzteil nach dem Test-Verweis:

> (`im/read_expansion.go:248`, test `TestAttributeExpansionStatusOnlyForConcretePath`); a subscription's later reports
> carry values alone, whatever the path (`bridge/subscribe.go:1067`).

### (2) `BD-chip-TimeSynchronization-Features`

- N1a-Ersatz mit `bridge/timesync_start_events_test.go`: **hält** (Test vorhanden, läuft, prüft DSTTableEmpty und
  DSTStatus aus der Startabrechnung).
- N1b: **hält**.
- N4c („or at the first command or change of the node's UTC of a server used without a bridge"): **hält** gegen
  `d2ae0577d`.
- **Gestrichener Satz „no DSTTableEmpty at startup": Befund medium — die Abweichung besteht weiter, nur ihr Grund war
  veraltet.** chip leert die DST-Liste im `Startup`, wenn sie nicht lädt, und sendet dabei DSTTableEmpty
  (`TimeSynchronizationCluster.cpp:348-351` → `ClearDSTOffset` `:824-828`); `loadLocked`
  (`cluster/core/time_synchronization_features.go`) leert nichts und sendet nichts. Wann chips `LoadDSTOffset`
  scheitert (auch ohne gespeicherten Wert?), habe ich nicht gelesen. Ersatztext statt der Streichung:

> default delegate; no DSTTableEmpty at startup: chip clears the DST list and emits the event when the stored list
> does not load (`:348-351`, `ClearDSTOffset` `:824-828`), here a list that does not load reads empty without an
> event.

## A42 — chips `Startup` und DSTTableEmpty: wann `LoadDSTOffset` scheitert

connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20` (`git rev-parse HEAD` in `../connectedhomeip`), go-fabric
`56b049d74` (`wave-bc2`). Nur gelesen, nichts ausgeführt. Pfade unter `src/app/clusters/time-synchronization-server/`,
wo nicht anders genannt.

### Gelesen

- **Der Weg.** `Startup` (`TimeSynchronizationCluster.cpp:333-353`): `LoadDSTOffset() != CHIP_NO_ERROR` →
  `ClearDSTOffset()` (`:348-351`). `LoadDSTOffset` (`:818-822`) ist `InitDSTOffset` + `TimeSyncDataProvider::LoadDSTOffset`;
  der Delegate (`DefaultTimeSyncDelegate`) ist nicht beteiligt (`grep LoadDSTOffset` im Verzeichnis trifft nur Cluster und
  Provider). `ClearDSTOffset` (`:824-830`): Liste leer, Schlüssel gelöscht, `EmitDSTTableEmptyEvent`; kein
  `NotifyAttributeChanged`. Das Ereignis entsteht nur mit Feature TZ und einem Events-Generator (`:101-111`).
- **Wann der Load scheitert** (`TimeSyncDataProvider.cpp:182-214`): (a) `Load` (`:189` → `:221-228`) gibt den Fehler von
  `SyncGetKeyValue` unverändert weiter — für einen fehlenden Schlüssel `CHIP_ERROR_PERSISTED_STORAGE_VALUE_NOT_FOUND`
  (Vertrag `src/lib/core/CHIPPersistentStorageDelegate.h:66`), sonst `BUFFER_TOO_SMALL` (`:67`) oder ein Speicherfehler;
  (b) der Wert ist kein TLV-Array, hat mehr Einträge als die Liste fasst (`:198-199`), ein Eintrag dekodiert nicht
  (`:204`) oder es folgt etwas nach dem Array (`:207-210`). Es gibt keinen Sonderfall „nicht gefunden = leer" im Load —
  nur im `Clear` (`:230-239`).
- **Erststart: ja, der Load scheitert.** Belegt durch chips eigenen Test: `TestDSTOffsetEmpty`
  (`src/app/tests/TestTimeSyncDataProvider.cpp:258-268`) erwartet auf frischem Speicher
  `CHIP_ERROR_PERSISTED_STORAGE_VALUE_NOT_FOUND` von `LoadDSTOffset`.
- **Nicht nur der Erststart.** chip speichert nie eine leere Liste: `SetDSTOffset` mit null Einträgen ruft
  `ClearDSTOffset` (`:761-764`), das Ablaufen des letzten Eintrags ebenso (`:986-990`), und `ClearDSTOffset` löscht den
  Schlüssel (`:827` → `TimeSyncDataProvider.cpp:216-219`). Also: „Schlüssel fehlt" ≙ „Liste leer", und **chip sendet mit
  TZ bei jedem Start, an dem die DST-Liste leer ist, ein DSTTableEmpty** — plus bei einem nicht dekodierbaren Wert, der
  dabei gelöscht wird. Der Generator steht zu dem Zeitpunkt: `EventManagement::Init` (`src/app/server/Server.cpp:506`)
  läuft vor `SetDataModelProvider` (`:530`), das die Cluster startet (Kommentar `:515-521`). Abgeleitet aus dem Code,
  nicht an einer laufenden chip-App beobachtet.
- **Tests.** Kein Fall erwartet das Startereignis, keiner schließt es aus.
  `tests/TestTimeSynchronizationCluster.cpp`: Ereignisse werden nur in `SetTrustedTimeSourceTest` geprüft (`:386`,
  `:403`, `:411`), dort mit Feature TSC allein (`:367`) — ohne TZ entsteht das Ereignis nicht (`:104`), das
  „kein Ereignis" bei `:386` sagt also nichts über den Start; die zwei TZ-Fälle (`:161`, `:323`) lesen keine Ereignisse.
  `DSTTableEmpty` kommt unter `src/python_testing` und `src/app/tests/suites` nur in `TC_TIMESYNC_2_10.py` vor: der Fall
  abonniert erst in Schritt 4 (`:93-98`, nach SetTimeZone/SetDSTOffset) und wartet zweimal auf *ein* Ereignis (`:105-106`,
  `:121-123`), ohne Zählung und ohne „kein Ereignis"-Erwartung. Ob ein Ereignis aus dem Priming den Callback erreicht,
  der erst nach `ReadEvent` gesetzt wird (`:97-98`), habe ich nicht gelesen — unverifiziert; in keinem Fall macht ein
  Startereignis den Fall rot, ein fehlendes auch nicht (Schritt 5 löst eines aus).
- **Go** (`cluster/core/time_synchronization_features.go`): `loadLocked` (`:175-198`) lässt die Liste leer, wenn nichts
  gespeichert ist, der Store scheitert oder der Wert nicht dekodiert (`load` `:259-276`), und wenn `loadedDSTOffset` sie
  verwirft (`:221-231`); nichts wird gesendet, nichts gelöscht. Anders als chip speichert Go die geleerte Liste als `[]`
  (`clearDSTOffsetLocked` `:401-410`) — ein Start danach lädt erfolgreich eine leere Liste. `MatterStart` (`:644-657`)
  rechnet nur über `settleLocked` ab, das ohne UTC nichts tut (`:526-530`) und bei leerer Liste nichts sendet.

### Verdikt: chip folgen (medium)

matter.js hat keine Serverlogik (Register `BD-chip-TimeSynchronization-Features`), also entscheidet chip, und chips
beobachtbares Verhalten ist eindeutig und in sich stimmig: der Knoten meldet bei jedem Start, dass er keine DST-Offsets
hat — das Signal, auf das ein Administrator mit SetDSTOffset antwortet; es ist kein Erststart-Artefakt, weil chip „leer"
nie anders als durch den fehlenden Schlüssel darstellt.

Die Bedingung für Go, in beobachtbaren Begriffen statt in chips Speicherform:

> Beim Start des Servers (`MatterStart`/`runLocked`, einmal je Start — nicht in `ensureLoadedLocked`, das laut A41 nichts
> scharf schaltet), mit Feature TZ: ist die DST-Liste nach dem Laden leer — nichts gespeichert, kein Store, `[]`
> gespeichert, Store-Fehler, nicht dekodierbar oder von `loadedDSTOffset` verworfen —, dann DSTTableEmpty; unabhängig
> davon, ob der Knoten UTC hat (chips `Startup` fragt keine Zeit ab). Kein Attributbericht (`:824-830` meldet keinen).

Zwei Punkte für den Implementierer:

1. Die Gleichsetzung „Go lädt `[]`" ≙ „chips Schlüssel fehlt" ist aus `:761-764`/`:827` gelesen, keine Annahme; sie ist
   der Grund, warum die Bedingung „leer nach dem Laden" heißt und nicht „Load scheitert".
2. Ein Doppelereignis mit der Startabrechnung entsteht nicht: `settleLocked` sendet nur, wenn eine nicht leere Liste
   abläuft, die Startregel nur bei leerer Liste. Offen (nicht gelesen, Entscheidung des Implementierers): ob Go im
   verworfenen/nicht dekodierbaren Fall wie chip auch den gespeicherten Wert ersetzt (chip löscht ihn, `:827`).

Der `by_design`-Satz „no DSTTableEmpty at startup: …" (`notes/parity/by_design.md:6981-6983`) entfällt mit der Umsetzung;
bis dahin stimmt er, sollte aber „when the stored list does not load" um „— which includes no stored list, so at every
start with an empty DST list" ergänzen. Eine Lücke bleibt in jedem Fall bei chip selbst: der TODO `:109-110`
(Wiederholung des Ereignisses nach frühestens einer Stunde, chip-Issue 27200) ist dort nicht umgesetzt; nichts zu spiegeln.

## A42 Nachlese — der Absatz „DSTTableEmpty at start follows chip" in `BD-chip-TimeSynchronization-Features`

Gelesen `notes/parity/by_design.md:6983-7006` an `49cee94fb` gegen §A42 und chip `6170af84`; dazu der Code aus
`68a14a15d` (`runLocked`, `cluster/core/time_synchronization_features.go`) und
`cluster/core/time_synchronization_start_event_test.go`. Ausgeführt: `go test -count=1 ./cluster/core -run TestTimeSyncStart` (ok).

**Hält.** Jede Referenzaussage deckt sich mit der Notiz und den Zeilen: `:348-351` → `:824-830` (geleert, Schlüssel
gelöscht, Ereignis, kein Attributbericht); Load scheitert am fehlenden Schlüssel (`TimeSyncDataProvider.cpp:182-214`,
`TestDSTOffsetEmpty` `:258-268`); keine gespeicherte leere Liste (`:761-764`, `:986-990`, `:827`). Die Go-Seite stimmt mit
dem Code: Ereignis in `runLocked` bei TZ und leerer Liste, einmal je Start, auch nach `MatterClose`, zuerst beim ersten
Gebrauch, nicht in `ensureLoadedLocked`; die vier genannten Tests bestehen und prüfen, was der Absatz sagt.

**Der Unterschied „nicht ladbarer Wert bleibt gespeichert": hält, als Abweichung richtig eingeordnet.** chip löscht
(`:827` → `TimeSyncDataProvider.cpp:216-219`), Go lässt stehen (`TestTimeSyncStartKeepsAStoredValueThatDoesNotLoad`). Auf
der Leitung gleich: chips nächster Start scheitert am fehlenden Schlüssel und meldet wieder, Gos nächster Start liest
den Wert wieder als leer und meldet wieder; `SetDSTOffset` ersetzt ihn in beiden. Auch der Satz zur Liste über zwei
Einträge stimmt: chips Liste fasst `CHIP_CONFIG_DST_OFFSET_LIST_MAX_SIZE` = 2 (`src/lib/core/CHIPConfig.h:1696`,
`TimeSynchronizationCluster.h:185`), der Load scheitert (`:198-199`), `Startup` leert dann und meldet; Go kürzt und
meldet nichts, wenn der Rest gilt.

Zwei Ergänzungen, beide low und kein Hindernis:

1. chips TZ-Bedingung steht nicht im Absatz. Ersatz für „so it emits the event at every start without DST offsets.":

> so with TZ (`EmitDSTTableEmptyEvent` `:101-111`) it emits the event at every start without DST offsets.

2. Zur Liste über zwei Einträge: chips Lesepuffer ist auf zwei Einträge bemessen (`TimeSyncDataProvider.cpp:29`,
   `:34-35`, `:184`), der Load kann also schon in `Load` (`:189`) mit `BUFFER_TOO_SMALL` scheitern, bevor die Zählung
   `:198-199` erreicht ist — welche der beiden Stellen greift, habe ich nicht gelesen (unverifiziert). Die Aussage
   „chip's load fails" stimmt in beiden Fällen; wer es genau will, zitiert `:184-189`, `:198-199`.
