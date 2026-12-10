# Fact note W10 — [FABLE]-Marken und Referenzsätze im neuen Text

Gelesen: Worktree `go-fabric-w10`, Branch `bc-w10`, HEAD `de0e5c3e3`, Diff `a76c59c1f..de0e5c3e3`.
matter.js `db91886cbe74` (= HEAD von `../matter.js`, = `parity/schema.json:7`), connectedhomeip `6170af8461b1`
(= HEAD von `../connectedhomeip`); beide per `git log -1` geprüft.
**Nichts ausgeführt** (kein Test, kein Build). „Gemessen" = an der Zeile gelesen; „gefolgert" steht so da.
Alle matter.js-Zeilen unten am Pin `db91886c`, sofern nichts anderes dasteht.

Kurzurteil: **kein high. Zwei medium** (M1 `BD-Matter-ArmStartsBeforeItIsJudged` „Who sees it: nobody" trägt nicht;
M2 `BD-Matter-ObserverPanicContained` „The fabric events log…" gilt nicht für alle Fabric-Ereignisse).
**Fünf low** (Zitat-/Präzisionsfragen). Alle sechs Marken beantwortet, Ersatztexte unten.

---

## Teil 1 — die sechs Marken

### 1. `by_design.md:4613-4619` `BD-Controller-KeysBehindSigner`, „Device side" — Schwere none (Lücke gefüllt)

Gemessen:
- `packages/protocol/src/certificate/DeviceCertification.ts:20` `#privateKey?: PrivateKey;`
- `:70` `this.#privateKey = Bytes.isBytes(config.privateKey) ? PrivateKey(config.privateKey) : config.privateKey;`
- `:178-183` `Configuration { privateKey: PrivateKey | Bytes; certificate; intermediateCertificate; declaration }`,
  `:185` `Definition = Configuration | (() => Promise<Configuration>)`
- `:50-64` ohne Konfiguration: Entwicklungs-DAC, `privateKey: PrivateKey(dacKeyPair.privateKey)` (`:59`)
- `:147-150` `sign`: `this.#crypto.signEcdsa(privateKey, [data, session.attestationChallengeKey])`
- `packages/general/src/crypto/Crypto.ts:178` `abstract signEcdsa(privateKey: JsonWebKey, data: Bytes | Bytes[])`
- `packages/general/src/crypto/Key.ts:210-220` „EC key with extractable private fields", `PrivateKey` mit `d`,
  `privateBits`, `privateKey`, `keyPair`
- `packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:561-568` baut
  `new DeviceCertification(crypto, this.state.certification, productDescription)`, `:623`
  `certification?: DeviceCertification.Definition`; AttestationRequest signiert über `certification.sign` (`:114`).

Gefolgert: es gibt **keine Naht** für einen DAC-Schlüssel außerhalb des Prozesses. Die Provider-Funktion (`:185`)
verschiebt nur, *wann* der Schlüssel geliefert wird; geliefert wird der Schlüssel selbst. Der einzige Umweg ist die
abstrakte `Crypto.signEcdsa`, die das Schlüsselmaterial als JWK bekommt — keine dokumentierte Schlüssel-Naht.
Gestützt zusätzlich durch `grep -iE 'signer|hsm|keystore|secure element'` über `packages/general/src/crypto`,
`packages/protocol/src/certificate`, `…/fabric`, `packages/node/src/behaviors/operational-credentials`: kein
einschlägiger Treffer. Kein Volltext-Beweis über den ganzen Baum.

**Ersatztext** (ersetzt „Where matter.js keeps the DAC key was not read for this entry [FABLE: …]."):

> matter.js holds the DAC key in the process as well: `DeviceCertification` keeps it as `#privateKey?: PrivateKey`
> (`packages/protocol/src/certificate/DeviceCertification.ts:20` at `db91886c`), set from the configuration's
> `privateKey: PrivateKey | Bytes` (`:70`, `:178-183`) — the host's value, the value its asynchronous provider
> returns (`Definition`, `:185`) or a generated development key (`:50-64`) — and signs the attestation with
> `crypto.signEcdsa(privateKey, …)` (`:147-150`), which takes the key itself as a `JsonWebKey`
> (`packages/general/src/crypto/Crypto.ts:178`). The provider defers when the key arrives, not where it lives:
> there is no seam for a DAC key the process cannot read (inferred from these lines). The matter.js marker of the
> device side is `DeviceCertification.ts:179`.

### 2. `by_design.md:2080-2086` `BD-Matter-CaseInitiatorPeerCATs` — caught up: ja; Retired-Tabelle: ja — Schwere low

Gemessen (`packages/protocol/src/session/case/CaseClient.ts`):
- `:280-287` voller Handshake: `caseAuthenticatedTags: peerCaseAuthenticatedTags` aus `Noc.fromTlv(peerNoc).cert`
  (`:285`), nach `:289-291` Signaturprüfung und `:314` `fabric.verifyCredentials`.
- `:355` die neue Sitzung bekommt `caseAuthenticatedTags: peerCaseAuthenticatedTags`; `:366` der Resumption-Record
  ebenso.
- `:174-179`, `:211` Resumption: die CATs kommen aus dem Record.
- `:399-404` `PairOptions.caseAuthenticatedTags`: „Not applied yet; the option is ignored. The session CATs are the
  CATs from the peer's NOC of the full CASE that created the session; a resumed session takes them from the
  resumption record."
- Go: `secure/sigma/initiator.go:333-340` hebt die CATs aus dem authentifizierten NOC.

Urteil: Der erste Absatz des Eintrags („gives a fully handshaken initiator session the CATs it was *configured*
with") trägt am Pin nicht mehr; am Pin gibt es keine Abweichung. Der Eintrag sagt das seit dem db021da0-Lift selbst
(„Caught up at the db021da0 lift … This entry stays as the record of the earlier difference"), und
`notes/parity/pin-lifts.md:432` führt ihn als „caught up outside the register". Die Retired-Tabelle ist genau dafür
definiert (`by_design.md:4008-4010`: „Entries that recorded a divergence the module no longer has … the text is in
Git history") → **der ganze Eintrag (Zeilen 2062-2101, inkl. des `---`-Absatzes) geht, die Zeile kommt.**
Nicht gegengelesen: `client/handshake` (die P1-Hälfte); die Aussage dazu stammt aus dem Eintrag selbst.

**Zeile für `### Retired entries`** (Format `| Entry | Retired | Reason |`):

> | BD-Matter-CaseInitiatorPeerCATs | 2026-12-07 (wave v0.36.0, W10, decision A85) | Caught up and closed: matter.js's initiator takes a fully handshaken session's CATs from the peer's NOC once the Sigma2 signature and the chain are verified (`packages/protocol/src/session/case/CaseClient.ts:280-287`, `:289-291`, `:314`, `:355` at `db91886c`), stores them in the resumption record (`:366`), gives a resumed session the record's (`:174-179`, `:211`) and ignores its configured option (`:399-404`), since #4884 at the db021da0 lift (`notes/parity/pin-lifts.md`). `secure/sigma` (`Initiator.processSigma2`) did so before, and `client/handshake` since wave P1 of that lift; no divergence remains. `TestPeerInitiator_FullHandshakeAgainstResponder` stays as a parity case. |

Folgearbeit (nicht von mir geändert): `secure/sigma/initiator.go:336-337` nennt die ID („See notes/parity/by_design.md
BD-Matter-CaseInitiatorPeerCATs for matter.js's narrower source") — am Pin sachlich falsch und nach dem Rückzug laut
Tabellenkopf „stale". Vorschlag für den Kommentar:

> // (Matter §6.6.2.1.2; chip CASESession::HandleSigma2 extracts them
> // the same way, and matter.js does since #4884:
> // packages/protocol/src/session/case/CaseClient.ts:285, :355 at db91886c).

Unverifiziert: ob ein Skript (citecheck/docscheck) BD-IDs in Go-Kommentaren gegen die Tabelle hält.

### 3. `by_design.md:9705-9707` `BD-Matter-ArmStartsBeforeItIsJudged` — **medium (M1)**; Register by_design: ja

Gemessen, matter.js: `GeneralCommissioningServer.ts:82-88` Urteil (CASE + Fenster + nicht armed → MatterFlowError →
BusyWithOtherAdmin `:122-129`), `:101-107` `new ServerNodeFailsafeContext`, `:113` `beginTimed`;
`FailsafeContext.ts:48` `#rootCertSet = false`, `:61` frischer `FabricBuilder`. Die zitierten Zeilen tragen.

Gemessen, Go:
- `general_commissioning.go:672` `settleArmLocked` **vor** dem Urteil `:689` (Record `:810`).
- `general_commissioning_rollback.go:96-116` `startFailSafeLocked` → `FailSafeStarting`; `:111-113`
  `errGencommArmFabricUnsettled`, wenn die Rolle den Fabric der armenden Sitzung zurückgibt; „The IM layer answers
  it as FAILURE" (`:180-184`).
- `node/root.go:849-854` `FailSafeStarting` → `ctl.PrepareCredentials` → `operational_credentials.go:865-877`
  `prepareFreshFailSafe`: `clearPendingState`, dann `rollbackPendingLocked` und `reportRolledBack`.
- `operational_credentials.go:970-996` `reportRolledBack`: ein zurückgerollter AddNOC ist eine Fabric-Entfernung
  mit den Folgen von RemoveFabric (`notifyFabricRemoved`, `notifyChanged`, `fabricRemoved.emit` — Sitzungen,
  Subscriptions, Gruppenzustand laut Kommentar `:979-989`); ein zurückgerollter UpdateNOC wird gemeldet.

Urteil: „Who sees it: nobody" trägt **nicht** für genau den Zustand, für den der Schritt da ist. Ohne hängende
Zeile stimmt der Satz (gefolgert: nur `clearPendingState`, und die NOC-Kommandos verlangen den Fail-Safe). Mit
einer Zeile, die ein früherer Rollback nicht landen konnte, hat ein abgewiesener Arm beobachtbare Wirkung:
(1) der Fabric wird vor der Antwort BusyWithOtherAdmin entfernt bzw. der UpdateNOC zurückgenommen;
(2) kommt der Arm aus der Sitzung dieses Fabrics, ist die Antwort FAILURE statt BusyWithOtherAdmin, weil
`:111-113` vor `:689` läuft. matter.js kennt den Zustand nicht (kein Gegenstück zu einer hängenden Zeile; gefolgert
aus `FailsafeContext.ts:48`, `:61` und fact-w6-c4 Teil 1 (a)) — die Differenz liegt also ganz in der eigenen
Nachsorge und läuft in die Richtung des zurückgerollten Zustands.
Register: **by_design ist richtig** — bewusst, begründet (R2-P2-dr-noc-04), kein Gap; die Findings-Liste ist für
nicht bewusste Lücken. `fact-w6-c4.md` hat „ohne sichtbare Wirkung" ausdrücklich als *gefolgert* markiert und
`prepareFreshFailSafe` nicht bis `reportRolledBack` verfolgt; die Folgerung war zu weit.

**Ersatztext** (ersetzt ab „Who sees it: nobody, by inference —" bis einschließlich der `[FABLE: …]`-Marke; der
„Why:"-Satz bleibt davor oder danach unverändert stehen):

> Who sees it: nobody while no row is pending — disarmed, the step then only clears the server's own pending
> state, and CSRRequest, AddNOC and AddTrustedRootCertificate need the fail-safe (`operational_credentials.go`),
> so a refused arm leaves nothing a command can observe (inferred from the lines, not run;
> `notes/review/fact-w6-c4.md` Teil 1 (a)). Where an earlier rollback did not land, the refused arm does that
> after-care: the pending row is rolled back before BusyWithOtherAdmin is answered — a pending AddNOC's fabric is
> removed with the consequences of RemoveFabric, a pending UpdateNOC is taken back (`prepareFreshFailSafe`,
> `reportRolledBack`, `cluster/core/operational_credentials.go:865-877`, `:970-996`) — and an arm from that
> fabric's own session is answered FAILURE instead, because the start's verdict comes before the judgement
> (`errGencommArmFabricUnsettled`, `general_commissioning_rollback.go:111-113` before
> `general_commissioning.go:689`). matter.js has no row left pending to compare with: a new context's state comes
> with the object (above).

### 4. `by_design.md:3312-3315` `BD-Matter-ObserverPanicContained` — Marke beantwortet; dazu **medium (M2)**

Gemessen:
- `packages/general/src/util/Observable.ts:357-362` catch → `handleError`; `:229-231` Default `throw error`;
  `:209-212` Handler als Konstruktor-Option; der Wurf verlässt `emit` aus der Schleife `:352-362` (async-Zweig
  `:373-378`, `:392-396` ebenso) — die Observer danach laufen nicht.
- `packages/protocol/src/common/FailsafeContext.ts:51` `#commissioned = AsyncObservable<[], void>();` — **kein
  Handler**. `:152` `await this.commissioned.emit();` in `completeCommission`, vor `:157` `closePaseSession` und
  `:159` `close`. Beobachter: `packages/protocol/src/protocol/DeviceCommissioner.ts:164`
  `failsafeContext.commissioned.on(async () => await this.endCommissioning());` (das Zitat des Go-Codes trägt).
- Sitzungsende: `packages/protocol/src/session/Session.ts:71` `#closing = ObservableValue();` — **kein Handler**,
  emittiert `:311` in `initiateClose`; die Sitzungsmenge `deleted` ist `Observable()` ohne Handler
  (`packages/general/src/util/Set.ts:249`). (Mit Handler, zum Vergleich: `NodeSession.ts:71`, `:74`
  `#established`, `#superseded`.)
- Fabric-Ereignisse, `packages/protocol/src/fabric/FabricManager.ts:61-68`: `replaced`, `leaving`, `deleting`,
  `deleted` tragen `unhandled(…)` (`:63-66`; `:436-440` loggt); **`added` (`:62`) und `failsafeClosed` (`:67`)
  tragen keinen.**

Gefolgert (nicht ausgeführt): ein Fehler eines `commissioned`-Observers lässt `completeCommission` vor dem
Schließen der PASE-Sitzung und des Kontexts scheitern; einer eines `closing`-Observers wirft aus `initiateClose`.

M2: Der Satz „The fabric events log an observer's error instead (`BD-Matter-Node-ObserversSynchronous`)" stimmt nur
für vier der sechs Ereignisse. (Nebenbefund außerhalb des Diffs, low: `BD-Matter-Node-ObserversSynchronous`,
`by_design.md:3282-3286`, zählt `added` unter die geloggten — an db021da0 `FabricManager.ts:45` und am Pin `:62`
ohne Handler; die Zeilen dort sind zudem db021da0.)

**Ersatztext** für den ersten Teil des Eintrags (bis „… error instead (`BD-Matter-Node-ObserversSynchronous`)."):

> matter.js's `BasicObservable` catches an observer's error and hands it to `handleError`
> (`packages/general/src/util/Observable.ts:357-362` at `db91886c`), whose default throws it on (`:229-231`) —
> out of `emit`, so the observers after it do not run (`:352-362`); a handler of its own is a constructor option
> (`:209-212`). Of the fabric events `replaced`, `leaving`, `deleting` and `deleted` carry one that logs
> (`packages/protocol/src/fabric/FabricManager.ts:63-66`, `unhandled`, `:436-440`); `added` and `failsafeClosed`
> carry none (`:62`, `:67`). Neither do the events the root servers' and the session manager's observers
> correspond to: `failsafeContext.commissioned` is `AsyncObservable<[], void>()`
> (`packages/protocol/src/common/FailsafeContext.ts:51`), observed by the commissioner
> (`packages/protocol/src/protocol/DeviceCommissioner.ts:164`) and awaited by `completeCommission` before it
> closes the PASE session and the context (`FailsafeContext.ts:152`, `:157`, `:159`); a session's `closing` is
> `ObservableValue()` (`packages/protocol/src/session/Session.ts:71`, emitted at `:311`) and the session set's
> `deleted` is `Observable()` (`packages/general/src/util/Set.ts:249`). An observer's error there reaches the
> emitter — read from these lines, not run.

Die `[FABLE: …]`-Marke am Ende des Eintrags entfällt ersatzlos; der Rest („Here every observer …" bis „By design:
…") bleibt.

### 5. `matter_behaviour_findings.md:494` F-db91886c-13 — Schwere none (Marke beantwortet)

Gemessen (`packages/protocol/src/action/server/AttributeReadResponse.ts`):
- `:235-236` Kommentar: „Order prescribed by core spec 8.4.3.2: a View-privilege pass gates element-existence
  disclosure, existence checks follow, then the actual-privilege pass gates the data."
- `:240-247` Location = die des Clusters, sonst `{ path: none, endpoint: endpointId, cluster: clusterId }` aus dem
  Pfad, plus `owningFabric`. `:250-252` `#authorize(session, path, AccessLevel.View, location)` → bei Ablehnung
  `return`.
- `:463-485` `#authorize`: `session.authorityAt(level, location)`; `Unauthorized` → `addStatus(path,
  Status.UnsupportedAccess)` (`:474-476`).
- `packages/node/src/behavior/context/server/RemoteActorContext.ts:219-246` `authorityAt` (liefert nur Granted
  oder Unauthorized; „TODO - Matter 1.4 - add support for ARLs" `:218`), `:263-285` `aclEndpointContextFor`: für
  einen fehlenden Endpoint `{ id: number, deviceTypes: [] }` („to still do basic endpoint-based ACL checks").
- `:255-257` UnsupportedEndpoint, `:259-261` UnsupportedCluster, `:263-266` UnsupportedAttribute, `:267-270`
  UnsupportedRead, `:272` die Prüfung auf `limits.readLevel`.
- chip `src/app/reporting/Engine.cpp:159` `ValidateReadAttributeACL(…, Privilege::kView)` vor `:163`
  `ValidateAttributeIsReadable` (Kommentar `:143-145` „so we don't leak information"). Trägt.
- Go `endpoint/dispatcher.go:345-350` vor `:364`: trägt (Datei im Diff unverändert).

Antwort: **pro Cluster** — die View-Prüfung läuft einmal je konkretem Pfad, ihr Ort ist (Endpoint, Cluster); das
Attribut geht nicht ein. Ein abgewiesener Anfrager bekommt für einen Pfad mit fehlendem Endpoint
**UNSUPPORTED_ACCESS** (der Pfad wird gegen einen Endpoint-Kontext ohne Device-Types geprüft; ein ACL-Eintrag mit
Device-Type-Target gewährt dort also nichts — gefolgert aus `deviceTypes: []`); einer mit View bekommt
UNSUPPORTED_ENDPOINT. Zitat-Präzision: `:249` ist leer, exakt `:250-252` (none).

**Ersatztext** (ersetzt die `[FABLE: …]`-Marke am Ende des Eintrags; im Eintrag `:249-252` → `:250-252`):

> The check is per cluster: it asks for View at the path's endpoint and cluster — the cluster's own location, or
> the endpoint and cluster of the path where it does not resolve (`:240-247`, `#authorize`, `:463-485`) — once
> per concrete path, and no attribute enters it. A requester without View there is answered UNSUPPORTED_ACCESS
> whether or not the endpoint exists (`:474-476`; a missing endpoint is judged as one without device types,
> `packages/node/src/behavior/context/server/RemoteActorContext.ts:276-285`), one with View
> UNSUPPORTED_ENDPOINT (`:255-257`). So the fix is one View check on the endpoint and cluster ahead of both
> existence statuses; the attribute's own read level stays behind UNSUPPORTED_ATTRIBUTE (`:263-266` before
> `:272`), which is R2-P6-sec-1103's half.

### 6. `contract/description.go:98-99` — Schwere none (reiner Pin-Lift)

Gemessen: `packages/protocol/src/action/server/CommandInvokeResponse.ts:292-295` am Pin, wortgleich mit db021da0
(`git show db021da0:…` `:292-295`):

```
292            if (limits.timed && !this.session.timed) {
293                this.#errorCount++;
294                return this.#addStatus(path, commandRef, Status.NeedsTimedInteraction);
295            }
```

`limits` ist an dieser Stelle `command.limits` (`:238`); der Modell-Rückfall `:225-235` endet vorher in
UnsupportedCommand (`:269-271`). Der Wildcard-Zwilling steht `:392-394`. „reads the flag from the command's model"
— gefolgert (die Herkunft von `command.limits` im Cluster-Typ nicht gelesen).

**Kommentartext:**

```go
	// can add a command, never drop one the model marks. Mirrors matter.js
	// packages/protocol/src/action/server/CommandInvokeResponse.ts:292-295
	// at db91886c (`limits.timed && !this.session.timed`), which reads the
	// flag from the command's model for every cluster.
```

(`endpoint/dispatcher.go:1630` zitiert denselben Bereich; nicht im Diff, Pin dort nicht geprüft.)

---

## Teil 2 — Referenzsätze im neuen Text

| # | Datei:Zeile | Aussage | Am Pin | Schwere |
| --- | --- | --- | --- | --- |
| P1 | `docs/adr/0036-the-server-contract.md` „Than matter.js" | `AttributeReadResponse.ts:264-267` UNSUPPORTED_ATTRIBUTE | Konstrukt steht `:263-266`; `:267` ist schon `!limits.readable`. Herkunft: `notes/review/fact-w4-b6.md:75` (dort derselbe Versatz). | **low** |
| P2 | ebd. | `AccessControl.ts:162-201` RemoteActorSession: fabric, subject, fabricFiltered, timed, largeMessage | trägt (`:173`, `:179`, `:184`, `:189`, `:200`); ungenannt `authorityAt` `:166`, `command` `:195` | none |
| P3 | ebd. | `:206-209` lokaler Akteur umgeht die Zugriffskontrolle | trägt (`LocalActorSession`, Kommentar `:203-205`) | none |
| P4 | ebd. „Than connectedhomeip" | `SubjectDescriptor.h:30-49`, `AuthMode.h:28-35`, `AccessControl.cpp:434-440` | tragen alle drei (`kInternalDeviceAccess` `:31`; „implicit admin (PASE)" `:434-440`) | none |
| P5 | ebd. | Wildcard überspringt ein fehlgeschlagenes Attribut „as matter.js does"; FAILURE „matter.js for the interaction" | Stichprobe: `AttributeReadResponse.ts:420-425` trägt. `InteractionMessenger.ts:426-459` nicht nachgelesen. Herkunft `fact-w4-b6.md` §2 | none (Stichprobe) |
| P6 | `docs/adr/0019-…md` Amendment | „matter.js has no installing default either and fails when it applies"; `canConsent` false | trägt (`OtaSoftwareUpdateRequestorServer.ts:1293-1295`, `:1273-1281`, `:1381`) | none |
| P7 | `docs/adr/0025-…md` Amendment, `0035` | erklären ausdrücklich, keine Referenzaussage zu sein | — | none |
| P8 | Amendments 0014, 0017, 0018, 0026, 0032, 0033 | keine Aussage über matter.js oder chip (grep nach matter.js/chip/`.ts`/`.cpp`/mirror/reference über die hinzugefügten Zeilen, dann gelesen) | — | none |
| P9 | `by_design.md` `BD-Matter-OTARequestor-ApplierRequired` | `:1293-1295`, `:1297-1304`, `:1273-1281`, `:1376-1381`, `:739-742`, `:855` | tragen alle (Bedingung `userConsentNeeded` beginnt `:738`) | none |
| P10 | `by_design.md` `BD-Matter-AccessControl-EnsureEntryWholeEntry` | sieben Felder, kein `deviceType`; `subjects: []`; `setStateOf`; `AccessControlServer.ts:286-302`, `:183-190` | tragen (`WebRtcTransportRequestorServer.ts:157-166`, `:170-176`, `:178`; `:300-302` Rückkehr ohne Fabric eines Remote-Akteurs; `:183-190` leer → null). Die als unverifiziert markierte Frage bleibt unverifiziert. | none |
| P11 | `by_design.md:4592-4597` KeysBehindSigner | `Fabric.ts:75`, `:355-357`, `:375-380` | tragen (`:378` liest `this.#keyPair.privateKey`) | none |
| P12 | ebd. | „the CA's root key lives in `CertificateAuthority`'s state. There is no seam…" | ohne Zeile. Gemessen: `packages/protocol/src/certificate/CertificateAuthority.ts:53` `#rootKeyPair?: PrivateKey`, exportiert in `config` `:213`, `:220`; mit ICAC ist das Root-Schlüsselpaar optional (`:213` „rootKeyPair is optional when using ICAC", `:359-361`), dann liegt der ICAC-Schlüssel im Prozess (`:215`). | **low** |
| P13 | `node/node.go:172`, `node/observers.go:383-386` | `Observable.ts:55` `on`, `:70` `off` at db91886c | tragen | none |
| P14 | `node/observers.go:385-386` | `FabricManager.ts:41-48 at db021da0` (bewusst nicht gehoben) | am Pin `:61-68` (`#events`, `added` `:62` … `failsafeClosed` `:67`) | **low** (Lift möglich) |
| P15 | `matter_behaviour_findings.md:494` | `AttributeReadResponse.ts:249-252` vor `:255-267`; `Engine.cpp:159` vor `:163` | tragen (exakt `:250-252`) | none |

Textvorschläge:

- **P1** (`0036`): `(`AttributeReadResponse.ts:264-267`)` → `(`AttributeReadResponse.ts:263-266`)`.
- **P12** (`by_design.md`, KeysBehindSigner):
  > …so the private scalar is readable in the process; the CA's key lives in `CertificateAuthority`'s state
  > (`packages/protocol/src/certificate/CertificateAuthority.ts:53`, `#rootKeyPair?: PrivateKey`, exported with
  > the configuration, `:213`, `:220`; with an ICAC the root key pair is optional and the ICAC's is held instead,
  > `:213-215`). There is no seam for a key the process cannot read.
- **P14** (`node/observers.go:383-386`):
  ```go
  // detaches from at any time (packages/general/src/util/Observable.ts:55
  // `on`, :70 `off` at db91886c — the FabricManager events of
  // packages/protocol/src/fabric/FabricManager.ts:61-68 among them);
  ```

## Nicht gelesen

- `notes/parity/matter_behaviour_findings_closed.md` (27 neue Zeilen), `docs/security.md`, `docs/guides/*`,
  `docs/architecture.md`, `CHANGELOG.md`: nicht im Auftrag, keine Aussage darüber.
- `docs/matterjs-comparison.md`: nur der Diff überflogen — die drei geänderten Zeilen ändern Go-Namen, keinen
  Referenzsatz.
- `client/handshake` (Marke 2) und `InteractionMessenger.ts:426-459` (P5): nicht gegengelesen.
