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
