# Konzept v17 — Attribute (Labels) an `contract.Metrics` (#824)

Stand 2026-12-19, Basis `780e3ac26` (v0.44.0). Folge von Konzept v16 §F
(`docs/history/concept-v16-tracing.md`), dort als Punkt **vor `v1.0.0`**
vermerkt. Owner-Entscheidung per Wizard am 2026-12-19: **„Jetzt brechen“**
— `Counter` und `Gauge` bekommen `attrs ...slog.Attr`, die Konsumenten
werden in derselben Welle migriert.

Faktenbasis: die Referenzaussagen in §B stammen aus Fables Faktennotiz
(Pins matter.js `db91886c…`, connectedhomeip `6170af84…`) und sind wörtlich
übernommen; dazu `NO_FABRIC` (§C, von Fable am Pin gelesen). Die go-fabric-Stellen
sind bei `780e3ac26` gelesen.

## A. Ausgangslage

`contract.Metrics` (`contract/metrics.go:33,35` bei `780e3ac26`) trug keine
Attribute: `Counter(ctx, name, delta)` und `Gauge(ctx, name, value)`. v16
hatte Labels bewusst aufgeschoben — die Aufteilung „pro Fabric, pro Peer,
pro Cluster“ beantworten die Span-Attribute, und der Metrics-ctx trägt den
Span für Exemplare. Offen blieb: Labels später sind ein Bruch zweier
Methoden, eine optionale Zweit-Schnittstelle wäre ein Zwilling. Vor
`v1.0.0` ist ein Bruch frei (Owner 2026-12-04).

Die Aufzeichnungsstellen bei `780e3ac26`: Wrapper `bridge/metrics.go:45,53`,
`controller/metrics.go:43,50`, `node/metrics.go:56`; `im.received`
`bridge/receive.go:750`; `im.sent` `bridge/reply.go:251`,
`bridge/subscribe_report.go:1372`; `mrp.retransmits` `bridge/ackpump.go:449,706`
und der Client-Hook `client/exchange` (`Config.Retransmitted`); `pase.*`
`bridge/commissioning_attempts.go:253,270`; Gauges aus Summen
`bridge/metrics.go:88,99`; Controller `sessions.open` `controller/metrics.go:73`,
auf 0 bei Close `controller/controller.go:1036`; `controller/diagnostics.go:306,351,357,470`;
`aggregator.reassemblies` `node/aggregator.go:1775`. expvar: ein
`expvar.Int` je Name (`node/metrics/expvar/expvar.go:30,49,53`).

## B. Referenzen (Fable, wörtlich aus der Faktennotiz)

- matter.js: no metrics port. `grep -rnwiE "metrics?|gauge|gauges|prometheus|opentelemetry|otel|telemetry" packages/*/src` (excluding standard/clusters/types) yields one hit, a comment: `GeneralDiagnosticsServer.ts:619`. The only counters are `InteractionCounters` (three unlabelled totals, `node/src/node/server/InteractionServer.ts:112-115`), feeding DeviceLoadStatus (`GeneralDiagnosticsServer.ts:625-667`). No labels, no export interface.
- connectedhomeip: `MetricKey` = `const char *` (`src/tracing/metric_keys.h:27`); `MetricEvent` = type (Begin/End/Instant, `metric_event.h:46-56`) + key + one value: undefined/int32/uint32/ChipError (`:66-72`); no attribute field (`:140-143`). 17 keys `metric_keys.h:32-79`; dimensions are folded into the key name (sigma1/sigma1_resume/sigma2/… `:58-73`). No peer or fabric at the use site: `ReliableMessageMgr.cpp:227`, `CHIPDeviceController.cpp:3719`, `OperationalSessionSetup.cpp:613`. Backends: default `LogMetricEvent` → instant trace (`backend.h:69`); JSON `{label, value}` (`json/json_tracing.cpp:302-329`); perfetto (`perfetto/perfetto_tracing.cpp:130-151`); esp32 (`esp32_diagnostics/DiagnosticTracing.cpp:124-148`, `Counter.h:58`); Darwin (`MTRMetricsCollector.mm:242-269`, `:95-97`).
- connectedhomeip `src/lib/core/DataModelTypes.h:69`: `kUndefinedFabricIndex = 0`.
- Neither reference has labels: the shape is the module's own design (no "mirrors" comment applies).

Fables Urteile: (1) Form `attrs ...slog.Attr` mit den `Trace…`-Schlüsseln,
Bruch nur für Implementierer, Port-Doc „nicht behalten, nicht ändern“,
vorberechnete Slices auf heißen Pfaden; (2) nur beschränkte Schlüssel
(`matter.fabric_index`, `matter.session_type`), verboten node_id,
session_id, exchange_id, subscription_id, group_id, endpoint, cluster,
attribute, command; Schlüsselmenge je Name fest, veröffentlicht als
`MetricAttributeKeys(name)`, ein Test prüft die Aufrufe gegen die Tabelle;
(3) Gauges je Label-Satz, Set-Semantik, ein einmal gemeldeter Satz wird beim
Leeren auf 0 gemeldet, keine unlabelled Summe daneben; (4) expvar: `Int`
für Namen ohne Labels, für Namen mit Labels `Int`-Summe plus `expvar.Map`;
(5) jetzt brechen.

## C. Die Form

```go
type Metrics interface {
	Counter(ctx context.Context, name string, delta int64, attrs ...slog.Attr)
	Gauge(ctx context.Context, name string, value int64, attrs ...slog.Attr)
}
func MetricAttributeKeys(name string) []string
```

- Schlüssel sind die `Trace…`-Konstanten: ein Vokabular für Logs, Spans und
  Metriken, gleiche Werttypen (`matter.fabric_index` slog.Int,
  `matter.session_type` slog.String).
- Jeder Aufruf eines Namens trägt genau `MetricAttributeKeys(name)`, in
  dieser Reihenfolge; ein Name ohne Labels trägt keine.
- Implementierungen behalten und ändern `attrs` nicht: das Modul reicht
  geteilte, vorberechnete Slices (`internal/metriclabel`), auf dem
  Empfangspfad ohne Allokation.
- Ein Adapter ohne Labels summiert Zähler über die Sätze; Attribute eines
  Zählers zu ignorieren ist gültig.

Werte: `matter.fabric_index` 1–254, **0** (`datatype.NoFabric`, matter.js
`NO_FABRIC`, `packages/types/src/datatype/FabricIndex.ts:28`; chips
`kUndefinedFabricIndex = 0`, `src/lib/core/DataModelTypes.h:69`) wo die Sitzung keine Fabric
hat oder der Knoten keine auflöst. `matter.session_type` ist `pase`, `case`,
`group` wie an Spans, dazu für Metriken `unsecured` (die Sitzung 0 eines
Handshakes) und `unknown` (eine sichere Sitzung, die der Knoten beim Zählen
nicht mehr beschreibt) — `contract.MetricSession…`.

## D. Die Tabelle

| Name | Labels | Quelle des Werts |
| --- | --- | --- |
| `sessions.open` | fabric_index, session_type | Bridge: `operational.Manager.SessionCounts` (neu: je PASE-Marke und Fabric); Controller: `exchange.Session.FabricIndex` und `AuthMode` (neu) |
| `subscriptions.active` | fabric_index | `subscription.Manager.CountByFabric` (neu, aus `byID`) |
| `im.received`, `im.sent` | fabric_index, session_type | Deskriptor der Sitzung (`Bridge.describeSession`) über die Sitzungs-ID der Nachricht; Sitzung 0 → `unsecured`/0 |
| `mrp.retransmits` | session_type | Bridge: Sitzungs-ID des Retransmits (Tick-Ergebnis, Liveness-Kick); Client: `Config.Retransmitted(s *Session)` (neu) |
| übrige acht | — | — |

Geprüft je Stelle, ob der Wert vorliegt:

| Stelle | Wert vorhanden? | Behandlung |
| --- | --- | --- |
| `bridge/receive.go` `handleIMOpcode` | Sitzungs-ID ja, Fabric/Typ nein | Deskriptor-Lookup nur bei angehängtem Port |
| dieselbe, Gruppen-Header auf dem Unicast-Pfad | Fabric nein (Gruppenschlüssel nicht aufgelöst) | `group`/0, dokumentiert als „keine Fabric aufgelöst“ |
| `bridge/reply.go`, `bridge/subscribe_report.go` | Sitzungs-ID ja | Deskriptor-Lookup |
| `bridge/ackpump.go:449,706` | Sitzungs-ID ja | Deskriptor-Lookup, 0 → `unsecured` |
| Client-Hook `Retransmitted` | nein (`func()`) | geplumbt: `func(s *Session)` |
| Client-Sitzung PASE/CASE | nein (nur `FabricIndex`, 0 für PASE — Konvention) | geplumbt: `SecureSessionConfig.AuthMode`, an allen fünf Handshake-Stellen gesetzt |
| `sessions.open` Bridge | nur Gesamtzahl (`Active()`) | geplumbt: `SessionCounts()` |
| `subscriptions.active` | nur Gesamtzahl | geplumbt: `CountByFabric()` |
| Sitzung zwischen Nachricht und Zählung geschlossen | Deskriptor fehlt | `unknown`/0 |

Kein Label wurde mangels Wert gestrichen.

## E. Gauges

`internal/metriclabel.Gauge` führt je Gauge die gemeldeten Sätze. `Set`
liest den Schnappschuss unter der eigenen Sperre, meldet jeden Satz mit
seinem Stand und jeden vorher gemeldeten, nun fehlenden Satz einmal mit 0;
so überholt kein älterer Schnappschuss einen neueren. `Zero` meldet alle
offenen Sätze mit 0. Aufrufer: `Bridge.recordSessionsOpen` (nach Aufbau,
nach AddNOC-Adoption — die Sitzung wandert von Fabric 0 auf ihre Fabric —
und nach Close), `Bridge.recordSubscriptionsActive`, `Bridge.Stop`
(`zeroGauges`), `Controller.gaugeSessions`, `Controller.Close`.

`sessions.open` zählt nun Sitzungen mit Schlüsselmaterial
(`SessionTableOccupancy.Live`); eine nur reservierte ID (Stake) hat weder Typ
noch Fabric und zählt nicht mehr (vorher zählte `Active()` alle Einträge).

## F. expvar

Namen ohne Labels: ein `expvar.Int` wie bisher. Namen mit Labels: die
`Int`-Summe unter `prefix+name` (Zähler addieren; bei Gauges hält der
Adapter die Summe der aktuellen Stände) und eine `expvar.Map` unter
`prefix+name+".by"` (`expvarmetrics.BySuffix`), Schlüssel kanonisch
`matter.fabric_index=1,matter.session_type=case` in der Reihenfolge von
`MetricAttributeKeys`. `New` veröffentlicht die Maps leer. `/debug/vars`
eines Namens ohne Labels bleibt unverändert.

## G. Besser als andere, besser als vorher, der richtige Schnitt

**Besser als die Vergleichsziele?** matter.js hat keinen Metrik-Port, nur
drei unlabelled Zähler für DeviceLoadStatus; chip faltet Dimensionen in den
Schlüsselnamen und kennt am Aufrufort weder Peer noch Fabric (§B). Hier: ein
Port mit Labels aus einer festen, beschränkten Menge, die mit Spans und Logs
ein Vokabular teilt — ein Dashboard filtert Metriken und Traces mit
demselben Schlüssel. Kein Matter-Verhalten betroffen, daher kein Eintrag im
*Ahead*-Register und kein `by_design`-Kandidat.

**Besser als vorher?** Vorher: `sessions.open` eine Zahl, die reservierte
IDs mitzählte; keine Aufteilung nach Fabric ohne Logauswertung. Nachher: je
Fabric und Sitzungstyp, mit sauberem 0 beim Leeren; die Summe von
`im.received`/`im.sent` über die Sätze bleibt DeviceLoadStatus' Summe
(Test). Kosten ohne Port: eine Nil-Prüfung wie bisher (der Deskriptor-Lookup
läuft nur mit Port).

**Der richtige Schnitt?** Das Modul kennt die Matter-Dimensionen und deren
Schranken, der Host Export und Aggregation. `MetricAttributeKeys` macht die
Tabelle zum Vertrag, den ein Adapter vorab lesen kann (Prometheus-Label-
Namen, OTel-Instrumente). `contract/` importiert weiter nur stdlib und
`datatype`; `go.mod` unverändert. Konsumenten: go-fabric-server
(`protocol.Metrics` spiegelt die alte Signatur; `expvarmetrics` erfüllt sie
nicht mehr) und Test-Fakes in go-fabric-ui und go-fabric-server migrieren
in derselben Welle; openccu-loom und go-ha2fabric ohne Treffer.

## H. Entscheidungen

### (a) Owner (Wizard)

| # | Frage | Optionen | Wahl | Datum |
| --- | --- | --- | --- | --- |
| W1 | `contract.Metrics` jetzt brechen? | jetzt brechen (`attrs ...slog.Attr`) · später · nie | **Jetzt brechen (empfohlen)** | 2026-12-19 |

### (b) Angenommene Entscheidungen

| # | Frage | Optionen | Wahl | Grund | Umkehr |
| --- | --- | --- | --- | --- | --- |
| D1 | Signatur | `attrs ...slog.Attr` · eigener `contract.Label` · Map | `attrs ...slog.Attr`, nicht behalten/ändern | eine Form mit Spans und Logs (v16 B4); variadisch kostet ohne Labels nichts | Bruch beider Methoden |
| D2 | Welche Schlüssel | beschränkte · beliebige Span-Schlüssel | nur `matter.fabric_index`, `matter.session_type`; `MetricAttributeKeys(name)` | Kardinalität ≤ 255 × 5; unbeschränkte Splits beantworten Spans | additiv (neuer Schlüssel je Name ist ein Bruch für Dashboards) |
| D3 | Tabelle | Fables Vorschlag · erweitert | Fables Vorschlag; `mrp.retransmits` ohne Fabric | jede Stelle geprüft (§D), kein Label gestrichen | Tabelle ändern |
| D4 | Gauges | ±1-Deltas · Set je Satz | Set je Satz, 0 beim Leeren, keine Summe daneben | Set-Semantik überlebt verlorene Aufrufe; Summe wäre ein Doppelzählen im Adapter | intern |
| D5 | expvar | Labels verwerfen · `Int`+`Map` | `Int`-Summe + `Map` unter `.by` | Summe bleibt für bestehende Dashboards; Map zeigt die Sätze | Suffix umbenennen |
| D6 | Implementierer | — | `fabrictest.Metrics` (je Satz, `CountOf`/`GaugeOf`/`GaugeSets`/`CheckAttributeKeys`), expvar, Test-Fakes in `bridge`, `controller`, `node` | Tests prüfen Labels und Schlüsseltreue | API von fabrictest |
| E1 | Bridge-Zählquelle | `Active()` behalten · `SessionCounts()` | `SessionCounter` verlangt `SessionCounts() []operational.SessionCount` | Typ und Fabric je Sitzung liegen nur in der Tabelle | Schnittstelle |
| E2 | Werte ohne Typ | Label weglassen · eigene Werte | `unsecured`, `unknown` (`contract.MetricSession…`) | jeder Aufruf trägt den vollen Satz; Werte sind eine feste, dokumentierte Menge | Werte umbenennen |
| E3 | Reihenfolge der Schlüssel | je Name · einheitlich | einheitlich fabric_index, session_type | Fables Tabelle hatte `sessions.open` umgekehrt; eine Reihenfolge ist einfacher für Adapter | Tabelle |
| E4 | kanonischer Schlüssel | Kurzform `fabric_index=1` · voller Schlüssel | voller Schlüssel `matter.fabric_index=1` | dasselbe Vokabular wie Spans und Logs | expvar-Keys |
| E5 | Client-Sitzungstyp | aus `FabricIndex==0` ableiten · Feld | `SecureSessionConfig.AuthMode`, `Session.AuthMode()` | Ableiten wäre eine Konvention (globale Regel) | additiv |
| E6 | Client-Retransmit-Hook | `func()` · `func(*Session)` | `func(s *Session)` (Bruch `client/exchange.Config`) | der Typ liegt nur an der Sitzung | Bruch |
| E7 | AddNOC-Adoption | Gauge nicht neu setzen · neu setzen | neu setzen | sonst bliebe `(0, pase)` stehen, `(n, pase)` fehlte | intern |
| E8 | Stop der Bridge | über Session-Close · explizit | explizit `zeroGauges` in `Bridge.Stop` | Subscriptions haben beim Stop keinen eigenen Close-Weg zum Gauge | intern |
| E9 | Ort der Buchführung | je Paket · gemeinsam | `internal/metriclabel` (Schicht model-and-protocol, ohne `client/` — ADR 0032) | Bridge und Controller teilen eine Regel; die Bridge erreicht keine Client-Maschinerie | intern |
| E10 | fabric_index am Controller | weglassen · eigene Fabric der Sitzung | eigene Fabric-Index der Sitzung (`Session.FabricIndex`) | gleicher Name ⇒ gleiche Schlüssel in Bridge und Controller; beschränkt und sinnvoll bei mehreren Fabrics | Tabelle |
| E11 | Gruppen-Header auf dem Unicast-Pfad | Fabric auflösen · 0 | `group`/0 | Gruppenschlüssel liegt dort nicht vor; der Pfad verwirft die Nachricht ohnehin; 0 ist dokumentiert als „keine aufgelöst“ | Plumbing |
| E12 | Abos je Fabric | `perFabric` (Quota) lesen · aus `byID` zählen | aus `byID` (`CountByFabric`) | dieselbe Quelle wie `Active()` | intern |
| E13 | Lookup-Kosten | immer · nur mit Port | nur mit Port | ohne Port bleibt es die Nil-Prüfung | intern |
| E14 | Gezählte Sitzungen | alle Einträge · mit Schlüsselmaterial | mit Schlüsselmaterial (wie `Occupancy.Live`) | ein Stake ist keine Sitzung und hat weder Typ noch Fabric | Semantik |
| E15 | Kanonischer Schlüssel ohne Allokation | je Aufruf bauen · Cache per Slice-Inhalt · Register je vorberechnetem Satz | Register: `metriclabel.Key` schlägt den Schlüssel über die Adresse des ersten Attributs und die Länge nach; nur die vom Paket gebauten Sätze sind eingetragen, sie werden nie freigegeben, die Adresse also nie wiederverwendet; jeder andere Satz wird gebaut | `im.*` je Nachricht ohne Allokation im expvar-Adapter und in der Gauge-Buchführung (Test `AllocsPerRun`); kein `unsafe` — ein Vergleich von Zeigern, der Port darf die Slices ohnehin nicht ändern | intern |
| E16 | Sperre des expvar-Adapters | je `Metrics` · je Präfix | je Präfix (prozessweites Register), Summe und Map unter einer Sperre | zwei `New` desselben Präfixes teilen die Variablen; nur eine gemeinsame Sperre hält die Summe gleich der Map (Test) | intern |
| E17 | Port-Tausch mitten im Lauf | verbieten · dokumentieren · alten Port nullen | alten Port nullen, neuen sofort mit den aktuellen Ständen versorgen; die Gauge-Buchführung kennt den Port (`metriclabel.Port`, Identität per Zeiger, da Host-Implementierungen nicht vergleichbar sein müssen) | ein abgehängter Port bliebe sonst auf seinen letzten Ständen; der Controller hat keinen Tausch-Seam, sein Port ist ab `New` fest | intern; Doku an `AttachMetrics` |
| E18 | `Check` | nur Schlüssel · Schlüssel, Werttyp, Wertebereich | alles: `fabric_index` slog.Int (KindInt64) 0–254, `session_type` slog.String aus `MetricSession…` | der Vertrag verspricht Typen und Werte; `fabrictest.CheckAttributeKeys` folgt | Testhelfer |
| E19 | `Stop` ohne Lauf | Gauges unberührt · nullen | nullen wie am Ende eines Laufs | symmetrisch; die Buchführung ist ohne gemeldete Sätze ein No-op | intern |
| E20 | Abos nach `Stop` (zur Wiederaufnahme behalten) | zählen · nicht zählen | nicht gezählt: `CountByFabric` liest `byID`, das nach `Stop` leer ist (gemessen: `Subscriptions().Active() == 0` nach `Stop` mit lebendem Abo, Test `TestMetricsAttributeSetsOfTwoFabrics`), ein später Close-Hook meldet also keinen Stand über 0 | keine Änderung nötig; der Test hält es | — |

Kosten der Umkehr vor `v1.0.0`: ein weiterer Bruch, angekündigt im
CHANGELOG; nach `v1.0.0` das Deprecation-Fenster.
