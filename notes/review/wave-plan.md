# Wellenplan v0.35.0 — Architektur-Review 2026-12-05

Quelle der Entscheidungen: `notes/review/architecture-review.md` §7 (Optionen, Befund-Nummern)
und §8 (Owner: alle Empfehlungen E1–E21, K1–K10 angenommen), `notes/review/seams-verdict.md`
(vier Seam-Gruppen öffentlich, Rest Resolver/Assert-once), Issues #705–#709.

**Schnitt (Owner, 2026-12-05):** fünf PRs, je ein Commit pro Entscheidung, Guards grün je PR
(`make ci` + `make ci-net`); getaggt wird erst nach A–D als **v0.35.0**; die vier Konsumenten
(openccu-loom, go-ha2fabric, go-fabric-ui, go-fabric-server) migrieren einmal. Kein Tag zwischen
den PRs. CHANGELOG `[Unreleased]` sammelt alle Brüche mit Migration.

| PR | Inhalt | Bricht |
| --- | --- | --- |
| A Typen + Vokabular | typisierte IDs (clustergen; Namen per Fable an matter.js `packages/types` prüfen), E8, E18, E6 (vorher Fable: matter.js-Antwort auf nicht kodierbaren Wert) | ja |
| B Contract + Ports | E11, E21, E10, E7 (ctx + Fehler), E13, E3, die vier Seam-Gruppen (Observer, Socket, Establishing — Fable-Read vor Merge, Specserver-Tx) + Seam-Migrationsskizze 1–4 | ja |
| C Formen | E1, E2, E9, E12, E16, E19, E20, E5; Issues #705 (Consents über Store-Port, sonst ConsentStore), #706 (versiegelte Check-Policy), #707 (`StoreFrom(ctx, io.Reader, …)`), #708 (`AllowLocalImages`, Default aus), #709 (Doc-Fixes) | ja |
| D Modell + Schnitt | E14, E17, E15 (Umzug nach go-fabric-server), K1–K10 (K7 vorher Fable) | teils |
| E Bridge-Zerlegung | E4 (ADR 0005 neu) | nein; darf nach dem Release |

Jeder PR: Brief je Agent nach CLAUDE.md (Dateiliste, gepinnte Quellen, fester Report), Opus
implementiert, Fable liest Referenz-/Sicherheitspfade, Opus-Review. ADRs neu/geändert: 0005
(E4), 0013 (E8), 0014/0017 (E11), 0018 (E12, E17), 0020 (K10), 0025, 0026 (K9-Guards), 0032 (E18).

Offen vor Start: Konsumenten-Grep (vier Repos, Commit je Repo) für die Migrationsnotizen;
Reihenfolge innerhalb von A beginnt mit den ID-Typen (alle späteren Signaturen bauen darauf).

## PR A — Entscheidungen vor der Umsetzung (Owner, 2026-12-05, Wizard)

Fable-Faktennotizen: `notes/review/fact-typed-ids.md`, `notes/review/fact-e6.md` (Stichproben der
tragenden Zeilen am Pin `db91886c` / chip `6170af84` vom Koordinator nachgelesen).

- **A1 Umfang:** 13 Typen — `ClusterID`, `AttributeID`, `CommandID`, `EventID` (uint32),
  `EndpointNumber` (uint16), `FabricIndex` (uint8), `NodeID` (uint64), `DeviceTypeID` (uint32;
  heute uint16 in `schema/devicetypes.go:15`, verbreitert), `VendorID`, `GroupID` (uint16),
  `FabricID`, `EventNumber` (uint64), `DataVersion` (uint32). Namen = matter.js mit Go-Initialismus.
  Nicht in A: SubjectID, CaseAuthenticatedTag, FieldID, EntryIndex, GlobalFabricId.
  Sonderwerte nur, wo matter.js sie führt (fact-typed-ids.md); keine chip-`kInvalid*`.
- **A2 Ort:** neues Blattpaket `datatype/` ohne Importe (matter.js `packages/types/src/datatype`);
  `contract` darf es importieren (archcheck: contract = stdlib + datatype), `schema` ebenso.
- **A3 E6:** `im.AttributeValueWriter` gibt `error` zurück (kehrt Entscheidung 695 um); der
  unbekannte Typ und nicht leeres `[]any` scheitern → AttributeStatusIB `Failure`; die drei
  direkten Aufrufer `im/read.go:512`, `im/event_report.go:286`, `im/client.go:204` ziehen mit.
  Neuer `by_design`-Eintrag; die Begründung zu 701 wird korrigiert (Zeitpunkt der Kodierung,
  nicht fehlender Antwortpfad — Event-Reads haben EventStatusIB).
- Nebenbefund für das Register: Admin-CAT-Identifier 0xfffd (matter.js
  `CaseAuthenticatedTag.ts:56`) vs. 0xFFFF (chip `CASEAuthTag.h:35`) — nicht Teil von A.

## PR A — Review von Teil 1 und Entscheidungen A4–A7 (Owner, 2026-12-06, Wizard)

Review: Opus (0 high, 0 medium, 5 low), Fable (E6-Texte: 5 Korrekturen; FabricIndex-Stempel ok,
nie eine Lücke in einem Release — v0.34.0 hatte nur `uint8`-Felder).

- **A4:** apidiff-Klasse `script/apidiff/typing.go` bleibt (gleich breite Typisierung = ein Fall).
- **A5:** Benannte Skalare ohne `EncodeTLV` (bool/int/uint/float/string-Kinds) werden über
  `reflect.Kind` als ihr Wert kodiert; FAILURE nur für Formen ohne bekannte Kodierung.
- **A6:** Die vom Dispatcher synthetisierten globalen Listen werden typisiert
  (`[]datatype.AttributeID/CommandID/EventID`); eine Form je Attribut.
- **A7:** Session-, Exchange- (und verwandte Transport-)IDs bekommen eigene Typen — über matter.js
  hinaus (matter.js brandet sie nicht); wird mit E18 in PR A Teil 2 geplant. `tlv` bleibt roh.
- Gap für `notes/parity/matter_behaviour_findings.md`: matter.js stempelt FabricIndex nach Feld-ID
  254 in jeder Tiefe und durch Nullable (`AttributeWriteResponse.ts:477-484`, `TlvObject.ts:299-319`,
  `TlvArray.ts:85-96`, `TlvNullable.ts:111-116`); go-fabric nach Feldname auf oberster Ebene.

## Übergabe nach PR A Teil 1 (2026-12-06)

Teil 1 fertig, HEAD `7d198fdf4`, Guards grün laut Implementierer (`make ci`, `ci-net`, race), Baum
sauber, nicht gepusht. Commits: 84596d872 552a2f1e6 0a5c79982 c92a11d2e (Umsetzung) und
7b49ebe18 45f935976 3181490a7 593c29520 4d2b16702 02f6118ae 7d198fdf4 (Review + A5/A6 + Ratschen).
Reviews: Opus (0 high/0 medium, L1–L4 behoben, L5 Grenze der apidiff-Klasse akzeptiert),
Fable (E6-Texte übernommen, Stempel ok). Neu: `rewindOrPanic` (`im/read.go:549`) — Panic nur bei
Vertragsbruch eines Writers (Encoder-Reset).

**Teil 2 (nächste Sitzung):** E8 (generiertes Vokabular einzige Quelle, `cluster/wire` schrumpft,
`ResponsePayload`; ADR 0013), E18 (typisierter StatusReport in `transport/mrp`, `HandshakeReply`,
Commissioning-Ereignisse auf Contract-Ebene, Träger je Session statt `*net.UDPAddr` #159, Resolver
#172, `SessionIntervals` #173, prüfender Header-Encoder #174; ADR 0032) und A7 (Session-/Exchange-IDs
typisiert, über matter.js hinaus, mit E18 zusammen). Erst ein Fable-Planungsbrief (Schnitt in
Agenten-Briefe, Sicherheitspfade `secure/`, Referenzzeilen), dann Opus-Implementierung. Danach
PR A öffnen (Wellen-PR, nach `make ci` + `make ci-net`).

## PR A Teil 2 — Plan und Entscheidungen O1–O6 (Owner, 2026-12-06, Wizard)

Plan: `notes/review/plan-pr-a2.md` (Fable, Commit e7a2d3701; Pins matter.js `db91886c`, chip `6170af84`;
Stichprobe vom Koordinator: `MessageCodec.ts:440-456`, `OperationalCredentialsServer.ts:277-284`,
`general_commissioning.go:432`, `secure/operational/manager.go:1288` stimmen). Alle Empfehlungen angenommen:

- **O1:** A7-Typen (`SessionID`, `ExchangeID`, `MessageCounter`, `UnsecuredSessionID`) in `datatype/`.
- **O2:** kein `PeerSessionID`; ein `SessionID`, benannte Felder gegen Vertauschung.
- **O3:** Träger (#159) als rollenneutraler Werttyp unter `transport/`; in Teil 2 nutzt ihn der Client-Stack,
  `bridge` zieht mit der einen Session-Schicht nach.
- **O4:** „168 umkehren" = nur die Rohdecoder entfallen; die Nachsicht (fehlendes TransitionTime/Rate = null)
  bleibt im generierten Pfad samt `by_design`-Eintrag.
- **O5:** AdministratorCommissioning-Server zieht jetzt von `cluster/wire` nach `cluster/core`.
- **O6:** alle Requests über die Definition (`handWrittenServers` entfällt), Auflagen: Inventar zuerst,
  Fable-Read vor Merge, `chiptool.yml`-Familien vor dem PR; nicht Abbildbares wird gemeldet, nicht erzwungen.

Ablauf: V (Sonnet, `read-consumers-pr-a2.md`) ∥ B0 → B1 ∥ B2 ∥ B3 → B4 → B5 (Plan §2).

## Umschnitt (Owner, 2026-12-06, Wizard): #705–#709 vorgezogen

Die softwareupdate-Issues #705–#709 verlassen PR C und gehen vorab als eigenes kleines Release von `main`
(Branch `ota-consents-and-policy`, Worktree, eigener PR) — **v0.35.0**; die Welle A–D wird **v0.36.0**.
Grund: go-fabric-server (S17) ist der einzige wartende Konsument. Meine Empfehlung war, beim einen Release zu
bleiben; der Owner hat das Vorziehen gewählt (kehrt seine Entscheidung vom 2026-12-05 um). Ablauf: Fable-Fakten-
und Formnotiz `notes/review/fact-ota-705-709.md` → Owner-Wizard für offene Formen → Opus-Implementierung →
Review (Opus + Fable) → `make ci` + `ci-net` → PR → Release + Nested → go-fabric-server-Lift. Der Wellen-Branch
rebased danach auf `main`.

## PR A Teil 2 — Stand nach Welle 1 (2026-12-06)

B0, B1, B2, B3 und die Integration (mrp-Altnamen gelöscht, `SCOpcode*` getypt) liegen auf `typed-ids-and-seams`
(HEAD 677a501da nach Merge B2). Owner (Wizard): **ein** route-basierter Eingang im exchange-Manager
(`HandleDatagram` fällt); `(*discovery.Names).ResolveOperational` implementiert den bridge-Port, node hängt den
Host-`Names` bzw. einen eigenen langlebigen an. Koordinator (konventionell, nicht als Frage): `StandaloneAckOpcode`
bleibt getypt (openccu-loom migriert drei Teststellen), `SendUnsecured` in `bridge`/`icd` nimmt `mrp.SCOpcode`.
Offen für Fable: INVALID_ACTION vs. INVALID_COMMAND bei falschem TLV-Typ (LevelControl/OnOff/DoorLock),
`SCOpcodePakeFinished` 0x25, CloseSession-Prüfung von Vendor-/Protokoll-ID. O6-Reste aus B2 (modebase-Tag-
Konstanten, opstate `LabelMaxBytes`, `cluster/spec/modeselect/values.go`, modebase Cmd-/Cluster-Zweitnamen) → B4.

OTA-Strang: Owner (Wizard) — `CheckOptions` bekommt einen vergleichbaren `ModeSet` statt `[]Mode`; ein gescheiterter
Consent-Save bleibt dirty und wird beim nächsten Unlock nachgeholt. Fable: M1 bestätigt (auch Widerruf), M2 → low,
Tombstones vor `consentsLoaded`.

## Übergabe nach PR A Teil 2 — Umsetzung fertig (2026-12-06)

**Stand:** v0.35.0 (OTA #705–#709) samt Nested released (v0.35.0 an 8467c002f, Nested an c4e9eedc9). Welle → **v0.36.0**.
Branch `typed-ids-and-seams`, HEAD 63d600d59, nicht gepusht; `main` hereingemergt (d502292f1); `make ci`, `ci-net`,
`race` grün auf 63d600d59; `make surface` unverändert. B0–B5, Integration, Folgearbeiten (ein Route-Eingang,
`Names` als Resolver-Port, bekannte Adressen sofort), B4-Nachtrag (Zweitnamen weg, Admin-Entry in
`AttachRootClusters`) und zwei Flake-Fixes sind drin. Notizen: `plan-pr-a2.md`, `fact-pr-a2-followup.md`,
`fact-resolver.md`, `read-core-readers-inventory.md`, `read-wire-inventory.md`, `read-consumers-pr-a2.md`.

**Nächste Phase (Review, frische Sitzung):**
1. Fable-Read der Sicherheitspfade (`plan-pr-a2.md` §3: B0 secure/-Durchzug + Header-Encoder, B1 PASE/CASE,
   B3 Route-Bindung, B4 Sicherheitscluster + #131-Capabilities + AdminEntry-Ports, Resolver) und der B5-Texte
   (ADR 0034, ADR-0013-Amendment, by_design: `BD-Matter-Datatype-TransportIDsTyped` + Registerzeile,
   `TLVPermissive`-Schluss, `LevelControl-LenientDecoders`, `Commissioning-HandDecoders`, `PeerPath-TwoStacksOnePath`).
   Dazu klären: Zitat `:59-62` in plan §1.4 (geklärt: `session/SessionManager.ts:59-62`); AddScene doppelter
   Wert-Tag — was antwortet matter.js (heute INVALID_COMMAND, ohne Test).
2. Opus-Review des Gesamt-PR (`main..typed-ids-and-seams`), fester Report; high/medium → Fable bestätigt.
3. chip-tool-Familien (Auflage O6): ACL, ACE, OPCREDS, GRPKEY, CGEN, G, S, CADMIN über `chiptool.yml`
   (Branch pushen, workflow_dispatch) — nur Linux/CI.
4. Fixes, Guards, `mkdocs build --strict` (Pages-Pipeline), PR A öffnen (Wellen-PR, Ziel v0.36.0 nach A–D).
5. Konsumenten-Migration openccu-loom in derselben Welle (wire 85 Stellen, alarm 66, onoff-Zweitnamen 20 Dateien,
   StandaloneAckOpcode 3, modeselect-Grenzen 1); go-fabric-server-Lift auf v0.35.0 als Host-Issue (Owner fragen).

**Lehren:** Tag erst nach grünem CI-Lauf auf dem Merge-Commit (release-provenance). Agenten nie `git add -A`
(fremde Notizen landeten in Commits). Neue/umgestellte Tests bewegen reachability/citecheck — vor dem Push regenerieren.
Ein Baum = ein Agent; Guard-Läufe eines Agenten und Edits eines anderen nicht überlappen lassen.

## Review-Phase PR A (2026-12-06)

Branch gepusht (39c399502). Berichte: `fact-pr-a2-security-1.md` (Fable: B0/B1/B3/Resolver hält; low: Zähler vor
Encoder-Fehler verbraucht = matter.js-Reihenfolge, `bind` prüft Träger nicht, keySets als GroupID; 6 Zitate),
`fact-pr-a2-security-2.md` (Fable: B4 hält; B5-Textkorrekturen; `:59-62` = `session/SessionManager.ts`; AddScene:
matter.js + chip nehmen doppelten Tag mit letztem Wert an; GKM-Epoch-Nebenbefund), `review-pr-a2-opus-{1,2,3}.md`
(0 high; medium: M1 Session-Kontext überall, M2 GC-Pflichten nur teilweise erzwungen, typisiertes nil `*T` in
`wire.AttributeValueWriter` → Panic (vom Koordinator am Code bestätigt: `appcodec.go:114` ruft `EncodeTLV` ohne
nil-Prüfung), Zweitnamen-Aussage überzogen (412 Zeilen `Name = gen.Name` in `cluster/`)).
chip-tool-Familien ACL,ACE,OPCREDS,GRPKEY,CGEN,G,S,CADMIN: Run 47657946577.

**Owner-Entscheidungen 2026-12-06 (alle wie empfohlen):**
- R1 (M1): `CommissioningSession` nur für Endpoint 0, Cluster 0x3E und 0x30; `AdoptFabric` prüft, dass der Index ein bestehender Fabric ist.
- R2 (M2): eine fail-closed GC-Fähigkeit in `contract` (Closer, Tracker, Fensterende, Complete-Closer); fehlt sie, attacht `AttachRootClusters` nichts.
- R3: Zweitnamen in `cluster/` jetzt vollständig entfernen (kein Altname vor 1.0); Konsumenten in der Welle.
- R4: AddScene spiegeln — über die Definition dekodieren, Hand-Reader/HandForm-Pfad weg, Paritätstest; by_design `Commissioning-HandDecoders` schließen.
- R5: GKM KeySetWrite Epoch-Prüfung vor dem MAX-Nullen spiegeln (matter.js `GroupKeyManagementServer.ts:294-303` vor `:308-319`), in dieser Welle.
- R6: ACL-Eintragsform nach `contract` → Folge-Issue vor dem Release, eigener PR.

**chip-tool-Lauf 47657946577 (39c399502):** alle Familien ACL,ACE,OPCREDS,GRPKEY,CGEN,G,S,CADMIN grün; Go-TH grün außer
**TC-DD-3.5 Schritt 15** (keine `matter.session.pase_close reason=commissioning_complete` nach CommissioningComplete;
auf main cb0801c49 grün) → Regression aus #131, an den Fix-Agenten gegeben. Nach dem Fix: chiptool.yml erneut (gocert + Familien).

**Nach Fix-Runde + R3-Merge (fcedbee88, ci/ci-net/race grün):** Fable-Gegenlesung `fact-pr-a-fixes-read.md` — Sicherheitspfad
hält; medium: KeySetWrite Slot 0 am MAX-Sentinel antwortet SUCCESS mit leerem Set. R6 = Issue #713.
**Owner 2026-12-06 (wie empfohlen):** R7 KeySetWrite Slot 0 @ MAX → FAILURE, nichts gespeichert (matter.js `FabricGroups.ts:144-146`);
R8 Wildcard-AddNOC: Session stempeln, wenn der aufgelöste Pfad EP0/0x3E ist (`OperationalCredentialsServer.ts:281-284`);
R9 Tempo: B ∥ C in Worktrees (disjunkte Pfade), Fable nur Referenz-/Sicherheitspfade, E nach Release v0.36.0.

## Übergabe nach der Review-Phase PR A (2026-12-06)

**Stand:** PR A offen: #715 (`typed-ids-and-seams`, HEAD 6535a7960 + diese Notiz). `make ci`/`ci-net`/`race` grün auf
6535a7960, `mkdocs build --strict` grün, chiptool.yml Run 47674067012 (3b0be6667) grün inkl. TC-DD-3.5 und Familien
ACL,ACE,OPCREDS,GRPKEY,CGEN,G,S,CADMIN. Kein chip-tool-Lauf nach 3b0be6667: die zwei späteren Commits (KeySetWrite-Budget
vor Sentinel, Wildcard-Expansion bei EP1 ohne Aggregator) ändern die Komposition nicht (`make surface` unverändert).
Owner-Entscheidungen R1–R9 oben; R6 = Issue #713 (vor dem Release). Worktree `../go-fabric-r3` entfernt.

**Nächste Schritte:**
1. CI von #715 grün → Owner merged (nicht taggen; v0.36.0 erst nach A–D).
2. PR B und PR C parallel in Worktrees (R9): zuerst Pfad-Überschneidung prüfen (Tabelle oben: B = E11, E21, E10, E7,
   E13, E3 + vier Seam-Gruppen; C = E1, E2, E9, E12, E16, E19, E20, E5), Fable-Planungsbrief je PR, Fable nur für
   Referenz-/Sicherheitspfade (Establishing-Seam in B ist Sicherheitspfad). Dann D; E nach v0.36.0.
3. #713 als eigener kleiner PR vor dem Release.
4. Konsumenten-Migration openccu-loom in der Welle: `notes/review/r3-second-names-map.md`, wire 85 Stellen, alarm 66,
   StandaloneAckOpcode 3, `mattercore.DeviceTypeStruct` → `descriptor.DeviceTypeStruct`
   (`internal/north/matteradapter/topology_golden_test.go:397/399`).
5. go-fabric-server-Lift auf v0.35.0 als Host-Issue (Owner fragen).

**Lehren:** Eine Fable-Notiz, die eine Funktion nur bis zur Mitte liest, erzeugt einen falschen Mirror (KeySetWrite
:353 statt :384) — Fable-Briefs verlangen „bis zum Speichern/zur Antwort lesen". citecheck-Drift entsteht auch durch
einen Bezeichner neben einem neuen Zitat; nach jedem Kommentar mit Zitat `make cite-report` vor dem Guard-Lauf.
Agenten senden ihren Bericht bei Hintergrundarbeit mehrfach — nach Erhalt per SendMessage beenden.

## PR B ∥ C — Planung und Entscheidungen (Owner, 2026-12-06, Wizard)

Fable-Pläne: `notes/review/plan-pr-b.md` (B0–B9), `notes/review/plan-pr-c.md` (C0–C8; #705–#709 nicht mehr
enthalten, v0.35.0). Pfadabgleich der beiden Inventare (Koordinator, Skript im Scratchpad, Matrix Brief × Brief
ohne CHANGELOG/README/notes/docs/script): B6/B7 überschneiden jeden C-Brief außer C0/C8, C5 jeden B-Brief ab B4;
überschneidungsfrei sind B0∥C0∥C1, B5∥C2, C1∥C3, B4∥C2. R9 („B ∥ C") ist damit nur wellenweise erfüllbar.

**Entscheidungen (alle wie empfohlen):**
- **S1 Schnitt:** eine gemeinsame Folge auf einem Wellen-Branch, zwei PRs.
  W0 B0∥C0∥C1 · W1 B1∥B2∥B3∥B4 · W2 B5∥C2 · W3 C3 · W4 B6 (allein) · W5 B7 (allein) · W6 C4∥C5 (C5 ohne
  `cluster/core`, im Brief prüfen) · W7 C6 · W8 B8 · W9 C7 (Alias-Sweep, allein) · W10 B9+C8 (ein Abschluss).
  PR 1 = W0–W3 (Seams, Sicherheit, Controller, OTA, Bridge-Ports), PR 2 = W4–W10.
- **S2 Beobachter:** C0 liefert `internal/observe` (`On…(fn) (stop func())`); B5 baut darauf die vier
  facadeseam-Abos und die ACL-Operation; C4 nur Rolle, Slot, Sicht. Kein `internal/listeners`.
- **B-O2** `MatterRead(ctx, attrID)`, `FabricScopedReader` geht auf. **B-O3** `changed []datatype.AttributeID`.
  **B-O4** Subject explizit bis `im.Dispatcher`/`ACLChecker`, zu Servern `contract.SubjectOf(ctx)`, fehlend =
  fail-closed. **B-O5** E13 nur Signer-Form; Keystore-Port mit E14 (PR D). **B-O6**
  `(*Bridge).OperationalResolverAttached() bool` in B0. **B-O7** `(*AccessControl).EnsureEntry(ctx, entry)
  (added bool, err error)`.
- **C-O3** Aliase nur in `node`, `controller`, `device`, `controller/client`. **C-O4** überall
  `New…(Config) (*T, error)`, `NewServer` → `New`. **C-O5** `Set(patch)` mit generiertem `Patch`;
  `AttributeSetter` und B4-`Tx` nehmen `specserver.Patch`. **C-O6** Implementierung nach
  `controller/internal/updates`, schmale Fassade (docscheck für verschachteltes `internal/` in C2 prüfen).
  **C-O7** sechs Pflicht-Ports (ACLLister oder `endpoint.UnenforcedACL`, SessionLookup, SessionRegistry,
  AckTracker, SubscriptionManager, CaseHandlerProvider). **C-O8** `node.OTAConfig.CanConsent`, Default false.
  **C-O9** `Root()` behält Felder, ersetzende Setter fallen, Fassaden-Ports nach `Start` nicht ersetzbar.

**Folgen für die Briefs:** B4 nimmt `specserver.Patch` (C-O5) — die Form legt C's Plan fest, B übernimmt; die
Setter-/Config-Namen aus B1/B3 folgen E9 (C-O4); `nodeseam.UseOTAHarness` fällt mit C-O8 in C1, B8 lässt es aus.

**#715-Fund (2026-12-06):** `certification families (commissioning)` rot — TC-CGEN-2.5: `TCUpdateDeadline` gab
`spec.Nullable[uint32]` an den Bridge-Writer, seit E6 FAILURE. Fix 62205a590 (nil/uint32, Test über
`bridge.AttributeValueTLV`, rot→grün). Lehre: der chip-tool-Lauf vor dem PR deckte CGEN nicht ab — bei E6-artigen
Änderungen am Writer die Familie `commissioning` mitlaufen lassen.
**#715 zweiter Fund:** `coverage floor` rot durch `fatal error: send on synctest channel from outside bubble` —
net's Resolver-Semaphor (`net/dnsclient_unix.go:386`, `sync.Once`) wurde in einer Bubble angelegt (mDNS
Host-Namen-Prüfung beim Start), später von außen benutzt. Flake, unabhängig vom Fix. 58cfa5d8e: bridge-`TestMain`
löst `localhost` vor allen Tests auf. Offen für **B3** (fasst mDNS an): `node`, `examples/reference-bridge`,
`controller/*` starten ebenfalls Bridges in Bubbles — dort den System-Resolver in Tests per Injektion fernhalten
statt je Paket ein Warm-up.

## Stand W0/W1 (2026-12-06)

- **#715 gemergt** (Squash 13e04e94e). `wave-bc` ab 13e04e94e, gepusht.
- **W0 integriert** (1e80fb2ed; ci/ci-net/race grün): C0 `internal/observe` (`Listeners[T].Add/Emit`, `Contain`),
  C1 E5 + E19 (`OTAConfig.CanConsent`, `ErrOTAApplierRequired`), B0 `internal/{sessionturn,dclguard,specbase}`,
  `CaseHandshakeLifetime`, `OperationalResolverAttached`, `CommissioningWindow.Snapshot`, `Manager.CloseEntry`,
  `SendOptions.OnTransmitted`.
- **W1 läuft** in `../go-fabric-w1-{b1,b2,b3,b4}` (Branches `bc-w1-*` ab 1e80fb2ed). B4-Tx nimmt `specserver.Patch`
  (C-O5); B3 macht den mDNS-Lookup injizierbar (#715-Flake). Fable-Read B1 (§3) vor der Integration.
- **Merkliste:** B5 entfernt die node-Hülle um `observe` (`health.go`, `ota_provider.go` direkt `Add`/`Emit`);
  B9 trägt in `notes/review/2026-11-13/phase-6a-register.md:1047` nach, dass decision 160 (CloseEntry im Seam)
  aufgehoben ist; C8: `by_design.md:3958` und `testparity/register.json:4510` („retired"), by_design-Kandidat
  „Applier fehlt → Fehler bei `New`"; Flake-Liste vor Release: `controller` `TestOTAObserveAppliedUpdate`
  (Reihenfolge), `controller/topology` `TestServiceOnASite` (Zeitgrenze unter Last).
- **W1 integriert** (765917ee1; ci/ci-net/race grün): B1 `PeerVerifier`/`PeerIdentity`, `crypto.Signer` (DAC und
  Betriebsschlüssel), `OpenEstablishing`/`CompleteEstablishment`, `CaseAdapter.SetOnEstablishmentCompletion`,
  `attestation.{Sign,CheckSigner,ErrSignerNotP256}` (Owner: öffentlich); B2 `client.ErrNotPersisted`, Lookups
  `(T, error)`, `interaction.Result.Err`, `PAAStore` ctx-first mit `IsRevoked` + `attestation.NoRevocationCheck`,
  Close/Release mit Fehler; B3 `Clock.Monotonic()`, `mdns.Advertiser`-Vertrag (Ereignisse, `Enabled`, `Err`),
  `udp.NewFromConn`, `OpenListener`-Factory (bridge, node.Network, node.ClientConfig), `node.Config.PeerClient`;
  #715-Ursache war ein Lookup von `999.999.999.999` in `bridge/lifecycle_teardown_test.go` (nicht mDNS), Warm-up
  entfernt; B4 `specserver.Server.Begin() *Tx` (`SetAttributes(origin, Patch)`, `MarkChanged`, `MarkQuietChanged`,
  `Commit`). `internal/specseam.SetAttributesStored` bleibt für die Kamera — **Owner: Entscheidung in B8**.
- **Fable W1** (`fact-w1-security.md`): 0 high/medium, 11 low; L1, L4 (Panik bei nil-Schlüssel/-PublicKey), L8 (Pin
  `b25ed960` in Mirror-Kommentaren) → Lows-Agent in W2; Rest in die Fix-Runde vor dem Release. by_design: CAT-Fehler
  ist Parität (CHANGELOG-Satz); `BD-Controller-KeysBehindSigner` heben (Fabric.ts:75, :355-357, :375-380 am Pin);
  `BD-Matter-CaseInitiatorPeerCATs` evtl. caught up (B9 prüft).
- **Merkliste W1:** C6/E9 gleicht `OpenListener`/`SetOnEstablishmentCompletion` an; B4-Stellen ohne generierten Patch
  (`boolcfg`, `energy/*`, `sensing/*`, unexportiertes `attrs` je Paket) → C5; ADR-0033-Amendment-Text (B4-Bericht) →
  B9; by_design-Kandidaten B2 (DCL-Fetch-Fehler getrennt von Not-Found; fail-closed bei ctx) und B3 (Reannounce nur
  Ereignis; `advertiser_failed` evtl. Ahead-Zeile) → Fable in B9; **Host-Migration:** go-fabric-server
  `controllerapi/camera_events.go:168` (`svc.Release` gibt jetzt `error`).
- **W2 Lows integriert** (L1, L4, L2, L6 aus `fact-w1-security.md`; 7880c7315). Offen für die Fix-Runde vor dem
  Release: L3 (Signer.Public gegen NOC/DAC, `node/root.go`), L4-NodeID-Bereich, L5 (`NewInitiator` ohne Bindung —
  API-Frage), L7 (`secure/operational`/`bridge`), L9–L11 (`controller/dcl`, `controller/attestation`; L11 Owner-Frage),
  L8 → B9 (Fable, Zitat-Pins).
- **Owner 2026-12-07 zu B5:** die drei Config-Hook-Felder (`GeneralCommissioningConfig.OnCommissioningComplete`,
  `OpcredsConfig.OnFabricRemoved/OnFabricUpdated`) entfallen, nur `On…(fn) (stop)`; fehlender Group-Send-Socket ist
  `ErrStartIncomplete` nur mit assembliertem Groups-Server; nach `ErrStopIncomplete` bleibt der eigene Store offen, der
  Fehler sagt es, der nächste `Stop` schließt ihn. Konsumenten migrieren auf `errors.Is(err, node.ErrStartIncomplete)`
  in derselben Welle (loom `matter_runtime.go:210`, `daemon_matter.go:589`; server `internal/daemon/run.go:1000`;
  ha2fabric `cmd/ha2fabric/nodes.go:145`).
- **Koordinator zu C2:** `internal/controllerseam` bleibt top-level (chiptool muss importieren; B8 prüft die Form);
  `UpdateExistsFor`/`TransferOptionsFor` nicht in der Fassade (kein Host-Bedarf).
- **Fable B5** (`fact-w2-b5.md`): 0 high/medium, 9 low (L1 Listen-Append liest vor `writeMu`, L6 UpdateNOC-Emit unter
  `nocMu`, L7 Fenster-/PASE-Abbau hinter Host-Callbacks, L8 Rollback-Panic quittiert geschuldetes Ereignis, …) → Fix-
  Runde vor dem Release. by_design-Fakten für B9 in der Notiz (EnsureEntry-Gleichheit, Panic-Containment ≠ matter.js
  `Observable.ts:357-362`, ErrStartIncomplete braucht eigenen Read). Pin-Nachzug `Observable.ts:55,:70` (db021da0) → B9.
- **Host-Migration C2:** go-fabric-ui (`client.Hooks` 15, `HooksFor` 6, `.SoftwareUpdates()` 7, `softwareupdate.*` 7,
  `topology.Changes` 2), go-fabric-server (`client.Hooks` 2, `HooksFor` 11, `.SoftwareUpdates()` 6, `camera.Reports` 2,
  `softwareupdate.*` 1, `topology.Changes` 7).

### Angenommene Entscheidungen (Owner-Regel 2026-12-07: nur Kritisches fragen, alles dokumentieren)

Je Zeile: Frage — Wahl — Grund — Umkehrkosten.

- **A1 (C2)** `internal/controllerseam` top-level statt unter `controller/internal` — chiptool muss importieren; B8 prüft die Form — Umkehr: Paketumzug, nur intern.
- **A2 (C2)** `UpdateExistsFor`/`TransferOptionsFor` nicht in der `controller.SoftwareUpdates`-Fassade — kein Host-Bedarf, kleinere Oberfläche — Umkehr: additive Methode, kein Bruch.
- **A3 (C3, Fable M1)** Pflicht-Ports ab `Start` fest: `Attach…` liefert `ErrRequiredPortFixed`, Attach-Methoden geben `error` zurück — Anwendung von C-O9 auf die Bridge; ein Detach war fail-open (PASE behielt Administer) — Umkehr: Bruch der Attach-Signaturen.
- **A4 (C3, Fable L1)** Close-Beobachter im `establishMu`-Fall (nur `sessionseam.OpenAt`) bleiben dort, Doc nennt es — ein Verschieben kehrt Beleger-Close → Supersession um — Umkehr: intern.
- **A5 (C3, Fable L7)** `bridgetest.AttachRequiredPorts` → `AttachRequiredPortsUnenforcedACL` — der Name zeigt die abgeschaltete ACL — Umkehr: Umbenennung (neu in diesem Release, kein veröffentlichter Name).
- **A6 (Floors)** cover-floor `examples/host-view` 35→33 (B5, degradierter Start-Zweig ungetestet), `bridge/bridgetest` 92→89 (C3, Lookup-Closures nur mit lebender Session) — Begründung je `why` in `floors.go` — Fix-Runde prüft Tests statt Senkung.
- **A7 (C1/C2-Fix M1)** Controller schließt nach Adressmigration die Subscriptions des Peers (Mirror `PeerAddressMonitor.ts:243-246`), obwohl Go-seitig nichts an der Adresse hängt — der Grund liegt auf der Geräteseite (Reports an die gehaltene Adresse) — Umkehr: intern.
- **A8 (C3-Rest)** `CloseFabric`/`CloseFabricExcept` werden Pflichtmethoden von `bridge.SessionRegistry` — ohne sie blieben die Sessions einer entfernten Fabric offen (fail-open); Verschärfung, keine Lockerung — Umkehr: Interface-Bruch für Host-Registries.
- **A9 (Fable C1/C2 L8)** Nach `Close` des Update-Managers geben `AddUpdateConsent`/`RemoveConsent`/`ForceUpdate` einen Fehler zurück statt still Erfolg — sichtbares Scheitern statt verlorener Zustimmung; die Zustellung bereits eingereihter Ereignisse nach `Close` bleibt wie dokumentiert — Umkehr: Fehlerrückgabe entfernen.
- **A10 (A9-Umfang)** Auch `QueryUpdates` und `CheckForUpdates` scheitern nach `Close`; `HasConsent`, `QueuedUpdates`, `Observe` (nur lesend) nicht — ein Check nach `Close` startete Netzarbeit und Image-Purges, die niemand mehr wartet — Umkehr: Fehlerrückgabe entfernen.
- **A11 (A9-Sentinel)** Kein neues `ErrControllerClosed`: der vorhandene Closed-Fehler des Controllers (wrappt `ErrConfiguration`), wie `Pair`/`Discover` nach `Close` — ein Closed-Fehler für alle Controller-Methoden — Umkehr: additiver Sentinel.
- **A12 (A9)** `SoftwareUpdates.RemoveConsent` gibt `error` zurück — sonst kann es das Scheitern nicht melden; Fassade ist neu in diesem Release, kein veröffentlichter Bruch — Umkehr: Signatur.
- **A13 (A8)** Nil-Registry bleibt in `EmitFabricRemovedContext`/`CloseFabricSessionsExcept` ein No-op — ohne Registry gibt es keine Session; nach `Start` ist sie fest (A3) — Umkehr: intern.
- **A14 (C3 L5)** Ein `Reassemble` mit Groups-Server ohne GroupMessaging scheitert mit `ErrGroupMessagingMissing` und behält die servierte Topologie — gleiches Verhalten wie `Start`, sichtbar statt still — Umkehr: zurück zum Log.
- **A15 (A8)** `BD-Matter-SessionClosed-HostCall` aus `by_design.md` entfernt — Retire-Bedingung (Manager nimmt mehrere Beobachter, C3) erfüllt.

### Angenommene Entscheidungen PR 2 (W4 B6 Server-Vertrag)

Volle Begründungen im B6-Bericht; Fable-Gegenlesung `fact-w4-b6.md` (2, 3, 13, #116, Abweichungen).

- **A16** `ClusterDescription.ID` ersetzt `MatterClusterID` — ein Wert für den Dispatcher — gering.
- **A17** Beschreibung zur Laufzeit aus `specserver.Elements` statt `clustergen`-generiert (weicht von [D] ab) — eine Quelle, kein zweiter Generatorpfad — mittel. *Fable urteilt.*
- **A18** Listen der Beschreibung autoritativ: nicht gelistet → UNSUPPORTED_ATTRIBUTE ohne Server-Read (Verschärfung) — gering. *Fable urteilt.*
- **A19** Privileg-Maps nur als Anhebung `max(Schema, Map)`; Timed-Kommandos als Vereinigung mit `schema.IsTimedInvoke` — keine Lockerung möglich — gering.
- **A20** `ReadAccess` als func-Feld der Beschreibung (Prüfung zur Anfragezeit) — gering.
- **A21** Notifier, `EventReceiver`, `ClusterDataVersion` bleiben benannte Interfaces (Fehlen scheitert sichtbar; E21-Ausnahme) — gering.
- **A22** `contract.ServerBase` (UNSUPPORTED_WRITE/UNSUPPORTED_COMMAND) wie [D] — gering.
- **A23** Lifecycle `MatterStart`/`MatterClose` statt `Start`/`Close` (weicht von [D] ab) — ein Host-eigenes `Close(ctx) error` würde sonst ungewollt gerufen — gering. *Fable urteilt.*
- **A24** `internal/serverlife.Life` als servereigener Kontext der #14-Server — gering.
- **A25** Lifecycle-Fehler: bei `Stop` in `ErrStopIncomplete`, bei Reassembly Warn-Log `matter.bridge.server_lifecycle_failed` — gering.
- **A26** `FabricScopedReader` geht in `MatterRead(ctx)` auf (B-O2); List-Append-Vertrauen über `ClusterDescription.FilteredRead` (sonst still gelockert) — mittel.
- **A27** `(nil,false)` auf fabric-scoped Attribut → FAILURE für jeden Server — *Fable urteilt gegen matter.js/chip.*
- **A28** Geschwister-/Conformance-Reads über `specserver.LocalRead` als lokaler Akteur — gering.
- **A29** `device.New(ctx)`: ctx reist über `defaultBuild.ctx` zu den Factories — kein Umbau aller Factory-Signaturen — gering.
- **A30** `Fire*` → `error`, `switch.ErrEventNotServed`; Position wird trotzdem angewendet — gering.
- **A31** Scenes (#116) laden in `MatterStart`, Read ohne Store-I/O; nach gescheitertem Start scheitert der Read bis zum nächsten Start — gering.
- **A32** BLE-ctx nur für `contract.BLEConnection` und btp-accept; `controller/ble.Connection` unverändert — gering.
- **A33** `quiescecheck` prüft `MatterClose` (WithoutCancel als Auslöser verworfen: 15 Fehltreffer) — gering.
- **Angehalten:** #116 TimeSynchronization (LocalTime-Read mit Buchführung wie chip `GetLocalTime`) → Fable-Verdikt.
- **Fable B6** (`fact-w4-b6.md`): 0 high/medium, 4 low; A17, A18, A23, A27 bestätigt (A27/A18 = Verhalten von matter.js und chip).
- **A34 (Fable L1)** Gelistetes, nicht fabric-scoped Attribut mit `(nil,false)` → FAILURE statt UNSUPPORTED_ATTRIBUTE — wie chip (`Engine.cpp:184`) und matter.js — gering.
- **A35 (Fable L2)** `quiescecheck` deckt auch Wrapper, die `contract.Lifecycle` per benanntem Feld verlieren — gering.
- **A36 (Fable L3)** `MatterDescribe` der `cluster/core`-Server baut die Beschreibung einmal — gering.
- **A37 (#116 TimeSync, Fable-Verdikt)** LocalTime-Read rechnet nur aus dem Speicher; Laden in `MatterStart`; Kürzen, Speichern und Events durch einen Timer unter dem servereigenen Context, gestellt in `MatterStart` und nach `SetTimeZone`/`SetDSTOffset`/`SetUTCTime` — Abweichung von chip nur im Zeitpunkt (früher, nie später), Satz in `BD-chip-TimeSynchronization-Features` — mittel.
- **Nach B9:** L4 (Timed-Beleg `contract/description.go:98-99` at db021da0 auf den Pin heben); Nebenbefund View-vor-Existenz (`AttributeReadResponse.ts:249-252`, `Engine.cpp:159`) gegen das Register prüfen.
- **A38 (B6-Nachtrag, Implementierer)** A34: Wildcard-Reads überspringen weiter jeden Nicht-Erfolg *außer* dem neuen FAILURE-Fall (Fable prüft Wildcard); `fabricScopedReadFailed` unverändert. A35: Wrapper-Regel modulweit, die 21 gefundenen Server leiten `MatterStart`/`MatterClose` weiter (Quieter-Timer liefen vorher nach dem Ausbau weiter). A37: Timer wartet höchstens 24 h; ein überholter Übergang wird sofort und einmal abgerechnet (`settledAt`); Ereignisse der Startabrechnung gehen vor dem Emitter verloren (Fable prüft).
- **Fable B6-Nachlese:** 1 medium (N2: Startabrechnung-Ereignisse — by_design-Satz unbelegt, Bridge setzt Emitter vor `MatterStart`), lows N1b, Wildcard, N4a–c → Fix-Worktree `bc-w4-fix`.
- **A39 (Wildcard)** Nicht-konkreter Pfad (auch konkreter Endpoint + Wildcard-Attribut) überspringt Nicht-Erfolg wie matter.js (`AttributeReadResponse.ts:420-425`); chip kodiert den Status (`Engine.cpp:490-498`) — matter.js ist Maßstab — gering.
- **W4 auf wave-bc2 grün** (0c699ad5a: ci, ci-net, race, surface).
- **A40 (A39 präzisiert, Implementierer)** `readAt` bleibt; die Leitung überspringt schon wie matter.js (`im/read_expansion.go:248`, `!isConcreteAttributePath`; Reports `bridge/subscribe.go:1067`). FAILURE erreicht nur die Host-API `node.Node.ReadCluster` (dokumentiert). by_design `BD-chip-WildcardReadSkipsFailedAttribute` (Fable liest) — Umkehr: eine Zeile.
- **N2 belegt:** `bridge/timesync_start_events_test.go` — Startabrechnung emittiert (Emitter vor `MatterStart`); by_design-Satz berichtigt, alter Satz „no DSTTableEmpty at startup" gestrichen.
- **A41 (TimeSync, Beobachtung des Implementierers)** `MatterHeldFabrics`/`MatterDropFabric` laden bei Bedarf, damit ein Drop vor dem ersten Start die TTS der entfernten Fabric entfernt — gering.
- **Fable Nachlese 2:** A39/A40 halten (Leitung überspringt über `im.AttributeExpansion`); zwei Textkorrekturen (Wildcard-Absatz um laufende Berichte ergänzt; „no DSTTableEmpty at startup" mit neuem Grund zurück).
- **A42 (entschieden nach Fable, `fact-w4-b6.md` §A42)** TimeSync folgt chip: beim Start des Servers (einmal je `MatterStart`/`runLocked`) mit Feature TZ und nach dem Laden leerer DST-Liste (nichts gespeichert, `[]`, Store-Fehler, nicht dekodierbar, verworfen) → DSTTableEmpty, unabhängig von UTC, ohne Attributbericht (chip `TimeSynchronizationCluster.cpp:348-351`, `:824-830`; `TimeSyncDataProvider.cpp:182-214`; chip speichert nie eine leere Liste) — matter.js hat keine Serverlogik — gering.
- **W4 abgeschlossen** (bc2e91b83: ci, ci-net, race, surface grün).
- **B7-Zwischenstand (Implementierer, angenommen):** lokaler Akteur explizit `AuthModeInternal`/`InternalSubject()`, fehlender Stempel = geschlossen (Folge: Host-`MatterRead` auf fabric-scoped Attribut ohne `InternalSubject` sieht die eingeschränkte Sicht — CHANGELOG-Migration); IM-Gates lehnen `Internal` ab; `Timed`/`LargeMessage` immer bekannt; Timed-Write im Endpoint-Dispatcher nur für Peers; `LocalNodeID` immer verglichen; Gruppen-Handler mit Nicht-Gruppen-Subjekt → `UnsupportedAccess`; `MaxPayload` setzt `client/interaction` aus der Session; List-Append lokal liest die ganze Liste; Bridge-Interna tragen das Subjekt bis zur im-Grenze im ctx. ADR-0032-[U]: Stelle ist Context Z. 47 (`im.WithLargeMessageSession`).
- **A43 (A42, Implementierer)** Nicht ladbarer gespeicherter DST-Wert bleibt gespeichert (chip löscht `:827`) — beobachtbar gleich, Start ohne Schreibzugriff — Umkehr: `save([])` im Startzweig. Startereignis bei jedem `started` false→true (auch nach `MatterClose`); vor den Ereignissen des ersten Kommandos. In by_design vermerkt.

### Angenommene Entscheidungen W5 B7 (IM-Subject, Endstand `bc-w5-b7` fd375f0b6; Fable-Lesung `fact-w5-b7.md` offen)

- **A44 (lokaler Akteur)** Optionen: implizit voll / explizit `AuthModeInternal`. Wahl: explizit `contract.InternalSubject()`; fehlender Stempel = eingeschränkte Sicht (fail-closed, eine Lesart). Migration im CHANGELOG (`contract.WithSubject(ctx, contract.InternalSubject())` bzw. `d.Read(ctx, contract.InternalSubject(), path)`). Umkehr: hoch, Hosts haben migriert.
- **A45 (Internal an IM-Gates)** abgewiesen — ein Netzweg läuft nie als der Knoten selbst. Umkehr: gering.
- **A46 (Timed/LargeMessage)** stets angegeben; Endpoint-Timed-Write-Check nur für Peers — vorher ließ ein unbekannter Zustand Large-Message-Befehle durch. Umkehr: mittel.
- **A47 (LocalNodeID)** immer verglichen, kein ungestempelter Pfad mehr. Umkehr: gering.
- **A48 (Gruppen-Handler, Nicht-Gruppen-Subjekt)** entschieden nach Fable (`fact-w5-b7.md` §4, L4): SUCCESS ohne Verarbeitung wie Basis und chip (`CommandHandlerImpl.cpp:696-738`), der Status geht nie aufs Kabel; nur die Kommentare in `im/group.go` werden korrigiert. Umkehr: gering.
- **A49 (MaxPayload)** aus `client/interaction` `requestSubject` (`server.go:220`); Helfer `im.WithMaxPayloadSize` entfällt (Zitat `MessageExchange.ts:465-469` bleibt in `bridge/ota_provider_link.go`, `bridge/reply.go`). Umkehr: gering.
- **A50 (lokaler List-Append)** liest die ganze Liste. Umkehr: gering.
- **A51 (Bridge-Interna)** tragen den Subject im ctx, an der im-Grenze explizit übergeben. Umkehr: mittel.
- **A52 (Capabilities)** `im.Dispatcher` bettet die Pflicht-Capabilities ein, Deny-all-Fallback entfernt; `AuthorizingWriter`/`Invoker` für Unicast optional (Wildcard-Write scheitert ohne sie sichtbar fail-closed), über `im.GroupDispatcher` Pflicht — Gruppennachricht an Dispatcher ohne Gruppenfähigkeit ist ein Compile-Fehler. Umkehr: gering (Embed).
- **A53 (Testhilfe)** `paritytest.Dispatcher`/`DispatcherCapabilities` in `internal/paritytest` statt neuem internem Paket (keine README-/docscheck-Erweiterung). Umkehr: gering.
- **A54 (Snapshots)** citecheck Off-Pin 3192 → 3184 (entfernte Kontext-Stempel); reachability 20 bleibt, zwei Interfaces durch echten Test erreicht. ADR 0032 [U] Z. 46/163 zeigen auf `contract.Subject.LargeMessage`.
- Konsumenten (loom @62595cf9: 6 Testtreffer — `CheckACL`, `Dispatcher().Read`, `im.FabricFilterFromContext`, `im.WithFabricFilter`; go-ha2fabric @6bc53a0, go-fabric-ui @316c50c, go-fabric-server @8a76538: 0).
- **W5 integriert** 73fbfbbb5 (ci/ci-net/surface grün). Fable B7: kein high, M1 (Null-Subject sieht beim direkten Server-Read alle Fabrics — zentrale Filter-Methode + Test je Kern-Server), L1–L7; Fix im B7-Worktree, by_design `BD-Matter-MissingSubjectIsNoOne` (matter.js: fehlendes Subjekt = lokaler Akteur, hier: niemand, wie chip).
- **A55 (Fable-Nachlese B7 N1)** `SessionSubjectResolver` wird Pflicht-Port (`Start` → Fehler, der `ErrPortMissing` wrappt; `bridgetest` verdrahtet ihn) — Optionen: Pflicht / Fallback auf alten ACE-Abgleich mit leerer Subject-Liste / nur Doku. Grund: seit L2 weist eine Bridge ohne ihn jede CASE-Anfrage still ab; ein expliziter Pflicht-Port macht das zur Start-Fehlermeldung statt zum Laufzeit-Rätsel, fail-closed. Umkehr: gering.

### Angenommene Entscheidungen W6 C5 (Anwendungscluster, `bc-w6-c5` b821f52b3)

- **A56 (C5 Schritt 2 Host-Setter → `Patch`)** in C5 blockiert, weil `specserver.AttributeSetter` in `cluster/core` und `node` implementiert ist. Wahl: geht in **W7 C6** (`cluster/core` und `node.Config` sind dort ohnehin offen) — Form nach C5-Bericht: `AttributeSetter{SetAttributes(Patch)}`, `Server.SetAttributes(Patch)`/`SetAttributesFrom(origin, Patch)` wie `Tx`, modulinterner Map-Adapter, media/camera-Setter auf dieselbe Form. Keine Übergangsschnittstelle (zweite Form). Umkehr: gering.
- **A57 (Restformen `FeatureMap/Features uint32`)** closure, cover (`ServedFeatureMap`, `ServedLiftTiltFeatureMap`), thermo, appliance, levelcontrol `PortConfig`, alarmbase, `surface.AheadSet` → typisierte Features in **W7 C5b** parallel zu C6 (disjunkte Pfade). Grund: ein Vokabular statt zwei. Umkehr: mittel.
- **A58 (C5-Einzelentscheidungen, angenommen)** Konstruktoren nur in angefassten Paketen umbenannt (`New<Cluster>(…Config)`), ctx-first- und Varianten-Konstruktoren bleiben; opstate `NewOperationalState`/`NewRvcOperationalState`/`NewOvenCavityOperationalState`; Auswahl als eigene typisierte Felder `Features/Attributes/Commands/Events` statt eingebetteter `Selection` mit `uint32`; nicht bediente optionale IDs ignoriert (opstate: fremde Command-IDs → ErrCommandNotAllowed); `opstate.Command`-Bitset bleibt für den Handler; levelcontrol versiegelt `HeldConfig | PortConfig`; measurement nil-Source erlaubt, `PowerSupply` versiegelt; valve `valvedef.Feature`; pump übernimmt die AUTO-Regel (`ErrAutoLimits` fällt). Materialiser, deren Server ablehnt, hängen nichts ein statt zu paniken. Keine Böden gesenkt (Tests ergänzt). Umkehr: gering bis mittel.
- **Offen (Fable):** PowerTopology antwortet auf Schreiben der FeatureMap mit UnsupportedAttribute statt UNSUPPORTED_WRITE (gemessen, nicht geändert) — Verdikt mit der Lesung von C4.
- Konsumenten C5: loom @62595cf9 2 Treffer `thermo.NewThermostatServer` → `thermo.NewThermostat(cfg)`; go-ha2fabric, go-fabric-ui, go-fabric-server 0.
- **A59 (B7 N1–N4, angenommen)** Start prüft den Resolver per Typ + `SubjectResolutionWired()` (wie `FabricResolutionWired`); ohne Lookup nur `ErrSessionLookupMissing`. **Floor `bridge/bridgetest` 89 → 88** (Resolver-Closure nur über ein Datagramm einer lebenden Sitzung erreichbar) — gehört in die Fix-Runde zu A6: Test statt Floor. Log-Schlüssel `…served_request_without_case_subject`. Konsument: loom `tests/scenario/scenario_harness_test.go:266` braucht `SubjectFor` (Migration in der Welle).
- **A60 (Rest-Lücke aus B7)** Schreib-/Befehlsseiten lesen `subject.Fabric` roh (`cluster/core` binding:417, access_control:959, access_control_auxiliary:289, messages:301; `cluster/camera/requestor.go:626`; `cluster/thermo/atomic.go:261`): ein von Hand gebauter `AuthModeNone`-Subject mit Fabric würde dort als dieses Fabric gelten (nur direkter Host-Aufruf, Dispatcher lässt ihn nicht durch). Wahl: in **W7 C6** (core) bzw. **C5b** (camera, thermo) auf eine zentrale `Subject`-Methode umstellen. Umkehr: gering.
- **Owner (Wizard 2026-12-07, B7 N3):** Nicht-PASE-Sitzung mit NodeID 0 → Null-Subjekt bleibt (strenger als matter.js, Sicherheitspfad), by_design `BD-Matter-NonPASEZeroNodeIsNoOne`.
- **Flake:** `cluster/camera` `TestProviderEvictWithoutEnd` (`provider_evict_test.go:496`, „at the session bound“) unter `make race`-Last; einzeln 3× und `-count=5 -race` grün — in die Fix-Runde (Flakes).

### Angenommene Entscheidungen W6 C4 (Fassaden-Notausgang, `bc-w6-c4` cd2b32884)

- **A61 (Form der Fail-Safe-Operationen)** konkretes Handle `*core.FailSafeControl` (entsteht nur über die Rolle `core.FailSafeContext`: `BindFailSafe`, `FailSafeStarting`, `FailSafeCommit`, `FailSafeExpired`) statt versiegeltem Interface — fremde Server können eine eigene Rolle spielen, Tests feste Ports nachbilden. Umkehr: mittel.
- **A62 (Bridge-Setter → Port)** die fünf Setter werden ein Port `contract.CommissioningSessions`, einmal angehängt (derselbe erneut No-op, anderer → `ErrCommissioningSessionsAttached`); `wireCommissioned` entfällt. Umkehr: mittel.
- **A63 (Rolle Pflicht)** GC- und OpCreds-Konstruktor ohne Rolle/Control scheitern (vorher OpCreds: FailsafeRequired zur Laufzeit) — fail-closed früher erzwungen. Kein Post-Arm-Hook mehr: die Arbeit eines frischen Arms läuft in `FailSafeStarting` (Produktion schon so; Abgleich mit matter.js `#armFailSafe` ungeprüft → Fable). Umkehr: gering.
- **A64 (OpCreds-Callbacks → Abos)** `OnFabricLeaving`, `OnFabricChanged`, `OnAdminEntryInstalled` mit Panic-Containment über `observe`. Umkehr: gering.
- **A65 (Testpaket)** `internal/failsafetest` (Floor 96, archcheck-Schicht, README „test support“) statt `paritytest` wegen Paketzyklus. Umkehr: gering.
- **A66 (Rest für C6)** weiter ersetzende Setter: AdministratorCommissioning `SetController`/`SetIsFailSafeArmed`/`SetFabricCounter`, CommissioningWindow `SetFailSafeExpirer`/`SetFailSafeChecker`; weiter exportiert: OpCreds `PrepareFreshFailSafe`, `CommitFailSafe`, `OnFailSafeExpiry`, `ClearPendingState` → **W7 C6**. `Node.Root`-Doku beschränkt die Garantie bis dahin auf GC/OpCreds.
- citecheck Off-Pin 3184 → 3182 (doppelte Zitierung entfernt). Konsumenten C4: 0 Treffer in allen vier (loom @62595cf9, go-ha2fabric @6bc53a0, go-fabric-ui @316c50c, go-fabric-server @8a76538).
- **Fable W6 (`fact-w6-c4.md`):** kein high/medium. C4-Verhalten und -Reihenfolge unverändert, A55 geschlossen. T1/T2 (by_design-Pfad und chip-Beleg) sofort behoben. **A67 Zuordnung der lows:** R1 (Port-Vergleich panikt bei nicht vergleichbarem Typ), R3 (Panic in der Rolle überspringt PASE-Close), H1–H4 (Rest-Umgehungen: OpCreds-Exporte, `AttachCommissioningWindow` nach Start nicht fest, exportiertes `GeneralCommissioning.Close`, `Node.Root`-Doku), K1, Z1–Z3 → **W7 C6**; R2 (Teil-Attach mehrerer GC-Server gegen Doku) → C6; P1 (direkter Global-Write am Server → `UnsupportedAttribute`, generisch `specserver.ValidateWrite`; auf dem Draht korrekt UNSUPPORTED_WRITE) → **W7 C5b**. Ordnungsdifferenz Arm-Start vor Urteil (seit Basis, ohne sichtbare Wirkung) → B9/C8 by_design-Kandidat prüfen.
- Integrationsfehler nach W6: B7-Test baute GC ohne Pflicht-Rolle (C4) — auf `failsafetest.GeneralCommissioning` umgestellt.
- **W5 + W6 abgeschlossen (ea6e15a74):** make ci, ci-net, surface grün. W7 C6 ∥ C5b gestartet auf ea6e15a74.

### Angenommene Entscheidungen W7 C5b (typisierte Features, `bc-w7-c5b` 153c65fd4)

- **A68 (C5b, angenommen)** `surface.Ahead.Features` bleibt `uint32` (clusterübergreifend wie `Selection.Features`; Attributes/Commands/Events typisiert); closure/cover `FeatureMap` → `Features`, `Served*Features`, `DerivedFeatures`, `ErrFeatures`; Feature-Aliaskonstanten entfernt (Bits aus `cluster/spec/<x>`); alarmbase drei Configs (`New<Server>(<Server>Config)`); levelcontrol `PortConfig` `Features`+`NoFeatures`, FQ jetzt `ErrFeatures` statt still verworfen (Fable-Blick gegen `BD-Matter-LevelControl-NoFrequency`); Occupancy löst die Auswahl im Konstruktor auf; A60 camera/thermo verlangen `IsPeer()` und lesen über `FabricView`; P1 `ValidateWrite` → UNSUPPORTED_WRITE für Globals; Floor alarmbase 94 → 97 (Ratchet). Media/camera-Setter → C6 (A56). Folgepatch für sieben Testdateien in C6-Pfaden (`scratchpad/c5b-c6-paths.patch`) wird bei der Integration angewendet. Umkehr: gering bis mittel.
- Konsumenten C5b: loom @62595cf9 Tests (`thermo.ThermostatFeature*`, `fabriccover.ServedFeatureMap`/`ServedLiftTiltFeatureMap`); übrige drei 0.

### Angenommene Entscheidungen W7 C6 (`cluster/core` und `node.Config`, `bc-w7-c6` ba9469b85)

- **A69 (A56 umgesetzt)** `specserver.AttributeSetter{SetAttributes(Patch)}`, `Server.SetAttributes(Patch)`/`SetAttributesFrom(origin, Patch)` wie `Tx`; Map-Patch nur modulintern (`internal/specbase.Values`); nil-Patch = Programmierfehler wie bei `Tx`; media `stateful.SetState` und camera `SetPanMin…SetZoomMax` entfallen ersatzlos (dieselben Prüfungen über `SetAttributes(Patch)`). Umkehr: gering.
- **A70 (core-Konstruktoren)** `<Cluster>Config` je core-Server, `New<Cluster>(cfg) (*T, error)`; alle `SetLogger`/`SetClock`/`SetBootEpoch` entfallen; Spätbindung bleibt nur dokumentiert (Identify `SetHandler`, Binding `Persist`/`SetFabricSource`, GeneralDiagnostics-Quellen, DiagnosticLogs `SetUTCClock`, TimeSync `SetNTPServerAvailable`, Window `SetPaseVerifierInstaller`/`SetPaseSessionCloser`/`SetFabricCounter`). AdminComm: einmaliges `AttachWindowController` + Config (echte Aufbauzyklen); Window-Links als Konstruktor-Config; `BindingConfig` im Konstruktor; Scenes `ScenesStateConfig{Load, Save | Persist}`; `GeneralDiagnosticsConfig.Features` als Zeiger (nil = matter.js-Default DMTEST). Umkehr: gering bis mittel.
- **A71 (Fail-Safe-Rest)** `GeneralCommissioning.Close` und die OpCreds-Operationen hinter `FailSafeControl` (eine OpCreds je Control); `AttachCommissioningWindow` ab Start `ErrRequiredPortFixed`. Umkehr: mittel.
- **A72 (#137 Identify)** `IdentifyConfig{Type, Handler, Clock}`, Default None; Fassade reichte den Typ nicht durch → Lows-Agent (I2). Umkehr: gering.
- **A73 (#126 `node.Config`)** versiegelte Varianten `StorePath | StoreDB | StorePorts`, `AttestationFromFiles | AttestationMaterial | AttestationProvider`, `MDNSResponder | MDNSOff | MDNSAdvertiser` (`Config.Advertiser` entfällt), `TimeSynchronizationOff | TimeSynchronizationFeatures`; `Validate` weist Zeigervarianten und typed-nil ab. Umkehr: mittel, alle Hosts. Konsumenten: loom `daemon_matter.go:73,78,83,289,291,480,485`; go-ha2fabric `internal/config/node.go:51,71`; go-fabric-server `internal/daemon/run.go:928,950`; go-fabric-ui 0.
- **Fable W7 C6 (`fact-w7-c6.md`):** kein high/medium; Fail-Safe-Folge unverändert, nur über die Rolle; keine fail-open-Variante. **A74 lows** R1', N1/H2' (einmaliges `AttachCommissioningWindow`), A60-R (25 rohe Fabric-Lesestellen → Subject-Methode mit `ok` nur für Peers; PASE über AuthMode statt Fabric 0), I1, I2 (Identify-Typ durch die Fassade), N4, N5 → Lows-Agent `bc-w7-lows` (Basis efc9c4e1f) parallel zu B8.
- **W7 integriert (efc9c4e1f + Beispiel-Fix):** C5b-Folgepatch per 3-Wege-Merge; `examples/ble-wifi-light` Test auf `node.MDNSOff{}`. ci (bis auf `ble-wifi-light-check`, danach einzeln grün), ci-net, surface grün. W8 B8 gestartet auf efc9c4e1f.

### Angenommene Entscheidungen W8 B8 und W7-lows

- **A75 (B8, angenommen)** Resolver (Form R) panikt bei fremdem Typ statt `(T, bool)` (Build-Defekt; `ok` entfällt laut Brief); Form-V-Assertion als Paketvariable mit `nolint` (wie `vocabseam`), Tests im Installer-Paket rufen die benannte Funktion; `facadeseam.OwnFabricState` Form V; `controllerseam`/`updateseam` schon Form V, bleiben (A1); `nodeseam.UseOTAHarness` existiert nicht mehr (C1). Floor surfacetest 94 → 100 (Ratchet). Umkehr: gering.
- **Owner (Wizard 2026-12-07, B8):** die Stored-Reihenfolge „gespeichert, dann eigene Kopie, dann Hörer“ wird **öffentlich** (z. B. `Tx.SetAttributesKept(origin, patch, keep)` unter dem Lock), `internal/specseam` entfällt — kehrt die frühere Festlegung (Paketdoku `internal/specseam`, „decision 682“: keine Store-Callback-Affordance am öffentlichen Server) um. Grund: ein Server eines Dritten mit eigener Kopie hat denselben Bedarf, sonst Zwei-Klassen-API. B8 hat gemessen, dass `Tx` die Reihenfolge bei offenem Controller-Write nicht hält (`cluster/specserver/tx_stored_order_test.go`). → Folgeeinheit **W8b**.
- **A77 (W8b, angenommen)** Form der Owner-Entscheidung: **beide** `Server.SetAttributesKept(origin, patch, keep)` und `Tx.SetAttributesKept(origin, patch, keep)` (Optionen: nur Server; nur Tx; beide). Grund: dieselbe Familie wie `SetAttributesFrom`/`Tx.SetAttributes` (Origin + Patch), ein Einzel-Set braucht keinen Tx-Dreischritt, ein Tx-Nutzer mit Kopie hätte ohne die Tx-Form kein Mittel; beide halten die Reihenfolge im offenen Write-Fenster gemessen (`kept_window_test.go`, Mutation „keep nach Unlock“ rot). `keep` läuft auch bei erneutem Urteil genau einmal (`kept_order_test.go`). `internal/specseam` gelöscht; Testdateien `specseam_*` → `kept_*`, Helfer `…W2B6` → `…ForTests`. Die zwei einbettenden Wrapper mit eigenem `SetAttributesFrom` (`thermo.ThermostatUIServer`: KeypadLockout-Save, `measurement.HeldBooleanState`: StateChange) überschreiben auch `SetAttributesKept` — der Wächter `TestThermostatUIEveryStorePathSavesKeypadLockout` hat die Lücke gemeldet. Befund, nicht behoben (B4-Bestand): `Begin()`/`Tx` ist über die Einbettung an beiden Wrappern erreichbar und umgeht Save bzw. Event; der Wächter prüft nur `Set…`/`MatterWrite…`. Umkehr: gering vor 1.0 (eine Methode entfernen).
- **A78 (W8c, angenommen)** Lücke aus A77 (Tx/eingebettetes Feld umgehen KeypadLockout-Save und StateChange) geschlossen mit **`specserver.Config.AroundStore`** (öffentlich): eine Reaktion um jeden Speicherweg (`Set`, `SetAttributes`, `SetAttributesFrom`, `SetAttributesKept`, `Tx.SetAttributes`, `Tx.SetAttributesKept`, `MatterWrite`), einmal je Aufruf, mit `store`-Fortsetzung (höchstens einmal; ohne Aufruf = Ablehnung). Optionen: (a) Reaktion am Server — intern, öffentlich, nach dem Speichern oder um das Speichern; (b) Wrapper halten den Server im Feld statt eingebettet. Wahl: (a), öffentlich, *um* das Speichern. Gründe: Thermo braucht einen Save *vor* dem Speichern, der ablehnen kann (R2-P6-store-1563), und HeldBooleanState braucht die Serialisierung von Speichern und Event (R2-P6-conc-1462) — ein reiner Nach-dem-Speichern-Hook trägt beides nicht ohne Verhaltensänderung. Die Reaktion sitzt an der einzigen Engstelle, durch die jeder Speicherweg läuft (`setAttributesKept`, `MatterWrite`), also kann ein neuer Pfad sie nicht umgehen, auch nicht über das exportierte eingebettete Feld. (b) verschiebt die Lücke nur: jede neue Server-Fähigkeit (Lifecycle, Quiet, Endpoint …) müsste von Hand weitergereicht werden; diese Klasse ist schon passiert (A35). Öffentlich wie A77: ein fremder Wrapper hat denselben Bedarf. Die Wrapper überschreiben keine Store-Methode mehr; ihr Methodensatz ist durch Promotion unverändert (apidiff). Wächter: `TestAroundStoreRunsOnEveryStorePath` (specserver), `TestThermostatUIEveryStorePathSavesKeypadLockout`, `TestHeldBooleanStateEveryStorePathEmits` klassifizieren **jede** exportierte Methode von Wrapper und `Tx` (unklassifiziert = rot), Gegenprobe „Tx ohne Reaktion“ rot. Sonst kein Typ, der `*specserver.Server` einbettet und `SetAttributesFrom` überschreibt (`onoff.Server` hält ein Feld). Abweichung: ein Controller-Write von KeypadLockout mit dem gehaltenen Wert ruft jetzt auch den Settle (No-op, außer ein früherer Save schlug fehl — dann repariert er). Event unter Tx: beim Set, nicht beim Commit (wie vorher bei jedem Set). Der Verdict-Fall `thermo.ThermostatUIServer` in `endpoint/write_verdict_table_test.go` entfällt: der Typ deklariert kein `MatterWrite` mehr und nimmt das Urteil des `specserver.Server`-Falls. Umkehr: mittel vor 1.0 (Config-Feld entfernen, Overrides zurück).
- **A76 (W7-lows, angenommen)** `contract.Subject.AccessingFabric() (FabricIndex, bool)` (nur Peers), 25 Lesestellen umgestellt; `core.FailSafeArmedFor` nimmt den Subject (Bruch, 0 Konsumenten); `ArmFailSafe` ohne PASE-/CASE-Sitzung → UnsupportedAccess; `AttachCommissioningWindow` einmalig (`ErrCommissioningWindowAttached`, `ErrNilCommissioningWindow`, ab Start `ErrRequiredPortFixed`); Identify-Typ über `Initial.IdentifyType`, `endpoint.Spec.IdentifyType`, `node.Config.AggregatorIdentify{Type, Handler}`, gesetzt beim Topologie-Commit; threadbr importiert die Fail-Safe-Prüfung aus `cluster/core`. citecheck Off-Pin 3179 → 3178. Umkehr: gering.
- **Owner (Wizard 2026-12-07, nach Fable `fact-w7-lows.md` Teil 2):** PASE-Sitzung mit adoptiertem Fabric (nach AddNOC) gilt bei `ArmFailSafe` Regel (a) und `CSRRequest(IsForUpdateNOC)` als PASE — `subject.IsPASE()` statt `Fabric != 0`, wie matter.js (`GeneralCommissioningServer.ts:85`, `OperationalCredentialsServer.ts:128-130` at db91886c) und chip (`GeneralCommissioningCluster.cpp:424-425` at 6170af84). Geschützte Eigenschaft bleibt (CASE nimmt dem PASE-Commissioner den Fail-Safe nicht). Parity-Tests `cluster/core/adopted_pase_parity_matterjs_test.go`. Fable-lows N1' (einmaliges Attach, Rennen) und Z1 behoben. Integriert c0b284735.
- **782491cca grün** (ci, ci-net, surface).

### #713 und #714 ins Release (Owner, 2026-12-07: „Die beiden offenen issue sollen auch noch ins Release“)

- #713 (`contract`-Form des ACL-Eintrags für den AddNOC-Admin-Link) in `bc-713`, #714 (`transfer_progress`) in `bc-714`, beide ab 782491cca, parallel zu W8c. Paketierung (eigener PR nach R6 oder in PR 2) bei der Integration.
- **A79 (#714, Koordinator, angenommen)** Intervall 1 s fest auf der Uhr des Managers (unexportiert; Config-Feld später additiv); letzter Wert aus dem letzten `OnProgress`, falls dieser nicht immer `Length` erreicht aus `OnFinished` (Agent misst); später Fortschritt wird beim Manager verworfen, nichts nach applying/done/failed; Retry ohne Zähler, niedrigeres `Transferred` dokumentiert; by_design-Zitatfrage (`:1420-1438` vs `:2280-2309`) → Fable. Umkehr: gering.
- **A80 (#714, Implementierer, angenommen)** Manager hängt sich selbst an den Responder (`OnSessionStarted` → `OnProgress`/`OnFinished`, `controller/internal/updates/progress.go`), kein Port im Provider; Throttle verwirft bis zum nächsten Report (kein Timer), Endwert über `OnFinished` (gemessen: gleich letztem `OnProgress`, nicht immer `Length` — `BlockQueryWithSkip` zählt voll, `bdx/outbound.go:197-203`); emit unter `m.mu` (Ordnung gegen applying/failed), `progressEnded` je Eintrag, bei Retarget zurückgesetzt; Kind **nach `UpdateStatus`** angehängt (Wert 10), weil `UpdateStatus` seit v0.35.0 hinter `TransferStarted` liegt. `Length` ist für OTA praktisch nie nil (Blob-Größe). Integriert auf wave-bc2. Konsumenten: go-fabric-ui leitet `Kind.String()` weiter, braucht Felder für #108 und Doku `fabricui/controller.go:1089`; go-fabric-server loggt jedes Event auf Info (`controllerapi/ota.go:115-135`) → `transfer_progress` auf Debug (Migration in der Welle). Umkehr: gering. Fable liest die matter.js-Zeilen (Marker in `by_design.md`).

### Angenommene Entscheidungen W9 C7 (Alias-Sweep, `bc-w9-c7`)

Nummern `C7-n` statt `A8x`, weil #713 parallel auf `bc-713` läuft. Je Zeile: Frage — Optionen — Wahl — Grund — Umkehrkosten.

- **C7-1 (Grenzfälle nach C-O3)** Welche der Grenzfälle aus Schritt 2 fallen? — (a) alle außerhalb `node`, `controller`, `device`, `controller/client`; (b) einzelne behalten. — (a): `softwareupdate.Peer/Status/ConsentState/QueryImageRequest`, `commissioner.TrustInfo`, `ble.CommissionedIdentity`, `binding.Entry`, `surface.Level`, `specjson.Field/Encodable`, `sigma.SessionParameters`, `otbr.LeaderData` fallen; `device` (3), `controller/client` (29), `controller.PairingStep/PairingPhase` bleiben. — C-O3 wörtlich; eine Regel ohne Ausnahme ist prüfbar. — Umkehr: Alias wieder anlegen (additiv) plus `aliases.except`-Eintrag.
- **C7-2 (`cluster/spec/channel/entry_aliases.go`)** Geprüft: **nicht generiert** (kein `Code generated`-Kopf, `script/clustergen` schreibt die Datei nicht), zwei paketinterne Alt-Namen „kept for code written against an earlier generation". — entfernen; behalten. — entfernt: Alt-Namen vor 1.0 ohne Fenster (Owner 2026-12-04), 0 Treffer in den vier Konsumenten. — Umkehr: zwei Alias-Zeilen.
- **C7-3 (`endpointtest.FakeStore` → welches `memstore`)** Der Brief nennt `memstore.Store`; es gibt `endpoint/memstore` und `store/memstore`. — `endpoint/memstore.Store` (der Typ, den der Wrapper hielt; `store/memstore` implementiert `endpoint.Store` nicht). Die zwei Tests des Fakes (`TestFakeStoreErase`, `TestFakeStoreNumbersAsThePortRequires`) ziehen als `TestEraseEndpointsDropsEveryRow`/`TestNumbersAsThePortRequires` nach `endpoint/memstore/port_numbering_test.go`. — Umkehr: Wrapper zurück.
- **C7-4 (Seams mit Alias oder als Ausnahme?)** `Node.Bridge`, `Node.Root()`-Felder, `Node.Peers`, `Node.Bindings`, `Controller.Commissioner/Fabric/Peers/BDX/Groups` nennen Seam-Typen. — (a) Alias auch für Seams; (b) Ausnahmeliste „advanced seam" in `layers.json`. — (a), `facade_signatures.except` ist leer. — Präzedenz im Baum (`advanced-seams.md`: „Lower-layer types on Node (seams) … under names the facade owns", `node.SessionManager`, `node.BDXResponder`, `node.<X>Server`); eine Regel ohne Ausnahmen bleibt prüfbar, und der Alias-Name macht den Seam in `go doc ./node` sichtbar. — Umkehr: Alias entfernen (Bruch) plus Ausnahme.
- **C7-5 (Vokabular der Fassaden-Signatur)** Welche Pakete darf eine `node`/`controller`-Signatur nennen? — `node/...`, `controller`, `controller/client`, `device/...`, `contract`, `datatype`, `cluster/spec/...`; Standardbibliothek ungeprüft. — ADR 0025 „Decision" zählt node, device, contract, die generierten Cluster-Pakete und controller zur Fassade, C-O3 controller/client; `datatype` ist das Vokabular von `contract` (A2). `cluster/spec/...` schließt die Basis `cluster/spec` ein (heute von keiner Signatur genannt). — Umkehr: Liste in `layers.json`.
- **C7-6 (Felder und Methoden fremder Deklaration)** `node.TimeSynchronizationFeatures` ist ein definierter Typ über `core.TimeSynchronizationConfig` (Felder `Clock`, `NTPClient`, `PeerReader`, `Store`), `node.EndpointState` bettet `endpoint.Persistence` ein (`LoadScenes(…, endpoint.SourceKey)`). — (a) nicht prüfen, was ein anderes Paket deklariert (wie das Ziel eines Alias); (b) eigene Struct/Interface in `node`. — (a): die Signatur gehört dem deklarierenden Paket; (b) wäre eine zweite Form desselben Configs (A73) und gehört nicht in einen Alias-Sweep. — Umkehr: Walker-Bedingung entfernen, dann (b).
- **C7-7 (Konstanten der Fassade)** `node.OTAConsent*` und `controller.Pairing{Started,Succeeded,Failed,Skipped}` hatten den Typ der tieferen Schicht. — explizit mit dem Fassaden-Alias getypt (`OTAConsentState`, `PairingPhase`). — derselbe Typ, nun unter dem eigenen Namen; der Guard sieht den Alias. — Umkehr: Typ streichen.
- **C7-8 (Reichweite der Ersetzung in `node`/`controller`)** Das Skript ersetzt jede Verwendung in den Nicht-Test-Dateien beider Pakete, nicht nur die exportierten Positionen. — konsistentes Vokabular im Paket; `_test.go` unberührt. — Umkehr: kosmetisch.
- **C7-9 (Zitate an entfallenden Aliasen)** — wörtlich an den Zieltyp verschoben: `handshake.PeerAddress` → Doku `exchange.PeerAddress` (`SessionManager.ts:888-894`, `CaseClient.ts:128`), `peer.ResumptionStore` → `handshake.ResumptionStore` (`PeerConnection.ts:681-685`, `Peer.ts:529-541`), `cluster.DataVersionTracker` → `contract.DataVersionTracker` (`Datasource.ts:763`, `:856-865`, `Entropy.ts:26-28`, `:862-864`); `sigma.SessionParameters`: der Drahtkommentar bleibt als freier Kommentar stehen; Duplikate entfallen (`softwareupdate.Status` = `core.OTAUpdateStatus`, `otbr.LeaderData` = `thread.LeaderData`, gleiche Zitate dort). Inhalt keines Zitats geändert. — Umkehr: gering.
- **C7-10 (Guard-Umfang)** Nur Typ-Aliase; Wert-Re-Exporte (`var Err… = pkg.Err…`, `const X = pkg.X`) bleiben ungeprüft. — (a) nur Typen (Brief); (b) auch Werte. — (a): Sentinel-Re-Exporte sind ADR 0025 Prinzip 7 („errors.Is") gewollt (`node.ErrScrubIncomplete`, `node.Metric…`); 52 Wert-Re-Exporte bleiben (40 in `node`/`controller`/`controller/client`), 12 außerhalb stehen im Bericht als Kandidaten (u. a. `client/discovery.TypeA…`, `bridge.ErrPayloadTooLarge`, `client/exchange.UnsecuredSessionID`, `controller/softwareupdate.SourceTest`, `ble/esphome.Err…`). — Umkehr: zweite Regel in `aliases`.

### Angenommene Entscheidungen W10 B9 + C8 (Abschluss PR 2, `bc-w10` ab a76c59c1f)

Je Zeile: Frage — Optionen — Wahl — Grund — Umkehrkosten.

- **A81 (ADR-Zuschnitt)** Wohin gehen die Amendments? — (a) je betroffenes ADR ein datierter Abschnitt „Amendment of 2026-12-07“, neue Entscheidungen in 0035/0036; (b) die alten Entscheidungstexte umschreiben. — (a), wie die Amendments von 0013 und 0033; der alte Text bleibt lesbar, 0036 trägt „Amends 0014, 0017“. — Grund: Geschichte bleibt nachvollziehbar, ADR 0026 verlangt Änderung „with the date and the reason“. — Umkehr: gering (Text).
- **A82 (0019/0021)** E19 in beide ADRs? — (a) nur 0019 (Requestor), 0021 unverändert; (b) beide. — (a): 0021 ist die Provider-Seite, E19 ändert sie nicht; das 0019-Amendment sagt das. — Umkehr: ein Satz.
- **A83 (0032)** B7 hat die [U]-Stellen von 0032 schon im Text auf `contract.Subject.LargeMessage` gezogen (A54). — (a) nichts; (b) kurzes Amendment „die Request-Fakten sind ein Subject“. — (b): der Leser von 0032 findet den Übergang zu 0036, `MaxPayload` und `im.WithMaxPayloadSize` (A49) stehen sonst nirgends in 0032. — Umkehr: Abschnitt streichen.
- **A84 (W8c `AroundStore` in 0033)** Gehört die Store-Reaktion in 0033? — (a) zweites Amendment von 0033 zusammen mit der B4-Tx („transaction and store reaction are public API“); (b) in 0035 (Seams); (c) in 0036 (Vertrag). — (a): beides ist Laufzeit-API von `cluster/specserver`, die 0033 schuf; 0035 nennt die Tx nur als vierte öffentliche Gruppe, 0036 berührt `specserver` nicht. — Umkehr: Abschnitt verschieben.
- **A85 (`BD-Matter-CaseInitiatorPeerCATs`)** caught up? — (a) zurückziehen; (b) Faktsatz + `[FABLE]`, Urteil Fable. — (b): `fact-w1-security.md` §5(c) misst CaseClient.ts am Pin, hat den Eintrag aber nicht gegengelesen; „caught up“ ist ein Referenzurteil. — Umkehr: Satz streichen.
- **A86 (E19 by_design)** Parität oder Abweichung? — (a) neuer Eintrag `BD-Matter-OTARequestor-ApplierRequired` (früh scheitern statt spät); (b) nur CHANGELOG. — (a): beobachtbarer Unterschied (wann der Fehler kommt), Zeilen aus `plan-pr-c.md` §1.3. — Umkehr: Eintrag streichen.
- **A87 (Arm-Start vor Urteil)** by_design oder Findings? — (a) by_design `BD-Matter-ArmStartsBeforeItIsJudged` mit `[FABLE]`-Bitte um Bestätigung; (b) Findings-Eintrag. — (a): seit der Basis bewusst (eigene Nachsorge R2-P2-dr-noc-04), ohne beobachtbare Wirkung (gefolgert, `fact-w6-c4.md`). — Umkehr: Eintrag nach Findings verschieben.
- **A88 (View vor Existenz)** — (a) Findings `F-db91886c-13` (Lücke, nicht gewollt); (b) by_design. — (a): niemand hat die Reihenfolge entschieden; Fix-Form hängt an einer offenen Fable-Frage. — Umkehr: gering.
- **A89 (Pin-Lift L4)** — `Observable.ts:55,:70` in `node/node.go:172` und `node/observers.go:383-386` auf db91886c gehoben (Beleg `fact-w2-b5.md` §2; `FabricManager.ts:41-48` behält db021da0, nicht gelesen). `contract/description.go:98-99` (`CommandInvokeResponse.ts:292-295 at db021da0`) **nicht** gehoben: keine Notiz liest die Zeile am Pin (`fact-w4-b6.md` L4) → `[FABLE]` im Bericht. — Umkehr: gering.
- **A90 (`testparity/register.json:4510`)** — unverändert: der Satz „the extension BD-chip-Thermostat-Schedules is retired“ ist Geschichte und stimmt; das Entfernen der ID (E5) steht in `by_design.md` (Tabelle Retired) und im CHANGELOG. — Umkehr: ein Halbsatz.
- **A91 (CHANGELOG-Form)** Überschrift für Brüche? — (a) `### Breaking`; (b) `**Breaking**`-Einträge unter `### Changed` bzw. `### Removed`, je Entscheidung ein `####`-Block. — (b): `script/apidiff` liest nur Changed/Removed/Deprecated (`script/apidiff/main.go:290,321`), ein `### Breaking` machte jeden Bruch für den Guard unsichtbar; `release-notes.sh` zählt `^### ` und `^- \*\*Breaking`, `####` stört keinen. Removed und Fixed nach Welle sortiert, ohne `####`. — Umkehr: gering.
- **A92 (CHANGELOG-Dubletten)** `controller.SessionIntervals` unter `node.SessionIntervals`, `exchange.StatusReport` unter „one StatusReport“, der Fixed-Eintrag A60 camera/thermo unter den Changed-Eintrag A60; die Migrationszeile `levelcontrol.NewServer` vom `surface.Ahead`-Eintrag zum levelcontrol-Eintrag (war falsch zugeordnet). Token-Prüfung: alle Backtick-Tokens und alle alten Zeilen im neuen Abschnitt. — Umkehr: gering.
- **A93 (Konsumenten im CHANGELOG)** — in der vorhandenen Form „Known consumers: …“ / „No use in …“ (wie v0.34.0, v0.35.0) als Unterpunkt je Block; ohne SHA, wo der Wellenplan keine nennt. Nicht zugeordnet: loom `mattercore.DeviceTypeStruct` → `descriptor.DeviceTypeStruct` (`topology_golden_test.go:397/399`). — Umkehr: Unterpunkte streichen.

- **A94 (Migrationsleitfaden)** Brüche von PR B/C — (a) neuer Abschnitt „Changed after v0.35.0“ nach dem Muster des PR-A-Abschnitts; (b) historische Tabellen umschreiben. — (a): die historischen Abschnitte dokumentieren ihr Release; CHANGELOG bleibt die vollständige Quelle. Veraltete „Now“-Spalten in alten Abschnitten (`fabrictest.Privilege`, `node.Config.Advertiser`) bleiben stehen. — Umkehr: gering.
- **A95 (Doc-Kommentare `node/node.go`)** `[Store].Path`/`Store.Path`/`Store.DB` → `StorePath.Path`/`StoreDB.DB` (A73) — Doc-Kommentar, kein Verhalten. Nicht angefasst: `docs/matterjs-comparison.md:46` nennt noch `controller/discovery`, `handshake`, `interaction`, `peer` (seit v0.12 unter `client/`; vor der Welle schon so). — Umkehr: keine.

**Erledigt (aus W10, Fable 2026-12-07, `notes/review/fact-bd-candidates.md`):** by_design-Kandidaten B2 → `BD-Matter-DCL-LookupFailureIsAnError` (fail-closed bei ctx steht in `BD-Matter-DCL-MirroredScope`), B3 → Reannounce Gleichstand (kein Eintrag), `advertiser_failed` → `BD-Matter-MdnsAdvertiserFailureReported` mit Ahead-Zeile, B5 → `BD-Matter-NodeStartIncompleteRuns`; Nebenbefunde: `BD-Matter-Attestation-RevocationsOptional` an E7 angepasst, Zitate in `controller/dcl/revocation.go` und `dcl/ota.go` auf db91886c gehoben. Die übrigen W10-Punkte sind mit dem Fable-Read eingearbeitet (`f866c7f2f`, `bcd2416f1`): keine `[FABLE]`-Marke mehr in `by_design.md` und `matter_behaviour_findings.md`, `contract/description.go:98-99` zitiert `CommandInvokeResponse.ts:292-295` at db91886c.

**Fable W10 (`fact-w10.md`, eingearbeitet 743c1adc5):** kein high; M1 `BD-Matter-ArmStartsBeforeItIsJudged` — ein abgewiesener Arm mit hängender Zeile rollt den Fabric vor BusyWithOtherAdmin zurück, aus der Sitzung dieses Fabrics FAILURE → Code-Fix „Urteil vor Start" in der Fix-Runde von PR 2 (Eintrag bleibt bis dahin); M2 Panic-Eintrag je Ereignis präzisiert. A85 entschieden: `BD-Matter-CaseInitiatorPeerCATs` zurückgezogen (Retired-Tabelle), Kommentar `secure/sigma/initiator.go` nachgezogen; kein Skript hält BD-IDs in Go-Kommentaren gegen die Tabelle (grep). `description.go:98-99` und `FabricManager.ts:61-68` auf db91886c; citecheck Off-Pin 3171.

## Fix-Runde PR 2 (2026-12-07) — Angenommene Entscheidungen

Opus-Review in drei Bereichen (`review-pr2-{A,B,C}`, Scratchpad), Fable bestätigte die neun mediums
(`notes/review/fact-pr2-mediums.md`: A-2, C-2, C-3, C-5 auf low), W10-Read (`fact-w10.md`), Kandidaten
(`fact-bd-candidates.md`), F1/F3-Read (`fact-f1-f3.md`), Session-Befund (`fact-f5.md`, `fact-f5-read.md`).
Kein high. Integriert auf wave-bc2.

- **F1** (bridge, cluster/core, endpoint): A-1 `Start` verlangt Fabric- und PASE-Resolver
  (`ErrSessionFabricResolverMissing`, `ErrSessionPASEResolverMissing`, je `ErrPortMissing`; je Port ein Fehler wie
  `ErrSessionSubjectResolverMissing` — Umkehr: zusammenlegen, Bruch); Fabric 255 → Null-Subject auch für PASE (nicht 0:
  „unbekannt“ ist nicht „vor AddNOC“); A-2 `life.Close` unter `t.mu` (mit F2-serverlife weiter nötig, deterministischer
  Test); M1 Urteil vor Start wie matter.js `GeneralCommissioningServer.ts:82-88` vor `:101-107`, zweites Urteil in der
  Haltung der Verbuchung (Restfenster: nur fällige Nachsorge) → `BD-Matter-ArmStartsBeforeItIsJudged` zurückgezogen;
  A-3 GC aus dem Snapshot abgelehnt (`ErrRootGeneralCommissioningUnattached`) statt Port anhängen; A-4 Gruppen halten
  keinen Fail-Safe, CommissioningComplete nur CASE (strenger als chip `FailSafeContext.h:76-79`); A-5
  `refusesSubject` = `!IsPeer() && !IsInternal()`; A-6 Reconcile nach `AttachRootClusters` auf laufender Bridge
  (`WithoutCancel(handlerCtx)`, kein Signaturbruch, `nolint:contextcheck` in node); A-7 nicht umgesetzt (neue
  Fähigkeit; kein fail-open) → Folge-Issue. Floor bridgetest 92 (Ratchet erzwingt ≤3 Punkte Abstand).
  `subscribe.go`: `!ok` des Fabric-Resolvers → unresolvable (Fable low).
- **F2** (specserver, serverlife, levelcontrol, archcheck): `AroundStore(ctx, StoreCall{Path,Origin,Values},
  store func(keep func(Siblings)) error)`; `ErrNotStored` exportiert (Refusal-Ratchet); Reaktionsfehler + store-Fehler
  per `errors.Join`; Thermo entscheidet nach `StoreWrite`, nicht nach Origin; `HeldBooleanState` ordnet Events über
  `keep` + Warteschlange, kein Lock über store; `serverlife` je Generation Zähler + idle-Kanal, nach `Close` geschlossen
  bis `Start`, `Go` → `ErrClosed`; levelcontrol Null-`Features` = keine (matter.js `LevelControlServer.ts:864-865`),
  `PortConfig.NoFeatures` entfernt, FQ auf beiden Pfaden `ErrSelectionNotServed`; archcheck typbasiert, linux+chiptool,
  darwin, windows. Umkehr jeweils gering (alles neu in dieser Welle).
- **F3** (OTA-Fortschritt): `newUpdateLocked` für Retarget und erneute Zustimmung nach Fehlschlag (matter.js
  `#storeConsent` `:1604-1611`); in `phaseProgress` kein `queued`; `progressEnded` bei applying behalten; Fortschritt nur
  aus der aktuellen Session, Endwert auch bei `cur == nil` (`finished` beendet die Session vor den Hooks).
- **F4** (Flakes): drei Testfehler deterministisch gemacht (camera, controller, client/peer: 500-ms-Abstand im
  Live-Test statt matter.js' 45 s); `TestReusedFabricIndexDoesNotInheritTheAnchor` nicht reproduzierbar → offen, kein
  geratener Fix.
- **F5** (Session, L2): `addExchange` lehnt peer-verlorene Session ab (chip `NewContext`; strenger als matter.js auf
  Exchange-Ebene → `BD-Matter-InitiateRefusedOnPeerLostSession`); kein `IsClosing`-Check in `Initiate` (CloseSession,
  Rollover); bridgetest wertet closing/peer-lost als geschlossen; L2 nicht blockierend: Session sofort im Zustand,
  Ereignis bis zur Ankündigung gepuffert (wie matter.js `PeerSet.added` vor `sessions.add`, `PeerSet.ts:121-124`).

Offen nach der Fix-Runde: A-7 (ein Descriptor-Lookup in `sessionSubject`), `TestReusedFabricIndexDoesNotInheritTheAnchor`,
Wert-Re-Exporte außerhalb der Fassade (C7, 12 Stück), typisiertes `contract.Privilege` (#713 I713-3) — Folge-Issues.

### Angenommene Entscheidungen #713 (ACL-Eintrag in `contract`, eine Form, `bc-713`)

Nummern mit Präfix `I713-`, damit sie mit den parallel laufenden Einheiten (W8c, #714) nicht kollidieren; der Koordinator nummeriert bei der Integration um. Der Koordinator hat die Folge aus I713-1 in denselben PR gezogen (Owner-Entscheidung R6: eigener PR).

- **I713-1 (eine Form)** Kann `store.ACLEntry` selbst der contract-Typ werden? Optionen: (a) `store` importiert `contract`, `store.ACLEntry` entfällt; (b) Eintragswert in `datatype`; (c) `contract.ACLEntry` an jedem Port, `store.ACLEntry` nur noch Persistenz. Wahl (c). Grund: (a) bricht die Schichten — `store` liegt in `security-and-storage` unter `contract` (`script/archcheck/layers.json`), `secure/operational` importiert `store` (`go list`); (b) bricht den Zweck von `datatype` (`datatype/doc.go`: Identifier-Typen); zudem speichert `store` die Draht-Werte des AuthMode-Enums (PASE 1, CASE 2, Group 3, `store/acl.go`), `contract.AuthMode` hat andere Ordinalzahlen (`contract/subject.go`: PASE 2). Umgesetzt: Admin-Entry-Link, `endpoint.ACLLister`/`AuxiliaryACLLister`, `core.AuxiliaryACLSource`, `groups.Manager.AuxiliaryACL`, `controller` `servedACL`, `core.AccessControl.EnsureEntry`, `bridge` Pin-ACL. Umkehr: hoch.
- **I713-2 (AuthMode-Typ)** `contract.AuthMode` (chip teilt einen AuthMode für Eintrag und Subject, `src/access/AccessControl.h:136`, `:142` und `src/access/SubjectDescriptor.h:36` at 6170af84); Abbildung nur über Namen (`contractAuthMode`/`storeAuthMode`), was keinen Eintrags-Modus nennt → `AuthModeNone` bzw. 0. Umkehr: gering.
- **I713-3 (Privilege-Typ, neu geprüft)** Optionen: `uint8` mit untypisierten Konstanten; typisiertes `contract.Privilege` samt typisierten `ClusterDescription`-Maps. Wahl `uint8`. Gemessen: die Maps zu typisieren trifft `cluster/specserver/instance.go` und `cluster/thermo/atomic.go` (W8c-Pfade), 272 Nicht-Test-Stellen mit `ReadPrivilege`/`WritePrivilege`/`InvokePrivilege` und den Konsumenten loom (`pkg/interfaces/matter.go`) — ein breiter Bruch. Ein typisiertes `Privilege` nur am Eintrag neben `uint8`-Maps wären zwei Darstellungen derselben Sache. Neu: `contract.PrivilegeProxyView = 2` (Wert aus `store/acl.go`), weil das Urteil im Dispatcher (`grantedBy`) ihn braucht. Umkehr: mittel (Bruch), sinnvoll zusammen mit einer Typisierung der Maps nach W8c.
- **I713-4 (Felder)** `ID`/`Position` nicht im Portwert; Konversion kopiert `Subjects`/`Targets`. Folge (Fable low, gemessen): `subjectReadsNothing` (`bridge/subscribe.go`) vergleicht die gemerkten ACLs jetzt ohne Zeilen-ID — verglichen wird der Inhalt der Einträge, nicht die Zeilen-ID; ein inhaltsgleicher Rewrite ist dasselbe ACL. Im refused-Zweig beendet die zweite Beobachtung die Subscription damit auch über einen inhaltsgleichen Rewrite hinweg (fail-closed-Richtung), Test `TestSubjectReadsNothingTreatsAnEqualRewriteAsOneACL`. Umkehr: additiv.
- **I713-5 (Persistenz-Ports bleiben)** `core.ACLStoreFacade` und `core.StoreFacade` (`ReplaceACL`) behalten `store.ACLEntry` — sie sind die Ports, die der Store implementiert, und `store` kann `contract` nicht nennen (I713-1). Das ist die Grenze „nur Persistenz“. Umkehr: entfällt.
- **I713-6 (Kante, Adapter)** Eine Kante: `cluster/core/acl_entry_contract.go` (Konversion, `auxiliaryEntries` an beiden Lesestellen der Hilfsquelle, `EnsureEntry` konvertiert vor dem Speichern). Für den Lister ein exportiertes `core.StoredACL{Store}` über `core.ACLListReader`; `node` hängt `core.StoredACL{Store: n.st}` an. Ohne Store liefert es einen Fehler → das Urteil verweigert (fail-closed); vorher hätte ein nil-Store schon `AttachACLLister` scheitern lassen — `node` hat den Store aber immer (Pflichtfeld, `node/config.go:857`). Umkehr: gering.
- **I713-7 (Namen, Ort)** `AdminEntrySource`/`AdminEntryReporter` behalten, in `contract/acl.go`; kein Alias. Umkehr: Umbenennung.
- **I713-8 (Tests)** Bridge-Fakes, die zugleich `ACLStoreFacade` des AccessControl-Servers sind (`aclStoreFake`), bleiben in Store-Form und werden über `core.StoredACL` angehängt — der Testpfad läuft wie die Produktion durch den Adapter. Reine Lister-/Hilfsquellen-Fakes sind auf `contract.ACLEntry` umgestellt. Typed-nil-Test nimmt `(*noGrantACL)(nil)`. Umkehr: gering.
- **I713-9 (Gleichheit des Urteils)** `endpoint/stored_acl_decision_test.go` + `testdata/stored_acl_decisions_713.golden`: 2700 Urteile — 2400 über gespeicherte Einträge (4 gespeicherte AuthModes, darunter 4 ohne Enum-Wert, × 5 Privilegien × mit/ohne Subject × 3 Target-Sätze × 4 Subjects × 5 geforderte Privilegien) und 300 mit Hilfsquelle (Group-Eintrag mit Endpoint-Target 1 je Privileg, ohne/mit gespeichertem target-losem Group-Eintrag, Endpoint 0 und 1, 3 Subjects, 5 Privilegien) —, erzeugt mit demselben Raster an d50659a83 (`git archive`, Store bzw. Store-Form-Hilfsquelle direkt), jetzt über `core.StoredACL` identisch. Mutation „AuthMode nach Wert“ → 202 Urteile anders (rot). Umkehr: entfällt.
- **I713-10 (`fabrictest`)** `fabrictest.Pair.Grant(ctx, store.Privilege)` bleibt: Grant schreibt über `ReplaceACL` in den Store (Persistenz). Der Alias `fabrictest.Privilege` ist seit #717 (C7, Alias-Sweep) entfernt; Grant nennt `store.Privilege` direkt (`fabrictest/access.go:25`). Umkehr: gering.
- **I713-11 (CHANGELOG)** Die Bridge-Ports waren nie veröffentlicht (`git grep v0.35.0`): die offenen Einträge (C4, #131) nennen die contract-Formen; ein Bruch-Eintrag „ACL ports name `contract.ACLEntry`“ mit Migration (`AttachACLLister(st)` → `AttachACLLister(core.StoredACL{Store: st})`) und ein Added-Eintrag. Konsumenten: loom @62595cf9 nur Persistenz (`ReplaceACL` mit `matterstore.ACLEntry`, `cmd/openccu-loom/daemon_matter_acl_wiring_test.go:83`) und `AttachACLLister(matterendpoint.UnenforcedACL{})` (`tests/scenario/scenario_harness_test.go:188`) — beides kompiliert unverändert; go-ha2fabric @6bc53a0, go-fabric-ui @316c50c, go-fabric-server @8a76538: 0 Treffer.
- **I713-12 (`EnsureEntry` prüft den Eintrag, Fable low)** Vor dem Lock werden ein AuthMode außer PASE/CASE/Group und ein Privileg außerhalb 1..5 mit Fehler abgewiesen; vorher wurde aus `AuthModeNone`/`Internal` eine Zeile mit AuthMode 0 (die memstore abweist, SQLite nicht geprüft). Einziger Aufrufer ist `node/local_acl.go:addLocalOperateEntry` (CASE, Operate) — für ihn ändert sich nichts. Group mit Administer bleibt ungeprüft wie zuvor. `NotifyAdminEntryInstalled` dokumentiert, dass ein AuthMode ohne Eintragsform als 0 gemeldet wird. Test `TestAccessControlEnsureEntryRefusesAnInvalidEntry`. Umkehr: gering.

### Angenommene Entscheidungen #719 (ein Session-Descriptor in `sessionSubject`, A-7, `fu-719`)

Quelle der Referenzaussagen: `notes/review/fact-719-724.md` Teil 1 (chip 6170af84, matter.js db91886c).

- **I719-1 (eine Fähigkeit statt drei, Koordinator)** Frage: wie liest `sessionSubject` die Sitzung? Optionen: (a) die drei Pflicht-Resolver (`FabricFor`, `SubjectFor`, `IsPASE`) plus `Lookup(...).LocalNodeID()` lassen, vier Lesungen; (b) eine Pflicht-Fähigkeit am Session-Lookup, die den ganzen Descriptor aus einer Lesung liefert; (c) (b) zusätzlich zu den drei. Wahl (b). Grund: chip liefert den Descriptor mit einem Aufruf an der Sitzung als Wert (`src/transport/Session.h:242`, `SecureSession.cpp:158-186`), matter.js liest Fabric und Subject einmal beim Bau des Kontexts (`RemoteActorContext.ts:84-85`); vier getrennt gesperrte Lesungen können ein Subject ergeben, das die Sitzung nie hatte (Adoption durch AddNOC, Close dazwischen). (c) wäre eine Komfortnaht. Umkehr: die drei Ports wieder einführen, Bruch.
- **I719-2 (Name)** `SessionDescriptorResolver` mit `DescriptorFor(sessionID) (SessionDescriptor, bool)`, Adapter `WithDescriptorResolver` / `DescriptorResolutionWired`, Fehler `ErrSessionDescriptorResolverMissing` (wrappt `ErrPortMissing`). Optionen: `SessionDescriber`/`DescribeSession`; `Session<Ding>Resolver`/`<Ding>For`. Wahl: das Muster aller übrigen Session-Ports (`SessionTransportResolver`, `TransportParametersFor`, die drei ersetzten). Umkehr: Umbenennung, Bruch.
- **I719-3 (Form des Descriptors)** Felder `AuthMode contract.AuthMode`, `Fabric`, `PeerNodeID`, `PeerCATs`, `LocalNodeID`; Typ in `bridge` (Port-Vokabular wie `SessionLookup`). Optionen: `PASE bool` statt AuthMode; `contract.Subject` als Rückgabe; Typ in `secure/operational`. Wahl AuthMode wie chips `authMode` (`SubjectDescriptor.h:36`): der Nullwert ist `AuthModeNone`, ein Descriptor ohne Modus ergibt kein Subject (fail-closed), statt still CASE zu werden. `contract.Subject` nicht, weil es das geprüfte Ergebnis ist (FabricFiltered, Gruppen), der Descriptor die rohe Sitzung. Nicht in `operational`, weil `bridge`s öffentliche API keinen `operational`-Typ nennt. `isCommissioning` kein Feld: für PASE immer wahr (`SecureSession.cpp:188-194`), sagt `AuthModePASE` schon; CASE-Commissioning-Sitzungen (`:196-201`) modelliert das Modul nicht. `LocalNodeID` ist Zusatz dieses Moduls (chip hat es nicht im Descriptor; matter.js `NodeSession.ts:355-357`). Umkehr: Feld ändern, Bruch.
- **I719-4 (eine Lesung in `operational`)** Keine neue API in `secure/operational`. Gemessen: `Entry.fabricIndex` ist das einzige veränderliche Teil, geschrieben nur von `Manager.AdoptFabricIndex` → `setFabricIndex` unter `e.mu` (`secure/operational/manager.go`); `isPase` wird nur im Struct-Literal gesetzt; Peer-Node, CATs und lokale Node-ID setzt `channel.New` beim Bau, kein Setter. Die Closure in `node/security.go` (`sessionDescriptorOf`) liest die Fabric einmal unter dem Lock, alles andere ist ab Einbau fest — der Descriptor ist damit ein Zustand. Option: `Entry.FabricAndPASE()` unter einem Lock; verworfen, weil sie nichts an Konsistenz gewinnt. Umkehr: Methode hinzufügen, kein Bruch.
- **I719-5 (andere Lesestellen)** `resolveSessionFabric` bleibt als Ableitung aus dem Descriptor (eine `DescriptorFor`-Lesung) für die Pfade, die nur die Fabric brauchen: Diagnose-Detail, DeviceLoad, ackpump-Metrik, ICD-Aktive-Subjects. Mit dem Descriptor gelesen statt mit `FabricFor`: `notifyFabricSessionsClosing`, `claimChunkWait`, BDX-Peer, OTA-Peer-Loss (je nur `.Fabric`; die Peer-Node-ID dort bleibt am `channel.Session`, die ab Bau fest ist). Eine Lesung statt zwei/drei: ICD-Peer-Adresse (Fabric + Peer), Subscribe-Registrierung und -Teardown (Fabric + Peer + lokale Node), Wiederherstellung einer Subscription (dasselbe). `AdoptFabric` und der Supersession-Wächter lesen den Modus aus dem Descriptor (`sessionIsPASE` / eine Lesung), weil sie außerhalb des Interaktions-Subjects den aktuellen Zustand brauchen; der Subscribe-Pfad nimmt den PASE-Modus aus dem schon gebauten `subSubject`. Nicht umgestellt: Registrierung/Teardown nehmen nicht das Interaktions-Subject (Teardown läuft vor dessen Bau; die Semantik bei Null-Subject bliebe nicht gleich). Umkehr: je Stelle lokal.
- **I719-6 (Verhaltensänderungen, alle fail-closed)** (1) Ein Descriptor mit AuthMode außer PASE/CASE → Null-Subject (vorher wurde „nicht PASE" zu CASE). (2) Supersession: ein neuerer Session-Descriptor auf Fabric 255 oder mit Modus außer CASE wird abgewiesen (vorher ließ Fabric 255 durch); bekannte Sitzung mit Peer 0 → abgewiesen (vorher ließ ein Subject-Resolver, der die Sitzung nicht kannte, durch — der Zustand „Fabric bekannt, Subject unbekannt" existiert mit einer Lesung nicht mehr). (3) Subscribe: `noteSubscriptionEstablishmentStarted` hängt an `subSubject.IsPASE()` statt an einer eigenen PASE-Lesung — Unterschied nur bei PASE auf Fabric 255 (Null-Subject). Umkehr: je Zeile lokal.
- **I719-9 (Fable-Lows, Koordinator)** L1: Supersession lehnt eine gehaltene, aber nicht beschriebene neuere Session ab (vorher Durchlass; matter.js nur bei positivem Treffer, `SessionManager.ts:1242-1244` at db91886c), Test `TestSupersessionRefusesAnUndescribedNewerSession`, Supersession-Fake beschreibt seine Sessions. L2: `establishFormerSubscription` bricht bei nicht beschriebener Session ab statt auf Fabric 255 aufzubauen. L3: `EventReadResponse.ts:68` mit Pfad und Pin. L4: isCommissioning-Kommentar nennt chips CASE-Fall (`SecureSession.cpp:196-201`). Alle fail-closed, mit node-Verdrahtung unerreichbar. Umkehr: gering.
- **I719-7 (Tests)** `pase_resolver_test.go` und die FabricFor-Adaptertests in `handlers_extra_test.go` entfallen, ersetzt durch `TestOperationalSessionLookupDescriptorResolver`; neu `TestSessionSubjectReadsTheDescriptorOnce` (zählender Fake: genau ein `DescriptorFor`, kein `Lookup`), `TestSessionSubjectFromTheDescriptor` (alle Null-Subject-Zweige und die drei Positivfälle), `TestSessionSubjectWithoutAWiredResolver`, `TestSessionDescriptorOfAnAdoptedPASEEntry`; `TestStartRequiresTheSessionFabricAndPASEResolvers` geht in `TestStartRequiresTheSessionDescriptorResolver` auf. Umkehr: entfällt.
- **I719-8 (CHANGELOG)** Die zwei Bruch-Einträge dieser Welle (A55, A-1) und der neue werden zu einem Eintrag „One session descriptor (#719)" zusammengelegt — die Zwischenstände wurden nie veröffentlicht, ein Konsument von v0.35.0 migriert einmal. Umkehr: Einträge trennen.

### Angenommene Entscheidungen #723 (typisiertes `contract.Privilege`, `fu-723` ab d09051d71)

Folge von I713-3: `type Privilege uint8` in `contract` (`contract/matter.go`), die fünf Konstanten typisiert (Werte 1..5 unverändert), `ACLEntry.Privilege` und die drei `ClusterDescription`-Maps tragen ihn — eine Darstellung.

- **I723-1 (`spec.Privilege` bleibt)** Optionen: (a) `spec.Privilege` als Alias von `contract.Privilege`; (b) die generierten Definitionen nennen `contract.Privilege`; (c) `spec.Privilege` bleibt das Zugriffsniveau der Definitionen, Konversion an der Beschreibung. Wahl (c). Grund: `cluster/spec` importiert `contract` nicht (`go list -f '{{.Imports}}' ./cluster/spec`), seine `Access`-Werte sind das Modell der generierten Definitionen, nicht ein Portwert; ein Alias widerspräche dem Alias-Sweep (C7), (b) zöge `contract` in jede generierte Definition und änderte `script/clustergen`. Die Konversion steht an genau zwei Stellen: `cluster/specserver/instance.go` (`contract.Privilege(a.Access.ReadPrivilege())` …) und `cluster/spec/spectest/spectest.go`. Umkehr: mittel (Generatoränderung + Regeneration).
- **I723-2 (`im` und `schema` bleiben `uint8`)** Optionen: `im`-Provider (`MinReadPrivilege` …, `AuthorityAt`) und `schema.Attribute…Privilege`/`InvokePrivilege` auf `contract.Privilege`; oder `uint8` behalten. Wahl behalten. Grund: `schema` liegt in `foundation` unter `contract` (`script/archcheck/layers.json`) und kann `contract` nicht nennen; `im` ist die Engine-Schicht mit eigener Privilegienzahl, der Umbau wäre ein zweiter, vom Issue nicht verlangter Bruch. Der Dispatcher konvertiert an der Grenze: `uint8(srv.MatterDescribe().ReadPrivilege[id])` in `MinReadPrivilege`/`MinWritePrivilege`/`MinInvokePrivilege`, `contract.Privilege(requiredPrivilege)` vor `privilegeSet.grants`; `grantedBy` und `grants` nehmen `contract.Privilege` (`endpoint/dispatcher.go`). `cluster/thermo/atomic.go` liest nur `spec.Privilege` für `im.AuthorityAt` und bleibt unverändert. Umkehr: additiv (ein späterer `im`-Typ).
- **I723-3 (keine Methoden)** `String()`/`Valid()` nicht hinzugefügt: kein Aufrufer braucht sie (Build und `go vet ./...` grün ohne). Umkehr: additiv.
- **I723-4 (Draht-Konstanten in `core`)** `accessControlPrivilegeView`/`…Administer` (`cluster/core/access_control.go`) bleiben `uint8`: sie prüfen den Draht-Eintrag beim Schreiben. Die Beschreibung des AccessControl-Servers nennt `contract.PrivilegeAdminister`. Umkehr: gering.
- **I723-5 (Persistenzkante unverändert)** `store.Privilege` bleibt; die Konversion steht in `cluster/core/acl_entry_contract.go` (`contract.Privilege(e.Privilege)` / `store.Privilege(e.Privilege)`), wie I713-1/I713-5 sie legen. Umkehr: entfällt.
- **I723-6 (CHANGELOG)** Ein Bruch-Eintrag unter `[Unreleased]` → Changed mit Migration; der offene #713-Added-Eintrag nennt jetzt den Typ statt „die Werte“. Konsumenten (loom @62595cf9, go-ha2fabric @6bc53a0, go-fabric-ui @316c50c, go-fabric-server @8a76538): keiner nennt `contract.Privilege*`, `contract.ACLEntry` oder die Maps; loom pinnt v0.34.0 und nennt in `pkg/interfaces/matter.go:165-172` die schon entfernten Capability-Interfaces (`contract.ClusterAttributeReadPrivilege` …) — eine Migration aus #682/W8, nicht aus #723. Umkehr: entfällt.

### Angenommene Entscheidungen #722 (Wert-Re-Exporte, `fu-722`)

Gemessen auf d09051d71 mit dem Muster aus #722, eingeschränkt auf Zeilen, deren rechte Seite nur `pkg.Name` ist; `time`/`math` sind Werte, keine zweiten Namen. Je Zeile: Frage — Optionen — Wahl — Grund — Umkehr.

- **I722-1 (`ble/esphome.ErrInvalidKey`, `ErrMalformedKey`, `ErrRequiresEncryption`, `ErrPlaintextDevice` = `wire.…`)** Eine Heimat? — (a) entfernen; (b) behalten als Ausnahme; (c) Deklaration nach `esphome` ziehen. — (b). — Die Deklaration liegt in `ble/esphome/internal/wire`, das kein Host importieren kann; `esphome` ist der einzige öffentliche Name des `errors.Is`-Sentinels (ADR 0025 Prinzip 7). (c) geht nicht: `wire` kann `esphome` nicht importieren (Zyklus). — Umkehr: gering (Ausnahme streichen, wenn `wire` öffentlich würde).
- **I722-2 (`bridge.ErrPayloadTooLarge` = `camera.ErrPayloadTooLarge`)** — (a) entfernen, `camera` bleibt Heimat; (b) behalten; (c) Deklaration in ein neutrales Paket ziehen. — (a). — `bridge` ist keine Fassade; derselbe Wert hatte zwei Namen, und die Kamera-Leitfäden nannten schon `camera.ErrPayloadTooLarge` als den Namen, den ein Host prüft. `PeerSession.Invoke` umhüllt jetzt `camera.ErrPayloadTooLarge`. (c) wäre ein Umbau außerhalb des Scopes; ein Nicht-Kamera-Aufrufer von `PeerSession.Invoke` importiert dafür `cluster/camera`. — Umkehr: gering (eine `var` in `bridge`, plus Ausnahme in `value_reexports`).
- **I722-3 (`client/discovery.TypeA`, `TypePTR`, `TypeTXT`, `TypeAAAA`, `TypeSRV` = `mdns.DNSType…`)** — (a) entfernen; (b) behalten. — (a). — `Record.Type` ist `mdns.DNSType`; die Konstanten gehören zum Typ, `mdns` ist ihre Heimat. 21 Dateien in `client/discovery`, zwei in `thread/brdiscovery` migriert. — Umkehr: gering.
- **I722-4 (`client/exchange.StandaloneAckTimeout` = `mrp.DefaultStandaloneAckDelay`)** — (a) entfernen; (b) behalten; (c) eigenes Literal `200 * time.Millisecond`. — (a). — Ein Protokollwert, eine Heimat (`transport/mrp`); (c) wären zwei unabhängige Konstanten, die auseinanderlaufen können. Der Verweis auf matter.js `STANDALONE_ACK_TIMEOUT` (MRP.ts:48 at db91886c, bisher an der exchange-Konstante) steht jetzt an `mrp.DefaultStandaloneAckDelay`; die Parity-Zeile in `client/exchange/parity_matterjs_test.go` prüft den einen Namen. — Umkehr: gering.
- **I722-5 (`client/exchange.UnsecuredSessionID` = `datatype.UnsecuredSessionID`)** — (a) entfernen; (b) behalten. — (a). — `datatype` ist seit A7 (O1) die Heimat der Transport-Kennungen; der zweite Name war ein Rest. — Umkehr: gering.
- **I722-6 (`controller/softwareupdate.SourceProd`, `SourceTest` = `dcl.…`, mit `SourceLocal`)** — (a) nur die zwei Re-Exporte entfernen, `SourceLocal` bleibt in `softwareupdate` (Aufzählung auf zwei Pakete verteilt); (b) behalten als Ausnahme; (c) die ganze Menge nach `dcl`: `dcl.SourceLocal` neu, `softwareupdate.SourceLocal` entfällt mit. — (c). — matter.js deklariert `OtaUpdateSource = "local" | "dcl-prod" | "dcl-test"` als eine Menge in `packages/protocol/src/dcl/DclOtaUpdateService.ts:39` (gelesen im lokalen Checkout, dieselbe Zeile, die der Code schon zitierte); `dcl` ist dessen Spiegel, und eine Aufzählung hat einen Ort. — Umkehr: mittel (drei Konstanten zurück nach `softwareupdate`, Aufrufer zurück).
- **I722-7 (`controller/commissioner.DefaultRegulatoryLocation` = `gencomm.RegulatoryLocationTypeOutdoor`)** — außerhalb des Scopes (Brief); die neue Regel meldet ihn syntaktisch. — Ausnahme in `value_reexports`. — Ein benannter Default (die Wahl unter dem Namen ihrer Rolle), kein zweiter Name des Enum-Werts. — Umkehr: gering.
- **I722-8 (Regel)** Wie halten? — (a) zweite Regel `value_reexports` in `layers.json` mit eigenem Test; (b) die `aliases`-Regel erweitern. — (a), `script/archcheck/reexports_test.go`. — Andere Erkennung (Syntax und Importnamen ohne Typprüfung statt Typen: auf Paketebene kann ein Qualifier nur ein Importname sein; eine Typprüfung aller Pakete mit Abhängigkeiten aus Exportdaten lief unter -race in einen Datenwettlauf in go/types, mit allen Abhängigkeiten aus Quelltext 256 s statt 30 s), andere Erlaubtliste (`node`, `controller`, `controller/client`; `device` hat keinen Wert-Re-Export und bleibt draußen, bis einer begründet wird); getrennte Meldungen lesen sich klarer. Erkannt wird eine exportierte `const`/`var` auf Paketebene, deren Wert (Klammern beiseite) nur `pkg.Name` eines Repository-Pakets ist — umbenannte Importe und Paketnamen ≠ Verzeichnis eingeschlossen; Standardbibliothek und Drittpakete nicht. `internal/`, `script/`, `examples/` sind nicht ausgenommen und haben heute keinen Treffer. — Umkehr: gering.
- **I722-9 (Koordinator, offene Fragen des Agenten)** (a) `controller` bekommt keine OTA-Quellnamen: die Menge hat einen Ort (`dcl`), ein zweiter Name in der Fassade wäre genau der Wert-Re-Export, den #722 abbaut; go-fabric-server importiert `dcl` (öffentlich). (b) `camera.ErrPayloadTooLarge` als Heimat für den allgemeinen Invoke-Größenfehler: nicht in diesem PR — ein neutraler Ort wäre eine eigene Entscheidung mit eigenem Bruch; Kandidat für die nächste Welle. Fable bestätigt I722-6 (`DclOtaUpdateService.ts:39`) und `MRP.ts:48` at db91886c; Nebenbefund `client/exchange/exchange.go` `MessageExchange.ts:232-241` → `:274-283 at db91886c` korrigiert. Umkehr: gering.
- **I720-0 (Koordinator)** Ein einzelner Fehlschlag unter Last nach dem Fix (`busyGrace`, `fabrictest/site.go:49`, vermutet, nicht belegt) bekommt kein eigenes Issue: der Test behält jetzt sein Debug-Log; Issue erst mit Beleg. Umkehr: entfällt.

### Angenommene Entscheidungen #720/#721 (PBKDFParamRequest in der Lücke zwischen Fensteröffnung und PASE-Akzeptor, `fu-flakes`)

Ursache gemessen: unter Last reproduziert (1 von 1200 Läufen), im behaltenen Debug-Log trifft die zweite PBKDFParamRequest
`matter.rx.sc.pase_err` „PASE handler not wired“ in derselben Millisekunde vor `commissioning.own_window.open`; 30 ms Verzögerung
vor `attachPase` lässt beide Tests jedes Mal mit „expected message missing after 11.229s“ scheitern.

- **F720-1 (Wo die Lücke geschlossen wird)** Optionen: (a) Akzeptor vor dem Öffnen anhängen, wie matter.js
  (`DeviceCommissioner.ts:249-250` at db91886c: `setPaseCommissioner`, dann `#openWindow`, synchron); (b) Warten in der Bridge, bis
  die Übergangs-Hooks zurückkehren. Koordinator-Vorgabe war (a). Gemessen nicht machbar ohne Owner-Entscheidung: außerhalb von
  `w.mu` angehängt, kann das Öffnen danach noch abgewiesen werden (Stop, Sperre, Admin-Fenster), und ein geschlossenes Fenster mit
  Akzeptor führt PASE aus — `paseWindowClosed` gibt bei angehängtem Provider `false` zurück (`bridge/securechannel.go`,
  `if provider != nil || win == nil`), festgehalten von `pase_window_closed_test.go` „closed window, acceptor attached“ und
  Owner-Entscheidung 97 (wie matter.js: der PASE-Server entscheidet); unter `w.mu` angehängt, kehrt sich die Sperrreihenfolge um —
  der Restore-Abschluss hält `installMu` und liest über `idleAcceptor` `w.IsOpen`/`HasSuppliedVerifier` (`node/commissioning.go`,
  R3-conc-3751), das Anhängen nähme `installMu` unter `w.mu`: Verklemmung. Die Torprüfung zu ändern widerspräche Entscheidung 97.
  Wahl (b), gehärtet nach Fable M1. Umkehr: (a) braucht die Owner-Entscheidung zum Tor und eine Umordnung des Restore-Pfads.
- **F720-2 (Wo und wann gewartet wird, Fable M1)** Nach dem Fenster-, PASE-Session- und Fremd-Handshake-Tor, vor dem Claim; nur
  ohne angehängten Akzeptor bei offenem Fenster und laufendem Übergang; ein Wartender pro Übergang
  (`CommissioningWindow.claimSettleWait`), nach Ablauf der Schranke keiner mehr für diesen Übergang; Warn damit höchstens einmal
  pro Übergang. Eine Flut frischer Initiator-IDs hält höchstens einen Dispatch-Platz für höchstens 2 s. Umkehr: gering (lokal).
- **F720-3 (Schranke 2 s, auf der Bridge-Uhr; Fable L3)** Deutlich unter der Antwortwartezeit des Commissioners; auf einer Fake-Uhr,
  die niemand weiterstellt, endet das Warten erst mit dem Stop der Bridge — ein Goroutine, als Kommentar an der Konstante.
- **F720-4 (Rückgabe des Übergangs, Fable L1/L2)** `runClose` führt den Hook per `defer` aus (Panik im Restore lässt keinen Übergang
  hängen); `OpenWindow` gibt den Öffnungs-Übergang per `defer` zurück, wenn sein Hook nicht lief — nach dem Revoke eines
  fehlgeschlagenen Installs, so dass das Fenster dazwischen nicht als beruhigt gilt, und nach Panik in `replaced`/Installer.
- **F720-5 (Register)** Der Befund „the window reads as open before its PASE acceptor is attached“ ist geschlossen (wartet statt
  vorher anzuhängen) und in `matter_behaviour_findings_closed.md` verschoben; die matter.js-Reihenfolge dort richtiggestellt
  (Fable L4: Kommissionierer zuerst, dann Fensterzustand; beim Schließen `#window` zuerst `:323`, dann `removePaseCommissioner` `:327`).
- **F720-7 (Gates nach dem Warten, Fable N1)** Nach einem echten Warten werden das Fenster-geschlossen- und das
  PASE-Session-Tor einmal neu gelesen (`Bridge.paseWindowAndSessionGates`): ein inzwischen geschlossenes Fenster wird mit
  InvalidParameter abgewiesen statt im Noop zu enden, eine inzwischen entstandene PASE-Session verhindert einen zweiten Handshake
  (matter.js `PaseServer.ts:84-86` at db91886c). Die Schließ-Lücke (Akzeptor antwortet, bis der Hook ihn abhängt; matter.js
  schließt den Server vorher und ignoriert, `SecureChannelProtocol.ts:112-115`, `PaseServer.ts:75-78`) ist keine Äquivalenz,
  sondern ein offener Befund im Register, nicht in diesem PR behoben. Umkehr: gering.
- **F720-6 (Diagnose bleibt)** `keptDebugLog`/`loggedSite` (`node/parity_matterjs_helpers_test.go`) in beiden Tests und in
  `TestSessionAndSubscriptionDiagnostics`. Umkehr: gering.

## Release v0.36.0 (2026-12-08)

Wellen-Inhalt vollständig auf `main`: PR A #715, PR 1 #716, PR 2 #717, #718 (#713), #725 (#719–#724). Release-PR
`release-v0.36.0`: CHANGELOG `[Unreleased]` → `[0.36.0]`, sonst keine Änderung (Muster #711).

- **chip-tool-Familien vor dem Release** ACL/ACE/OPCREDS/CGEN (core-ace), G (commissioning), CADMIN (commissioning-cadmin),
  dazu core-idm/su/rest grün auf #725-Lauf 48009824465 @87b4d3079; Voll-Dispatch auf `main` 0ec6f5c11: Lauf 48013541979.
- **Offen, kein Release-Blocker:** #726 (Flake Resume-Test, Debug-Log bleibt, Ursache unbekannt); Befund Schließlücke
  PASE-Akzeptor in `notes/parity/matter_behaviour_findings.md`. Kandidaten nächste Welle: neutraler Ort für
  `ErrPayloadTooLarge`, `spec.Privilege` = `contract.Privilege`.
- **Nach dem Merge (Owner):** Tag `v0.36.0`, dann Nested-Release (`ble/bluez`, `ble/esphome`, `wifi/wpasupplicant` auf
  go-fabric `v0.36.0`, Muster `nested-release-v0.35.0`).
- **Konsumenten (Schritt 4):** go-fabric-server (`controllerapi/ota.go:240,242`, `ota_upload.go:148` → `dcl.Source*`,
  `internal/daemon/run.go:928,950`, `camera.Signal*`, `specjson.*`, `surface.Level`, `transfer_progress` auf Debug),
  go-ha2fabric (`internal/config/node.go:51,71`, eligibility/fabrictest), go-fabric-ui (`softwareupdate.Peer`, `diag.Event`,
  `eligibility.Verdict`, #108 Fortschrittsfelder), openccu-loom per SukramJ/openccu-loom#1241 (anderes System).
- **Angenommene Entscheidung R36-1 (Release ohne vollen Abschluss von 48013541979?)** Optionen: (a) Merge-Vorschlag erst nach
  vollständig grünem Lauf, (b) Release auf #725-Lauf stützen. Wahl (a): der Voll-Dispatch ist der Stand, der getaggt wird;
  der PR kann vorher offen sein. Umkehr: keine Kosten.
- **Angenommene Entscheidung R36-2 (Flake `TestHostWithoutTheFacadeAnswersCASEEstablishing`, #727-CI Lauf 48017103749,
  „completion reports [] for map[]“)** Ursache: Test-Race, kein Produktfehler — die Bridge meldet die Fertigstellung nach
  der Rückkehr des Success-Sends (`bridge/securechannel.go`, nach `sendHandshakeReplyReliable`, wie matter.js
  `CaseServer.ts:329-331` onTransmitted), der Initiator kann `CASE` vorher verlassen. Optionen: (a) Test wartet auf ein Signal des Hooks (Kanal `reported`, nach Complete/Close; kein `time.Sleep`, `TestSleepRatchet`),
  (b) Bericht vor dem Senden. Wahl (a): (b) verlöre die matter.js-Reihenfolge. Fix im Release-PR, weil
  Test-only. Umkehr: gering. Nicht #726 (anderer Test, anderes Paket).
- **Angenommene Entscheidung R36-3 (Hänger `cluster/camera` `TestProviderEvictSolicitOffer`, lokales `make ci` auf
  `release-v0.36.0`, 10-min-Timeout in `nextEnd` bei `provider_evict_test.go:248`)** Ursache: Test-Race, kein Produktfehler —
  `endQueue.run` gibt den Platz erst nach `send` zurück (`provider_cap.go`), bei `bounds(0, 1)` findet die sofort folgende
  Verdrängung den Anteil des Fabrics noch belegt und sendet planmäßig kein End (`camera.provider.evict.no_end`,
  Entscheidung 707); `TestProviderEvictWithoutEnd` beschreibt dasselbe Race schon im Kommentar. Fix: `nextEndSettled`
  (wartet, bis `camera.EndsHeld` = 0, neuer Test-Export) an den zwei Stellen, die direkt nach einem End verdrängen (`:236`,
  Trace-Test `:283`). Ein generisches Warten in `nextEnd` scheitert, weil nicht jedes End über die Queue läuft (host_End).
  Umkehr: gering.

## PR D — Planung (2026-12-08)

Befund-Abgleich: `notes/review/findings-status.md` (65 erledigt, 9 teilweise, 103 offen am Stand v0.36.1). Plan (Fable):
`notes/review/plan-pr-d.md` — 10 Briefs D1–D10 in 5 Wellen; Rest der offenen Befunde in §5 (Klasse b: Folge-PRs B1–B4
vor dem nächsten Release; Klasse c: später). **Owner (Wizard):** O1 — PR D wächst um #3, #18, #20, #21, #36; O2 — K7
spiegelt matter.js (0 → 60 s, kein Floor, nur kumulativ < Einzelwert abgelehnt). 15 angenommene Entscheidungen in
`plan-pr-d.md` §4.2; A-E14a/b (Versiegelung an der Schlüssel-Deklaration statt Store-Liste) folgt E14 und ist im
Fable-Read vor dem Merge (§3) zu bestätigen.

## Welle U-OTA-1: gefundene Updates bleiben (Owner-Test 2026-12-09)

Owner-Rückmeldung zur Updates-Seite (go-fabric-ui v0.20.0, Server 0.13.1): Prüfen, Warteschlange, Fortschritt, Update über den Neustart und die Version nach Abschluss funktionieren. Gefundene Updates verschwinden aber beim Verlassen der Seite, weil `lastCheck` nur im Browser liegt (`go-fabric-ui/ui/src/lib/controller-store.svelte.ts:69`). Owner-Entscheidung (Wizard, 2026-12-09): serverseitig je Knoten, persistiert, und die automatische Prüfung bleibt an.

Fable-Faktennotiz (matter.js `db91886c`, `SUM` = `packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts`):
- Periodische Prüfung: erste nach 5 min + 0–299 s (SUM:284-293), dann alle 24 h (SUM:359-372, :2146-2147). go-fabric spiegelt das bereits (`controller/internal/updates/manager.go:560-611`). Der Server schaltet nur mit `--disable-auto-subscription` auf `CheckOnRequestOnly` (`go-fabric-server/internal/daemon/ota.go:87-89`).
- `knownUpdates` (SUM:2256) liegt nur im Speicher und hat keinen Getter. Gelesen wird es nur in `queryUpdates` (SUM:854). Bei einem leeren Ergebnis wird es nicht geleert (SUM:886-888), beim Fehlschlag eines Produkts bleibt es stehen (SUM:851-865). go-fabrics `known` (`manager.go:384`) hat denselben Lebenslauf.
- connectedhomeip ist hier keine Autorität (kein Cache für verfügbare Updates).

### Angenommene Entscheidungen U-OTA-1

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Wo liegt der Zustand? | Manager / Host / UI | Manager (`controller/internal/updates`) | besitzt `known` und dessen Lebenslauf bereits; ein Stand für alle Hosts | gering vor v1.0.0 |
| Form | Getter + Events / nur Events | `SoftwareUpdates.AvailableUpdates()` als Snapshot (Form wie `QueuedUpdates`), je Peer: Info, Stand der Knotenversion, `CheckedAt`, letzter Prüffehler | Hosts lesen nach einem Neustart ohne erneute Prüfung | Break des neuen Getters |
| Persistenz | Pflicht / optionaler Port | optionaler Port neben `ConsentStore` | ohne Port bleibt es beim matter.js-Verhalten; Muster von ConsentsPersist | gering |
| Invalidierung | wie matter.js / ehrlicher Cache | verwerfen, sobald die Knotenversion die gefundene Version erreicht (NodeChanged und beim Wiederherstellen), und bei einer erfolgreichen leeren Prüfung des Produkts; behalten, wenn die Prüfung fehlschlägt; Abschluss und Löschen wie bisher | ein lesbarer Cache darf keine veralteten Updates zeigen; Fehlschläge behalten den alten Stand wie matter.js | gering |
| Ereignis | neue Art / nur Snapshot | neue Art pro Peer: Update zurückgezogen | Hosts pushen ohne Polling, symmetrisch zu `UpdateAvailable` | additiv |
| Intervall | neu / unverändert | unverändert (24 h, `CheckEvery`, `CheckOnRequestOnly`) | bereits matter.js-Parität | — |
| by_design | — | neue Zeile *Ahead of matter.js* `BD-Matter-OTAManager-KnownUpdatesKept`, Marker SUM:2256, :854, :886-888 | Getter, Persistenz und Invalidierung gehen über matter.js hinaus | — |

Folgen: go-fabric-ui, `GET /controller/updates` liefert die verfügbaren Updates und `checked_at` (Contract-Bump), das browserlokale `lastCheck` entfällt. go-fabric-server verdrahtet einen dateibasierten Store, hebt beide Abhängigkeiten an und macht ein Release.

Issue: go-fabric#733.

Ergänzte Entscheidungen U-OTA-1 (Koordinator, nach dem Bericht der Umsetzung):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Wer verdrahtet den Store? | Host (Server, Datei) / Modul (Controller-Datenbank) | Modul: Settings-Schlüssel `controller.ota.available`, wie die Consents; `Controller.Erase` entfernt ihn | Jeder Host bekommt das Verhalten ohne eigenen Code, und Updates und Consents leben am selben Ort. Damit entfällt der Store im Server, dort bleibt nur der Versionssprung. | gering |
| Events beim Wiederherstellen? | `UpdateAvailable` für jedes wiederhergestellte Update / keine | keine | Hosts lesen nach dem Start den Getter. Ein Event würde einen Fund melden, den es nicht gab. | additiv |
| Bereinigung von #737 vor dem Release (Owner 2026-12-09: „mit in das Release, Rebase auf #738, bereinigen“) | Commits wie sie sind / zwei Commits (Notizen, Funktion) | zwei Commits auf `followup-statuscheck-d6g`; Patch Datei für Datei gegen den alten Branch verglichen (15 Dateien, 1391 Zeilen, gleich); citecheck-/reachability-Artefakte neu erzeugt statt übernommen; der ci.yml-Schritt „upload the regenerated snapshot“ (56c1ec002) entfällt | der Schritt war ein Ausweg für einen lokalen OOM und gehört nicht zu #733; `make reachability` läuft lokal | gering: Commit 56c1ec002 neu anwenden |
| Knoten bei der Prüfung schon auf der gefundenen Version oder höher (Review M1, Fable-Verdikt und Opus-Review 2026-12-09) | `updateAvailable` wie matter.js melden / unterdrücken; Einreihen behalten / unterdrücken | `UpdateAvailable` unterdrückt, Einreihen bleibt | matter.js meldet `updateAvailable` (SUM:931-932, über :1257-1258) ohne Versionsvergleich; hier bleibt `UpdateAvailable` die Kante des Eintritts in `AvailableUpdates()`. `#queueUpdate` (SUM:1266-1292) liest nur den Consent (`#targetOf` :518-523, `#retarget` :487-507), nie die Knotenversion; das Einreihen (:927-930) ist unverändert gespiegelt | gering: eine Bedingung |
| Produktwechsel zur Laufzeit (Review M2, Fable-Verdikt und Opus-Review 2026-12-09) | nur Version vergleichen / ein Prädikat für Wiederherstellen und Laufzeit | ein Prädikat `stillApplies(update, basicInfo)`: zuerst vid/pid, dann Version; `loadAvailable` verwirft still, `NodeChanged` zieht mit Grund zurück | eine Version eines anderen Produkts sagt über dieses nichts; Wiederherstellen und Laufzeit urteilen gleich. `Registry.OnNodeChanged` feuert bei jedem angewandten Read/Report (`controller/client/structure.go:355-356`, `emitPendingStructureEvents` ohne Bedingung; `node.go:380-381`), also auch bei vid/pid — kein zusätzlicher Auslöser nötig | gering |
| Zusätzlicher Gürtel: leere Prüfung zieht Updates eines anderen Produkts zurück (Review M2, optional) | ja / nein | nein | `NodeChanged` sieht jeden Report, der Wechsel wird dort erkannt; `TestAvailableUpdatesOtherProductUntouched` hält bewusst fest, dass eine Prüfung ein fremdes Produkt nicht berührt | gering: eine Bedingung in `productHasNoUpdate` |
| Unlesbarer gespeicherter Eintrag (Review L2) | wie I/O-Fehler (nie mehr speichern) / verwerfen und überschreiben | neuer Sentinel `softwareupdate.ErrAvailableUpdatesUnreadable`; der Store meldet ihn, der Manager warnt (`ota.manager.available_unreadable_dropped`), startet leer und überschreibt mit dem ersten Speichern | der Manager kennt das Format eines Host-Stores nicht, der Sentinel ist der Vertrag des Ports. Der Controller-Store meldet jeden `json.Unmarshal`-Fehler als unlesbar, nicht nur `*json.SyntaxError`/`*json.UnmarshalTypeError`: der Wert ist dann schon gelesen, auch ein unparsbares `checkedAt` (`*time.ParseError`) ist Inhalt; `GetSetting`-Fehler bleiben I/O | additiv (neuer Sentinel) |
| Ereignisreihenfolge (Review L3) | Events nach dem Save / vor jeder Freigabe von `m.mu` in die Beobachter-Queue | vor jeder Freigabe: Events in `m.events` (statt Closures in `m.post`), `unlock` hängt sie unter `m.mu` an die Queue der Beobachter (eigenes Lock, blockiert nie, wie schon `transferProgress`); `m.post` trägt nur noch Arbeit wie `Disarm` | die Reihenfolge folgt der Lock-Reihenfolge, die Zusage von `Observe` (`controller/software_updates.go:44`) gilt auch mit einem synchronen Save; deterministischer Test `TestAvailableUpdatesEventsKeepTheLockOrder` | gering |

## Kopplungsbericht (Konzept v14, Owner 2026-12-14) → v0.40.0

Konzept `docs/history/concept-v14-pairing-report.md`, Fakten `notes/reads/2026-12-14-fact-pairing-report.md`, Brief `notes/briefs/brief-pairing-report-a.md`. Owner-Entscheidungen: beide Rollen (Controller zuerst), zwei Fassungen (voll/öffentlich), sofort, Release v0.40.0, Konsumenten-Migration v0.37.0 entfällt.

### Angenommene Entscheidungen

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Ort | in `diag` / `pairreport` / allgemeiner Rahmen | `diagreport` mit `Kind` (Owner wählte den Rahmen, 2026-12-14; Name meine Wahl) | ein Mechanismus für alle Vorgänge (Konzept §H); `diag`/`diagevent` bleiben Momentaufnahme und Ereignisring, der Name reiht sich ein | Paket-Umbenennung, Bruch |
| Umfang v0.40.0 | Rahmen + Koppeln / + Erreichbarkeit / alle Arten | alle Arten (Owner; meine Empfehlung war Rahmen + Koppeln, um das Release klein zu halten — Gründe auf Record) | — | — |
| Katalog | 12 grobe / ~25 feine Codes | fein (Fakten-Notiz §2) | ein Code je Verantwortung und Nutzerschritt; die UI gruppiert | Codes zusammenlegen = Bruch im Schema |
| Debug-Mitschnitt | nur auf Wunsch / immer während eines Versuchs | immer | Kopplungen sind selten; der Fehlschlag ist nicht wiederholbar | Option nachrüsten |
| Bereinigung des Logs | Regex über Text / typisierte Attribute an der Quelle | Attribute | Regex verfehlt freie Texte (Fakten-Notiz §3.2) | gering |
| Aufbewahrung | Speicher / persistiert | letzte 20 persistiert, Erfolge kompakt | nach einem Fehlschlag wird oft neu gestartet | Store-Schlüssel entfernen |
| Diagnosetexte | im Modul / in der UI | Codes + englische Standardtexte im Modul, Übersetzung in der UI | Einordnung an einer Stelle, Sprache bei der Oberfläche | gering |
| Issue-Ziel | fest / vom Host | Host konfiguriert die URL | das Modul kennt kein Repository | gering |

Ergänzte Entscheidungen PR-A (Umsetzung, Controller-Seite, Rahmen + `pairing`):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Rumpf je Art | ein Feld je Art (`Report.Pairing *Pairing`) / generisches `Body any` / `json.RawMessage` | ein Zeigerfeld je Art, `omitempty` | typisiert für Hosts und `Parse`, additiv je neuer Art, kein Typ-Switch beim Leser | Feld entfernen = Schemabruch |
| Klassifikator | Funktion je Art / Schnittstelle `Classifier{Kind, Classify}` mit Registry, `Classify` verteilt nach `Kind` | Schnittstelle, nur `pairing` registriert; unbekannte Art → `internal` | spätere Arten tragen nur Rumpf + Klassifikator bei (Konzept §H) | gering |
| Codes über Arten | je Art eigener Namensraum / global eindeutig | global eindeutig, `Codes(kind)` listet je Art | eine UI-Übersetzungstabelle, kein Präfix nötig | Umbenennung = Schemabruch |
| Verantwortung | eine Partei / Haupt- + Nebenpartei | `Responsibility` + `Shared` | der Katalog (Fakten-Notiz §2) nennt bei 7 Codes zwei Parteien; die UI zeigt die erste | Feld entfernen |
| Bericht-ID am Fehler | neuer Fehlertyp je Fehlerklasse / ein Wrapper `*diagreport.Error{ReportID, Err}` / ID nur im Trace | Wrapper, `Error()` = Text der Ursache, `Unwrap` | `errors.Is/As` unverändert, Text unverändert; der Host kommt ohne Listensuche zum Bericht. `errors.As(err, &*diagreport.Error)` statt Typvergleich auf der obersten Ebene ist die einzige sichtbare Änderung (CHANGELOG `### Changed`) | Wrapper entfernen = Bruch für Hosts, die `ReportID` lesen |
| Fassade | `DiagnosticReports(kind)`/`DiagnosticReport(id)`/`OnDiagnosticReport` / Bericht im Rückgabewert von `Pair` | Getter + Beobachter wie vorgegeben, dazu `AddDiagnosticSection(kind, src) (remove)` für §I.3 | ein Ort für alle Arten; `Pair`s Signatur bleibt | gering |
| Bericht ohne Schritt | immer / erst ab dem ersten Schritt | erst ab dem ersten Schritt | ein abgelehnter Code (`ErrConfiguration`) ist ein Argumentfehler, kein Vorgang; 20 Plätze nicht mit Tippfehlern füllen | gering |
| Nachrichtenquelle | öffentlicher Beobachter an `client/exchange` / interne Naht `internal/exchangeseam.ObserveMessages` | interne Naht | keine neue öffentliche API an der Austauschschicht; nur der Controller braucht sie | gering |
| BLE-PASE-Nachrichten | mit beobachten / Lücke | mit beobachten (Owner 2026-12-14: „so vollständig wie möglich“): der Rekorder hängt sich an den Austausch-Manager des BTP-Kanals (`ble.Channel.Exchanges`), alles darauf gehört dem Versuch; Test `TestPairingReportOverBLE` über die Test-Naht `WithoutIPSearch` | — | Beobachter entfernen |
| Unbeantwortetes vs. beantwortetes Sigma1 (Fable 2026-12-14) | alles ohne Sigma2 → operational-not-discovered / nach Signal trennen | NoSharedRoot → failsafe-expired, Busy (chip `CASEServer.cpp:122`) → device-busy, anderer StatusReport oder Sigma2 gesehen → internal mit Evidenz, gesendet und unbeantwortet → operational-no-response, kein Sigma1 → operational-not-discovered | ein beantwortetes Sigma1 ist kein Auffindungsproblem | gering |
| Log-Zuordnung | nur Datensätze mit Bericht-Attribut / alle während eines Versuchs | Attribut `diag_report` bindet an einen Versuch; Datensätze ohne Attribut gehen an alle laufenden Mitschnitte | Hintergrundarbeit (mDNS, Registry) während des Versuchs ist oft die Ursache; parallele Versuche sind selten | gering |
| Aufbewahrung | nur Speicher / Store-Settings | beides: Speicher + `controller.diagreport.index` / `controller.diagreport.report.<id>`, 20 je Art (`KeptDiagnosticReports`) | übersteht den Neustart nach dem Fehlschlag | Schlüssel löschen |
| Salz des öffentlichen Hashes | aus der ID abgeleitet / zufällig, im vollen Bericht gespeichert | zufällig, nur im vollen Bericht, nicht im öffentlichen | wer nur den öffentlichen Bericht hat, kann Hashes nicht über eine Wortliste rückrechnen; dieselbe Fassung bleibt reproduzierbar | gering |
| Größengrenze | Kompaktform messen / eingerückte Ausgabe messen | eingerückte Ausgabe (`JSON` schreibt eingerückt), 2 MiB, Mitte von Log und Nachrichten zuerst | die Grenze gilt für die Datei, die der Nutzer anhängt | gering |
| Ökosystem-Tabelle (§I.5) | keine / feste Vendor-ID-Tabelle | feste Tabelle in `diagreport.EcosystemOf` (0xFFF1–4 test, 0x1349 Apple, 0x6006 Google, 0x1217 Amazon, 0x110A Samsung) | Ankerwerte zu prüfen (Frage an Fable/Owner) | Tabelle ändern additiv |
| Fabrics im Controller-Bericht | alle Fabrics des Geräts lesen / nur die eigene | nur die eigene (RCAC-VendorID als Admin- und Root-VendorID); fremde Fabrics liefert die Probe-Welle F | ein zusätzlicher Read im Kopplungspfad verlängert jeden Versuch | additiv |
| Sonden (§I.4) | jetzt / Welle F | nur Typ `Finding{Probe, OK, Diagnosis}` und Darstellung; keine Sonde | Auftrag | — |
| Host-Abschnitte (§I.3) | `contract/`-Port / Funktionswert an der Fassade | Funktionswert `diagreport.SectionSource`, 2 s Frist, Panik eingefangen, Attribute und Text gescrubbt; die öffentliche Fassung redigiert erneut | Auftrag; kein Port, der den Host-Takt ins Modul zieht | gering |
| Schritt-Daten | Kommissionierer liefert Fehler nur als `error` / typisierte `commissioner.Step.Data` | `Step.Data *StepData` (Review #787 L13: nicht `Evidence`, das Wort gehört `Diagnosis.Evidence`; `Data` spiegelt `diagreport.Step.Data`, in das es fließt) (öffentliches Feld, additiv) | der Klassifikator liest NetworkingStatus, NOC-Status, Fabric-Zähler und Attestierungsbefunde, die im Fehlertext verloren gehen | Feld entfernen = Bruch |

Ergänzte Entscheidungen Review #787 (13 Befunde, Fable-Korrekturen zu 1–6):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Beantwortetes PASE, späterer Fehler (H1) | Reach-Familie / durchfallen | `!stage && answered` → durchfallen; PASE-Schritt nach ParamResponse → `pase-no-response` mit eigener Evidenz; StatusReport General 0 ignoriert | ein beantwortetes PASE ist kein Erreichbarkeitsproblem; ein Busy eines verlorenen Kandidaten erklärt keinen späteren Fehler | gering |
| Attestierungsschritt ohne Befund (M2) | immer Attestierung / nur mit Art oder Befund | nur bei `KindAttestationRejected`, `KindAttestationValidation` oder aufgezeichneten Befunden; `Rejected` ohne Befund bleibt `attestation-invalid` (fail-closed) | ein Timeout ist kein Fälschungsverdacht | gering |
| Reconnect-Zuordnung (M3) | Sigma-Opcodes jedes Peers / gewählte Adressen | neue interne Naht `exchangeseam.ObserveContactAttempts` (client/peer meldet jeden Kontaktversuch mit Knoten und Adresse); der Rekorder nimmt nur die Adressen des kommissionierten Knotens, solange 18.1 läuft; sichere Sitzungen des Knotens bleiben | ein Sigma1 ist nach Inhalt nicht zuzuordnen | Naht entfernen |
| Öffentliche Attribute (M4) | Sperrliste / Erlaubnisliste | Erlaubnisliste: Schlüssel mit Identitätsklasse → Hash; beschreibende Schlüssel (`err`, `reason`, `step` …) und Zahl/Bool/Dauer bleiben; alles andere → Hash `v-…`; gilt auch für Host-Abschnitte (Text bleibt, gescrubbt) | ein später hinzugefügter Schlüssel bleibt verborgen, bis er eingeordnet ist | Liste erweitern |
| Thread-Netzname, Extended PAN ID (M4) | nicht aufzeichnen / im vollen Bericht, öffentlich gehasht | im `Input` (`thread_network_name`, `thread_ext_pan_id`), öffentlich gehasht wie die SSID; Log-Schlüssel `name` → `network_name` | dieselbe Behandlung wie die SSID | Felder entfernen = Schemabruch |
| Host-Abschnitte (M5) | sequentiell mit ctx / eigene Goroutine je Quelle | Goroutine je Quelle, gepufferter Kanal, `observe.Contain` in der Goroutine, späte Ergebnisse verworfen, eine nie zurückkehrende Quelle lässt ihre Goroutine zurück (geloggt `section_late`) | ein Host, der ctx ignoriert, hält den Bericht nicht auf | gering |
| Speichern (M6) | Index unter mu, außerhalb geschrieben / Speicher-Mutex | `saveMu` über persist, Index darin unter `mu` berechnet; `mu` nie über Store-I/O | der zuletzt geschriebene Index ist der letzte Stand | gering |
| Unlesbarer Bericht beim Laden (L7) | New scheitert / überspringen | überspringen mit Log | ein beschädigter Bericht darf den Controller nicht stoppen | gering |
| Beobachter unter Austauschsperre (L8) | nach dem Unlock melden / Doku korrigieren | Doku: eine gesendete Nachricht wird unter der Sperre ihres Austauschs gemeldet (Senden und Aufzeichnen sind dort ein Schritt); `rec.progress` liest den Knoten vor `rec.mu` | ein Verschieben hinter den Unlock bräuchte das Ereignis durch alle Aufrufer von `transmitLocked` | gering |
| Ersatz-Salz (L9) | aus der ID / zufällig | zufällig | ein aus der öffentlichen ID ableitbares Salz macht die Hashes rückrechenbar | — |
| Abbruch (L10) | Outcome oder Fehlerart / nur Outcome | nur `Outcome == cancelled` | ein interner `context.Canceled` ist kein Abbruch des Aufrufers | gering |
| Ungebundene Log-Zeilen (L11) | an alle / binden und scrubben | `commissioner.Options.Logger` (neu, additiv) bindet PASE und Flow an den Versuch; ungebundene Zeilen gehen an alle laufenden Rekorder, zuvor mit den Geheimnissen aller Versuche gescrubbt; `diag_report` zählt auch in einer Gruppe | Handshake und Austausch des geteilten Managers sind nicht je Versuch erreichbar | Feld entfernen = Bruch |
| Fit über Log und Nachrichten hinaus (L12) | aufgeben / weiter kürzen | Host-Abschnitte, dann Schritt-Daten (letzter zuerst), danach Kürzung `over-limit` mit dem Überschuss in Bytes; keine Rundengrenze, jede Runde kürzt | nie stilles Aufgeben | gering |
| Salz im vollen Bericht (L13) | weglassen / mitliefern, dokumentiert | mitliefern: ein später aus dem gespeicherten vollen Bericht erzeugter öffentlicher Bericht trägt dieselben Hashes; dokumentiert (Feld, Leitfaden), dass ein geteilter voller Bericht die Hashes verknüpft — geteilt wird der öffentliche | der volle Bericht zeigt die Werte ohnehin | Feld weglassen |
| `==`-Vergleich des Pair-Fehlers (L13) | — | CHANGELOG-Migration: `errors.Is`/`errors.As` statt `==` und Typzusicherung | — | — |

Ergänzte Entscheidungen PR-B (Geräteseite, Brief `notes/briefs/brief-pairing-report-b.md`, Fakten `notes/reads/2026-12-14-fact-pairing-report-node.md`):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Wi-Fi-Status auf dem Draht (PR-B) | typisiert (ESP32-Form) / UnknownError + 802.11-Grund (chip Linux, heutiger Treiber) | unverändert; der Bericht hält Status, errorValue und Supplicant-Grund fest | Verhaltensänderung gegenüber Ökosystemen gehört nicht in einen Diagnose-PR; typisierte Werte sind eine eigene Frage | gering |
| Rollenname | Brief „commissionee“ / PR-A `RoleDevice` | `RoleDevice` (`"device"`) behalten, Rumpf heißt `Commissionee` | PR-A hat die Rolle bereits veröffentlicht; eine Umbenennung wäre ein Schemabruch ohne Gewinn | Umbenennung = Bruch |
| Rumpf | `Pairing` erweitern / eigener Zeiger `Report.Commissionee` | eigener Zeiger, `omitempty` | Controller- und Geräteseite haben keine gemeinsamen Felder; die Regel „ein Feld je Rumpf“ aus PR-A gilt | Feld entfernen = Schemabruch |
| Signalweg | öffentliche Beobachter je Paket / eine interne Ereignisart `internal/pairsignal` mit `Sink` | intern: Bridge über `bridgeseam.SetPairingSink`, `cluster/core` über `coreseam.ObserveFailSafe`/`ObserveWiFiConnect` | keine neue öffentliche API für ein Diagnose-Detail; ein Ereignistyp für alle Erzeuger | Naht entfernen |
| Fenster-Schließgrund | intern / öffentlich am Fenster | öffentlich: `bridge.WindowCloseReason`, `WindowState.CloseReason`, `CommissioningWindow.CloseFor` | der Grund ist auch für Hosts, die das Fenster beobachten, nützlich; jeder Aufrufer setzt ihn (Fakten §1.1) | additiv; Entfernen = Bruch |
| Fail-safe-Ursache | am gemeinsamen Ende ableiten / an jedem Einstieg setzen | an jedem Einstieg (`expireLocked` Timer/kumulativ, ArmFailSafe(0), `completeCommissioning`, `expireNowLocked(cause)`: shutdown, revoked, fabric-removed) | nach dem gemeinsamen Pfad ist die Ursache nicht mehr bekannt (Fakten §1.4) | gering |
| BTP-Beobachter | intern / öffentlich `btp.Options.Observer` + `btp.CloseReason` | öffentlich (additiv) | `transport/btp` ist ein öffentliches Paket ohne Seam-Zugang; die typisierten Gründe (chip-Namen) sind auch für andere Nutzer des Peripherals nützlich | Option entfernen = Bruch |
| Kommandos | je Server einhaken / einmal nach `HandleInvokeRequest` | einmal im Invoke-Pfad der Bridge für Endpoint 0 und die vier Inbetriebnahme-Cluster; der Knoten liest nur Skalare (`node/diagreport_commands.go`) | ein Einhängepunkt, Antwort und Anfrage zusammen | gering |
| Wi-Fi-Ergebnis | Treiber umhüllen / am Server-Rückgabepunkt | am Server (`coreseam`), weil `node/wifi_driver.go` den Treiber bewusst unverpackt weitergibt (optionale Schnittstellen) | Attribute werden beim Rollback geleert (Fakten §3) | gering |
| Berichtsschnitt | ein Bericht je Fenster / je Versuch + Fensterbericht | je Versuch (BLE-Verbindung oder PBKDFParamRequest bis Fail-safe-Ende) und ein Fensterbericht nur bei `timeout` und `failed-attempts`; abgelehnte PASE-Anfragen nur in der Versuchsliste | der Nutzer braucht den Grund des gescheiterten Versuchs sofort, nicht erst beim Fensterende; abgelehnte Anfragen würden die 20 Plätze füllen | gering |
| PASE-Leerlauf | Bridge-Claim-Ablauf abwarten / eigener 60-s-Zeitgeber | eigener Zeitgeber (`paseIdle` 60 s) | die Bridge bemerkt den Claim-Ablauf erst bei der nächsten Anfrage | gering |
| Erstes Abo | Schritt / Beobachtung | Beobachtung mit 30 s Wartezeit nach CommissioningComplete (Fakten §1.6) | kein Abo darf den Versuch scheitern lassen | gering |
| Neustart im Fail-safe | weglassen / Marker-Setting | Marker `node.diagreport.running` beim Scharfschalten, gelöscht beim Speichern; ein Start mit Marker hält einen `cancelled`-Bericht mit Ende `restart` | die einzige Ursache, die nach dem Prozessende nicht mehr beobachtbar ist | Schlüssel löschen |
| Erweiterung nach Attestierung | nach Zeit / nach Kommandofolge | nach Kommandofolge (ArmFailSafe > 0 nach AttestationRequest) | gleiche Zeitstempel unter einer Testuhr; die Reihenfolge ist das Signal | gering |
| Wi-Fi-Gründe | nur chips drei Auth-Gründe / plus 15 (4-Wege-Handshake-Timeout) | plus 15 → `network-auth-failed` | Fakten §3 Urteil 2: ein falsches WPA2-Passwort zeigt sich als 4-Wege-Timeout; ESP32 ordnet es AuthFailure zu | gering |
| Gemeinsamer Code | im Controller lassen / `internal/diagrecord` | `internal/diagrecord` (Hub, Handler, Bounded, Secrets, Environment, Keeper mit Rollen-Präfix); Controller darauf umgestellt | „ein Ort für gemeinsamen Code“ (Brief §3) | gering |
| Diskriminator eines erweiterten Fensters öffentlich | hashen / weglassen | weglassen | ein 12-Bit-Wert ist per Hash nicht verborgen | gering |
| mDNS-Anfrage-Hinweis | jetzt / später | später: `Advertisement.Queries` bleibt `nil` („unbekannt“), der Klassifikator sagt das | der Responder hat keinen Beobachter; eine öffentliche mDNS-API für einen Hinweis lohnt den PR nicht | additiv |
| BTP-Beobachter als Feld (CI apidiff) | `func`-Feld (Options nicht mehr vergleichbar, Bruch ankündigen) / Setter / Schnittstellenfeld `btp.Options.Observer` | Schnittstellenfeld `Observer` mit `ObserveBTP(Event)` | Schnittstellentypen sind vergleichbar: `Options` bleibt vergleichbar, kein Bruch; ein Setter bräuchte ein zustandsbehaftetes Objekt, das `Accept` nicht hat; kein `ObserverFunc`-Adapter, weil ein Funktionswert in der Schnittstelle `==` zur Laufzeit scheitern ließe | gering (additiv) |
| Bridge-Feld für die Senke (CI Feldzähler) | Ratsche anheben / in eine Komponente | in `commissioningGate` (`gate.signals`) | ADR 0005: Zustand gehört in eine Komponente; die Inbetriebnahme-Signale gehören zur Inbetriebnahme-Pforte | gering |
| Berichte bei Forget/Reset (CI keyed roots) | in `keyedSettingRoots` / ausnehmen | ausnehmen: `node.diagreport.` ist nach Berichts-ID geschlüsselt, nicht nach Endpunkt; `FactoryReset` löscht die Settings-Tabelle und damit die Berichte | ein Eintrag in der Liste würde `node.diagreport.<Endpunkt-Schlüssel>` löschen, das es nicht gibt | gering |
| Fremde Fabric vor AddNOC (Review H1) | jede Fabric / nur die von AddNOC hinzugefügte | Sigma1, CASE-Fehler, CASE und Abo erst nach AddNOC, CASE und Abo nur für dessen Fabric; Sigma1 und CASE-Fehler tragen keine Fabric (der Responder kennt sie bei Sigma1 nicht), sie zählen ab AddNOC | eine Mehrfach-Admin-Inbetriebnahme, während Fabric 1 sich neu verbindet, darf nicht als „operativ“ erscheinen | gering |
| AddNOC-Fabric | nur `opcredsdef.NocResponse` / auch `core.NOCResponse` | beide: der Server antwortet mit seinem eigenen Typ; ohne ihn blieb die neue Fabric 0 | — | — |
| Neustart nach CommissioningComplete (Review H3) | Marker löschen / auf „commissioned“ umschreiben | umschreiben (mit AdminVendorID): ein Neustart in der Abo-Wartezeit hält einen `succeeded`-Bericht | Löschen verlöre den Bericht ganz | gering |
| Diskriminator der Anzeige öffentlich (Review M4) | hashen / weglassen | `Advertisement.Discriminator` wird `*uint16`, im öffentlichen Bericht `nil` | wie beim Fenster-Diskriminator; ein Zeiger unterscheidet „0“ von „weggelassen“ | Schemaänderung vor dem ersten Release des Felds |
| Streuende BLE-Ereignisse (Review M5) | am IP-Versuch / auf Fensterebene | `Commissionee.WindowBLE`: Ereignisse ohne BLE-Versuch; der Funkzustand eines IP-Versuchs ist immer `ip` | ein fremder Zentral-Abbruch ist kein Transportfehler des Versuchs | gering |
| Fensterzustand (Review M6) | Live-Snapshot im Hook / Zustand des Übergangs | Zustand unter der Sperre beim Übergang genommen, über `bridgeseam.OnWindowTransition` gereicht; `OnTransition` bleibt `func()` | beim Ersetzen läuft der Schließ-Hook, wenn das neue Fenster schon offen ist | gering |
| Erfassungsstufe (Review L9) | ganzes Fenster Debug / ab Versuchsbeginn | Fenster ohne Versuch: Info in einen Ring von 200; ab Versuchsbeginn Debug, der Ring als Anfang; `diagrecord.Hub.AddAt` je Rekorder | ein offenes Fenster (bis 48 h) schaltete sonst Debug-Logging des ganzen Knotens ein | gering |
| Wi-Fi-Zugangsdaten vor der Behandlung (Review L10) | nach der Antwort / vorher | neue Signalart `pairsignal.Secret` vom Wi-Fi-Server vor `addOrUpdate` | eine Log-Zeile der Behandlung selbst wäre sonst ungescrubbt | gering |
| PASE-Schließen beendet den Fail-safe (F-db91886c-19, Owner: eigener Commit in #788) | nur aufzeichnen / spiegeln | spiegeln: CloseSession des Peers auf einer PASE-Sitzung beendet einen über PASE scharfgeschalteten Fail-safe sofort mit Rollback, Ursache `session-closed` | matter.js `FailsafeContext.ts:77-86`, chip `CommissioningWindowManager.cpp:623-637`; vorher lief er bis zum Timer | Rücknahme = Parität verlieren |
| Auslöser | jede Freigabe der PASE-Sitzung (chip) / nur CloseSession des Peers (matter.js) | nur CloseSession des Peers | matter.js ist der Maßstab; ein BLE-Abbruch beendet den Fail-safe in keinem der beiden (Fakten §1.4) | gering |
| Über CASE scharfgeschaltet (**Owner-Entscheidung 2026-12-14**, Sicherheitspfad) | wie matter.js auch beenden (der Kontext hängt an der scharfschaltenden Sitzung, auch CASE, `FailsafeContext.ts:54`, `:85`) / wie chip unberührt | wie chip unberührt (`failSafeOverPASE`) — bewusste Abweichung von matter.js, `by_design.md` BD-chip-FailSafeEndsOnPASECloseOnly | ein CASE-Schließen eines Administrators darf seine Netz- oder NOC-Änderung nicht zurückrollen; matter.js’ eigener Kommentar (:77-78) spricht von der PASE-Sitzung; deckungsgleich mit Entscheidung 42. Rest: ohne PASE-Sitzungs-ID beendet das Schließen einer neu scharfschaltenden PASE-Sitzung B den von A begonnenen Fail-safe (wie chip) | Rücknahme = auch CASE-Schließen beendet den Fail-safe |
| Weg zum Fail-safe (CI apidiff, erneut geprüft) | optionale Erweiterungsschnittstelle per Typzusicherung / `bridge.FailSafeExpirer` erweitern | erweitern um `ExpireFailSafeOnPASEClosed` (CHANGELOG Changed nennt `FailSafeExpirer.ExpireFailSafeOnPASEClosed`, mit Migration) | eine optionale Schnittstelle ließe einen Host-Expirer ohne die Methode still ohne das Paritätsverhalten — auf einem Sicherheitspfad soll der Compiler die Lücke melden; vor v1.0.0 ist der Bruch erlaubt, kein Konsument implementiert die Schnittstelle | gering |
| Reihenfolge beim PASE-CloseSession (CI-Regression `TestSessionAndSubscriptionDiagnostics`) | Sitzung schließen, dann Fail-safe beenden / umgekehrt | erst Fail-safe beenden (Rollback läuft vollständig), dann die Sitzung schließen | wie matter.js (`NodeSession.ts:406-409`: closedByPeer vor dem Sitzungsverlust); sonst wartet der Kommissionierer nur auf das Verschwinden der Sitzung und sein nächstes PASE trifft den noch laufenden Rollback, dessen `closePASESessions` die neue Sitzung schließen kann | gering |

Ergänzte Entscheidungen Welle C (`reachability`, Brief `notes/briefs/brief-diagreport-c-reachability.md`, Fakten `notes/reads/2026-12-14-fact-reachability-report.md`):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Einstieg „Bericht jetzt“ | nur `DiagnosticReports` (Bericht entsteht nur automatisch) / ein Einstieg je Rolle | `Node.DiagnoseReachability(ctx, fabricIndex)` und `Controller.DiagnoseReachability(ctx, *client.Node)`; Ablage, Abruf und Beobachter bleiben die des Rahmens | der Host braucht den Bericht, wenn der Nutzer fragt, nicht erst beim nächsten Offline-Übergang; Name wie `DiagnoseMDNS` | Entfernen = Bruch |
| Klassifizieren erreichbarer Peers | nur fehlgeschlagene Berichte / auch erreichbare | auch erreichbare: `Classify` schließt nur bei anderen Arten einen Erfolg kurz | ein wieder erreichbarer Knoten erklärt den Vorfall (`peer-restarted`, `peer-address-changed`, `session-lost`) | gering |
| „Wahrscheinlich“-Urteile | im Text / Feld `Diagnosis.Likely` | Feld (additiv), Katalog-Tabelle `likelyCodes` | eine Oberfläche zeigt es ohne Textanalyse; `entry` bleibt unverändert (unbenannte Literale) | Feld entfernen = Bruch |
| Signalweg | eigene Senke / die Senke der Kopplung teilen | eine `pairsignal.Sink`, im Knoten auf beide Rekorder verteilt; neue Ereignisarten (Abo, Fabric-Abbau, DNS-SD) | ein Einhängepunkt in der Bridge (ADR 0005: kein Bridge-Feld) | gering |
| Räumungsgrund | aus dem Schließen ableiten / Haken am Sitzungsmanager | `operational.Manager.SetOnSessionEvicted` vor dem Schließen | nach dem gemeinsamen Schließen ist der Grund nicht mehr bekannt | additiv |
| DNS-SD-Beobachtung | Responder-Ereignisse öffentlich / intern über eine Naht | öffentlich `mdns.Responder.SetObserver` | `mdns` ist öffentlich, ohne Seam-Zugang; die Sendereichweite ist auch für Hosts nützlich | Entfernen = Bruch |
| Auslöser StartUp (Controller) | jedes StartUp / nur live oder nach einem Verlust | nur live oder nach einem Verlust | die Priming-Daten des ersten Abos tragen das Boot-StartUp | gering |
| §7.1 (Abo endet mit seiner Sitzung) | Befund eintragen / prüfen | geprüft: `node/security.go` verdrahtet `sessions.OnSessionClose(subs.CloseSession)`; kein Befund nötig | wie matter.js `NS:485-498` | — |
| Bericht nach Fabric-Entfernung | Fabric-Datensatz verwerfen / behalten bis die Indexnummer neu vergeben wird | behalten; ein AddNOC auf dieselbe Nummer beginnt einen neuen Datensatz | der Bericht muss nach der Entfernung noch den Entferner nennen | gering |
| Sigma1-Zuordnung (Review H2) | jede Sigma1 zählt für jede Fabric / Zuordnung über die Destination-ID | der CASE-Responder meldet nur den aufgelösten Fabric-Index (`pairsignal.Sigma1Resolved`, kein Geheimnis); die Sigma1 wandert in den Fabric-Datensatz, ein CASE-Fehler binnen 30 s vom selben Absender gehört zu ihr; NoSharedTrustRoots und nie aufgelöste Sigma1 bleiben ohne Fabric und zählen nur, wenn in der Zeit keine andere Fabric eine Session öffnete, dann als „likely“ | Mehrfach-Admin: ein anderer Controller darf weder den Offline-Bericht von X unterdrücken noch dessen Urteil werden; Faktennotiz §3.1 „no Sigma1 for this fabric“ | intern |
| Andere Fabrics im Bericht | nichts / Zählfeld / ihre Session-Öffnungen | nur die Session-Öffnungen anderer Fabrics (Index, Session-ID, ohne Knoten-ID und Adresse) | der Klassifizierer muss „andere Controller verbanden sich“ sehen; kein neues öffentliches Feld | intern |
| Peer-Adresse der Session (M3) | Bridge-Route nachschlagen / Adresse der zugeordneten Sigma1 | Adresse der Sigma1, die der Responder dieser Fabric binnen 30 s zuordnete (auch nachgetragen bei Resumption); vom Gerät geöffnete Sessions bleiben ohne Adresse | kein neuer Port in die Bridge; die Routenprobe läuft damit | intern |
| Beobachterform (M4/M5) | Einzelslot `Set…` / `On…` mit Stop-Funktion | `mdns.Responder.OnObserve` und `operational.Manager.OnSessionEvicted` mit `observe.Listeners`; mDNS-Ereignisse werden unter dem Lock gesammelt und nach `unlock()` ausgeliefert (Panik eingedämmt); der Recorder entfernt seine Beobachter bei `stop` | eine Form wie `OnSessionClose`; ein Host-Beobachter wird nicht überschrieben; kein Beobachter unter dem Responder-Lock | Bruch (vor v1.0.0 ohne Fenster) |
| Adresswechsel (M6) | ein Ereignis ohne Richtung / je Schnittstelle Gewinn oder Verlust | je Schnittstelle `ChangeGained`/`ChangeLost` gegen die Adressen der letzten Veröffentlichung; `mdns-announce-missing` nur nach einem Gewinn ohne Ankündigung auf dieser Schnittstelle; Ankündigungen ohne bekannte Instanz zählen knotenweit | Verlust schuldet Goodbyes, keine Ankündigung; keine falschen internen Defekte | intern |
| Controller-Adressen (M7) | globale Adresse→Knoten-Map / je Knoten, gedeckelt | je Knoten höchstens 8 Adressen mit Zeitpunkt, NoSharedRoot nennt den Knoten, der die Adresse zuletzt versuchte; Datensatz fällt bei Decommission/Delete | SLAAC-Rotation wächst nicht unbegrenzt, umgewidmete Adressen nennen den richtigen Knoten | intern |
| Neue Endgründe | weiter `fabric-removed`/`peer-cancel` / eigene Gründe | `noc-updated` (armiert die Offline-Prüfung, Code `fabric-noc-updated`), `subscription-limit` (beendet ohne Session-Close und ohne Wunsch des Abonnenten); `peer-cancel` markiert die Bridge vor `ClosePeer` bzw. dem Same-Session-Resubscribe ausdrücklich | Gründe ohne Raten; ein Terminate ist nicht automatisch der Abonnent | Werte in `diagreport` |
| Neustart-Urteil | `ReachStarted` genügt / Fabric bestand vor dem Start | `node-restarted` nur, wenn die Fabric vorhanden ist, seit dem Start kein AddNOC für sie kam und kein Controller verband | eine nach dem Start hinzugefügte Fabric ist neu, kein Neustart | intern |
| LIT-ICD offline | jeder `WaitingForDeviceDiscovery` schneidet / LIT schlafend ausgenommen | registrierter LIT-ICD vor seinem erwarteten Check-In schneidet nicht; der verpasste Check-In schneidet, wenn der Knoten nicht verbunden ist | Schlaf ist kein Ausfall | intern |
| Erholungsfenster (Controller) | StartUp im ganzen Ring / nur im Vorfall | StartUp zählt ab dem letzten Verlust vor der letzten Verbindung, sonst ab der vorigen Verbindung | ein früherer, schon erholter Neustart erklärt den jetzigen Vorfall nicht | intern |
| Kontaktfehlertext | Fehler in `ContactAttempt` tragen / Zweig entfernen | Zweig entfernt; die Routenprobe deckt die Kernel-Ablehnung ab | `ContactAttempt` trägt keinen Fehler, der Zweig war tot | intern |
| Freitext-Schwärzung | groß/klein-sensitiv / unabhängig | bekannte Kennungen werden ohne Rücksicht auf Groß-/Kleinschreibung ersetzt | Logzeilen drucken Knoten-IDs und Instanznamen klein | intern |
| PR-A-Race (CI) | Felder unter `closeMu` lesen / Stack aus `open()` übergeben | `pairRecorder.begin` bekommt den unter dem Closed-Gate gelesenen `stack` (jetzt mit `mgr`) | `Close` räumt die Felder ohne Leser-Lock; der Stack ist bereits sicher gelesen | intern |

Ergänzte Entscheidungen Welle D (`composition`, `command`, Brief `notes/briefs/brief-diagreport-d-composition-command.md`, Fakten `notes/reads/2026-12-14-fact-composition-command-report.md`):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Herkunft des Status | Ergebnis-Strukturen von `im`/`endpoint` um ein Feld erweitern / Spur im Anfrage-Kontext | Spur `internal/pairsignal.Trace` im Kontext (`WithTrace`, `MarkOrigin`, `MarkHandlerError`, `BeginHandler`), gesetzt an jeder Stelle, die einen Status erzeugt (im-Pforten, Dispatcher, Timed-Pforte der Bridge) | keine öffentliche API-Änderung an `im.InvokeResult`/`WriteResult` (apidiff), aufgezeichnet wo der Status entsteht (Brief); `pairsignal` liegt schon in der Fundament-Schicht, kein neues Paket für archcheck und README | gering |
| Herkunftsklassen | Brief-Liste / feiner | Brief-Liste; `message` für fabric-gebundene Anfrage ohne Fabric, InvalidTransportType, BUSY eines anderen Schreibers, DataVersionMismatch, InvalidAction; `validation` für Dekodier-/Schema-/Append-Fehler; `server` für typisierte Status eines Cluster-Servers und PersistWrite-Fehler; `host` für `contract.StatusError` und für ungetypte Fehler (`host_error`), auch wenn ein Server sie in FAILURE einpackt (Fehlerbaum bis zum Blatt) | onoff hüllt den Fehler des Host-Ports in `spec.Errorf(FAILURE, %w)`; ohne Blattprüfung hieße ein Host-Fehler „Server“ | gering |
| Zusätzlicher Code | nur die Liste des Briefs / `server-refused` | `server-refused` (O) für einen eigenen Status der Cluster-Logik, den keiner der Brief-Codes trifft; dazu `not-writable` und `data-version-mismatch` aus Fakten §B.4 | ohne ihn fiele ein Server-Status in `host-refused` oder in keinen Code | Code entfernen = Schemabruch |
| A.5-Zusatzcodes | aufnehmen / weglassen | `configuration-version-not-raised` und `partslist-unchanged-surface-changed` weggelassen | der Brief nennt acht Composition-Codes; beide sind interne Defektberichte unseres Ahead-Verhaltens | additiv |
| Fenster W | ausgehandelte MRP-Parameter der Sitzung / Moduldefaults | `max(2 s, MinIntervalFloor der lebenden Abos der Fabric) + 2 × MRP-Runde` bei den Moduldefaults (Idle 500 ms, 4 Wiederholungen, größter Jitter); ohne Abo 2 s; Neustart bei der ersten Änderung | die Signale tragen die Sitzungsparameter nicht bis zum Rekorder; Abweichung von §E.4 („per subscription from the session's negotiated MRP parameters“) dokumentiert im Leitfaden und in `CommandRecord.BudgetMS` | Signal um die Parameter erweitern |
| Budget `host-slow` | fester Wert / chip-Formel | Ack-Timeout + 2 s + Receipt-Timeout bei Moduldefaults (Fakten §B.2, O) | wie oben | gering |
| Zielattribut | jeder Befehl / Tabelle | Tabelle: OnOff Off/On/Toggle, LevelControl MoveToLevel(+WithOnOff), jede konkrete skalare, nicht geheime Schreibung; sonst kein Urteil (Fakten §E.4: „where unknown, the code is not raised“) | ein falsches Ziel wäre eine falsche Diagnose | additiv |
| Beobachtung | Abo-Report abwarten / Attribut lesen | Attribut über den Dispatcher lesen (InternalSubject), alle 250 ms bis W, höchstens 32 gleichzeitig | Fakten §E.4: der Zustand entscheidet, kein Report nötig | gering |
| Payload-Hash | ungesalzen / Rekorder-Salz | HMAC mit zufälligem Salz je Rekorder-Lauf; öffentlich erneut mit dem Bericht-Salz gehasht; Wert nur in der vollen Fassung, auf 512 Zeichen gekürzt, Geheimfelder schon vorher ersetzt | gleiche Payload = gleicher Hash innerhalb eines Laufs, keine Wörterbuchprobe ohne Salz | gering |
| Ring | global / je Endpunkt | je Endpunkt 32 Einträge, 256 Endpunkte (LRU), entfernte Endpunkte beim Reassemble verworfen; Subjekt einer entfernten Fabric geleert | Brief: begrenzter Ring je Endpunkt | gering |
| Automatischer Bericht | nie / bei Host-Fehler | bei `host`-Herkunft, Handler über Budget oder Ziel nicht gefolgt, höchstens einmal je Minute je Endpunkt (`TriggerHostFailure`) | Brief: „on a host-port failure“; die Rate schützt die 20 Plätze | gering |
| Endpunkt-Wiederverwendung | persistiert / im Speicher | im Speicher (1024 Nummern, 1024 Schlüssel) | ein Settings-Wurzelschlüssel müsste in `keyedSettingRoots` und beim Vergessen gelöscht werden; Wiederverwendung über einen Neustart bleibt ungesehen (Leitfaden) | Settings-Wurzel nachrüsten |
| Zustellung je Fabric | Abo-Zahl aus dem Erreichbarkeits-Rekorder / eigene Abo-Liste | eigene Abo-Liste aus denselben Signalen; „zugestellt“ = Report mit PartsList auf einem Abo, das bei der Änderung lebte, oder neues Wildcard-Abo danach (Priming) | keine Kopplung zwischen den Rekordern; `ReportDelivered.Parts` und `SubscriptionEstablished.Wildcard` neu im Signal | gering |
| ConfigurationVersion der Wurzel | im Test „erhöht“ erwarten / aufzeichnen wie bedient | aufzeichnen; ein hinzugefügter Endpunkt erhöht sie nicht (Fakten §A.1, beide Referenzen) | `BD-Matter-SurfaceChange-ConfigurationVersion` erhöht nur bei geänderter Oberfläche eines Endpunkts | — |
| Bridge-Zustand (ADR 0005) | Feld / keines | kein neues Bridge-Feld: die Spur reist im Kontext, die Signale über `gate.pairingSink()` | Feldzähler und Komponentenregel | — |
| `checkTimedGate` | Signatur ändern / Variante | `checkTimedGateLate` daneben (liefert die Verspätung); die Tests der alten Signatur bleiben | keine Testmigration für eine Diagnosezahl | gering |
| Test „nicht angewendet“ | echter Host-Port / Signal-Naht | `node.CommandSignal` (export_test) mit echtem Rekorder und echtem Attribut: onoff speichert den Wert, dem der Host zustimmt, kein echter Port lässt ihn unbewegt | Ausnahme von „echte Verdrahtung“, im Test begründet | gering |

| Q1 Fenster und Budget (Koordinator, Review) | Modul-Standardintervalle / Sitzungsparameter | geteilt: Budget mit dem beworbenen Leerlauf-Intervall des Knotens (Ack-Bein) und dem aktiven Intervall, das der Controller für die Sitzung angab (Empfangs-Bein; Fable-Nachlesung, chip ReliableMessageProtocolConfig.cpp:145-152, Session.cpp:76-79), je Eintrag, im Bericht das größte; W mit dem Leerlauf-Intervall der Gegenstelle, nachgeschlagen über die SessionID des Ereignisses (Ack-Bein), und dem aktiven Intervall des Knotens (Empfangs-Bein) | chip nimmt das Ack-Bein aus den beworbenen Intervallen der Gegenstelle und das Empfangs-Bein aus dem eigenen aktiven (Fable A1); `BudgetMS` bleibt ein Wert je Bericht (das größte der Einträge) | gering |
| Q2/M4 Ausgangslage nach dem Start | eigener Halter-Speicher / persistierte Oberflächen | aus den Oberflächen, die `announceSurface` ohnehin lädt (`compRecorder.seed`), vor deren Erhöhung; `CompChange.Restart` | kein zweiter Speicher; ein während des Stillstands entfernter Endpunkt und Identitätsänderungen über den Neustart bleiben unsichtbar (Settings kennen kein Auflisten) — im Leitfaden genannt | mittel |
| M1 Zustellung | jede Abo-Pfad ohne Endpunkt / Abdeckung der PartsList | Abdeckung je Abo (Cluster Wildcard oder 0x1D, Attribut Wildcard oder 0x0003; alle Endpunkte oder benannte), Zustellung nur durch einen Report, der nach der Änderung gelesen wurde (`owedReport.generated`), Priming jedes danach errichteten abdeckenden Abos | ein `*/0x0006/*`-Abo trägt keine PartsList; ein vor der Änderung gelesener Report trägt die alte | gering |
| M2 neuere Anfrage auf demselben Attribut | Wächter laufen lassen / beenden | beenden: `applied`, wenn das Attribut sich bewegt hatte, sonst `superseded` (neue Konstante `AppliedSuperseded`); eine Rückkehr zum Vorwert, die eine Controller-Anfrage selbst bewirkt (`contract.OriginCommand`/`OriginControllerWrite`), gilt ebenso als neuere Anfrage | On→Off ist normaler Gebrauch, kein Host-Fehler, kein automatischer Bericht | gering |
| M3 Kosten auf dem Anfragepfad | Vorlesen über den Dispatcher / nur zustandshaltende Server | Vorlesen und Beobachten nur bei Servern mit `contract.AttributeChangeNotifier` (laut Vertrag halten sie ihren Zustand selbst), direkt per `MatterRead`; Payload-Zusammenfassungen als `Event.Payloads`-Closure, Reachable-Lesen und Sitzungsnachschlag in der Rekorder-Warteschlange (256, Überlauf gezählt `command.signals`); `DiagnoseCommand` wartet auf die vorher eingereihten Signale | Aufzeichnung darf keine Host-E/A erzeugen | gering |
| L5 Beobachten statt Pollen | 250-ms-Poll / Änderungsmeldung des Servers | `OnAttributeChange` des Servers für die Dauer der Beobachtung, Fensterende per Timer; jede gemeldete Änderung zählt als Bewegung, auch wenn der Wert beim Lesen schon zurück ist | ein schnelles Hin und Zurück wird nicht mehr als „nicht angewendet“ verkannt | gering |
| L2 Markierungen je Element | Schlüssel (Endpunkt, Cluster, Element) / Index des Anfrageelements | Index (`pairsignal.Enter`), Zuordnung Antwortzeile→Element über `pairsignal.Answered`/`Trace.IndexOf`, Kappung gezählt (`Trace.Dropped`, Bericht `command.origins`) | zwei Datenelemente auf einem Attribut teilten sich Herkunft und Text | gering |
| L5 Herkunft der Gesamt-Ablehnung | immer `message` / aus der Spur | `pairsignal.MarkEnd` an den beiden Stellen, die `WriteResponse.Status` setzen (Pfadform `message`, nicht dekodierbarer Wert `validation`) | echte Herkunft | gering |
| L6 Codes | `payload-invalid`/`write-busy` weiterverwenden / neue Codes | `no-accessing-fabric`, `transport-unsupported`, `interaction-busy`; BUSY eines Servers auf ein Invoke ist `server-refused` | der Status, nicht die Herkunft allein, sagt, was falsch war | gering (vor v1.0.0) |
| L8 Fehlerwerte | unexportiert / exportiert | `node.ErrNoRecorder` gemeinsam für alle `Diagnose…` (ersetzt drei unexportierte), `ErrEndpointNotFound` umbenannt in `ErrUnknownEndpoint` (wie `ErrUnknownKey`; noch unveröffentlicht) | ein öffentlicher Rückgabewert muss vergleichbar sein | gering |
| L3 entfernte Fabric | nur Subjekt leeren / Einträge entfernen | Einträge, Wächter und Label-Ereignisse der Fabric entfernen | ein späterer Fabric mit demselben Index erbt nichts; Werte wie Labels gehen mit | gering |
| L4 Uses | eigene Grenze / an den Änderungsring gebunden | beim Verdrängen einer Änderung werden Uses ohne zugehörige Änderung entfernt; Kappung gezählt (`composition.uses`) | — | gering |
| `fabricscopecheck` (CI) | Allow-List / Umbenennen | Feld `pairsignal.Payload.Redacted` → `Scrubbed`: es geht um Geheimnisse, nicht um Fabric-Scope; die Allow-List ist laut `script/fabricscopecheck/doc.go` für Feldauslassungen von Hand außerhalb der Maske da | kein falsches Signal im Guard | gering |
| L7 Test „nicht angewendet“ | echte Verdrahtung / Signal-Naht | Naht bleibt (onoff speichert stets den Wert, dem der Host zustimmt), jetzt mit echter Fabric und echtem Knoten des Controllers; die übrigen neuen Fälle (On→Off, Neustart, Zustellung a/b) laufen über die echte Verdrahtung | — | — |
Ergänzte Entscheidungen Welle E (`ota`, `camera`, Brief `notes/briefs/brief-diagreport-e-ota-camera.md`, Fakten `notes/reads/2026-12-14-fact-ota-camera-report.md`):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Token im Log (erster Fix) | Wert entfernen / auch `OTAUpdateAttempt.String` | beides: Log-Schlüssel `token_bytes` (Länge), `String` druckt „token of N bytes“; `token`/`update_token` in den Geheim-Schlüsseln von `diagrecord` | dieselbe Berechtigung leakt über `%v` eines Versuchs; chip loggt nur die Länge (Fakten §C) | gering |
| Token im Bericht | Bytes / Länge + Fingerabdruck | Länge + SHA-256-Fingerabdruck (4 Byte) aus `pairsignal.TokenID`; öffentlich erneut gehasht | Fakten §C: „record length and a per-report hash“; der Fingerabdruck verbindet Antwort, Apply und Notify, ohne zu berechtigen | gering |
| Signalweg | neuer Mechanismus / `pairsignal` | `pairsignal`-Arten `OTA…` über zwei `coreseam`-Haken (Provider, Requestor), `updates.Manager.SetSignals`, BDX-`ServerSession`-Hooks | Wiederverwendung des Rahmens der Wellen B–D, kein neues Bridge-Feld (ADR 0005), kein öffentliches API an `cluster/core` | gering |
| Grund des Providers | eigenes Feld der Antwort / Zeiger durch `answerQuery` | `why *string` durch `answerQuery`/`askConsent`, als Ursache des Antwortsignals; Gründe des Managers (`no-candidate`, `no-consent`, `peer-details-mismatch`) als `OTAReason` vor der Antwort, von ihr übernommen | aufgezeichnet, wo entschieden wird; keine Protokolländerung | gering |
| Manager-Signal unter Sperre | außerhalb der Sperre / innerhalb | innerhalb, wo der Manager unter `m.mu` entscheidet; die Senke hängt nur an, ruft nie zurück | ein Verschieben hinter `unlock` hätte die Reihenfolge der Entscheidungen verändert | gering |
| Ein Bericht je Versuch | jede Antwort / Versuchsende | Requestor: Rückkehr nach Idle mit mehr als NotAvailable-Antworten, sowie `version-applied`/`apply-failed-startup`; Provider: Status Done/Cancelled des Versuchs (nicht der fehlgeschlagene Transfer, den der Requestor wiederholt); ein NotAvailable-Zyklus behält nur die letzte Anfrage | Brief „one report per update attempt“; sonst ein Bericht je täglicher Anfrage | gering |
| Ledger „nicht anwendbar“ | Text / Sentinel | `dcl.ErrNoApplicableVersion`, matcht `ErrNotFound` mit `errors.Is` | `ota-not-applicable` braucht das Signal; bestehende Prüfungen unverändert (kein `==` im Baum) | additiv |
| UpdateState des Geräts (Controller) | Lesen beim Bericht / Abo-Cache | Abo-Cache des Root-Endpunkts, kein Lesen | Aufzeichnung sendet nie (Brief); `ota-peer-stuck-downloading` braucht nur den letzten Stand | gering |
| Bytes des DownloadError | wie matter.js 0 / gezählte | Ereignis unverändert (Parität), der Bericht führt die von BDX gezählten Bytes je Versuch | Fakten §D.1: matter.js' Ereignis trägt 0, die Sitzung kennt die Zahl | gering |
| Signalisierungs-Timeout | 5 s / 30 s | 5 s für das erste Signal (Offer bei Solicit, Answer bei ProvideOffer); deferred Offers fordert das Modul nie an | Fakten §B.5/§D.3: chip wartet 5 s, 30 s nur deferred | gering |
| `camera-host-not-reading` | Host-Abschnitt / `EndSignalOverflow` | `EndSignalOverflow` | Fakten §B.5 | gering |
| Ablage des Kamera-Berichts | eigener Keeper / Controller-Keeper | Controller-Keeper über `controllerseam.KeepReport` (Produktionsnaht, Paketdoku ergänzt); erneute Klassifikation nach den Host-Abschnitten | `DiagnosticReports(KindCamera)` an einer Stelle; ICE/Medien kommen nur aus dem Host-Abschnitt | gering |
| TCP nicht verfügbar | nur `ErrTCPUnsupported`/`ErrNoTCP` / auch unerreichbar | auch `peer.UnreachableError`, wenn der Knoten im Moment des Fehlschlags über UDP verbunden ist | im Site-Test zeigt sich eine Kamera ohne TCP-Listener als unerreichbar; mit lebender UDP-Sitzung ist „offline“ ausgeschlossen | gering |
| RESOURCE_EXHAUSTED | `internal` / `camera-out-of-resources` | `camera-out-of-resources` für den IM-Status 0x89 der Kamera | Fakten §B.5: ResourceExhausted bei Allocate/ProvideOffer | gering |
| Fehlertext des Kamera-Starts öffentlich | verwischen / entfernen | entfernen, auch aus der Evidenz | ein Fehlertext kann SDP oder ICE-URL mit Zugangsdaten zitieren; Klasse und typisierte Felder tragen die Bedeutung | gering |
| Freitext öffentlich | wie bisher / URLs + lange Hex-Läufe | jede URL (Schema bleibt) und jeder Hex-Lauf ≥ 16 Byte gehasht, für alle Arten | Token, Schlüssel und Datei-Designatoren in Fehlertexten | gering |
| Rolle des Knoten-Providers | `controller` / `device` | `device` (der Knoten), Seite im Körper (`side`) | Rolle = wessen Rekorder; `side` sagt, welche Seite des Updates | Schemafeld |
| Busy-Befund (Review A1) | 3 Busy / 4 Busy | 4. Busy in Folge: matter.js wiederholt bei `providerRetryCount < MAX_BUSY_RETRIES` (3), chip bis `> kMaxBusyProviderRetryCount` — erst die Antwort nach dem dritten Retry erschöpft; Fables Satz „that many consecutive Busy answers“ entsprechend ergänzt | Code zählte vorher 3 | gering |
| Belege in Evidenzsätzen (Review A2–A7) | im Satz / im Go-Kommentar | Fables Sätze ohne `datei:zeile`-Klammern im Bericht, die Belege als Kommentar direkt darüber | Evidenz ist für Nutzer; kein anderer Evidenzsatz trägt Zeilenbelege | gering |
| 0x16 vom Gerät (Review A3) | sicher / Likely | Likely mit eigener Zusammenfassung, nur wenn die Ablehnung allein auf dem BDX-Status des Geräts beruht; eigene Bildprüfung des Knotens bleibt sicher | Fakten §A.10: Bedeutung ist Sache des Stacks | gering |
| Privacy-Lesefehler (Review A6) | Likely nur bei Lesefehler / immer Likely | beide INVALID_IN_STATE-Urteile sind bereits Likely (`cameraLikely`); ein Lesefehler ist ohne Änderung des zurückgegebenen Fehlers nicht sichtbar, der Satz sagt es | den Fehler des Aufrufers zu ändern wäre Protokollverhalten | gering |
| Signal vor `started` (Review H1) | Timer immer / nur ohne erhaltenes Signal | `seen` je Datensatz; `started` stellt keinen Timer, wenn das erwartete Signal schon kam; `failed` stoppt den Timer | Offer/Answer kann zwischen `bind` und Rückkehr eintreffen | gering |
| Ungültige Startanfrage (Review L7) | kein Bericht / Bericht | Bericht mit neuem Code `camera-invalid-request` (Verantwortung host); `begin` vor der Prüfung | sonst bleibt der Fehler unsichtbar | ein Code |
| Reihenfolge Provider (Review M2) | Status im Signal / Signal vor Status | Signal vor Status bei Ablehnung der Zustimmung (`queryNote.cancel`, Status nach dem Antwortsignal), Discontinue und Notify; `Report` kopiert und setzt unter einer Sperre zurück | deterministisch, kein Streudatensatz | gering |
| Diagnose-Geheimnisse (Review M3, Koordinator) | nur matter.js `isSecret` / eigene Liste | eigene Liste `bridge/diagsecret.go` über `spec.RedactAlso`: `UpdateToken`, OTA-Metadaten, `Sdp`, ICE-`Username`, Push-AV `UserDefined`; nur Zusammenfassungen, Draht und Logs unverändert; by_design-Absatz | Eigentümerregel: der volle Bericht hält keine Geheimnisse | Liste pflegen |
| STUN/TURN-Hosts in der öffentlichen Fassung (Koordinator, Brief E §C) | roh / ganz entfernt / Host gehasht | Host per HMAC gehasht, Schema (`stun:`/`turn:`/`turns:`) und Port bleiben | Schema und Port sagen, ob ein Relais und welcher Transport im Spiel war (Firewall-Analyse), der Host kann das Netz des Nutzers verraten | gering |
| Bild-URI (Review M4) | roh / ohne Userinfo, Query, Fragment | beim Aufzeichnen in beiden Varianten entfernt | signierte URLs tragen Zugangsdaten | gering |
| Doppelter Schnitt (Review L5) | Löschen nach dem Schnitt / Wiederholung | ein Schnitt je Schlüssel, ein Ende während des Schnitts schneidet danach erneut | kein paralleler Bericht, kein verlorenes Ende | gering |
| Requestor-Datensatz und Fabric (Review L6) | Schlüssel je Fabric / Fabric im Datensatz | ein Datensatz, `Forget` prüft auch `rec.FabricIndex`; der Bericht trägt den Fabric-Eintrag des Providers | der Requestor hat ein Update zur Zeit | gering |
| Wächter-Sentinels (Review L10, Koordinator) | je Paket / `diagreport` | `diagreport.ErrNoRecorder` und `diagreport.ErrNoRecord` für alle `Diagnose…` von Knoten und Controller (ersetzt das unveröffentlichte `node.ErrNoRecorder` aus Welle D und beide `ErrNoUpdateRecord`); Controller ohne OTA antwortet `ErrNoRecorder` | eine Form für beide Rollen; nichts davon war veröffentlicht, kein Konsument nutzt es (openccu-loom 27f04c6e, go-ha2fabric f9be936, go-fabric-ui 7d7d21b, go-fabric-server 92d0e7f) | API |
| Seite des Knotenberichts (Review L10) | Seitenparameter / zwei Methoden | `Node.DiagnoseUpdate(ctx, peer OTAPeer)` (Provider, Form wie `Controller.DiagnoseUpdate`) und `Node.DiagnoseOwnUpdate(ctx)` (Requestor) | kein nil-als-Bedeutung; gleiche Form wie beim Controller | API |
| Host einmal hashen (Review L9) | Reihenfolge ändern / erkennen | `publicizer.hashes`: ein schon gehashter Host in einer URL bleibt | ein Host, ein Hash, ohne die Reihenfolge der Ersetzungen anzufassen | gering |
| Kamera-Evidenz öffentlich (Review L11) | Textersetzung / neu klassifizieren | die öffentliche Variante klassifiziert den Körper ohne Fehlertext neu und nimmt dessen Evidenz | hängt nicht vom wörtlichen Zitat ab | gering |
| Schichtung diagrecord → dcl (CI) | Tabelle ändern / Grenze im Signal | `pairsignal.Event.Bound`, der Manager setzt `dcl.DefaultTimeout` | diagrecord bleibt unter dcl | gering |
| Befehlsrekorder und Fabric-Entfernung (CI) | Test lockern / Reihenfolge | `fabricGone` löscht sofort und erneut auf der Queue; Ursache: eine vor der Entfernung beantwortete Interaktion wartete noch auf der Queue (Welle D, durch Laufzeit in CI sichtbar) | deterministischer Test hält die Queue an | gering |

Ergänzte Entscheidungen Welle F (`startup`, Brief `notes/briefs/brief-diagreport-f-startup.md`, Fakten `notes/reads/2026-12-14-fact-startup-report.md`):

| Frage | Optionen | Wahl | Grund | Kosten der Umkehr |
| --- | --- | --- | --- | --- |
| Verantwortung der Start-Befunde (Koordinator) | `module` / `host` | `host` (`ResponsibilityHost` aus Welle D) für Verdrahtung, Fremdschlüssel, Siegel, Attestierung, Schnittstellen und Sperre | Fakten §6: `module` legte den Bericht im falschen Repository ab | gering |
| Instanzsperre (Koordinator; ersetzt durch D-F1 unten) | keine / matter.js `lock-utils.ts` | `store.OpenSQLite` sperrte die Datei: `<path>.lock` exklusiv, `<path>.pid` mit „pid token“, dieselben Stale-Gründe und ein Wiederholungsversuch; `store.LockError`/`ErrLocked` mit pid | Fakten §1.8: Parität, macht `store-locked` eindeutig | Verhalten von `OpenSQLite` |
| Sperre im selben Prozess | ablehnen wie matter.js / teilen | teilen, mit Referenzzähler; Freigabe beim letzten `Close` | ein Host öffnet die Datei absichtlich mehrfach (Knoten, Controller, Tests); Ablehnen brach ~40 Tests und eine unterstützte Konfiguration; `BD-Matter-StoreInstanceLock` | gering |
| Schema-Stempel (Koordinator) | keiner / Stempel | `store.SchemaVersion` (= Anzahl Migrationen, 12) in `matter_metadata`; neuer → `ErrSchemaNewer` vor jedem Schreiben; `Erase` stempelt neu | Fakten §2 Lücke b; `BD-Matter-StoreSchemaStamp` ist ein gewöhnlicher Eintrag, keine Ahead-Zeile (Fable, Korrekturrunde) | Datenformat (additiv) |
| Uhr-Boden (Koordinator) | Release-Datum / max(Build, LKG) | max(Build-Zeit aus `vcs.time`, sonst Release-Boden; persistierte Last-Known-Good-Zeit), nach chip `LKGT:88-121`; Fehler nicht fatal | Fakten §1.7; Register-Zeile `BD-Matter-StartupClockFloor` | gering |
| Ein Socket statt zwei (Koordinator) | Code / Befund | nur Befund `T3-DF-1` in `matter_behaviour_findings.md`, Bericht trägt `V6Only` | Fakten §1.4; keine Entscheidung über den Transport in dieser Welle | — |
| Pfade im Bericht | Regex über Fehlertext / typisiertes Feld | `StartStore.Path` aus der Konfiguration, öffentlich als Token mit Endung; Fehlertexte über die bekannte Token-Tabelle geschrubbt | Fakten §5: typisiert, Regex nur als Rückfall | gering |
| Schnittstellennamen öffentlich | behalten / Regel | Kernel-Namen bleiben, Namen mit 12 Hex-Ziffern in Folge oder außerhalb `[a-z0-9.-]+` werden Token; MACs, Host-Name, Gruppen (außer `ff02::fb`, `224.0.0.251`) gehasht | Fakten §5 | gering |
| Sammelcode für Startfehler | `internal` / eigener | `start-failed` (nicht in den Fakten) für einen Fehler ohne passende Art | ein Start ist kein Kopplungsversuch; `start-incomplete` ist die degradierte Variante | gering |
| Bericht eines gescheiterten `New` | verwerfen / am Fehler | `diagreport.Error.Report` + `ReportOf(err)`; der Knoten hat dann noch keinen Keeper | der wichtigste Startbericht ist der, der den Start verhindert | additiv |
| Namensprüfung (mDNS) | beim Start blockierend / nach `Start` | auf einer Keeper-Goroutine nach `Start` (1,5 s), eigener Query-Socket; gleiche Daten aus fremder Quelle ignoriert | `Start` wartet nicht; Fakten §3 Mehrdeutigkeit (Reflektor) | gering |
| BLE-Codes | `host-no-ble`, `ble-adapter-off` / weglassen | weggelassen | die bluez-Fehler sind Konstruktorfehler des Hosts; das Modul sieht beim Start kein Signal (Fakten §1.6) | additiv |
| Abgebrochener Kontext | Store-Art / keine | keine Art (`start-failed`) | ein vom Host beendeter Start ist keine Migration | gering |
| Schlafende Tests (CI, Koordinator) | Ratchet heben / Signale | OTA-Tests warten über `OnDiagnosticReport` und `SettleOTAReports`; Ratchet bleibt 57 | Ratchet nur fallend | gering |
| `redactor`-Typ (CI, Koordinator) | Ausnahme im Wächter / Funktionen | Funktionen mit `also`-Parameter, wie vor Welle E | fabricscopecheck (a) verbietet redigierende Typen; Verhalten gleich | gering |
| D-F1 Instanzsperre (Koordinator, Korrekturrunde auf 9783642c4) | pid-Datei wie matter.js / Kernel-Sperre | `flock(LOCK_EX\|LOCK_NB)` (Linux, macOS, BSDs), `LockFileEx` über `kernel32.dll` (Windows) auf `<path>.lock`, gehalten solange ein Handle offen ist; `<path>.pid` nur Auskunft; Teilen im Prozess bleibt; `<path>.lock` wird nie gelöscht (sonst sperren zwei Prozesse zwei Dateien) | der Kernel gibt die Sperre beim Absturz frei: keine pid-Wiederverwendung, kein TOCTOU zwischen Anlegen und Schreiben; nur stdlib; `BD-Matter-StoreInstanceLock` als Abweichung neu geschrieben | gering (intern; `<path>.lock` bleibt jetzt liegen) |
| D-F1 Rückfall ohne Sperre (L5) | pid-Schema behalten / ohne Sperre, sichtbar | ohne Sperre: `store.LocksInstances` = false (illumos; solaris und aix baut modernc nicht), Befund `store-unlocked` im Startbericht | ein zweites, nur dort genutztes Sperrschema wäre ungetesteter Code mit genau den Fehlern, die D-F1 beseitigt | gering |
| L4 Freigabe | bei `DB.Close` / nach der letzten Verbindung | `lockedConnector` zählt Verbindungen (`countedConn`); frei erst, wenn der Connector geschlossen und keine Verbindung offen ist | `DB.Close` schließt den Connector vor einer noch benutzten Verbindung; SQLite hält die Datei bis dahin | gering |
| D-F2 `StartMDNS.Sends` | Feld streichen / befüllen | `StartRecorder.Observe` an `Responder.OnObserve` des eigenen Responders, von vor `bridge.Start` bis zum Ende der Proben; letzte Reichweite je Schnittstelle, höchstens 32 | `mdns-send-failed` kann sonst nie feuern | gering |
| D-F3 nicht gelaufene Probe | Bestanden / eigener Befund | `diagrecord.NotRun` → Befund `probe-not-run` mit Grund (kein Socket, Socket nicht geöffnet, Senden fehlgeschlagen, durch `Stop` abgebrochen, kein Dienst); Konflikte vor einem Kanal-Ende bleiben | eine Probe, die nicht lief, ist nie OK | gering |
| L6 Beitritte eines Host-Responders | OK / nicht gelaufen | `JoinsFinding` mit Grund ⇒ `probe-not-run`, wenn der Advertiser nicht der eigene des Knotens ist, und im Selbsttest | die Beitritte stehen nur im Log des eigenen Responders | gering |
| L2 geladene Fabrics im Selbsttest | prüfen / unbekannt | prüfen: eine Fabric zählt als geladen, wenn der Knoten ihre CASE-Identität hält; sonst `Failed` | dieselbe Aussage wie beim Start, ohne Raten | gering |
| L3 `ErrStartIncomplete` | einpacken / umformulieren | umformulieren: kein Fehlschlag, unverpackt, Bericht im Keeper | der Knoten läuft; ein Bericht am Fehler würde einen laufenden Start als gescheitert lesen lassen | gering |
| L8 `DiagnoseStartup` nach `Stop` | `ErrClosed` / antworten | antworten wie die übrigen Knoten-`Diagnose…` (kein Stopp-Sentinel im Knoten); der Fehler des geschlossenen Stores steht im Körper; eine Doku-Zeile | konsistent mit den anderen Knotenmethoden | gering |
| M2 pid und Windows-Pfad öffentlich | pid aus dem Text streichen / bekannte Tokens | `"pid N"` und die %q-Form des Pfads (verdoppelte Backslashes) in `p.known`; Windows-Pfade gelten als absolut, Endung nach beiden Trennern | die bare Zahl als Token würde jede gleiche Zahl im Bericht ersetzen | gering |
