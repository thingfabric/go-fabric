# Faktnotiz PR D, Welle 2 — Sicherheits- und Referenz-Read vor dem Merge

- Datum 2026-12-09. Go `wave/2026-12-08-pr-d` @ `b434af5a0` (Diff-Basis `e9ea9bcc3`); Pins per `git rev-parse`
  geprüft: matter.js `db91886cbe`, connectedhomeip `6170af8461b`.
- Pfade: chip relativ zu `../connectedhomeip/`, matter.js zu `../matter.js/`, Go zum Repo. `OC` =
  `src/app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp`, `FT` =
  `src/credentials/FabricTable.cpp`, `OK.h` = `src/crypto/OperationalKeystore.h`.
- **[U]** = nicht verifiziert. Gemessen = Zeile gelesen oder Lauf; „gefolgert" ist so bezeichnet.
- Einziger Lauf: ein Probe-Test im Paket `store_test` über `go test -overlay` (Datei im Scratchpad, nichts im Baum
  geschrieben), Ausgabe unter B1.

## 1. D6 Keystore — Verdikte

| Punkt | Verdikt | Beleg |
| --- | --- | --- |
| Methodenmenge/Semantik gegen `OK.h` | **hält** | `contract/keystore.go:21-31`, `:38-85`; `OK.h:62-67`, `:75-76`, `:87-88`, `:97-98`, `:105-109`, `:114-115`, `:165-166`, `:179-186`, `:207-209` (alle gelesen) |
| Verworfener Schlüssel signiert nicht | **hält** | Revert vor dem Store-Rollback: `operational_credentials.go:1111` (Ablauf), `:962` (frischer Fail-Safe), `:709` (Start); Signer liest den aktiven Schlüssel je Aufruf unter Lock: `operational_credentials_keystore.go:133-138`, `:238-242`. Rest: eine Signatur, die den Zeiger vor dem Revert nahm, läuft zu Ende (inhärent) |
| Committeter Schlüssel fehlt nie (Default) | **hält** | Store-Commit `:1057-1061`, dann `commitKeys` `:1062`; bis dahin signiert der aktivierte Pending (`…keystore.go:134-136`) |
| Schlüssel verlässt den Port nicht | **hält** | CASE: `node/security.go:502-508` (kein `ParseRawPrivateKey` mehr), `node/node.go:531`; VID: `vid_verification.go:171-173`; `grep '\.PrivateKey'` außerhalb `store/`, Tests: nur `…keystore.go:95` (Default-Keystore) und der Altmarker `operational_credentials_pending.go:72`. Hinweis: `GetIdentity` gibt den Klartext weiter an `node/security.go:498` zurück (ungenutzt) |
| Default gleich zu vorher (Persistenz, Siegel, DB-Format) | **hält** | kein Schema-Diff (`git diff --stat`: nur `store/{fabric,identity,port}.go`, `memstore`); `storedKey` schreibt den 32-Byte-Skalar wie zuvor (`…keystore.go:108-115`, `operational_credentials.go:2591`, `:2962`). Unterschied: CSR-Bytes bei Wiederholung identisch statt neu signiert (`:2239-2241`) |
| W2-D6a/c | **hält** | `failSafeCSR` `:2231-2262`; Tests `operational_credentials_keystore_test.go:193` (Disarm), Zitat `FailsafeContext.ts:61`, `:180-189`, `:185` gelesen |
| W2-D6d | **hält** (mit B4, B5) | `:1062-1065`, `:1081-1095`; `FT:2064-2071` gelesen (Zeilen stimmen) |
| W2-D6e (leerer Schlüssel fail-closed) | **hält** | `…keystore.go:95-98` (Parse scheitert → kein Schlüssel), `node/security.go:504-506`, `sigma.go:859-868` (Public nil → Fehler) |
| Leerer `PrivateKey` lockert das Siegel nicht | **hält** | leerer Wert wird versiegelt (`store/seal.go:234`: nur `nil` geht durch; `nonNilKey` `store/identity.go:178-183`); Probe: `private_key = X''` unter Sealer → `ErrUnseal` „sealed value too short" |
| Locks | **hält** (mit B6) | alle Lebenszyklus-Aufrufe unter `nocMu` oder im Konstruktor: `:958-964`, `:993-999`, `:3356-3370`, Handler `:2157`, `:2366`, `:2853`; `storeKeystore.mu` um jeden Zugriff |

## 2. D6 offene Punkte

- **(a) kein `fabricLeaving` bei W2-D6d — Befund low (B4).** chip: `FabricTable::Delete` ruft zuerst jeden Delegate
  `FabricWillBeRemoved` (`FT:955-970`), dort Leave-Event + sofortiger Flush (`OC:1357-1374`); der Commit-Fehlerpfad
  geht über `Delete` (`FT:2068`). Go: `reportFabricDeleted` (`operational_credentials.go:1010-1021`) führt nur den
  Removal-Fan-out, `RemoveFabric` dagegen `fabricLeaving` vor dem Löschen (`:3166`). Sicherheit: keine Folge — der
  Fan-out räumt Sitzungen/Subscriptions (`:3203-3212` Kommentar, `node/node.go:1128-1144`), ACL geht mit der Zeile.
  Leave ist eine Empfehlung (`OC:1361`). Der AddNOC-Rollback lässt es ebenso aus (`:1128-1146`, dort wie matter.js
  `delete()` ohne `leave`).
- **(b) Fehlerabbildung — Befund low (B3).** chip `ConvertToNOCResponseStatus` (`OC:133-177`):
  `INVALID_PUBLIC_KEY`→InvalidPublicKey (`:139-142`), `INCORRECT_STATE`→MissingCsr (`:155-158`),
  `INVALID_FABRIC_INDEX`→InvalidFabricIndex (`:167-170`), sonst InvalidNOC (`:176`); `Activate`-Fehler laufen dort
  durch (`FT:900`, `OC:509`). Go `activateKey` (`:2747-2757`): PublicKey→InvalidPublicKey (gleich), alles andere
  InvalidNOC — weicht für `ErrKeystoreFabric`/`ErrKeystoreState` ab. Nur mit Host-Keystore erreichbar (Default:
  Vorprüfungen `:2437`, `:2527`, `:2827`, `:2882`).
- **(c) `Remove` entfernt Pending und Committed — vertretbar, hält.** Wortlaut `OK.h:165-166`; `PS.cpp:283-292`
  (Faktnotiz D6 §2) tut beides. Der Widerspruch der Faktnotiz ist geklärt: `PSAOperationalKeystore.cpp:283-294`
  kehrt bei Pending derselben Fabric nach `RevertPendingKeypair` zurück, ohne den committeten zu löschen — eine
  Eigenheit der PSA-Implementierung, nicht der Schnittstelle. Go ruft `Remove` nur beim Entfernen der Fabric und
  beim Add-Rollback (`:753`, `:1216`, `:1087`, `:1090`, `:3370`), nie für „nur Pending weg" (das ist `RevertPending`).

## 3. D5 #138

- **Read/Write/Invoke: hält.** Eine Sicht je Request (`bridge/receive.go:787`, `:1080-1086`), eine Materialisierung
  je `*Endpoint` (`endpoint/dispatcher.go:134-150`), alle 12 Leser der Fläche umgestellt (`grep 'ClusterServers('
  endpoint/dispatcher.go`: nur `:136`, `:147`); ACL-Quellen live über `base` (`:240-242`, `:254-256`). Wildcard
  (`resolveEndpoints`) und konkrete Pfade gehen über dasselbe `d.servers`. Kein Halter über den Request hinaus
  gefunden (`grep` auf gespeicherte Dispatcher in `bridge/`, `im/`: keiner; `deferReportsFor` nutzt ihn synchron).
  Topologiewechsel: Schlüssel ist der `*Endpoint`, ein neuer Endpoint materialisiert neu.
- **Subscribe: offen (low, B8), unverändert zu vorher.** `handleSubscribeRequest` und die Reports nehmen
  `b.Dispatcher()` (`bridge/receive.go:832`, `bridge/subscribe.go:404-445`, `:677`). Sicherheitsfolge, gefolgert:
  `MinReadPrivilege` senkt die Schwelle auf View, wenn die Instanz das Attribut nicht listet
  (`endpoint/dispatcher.go:1604-1607`); listet die zweite Materialisierung es, liest ein View-Subjekt ein Attribut
  mit höherer Leseschwelle. Braucht ein Attribut über View, dessen Listung zur Laufzeit kippt, genau zwischen
  Prüfung und Lesen — kein solcher Fall gesucht **[U]**.

## 4. D5 #128

- **Kein Host-Bezeichner: hält.** `bridgedDescription` setzt nur VendorName (Host), NodeLabel (Host-Name) und
  UniqueID; alles andere nur aus dem Gestateten (`endpoint/materialize.go:499-508`, `:513-557`); der Server listet
  ProductName/ProductLabel/SerialNumber nur nicht-leer (`bridged_device_basic_information.go:349`, `:358-359`);
  `DeviceKey` wird nie gerendert (`endpoint/identity.go:119-131`).
- **UniqueID gleich: hält.** Ableitung alt `e9ea9bcc3:endpoint/materialize.go:463-473` = neu `:349-356`
  (SHA-256(salt ‖ "|" ‖ String())[:16]); die sechs Golden-Werte unabhängig nachgerechnet (python hashlib) — gleich
  `endpoint/uniqueid_golden_test.go:39-42`.
- **VendorID/ProductID wie matter.js: hält** für Assembler und `device` (`endpoint/bridged_info_check.go:39-48`,
  `device/bridged_basic_information.go:74-82`; `basic-information-validators.ts:32-40`). Hinweis B9.

## 5. Zitate (86 hinzugefügte Zeilen, grep über den Diff)

Gegen die Quelle gelesen, **alle halten**: `BridgedDeviceBasicInformationServer.ts:20`, `:22-23`, `:37`, `:39-45`,
`:65-70`, `:72-79`, `:79-88`, `:100-102`, `:129-132`; `basic-information-validators.ts:29-57`, `:32-36`, `:38-40`;
`BasicInformationServer.ts:132-138`, `:144-146`; `bridged-device-basic-information.element.ts:20`, `:28`, `:30`,
`:39`, `:43`, `:55`; `FailsafeContext.ts:61`, `:180-189`, `:185`; `OK.h` (Zeilen oben); `FT:900`, `:988`, `:1996`,
`:2064-2071`, `:2092`; `PersistentStorageOperationalKeystore.cpp:262`, `:297-303`. `Datasource.ts:1406-1407`,
`:1456-1457`, `:1479` steht „at db021da0" und stimmt dort (verschobener Alttext, `e9ea9bcc3:…:493-496`).
Nicht gelesen **[U]**: die Zitate in Testkommentaren auf `TestPersistentStorageOpKeyStore.cpp`.

## Befunde

| # | Schwere | Ort | Befund | Fix (ein Satz) |
| --- | --- | --- | --- | --- |
| B1 | **high** (nur Host-Keystore + `NewSealed`) | `store/fabric.go:531-535`, `:701-712`; `store/seal.go:234-236` | Gemessen: leerer Schlüssel öffnet als `nil` (AES-GCM, leerer Klartext), `sealColumn(nil)` gibt `nil`, das Zurückschreiben verletzt `private_key NOT NULL` — `RollbackFabric` einer pending UpdateNOC scheitert: `sealed=true rollback … err=store: rollback fabric: identity: constraint failed: NOT NULL constraint failed: matter_node_identities.private_key (1299)`; unversiegelt und memstore gehen. Folge: Ablauf nach UpdateNOC lässt die Zeile pending (`operational_credentials.go:1208-1213`), der Keystore ist schon revertiert (`:1111`) → neue NOC, alter Schlüssel; beim nächsten Start scheitert der Konstruktor (`:749-751`) — der Knoten startet nicht mehr. Kein Test deckt „leerer Schlüssel + Update + Rollback versiegelt". | In `updateSealedCredentials` und `restorePriorIdentity` den geöffneten Wert mit `nonNilKey` normalisieren und den Fall als storetest-Fall (versiegelt und klar) festhalten. |
| B2 | low | `operational_credentials.go:1057-1062` | Scheitert der zweite `CommitFabric` (Zeile der zugreifenden Fabric), ist die erste Zeile im Store committet, ihr Schlüssel im Keystore aber noch pending; der spätere Ablauf revertiert ihn (`:1111`) — Default bis zum Neustart falscher Schlüssel, Host-Keystore dauerhaft. Vor D6 konsistent (Schlüssel lag in der Zeile). | Den Schlüssel je Zeile direkt nach ihrem `CommitFabric` committen. |
| B3 | low | `operational_credentials.go:2747-2757` | Abbildung weicht von chip ab (§2b): `ErrKeystoreFabric`→InvalidFabricIndex, `ErrKeystoreState`→MissingCsr dort. | Wie chip abbilden oder als Divergenz in `by_design.md` eintragen. |
| B4 | low | `operational_credentials.go:1010-1021` | Kein Leave-Event/Flush für die bei W2-D6d gelöschte Fabric; chip führt es in `Delete` (§2a). | `fabricLeaving` vor dem Löschen ausführen (Lock-Regel beachten) oder als Divergenz eintragen. |
| B5 | low | `operational_credentials.go:914-931`; `node/security.go:504` | Host-Keystore: (i) `HasPending()==false` beim Commit committet die Zeile ohne Schlüssel — chip bricht vorher ab (`FT:1905-1912`); (ii) Absturz zwischen `CommitFabric` und `Keystore.Commit` hinterlässt neue NOC mit altem/keinem Schlüssel, chip deckt das mit dem Commit-Marker (`FT:1952`, `:1129-1141`); `load` prüft nur `Has`. Beides fail-closed. | Vor dem Store-Commit `Has(idx)` verlangen und in `caseIdentities.load` `Signer.Public()` mit dem NOC-Schlüssel vergleichen. |
| B6 | low | `contract/keystore.go:34-37` | Der Vertrag nennt nur `Signer` als nebenläufig; `Has` läuft aus `caseIdentities.load` außerhalb `nocMu` (`node/security.go:504`, Aufruf aus `reportRolledBack`, `operational_credentials.go:1116-1121` „nocMu is not held"). | `Has`/`HasPending` in den Satz aufnehmen. |
| B7 | low | `notes/parity/by_design.md:34`, `:4638-4640` | Registerzeile *Ahead of matter.js* für den Keystore fehlt (Plan D6 Punkt 3; kein `notes/`-Commit in `e9ea9bcc3..b434af5a0`), der Satz „a keystore port for it is a later item" ist überholt; die Abweichung „CSRRequest für ein anderes Ziel zieht ein neues Paar" (`operational_credentials.go:2185-2189`, `:2245-2248`; matter.js behält das Paar, `FailsafeContext.ts:185-187`; chip lehnt ab, `FT:1563`, `:1617`) steht nirgends. | Registerzeile (Marker `Fabric.ts:75`, `:355-357`, `:172`) und einen by_design-Absatz mit den Default-Divergenzen (Pending persistiert, Retarget) schreiben. |
| B8 | low | `bridge/receive.go:832`; `bridge/subscribe.go:404-445`, `:677` | #138 für Subscribe-Priming und Reports offen (§3). | Folge-Issue oder Sicht je Report-Durchlauf. |
| B9 | Hinweis | `bridged_device_basic_information.go:254-259`; `endpoint/materialize.go:520-528` | Am Server und am handgebauten `Endpoint` ist ein gestatetes VendorId 0 / ProductId 0 von „nicht gestatet" nicht zu unterscheiden und wird nicht abgelehnt, nur nicht serviert; matter.js wirft (`basic-information-validators.ts:32-40`). | Im Doc-Kommentar des Konstruktors sagen oder `bridgedInfo` prüfen lassen. |
| B10 | Hinweis | `operational_credentials.go:2971-2974` vs. Hook | Zwischen `Activate` und dem Neuladen der Identität (bzw. Revert und Rollback) passen NOC und Signaturschlüssel kurz nicht zusammen; ein Handshake in dem Fenster scheitert beim Peer (fail-closed). | Keiner nötig; im Kommentar von `caseIdentities.load` erwähnen. |

## Owner-Fragen

Keine: kein Befund lockert eine Sicherheitseigenschaft mit Absicht, keiner ist eine Divergenz zu matter.js auf einem
Sicherheitspfad, die nicht schon entschieden wäre (W2-D6a/c/d). B3/B4/B7 werden nur dann Owner-Sache, wenn der
Koordinator „als Divergenz eintragen" statt „wie chip" wählt — beides betrifft keine Sicherheitseigenschaft.

## Koordinator

B1 vor dem Merge (Fix + Test, `store`-Guards). B2–B6 in den Fix-PR der Welle. B7 Register/by_design (Fable-Faktnotiz:
diese Datei §1, §2 und `fact-pr-d-w2-d6.md` §5–6). B8 Folge-Issue. B9/B10 Kommentare.

## Offen [U]

- AES-GCM-`Open` liefert für leeren Klartext `nil`: am Lauf gemessen (Go der Maschine), nicht an der Go-Quelle gelesen.
- Ob ein Attribut mit Leseschwelle über View seine Listung zur Laufzeit ändert (B8): nicht gesucht.
- `FT:1905-1946` (Vorprüfung beim Commit) nur `:1900-1914` gelesen; der Rest laut `fact-pr-d-w2-d6.md` §3.
- chip-tool-/Familienläufe: keine (nur lesen).

## Nachlese Fix-Runde (2ebbf4831)

Gelesen: `git diff b434af5a0 2ebbf4831`; chip @ 6170af8461b. Ein Probe-Test per `go test -overlay` (Scratchpad, nicht im
Baum), Ausgabe unter N1. Keine Guards gestartet.

| # | Verdikt | Beleg |
| --- | --- | --- |
| B1 | **behoben** für Update + Rollback; **neuer Befund N1** | `store/fabric.go:537`, `:710` normalisieren mit `nonNilKey` (`store/identity.go:178`); die Schreibpfade normalisieren am Eingang: `UpsertIdentity` `identity.go:67` (AddNOC), `UpdateFabricCredentials` `fabric.go:424`; `upsertSealedIdentity` trägt `prior_private_key` unverändert weiter (`identity.go:110`, `:139`); Commit setzt `prior_*` auf NULL (`fabric.go:588`, Spalte nullable); AddNOC-Rollback löscht die Zeile. Nicht-leere Schlüssel: `nonNilKey` reicht sie durch, `sealColumn` und AAD (Tabelle, Spalte, Index) unverändert (`seal.go:233-245`), kein Klartextpfad neu. Erstversiegelung einer klaren Zeile mit leerem Schlüssel geht (gemessen: 28 Byte gespeichert, `GetIdentity` len 0). Test: `storetest/pending.go:172-198`, läuft klar und versiegelt (`store/seal_test.go:538`). |
| B2 | **behoben** | `operational_credentials.go:1067-1076`: `commitKey` je Zeile direkt nach ihrem `CommitFabric`; ein späterer `CommitFabric`-Fehler trifft eine Zeile, deren Schlüssel schon committet ist. Hinweis H1 unten. |
| B3 | **behoben** | chip `OperationalCredentialsCluster.cpp:139-142` InvalidPublicKey, `:155-158` INCORRECT_STATE→MissingCsr, `:167-170` INVALID_FABRIC_INDEX→InvalidFabricIndex, `:176` sonst InvalidNOC — gelesen, die vier Zeilenangaben in `:2734-2740` stimmen; Abbildung `:2746-2754` gleich. |
| B4 | **behoben** | `:1001-1003`, `:1017-1021` → `RemoveFabric` `:3152` (Leave `:3164` vor `removeFabricRow`); chip `FabricTable.cpp:955-970` (Delete, Delegate-Schleife) und `:2064-2071` gelesen, stimmen. Lock: `deleteKeylessFabric` läuft ohne `nocMu`, `removeFabricRow` nimmt es selbst (`:3354-3355`), die Hooks laufen ohne — kein Deadlock, gleiche Reihenfolge wie das Wire-RemoveFabric. Fenster Unlock→RemoveFabric (dazwischen `reportRolledBack`): die Zeile ist committet, der Keystore hat den Schlüssel revertiert (`:1080`) → AddNOC: `Sign` scheitert (`operational_credentials_keystore.go:253-259`), Update: alter Schlüssel ≠ NOC, ein Reload lädt keine Identität (B5) — fail-closed. Die bestehende CASE-Sitzung der Fabric lebt bis zum `fabricRemoved`-Hook, wie beim Wire-RemoveFabric. Index-Neubelegung: der Index kommt aus dem Zähler `next_fabric_index` (`store/fabric.go:190-203`), die Zeile steht bis zum Löschen; ein neuer Fail-Safe im Fenster bekommt einen anderen Index. Ein UpdateNOC auf die Zeile im Fenster bräuchte drei Roundtrips; landet er, räumt `removeFabricRow` den Pending-Zustand mit (`:3359-3367`). |
| B5 | **behoben** | `:1064-1066` vor dem ersten `CommitFabric`; chip `FabricTable.cpp:1905-1912` gelesen — genau der Block `HasOperationalKeyForFabric`, Zitat stimmt (chip endet dort mit `CHIP_ERROR_INTERNAL`, `:1926-1929`). `signerMatchesNOC` `node/security.go:565-579`: vergleicht die 65 Byte des unkomprimierten Punkts (`pub.Bytes()` gegen `cert.PublicKey`, `secure/mattercert/decode.go:106`), also den Punkt, nicht die Kurve; nil-Public, Fremdtyp, Decode-Fehler → Fehler → keine Identität (`node.go:841-844`, `:1053-1066` forget + Withdraw, `:1155-1158` Start läuft weiter). Selbstheilend: nach jedem Fenster mit NOC ≠ Schlüssel (UpdateNOC `:2957`→`:2969`, Ablauf) folgt ein `fabric_updated` (`:3004`, `:1245`). Hinweis H2. |
| B6 | **behoben** | `contract/keystore.go:34-40` gegen alle Aufrufer (grep, Nicht-Test): `HasPending` nur `:918` (unter `nocMu`), `Has` `:1064` und `node/security.go:504` (außerhalb), `Signer` `security.go:507` und `vid_verification.go:173`; Lebenszyklus `:709`, `:892`, `:900`, `:919`, `:2238`, `:2742` wie in §1 „Locks". |

### Neue Befunde

| # | Schwere | Ort | Befund | Fix |
| --- | --- | --- | --- | --- |
| N1 | **medium** (nur Host-Keystore + `NewSealed` + `Reseal`; fail-closed) | `store/seal.go:861-865` (`resealTable`) | Derselbe Grund wie B1 auf dem dritten Pfad: der versiegelte leere Schlüssel öffnet als `nil`, `to.sealColumn(nil)` gibt `nil`, das UPDATE verletzt `private_key NOT NULL`. Gemessen: `Reseal` → `store: Reseal: matter_node_identities: constraint failed: NOT NULL constraint failed: matter_node_identities.private_key (1299)`, mit committeter Zeile und mit pending Update (pk/prior je 28 Byte gespeichert). Schlüsselrotation des Stores ist mit Host-Keystore nicht möglich. Besteht seit D6 (leerer Schlüssel), nicht durch die Fix-Runde. Dass die Datenbank nach dem Fehler unverändert ist: [U] (nicht gemessen; `resealTx` ist eine Transaktion). | In `resealTable` einen geöffneten `nil`-Wert eines Nicht-NULL-Feldes als leeren Wert versiegeln (`v != nil` ist dort schon geprüft, `:851-854`) — oder an der Wurzel: `openColumn` gibt für einen gespeicherten Nicht-NULL-Wert nie `nil` zurück, dann entfallen die drei Einzelstellen. Test: `TestReseal` mit leerem Schlüssel. |
| H1 | Hinweis | `operational_credentials.go:1071-1075` | Das `break` beim verweigerten Schlüssel lässt eine noch pending Zeile der zugreifenden Fabric uncommittet; `rollbackPendingLocked` (`:1083`) rollt sie zurück. Vor der Runde war sie da schon committet. Braucht `idx != 0`, `accessing != idx` und eine pending Zeile aus einem früheren Ende — praktisch nicht erreichbar; CommissioningComplete scheitert ohnehin. | Keiner nötig. |
| H2 | Hinweis | `node/security.go:566-570` | Ein Host-Keystore, dessen `Signer` `nil` liefert, lässt `signer.Public()` paniken; der Vertrag (`contract/keystore.go:80-87`) verspricht einen Signer, schließt `nil` aber nicht wörtlich aus. | `signer == nil` als `errSignerNotNOCKey` behandeln. |

**Bereit zum Abschluss der Welle:** B1–B6 ja; N1 vorher mitnehmen (Einzeiler + Testfall, gleicher Grund wie B1, medium).

## Nachlese Fix-Runde 2 (c6d3d73fd)

Gelesen: `git diff 2ebbf4831 c6d3d73fd -- store node` (2730d402e, eb6b294dd, 8291633a5). Ein Probe-Test per
`go test -overlay` (Scratchpad, nicht im Baum), Ausgabe unter N2. Keine Guards gestartet; `TestReseal…` mit leerem
Schlüssel nicht selbst gefahren [U].

| # | Verdikt | Beleg |
| --- | --- | --- |
| N1 | **behoben**, an der Wurzel | `store/seal.go:272-279`: nur ein gespeicherter Nicht-NULL-Wert, der unter Sealer und AAD authentisch öffnet, wird von `nil` zu `[]byte{}`; NULL bleibt `nil` (`:255-256`), jeder Fehlerpfad (`:259-262`, `:266`, `:270`) unverändert, `sealAAD`/`Seal`/`Open` nicht berührt — kein fehlender Wert wird zu einem gültigen leeren. Alle Aufrufer (grep `openColumn`, Nicht-Test): `identity.go:163` private_key → einziger Leser `operational_credentials_keystore.go:95` (`ParseRawPrivateKey`, nil und leer scheitern gleich; mit Host-Keystore wird das Feld nicht gelesen, `node/security.go:503-516`); `identity.go:166` ipk und `resumption.go:81` → Längenprüfung (`identity.go:169`, `resumption.go:85`); `seal.go:376` Settings/Canary → `string(plain)`, Vergleich `:484`, kein Unterschied; `seal.go:938` verwirft den Wert; `seal.go:869` Reseal = der Fix; `fabric.go:531`, `:703` → `nonNilKey` jetzt ohne Wirkung, unschädlich; `icd.go:80` und `doorlock.go:213` reichen den Wert durch, weder vorher noch nachher ein Fehler (Leser `cluster/lock/doorlock_server.go:574` `Decrypt`; dessen Verhalten bei Länge 0 nicht gelesen [U]). |
| N1, Nebenwirkung | **strenger, nicht lockerer** | `groupkeys.go:358-375`: ein versiegelter leerer `epoch_key0` öffnete vorher als `nil` und übersprang die Längenprüfung (`:372`, `plain != nil`), jetzt `errMalformedKey`; ein versiegelter leerer Slot 1/2 nimmt jetzt den Zweig `:362-370` (absent, `EpochStart` = 0) wie eine klare Zeile, vorher blieb `EpochStart` stehen. Gelesen, nicht gemessen; dass ein Schreiben leere Schlüssel ablehnt, nur aus dem Kommentar `:43-45` [U]. |
| H2 | **behoben** für nil-Interface, `Public()` = nil, typed-nil-Public, Nicht-ECDSA | `node/security.go:568-574` vor dem `Decode`; Test `node/signer_matches_noc_internal_test.go:27-38` (gemessen: PASS). Fremde Kurve: `pub.Bytes()` ≠ 65-Byte-Punkt des NOC → `errSignerNotNOCKey` (`:579-581`, gelesen). |
| H1 | bleibt, einverstanden | `cluster/core/operational_credentials.go:1068-1076`: das `break` lässt nur Zeilen uncommittet, die `rollbackPendingLocked` (`:1084`) zurückrollt — fail-closed. |

### Neuer Befund

| # | Schwere | Ort | Befund | Fix |
| --- | --- | --- | --- | --- |
| N2 | low | `node/security.go:568-571` | Ein typed-nil-**Signer** (`crypto.Signer` mit `(*ecdsa.PrivateKey)(nil)`) ist kein nil-Interface und panikt in `signer.Public()`. Gemessen: `PROBE recover=runtime error: invalid memory address or nil pointer dereference`. Der Test deckt nur den typed-nil-*Public*. `secure/sigma/sigma.go:859-862` (`checkSigner`) fängt genau diesen Fall schon ab. Nur mit Host-Keystore, der den Vertrag (`contract/keystore.go:80-87`) verletzt; ob ein `recover` darüber liegt: [U]. | Dieselbe Bedingung wie `sigma.go:860` (`key == nil \|\| (ok && k == nil)`) + Testzeile. |

**Bereit zum Abschluss der Welle:** ja; N2 (low, Einzeiler) im selben PR mitnehmen.
