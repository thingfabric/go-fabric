# Faktnotiz PR D, Welle 2, Brief D6 „Keystore-Port"

- Datum: 2026-12-09. Go-HEAD `11d3ac7d8` (Branch `wave/2026-12-08-pr-d`).
- Pins (per `git rev-parse HEAD` geprüft): matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02`,
  connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20`.
- Pfade: chip relativ zu `../connectedhomeip/`, matter.js relativ zu `../matter.js/`, Go relativ zum Repo.
- **[U]** = nicht gelesen / nicht verifiziert. Alles ohne [U] steht in der genannten Zeile.
- Kürzel: `OK.h` = `src/crypto/OperationalKeystore.h`, `PS.cpp`/`PS.h` =
  `src/crypto/PersistentStorageOperationalKeystore.{cpp,h}`, `FT` = `src/credentials/FabricTable.cpp`,
  `OC` = `src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp`.

## 1. chip `OperationalKeystore.h` — Semantik je Methode

Befund (Kommentare der Schnittstelle; Fehlercodes wörtlich aus den `@retval`-Zeilen):

| Methode | Zeile | Semantik |
| --- | --- | --- |
| `HasPendingOpKeypair()` | `OK.h:35-42` | true, sobald ein Schlüssel aus `NewOpKeypairForFabric` existiert und weder Commit noch Revert lief — **auch wenn er noch nicht aktiv ist** (`:38-40`). Kein Fabric-Index-Parameter. |
| `HasOpKeypairForFabric(idx)` | `OK.h:44-56` | true nur, wenn `SignWithOpKeypair` für die Fabric jetzt gelänge: committeter Schlüssel **oder** aktivierter Pending (`:47-49`). Nur `New` ohne `Activate` und ohne alten Schlüssel → false (`:50-51`). |
| `NewOpKeypairForFabric(idx, outCSR)` | `OK.h:58-80` | Erzeugt Schlüssel **und CSR** in einem Aufruf (`:59-60`). Schlüssel ist temporär, signierfähig erst nach `Activate` (`:62-63`), zerstört durch `RevertPendingKeypair` vor Commit (`:63-64`). Bestehender Pending **derselben** Fabric wird ersetzt (`:65`). „Only one pending operational keypair is supported at a time" (`:67`). Fehler: `BUFFER_TOO_SMALL` (`:73`), `INCORRECT_STATE` nicht initialisiert (`:74`), `INVALID_FABRIC_INDEX` bei Pending für **andere** Fabric oder ungültigem Index (`:75-76`), `NOT_IMPLEMENTED` wenn nur Signieren unterstützt (`:77`). |
| `ActivateOpKeypairForFabric(idx, nocPublicKey)` | `OK.h:82-102` | Macht den Pending temporär zum Signierschlüssel, **nur wenn** `nocPublicKey` zum letzten `New` passt (`:83-85`). Zweck wörtlich: für AddNOC und UpdateNOC, damit der Schlüssel „can be used for CASE while not committing it yet to permanent storage" (`:87-88`). Fehler: `INCORRECT_STATE` (`:94`), `INVALID_FABRIC_INDEX` kein passender Pending (`:95-96`), `INVALID_PUBLIC_KEY` (`:97-98`), `NOT_IMPLEMENTED` (`:99`). |
| `CommitOpKeypairForFabric(idx)` | `OK.h:104-120` | Macht den Pending dauerhaft, **ersetzt** einen früher committeten (`:105-107`); „to be used when CommissioningComplete is successfully received" (`:109`). Fehler: `INCORRECT_STATE` nicht initialisiert **oder `Activate` noch nicht gerufen** (`:114-115`), `INVALID_FABRIC_INDEX` kein Pending für `idx` (`:116`), `NOT_IMPLEMENTED` (`:117`). |
| `ExportOpKeypairForFabric(idx, out)` | `OK.h:122-138` | Liest den **committeten** Schlüssel aus. Nicht rein virtuell: Default `NOT_IMPLEMENTED` (`:135-138`). `UNSUPPORTED_CHIP_FEATURE`, wenn Export aus Sicherheitsgründen nicht geht (`:128`); `PERSISTED_STORAGE_VALUE_NOT_FOUND` ohne Schlüssel (`:131`). |
| `MigrateOpKeypairForFabric(idx, other)` | `OK.h:140-160` | Übernimmt den Schlüssel aus einem anderen Keystore. Default `NOT_IMPLEMENTED` (`:157-160`). |
| `RemoveOpKeypairForFabric(idx)` | `OK.h:162-176` | „for fail-safe handling and RemoveFabric. Removes both the pending operational keypair for the fabricIndex (if any) and the committed one (if any)" (`:165-166`). Fehler: `INCORRECT_STATE` (`:171`), `INVALID_FABRIC_INDEX` kein Schlüssel (`:172`), `NOT_IMPLEMENTED` (`:173`). |
| `RevertPendingKeypair()` | `OK.h:178-188` | Gibt den Pending frei, sodass wieder der zuvor committete signiert (`:179-180`); „when a fail-safe expires prior to CommissioningComplete" (`:182`). **Kein Fehlerkanal:** „cannot error-out and must always succeed, even on a no-op" (`:184-186`). Kein Parameter. |
| `SupportsSignWithOpKeypairInBackground()` | `OK.h:191-202` | Default false; bei true muss sich der Keystore selbst schützen (Mutex), weil CASE jederzeit im Hintergrund signieren kann (`:194-197`). |
| `SignWithOpKeypair(idx, msg, outSig)` | `OK.h:204-222` | Signiert mit dem aktiven Schlüssel: aktivierter Pending hat Vorrang, sonst der zuletzt committete (`:207-209`). Fehler: `INCORRECT_STATE` (`:216`), `INVALID_FABRIC_INDEX` kein aktiver Schlüssel (`:217-218`). |
| `AllocateEphemeralKeypairForCASE()` / `ReleaseEphemeralKeypair()` | `OK.h:224-248` | Vorhanden. Nur für CASE-Ephemeral-Schlüssel (`:229`); mehrere gleichzeitig müssen möglich sein (`:231-234`); Rückgabe nur über `Release…` (`:236-238`). |

Antworten auf die Einzelfragen:

- **Pending gleichzeitig:** genau einer, global (`OK.h:67`); zweites `New` für andere Fabric → `INVALID_FABRIC_INDEX`
  (`OK.h:75-76`), für dieselbe Fabric → Ersatz (`OK.h:65`).
- **Pending signiert vor Commit:** ja, aber erst nach `Activate` (`OK.h:62-63`, `:87-88`, `:207-209`). Nur `New` reicht
  nicht (Test `TestPersistentStorageOpKeyStore.cpp:234-236`: `INVALID_FABRIC_INDEX`).
- **Neustart mit Pending:** die Schnittstelle sagt dazu nichts ausdrücklich **[U]** (kein Satz in `OK.h` zu Neustart).
  Für die Default-Implementierung siehe §2 (Pending nur RAM).

## 2. chip `PersistentStorageOperationalKeystore` — Default

Befund:

- Einordnung: „legacy behavior of `FabricTable` … baseline example" (`PS.h:33-36`); Warnung, dass Rohschlüssel nicht
  durch Storage-APIs wandern sollen (`PS.h:38-40`, `PS.cpp:50-54`).
- **Pending nur im RAM:** Zustand = `mPendingFabricIndex`, `mPendingKeypair`, `mIsPendingKeypairActive`
  (`PS.h:112-114`); `Init` setzt alle zurück (`PS.h:59-68`). `NewOpKeypairForFabric` schreibt nichts in den Storage
  (`PS.cpp:200-237`; Test `:211-212` „No storage done by NewOpKeypairForFabric"). `Activate` setzt nur das Flag
  (`PS.cpp:249`; Test `:242-243` „Activating does not store").
- `New`: prüft Storage (`:203`), Index (`:204`), anderer Pending-Index → `INVALID_FABRIC_INDEX` (`:206-209`),
  Puffer (`:210`); verwirft den alten Pending (`:213`), erzeugt Schlüssel (`:215-218`) und CSR (`:226`).
- `Activate`: kein Pending → `INVALID_FABRIC_INDEX` (`:243`); Index ≠ Pending-Index → `INVALID_FABRIC_INDEX` (`:244`);
  Public-Key-Vergleich → `INVALID_PUBLIC_KEY` (`:247`).
- **`Commit` schreibt** den serialisierten Schlüssel als TLV {Version=1, Schlüssel} unter
  `FabricOpKey(fabricIndex)` (`PS.cpp:262`, `StoreOperationalKey` `:55-87`, Version `:42`), nur wenn aktiviert
  (`:259`, sonst `INCORRECT_STATE`). Bei Schreibfehler bleibt alles pending (`:261-263`); bei Erfolg
  `ResetPendingKey` (`:265-266`).
- **`Revert`:** nur `ResetPendingKey` — „we never stored anything" (`PS.cpp:297-303`); der gespeicherte Schlüssel
  bleibt unberührt.
- `Sign`: aktiver Pending der Fabric zuerst (`PS.cpp:311-316`), sonst aus dem Storage laden und signieren
  (`:318`, `SignWithStoredOpKey` `:138-166`; fehlt der Eintrag → `INVALID_FABRIC_INDEX` `:155-158`).
- `Remove`: Pending derselben Fabric verwerfen (`PS.cpp:283-286`), Storage-Eintrag löschen (`:288`); fehlt er →
  `INVALID_FABRIC_INDEX` (`:289-292`).
- `HasOpKeypairForFabric`: aktiver Pending (`PS.cpp:181-184`) oder lesbarer Storage-Eintrag (`:194-197`).
- `Finish()` verwirft den Pending (`PS.h:73-79`).
- **Neustart mit Pending (gefolgert aus obigen Zeilen, kein eigener Test gelesen):** der Pending ist weg, ein vor dem
  Fail-Safe committeter Schlüssel liegt unverändert im Storage.

## 3. chip — Keystore im Fail-Safe-Pfad

Befund:

- **CSRRequest** (`OC:329-378`): `isForUpdateNOC` gelesen (`:329`), im Fail-Safe-Kontext vermerkt (`:333`); über PASE
  mit `IsForUpdateNOC` → `InvalidCommand` (`:338-339`); Fail-Safe nötig (`:341`); nach NOC-Kommando →
  `ConstraintError` (`:342`). Fabric-Index für die CSR nur bei Update gesetzt = zugreifende Fabric (`:359-363`), dann
  `fabricTable.AllocatePendingOperationalKey` (`:365`); Fehler → `Failure` (`:372-376`).
- `FabricTable::AllocatePendingOperationalKey` (`FT:1582-1622`): ohne Keystore `INCORRECT_STATE` (`:1585`); wenn schon
  Pending-Fabric-Daten da sind `INCORRECT_STATE` (`:1587-1589`); Update-Fall: gegebener Index, Flag
  `kIsPendingKeyForUpdateNoc` (`:1595-1602`), verboten bei pending Root (`:1598`); Add-Fall: nächster freier Index,
  Flag gelöscht (`:1604-1608`); Tabelle voll → `NO_MEMORY`, kein Schlüssel (`:1610-1613`); dann
  `NewOpKeypairForFabric` (`:1618`) und `kIsOperationalKeyPending` (`:1619`).
  → Ein **wiederholter CSRRequest vor AddNOC/UpdateNOC erzeugt einen neuen Schlüssel** (`OK.h:65`, `PS.cpp:213`).
- **AddNOC** (`OC:461-509`): `HasPendingOperationalKey` (`:461-462`, `FT:1546-1559`); kein Pending → `MissingCsr`
  (`:477`); CSR war für Update → `ConstraintError` (`:478`); `AddNewPendingFabricWithOperationalKeystore` (`:507`).
  Darin: Keystore muss committeten oder Pending-Schlüssel haben, sonst `KEY_NOT_FOUND` (`FT:1734-1738`); in
  `AddOrUpdateInner` **`ActivateOpKeypairForFabric(fabricIndex, nocPubKey)`** wenn Pending existiert (`FT:895-901`),
  sonst muss ein committeter da sein (`FT:902-905`). Fehler danach im Kommando → `RevertPendingOpCertsExceptRoot`
  (`OC:573-578`, `FT:1755-1759`) — das ruft den Keystore **nicht** (`FT:2107-2135`); der Pending-Schlüssel bleibt.
- **UpdateNOC** (`OC:634-656`): kein Pending → `MissingCsr` (`:645`); CSR nicht für Update → `ConstraintError`
  (`:646`); über PASE → Fehlerstatus (`:648-649`); `UpdatePendingFabricWithOperationalKeystore` (`:652`), gleiche
  Keystore-Prüfung (`FT:1784-1787`) und derselbe `Activate` über `AddOrUpdateInner` (`FT:1837`, `:895-901`).
- **CommissioningComplete:** `GeneralCommissioningCluster.cpp:543-545` → `CommitPendingFabricData`, nur wenn ein
  NOC-Kommando lief. In `FT:1857-2082`: Vorprüfung „kein Betriebsschlüssel" → interner Fehler (`:1905-1912`), dann
  alles Pending verwerfen inkl. `RevertPendingKeypair` (`:1936-1946`). Transaktion: Commit-Marker (`:1952`),
  Metadaten (`:1984`), dann **`CommitOpKeypairForFabric`** nur wenn `HasOpKeypairForFabric && HasPendingOpKeypair`
  (`:1993-1996`), bei Fehler `RevertPendingKeypair` (`:1997-2002`); danach Zertifikate (`:2024`). Sticky-Fehler →
  `Delete(fabricIndex)` + `RevertPendingFabricData` — **auch bei Update** („Blow-away everything … even on Update",
  `:2064-2071`). Commit-Marker wird am Ende gelöscht (`:2079`).
- **Fail-Safe-Ablauf:** `FailSafeContext.cpp:66-77` → Ereignis mit `addNoc…`/`updateNoc…` (`:88-95`) →
  `OC:1138-1195` `FailSafeCleanup`: Sitzungen der Fabric beenden (`:1170-1173`), **`RevertPendingFabricData`**
  (`:1175`) → `RevertPendingKeypair` (`FT:2084-2093`), bei AddNOC zusätzlich `fabricTable.Delete` (`:1180-1186`) →
  `RemoveOpKeypairForFabric`, „not found" toleriert (`FT:986-995`).
- **UpdateNOC → Ablauf stellt den alten Schlüssel wieder her: ja**, weil der alte nie überschrieben wurde: Revert
  verwirft nur den RAM-Pending (`PS.cpp:297-303`), `Sign` fällt auf den gespeicherten zurück (`PS.cpp:318`);
  Schnittstellen-Zusage `OK.h:179-180`.
- **Neustart:** `FabricTable::Init` findet einen Commit-Marker → `Delete(commitMarker.fabricIndex)` (`FT:1129-1141`),
  was auch den Keystore-Eintrag entfernt (`FT:988`). Ohne Marker (Absturz vor CommissioningComplete) wird der Keystore
  in `Init` nicht angefasst (`FT:1078-1150`); `Shutdown` ruft `RevertPendingFabricData` (`FT:1177`).
- Signieren: `FabricTable::SignWithOpKeypair` → Keystore, außer bei injiziertem Schlüssel (`FT:1528-1544`);
  CASE-Ephemeral über den Keystore (`FT:1439-1451`).

## 4. chips Keystore-Tests als Parity-Quelle

Befund — `src/crypto/tests/TestPersistentStorageOpKeyStore.cpp`:

- `TestBasicLifeCycle` `:139-306` — die Hauptquelle. Schritte, die ein Go-Port übernehmen sollte:
  vor `Init` scheitern Activate/New/Commit/Remove mit `INCORRECT_STATE` (`:147-165`); `New` → Pending ja, „Has" nein
  (`:174-177`); zweites `New` derselben Fabric → anderer Public Key (`:184-200`); `New` für andere Fabric bei Pending
  → `INVALID_FABRIC_INDEX`, Pending bleibt (`:190-195`); ungültige Indizes (`:202-209`); `New` speichert nichts
  (`:211-213`); nach Fehler bleibt der vorige Pending gültig (`:215-216`); Activate mit falscher Fabric →
  `INVALID_FABRIC_INDEX` (`:218-223`); Activate mit falschem Public Key → `INVALID_PUBLIC_KEY` (`:225-230`);
  Signieren vor Activate scheitert (`:232-236`); Activate speichert nicht, „Has" wird true (`:238-246`); Signieren
  für falsche Fabric scheitert (`:248-251`); Signatur passt zum Pending, nicht zum ersetzten (`:253-263`); Commit mit
  falscher Fabric scheitert, Pending bleibt (`:265-270`); Commit → kein Pending mehr, ein Storage-Eintrag
  (`:272-278`); Export (`:280-286`); Signieren nach Commit mit dem ehemals pending Schlüssel (`:288-295`); Remove →
  nichts mehr da (`:297-303`).
- `TestEphemeralKeys` `:308-328`; `TestMigrationKeys` `:330-382` (nur relevant, wenn der Port Export/Migration trägt).
- **Lücke:** diese Datei ruft `RevertPendingKeypair` nirgends auf dem geprüften Keystore (einziger Treffer `:120`, die
  leere Methode des Test-Doubles). Der Revert-Fall „Update → Ablauf → alter Schlüssel signiert" steht dort nicht.

Weitere Quellen:

- `src/crypto/tests/TestPSAOpKeyStore.cpp`: `TestBasicLifeCycle` `:51`, `TestEphemeralKeys` `:179`,
  `TestPendingKeypairRevertPreservesActiveKeyWithCustomAllocator` `:196-258`, `TestMigrationKeys` `:260`,
  `TestKeyAllocation` `:337`. Der Fall `:196-258` ist der einzige gelesene „committeter Schlüssel überlebt den
  Pending": zweites `New`+`Activate` nach Commit (`:236-243`), dann signiert wieder der alte (`:250-254`).
  **Achtung:** er entfernt den Pending mit `RemoveOpKeypairForFabric` (`:246`) und erwartet danach
  `HasOpKeypairForFabric == true` (`:248`) — das widerspricht dem Wortlaut `OK.h:165-166` („both … and the committed
  one"). Die PSA-Implementierung selbst wurde nicht gelesen **[U]**; nicht als Semantik übernehmen, ohne sie zu lesen.
- `src/credentials/tests/TestFabricTable.cpp` (nur Fallnamen gelesen, Inhalte **[U]**): `TestBasicAddNocUpdateNocFlow`
  `:682`, `TestPersistence` `:1494`, `TestAddNocFailSafe` `:1804`, `TestUpdateNocFailSafe` `:2029`,
  `TestAddRootCertFailSafe` `:2353`, `TestEphemeralKeys` `:2943`, `TestCommitMarker` `:2998`. Das sind dem Namen nach
  die Quellen für „Ablauf verwirft / stellt wieder her" und „Neustart"; vor dem Portieren lesen.

## 5. matter.js zum Vergleich

Befund:

- `packages/protocol/src/fabric/Fabric.ts:75` `readonly #keyPair: Key`; `:120` aus `config.keyPair`; `sign` `:355-357`
  ruft `this.crypto.signEcdsa(this.#keyPair, data)`. Der Schlüssel steht in der persistierten Konfiguration
  (`config` `:164-172`, `keyPair: this.#keyPair.keyPair`). `matchesKeyPair` vergleicht Public **und Private** Key
  (`:375-378`).
- **Keine Keystore-Naht:** `grep -rn 'Keystore|keystore|KeyStore'` über `packages/protocol/src/fabric`,
  `packages/protocol/src/common/FailsafeContext.ts` und `packages/node/src/behaviors/operational-credentials` liefert
  keinen Treffer. Andere Verzeichnisse nicht durchsucht **[U]**.
- **Erzeugung:** beim Aufbau des Fail-Safe-Kontexts, nicht beim CSRRequest: `FailsafeContext.ts:60-61`
  `FabricBuilder.create(...)` → `crypto.createKeyPair()` (`Fabric.ts:546-548`).
- **CSRRequest:** `OperationalCredentialsServer.ts:119-151`; PASE + `isForUpdateNoc` → `InvalidCommand` (`:128-130`);
  nach NOC-Kommando → `ConstraintError` (`:134-139`); `failsafeContext.createCertificateSigningRequest` (`:144-147`).
  Dort (`FailsafeContext.ts:180-189`): Fehler, wenn eine Fabric schon dieses Schlüsselpaar hat (`:181-183`), CSR über
  das Paar des Builders (`:185`, `Fabric.ts:558-560`), Sitzung und `forUpdateNoc` vermerkt (`:186-187`).
  → Ein wiederholter CSRRequest im selben Kontext signiert **dasselbe** Paar.
- **AddNOC:** `OperationalCredentialsServer.ts:265` `buildFabric` → `FailsafeContext.ts:229-267`; Public-Key-Abgleich
  NOC ↔ Builder-Schlüssel `Fabric.ts:623-625`; `addFabric` (`FailsafeContext.ts:260`) trägt nur in die Tabelle ein,
  ohne zu persistieren (`FabricManager.ts:231-247`). Persistiert wird bei `completeCommission`
  (`FailsafeContext.ts:145-147`).
- **UpdateNOC:** `OperationalCredentialsServer.ts:363-388`: `buildUpdatedFabric` (`FailsafeContext.ts:220-226`,
  `Fabric.ts:588-605`), dann `replaceFabric` (`:370`) — und das **persistiert sofort** (`FabricManager.ts:410-431`,
  `:427-429`). Fehler nach dem Ersetzen → alte Fabric zurück (`:381-385`).
- **Ablauf:** `FailsafeContext.ts:269-273` → `close` → `rollback` (`:275-323`): Add → `#associatedFabric.delete()`
  (`:276-279`, `:313-315`); Update → `restoreFabric(this.associatedFabric)` (`:306-309`, `:330-332`), also die alte
  Fabric samt ihrem Schlüsselpaar wieder einsetzen (`associatedFabric` wird in `buildUpdatedFabric` nicht umgesetzt,
  `:220-226`). Der Builder mit dem verworfenen Schlüssel endet mit dem Kontext (neuer Kontext → neuer Builder, `:61`).

Unterschiede chip ↔ matter.js, die ein Go-Port entscheiden muss:

| Punkt | chip | matter.js |
| --- | --- | --- |
| Zeitpunkt der Erzeugung | beim CSRRequest (`FT:1618`) | beim ArmFailSafe / Kontextaufbau (`FailsafeContext.ts:61`) |
| Wiederholter CSRRequest | neues Paar (`OK.h:65`, Test `:184-200`) | dasselbe Paar (`FailsafeContext.ts:185`) |
| CSR und Schlüssel | ein Aufruf, Keystore baut die CSR (`OK.h:59-60`) | getrennt: Paar im Builder, CSR daraus (`Fabric.ts:558-560`) |
| Pending signierfähig | erst nach `Activate` im AddNOC/UpdateNOC (`OK.h:62-63`) | sobald die Fabric gebaut/ersetzt ist (kein eigener Schritt) |
| UpdateNOC vor Commit persistiert | nein, alter Schlüssel bleibt im Storage (`PS.cpp:297-303`) | ja, neue Fabric sofort (`FabricManager.ts:427-429`) |
| Public-Key-Abgleich | im Keystore (`OK.h:97-98`, `FT:888-889`) | im Builder (`Fabric.ts:623-625`) |
| Schlüssel exportierbar | optional (`OK.h:128`, `:135-138`) | immer, liegt in `config` (`Fabric.ts:172`) |

Was ein matter.js-Neustart mit einer im Fail-Safe ersetzten Fabric tut, wurde nicht verfolgt **[U]** (so auch der
Go-Kommentar `cluster/core/operational_credentials.go:707-708`).

## 6. Go-Seite am HEAD

Befund:

- **Pending-Schlüssel lebt im RAM** des Servers: Feld `pendingPrivKey *ecdsa.PrivateKey`
  (`cluster/core/operational_credentials.go:70`), gezogen von `failSafeKeyPair` beim **ersten** CSRRequest des
  Kontexts, danach wiederverwendet (`:2088-2099`, Aufruf `:2032`, Begründung `:2025-2031` = matter.js-Verhalten).
  CSR getrennt gebaut (`:2037-2041`, `buildPKCS10CSR` `:2108-2109`); scheitert der Bau, geht ein eben gezogenes Paar
  wieder (`:2043-2052`). Gelöscht durch `clearPendingState` (`:830-837`) und nach AddNOC/UpdateNOC (`:2507`, `:2784`).
- **AddNOC:** kein Paar → `MissingCsr` (`:2276-2278`); Public-Key-Abgleich im Handler (`:2366-2368`); Fabric-Zeile
  pending eingefügt (`:2420-2421`), **Rohschlüssel als 32-Byte-Skalar in den Store** (`:2430`, `encodePrivateKey`
  `:3160-3163`) über `UpsertIdentity` (`:2433`).
- **UpdateNOC:** ein atomarer Schreibvorgang `UpdateFabricCredentials` mit dem Rohschlüssel (`:2758-2763`);
  `store/fabric.go:419-469` markiert die Zeile pending (`:428-432`) und hält den ersetzten Schlüssel als
  `prior_private_key` (`:472-476`, `:507-547`).
- **Persistenz/Versiegelung:** `store.IdentityRecord.PrivateKey` (`store/identity.go:27-30`), versiegelt in
  `sealColumn(..., "private_key", …)` (`store/identity.go:118`, `store/fabric.go:541`), der alte unter
  `prior_private_key` neu versiegelt (`store/fabric.go:529-533`); `GetIdentity` öffnet und gibt den Klartext zurück
  (`store/identity.go:152-162`). `store.FabricCredentials.PrivateKey` `store/fabric.go:84-86`.
  **`store.FabricRecord` hat kein Feld `PrivateKey`** (`grep PrivateKey store/*.go`: nur `identity.go` und
  `FabricCredentials`); `plan-pr-d.md:273` und `:526` nennen das falsche Feld.
- **Commit:** `commitFailSafe`/`commitLocked` → `store.CommitFabric` (`operational_credentials.go:892-944`, `:933`);
  der Store löscht `prior_private_key` (`store/fabric.go:583-586`).
- **Rollback:** `rollbackPendingLocked` → `store.RollbackFabric` (`operational_credentials.go:1041-1067`); Add-Zeile
  wird gelöscht, Update stellt die Identität aus `prior_*` wieder her (`store/fabric.go:594-603`,
  `restorePriorIdentity` `:671-677`).
- **Neustart:** `rollbackPendingAtStart` rollt jede pending Zeile zurück (`operational_credentials.go:709-735`,
  Aufruf `:685`); Altformat-Marker mit Schlüssel `operational_credentials_pending.go:59`, `:102-112`.
- **CASE signiert** über `sigma.Identity.Signer crypto.Signer` (`secure/sigma/sigma.go:120-126`), benutzt in
  `signTranscript` (`sigma.go:879-880`, Aufrufe `protocol.go:1062`, `initiator.go:345`). Den Signer baut
  `node/security.go:482-512`: `GetIdentity` (`:487`) → `ecdsa.ParseRawPrivateKey(identity.PrivateKey)` (`:491`) →
  `Signer: priv` (`:512`); geladen beim Start und nach jedem AddNOC (`:479-481`). Der Pending-Schlüssel signiert
  damit CASE vor dem Commit. `secure/operational/*.go` (ohne Tests): kein Treffer für `PrivateKey|Signer`.

Divergenz zu chip je Lebenszyklus-Schritt:

| Schritt | Go heute | chip | Divergenz |
| --- | --- | --- | --- |
| Erzeugen | erster CSRRequest, Paar im Cluster-Server | jeder CSRRequest, im Keystore | **ja** (Ort; Zeitpunkt bei Wiederholung) |
| Wiederholter CSRRequest | dasselbe Paar (= matter.js) | neues Paar | **ja** |
| CSR bauen | Server, aus `*ecdsa.PrivateKey` | Keystore | **ja** (Port muss CSR liefern, sonst verlässt der Schlüssel den Port) |
| Abgleich NOC-Schlüssel | Handler | Keystore `Activate` | **ja** (Ort), Ergebnis gleich (`InvalidPublicKey`; chips Statusabbildung nicht gelesen **[U]**) |
| Pending signiert CASE vor Commit | ja | ja, nach `Activate` | nein |
| Pending vor Commit persistiert | ja, versiegelt, Zeile pending | nein, RAM | **ja** |
| Commit | Zeile committen, `prior` löschen | Schlüssel erstmals speichern | **ja** (Mechanik), Wirkung gleich |
| Ablauf nach AddNOC | Zeile samt Schlüssel gelöscht | Revert + Remove | nein (Wirkung) |
| Ablauf nach UpdateNOC | alter Schlüssel aus `prior` zurück | alter nie überschrieben | nein (Wirkung) |
| Neustart mit Pending | Rollback beim Start | Pending im RAM verloren | nein (Wirkung), Mechanik verschieden |
| Signieren | `crypto.Signer` aus exportiertem Rohschlüssel | `SignWithOpKeypair(idx)` | **ja** (Schlüssel verlässt den Store im Klartext) |

Nebenbefund: die Go-Kommentare zitieren matter.js am alten Pin `db021da0` (`operational_credentials.go:2001`,
`:2028-2031`, `:2060`); `FailsafeContext.ts:176-185` liegt am Pin `db91886cbe` auf `:180-189`.

## Folgen für den Brief

**Port-Form, die chip trägt** (Methodenmenge mit Semantik aus §1):

1. `HasPending() bool` — `OK.h:35-42`.
2. `Has(fabric) bool` — „signierfähig jetzt" — `OK.h:44-56`.
3. `New(fabric) (csr, err)` — Schlüssel **und** CSR; ein Pending global; Ersatz bei gleicher Fabric — `OK.h:58-80`.
4. `Activate(fabric, nocPublicKey) error` — Abgleich im Port — `OK.h:82-102`.
5. `Commit(fabric) error` — nur nach Activate — `OK.h:104-120`.
6. `Remove(fabric) error` — Pending und committeter — `OK.h:162-176`.
7. `RevertPending()` — **ohne Fehlerrückgabe** — `OK.h:178-188`.
8. `Sign(fabric, msg) (sig, err)` — aktivierter Pending vor committetem — `OK.h:204-222`; Go-Form: ein
   `crypto.Signer` je Fabric, der an den Port delegiert (E13-Form, `sigma.go:120-126`).
9. Optional, nicht rein virtuell bei chip: Export/Migrate (`OK.h:135-138`, `:157-160`); Ephemeral-Schlüssel für CASE
   (`OK.h:243-248`) — ob der Go-Port sie trägt, ist eine Entscheidung, kein chip-Zwang für Export/Migrate.
10. Nebenläufigkeit: chip verlangt Selbstschutz nur bei Hintergrund-Signieren (`OK.h:194-197`).

**Entscheidungen, die der Brief treffen muss** (chip und matter.js widersprechen sich, §5-Tabelle):

- Wiederholter CSRRequest: neues Paar (chip) oder dasselbe (matter.js, heute Go). „Default-Verhalten byte-gleich zu
  heute" (`plan-pr-d.md:344`) und chips `New`-Semantik (`OK.h:65`) schließen sich hier aus, solange der Server je
  CSRRequest `New` ruft; verträglich wird es nur, wenn der Server `New` einmal je Kontext ruft und die CSR-Bytes
  wiederverwendet — dann ist aber die CSR-Signatur dieselbe statt neu gezogen (Go baut heute je Request eine neue CSR,
  `operational_credentials.go:2037-2041`).
- Default-Keystore persistiert den Pending vor Commit (heute Go) — chip-Default nicht (`PS.cpp:297-303`). Die
  Schnittstelle verbietet es nicht (`OK.h` sagt nichts dazu **[U]**); als Divergenz der Default-Implementierung
  eintragen, nicht des Ports.
- `Remove` bei Pending + committetem: Wortlaut `OK.h:165-166` gegen PSA-Test `:246-248`.

**Sätze, die ein Implementierer als Zitat schreiben darf** (jeweils mit der Zeile):

- „Only one pending operational keypair is supported at a time." — `OperationalKeystore.h:67`.
- „If a pending keypair already existed for the given `fabricIndex`, it is replaced by this call." — `:65`.
- Der Pending wird erst nach `ActivateOpKeypairForFabric` für `SignWithOpKeypair` nutzbar — `:62-63`.
- Activate dient AddNOC und UpdateNOC, damit der Schlüssel für CASE gilt, ohne schon dauerhaft gespeichert zu sein —
  `:87-88`.
- Commit „when CommissioningComplete is successfully received", ersetzt den früher committeten — `:105-109`; Commit
  vor Activate ist `CHIP_ERROR_INCORRECT_STATE` — `:114-115`.
- `RevertPendingKeypair` „cannot error-out and must always succeed, even on a no-op" — `:184-186`; danach signiert
  der zuvor committete Schlüssel — `:179-180`.
- `SignWithOpKeypair`: aktivierter Pending zuerst, sonst der zuletzt committete — `:207-209`.
- chips Default hält den Pending nur im Speicher und schreibt erst im Commit —
  `PersistentStorageOperationalKeystore.cpp:262`, `:297-303`.
- chip ruft den Keystore aus `FabricTable`: New `FabricTable.cpp:1618`, Activate `:900`, Commit `:1996`, Revert
  `:2092`, Remove `:988`, Sign `:1540`.
- matter.js: Schlüsselpaar je Fail-Safe-Kontext (`FailsafeContext.ts:61`), CSR darüber (`:185`), Signatur im Prozess
  (`Fabric.ts:355-357`).

**Register *Ahead of matter.js*:**

- Marker: `packages/protocol/src/fabric/Fabric.ts:75` (`readonly #keyPair: Key`) mit `:355-357`
  (`sign` → `crypto.signEcdsa(this.#keyPair, data)`) und `:172` (Schlüssel in der persistierten Konfiguration) am Pin
  `db91886cbe` — kein Keystore-Port.
- Quelle: connectedhomeip `6170af8461b` `src/crypto/OperationalKeystore.h:28-249`; Aufrufstellen
  `src/credentials/FabricTable.cpp` (oben); Parity `src/crypto/tests/TestPersistentStorageOpKeyStore.cpp:139-306`.

**Plan-Korrekturen:** `plan-pr-d.md:273`, `:526` — das Feld heißt `store.IdentityRecord.PrivateKey`
(`store/identity.go:30`) bzw. `store.FabricCredentials.PrivateKey` (`store/fabric.go:86`), nicht
`store.FabricRecord.PrivateKey`. `plan-pr-d.md:278` — Parity-Pfad jetzt bekannt (§4).

## Offen [U]

- `OK.h` enthält keine Aussage zu Neustart mit Pending und keine zur Frage, ob ein Pending persistiert werden darf.
- PSA-Keystore-Implementierung nicht gelesen; der Widerspruch `OK.h:165-166` ↔ `TestPSAOpKeyStore.cpp:246-248` ist
  ungeklärt.
- Inhalte der `TestFabricTable.cpp`-Fälle (`:1804`, `:2029`, `:2998`, `:1494`) nicht gelesen — nur Namen und Zeilen.
- chips Abbildung Keystore-Fehler → NOC-Status (`ConvertToNOCResponseStatus`, `OC:509`, `:653`) nicht gelesen.
- chips OpCert-Store (Pending nur RAM?) nicht gelesen; die Aussage „Neustart vor CommissioningComplete lässt keine
  Fabric zurück" ist für chip damit nicht belegt.
- Wo `CASESession` `SignWithOpKeypair` ruft und ob Hintergrund-Signieren am Pin genutzt wird: nicht gelesen.
- matter.js: Verhalten beim Neustart mit sofort persistierter UpdateNOC-Fabric nicht verfolgt; Keystore-Suche nur in
  den drei genannten Pfaden.
- Go: `store/fabric.go:603-690` (`RollbackFabric`) nur per `grep` auf die Schlüsselspalten gelesen, nicht Zeile für
  Zeile; Hook-Aufruf nach UpdateNOC (`OnFabricUpdated` → Neuladen des Signers) nur an den Doc-Kommentaren
  (`operational_credentials.go:781-801`, `:1079`) gesehen, der Ladeweg in `node/` nicht verfolgt.
