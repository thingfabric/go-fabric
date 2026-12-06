# Brief PR A, Teil 1 — typisierte IDs (A1, A2) und E6 (A3)

Branch `typed-ids-and-seams` (HEAD beim Start: siehe `git log -1`). Ein Agent, Opus.
Auf Deutsch berichten; Code, Kommentare, Commit-Messages, CHANGELOG englisch wie im Repo.

## Lesen (nur das)

- `CLAUDE.md` (Konventionen, Guards, „matter.js is the gold standard").
- `notes/review/wave-plan.md` §„PR A — Entscheidungen" (A1–A3) — bindend.
- `notes/review/fact-typed-ids.md`, `notes/review/fact-e6.md` — die **einzigen** Quellen für
  matter.js-/chip-Aussagen. Jede `// Mirrors matter.js …`-Zeile, jede Konstante, jede Breite
  kommt wörtlich mit `datei:zeile` aus diesen Notizen. Nichts über matter.js/chip, das dort
  nicht steht; was fehlt, wird im Report als offene Frage gemeldet, nicht nachgelesen.
- `notes/review/read-consumers-pr-a.md` — nur für den Migrationsabschnitt im CHANGELOG.
- Code: `script/clustergen/`, `script/devicegen/`, `script/generate_matter_schema.go`,
  `script/archcheck/layers.json`, `schema/devicetypes.go`, `contract/`, `im/read.go`
  (`AttributeValueWriter`), `cluster/wire/appcodec.go`, `bridge/reply.go`
  (`defaultAttributeValueWriter`), `internal/valueenc/`, `internal/reportchunk/`, dann was der
  Compiler nennt. Kein Survey des Baums darüber hinaus.

## Arbeit, je ein Commit

1. **`datatype/`** (neues Blattpaket, importiert nichts): die 13 Typen aus A1 mit den
   Breiten aus A1, Paket-Doc mit Verweis auf matter.js `packages/types/src/datatype`;
   Sonderwert-Konstanten nur, wo die Faktennotiz sie aus matter.js nennt (z. B.
   `NoFabric`, `UnspecifiedNodeID`, GroupID-Werte, FabricID 0); keine chip-`kInvalid*`, keine
   Konstante für matter.js' `-1`-Werte. `IsValid`-Methoden nur, wo matter.js eine Prüfung
   hat (Faktennotiz Punkt 8: Umwandlung ohne Prüfung + `IsValid`). Tests plus
   `datatype/datatype_parity_matterjs_test.go` (Breiten, Sonderwerte, Grenzen mit Zitat).
   `layers.json`: `datatype` als Blatt; `contract` = stdlib + `datatype`.
2. **Generatoren:** `clustergen`, `devicegen`, `generate_matter_schema.go` erzeugen typisierte
   Konstanten (`ClusterID datatype.ClusterID = 0x0006`, `AttrX datatype.AttributeID`,
   `CmdX datatype.CommandID`, Event-IDs `datatype.EventID`, Gerätetypen
   `datatype.DeviceTypeID`). `schema.DeviceTypeID` entfällt (kein Alias), Breite uint32.
   Generiert, nie gepatcht (`make generate-matter-schema` braucht keinen neuen Snapshot —
   nur die Go-Hälfte: `go run ./script/generate_matter_schema.go`/`clustergen`/`devicegen`
   wie im Makefile).
3. **Durchziehen:** jede exportierte Signatur, jedes exportierte Feld und jede Map, die eine
   der 13 IDs trägt — `contract`, `schema`, `im`, `endpoint`, `cluster/…`, `bridge`, `node`,
   `device`, `client/…`, `controller/…`, `commissioning`, `secure/…`, `store`, `mdns`, Test-
   Hilfspakete (`bridgetest`, `endpointtest`, …), `examples/`, die Nested-Module (`ble/…`,
   `wifi/…`). Intern ebenso, wo der Wert eine dieser IDs ist; Konvertierungen nur an der
   Drahtgrenze (TLV-Kodierung) und in Tests. Mehrere Commits nach Schicht sind erlaubt, wenn
   jeder baut. Kein Alias, kein `Deprecated:`.
4. **E6 (A3):** `im.AttributeValueWriter` gibt `error` zurück; unbekannter Typ und nicht
   leeres `[]any` → Fehler → AttributeStatusIB `Failure` über den bestehenden
   `valueenc`/`reportchunk`-Pfad; die drei direkten Aufrufer (`im/read.go:512`,
   `im/event_report.go:286`, `im/client.go:204`) behandeln den Fehler (Client: Write scheitert
   lokal, sendet nichts). Warn-Log-Pfad `warnUnencodableValue` entfällt oder wird Fehlertext.
   Test je Pfad: Read, Priming, laufender Report, Event-Emit, Client-Write.
   `notes/parity/by_design.md`: neuer Eintrag (ein Absatz) aus `fact-e6.md` (a)–(d) und die
   Begründung von Entscheidung 701 im bestehenden Eintrag `:635-680` korrigieren (Zeitpunkt
   der Kodierung, nicht fehlender Antwortpfad). Die Formulierung liest Fable danach.

Jeder Commit: `CHANGELOG.md` `[Unreleased]` (Breaking, mit Migration; Zahlen aus
`read-consumers-pr-a.md` nur als Hinweis auf Umfang, keine Repo-Namen nötig); `docs/`-Seiten,
die eine geänderte Signatur zeigen, im selben Commit. ADR-Änderung nicht nötig.

## Guards

Vor dem Report: `make ci` und `make ci-net`, im Hintergrund mit Summary-Log (HEAD vor/nach,
eine `exit`-Zeile je Guard). Ratschen (`cover-check`, `reachability`, citecheck, `surface`,
`apidiff`-Snapshot, testparity) regenerieren, Diff lesen, im Commit der Ursache mitführen.
`make race` ist Pflicht. Kein chip-tool-Lauf (Komposition und FeatureMap ändern sich nicht);
falls `make surface` doch eine Bewegung zeigt: melden, nicht laufen lassen.

## Verboten

Kein Push, kein PR, kein `Co-Authored-By`/Attributions-Trailer (vor jedem Commit
`git log -1 --format=%B | grep -i co-authored` muss leer sein). Keine Änderung an
`parity/schema.json`. Keine Konsumenten-Repos anfassen.

## Report (fest)

Je Commit: Hash, Inhalt in einem Satz. Guards mit HEAD und exit. Abweichungen vom Brief mit
Grund. Entscheidungen, die du treffen musstest. Was ausgelassen wurde. Offene Fragen (Liste).
`by_design`-Kandidaten. Anzahl geänderter exportierter Bezeichner (aus apidiff).
