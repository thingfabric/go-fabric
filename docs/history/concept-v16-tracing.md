# Konzept v16 — Tracing-Erweiterungspunkt (#812)

Stand 2026-12-18, Basis `1f6a292e7` (nach #811/#821, unreleased).
Owner-Auftrag (Wizard 2026-12-18, Issue #812): ein Span-Port in `contract/`,
nur Standardbibliothek, keine neue Abhängigkeit; ein Host adaptiert
OpenTelemetry auf seiner Seite. Nur Beobachtung: kein Hook ändert
IM-Semantik.

Faktenbasis: dieses Dokument (Fable). go-fabric gelesen bei `1f6a292e7`,
matter.js bei `db91886c` (der Pin aus `parity/schema.json`). Jede Zeile mit
`file:line` ist gelesen; was nicht gelesen ist, steht als **ungeprüft** da.
Aussagen über OpenTelemetrys Go-API stammen aus Modellwissen, nicht aus
einem gelesenen Quelltext, und sind so markiert (**OTel, aus Wissen**).

## A. Ausgangslage

| Was | Stand | Beleg |
| --- | --- | --- |
| Tracing-Seam | keine | Issue (Inventar bei `c426a1003`); `contract/metrics.go:8-12` nennt OpenTelemetry nur als möglichen Metrics-Adapter |
| Metriken | `contract.Metrics`: `Counter`/`Gauge(ctx, name, …)`, 13 Namen, ohne Attribute | `contract/metrics.go:31-36`, `:14-17` („A name carries no attributes in this release“), `:91-98` |
| Metrics-ctx | Request-ctx ohne Abbruch, sonst Laufwerte — „which an exemplar or a trace link reads“ | `contract/metrics.go:25-30`, `bridge/metrics.go:43-47` |
| Port-Verdrahtung | `node.Config.Metrics` → `Bridge.AttachMetrics` (atomarer Zeiger, nil = aus); `controller.Config.Metrics` | `node/config.go:292-295`, `node/node.go:516`, `bridge/metrics.go:28-37`, `controller/controller.go:329-334` |
| Host-Werte auf dem ctx | `HandlerContext`, einmal von `New`, nur Werte zählen | `node/config.go:312-333`, `controller/controller.go:335-348`, `bridge/bridge.go:499-512`, `node/node.go:389` |
| Host-Eintritt | `hostcall.Enter`: Abbruch gestrippt, jeder `ModuleRequestKey`-Schlüssel maskiert, Host-Werte bleiben | `internal/hostcall/hostcall.go:16-20`, `:45-48`, `:64-75`, `:83` |
| IM-Eingang Gerät | `handleIMOpcode(ctx, …)`: Gate, Decode, vier Dispatch-Arme; Subject kommt danach auf den ctx | `bridge/receive.go:748-838` (Decode ab `:791`), `bridge/receive_dispatch.go:268`, `:625`, `:826`, `:847` |
| Cluster-Aufruf | `srv.MatterInvoke(ctx, …)` und `srv.MatterWrite(ctx, …)`; der Invoke ist schon gestoppt (`pairsignal.BeginHandler`) | `endpoint/dispatcher.go:1541-1543`, `:1645` |
| Handshake Gerät | läuft ohne Datagramm-ctx unter `runValues()`; Zustand je `HandshakeKey` über mehrere Datagramme | `bridge/receive.go:353-354`, `bridge/securechannel.go:366`, `:614`, `:946`, `bridge/securechannel_router.go:67`, `:202`, `:346`, `:512` |
| Sends Gerät | ohne ctx (`countRun`), v15 §C hält Wire-Sends ctx-frei | `bridge/reply.go:249-251`, `bridge/ackpump.go:449`, `:706`, `bridge/metrics.go:59-62` |
| Controller | `Pair` → `runPairing`; `Commissioner.Commission`; Schritt-Schleife mit `report(Started/Succeeded/Failed/Skipped)` | `controller/controller.go:1452`, `:1560`, `controller/commissioner/commissioner.go:377`, `controller/commissioner/flow.go:322-376`, `:441-449` |
| Client-Maschinerie | `Read`/`Write`/`Invoke`/`InvokeBatch`/`Subscribe(ctx, …)`; `handshake.PASE`/`CASE(ctx, …)`; `Exchange.Send(ctx, …)` mit `OnSend(retransmission)` | `client/interaction/read.go:64`, `write.go:147`, `invoke.go:171`, `invoke_batch.go:66`, `subscribe.go:191`; `client/handshake/pase.go:79`, `case.go:110`; `client/exchange/exchange.go:507`, `:62-69`, `:662` |
| Vorhandene Beobachtung | Logs mit ctx (`DebugContext`), `diagevent.Ring.Record(ctx, e)`, `pairsignal.Trace` als Modul-Schlüssel, Diagnose-Report je Operation | `bridge/receive.go:770`, `diagevent/ring.go:193`, `internal/pairsignal/origin.go:90-98`, `docs/guides/observability.md:176-194` |
| Log-Schlüssel | eine Tabelle, vom Guard `script/slogkeys` gehalten | `docs/guides/observability.md:66-95` |

**matter.js bei `db91886c`.** Kein Tracing-Port und keine Metrik-Schnittstelle:
`git grep -i opentelemetry` über das Repository und `git grep ActionTracer`
liefern nichts; `git grep -i -w -e tracer -e tracing -- packages` trifft nur
einen Kommentar zu chip-Argumenten (`packages/testing/src/chip/state.ts:640`);
`-w -e metric -e metrics` in `general`, `protocol`, `node` nur einen
Kommentar (`GeneralDiagnosticsServer.ts:619`). Was es hat:

- `Lifetime` — hierarchische, benannte Lebensdauern „for diagnostic
  purposes“, mit `startedAt`, `details` und Unter-Lebensdauern, die es
  „spans“ nennt (`packages/general/src/util/Lifetime.ts:17-24`, `:36-46`,
  `:149`); ein Client-Request tritt einer bei
  (`packages/protocol/src/action/client/ClientInteraction.ts:1255-1257`).
  Sie erscheinen im prozesseigenen Diagnose-Dump; ein Export an einen Host
  ist dort nicht gelesen worden (**ungeprüft**, ob es einen gibt).
- `Logger.destinations` als Senke (`packages/general/src/log/Logger.ts:57-66`)
  und `NodeActivity.begin(description)` mit `elapsed`
  (`packages/node/src/behavior/context/NodeActivity.ts:12-30`).

Ergebnis: modul-eigene API, kein `by_design`-Eintrag, kein Paritätsfall
(Issue). In `docs/reference/software-map.md` eine Zeile „none at pin“ mit
den Suchmustern oben.

## B. Regeln

**T1 — Nur Beobachtung.** Mit Tracer und ohne sind Wire-Bytes, Statuscodes,
Reihenfolge und Zustand identisch. Ein Tracer bekommt nie einen Rückgabewert,
den das Modul auswertet, außer dem ctx (T2) und `Recording()`.

**T2 — Ein Tracer kann dem ctx nur Werte hinzufügen.** Vom ctx, den
`StartSpan` zurückgibt, zählen nur die Werte (wie bei `HandlerContext`):
Abbruch und Deadline bleiben die des Moduls (Invariante I, v15 §B). Ein
Modul-Schlüssel (`ModuleRequestKey`) wird immer aus dem ctx des Moduls
beantwortet, nie aus dem des Hosts; ein Wert, den der Host-ctx nicht kennt,
fällt auf den Modul-ctx zurück. Ein Tracer, der `context.Background()`,
einen abgebrochenen ctx oder nil zurückgibt, ändert damit nichts — das
Subject einer ACL-Prüfung (`bridge/receive_dispatch.go:826`) kann er weder
entfernen noch überdecken.

**T3 — Der Span ist ein Wert des Hosts.** Das Modul hat keinen
Span-Schlüssel. Der Adapter legt seinen Span unter seinem eigenen Schlüssel
auf den ctx; das Modul reicht diesen ctx weiter. Folge: der Span übersteht
`hostcall.Enter` und die Maske (er ist keine Autorität, K1 bleibt
unberührt), jeder Host-Callback der Welle #811 bekommt ihn ohne Zutun, und
jedes `logger.…Context(ctx, …)` des Moduls ist trace-korreliert, sobald der
slog-Handler des Hosts den ctx liest.

**T4 — Injiziert, nicht vom ctx gelesen.** Der Tracer kommt wie Logger,
Clock und Metrics über Config/`Attach…` in die Komponente (ADR 0026
Prinzip 9 für Logger), nicht über einen Modul-Schlüssel.

**T5 — Aus ist kostenlos.** Ohne Tracer: ein Nil-Vergleich je Span-Stelle,
keine Allokation, kein ctx-Wrapper. Attribute werden nur hinter
`if sp.Recording()` gebaut. Ein Alloc-Test hält das.

**T6 — Keine Geheimnisse, keine Nutzdaten, keine Adressen.** Attribute sind
Skalare aus einer festen Schlüsselmenge; nie Passcode, Schlüssel,
Attributwerte, Kommandofelder, Peer-Adressen. Der Test-Recorder lehnt jeden
anderen Schlüssel ab.

**T7 — Nichts auf dem Draht.** Matter hat kein Feld für Trace-Kontext; das
Modul erfindet keines. Controller- und Geräte-Spans einer Interaktion
verbindet ein Backend über `matter.exchange_id` und `matter.session_id`.

## C. Der Schnitt

| | | Grund |
| --- | --- | --- |
| `contract.Tracer`, `Span`, `SpanStart`, `SpanKind`, Span-Namen, Attribut-Schlüssel | drin | der Port |
| `node.Config.Tracer`, `controller.Config.Tracer`, `Bridge.AttachTracer`, Client-Stack-Configs | drin | ein Weg wie Metrics |
| IM-Requests Gerät und Controller, Cluster-Aufruf (Invoke, Write), Subscription-Report, PASE/CASE beider Rollen, Commissioning-Schritte, `Pair`, MRP-Send des Client-Stacks | drin | Issue-Scope |
| stdlib-Referenzadapter `node/tracing/logtrace` (Spans als slog-Records mit Dauer) | drin | wie `node/metrics/expvar`: beweist den Port ohne Abhängigkeit |
| OTel-Adapter | draußen (Host); ein Ausschnitt in `docs/guides/observability.md` | Owner-Entscheidung im Issue |
| Span je gelesenem Attribut | draußen | ein Wildcard-Read sind Tausende Pfade; der Read-Span zählt sie |
| MRP-Send-Span auf der Geräteseite | draußen | der Send-Seam trägt keinen ctx (v15 §C); ein Wurzel-Span je Datagramm ist Rauschen. `mrp.retransmits` bleibt Metrik |
| Timed-Request als eigener Span | draußen | eine Nachricht (`bridge/receive.go:835`, ohne ctx); `matter.im.timed=true` am folgenden Write/Invoke |
| BDX, OTA, mDNS, BLE, Reassembly | draußen | nicht im Issue; additiv später |
| Labels an `contract.Metrics` | draußen, §F | |
| Spiegeln von `diagevent`/`pairsignal` in Span-Events | draußen | `Ring.Record(ctx, e)` trägt den Span-ctx (T3); der Host hängt das Ereignis in drei Zeilen an seinen Span |

**Verhältnis zum Diagnose-Recorder.** Zwei Werkzeuge, ein Vokabular:

| | Recorder (`diagreport`, `internal/diagrecord`, `pairsignal`) | Tracer |
| --- | --- | --- |
| Zweck | Post-mortem einer Operation, klassifiziert, redigiert, gespeichert | laufende, gesampelte Beobachtung im Backend des Hosts |
| Besitzer der Daten | Modul | Host |
| Immer an | ja | nur mit Port |
| Gemeinsam | Schrittnamen des Commissioning (`Step.Name`, `controller/commissioner/progress.go:45-46`, `:75`), Log-Schlüssel | dieselben Namen und Schlüssel |

Der Recorder wird nicht auf den Tracer umgebaut und speist ihn nicht: er
sieht Punkte, ein Span braucht Anfang, Ende und den ctx dazwischen.

## D. Formen

```go
// contract/tracing.go — importiert context, log/slog
type Tracer interface {
	// StartSpan beginnt einen Span als Kind dessen, was ctx trägt, und gibt
	// einen ctx zurück, der ihn trägt. Nur dessen Werte zählen (T2).
	// Darf nicht blockieren; nebenläufig aufrufbar.
	StartSpan(ctx context.Context, name string, start SpanStart) (context.Context, Span)
}

type SpanStart struct {
	Kind  SpanKind          // SpanInternal (Nullwert), SpanServer, SpanClient
	Links []context.Context // Kontexte, deren Span Ursache, nicht Elternteil ist
}

type Span interface {
	// Recording: false erlaubt dem Modul, Attribute nicht zu bauen.
	Recording() bool
	SetAttributes(attrs ...slog.Attr)
	AddEvent(name string, attrs ...slog.Attr)
	// Fail markiert den Span als fehlgeschlagen; err ist der Fehlerwert
	// des Moduls (errors.As-fähig), nie nil.
	Fail(err error)
	// End genau einmal; darf auf einer anderen Goroutine laufen als
	// StartSpan (Handshake über mehrere Datagramme).
	End()
}

const SpanIMInvoke = "matter.im.invoke" // … je Zeile aus §E
func SpanNames() []string
const TraceFabricIndex = "matter.fabric_index" // … je Schlüssel aus §E
func TraceAttrKeys() []string
```

- **Attribute sind `slog.Attr`.** Stdlib, typisiert (`slog.Kind`), dieselbe
  Form wie die Logs; die Schlüssel sind die Kernschlüssel der
  slogkeys-Tabelle mit Präfix `matter.`. Ein Adapter übersetzt generisch
  nach `Kind`, ohne Feld-für-Feld-Mapping.
- **Konfiguration.** `node.Config.Tracer` (Alias `node.Tracer`),
  `controller.Config.Tracer`, `Bridge.AttachTracer(contract.Tracer)`
  („silent“ in der Port-Liste von `bridge/bridge.go`, wie `AttachMetrics`,
  `:241`); `node` reicht ihn an Bridge, Dispatcher und jeden Client-Stack
  (`node/client.go:133`), der Controller an seine. nil = aus.
- **`internal/tracing`.** `Port` (Nullwert = aus) mit
  `Start(ctx, name, kind, links…) (context.Context, Span)`: ohne Tracer
  `ctx` unverändert und der Null-`Span` (konkreter Typ, Methoden prüfen
  nil — keine Interface-Allokation); mit Tracer der Aufruf und der
  Werte-ctx nach T2:

  ```go
  type valuesCtx struct{ context.Context; host context.Context } // eingebettet: der ctx des Moduls
  func (c valuesCtx) Value(k any) any {
  	if _, module := k.(hostcall.RequestKey); !module {
  		if v := c.host.Value(k); v != nil { return v }
  	}
  	return c.Context.Value(k)
  }
  ```

- **Zusammenspiel mit `hostcall`.** (1) Der Span ist Host-Wert: `Enter`
  lässt ihn durch — ein `Set` aus einem Observer heraus und aufgeschobene
  Arbeit (A15: Timer, Async-Queue) erscheinen als Kinder des auslösenden
  Requests, auch nach dessen Ende (**OTel, aus Wissen:** ein Kind darf nach
  dem Ende des Elternteils beginnen). (2) `Enter` erkennt „schon
  eingetreten“ am Typ und `NoRequest` an der Identität
  (`internal/hostcall/hostcall.go:68-73`, `norequest.go:64`); ein
  `valuesCtx` darüber verdeckt beides. Deshalb: kein Span beginnt auf einem
  bloßen `NoRequest`-ctx oder direkt auf einem eingetretenen ctx, bevor U0
  `Enter` und `isBareNoRequest` den Wrapper durchschauen lässt (Test in U0,
  Fable liest ihn).
- **Der ctx, den der Tracer bekommt,** ist der des Moduls an der Stelle,
  mit Abbruch (Invariante I erlaubt die Richtung Modul → Host) und mit den
  Modul-Werten, die dort schon liegen. Er darf lesen, nie warten.
- **Links.** `SpanStart.Links` trägt Kontexte; der Adapter liest daraus
  seinen Span. Erste Nutzung: der Subscription-Report verlinkt die
  Änderungen, die ihn auslösten (v15 §D „ein Trace-Link ist Sache von
  #812“): die Dirty-Markierung behält, nur bei gesetztem Tracer, je
  Subscription höchstens 8 `hostcall.Enter`-Kontexte seit dem letzten
  Report.
- **OTel-Adapter (aus Wissen, nicht kompiliert):** `StartSpan` →
  `tracer.Start(ctx, name, trace.WithSpanKind(…), trace.WithLinks(trace.LinkFromContext(l))…)`;
  `Recording` → `IsRecording`; `SetAttributes`/`AddEvent` → eine Schleife
  `slog.Attr` → `attribute.KeyValue`; `Fail` → `RecordError` +
  `SetStatus(codes.Error, …)`; `End` → `End`. Rund 40 Zeilen; der ctx mit
  Span ist OTels eigener (`trace.ContextWithSpan`), also sehen ihn alle
  OTel-instrumentierten Bibliotheken des Hosts.

## E. Wo Spans beginnen

Gemeinsame Attribute, sobald bekannt: `matter.session_id`,
`matter.exchange_id`, `matter.session_type` (`pase`/`case`/`group`),
`matter.fabric_index`, `matter.node_id` (Peer). Fehler-Regel: **Server-Span**
`Fail` nur, wenn der Knoten nicht dienen konnte (Sendefehler, Status
`Failure`/`Busy`/`ResourceExhausted`, Panik, ausbleibende Antwort des
Peers); ein Status, der dem Anfragenden gilt (`UnsupportedAccess`,
`ConstraintError`, `InvalidAction` …), ist nur `matter.status`.
**Client-Span** `Fail` bei jedem Fehler, den der Aufrufer zurückbekommt.
**Handshake** `Fail` bei jedem nicht etablierten Handshake.

| Span | Kind | Beginn → Ende | Attribute (`matter.`…) | Fehler |
| --- | --- | --- | --- | --- |
| `matter.im.read` | Server | `bridge/receive.go:791` vor dem Decode → Rückkehr des Arms `:799` | `paths`, `attribute_reports`, `event_reports`, `chunks`, `fabric_filtered`, `status` | Server-Regel; Decode-Fehler = `status` InvalidAction |
| `matter.im.write` | Server | `:791` → `:810`; Gruppen-Write `bridge/group_messaging.go:247-257` | `paths`, `timed`, `suppress_response`, `group_id`, `status` | Server-Regel |
| `matter.im.invoke` | Server | `:791` → `:821` (`HandleInvokeRequest` `bridge/receive_dispatch.go:847`); Gruppen-Invoke `group_messaging.go:236` | `paths`, `timed`, `suppress_response`, `group_id`, `status` | Server-Regel |
| `matter.im.subscribe` | Server | `:791` → `:828` (`bridge/subscribe.go:323`), samt Priming-Report | `subscription_id`, `paths`, `event_paths`, `min_interval`, `max_interval`, `status` | Server-Regel |
| `matter.im.report` | Client | `bridge/subscribe.go:255` → Rückkehr; ctx der Subscription; Links auf die Änderungen | `subscription_id`, `attribute_reports`, `event_reports`, `chunks` | unbestätigter Report, Sendefehler |
| `matter.cluster.invoke` | Internal | um `srv.MatterInvoke`, `endpoint/dispatcher.go:1541-1543` | `endpoint`, `cluster`, `command`, `status` | Handler-Fehler ohne IM-Status, `Failure` |
| `matter.cluster.write` | Internal | um `srv.MatterWrite`, `endpoint/dispatcher.go:1645` | `endpoint`, `cluster`, `attribute`, `status` | wie oben |
| `matter.pase` | Server | Claim `bridge/securechannel_router.go:67` → etabliert (`bridge/handlers.go:561`) oder Fehlversuch (`bridge/securechannel.go:946`) / Freigabe (`securechannel_router.go:142`) | Events `pbkdf_param_request`, `pake1`, `pake3` | Handshake-Regel |
| `matter.case` | Server | `securechannel_router.go:202` → `:346` oder `:512`; bei Stop `:534` | `resumed`, `fabric_index`, `node_id`; Events `sigma1`, `sigma2`, `sigma3` | Handshake-Regel |
| `matter.pase` | Client | `client/handshake/pase.go:79` → Rückkehr | — | Handshake-Regel |
| `matter.case` | Client | `client/handshake/case.go:110` → Rückkehr | `resumed`, `fabric_index`, `node_id` | Handshake-Regel |
| `matter.im.read` / `write` / `invoke` / `subscribe` | Client | `client/interaction/read.go:64`, `write.go:147`, `invoke.go:171` und `invoke_batch.go:66`, `subscribe.go:191` → Rückkehr | wie Server-Seite, dazu `endpoint`/`cluster`/`command` bei genau einem Pfad | Client-Regel; `StatusError` setzt `status` |
| `matter.im.report` | Server | `client/interaction/handler.go:101` → Rückkehr | `subscription_id`, `attribute_reports`, `event_reports` | Server-Regel |
| `matter.im.invoke` (bediente Requests des Controllers) | Server | `client/interaction/server.go:191` → Rückkehr | wie Geräteseite | Server-Regel |
| `matter.mrp.send` | Client | `client/exchange/exchange.go:507` → Ack oder Aufgabe (`:662`); nur zuverlässige Sends | `message_counter`, `retransmissions`; Event `retransmit` aus `OnSend` (`:62-69`) | kein Ack im MRP-Budget |
| `matter.controller.pair` | Internal | `controller/controller.go:1560` → Rückkehr | `discovery` (Transport), `node_id` nach Erfolg | Client-Regel |
| `matter.commissioning` | Internal | `controller/commissioner/commissioner.go:377` → Rückkehr | `fabric_index`, `node_id` | Client-Regel |
| `matter.commissioning.step` | Internal | je Schritt `controller/commissioner/flow.go:322-376` (Beginn bei `report(Started)` `:324`) | `step` („n.sub“), `name` (matter.js-Name), `result` (`succeeded`/`skipped`/`failed`) | `StepFailed`, auch der behebbare (`:354-357`) |

Hinweise für die Einheiten:

- Die Handshake-Spans der Geräteseite leben im Handshake-Zustand, zusammen
  mit ihrem ctx; Logs und `diagevent`-Einträge des Handshakes laufen unter
  diesem ctx statt unter `runValues()` (`bridge/securechannel.go:614`).
  Jeder Pfad, der den Zustand beendet (Ablauf, Verdrängung, Stop), beendet
  den Span.
- Subject und Fabric stehen erst nach der Auflösung fest
  (`receive_dispatch.go:268`, `:625`, `:826`): `SetAttributes` dort.
- **Ungeprüft:** ob ein gechunkter Read/Invoke den Handler bis zum letzten
  Chunk hält (`bridge/receive_dispatch.go:359`, `:437`,
  `bridge/subscribe_report.go:1291` warten auf einem Kanal) oder ein
  späteres Datagramm fortsetzt. Im zweiten Fall endet der Span mit dem
  letzten bestätigten Chunk, gehalten im Chunk-Zustand; U1 liest und
  entscheidet nach dieser Regel.
- **Ungeprüft:** `client/interaction/probe.go:54` (`Probe`) — eigener Span
  nur, wenn es nicht ohnehin durch `Read` läuft.

## F. Labels an `contract.Metrics` — nicht in diesem Schnitt

> Umgesetzt mit #824: [Konzept v17](concept-v17-metric-labels.md) (Owner-Wizard 2026-12-19, „Jetzt brechen“).

Empfehlung: **`contract.Metrics` bleibt, wie es ist.** Gründe:

1. Die Frage nach „pro Fabric, pro Peer, pro Cluster“ beantworten nach
   diesem Schnitt die Span-Attribute; ein Tracing-Backend leitet Raten und
   Dauern daraus ab (**OTel, aus Wissen**).
2. Der Metrics-ctx (#811 A10) trägt nach T3 den Span: Exemplare und
   Trace-Link gehen ohne Signaturänderung.
3. Labels sind keine Formfrage, sondern je Name eine
   Kardinalitätsentscheidung (Fabric ≤ 254, Peer unbeschränkt) und für
   Gauges Buchführung im Modul (`sessions.open` je Fabric heißt: das Modul
   rechnet je Fabric). Das ist ein eigenes Konzept.
4. Der stdlib-Adapter (`expvar.Int` je Name) kann Labels nicht abbilden.

Kosten des Aufschubs: Labels später sind ein Bruch zweier Methoden — eine
optionale Zweit-Schnittstelle wäre ein Zwilling, den die Architekturregel
ausschließt. Deshalb als Punkt **vor `v1.0.0`** vermerkt (Folge-Issue), mit
der Vorgabe: dieselben `slog.Attr` und dieselben Schlüssel wie hier.

## G. Besser als andere, besser als vorher, der richtige Schnitt

**Besser als die Vergleichsziele?** matter.js hat bei `db91886c` keinen
Tracing- und keinen Metrik-Port (§A); seine `Lifetime` ist eine
prozessinterne Diagnose-Hierarchie ohne die hier nötigen Eigenschaften
(Attribute als feste Menge, Fehlerstatus, Export an den Host —
letzteres **ungeprüft**). Voraus und im *Ahead*-Sinn modul-eigen: ein Port,
über den ein Host die Matter-Interaktion in seinen verteilten Trace hängt,
mit Matter-Semantik in den Attributen. Kein Registereintrag, weil kein
Matter-Verhalten betroffen ist. matterjs-server und die chip-Apps sind für
diese Frage nicht verglichen (chip hat ein eigenes Tracing-Backend-Konzept
unter `src/tracing/` — **ungeprüft**, nicht gelesen).

**Besser als vorher?** Vorher: Logs, 13 Zähler, ein Ereignis-Ring, ein
Report je gescheiterter Operation — keine Dauer je Request, keine
Verbindung zur Arbeit des Hosts. Nachher: jeder Request, Handshake und
Commissioning-Schritt ist ein Span; die Host-Callbacks von #811 liegen
ohne Host-Code darunter; Logs sind korreliert. Kosten ohne Tracer: null
(T5). Kein Bruch: alles additiv.

**Der richtige Schnitt?** Das Modul kennt Namen, Grenzen und Attribute
(Matter-Wissen); der Host kennt Sampling, Export, Zeitquelle und das
Trace-Format. Der Span ist Host-Wert, also gibt es keine zweite
Kontext-Mechanik neben #811 und nichts, was `Enter` neu regeln müsste. Das
Modul garantiert T1 und T2, der Host kann IM-Semantik nicht berühren.
`contract/` importiert weiter nur stdlib und `datatype`; `go.mod` bleibt
unverändert. UI und Server: kein Contract-Bruch; go-fabric-server kann
einen OTel-Adapter in einem Folge-Issue bekommen.

## H. Einheiten

Parität: keine — modul-eigene API, nur Beobachtung, keine IM-Änderung. Kein
chip-tool-Fixture-Lauf (Zusammensetzung und FeatureMap unverändert), keine
Schema-Regeneration.

| # | Einheit | Dateien | nach | Tests |
| --- | --- | --- | --- | --- |
| U0 | Port und Kern | `contract/tracing.go` (+ Test, Example), `internal/tracing/` (`Port`, `valuesCtx`, Null-Span), `internal/tracing/tracetest/` (Recorder: lehnt unbekannte Namen und Schlüssel ab, meldet offene Spans), `internal/hostcall/` (Wrapper durchschauen) | — | T2 mit feindlichem Tracer (Background, abgebrochen, nil, eigener Wert unter fremdem Schlüssel); `Enter`-Idempotenz und `NoRequest` durch den Wrapper; Alloc-Test aus = 0; `SpanNames`/`TraceAttrKeys` vollständig. **Fable liest `valuesCtx` und die `hostcall`-Änderung, bevor etwas darauf baut.** |
| U1 | Geräteseite | `bridge/` (neu `bridge/tracing.go` mit `AttachTracer`; `receive.go`, `receive_dispatch.go`, `subscribe*.go`, `group_messaging.go`, `securechannel*.go`, `sc_router.go`, `handlers.go`), `endpoint/dispatcher.go` | U0 | je Span aus §E ein Test mit dem Recorder; **T1:** die Wire-Fixtures eines Read/Write/Invoke/Subscribe byte-gleich mit feindlichem Tracer; jeder Handshake-Endpfad schließt den Span; Report-Links mit Grenze 8; Alloc-Test des Invoke-Pfads ohne Tracer |
| U2 | Client-Maschinerie | `client/exchange/`, `client/handshake/`, `client/interaction/` (Config-Feld `Tracer` je Stack) | U0 | Spans der Client-Zeilen aus §E; `matter.mrp.send` mit Retransmit-Event unter Fake-Clock; Fehler-Regel Client |
| U3 | Controller | `controller/controller.go` (Config, `runPairing`), `controller/commissioner/` | U2 | `matter.controller.pair` → `matter.commissioning` → Schritte in Reihenfolge, Namen gleich `Step.Name`; übersprungener und behebbar gescheiterter Schritt |
| U4 | Fassade und Adapter | `node/config.go`, `node/node.go`, `node/client.go`, neu `node/tracing.go` (Alias), neu `node/tracing/logtrace/`, `examples/` | U1, U2 | Ende-zu-Ende: In-Prozess-Controller invoket einen Fassaden-Knoten, der `OnChanged`-Observer sieht den Span des Recorders im ctx (T3), ein `Set` aus dem Observer liegt darunter; `logtrace`-Ausgabe |
| U5 | Abschluss (Koordinator) | `CHANGELOG.md` (`### Added`), `docs/guides/observability.md` (§Tracing, OTel-Ausschnitt als „nicht kompiliert“ markiert), `docs/reference/software-map.md`, `README.md` (interne Pakete), Snapshots, dieses Konzept nach `docs/history/` | alle | `make ci`, `make ci-net` |

Erwartete Guards: `apidiff-check` (nur Zugänge), `cover-check` (Floor für
`internal/tracing`, `node/tracing/logtrace`), `reachability-check`,
`archcheck`/`principles-check` (`contract/` importiert neu `log/slog` —
stdlib, U0 prüft den Guard), `slogkeys` (neue Log-Schlüssel von `logtrace`),
`docscheck` (Liste der `internal/`-Pakete), `bench-smoke`, `cite-check`
(Zeilenverschiebungen in `bridge/`). Konsumenten: keine Migration; der
Vierer-Grep entfällt, weil kein Bezeichner bricht — im Bericht so nennen.

## I. Entscheidungen

### (a) Kritisch — für den Wizard

**Keine.** Keine neue Abhängigkeit (`go.mod` unverändert, `log/slog` ist
stdlib), kein gelockerter Sicherheitspfad (T2 erzwingt das Gegenteil), kein
Bruch, keine Scope-Grenze geöffnet, kein Widerspruch zu einer früheren
Entscheidung. Kritisch würden erst die verworfenen Alternativen: ein
OTel-Adapter im Repository (neue Abhängigkeit, auch als Nested-Modul — B2)
oder Labels im selben Schnitt (Bruch von `contract.Metrics`, mehr Aufwand
als die Welle — B9). Release und Merge bleiben wie immer Sache des Owners.

### (b) Angenommene Entscheidungen

| # | Frage | Optionen | Wahl | Grund | Umkehr |
| --- | --- | --- | --- | --- | --- |
| B1 | Wem gehört der Span auf dem ctx? | Modul-Schlüssel + `SpanFromContext` · Host-Wert über den zurückgegebenen ctx | Host-Wert | ein Mechanismus mit #811; übersteht `Enter` ohne Sonderregel; OTel-Bibliotheken des Hosts sehen ihn; der Adapter bleibt dünn | Bruch des Ports |
| B2 | OTel-Adapter | im Repository (Nested-Modul) · im Host, Ausschnitt in der Doku | im Host | Issue („a host adapts OpenTelemetry on its side“); jede OTel-Zeile im Repository ist eine Abhängigkeit | additiv, dann Wizard |
| B3 | Werte des Tracer-ctx | ganzer ctx · nur Werte, Modul-Schlüssel nie vom Host | nur Werte (T2) | Invariante I; ein Tracer darf kein Subject entfernen | — (Sicherheitseigenschaft) |
| B4 | Attribut-Typ | `slog.Attr` · eigener `contract.Attr` · typisierte Struct je Span | `slog.Attr` | stdlib, typisiert, eine Form mit den Logs, generischer Adapter | Bruch von `Span` |
| B5 | Attribut-Schlüssel | OTel-artig neu · slogkeys-Kernschlüssel mit `matter.` | slogkeys + Präfix | ein Vokabular für Log und Trace | Umbenennung, Dashboards der Hosts |
| B6 | Tracer in die Komponenten | Modul-Schlüssel auf dem ctx · injiziert | injiziert | ADR 0026 Prinzip 9; kein neuer maskierter Schlüssel | intern |
| B7 | `Recording()` im Port | ohne · mit | mit | gesampelt-aus kostet dann keine Attribut-Allokation; eine Adapterzeile | Bruch von `Span` |
| B8 | Attribute beim Start | in `SpanStart` · nach dem Start hinter `Recording()` | nach dem Start | T5 ohne Guard an jeder Stelle; ein Sampler sieht Name, Kind, Links | additives Feld |
| B9 | Labels an Metrics | jetzt · eigener Schnitt vor v1.0.0 | eigener Schnitt | §F | Bruch zweier Methoden, so oder so |
| B10 | MRP | Span je Exchange · Span je zuverlässigem Send · nur Events | je Send, nur Client-Stack | `Initiate` hat keinen ctx (`client/exchange/manager.go:850`), der Exchange deckt sich mit dem IM-Span; Zeit bis zum Ack und Retransmits sind die MRP-Aussage | additiv |
| B11 | MRP auf der Geräteseite | Wurzel-Spans unter `runValues()` · ctx in die Send-Seams · weglassen | weglassen | v15 §C hält Sends ctx-frei; verwaiste Spans je Datagramm sind Rauschen | additiv |
| B12 | Feinheit unter dem IM-Span | nur Request · + Invoke und Write je Pfad · + Read je Attribut | Invoke und Write je Pfad | dort läuft Host-Code (Sink); Reads sind Massenware | additiv |
| B13 | Fehler eines Server-Spans | jeder Nicht-Success · nur Versagen des Knotens | nur Versagen | ein `UnsupportedAccess` ist korrekter Dienst; sonst färbt jeder Prober das Dashboard rot. Der Status steht immer als Attribut da | Semantik für Hosts |
| B14 | Schrittname | Span-Name je Schritt · ein Name + Attribute | ein Name | feste Namensmenge im Port; Schrittnamen bleiben matter.js' | Umbenennung |
| B15 | Aufgeschobene Arbeit (A15) und der Span des beendeten Requests | ablösen (`Detach` im Port) · behalten | behalten | der Span ist Host-Wert, das Modul kennt seinen Schlüssel nicht; die Kausalität „dieses Off kam von jenem Kommando“ ist die gewünschte Aussage | additive Port-Methode |
| B16 | Report-Links | keine · alle Änderungen · höchstens 8 je Report | höchstens 8, nur mit Tracer | v15 §D verweist hierher; unbegrenzt hielte Kontexte je Dirty-Pfad | Konstante |
| B17 | `diagevent`/`pairsignal` als Span-Events | Modul spiegelt · Host hängt an | Host | der ctx des Ereignisses trägt den Span; keine zweite Instrumentierung | additiv |
| B18 | Referenzadapter | keiner · `node/tracing/logtrace` (stdlib) | `logtrace` | wie `expvar` für Metrics: der Port ist ohne Abhängigkeit benutzbar und in Tests bewiesen | Paket entfernen (Bruch) |
| B19 | Zeitquelle der Spans | `clock.Clock` des Moduls im Port · die des Adapters | Adapter | Zeitstempel gehören dem Trace-Format; Tests messen Struktur, nicht Dauer | additives Feld in `SpanStart` |
| B20 | Kein Trace-Kontext auf dem Draht | Vendor-TLV · nichts | nichts | T7; alles andere ändert Wire-Bytes | — |
| B21 | Wo der T2-Wrapper lebt | `internal/tracing` · `internal/hostcall` | `hostcall.WithHostValues` | `hostcall` besitzt die Masken-Semantik und muss den Wrapper in `Enter`/`isBareNoRequest` durchschauen; kein Importzyklus. Host-ctx wird `WithoutCancel` gewickelt, damit `context.Cause` des Moduls gilt (Fable F1 zu U0) | intern |
| B22 | Ereignisnamen | frei · feste Menge | `contract.SpanEventNames` | T6 wie Namen und Schlüssel; der Recorder prüft sie | additiv |
| B23 | Spans in Host-Adaptern des Moduls (`tracetest`, `logtrace`) | Modul-Schlüssel · Host-Schlüssel mit Ausnahme im Key-Guard | Host-Schlüssel, `hostSideKeys` im Guard, Marker verboten | der Span ist Host-Wert (T3); maskiert verlöre jeder Callback seinen Span | Guard-Liste |
| B24 | Bridge-Felder | Ratchet anheben · Komponente | `observationPorts` (metrics, sessionCount, tracer); Ratchet 77 → 76 | ADR 0005: Zustand in Komponenten statt Feldern | intern |
| B25 | U1 | eine Einheit · U1a (IM) + U1b (Handshakes) | geteilt | disjunkte Dateien, parallel | — |
| B26 | Panik im Tracer | durchreichen (wie Metrics) · in `internal/tracing` auffangen | auffangen, Span verwerfen | T1: ein Handshake-Span hält eine Sperre, eine Panik hätte Stop und den Empfangspfad blockiert (Fable F1 zu U1); ein `defer` nur mit Tracer | intern |
| B27 | Adressen im Fehlertext von `Fail` | Fehler unverändert · Text redigiert, Wert entpackbar | redigiert (`<addr>`), `Unwrap` auf den Modulfehler | T6; `transport/udp/listener.go:409` nennt das Ziel (Fable F3) | intern |
| B28 | Handshake-Spans ohne Tracer | Gate auf „Tracer angehängt" · Router-Zugriff je Schritt | Router-Zugriff je Handshake-Schritt (einmal `r.mu`, keine Allokation) | ein Gate ließe beim Abhängen mitten im Handshake Spans offen (Fable F4 zu U1); kein Verhaltensunterschied | intern |
| B29 | Cluster-Span-Fehler | Server-Regel (Failure/Busy/ResourceExhausted) · nur `FAILURE` und Panik | nur `FAILURE` und Panik | §E-Zeile; Busy ist IM-Ebene | Semantik für Hosts |
| B30 | Report-Links | an jeder Dirty-Markierung · nur am Host-Notify-Pfad | `Manager.OnAttributesChangedLinked` nur aus `reportServerChange` | Commit-Markierungen von Invoke/Write tragen keinen ctx; nichts erfinden | additiv |
| B31 | Bediente Requests des Client-Stacks | nur `matter.im.invoke` · je Opcode | je Opcode (read/write/invoke) | dieselbe Namensmenge wie die Geräteseite | — |
| B32 | `matter.session_type` im Client-Stack | ableiten · weglassen | weglassen | die Client-Session trägt kein Typfeld; Ableiten wäre Raten | additiv |
| B33 | CASE des Peer-Verbindungsprozesses (`client/peer`) | unter dem Span des Aufrufers · Wurzel | Wurzel, dokumentiert | der Prozess wird von allen wartenden Aufrufern geteilt; ein Elternteil wäre willkürlich | additiv (Links) |
| B34 | Schritt-Spans 2.1 und 21.1 | aufnehmen · weglassen | weglassen; 2.2 PASE aufgenommen | 2.1/21.1 laufen außerhalb von `Commission`; 2.2 setzt den Client-PASE unter seinen Schritt | additiv |
| B35 | Gescheiterter Schritt ohne Fehlerwert | Fehler erfinden · `result=failed` ohne `Fail` | ohne `Fail` | `Fail(nil)` ist verboten, ein erfundener Fehler ist Raten | intern |
| B36 | Commissioner an den Tracer | neues `commissioner.Context`-Feld · über den Exchange-Manager (`exchangeseam`) | Exchange-Manager | ein Verdrahtungspunkt je Stack (`exchange.Config.Tracer`), kein neues öffentliches Feld; BLE über `ble.DialOptions.Tracer` | additiv |
