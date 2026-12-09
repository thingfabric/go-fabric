# Faktennotiz PR D, Welle 1, D3 „Geheimnis am Wert" — Sicherheits-Read

Gelesen 2026-12-08. Go: Branch `wave/2026-12-08-pr-d` @ `7803e0e40`, D3 = `git diff 485bc4010 pr-d-d3`
(`pr-d-d3` @ `73a766443`). matter.js @ `db91886cbe`, connectedhomeip @ `6170af8461b` (beide per `rev-parse`).
Zeilen ohne Zusatz gelten für den Wellen-Branch. **Nichts ausgeführt** (Guard-Lauf im Baum): jede Aussage ist
Lektüre; wo Laufzeitverhalten gemeint ist, steht „ungeprüft".

## 1. Settings-Port — **hält**, zwei Korrekturen (niedrig)

- Alte Liste (`485bc4010:store/seal.go:296-309`): 8 Schlüssel + Präfix `jointfabric.datastore:`. Sie steht
  unverändert als `legacySecretSettings` / `legacySecretSettingPrefixes` (`store/seal.go:295-308`), nur noch für den
  Upgrade-Schritt (`sealClearSettings` `:1077-1092`, `clearSecretTable` `:543`).
- Deklarationen als `SecretSetting`: `store/doorlock.go:21`, `store/icd_cipher.go:28`,
  `cluster/core/network_commissioning_wifi.go:174`, `cluster/core/operational_credentials_pending.go:28`, `:32`,
  `controller/ca/persist.go:110`, `:122` (`.fabric`), `node/node.go:752`, `cluster/jointfabric/datastore.go:313`.
- Der Test zählt wirklich die alte Liste auf, nicht sich selbst: `TestModuleSecretSettingsAreDeclared`
  (`store/seal_upgrade_steps_internal_test.go:335-362`) läuft über `legacySecretSettings` und verlangt je Eintrag eine
  Deklaration, die `moduleSecretSettings` (`:198-322`) per AST aus den Nicht-Test-Quellen liest. Grenzen: (a)
  `controller.ca.fabric` ist ein Textvergleich der Deklarationszeile (`dynamicSecretSettings` `:184-191`), (b) der Test
  beweist „es gibt eine Secret-Deklaration des Namens", nicht „kein Aufrufer benutzt den Namen als `Setting`" — das
  fängt erst die Zeile (nächster Punkt), (c) `examples/`, `store/storetest`, `controller/client` sind ausgenommen
  (`:226`).
- Zeile ist Wahrheit: Lesen `store/seal.go:347-356` (versiegelt + `Setting` → `ErrSettingKind`; Klartext +
  `SecretSetting` + Sealer → `ErrUnseal`); Schreiben `store/settings.go:151-154` (`WHERE sealed = 0 OR
  excluded.sealed = 1`), `:172-176`, `:182-187`; `CreateSetting` über versiegelter Zeile endet im selben Lesepfad
  (`:297`). Belegt durch `store/seal_kind_test.go:73-115`.
- AAD unverändert Tabelle/Spalte/Schlüsselname: `store/seal.go:335` (seal), `:368` (open); Test `seal_kind_test.go:109-114`.
- Ohne Sealer: versiegelte Zeile → `ErrNoSealer` (`store/seal.go:361-363`), Geheimnis in markierte DB →
  `ErrNoSealer` (`store/settings.go:142-144`, `store/seal.go:507-520`) — wie `485bc4010:store/settings.go:68-76` und
  `485bc4010:store/seal.go:343-345`. Einzige Abweichung: versiegelte Zeile über einen `Setting`-Schlüssel ohne Sealer
  ist jetzt `ErrSettingKind` statt `ErrNoSealer` (Reihenfolge `store/seal.go:349` vor `:351`); beides fail-closed.
- Restrisiko, entwurfsbedingt (A-E14a/b), kein Defekt: `DeleteSettings` löscht jede Zeile unabhängig von der Art
  (`store/settings.go:326`); ein Schlüssel, der seine Secret-Art verliert, schreibt nach einem Löschen (Factory-Reset)
  Klartext. Vor D3 verhinderte das die Namensliste.
- **Korrektur K1:** `store/seal.go:291` nennt `TestLegacySecretSettingsAreDeclaredSecret` — den Test gibt es nicht
  (grep über den Baum: nur diese Zeile); er heißt `TestModuleSecretSettingsAreDeclared`.
- **Korrektur K2:** `createSetting` ruft `key.Name()` (`store/settings.go:275`) vor der Nil-Prüfung (`:278`) → ein
  nil-Schlüssel ist eine Panik statt des Fehlers, den `SetSetting` (`:161`) und memstore
  (`store/memstore/memstore.go:985-987`) geben. Nur memstore hat den Test (`store/memstore/settings_key_test.go:31`).
  Per Lektüre, nicht ausgeführt.
- **Korrektur K3 (CHANGELOG):** `ca.SettingStore` mit eigenem `Key` ist jetzt `SecretSetting`
  (`controller/ca/persist.go:114-119`); vor D3 versiegelte der Store nur die Default-Namen
  (`485bc4010:store/seal.go:302-303`), ein eigener Key lag also unter einem Sealer im Klartext. Nach D3: `ErrUnseal`
  beim Laden, kein Upgrade-Schritt des Moduls (die Altliste kennt nur die Default-Namen). `CHANGELOG.md:31` nennt das
  nicht. Wirkung: grep `SettingStore{` in openccu-loom `62595cf9`, go-ha2fabric `67e3fc0`, go-fabric-ui `316c50c`,
  go-fabric-server `0a18d37` — kein Treffer; im Modul nur Default-Key (`controller/controller.go:498`,
  `examples/reference-controller/cli/stack.go:140`).

## 2. `CreateSetting`-Atomarität — **hält** (Laufzeit ungeprüft)

- sqlite: eine Transaktion, zuerst ein Schreibbefehl (`store/settings.go:265-277`, Muster `store/fabric.go:184-189`),
  dann `INSERT … ON CONFLICT DO NOTHING` (`:285`), bei „nicht erstellt" Lesen in derselben Transaktion (`:297`),
  Commit `:303`. `busy_timeout(5000)` (`store/sqlite.go:29`). Dass ein `UPDATE` ohne Trefferzeile die Schreibsperre
  nimmt, ist SQLite-Semantik und hier nicht gemessen; die Tests dafür: `store/storetest/storetest.go:795-815`
  (ein Port, 8 Ersteller) und `cluster/lock/doorlock_key_race_test.go:41` mit „two stores over one database"
  (`store.New(db)` zweimal). Schlägt die Sperre fehl, ist das Ergebnis ein Fehler, kein zweiter Schlüssel.
- memstore: unter dem einen Mutex (`store/memstore/memstore.go:984-995`).
- Weitere Implementierungen: keine (grep `func (.*) CreateSetting`: nur diese zwei; Port
  `store/port.go:281`, generiert `cluster/spec/doorlock/server_gen.go:915`).

## 3. `sqlstore` v4 / `NewSealed` — **hält**, drei Korrekturen (niedrig)

- Gleiche Geheimnismenge wie v3: v3 `485bc4010:controller/client/sqlstore/seal.go:53-57` mit
  `sqlstore.go:67-70` (Onboarding 0xFFFFFFFC/0, ICD 0xFFFFFFFD/0 und /1) = v4-CASE
  (`migrations/v4.up.sql:29-33`) = `v3Entry` (`seal.go:61-70`) = Feldnummern des Clients
  (`controller/client/icd.go:44-45`, `onboarding.go:30`, Aufteilung `icd.go:634`, `onboarding.go:435`, Schlüssel
  `entries.go:29`, `:31`).
- Neu-Bindung erst nach Schlüsselprüfung: markiert `sqlstore.go:171` (Canary) vor `:174` (Move); unmarkiert
  `:273` (ein versiegelter Wert) vor `:276`. Jeder einzelne Wert muss zudem unter der alten AAD öffnen
  (`seal.go:241-244`), sonst Rollback. Versiegeln unter Entry-AAD und Löschen der alten Zeile in einer Transaktion
  (`seal.go:246-255`); kein Verlust-Fenster gefunden.
- Einmaligkeit: `Upgrade` führt v4 nur ohne Marke aus (`schema.go:86-94`), v4 schreibt sie zuletzt
  (`v4.up.sql:47`); nichts außer v4-Down löscht sie (grep `DELETE FROM matter_client_metadata`: nur Canary und
  Scrub-Marke, `seal.go:32`, `:473`, `sqlstore.go:153`). Test `v4_upgrade_internal_test.go:171` (Apply und
  Migrations). `Upgrade` läuft ohne Transaktion (`schema.go:91`); die Anweisungen sind wiederholbar
  (`INSERT OR IGNORE`, dann `DELETE`), ein Abbruch vor der Marke wiederholt nur.
- Gemeldetes Attribut → `matter_client_entries`: nein. Schreibpfade in die Tabelle: `SaveEntries` (nur feste
  Schlüssel, `controller/client/entries.go:26-31`, Aufrufer `node.go:452`, `record.go:806`, `network.go:338`,
  `icd.go:634`, `onboarding.go:435`); v4-SQL einmal; `moveSealedV3Values` nur `sealed = 1` (`seal.go:213`) — und
  `Save` schreibt seit v4 ausschließlich `sealed = 0` (`sqlstore.go:466-467`), ein Gerät kann also keine versiegelte
  Zeile erzeugen. Rest: Zeilen, die ein Gerät **unter v3** auf die Pseudo-Cluster gemeldet hat, wandern beim
  einmaligen Move mit — das ist #36 selbst, nicht unterscheidbar.
- Klartext-Fenster: keines gefunden. Unter Sealer versiegelt `writeEntry` (`entries.go:172-180`); ohne Sealer in
  markierter Registry abgelehnt (`:159-162`, `seal.go:177-187`); Klartext-Altfelder versiegelt das erste
  `NewSealed` (`sqlstore.go:279-308`, Scrub geschuldet `:312-315`), in markierter Registry abgelehnt (`:177-181`).
  `New` ohne Sealer über noch nicht verschobenen v3-Werten: `Load` → `ErrNoSealer` (`sqlstore.go:328-329`).
- v4-Down: fail-closed über CHECK auf einer Temp-Tabelle (`v4.down.sql:11-17`), vor jeder Datenänderung. Vollständig
  für die sechs Entry-Namen (`:19-45`). Dass der Treiber bei mehreren Anweisungen am ersten Fehler abbricht, ist
  nicht gemessen; ein Test nur für den Klartext-Weg (`v4_upgrade_internal_test.go:145`), **keiner für die
  Ablehnung** gefunden (grep `^func Test.*Down`).
- **Korrektur K4:** Test „v4 Down lehnt bei versiegeltem Entry ab und lässt die Datenbank unverändert" fehlt.
- **Korrektur K5:** `sqlstore/seal.go:319` „db must carry schema v3" — `checkSchema` verlangt v4 (`:264-275`).
- **Korrektur K6 (niedrig):** `Save` mit nil-Wert (`sqlstore.go:439`) und `EraseCluster`/`EraseEndpoint`
  (`:498-505`) löschen auch eine noch versiegelte v3-Zeile ohne Sealer-Prüfung; `writeValue` lehnt dort ab
  (`:465-475`). Erreichbar nur mit `New` über einer v3-versiegelten Registry, und dort scheitert schon `Load`;
  Folge wäre Verlust, kein Leck. Entweder angleichen oder im Kommentar `:461-464` sagen.

## 4. DoorLock — **hält**

- Keine Paket-Map: `cluster/lock/keylock.go` gelöscht; Erzeugung über `CreateSetting`
  (`doorlock_server.go:531`), Verlierer übernimmt den gespeicherten Schlüssel und nimmt die Records neu
  (`:538-544`).
- R4-store-4201: `takeRecordsUnder` vor `CreateSetting` (`:525-531`); ein abgelehnter Start kehrt bei `:526` zurück.
  `New` verwirft den Server bei Fehler (`:432`), der gesetzte `s.cipher` (`:553`) wird also nicht wiederverwendet.
- Test-Decrypt bleibt: `:571-575`.
- #21: Feld `base` (`485bc4010:…doorlock_server.go:391`, `:430`, `:1029`) ist weg (grep `s.base`, `base:` leer);
  jede Timer-Aktion bekommt einen eigenen Context (`:348`, Aufrufer `:1033`, `users.go:344`). Verbleibendes
  `context.Background()` `:997` ist ein lokaler Lesezugriff, nicht gespeichert.

## 5. Koordinator-Entscheidungen

- **(a) strikt `ErrUnseal`, kein Auto-Adopt im Store — bestätigt.** Der Store kann nicht wissen, ob eine
  Klartextzeile älter ist als die Deklaration; Adoption machte „markierte DB nimmt nie Klartext an"
  (`sqlstore.go:89-90`, `store/seal.go:543`) für Host-Schlüssel ungültig. Ehrlich eingeordnet: Integrität gegen
  einen Schreiber der Datei leistet das Siegel ohnehin nicht — wer die Canary-Zeile löscht, bekommt die Adoption der
  Altschlüssel (`sqlstore.go:92-94` sagt es selbst). Strikt ist trotzdem die richtige Form.
  **Aber:** `getSecretSetting` (`examples/reference-bridge/tls.go:52-64`) *ist* Auto-Adopt, dauerhaft und stumm: bei
  jedem Start, nicht einmalig; wer die versiegelte Zeile durch eine Klartextzeile ersetzt, gibt dem Daemon den
  TLS-Client-Schlüssel (`tls.go:101`) bzw. den Joint-Fabric-Administratorschlüssel (`jointfabric.go:139`) vor.
  `docs/guides/persistence.md:304-310` sagt „reads it once" — der Code tut es bei jedem `ErrUnseal`.
  **Korrektur K7:** einmalig machen (Host-Marke) oder mindestens loggen und Kommentar/Doku an das tatsächliche
  Verhalten angleichen; das Beispiel wird kopiert.
- **(b) v4-Down lehnt mit versiegelten Entries ab — bestätigt.** Die Entry-AAD bindet den Entry-Namen
  (`sqlstore/entries.go:21-30`); zurückverschoben öffnete der Wert unter der v3-AAD (`sqlstore.go:63-73`) nicht —
  Ablehnen ist die einzige Form ohne Verlust oder Entsiegeln. Test fehlt (K4).

## 6. Referenzaussagen in D3 — **hält**, eine als Schluss zu kennzeichnen

- by_design 569 (`notes/parity/by_design.md:5215`): D3 änderte nur den Go-Satz. Am Pin geprüft:
  `DoorLockServer.ts:153-164` (Schlüssel erzeugen, vorhandene Credentials verschlüsseln), `:1150`
  (`auth.decrypt` im PIN-Vergleich), `:1543-1548` (`State`), `:1574-1578` (`credentialKey`, nonvolatile),
  `LockAuth.ts:221` (`#cipher.decrypt`); chip `door-lock-server.h:1201-1203`, `LockEndpoint.cpp:280-281`
  (memcpy Klartext), `:608-611` (Klartextvergleich). Stimmen. `Cipher.ts`, `Crypto.ts`, `Ccm.ts` nicht gelesen
  (**ungeprüft**, von D3 nicht berührt).
- `SettingsInStore` (`by_design.md:3904-3912`): `NetworkClient.ts:501-529` nennt `defaultSubscription`,
  `isDisabled`, `autoSubscribe`, `maxEventNumber` (Datei liegt unter `packages/node/src/behavior/system/network/`).
  Stimmt; D3 änderte nur den Go-Teil.
- Neue Kommentarzeile `cluster/lock/doorlock_server.go:328-330`: „as matter.js's dispose lets a running relock end,
  `DoorLockServer.ts:182-189`". Die Zeilen sind `[Symbol.asyncDispose]`: Auto-Relock-Timer und Expiry-Timer
  stoppen, `super` rufen. Dass ein *laufender* Relock zu Ende läuft, steht dort nicht — es ist der Schluss aus dem
  Fehlen eines Abbruchs. **Korrektur K8:** als Schluss formulieren („stops the timers and aborts no running
  action"). `:596` „`DoorLockServer.ts:153-155` generates 16 random bytes once" stimmt.
- Nicht D3, aufgefallen: `by_design.md:1177` zitiert `CommissioningClient.ts` „at db021da0", der Pin ist
  `db91886cbe` — nicht nachgelesen (**ungeprüft**).

## 7. Offenes [U] `general_commissioning.go` — **hält**

`cluster/core/general_commissioning.go:773-775` zitiert `GeneralCommissioningServer.ts:90-95, :101-107`. Am Pin:
`:90-95` `if (commissioner.isFailsafeArmed) { await commissioner.failsafeContext.extend(session.fabric,
Seconds(expiryLengthSeconds), …) }`; `:101-107` `new ServerNodeFailsafeContext(…, { …, expiryLength:
Seconds(expiryLengthSeconds), maxCumulativeFailsafe: … })`. `failSafeExpiryLengthSeconds` kommt in der Datei nur bei
`:40`, `:42` vor (Default 60), keine Schranke am Kommando. Ob `extend` selbst begrenzt, nicht gelesen
(**ungeprüft**); die chip-Zeilen des Kommentars ebenfalls nicht.

## 8. Nachlese Fix-Runde 2 (`git diff 058943ab6 21e093ea6`, gelesen @21e093ea6, nichts ausgeführt)

**8.1 K7 `AdoptSecretSetting` — hält, zwei Korrekturen (niedrig).**
- Einmal je Schlüssel, nur ohne Marke: Marke gelesen `store/secret_adopt.go:58`, gesetzt → `ErrUnseal` `:62-63`; Klartext
  über `Setting(key)` `:65`, Siegel + Marke in einem `SetSettings` `:71` = eine Transaktion (`store/settings.go:236-246`).
- Versiegelte Zeile, die nicht öffnet: `ErrUnseal` aus `store/seal.go:366` (base64) bzw. `:268-270` (`sealer.Open`); der
  `Setting`-Read gibt `ErrSettingKind` (`store/seal.go:348-349`) → `secret_adopt.go:66-69` gibt den ersten Fehler zurück,
  kein Schreiben. Test: `store/secret_adopt_test.go:101-108`.
- Kein Klartext-Schreiben, kein Wert im Log: einziger Schreibpfad `:71` unter `SecretSetting`; Log `:77-78` und die Fehler
  `:60`, `:63`, `:72` tragen nur `key.Name()`.
- Ohne Sealer: Klartextzeile liest (`store/seal.go:352-355` greift nur mit Sealer), `markSealedOnce` setzt keine Marke
  (`secret_adopt.go:93-95`); versiegelte Zeile → `ErrNoSealer` (`store/seal.go:361-362`), durchgereicht `:55-56`. Akzeptabel.
- `ErrSettingKind` als Erkennung: auf dem Lesepfad von `store.Store` genau eine Quelle, `store/seal.go:348-349`
  (`sealed && !key.Secret()`); die übrigen (`store/settings.go:186`, `:216`, `store/memstore/memstore.go:971`) sind
  Schreibpfade. Kein nicht-versiegelter Zustand markiert fälschlich. Für ein fremdes `Settings` gilt das nur, soweit es
  den Vertrag `store/settings.go:24-25` hält (**ungeprüft**, kein fremdes gelesen).
- Korrektur a: `secret_adopt.go:62-63` meldet „is in clear after its value was sealed" auch für eine *versiegelte* Zeile,
  die bei gesetzter Marke nicht öffnet (falscher Schlüssel, kaputtes base64) — beide kommen als `ErrUnseal` an. Fehlerklasse
  stimmt, Text irreführend; vor dem Text per `Setting`-Read unterscheiden oder neutral formulieren.
- Korrektur b: Lesen `:65` und Schreiben `:71` sind nicht eine Transaktion; ein zweiter Schreiber, der dazwischen den
  Schlüssel versiegelt setzt, wird mit dem alten Klartextwert überschrieben. Schmal (Adoption beim Start); im Doc-Kommentar
  nennen („atomar" gilt für Siegel + Marke, nicht für Lesen + Schreiben).
- Nebenbefund: der Marken-Schlüssel ist nicht reserviert (`store/settings.go:139-141` reserviert nur die Canary); jeder
  Aufrufer des Ports kann ihn setzen oder löschen. `DeleteSettings` eines einzelnen Schlüssels lässt die Marke stehen —
  das schließt (späterer Klartext → `ErrUnseal`), kein Mangel.

**8.2 Marke als Angriffsflächen-Gewinn — hält (begrenzt), Doku ehrlich.** Gegen einen Schreiber der Datei bringt sie
nichts: Marke löschen + Klartextzeile setzen wird adoptiert; ebenso ein Klartextwert vor dem ersten Adopt-Read eines
versiegelt geschriebenen Schlüssels (Marke entsteht erst beim Read, `secret_adopt.go:49-50`). Gewinn nur: aus „jede
Klartextzeile wird bei jedem Start still übernommen" wird „einmal, protokolliert, danach Fehler" — gegen Fehlbedienung,
Rückspielen einzelner Zeilen, einen Schreiber nur dieser einen Zeile. `docs/guides/persistence.md:315-317` und
`secret_adopt.go:40-44` sagen das. Der Satz davor (`persistence.md:314-315`, „a value written into the file in clear later
is refused, not taken") ist nur mit dem Folgesatz richtig; nicht einzeln zitieren. `CHANGELOG.md:16` nennt die Grenze nicht
(kein Fehler, Verweis genügt).

**8.3 K6 sqlstore — hält.** `refuseSealedValues` `controller/client/sqlstore/sqlstore.go:486-495`; nil-`Save` über
`deleteValue` `:441`, `:499-506`; `EraseCluster`/`EraseEndpoint` mit `whole=false` `:536`, `:541`, Prüfung vor dem ersten
`DELETE` in derselben Transaktion `:518-522`. `EraseNode` `whole=true` `:549` löscht alles: akzeptabel — der Knoten geht
mit seinen Geheimnissen, und ein Entfernen darf nicht am fehlenden Sealer hängen; steht in `:50-52` und `CHANGELOG.md:33`.
Test `v4_upgrade_internal_test.go:283` nicht ausgeführt.

**8.4 K3 — hält.** Ein Modul-Schritt kann den Host-`Key` nicht kennen, und `ca.Settings` (`controller/ca/persist.go:92-95`)
hat kein `SetSettings`, `SettingStore.load` kann `AdoptSecretSetting` also nicht selbst rufen: Ankündigung + Host-Schritt
ist folgerichtig. Der CHANGELOG-Aufruf (`CHANGELOG.md:32`: `store.SecretSetting(key)` und `key + ".fabric"`) deckt sich mit
`persist.go:120-128` (`key()`, `FabricKey() = key() + ".fabric"`) und dem Feldkommentar `:105-111`.

**8.5 K8 DoorLock — hält.** `cluster/lock/doorlock_server.go:329-332` gegen `DoorLockServer.ts:182-189` am Pin
(`db91886cb`, Checkout-HEAD = `parity/schema.json:7`): `#stopAutoRelockTimer()`, `timer.stop()` je Expiry-Timer, `clear()`,
`super[Symbol.asyncDispose]()` — kein Abbruch einer laufenden Aktion in diesen Zeilen; der Rest ist als eigener Schluss
gekennzeichnet.
