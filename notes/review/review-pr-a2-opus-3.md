# Review PR A Teil 2 — Opus 3 (Anwendungscluster, Generatoren, Doku)

Branch `typed-ids-and-seams`, HEAD 39c399502, Diff `main...HEAD`. Nur gelesen; einziger Lauf:
`go test -count=1 ./script/clustergen/... ./script/devicegen/...` → beide `ok` (Generatoren nicht stale).

## 1. Gelesener Umfang

- Generatoren: `script/clustergen/{gen.go,format.go,hull.go,relaxed.go,hosts.go}` (Diff vollständig),
  `script/devicegen/{gen.go,hostserver.go}` (Diff vollständig); Goldens nur über den Testlauf.
- `cluster/spec`: `codec.go` (`DecodeFields`, `DecodeUintIn`, `DecodeNullable`; Diff = nur `ResponsePayload`-Signatur),
  `stored.go` + `stored_test.go` (Diff vollständig), `modeselect/doc.go` / entferntes `values.go`.
- `cluster/wire`: `appcodec.go` (Diff + Datei bis :160), gelöschte Tests per `git show main:` (Testnamen,
  `field_bounds_parity_matterjs_test.go` ganz).
- Server: `cluster/cover/windowcovering_server.go` (Diff ganz), `cluster/light/colorcontrol_fields.go` (ganz) +
  `colorcontrol_bounds_internal_test.go`, `cluster/modebase/modebase_server.go` (Diff ganz),
  `cluster/modeselect/modeselect_server.go` (Diff), `cluster/levelcontrol/levelcontrol_server.go:80-110`, `:1055-1180`,
  `cluster/fan/fancontrol_server.go:689-835` (grep), `cluster/valve/valve_server.go:700-720`,
  `cluster/lock/doorlock_server.go:880-915`, `cluster/closure/closurecontrol_server.go:335-875` (Ausschnitte),
  `cluster/opstate/opstate_server.go:130-150`, `cluster/onoff/server.go:15-45`; Reste-Inventur der Zweitnamen per grep
  über alle `cluster/*` außer `core`/`spec`/`wire`/`specserver`.
- `cluster/specserver`: Diff ohne reine Typisierung (mechanisch).
- `device/`, `schema/`, `examples/`: Diff ohne reine Typisierung; `device/defaults.go:386-436`.
- `script/` sonst: `apidiff/main.go`, `coverfloor/floors.go`, `citecheck/citecheck_test.go`, `testquality`,
  `testparity/register.json` (Diffs).
- `CHANGELOG.md` `[Unreleased]` ganz; `README.md` Diff; `docs/guides/migrating-to-the-facade.md:45-68`,
  ADR 0013 Status-Zeile, „What stays" Abs. 2, Amendment und Migrationsliste; `docs/adr/README.md`, `mkdocs.yml`
  (0034 eingetragen); grep über `docs/`, `README.md`, `examples/` nach entfernten Namen und alten Signaturen.
- Nicht gelesen: generierte `*_gen.go` Zeile für Zeile, `cluster/core/**`, `bridge/**` (außer den zwei Stellen,
  die für Befunde in meinem Bereich nötig waren: `bridge/reply.go:736-745`, `bridge/fields_reader.go:20-50`,
  `bridge/fields_definition_decoders_test.go` Testnamen/Fälle), `cluster/measurement`, `camera`, `energy` inhaltlich.

## 2. Befunde

### M1 — medium — `cluster/wire/appcodec.go:37-46`: der Attribut-Writer des Client-Stacks panikt an einem typisierten nil-Zeiger

- **Aussage:** Commit 06b952c49 gibt `bridge/reply.go` (`defaultAttributeValueWriter`, `:739` `isNilPointer`) einen
  Schutz: ein nil `*T` eines generierten Structs wird als null geschrieben, „instead of panicking in a generated
  value-receiver EncodeTLV". `wire.AttributeValueWriter` — der Writer, den `client/interaction/server.go:96` für den
  vom Client-Stack bedienten Baum installiert — prüft nur `v.Value == nil`. Ein nil `*closuredef.OverallCurrentStateStruct`
  erfüllt `spec.Encodable` (Wertempfänger, `cluster/spec/closurecontrol/definition_gen.go:169`), landet in
  `EncodeApplicationValue` → `x.EncodeTLV` → Laufzeit-Panic „value method called using nil pointer". Der
  CHANGELOG (`:70`, „The attribute writer writes a typed nil pointer as null") gilt damit nur für eine der zwei Rollen,
  obwohl `appcodec.go` sich als „both roles write the same bytes" beschreibt.
- **Szenario:** ein Host-Server (oder ein künftiger Self-Held-Server) beantwortet ein nullbares Struct-Attribut mit
  `(*X)(nil)`; über die Bridge kommt null, über `client/interaction` (ServerConfig.Dispatch, ADR 0032) stirbt die
  Goroutine des Reads. Im Modul liefert heute kein Server ein nil `*T` (`closure` baut immer ein frisches Struct,
  `closurecontrol_server.go:856-875`) — daher medium, nicht high.
- **Fix:** denselben Test `reflect.Pointer && IsNil` vor `putScalar` in `wire.AttributeValueWriter` (am besten eine
  gemeinsame Hilfe in `internal/valueenc`, die beide Writer nutzen); Testfall in `cluster/wire/appcodec_test.go`
  spiegelbildlich zu `bridge/reply_closurecontrol_test.go:206-207`. Dasselbe Muster prüfen für
  `EncodeApplicationResponse` (`appcodec.go:124-131`) und `bridge/application_values.go:115-122`: ein Handler, der
  `(*Resp)(nil), nil` zurückgibt, panikt dort ebenso (bridge-Seite: anderer Reviewer).

### M2 — medium — Zweitnamen: O6/#100 nur teilweise umgesetzt, CHANGELOG und ADR 0013 behaupten es allgemein

- **Aussage:** `CHANGELOG.md:88` („second names of generated identifiers are removed where the generated one exists
  (wave v0.36.0, O6)") und ADR 0013 Amendment (`docs/adr/0013-generated-cluster-definitions.md:319`, „A second name of
  a generated identifier in a server package (`cluster/pump`, `alarm`, `fan`, `onoff`, `modebase`, `modeselect`) is
  removed where the generated one exists") sind breiter als der Code. Noch vorhanden (Auswahl, grep):
  - `cluster/modeselect/modeselect_server.go:45-50` (`AttrDescription` … `= msdef.…`), `:98`, `:106`, `:110`, `:129`
    (Typ-Aliase `SemanticTagStruct`, `ModeOptionStruct`, `ChangeToModeRequest`, `ModeSource`) — `modeselect` steht im
    ADR ausdrücklich in der Liste;
  - `cluster/onoff/server.go:23-38` (`Feature`, `FeatureLT/DF/OFFONLY`, `StartUpOff/On/Toggle`) neben der
    CHANGELOG-Migration `onoff.FeatureLighting` → `uint32(onoffdef.FeatureLighting)`;
  - `cluster/levelcontrol/levelcontrol_server.go:124-199` (`Attr…`, `Cmd…`, `Feature…`, `Option…`),
    `cluster/lock/doorlock_server.go:60-85`, `cluster/switch/server.go:60-71`, dazu Typ-Aliase in `energy`
    (`MeteredQuantity = commtr.MeteredQuantityStruct` u. a.), `valve`, `thermo`, `closure`, `opstate`, `camera`, `media`
    — grob ~500 Zeilen der Form `Name = <gen>.Name` über 25 Pakete (Heuristik-grep, nicht einzeln geprüft).
- **Szenario:** ein Konsument liest CHANGELOG/ADR als „es gibt nur noch die generierte Heimat", findet in der
  nächsten Welle weitere Brüche; oder ein Reviewer hält den Endstand für erreicht und schließt #100. Die
  Owner-Entscheidung O6 („where the generated identifier exists, the hand-written second name goes", Commit 72b9893e4)
  ist im Code nicht vollständig vollzogen.
- **Fix:** entweder (a) die Reste in dieser Welle entfernen (Konsumenten-Migration wird größer; openccu-loom-Zahlen
  neu messen), oder (b) CHANGELOG `:88` und ADR-Amendment `:319` auf die tatsächlich bereinigten Pakete
  (`pump`, `alarm`, `fan`, `onoff` Ids/Revision/DeviceTypes, `modebase` Ids/Status/Feature, `spec/modeselect`-Grenzen)
  einschränken und den Rest als offenen Punkt (Issue, Findings-Register) benennen. → Frage an den Owner (4).

### L1 — low — `cluster/opstate/opstate_server.go:138-150`: exportierte Hand-Grenzen bleiben, gegen #176 und das ADR-Amendment

- **Aussage:** `PhaseListMaxEntries`, `PhaseMaxBytes`, `LabelMaxBytes`, `CountdownTimeMax` bleiben exportierte Konstanten
  („the server checks against them"); `modebase` hat dieselbe Lage (Server prüft auf jedem Set) und leitet aus der
  Definition ab (`boundsOf`). #176-Fix: „die exportierten Limits entfernen (E8)"; ADR 0013 Amendment: „an exported
  limit is read from the definition (#176)". Weder CHANGELOG noch ADR nennen die Ausnahme; nur die Commit-Nachricht
  72b9893e4.
- **Szenario:** kein Laufzeitfehler — `TestLimitsMatchTheDefinition` (`opstate_spec_parity_matterjs_test.go:54-56`)
  hält die Werte am Snapshot. Inkonsistenz zweier gleich gelagerter Server und eine unzutreffende Aussage im ADR.
- **Fix:** wie `modebase` ableiten und die Konstanten entfernen, oder die Ausnahme mit Grund in ADR-Amendment und
  CHANGELOG (`:69`) nennen.

### L2 — low — `script/clustergen/gen.go:536-551` und `cluster/spec/stored.go:59-100`: zwei handgepflegte Tabellen ohne Bindung

- **Aussage:** Der Generator typisiert State-Felder über `identifierTypes`, `spec.Stored` wandelt Werte über den
  `switch` in `identifier`. Heute decken sich beide (14 Typnamen, Breiten passen; geprüft durch Vergleich der Listen und
  `TestStoredTypesAnIdentifier`). Kein Test bindet sie aneinander.
- **Szenario:** jemand ergänzt `"subject-id"` (5 Felder im Snapshot, grep `Name: "subject-id"`) nur im Generator →
  State-Feld `datatype.X`, `Stored` liefert `uint64`, `spec.Assign` lässt das Feld laut Generat-Kommentar „as it is" —
  stiller Verlust des Werts im typisierten `State`. Der generierte Patch-Test fängt es nur für Cluster, in denen ein
  solches Feld vorkommt.
- **Fix:** Test in `script/clustergen` (darf `cluster/spec` importieren): für jeden Eintrag von `identifierTypes`
  `spec.Stored(spec.Type{Name: k, Kind: KindUint, Bits: <Breite>}, 1)` aufrufen und den Typnamen per `reflect` gegen
  den Wert der Map prüfen; umgekehrt die Anzahl. Alternativ die Tabelle einmal in `cluster/spec` exportieren
  (unexportiert über `specseam`) und im Generator lesen.

### L3 — low — `cluster/lock/doorlock_server.go:892-915`: `lockRequest` nicht auf `specserver.RequestOf`, typisierter nil panikt

- **Aussage:** B2 §3 nennt `lock` unter den Servern, die nur über `specserver.RequestOf` lesen sollen. `lockRequest` ist
  unverändert der eigene `switch` (vor-existierend, nicht im Diff): `case *lockdef.LockDoorRequest: pinCode = r.PinCode`
  dereferenziert einen nil-Zeiger; außerdem prüft er die Kommando-ID nicht — ein `UnlockDoorRequest` an `LockDoor`
  wird angenommen.
- **Szenario:** In-Process-Aufrufer `srv.MatterInvoke(ctx, CmdLockDoor, (*lockdef.LockDoorRequest)(nil))` → Panic,
  wo `levelcontrol`/`cover`/`light` INVALID_COMMAND antworten. Über den Draht nicht erreichbar (die Bridge übergibt Werte).
- **Fix:** je Kommando `specserver.RequestOf[lockdef.<Cmd>Request]`, nil-Zeiger wie `levelcontrol.requestOf` behandeln.

### L4 — low — `CHANGELOG.md:19`: Added-Eintrag zu `sessionparams.Intervals` ist im selben Release überholt

- **Aussage:** „`node.SessionIntervals`, `controller.SessionIntervals` and `bridge.SessionIntervals` stay until they become
  aliases." — `:49-53` desselben Abschnitts machen sie zu Aliasen.
- **Fix:** Satz streichen oder auf „are aliases of it (below)" ändern.

### L5 — low — `CHANGELOG.md:70`: INVALID_ACTION → INVALID_COMMAND liest sich als Drahtänderung

- **Aussage:** „A field of the wrong TLV type in a LevelControl, OnOff or DoorLock request is now the definition's
  INVALID_COMMAND (the raw decoders answered INVALID_ACTION)." Auf `main` nutzte kein Bridge-Pfad die Rohdecoder
  (`git grep 'wire\.Decode…' main -- bridge/ cluster/lock cluster/onoff node/` leer; die Bridge dekodierte schon über
  die Definition, `bridge/fields_definition.go` auf `main` `:83-90`). Betroffen waren nur In-Process-Aufrufer, die
  `[]byte` an `levelcontrol` gaben (`main:cluster/levelcontrol/levelcontrol_server.go:1103`, `:1191`, `:1251`, `:1308`)
  oder die Decoder selbst riefen. Die Antwort am Draht ändert sich nicht.
- **Fix:** „… a caller that decoded with the removed raw decoders (or handed `levelcontrol` a `[]byte`) …; the device's
  answer on the wire is unchanged." (Die Frage, welcher Status matter.js hier antwortet, ist schon als Fable-Punkt offen.)

### L6 — low — `script/citecheck/citecheck_test.go:291-298`: Ratschen-Kommentar nennt 3216, Wert ist 3218

- **Aussage:** Die Schritte 3216 → 3215 (ec46578fb, O6) und 3215 → 3218 (ef249d06f, #131) stehen nur in Commit-Nachrichten;
  der Kommentar endet bei „3216 after E8 …". Die Ratsche ist zudem gestiegen (mehr Zitate außerhalb des Pins); der Grund
  steht in ef249d06f, nicht an der Konstante.
- **Fix:** zwei Sätze an den Kommentar anhängen (3215 nach O6, 3218 nach #131 mit dem Grund aus ef249d06f).

### L7 — low — `device/defaults.go:387-436`: Attribut-IDs als `[3]uint32` mit Hin- und Rückwandlung

- **Aussage:** `primaries := [][3]uint32{{uint32(ccdef.AttrPrimary1X), …}}`, `map[[3]uint32]…`, dann
  `datatype.AttributeID(ids[0])` in `chromaticityFrom`. Widerspricht A1 („typed everywhere above the wire") ohne Grund;
  ein `[3]datatype.AttributeID` ist als Map-Schlüssel ebenso vergleichbar.
- **Fix:** `[3]datatype.AttributeID`, die Konvertierungen entfallen.

### L8 — low — Parity-Herkunft der Decoder-Grenzen verloren (`cluster/wire/field_bounds_parity_matterjs_test.go` gelöscht)

- **Aussage:** `TestParityMatterJS_DecoderFieldBounds` (main) trug die Zitate `TlvNumber.ts:145-156`,
  `ValidationError.ts:35-38` at db91886c. Die Fälle (Level 300, TransitionTime 70000, StepSize 256, OnTime 65536,
  EffectVariant 256, Level als String, PIN als Integer) stehen jetzt in `bridge/fields_definition_decoders_test.go:216-364`
  — ohne matter.js-Zitat (grep `TlvNumber|matter.js` in der Datei: keine Treffer) und nicht in einer
  `*parity_matterjs_test.go`. Nichts entfiel ersatzlos, aber die Herkunft der CONSTRAINT_ERROR-Erwartung ist weg
  (CLAUDE.md Workflow Schritt 2/3).
- **Fix:** Kommentar mit den beiden Zitaten an die Tabelle (Fable liest das Zitat gegen den Pin), oder die Grenzfälle in
  eine `bridge/…_parity_matterjs_test.go` verschieben. (Datei im bridge-Bereich — Abstimmung mit dem bridge-Reviewer.)

### L9 — low — veraltete „stays"-Aussagen in historischen Abschnitten des Migrationsleitfadens

- `docs/guides/migrating-to-the-facade.md:811` (Abschnitt „Moved in v0.10.2"): „`modeselect.DescriptionMaxBytes` stays";
  `:923` („Removed in v0.10.0"): „`wire.GenericSwitchSource` and the `wire.Switch…Event` aliases stay". Beide sind in
  dieser Welle entfernt bzw. verschoben. Historisch datiert, aber ein Leser, der per Suche dort landet, bekommt eine
  falsche Route.
- **Fix:** jeweils „(removed / moved to `cluster/switch` in v0.36.0, see [Changed after v0.35.0](#…))" anhängen.

### L10 — nit — kleine Code-Glättungen

- `cluster/valve/valve_server.go:717`: `openRequestFromGenerated` ist die Identität mit `nil`-Fehler — inline auflösen.
- `cluster/modebase/modebase_server.go` (die zehn `<derivation>Modes`/`Response`-Builder nach `kind`): zehnfach
  identischer Code, der sich nur im Paket unterscheidet; ein Kandidat für `script/clustergen` (ModeBase-Derivationen
  erzeugen ihre Builder) statt Handpflege. Kein Fehler.
- `cluster/light/colorcontrol_fields.go:38-41`: `fieldMax` sucht bei jedem Request linear und panikt bei fehlender
  Grenze erst zur Laufzeit; eine Tabelle, die beim Paket-Init aus der Definition gefüllt wird, ließe einen fehlenden
  Eintrag schon beim Laden scheitern (der Test `TestFieldBoundsComeFromTheDefinition` hält heute 22/22 Aufrufstellen,
  aber als zweite Liste).

### Geprüft ohne Befund

- **Generator, typisierte Konstanten:** `ClusterID`/`Attr…`/`Cmd…`/`Event…` als `datatype.*`, `ResponseCommand()`,
  Hull-Signaturen (`MarkChanged`, `OnWrite`, `StateFrom`, `FromAttributeValues`, `Patch.AttributeValues`, `Null`),
  `formatGo` (Import nur bei unaufgelöstem Bezeichner `datatype`, Fallback `format.Source`); devicegen importiert
  `schema` nur noch bei Bedarf. Goldens und Staleness grün (Testlauf oben).
- **`DecodeFields`** (`cluster/spec/codec.go:383-413`) ist in diesem Diff unverändert. Verhalten, wie es der Code zeigt:
  Nicht-Struktur → `wrongType`; Nicht-Context-Tags übersprungen; unbekannte Context-Tags übersprungen (auch Container,
  Fall „MoveToLevel skips an unknown container" in `bridge/fields_definition_decoders_test.go`); doppelter Tag wird
  zweimal dekodiert, der letzte gewinnt — **aber** scheitert das erste Vorkommen, bricht die Funktion sofort ab, auch wenn
  das letzte gültig wäre; Null nur über `DecodeNullable` (sonst `wrongType` des Feld-Decoders); Grenzen über
  `DecodeUintIn` (`outOfRange`). Identifier-Felder dekodieren über `DecodeUint[datatype.X](bits)` mit Breitenprüfung.
- **#176:** `modebase.boundsOf` liest Count/Label/ModeTags/StatusText aus der Definition; MicrowaveOvenMode ohne
  Untergrenze, getestet (`modebase_tranche_test.go:204-220`, auch Gegenprobe OvenMode); Label-/Count-Fehler weiter
  getestet (`modebase_server_test.go:176-179`); `light`-Grenzen decken sich mit dem Snapshot (Hue/Saturation 254,
  ColorX/Y/Mireds 65279, TransitionTime 65534 — `definition_gen.go`, verglichen mit `main`-Konstanten);
  `modeselect.descriptionMaxBytes` aus `AttrDescription`.
- **E8 Statuscodes je Fehlform (In-Process-Aufrufer; der Drahtpfad lieferte schon vorher das generierte Struct):**
  `cover` Tag-Map/`map[string]any`/`uint16` vorher angenommen, sonst ungetypter `fmt`-Fehler (Status dann der
  Dispatcher-Default — nicht nachgelesen, unverifiziert), jetzt INVALID_COMMAND; Wert > 10000 weiter CONSTRAINT_ERROR;
  `levelcontrol` `[]byte` vorher über Rohdecoder (INVALID_ACTION/CONSTRAINT_ERROR), jetzt INVALID_COMMAND, nil/nil-Zeiger
  INVALID_COMMAND („carried no fields"); `light`, `fan` (Test `fancontrol_server_test.go:722`), `valve`, `closure`,
  `thermo`, `modeselect`: Tag-Map jetzt INVALID_COMMAND. Im CHANGELOG `:66` angekündigt.
- **Entfernte Namen, Verwender im Modul:** Build/CI grün; grep über `docs/` (ohne `history/`), `README.md`, `examples/`
  findet keinen entfernten Namen außer den historischen Zeilen (L9). `examples/reference-bridge/light_switch.go`
  nutzt `onoff.CmdOn` über den Import `cluster/spec/onoff` (`:20`) — korrekt.
- **CHANGELOG gegen apidiff:** `make apidiff-check` ist auf 63d600d59 grün (nicht erneut gelaufen); die
  „Named for the API guard"-Listen und die Klassenzeile für `datatype` sind vorhanden. `modebase.ModeTag.MfgCode`
  (`*uint16` → `*datatype.VendorID`) fällt unter die A1-Klassenzeile.
- **README §API stability** nennt `datatype/` und `idvalue`; `transport/route` fällt unter `transport/…`.
  ADR 0034 in `docs/adr/README.md:42` und `mkdocs.yml:141`.

## 3. Testlücken / CHANGELOG-Lücken

Testlücken:
- `wire.AttributeValueWriter` mit typisiertem nil-Zeiger (M1) — fehlt, Bridge-Gegenstück existiert.
- Bindung `identifierTypes` ↔ `spec.identifier` (L2).
- `DecodeFields`: doppelter Tag, bei dem das erste Vorkommen ungültig und das letzte gültig ist — kein Test hält das
  heutige Verhalten (Abbruch) fest; dazu Referenzfrage unten.
- `lock`: nil-Zeiger-Request (L3).
- ModeBase-Derivationen: der gelöschte `TestModeBaseCodecsAgreeAcrossDerivations` (main `cluster/wire/generated_codecs_test.go`)
  hatte kein direktes Gegenstück für „jede Derivation serviert byte-gleiche SupportedModes/ChangeToModeResponse"; da jetzt
  jede Derivation ihre eigenen generierten Typen ausgibt, wäre ein Bytevergleich über alle zehn `kind`s billig und hält
  die Builder (L10) zusammen.

CHANGELOG-Lücken:
- `:19` überholt (L4); `:70` missverständlich (L5); `:88` zu breit (M2); opstate-Ausnahme nicht genannt (L1).
- `:66` „The bridge's definition path still fills an omitted LevelControl TransitionTime / Rate with null" — das
  ADR-Amendment nennt zusätzlich „absent options are 0"; im CHANGELOG fehlt Options (Konsistenz, keine Verhaltensänderung).

## 4. Fragen an den Owner

1. **Zweitnamen (M2):** O6 vollständig in dieser Welle (alle `Name = <gen>.Name` in den Server-Paketen weg, Konsumenten
   migrieren mehr) — oder CHANGELOG/ADR auf das Erledigte einschränken und den Rest als eigenen Schritt führen?
   Empfehlung aus Reviewer-Sicht: einschränken jetzt, Rest als Issue — der Wellen-PR ist schon breit, und die Aussage
   muss in jedem Fall stimmen.
2. **opstate-Grenzen (L1):** ableiten wie `modebase` oder als genannte Ausnahme behalten?

## 5. by_design-Kandidaten

- Keiner aus meinem Bereich neu. Hinweis: falls L1 als Ausnahme bleibt, gehört sie als Satz ins ADR-0013-Amendment,
  nicht nach `by_design.md` (keine Abweichung von matter.js, sondern eine Modulform).

### Referenzfragen für Fable

- `DecodeFields`, doppelter Tag: matter.js `TlvObject` (laut Kommentar `TlvObject.ts:229-232` at db91886c) — validiert
  es jedes Vorkommen oder nur den letzten Wert? Antwortet matter.js auf `{0: "x", 0: 5}` (erstes ungültig, letztes
  gültig) mit einem Fehler oder nimmt es 5? Davon hängt ab, ob der Abbruch beim ersten Vorkommen eine Abweichung ist.
- Wire-Status bei falschem TLV-Typ (INVALID_ACTION vs. INVALID_COMMAND) — bereits in `wave-plan.md` als Fable-Punkt
  offen; L5 betrifft nur die Formulierung.
