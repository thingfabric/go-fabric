# Plan PR B — Contract + Ports (Welle v0.36.0)

Planer: Fable, 2026-12-06. Branch `typed-ids-and-seams`, HEAD beim Planen `9c9b19856` (= PR A #715, nicht gemergt;
PR B setzt darauf auf). Pins: matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02`, connectedhomeip
`6170af8461b10b1766044122ac83332c6d00ab20` (beide = `git rev-parse HEAD` der Checkouts).
Bindend: `wave-plan.md:9-17` (Schnitt), `architecture-review.md` E3 `:816-830`, E7 `:854-862`, E10 `:884-892`,
E11 `:893-903`, E13 `:916-922`, E21 `:1001-1014`, §8 `:1029-1036`; `seams-verdict.md` (Tabelle `:60-137`, Skizze `:156-163`).
Form der Briefs: `brief-pr-a1.md` (Kopf, „Verboten", „Report (fest)" wörtlich von dort); unten je Brief nur, was abweicht.
Keine Co-Authored-By-/Attributionszeilen, in keinem Commit und keinem Brief.

Legende: **[M]** = am Pin bzw. am HEAD gelesen (Zeile genannt). **[U]** = unverifiziert, so zu behandeln.
**[D]** = Entwurf des Planers, keine Referenzaussage.

## 1. Faktennotiz (einzige Quelle für Mirrors-Aussagen)

Implementierer schreiben Referenzsätze nur aus diesem Abschnitt; was hier fehlt, wird gemeldet, nicht nachgelesen.
Bestehende Zitate „at b25ed960" / „at db021da0" in den berührten Kommentaren werden beim Umzug auf die Zeilen
unten (Pin `db91886c`) gezogen.

### 1.1 CASE-Responder: establishing → established (matter.js) [M]

`packages/protocol/src/session/case/CaseServer.ts`, bis zum Speichern gelesen:

- Neue Session: `fabric.verifyCredentials(noc, icac)` `:290`; Subjekt aus **einem** Dekodieren
  `Noc.fromTlv(peerNewOpCert).cert` → `ellipticCurvePublicKey`, `fabricId`, `nodeId`, `caseAuthenticatedTags`
  `:298-301`; `fabric.fabricId !== peerFabricId` → `UnexpectedDataError` `:303-305`; erst danach `verifyEcdsa` `:307`;
  `createSecureSession({…, caseAuthenticatedTags, establishing: true})` `:314-327`;
  `sendSuccess(undefined, () => secureSession.completeEstablishment())` `:331` (abgeschlossen, sobald SigmaFinished
  zum ersten Mal hinausging); Fehler: `if (secureSession.isEstablishing)` → `initiateForceClose` + Fehler weiter
  `:333-336`, sonst nur Debug-Log, Session bleibt `:337-342`; `completeEstablishmentOf(secureSession)` `:344`;
  `messenger.close()` `:356`, `saveResumptionRecord` `:357` — der Resumption-Record wird **nach** dem Abschluss gespeichert.
- Resumption: `createSecureSession({…, isResumption: true, establishing: true})` `:177-190`; `sendSigma2Resume`
  `:197`; `waitForSuccess` `:205` (abgeschlossen erst mit dem SigmaFinished des Peers); `completeEstablishmentOf` `:206`;
  jeder Fehler im Block → `initiateForceClose` + Fehler weiter `:207-211`; `close` `:216`, `saveResumptionRecord` `:217`.
- `completeEstablishmentOf` `:372-376`: `completeEstablishment() === false` → `SessionClosedError`.

`packages/protocol/src/session/NodeSession.ts`: Zustandstabelle `:216-217` (establishing: nicht in
`SessionManager.sessions`, zählt nicht für Eviction, weder supersedierend noch supersediert); „a closing establishing
session does not [count]" `:221`; die Session empfängt in jedem Zustand Nachrichten, anders als das CHIP SDK
`:223-224`; `isEstablishing` `:229-231`; `completeEstablishment()` `:241-251`: nicht establishing → `true`;
`isClosing` → `false` (bleibt establishing); sonst Flag aus, `established` emittiert, `true`.
`packages/protocol/src/session/SessionManager.ts` `RegisteredSessions.add` `:1266-1282`: eine establishing Session
tritt der Established-Menge erst über `established.once` bei, und nur, wenn sie noch registriert ist (`:1274-1280`).

Go am HEAD [M]: `secure/operational/seam.go:47-70` (Hooks → `openFromSigma(…, establishing=true)`,
`completeEstablishment`), `manager.go:1288` (`openFromSigma`), `:1698` (`closeEntry`), `:1725` (`completeEstablishment`),
`bridge/handlers.go:668-716` (`onCompletion`, `setOnCompletion`, `completeEstablishment`), `node/security.go:1341`,
`:1414`, `:1450-1454`. chip-Verhalten zu Nachrichten vor dem Abschluss: nur aus dem matter.js-Kommentar `:224`, in
chip selbst **[U]** — kein Mirror-Satz auf chip.

### 1.2 Peer-Identität aus dem NOC [M]/[U]

matter.js liest NodeID, FabricID und CATs in einem Zug (`CaseServer.ts:298-301`) und hat keinen Pfad, der ohne CATs
weiterläuft, wenn das Dekodieren scheitert — das Dekodieren ist dasselbe. [U]: was `Noc.fromTlv` bei einem
ungültigen CAT-Feld wirft (nicht gelesen) — kein Satz dazu. Go am HEAD: drei optionale Extraktoren
(`secure/sigma/sigma.go:158-189`), CAT-Fehler wird verschluckt (`secure/sigma/protocol.go:1364-1369`, dort als gewollt
kommentiert); Initiator verlangt zwei davon per Assertion (`initiator.go:144-149`).

### 1.3 Subject-Deskriptor [M]

- matter.js `packages/protocol/src/action/server/AccessControl.ts`: `RemoteActorSession` `:162-201` — `authorityAt`
  `:166`, `fabric` `:173` (PASE: `NO_FABRIC`), `subject` `:179`, `fabricFiltered?` `:184`, `timed?` `:189`, `command?` `:195`,
  `largeMessage?` `:200`; `LocalActorSession` `:206-209` (kein Subjekt, Zugriffskontrolle umgangen).
  `Subject.ts:9`: `Subject = Subject.Node | Subject.Group`.
- chip `src/access/SubjectDescriptor.h:30-49`: `fabricIndex` `:33`, `authMode` `:36`, `subject` `:41`, `cats` `:44`,
  `isCommissioning` `:48`. `src/access/AuthMode.h:28-35`: `kNone`, `kInternalDeviceAccess`, `kPase`, `kCase`, `kGroup`.
  `src/access/AccessControl.cpp:434-440`: `authMode == kPase` → implizit Administer.
- Go am HEAD: 14 Context-Stempel (`im/fabric_context.go:38-293`, `im/group.go:31-38`, `im/dispatcher.go:325-331`),
  `ACLChecker` `im/dispatcher.go:63` (Zitate dort bleiben), `Dispatcher` `:220-238` plus Assertions an 18 Stellen in
  `im/` (`group.go:122`, `:264`, `:274`, `:336`, `:352`; `invoke.go:747`, `:823`, `:875-877`; `read_expansion.go:132`, `:177`,
  `:417`, `:429`; `write.go:372-374`; `fabric_context.go:195`) und 10 in `bridge/subscribe*.go`, eine in
  `bridge/receive_dispatch.go:1102`.

### 1.4 Lokaler ACL-Eintrag [M]

matter.js `WebRtcTransportRequestorServer.ts` `#nodeOnline` `:143-181`: liest `stateOf(AccessControlServer).acl`,
prüft mit `.some(…)` `:157-166`, hängt an und schreibt `node.setStateOf(AccessControlServer, { acl })` `:178` — über den
Behavior-Zustand, kein Store-Zugriff. `AccessControlServer.ts`: für einen lokalen Akteur läuft von
`#validateAccessControlListChanges` nur die AuxiliaryType-Weigerung, dann `if (!hasRemoteActor(context)) return`
`:149-156`; `#handleAccessControlListChange` endet ohne Ereignis, weil `relevantFabricIndex` ohne Session `undefined`
ist `:294-302` (matter.js' eigenes TODO `:296-297`: „might be not really correct for local ACL changes").
→ Ein lokaler Eintrag emittiert in matter.js **kein** `AccessControlEntryChanged`. `#updateAccessControlList` (`:114`)
nicht gelesen **[U]**. Go am HEAD: `node/local_acl.go:32-85` schreibt unter `facadeseam.WithACLWriteLock` direkt in den
Store (`ListACL`/`ReplaceACL`); ob ein Abonnent von `Acl` davon erfährt **[U]**.

### 1.5 Signierschlüssel [M]

matter.js `packages/protocol/src/fabric/Fabric.ts`: `#keyPair: Key` `:75`, `sign(data)` signiert mit dem eigenen
Schlüsselpaar `:355-357` — keine Naht für einen Schlüssel außerhalb des Prozesses (Marker wie
`BD-Controller-KeysBehindSigner`, `by_design.md:4493`, dort noch am Pin `0ceb202d` zitiert). chip
`src/crypto/OperationalKeystore.h`: `NewOpKeypairForFabric` `:80`, `ActivateOpKeypairForFabric` `:102`,
`CommitOpKeypairForFabric` `:120`, `SignWithOpKeypair` `:221` (nur für O5 relevant; kein Mirror in PR B).
Go am HEAD: `sigma.Identity.PrivateKey` + `Signer` nebeneinander `secure/sigma/sigma.go:121-125`;
`attestation` `DACKey *ecdsa.PrivateKey` `secure/attestation/builder.go:95`; `OpcredsConfig.DACPrivateKey`
`cluster/core/operational_credentials.go:529`, `:1939`, `signAttestationPayload` `:1906`.

### 1.6 Ohne Referenzanteil (reine Go-Form, kein Mirror-Satz erlaubt)

E11 (`contract.ClusterServer`), E3 (Lifecycle), E7 (ctx/Fehler), E21 Clock/Advertiser, Socket-Gruppe, Specserver-Tx,
Seam-Form R/V. `clock/monotonic.go:15-16` und `node/reannounce.go:15-39` tragen bestehende matter.js-Zitate — unverändert
mitnehmen, nicht umformulieren.

## 2. Schnitt: 10 Briefs, 6 Wellen

Parallele Agenten je eigener Worktree, Integration lokal auf den Wellen-Branch; Bruch außerhalb der eigenen Pfade:
minimal heilen und im Report listen. Alle Opus; Fable liest §3. Vorarbeit **V (Sonnet)**: `read-consumers-pr-b.md`
(Fundstellen zu §6 mit Datei:Zeile je Repo) und `read-ports-ctx-inventory.md` (jede Methode eines öffentlichen
Port-Interfaces ohne `ctx` bzw. ohne `error`, mit Aufrufern — Karte, kein Zitat).

| Welle | Brief | Pfade (exklusiv) | hängt ab von |
| --- | --- | --- | --- |
| 0 | **B0 Seam-Blätter, unstrittige Formen** (Skizze 1, 2, 4) | allein; klein | PR A |
| 1 | **B1 Sicherheit** (E13, E21-PeerVerifier, Establishing-Gruppe) | `secure/**`, `bridge/handlers.go`, `bridge/case_seam.go`, `node/security.go`, `cluster/core/operational_credentials.go`, `client/handshake/**` | B0 |
| 1 | **B2 Controller-Seite** (E7-Fehlerhälfte, E3 Pass 3, #144) | `controller/**`, `client/interaction/**`, `dcl/**` | B0 |
| 1 | **B3 Uhr, mDNS, Socket** (E21-Clock, E21-Advertiser, #156, Socket-Gruppe) | `clock/**`, `mdns/**`, `transport/udp/**`, `fabrictest/**`, `device/queue.go`, `internal/inflight/**`, `node/{client,config,seam,reannounce}.go`, `bridge/{seam,ackpump}.go` | B0 |
| 1 | **B4 Specserver-Tx** | `cluster/specserver/**`, `internal/{specseam,changetx}/**`, die Aufrufzeilen in `cluster/{alarmbase,boolcfg,camera,closure,energy,levelcontrol,light,opstate,sensing,servicearea,thermo}` | B0 |
| 2 | **B5 Beobachter, ACL-Operation, Start/Stop-Fehler** (Observer-Gruppe, E3 #109/#110) | `cluster/core/{general_commissioning,operational_credentials,access_control,facade_seam}.go`, `bridge/{bridge,commissioning_window,facade_seam,ble,bdx_responder}.go`, `node/{node,root,commissioning,local_acl,icd,groupsend}.go`, `internal/facadeseam/**` | Welle 1 integriert |
| 3 | **B6 Server-Vertrag** (E11, E3-Lifecycle, E7 in `contract`/`device`, E21-Regel) | ganzer Baum (allein) | B5 |
| 4 | **B7 IM-Subject** (E10; #32, #68, #114, #140) | ganzer Baum (allein) | B6 |
| 5 | **B8 Seam-Form R/V** (Skizze 3) | `internal/*seam/**`, deren Installer und Aufrufer | B7 |
| 5 | **B9 Abschluss** (ADRs, Register, CHANGELOG, docs; Ratschen nach B8) | `docs/**`, `notes/**`, `CHANGELOG.md`, `README.md`, Snapshots | alles |

Warum diese Reihenfolge: B6 und B7 brechen dieselben ~123 `ClusterServer`-Implementierungen (48 Produktion, 75 Test;
`grep 'func (.*) MatterClusterID('`) und ~490 Test-Stempel — sie laufen allein und hintereinander, alles Pfad-Lokale
davor. B5 teilt `operational_credentials.go` (B1), `bridge/bridge.go` und `node/config.go`-Nachbarn (B3) → eine Welle später.
B0 zuerst, weil es `node/security.go`, `secure/operational` und `internal/specseam` anfasst, die Welle 1 verteilt.

### B0 Seam-Blätter und unstrittige öffentliche Formen

Lesen: `seams-verdict.md:60-137`; die dort genannten Setter/Aufrufer. Am HEAD neu gegenüber dem Verdikt [M]:
`bridgeseam.OperationalResolverAttached` (`bridge/case_seam.go:38`, Aufrufer `node/client.go:355`) — nach O6.

1. `specseam.LeaveSessionTurn` → `internal/sessionturn` (Context-Schlüssel, `Leave(ctx)`, `With(ctx, release)` aus
   `bridge/session_order.go:40-60`); `cluster/camera/requestor.go:640` ruft `sessionturn.Leave`. Kein API-Bruch.
2. `internal/dclguard`: `MaxResponseBody`, Sentinel für „destination refused" (`errors.Is`), `GuardConfig`. Die drei
   `vocabseam`-Helfer (`Underlying`, `BitWidth`, `FabricIndexFieldID`) nur, wenn ihr Rumpf keinen `spec`-Typ nennt —
   zuerst lesen, sonst melden und lassen.
3. Öffentlich, additiv: `(*bridge.Bridge).CaseHandshakeLifetime() time.Duration`; `(*bridge.CommissioningWindow).Snapshot()`
   mit `bridge.WindowState`; `(*operational.Manager).CloseEntry(*Entry) bool`; `exchange.SendOptions.OnTransmitted func()`.
   Die vier Seam-Variablen entfallen, `node` ruft die Methoden.

Tests: die bestehenden der Seams ziehen um (`node/case_adapter_ttl_internal_test.go`, `client/handshake`-Tests);
`sessionturn`: Leave ohne Turn ist no-op, idempotent. CHANGELOG `### Added` (4 Zeilen). Guards: `make ci`, `make race`.

### B1 Sicherheit (E13, E21 `PeerVerifier`, Establishing-Gruppe) — Sicherheitspfad, sequentiell in sich

Lesen: §1.1, §1.2, §1.5; `secure/sigma/{sigma,protocol,initiator}.go`, `secure/mattercert/verify.go:304-381`,
`secure/operational/{seam,manager}.go` (Stellen aus §1.1), `bridge/handlers.go:660-780`, `:960-975`,
`node/security.go:1320-1460`, `internal/{sessionseam,bridgeseam}` Paket-Docs.

1. **E21** [D]: `sigma.PeerVerifier` hat eine Methode `Verify(noc, icac []byte) (PeerIdentity, error)` mit
   `PeerIdentity{PublicKey *ecdsa.PublicKey; NodeID; FabricID; CATs}`; die drei Extraktor-Interfaces und
   `VerifyAndExtractPubKey`, `Peer*FromNOC` entfallen. Ein NOC, dessen Subjekt nicht lesbar ist, ist ein Fehler von
   `Verify` — auch für die CATs (heute verschluckt). Reihenfolge im Responder bleibt §1.1: FabricID-Vergleich vor
   `verifyTranscript`, nichts aus der Identität erreicht Responder-Zustand vor der Signaturprüfung
   (`protocol.go:1326-1336` bleibt wörtlich in Kraft). Parity: `secure/sigma`-Fälle „CATs unlesbar → Handshake scheitert",
   „Hülle um den Verifier behält die Identität" (der E21-Fall), bestehende Fabric-Mismatch-Fälle unverändert grün.
2. **E13** [D]: `sigma.Identity.Signer crypto.Signer` ist die einzige Form (`PrivateKey` entfällt);
   `attestation` und `core.OpcredsConfig` nehmen `DACSigner crypto.Signer`; `node.Config` entsprechend. Ein
   `*ecdsa.PrivateKey` erfüllt `crypto.Signer` — Migration ist ein Feldname. P-256 wird beim Konstruieren am
   `Public()` geprüft, die Signatur wie `signTranscript` (ASN.1 parsen, Bereich prüfen). Der Betriebsschlüssel wird
   weiter im Prozess erzeugt und gespeichert (O5). Parity/Test: ein Signer ohne lesbaren Skalar besteht Attestation
   und Sigma2/3; Drahtbytes der bestehenden Fixtures unverändert.
3. **Establishing** [D]: `(*operational.Manager).OpenEstablishing(s Stake, …) (*Entry, error)` und
   `CompleteEstablishment(*Entry) bool`; `(*bridge.CaseAdapter).SetOnEstablishmentCompletion(fn)` (Name nach der
   Setter-Form, die PR C/E9 festlegt — abstimmen). `sessionseam.OpenEstablishing/CompleteEstablishment`,
   `bridgeseam.SetCaseEstablishmentCompletion` entfallen; `sessionseam.OpenAt` bleibt (B8). Kein Verhaltenswechsel:
   Pickers, Listing, Per-Peer-Cap, Supersession wie §1.1; die Godoc der neuen Methoden trägt die Zeilen aus §1.1.
   Test: ein Host auf `bridge` + `operational` ohne `node` baut den Responder (heute unmöglich,
   `bridgeseam.go:94-96`); die bestehenden Parity-Fälle (`secure/operational`, `bridge`, `client/exchange`) bleiben.

CHANGELOG: Breaking je Schritt (`PeerVerifier`; `Identity.PrivateKey`/`DACPrivateKey`/`DACKey` → Signer), Added für 3.
`by_design`: `BD-Controller-KeysBehindSigner` um die Geräteseite erweitern (Marker §1.5, Zeilen am Pin nachziehen).
Guards: `go test -race -count=1 ./secure/... ./bridge/... ./node/... ./client/...`; voller Lauf nach Integration;
`make cite-report` nach jedem Zitat-Kommentar. chip-tool: kein Lauf nötig, solange `make surface` unverändert —
aber `gocert`/Control-Leg im PR-Lauf abwarten (Handshake-Pfad).

### B2 Controller-Seite (E7-Fehlerhälfte, E3 Pass 3, #144)

Lesen: Fundstellen der Befunde 1, 6, 144, 151, 153, 154 (`architecture-review.md` §2); `controller/attestation/store.go:30-66`.

1. #1: `Commission` und die Record-Mutatoren geben den Save-Fehler zurück (`controller/client/{fabricops,record,node}.go`).
   `Registry.Erase` bleibt wie zitiert (Zitat nicht nachgelesen **[U]** — nicht anfassen, melden).
2. #6: Lookups `(T, error)` mit `ErrNotFound` (`controller/dcl/certstore.go`, `dcl/ota.go`, `softwareupdate/images.go`).
3. #144: ein `InvokeBatch`-Ergebnis trägt seinen Ausgang; ein Null-`Result` heißt nie Success.
4. E7: `attestation.PAAStore` und `Revocations` ctx-first; die Klausel in `by_design.md:4421-4423` („take no context")
   entfällt. `Revocations` ist heute „optional per Assertion, fehlt = nichts widerrufen" (`store.go:53-57`) — nach
   der E21-Regel Teil von `PAAStore` mit einbettbarer Basis, die „nichts widerrufen" **sichtbar** sagt [D].
5. E3: `camera.Service.Close`/`Release(ctx, owner) error` (#151), `announcements.close()` mit Lebenszeit-Context
   (#153), `topology.Service.Close` wartet (#154).

Überschneidung mit PR C (E16, E20, #705–#708) in `controller/softwareupdate/**`, `controller/camera/**`,
`controller/client/**` — siehe §5, vor dem Start abgleichen. CHANGELOG: Breaking 1–4, Fixed 5.

### B3 Uhr, mDNS, Socket (E21, #156, Socket-Gruppe)

Lesen: `clock/{clock,monotonic}.go`, `device/queue.go:47-79`, `internal/inflight/inflight.go:155-170`,
`mdns/advertiser.go:20-130`, `mdns/{socket,responder}.go` (Stellen aus #156, #171), `node/reannounce.go`,
`bridge/securechannel.go:3100-3175`, `bridge/ackpump.go:757-765`, `transport/udp/listener.go:150-195`,
`internal/udpseam/udpseam.go`, `bridge/seam.go:33-50`, `node/seam.go`, `fabrictest/{net,device}.go`.

1. `clock.Clock` bekommt `Monotonic() time.Duration`; `clock.Monotonic` (Interface) und der Wanduhr-Rückfall in
   `MonotonicOf` entfallen; einbettbare Basis für Hüllen [D] (`clock.WallOnly`-artig nur, wenn ein Aufrufer sie
   braucht). `device.deviceClock` und `inflight.carrier` reichen durch. Test: eine Hülle verliert die Lesung nicht.
2. `mdns.Advertiser` trägt die Broadcast-Ereignisse (`TriggerReannounce(ctx)`, `ServiceConnected(…)`, `SetClock`
   nur, wenn es Vertrag ist — sonst Config); `Noop` implementiert leer; die anonymen Assertions in `node`/`bridge`
   entfallen. #156: der terminale Lesefehler der Empfangsschleife erreicht den Besitzer (Fehlerkanal/Health) [D].
3. Socket: `udp.NewFromConn(PacketConn) *Listener` mit öffentlichen `udp.PacketConn`, `udp.Handled`;
   `bridge.Config` (`bridge/bridge.go:370`, neben `Listen` `:373`), `node.Network` (`node/config.go:282-284`) und
   `node.ClientConfig` (`node/client.go:43`) bekommen eine Listener-Factory
   `func() (*udp.Listener, error)` [D: Feldname nach E9/PR C]; `internal/udpseam`, `bridgeseam.UseListener`,
   `nodeseam.UseClientListener`, `nodeseam.UsePeerClient` entfallen (dessen `Names`/`Listen` werden Config).
   `fabrictest` und `internal/memnet` nutzen die öffentliche Form.

CHANGELOG: Breaking (Clock, Advertiser), Added (NewFromConn, Factory). Doku: `docs/guides/testing-in-process.md:90`,
`docs/guides/advanced-seams.md`, `docs/guides/ports.md`. Nested-Module (`ble/esphome` nutzt `clock.Clock` in 4 Dateien):
`make ci` deckt die vier Nested-Checks.

### B4 Specserver-Transaktion

Lesen: `cluster/specserver/specseam.go`, `server.go` (`setAttributesStored`, `changes`), `markchanged.go`, `quiet.go`,
`internal/changetx`, `internal/specseam/specseam.go:20-60`, ADR 0033 `:28-36`, `:138-146`.

1. `(*specserver.Server).Begin() *specserver.Tx` mit `Tx.SetAttributes(origin, values)`, `Tx.MarkChanged(ids...)`,
   `Tx.MarkQuietChanged(id)`, Abschluss wie `changetx` (ein Commit, eine DataVersion) [D]; `specserver.Tx` ist ein
   eigener Typ, kein Alias auf `internal/changetx`. `SetAttributesStored` geht darin auf — die Klausel „`stored`
   läuft unter dem Lock des Servers" (`specseam.go:52-55`) ist [U]: zuerst an den zwei Kamera-Aufrufern
   (`provider.go:355`, `requestor.go:364`) prüfen, ob die Reihenfolge „gespeichert, dann eigene Kopie, dann Hörer"
   in der Tx hält; sonst melden.
2. Aufrufer umstellen (27 Dateien, Liste §5); `internal/specseam` entfällt ganz.

Tests: `cluster/specserver/{set_one_commit,specseam_p8r,specseam_w2b6,export_w2b6}_test.go` laufen gegen die
öffentliche Tx; neu: ein Server außerhalb von `cluster/` committet einen Host-Set einmal. CHANGELOG Added;
ADR 0033 Amendment (B9). Überschneidung mit PR C/E9 (`cluster/*/typed.go`) — §5.

### B5 Beobachter, ACL-Operation, Start/Stop-Fehler

Lesen: §1.4; `cluster/core/facade_seam.go`, `general_commissioning.go:370-560`, `operational_credentials.go:220-250`,
`:805-825`, `access_control.go:40-60`, `:1160-1175`, `:1295-1305`, `:1590-1655`; `bridge/commissioning_window.go:350-365`,
`bridge/bridge.go:2532-2700` (`Stop`), `node/node.go:490-510`, `:1395-1650`, `node/local_acl.go`, `node/listeners.go:22-96`.

1. Observer: `OnCommissioningComplete`, `OnFabricRemoved`, `OnFabricUpdated`, `(*CommissioningWindow).OnTransition`
   als `On…(fn) (stop func())`, Zustellung in Registrierreihenfolge, Panic-Policy und Inline-Regel wie
   `node/listeners.go` (ADR 0025 Prinzip 8); `SetOn…` derselben vier und die `facadeOn…`-Slots,
   `chainFabricHooks` entfallen; `node` abonniert bei der Konstruktion **vor** jedem Host. Nur diese vier —
   alle übrigen `SetOn…` sind E20 (PR C); die Listener-Hilfe wird dafür modulweit nutzbar abgelegt
   (`internal/listeners` [D]), damit PR C sie nicht ein zweites Mal baut.
2. ACL: öffentliche atomare Operation an `core.AccessControl` (Form nach O7), `node/local_acl.go` ruft sie;
   `facadeseam.WithACLWriteLock` entfällt. Verhalten: kein `AccessControlEntryChanged` für den lokalen Eintrag (§1.4);
   Fabric nicht (mehr) im Store oder `FabricPendingAdd` → nichts geschrieben (heutiges Verhalten, `local_acl.go:47-59`).
3. E3: `Bridge.Stop` gibt `errors.Join(ErrStopIncomplete, …)` zurück, wenn ein Wait per Timeout endete (#109);
   `Node.Start` meldet fail-closed abgebrochene Schritte (#110); `Node.Stop` schließt den Store nach einem
   unvollständigen Stop nicht still (Fehler sagt es). `facadeseam.SetOwedFabricEvent`, `OwnFabricState` bleiben (B8).

Parity: bestehende Commissioning-/Fabric-Ereignis-Fälle unverändert; neu: zweiter Abonnent ersetzt den ersten nicht;
ACL-Operation unter gleichzeitigem Controller-Write (Race-Test). CHANGELOG: Breaking (vier Setter), Changed (Stop/Start).

### B6 Der Server-Vertrag (E11, E3-Lifecycle, E7 in `contract`/`device`, E21 als Regel) — allein

Lesen: `contract/matter.go`, `change_naming.go`, `switchevents.go`, `endpoint/dispatcher.go:1450-1500` und jede
Assertion auf `contract.*` (Zählung am HEAD: 25 Interfaces an ~50 Stellen in `endpoint`, `bridge`, `im`, `node`),
`cluster/write_changed_guard_test.go`, `script/{quiescecheck,fabricscopecheck}`, ADR 0014 `:57-63`, ADR 0017 `:55-60`,
ADR 0026 Prinzip 5 `:112-116`, `read-ports-ctx-inventory.md`.

0. **Inventar-Commit** `notes/review/read-contract-capabilities.md`: je optionalem Interface — (a) Wert in der
   Beschreibung, (b) Methode des Vertrags (Fehlen ändert Verhalten still, E21), (c) benanntes Verhaltens-Interface
   (Fehlen scheitert sichtbar). Vorschlag [D]: (a) Attribut-/Kommando-/Ereignislisten, die drei Privilegien,
   `TimedCommander`, `SelfReportedAttributeLister`, `FabricScopeDeclarer`, `ReadAccessDeclarer`, `StatefulServer`,
   `MatterClusterID`, `MatterReportable`; (b) der Write mit `changed`, der fabric-gefilterte Read (O2);
   (c) `ClusterDataVersion`, die Notifier, `EventReceiver`, `EndpointReceiver`, `FabricScopedState`, Lifecycle.
1. `MatterWrite(ctx, id, value) (changed, error)` in der Form nach O3; `ChangeReportingWriter`,
   `ChangeNamingWriter`, die Dreiteilung in `writeOne` und die Einbettungs-Fallen (`change_naming.go:30-32`) entfallen.
2. `Describe()` [D: `MatterDescribe() contract.ClusterDescription`] als Wert; Dispatcher, Bridge und `node` lesen
   ihn statt zu assertieren; einbettbare Basis `contract.ServerBase` [D]. `clustergen`/`specserver` erzeugen ihn
   aus der Definition (generieren, nie von Hand).
3. E3: `contract.Lifecycle { Start(ctx) error; Close(ctx) error }` [D: Name]; `ClusterQuiescer`/`MatterQuiesce`
   gehen darin auf; `bridge` iteriert (`bridge.go:2825` und `reconcileQuiescers`), Fehler fließen in B5s
   `ErrStopIncomplete`. #14: `threadbr`, `jointfabric`, `camera/provider_cap` bekommen den servereigenen Context.
   [U]: ob ein Server nach `MatterQuiesce` wieder in die Topologie kommen kann — zuerst an `reconcileQuiescers`
   klären; wenn ja, ist `Close`→`Start` wiederholbar und der Vertrag sagt es.
4. E7 in `contract`/`device`: Regel — ctx-first für jede Port-Methode, die blockieren, I/O tun, den Host rufen oder
   persistieren kann; reine Beschreibungs-Getter nicht. `device.New(ctx, …)` (#120); `SwitchEventEmitter.Fire*` und
   `SwitchPositionSink` geben `error` (#150); #116: `scenes_management`/`time_synchronization*` laden beim Start,
   kein Store-I/O im Read. Was das Inventar darüber hinaus nennt (`contract/ble.go`, `commissioning.go`,
   Nested-Module `ble/**`, `wifi/**`): umstellen, wenn es unter die Regel fällt; `MatterRead` nach O2.
5. Guards nachziehen: `cluster/write_changed_guard_test.go` wird zum Compiler-Fall (entfällt mit Vermerk),
   `quiescecheck` prüft `Lifecycle`, `fabricscopecheck` liest die Beschreibung.

Parity: jede `*parity_matterjs_test.go` mit eigenem Testserver zieht mit (75 Test-Implementierungen); die Fälle
„unchanged schreibt keine DataVersion", „FanMode bewegt PercentSetting" (ChangeNaming) bleiben namentlich erhalten.
`make surface` darf sich nicht bewegen (bewegt sich etwas: melden, kein Fixture-Update). CHANGELOG: ein
Breaking-Block „Server-Vertrag" mit Vorher/Nachher-Beispiel. Guards voll: `make ci`, `make ci-net`, `make race`.

### B7 IM-Subject (E10) — allein

Lesen: §1.3; `im/{dispatcher,fabric_context,group,invoke,write,read,read_expansion,authority}.go`,
`bridge/im_gate.go`, `bridge/receive_dispatch.go`, `bridge/subscribe*.go`, `endpoint/dispatcher.go`,
`contract/accessing_fabric.go`, `internal/caseauth`, ADR 0032 (Decision; die „ctx-Fakten"-Stelle per grep nicht
gefunden **[U]** — lesen und nachziehen).

1. Ein Werttyp [D] `contract.Subject{Fabric datatype.FabricIndex; AuthMode; NodeID; CATs; Group; FabricFiltered,
   Timed, LargeMessage bool; LocalNodeID; MaxPayload}` — nur `datatype`-Typen (archcheck: `contract` darf nur
   `datatype`, `layers.json:18`). Feldumfang = §1.3 (matter.js `RemoteActorSession` + chip `SubjectDescriptor`);
   der Nullwert ist **kein** Subjekt und wird an jedem Gate abgelehnt (fail-closed statt „ungestempelt überspringt").
2. `im.HandleReadRequest/HandleWrite*/HandleInvokeRequest/HandleGroup*` und `Dispatcher.Read/Write/Invoke`,
   `ACLChecker.CheckACL` nehmen ihn explizit; die 14 Stempel und ihre `…FromContext` entfallen (#140: genau eine
   Heimat). Reichweite zu den Cluster-Servern nach O4.
3. `im.Dispatcher` trägt die Pflicht-Capabilities (ACL, Privilegien, Timed, Pfadprüfung, Gruppen-Write/-Invoke,
   DataVersion); per Assertion bleibt nur, was bei Fehlen sichtbar scheitert; jede implementierte ist
   compile-time-assertiert (#68). Eine Gruppen-Nachricht an einen Dispatcher ohne Gruppenfähigkeit ist ein
   Compilerfehler, kein No-op.
4. Reihenfolge der Gates unverändert (die Zitate in `im/dispatcher.go:56-62`, `write.go`, `invoke.go` bleiben);
   Tests: je Gate ein Fall „Nullwert-Subjekt → abgelehnt"; PASE-implizit (§1.3) unverändert.

Parity: `im/*parity_matterjs_test.go`, `bridge`-Gate-Tests, `internal/caseauth`; ~490 Teststellen mechanisch per
Skript mit geprüften Ankern. chip-tool: Familien ACL, ACE, G im PR-Lauf abwarten (Gates), auch wenn `make surface`
steht. CHANGELOG: ein Breaking-Block „IM-Subject".

### B8 Seam-Form R/V (Skizze 3)

Je Seam-Paket ein Commit: `bridgeseam` (ein Resolver `Of(b)` für `AckPumpTick`, `ServeConn`,
`SubscriptionPersistence`; `AdapterOf(a)` für `CaseResponder`), `fabrictestseam` 12 → 3 (`DeviceOf`, `ControllerOf`,
`PairOf`), `dclseam` (R), `coreseam`, `exchangeseam`, `nodeseam` (Rest), `sessionseam.OpenAt`, `surfaceseam`,
`facadeseam` (Rest: `SetOwedFabricEvent`, `OwnFabricState`) in Form V; `ok bool` und die Rück-Assertions der
Aufrufer entfallen. `nodeseam.UseOTAHarness` gehört E19 (PR C) — nicht anfassen, wenn C es bewegt (§5).
Kein API-Bruch; Tests sind die Aufrufer.

### B9 Abschluss

1. ADRs: **neu 0035** „Module-private seams: one form, four groups public" (Verdikt als Entscheidung; Abschnitt
   „Better than the others, than before, the right cut"); **neu 0036** „The server contract: one write, one
   description, capabilities by rule" (E11, E21, E10, E3). Amendments: **0014** Entscheidung 4 `:57-63` (die zwei
   optionalen Capabilities → Beschreibung/Lifecycle), **0017** Decision `:55-60` („every optional contract interface"
   → der eine Vertrag) — beide geprüft, beide nennen das Muster; **0026** Prinzip 5 (durch `Lifecycle`
   durchgesetzt); **0032** (ctx-Fakten, [U]); **0033** `:28-36`, `:138-146` (Tx öffentlich); 0025 Prinzip 8 Verweis.
   `docs/adr/README.md`. Referenzsätze nur aus §1.
2. `by_design.md`: PAAStore-Klausel `:4421-4423` raus; `BD-Controller-KeysBehindSigner` erweitert; neuer Eintrag nur,
   wo §1 eine Abweichung zeigt (CAT-Fehler jetzt fail-closed = näher an matter.js, kein Eintrag). Findings-Register:
   was B2/B6 nicht abbilden konnten.
3. CHANGELOG `[Unreleased]` ordnen (ein Breaking-Block je Entscheidung, Migration aus `read-consumers-pr-b.md`);
   `README.md:124-129` (Seam-Liste: `specseam`, `udpseam` raus; `sessionturn`, `dclguard` in die „shared internals");
   `docs/guides/{ports,advanced-seams,testing-in-process,embed-in-a-daemon,host-view,concurrency}.md`,
   `docs/architecture.md`, `docs/getting-started/device.md`, `docs/matterjs-comparison.md`; `mkdocs build --strict`.
4. Ratschen: `cover-check` (`floors.go`), `reachability`, `cite-report`, `apidiff-check`, `testparity`, `surface-check`,
   `archcheck` (`layers.json`: neue/entfallene `internal/`-Pakete), `docscheck`. Dann `make ci`, `make ci-net`,
   `make race` mit Summary-Log; Opus-Review; Fable-Reads §3; erst dann PR.

## 3. Sicherheitspfade — Fable-Read vor dem Merge

| Brief | Datei / Funktion | Frage |
| --- | --- | --- |
| B1 | `secure/operational/manager.go` `OpenEstablishing`, `CompleteEstablishment`, `openFromSigma`, `closeEntry`; jeder Picker mit `e.establishing` | öffentlich nur unter `Stake`; establishing wie §1.1 (nicht gelistet, nicht gezählt, supersediert nicht, empfängt); `CompleteEstablishment` einer schließenden Session = `false` |
| B1 | `bridge/handlers.go` `CaseAdapter` (Completion-Callback, `awaitedResume`), `node/security.go:1320-1460` | neue Session: Abschluss mit dem ersten SigmaFinished-Versand, Resumption: mit dem Success des Peers; Fehler vor Abschluss schließt hart; Resumption-Record erst danach (§1.1) |
| B1 | `secure/sigma/protocol.go` `handleSigma3`-Abschnitt `:1300-1370`, `initiator.go:330-370`; `secure/mattercert/verify.go` `Verify` | nichts aus `PeerIdentity` im Zustand vor der Signaturprüfung; FabricID-Vergleich davor; CATs ersetzt, nie gemischt; unlesbares Subjekt = Fehler |
| B1 | `secure/sigma` `signTranscript`, `secure/attestation/{builder,cd}.go`, `cluster/core/operational_credentials.go` `signAttestationPayload` | Signer-Ausgabe geparst und bereichsgeprüft; P-256 erzwungen; kein Pfad liest einen privaten Skalar aus dem DAC-Signer |
| B2 | `controller/attestation/store.go`, `validate`-Aufrufer von `IsRevoked` | abgebrochener ctx = Fehler, nie „nicht widerrufen"; Basis-Implementierung sagt sichtbar „keine Prüfung" |
| B5 | `cluster/core/access_control.go` neue Operation; `node/local_acl.go`, `node/{ota_provider,webrtc_requestor_acl}.go` | Lesen-Vergleichen-Schreiben unter `writeMu`; kein Schreiben für fehlende/`PendingAdd`-Fabric; kein Ereignis (§1.4); kein Callback unter dem Lock |
| B5 | `cluster/core/{general_commissioning,operational_credentials}.go` Observer; `node/node.go:490-510`, `node/root.go:255-325` | der Knoten-Abonnent läuft vor jedem Host und kann nicht abbestellt/ersetzt werden; Panic eines Host-Hörers hält FabricRemoved-Aufräumen nicht auf |
| B7 | `im/{write,invoke,read_expansion,group}.go` Gates; `bridge/im_gate.go`, `bridge/subscribe*.go`; `endpoint/dispatcher.go` `CheckACL` | Nullwert-Subjekt an jedem Gate abgelehnt; PASE-Grant nur über `AuthMode`; Gruppen-Subjekt erreicht `CheckACL`; Gate-Reihenfolge = vorher |
| B6 | `endpoint/dispatcher.go` `writeOne`, fabric-skopierte Listen (Schreiben/Lesen), `script/fabricscopecheck` | `FabricScope` aus der Beschreibung fail-closed (fehlt sie, wird nicht ungefiltert serviert); `changed` eines verweigerten Writes ignoriert |

`commissioning/` fasst kein Brief geplant an; meldet der Compiler es, gehört die Stelle in diese Tabelle.

## 4. Risiken und offene Entscheidungen (Owner, als Wizard)

- **O1 Schnitt von PR B.** (a) **Zwei PRs: B-I = Wellen 0–2 (Seams, Sicherheit, Controller, Ports), B-II = Wellen 3–5
  (Server-Vertrag, IM-Subject, Seam-Form, Abschluss); PR C läuft parallel zu B-I und wird vor B-II integriert** —
  empfohlen: B6/B7 fassen jede `ClusterServer`-Implementierung und ~490 Teststellen an und vertragen keinen
  parallelen Worktree; so brechen C-Dateien nicht zweimal, und der Fable-Read der Sicherheitspfade hängt nicht an
  einem 1000-Dateien-Diff. (b) Ein PR B wie im Wellenplan: ein Review, aber C wartet oder rebased über den ganzen Baum.
- **O2 `MatterRead` unter E7.** (a) **`MatterRead(ctx, attrID)` — ein Read, `FabricScopedReader` geht darin auf; die
  Regel „antwortet aus dem Speicher" bleibt als Vertrag (#116 behebt die Verstöße)** — empfohlen: der gefilterte Read
  per Assertion ist genau der E21-Fall (fehlt er, wird still ungefiltert serviert), und die Signatur bricht in B6
  ohnehin an jeder Implementierung. Preis: +24 `MatterRead`-Stellen in openccu-loom. (b) `MatterRead` bleibt ohne ctx
  (`contract/matter.go:83-90`), `FabricScopedReader` wird Pflichtmethode mit Basis: zwei Reads bleiben.
- **O3 Form von `changed`.** (a) **`[]datatype.AttributeID`** — empfohlen: es ist die Form, die der Dispatcher heute
  bevorzugt (`endpoint/dispatcher.go:1473-1477`), deckt „ein Write bewegt ein zweites Attribut" und macht `bool` zum
  Spezialfall; ein Vertrag, kein dritter Bruch. (b) `bool` + späteres Benennen: einfacher für triviale Server, lässt
  `ChangeNamingWriter` als Zweitform leben.
- **O4 Reichweite des Subject-Deskriptors.** (a) **Explizit bis `im.Dispatcher`/`ACLChecker`; zu den Cluster-Servern
  ein einziger typisierter Stempel `contract.SubjectOf(ctx)`, vom Endpoint-Dispatcher gesetzt, fehlend = fail-closed**
  — empfohlen: die Gates (wo ein vergessener Stempel ein Sicherheitsfehler ist) werden compilergeprüft; ein Server
  entscheidet nichts über Zugriff, er liest nur „wer fragt", und `MatterRead/Write/Invoke` behalten drei Parameter.
  (b) Auch `MatterRead/Write/Invoke(ctx, subject, …)`: maximal explizit, aber jeder Hostserver trägt einen
  Parameter, den die meisten nie lesen.
- **O5 E13-Umfang: Erzeugung des Betriebsschlüssels.** (a) **PR B nur die Signer-Form (DAC, `sigma.Identity`); ein
  Keystore-Port für erzeugte Betriebsschlüssel (chip `OperationalKeystore`, §1.5) als eigenes Issue zusammen mit E14
  (PR D)** — empfohlen: der Port entscheidet, wer den Schlüssel persistiert und versiegelt, und das ist E14s Frage;
  ihn hier zu bauen hieße, `store.FabricRecord` zweimal zu brechen. (b) Jetzt mitbauen: ein Secure Element deckt dann
  auch den NOC-Schlüssel, B1 wird aber um den CSR-/Fail-Safe-Pfad größer.
- **O6 `bridgeseam.OperationalResolverAttached`** (neu seit dem Verdikt). (a) **Öffentlicher Leser
  `(*Bridge).OperationalResolverAttached() bool` in B0** — empfohlen: dieselbe Klasse wie `CaseHandshakeLifetime`
  (nur lesend, jeder Host mit eigenem Client-Stack braucht die Antwort). (b) Seam behalten, Form R in B8.
- **O7 Form der ACL-Operation.** (a) **Schmal und idempotent: `(*AccessControl).EnsureEntry(ctx, entry) (added bool, err error)`**
  — empfohlen: kein Callback unter dem Lock (das Verdikt wollte genau das Verleihen beenden), deckt den einzigen
  Gebrauch und matter.js' Muster (§1.4: prüfen, anhängen). (b) Allgemein `UpdateEntries(ctx, fabric, func(list) list)`:
  mächtiger, verleiht den Lock typisiert weiter.

Risiken ohne Entscheidung: (1) B6 und B7 fassen den ganzen Baum an — nichts läuft parallel, auch PR C nicht.
(2) Vier Stellen, an denen B und C dieselbe Form festlegen: Beobachter (`On…`, B5 ↔ E20), Setter-/Config-Feldnamen
(B1/B3 ↔ E9), `cluster/*/typed.go` (B4 ↔ E9), `nodeseam.UseOTAHarness` (B8 ↔ E19) — die Form wird einmal
festgelegt (Vorschlag: in C's Plan, B übernimmt). (3) `SetAttributesStored` in der Tx ([U], B4) und die
Wiederverwendbarkeit nach `Close` ([U], B6) können die Form ändern. (4) Der PeerVerifier-Wechsel macht einen heute
stillen CAT-Fehler zum Handshake-Fehler — gewollt, aber ein Controller mit einem NOC, den `mattercert` nicht
vollständig liest, verbindet danach nicht mehr; B1 meldet jeden Fixture-NOC, der es trifft. (5) `apidiff-check`
verlangt je Bruch eine CHANGELOG-Zeile — B6/B7 schreiben sie im selben Commit. (6) openccu-loom steht auf v0.34.0
(§6): die Zählung ist vor der PR-A-Migration genommen.

## Pfadinventar PR B

Format: `- <pfad> — <neu|ändern|löschen> — <Brief>`. Ein Verzeichnis (`/`) heißt: das ganze Paket einschließlich
`*_test.go`. „(Compiler)" = Datei folgt aus dem Bruch, Umfang [U].

- internal/sessionturn/ — neu — B0
- internal/dclguard/ — neu — B0
- bridge/session_order.go — ändern — B0
- cluster/camera/requestor.go — ändern — B0, B4
- internal/specseam/ — löschen — B0 (LeaveSessionTurn), B4 (Rest)
- internal/dclseam/dclseam.go — ändern — B0, B8
- dcl/seam.go — ändern — B0, B8
- controller/dcl/ledger.go — ändern — B0, B8
- controller/dcl/guard_proxy_dial_test.go — ändern — B0
- controller/dcl/helpers_test.go — ändern — B0, B8
- internal/vocabseam/vocabseam.go — ändern — B0 (bedingt)
- cluster/spec/vocabseam.go — ändern — B0 (bedingt)
- cluster/specserver/vocabseam.go — ändern — B0 (bedingt)
- internal/bridgeseam/bridgeseam.go — ändern — B0, B1, B3, B8
- bridge/case_seam.go — ändern — B0, B1
- bridge/securechannel.go — ändern — B0 (CaseHandshakeLifetime), B3 (Advertiser `:3100-3175`)
- bridge/commissioning_window.go — ändern — B0 (Snapshot), B5 (OnTransition)
- internal/sessionseam/sessionseam.go — ändern — B0, B1, B8
- secure/operational/ — ändern — B0 (CloseEntry), B1
- internal/exchangeseam/exchangeseam.go — ändern — B0, B8
- client/exchange/exchange.go — ändern — B0
- client/exchange/seam.go — ändern — B0, B8
- client/handshake/ — ändern — B0 (server.go:564), B1, B8 (case.go, server.go)
- node/security.go — ändern — B0, B1
- node/commissioning.go — ändern — B0 (`:454`), B5 (`:145`)
- node/client.go — ändern — B0 (`:355`, O6), B3; B1 heilt `:397`
- node/case_adapter_ttl_internal_test.go — ändern — B0
- secure/sigma/ — ändern — B1
- secure/mattercert/ — ändern — B1
- secure/attestation/ — ändern — B1
- secure/spake2/ — ändern (Compiler, 2 Testdateien) — B1
- bridge/handlers.go — ändern — B1
- bridge/mutant_c4_decoders_w2b2b_test.go — ändern — B1
- bridge/bridgetest/seed.go — ändern — B1
- bridge/bridgetest/ — ändern (Compiler: PeerVerifier, Advertiser, Listener) — B1, B3, B8
- cluster/core/operational_credentials.go — ändern — B1 (DAC-Signer), B5 (Observer), B6
- cluster/core/ — ändern — B6, B7 (ganzes Paket); einzeln davor: B1, B5
- controller/commissioner/ — ändern (Compiler: Identity, PeerVerifier) — B1; sonst B2
- controller/ca/ — ändern (Compiler, Tests) — B1
- client/jcm/ — ändern (Compiler) — B1
- client/discovery/ — ändern (Compiler [U]) — B1
- client/peer/ — ändern (Compiler, Tests) — B1, B3
- store/ — ändern (Compiler [U]: Schlüsselform der Fixtures) — B1
- examples/reference-bridge/ — ändern — B1 (DAC-Signer), B3, B6, B7; `main.go:599` (UseOTAHarness) nicht
- examples/reference-controller/ — ändern (Compiler) — B2, B3
- controller/ — ändern (ganzer Teilbaum `controller/**`) — B2
- client/interaction/ — ändern — B2, B7
- dcl/ — ändern — B2 (ota.go), B0
- clock/ — ändern — B3
- clock/clocktest/ — ändern — B3
- device/queue.go — ändern — B3
- internal/inflight/ — ändern — B3
- cluster/core/ota_software_update_requestor.go — ändern (Compiler [U]: `otaPortClock`) — B3
- mdns/ — ändern — B3
- node/reannounce.go — ändern — B3
- node/config.go — ändern — B3 (Factory), B1 (DAC-Signer), B6
- node/seam.go — ändern — B3, B8
- internal/nodeseam/nodeseam.go — ändern — B3, B8 (ohne UseOTAHarness, falls PR C)
- bridge/ackpump.go — ändern — B3
- bridge/seam.go — ändern — B3 (UseListener), B8
- bridge/bridge.go — ändern — B3 (`openUDP`, Config), B5 (Stop), B6 (Quiescer)
- transport/udp/ — ändern — B3
- internal/udpseam/ — löschen — B3
- internal/memnet/ — ändern — B3
- fabrictest/ — ändern — B3 (net.go, device.go), B1, B6, B7, B8 (seam.go)
- bridge/memnet_bubble_test.go — ändern — B3
- node/stop_done_context_test.go — ändern — B3
- node/ota_live_test.go — ändern — B3
- controller/diagnostics_site_test.go — ändern — B3
- ble/esphome/ — ändern (Nested-Modul, Compiler [U]: Clock) — B3
- cluster/specserver/ — ändern — B4, B6
- internal/changetx/ — ändern — B4
- cluster/alarmbase/ — ändern — B4, B6
- cluster/boolcfg/ — ändern — B4, B6
- cluster/camera/ — ändern — B4, B6, B7
- cluster/closure/ — ändern — B4, B6
- cluster/energy/ — ändern — B4, B6
- cluster/levelcontrol/ — ändern — B4, B6, B7
- cluster/light/ — ändern — B4, B6
- cluster/opstate/ — ändern — B4, B6
- cluster/sensing/ — ändern — B4, B6
- cluster/servicearea/ — ändern — B4, B6
- cluster/thermo/ — ändern — B4, B6, B7
- cluster/core/general_commissioning.go — ändern — B5
- cluster/core/access_control.go — ändern — B5
- cluster/core/facade_seam.go — ändern — B5, B8
- internal/facadeseam/facadeseam.go — ändern — B5, B8
- internal/listeners/ — neu — B5 (Ort mit PR C/E20 abstimmen)
- bridge/facade_seam.go — ändern — B5, B8
- bridge/ble.go — ändern — B5
- bridge/bdx_responder.go — ändern — B5
- node/node.go — ändern — B5, B6
- node/root.go — ändern — B5
- node/local_acl.go — ändern — B5
- node/ota_provider.go — ändern — B5
- node/webrtc_requestor_acl.go — ändern — B5
- node/icd.go — ändern — B5
- node/groupsend.go — ändern — B5
- node/listeners.go — ändern — B5
- contract/ — ändern — B6, B7
- endpoint/ — ändern — B6, B7
- endpoint/endpointtest/ — ändern — B6, B7
- bridge/ — ändern (ganzes Paket inkl. Tests) — B6, B7
- bridge/bridgetest/ — ändern — B6, B7
- im/ — ändern (inkl. `im/subscription`) — B7; B6 (Compiler)
- cluster/ — ändern (ganzer Teilbaum `cluster/**`, inkl. `cluster/spec/spectest`, `cluster/write_changed_guard_test.go`) — B6, B7
- device/ — ändern — B6, B7
- node/ — ändern (ganzes Paket) — B6, B7
- eligibility/ — ändern — B6
- schema/ — ändern (1 Datei, Compiler [U]) — B6
- binding/ — ändern (Tests) — B7
- groups/ — ändern (Compiler [U]) — B7
- internal/caseauth/ — ändern — B7
- internal/paritytest/ — ändern — B6, B7
- ble/bluez/ — ändern (Nested-Modul, falls E7 `contract/ble.go` trifft [U]) — B6
- wifi/wpasupplicant/ — ändern (Nested-Modul, falls E7 `contract/wifi.go` trifft [U]) — B6
- examples/ble-wifi-light/ — ändern (Nested-Modul, Compiler) — B6
- script/clustergen/ — ändern — B6 (Beschreibung generieren)
- script/devicegen/ — ändern (falls `device.New(ctx)` generierte Aufrufer hat [U]) — B6
- cluster/spec/ — ändern (regeneriert, nie von Hand) — B6
- script/quiescecheck/ — ändern — B6
- script/fabricscopecheck/ — ändern — B6
- internal/coreseam/coreseam.go — ändern — B8
- cluster/core/seam.go — ändern — B8
- internal/fabrictestseam/fabrictestseam.go — ändern — B8
- fabrictest/seam.go — ändern — B8
- internal/surfaceseam/surfaceseam.go — ändern — B8
- surface/profile.go — ändern — B8
- surface/surfacetest/ — ändern — B8
- node/case_resumption_after_update_internal_test.go — ändern — B8
- node/tls_test.go — ändern — B8
- node/bdx_mrp_delay_test.go — ändern — B8
- node/sessions_parity_matterjs_test.go — ändern — B8
- node/commissioning_window_lifetime_parity_matterjs_test.go — ändern — B8
- node/reported_session_parameters_parity_matterjs_test.go — ändern — B8
- node/system_set_wiring_test.go — ändern — B8
- controller/pair_address_test.go — ändern — B8
- controller/ota_e2e_test.go — ändern — B8
- controller/client/icd_seam_parity_matterjs_test.go — ändern — B8
- controller/client/icd_client_parity_matterjs_test.go — ändern — B8
- controller/client/peer_descriptor_parity_matterjs_test.go — ändern — B8
- controller/client/client_node_parity_matterjs_test.go — ändern — B8
- controller/client/client_event_notification_local_parity_matterjs_test.go — ändern — B8
- client/discovery/cancel_device_parity_matterjs_test.go — ändern — B8
- client/peer/set_test.go — ändern — B8
- cluster/thermo/preset_helpers_parity_matterjs_test.go — ändern — B8
- bridge/exchange_session_end_test.go — ändern — B8
- secure/operational/manager_session_id_lifecycle_test.go — ändern — B8
- device/composition_internal_test.go — ändern — B8
- surface/surfacetest/withprofiles_test.go — ändern — B8
- fabrictest/pase.go — ändern — B8
- fabrictest/wire.go — ändern — B8
- fabrictest/raw.go — ändern — B8
- bridge/bridgetest/bridgetest.go — ändern — B8
- bridge/bridgetest/conn.go — ändern — B8
- bridge/ — ändern (8 weitere Testdateien mit `sessionseam.OpenAt`, Namen [U]: `grep -l sessionseam bridge/*_test.go`) — B8
- docs/adr/0035-*.md — neu — B9
- docs/adr/0036-*.md — neu — B9
- docs/adr/0014-transitions-optional-per-endpoint.md — ändern — B9
- docs/adr/0017-generated-default-cluster-server.md — ändern — B9
- docs/adr/0026-architecture-principles.md — ändern — B9
- docs/adr/0032-the-device-sides-peer-path.md — ändern — B9
- docs/adr/0033-cluster-spec-split-vocabulary-and-server-runtime.md — ändern — B9
- docs/adr/README.md — ändern — B9
- notes/review/read-consumers-pr-b.md — neu — V
- notes/review/read-ports-ctx-inventory.md — neu — V
- notes/review/read-contract-capabilities.md — neu — B6
- notes/review/wave-plan.md — ändern — Koordinator

### Geteilte Dateien (jeder PR fasst sie an)

- CHANGELOG.md — ändern — B0–B7, geordnet in B9
- README.md — ändern — B9 (`:124-129` Seam-/Internals-Liste)
- notes/parity/by_design.md — ändern — B9 (Fakten aus B1, B2)
- notes/parity/matter_behaviour_findings.md — ändern — B9
- notes/parity/matterjs_tests.md — ändern (gerendert) — B9
- docs/architecture.md — ändern — B9
- docs/matterjs-comparison.md — ändern — B9
- docs/getting-started/device.md — ändern — B9
- docs/guides/ports.md — ändern — B9
- docs/guides/advanced-seams.md — ändern — B9
- docs/guides/testing-in-process.md — ändern — B9
- docs/guides/embed-in-a-daemon.md — ändern — B9
- docs/guides/host-view.md — ändern — B9
- docs/guides/concurrency.md — ändern — B9
- docs/guides/migrating-to-the-facade.md — ändern — B9
- docs/guides/camera.md — ändern (nennt berührte Bezeichner; Umfang [U]) — B9
- docs/guides/joint-fabric.md — ändern (nennt berührte Bezeichner; Umfang [U]) — B9
- docs/guides/network-infrastructure.md — ändern (nennt berührte Bezeichner; Umfang [U]) — B9
- docs/guides/sensing.md — ändern (nennt berührte Bezeichner; Umfang [U]) — B9
- docs/guides/thread-border-router.md — ändern (nennt berührte Bezeichner; Umfang [U]) — B9
- docs/reference/device-types.md — ändern (Umfang [U]) — B9
- docs/reference/spec-levels.md — ändern (Umfang [U]) — B9
- docs/roadmap.md — ändern (Umfang [U]) — B9
- script/reachability/inventory.json — ändern (regeneriert) — B9
- script/reachability/summary.md — ändern (regeneriert) — B9
- script/citecheck/drift.json — ändern (regeneriert) — B9
- script/citecheck/registers.json — ändern (regeneriert) — B9
- script/citecheck/summary.md — ändern (regeneriert) — B9
- script/testparity/register.json — ändern (neue Parity-Fälle) — B1, B5, B6, B7
- script/archcheck/layers.json — ändern (`internal/sessionturn`, `internal/dclguard`, `internal/listeners` rein; `internal/specseam`, `internal/udpseam` raus) — B0, B3, B4, B5
- script/coverfloor/floors.go — ändern — B9
- script/docscheck/ — ändern (Listen-Tests, falls sie `internal/`-Namen festhalten [U]) — B9

Erwartet unverändert (bewegt sich eine: melden, nicht nachziehen): `script/surfacecheck/surface.json` und
`summary.md` (keine Kompositionsänderung), `script/aheadcheck/register.go` (kein neuer Ahead-Eintrag),
`script/apidiff/` (der Guard liest `CHANGELOG.md`), `parity/schema.json`, `schema/**`-Generat.
Die Testaufrufer für B8 sind `seams-verdict.md:60-137` entnommen (Stand `cb0801c49`, am HEAD nicht einzeln geprüft [U]).

## 6. Konsumenten-Wirkung (nur gezählt)

Gelesen an: openccu-loom `62595cf98` (Branch `docs/ha-loom-backend-current`, go-fabric v0.34.0), go-ha2fabric
`6bc53a079` (main, v0.34.0), go-fabric-ui `316c50c1d` (main, v0.34.0), go-fabric-server `8a7653899`
(Branch `s18-live-check`, v0.35.0). Zählung = `grep -rE --include='*.go'` Treffer/Dateien, ohne `vendor/`; alle
vier stehen vor PR A, die Zahlen verschieben sich mit dessen Migration.

| Bruch (Brief) | openccu-loom | go-ha2fabric | go-fabric-ui | go-fabric-server |
| --- | --- | --- | --- | --- |
| `MatterWrite`-Implementierungen (B6) | 21 / 15 (alle `_test.go`) | 0 | 0 | 0 |
| `MatterClusterID`-Implementierungen = eigene Server (B6) | 21 / 15 (alle `_test.go`) | 0 | 0 | 0 |
| Capability-Methoden (`MatterAttributes`, `Min*Privilege`, `MatterReportable` …) (B6) | 27 / 15 | 0 | 0 | 0 |
| Nennungen `contract.<Capability-Interface>` (B6) | 84 / 18 | 0 | 0 | 1 / 1 |
| `MatterRead`-Implementierungen (nur bei O2 a) | 24 | 0 | 0 | 0 |
| `MatterQuiesce(` (B6) | 3 / 3 | 0 | 0 | 0 |
| `device.New(` in Dateien mit `go-fabric/device` (B6) | 13 / 5 | 0 | 0 | 3 / 2 |
| `Fire*` / `SwitchEventEmitter` (B6) | 9 / 1 | 0 | 0 | 0 |
| `im.`-Stempel, `Dispatcher`, `ACLChecker`, `Handle*Request` (B7) | 3 / 3 | 0 | 0 | 0 |
| `DACPrivateKey` / `DACKey` / `sigma.Identity` / `OpcredsConfig` (B1) | 5 / 2 | 0 | 0 | 0 |
| `PeerVerifier` / Extraktoren (B1) | 0 | 0 | 0 | 0 |
| `operational.Manager`-Installs/Close (B1, additiv) | 2 / 1 | 0 | 0 | 0 |
| `clock.Clock`-Nennungen (B3; eigene Implementierung: keine gefunden) | 0 | 0 | 2 / 2 | 0 |
| `mdns.Advertiser` / `mdns.Noop` in Dateien mit `go-fabric/mdns` (B3) | 0 | 0 | 0 | 0 |
| die vier `SetOn…` (B5) | 0 | 0 | 0 | 0 |
| `attestation.PAAStore` / `Revocations` / `StaticStore` (B2) | 0 | 0 | 0 | 2 / 2 |
| `InvokeBatch(` (B2) | 0 | 0 | 0 | 1 / 1 |
| `specserver.` (B4, additiv) | 7 / 4 | 1 / 1 | 0 | 0 |
| Import `go-fabric/internal/…` | 0 | 0 | 0 | 0 |

Nicht gezählt, weil erst das V-Inventar die Bezeichner nennt: die Lookups aus #6 (`CertificateStore`-Methoden,
`dcl`-OTA, `softwareupdate`-Images), `Commission`/Record-Mutatoren aus #1, `camera.Service.Close/Release` (#151) —
Kandidat ist go-fabric-server (Controller-Rolle). Ungezählt und **[U]**: Aufrufer von `Bridge.Stop`/`Node.Start`,
deren Verhalten sich mit B5 ändert (Signatur bleibt).
