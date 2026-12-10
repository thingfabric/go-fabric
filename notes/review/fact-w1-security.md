# Faktennotiz: Sicherheits-Gegenlesung Welle 1 (B1, B2/E7)

Fable-Read, 2026-12-06. Gelesen: Worktree `go-fabric-w1-b1` (`1e80fb2ed..9658332dc`: fb8c1a182 E21,
adb737b31 E13, 9658332dc Establishing-API), Worktree `go-fabric-w1-b2` (Commit `b58436254`, E7).
matter.js am Pin `db91886cbe74` (= `parity/schema.json` → `matter.sourceCommit`, Checkout `../matter.js` steht
auf diesem Commit). Kennzeichnung: **[M]** gemessen (Zeile gelesen / Kommando gelaufen), **[U]** unverifiziert.
Zeilen in `controller/attestation/validate.go` sind aus dem Diff-Hunk abgeleitet (±5), alle anderen aus der Datei.

**Ergebnis: 0 high, 0 medium, 11 low.** Nichts blockiert die Integration.

## 1. B1 — geprüfte Zusagen (alle halten) [M]

- **Responder** `secure/sigma/protocol.go` `verifySigma3Locked`: `Verify` `:1274` → FabricID-Vergleich `:1285-1288`
  → `verifyTranscript` `:1299` → erst danach `r.peerNodeID = peer.NodeID` `:1307`, `r.peerCATs = nil` `:1308`,
  Ersatz `:1309-1311`, Schlüssel `:1314-1322`. `peer` ist bis `:1299` nur lokal. CATs werden ersetzt, nie gemischt;
  ein neues Sigma1 setzt beide zurück (`:1119-1120`). Deckt sich mit CaseServer.ts `:290`, `:298-301`, `:303-305`,
  `:307`, `:314-327` am Pin (selbst gezählt).
- **Initiator** `initiator.go` `processSigma2`: `Verify` `:313`, `verifyTranscript` `:317`, im `peerMode` NodeID `:326`
  und FabricID `:329` nach der Signatur, CATs `:337-339`; in den Zustand erst am Ende (`i.peerCATs`, `i.peerNOC`,
  `i.state` nach dem Sigma3-Bau). Reihenfolge wie CaseClient.ts am Pin: `Noc.fromTlv` `:280-287`, `verifyEcdsa`
  `:289-291`, NodeID `:293-297`, FabricID `:298-302`.
- **`mattercert.Verify`** `verify.go:329`: ein `Decode`, `IsNOC` (verlangt NodeID **und** FabricID,
  `decode.go:250`), `checkNOCShape` (`:528`; NodeID im Operational-Bereich `:532`, FabricID ≠ 0 `:535`,
  `CheckCASEAuthTags` `:538` → `:498-514`: ≤ 3, Version ≠ 0, kein doppelter Identifier), Kette, Signatur; die
  Identität wird aus demselben `nocCert` gebaut (`:427-439`). Unlesbares Subjekt/CAT ist ein Fehler von `Verify`.
- **Signer**: `sigma.checkSigner` `sigma.go:858-867` und `attestation.CheckSigner` `signer.go:27-36` erzwingen
  `*ecdsa.PublicKey` auf P-256; `signTranscript` `sigma.go:877-894` und `attestation.Sign` `signer.go:46-66` parsen
  ASN.1, verwerfen Restbytes, prüfen `0 < r,s` und `BitLen ≤ 256`. Kein Pfad liest einen privaten Skalar aus dem
  DAC- oder Sigma-Signer: die einzigen `.(*ecdsa.PrivateKey)`-Assertions außerhalb von Tests liegen in
  `controller/ca/ca.go:477,553,567` (CA-Schlüssel, nicht B1) und `secure/attestation/files.go:159` (PKCS#8-Parser).
  `commissioner.Fabric.key` (`fabric.go:106-109`) ist der selbst erzeugte Schlüssel, nie der fremde Signer.
- **Establishing** `secure/operational/manager.go`: `OpenEstablishing` `:1303-1305` geht nur über `&s` (Stake;
  Stake-Prüfung und Install unter einem Lock in `openFromSigma` `:1316`), `establishing && !initiator` `:1345`,
  kein Supersede/Cap beim Install (`:1395-1398`). Ausgelassen wird die Session in `:272`, `:301`, `:426`, `:2010`,
  `:2016`, `:2407`, `:2449`, `:2490`. `CompleteEstablishment` `:1765-1794`: nicht establishing → `true`; hält die
  Id nicht mehr → `false`, Flag bleibt; sonst Flag aus, Supersession vor Eviction. Entspricht NodeSession.ts
  `:241-251` am Pin (gelesen).
- **`node/security.go` `complete`** `:1420-1456`: `!completed` → `CloseEntry` → `discard`; sonst
  `CompleteEstablishment`, bei `false` `discard` ohne Save; erst danach Log, `onOpened`, `save` → `persistAdmitted`
  (`:1463-1476`). Reihenfolge CloseEntry → CompleteEstablishment → persistAdmitted hält.

### Öffentliche Establishing-API — Urteil

Ein Host kann mit `OpenEstablishing` + `CompleteEstablishment` eine Session als established markieren, deren
Handshake nicht lief — **aber das konnte er vorher schon direkter**: `OpenFromSigmaWithStake` ist öffentlich und
installiert unter einem Stake sofort established, mit beliebigen Schlüsseln, PeerNodeID und CATs
(`manager.go`, die Zeilen vor `:1271`). Die Tabelle ist die des Hosts; wer den Manager hält, ist vertraut. Die neue
API fügt keine Fähigkeit hinzu, nur einen schwächeren Zwischenzustand. **Nicht schlimmer als die interne Naht.**
`SetOnEstablishmentCompletion` (`bridge/handlers.go:724-728`) meldet nur, es markiert nichts; ohne Hook liefert
`completeEstablishment` `completed` zurück (`:740-748`). Restrisiko siehe L7.

### Mirrors-Aussagen im neuen Code

Durch §1.1/§1.2/§1.5 gedeckt und von mir am Pin nachgezählt: CaseServer.ts `:290`, `:298-301`, `:303-305`, `:307`,
`:314-327`, `:331`, `:333-336`, `:344`; NodeSession.ts `:241-251`; Fabric.ts `:75`, `:355-357`.
Nicht gedeckt und von mir **nicht** gelesen [U]: `SessionManager.ts:750-769`, `:757-769`, `:336` — im neuen bzw.
angefassten Kommentar noch „at b25ed960" (`manager.go` Kommentar von `CompleteEstablishment` und in `openFromSigma`
`:1391-1393`), ebenso `node/security.go` `caseEstablishment`/`complete` („at b25ed960"). Siehe L8.

## 2. B1 — Befunde

| # | Stelle | Schwere | Begründung | Fix-Vorschlag |
| --- | --- | --- | --- | --- |
| L1 | `secure/sigma/sigma.go:859`, `secure/attestation/signer.go:28`, `cluster/core/operational_credentials.go:678`, `:1962` | low | Ein `crypto.Signer`, der einen nil-`*ecdsa.PrivateKey` hält, ist `!= nil`; `Public()` darauf panikt (gemessen: `s==nil:false`, nil pointer dereference) — früher war `PrivateKey: nil` / `DACPrivateKey: nil` ein sauberer Fehler bzw. der Null-Stub, jetzt Panik bei `New`, im Provider-Pfad bei der ersten Attestation-Anfrage, in `signTranscript` im Handshake. Im Modul selbst gibt kein Pfad einen typed nil hinein (`node/security.go:491-494`, `fabric.go` `case key != nil`); die vier Konsumenten nutzen die Felder nicht (grep, s. u.). | In `checkSigner`/`CheckSigner` vor `Public()`: `if k, ok := s.(*ecdsa.PrivateKey); ok && k == nil { return errNoSigner }`; Test dazu. |
| L2 | `sigma.go:890`, `signer.go:59` | low | Obergrenze ist 2^256, nicht die Gruppenordnung n. **Kein Sicherheitsproblem:** ein r oder s in [n, 2^256) ergibt eine Signatur, die jeder Verifizierer ablehnt (Handshake/Attestation scheitert beim Peer); nichts wird preisgegeben oder fälschbar, die Wire-Form (2×32 Byte) bleibt korrekt. Die Kommentare sagen ehrlich „(0, 2^256)". | Optional gegen `elliptic.P256().Params().N` prüfen (`Cmp(N) < 0`) — früherer, lokaler Fehler statt „Peer lehnt ab". |
| L3 | `sigma.go:877-894`, `signer.go:46-66`; `node/root.go` `checkProduct`/`attestationMaterialOf` | low | `Signer.Public()` wird nie mit dem Schlüssel im NOC bzw. DAC verglichen; nur `LoadChainFiles` tut das (`files.go:110-113`). Ein falscher externer Signer fällt erst beim Peer auf. War mit `*ecdsa.PrivateKey` genauso. | Vergleich beim Bau: `NewPeerInitiator`/Identity-Load gegen den NOC-Schlüssel, `node` gegen den DAC (`ErrKeyMismatch`). |
| L4 | `secure/sigma/protocol.go:1274-1299`, `initiator.go:313-317` | low | Sigma vertraut der `PeerIdentity` eines fremden `PeerVerifier` ungeprüft: `PublicKey == nil` bei `err == nil` panikt in `ecdsa.Verify` (gemessen), auf Netzeingabe; `NodeID == 0` würde übernommen. `mattercert.Verifier` kann beides nicht liefern; FabricID 0 scheitert am Vergleich `:1285`. | Nach `Verify`: `peer.PublicKey == nil` oder Kurve ≠ P-256 → `ErrSignatureInvalid`; NodeID außerhalb des Operational-Bereichs → `ErrPeerIdentityMismatch`. |
| L5 | `initiator.go:322` | low | Ohne `peerMode` (`NewInitiator`, `:90`) bleibt der Responder-NOC ungebunden (keine NodeID-/FabricID-Prüfung, keine CATs) — unverändert zu vorher; im Modul ruft außerhalb von Tests niemand `NewInitiator` (grep). Mit E21 ist die Identität immer da. | FabricID-Vergleich aus dem `peerMode`-Block herausziehen (immer), oder `NewInitiator` in dieser Welle entfernen (kein Deprecation-Fenster). |
| L6 | `protocol.go:1307-1311` vor `:1315` | low | NodeID/CATs werden gesetzt, bevor die letzte HKDF-Ableitung gelingen muss; scheitert sie, steht der Responder auf Failed, `PeerNodeID()` (`:406-410`, ohne Zustandsprüfung) liefert weiter die — authentifizierte — Id. Kein unauthentifizierter Wert, nur ein unsauberer Fehlerzustand; HKDF scheitert praktisch nie. | Zuweisung hinter die Schlüsselableitung ziehen. |
| L7 | `manager.go:1303`, `:1765`; `bridge/handlers.go:724` | low | Ein Host, der `OpenEstablishing` ruft, aber keinen Completion-Hook setzt (oder ihn nie `CompleteEstablishment` rufen lässt), behält Sessions, die Nachrichten bedienen, aber weder gelistet noch vom Per-Peer-Cap gezählt noch supersediert werden — unbegrenzt viele je authentifiziertem Peer. Der node-Pfad setzt den Hook immer (`node/security.go` `newCaseEstablishment`). Außerdem liest `CompleteEstablishment` `e.establishing` eines Entry eines **anderen** Managers unter dem falschen Lock. | Doc-Satz an `OpenEstablishing`: „ohne Abschluss bleibt sie unbegrenzt establishing und ungezählt"; optional eine Frist im Manager. Kein Blocker. |
| L8 | `manager.go` Kommentar `CompleteEstablishment` („SessionManager.ts:750-769 at b25ed960"), `openFromSigma` `:1391-1393`, `node/security.go` `caseEstablishment`/`complete` | low | Neue bzw. angefasste Mirror-Kommentare zitieren noch den alten Pin `b25ed960`; die Zeilen sind am Pin `db91886c` von mir nicht gelesen [U]. | Zitat-Skript + Opus auf `db91886c` heben; `SessionManager.ts:750-769` einmal am Pin gegenlesen. |

Konsumenten-Grep (Auswirkung L1, Bruch E21/E13): `DACPrivateKey`, `DACKey`, `sigma.Identity{`,
`VerifyAndExtractPubKey`, `PeerCATsFromNOC`, `PeerNodeIDFromNOC` — **kein Treffer** in `openccu-loom` @ `62595cf9`,
`go-ha2fabric` @ `6bc53a0`, `go-fabric-ui` @ `316c50c`, `go-fabric-server` @ `8a76538` [M].

## 3. B2 / E7 — Urteil und Befunde

**Zusage hält [M]:** ein abgebrochener ctx bedeutet nirgends „nicht widerrufen" oder „vertraut".

- `controller/dcl/revocation.go` `IsRevoked` `:219-254`: ctx-Prüfung vor allem (`:220-222`), nach dem Lookup
  (`:242-244`) — vor dem Zweig „Lookup-Fehler = nicht widerrufen" (`:245-249`).
- `controller/attestation/validate.go` `checkChain`: nach jedem `IsRevoked` zusätzlich
  `if err == nil && !revoked { err = ctx.Err() }` (DAC und PAI) — fängt auch einen ctx-blinden Store;
  `PAA` nicht gefunden + ctx beendet → ctx-Fehler statt `PaaNotTrusted`; CD-Signer ebenso. Beides scheitert.
- `NoRevocationCheck.IsRevoked` gibt `false, ctx.Err()` (`store.go`); `Layered.IsRevoked` beginnt mit
  `firstErr := ctx.Err()` (`trust.go:120-132`), „revoked" gewinnt weiterhin.
- `certstore.go` `PAA` `:332-342` kann unter beendetem ctx `true` mit den gespeicherten Bytes liefern (Self-Heal
  abgebrochen); das ist kein Durchlass, weil `checkChain` danach immer `IsRevoked` ruft und dort der ctx geprüft wird.
- `controller/commissioner/flow.go`: nach `validateAttestation` wird der ctx vor jeder Auswertung gelesen
  (`:1302-1304`); ein ctx-Fehler wird also nie zum `ValidationError`-Finding, das die Policy annehmen könnte.

**`context.WithoutCancel(ctx)` + Timeout für den geteilten CRL-Lookup (`revocation.go:239`) — sicher, und die
bessere der beiden Möglichkeiten:**

- Der Singleflight (`revocationCache.get` `:150-179`) lässt den ersten Aufrufer den Fill inline laufen (`:162`),
  die anderen warten auf `call.done` (`:173-178`) und bekommen dessen Fehler. Liefe der Fill unter dem
  abbrechbaren ctx des ersten Aufrufers, würde **dessen** Abbruch für jeden Mitwartenden zum Lookup-Fehler — und
  ein Lookup-Fehler ist nach `:245-249` „nicht widerrufen". Der Abbruch von A würde also B fail-open machen. Das
  Entkoppeln verhindert genau das.
- Bekommt ein Aufrufer ein Ergebnis, das nach seinem Abbruch entstand? **Nein:** `:242-244` gibt dann
  `false, ctx.Err()` zurück (auch ein gefundenes „revoked" wird zum Fehler — fail-closed), und `checkChain` prüft
  ein zweites Mal. Das Ergebnis landet nur im Cache (`:165-167`) für spätere Aufrufer; es ist ein validierter
  CRL-Lookup je AKID, unabhängig vom Aufrufer — unbedenklich.
- Restfenster: ctx endet zwischen der Prüfung `:242` und dem `return` — das Ergebnis entstand dann unter lebendem
  ctx; harmlos.

| # | Stelle | Schwere | Begründung | Fix-Vorschlag |
| --- | --- | --- | --- | --- |
| L9 | `controller/dcl/revocation.go:162`, `:239` | low | Ein abgebrochener Aufrufer, der den Fill führt, kehrt erst nach dem Lookup zurück (bis `revocationLookupTimeout` = 10 s, `:56`) — Liveness, keine Sicherheit; der Commissioner wartet nicht darauf (`flow.go:1124-1128`), ein direkter `Validate`-Aufrufer schon. | Fill in einer Goroutine, auch der Führende wartet per `select` auf `call.done` / eigenen ctx. Kann Folge-Unit sein. |
| L10 | `revocation.go:173-178` mit `:245-249` | low | Ein Mitwartender erbt das Restbudget des Führenden: läuft dessen Timeout ab, bekommt er den Fehler und damit „nicht widerrufen" — die bestehende Regel „unerreichbare CRL = nicht widerrufen" (im Kommentar auf DclCertificateService.ts `:715-718` gestützt, von mir nicht gelesen [U]); durch E7 nicht neu, vorher `Background` + derselbe Timeout. | Kein Fix in dieser Welle; falls gewünscht: Mitwartender wiederholt den Fill einmal, wenn der Fehler `context.DeadlineExceeded` ist. |
| L11 | `controller/attestation/store.go` `NoRevocationCheck`, `trust.go` `Trust` | low | „Sagt sichtbar ‚keine Prüfung'" (plan-pr-b §3) gilt nur im Typ: `Trust(Production, snapshot, nil)` besteht nur aus ungeprüften Schichten und `Validate` meldet dazu kein Finding und kein Log — wie vor E7 (Store ohne `Revocations`). Zudem: der Satz an `Validate` „when it ends, Validate fails with its error" gilt nur, wenn ein Lookup lief (ohne Store bzw. bei `KnownCDSigner`-Treffer wird der ctx nicht gelesen) — unschädlich wegen `flow.go:1302-1304`. | Doc-Satz präzisieren („ein Lookup, den ctx beendet hat"); ob ein Finding „Revocation nicht geprüft" gewünscht ist, ist eine Owner-Entscheidung — was matter.js dort meldet, ist nicht gelesen [U]. |

## 4. Fix vor Integration (nur high/medium)

Keine.

Empfohlen in den Fix-PR der Welle (lows, klein): L1 (typed-nil-Signer, ~5 Zeilen + Test), L4 (nil-PublicKey aus
einem fremden Verifier), L8 (Pin in den Zitaten). L2, L3, L5, L6, L7, L9–L11 nach Ermessen.

## 5. by_design-Fakten (Zeilen am Pin `db91886c`) [M]

**(a) Ungültiges CAT im Peer-NOC lässt den Handshake scheitern — auch in matter.js; kein Divergenz-Eintrag nötig,
und für den Produktions-Verifier ändert B1 das Verhalten nicht.**

- matter.js Responder: `fabric.verifyCredentials(peerNewOpCert, …)` CaseServer.ts `:290` läuft **vor** allem
  anderen; Fabric.ts `:359-369`: `Noc.fromTlv` `:361`, `nocCert.verify` `:368`.
- `Noc.fromTlv` Noc.ts `:27-30` → `OperationalCertificate.TlvNoc.decode`; `Schema.decode` validiert
  (`packages/types/src/schema/Schema.ts:18-25`). Version 0 wirft schon beim Dekodieren: der Wrapper ruft
  `CaseAuthenticatedTag(value)` (CaseAuthenticatedTag.ts `:109-116`), dessen Konstruktor bei
  `(idOrTag & 0xffff) === 0` `ValidationOutOfBoundsError` wirft (`:32-34`; `validate` nochmals `:118-125`).
  Ein vierter Tag: `maxLength: 3` an `caseAuthenticatedTags` (definitions/operational.ts `:168`, `TlvNoc` ab `:164`).
- `Noc.verify`: `CaseAuthenticatedTag.validateNocTagList` Noc.ts `:115-117` → CaseAuthenticatedTag.ts `:96-105`
  (mehr als 3, doppelter Identifier).
- Es gibt keinen Pfad, der ohne CATs weiterläuft: der zweite `Noc.fromTlv` (CaseServer.ts `:298-301`) liest
  Schlüssel, FabricID, NodeID und CATs in einem Zug. Initiator: CaseClient.ts `:280-287` ebenso.
- Go **vor** B1: `VerifyAndExtractPubKey` rief bereits `checkNOCShape` → `CheckCASEAuthTags` (Basis `1e80fb2ed`,
  `verify.go:398`, `:578`). Das „Verschlucken" (`cerr == nil && …`) betraf nur einen zweiten `Decode` desselben,
  schon akzeptierten NOC — mit `mattercert.Verifier` unerreichbar. Neu ist nur: ein **fremder** `PeerVerifier`
  kann CATs nicht mehr weglassen, ohne dass es ein Fehler ist. → CHANGELOG-Satz genügt; wenn ein Eintrag gewünscht
  ist, dann als Parität („wie matter.js"), nicht als Divergenz.

**(b) `BD-Controller-KeysBehindSigner` um die Geräteseite — Marker bestätigt, Eintrag korrigieren.**

- Fabric.ts `:75`: `readonly #keyPair: Key;` — bestätigt.
- Fabric.ts `:355-357`: `sign(data: Bytes) { return this.crypto.signEcdsa(this.#keyPair, data); }` — bestätigt.
- Zusätzlicher Marker: `matchesKeyPair` Fabric.ts `:375-380` vergleicht `this.#keyPair.privateKey` — der private
  Skalar liegt lesbar im Prozess.
- Der bestehende Eintrag (`notes/parity/by_design.md:4493-4505`) zitiert noch `Fabric.ts:50-76` at `0ceb202d` →
  auf `:75`, `:355-357` (optional `:375-380`) at `db91886c` heben und um `sigma.Identity.Signer` als einziges Feld
  (kein `PrivateKey` mehr), `attestation.Chain.DACSigner`, `OpcredsConfig.DACSigner` /
  `OpcredsAttestation.DACSigner` ergänzen. Die DAC-Seite in matter.js (wo der DAC-Schlüssel liegt) ist **nicht**
  gelesen [U] — für sie braucht der Eintrag einen eigenen Marker, bevor er sie nennt.

**(c) Nebenfund, zu prüfen:** `initiator.go:332-336` verweist auf `BD-Matter-CaseInitiatorPeerCATs` („matter.js's
narrower source"). Am Pin nimmt CaseClient.ts die CATs aus dem Peer-NOC (`:285` Destrukturierung, `:355` und `:366`
`caseAuthenticatedTags: peerCaseAuthenticatedTags`) [M]. Den Registereintrag selbst habe ich nicht gelesen [U] —
möglich, dass er am Pin „caught up" ist. Nicht von B1 verursacht; beim nächsten Register-Durchgang gegenlesen.
