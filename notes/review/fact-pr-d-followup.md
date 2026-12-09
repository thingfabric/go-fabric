# Faktnotiz PR D, Folge-PR §5.3 — A-E17b, Marker `store.secret_sealed:`, #115-Rest, Zitat-Reste

- Datum 2026-12-09, Go-Zeilen gelesen bei `33e120bcf` (`followup-statuscheck-d6g`; der Zweig steht inzwischen auf
  `81676d817`, das nur `fabrictest/site.go` bewegt), matter.js `db91886cbe` (= `parity/schema.json:7`, `git rev-parse
  HEAD` gemessen), connectedhomeip `6170af8461b` (gemessen).
- „Gemessen" = an der Zeile gelesen; „ausgeführt" nur in §2 (Probe-Test per `go test -overlay`, nichts im Baum
  geändert). „Gefolgert" und **[U]** (nicht verifiziert) stehen so da. Die Spezifikation wurde nicht gelesen **[U]**.
- Kürzel: `BDBI.ts` = `packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts`,
  `val.ts` = `…/basic-information/basic-information-validators.ts`, `SMS.ts` =
  `…/scenes-management/ScenesManagementServer.ts`, `GCS.ts` = `…/general-commissioning/GeneralCommissioningServer.ts`,
  `Tx.ts` = `packages/general/src/transaction/Tx.ts`, `CIR.ts` =
  `packages/protocol/src/action/server/CommandInvokeResponse.ts`; chip `SMC.cpp` =
  `src/app/clusters/scenes-server/ScenesManagementCluster.cpp`.

## 1. A-E17b — ProductName ohne Angabe des Hosts

**Urteil: (a) „nicht servieren" ist richtig; der Vorbehalt [U] aus `plan-pr-d.md:395` ist aufgelöst. Keine
Code-Änderung.**

- matter.js: `validateBasicInfoAttributes` (`val.ts:29-57`) liest nur `uniqueId, serialNumber, vendorName,
  productLabel, manufacturingDate, vendorId, productId` (`:30`; Schnittstelle `:11-19` ohne `productName`); es wirft
  bei VendorID 0 / > 0xFFF4 (`:32-36`) und ProductID 0 (`:38-40`), warnt sonst, **setzt nichts**. `BDBI.ts`
  defaultet nur `uniqueId` (`:39-43`) und `reachable = true` (`:131`); Klassenkommentar „All attributes are optional
  except for the "reachable" attribute" (`:20`). Schema: `ProductName` Konformität `O`
  (`packages/model/src/standard/elements/bridged-device-basic-information.element.ts:28`).
- chip-Datenmodell: `data_model/1.6.1/clusters/BridgedDeviceBasicInformationCluster.xml:277-284` —
  `<optionalConform/>` (`:280`), maxLength 32.
- Zertifizierungsfall: TC-BRBINFO-2.1 (`src/python_testing/TC_BRBINFO_2_1.py:41-57`) läuft über
  `support_modules/binfo_attributes_verification.py`; Schritt 4 liest ProductName nur hinter `attribute_guard`
  (`:151-153`) und prüft dann ≤ 32 Bytes. `Test_TC_BRBINFO_2_2.yaml`, `TC_BRBINFO_3_1/3_2/4_1.py`: kein Treffer auf
  ProductName (grep).
- Go: `cluster/core/bridged_device_basic_information.go:349` (in `instanceOptions` nur bei `productName != ""`),
  `:475-479` (Read → nicht implementiert). Deckt sich mit allen drei Quellen.
- Begründung: keine der Quellen verlangt oder defaultet ProductName am Bridged Node; eine Konstante wäre eine
  erfundene Geräteangabe. ADR 0037 greift nicht (kein Pflichtverstoß).
- Randnotiz: der Kommentar `:450-463` zitiert das matter.js-Beispiel `BridgedDevicesNode.ts:91-99` ohne Pin — nicht
  nachgelesen **[U]**.

## 2. Marker `store.secret_sealed:<name>` (Sicherheitspfad, eigenes Design)

**Urteil: bestätigt — der Marker ist über den Settings-Port schreib- und löschbar, und das Löschen öffnet die
einmalige Übernahme wieder. Jetzt ausgeführt, nicht mehr nur gefolgert.**

- Gemessen (Code): `checkSettingWrite` verweigert nur den Namen `store.seal_canary` (`store/settings.go:135-146`,
  `errReservedSetting` `:122`); `DeleteSettings` und `DeleteSettingsWithPrefix` sparen nur den Canary aus (`:329`,
  `:347-348`). `AdoptSecretSetting` liest den Marker als gewöhnliches `Setting` (`store/secret_adopt.go:62`), ohne
  Marker übernimmt es die Klarzeile (`:69-75`), und schreibt den Marker selbst über den Port (`:75`, `:100`).
- Ausgeführt (Probe, versiegelter Store, `hostSecret` versiegelt + übernommen, Marker steht):
  - `SetSetting(marker, "x")` → `nil`; `DeleteSettings(marker)` → `nil`, Marker weg.
  - Marker per Port gelöscht + Zeile per SQL auf Klartext (Dateischreiber) → `AdoptSecretSetting` = `"chosen", true,
    nil`, Zeile danach versiegelt. Mit Marker dieselbe Lage = `ErrUnseal` (bestehender Test
    `store/secret_adopt_test.go:57-62`).
  - Nur über den Port: Klar-Write über die versiegelte Zeile wird verweigert (`ErrSettingKind`), aber
    `DeleteSettings(hostSecret)` → Klar-Write `Setting(name)` → `DeleteSettings(marker)` → Übernahme gelingt.
    `DeleteSettings(hostSecret)` allein lässt den Marker stehen; `DeleteSettingsWithPrefix("store.")` löscht ihn.
- Gefolgert (Einordnung): kein Rechtegewinn für den Host selbst — wer den Port mit Sealer hält, kann das Geheimnis
  ohnehin versiegelt setzen. Der Schaden ist die Kombination: ein Host, der den Marker versehentlich löscht
  (Präfix-Löschen, „alle Settings löschen"), öffnet einem Dateischreiber die Übernahme eines gewählten Klarwerts.
  Gegen den Dateischreiber allein schützt der Marker laut eigener Doku nicht (`secret_adopt.go:40-44`).
- chip/matter.js: kein Gegenstück gelesen; keines zu zitieren.
- **Empfehlung (Form):**
  1. Präfix reservieren wie den Canary: `checkSettingWrite` verweigert jeden Namen mit `settingSecretSealedPrefix`
     mit `errReservedSetting` (Text verallgemeinern: „reserved for the store"); Lesen bleibt frei.
  2. Löschen: ein Marker geht nur mit seinem Wert — `DeleteSettings(<name>)` und `DeleteSettingsWithPrefix` über
     `<name>` löschen den Marker in derselben Transaktion mit (hält den Satz zum Werksreset `secret_adopt.go:43-44`
     und schließt die heute stehenbleibende Marke); ein direkt genannter Marker wird wie der Canary ausgespart
     (`:329`), ein Präfix-Löschen über `store.` ebenso.
  3. Der Marker-Write braucht dann einen Weg am Port vorbei: `*Store` bekommt die Übernahme als eigene Methode in
     **einer** Transaktion (benannte Fähigkeit, die `AdoptSecretSetting` nutzt, wenn `st` sie hat; sonst der
     heutige Lesepfad ohne Marker wie bei memstore). Das beseitigt zugleich die dokumentierte Lücke „not one
     transaction" (`secret_adopt.go:46-48`).
  4. Tests: die drei Probe-Abläufe oben als Regressionsfälle; memstore unverändert (setzt nie einen Marker,
     `secret_adopt_test.go:114-129`).
  - Verschärfung, keine Lockerung; sichtbar als Bruch am Settings-Port (CHANGELOG). Ob `AdoptSecretSetting` schon
    released ist (Migrationsbedarf für Hosts, die den Marker selbst anfassen), ist nicht geprüft **[U]**.

## 3. #115-Rest — `cluster/core/scenes_management.go`

**Urteil: der Draht-Status stimmt bereits (FAILURE + Rücknahme); offen ist nur, dass die Ursache nirgends ankommt.
Kein neuer Status, sondern Fehler zurückgeben/loggen.**

- matter.js: `sceneTable` ist nichtflüchtiger Behaviour-State (`SMS.ts:1126-1128`). Persistiert wird im Commit
  Phase 1 (`Datasource.ts:1424-1469`, `store.set` `:1469`); ein Fehler dort → Rollback und Weiterwurf an den
  Aufrufer (`Tx.ts:933-973`, `:959-966`). Der Invoke committet im `try` (`CIR.ts:493`); ein Fehler, der kein
  `StatusResponseError` ist, wird `Status.Failure` und `logger.error("Unhandled error invoking command …")`
  (`CIR.ts:509-520`).
- matter.js Fabric-Entfernung: `#handleDeleteFabric` (`SMS.ts:1092-1098`) hängt an `fabricManager.events.deleting`
  (`:199`); ein Fehler des Reaktors geht an den Emitter (`packages/node/src/behavior/internal/Reactors.ts:195-203`),
  der ihn loggt (`packages/protocol/src/fabric/FabricManager.ts:65`, `:436-440` „Unhandled error in fabric deleting
  observer"). Dass die Löschung danach weiterläuft, ist gefolgert **[U]**. Reste räumt die Initialisierung:
  `#removeScenesOfRemovedFabrics` (`SMS.ts:1079-1086`, Aufruf `:194`).
- chip: Tabellenfehler eines Kommandos → `ResponseStatus(err)` (`SMC.cpp:50-67`: NOT_FOUND → NotFound, NO_MEMORY →
  ResourceExhausted, sonst `StatusIB(err).mStatus`), für Speicherfehler `Status::Failure`
  (`src/protocols/interaction_model/StatusCode.cpp:41-62`, Rückfall `:61`); Stellen `SMC.cpp:607` (AddScene), `:736`
  (RemoveScene), `:956`, `:970` (CopyScene); fehlende Tabelle = Failure (`:529-533`). Fabric-Entfernung:
  `OnFabricRemoved` loggt nur (`LogErrorOnFailure`, `SMC.cpp:250-257`). Dass `SetTableEntry` den Speicherfehler
  unverändert durchreicht, ist ab `SceneTableImpl.cpp:136-141` nicht weitergelesen **[U]**.
- Go und Empfehlung je Pfad:

| Pfad | Go heute | Empfehlung |
| --- | --- | --- |
| Laden schlägt fehl | `ensureLoaded` `:350-353` verwirft `err`, gibt `false` | `error` zurückgeben; Kommando bleibt FAILURE (`:475-478`), Ursache einmal je Fehlschlag über `st.logger()` (Warn); `MatterStart` (`:830-835`) wrappt die Ursache an `errScenesNotLoaded` |
| Gespeicherte Tabelle dekodiert nicht | `:356-358` still → leere Tabelle (so dokumentiert `:244-245`) | Verhalten lassen, Warn loggen (Datenverlust ist sonst unsichtbar) |
| Speichern nach Kommando | `store()` `:441-457` nur `bool`; `:495-506` Rücknahme + FAILURE | `store()` gibt `error`; FAILURE + Rücknahme bleiben (= matter.js `CIR.ts:509-520` / `Tx.ts:959-966`, chip `SMC.cpp:66`); Ursache loggen (matter.js loggt auf error) |
| Speichern einer Folgeänderung (`keep == false`, auch `:367`) | `dirty = true`, kein Signal | Fehler an den Aufrufer, der ihn loggt; `dirty`-Nachholen bleibt |
| `MatterDropFabric` | `:817-820` immer `nil` | Fehler zurückgeben, wenn der Store ablehnt **oder** die Tabelle nicht lädt (Entfernung nur vorgemerkt) — genau der Vertrag `contract/fabric.go:35-37`; die Aufrufer loggen schon (`bridge/bridge.go:2399-2403`, `node/fabric_state.go:79-81`, `:127-129`), der nächste Reconcile räumt. Speicher-Drop + `dirty`/pending bleiben. Kein Abbruch der Fabric-Entfernung (matter.js und chip loggen ebenfalls nur) |
| `RecallGlobalScene` | `:786-790` loggt schon | nichts |

- `ScenesState.ForgetFabric` (`:621-623`, öffentlich, ohne Rückgabe): Signatur auf `error` zu heben ist ein
  API-Bruch — Entscheidung des Koordinators; `forgetFabric` (`:630-640`) intern reicht für `MatterDropFabric`.
- Der Logger-Teil von #115 (`findings-status.md:136`, „:190 logger() = slog.Default()") ist erledigt: injiziert über
  `ScenesStateConfig.Logger` (`:252-254`, `logger()` `:192-197`).

## 4. Zitat-Reste

- **`cluster/core/general_commissioning.go:773-780`** — am Pin bestätigt: `GCS.ts:90-95` = `failsafeContext.extend(…,
  Seconds(expiryLengthSeconds), …)`; `:101-107` = `new ServerNodeFailsafeContext` mit `expiryLength` `:104` und
  `maxCumulativeFailsafe` `:105`. chip `GeneralCommissioningCluster.cpp:439-441` ✓ (`ArmFailSafe(…,
  Seconds16(commandData.expiryLengthSeconds))`). `FailSafeContext.cpp`: Kumulativ-Timer nur beim ersten Arm
  `:112-117`, Arm-Timer `:119-120` — der Bereich `:112-119` endet eine Zeile zu früh; Funktion `ArmFailSafe`
  `:106-133` ✓. Korrigierter Text:

  > `(GeneralCommissioningServer.ts:90-95, :101-107 at db91886c) and chip arms it as given
  > (GeneralCommissioningCluster.cpp:439-441 at 6170af84, FailSafeContext.cpp:112-120);`

- **`general_commissioning.go:782-785`** „Mirrors chip src/app/FailSafeContext.cpp:106-133
  HandleMaxCumulativeFailSafeTimer": `:106-133` ist `ArmFailSafe`, das den Timer mit diesem Handler startet (`:115`);
  der Handler selbst liegt nicht in dem Bereich (seine Zeilen nicht gelesen **[U]**). Text: „… FailSafeContext.cpp:106-133
  at 6170af84 (ArmFailSafe starts HandleMaxCumulativeFailSafeTimer at :115 on the first arm only) …".
- **`general_commissioning.go:791-794`** (wie `fact-pr-d-w5.md` §10 Randnotiz, weiter offen): „matter.js maps this to
  BusyWithOtherAdmin" ist nur belegbar als `MatterFlowError` → BusyWithOtherAdmin (`GCS.ts:122-129 at db91886c`,
  z. B. „FailSafe already expired." `packages/protocol/src/common/FailsafeTimer.ts:50`); einen Pfad
  „Kumulativgrenze überschritten" hat matter.js nicht. „chip returns FAILSAFE_REQUIRED_ERROR via StatusCode" ist
  nicht gelesen **[U]** — Satz streichen oder belegen.
- **`store/icd_cipher.go:26`** `IcdManagementServer.ts:787-791 at db91886c`: am Pin ist `:787` leer, `:788`
  `export class State`, `:790` `@field(listOf(IcdKeyEntry), nonvolatile)`, `:791` `icdKeys`, `:792` `}`;
  `IcdKeyEntry` `:777-786`. Für den Satz („keeps the ICD keys as nonvolatile behaviour state") ist der genaue
  Bereich **`:788-792`** (Feld `:790-791`). `:777-792` aus `fact-pr-d-w5.md` §8 schließt den Eintragstyp ein und
  widerspricht nicht. Empfehlung: `IcdManagementServer.ts:788-792 at db91886c`.

## Nachtrag 2 (Folge-PR, Schlussread)

Gelesen 2026-12-09 an go-fabric `6b06625fc`, matter.js `db91886cbe` (`git show`), ohne Codeänderung. Pfade ohne
Präfix: `packages/protocol/src/action/client/` (matter.js) bzw. `client/interaction/` (Go).

### 1. FU-close-e — `Close` in `client/interaction`

**matter.js am Pin:**

- `ClientSubscription.close()` ist synchron (`subscription/ClientSubscription.ts:65-97`, Rückgabe void): `#isClosed`
  `:72`, `#abort()` `:74`, `#closed()` `:75`; hat das Abo einen Worker (`done`, `:28`), läuft `request.closed` erst in
  `done.finally(...)` (`:81-87`) — angehängt, **nicht awaited**; ohne Worker sofort (`:89-95`).
- Der Worker des Sustained-Abos ist `done = this.#run()` (`subscription/SustainedSubscription.ts:88`); sein Ende ist
  das `finally` `:320-336` (inneres Abo `await subscription.close()` `:326`, `#setLive(false)` `:331`).
- `ClientInteraction.close` (`ClientInteraction.ts:286-316`): ruft `subscription.close()` für `#established` ohne
  await (`:297-299`), bricht ab (`:312`), wartet auf die Batch-Mutexe (`:313`) und auf `#interactions.empty` (`:315`)
  — sonst auf nichts. Ein laufender Subscribe-Versuch der Sustained-Schleife ist ein `#interactions`-Eintrag
  (`subscribe` → `#begin` `:1071`; Eintrag `:1291-1292`, entfernt in `dispose` `:1306`) und wird also abgewartet; der
  Rest der Schleife (Retry-Schlaf, Probe, `finally`) nicht.
- `ClientSubscriptions.close` wartet auf `#active.empty` (`subscription/ClientSubscriptions.ts:213-218`); der
  `closed`-Callback des Abos löscht es aber synchron in `close()` aus `#active` (`ClientInteraction.ts:1168-1171` →
  `ClientSubscriptions.ts:183`), also wartet auch das nicht auf `done`.
- `git grep -nE "[sS]ubscription\??\.done\b"` über `packages/*/src` am Pin: kein Treffer — niemand awaited `done`.
  Andere Schreibweisen (z. B. über eine Variable anderen Namens) nicht gesucht **[U]**.

**Verdikt:** matter.js wartet beim Schließen **nicht** auf das Ende der Sustained-Schleife — weder im Abo noch in der
Interaktion noch im Register. Go entspricht dem bereits: `Subscription.Close` (`subscriptions.go:470-497`, Goroutine
`:490-493`) und `Interaction.Close` (`interaction.go:229-246`, `inflight.Wait` `:245`; der Versuch der Schleife zählt
über `begin` `:433` mit). Go ist an einer Stelle strenger: `Subscriptions.Close` wartet auf `Done()` je Abo
(`subscriptions.go:258-262`). FU-close-e ist damit kein Paritätsbefund; „not fixed" in
`script/closecheck/closecheck_test.go:57-58` ist als Wortlaut falsch — es ist das Verhalten der Referenz.

**Deadlock-Stellen in Go, falls `Subscription.Close` warten würde** (alle gelesen):

- `register` schließt ein Abo einer schon geschlossenen Interaktion (`interaction.go:290-291`), bei `sustain`
  **bevor** die Schleife gestartet ist (`sustained.go:323` vor `:324`) — `finished` käme nie: sicherer Deadlock.
- Aufrufe von der Schleifen-Goroutine selbst: `ActiveChanged` läuft in ihr (`setActive` `sustained.go:343-345`), auch
  im `defer` vor `close(st.finished)` (`:388` vor `:389`); ein Host, der dort `Close` ruft, wartete auf sich selbst.
  Dasselbe für `Updated` während Bootstrap-Read/Priming in der Schleife (Aufrufort von `delivering` `:264` nicht
  zeilengenau verfolgt **[U]**).
- `Closed` schließt erneut: heute harmlos (idempotenter Rücksprung `subscriptions.go:472-475`); ein wartender
  Wiedereintritt wartete auf `done`, das erst nach der Rückkehr von `Closed` schließt (`:483-486`).
- Registry-Pfade: `ResetTimer` → `timedOut` → `Close` (`subscriptions.go:315-316`, `:406`), `AddPeer` verdrängt
  (`:178`), `CloseForPeer` (`:204-205`) — alle nach Freigabe von `r.mu`, und sie treffen Peer-Abos (nicht sustained,
  `finish` synchron `:496`); kein Lock-Deadlock gefunden. `Subscribe` mit `ReplaceSubscriptions` schließt aber
  `Active()` einschließlich Sustained-Abos (`subscribe.go:217-223`) auf der Goroutine des Aufrufers — aus einem
  Callback der Schleife heraus wäre das wieder der Selbst-Deadlock.

**Empfehlung:**

1. `Subscription.Close` bleibt nicht-wartend; `Done()` bleibt das Warten. Ausnahmetext in closecheck auf „as
   matter.js: close does not await the worker (ClientSubscription.ts:81-87, ClientInteraction.ts:297-299, :315)"
   umstellen statt „not fixed".
2. Optional, über matter.js hinaus und ohne Referenz (Urteil, kein Fakt): `Interaction.Close` wartet nach
   `inflight.Wait()` auf `st.finished` (nicht `Done()`, damit ein `Closed`-Callback nicht hineinspielt) der in
   `closeEstablished` (`interaction.go:299-309`) eingesammelten Sustained-Abos. Präzedenz: `Subscriptions.Close`
   `:258-262`. Preis: `Interaction.Close` aus `ActiveChanged`/`Updated` blockiert dann; das muss im Doc-Kommentar
   stehen, und `Interaction.Close` hat kein ctx (unbegrenztes Warten, wenn ein Host-Callback hängt). Ohne diesen
   Schritt ist der Stand referenzgleich und vertretbar.
3. Zitat-Reste am Pin (Repo-Konvention: unetikettiert = Pin): `subscriptions.go:469` `ClientSubscription.ts:60-92`
   ist der Stand `db021da0`; am Pin `:65-97`. `:489` „(:76-82)" → `:81-87`. `:396` `PeerSubscription.ts:38-40` → am Pin
   `:43-45`; `:401` `:42-53` → `:47-58`. `interaction.go:227-228` `ClientInteraction.ts:285-315 at b25ed960` stimmt an
   `b25ed960` (`close` `:285`, `#interactions.empty` `:314`); am Pin `:286-316`.

### 2. Zitat `transport/conn.go:30-37` und CHANGELOG `:28`

Bestätigt. `packages/general/src/net/Channel.ts:24-44` ist `interface Channel<T>`; `:25` der Kommentar „Maximum Payload
size for this channel", `:26` `maxPayloadSize: number;` — nicht optional, also Mitglied jedes Kanals. Dass es die ganze
Nachricht samt Header und MIC misst, trägt `packages/protocol/src/protocol/MessageChannel.ts:104-106` (das kodierte
Paket wird gegen `maxPayloadSize` geprüft) und `MessageExchange.ts:478-481` (Kanalwert minus
`MATTER_MESSAGE_OVERHEAD`). „Zero or less names no maximum" ist Gos eigene Regel und im Satz nicht matter.js
zugeschrieben — in Ordnung. Kein korrigierter Text nötig, weder in `conn.go` noch im CHANGELOG-Eintrag. Einzige
Einschränkung: für UDP ist der Go-Wert nicht matter.js' Wert, siehe 3.

### 3. `udp.Conn.MaxMessageSize` = 2048 gegen `MAX_UDP_MESSAGE_SIZE` = 1232

matter.js: `MAX_UDP_MESSAGE_SIZE = 1280 - 48` (`packages/general/src/net/udp/UdpSocket.ts:12`),
`maxPayloadSize = MAX_UDP_MESSAGE_SIZE` (`packages/nodejs/src/net/NodeJsUdpSocket.ts:171`). Der Wert ist dort die
Bemessungsgröße (`MessageExchange.ts:478-481`), keine Sendegrenze: eine größere Nachricht über UDP wird mit Warnung
gesendet (`MessageChannel.ts:106-116`, nur TCP wirft `:107-111`), eine größere eingehende nur geloggt
(`ExchangeManager.ts:664-668`). Go: `udp.Conn.MaxMessageSize` gibt `MaxDatagramSize` zurück
(`transport/udp/conn.go:41-43`, `listener.go:39`), die harte Grenze von `Send` (`listener.go:398-399`); die
UDP-Chunkgrößen sind eigene Konstanten (`bridge/reply.go:457`, `:468`, `:481`), und die Bridge liest
`MaxMessageSize` nur für zuverlässige Verbindungen (`bridge/reply.go:524-531`).

In `notes/parity/by_design.md` **nicht als eigener Eintrag** erfasst: 2048 kommt nur beiläufig vor (`:1653-1658`
L3-D11 mit Verweis auf eine Memory-Notiz, `:4767` BTP-Grenze, `:6667` TLS-Zertifikate). Eintragstext (Klasse:
gewöhnliche Divergenz, `BD-Matter-…`):

> ### BD-Matter-UdpMaxMessageSizeIsTheSendCap — a UDP connection states the datagram cap, not matter.js's 1232
>
> matter.js's UDP channel states `maxPayloadSize = MAX_UDP_MESSAGE_SIZE`, 1232 (`packages/nodejs/src/net/NodeJsUdpSocket.ts:171`; `packages/general/src/net/udp/UdpSocket.ts:12`), the value an exchange sizes its chunks by (`packages/protocol/src/protocol/MessageExchange.ts:478-481`); it is no send limit there — a larger message over UDP is sent with a warning (`packages/protocol/src/protocol/MessageChannel.ts:106-116`). Here `udp.Conn.MaxMessageSize` answers `udp.MaxDatagramSize`, 2048 (`transport/udp/conn.go:41-43`, `transport/udp/listener.go:39`), the size above which `Listener.Send` refuses (`listener.go:398-399`), and the UDP chunk sizes are the bridge's own constants — a budget of 1100 and a ceiling of 1848 for an entry alone in its chunk (`bridge/reply.go:457`, `:468`) — which the bridge does not derive from the connection (`connMessageLimit` reads it for a reliable connection only, `bridge/reply.go:524-531`). Who sees it: code that sizes a UDP message by `transport.Conn.MaxMessageSize` gets 2048 where matter.js's channel says 1232; nothing in the module does. Reason: a single attribute that does not fit the 1280-byte budget cannot be sub-split by the chunker, and a hard 1280 cap dropped that chunk of the Subscribe priming report, on which Apple Home pairing failed (the constant's comment, `transport/udp/listener.go:26-38`; not re-measured for this entry).

Die Apple-Home-Begründung ist die Aussage des Code-Kommentars, hier nicht nachgemessen **[U]**; der Wert von
`MATTER_MESSAGE_OVERHEAD` wurde nicht gelesen **[U]**.

## Nachtrag 3 (Sicherheitsread Marker)

Gelesen 2026-12-09 an go-fabric `e3c48f1a1` (`git diff 10eabfc91 e3c48f1a1 -- store/ docs/guides/persistence.md
CHANGELOG.md script/docscheck/`), gegen die Empfehlung in §2. Ohne Codeänderung; die Probe lief in einem
weggeworfenen Worktree am selben Commit (`go test ./store/`, WAL wie `store/testhelper_test.go:39`). „Gemessen" =
gelesen oder ausgeführt, „gefolgert" = Einordnung.

**Urteil: Freigabe für die Sicherheitseigenschaft (Reservierung, Löschen, eine Transaktion) — kein Befund hoch.
Ein Befund mittel (Verfügbarkeit, fail-closed), vier niedrig.**

### Zu den sechs Fragen

1. **Reservierung — hält.** Gemessen: `SetSetting`, `SetSettings` und die Übernahme selbst gehen alle durch
   `writeSetting` → `checkSettingWrite` → `isReservedSetting` (`store/settings.go:163-164`, `:138-144`,
   `store/secret_adopt.go:25-27`), `CreateSetting` ruft `checkSettingWrite` direkt (`settings.go:284`); die Art des
   Schlüssels spielt keine Rolle (ausgeführt: `SetSetting(SecretSetting("store.secret_sealed:zz"))` → „reserved").
   `NewSealed` liefert denselben Typ `*Store` mit Sealer (`store/seal.go:167-176`), kein Wrapper, also dieselben
   Pfade. Übrige Schreiber auf `matter_settings` (`grep`, ohne Tests): `doorlock.go:355`, `icd_cipher.go:57`,
   `schema.go:267`, `seal.go:496` (Canary), `seal.go:1110` (nur `isLegacySecretSetting`), `resealTable` (nur
   `sealed = 1`), `Erase` — keiner schreibt oder löscht eine Marke ohne ihren Wert, außer `Erase` (alles).
   Die einzigen Marken-Schreiber sind `secret_adopt.go:125` und `:142`, beide in der Transaktion von `AdoptSecret`.
2. **Löschen — hält.** Gemessen: `DeleteSettings` überspringt reservierte Namen und löscht Wert + Marke in einer
   Anweisung derselben Transaktion (`settings.go:334-341`); `DeleteSettingsWithPrefix` ist eine Transaktion, spart
   Canary und den ganzen Markenbereich aus und löscht dann genau die Marken der Namen unter dem Präfix
   (`settings.go:366-372`). Ausgeführt: nach `DeleteSettingsWithPrefix("store.")` stehen Canary und die Marke von
   `host.signing_key`; der Canary-Fall ist auch im Bestand gepinnt (`store/seal_canary_test.go:122-130`).
3. **Eine Transaktion — ja; Verschränkung beschädigt nichts, schlägt aber fehl (Befund M1).** Lesen der Zeile,
   Lesen der Marke, versiegeltes Schreiben und Marke liegen in einer `sql.Tx` (`secret_adopt.go:98-148`).
   Fallback ohne Fähigkeit ist `GetSetting` (`secret_adopt.go:68-71`): ein fremder versiegelnder Store oder ein
   Wrapper um `*Store` liefert für die Klarzeile weiter seinen Fehler (`ErrUnseal` bei `*Store`), übernimmt
   nichts und setzt keine Marke — fail-closed, **kein Loch**, aber ein stiller Funktionsverlust (Befund N3).
   memstore: unverändert, keine Marke (`store/secret_adopt_test.go:114-129`).
4. **Vorbehalt „Werksreset" — akzeptabel, kein Downgrade-Pfad.** Ausgeführt: `DeleteSettings(hostSecret)` →
   `SetSetting(Setting(name), "clear")` = nil → `AdoptSecretSetting` = `"clear", true, nil`. Gefolgert: wer den
   Port mit Sealer hält, kann denselben Wert direkt versiegelt setzen (kein Rechtegewinn); der Dateischreiber
   allein kann kein `DeleteSettings` auslösen und könnte die Marke ohnehin selbst löschen (dokumentiert,
   `secret_adopt.go:62-65`). Nach dem Löschen des Werts ist der Zustand der einer frischen Datenbank, deren erste
   Übernahme auch unauthentisiert ist — die Marke begrenzt auf „einmal je Lebenszeit des Werts", nicht mehr. Der
   in §2 gemeldete Schaden (versehentliches Löschen *nur* der Marke bei stehendem Wert) ist geschlossen. Eine
   Grabstein-Marke wäre strenger, bräche aber Reset → alte Version → neue Version; nicht empfohlen. Bedingung:
   der Satz steht in der Doku (`docs/guides/persistence.md:326-328`, steht) und wird als Test gepinnt (Befund N2).
5. **Tests — pinnen Probe 1 und 2 und die neue Löschsemantik;** zwei Lücken, Befund N2.
6. **CHANGELOG / Doku — zutreffend** (`CHANGELOG.md:18`, `:89`; `persistence.md:240-244`, `:279`, `:317-328`;
   `store/port.go:265-269`). Kleinigkeiten in Befund N3/N4. `AdoptSecretSetting` ist unreleased (kein Tag enthält
   es; `CHANGELOG.md:18` unter `[Unreleased]`), und keiner der vier Konsumenten nennt `AdoptSecretSetting`,
   `secret_sealed` oder `SecretAdopter` (`grep` über `*.go`: openccu-loom `62595cf9`, go-ha2fabric `67e3fc0`,
   go-fabric-ui `316c50c`, go-fabric-server `0a18d37`, je 0 Treffer) — das **[U]** aus §2 ist damit erledigt.

### Befunde

- **M1 (mittel, Verfügbarkeit; fail-closed) — `AdoptSecret` liest vor dem Schreiben in einer deferred-Transaktion
  und scheitert unter Gleichzeitigkeit mit `SQLITE_BUSY`.** `store/secret_adopt.go:98-142`: `BeginTx`, zwei
  `SELECT` (`:105`, `:114`), dann erst der Schreiber (`:125` bzw. `:139`/`:142`). Genau das Muster, das
  `createSetting` mit einem vorangestellten Schreiber vermeidet und begründet (`store/settings.go:276-283`).
  Ausgeführt: 30 Runden, je 4 gleichzeitige `AdoptSecretSetting` auf eine Klarzeile + 4 `SetSetting` eines anderen
  Schlüssels über einen `*Store` → 28 Fehlschläge, die drei protokollierten alle `store: adopt "host.signing_key":
  database is locked (5) (SQLITE_BUSY)` bzw. `(517)`; in jeder Runde war die Zeile danach versiegelt und der Wert
  korrekt — die Isolation hält, ein Verlierer bekommt aber sofort einen Fehler statt zu warten (`busy_timeout`
  greift beim Lock-Upgrade nicht). Betroffen sind nur die schreibenden Pfade (erste Übernahme, erste Marke), also
  der erste Start nach dem Upgrade; ein Host liest den Fehler als „Schlüssel nicht lesbar" (Referenz-Daemon:
  `examples/reference-bridge/tls.go:79`, `jointfabric.go:139`). Ob der Referenz-Daemon dort tatsächlich
  gleichzeitig schreibt, ist nicht gemessen **[U]**.
  **Fix:** in `AdoptSecret` direkt nach `BeginTx` der No-op-Schreiber von `createSetting`
  (`UPDATE matter_settings SET value = value WHERE key = ?`, `key.Name()`), mit Verweis auf dessen Kommentar; dazu
  ein Test „N gleichzeitige `AdoptSecretSetting` + fremde Schreiber: kein Fehler, genau ein `adopted`".
- **N1 (niedrig) — `AdoptSecret` nimmt reservierte Namen an.** `store/secret_adopt.go:95` prüft nur `nil`.
  Ausgeführt: `AdoptSecret(SecretSetting("store.seal_canary"))` = Canary-Klartext (öffentliche Konstante,
  `seal.go:458`), `true`, nil, und hinterlässt die Zeile `store.secret_sealed:store.seal_canary`;
  `AdoptSecret(SecretSetting("store.secret_sealed:host.signing_key"))` wird erst in `writeSetting` verweigert
  („reserved"). Kein Schaden gemessen (der Canary wird nicht umgeschrieben), aber der Store schreibt eine Zeile für
  einen reservierten Namen. **Fix:** nach `checkSettingKey` `if isReservedSetting(key.Name()) { return …,
  errReservedSetting }`; ein Testfall dazu.
- **N2 (niedrig) — Testlücken in `store/secret_adopt_mark_test.go`.** (a) `:125-127`: der Kommentar sagt „stays
  through both deletes", geprüft wird `db2`, das nur `DeleteSettingsWithPrefix("host.")` sah; das `store.`-Löschen
  (`:102`) lief auf dem ersten Store, dessen `db` verworfen wird (`:101`). Fix: `db` behalten und den Canary nach
  `:102` prüfen, oder den Kommentar auf `seal_canary_test.go:122-130` verweisen. (b) Der Vorbehalt aus Frage 4
  (Wert löschen → Klar-Write → Übernahme gelingt, Marke steht wieder) ist nicht gepinnt; als gewollte Semantik
  gehört er in `TestSealedMarkGoesOnlyWithItsValue`. (c) `:53-60` prüft nur `err != nil`; `SetSetting` mit
  `SecretSetting`-Art der Marke fehlt (ausgeführt: verweigert). (d) „eine Transaktion" ist durch keinen Test
  gehalten — der Test aus M1 deckt es.
- **N3 (niedrig, Doku) — der Fallback ist enger als früher, und das steht nur indirekt da.** Vorher übernahm
  `AdoptSecretSetting` über jeden `Settings`; jetzt nur über einen `SecretAdopter`. Ein Host, der `*Store` in einen
  eigenen `Settings`-Wrapper steckt, verliert die Übernahme ohne Hinweis (Klarzeile bleibt `ErrUnseal`).
  `CHANGELOG.md:18` und `persistence.md:321-322` nennen nur memstore. **Fix:** je ein Satz: „ein Wrapper um
  `store.Store` reicht `AdoptSecret` durch, sonst wird nicht übernommen (die Klarzeile bleibt `ErrUnseal`)". Ob
  einer der vier Konsumenten den Store wrappt, ist nicht geprüft **[U]** (keiner ruft die Funktion auf, s. o.).
- **N4 (niedrig, Kommentar) — `store/secret_adopt.go:57-60`:** der Satz „A st without the capability — a store
  that seals nothing (…) reads the value as it is and sets no mark, so … — is read with GetSetting" ist
  grammatisch verschränkt und liest sich, als sei jeder Store ohne Fähigkeit einer, der nichts versiegelt. Fix:
  zwei Sätze — „A st without the capability is read with GetSetting: nothing is adopted and no mark is set. A
  store that seals nothing (store/memstore) has no clear row to refuse, so turning a sealer on later still finds
  the one adoption." (`store.New` hat die Fähigkeit und gehört dort nicht in die Klammer; es markiert nichts,
  `secret_adopt.go:92-93`.)

chip/matter.js: kein Gegenstück gelesen; keines zu zitieren.
