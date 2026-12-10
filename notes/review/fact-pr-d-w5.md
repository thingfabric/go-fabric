# Faktnotiz PR D, Welle 5 / D10 — Referenzfakten für Register, by_design, ADR-Amendments, Zitate

- Datum 2026-12-09, Go `e148bc3bc` (`wave/2026-12-08-pr-d`), matter.js `db91886cbe` (= `parity/schema.json:7`),
  connectedhomeip `6170af8461b` (beide `git rev-parse HEAD` gemessen).
- **Nichts ausgeführt.** „Gemessen" = an der Zeile gelesen. „Gefolgert" und **[U]** (nicht verifiziert) stehen so da.
- Kürzel: `FC.ts` = `packages/protocol/src/common/FailsafeContext.ts`, `FT.ts` = `…/common/FailsafeTimer.ts`,
  `Fabric.ts` = `packages/protocol/src/fabric/Fabric.ts`, `OCS.ts` =
  `packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts`, `GCS.ts` =
  `…/general-commissioning/GeneralCommissioningServer.ts`, `ACS.ts` =
  `…/administrator-commissioning/AdministratorCommissioningServer.ts`, `BDBI.ts` =
  `…/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts`, `val.ts` =
  `…/basic-information/basic-information-validators.ts`, `DS.ts` =
  `packages/node/src/behavior/state/managed/Datasource.ts`, `DLS.ts` = `…/door-lock/DoorLockServer.ts`;
  chip `OK.h` = `src/crypto/OperationalKeystore.h`, `PS.cpp` = `src/crypto/PersistentStorageOperationalKeystore.cpp`,
  `FT.cpp` = `src/credentials/FabricTable.cpp`, `OCC.cpp` =
  `src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp`.

## 1. Register *Ahead of matter.js* — Keystore-Port

**Stand:** keine Zeile (`grep -i keystore notes/parity/by_design.md`: nur `:197` SealedAtRest, `:4643` der B7-Satz,
`:9852`). Port: `contract/keystore.go:41-88`; Default `cluster/core/operational_credentials_keystore.go:39`.

**matter.js (Marker, alle am Pin bestätigt, Präsenz-Marker):**
- `Fabric.ts:75` `readonly #keyPair: Key;` — die Fabric hält das Schlüsselpaar selbst.
- `Fabric.ts:355-357` `sign(data: Bytes) { return this.crypto.signEcdsa(this.#keyPair, data); }` — signiert im
  Prozess mit dem gehaltenen Paar; keine Naht dazwischen.
- `Fabric.ts:172` `keyPair: this.#keyPair.keyPair,` in `get config()` (`:163`), dessen Kommentar sagt „we currently
  use this for persistence" (`:161`); `FabricManager.persistFabrics` schreibt `fabric.config`
  (`packages/protocol/src/fabric/FabricManager.ts:216-228`, `:226`).
- Das Paar entsteht im Prozess: `FabricBuilder.create` → `crypto.createKeyPair()` (`Fabric.ts:546-548`), einmal je
  Fail-Safe-Kontext (`FC.ts:61`).
- Vorschlag `marker file` `packages/protocol/src/fabric/Fabric.ts`, `marker text`
  `"    sign(data: Bytes) {\n        return this.crypto.signEcdsa(this.#keyPair, data);\n    }"` (Einrückung 4/8
  Leerzeichen wie am Pin gelesen; `make ahead-check` misst es). „Keine Naht" ist Schluss aus diesen Zeilen, kein
  Satz in matter.js.

**chip (Quelle):** `OK.h:28-249` ist die Klasse `OperationalKeystore` (`:28` Deklaration, `:249` `};`) — bestätigt.
Semantik: „Only one pending operational keypair is supported at a time" `:67`; ersetzt ein Pending derselben Fabric
`:65`; signierbar erst nach Activate `:62-63`; Activate für AddNOC/UpdateNOC vor dem Commit `:87-88`; Commit bei
CommissioningComplete `:105-109`; Revert kann nicht fehlschlagen `:184-186`, danach signiert der zuvor committete
Schlüssel `:179-180`. Fehler: `INVALID_FABRIC_INDEX` `:75-76`, `INVALID_PUBLIC_KEY` `:97-98`, `INCORRECT_STATE`
`:114-115`. (`:207-209` aus `contract/keystore.go:30` hier nicht nachgelesen [U].)

**Parity:** `src/crypto/tests/TestPersistentStorageOpKeyStore.cpp:139-306` = `TEST_F(…, TestBasicLifeCycle)`
(`:139` bis `}` `:306`) — bestätigt. Portiert als `TestStoreKeystore_BasicLifeCycle`
(`cluster/core/operational_credentials_keystore_chip_test.go:47-54`; ausgelassen laut Kommentar `:147-165`,
`:211-213`, `:242-243`, `:272-278`, `:280-286`). `TestEphemeralKeys` (`:308-328`) und `TestMigrationKeys`
(`:330-382`) haben kein Go-Gegenstück (kein grep-Treffer; der Port hat weder Ephemeral- noch Migrate-Methode).

**Vorschlag:** neue Register-Zeile `BD-chip-OperationalKeystore-Port`, surface `no` (kein Attribut/Kommando bewegt
sich — gefolgert, `script/aheadcheck` misst es), plus Eintrag gleichen Namens (§2 bündelt die Default-Divergenzen
dort). Begründung: matter.js modelliert die Naht nicht, chip ist die Verhaltensquelle — Workflow-Schritt 5.

## 2. by_design-Kandidaten Keystore

**Stand:** keiner der drei steht in `by_design.md`; im Code stehen sie (`operational_credentials.go:2107-2118`,
`:2153-2159`; `operational_credentials_keystore.go:33-38`; `contract/keystore.go:52-56`).

**W2-D6f — `New(NoFabric)` für AddNOC.**
- chip gibt dem Keystore schon beim CSRRequest einen echten Index: AddNOC-Fall `fabricIndexToUse =
  mNextAvailableFabricIndex.Value()` (`FT.cpp:1604-1608`), dann `NewOpKeypairForFabric(mFabricIndexWithPendingState,
  …)` (`:1618`); der Default lehnt einen ungültigen Index ab (`PS.cpp:204`), `ActivateOpKeypairForFabric` verlangt
  `fabricIndex == mPendingFabricIndex` (`PS.cpp:244`).
- matter.js vergibt den Index erst beim Bau der Fabric in AddNOC (`FC.ts:259`
  `.build(this.#fabrics.allocateFabricIndex())`), nicht beim CSR.
- Go: `New` nimmt `datatype.NoFabric`, `Activate` bindet (`operational_credentials_keystore.go:143`, `:173`, `:181`).
- Art: Absatz im neuen Eintrag. Begründung (ein Satz): der Index entsteht wie in matter.js erst mit AddNOC; ihn für
  chips Signatur vorab zu reservieren griffe in den Index-Zähler ein.

**W2-D6g — CSRRequest mit anderem Ziel zieht ein neues Paar.**
- matter.js: ein Paar je Kontext (`FC.ts:61`), jeder CSRRequest signiert mit demselben Builder-Paar (`FC.ts:185`)
  und überschreibt nur Session und Flag (`:186-187`) — auch beim Wechsel AddNOC↔UpdateNOC behält es das Paar.
- chip: zweiter CSRRequest für ein anderes Ziel scheitert — `SetPendingDataFabricIndex` ist nur legal bei gleichem
  oder undefiniertem Index (`FT.cpp:1563`), sonst `CHIP_ERROR_INCORRECT_STATE` (`:1617`); der Cluster antwortet
  `Status::Failure` (`OCC.cpp:359-376`). Der Default-Keystore selbst gäbe `INVALID_FABRIC_INDEX` (`PS.cpp:205-209`).
  Dass kein früherer Guard in `OCC.cpp` den zweiten CSRRequest schon abfängt: nicht gelesen [U].
- Go: gleiches Ziel → gemerkte CSR (wie matter.js); anderes Ziel → `RevertPending`, `New`
  (`operational_credentials.go:2160-2177`).
- Art: Absatz im neuen Eintrag, Klasse Divergenz von matter.js **und** chip (eigenes Verhalten). Begründung: der
  Schlüssel im Port ist an sein Ziel gebunden; matter.js' „gleiches Paar" hätte einen für Fabric X gezogenen
  Schlüssel für eine neue Fabric aktiviert, chips Failure bricht einen Ablauf, den matter.js annimmt.

**Pending-Persistenz des Default-Keystores.**
- chip: Pending nur im RAM, erster Schreibvorgang im Commit (`PS.cpp:262` `StoreOperationalKey`), Revert „Just reset
  the pending key, we never stored anything" (`PS.cpp:297-303`, Kommentar `:301`).
- matter.js: Paar im `FabricBuilder` (RAM) bis `build`; persistiert wird `fabric.config` über `persistFabrics`
  (`FabricManager.ts:216-228`). Wann genau im AddNOC-Ablauf: nicht gelesen [U].
- Go: AddNOC/UpdateNOC schreiben den Schlüssel in die Pending-Zeile (`operational_credentials_keystore.go:33-38`,
  `:104-116` `storedKey`).
- Art: Absatz im neuen Eintrag. Begründung: der Default ist der Store wie vor dem Port (byte-gleich), Rollback beim
  Start räumt die Zeile.

**Commit-Fehler (schon im Code, gehört in denselben Eintrag):** chip löscht die Fabric, wenn nach Speicherzugriff
ein Fehler bleibt (`FT.cpp:2064-2071`, `Delete` `:2068`, Kommentar „Blow-away everything … even on Update" `:2066`).

## 3. B7 — überholter Satz

**Stand: offen.** `by_design.md:4642-4645`: „The node's own operational key is still generated and stored in the
process: a keystore port for it is a later item with the persistence decision E14 (owner decision B-O5, …)."
(Eintrag `BD-Controller-KeysBehindSigner`, `:4608`.) Überholt durch `contract.OperationalKeystore`.
Ersatz darf sagen: der Betriebsschlüssel liegt hinter `contract.OperationalKeystore` (Verweis auf den neuen Eintrag);
ohne Host-Keystore bleibt er im Store. Referenzsätze dazu nur aus §1/§2. Der Satz davor (`DeviceCertification.ts:20`,
`:70`, `:178-183`, `:185`, `:50-64`, `:147-150`, Marker `:179`) bleibt und wurde hier **nicht** nachgelesen [U].

## 4. BDBI

**4a `BD-Matter-BridgedDevice-ConfigurationVersionAlwaysServed` (`by_design.md:5258-5272`) — schließen.**
- matter.js am Pin: optional, „enable it by providing an initial value" (`BDBI.ts:22-23`, `:58-59`); `increase…`
  wirft, wenn `state.configurationVersion === undefined` (`BDBI.ts:65-70`); Test `ConfigurationVersionTest.ts:110-125`.
  (Der Eintrag zitiert `:61-70`; die Prüfung ist `:65-70`.)
- Go nach D5: serviert nur aktiviert (`cluster/core/bridged_device_basic_information.go:345`, `:556`), `Increase…`
  lehnt mit `ErrConfigurationVersionNotEnabled` ab (`:739`) — **Parität**, kein Eintrag mehr nötig.
- Der matter.js-Fall „throws when increasing a bridged node's ConfigurationVersion that is not enabled" hat jetzt ein
  Gegenstück: `TestBridgedConfigurationVersionNotEnabledRefusesBeforeTheChange`
  (`cluster/core/configuration_version_parity_matterjs_test.go:203`). `script/testparity/register.json:3599-3602`
  führt ihn noch als `missing` mit dem alten by_design-Namen → mitziehen (`matterjs_tests.md:619` wird generiert).
- Rest, der bleibt: `node` aktiviert jede Bridged-Version mit `max(…, 1)` (`node/aggregator.go:1856-1861`). Das ist
  der Host-Schritt, den matter.js dem Host überlässt (`BDBI.ts:22-23`) — keine Divergenz des Servers. Vorschlag:
  kein Ersatz-Eintrag; ein Satz in `docs/` genügt. Wer einen will: „die Fassade aktiviert immer", Grund Apple —
  aber **„Apple iOS 18.4+ … Outdated configuration" steht in keiner Referenzquelle** (nur Go-Kommentar
  `bridged_device_basic_information.go:144-146`; in `BDBI.ts`, `BasicInformationServer.ts`,
  `ConfigurationVersionTest.ts` kein Treffer für Apple/iOS/Outdated) → als unverifiziert kennzeichnen [U].

**4b W2-D5a (keine Go-Defaults) — kein neuer Eintrag, aber ein alter ist überholt.**
- matter.js: `initialize` belegt nur `uniqueId` (`BDBI.ts:39-43`), State-Default nur `reachable = true`
  (`:129-132`); `validateBasicInfoAttributes` setzt nichts (`val.ts:29-57`); ProductName/ProductLabel `O`
  (`bridged-device-basic-information.element.ts:28`, `:39`), VendorName/VendorId/ProductId `desc` (`:26`, `:27`,
  `:29`). Ein optionales Attribut ohne State-Wert wird nicht gelistet: `isImplemented = state[name] !== undefined`
  (`packages/node/src/behavior/cluster/ValidatedElements.ts:252`), nicht implementiert und nicht Pflicht → übersprungen
  (`:269-274`) — das frühere [U] aus `fact-pr-d-w2-d5.md` §1 ist damit an diesen Zeilen belegt.
- Go nach D5 gleich (`endpoint/materialize.go:137-148`, `…information.go:347-358`) → Parität.
- **Überholt: `BD-Matter-BridgedVendorNameFallback` (`by_design.md:1074-1086`).** Er beschreibt den Rückfall auf den
  VendorName des Knotens (`endpoint.Config.VendorName` — das Feld gibt es nicht mehr, kein grep-Treffer); der Test
  sagt jetzt „and nothing else" (`endpoint/bridged_vendor_name_parity_matterjs_test.go:19-25`). → schließen (nicht
  in der Aufgabenliste, beim Lesen gefunden). Sein Apple-Satz („projects a bridged accessory only when …") ist keine
  Referenzaussage [U].

**4c W2-D5c (VendorID-Prüfung wirft) — nur Parität, kein Eintrag.** matter.js wirft `ImplementationError` bei
`vendorId` gesetzt und `=== 0 || > 0xfff4` (`val.ts:32-36`) und bei `productId === 0` (`val.ts:38-40`); Go:
`CheckBridgedVendorID`/`CheckBridgedProductID` (`…information.go:411-425`), „stated" über Zeigerwerte
(`endpoint/bridged_info_check.go:40-45`). Rest: an `core.BridgedConfig` selbst ist 0 „nicht gesetzt"
(`…information.go:259`) — Go-Typfolge, keine Referenzaussage.

**4d „rebuilt on every dispatch" (`by_design.md:1450`, L02-D02; gleichlautend `:9712` und
`bridge/subscribe.go:3486`).** Reine Go-Aussage, keine Referenz. Go nach D5: Read/Write/Invoke materialisieren die
Fläche einmal je Request (`endpoint/dispatcher.go:132-150`); Subscribe-Priming und Reports weiter je Aufruf (B8,
`fact-pr-d-w2-security.md:56`). Neu fassen: „der projizierte Server wird je Request (Subscribe: je Lauf) neu
materialisiert und überlebt ihn nicht, hält also keinen Timer / keinen Messwert". Die Referenzsätze daneben bleiben:
`OccupancySensingServer.ts:27-65 at 862ad75f` (dort so gepinnt, hier nicht nachgelesen).

**4e `BD-chip-ElectricalEnergy-CumulativeEventOnChange` (`by_design.md:9710-9712`).** Referenz hält am Pin:
matter.js emittiert in jedem `setMeasurement` mit kumulativem Wert (`ElectricalEnergyMeasurementServer.ts:44-62`;
kein Vergleich mit dem alten Wert vor `emit` `:54-62`); chip nur bei `kMustReport`
(`ElectricalEnergyMeasurementCluster.cpp:442-469`, `:450`, `:459`). D5 berührt nur den Satz aus 4d; D8 nicht —
CumulativeEnergyImported/-Exported sind im Snapshot nicht `N` (Qualität nur nullable/quieter, `parity/schema.json`).
Zu korrigieren: Go-Zeile `bridge/subscribe.go:2775-2786` → `electricalEnergyEvents` steht jetzt `:3477-3502`.

## 5. K5 — DoorLock-Schlüssel (`BD-Matter-DoorLock-CredentialCipher`, `by_design.md:5221-5237`)

**Stand: von D3 schon neu gefasst** (`f5d0fc6cb`; `:5237` nennt „review K5 of PR D, which replaced the serialisation
per AuthStore value this decision introduced", `CreateSetting`). Offen nur Zeilen:
- „16-byte random key it generates once … nonvolatile state" — **hält am Pin**: `if (!state.credentialKey)
  state.credentialKey = Bytes.of(…randomBytes(16))` (`DLS.ts:154-155`, Block `:153-164`), Cipher `:245-250`, Feld
  `@field(octstr, nonvolatile) credentialKey?: Bytes` (`DLS.ts:1577-1578`, Kommentar ab `:1574`).
- **Zeile veraltet:** `:1569-1573` (erster Absatz `by_design.md:5225`; auch `store/doorlock.go:19`) → am Pin
  `:1574-1578`. Der zweite Absatz hat schon `:1574-1578`, `:1543-1548` (State/users ✓), `:1150` (decrypt ✓),
  `LockAuth.ts:221` (✓).
- Zusatz (gefolgert): matter.js' Schlüssel ist State **eines** DoorLock-Servers (je Endpoint); Go hat einen je Store
  („One key serves every lock endpoint of the node", `store/doorlock.go:20`). Der Eintrag sagt „once per node" nur
  für Go; wer es als Unterschied nennen will, kennzeichnet es als Schluss aus `DLS.ts:1543`, `:1577-1578`.
- Nicht nachgelesen [U]: `LockAuth.ts:129-278`, `Cipher.ts:43-48`, `Crypto.ts:132-140`, `aes/Ccm.ts:125-127`, chip
  `door-lock-server.h:1201-1203`, `LockEndpoint.cpp:280-281`, `:608-611`.

## 6. K1 — `BD-Matter-CertValidityNotEnforced` (`by_design.md:7760-7786`)

**Stand: überholt** (Titel „the verifier's clock is not read"; `verify.go:602-612`; „the `TimeSource` … (`verify.go:48`,
`:197`) is stored and never read"; „a `TimeSource` that counts its reads is read zero times").
- matter.js hält am Pin: Kommentar `OperationalBase.ts:99`, TODO „Last known Good UTC time" `:100`,
  `if (cert.notBefore * 1000 > Time.nowMs)` `:101`, `logger.warn` `:102`, auskommentierter `throw` `:103-105`,
  Block `:99-106`. notAfter wird mit nichts verglichen.
- „its own CA backdates every certificate by a year": `CertificateAuthority.ts:233` (RCAC), `:263` (ICAC), `:304`
  (NOC), je `notBefore: jsToMatterDate(now, -1)`; `jsToMatterDate` rechnet `addYears * YEAR_S`
  (`packages/protocol/src/certificate/kinds/definitions/asn.ts:18-22`). **Tatsache ja, Begründung nein:** matter.js
  nennt keinen Grund — „for the same reason"/„deshalb" darf nicht stehen.
- Go nach D1: kein `TimeSource` mehr; `checkValidity` `secure/mattercert/verify.go:632-642` prüft nur Darstellbarkeit;
  Typkommentar `:35-40` „a verifier carries no clock"; Test `verify_validity_by_design_test.go:28` hält alle vier
  Fälle gegen einen Referenzzeitpunkt (kein Lesezähler mehr).
- Neu fassen: Titel „… verifies; the verifier has no clock"; Verhalten = Spiegel von matter.js (kein Vergleich),
  Struktur = Go (kein Uhr-Parameter). Zu streichen: `TimeSource`-Sätze, alte Zeilen, „(`cb2377a9`)" am Test.
- chips Gültigkeits-Policy bleibt ungelesen [U] (steht schon so im Eintrag).

## 7. K7

- **Findings-Register:** der offene Eintrag („FailSafeExpiryLengthSeconds is 900 where matter.js seeds 60") wurde in
  `28c6890a5` aus `matter_behaviour_findings.md` **gelöscht** (10 Zeilen), in
  `matter_behaviour_findings_closed.md` steht er **nicht** (kein grep-Treffer) → dort verbatim nachtragen mit
  Schluss-Notiz. Seine alte Zeile `GCS.ts:39-41`/`:44-46` ist am Pin `:40-43`/`:45-48`.
- **Ahead-Zeile `BD-chip-GeneralCommissioning-FailSafeLimitsConsistent` (`by_design.md:250`, Eintrag `:10363`) —
  bestätigt:** `initialize` `GCS.ts:37-54`, 60 nur bei `undefined` `:40-43`, 900 nur bei `undefined` `:45-48`,
  `breadcrumb = 0` `:50`; Marker-Text = `:38-50` wörtlich; kein Vergleich der beiden Werte in der Datei (bis `:135`
  gelesen, Rest per Marker). `general-commissioning.element.ts:146` `constraint: "desc"` ✓. chip `static_assert`
  `GeneralCommissioningCluster.cpp:186-187` ✓. Nichts zu ändern.

## 8. ADR-Amendments — erlaubte Referenzsätze

**0018 Entscheidung 4 (E17), angekündigt `:267`.** Erlaubt:
- BridgedNode wird zur Laufzeit injiziert, Elternteil muss Aggregator sein (`BDBI.ts:111-125`; steht schon `:169`).
- Der Bridged-Server belegt nur `uniqueId` (`BDBI.ts:39-43`), Default `reachable = true` (`:129-132`);
  `validateBasicInfoAttributes` setzt nichts, wirft bei VendorID 0/>0xFFF4 und ProductID 0 (`val.ts:29-57`,
  `:32-36`, `:38-40`).
- ReachableChanged: Reaktor auf `reachable$Changed` (`BDBI.ts:37`), Emission `:100-102`; `$Changed` nur bei echter
  Änderung (`DS.ts:1692-1697`).
- ConfigurationVersion optional, aktiviert durch Anfangswert, sonst wirft die Erhöhung (`BDBI.ts:22-23`, `:65-70`);
  standalone erhöht sie auch die der Bridge (`:79-88`); Überlauf → 1 (`BasicInformationServer.ts:144-146`).
- UniqueId: 32 Zeichen zufällig (`BasicInformationServer.ts:161-169`), Qualität `FN` (`:157-159`, für Bridged
  `BDBI.ts:93-95`).
- Zustand lebt im Behavior des Endpoints (ein Server je Gerät) — Schluss aus `BDBI.ts:129-132`, als solcher kennzeichnen.
- **Nicht** erlaubt: Aussagen über matter.js' Gruppierungs-/Geräteschlüssel (kein Gegenstück gelesen,
  `fact-pr-d-w2-d5.md` §6).

**0020 Entscheidung 5 (K10, Trust-Modus).** Erlaubt:
- matter.js: DCL-Dienst optional, `undefined` wenn die Umgebung keinen hat (`ControllerCommissioner.ts:720-722`);
  dann keine PAA-/Ketten-/Revocation-Prüfung und der Warn-Befund `DclServiceUnavailable`
  (`DeviceAttestationValidator.ts:225-230`, `:359-366`); ungesetzte Test-Zertifikat-Wahl = Produktion
  (`DclCertificateService.ts:433-435`).
- chip — **Korrektur gegenüber `by_design.md:10367`**: `DeviceCommissioner::Init` nimmt `params.deviceAttestationVerifier`,
  sonst den globalen (`CHIPDeviceController.cpp:502-505`), und liefert `CHIP_ERROR_INVALID_ARGUMENT` nur, wenn auch
  der `nullptr` ist (`:506-511`). Der globale ist per Default **nicht** `nullptr`, sondern der Platzhalter
  `UnimplementedDACVerifier` (`src/credentials/attestation_verifier/DeviceAttestationVerifier.cpp:30-32`, `:82-86`,
  Getter `:205-208`), und `SetDeviceAttestationVerifier(nullptr)` wird ignoriert (`:210-217`). Der Platzhalter ruft
  die Completion nie (`:35-40`) und antwortet `kNotImplemented`/`CHIP_ERROR_NOT_IMPLEMENTED` (`:42-71`). Also: chip
  kommissioniert ohne konfigurierten Verifier nicht ungeprüft (gefolgert aus diesen Zeilen: der Ablauf bleibt an der
  Attestation stehen bzw. die CSR-Prüfung schlägt fehl; nicht ausgeführt), aber **nicht** über den `INVALID_ARGUMENT`-Zweig,
  der bei Default-Aufbau unerreichbar ist. Der Satz „refuses a missing verifier with `CHIP_ERROR_INVALID_ARGUMENT`"
  ist so zu eng/irreführend → im Eintrag `BD-Matter-Attestation-TrustIsNamed` und im Amendment so fassen: „chip hat
  keinen Pfad ohne Verifier: `Init` verlangt einen (`:502-512`), und der Default ist ein Platzhalter, der nichts
  bestätigt (`DeviceAttestationVerifier.cpp:30-86`)".

**0026 Prinzip 7 (E14 Geheimnis am Wert; Persistenz jedes N-Attributs).** Erlaubt:
- matter.js schreibt das Betriebsschlüsselpaar mit der Fabric-Konfiguration (`Fabric.ts:158-163`, `:172`;
  `FabricManager.ts:216-228`); der eine Schlüssel-at-rest-Fall ist DoorLock, Schlüssel als nonvolatile Feld desselben
  State (`DLS.ts:153-164`, `:1574-1578`); ICD-Schlüssel als nonvolatile State-Feld im Klartext
  (`IcdManagementServer.ts:777-792`, `icdKeys` `:790-791`). „Kein Schutz/kein Siegel" ist Schluss aus diesen Zeilen
  (keine Verschlüsselung dort zu sehen), nicht Zitat.
- Nonvolatile: Startwerte `{...defaults, ...storedValues}` (`DS.ts:746-749`; Optionen „override default properties
  in the state class but not values persisted in the store", `:337-339`); gespeichert wird ein Feld, wenn es sich in
  einer Transaktion ändert und in `storeFields` ist (`DS.ts:1662-1667`).
- Übriges aus `BD-Matter-NonVolatile-ConfigurationOverStore`/`-RestoreChecked` (`by_design.md:10375`, `:10379`) nur
  mit deren [unverified]-Kennzeichnungen übernehmen; hier nicht erneut gelesen.

**0029 (Schlüssel im Store → Keystore-Port).** ADR 0029 ist der ICD-ADR; kein ADR nennt bisher einen Keystore
(`grep -i keystore docs/adr/`: kein Treffer zum Betriebsschlüssel). Erlaubt:
- zur ICD-Zeile `:45-49`: matter.js hält die ICD-Schlüssel im Klartext als nonvolatile State
  (`IcdManagementServer.ts:777-792` am Pin; der ADR zitiert `:777-791 at 862ad75f`).
- zum Betriebsschlüssel: die Sätze aus §1 (matter.js `Fabric.ts:75`, `:355-357`, `:172`; chip `OK.h:28-249` mit den
  Einzelzeilen) und §2 (`PS.cpp:262`, `:297-303`).
- chips Default speichert den Betriebsschlüssel über die normale Ablage (`PS.cpp:55` `StoreOperationalKey`,
  aufgerufen `:262`); die in `by_design.md:197` genannten `Server.h:295-300`, `PS.cpp:83`, `OK.h:28-31` hier nur
  `OK.h:28-31` bestätigt, die anderen zwei nicht nachgelesen [U].

## 9. Alte Pin-Zitate → Zeilen am Pin `db91886c`

Diff `db021da0..db91886c`: `FC.ts` +4 Zeilen bei `:106` (nur Doc-Kommentar), `OCS.ts` +1 Import-Zeile oben (+5 am
Ende), `ACS.ts` nur ab `:134` (revokeCommissioning), `Fabric.ts` und `SessionManager.ts` verschoben (Zeilen unten am Pin neu gelesen).

| Ort | altes Zitat | am Pin | Inhalt gleich |
| --- | --- | --- | --- |
| `operational_credentials.go:320-321` | `FailsafeContext.ts:176-185 at db021da0` | `:180-189` | ja (Funktion `:180-190`) |
| ebd. `:320-321` | `OperationalCredentialsServer.ts:143-146` | `:144-147` | ja |
| ebd. `:321` | `OCS.ts:240-245` | `:241-246` | ja |
| ebd. `:322` | `SessionManager.ts:581-606` | `:627-652` | ja (`getNextAvailableSessionId` `:627-645`, `#takeSessionId` `:648-652`) |
| `operational_credentials_test.go:390-391` | `OCS.ts:143-146 → FC.ts:176-185`, `:240-245 at db021da0` | `:144-147 → :180-189`, `:241-246` | ja |
| `operational_credentials_parity_test.go:813-817` | `FC.ts:61`, `:176-185`, `Fabric.ts:537-539`, `:549-551` | `FC.ts:61`, `:180-189`, `Fabric.ts:546-548`, `:558-560` | ja |
| `operational_credentials_expiry_race_test.go:151-153` | `FC.ts:61`, `:176-185` | `:61`, `:180-189` | ja |
| `administrator_commissioning.go:70` | `ACS.ts:46, :92-97 at db021da0` | `:46`, `:92-97` | ja, unverändert — nur Pin-Etikett |
| `administrator_commissioning.go:81` | `administrator-commissioning.element.ts:23, :43, :55` | `:23`, `:43`, `:55` | ja (BC-Feature, `conformance: "BC"` des Kommandos `:41-44`, `BasicWindowOpen`) |
| `administrator_commissioning.go:226-227` | `ACS.ts:59-61, :115-127` | `:58-61`, `:115-127` | Zeilen ja; **Satz prüfen**, s. u. |

- `operational_credentials.go:2111-2114` zitiert schon `db91886c … :61 … :180-189 … :185` — erledigt, als Vorlage.
- **`administrator_commissioning.go:223-227`** „matter.js serves it only through `AdministratorCommissioningServer
  .with("Basic")`": am Pin steht an `:58-59` „This implementation includes all features of
  AdministratorCommissioning.Cluster. You should use AdministratorCommissioningServer.with to specialize the class
  for the features your implementation supports", und `openBasicCommissioningWindow` ist in der Basisklasse
  definiert (`:116-127`, ohne `override`). Dass das Kommando ohne `.with("Basic")` nicht serviert wird, folgt aus
  der Feature-Konformität `BC` (`…element.ts:43`), nicht aus `ACS.ts:59-61`; das Wort `"Basic"` steht dort nicht.
  Vorschlag Wortlaut: „matter.js's server implements it for every feature set and expects `.with` to select the
  features (`ACS.ts:58-59`, `:115-127`); the command's conformance is BC (`…element.ts:43`)". Ob die Basisklasse
  ohne `.with` BC aus hat: nicht gelesen [U].
- Weitere `db021da0`-Zitate in denselben Dateien (rund 60, `grep db021da0 cluster/core/operational_credentials*.go`)
  sind nicht Auftrag und tragen ihr Pin-Etikett korrekt; wer das Etikett auf `db91886c` hebt, muss jede `OCS.ts`-Zeile
  ≥ 8 um +1 und jede `FC.ts`-Zeile ≥ 106 um +4 verschieben und neu lesen — nicht pauschal ersetzen.
- Beim Lesen gefunden: `store/doorlock.go:19` und `by_design.md:5225` `DoorLockServer.ts:1569-1573` → am Pin
  `:1574-1578` (§5).

## 10. Offene Referenzfragen

- **Klemmt `extend`? Nein.** `GCS.ts:90-95` ruft `failsafeContext.extend(fabric, Seconds(expiryLengthSeconds), …)`;
  `FC.ts:90-96` reicht an `reArm` durch; `FT.ts:59-71` stoppt den Timer und startet ihn mit dem gesendeten Wert
  (`:70`), ohne Vergleich mit `failSafeExpiryLengthSeconds` oder einem Restbudget. Die Kumulativgrenze ist ein
  eigener Timer ab Kontextbau, der `expire()` ruft (`FT.ts:33-35`); `reArm` fasst ihn nicht an. Wirkung: das
  Fail-Safe endet spätestens am Kumulativ-Timer, der Wert selbst wird nicht gekürzt.
- **`GCS.ts:90-95`, `:101-107` gegen `cluster/core/general_commissioning.go:773-780` — hält am Pin.** `:90-95` =
  extend mit dem Wert wie gesendet; `:101-107` = neuer `ServerNodeFailsafeContext` mit `expiryLength:
  Seconds(expiryLengthSeconds)` (`:104`) und `maxCumulativeFailsafe` aus dem State (`:105`). chip:
  `GeneralCommissioningCluster.cpp:439-441` (`ArmFailSafe(…, Seconds16(commandData.expiryLengthSeconds))`) ✓,
  `FailSafeContext.cpp:112-119` (Kumulativ-Timer nur beim ersten Arm `:112-117`, Arm-Timer mit dem Wert `:119-120`)
  ✓; Funktion `:106-133` ✓. Dem Go-Kommentar fehlt nur das Pin-Etikett an `:775`.
  Randnotiz (nicht Auftrag): `general_commissioning.go:792-795` „matter.js GeneralCommissioningServer.ts maps this
  to BusyWithOtherAdmin" — belegbar nur als: `MatterFlowError` → BusyWithOtherAdmin (`GCS.ts:122-129`), z. B.
  „FailSafe already expired." (`FT.ts:49-51`); einen Pfad „Kumulativgrenze überschritten" hat matter.js nicht [U
  als Entsprechung].
- **Schema-Default ConfigurationVersion = 1 am Bridged-Endpoint — greift nicht für das nicht gesetzte optionale
  Attribut.** Schema: Basis `default: 1`, `min 1`, `N` (`basic-information.element.ts:103-106`), Bridged
  `conformance: "[Rev >= v6]"` (`bridged-device-basic-information.element.ts:48`); Snapshot `effective.default 1`.
  matter.js' eigener Test baut ein Bridged-Gerät ohne Wert (`bridge-helpers.ts:14`) und erwartet den Wurf „not
  enabled" (`ConfigurationVersionTest.ts:110-125`), d. h. `state.configurationVersion === undefined` trotz
  Schema-Default; dazu `ValidatedElements.ts:252`, `:269-277` (nicht gelistet ohne State-Wert). Test nicht
  ausgeführt; der Mechanismus, der den Schema-Default für optionale Attribute auslässt, nicht gelesen [U].
- **Event bei Anfangswert `reachable: false` — bleibt [U], gefolgert nein.** Der Reaktor wird in `initialize`
  registriert (`BDBI.ts:37`); `$Changed` wird nur notiert, wenn sich ein Wert in einem Commit ändert
  (`DS.ts:1689-1708`); der konfigurierte Anfangswert ist Teil von `initialValues` (`DS.ts:746-749`), kein Commit.
  Nicht bis zum Ende gelesen, nicht ausgeführt.
- Weiter offen [U]: welche matter.js-Version matterjs-server `0bd06f2` auflöst (nicht angefasst).

## 11. `bootid` in `by_design.md`

**Erledigt.** Einziger Treffer `by_design.md:1282`: das Audit-Zitat „bootid-basiert" in
`BD-Matter-EndpointID-Persistent`, kein Paketname; der Satz nennt `endpoint.Config.UniqueIDSalt`. `:1278`
(`BD-Matter-UniqueID-Stable`) nennt `node.Config.RotateUniqueIDs`/`UniqueIDSalt`. Kein Paket `bootid` im Baum
(`grep -rn bootid --include=*.go`: leer). matter.js-Satz dort hält: `createUniqueId` 32 Zeichen
(`BasicInformationServer.ts:161-169`), Qualität `FN` (`:157-159`).

## Tabelle

| Eintrag | Datei / Ort | Art | Quellzeilen |
| --- | --- | --- | --- |
| `BD-chip-OperationalKeystore-Port` (neu) | `by_design.md` Register `:99ff` | Register-Zeile, surface no | `Fabric.ts:75`, `:355-357`, `:172` (`:161-163`); `OK.h:28-249`; Test `TestPersistentStorageOpKeyStore.cpp:139-306` |
| ders. | `by_design.md` neuer Abschnitt | neuer Eintrag: Port + drei Default-Divergenzen + Commit-Fehler | §1; `FT.cpp:1604-1608`, `:1618`, `PS.cpp:204`, `:244`, `FC.ts:259` (D6f); `FC.ts:61`, `:185-187`, `FT.cpp:1563`, `:1617`, `OCC.cpp:359-376`, `PS.cpp:205-209` (D6g); `PS.cpp:262`, `:297-303` (Pending); `FT.cpp:2064-2071` |
| B7-Satz | `by_design.md:4642-4645` | Satz ersetzen | Verweis auf neuen Eintrag; keine neue Referenz |
| `…ConfigurationVersionAlwaysServed` | `by_design.md:5258-5272` | schließen | `BDBI.ts:22-23`, `:65-70`; `ConfigurationVersionTest.ts:110-125` |
| testparity „not enabled" | `script/testparity/register.json:3599-3602` | `missing` → portiert, Grund neu | Go `configuration_version_parity_matterjs_test.go:203` |
| `BD-Matter-BridgedVendorNameFallback` | `by_design.md:1074-1086` | schließen (überholt durch W2-D5a) | `BDBI.ts:39-43`, `val.ts:29-57`, `ValidatedElements.ts:252`, `:269-277` |
| W2-D5a, W2-D5c | — | kein Eintrag (Parität) | `BDBI.ts:39-43`, `:129-132`; `val.ts:32-36`, `:38-40`; `…element.ts:26-29`, `:39` |
| L02-D02 „rebuilt on every dispatch" | `by_design.md:1450`; `:9712`; `bridge/subscribe.go:3486` | Go-Satz neu fassen | Go `endpoint/dispatcher.go:132-150`; B8 |
| `BD-chip-ElectricalEnergy-CumulativeEventOnChange` | `by_design.md:9712` | Go-Zeile + 4d-Satz; Referenz bleibt | `ElectricalEnergyMeasurementServer.ts:44-62`; `…Cluster.cpp:442-469`; Go `subscribe.go:3477-3502` |
| `BD-Matter-DoorLock-CredentialCipher` | `by_design.md:5225`; `store/doorlock.go:19` | Zitatkorrektur `:1569-1573` → `:1574-1578` | `DLS.ts:153-164`, `:154-155`, `:245-250`, `:1574-1578` |
| `BD-Matter-CertValidityNotEnforced` | `by_design.md:7760-7786` | neu fassen (Titel, Go-Zeilen, TimeSource-Sätze raus) | `OperationalBase.ts:99-106`; `CertificateAuthority.ts:233`, `:263`, `:304`; `asn.ts:18-22`; Go `verify.go:632-642`, `:35-40` |
| K7-Finding | `matter_behaviour_findings_closed.md` | nachtragen (in `28c6890a5` gelöscht, nicht verschoben) | `GCS.ts:40-43`, `:45-48` |
| `BD-chip-GeneralCommissioning-FailSafeLimitsConsistent` | `by_design.md:250`, `:10363` | bestätigt, keine Änderung | `GCS.ts:37-50`; `…Cluster.cpp:186-187` |
| `BD-Matter-Attestation-TrustIsNamed` | `by_design.md:10367` | chip-Satz korrigieren | `CHIPDeviceController.cpp:502-512`; `DeviceAttestationVerifier.cpp:30-86`, `:205-217` |
| ADR 0018 E4 | `docs/adr/0018-*.md` nach `:267` | Amendment | §8 (BDBI-Zeilen) |
| ADR 0020 E5 | `docs/adr/0020-*.md` | Amendment | §8 (matter.js DCL-Zeilen; chip korrigiert) |
| ADR 0026 P7 | `docs/adr/0026-*.md` | Amendment | §8 (`Fabric.ts`, `DLS.ts`, `IcdManagementServer.ts:777-792`, `DS.ts:746-749`, `:337-339`, `:1662-1667`) |
| ADR 0029 | `docs/adr/0029-*.md:45-49` | Amendment-Satz | `IcdManagementServer.ts:777-792`; §1/§2 |
| Pin-Zitate | `cluster/core/operational_credentials.go:320-322`, `…_test.go:390-391`, `…_parity_test.go:813-817`, `…_expiry_race_test.go:151-153` | Zeilen + Etikett | §9-Tabelle |
| Pin-Zitate AdmComm | `administrator_commissioning.go:70`, `:81`, `:226-227` | Etikett; `:223-227` Wortlaut | §9 |
| `bootid` | `by_design.md` | erledigt | §11 |

## Gegenread D10b (2026-12-09)

Go `12f2bc7f3`, matter.js `db91886cbe`, connectedhomeip `6170af8461b` (alle drei `git rev-parse` gemessen). Gelesen:
jede Stelle am HEAD gegen diese Notiz, die zitierten Zeilen am Pin mit `sed -n` erneut gelesen. Nichts ausgeführt.
**Ergebnis: Freigabe mit Auflage** — ein Befund medium (M1) und ein medium der Zitatform (M2), sonst low.

### Befunde

- **M1 (medium) — `docs/adr/0038-operational-keystore-port.md`, Abschnitt „Better than …", Zeile „Than
  connectedhomeip": „`New` returns key and CSR in one call"** steht als Unterschied zu chip da und ist an beiden
  Enden falsch: Go `New` gibt nur die CSR zurück (`contract/keystore.go:57`, `(csr []byte, err error)`), und chips
  `NewOpKeypairForFabric` zieht das Paar und schreibt die CSR ebenfalls in einem Aufruf (`OK.h:59-60`, Signatur
  `:80`). Steht nicht in dieser Notiz. Korrigiert: „**Than connectedhomeip:** the same lifecycle, but the fabric
  index stays matter.js's (bound at `Activate`), and the signing surface is Go's `crypto.Signer`, which HSM and KMS
  libraries already implement."
- **M2 (medium, Zitatform) — `docs/adr/0018-*.md` Amendment, zweiter und dritter Punkt:** die nackten `(:129-132)`
  („inferred from the state class") und `(:39-43)`, `(:129-132)` („backfills `uniqueId` alone") stehen hinter
  `packages/node/src/behavior/state/managed/Datasource.ts:1692-1697` und lesen sich als Datasource-Zeilen; gemeint
  und am Pin richtig ist `BridgedDeviceBasicInformationServer.ts`. Korrigiert: Dateiname an beiden Stellen
  ausschreiben (`BridgedDeviceBasicInformationServer.ts:129-132`; `BridgedDeviceBasicInformationServer.ts:39-43`,
  `:129-132`). Wie `script/citecheck` die Stellen bindet: nicht gemessen.
- **L1 (low) — Pin-Etikett entfernt statt gehoben:** `cluster/core/administrator_commissioning.go:70`, `:81`,
  `:223-227` und `cluster/core/operational_credentials.go:318-321` trugen `at db021da0`; der Diff streicht das
  Etikett, §9 verlangte es auf `db91886c`. Zeilen und Sätze halten am Pin (unten). Korrigiert: je `at db91886c`
  anhängen, wie die übrigen Zitate derselben Dateien (z. B. `administrator_commissioning.go:237`,
  `operational_credentials.go:838`).
- **L2 (low) — `cluster/core/general_commissioning.go:~775`:** `GeneralCommissioningServer.ts:90-95, :101-107`
  ohne Etikett (chip daneben hat `at 6170af84`). Zeilen halten am Pin. Korrigiert: `… :101-107 at db91886c`.
- **L3 (low) — `by_design.md:252` (Register-Zeile):** „no seam stands between the fabric and its key" steht ohne
  Kennzeichnung; der Eintrag `:10354` und ADR 0038 kennzeichnen es als Schluss. Korrigiert: „… (`:161`); that no
  seam stands between the fabric and its key is inferred (presence: `sign`)".
- **L4 (low, Zitatform) — `by_design.md:5246` (zurückgezogen):** das letzte `(:22-23)` („leaves to the host")
  folgt auf `ConfigurationVersionTest.ts:110-125` und Go-Dateien. Korrigiert:
  `BridgedDeviceBasicInformationServer.ts:22-23`. Gleiche Form in `:7736`: `:99`, `:100`, `:101-102`, `:103-105`
  stehen vor dem Dateinamen `OperationalBase.ts:99-106` — inhaltlich richtig, Datei vorziehen.

### Hält (am Pin nachgelesen)

- `by_design.md:10354` Eintrag: `Fabric.ts:75`, `:161`, `:163`, `:172`, `:355-357`, `:546-548`;
  `FabricManager.ts:216-228`; `FC.ts:61`, `:185`, `:186-187`, `:259`; `OK.h:28-249`, `:62-63`, `:65`, `:67`,
  `:75-76`, `:87-88`, `:97-98`, `:105-109`, `:114-115`, `:179-180`, `:184-186`; `FT.cpp:1563`, `:1604-1608`,
  `:1617`, `:1618`, `:2064-2071` (`:2066`, `:2068`); `PS.cpp:204`, `:205-209`, `:244`, `:262`, `:297-303`
  (`:301`); `OCC.cpp:359-376`; Test `:139-306`, `TestEphemeralKeys` `:308`, `TestMigrationKeys` `:330`. „No seam"
  als Schluss gekennzeichnet; beide [U] („no earlier guard … not read", „when in the AddNOC flow was not read")
  stehen als unverified. Nichts überdehnt.
- `:4630` (B7): keine neue Referenzaussage, Verweis auf den Eintrag. `:1436`: reiner Go-Satz.
- `:1075`, `:5246` (zurückgezogen): `BDBI.ts:22-23`, `:39-43`, `:58-59`, `:65-70`; `val.ts:29-57`;
  `ValidatedElements.ts:252`, `:269-274`. Beide Apple-Sätze als unverified gekennzeichnet.
- `:9691`: `ElectricalEnergyMeasurementServer.ts:44-62` (emit ohne Vergleich `:54-62`),
  `ElectricalEnergyMeasurementCluster.cpp:442-469` (`kMustReport` `:450`, `:459`), Go `subscribe.go:3477-3502`
  (Kommentar ab `:3477`, nächste Funktion `:3503`).
- `:5213`, `:197` (K5): `DLS.ts:153-164`, `:245-250`, `:1574-1578`, Marker-Text = `:1577-1578`;
  `LockAuth.ts:129-278` ist `class Store` (`:129` bis `}` `:278`). Die in §8 offenen chip-Zeilen von `:197` jetzt
  gelesen: `Server.h:295-300` (Default-Keystore über `persistentStorageDelegate`), `PS.cpp:83`
  (`SyncSetKeyValue(…FabricOpKey…)`, `:82-83`) — halten.
- `:7736`: `OperationalBase.ts:99-106` mit den Einzelzeilen; `CertificateAuthority.ts:233`, `:263`, `:304`;
  `asn.ts:18-22`; „names no reason" steht; chip-Policy als unverified.
- `:10346`: `ControllerCommissioner.ts:720-722`; `DeviceAttestationValidator.ts:225-230`, `:359-366`;
  `ControllerCommissioningFlow.ts:126-127` (stand nicht in §8, jetzt gelesen: optionales Feld „Looked up from
  environment"); `DclCertificateService.ts:433-435`; `CHIPDeviceController.cpp:502-512`, `:502-505`, `:506-511`;
  `DeviceAttestationVerifier.cpp:30-86`, `:210-217`. Wortlaut = der korrigierte aus §8.
- ADR 0038 Context, Decision 1 und 4, Alternatives: decken sich mit §1/§2; Fehlerzuordnung `:75-76`, `:114-115`,
  `:97-98` in der genannten Reihenfolge richtig; `Crypto::OperationalKeystore` (`OK.h:25-28` Namespace).
- ADR 0018 (bis auf M2): `BDBI.ts:37`, `:100-102`, `:22-23`, `:65-70`, `:79-88`, `:93-95`; `DS.ts:1692-1697`;
  `BasicInformationServer.ts:144-146`, `:157-159`, `:161-169`; Schluss „one server per device" gekennzeichnet;
  keine Aussage über Gruppierungsschlüssel in matter.js.
- ADR 0020, 0026, 0029: Wortlaut und Zeilen wie §8 (`Fabric.ts:158-163`, `:172`; `DS.ts:337-339`, `:746-749`,
  `:1662-1667`; `IcdManagementServer.ts:777-792`, `:790-791`); „protects none" als Schluss gekennzeichnet.
- `matter_behaviour_findings_closed.md:1279ff` (K7): `GCS.ts:40-43`, `:45-48`;
  `GeneralCommissioningCluster.cpp:186-187`. Der Zusatz „`:39-41` and `:44-46` are lines at `862ad75f`" stand
  nicht in §7; gemessen (`git show 862ad75f:…GeneralCommissioningServer.ts`, `:39-46`) — hält.
- Go-Kommentare (Inhalt): `ACS.ts:46`, `:92-97`, `:58-59`, `:115-127`; `…element.ts:23`, `:43`, `:55`;
  `OCS.ts:144-147`, `:241-246`; `FC.ts:180-189`; `SessionManager.ts:627-652`; `bridge/subscribe.go:3403`
  (`OccupancySensingServer.ts:67-74`, `:88-90 at db021da0`, an `db021da0` und am Pin gleich), `:3486`;
  `store/doorlock.go:19` (`:1574-1578`).
- `docs/guides/persistence.md`, `docs/security.md`: die Keystore-Sätze des Diffs behaupten nichts über matter.js
  oder chip.
- Nebenpunkt `store/icd_cipher.go:26` `IcdManagementServer.ts:787-791 at db91886c`: richtig am Pin — `:788`
  `export class State`, `:790` `@field(listOf(IcdKeyEntry), nonvolatile)`, `:791` `icdKeys`, `}` `:792`. Engerer
  Bereich als §8 (`:777-792` schließt `IcdKeyEntry` ein), kein Widerspruch; nichts zu ändern.
- Nachtrag zu §1 [U]: `OK.h:207-209` (aus `contract/keystore.go:30`) gelesen — „temporarily active … Otherwise, the
  last committed private key is used" — hält.
