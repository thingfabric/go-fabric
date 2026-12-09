# Faktnotiz PR D, Welle 2 — ADR 0037 gegen die Entscheidungen W2-D5a, W2-D5b, W2-D6a, A-E17b

- Datum: 2026-12-09. Go-HEAD `3be61dd38` (Branch `wave/2026-12-08-pr-d`).
- Pins (`git rev-parse HEAD`): matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (= `parity/schema.json:7`),
  connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20`. Datenmodell: `data_model/1.6.1`
  (`Makefile:385`).
- Regel: `docs/adr/0037-spec-over-matterjs-when-a-certification-case-tests-it.md` (ganz gelesen).
- **[U]** = nicht gelesen / nicht verifiziert. **Die Spezifikation liegt nicht vor:** der Beleg „Spezifikations-
  abschnitt" aus ADR-0037-Bedingung 1 ist in dieser Notiz für keinen Punkt erbracht **[U]**; belegt sind Fall und
  Datenmodell-Konformität.
- Kürzel: chip relativ zu `../connectedhomeip/`. `helper.py` =
  `src/python_testing/support_modules/binfo_attributes_verification.py`, `BDBI.xml` =
  `data_model/1.6.1/clusters/BridgedDeviceBasicInformationCluster.xml`, `BN.xml` =
  `data_model/1.6.1/device_types/BridgedNode.xml`, `conf.py` =
  `src/python_testing/matter_testing_infrastructure/matter/testing/conformance.py`, `py/` = `src/python_testing/`,
  `yaml/` = `src/app/tests/suites/certification/`. matter.js: `bdbi.el`, `BDBI.ts`, `val.ts` wie in
  `fact-pr-d-w2-d5.md`; `FC.ts` = `packages/protocol/src/common/FailsafeContext.ts`.

## Ergebnis

**Keine Entscheidung der Welle 2 erfüllt die Ausnahme.** Das Register *Spec over matter.js* bleibt leer. Kein
Konflikt auf dem Sicherheitspfad gefunden → keine Owner-Frage aus ADR 0037 Punkt 5.

## 1. W2-D5a / A-E17b — BDBI ohne ProductName, ProductLabel, VendorName, VendorID, ProductID

Verdikt: **greift nicht.** Keines der fünf Attribute ist Pflicht, kein Fall verlangt eines.

| Attribut | Konformität chip (`BDBI.xml`) | Konformität matter.js (`bdbi.el`) | Fall |
| --- | --- | --- | --- |
| VendorName | `describedConform` `:267` | `desc` `:26` | `helper.py:136` — nur wenn vorhanden (`attribute_guard`) |
| VendorID | `describedConform` `:275` | `desc` `:27` | `helper.py:143` — nur wenn vorhanden |
| ProductName | `optionalConform` `:280` | `O` `:28` | `helper.py:151` — nur wenn vorhanden |
| ProductID | `describedConform` `:288` | `desc` `:29` | `helper.py:157` — nur wenn vorhanden |
| ProductLabel | `optionalConform` `:371` | `O` `:39` | `helper.py:261` — nur wenn vorhanden |

- `describedConform` wertet der Konformitätsprüfer als **optional**: `conf.py:238-240` (Klasse `described` →
  `ConformanceDecision.OPTIONAL`), Zuordnung `conf.py:303`.
- `TC_BRBINFO_2_1` ist nur der gemeinsame Helfer (`py/TC_BRBINFO_2_1.py:43`, `:58`); jeder Schritt dort steht hinter
  `attribute_guard` (`helper.py:136`, `:143`, `:151`, `:157`, `:261`). Ein fehlendes Attribut besteht.
- Device-Type Bridged Node: verlangt nur den Cluster (`BN.xml:84-86`, `mandatoryConform`); `BN.xml:70-100` enthält
  keine Attribut-Anforderung.
- matter.js-Marker: der Server belegt nur `uniqueId` (`BDBI.ts:39-43`); `validateBasicInfoAttributes` setzt nichts
  (`val.ts:29-57`).
- YAML `Test_TC_BRBINFO_2_2.yaml`: liest keines der fünf; alle Schritte `disabled: true` (`:38`, `:50`, `:74`, `:84`).
- `TC_BRBINFO_3_1` (ProductAppearance, läuft nur wenn das Attribut da ist, `py/TC_BRBINFO_3_1.py:36`) und
  `TC_BRBINFO_4_1` (KeepActive/ActiveChanged, Schritte `py/TC_BRBINFO_4_1.py:105-123`) berühren die fünf nicht.

### UniqueID (→ W2-D5b)

Verdikt: **greift nicht.**

- Konformität: Pflicht ab Revision 4, sonst optional — `BDBI.xml:396-404` (`otherwiseConform` mit
  `mandatoryConform` ≥ 4, `optionalConform`); matter.js `Rev >= v4, O` (`bdbi.el:43`), Revision 6 (`bdbi.el:20`,
  `BDBI.xml:60`). **Bei Revision 6 Pflicht** — matter.js belegt es immer (`BDBI.ts:39-43`), Go lehnt eine leere ab
  (`cluster/core/bridged_device_basic_information.go:236-238`). Kein Konflikt.
  Präzisierung zu `fact-pr-d-w2-d5.md` §2: „`Rev >= v4, O`" heißt bei der aktuellen Revision **M**, nicht „optional".
- Stabilität über Neustart: **kein Fall der Familie `TC_BRBINFO_*` prüft sie.** `helper.py:293-301` prüft Typ
  `str` und Ungleichheit zu SerialNumber; `Test_TC_BRBINFO_2_2.yaml:40-50` (Neustart, StartUp-Event) ist
  `disabled: true` und liest UniqueID nicht. `grep UniqueID` über `py/` (ohne die generierten Cluster-Objekte):
  außer `helper.py` nur `TC_MCORE_FS_1_4.py` (`:254`, `:321-326`, `:411-419` — Fabric-Sync, nicht leer, Gleichheit
  zweier Bridges; außerhalb der genannten Familien, nicht ganz gelesen **[U]**).
- Die Divergenz „Go: je Boot neu / matter.js: `FN`-persistiert" (`fact-pr-d-w2-d5.md` §7) ist eine Go↔matter.js-
  Divergenz, kein ADR-0037-Fall: matter.js verletzt hier nichts. Ob die Spezifikation Stabilität über Neustart
  verlangt: **[U]** (Qualitätszeile `BDBI.xml:395`, nicht wiedergegeben).

### ConfigurationVersion

Verdikt: **greift nicht.** Optional ab Revision 6: `BDBI.xml:443-448` (`optionalConform` ≥ 6), matter.js
`[Rev >= v6]` (`bdbi.el:48`). Fälle: Wertebereich ≥ 1 nur wenn vorhanden (`helper.py:438-441`);
`TC_BRBINFO_3_2` läuft nur mit PICS `BRBINFO.S.A.A0018` und `BRBINFO.S.M.DeviceConfigurationChange`
(`py/TC_BRBINFO_3_2.py:64-69`), prüft ≥ 1 (`:83-84`) und „höher nach Änderung" (`:95-97`). „Immer serviert" (Go)
ist bei einem optionalen Attribut zulässig; die Pflicht aus dem Fall ist die Erhöhung, nicht die Anwesenheit.

### Reachable / ReachableChanged

Verdikt: **greift nicht.** Beide Pflicht — Reachable `BDBI.xml:391` (`mandatoryConform`), matter.js `M`
(`bdbi.el:42`); ReachableChanged `BDBI.xml:501` (`mandatoryConform`), matter.js `M` (`bdbi.el:55`) — und matter.js
erfüllt beide (`BDBI.ts:37`; Default und Emission laut `fact-pr-d-w2-d5.md` §3). Fälle: `helper.py:288-291`
verlangt `Reachable == True` zum Prüfzeitpunkt; der ReachableChanged-Schritt `Test_TC_BRBINFO_2_2.yaml:52-74` ist
manuell und `disabled: true` (`:74`).

## 2. W2-D6a — wiederholter CSRRequest im selben Fail-Safe

Verdikt: **greift nicht.** Kein Fall der Familien `TC_OPCREDS_*` / `TC_CGEN_*` sendet zwei erfolgreiche CSRRequest
im **selben** Fail-Safe; keiner vergleicht die Schlüssel zweier CSRs. Weder „neues Paar" noch „dasselbe Paar" wird
geprüft. Damit bleibt es bei der Rangfolge (matter.js modelliert es: `FC.ts:180-189`, Paar je Kontext `FC.ts:61`).

Gelesen (jede CSRRequest-Stelle der beiden Familien, Treffer von `grep CSRRequest`):

| Fall | CSRRequest | dazwischen | was geprüft wird |
| --- | --- | --- | --- |
| `py/TC_OPCREDS_3_1.py` | `:149`, `:522`, `:562`, `:605`, `:673` (TH3) | `ArmFailSafe(0)` + neu scharf: `:380`/`:488`, `:509`/`:515`, `:549`/`:555`, `:586`/`:597` | `:529` NOC aus der CSR von `:149` (alter Fail-Safe), AddNOC `:542` → `InvalidPublicKey` `:545-546` |
| `py/TC_OPCREDS_3_4.py` | `:201`, `:230`, `:293`, `:327` (PASE, `InvalidCommand` `:332`) | `:218`/`:224`, `:281`/`:287` | `:234-237` UpdateNOC mit dem **ursprünglichen** NOC nach neuem CSR → `InvalidPublicKey` |
| `py/TC_OPCREDS_3_5.py` | `:150`, `:195` | `:176`/`:189` | NOC-Ketten ungleich wegen Gültigkeitsdauer (`:157-160`, `:202-209`), kein Schlüsselvergleich |
| `py/TC_CGEN_2_2.py` | `:153` (Funktion läuft zweimal, `:100`, `:108`) | Ablauf des Fail-Safe abgewartet (`:94`, Schrittbeschreibung `:179`) | CSR dient nur der RCAC-Erzeugung (`:155-161`) |
| `yaml/Test_TC_OPCREDS_3_7.yaml` | `:82-93`, einmal | — | — |
| `yaml/Test_TC_OPCREDS_3_3.yaml` | DUT als Commissioner (`:187-190`) | — | — |
| `py/TC_OPCREDS_3_8.py` | über `CommissioningBuildingBlocks` (`:439`, `:733`, `:819`, `:880`) | — | Helfer nicht gelesen **[U]** |

- Datenmodell: CSRRequest `mandatoryConform` (`data_model/1.6.1/clusters/OperationalCredentialCluster.xml:277-279`);
  eine Aussage zur Schlüssel-Frische trägt das XML dort nicht.
- chips „neues Paar" (`OperationalKeystore.h:65`, `TestPersistentStorageOpKeyStore.cpp:184-200`,
  `fact-pr-d-w2-d6.md` §1/§4) ist Implementierung und Unit-Test, **kein Zertifizierungsfall** — erfüllt
  ADR-0037-Bedingung 1 nicht.
- Außerhalb der genannten Familien, mit CSRRequest, **nicht gelesen [U]**: `py/TC_JFADMIN_1_2.py`,
  `yaml/Test_TC_DD_3_5…3_8.yaml`, `yaml/Test_TC_DA_1_6.yaml`. `py/TC_DA_1_5.py` nur als Aufrufliste gelesen: ein
  erfolgreicher CSRRequest je Fail-Safe (`:87`/`:91`, entschärft `:175`, neu `:178`, 31-Byte-Nonce → `InvalidCommand`
  `:183-186`); der Schlüsselvergleich ab `:218` betrifft NOCs zweier Fabrics, Inhalt **[U]**.

**Was die Fälle tatsächlich verlangen (bindet die D6-Implementierung, unabhängig von D6a):** nach
`ArmFailSafe(0)` und erneutem Scharfschalten muss der nächste CSRRequest ein **anderes** Paar liefern als der des
abgelaufenen Kontexts, sonst antwortet AddNOC in `TC_OPCREDS_3_1.py:542-546` mit Erfolg statt `InvalidPublicKey`.
matter.js: neuer Kontext → neuer Builder (`FC.ts:60-61`). Go heute: `clearPendingState` setzt `pendingPrivKey = nil`
(`cluster/core/operational_credentials.go:830-837`), gerufen aus `prepareFreshFailSafe` (`:867`), `commitLocked`
(`:938`), `onFailSafeExpiry` (`:958`), `removeFabricRow` (`:3154`); `failSafeKeyPair` zieht dann neu (`:2088-2099`).
Ob `ArmFailSafe(0)` in Go über `onFailSafeExpiry` läuft: nicht verfolgt **[U]**.

## 3. Weitere Stellen in D5/D6 (beim Lesen gefunden)

Keine erfüllt die Ausnahme. Drei Wertprüfungen des Falls treffen aber Host-Werte, die matter.js bzw. Go nur
teilweise abweist — relevant, sobald D5 die Defaults streicht und nur noch Host-Werte auf den Draht gehen:

| Prüfung im Fall | matter.js | Go heute | Verdikt ADR 0037 |
| --- | --- | --- | --- |
| VendorID in 1…0xFFF4 (`helper.py:145-147`) | `ImplementationError` bei 0 oder > 0xFFF4 (`val.ts:32-36`) | nur Warnung (`cluster/core/bridged_device_basic_information.go:344-350`, „Warn rather than block" `:341-343`) | **greift nicht** — matter.js erfüllt die Prüfung; Go ist hier **schwächer als matter.js** (gewöhnliche Parity-Lücke, kein Spec-over-matter.js) |
| ProductID in 1…65534 (`helper.py:159-160`) | `ImplementationError` nur bei 0 (`val.ts:38-40`); 0xFFFF wird nicht abgewiesen | keine Prüfung gefunden (`grep` in `bridged_device_basic_information.go`) | **offen [U]** — Fall belegt (obere Grenze), Pflicht-Charakter ohne Spezifikation nicht belegt; `BDBI.xml:285-289` trägt keine Constraint |
| ProductLabel enthält VendorName nicht (`helper.py:266-268`) | nur Warnung, Wortlaut „should" (`val.ts:49-50`) | keine Prüfung gefunden | **offen [U]** — Fall belegt, Muss-Pflicht nicht belegt (`BDBI.xml:368-375` nur Längen-Constraint) |
| UniqueID ≠ SerialNumber (`helper.py:299-301`) | nur Warnung, Wortlaut „shall not" (`val.ts:42-44`) | nur Warnung (`…information.go:331-338`) | **offen [U]** — Fall belegt; matter.js' eigener Wortlaut nennt es Pflicht, serviert aber. Abschnitt nicht belegt. In Go praktisch nicht erreichbar, solange UniqueID ein Hash ist (`endpoint/materialize.go:463-473`) |

Die drei „offen"-Zeilen betreffen **Host-Eingaben**, nicht ein Verhalten, das matter.js von sich aus erzeugt; ohne
Spezifikationsabschnitt ist ADR-0037-Bedingung 1 nicht erfüllt. Sie sind keine Register-Zeilen, solange der
Abschnitt fehlt.

## Folgen für die Implementierer

**Brief D5**
1. W2-D5a (b) und A-E17b bleiben wie entschieden; ADR 0037 steht nicht entgegen. Begründungszeile ergänzen:
   chip-Konformität `BDBI.xml:267`, `:275`, `:280`, `:288`, `:371`; Prüfer `conf.py:238-240`; Fall
   `helper.py:136-160`, `:261` (alle hinter `attribute_guard`).
2. UniqueID im Brief als **Pflicht bei Revision 6** führen (`BDBI.xml:396-404`, `bdbi.el:43`), nicht als optional;
   „leere UniqueID wird abgelehnt" bleibt. W2-D5b (a) bleibt; kein Fall verlangt Persistenz.
3. Mit dem Wegfall der Defaults wird die VendorID-Prüfung tragend: Go warnt nur
   (`…information.go:344-350`), matter.js wirft (`val.ts:32-36`), der Fall prüft (`helper.py:145-147`). Entweder in
   D5 auf matter.js heben (Konstruktionsfehler) oder als Lücke in `notes/parity/matter_behaviour_findings.md`
   eintragen — nicht stillschweigend lassen. Ebenso `productId === 0` (`val.ts:38-40`): in Go keine Prüfung gefunden.
4. Golden-/Parity-Test: Reachable-Default `true` (`helper.py:291`), ConfigurationVersion ≥ 1 und streng steigend
   (`py/TC_BRBINFO_3_2.py:84`, `:96`).

**Brief D6**
1. W2-D6a (a) bleibt; ADR 0037 steht nicht entgegen, es gibt keinen Konflikt mit einem Fall.
2. Als Akzeptanzkriterium aufnehmen (aus dem Fall, nicht aus chip): „Port-`New` einmal je Fail-Safe" heißt
   **je Fail-Safe-Kontext** — nach Ablauf/Entschärfen (`ArmFailSafe(0)`) und nach einem NOC-Kommando ist der
   Pending verworfen, der nächste CSRRequest ruft `New` erneut und liefert ein anderes Paar
   (`TC_OPCREDS_3_1.py:509-546`; `TC_OPCREDS_3_4.py:218-237`). Ein Go-Test dafür gehört in den Port-Test.
3. Zitat-Pflege: die Go-Kommentare `operational_credentials.go:2028-2031` nennen den alten Pin `db021da0` und
   `FailsafeContext.ts:176-185`; am Pin `db91886cbe` liegt die Funktion auf `:180-189`.

## Owner-Frage

Keine aus ADR 0037. Punkt 5 (Sicherheitspfad → Wizard) setzt einen Konflikt voraus; für W2-D6a besteht nach den
gelesenen Fällen keiner. Vorbehalt: die nicht gelesenen Fälle mit CSRRequest außerhalb der genannten Familien
(§2, **[U]**) — findet sich dort ein Schlüsselvergleich im selben Fail-Safe, wird W2-D6a zur Owner-Frage.
