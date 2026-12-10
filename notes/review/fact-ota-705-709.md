# Faktennotiz OTA #705–#709 (Fable, 2026-12-06)

Gelesen an: go-fabric `main` = `cb0801c4` (`git diff v0.34.0 main` über
`controller/softwareupdate`, `controller/ota.go`, `controller/serve.go` ist leer —
die Zeilen der Issues gelten unverändert); matter.js `db91886c` (= Checkout-HEAD =
`parity/schema.json:7`); matterjs-server `ef286b01` (HEAD; die Issue nennt
`0bd06f22`, die Datei ist dazwischen unverändert). Kurzpfade: `SUM.ts` =
`packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts`,
`DCL.ts` = `packages/protocol/src/dcl/DclOtaUpdateService.ts`, `manager.go` /
`images.go` = `controller/softwareupdate/…`.

Gemessen = mit `datei:zeile`. Alles andere steht unter „Unverifiziert" am Ende.

---

## #705 — Consents über einen Neustart

### Referenz am Pin
- Consents sind nur im Speicher: `SUM.ts:1557-1558` (Doc von `addUpdateConsent`:
  „The consents are not persisted.") und `SUM.ts:2211-2218` (`Internal.consents`,
  „The content is not persisted.", `new PeerAddressMap<UpdateConsent>()`).
- **Korrektur zur Issue:** `SUM.ts:1384-1385` „The content will not be persisted!"
  gilt bei `v0.18.0` (dort gelesen), nicht am Pin. Am Pin sind es die zwei Zeilen oben.
- `UpdateConsent` = `UpdateTarget` + `peerAddress` + `failedAt?` (`SUM.ts:82-85`).
- Schlüssel ist die Peer-Adresse; ein gelöschter Peer verliert den Consent
  (`#forgetPeer`, `SUM.ts:319-327`). Ein neu kommissionierter Knoten ist ein anderer
  Peer — matter.js überträgt nichts.
- matter.js-Tests zur Persistenz: keine (es gibt keine Persistenz).

### Go-Ist bei `main`
- `consent{Target; peer; failedAt}` `manager.go:286-294`; `consents map[Peer]*consent`
  `:469-470`; „The consents are not persisted" `:2319`.
- **Alle sieben Schreibstellen** (die Save-Auslöser):
  `storeConsentLocked` `:2353`; `failUpdateLocked` setzt `failedAt` `:1100-1102`;
  `expireFailedUpdates` `:1158`; `completeUpdateLocked` `:1180-1181` (**ohne**
  `UpdateConsentChanged` — das Speichern darf also nicht am Event hängen);
  `forgetGone` `:1906-1910`; `RemoveConsent` `:2403-2406`; `NodeDeleted` `:2471-2473`.
- Jede Änderung endet in `unlock()` (`:1348-1365`), das die Events nach Freigabe von
  `m.mu` ausführt — der Ort für „Snapshot unter Lock, I/O danach".
- `forgetGone` läuft bei jedem vollen Check (`:1835-1837`) und verwirft Consents von
  Peers, die die Registry nicht kennt.
- **Bestehender Store ist erreichbar:** der Controller hält `st *store.Store` auf
  `Config.DB` (`controller/controller.go:334-336`, geöffnet in `openStores`
  `:682-687`), mit `GetSetting`/`SetSetting`/`DeleteSettings`
  (`store/settings.go:54`, `:85`, `:131`). Er schreibt dort schon eigene Schlüssel:
  `controller.ca` (`controller/controller.go:503`), `controller.ownnode`
  (`controller/ota_provider.go:248`, `:258`). Das schmale Interface gibt es bereits:
  `ca.Settings` (`controller/ca/persist.go:86-91`).
- `client.Store` (`controller/client/store.go:18-39`) ist der Attribut-Cache je Knoten
  — für Consents ungeeignet.
- Reihenfolge beim Start: Registry wird wiederhergestellt (`controller/controller.go:603`),
  dann `openOTA` (`:624`), dann `startOTA` (`:632`) → `Manager.Start`. Die Peers
  gespeicherter Consents sind bei `Start` also in der Registry; das „ErrNoNode vor
  geladener Registry"-Problem der Issue entsteht nur, wenn der *Host* lädt.
- Fabric-Index ist stabil über Neustarts: er steht im Fabric-Record
  (`controller/commissioner/fabric.go:355-359`). `Peer` (`= exchange.PeerAddress`,
  `manager.go:31`) taugt als Schlüssel auf Platte.
- Consents sind kein Geheimnis: `sealedSettings` (`store/seal.go:293-302`) bleibt
  unberührt, also auch E14 (Geheimnis am Wert markiert) nicht betroffen.

### Formempfehlung
**Das Modul persistiert selbst, im Store des Controllers; kein `ConsentStore` in
`OTAConfig`.**
- `softwareupdate.Config.Consents ConsentStore` (schmaler Port der unteren Schicht):
  `Load(ctx) ([]StoredConsent, error)`, `Save(ctx, []StoredConsent) error`;
  `StoredConsent{Peer; Target; FailedAt time.Time}`. `nil` = nur im Speicher (Tests,
  direkte Nutzer von `softwareupdate.New`).
- `controller.openOTA` gibt eine Implementierung über `c.st` unter einem
  Settings-Schlüssel (Vorschlag `controller.ota.consents`, JSON). `OTAConfig` bekommt
  **kein** neues Feld; `Controller.Erase` löscht den Schlüssel mit.
- `Start` lädt nach dem Aufheben der Unterdrückung: Consent eines Peers, den die
  Registry nicht kennt → verworfen (wie `forgetGone`); Zielversion ≤ laufende Version
  → verworfen (wie `completeUpdateLocked`); `failedAt` bleibt, `scheduleExpiryLocked`
  rechnet die Restzeit; sonst einreihen wie `storeConsentLocked`.
- Speichern: „dirty"-Marke unter `m.mu`, Snapshot in `unlock()`, `Save` nach der
  Freigabe, serialisiert mit Sequenznummer (ein älterer Snapshot überschreibt keinen
  neueren). Ein `Save`-Fehler wird geloggt, die Änderung bleibt im Speicher gültig.
- Warum beste Architektur: der Controller besitzt bereits Datenbank und Sealer — ein
  Host-Port wäre eine zweite Persistenz neben der ersten und verlangte vom Embedder,
  was nur das Modul korrekt kann (Regel von E14). Kein neues Feld an der Fassade
  heißt: PR D/E14 und E16 (`softwareupdate.New` wird controller-intern) brechen
  hier nichts mehr; der Port `ConsentStore` wird mit E16 einfach intern.

### Register-Entwurf (Ahead of matter.js)
| Entry | matter.js marker | marker file | marker text | Behaviour source | surface |
| --- | --- | --- | --- | --- | --- |
| BD-Matter-OTAManager-ConsentsPersist | presence, `SUM.ts:1558` at `db91886c` | `packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts` | `"The consents are not persisted."` | this module (no reference; chip has no update manager of this kind — unverifiziert) | no |

Eintrag (ein Absatz): matter.js hält Consents nur im Speicher (`SUM.ts:1557-1558`,
`:2211-2218` at `db91886c`). Der Controller schreibt sie mit `failedAt` in seinen Store
und lädt sie bei `Start`; ein Consent ist ein ausdrücklicher Nutzerakt, den ein
Neustart mitten im Update nicht widerrufen soll. Geladen wird nach den Regeln, die
auch zur Laufzeit gelten (Peer weg → verworfen, Version erreicht → verworfen,
24-h-Frist läuft weiter).

---

## #706 — periodischen Check abschalten

### Referenz
- matter.js am Pin hat **keinen** Aus-Wert (die Issue ließ das offen — jetzt gelesen):
  `#nodeOnline` plant den ersten Check immer, 5–10 min (`SUM.ts:284-293`);
  `#initializeUpdateCheck` startet danach den periodischen Timer mit
  `state.updateCheckInterval` (`SUM.ts:359-372`); Default `Hours(24)` (`SUM.ts:2146-2147`).
  Keine Prüfung des Werts gefunden.
- matterjs-server `ef286b01`,
  `packages/ws-controller/src/controller/ServerSoftwareUpdateManager.ts:19-24`:
  `checkForUpdates()` kehrt bei `state.checkOnRequestOnly` sofort zurück; State
  `:27-31`, Default `false`. Gesetzt aus `disableAutoSubscription`
  (`…/ControllerNode.ts:141-143`). **Bestätigt.**
- **Präzisierung zur Issue:** dort bleiben die Timer bestehen und laufen leer; und weil
  `checkForUpdates` = `queryUpdates` + `#cleanupObsoleteUpdates` ist
  (`SUM.ts:722-725`), entfällt mit dem Check auch das **Aufräumen** gespeicherter
  Images — so steht es im Doc der Klasse (`ServerSoftwareUpdateManager.ts:10-11`). Die
  Issue-Aussage „the obsolete-image cleanup on a check stay[s]" trifft auf
  matterjs-server nicht zu. Auch ein direkter Aufruf von `checkForUpdates()` tut dort
  nichts.

### Go-Ist bei `main`
- `Config.UpdateCheckInterval`, 0 = Default (`manager.go:218-220`); `New` setzt 24 h
  (`:598-600`); `Start` plant den ersten Check (`:612-629`); `scheduleCheck` (`:651-665`).
- `CheckForUpdates` = Abfrage + `cleanupObsoleteUpdates` (`:1731-1740`);
  `QueryUpdates` räumt nicht auf (`:1802ff`). `forgetGone` hängt am vollen Check (`:1835-1837`).
- `OTAConfig.UpdateCheckInterval` `controller/ota.go:46`, durchgereicht `:100`.
- Ein negativer Wert wird heute nicht abgewiesen und geht unverändert an
  `clock.AfterFunc` (`:655`).

### Formempfehlung
**Versiegelter Policy-Typ, ersetzt `UpdateCheckInterval` (Bruch, kein Alias).**
```go
// CheckPolicy says when the manager checks for updates on its own.
type CheckPolicy struct{ /* unexported */ }   // zero value: every 24 h
func CheckEvery(d time.Duration) CheckPolicy  // d > 0, sonst Fehler aus New
func CheckOnRequestOnly() CheckPolicy
```
Feld `UpdateCheck CheckPolicy` in `softwareupdate.Config` und `controller.OTAConfig`.
- On-request: `Start` plant keinen Check-Timer (auch nicht den ersten); Ankündigungen,
  Queue, Provider, `QueryUpdates`, `ForceUpdate` unverändert. Ein ausdrücklicher
  `CheckForUpdates`-Aufruf läuft samt Aufräumen — der Host hat gefragt.
- Doc des Felds nennt die Folgen: kein automatisches Aufräumen gespeicherter Images
  und kein `forgetGone` ohne Aufruf des Hosts.
- Warum beste Architektur: ein negativer `Duration` als „aus" ist eine Konvention im
  Wertebereich, ein Bool neben dem Intervall erlaubt widersprüchliche Zustände; der
  versiegelte Typ macht beide unmöglich und lässt Platz für weitere Policies, ohne
  die Fassade nochmals zu brechen. Vorbild im Modul: `attestation.Policy` mit
  `Accept()`/`Reject()` (`controller/attestation/policy.go:18-34`).

### by_design-Entwurf (gewöhnliche Abweichung, opt-in)
`BD-Matter-OTAManager-CheckOnRequestOnly`: matter.js prüft immer periodisch
(`SUM.ts:284-293`, `:359-372`, `:2146-2147` at `db91886c`) und kennt keinen Aus-Wert.
`CheckOnRequestOnly()` plant keinen Check, wie matterjs-servers `checkOnRequestOnly`
(`ServerSoftwareUpdateManager.ts:19-24`, `ControllerNode.ts:141-143` at `ef286b01`);
anders als dort läuft ein ausdrücklicher `CheckForUpdates` und räumt auf. Der Default
ist matter.js. — Die Issue sagt „keine Zeile"; nach CLAUDE.md ist matterjs-server
keine Autorität, also gehört die Zeile hinein.

---

## #707 — `Images.StoreFrom`

### Referenz am Pin
- matter.js speichert aus einem Stream — **bestätigt** (Issue: „unverified"):
  `store(stream: ReadableStream<Uint8Array>, updateInfo, mode)` `DCL.ts:562-567`;
  schreibt per `fileDesignator.writeFromStream(stream)` `:592`, liest zurück und prüft
  `#verifyUpdate` `:595` (`:409-429`), Metadaten `:597`, löscht Datei und Metadaten
  bei Fehler `:602-614`.
- Der Dateiname kommt dort aus `updateInfo` (`:577-579`), nicht aus dem Header;
  `updateInfo` ist Pflicht.
- `updateInfoFromStream(stream, otaUrl, options)` liest nur den Header `DCL.ts:862-922`.

### Go-Ist bei `main`
- `Store(ctx, image []byte, mode, info *UpdateInfo)` `images.go:519-531`: prüft
  **vor** dem Schreiben (`checkImage` `:536-547` = `otaimage.ValidateFile` mit
  `storeValidation(info)` + `verifyHeader`), Name aus dem **Header** (`:524`),
  Namenssperre (`:525-529`), dann `store` (`:550-567`: `forgetOrigin`, `Put`,
  `recordMeta`, `recordOrigin`).
- `BlobStreamer`/`BlobWriter` `images.go:142-164` (`Commit` ersetzt, `Abort` verwirft).
- Ledger-Pfad `downloadInto` `:1163-1190` schreibt, committet, prüft dann
  (`verifyStored` `:1194-1208`) und löscht bei Fehler; `verifyStored` dereferenziert
  `*info.ledger` (`:1200`) — für ein lokales Image ohne Record nicht aufrufbar.
- `otaimage.ValidateFile(r io.Reader, …)` streamt (`io.Copy`, kein `ReadAll`;
  `bdx/otaimage/otaimage.go:331-368`, `:374-390`); `ReadHeader` liest höchstens
  Präfix + `MaxHeaderSize` = 1024 (`:257`, `:274-303`) und gibt die Rohbytes zurück.
- `UpdateInfoFromURL` verweigert Nicht-HTTP(S) und offline `images.go:1306-1312`.

### Formempfehlung
**`StoreFrom(ctx context.Context, r io.Reader, mode Mode, info *UpdateInfo) (StoredImage, error)` — Reader, kein Blob-Name.**
- Ablauf auf einem `BlobStreamer`: `otaimage.ReadHeader(r)` → Name aus dem Header →
  Namenssperre → `forgetOrigin` → `CreateBlob` → Headerbytes schreiben, den Rest über
  `io.TeeReader` durch `otaimage.ValidateFile(storeValidation(info))` in den Writer →
  `verifyHeader` → erst dann `Commit`; bei jedem Fehler `Abort`. Danach `recordMeta`,
  `recordOrigin` wie `store`.
- **Abweichung vom Issue-Vorschlag** („Commit, dann `verifyStored`"): Prüfen *vor*
  `Commit` ist ein Durchlauf, zeigt nie eine ungeprüfte Datei (kein `hide` nötig) und
  lässt — wie `Store` heute — ein vorhandenes gutes Image gleichen Namens bei einem
  abgelehnten Upload unberührt. `verifyStored` passt ohnehin nicht (`*info.ledger`).
- Ohne `BlobStreamer`: `io.ReadAll` + `Store`. `StoreFrom` begrenzt die Größe nicht
  selbst; das Doc sagt, dass der Aufrufer `r` begrenzt.
- `Store` bleibt (Bytes im Speicher sind ein legitimer Eingang) und verweist im Doc
  auf `StoreFrom`. `UpdateInfoFromBlob` **nicht** bauen: `UpdateInfoFromImage(r, …)`
  (`images.go:1265`) liest den Header schon aus jedem Reader.
- Warum beste Architektur: ein Blob-Name als Quelle verlangte ein Umbenennen im
  `Blobs`-Port (gibt es nicht) und machte die Staging-Datei des Hosts zum Vertrag;
  der Reader ist die Form von matter.js (`DCL.ts:562-567`) und von Go, und sie hängt
  an keiner Store-Form, die PR D ändert.

### by_design
Keine neue Zeile nötig: `Store` prüft schon heute vor dem Schreiben, matter.js danach
(`DCL.ts:590-614`); falls dazu noch kein Eintrag besteht, deckt
`BD-Matter-OtaImageDigestAtStore` (zitiert in `images.go:568-580`) die Prüfung ab —
Opus prüft, ob die Reihenfolge dort schon steht (unverifiziert).

---

## #708 — `AllowLocalImages`

### Referenz am Pin — **die Issue-Aussage ist am Pin falsch**
- Die Issue: „matter.js offers [local images] in the check and refuses them at
  QueryImage without test images (`DclOtaUpdateService.ts:311-322`,
  `SoftwareUpdateManager.ts:410`)". Das gilt bei **`v0.18.0`** (dort gelesen: der Check
  überspringt nur `mode === "test"`, QueryImage verlangt
  `mode === "prod" || allowTestOtaImages`).
- Am Pin `db91886c` sind beide Seiten gleich und sperren lokale **und** Test-Images
  hinter demselben Schalter:
  - `#includeNonProductionImages` = `state.allowTestOtaImages` `SUM.ts:649-655`;
  - QueryImage: `findApplicable({… includeNonProductionImages})` `SUM.ts:685-690`;
  - Check: `isProduction: this.#includeNonProductionImages ? undefined : true`
    `SUM.ts:884`, daraus `includeNonProductionImages: isProduction !== true`
    `DCL.ts:318-324`;
  - Filter `includeNonProductionImages || mode === "prod"` `DCL.ts:394-401`;
  - Doc: „Stored test-net and local images are only offered while it is true"
    `SUM.ts:224-226`; State `allowTestOtaImages = false` `SUM.ts:2143-2144`.
- Aufräumen: lokale Dateien bleiben immer („user-managed"), Test-Dateien gehen, wenn
  der Schalter aus ist `SUM.ts:728-733`, `:754`, `:762`.
- Einen eigenen Schalter für lokale Images hat matter.js am Pin **nicht**.

### Go-Ist bei `main` (spiegelt den Pin)
- `AllowTestImages` „also offers test-net and local images" `manager.go:214-217`.
- Check: `IsProduction = true`, wenn aus `manager.go:1932-1936`; QueryImage:
  `storedCandidates` → `Images.applicable(…, m.cfg.AllowTestImages)` `:1719-1721`.
- `applicable` filtert `!includeNonProduction && st.Mode != ModeProd`
  `images.go:924-929`; `CheckOptions.IsProduction` koppelt Ledger-Wahl und
  Stored-Filter `images.go:839-849`, `:864`, `:883-889`.
- `cleanupObsoleteUpdates` lässt lokale Images stehen `manager.go:1769-1771`.

### Formempfehlung
**`AllowLocalImages bool` in `softwareupdate.Config` und `OTAConfig`, Default aus;
die zwei Schalter sind unabhängig.**
- `AllowTestImages`: Test-Net-Ledger + gespeicherte Test-Images. `AllowLocalImages`:
  gespeicherte lokale Images. Check und QueryImage wählen weiter durch **eine**
  Funktion (`Images.applicable`), die statt des Bools die zugelassenen Modi bekommt.
- `CheckOptions` (öffentlich) braucht dafür ein eigenes Feld, z. B.
  `IncludeLocal bool` („auch bei `IsProduction` true"); `IsProduction` behält seine
  Ledger-Bedeutung.
- Aufräumen unverändert.
- Warum beste Architektur: Herkunft „vom Host geliefert" und „vom Test-Ledger" sind
  zwei verschiedene Vertrauensfragen; ein Schalter je Frage, keiner impliziert den
  anderen. Default aus ist matter.js' Verhalten für den Nullwert.
- **Folge, die der Owner sehen muss:** unabhängig heißt, `AllowTestImages: true`
  allein bietet lokale Images **nicht mehr** an (heute und in matter.js schon).
  matter.js' `allowTestOtaImages = true` entspricht dann beiden Schaltern. Betroffen
  im Modul: `examples/reference-controller/cli/self.go:38`,
  `docs/getting-started/controller.md:961-971`. → offene Entscheidung 2.

### by_design-Entwurf (gewöhnliche Abweichung; ersetzt den Text der Issue)
`BD-Matter-OTAManager-LocalImagesOwnGate`: matter.js bietet gespeicherte lokale und
Test-Net-Images gemeinsam nur mit `allowTestOtaImages` an, im Check wie bei QueryImage
(`SUM.ts:649-655`, `:685-690`, `:884`; `DCL.ts:318-324`, `:394-401` at `db91886c`).
Hier hat das lokale Image einen eigenen Schalter, `AllowLocalImages`: ein Host, der
ein Produktions-Image des Herstellers selbst liefert, muss dafür nicht das
Test-Ledger zulassen. Beide Schalter an = matter.js mit `allowTestOtaImages`.

---

## #709 — drei Doc-Kommentare

Alle drei am Stand `main` bestätigt:
1. `controller/softwareupdate/doc.go:22-27` „on a node of its own on the fabric" —
   falsch: der Provider läuft unter der Identität des Controllers
   (`controller/ota.go:26-37`), Endpoint `OTAProviderEndpoint = 2`
   (`controller/serve.go:57-65`), gemountet `controller/serve.go:147-148`.
2. `images.go:30` „controller/dcl (dcl.OTAVersions)" — `OTAVersions` liegt in `dcl`
   (`dcl/ota.go:76`; Import `images.go:25`). Achtung: ein Paket `controller/dcl`
   **gibt es** (`controller/dcl/certstore.go:4`), es hält nur nicht `OTAVersions`.
3. `controller/ota.go:39-41` nil `Images` „offers local images only" — mit
   `AllowTestImages` aus bietet es keins (`manager.go:1932-1936`,
   `images.go:924-929`). **Mit #708 im selben PR** wird der Satz gegen den neuen Stand
   geschrieben: ein Speicher ohne Ledger findet nur, was der Host ablegt; ein lokales
   Image nur mit `AllowLocalImages`.

Zusätzlich fällig im selben PR: `manager.go:2319` („not persisted", #705),
`manager.go:214-217` (#708), `manager.go:218-220` (#706), `images.go:511-518`
(Verweis auf `StoreFrom`, #707).

---

## Offene Owner-Entscheidungen (für den Wizard)

1. **#705 — wer persistiert?**
   - **(Empfehlung) Das Modul im Store des Controllers, immer wenn OTA an ist; kein
     Feld in `OTAConfig`.** Beste Architektur: eine Persistenz, null Verdrahtung,
     kein zweiter Bruch in PR D/E16. Folge: go-fabric-server braucht keinen eigenen
     Consent-Store in `server.json`.
   - Wie oben, aber opt-in (`OTAConfig.PersistConsents bool`) — hält den Default bei
     matter.js, kostet einen Schalter ohne erkennbaren Nutzer.
   - `OTAConfig.Consents ConsentStore` beim Host (Vorschlag der Issue) — zweite
     Persistenz neben der Datenbank; nicht die beste Architektur.
2. **#708 — impliziert `AllowTestImages` weiter lokale Images?**
   - **(Empfehlung) Nein, zwei unabhängige Schalter** (Bruch: wer heute mit
     `AllowTestImages` lokale Images anbietet, setzt zusätzlich `AllowLocalImages`;
     CHANGELOG + Migration der vier Konsumenten). Beste Architektur: ein Schalter je
     Vertrauensfrage.
   - Ja, lokal = `AllowLocalImages || AllowTestImages` — kein Bruch, näher an
     matter.js, aber der alte Schalter behält eine Nebenbedeutung.
3. **#706 — Feldname/Bruch:** `UpdateCheck CheckPolicy` ersetzt
   `UpdateCheckInterval` **(Empfehlung, entspricht der Owner-Form vom 2026-12-05)**;
   Alternative: `UpdateCheckInterval` behalten und nur den Typ wechseln (Name passt
   dann nicht mehr zu „on request").
4. **#706 — `CheckForUpdates` im On-request-Modus:** **(Empfehlung) läuft und räumt
   auf**; Alternative: tut nichts, wie matterjs-server (`…Manager.ts:19-24`).

Aus der Issue #705 beantwortet, keine Entscheidung nötig: Consent überlebt eine
Neu-Kommissionierung nicht (anderer Peer; `SUM.ts:319-327`); `Peer` ist der richtige
Schlüssel (Fabric-Index persistiert, `commissioner/fabric.go:355-359`).

## Unverifiziert
- Ob die vier Konsumenten `softwareupdate.New`, `UpdateCheckInterval`,
  `AllowTestImages`, `CheckOptions` direkt nutzen — nicht gegrept (Aufgabe des
  Koordinators, mit Commit je Repo).
- Wie die Modul-Uhr (`clock.AfterFunc`) einen negativen Abstand behandelt — nicht
  gelesen; nur gemessen, dass `New` ihn nicht abweist.
- Ob connectedhomeip ein Gegenstück zu persistierten Consents hat — nicht gelesen;
  die Registerzeile nennt deshalb „this module" als Quelle.
- Ob `by_design.md` die Reihenfolge „prüfen vor schreiben" von `Store` schon
  festhält — nur die Fundstellen gegrept (`by_design.md:6321`), nicht gelesen.
- `Controller.Erase`: welche Settings es heute einzeln löscht — nur der Doc-Kommentar
  gelesen (`controller/erase.go:14-19`); ob ein neuer Schlüssel automatisch mitgeht,
  prüft der Implementierer.
- matter.js-Tests zu #706–#708 (welche zu portieren sind) — nicht gesucht.

## Owner-Entscheidungen (2026-12-06, Wizard) — bindend

Stichprobe Koordinator: `SoftwareUpdateManager.ts:1558`, `:649-655` (matter.js `db91886c`), matterjs-server
`ServerSoftwareUpdateManager.ts:19-24`, `controller/controller.go:334-336` (main) stimmen.

1. **#705:** Das Modul persistiert die Consents selbst im Controller-Store (Settings-Schlüssel), immer wenn OTA an
   ist, ohne Feld in `OTAConfig`; die untere Schicht bekommt den schmalen Port `softwareupdate.Config.Consents`.
   Ahead-of-matter.js-Registerzeile (Marker `SoftwareUpdateManager.ts:1558`).
2. **#708:** Zwei unabhängige Schalter; `AllowTestImages` bietet lokale Images nicht mehr an (Bruch, CHANGELOG mit
   Migration; Beispiel und `docs/getting-started/controller.md` ziehen mit). by_design-Zeile (matter.js: ein Schalter).
3. **#706:** `UpdateCheck CheckPolicy` ersetzt `UpdateCheckInterval` (Nullwert 24 h, `CheckEvery(d)`,
   `CheckOnRequestOnly()`).
4. **#706:** Ein ausdrücklicher `CheckForUpdates` läuft im On-request-Modus und räumt auf; by_design-Zeile
   (matterjs-server tut dort nichts, `ServerSoftwareUpdateManager.ts:19-24`).
