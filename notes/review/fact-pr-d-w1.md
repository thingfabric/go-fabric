# Faktennotiz PR D, Welle 1 (D1, D2, D4) — Referenz-Read vor dem Merge

Gelesen 2026-12-08. Go: `wave/2026-12-08-pr-d` @ `4807ef808`. matter.js @ `db91886cbe` (`git rev-parse HEAD`),
connectedhomeip @ `6170af8461b`, matterjs-server-Datei per `git show 0bd06f2:…` aus `../matterjs-server`
(Arbeitsbaum dort steht auf `ef286b0`; gelesen wurde der Commit `0bd06f2`, den die Kommentare nennen).
Diff-Basis `485bc4010..HEAD`. **[U]** = nicht verifiziert. Nichts geändert außer dieser Datei.

## D1 — K10 Vertrauensmodus (Sicherheitspfad)

**Frage 1 — hält.**

- Nullwert/unbekannter Modus: `TrustMode` beginnt bei `iota + 1` (`controller/attestation/trust.go:21`);
  `attestation.Trust` gibt für alles außer den drei Modi `nil, error` (`trust.go:76-84`); `controller.Trust`
  → `trustFrom` gibt im `default`-Zweig `nil, ErrConfiguration` (`controller/open.go:94-101`), bevor der Snapshot
  gelesen wird. `ParseTrustMode` kennt nur die drei Namen (`trust.go:45-52`). Kein Pfad zu `TestStore()` oder
  `Unchecked()` ohne Nennung: `TestStore()` nur im `case Development` (`trust.go:77-78`), `Unchecked()` nur im
  `case None` (`trust.go:81-82`).
- „Kein Store": `nil` wird an drei Stellen abgelehnt — `checkRequired` (`controller/controller.go:440-441`),
  `commissioner.New` (`controller/commissioner/commissioner.go:286-288`), `attestation.Validate`
  (`controller/attestation/validate.go:109-111`, `ErrNoTrustStore` `:95`).
- `None` nur über Nennung: der ungeprüfte Zweig hängt am privaten Typ `unchecked` (`trust.go:99`, `isUnchecked`
  `:111-114`), den nur `Unchecked()` liefert (`trust.go:95`). Ein leeres `Layered` (Production ohne Snapshot und
  Ledger, `trust.go:70-80`) und ein `Layered{Unchecked()}` sind **nicht** `unchecked` → `checkChain` läuft und endet
  in `PaaNotTrusted` (`validate.go:294`): fail-closed.
- Befund wie matter.js: `validateCollecting` setzt für `Unchecked` `store = nil` und hängt den Warnbefund
  `DclServiceUnavailable` mit dem Text von matter.js an (`validate.go:189-201`); matter.js
  `packages/protocol/src/certificate/DeviceAttestationValidator.ts:359-366` (Bedingung `:359`, `findings.push`
  `:360-366`, Text wortgleich). CD-Signer ohne Dienst nur aus den eingebauten (`validate.go:226`,
  matter.js `:507-510`); `TrustedAsTestCertificate` nur mit Store (`validate.go:237`, matter.js `:525`).
- Stiller Durchfall in `validate.go` (früher `:172-178`, `vc.Store == nil`): weg. Der `nil`-Fall kommt nicht mehr
  bis dorthin (`:109-111`); der Zweig `store == nil` (`:195`) ist nur noch über `isUnchecked` erreichbar (`:190-192`).
- Restpunkt (kein Befund, Go-Idiom): ein typisiertes nil (`(*T)(nil)` als `PAAStore`) passiert die drei
  `== nil`-Prüfungen; es ist kein `unchecked`, also kein stiller Verzicht — der erste Methodenaufruf panikt, den
  `flow.validateAttestation` in einen Fehler wandelt (`controller/commissioner/flow.go:1107-1115`).
- `fabrictest`: `nil` → `attestation.TestStore()`, `NoAttestationStore` → `Unchecked()`
  (`fabrictest/controller.go:349-357`) — benannt im Testgeschirr, nicht `Trust(Development)` wie der Brief sagt;
  Wirkung gleich (Test-Wurzeln), kein Snapshot.

**Frage 2 — hält; deckt sich mit chip, weicht von matter.js ab → gewöhnliche `by_design`-Zeile nötig (fehlt).**

- matter.js: der Dienst ist optional (`DeviceAttestationValidator.ts:225-230`,
  `packages/protocol/src/peer/ControllerCommissioningFlow.ts:126-127`); `ControllerCommissioner.ts:720-722` reicht
  `undefined`, wenn die Umgebung keinen hat. „Nicht gesetzt" ist dort der ungeprüfte Lauf mit Warnung.
- chip: `DeviceCommissioner::Init` lehnt einen fehlenden Verifier mit `CHIP_ERROR_INVALID_ARGUMENT` ab
  (`src/controller/CHIPDeviceController.cpp:502-512`). (Der globale Default ist ein
  `UnimplementedDACVerifier`, nicht null: `src/credentials/attestation_verifier/DeviceAttestationVerifier.cpp:84-86`.)
- Urteil: `commissioner.New` folgt chip, nicht matter.js. Der Diff ändert an `notes/parity/by_design.md` nur
  eine Kamera-Zeile (`git diff 485bc4010..HEAD -- notes/parity/by_design.md`: 1 Zeile); ein Eintrag „kein
  Trust-Store ohne Nennung" existiert nicht (grep `DclServiceUnavailable|TrustMode|trust store`: Treffer nur
  `:3609`, `:4215`, `:4635-4636`, `:5098-5103`, `:9813-9815`, keiner dazu).

**Frage 3 — weder Ahead-Zeile noch eigene Divergenz; ein Satz in der Zeile aus Frage 2.**

- matter.js hat dort Booleans: `acceptsTestCertificates = acceptTestCertificates ?? fetchTestCertificates ?? false`
  (`packages/protocol/src/dcl/DclCertificateService.ts:433-435`), `fetchTestCertificates = false`
  (`packages/node/src/behavior/system/dcl/DclBehavior.ts:172`). Ein „unbekannter Wert" hat dort keinen Zustand →
  kein Marker, kein Ahead-Register. `TrustMode` ist ein Go-eigener Typ, der Fehler ist Typhygiene.
- Aber: „ungesetzt" hat in matter.js ein definiertes Ergebnis (keine Test-Wurzeln, Produktion), in Go einen
  Fehler. Das gehört als Satz in dieselbe Zeile wie Frage 2 (Vorschlag `BD-Matter-Attestation-TrustIsNamed`:
  matter.js `ControllerCommissioner.ts:720-722`, `DeviceAttestationValidator.ts:359-366`,
  `DclCertificateService.ts:433-435`; chip `CHIPDeviceController.cpp:502-512`; Grund A-K10; verschärft nur).
- Der Kommentar `trust.go:61-68` sagt genau das („mirrors" nur für „keine Test-Wurzeln ohne Option", der Fehler
  „is this module's") — hält.

## D1 — K1 `secure/mattercert/verify.go`

**Kein Prüfergebnis ändert sich — hält.** Im Stand `485bc4010` kommt `now`/`Now()` in `verify.go` nur in der
Typdefinition vor (`git show 485bc4010:secure/mattercert/verify.go | grep`: Zeilen 57, 64 — Interface und
`FixedTime`); keine Prüfung las die Uhr. `checkValidity` prüft unverändert nur Darstellbarkeit
(`verify.go:631-641`). `NewVerifier`: Länge vor dem Zugriff auf `[0]` (`verify.go:238-244`) — #3.

**Typkommentar (`verify.go:31-40`) — hält.** matter.js
`packages/protocol/src/certificate/kinds/OperationalBase.ts:99-106`: Kommentar „notAfter is not checked right
now" `:99`, TODO `:100`, `if (cert.notBefore * 1000 > Time.nowMs)` `:101`, `logger.warn` `:102`, auskommentierter
`throw` `:103-105`. Go loggt die Warnung nicht — der Kommentar behauptet das auch nicht.

**Satz „its own CA backdates every NOC by a year" (`verify.go:618-619`) — Tatsache hält, Begründung [U].**
`packages/protocol/src/certificate/CertificateAuthority.ts:304` (`generateNoc`: `notBefore: jsToMatterDate(now, -1)`),
ebenso RCAC `:233` und ICAC `:263`; `jsToMatterDate(date, addYears)` rechnet `addYears * YEAR_S`
(`packages/protocol/src/certificate/kinds/definitions/asn.ts:18-22`). „for the same reason" steht in matter.js
nirgends (kein Kommentar an `:226-234`, `:292-305`) → die drei Wörter müssen gehen, das Zitat muss hin:
„…, and its own CA backdates every certificate it issues by a year (CertificateAuthority.ts:233, :263, :304 at
db91886c) — a bridge whose clock …".

## D2 — K3 Fail-Safe-Vorbedingung (Sicherheitspfad)

**Frage 4 — hält.**

- Kein Überspringen: Konstruktor lehnt `nil` ab (`cluster/core/administrator_commissioning.go:308-310`,
  `bridge/commissioning_window.go:270-273`); Nullwert-Struct: `failSafeCheck == nil` → Busy
  (`administrator_commissioning.go:416-418`), `checker == nil` → Busy (`commissioning_window.go:782-784`).
  Kein Setter außerhalb der Tests (`grep failSafeChecker bridge/*.go`: nur `:205`, `:274`, `:780`;
  `isFailSafeArmed =` nur `cluster/core/export_failsafe_test.go:343`). Einzige Verdrahtung `node/root.go:293`,
  `node/commissioning.go:112-118`.
- Reihenfolge OpenCommissioningWindow: Fabric (`:458-461`) → `assertNoCommissioningInProgress` (`:462-464`;
  darin Fail-Safe `:416`, Controller `:419`, Fenster `:422`) → PAKE-Parameter (`:465-473`) → Discriminator
  (`:474`). matter.js `AdministratorCommissioningServer.ts`: `#adminFabric()` `:78`, Assert `:79`, PAKE `:82-90`,
  `#windowTimeout` `:91`, Discriminator `:92-97`; Assert selbst `:216-224` (Fail-Safe `:217-219`, Fenster
  `:221-223`). Timeout vor Discriminator bei matter.js, in Go umgekehrt (Timeout im Controller) — beide
  INVALID_COMMAND, wie der Kommentar sagt.
- OpenBasic: Fabric `:566`, Assert `:569`; matter.js `:120-122`; chip
  `src/app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:94` (Fail-Safe → Busy;
  dort **nach** der Fensterprüfung `:93`, bei OpenCommissioningWindow Fail-Safe `:53` **vor** Fenster `:55` — beides
  Busy, nicht beobachtbar).
- Vor Fabric/Busy liegen nur Dekodierung (`:440-443`, `openBasicWindowTimeout`) und die BC-Feature-Prüfung
  (UnsupportedCommand) — bei matter.js dekodiert die Schicht davor ebenfalls.
- Kein Lock über der Probe: `a.mu.RUnlock()` `:436` vor jedem Aufruf; `w.mu.RUnlock()` vor
  `checker.FailSafeArmed()` (`commissioning_window.go:779-782`).
- Restpunkt wie oben: ein typisiertes nil als `FailSafeChecker` passiert `== nil`; `FailSafeArmed` sperrt `g.mu`
  (`cluster/core/general_commissioning.go:1535-1539`) → Panik, kein stilles Überspringen.

**Frage 5 — Zeilen am Pin `db91886cbe`** (Kommentar `administrator_commissioning.go:444-456`):

| Im Kommentar | Am Pin |
| --- | --- |
| „then (at db021da0) the PAKE parameters (:82-90" | `:82-90` — unverändert richtig; „(at db021da0)" streichen |
| „#windowTimeout :223-235" | Aufruf `:91`, Funktion `:229-239` |
| „discriminator (:92-97" | `:92-97` — richtig |

Dazu im selben Abschnitt noch auf dem alten Pin (nicht im Diff, aber in der berührten Funktion):
`:479` „…Server.ts:200 at db021da0 `this.state.adminFabricIndex = …`" → am Pin `:203`; `:482` „matter.js :201
… rootVendorId" → `:204`; gleiche Zeilen in `:157`, `:243`, `:267`.

## D2 — K7 `NewGeneralCommissioning`

**Frage 6 — hält; richtig ist `:40-43` / `:45-48`, die Notiz `:39-42` ist falsch.**
`packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts`: `:38` `const bci`, `:39` leer,
`:40-43` `if (bci.failSafeExpiryLengthSeconds === undefined) { … = 60; }`, `:44` leer, `:45-48` dasselbe für
`maxCumulativeFailsafeSeconds = 900`. Go: 0 → 60 (`general_commissioning.go:300-302`), 0 → 900 (`:303-305`),
kein Anheben mehr, Attribut = Feld (`:326`, `:328`, `:484-485`). ArmFailSafe ist im Diff nicht berührt (der Diff
der Datei endet vor `inst := gencommInst`); die Kumulativgrenze wirkt über `:786-799` wie zuvor.
Zwei Folgen, die im CHANGELOG stehen sollten: (a) die frühere Untergrenze 900 für **beide** Werte fällt — ein
Host mit `CumulativeFailSafeMaxSeconds: 300` bekommt jetzt 300 statt 900; (b) ein ausdrückliches 0 ist in Go
nicht setzbar (matter.js serviert ein gesetztes 0, weil nur `undefined` ersetzt wird, `:40`, `:45`) — Go-Nullwert-
Idiom, im Kommentar `:296-298` als „(here: 0)" benannt.
Nebenbei: matter.js' eigener Kommentar `:46` sagt „5 minutes", der Wert `:47` ist 900.

**Frage 7 — Zeile im „Ahead of matter.js"-Register nötig (fehlt).**
matter.js prüft das Paar nicht (`:37-48`: kein Vergleich; Schema `general-commissioning.element.ts:146` nur
`constraint: "desc"`). chip: `static_assert(MAX_CUMULATIVE >= EXPIRY_LENGTH)`
(`src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:186-187`). Go lehnt bei der
Konstruktion ab (`general_commissioning.go:310-313`). Das ist Verhalten, wo matter.js keines hat, mit chip als
Quelle → Workflow-Schritt 5: Registerzeile, Marker „`GeneralCommissioningServer.ts:37-48` (absence: kein Vergleich
der beiden Werte)", Quelle chip `:186-187`, Vorschlag `BD-chip-GeneralCommissioning-FailSafeLimitsConsistent`.
Keine gewöhnliche Divergenz: matter.js modelliert die Prüfung nicht, es entscheidet sie nicht anders.
Zitat `:186` im Code ist richtig (Zeile des `static_assert`; die Meldung steht `:187`).

**Frage 8 — Namen.**
matter.js-Zustand: `state.basicCommissioningInfo.failSafeExpiryLengthSeconds` und
`state.basicCommissioningInfo.maxCumulativeFailsafeSeconds` (`GeneralCommissioningServer.ts:38`, `:40-47`);
Modell: `FailSafeExpiryLengthSeconds`, `MaxCumulativeFailsafeSeconds`
(`packages/model/src/standard/elements/general-commissioning.element.ts:145-146`) — „Failsafe" im zweiten mit
kleinem s. Go-Wire-Struct heißt schon so (`general_commissioning.go:484-485`).
Empfehlung: `GeneralCommissioningConfig.FailSafeMaxSeconds` → `FailSafeExpiryLengthSeconds`,
`CumulativeFailSafeMaxSeconds` → `MaxCumulativeFailsafeSeconds` (Schreibweise des Modells, auch das kleine s);
`ErrFailSafeLimitsContradict` bleibt. Konsumenten: `FailSafeMaxSeconds` 0 Treffer in `openccu-loom` @ `62595cf9`,
`go-ha2fabric` @ `67e3fc0`, `go-fabric-ui` @ `316c50c`, `go-fabric-server` @ `0a18d37` (`grep -rn --include='*.go'`);
im Modul außerhalb von `cluster/core/general_commissioning.go` und Tests kein Setzer.

## D4 — `controller/camera/provider_arguments.go`

Quelle lokal lesbar (`git show 0bd06f2:packages/ws-controller/src/camera/webRtcProviderArguments.ts`, 373 Zeilen).
Alle genannten Zeilenbereiche treffen das genannte Konstrukt: `:18-32`, `:110-117`, `:119-120`, `:122-137`,
`:139-160`, `:162-186`, `:188-195`, `:197-226`, `:228-235`, `:237-269`, `:271-278`, `:280-316`, `:318-329`,
`:331-344`, `:346-373`.

| Go | Urteil | Was nicht mehr stimmt |
| --- | --- | --- |
| `checkRequest` (`:379-386`) | **hält** | sagt „follow … on the typed request; its JSON key matching is the host's" — beansprucht nur die Regel. Nicht übernommen: „must be an object" `:339`, Subjekt „`<name>` payload" `:338` (Form) |
| `check` (`:309-315`, „Mirrors :280-316") | **hält nicht ganz** | drei Regeln der Quelle haben kein Gegenstück: Schlüssel-Kanonisierung/„unknown key" nach Namen `:290-297` (Go: Feld-ID, `:325-326`), doppelter Schlüssel `:298-301` (Go überschreibt `stated[id]`, `:327`), **null auf optionalem, nicht nullbarem Feld = ungesetzt** `:303-305` (Go lehnt jedes null auf nicht nullbarem Feld ab, `:329-332`). Die letzte ist eine Regel, keine Form; sie ist mit dem JSON-Abgleich an den Host gegangen (`notes/review/issue-e15-server.md:34`, `:56`) |
| `structCheck` (`:298-300`, „Mirrors :271-278") | **hält für die Regel** | `isRecord`-Prüfung `:275` und „spelled the way this API's events emit it" `:271` sind JSON-Form |
| `listCheck` (`:94-97`, „Mirrors :139-160") | **hält nicht ganz** | Längen- und Eintragsregel stimmt (`:143-158`); der Array-Typtest `:152` entfällt; **„the constraint the field states for its entries"** (`Constraint.Entry`, Go `:103-106`) zeigt `:139-160` nicht: `converterFor(entry)` liest `entry.constraint` (`:123`, `:142`), nicht `field.constraint.entry`. Ob matter.js dem Eintrag die Eintragsgrenze der Liste gibt: am Pin `db91886c` ist `ValueModel.constraint` der eigene Wert (`packages/model/src/models/ValueModel.ts:38-40`); welche matter.js-Version matterjs-server `0bd06f2` auflöst **[U]** |
| `checkFor` (`:143-146`, „Mirrors :162-186") | hält für die Regel | Bool-Typtest `:176-180` entfällt (Go: kein Test, `:164-165`) |
| `contractFor` (`:271-274`, „Mirrors :237-269") | hält für die Regel | Kollisionsprüfung der kanonischen Schlüssel `:250-255` entfällt (IDs) |
| `stringCheck` (`:68-73`) | hält, eine Zuschreibung falsch | „with this controller's floor of one byte": die Untergrenze 1 ist matterjs-servers eigene (`wireArgumentChecks.ts:38-43` at `0bd06f2`, `value.length === 0`), nur die Zähleinheit ist Go-eigen |

Empfohlene Formulierung (beansprucht die Regel, nicht die Form):

- `check`: „The rules follow matterjs-server's toFields (…:280-316 at 0bd06f2): a member the contract does not
  know is refused, null only where the field is nullable, every value by its field's check, every mandatory field
  stated. Its key matching, its refusal of a key stated twice (:298-301) and its reading of null on an optional
  non-nullable key as unset (:303-305) belong to the JSON form and are the host's."
- `listCheck`: „The length and per-entry rule follows … :139-160; the constraint the field states for its entries
  is this module's addition, and the array type test has no counterpart on an encoded request."
- `structCheck`, `checkFor`, `contractFor`: „Mirrors" → „The rule follows"; je ein Halbsatz, was Form war.
- `stringCheck`: „a ceiling with the floor of one (wireArgumentChecks.ts:38-43), or a floor alone".

## Weitere Zitate im Diff (Stichprobe, 34 gelesen)

Richtig am Pin (Grund für Verhalten): `trust.go:66` (`DclCertificateService.ts:433-435`), `trust.go:91`
(`DAV:359-366`), `validate.go:104` (`DAV:283-293`), `validate.go:44` (`DAV:224-230`), `validate.go:184`
(`DAV:355`), `open.go:86-87` (`:1095-1104` — „Always fetch production" `:1095-1096`, `fetchTestCertificates`
`:1103-1104`; `:433-434`), `trust_internal_test` (`DclBehavior.ts:172`), `administrator_commissioning.go:234-238`
(chip `:53`, `:94`; matter.js `:216-224`), `:409` (`:216-224`), `:445` (`:70-113`), `:448` (`:171-180`),
`:562` (`:116-127`, `:171-180`, `:216-224`), Testkommentare K3 (dieselben Zeilen),
`general_commissioning.go:240`, `:247`, `:276`, `:296` (`:40-43`, `:45-48`), `:250`, `:308` (chip `:186`),
`verify.go:39`, `:614` (`OperationalBase.ts:99-106`), `node/security.go:70` (`Noc.ts:174-188`, unverändert
übernommen, nicht neu gelesen **[U]**), `provider_arguments.go` 15 Bereiche (oben),
`provider_route.go` (`docs/websockets_api.md:1868-1900` at `0bd06f2`: Abschnitt beginnt `:1868`).

Zu korrigieren:

1. `cluster/core/administrator_commissioning.go:450-454` — „(at db021da0)" streichen; `#windowTimeout :223-235`
   → `:229-239` (Aufruf `:91`). `:82-90` und `:92-97` bleiben.
2. `cluster/core/administrator_commissioning.go:157`, `:243`, `:267`, `:479`, `:482` — `…Server.ts:200`/`:201 at
   db021da0` → `:203` (adminFabricIndex) / `:204` (adminVendorId, `rootVendorId`) at db91886c.
3. `controller/attestation/validate.go:224` — `DeviceAttestationValidator.ts:458-486 at db021da0` zeigt am Pin
   die notBefore- und Revocation-Prüfung; der CD-Signer-Schritt steht `:503-533` (Lookup `:507-510`, unbekannt
   `:511-516`, Signatur `:517-524`, Test-Signer-Befund `:525-533`). Die Zeile grenzt an geänderte Zeilen.
4. `secure/mattercert/verify.go:618-619` — „for the same reason" streichen, `CertificateAuthority.ts:233, :263,
   :304 at db91886c` zitieren.
5. `controller/camera/provider_arguments.go` — `check`, `listCheck`, `structCheck`, `checkFor`, `contractFor`,
   `stringCheck` wie oben umformulieren.
6. `controller/camera/session.go:754-756` (`validateICEServers`, „Mirrors … :56-120") — `:56-61` ist
   `canonicalKey` (JSON); die Regel steht `:76-108` (`toIceServer` `:76-100`, `toIceServers` `:103-108`).
7. `controller/camera/provider_route.go` (`ProvideOffer`, „Mirrors matterjs-server's
   send_webrtc_provider_command … :1868-1900") — die Stelle beschreibt ein JSON-Kommando; die übernommene Regel
   ist `:1895` („establish a session. The server fills in the originating endpoint …"). „Mirrors" → „follows the
   session rule of".
8. `cluster/core/general_commissioning.go:775` (nicht im Diff) — `:89-106 at db021da0` → am Pin `:90-95`,
   `:101-107` (laut `plan-pr-d.md` §1.1; hier nicht neu gelesen **[U]**).

Fehlende Registereinträge (`notes/parity/by_design.md`):

- Ahead-Register: K7 kumulativ < einzeln abgelehnt (Frage 7).
- Gewöhnliche Zeile: Trust-Store und Modus müssen genannt sein (Fragen 2 und 3).
