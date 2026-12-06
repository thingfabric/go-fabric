# Report: Fix-Runde Review PR A (R1, R2, R4, R5, Typ-nil, lows)

Branch `typed-ids-and-seams`, Start `7a07a1bfc`, Ende `4c076e182`, nicht gepusht.
Nicht committet: dieser Report und `notes/review/wave-plan.md`. Die Datei enthält die Koordinator-Notiz zum Lauf
47657946577; von mir stammt darin nur Zeile 138: `:59-62` ist als `session/SessionManager.ts:59-62` geklärt.

## Je Punkt: Stand, Umsetzung, Commit

| Punkt | Stand | Umsetzung | Commit |
| --- | --- | --- | --- |
| TC-DD-3.5 | erledigt | `GeneralCommissioning.MatterInvoke` loggt bei CommissioningComplete zuerst `cmd_ok`/`cmd_err` und führt dann `completed()` aus (Fensterende, PASE-Schluss), weiterhin vor der Antwort. Test `node:TestCommissioningCompleteOverCASEClosesThePASESession` (siehe unten). | `48e450c13` |
| R1 | erledigt | `CommissioningSession` hat nur noch `AdoptFabric(fabric) error`. Der Stempel wird pro Kommando gesetzt (`rootCommissioningDispatcher`), nur für Endpoint 0 + OpCreds 0x3E. Wildcard-Kommandos bekommen keinen. Ein Fabric-Index, der nicht im Fabrics-Attribut der Root-OpCreds steht, liefert `errFabricNotHeld`. AddNOC loggt `adopt_refused`. Test: `bridge/commissioning_session_scope_test.go`. | `48e450c13` |
| R2 | erledigt | `contract.GeneralCommissioningServer` mit fünf Settern ersetzt `FailSafeServer` und `CommissioningWindowServer`. Erst werden alle Prüfungen ausgeführt, dann wird verdrahtet (L1). Der Paket-Doc in `bridge/bridge.go` ist nach fact-2 aktualisiert. Tests: `TestRootGeneralCommissioningNeedsTheCapability`, `TestRefusedRootAttachWiresNothing`. | `48e450c13` |
| R4 | erledigt | AddScene dekodiert über die Definition. Entfernt: Hand-Reader, `specserver.HandForm`/`SplitHandForm`. `core.AddSceneRequest` ist unexportiert. Bei doppeltem Wert-Tag gilt der letzte Wert. Test `TestParityMatterJS_AddSceneDuplicateValueTag`. Der by_design-Eintrag ist geschlossen (Closed-Tabelle, B3-Text). Inventar, ADR 0013 und matterjs-comparison sind nachgezogen. | `853fa3319`, `865ffed56`, `5ff6508cb` |
| R5 | erledigt | Die Prüfungen laufen auf den Werten des Requests. Erst danach nullt die MAX-Regel die gespeicherte Kopie. Mirrors `:294-303` vor `:308-319`, Prüfungen `:321-353` at db91886c. `RequestOf`. Paritätstest (a), (b) und Pointer-Fall. | `e4a7b6b82` |
| Typisiertes nil | erledigt | `valueenc.IsNilPointer` ist gemeinsam für wire und bridge. Tests in `cluster/wire` und `internal/valueenc`. | `caf45211a`, `4c076e182` |
| F5: keySets, Discriminator, Subject; L7 defaults; L2 Identifier-Tabellen | erledigt | Typen korrigiert. `TestIdentifierTypesMatchStored` prüft in beide Richtungen (die Rückrichtung über `go/ast` auf `stored.go`). | `fbb41ff04` |
| F1, F2, F4 (exchange) | erledigt | `exchange.TransportNamer` (UDP-Listener, BTP-Kanal); `stillBound` in allen drei Registrierungen; ein Remote ohne IP liefert `ErrUnboundRoute`. Tests: `client/exchange/bind_carrier_test.go`. | `bbfd554e5` |
| F7 Resolver | erledigt | Wird jetzt direkt in `startLocked` gesetzt. | `7f70bf1b9` |
| L3 lock / TC über RequestOf | erledigt | nil-Zeiger liefert INVALID_COMMAND. | `7f70bf1b9` |
| L6 Fehler von AttachRootClusters | erledigt | `mustAttachRoot` bzw. Inline-Prüfungen. | `48e450c13`, `865ffed56`, `431be5216` |
| contract/doc.go, CLAUDE.md:80 | erledigt | — | `48e450c13` |
| L8 Feldgrenzen-Provenienz | erledigt | Zitat wortgleich aus mains gelöschtem Test (nicht aus einer Notiz). | `865ffed56` |
| L9 Migrationsleitfaden, CHANGELOG (:19, :70, :66, opstate, #131-Eintrag, Exchange, lock) | erledigt | — | `865ffed56`, `5ff6508cb` |
| ADR 0034 / ADR 0013 / by_design | erledigt | B1- und B3-Texte; Familienlauf genannt. | `865ffed56` |
| Falsche Zitate beider Fable-Tabellen | erledigt | Alle Zeilen beider Tabellen; Pins auf db91886c, wo die Notiz es sagt. | `266b80144`, `bbfd554e5`, `48e450c13`, `e4a7b6b82` |
| Ratschen / Snapshots | erledigt | Off-Pin 3218 → 3208, Drift 402 unverändert, Reachability regeneriert, citecheck-Kommentar (3215/3218). | `121e6eafd`, `ce4f8a515`, `4c076e182` |
| Lint | erledigt | thelper, ungenutzter Helper. | `431be5216` |

## TC-DD-3.5: Ursache und Beleg

- **Harness:** `internal/chiptool/gocert_commissioning_test.go` `caseDD35`. Schritt 15 liest ab dem Cursor hinter
  der Zeile, die Schritt 14 gefunden hat (`matter.gencomm.cmd_ok command_name=CommissioningComplete`).
- **Ursache (#131, ef249d06f):** Der PASE-Schluss lief im Handler und damit vor dem `cmd_ok`-Log. Seine Zeile stand
  deshalb vor dem Cursor von Schritt 14. Gefehlt hat der Schluss nicht.
- **Beleg (gemessen):** Der Test war im Worktree auf `39c399502` rot:
  `pase_close_commissioning_complete_case_test.go:72: no matter.session.pase_close reason=commissioning_complete line after CommissioningComplete's cmd_ok (before it: true)`.
  Auf dem neuen Stand ist er grün.
- **Nicht gemessen:** ein neuer chip-tool-Lauf (`chiptool.yml` gocert + Familien) nach dem Push.

## Guards (HEAD 4c076e182)

`make ci` exit 0, `make ci-net` exit 0, `make race` exit 0
(Summary: `/private/tmp/claude-501/s/283057846937/scratchpad/fix/summary.log`).
Die Läufe davor waren aus folgenden Gründen rot:

- apidiff: `core.AddSceneRequest` war nicht benannt.
- lint: thelper und ein unbenutzter Helper.
- cite-check: summary.md nach dem Ratschen-Kommentar nicht regeneriert.
- cover-check: `valueenc` 94,7 % bei Floor 96 %.

Alle vier sind behoben. Einmal rot im großen Paralleltest war `fabrictest:TestSubscriptionEndsWhenItsSubjectReadsNothing`
(Commission-Timeout). Danach lief er viermal grün und auch in `make ci`/`race` grün. Dass es ein Last-Flake ist, ist
**unverifiziert**.

## Abweichungen

1. R1 stempelt nur 0x3E, nicht 0x30. Der Complete-Closer gehört jetzt zur GC-Capability, damit gilt geringste
   Autorität. `ClosePASESessions` ist entfernt.
2. F4 ist ein optionales Interface `TransportNamer`, keine Pflichtmethode von `Conn`. Grund: rund 320 Test-Aufrufstellen,
   und kein Pfad im Baum löst den Fall aus. Die echten Conns des Moduls sind fail-closed.
3. Das L8-Zitat stammt aus main, nicht aus einer Fable-Notiz.
4. ADR 0013: „GC“ → „CGEN“ (Familienname im Lauf), plus der Satz zur Statusänderung durch R5.

## Entscheidungen

- **Ein Interface `GeneralCommissioningServer`** statt eingebetteter Teile. R2 verlangt die fünf Setter gemeinsam.
  Teil-Interfaces würden Teil-Erfüllungen wieder benennbar machen, und das war die Lücke aus fact-2 A5
  (`CommissioningWindowServer` fehlte still). So gibt es eine Form, eine Prüfung, einen Fehler.
- **Existenzprüfung:** Sie läuft über das Fabrics-Attribut der Root-OpCreds, dekodiert über die Definition. Kein
  neuer Port; Host-eigene OpCreds werden gleich behandelt.
- **Wildcard-Invokes** bekommen keine Session.
- **CHANGELOG „Named for the API guard“:** nennt nur, was gegenüber v0.35.0 bricht. Die `contract`-Capabilities waren
  nie released.

## Ausgelassen

- Zweitnamen und M2: beim Agenten in `../go-fabric-r3`.
- R6: nur Issue-Text (unten).
- `DecodeFields`, wenn das erste Duplikat ungültig ist: Referenzfrage offen.
- ModeBase-Bytevergleich über die Derivationen.
- L10-Nits.
- Test für `attachOperationalResolver`.
- `client/exchange/session.go:168` (`ExchangeManager.ts:425-431`): die Notiz nennt nur `:182`, daher unverändert.
  Steht in der Leseliste.

## Fragen

Keine. Ob `TransportNamer` Pflicht von `Conn` wird, gehört zur einen Session-Schicht (ADR 0034, „What stays“).

## by_design-Kandidaten

Keine neuen. R4 schließt `BD-Matter-Commissioning-HandDecoders`, R5 ist eine Spiegelung.

## R6: Vorschlag für den Folge-Issue-Text

> **contract: the ACL entry form for the AddNOC admin-entry link.**
> `bridge.AdminEntrySource` / `bridge.AdminEntryReporter` are bridge ports only because they name
> `store.ACLEntry`, which `contract` (stdlib plus `datatype`) cannot import. Scope: a role-neutral ACL entry value
> in `contract` (privilege, auth mode, subjects, targets, fabric index; typed via `datatype`), the two capabilities
> moved to `contract`, `cluster/core` converting at its edge, `bridge.rootAdminEntryLink` asserting the contract
> forms. Acceptance: archcheck `contract` rule unchanged; `AttachRootClusters` still fails closed; CHANGELOG break
> with migration; the four consumers grepped. Owner decision R6: own PR, before the release.

## Liste für Fable zum Nachlesen

1. `cluster/core/general_commissioning.go`: Completion nach `cmd_ok`; Mirrors `FailsafeContext.ts:138-160` at db91886c.
2. `bridge/pase_close.go`: `Session.ts:331-344…` at db91886c.
3. `cluster/core/group_key_management.go`: neuer Mirrors-Block von `handleKeySetWrite`; `validateKeySet`
   `:335-337`, `:351-353` at db91886c.
4. `cluster/core/group_key_management_parity_matterjs_test.go`: `TestParityMatterJS_KeySetWriteChecksBeforeTheSentinel`.
5. `bridge/scenes_add_duplicate_tag_parity_matterjs_test.go`.
6. `notes/parity/by_design.md`: Closed-Zeile HandDecoders, TLVPermissive-Satz, `relaxed.go:94-101`, PeerPath-Intervals-Satz.
7. `bridge/fields_definition_decoders_test.go`: `TlvNumber.ts:145-156`, `ValidationError.ts:35-38` (aus main).
8. Korrigierte Zitate in:
   - `bridge/securechannel.go`
   - `client/exchange/manager.go` (`:282-533`, ohne `#onMessage`)
   - `client/exchange/session.go` (+ das unveränderte `:168`)
   - `client/exchange/exchange.go`
   - `transport/message/packet.go`
   - `secure/channel/session.go`
   - `client/exchange/channel.go`
   - `bridge/fields_definition.go`
9. ADR 0034 (Decision 8, MRP-Zeitwert); ADR 0013 (Amendment-Sätze und Tabellenzeilen).
10. `contract/commissioning.go`, Paket-Doc `bridge/bridge.go` (modul-eigen, Sicherheitspfad).

## Konsumenten

Entfernte Namen (`HandForm`, `SplitHandForm`, `FailSafeServer`, `CommissioningWindowServer`, `ClosePASESessions`,
`AddSceneRequest`) per grep gesucht:

| Konsument | Commit | Treffer |
| --- | --- | --- |
| openccu-loom | `e400a39a` | keine |
| go-ha2fabric | `6bc53a0` | keine |
| go-fabric-ui | `316c50c` | keine |
| go-fabric-server | `58d765f` | keine |
