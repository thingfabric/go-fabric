# Fact note — pairing report (concept v14), reference read

2026-12-14. Reader: Fable. For `docs/history/concept-v14-pairing-report.md` §D.2, §D.3, §F
(worktree at 43355a07, v0.39.0).

Pins read:

- matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (= `parity/schema.json` → `matter.sourceCommit`), via `git show db91886c:<path>`. Paths below are under `packages/`.
- connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20` (= `CHIP_TEST_IMAGE_COMMIT`), via `git show 6170af84:<path>`.
- matterjs-server `0bd06f222a3d51415980022c5f207705de57b8aa` (HEAD of `../matterjs-server`, 2026-10-31; no pin exists for it — read from `HEAD`, the working tree there is emptied).
- Home Assistant core `4bd327bcfb7` (HEAD of `../core`), one file only.

Not read, so no statement here covers it: python-matter-server (no local checkout); the
commissioners of Apple, Google, Amazon (closed; chip's `DeviceCommissioner` is the only readable
proxy); the go-fabric tree beyond the concept, `controller/commissioner/errors.go` and `progress.go`.

---

## 1. §F claim check

### 1.1 "matter.js loggt den Ablauf, bündelt aber keinen Versuch" — CORRECT, with one precision

- The flow logs each step (`protocol/src/peer/ControllerCommissioningFlow.ts:411`, failures `:460-474`) and keeps a per-flow map of step results, but a result is only `{code, breadcrumb}` with `code ∈ Success|Failure|Skipped|Stop` (`:180-194`, `:344`, `:694-700`). `getCommissioningStepResult` has no production caller in `packages/` (grep at the pin; a test subclass calls it, `packages/node/test/node/CommissioningClosedSessionReArmTest.ts:37`, see §5.1). No timestamps, no error, no export.
- Failures surface as typed errors, not as a record: `CommissioningError` (`protocol/src/peer/CommissioningError.ts:14`), `PairRetransmissionLimitReachedError` (`:19`), and in the flow `MaximumCommissionedFabricsReachedError`, `CommissioningTimeoutError`, `DeviceAlreadyCommissionedToThisFabricError`, `FabricLabelConflictError`, `WifiOrThreadNetworkCredentialsNotConfiguredError`, `WifiNetworkSetupFailedError`, `ThreadNetworkSetupFailedError`, `NodeIdConflictError`, `OperativeConnectionFailedError`, `ThreadNetworkNameMismatchError` (`ControllerCommissioningFlow.ts:240-270`), plus `PasscodeMismatchError` (`protocol/src/session/pase/PaseClient.ts:41`). That is a coarse classification by error class — no responsibility, no user steps.
- Typed sub-status is lost in places: a failed AddOrUpdateWiFiNetwork / ConnectNetwork throws `WifiNetworkSetupFailedError` with the debug text only, the `networkingStatus` value is not carried (`:1803-1806`, `:1854-1857`); GeneralCommissioning and NOC status go into the message string (`:733-737`, `:745-747`).
- Attestation is the exception: structured findings `{level, type, message}` with the `DeviceAttestationCheck` enum (`protocol/src/certificate/DeviceAttestationValidator.ts:33-107`), handed to an `onFailure` policy (`ControllerCommissioningFlow.ts:1404-1432`, `:1461-1488`).
- Device side: nothing per attempt; only a failed-attempt counter with a log line (`protocol/src/protocol/DeviceCommissioner.ts:181-199`).

**Suggested §F wording:** "matter.js logs the flow and raises typed errors (plus structured attestation findings); it bundles no attempt and assigns no responsibility or steps; on the device side it only counts failed attempts."

### 1.2 matterjs-server — the concept does not name it; it has to, and "hat keiner" needs narrowing

- matterjs-server **does classify commissioning failures for the client**: `CommissionFailureReason = "not-discovered" | "passcode-mismatch" | "invalid-payload" | "attestation-rejected" | "timeout" | "other"` (`packages/ws-client/src/models/model.ts:1756-1763`), sent as `reason` on the error result beside `status` / `cluster_status` (`:1765-1772`).
- The mapping is `commissionFailureOf` (`packages/ws-controller/src/controller/ControllerCommandHandler.ts:320-347`): `PasscodeMismatchError` → `passcode-mismatch` with a user sentence (`:331-335`); `TimeoutError | CommissioningTimeoutError | DiscoveryIncompleteError` → `timeout` (`:337-338`); `DiscoveryError` → `not-discovered` (`:343-344`); else `other`.
- It gives one actionable hint: a test/development certificate → "enable the test-net DCL option" (`attestationRefusalOf`, `:305-314`).
- It has **no** per-attempt record, no download, no device-side view, no responsibility field, no step list.

**Verdict:** the sentence "Ein … Bericht mit stabiler Diagnose und geführten Schritten … hat keiner der Vergleichspunkte" holds for the *report* and the *guided steps for both roles*; it does **not** hold for "stable diagnosis" taken alone — matterjs-server has a six-value one. Say so, and make our codes a superset (its six map onto `device-not-found`, `passcode-mismatch`, `attestation-*`, a timeout class, `internal`).

### 1.3 "chip-tool bietet nur sein Log" — CORRECT for chip-tool, WRONG if read as "chip"

- chip's controller has a structured per-attempt failure status: `CompletionStatus { err, failedStage, attestationResult, commissioningError, networkCommissioningStatus, connectNetworkErrorValue, operationalCertStatus, … debug texts }` (`src/controller/CommissioningDelegate.h:179-200`), delivered through `DevicePairingDelegate::OnCommissioningFailure(peerId, completionStatus)` (`src/controller/DevicePairingDelegate.h:106-131`), with per-stage callbacks `OnCommissioningStageStart` (`:217`) and `OnCommissioningStatusUpdate` (`:133`), and the stage enum `CommissioningStage` (`CommissioningDelegate.h:45-109`).
- It also emits per-stage begin/end metrics (`src/controller/CHIPDeviceController.cpp:3719-3720`, `:2366`, `:2338`).
- chip-tool itself only logs them (`examples/chip-tool/commands/pairing/PairingCommand.cpp:640-647`, `:744-747`) and bypasses attestation failure unconditionally (`:909-915`).
- chip has no user-facing classification (who is responsible, what to do) and no bundled, redacted artefact.

**Suggested §F wording:** "chip's commissioner reports the failed stage with typed sub-status (`CompletionStatus`); chip-tool only logs it. Neither classifies for a user nor bundles the attempt." `CompletionStatus` is the closest prior art for our step-error shape — our typed step error should carry at least its fields (stage, attestation result, GeneralCommissioning error, NetworkCommissioning status + `errorValue`, NOC status, both debug texts).

### 1.4 "der Python-Matter-Server bzw. HA liefert einen allgemeinen Diagnose-Dump" — HALF CONFIRMED

- HA: confirmed. `homeassistant/components/matter/diagnostics.py:41-53` and `:55-70` dump `matter_client.get_diagnostics()` (server info + nodes, attributes redacted); nothing per commissioning attempt.
- python-matter-server: **not read** (no checkout). Keep the claim only for HA, or have the server side read before the brief.

---

## 2. §D.2 — the signal per code

Wire constants used below. Secure Channel protocol status: NoSharedRoot `0x0001`, InvalidParam `0x0002`, Busy `0x0004` (chip `src/protocols/secure_channel/Constants.h:80-83`). GeneralCommissioning `CommissioningErrorEnum`: ValueOutsideRange 1, InvalidAuthentication 2, NoFailSafe 3, BusyWithOtherAdmin 4, RequiredTcNotAccepted 5, TcAcknowledgementsNotReceived 6, TcMinVersionNotMet 7 (matter.js `model/src/standard/elements/general-commissioning.element.ts:118-125` ff.). `NetworkCommissioningStatusEnum`: OutOfRange 1, BoundsExceeded 2, NetworkIdNotFound 3, DuplicateNetworkId 4, NetworkNotFound 5, RegulatoryError 6, AuthFailure 7, UnsupportedSecurity 8, OtherConnectionFailure 9, IpBindFailed 0xb, UnknownError 0xc (`network-commissioning.element.ts:203` ff.). `NodeOperationalCertStatusEnum`: InvalidPublicKey 1, InvalidNodeOpId 2, InvalidNoc 3, MissingCsr 4, TableFull 5, InvalidAdminSubject 6, FabricConflict 9, LabelConflict 0xa, InvalidFabricIndex 0xb (`operational-credentials.element.ts:173` ff.).

### 2.1 Commissioner side

| Code | Signal | Verdict |
| --- | --- | --- |
| `device-not-found` | No candidate from discovery. matterjs-server: `DiscoveryError` → `not-discovered` (`ControllerCommandHandler.ts:343`). | **Unambiguous** as "no candidate". Keep distinct from "candidate found, no PASE answer" (next rows). |
| `passcode-mismatch` | **Not "Pake3/Status".** The initiator detects it locally at **Pake2**: the responder's confirmation `cB` does not verify — matter.js `PaseClient.ts:184-190` (`PasscodeMismatchError`), chip `PASESession.cpp:767-769` (`KeyConfirm` in `HandleMsg2_and_SendMsg3`); the initiator then sends StatusReport InvalidParam itself (`PaseClient.ts:99-108`, `PASESession.cpp:797`). No Pake3 is sent. | **Unambiguous** on our side when the signal is "Pake2 received, `cB` mismatch". Correct the detection text. Caveat matter.js states itself: a stale address may have reached *another* device in commissioning mode (`PaseClient.ts:36-37`) — the steps should say "right device?" too. |
| `window-closed` | Not detectable as one signal. (a) matter.js device, no window: StatusReport(Failure, InvalidParam) in answer to PBKDFParamRequest (`protocol/src/securechannel/SecureChannelProtocol.ts:121-128`). (b) chip device, no window: no handler registered, the message is only MRP-acked (`src/messaging/ExchangeMgr.cpp:207`, `:437-454`) → ack, then response timeout. (c) No `_matterc` record at all → this is `device-not-found`. "Busy" does **not** belong here: neither stack answers PASE with Busy (see next row). | **Ambiguous — split.** Proposed: `pase-refused` = InvalidParam StatusReport to PBKDFParamRequest (window closed, or another PASE just failed); `pase-no-response` = candidate found, PBKDFParamRequest acked or unacked, no PBKDFParamResponse (window closed on chip, PASE of another commissioner in progress, or unreachable — acked vs. unacked separates "device there, not listening" from "path dead"). `window-closed` as a *diagnosis* only when discovery adds evidence (candidate advertises CM=0, or only the operational record exists). |
| `device-busy` | Two different things. (1) Another PASE in progress: matter.js device ignores the new exchange silently (`session/pase/PaseServer.ts:84-90`); chip unregisters the PBKDFParamRequest handler for the duration (`src/app/server/CommissioningWindowManager.cpp:726-735`) → ack only. Neither sends Busy. chip sends the Busy StatusReport only from the CASE server (`src/protocols/secure_channel/CASEServer.cpp:122`); matter.js defines `sendBusy` (`securechannel/SecureChannelMessenger.ts:186-192`) with no caller under `packages/protocol/src`. chip's initiator would map a PASE Busy to `CHIP_ERROR_BUSY` and notes it is "not commonly seen" (`PASESession.cpp:874-878`). (2) Fail-safe held by someone else: `ArmFailSafeResponse.errorCode = BusyWithOtherAdmin(4)` — chip `GeneralCommissioningCluster.cpp:419-448`, matter.js `node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:82-88`, `:122-129`. | **(2) is unambiguous** → keep `device-busy` = BusyWithOtherAdmin on ArmFailSafe (plus a literal Busy StatusReport if ever seen). **(1) is not detectable** as busy — it is `pase-no-response`. |
| `attestation-untrusted` | Local verdict of our verifier. matter.js types: `DeviceAttestationCheck` (`DeviceAttestationValidator.ts:33-107`): `PaaNotTrusted`, `TrustedAsTestCertificate`, `CertificationTypeTest/Provisional`, `CdSignerUnknown`, `CertificateRevoked`, `CertificateExpired`, `AttestationSignatureInvalid`, `AttestationNonceMismatch`, `VendorIdMismatch`, `DclServiceUnavailable`, `PaaTrustStoreTimeMismatch`, … chip: `AttestationVerificationResult` (`src/credentials/attestation_verifier/DeviceAttestationVerifier.h:31-84`): `kPaaNotFound`, `kDacRevoked`, `kAttestationNonceMismatch`, `kCertificationDeclarationInvalidSignature`, … | **Unambiguous, but one code is too coarse — split by responsibility:** `attestation-test-device` (test PAA / test CD signer / CD type test or provisional → user: allow uncertified); `attestation-untrusted` (PAA unknown, CD signer unknown → user/vendor); `attestation-revoked` (→ device/vendor, **no** "allow anyway" step); `attestation-invalid` (signature, nonce, chain, VID/PID mismatch → device, possibly counterfeit; no bypass step); `attestation-unverifiable` (DCL unreachable, trust-store clock mismatch → environment: internet, host clock). The last one is not the device's fault at all. |
| `network-credentials-rejected` | `networkingStatus` in NetworkConfigResponse / ConnectNetworkResponse, plus `errorValue`; chip keeps both (`CHIPDeviceController.cpp:3616-3625`, `CommissioningDelegate.h:187-191`). | **Unambiguous per value, wrong as one code.** `AuthFailure(7)` → `network-auth-failed` (password / dataset key). `NetworkNotFound(5)` → `network-not-found` (SSID, 2.4 GHz, range — not a credential problem). `UnsupportedSecurity(8)`, `RegulatoryError(6)` → `network-unsupported`. `IpBindFailed(0xb)` → environment (DHCP/SLAAC), not the user. `OtherConnectionFailure(9)`, `UnknownError(0xc)` → `network-connect-failed`, responsibility open, carry `errorValue`. `BoundsExceeded(2)`, `DuplicateNetworkId(4)`, `NetworkIdNotFound(3)`, `OutOfRange(1)` → device/module, i.e. `internal`. Note matter.js continues after a failed scan (`ControllerCommissioningFlow.ts:1757-1773`) — a missing SSID in ScanNetworks is a hint, not the verdict. |
| `operational-unreachable` | Step 18 fails after AddNOC: matter.js `OperativeConnectionFailedError` (`:2136-2144`); chip `failedStage = kFindOperationalForCommissioningComplete` (`CHIPDeviceController.cpp:2415-2421`). | **Unambiguous as a stage, ambiguous as a cause — split by what was observed:** no operational DNS-SD answer (`operational-not-discovered` → mDNS/Thread border router); answer, but Sigma1 unanswered (`operational-no-response` → IPv6 routing); Sigma1 answered with StatusReport NoSharedRoot (matter.js handles exactly this, `ControllerCommissioner.ts:758-763`) → the device has already rolled the fabric back = fail-safe expired, see next row. |
| `fabric-table-full` | NOCResponse `StatusCode = TableFull(5)` to AddNOC — matter.js `:720-723`, device side `node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:175-177`; chip maps it to `CHIP_ERROR_NO_MEMORY` and keeps the enum (`CHIPDeviceController.cpp:1960-1961`, `CommissioningDelegate.h:192-196`). matter.js also raises the same error *before* AddNOC when `commissionedFabrics >= supportedFabrics` (`:788-791`). | **Unambiguous.** Use both signals. Add the sibling `already-on-this-fabric` = `FabricConflict(9)` (matter.js `:716-719`) — a different user step (it is already paired here). |
| `failsafe-expired` | The commissioner never sees an expiry event; it sees its consequences: `CommissioningCompleteResponse.errorCode = NoFailSafe(3)` (chip `GeneralCommissioningCluster.cpp:470`, matter.js `GeneralCommissioningServer.ts:234`); IM status `FAILSAFE_REQUIRED` on a commissioning command (chip `OperationalCredentialsCluster.cpp:341,472,640,760`, `NetworkCommissioningCluster.cpp:159`); CASE StatusReport NoSharedRoot at step 18; or our own cumulative budget running out — matter.js `CommissioningTimeoutError` (`:430-438`). | **Detectable only through these four; say so.** "Gerät/Umgebung" is right; the code should record *which* of the four fired. A local budget overrun is a different code (`commissioning-timeout`) — the device may still be armed. |
| `terms-required` | `errorCode ∈ {RequiredTcNotAccepted 5, TcAcknowledgementsNotReceived 6, TcMinVersionNotMet 7}` on CommissioningComplete / SetTCAcknowledgements (enum above). | **Unambiguous.** (`TermsRequiredError` itself is go-fabric's, not judged here.) |
| `host-no-ipv6` / `host-no-ble` | Local. matter.js folds both into `PairRetransmissionLimitReachedError` with a message (`ControllerCommissioner.ts:453-464`). | Unambiguous locally; nothing to mirror. |
| `internal` | — | Keep. Add beside it a non-user code for **cancel** (matter.js rethrows the abort reason, `:479-486`; chip `CHIP_ERROR_CANCELLED`, `CHIPDeviceController.cpp:2219`) so a user cancel is never `internal`. |

One more matter.js behaviour that matters for the classifier: it turns **every error** StatusReport received during PASE (non-Success, `securechannel/SecureChannelMessenger.ts:247-266`, see §5.1) into `NoResponseTimeoutError` (`ControllerCommissioner.ts:504-510`), which `CommissioningConnection.ts:180-186`, `:238-244` then reports as "unreachable" → `PairRetransmissionLimitReachedError`. So in matter.js "device refused PASE" and "device unreachable" are one error. Classifying from the wire (StatusReport seen vs. nothing seen) is where we are more precise than the reference; if go-fabric mirrored that collapse in its error type, the classifier must read the recorded message, not the error.

### 2.2 Commissionee side (our node is commissioned)

What a commissionee can observe, from both device stacks:

- PASE failed before a session: matter.js `PaseServer.pairingFailed` (`session/pase/PaseServer.ts:39-44`, `:116-118`); chip `OnSessionEstablishmentError` → `HandleFailedAttempt` (`CommissioningWindowManager.cpp:154-163`). Wrong passcode shows as Pake3 `cA` mismatch — matter.js `PaseServer.ts:178-181` → StatusReport InvalidParam (`:213`); chip `HandleMsg3` → InvalidParam (`PASESession.cpp:845`).
- PASE started, never finished: 60 s establishment timer — matter.js `PaseServer.ts:127-131`, chip `CommissioningWindowManager.cpp:200-202`, `:53`.
- Fail-safe ended without commissioning, by one of three causes: timer; `ArmFailSafe(0)` (chip `GeneralCommissioningCluster.cpp:429-435`); PASE session closed by the peer (matter.js `protocol/src/common/FailsafeContext.ts:77-85`; chip expires the fail-safe when the PASE session goes, `CommissioningWindowManager.cpp:628-636`). chip reports all three as the same `kFailSafeTimerExpired` event (`src/app/FailSafeContext.cpp:88`, `:145-152`), matter.js as one "fail-safe ended without commissioning" (`DeviceCommissioner.ts:160-174`). **We must record the cause ourselves — the reference stacks drop it.**
- Both count the attempt and close the window after 20 failures (matter.js `DeviceCommissioner.ts:44`, `:181-198`; chip `CommissioningWindowManager.cpp:44`, `:160-190`).

| Code | Signal | Verdict |
| --- | --- | --- |
| `controller-never-connected` | Window opened and timed out, zero PBKDFParamRequest received. | **Unambiguous** as an observation. Cause (our advertisement vs. the controller's network vs. nobody tried) is not — if the node can see whether its commissionable record was queried, record it. |
| `passcode-attempts` | Pake3 `cA` mismatch (lines above). | **Unambiguous** for wrong passcode. Separate from "PASE started, peer went silent" (60 s timer, or peer StatusReport InvalidParam = the peer cancelled, matter.js sends that on abort, `PaseClient.ts:95-108`): that is `pase-abandoned`, a connectivity/cancel signal, not a wrong code. Add `window-closed-after-failures` when the 20-attempt limit closes the window. |
| `controller-rejected-attestation` | See below. | **Not sound as written.** |
| `controller-never-operational` | AddNOC answered Ok, no Sigma1 for the new fabric before the fail-safe ends. | **Unambiguous** as an observation; split on "no Sigma1 at all" (controller cannot find/reach us: mDNS, IPv6) vs. "Sigma1 arrived, CASE failed" (our defect or a credential problem → `internal`-class). |
| `commissioning-complete-missing` | CASE established on the new fabric, no CommissioningComplete before the fail-safe ends. | **Unambiguous.** Record also a CommissioningComplete that we *refused* (`InvalidAuthentication`: not over CASE, or wrong fabric — matter.js `GeneralCommissioningServer.ts:219-245`), which is a different diagnosis. |

**Is "fail-safe expires after AttestationRequest without CSRRequest" a sound signal for an ecosystem rejecting attestation?**

No — the stage is right, the mechanism and the certainty are wrong.

1. Stage: correct for chip-derived commissioners. Order is AttestationRequest → verification → revocation check → (JCM trust) → CSRRequest (`CommissioningDelegate.h:58-62`), so a rejection lands between the two commands.
2. Mechanism: a chip commissioner that fails before network setup does **not** let the fail-safe run out; it sends `ArmFailSafe(ExpiryLengthSeconds=0)` at once (`CHIPDeviceController.cpp:2164-2167`, `:2271-2278`). matter.js's controller does the same: a failed step calls `#expireFailsafe` (`ControllerCommissioningFlow.ts:477`), which invokes `armFailSafe` with `expiryLengthSeconds: 0` (`:1153`, `:1176-1184`). So the device sees a **disarm**, not an expiry. A timer expiry at this point means the controller went away (crash, radio, user walked off) — that is a connectivity signal.
3. A second, stronger signal exists: a commissioner with an attestation delegate **re-arms the fail-safe to the delegate's timeout right after the failed verification**, to wait for the user's decision (`CHIPDeviceController.cpp:1569-1574`, `:1725-1745`). An ArmFailSafe with a new, longer expiry immediately after AttestationResponse, followed by a disarm, is the "the ecosystem asked the user and the user said no (or never answered)" pattern.
4. Ambiguity that remains even with a disarm: user cancel takes the same path (`:2219-2240`); so does a failed revocation check or DCL lookup on the controller's side; so does any controller-internal error between the two commands. The device cannot tell them apart.

**Proposal:** rename to `controller-stopped-after-attestation`, responsibility "controller — most likely attestation", and carry the sub-signal: `disarmed` (deliberate stop: strong), `disarmed-after-extension` (user prompt pattern: strongest), `session-closed`, `timer-expired` (weak — classify as lost contact instead). The user step "add anyway / allow uncertified in the ecosystem" is offered only for the first two. More generally, on the device side the classifier's primary key should be **(last commissioning command received, how the fail-safe ended)**; the five codes above are the readable names for cells of that matrix.

---

## 3. Secret-bearing fields beyond §D.3

§D.3 already names: passcode, PASE verifier, Wi-Fi password, Thread network key, private keys, session keys, IPKs. To add:

1. **The onboarding payload itself.** A QR string and a manual pairing code *are* the passcode (matterjs-server's parsed form carries `setup_pin_code`, `ws-client/src/models/model.ts:1745-1754`). §D.1 "Eingang" must record only derived fields — never the raw string, never a partial one. Same for a setup-code argument echoed in a log line.
2. **The attempt-bound debug log is the main leak path.** A redaction rule on the structured report does not cover free-text log records. matter.js itself logs the SSID in clear at warn level (`ControllerCommissioningFlow.ts:1759-1771`). The log capture needs field-level redaction at the source (typed attributes), not a regex over text.
3. **Thread operational dataset: more than the network key.** "Dataset nur ohne Schlüssel" must also drop the **PSKc** (it authorises a Thread commissioner) — and for the public version the network name, extended PAN ID, mesh-local prefix and PAN ID. The dataset is passed whole in AddOrUpdateThreadNetwork (`ControllerCommissioningFlow.ts:1990`). Safest: an allow-list (channel, active timestamp) instead of a deny-list. (TLV type numbers come from the Thread specification, not read here.)
4. **AddNOC `IPKValue`** (`ControllerCommissioningFlow.ts:1563`) — covered by "IPKs", but note it sits in an IM invoke *payload*; the message record must never decode invoke request payloads, on either role. The same holds for AddOrUpdateWiFiNetwork `credentials` (`:1793-1794`) and, device side, for OpenCommissioningWindow's PAKE verifier and salt arriving from an administrator.
5. **ICD registration key.** RegisterClient carries a symmetric key (chip keeps it as a commissioning parameter, `CommissioningDelegate.h:783`), with an optional verification key. Never in the report. The ICD counter and check-in node id are not secret but are identifiers (public version: hash).
6. **Attestation challenge.** It is derived from the PASE session keys and is the input of the attestation and NOCSR signatures (matter.js passes it as `attestationChallenge`, `ControllerCommissioningFlow.ts:1382`). Treat as session-key material. Attestation and CSR nonces are not secret.
7. **PASE internals.** PBKDF salt and iteration count are sent in clear and are not secret on their own, but our own SPAKE2+ scalars, `w0`/`w1`/`L`, `Ke` and the confirmation keys must never be logged (`PaseClient.ts:174-185`, `PaseServer.ts:167-175`). The "decoded PASE failure payload" of §D.1 should be the StatusReport only (general code, protocol id, protocol code) — not Pake1–3 bodies.
8. **CASE resumption material.** Resumption id and the resumption shared secret (not read at the pins for line numbers; flagged as a class): the secret never; the id is a linkable identifier → hash in the public version.
9. **Certificates are public but identifying.** DAC/PAI subjects and serial identify the physical unit; NOC/ICAC/RCAC and the root public key identify the fabric (the compressed fabric id derives from it). Full version: fine. Public version: hash subject serials and key ids, keep VID/PID and the PAA subject (that is what the diagnosis needs).
10. **Discovery TXT `RI` (rotating device identifier)** and the BLE service-data equivalent: a tracking identifier by design → public version: drop. Also `DN` (device name, user-chosen).
11. **Third-party data in ScanNetworks results:** neighbours' SSIDs and BSSIDs, Thread networks nearby (name, extended PAN ID, extended address). Public version: counts and the matched entry only.
12. **Network identifiers in attributes:** NetworkCommissioning `Networks[].NetworkID` is the SSID or the extended PAN ID; `LastNetworkID` likewise → treat as SSID.
13. **PDC / network identity** (chip parameters `GetPDCNetworkIdentity`, `GetPDCClientIdentity`, `CommissioningDelegate.h:331-346`): client identity key material — out, should the path ever be recorded.
14. **Environment block:** host name, user/home paths in file names and error strings, interface MACs, BLE adapter address — public version: drop or hash.
15. **OTA:** not part of commissioning; nothing to add unless an OTA step is recorded (then: QueryImage `ImageURI` may embed credentials, and the update token is a capability — both out). matter.js's flow can set a default OTA provider at the end (`ControllerCommissioningFlow.ts:2246`); that write carries only a node id and endpoint.

Prior art for the redaction side: HA redacts selected attributes and server info before its dump (`homeassistant/components/matter/diagnostics.py:19-31`, `:48`); matterjs-server ships a `packages/ws-client/src/logging-redaction.ts` (exists at HEAD; content not read).

---

## 4. Verdicts in one place

| Item | Verdict |
| --- | --- |
| §F matter.js | Correct; add "typed errors and structured attestation findings". |
| §F matterjs-server | Missing from the concept; it has a six-value failure reason with user text. Narrow "hat keiner" to the report + guided steps + both roles. |
| §F chip | Rephrase: chip has `CompletionStatus` (stage + typed sub-status); chip-tool only logs. |
| §F python-matter-server / HA | HA dump confirmed; python-matter-server unread. |
| `passcode-mismatch` detection | Fix: Pake2 `cB` (commissioner), Pake3 `cA` (commissionee). |
| `window-closed`, `device-busy` | Re-cut: `pase-refused`, `pase-no-response`, `device-busy` = BusyWithOtherAdmin only. |
| `attestation-untrusted` | Split in five by responsibility; no bypass step for revoked/invalid. |
| `network-credentials-rejected` | Split by `networkingStatus`; NetworkNotFound and IpBindFailed are not credential faults. |
| `operational-unreachable` | Split by observation; NoSharedRoot → `failsafe-expired`. |
| `failsafe-expired` | Only inferable from four consequences; add `commissioning-timeout`. |
| `fabric-table-full`, `terms-required`, `device-not-found`, host codes | Sound. Add `already-on-this-fabric`, `cancelled`. |
| Device side | Key the classifier on (last command, how the fail-safe ended); record the cause of the fail-safe's end — neither reference keeps it. |
| `controller-rejected-attestation` | Not sound as "fail-safe expires"; chip disarms. Rename, carry sub-signal, offer the bypass step only on a deliberate stop. |
| §D.3 | Add items 1–14 above; the debug-log capture and the raw onboarding payload are the two that would actually leak. |

---

## 5. PR-A verification

2026-12-14, reader: Fable. Branch `feat/pairing-report` at `f6fadefd9`; matter.js `db91886c`, connectedhomeip `6170af84`. Lines of this repository are located by content (another agent was editing).

### 5.1 Reference statements

| Where | Verdict |
| --- | --- |
| `diagreport/doc.go:39-45` | **Correct, one precision.** `{code, breadcrumb}` with the result-code enum is `ControllerCommissioningFlow.ts:180-194` (enum `:180-185`, type `:191-194`; the map itself is `:344`). `ControllerCommissioner.ts:504-510` is the catch that rethrows `ChannelStatusResponseError` as `NoResponseTimeoutError`. Precision: that error is thrown only for a StatusReport whose general or protocol status is not Success (`securechannel/SecureChannelMessenger.ts:247-266`) — write "every **error** StatusReport", here and in the three places below. |
| `diagreport/classify.go:14-15` | **Correct.** `Constants.h:80-83` = NoSharedRoot 0x0001, InvalidParam 0x0002, CloseSession 0x0003, Busy 0x0004. The uncited constants also hold: opcodes `Constants.h:61-73` (0x20, 0x21, 0x23, 0x30, 0x31, 0x33, 0x40); `FAILSAFE_REQUIRED` 0xca (`src/protocols/interaction_model/StatusCodeList.h:75`); GeneralCommissioning 3/4/5/6/7 (`general-commissioning.element.ts:122-126`); NetworkCommissioning 1, 5–9, 0xb, 0xc (`network-commissioning.element.ts:205-216`, no 0xa); NOC TableFull 5, FabricConflict 9 (`operational-credentials.element.ts:179`, `:181`). |
| `diagreport/classify.go:258-259` | **Correct.** The names are the string values of `DeviceAttestationCheck` (`DeviceAttestationValidator.ts:33-107`), and `controller/attestation/check.go` keeps them. See 5.3 for `CertificateIdNotVerified`. |
| `diagreport/report.go:288-290` | **Correct.** matter.js's steps are 0.1, 7.1, 8.1, 8.2, 10.1, 11.1, 15.1, 16.1–16.3, 18.1, 20.1, 98.1, 99.1 (`ControllerCommissioningFlow.ts:567-681`); 2.1, 2.2 and 21.1 are free. |
| `diagreport/report.go:440-441` | **Correct.** `level: "error" \| "warning" \| "info"` (`DeviceAttestationValidator.ts:112`); matter.js's field for the check is `type`, ours `check` — not a reference claim. |
| `controller/commissioner/progress.go:117-122` | **Correct.** `:1803-1806` is the AddOrUpdateWiFiNetwork throw: message = SSID + debug text + scan hint, `addNetworkingStatus` only tested, not carried. Same for ConnectNetwork `:1854-1857`. `CommissioningDelegate.h:179-200` is `CompletionStatus` up to `operationalCertStatus`; the debug-text members follow from `:201` (not needed for the sentence). |
| `notes/parity/by_design.md:151` (row) | **Correct**, with the "error StatusReport" precision. The marker `type CommissioningStepResult = {` occurs once, at `:191`. |
| `notes/parity/by_design.md:1264` (entry) | **Two fixes.** (1) The citation `:240-270` is **verified**: the ten exported error classes sit at `:240`, `:243`, `:246`, `:249`, `:252`, `:255`, `:258`, `:261`, `:264`, `:270` (plus the unexported `RecoverableCommissioningError` `:267`); `CommissioningError.ts:14`, `:19` and `PaseClient.ts:41` hold too. (2) "`getCommissioningStepResult` has no caller outside the class" is too strong — and so is §1.1 of this note: a test subclass calls it (`packages/node/test/node/CommissioningClosedSessionReArmTest.ts:37`). Write "no caller outside the class and a test subclass of it" or "no production caller". (3) "every error StatusReport". |
| `docs/guides/diagnostic-reports.md`, last paragraph | **Correct**, same precision ("every error StatusReport"). "into unreachable" holds: `NoResponseTimeoutError` is logged as "Address … unreachable" and ends as `PairRetransmissionLimitReachedError` (`CommissioningConnection.ts:180-186`, `:238-244`). |

### 5.2 Ecosystem table (`diagreport.EcosystemOf`)

The numbers are right as **vendor ids**; what the trees say about them as *ecosystem fabric* ids differs per row:

| Id | Source | Verdict |
| --- | --- | --- |
| 0xFFF1–0xFFF4 | chip `src/lib/core/CHIPVendorIdentifiers.hpp:48-51` (`TestVendor1..4`) | Correct. |
| 0x1349 Apple | chip `CHIPVendorIdentifiers.hpp:46` (`Apple`); `src/app/zap-templates/zcl/data-model/manufacturers.xml:674` "Apple Inc." | Correct. |
| 0x6006 Google | `CHIPVendorIdentifiers.hpp:47`; `manufacturers.xml:903` "Google LLC" | Correct. |
| 0x110A SmartThings | matter.js `node/src/behavior/system/icd/IcdMultiAdminError.ts:38` (named there as an ecosystem admin vendor); `manufacturers.xml:292` "SmartThings, Inc." | Correct. |
| 0x1217 Amazon | `manufacturers.xml:464` "Amazon Lab126" — the manufacturer id only | **Value correct; the claim "an Alexa fabric carries 0x1217" is not shown by either tree (unverified).** Keep, but mark it so in the comment, or confirm from a real Fabrics read. |
| missing | matter.js `IcdMultiAdminError.ts:37` 0x1384 "Apple Keychain" (`manufacturers.xml:733`), `:39` 0x134B "Open Home Foundation/Home Assistant" (`manufacturers.xml:676` "Nabu Casa, Inc.") | **Add** (additive): Apple's second fabric is 0x1384, and without it an Apple system fabric reads as unknown. |

### 5.3 Classifier against §2.1

No code contradicts §2.1. Confirmed mappings: InvalidParam/any StatusReport to PBKDFParamRequest → `pase-refused`; ack or silence → `pase-no-response`; `window-closed` only with CM=0; `device-busy` = BusyWithOtherAdmin or a literal PASE Busy; the networking-status split; TableFull / `commissioned >= supported` / FabricConflict; the three device-side fail-safe signals → `failsafe-expired`, own budget → `commissioning-timeout`; terms 5/6/7; cancel before everything. Three points:

1. `classifyOperational` (`classify.go:353-358`): a Sigma1 that **was answered** (Sigma2 seen, the handshake failed later, or a StatusReport other than NoSharedRoot) falls through to `operational-not-discovered` with the evidence "No operational CASE answer was observed" — false for that case. §2.1 keys `operational-not-discovered` on "no operational DNS-SD answer". Fix: `sigma.answered` (or any CASE StatusReport other than NoSharedRoot) → `internal` with its own evidence line; `operational-not-discovered` only when no Sigma1 was sent.
2. A Busy StatusReport to Sigma1 is real on chip (`CASEServer.cpp:122`, §2.1 row `device-busy`); `wireSigma` reads it as unanswered → `operational-no-response`. Optional: map it to `device-busy`.
3. `untrustedChecks` holds `CertificateIdNotVerified`: matter.js declares the value (`DeviceAttestationValidator.ts:53`) and never emits it (`:577-578`, a TODO for the DCL lookup), and `controller/attestation` does not emit it either. Its meaning (certificate id not checked against the DCL) is "unverifiable", not "untrusted": move it to `unverifiableChecks` or drop it. No behaviour today.

Not part of PR-A, noticed: `controller/attestation/check.go:6-12` cites `DeviceAttestationValidator.ts:32-93` at the older pin `db021da0`; at `db91886c` the enum is `:33-107`.
