# Fakt-Notiz — by_design-Kandidaten B2, B3, B5 (Fable, 2026-12-07)

Gelesen: go-fabric `wave-bc2` @ f51396945; matter.js @ db91886c; connectedhomeip @ 6170af84 (für diese drei
Kandidaten **nicht gelesen** — jede chip-Aussage unten ist als unverifiziert markiert).
Pfade matter.js ab `packages/`. „Gemessen" = an der Zeile gelesen; „Gefolgert" = aus Gelesenem abgeleitet.

Urteile: **B2 Abweichung** (neuer Eintrag; der ctx-Teil steht schon) · **B3 Reannounce Gleichstand** (kein Eintrag),
**`advertiser_failed` Ahead-Zeile + Eintrag** · **B5 Abweichung** (neuer Eintrag).

---

## 1. B2 — DCL-Lookups: „nichts" und „gescheitert" getrennt; ctx fail-closed

### Gemessen (matter.js)

- `getOrFetchCertificate` (`protocol/src/dcl/DclCertificateService.ts:755-800`): offline → `undefined` (`:768-770`),
  nicht im Ledger → `return;` nach Debug-Log, **Fetch-Fehler → `MatterDclError.accept`, Debug-Log, kein
  Rückgabewert** (`:796-799`). Fehlschlag und Nicht-gefunden sind beide `undefined`. Im Baum kein Aufrufer außer
  der Definition (grep über `packages/*/src`).
- `update(force)` (`:1062-1081`): Fehler → Info-Log, `return false` (`:1077-1080`).
- `#queryDclForUpdate` (`protocol/src/dcl/DclOtaUpdateService.ts:188-287`): äußeres `catch` `:279-286` — NOT_FOUND
  Debug, alles andere Info „Failed to check for updates", Rückgabe in beiden Fällen `undefined`; inneres `catch`
  je Version `:272-275`. `checkForUpdate` (`:299-383`) gibt `undefined`, wenn nichts gefunden wurde.
- `SoftwareUpdateManager.#checkProductForUpdates` (`node/src/behavior/system/software-update/SoftwareUpdateManager.ts:879-888`):
  `if (!updateDetails || …) return [];` — ein gescheiterter Ledger-Check ist „kein Update".
- `isRevoked` (`DclCertificateService.ts:709-747`): **kein Abort-/Signal-Parameter** (`:709-713`); geschlossen →
  `ClosedError` (`:714-717`); offline → `false` (`:730-732`); **gescheiterter Fetch → `false`** (`:734-740`,
  Kommentar „an unreachable CRL counts as not revoked"). Aufrufer `protocol/src/certificate/DeviceAttestationValidator.ts:477-498`
  (DAC `:480-484`, PAI `:493`), ohne Signal (grep `abort|signal` in der Datei: nur ein Doc-Wort `:111`).

### Gemessen (Go)

- `controller/dcl/certstore.go:470-498`: `GetOrFetchCertificate` gibt den Fetch-Fehler zurück, `ErrCertificateNotFound`
  (`:369`) nur für die vollendete Antwort. `dcl/ota.go:55-58` `ErrNotFound`, `:110-139` `CheckForUpdate`, `:219-229`
  `lookupFailure`; `controller/softwareupdate/images.go:1088-1108`; `controller/internal/updates/manager.go:1827-1831`
  (`ota.manager.check_failed`, Produkt-Check gescheitert).
- Widerruf: `controller/dcl/revocation.go:219-254` — ctx zu Ende → Fehler (`:220-222`, `:242-244`), Store
  geschlossen → `ErrStoreClosed`, **unerreichbare CRL → `false, nil` wie matter.js** (`:245-249`).
  `controller/attestation/validate.go:355-360`: „nicht widerrufen" zählt nur, wenn ctx nicht endete;
  `store.go:71-75` `NoRevocationCheck` gibt `ctx.Err()`; `trust.go:120-131` `Layered` reicht den ersten Fehler durch.

### Urteil

- **Lookups (Zertifikat, OTA, `Update`): Abweichung → neuer Eintrag** (Text unten). matter.js modelliert die
  Funktion und antwortet anders; das ist kein Vorsprung (kein Marker „nicht implementiert"), sondern eine
  andere Rückgabeform mit einer Verhaltensfolge im Update-Manager.
- **ctx fail-closed beim Widerruf: kein eigener Eintrag.** Der Satz steht bereits in
  `BD-Matter-DCL-MirroredScope` (`by_design.md:4496-4502`). Gefolgert: matter.js hat an `isRevoked` keinen
  Abbruch, also keinen Fall „Lookup abgebrochen"; der Go-Fehler ist die Folge des ctx-Parameters, nicht eine
  Umkehr eines matter.js-Urteils. Der neue Eintrag verweist darauf.
- **Wichtig für die Formulierung:** „fail-closed" gilt nur für ctx-Ende und geschlossenen Store. Ein
  **gescheiterter CRL-Fetch bleibt „nicht widerrufen"**, in beiden Stacks (gespiegelt, `revocation.go:245-249`).
  Der Kandidatentitel „DCL-Fetch-Fehler getrennt von Not-Found" trifft auf den Widerrufspfad also **nicht** zu.

### Eintragstext (by_design, Abschnittsende bei den DCL-Einträgen, nach `BD-Matter-Controller-DclRequestsBounded`)

```markdown
### BD-Matter-DCL-LookupFailureIsAnError — a ledger lookup that failed is an error, not "nothing found"

matter.js answers a failed ledger lookup as it answers an empty one: `getOrFetchCertificate` accepts the `MatterDclError`, logs at debug and returns nothing (`packages/protocol/src/dcl/DclCertificateService.ts:796-799` at `db91886c`; "not in the ledger" returns nothing too, `:755-800`), `update` returns `false` (`:1077-1080`), and `#queryDclForUpdate` logs NOT_FOUND and every other failure and returns `undefined` for both (`packages/protocol/src/dcl/DclOtaUpdateService.ts:279-286`), so `checkForUpdate` (`:299-383`) cannot tell them apart and the update manager takes a failed check for "no update" (`packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:879-888`). Here the two are apart: `dcl.OTAVersions.CheckForUpdate` and `softwareupdate.Images.CheckForUpdate` return `dcl.ErrNotFound` for a lookup that completed and found nothing and the lookup's error for one that failed (`dcl/ota.go:110-139`, `:219-229`; a ledger that fails beside one that answers, or beside a stored image, is only logged, as in matter.js), `controller/dcl.CertificateStore.GetOrFetchCertificate` returns `ErrCertificateNotFound` or the fetch's error (`controller/dcl/certstore.go:470-498`), `CertificateStore.Update` returns the update's error, and the update manager reports a failed product check (`ota.manager.check_failed`) instead of "no update". What is logged and when is unchanged. The revocation check is not part of this: a CRL that cannot be fetched counts as not revoked in both (`DclCertificateService.ts:734-740`, mirrored at `controller/dcl/revocation.go:245-249`); only a lookup the caller's context ended, which matter.js's `isRevoked` cannot have (no abort parameter, `:709-713`), is an error here (`BD-Matter-DCL-MirroredScope`). Reason: a caller that retries, reports or schedules needs "the ledger was not reachable" apart from "the ledger has nothing" — a controller that shows "up to date" while its ledger is unreachable misleads its operator — and Go's `(T, error)` carries that without a second call (review #6, wave v0.36.0 B2). Who sees it: a host that read `ok == false` as "nothing" now handles an error. Retires when matter.js's lookups report the failure.
```

### Nebenbefunde (low, nicht Teil des Auftrags)

- `BD-Matter-Attestation-RevocationsOptional` (`by_design.md:3605-3618`) beschreibt noch `attestation.Revocations`
  als optionales zweites Interface — seit E7 gibt es das nicht mehr (`NoRevocationCheck`, `store.go:63-75`); die
  Zitate dort stehen auf `db021da0` (`DAV:430-451`; Schritt 5 liegt am Pin bei `:477-498`). Text veraltet.
- Mirror-Kommentare `controller/dcl/revocation.go:225` (`:706-710`), `:232` (`:713-724`), `:247` (`:715-718`)
  treffen am Pin nicht: geschlossen `:714-717`, installierte Menge `:726-728`, Fetch-Fehler `:734-740`.
  `dcl/ota.go:219` „`:273-280`" → am Pin `:279-286`.

---

## 2. B3 — Reannounce nur Ereignis; `advertiser_failed`

### Gemessen (matter.js)

- `MdnsServer.broadcast` (`protocol/src/mdns/MdnsServer.ts:220-223`), Doc `:218`: „Logs and does not throw on
  failure." Der Interface-Wechsel-Pfad ebenso (`:306`: „Logs and does not throw, so the other observers … still run").
- Socket-Fehler nach dem Bind: `nodejs/src/net/NodeJsUdpSocket.ts:78`
  `socket.on("error", error => logger.error("UDP socket error", error));` — nur Log. Der mDNS-Socket entsteht über
  diesen Weg (`general/src/net/udp/UdpMulticastServer.ts:54`, `:71` → `nodejs/src/net/NodeJsNetwork.ts:215-216`).
- Hörer-Fehler: `general/src/net/dns-sd/MdnsSocket.ts:46-49` — „Unhandled error in MDNS listener", nur Log.
- `protocol/src/mdns/MdnsService.ts`: kein Fehler-/Zustandskanal für den laufenden Betrieb (grep `error|health|fail`:
  ein Treffer `:66`, der den **Start** betrifft).

### Gemessen (Go)

- `mdns/advertiser.go:49-51`: `TriggerReannounce(ctx)` ohne Rückgabe; `mdns/responder.go:421-429`.
- `mdns/socket.go:192-206`, `:410`: die Empfangsschleife endet nach 20 Lesefehlern in Folge und hält den Fehler
  (`ErrReceiveStopped`); `mdns/responder.go:473-481` `Err()`; `mdns/diagnose_failure.go:13-27`;
  `node/mdns.go:158` (erster Befund von `DiagnoseMDNS`).

### Urteil

- **Reannounce nur als Ereignis: Gleichstand, kein Eintrag.** matter.js' `broadcast` meldet einem Aufrufer
  ebenfalls nichts (`MdnsServer.ts:218`). Der Go-Kommentar `responder.go:413-420` zitiert das schon am Pin.
- **`advertiser_failed`: Ahead-Zeile mit Eintrag.** Gemessen: matter.js loggt den Socket-Fehler und führt keinen
  Zustand. Gefolgert: es hat keine eigene Empfangsschleife, die aufgeben könnte (Node-Ereignis statt Leseschleife);
  ob ein Node-`dgram`-Socket nach `'error'` weiter empfängt, ist **unverifiziert** (Node-Quelle nicht gelesen).
  Das Aufgeben nach 20 Fehlern ist also Gos eigene Regel (älter als die Welle, bisher in keinem Eintrag —
  grep `gave up|consecutive|receive loop` in `by_design.md`), und die Meldung an den Besitzer ist neu. Nach dem
  Muster von `BD-Matter-ControllerDiagnostics` und `BD-Matter-MdnsUnicastAnswersBounded` (eigene Regel, Presence-Marker)
  gehört das ins Register. connectedhomeip: **nicht gelesen (unverifiziert)**.
- Marker geprüft: der Text ist am Pin genau einmal Teilstring der Datei (`grep -c` = 1). `script/aheadcheck`
  wurde **nicht** gegen die neue Zeile gelaufen (nichts geschrieben).

### Register-Zeile (Tabelle „Ahead of matter.js — register", bei den Mdns-Zeilen)

```markdown
| BD-Matter-MdnsAdvertiserFailureReported | `NodeJsUdpSocket.ts:78` at `db91886c`: the error of a bound UDP socket is logged and nothing else — no state an owner can read (presence); the mDNS listener's own error is logged the same way (`packages/general/src/net/dns-sd/MdnsSocket.ts:46-49`) | `packages/nodejs/src/net/NodeJsUdpSocket.ts` | `"socket.on(\"error\", error => logger.error(\"UDP socket error\", error));"` | this module's own rule (review #156, wave v0.36.0 B3): a receive loop that gave up is the advertiser's `Err` and the first finding of `DiagnoseMDNS`. connectedhomeip was not read (unverified) | no |
```

### Eintragstext (by_design, bei den mDNS-Einträgen, nach `BD-Matter-MdnsUnicastAnswersBounded`)

```markdown
### BD-Matter-MdnsAdvertiserFailureReported — a responder whose receive loop gave up says so to its owner

matter.js logs the error of a bound UDP socket and keeps no state from it — `socket.on("error", error => logger.error("UDP socket error", error))` (`packages/nodejs/src/net/NodeJsUdpSocket.ts:78` at `db91886c`; the mDNS socket is made this way, `packages/general/src/net/udp/UdpMulticastServer.ts:54`, `:71`, `packages/nodejs/src/net/NodeJsNetwork.ts:215-216`), and an error of the mDNS listener is logged as "Unhandled error in MDNS listener" (`packages/general/src/net/dns-sd/MdnsSocket.ts:46-49`); `MdnsService` offers a host nothing to read the responder's health from. Whether a Node.js socket goes on receiving after such an error was not read (unverified). The module's responder reads in a loop of its own, one per address family, and that loop ends for good after `maxConsecutiveReadErrors` = 20 read errors in a row, 100 ms apart (`mdns/socket.go:192-206`, `:410`, `:415`) — a number chosen without a reference, so that a dead socket does not spin. Since wave v0.36.0 the end is reported instead of only logged: `mdns.Advertiser.Err` returns the read error wrapped in `mdns.ErrReceiveStopped` with its family and does not clear (`mdns/responder.go:473-481`), and `node.Node.DiagnoseMDNS` lists it first as the error finding `advertiser_failed` (`mdns.DiagnoseFailure`, `node/mdns.go:158`). The contract carries `Err` for every advertiser; one without a network path answers nil (`mdns.Noop`). Reason: queries on the stopped family go unanswered until the node restarts, and a log line was the only trace of it (review #156); a host's health view needs a value it can read. Nothing on the wire changes. Re-announcing stays an event on both sides — `MdnsServer.broadcast` "Logs and does not throw on failure" (`packages/protocol/src/mdns/MdnsServer.ts:218`, `:220-223`) and `Advertiser.TriggerReannounce` returns nothing — and is no divergence. The row closes when matter.js reports a failed mDNS socket to its owner.
```

---

## 3. B5 — `ErrStartIncomplete`

### Gemessen (matter.js)

- `Node.start` (`node/src/node/Node.ts:114-130`): ein Fehler setzt `lifecycle.targetState = "offline"` und wird
  weitergeworfen (`:124-126`). `startWithMutex` (`:132-171`): `await this.construction.ready` (`:138`), Runtime
  anlegen und abwarten (`:146-149`); im `catch` (`:151-170`) wird die angelegte Runtime ausgehängt und im Hintergrund
  geschlossen, dann `throw e` (`:169`). **Alles oder nichts: es gibt keinen Zustand „online, aber Schritte
  gescheitert".** `run()` (`:183-186`) wartet auf `start()` und wirft mit.
- Fabrics: `protocol/src/fabric/FabricManager.ts:79-104` — die Liste wird im Construct gelesen (`:85`), jede Fabric
  mit `Fabric.create` gebaut (`:87-89`), **ohne `catch` je Fabric**; nur das Zurückschreiben gekürzter Labels ist
  abgefangen (`:93-101`). `node/src/node/server/ServerEnvironment.ts:55` lädt den FabricManager beim Aufbau des Knotens.
- Gruppen: `node/src/behavior/system/network/ServerNetworkRuntime.ts:369`, `:528-540` —
  `await this.#groupNetworking.construction` ohne `catch`; ohne IPv6-Transport wird mit Warnung übersprungen (`:533-536`).

### Gefolgert / unverifiziert

- Gefolgert: scheitert das Lesen der Fabric-Liste oder `Fabric.create` einer Fabric, scheitert der Construct des
  FabricManagers, damit `env.load` (`ServerEnvironment.ts:55`) und der Aufbau des Knotens; `start()` wirft an
  `Node.ts:138`. Die Kette `env.load` → `construction.ready` wurde **nicht Zeile für Zeile verfolgt**.
- Gefolgert: ein gescheiterter Construct von `ServerGroupNetworking` lässt `start()` scheitern (`await` ohne `catch`).
  Was dieser Construct tut, wurde nur am Kopf gelesen (`ServerGroupNetworking.ts:28-58`); er betrifft den Empfang
  (Multicast-Joins), nicht einen Sende-Socket wie in Go — **nicht deckungsgleich**.
- **Unverifiziert:** matter.js' ICD-Start (`IcdManagementServer`, Eintritt in den Active Mode) und sein Fehlerpfad.

### Gemessen (Go)

- `node/node.go:1448-1468`: ein Fehler aus `startLocked` selbst (Bridge-Start) bleibt hart — wie matter.js. Die
  Schritte danach scheitern geschlossen und werden gesammelt: Gruppen-Sende-Socket (`:1532-1534`), Fabric-Liste
  (`:1567-1571`), CASE-Identität je Fabric (`:1151-1155`, `:1580-1581`), ICD (`:1603-1605`), keine Identität geladen
  (`:1627-1631`). `started` wird gesetzt (`:1463`), Rückgabe `errors.Join(ErrStartIncomplete, …)` (`:1464-1466`).
  `Run` loggt und läuft weiter (`:1863`).

### Urteil

**Abweichung → neuer Eintrag.** matter.js modelliert den Start und entscheidet anders (alles oder nichts); das ist
kein Gleichstand und kein Vorsprung. Der harte Teil (Bridge-Start scheitert → Start scheitert) ist Gleichstand.
Sicherheitlich: Go öffnet im degradierten Zustand kein Fenster und kein CASE für die betroffene Fabric
(`fact-w2-b5.md` §3) — die Abweichung weitet nichts.

### Eintragstext (by_design, am Dateiende bzw. bei den Node-Lifecycle-Einträgen)

```markdown
### BD-Matter-NodeStartIncompleteRuns — a start whose later steps failed closed leaves the node running and says which

matter.js's start is all or nothing: `Node.start` sets the target state back to offline and rethrows whatever the start threw (`packages/node/src/node/Node.ts:114-130` at `db91886c`), and `startWithMutex` detaches and closes the network runtime it created before it rethrows (`:151-170`); `run` awaits that start (`:183-186`). The stored fabrics are part of it — `FabricManager` reads the list and builds every fabric in its construction with no catch per fabric (`packages/protocol/src/fabric/FabricManager.ts:85-89`), loaded while the node is built (`packages/node/src/node/server/ServerEnvironment.ts:55`), so a list that cannot be read or one fabric that cannot be built fails the node; that chain was read at these lines and not followed call by call. Group networking is awaited without a catch as well (`packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:528-540`). How matter.js's ICD start fails was not read (unverified). `node.Node.Start` fails the same way while the bridge starts, and from there on it does not: when the stored fabrics cannot be listed, a fabric's CASE identity does not load, none of them loads, the ICD does not enter active mode or — with a Groups server assembled — the group send socket does not open, the step fails closed, the node runs and counts as started, and Start returns `errors.Join(node.ErrStartIncomplete, …)` with each step's error (`node/node.go:1448-1468`, `:1532-1534`, `:1567-1581`, `:1603-1605`, `:1627-1631`); `Node.Run` logs it (`node.start_incomplete`) and keeps running. Failed closed means: a store that cannot list its fabrics or a node none of whose fabrics loaded is not opened for commissioning, and a fabric whose identity did not load is not reachable over CASE and gets no operational record. Reason: a bridge on several fabrics whose one identity fails to load still serves the others, where matter.js's start would take all of them offline; and the host, not the module, decides whether a degraded node may run — it has the error and calls `Stop` (review #110, wave v0.36.0 B5; before the wave the same steps were only logged and Start returned nil). The cost: a host that ignores the error runs a node that answers less than it advertises to its operator; one that treats every Start error as fatal must test for `ErrStartIncomplete` first. Pinned by the Start tests of `node` that provoke each step. Retires if matter.js starts a node past a fabric that does not load.
```

**Vor dem Einsetzen zu prüfen (Opus):** der Satz „Pinned by the Start tests of `node` that provoke each step" nennt
keine Testnamen — ich habe die Tests **nicht gelesen**; entweder die Namen einsetzen (grep `ErrStartIncomplete` in
`node/*_test.go`) oder den Satz streichen. Laut `script/coverfloor/floors.go:194` ist der degradierte Zweig von
`examples/host-view` ungetestet.
