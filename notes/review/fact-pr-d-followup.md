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
