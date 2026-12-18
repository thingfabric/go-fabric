# Konzept v15 — Host-Callbacks tragen einen Kontext (#811)

Stand 2026-12-18, Basis `42323836a` (nach #810/#813 und #814/#816, unreleased).
Owner-Auftrag (Wizard 2026-12-18): eigene Welle, ein Bruch in einem Release,
die vier Konsumenten und go-hamapping in derselben Welle migriert, kein
Deprecation-Fenster vor v1.0.0.

Faktenbasis: Fable-Plan vom 2026-12-18 (matter.js `db91886c`, der Pin aus
`parity/schema.json`), Inventar per AST-Skript über alle öffentlichen Pakete
und Einordnung durch Sonnet (eine Karte, keine Zitatquelle; jede tragende
Zeile ist im Plan nachgelesen).

## A. Ausgangslage

`node.Config.HandlerContext` und `controller.Config.HandlerContext` (#810,
#814) legen Host-Werte (Surface, Trace, Request-ID) auf den Kontext jedes
bedienten Requests. Ankommen tun sie beim Host nicht: 1251 exportierte
Signaturen ohne `context.Context`, davon nach Einordnung

| Klasse | Anzahl | Beispiel |
| --- | --- | --- |
| B — Aufruf in Host-Code (Observer, Notifier, Sink, Port) | 621 | generiertes `OnChanged(fn func(state, change))` (266, eine Vorlage), `node.Observers`, `contract.ChangeNotifier`, `WiFiReporter`, `OTAUpdateManager`, Controller-Observer |
| A — Host-Einstieg mit Folgewirkung | 65 + generiert `Set`/`MarkChanged`/`Record<Event>` | `AddDetection`, `SetSensorFault`, Thermostat-Setter; Folgearbeit läuft heute unter `context.Background()` (z. B. `cluster/thermo/thermostat_server.go:743`) |
| B-int — Modul-interne Seams | 257 | Transport-Send, IM-Gates, Handshake-Provider |
| C — ausgenommen | 308 | Accessoren, Decoder, `Close` |

Dazu die Lücke aus #816: der Client-Stack von node (`node/client.go:130`)
entsteht in `New`, vor dem Hook-Aufruf in `bridge.Start`, und bekommt die
Hook-Werte nicht.

## B. Die Regel

**Regel R.** Jeder Aufruf aus dem Modul in Host-Code, der (i) eine
Benachrichtigung, (ii) ein Port mit Wirkung oder (iii) ein Provider ist, den
der Host mit I/O beantworten darf, bekommt `ctx context.Context` als ersten
Parameter. Ebenso jeder Host-Einstieg, der Modulzustand ändert (Klasse A).
Ohne ctx bleiben: die Registrierung selbst (`On…(fn)` — `fn` bekommt ihn),
Accessoren, die bei der Montage gelesen werden, reine Funktionen und
Send-Seams auf Wire-Ebene.

**Invariante I.** Abbruch fließt nur vom Modul zum Host. Ein ctx, den das
Modul herausgibt, darf Host-Arbeit beenden; ein ctx, den der Host hineingibt,
beendet, verkürzt oder verschiebt nie eine Zustandsänderung des Moduls.

**Eine Form.** ctx ist der erste Parameter; nichts in `contract.Change`
(ein Wert, der kopiert, eingereiht und verglichen wird, verbirgt in einem
Feld, unter welchem ctx eine asynchrone Zustellung läuft); keine
`…Context`-Zwillinge, keine Option.

## C. Der Schnitt

| Familie | | Grund |
| --- | --- | --- |
| Generiert `OnChanged`/`OnChangedAsync`, specserver `OnChanged`/`Changes`/`OnChangedAsync`, `device.OnChanged*` | drin | matter.js `$Changed` trägt den Kontext (`ClusterEvents.ts:61-64`) |
| `contract.ChangeNotifier`, `AttributeChangeNotifier`, `AttributeReportNotifier`, `cluster.AttributeChanges.Notify*` | drin | der eine Weg jeder Änderung zu Host und Bridge |
| `contract.EventEmitter`, generiert `Record<Event>`, `specserver.EmitEvent` | drin | matter.js-Events tragen den Kontext (`ClusterEvents.ts:149`) |
| `node.Observers`, `node.On*`, `bridge.SetOnAttributeChange`/`SetOnEvent` | drin | die Haupt-Seam des Hosts |
| Klasse A: generiert `Set`, `MarkChanged`, `Host`-Mutatoren; specserver `SetAttributes`/`EmitEvent`; Switch-Emitter; `IncreaseNodeConfigurationVersionWith` | drin | Folgearbeit soll nicht unter Background laufen (Issue-Kommentar) |
| Ports mit Wirkung (`Persist`/`Load`/`Save`, Listener), `OTAUpdateManager`, OTA-Callbacks, `softwareupdate.BlobWriter`, `DemManager` | drin | der Aufrufer hält einen Request-ctx und wirft ihn weg |
| Provider pro Lesen: `specserver.Source.MatterAttribute`, `WiFiReporter`, generierte Host-Leser | drin | pro IM-Read gelesen, als Host-I/O dokumentiert (`cluster/core/wifi_network_diagnostics.go:17-29`) |
| `contract.Metrics` | drin | Exemplare und #812 brauchen ihn; zwei Methoden |
| Controller: Node-Observer, Report-Observer, `OnCameraSignal`, Topology-Observer, Subscription-Callbacks, `PairOptions.Progress` und Commissioner-Hooks, `attestation.Policy.Decide`, bdx `Progress`/`Finished`, Discovery-Callbacks, `ReportStarted` | drin | Issue und #816 |
| go-hamapping `Plan.OnChange`/`OnDiscard`, go-ha2fabric `onCommand`/`onDiscard` | drin | der Handler-ctx wird dort verworfen (`plan.go:785,808` @ d2fcceb; `internal/bridge/command.go:25,65`) |
| B-int, die ein Host implementiert oder registriert (`bridge.Set*`-Hooks, `SetOnSubscriptionTerminated`, Tracker-Hooks, `ResumptionStore.GetByID`, `AdoptFabric`, `HasGroupKey`, BLE-Accept, `binding.Manager`-Observer, `client/peer`-Observer) | je Zeile | typaufgelöst gegen die Konsumenten geprüft; was ein Host implementiert, ist Klasse B |
| Übrige B-int, Montage-Accessoren, `GrantFabric`/`OpenListener`-Fabriken, `store.Sealer`, `diagreport.Classifier`, `node.Batch`/`device.Update`, `icd`-Backoff | draußen | Verdrahtung, reine Funktion oder Wire-Seam — ein ctx dort wäre ein Abbruch-Design für Sends, kein Werte-Transport |

## D. Welcher Kontext

| Familie | ctx | Durchsetzung |
| --- | --- | --- |
| Observer einer Request-Änderung | `context.WithoutCancel(request ctx)` | einmal an der Notify-Seam (`AttributeChanges`, Emitter, node-Fan-out) gestrippt; der Zustand ist vor dem Observer committed, wie `$Changed` post-commit (`Datasource.ts:1512-1533`) |
| Observer einer Änderung ohne Request (Timer) | `hostcall.Enter` des armierenden ctx (A15): Host-Werte bleiben, Modul-Werte des Requests nicht; wo Observer die Origin lesen (light, thermo), wird sie wieder gesetzt; Ausnahmen mit Begründung am Code: doorlock (Ereignis-Quelle aus dem Subject), Fail-safe-Ablauf, Diagnostic-Logs-Transfer, Commissioner-Control-Freigabe; ohne Request die Laufwerte (`bridge.runValues()`), vor dem ersten `Start` die von `context.Background()` | schon abgelöst |
| `OnChangedAsync`, `node.On*Async`, der zurückgehaltene Report eines `Quieter` | `hostcall.Enter` des beim Melden eingefangenen ctx: Host-Werte bleiben, Modul-Werte des beendeten Requests (Subject, Write-Transaktion, Commit-Graph) nicht; die Origin trägt `Change.Origin` | die Queue besitzt die Zustellung; ein Timer hält nichts vom Request fest (Fable-Befund 5, A15) |
| Report-Fan-out der Bridge | der ctx der Änderung für Versions-Bump und Dirty-Markierung; der Report selbst unter dem Lauf-ctx der Subscription | ein Trace-Link ist Sache von #812 |
| Lebenszyklus-Observer ohne Request | `runValues()`; wo ein Request die Ursache ist (RemoveFabric schließt Sessions), dessen `WithoutCancel` | dieselbe Seam |
| Provider und Ports mit Ergebnis | der ctx der Operation **mit** Abbruch | Stop entsperrt Host-I/O; ein Abbruch ist der Fehler des Ports |
| Ports nach angewandtem Zustand (`Persist`/`Save`, OTA-Ende) | `WithoutCancel` plus eigenes Timeout, wie #814 | Stop verliert keinen Schreibvorgang |
| Controller-Callbacks aus eingehendem Verkehr | die Handler-Basis (`SubscriptionsConfig.BaseContext`), ohne Abbruch | eine Regel mit der Geräteseite; kein Merge zweier Werteketten (#816, Entscheidung 1) |
| `PairOptions.Progress`, Commissioner-Hooks, bdx-Fortschritt | `WithoutCancel(Pair-/Transfer-ctx)` | Benachrichtigung; die Operation regiert weiter ihr eigener ctx |
| **Klasse A** | der ctx des Aufrufers über einen Eintritts-Helfer `internal/hostcall.Enter` | (a) Abbruch und Deadline gestrippt, (b) jeder modul-eigene Request-Schlüssel maskiert, (c) dieser ctx ist der, den alle Folgearbeit sieht. Kein `ctx.Err()`-Check: ein Setter ist nicht abbrechbar, das steht an jeder Methode |

**Autorität eines Host-Aufrufs (Owner-Entscheidung K1, 2026-12-18).** Ein
Host kann nach dieser Welle einen Request-ctx an `Set` zurückgeben (aus
`OnChanged(ctx, …)`, einem Handler, einem `OnWrite`-Veto). Der trüge Subject,
Origin, das Commit-Fenster von specserver, die Write-Transaktion von im, den
After-Response-Hook und den Session-Turn. **Ein Host-Aufruf ist immer der des
Hosts:** jeder `context.WithValue`-Schlüsseltyp des Moduls trägt einen Marker,
`hostcall.Enter` gibt einen ctx zurück, dessen `Value` für markierte Schlüssel
nil antwortet; ein AST-Test schlägt bei einem unmarkierten Schlüsseltyp fehl.
Origin bleibt `OriginHostSet`, das Subject intern — das heutige Verhalten
(`cluster/specserver/typed.go:158-160`, `server.go:763-765`), jetzt
erzwungen. matter.js tut standardmäßig das Gegenteil: ein Reactor tritt dem
Kontext des Auslösers bei und schreibt mit dessen Autorität
(`Reactors.ts:307-317,438-444`, `StructManager.ts:186`). Eintrag in
`notes/parity/by_design.md`.

**Die Lücke im node-Client-Stack.** node besitzt den Hook-Aufruf: `node.New`
ruft `cfg.HandlerContext` einmal, hält `WithoutCancel(Ergebnis)` als
Handler-Basis und reicht sie an die Bridge (als konstanter Hook) und an jeden
Client-Stack als `SubscriptionsConfig.BaseContext` (beide Erzeugungsstellen,
`node/node.go:649` und die lazy `node/client.go:267`). Die Doku sagt „einmal,
von `New`“ — die Semantik des Controllers (`controller/controller.go:538`).
Nebenbei verschwindet der doppelte Hook-Aufruf bei einem wiederholten `Start`.
`bridge.Config.HandlerContext` behält „einmal pro Lauf“ für Einbettungen
ohne node. #810 ist unreleased; keine angekündigte Semantik bewegt sich.

## E. Formen

```go
// contract
type ChangeNotifier interface { OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) }
type AttributeChangeNotifier interface { OnAttributeChange(cb func(ctx context.Context, change Change)) (unsubscribe func()) }
type EventEmitter interface { MatterEmitEvent(ctx context.Context, endpoint, cluster, event, data any, priority EventPriority) }
// cluster
func (c *AttributeChanges) NotifyFrom(ctx context.Context, origin contract.Origin, attrIDs ...datatype.AttributeID)
// specserver
type Source interface { MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) }
func (s *Server) SetAttributes(ctx context.Context, patch Patch) error
// generiert (script/clustergen/hull.go)
func (s *Server) Set(ctx context.Context, p Patch) error
func (s *Server) OnChanged(fn func(ctx context.Context, state State, change contract.Change)) (unsubscribe func())
func (s *Server) MarkChanged(ctx context.Context, attrIDs ...datatype.AttributeID) error
func (s *Server) Record<Event>(ctx context.Context, data <Payload>) error
// node
OnAttributeChanged func(ctx context.Context, c AttributeChange)
```

`Get()` bekommt einen ctx genau dann, wenn er eine `Source` erreicht
(`StateOf` liest über `localRead`, `typed.go:141,153-161`). Ein
Generator-Test verbietet ctx-lose `Host`-/Port-Methoden und ctx-lose
func-Parameter in `server_gen.go` außerhalb einer Allow-Liste.

## F. Besser als andere, besser als vorher, der richtige Schnitt

**Besser als die Vergleichsziele?** matter.js reicht den Kontext an
`$Changing`, `$Changed` und Event-Observer (`ClusterEvents.ts:53-64,149`) und
implizit an Behaviour-Methoden (`Behavior.ts:103-106`) — Parität, hier
explizit statt per Konvention „letztes Argument“ (`Reactors.ts:305`).
Voraus: der `$Changed`-Kontext ist in matter.js optional
(`ActionContext | undefined`, `ClusterEvents.ts:62`), hier nie nil; an
den Hooks von Bridge, Node und Controller trägt er die HandlerContext-Werte
auch für Timer-Änderungen und für Änderungen ohne Request
(`hostcall.NoRequest`, #811-Review MEDIUM-1), eine Host-Änderung trägt den
Kontext des Hosts, und ein direkt am Server registrierter Beobachter
bekommt für eine Änderung ohne Request keine Laufwerte (ein Server hat
keine);
ein Reactor dort tritt still der Autorität des Auslösers bei, hier kann er
es per Konstruktion nicht (K1); matter.js nennt in seinem ActionContext
kein Abbruchmodell (`ActionContext.ts:21-29` zählt auf, was ein Kontext
enthält — Autorisierung, Transaktion, Agenten, Nachricht —, ein Abbruch ist
nicht darunter), hier gibt es eine Richtung, benannt und getestet.
Nicht voraus: keine gemeinsame Transaktion für Reaktionen (bewusst, K1).
matterjs-server und die chip-Apps sind für diese Frage nicht verglichen.

**Besser als vorher?** Eine Regel für rund 900 Aufrufformen statt „manche
Ports haben einen ctx“. Ein Host kann jeden Callback der Surface und dem
Request zuordnen, die ihn auslösten; Host-Folgearbeit läuft nicht mehr unter
Background; der Client-Stack von node ist nicht mehr der einzige Weg ohne
Hook-Werte; zwei Tests halten die Regel. Kosten: ein Bruch für jeden
Einbetter, einmal, vor v1.0.0.

**Der richtige Schnitt?** Das Modul entscheidet, welchen ctx jeder Callback
bekommt, und garantiert Invariante I und die Maskierung — der Host kann es
nicht falsch machen. Der Host bestimmt, was die Werte bedeuten (Surface,
Logger, Trace-Wurzel), über `HandlerContext`, und gibt seinen eigenen ctx in
Klasse-A-Aufrufe. go-hamapping reicht nur weiter, was es bekommt. UI und
Server: keine Contract-Änderung; go-fabric-server kann die Surface im Hook
stempeln und in den Observern zurücklesen — darauf baut #812.
`contract/` importiert weiter nur stdlib und `datatype`.

## G. Einheiten

| # | Einheit | nach | |
| --- | --- | --- | --- |
| U0 | `contract/`, `cluster/attribute_changes.go`, `internal/hostcall`, Schlüssel-Marker und AST-Test, `cluster/specserver/` | — | Fable liest `hostcall` und den Marker, bevor etwas darauf baut |
| U1 | `script/clustergen` (`hull.go`, `hosts.go`, Generator-Test), regeneriertes `cluster/spec/**`; `script/devicegen` und `device/` | U0 | regeneriert, nie gepatcht |
| U2a–d | handgeschriebene Server, disjunkte Verzeichnisgruppen unter `cluster/` | U1 | |
| U3 | `bridge/`, `endpoint/`, `im/` | U0 | inklusive der B-int-Zeilenprüfung |
| U4 | `node/`, `device/` (handgeschrieben), `examples/`, Nested-Module | U3 | Abschnitt D, Client-Stack |
| U5 | `controller/**`, `client/**`, `bdx/`, `binding/` | U0 | `node/client.go` gehört U4 |
| U6 | CHANGELOG, `docs/`, `by_design.md`, Migrationshinweis, Snapshots | alle | Koordinator |
| U7 | Konsumenten je Repo: go-hamapping → go-ha2fabric; go-fabric-ui, go-fabric-server; openccu-loom | U6 grün | |

Erwartete Guards: `apidiff-check` (CHANGELOG-Zeilen je Familie mit
vorher/nachher und Migration), `reachability-check`, `cover-check`
(neues Paket braucht einen Floor), `cite-check` (Zeilenverschiebungen),
`principles-check`/`archcheck` (`contract/` darf `internal/hostcall` nicht
importieren — die Schlüssel von `contract` werden über exportierte
No-op-Accessoren maskiert, falls der Marker dort nicht liegen darf; das
entscheidet U0). Kein chip-tool-Fixture-Lauf: Zusammensetzung und FeatureMap
ändern sich nicht.

## H. Angenommene Entscheidungen

| # | Frage | Optionen | Wahl | Grund | Umkehr |
| --- | --- | --- | --- | --- | --- |
| A1 | Wo reist der ctx? | Parameter · Feld in `contract.Change` · beides | Parameter, erster | eine Form; matter.js übergibt ihn als Argument | Bruch aller Observer |
| A2 | Was bekommen Observer? | Request-ctx · `WithoutCancel` · `Detach` | `WithoutCancel` inline, eingefangener ctx asynchron | Invariante I; ein Observer blockiert nicht, `Detach` kostet eine Cancel-Funktion je Meldung | additiv |
| A3 | Provider und Ports vor dem Commit | ohne Abbruch · mit Abbruch | mit Abbruch | Stop entsperrt Host-I/O | nur Doku |
| A4 | Klasse A und ein abgebrochener ctx | `ctx.Err()` am Eintritt · ignorieren | ignorieren, am Eintritt strippen | ein halb geehrter Abbruch ist der Fehler, den das Issue nennt | additiv |
| A5 | Origin einer Klasse-A-Änderung unter Request-ctx | `OriginFrom(ctx)` · explizit `HostSet` | `HostSet` | Origin sagt, welche API änderte; Hosts filtern Echos danach | Verhaltensbruch für Hosts |
| A6 | Controller-Callbacks: wessen Werte? | Handler-Basis · Aufrufer von `Subscribe` · Merge | Handler-Basis | dieselbe Regel wie die Geräteseite | additives Feld |
| A7 | Hook-Aufruf in node | `Start` · `New` einmal | `New` einmal | Abschnitt D; gleich dem Controller; unreleased | Doku und Fehlerstelle |
| A8 | Leser | keine · alle · nach Regel R | Regel R | nl80211-Leser sind I/O; ein ctx an einem konstanten Accessor ist Rauschen | Bruch der Accessoren später |
| A9 | B-int | alle · keine · nur vom Host implementierte | nur vom Host implementierte, je Zeile | „Host-Callbacks“ ist der Titel; ein Send-ctx ist ein anderes Design | je Port |
| A10 | `contract.Metrics` | drin · draußen | drin | #812 | Bruch zweier Methoden |
| A11 | Schutz vor Erosion | keiner · Generator-Test und AST-Test für Schlüssel | beide | Regel und Maskierung halten nur, wenn ein neuer Port oder Schlüssel sie nicht umgehen kann | Tests löschen |
| A12 | `Get()` | ohne ctx · `Get(ctx)` | folgt, ob er eine `Source` erreicht | eine Form für alles, was Host-I/O auslösen kann | Bruch von `Get` |
| A13 | B-int je Zeile (typaufgelöste Prüfung der fünf Konsumenten, 2026-12-18) | nach Konsumenten-Treffern · nach Port-Rolle für jeden Einbetter | nach Port-Rolle: drin sind `Bridge.SetOnReassembled` (loom) und `bridge.HealthRecorder` (eine Benachrichtigung, die ein Host strukturell implementiert, loom `daemon_matter.go:1234`); draußen `sqlitestore.WithKeyDecoder` (reine Funktion), die BLE-Verbindungs-Callbacks (der Host ruft das Modul, nicht umgekehrt — wie Transport-Handler) und die übrigen 251 Zeilen | Der unbekannte Einbetter ist das Publikum, die Konsumenten sind Messpunkte; Regel R entscheidet nach Rolle | je Port |
| A14 | Host-Leser (H1, 98 Zeilen) | alle · nach Aufrufpfad | 70 pro Lesen und 4 abseits des Lesepfads, aber von Host-Arbeit angetrieben: drin; 23 Montage und 1 unaufgerufen (`ElectricalReadings.ActivePower`): draußen; gemischte Pfade zählen als pro Lesen | Regel R (iii) | Bruch je Leser |
| A15 | Was behält aufgeschobene Arbeit vom Request-ctx? | `WithoutCancel` (alles) · `hostcall.Enter` · Background | `hostcall.Enter` | der Request ist vorbei; sein Commit-Graph oder Session-Turn in einer Queue nützt nichts und ist ein Risiko; Host-Werte bleiben | zwei Zeilen |
| A16 | opstate und servicearea: Origin eines Host-Setters während eines laufenden Befehls | `OriginHostSet` (K1 wörtlich) · der dokumentierte Zähler (`OriginCommand`) | Zähler bleibt | K1 regelt Autorität (Subject, Transaktion), nicht die Zuordnung eines Setters, den der Befehls-Handler des Hosts aufruft; keine Verhaltensänderung in dieser Welle | Verhaltensbruch für Hosts |
| A17 | Reine Konfigurations-Setter ohne Folgearbeit (`SetLocalTemperatureChangeThreshold`, die Delay-Setter von switch) | ctx für Einheitlichkeit · ohne | ohne | Regel R: kein Notify, kein Event, kein Timer; die generierten Host-Delay-Setter sind ebenso ausgenommen | ein Bruch je Setter |
| A18 | Sehen Inline-Observer einer Request-Änderung (RemoveFabric, ACL-Events) das Subject des Requests? | maskiert (`Enter`) · `WithoutCancel` mit allen Werten | `WithoutCancel` mit allen Werten | §D: ein Observer darf wissen, wer die Änderung auslöste; ein Weg zurück ins Modul (Klasse A) läuft durch `Enter` und verliert das Subject (K1); aufgeschobene Arbeit bekommt ohnehin `Enter` (A15) | eine Zeile je Seam |
| A19 | `contract.EndpointReceiver.SetEndpoint` bei der Neu-Montage (Timer, die dort neu gestellt werden, laufen unter Background) | ctx in `SetEndpoint` · unverändert | unverändert | eine Montage-Seam, die jeder Server implementiert; kein Request steht dahinter; ein ctx dort wäre ein Bruch aller Implementierer für Laufwerte, die #812 auch anders setzen kann | Bruch aller `EndpointReceiver` |
| A20 | `im.EventLog.SetCeilingPersistence` (ein Persistenz-Port, Regel R ii) | drin · draußen | draußen | kein Aufrufer im Modul und in den vier Konsumenten; ein ctx dort zöge einen ctx durch `EventLog.Append*` | Bruch einer Methode |
| A21 | `bridge.DeviceLoad(fabricIndex)` | ctx · ohne | ohne | reiner Zähler-Accessor; der Provider-ctx endet in einer Closure | eine Signatur |
| A22 | `discovery.Names.Watch`, `topology.Source.Images` | ctx · ohne | ohne | `Names` hat keinen Host-Kontext (`Open(logger)`), ein ctx trüge keine Werte; `Images` ist eine Quelle des Moduls, kein Host-Port | je ein Bruch |
| A23 | `diagevent.Ring.Record` in der Bridge | `runValues()` überall · der Request-ctx, wo einer im Scope ist | Request-ctx, sonst `runValues()` | ein Diagnose-Ereignis gehört zum Request, der es auslöste (#812) | je Aufrufstelle |
