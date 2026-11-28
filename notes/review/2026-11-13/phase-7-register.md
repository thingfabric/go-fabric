# Phase 7 — the dispositions

The commit ids below are those of the branch of this phase's pull request
(`review2/p7`, `26fe6211..ba06d591`); the fix units' commits were cherry-picked
onto it, and only the branch's ids are named. If the pull request merges
squashed, its single commits stay retrievable through the pull request's
reference. Every fix named here is in that pull request, so what a fixed row
says is public as what the code does now. A row that stays open states the
weakness in one neutral line.

Scope (owner decision 268, taken under a token shortage): priorities 1 to 3 of
the phase-7 plan, one pull request — (1) the CI flakes, (2) the CASE
initiator's window before the Success, (3) a delta review of phase 6's fixes,
`git diff 0ed3dbf3 26fe6211` without tests and generated files: reviewer
`d-sec` on `secure/`, `commissioning/`, `groups/`, `store/` and
`client/handshake/`; reviewer `d-acl` on the security servers of
`cluster/core/` and the gate and handshake files of `bridge/`; reviewer
`d-req` on the rest of `bridge/`, `im/`, `endpoint/`, `transport/` and
`node/`. The reviewers read blind (no phase-6 register). One verify judged the
one medium and two reference questions; the lows and notes carry the
reviewer's severity. Fix-diff reads covered the security-path fixes, the
CASE initiator's fix and its rework.

**Convergence is not claimed.** Phase 7 is not the full-cut run 2 the review's
README asks for: two runs, the fixes of run 1 read in their delta. The
full-cut run 2 and the plan's priorities 4 to 6 are the backlog at the end of
this file, caught up in small pull requests of their own.

Not read in this phase: the delta in the `cluster/` application servers,
`controller/`, `client/` beyond `client/handshake/`, `device/`, `examples/`,
`mdns/`, `ble/`, `wifi/` and `script/` (plan §4). Within the read paths, by
the reviewers' own account: the comment-only hunks (their refreshed matter.js
citations were not checked against the pin); `store/storetest/`, the
`secure/spake2` and `secure/sessionparams` fixtures, `internal/sealseam`;
`bridge/im_gate.go` (no delta), `endpoint/` beyond `dispatcher.go` for ACL
questions, `MatterReadFiltered` of the security servers; `node/config.go`,
`node/surface.go`, most of `node/aggregator.go`,
`endpoint/{devicetype_conformance,bridged_info_check}.go`, `endpointtest/`,
`bridge/bridgetest/`, the equivalence of the generated field decoders with
the removed hand decoders. No reviewer ran a guard or the race detector; the
reviewers' probes ran in scratch copies.

Lines in the "claim" column are at `26fe6211`, the commit the reviewers read,
unless the row names another. "unverified" marks a severity or a claim only
the reviewer measured or inferred, which neither the verify nor a fix's
red-then-green test confirmed.

## The findings

| ID | sev | disposition | claim |
| --- | --- | --- | --- |
| R2-P7-sec-01 | low, unverified | open → backlog (decision 270 rev.); documented `4f4bf9e5` (`BD-Matter-ResumptionRecordsPerFabric`), `6843e1eb` (`store/port.go`) | the per-fabric resumption cap of 16 (`store/resumption.go:90-98`, evict `:155-161`) also bounds the records the CASE client writes, since a record carries no role; beyond 16 peers on one fabric a reconnect takes a full handshake |
| R2-P7-sec-02 | low | fixed `8c88f72d` | `groups/decode.go:206-262`: a decode whose candidates were taken before `ForgetFabric` completed against a fresh window; `completeMessage` now checks the fabric under `m.mu` and drops on a change |
| R2-P7-sec-03 | note | fixed `126db996` | `store/fabric.go:166-170`: `AddFabric`'s doc promised a fallback for a missing `matter_metadata` table that the write-lock-first statement (`:186-188`) made dead; the doc names the table as required |
| R2-P7-sec-04 | note, unverified | fixed on `review2/p7c` (decision 279): the first load is paced for group datagrams; a caller's ctx error is not cached | `groups/manager.go:487-516`: while the first load of the group fabrics fails, every group datagram costs one store listing; only an owed reload is paced |
| R2-P7-sec-05 | note | fixed `9fcf8354` | `secure/operational/manager.go:334-341`: `PlaceholderIDTTL`'s reasoning named a PASE stake held for the window; the stake is per exchange, bounded by the adapter's minute (`node/security.go:1375`) |
| R2-P7-sec-06 | note | fixed `20d1d838` | `secure/spake2/spake2.go:603-605`: `GeneratePake1` returned the prover's own X slice, read again at `:681` and `:777`; it returns a copy |
| R2-P7-acl-01 | low | fixed `7e7f25f7` | `cluster/core/access_control_auxiliary.go:63-67`: under an open batch the deferred context of another fabric's request named that request's node in this fabric's `AuxiliaryAccessUpdated`; only a request of the changed fabric is recorded |
| R2-P7-acl-02 | low | fixed `7e7f25f7` | `cluster/core/access_control.go:715-729`: `fabricGone` answered "not gone" when the fabric listing failed; a listing error refuses with FAILURE |
| R2-P7-acl-03 | low | fixed `7e7f25f7`, `bc86dbe9` | `cluster/core/access_control.go:490-510`: `MatterDropFabric` left a fabric's stored Extension when its load had failed; the drop clears it, and keeps the unread record when the clear fails (`bc86dbe9`, from the fix-diff read) |
| R2-P7-acl-04 | note | fixed `8c436ee7` | `cluster/core/access_control.go:789`, `:1039`, `:1157`: a wrong Go type answered FAILURE; it answers INVALID_DATA_TYPE, a non-writable attribute UNSUPPORTED_WRITE |
| R2-P7-acl-05 | note | fixed `607ed085` | `cluster/core/access_control.go:344-347`: a failing settings read logged one warning per index (254); one warning with the count |
| R2-P7-acl-06 | note, unverified | no change: no guess is gained, Pake1 and Pake3 meet the lockout (`bridge/securechannel.go:551`) | `bridge/securechannel.go:958-992`: the PBKDFParamRequest whose expired claim engages the lockout is still answered |
| R2-P7-acl-07 | note | not a finding in the shipped wiring (verify V2); the `Claim` doc sentence written on `review2/p7c` | `bridge/handlers.go:942-984`: the handler does not release a resume claim when `onEstablished` fails; node's callback releases it itself (`node/security.go:1223-1227`), a host's own claiming store would not be told to |
| R2-P7-req-01 | low (medium as reported; low by the verify) | fixed `4245fdef` | `bridge/subscribe.go:2220-2221`, `bridge/chunk_waits.go:252-254`: the priming report's deferred forget deleted the abort channel of the first ongoing report; the forget is a compare-and-delete of its own channel |
| R2-P7-req-02 | low, unverified | fixed on `review2/p7e`: the open attribute data are a list; a held change takes the one on its endpoint, an unattributable one advances once (`phaseUnattributed`) | `bridge/write_hold.go:394-424`: the write-hold phase is one value per table, so concurrent writes of two sessions stamp each other's phase |
| R2-P7-req-03 | low | fixed `83c75408` | `bridge/outbound_reliable.go:102-106`: the secure retransmission slot was keyed without the exchange's role, so one role's message superseded the other's on a shared id; the slot carries the role |
| R2-P7-req-04 | low | fixed `83c75408` | `bridge/ackpump.go:676-680`: a given-up retransmission ended the exchange of the other role on the same id; the tick result carries the role |
| R2-P7-req-05 | low, unverified | fixed on `review2/p7c` (decisions 275, 280, 280a, 281) | `bridge/chunk_waits.go:94`, `:177-183`: the per-fabric chunk-wait share admits one claim beyond the share, and pools every unresolved session under fabric 0 |
| R2-P7-req-06 | low, unverified | fixed on `review2/p7c` (decision 274: `RequeueAbortedEvents`, `RequeueAbortedAttributes`) | `im/subscription/subscription.go:667`, `:698`: an aborted report counts as a failed update for the flush's skip rule |
| R2-P7-req-07 | note | fixed `10c25bd3` (with V3) | `bridge/reply.go:337-343`: a reply was refused at the send while the exchange's earlier message was unacknowledged; the request is now refused on receive |
| R2-P7-req-08 | note, unverified | no change: inferred only, a central that waits for the response is unaffected | `transport/btp/accept.go:155-157`: a C1 write blocks its caller while the subscribe span runs |
| R2-P7-req-09 | note, unverified | no change: owner's intent (one budget for both roles) | `bridge/bdx_responder.go:52-77`: responder-side BDX exchanges count against the session's budget that the node's own initiated ones share |
| R2-P7-req-10 | note | not a finding: every result-producing read path asks `readAuthorized` (`endpoint/dispatcher.go:316`, `:422`; read by the fix unit) | `bridge/subscribe.go:963-972`: `subjectRefusedEveryPath` skips every result once one location was asked |

## Raised by the verify, the CASE initiator read and the fix-diff reads

| ID | sev | disposition | claim |
| --- | --- | --- | --- |
| R2-P7-V3 | parity gap | fixed `10c25bd3` for the exchanges tracked one at a time (IM replies and reports) | `bridge/receive.go:240-257`: a message without the ack of this node's outstanding reliable message was processed and its reply then refused; matter.js refuses it on receive (`MessageExchange.ts:521-525` at `db021da0`, verify V3) — refused on receive now, neither acknowledged nor processed |
| R2-P7-V3-bdx | parity gap | fixed on `review2/p7c` (decisions 276, 277, 283): BDX waits for the ack before its next send | the receive refusal of V3 does not cover BDX exchanges |
| R2-P7-V3-ack | parity gap | fixed on `review2/p7c` (decisions 276–278, 282): mirrored on every exchange incl. session 0; the ack is exchange-scoped | matter.js's "Incorrect ack received" (`MessageExchange.ts:526-533`) is not mirrored: a message whose ack names another counter is not refused |
| R2-P7-case-init | low (medium over TCP) | fixed `0d5d1132`, `04c8057e`, `ab0ecacc`, `4f4bf9e5`; artefacts `073923e5`, `94b45496` — decision 269, `BD-Matter-CASEClient-SessionBeforeSigma3` | `client/handshake/case.go:304`: the initiator registered its session only after the responder's Success, so a responder's first message was delayed over UDP and lost over TCP (matter.js `CaseClient.ts:336-369` has the same order); the session is registered establishing before Sigma3, holds what arrives and is handed out after the Success |
| R2-P7-hs-rework | low–medium | fixed `4f4bf9e5` | at the unit branch (`client/exchange/manager.go:881-917`, `session.go:619-622`): a message dropped at the hold cap of 16 had its counter recorded, so its retransmission was acknowledged and never served; the cap is tested before the decryption, a duplicate is dropped, not held |

## The flakes (wave 0)

| ID | sev | disposition | claim |
| --- | --- | --- | --- |
| R2-P7-fl-cam-1 | flake | closed before: `f2527f32` (in `3fb8649f`, `v0.23.0`); 0 recurrences in 9 race jobs since | `controller/serve_camera_test.go:164`, `service_fabrictest_test.go:305` "expected message missing after 35s": the responder registered a resumed session after Sigma2_Resume and dropped the camera's first request; reproduced 5/5 with the old order and a delay, 0/5 with the fixed order. The 35 s is the invoke's response wait over TCP (`client/exchange/mrp.go:97-102`), not a CASE timeout |
| R2-P7-fl-cam-2 | flake | fixed `f72adf06` (fabrictest only) | `service_fabrictest_test.go:77` "bind: address already in use": a loopback site handed the controller a UDP socket, so New could not rebind when its port was taken for TCP; the site leaves the port pair to `controller.New` |
| R2-P7-fl-cam-3 | flake | closed by P3c-F (`a4964f83`, pin lift b25ed960; decisions 406, 410) | `TestControllerServesTheCameraRequestor`'s one `matter.controller.drop reason="unknown session"` per run (the test passed): the device's shutdown CloseSession for its PASE session at `dev.Restart` (`controller/serve_camera_test.go:163`). The commissioner had ended its PASE half silently after Commission (`controller/commissioner/commissioner.go:393`, `:445-447`); the device's CommissioningComplete clear waited `paseCloseGrace` (100 ms) on the site's `clocktest.Fake` (`fabrictest/site.go:162-166`), which the test never advanced that far, so Stop's farewell (`BD-Matter-Shutdown-CloseSessionKept`) reached a session the controller no longer had — 1 drop in 7 of 7 runs at `c8348b35`, the timer pending at Stop with 100 ms and with 1 ms (P3c diagnosis). P3c-F clears the PASE sessions inside the CommissioningComplete, as matter.js (F-b25ed960-53): 0 drops in 3 of 3 runs after, 1 in each of 2 base runs |
| R2-P7-fl-cli-1 | flake | closed before: `3fb8649f`; the step uses `AdvanceToNext` since `b02e2a6c` | `controller/client/network_test.go:294`: one `Advance(time.Minute)` fired the retry and the replacement exchange's timeout (3 of 400 with the minute step; 0 of 2000 after) |
| R2-P7-fl-cli-2 | flake | fixed `d0be9858` (test only) | `client/exchange` `TestPeerOpenedExchangeOnClosingSessionDeclined`: the test set `peerLost` without closing the session, so its own handler acknowledged (20 of 20 with a wait); no production defect; 0 of 3000 after |
| R2-P7-fl-cli-3 | flake | fixed `7cee1514`, `b02e2a6c`, `7dd3f043` | the fixed minute steps: `clocktest.Fake.AdvanceToNext` added and used at 2 of the 4 sites (the other two arm no timer, measured); `Fake.Resolve` stepped zero after `StepWall` and steps through the helper |
| R2-P7-fl-ci | flake | fixed `c97a4611`, `af647713` | `TestProvenanceRequiredCI`: a pipe into `grep -q` under `pipefail` (`script/release-provenance.sh:48`) lost a context to SIGPIPE (61 of 18 000 on Linux, 0 after); 8 sites rewritten, `TestNoQuietGrepAfterPipeUnderPipefail` holds it |

## Counts

23 review findings (`d-sec` 6, `d-acl` 7, `d-req` 10: no high; one medium,
lowered to low by the verify; 10 lows; 12 notes), 5 rows raised by the
verify, the CASE initiator read and the fix-diff reads, and 6 flakes — 34
rows. Fixed on this branch 20 (sec-02, -03, -05, -06; acl-01 to -05; req-01,
-03, -04, -07; V3; the CASE initiator; its rework; fl-cam-2; fl-cli-2, -3;
fl-ci); closed before 2 (fl-cam-1, fl-cli-1); open → backlog 7 (sec-01,
sec-04, req-02, req-05, req-06, V3-bdx, V3-ack); no change or not a finding 5
(acl-06, acl-07, req-08, req-09, req-10).

## The backlog (plan §7, with this phase's corrections)

Priorities 4 to 6 and the full-cut run 2 stay as the plan states them (owner,
2026-11-19). The items phase 7 adds, corrected against the reports:

- R2-P7-sec-01: a role column on the resumption records (schema migration and
  an exported field on `store.ResumptionRecord`), eviction of responder rows
  only — decision 270 rev.
- R2-P7-sec-04: pace the first load of the group fabrics as an owed reload
  is paced. Missing from the plan's §7.
- R2-P7-req-02, -05 (owner question), -06 (an exported `im/subscription`
  method, owner); R2-P7-V3-bdx; R2-P7-V3-ack.
- R2-P7-acl-07: a doc sentence on `Sigma1ProcessResult.Claim` that a failing
  callback releases (verify V2). Missing from the plan's §7.
- From the fix-diff read, candidates not in the plan's §7: after a
  retransmission is given up the receive rule of V3 no longer applies on that
  exchange; a group message whose decryption straddles a `Reload` of its
  fabric is dropped (stated in the code's comment).
- `notes/parity/matter_behaviour_findings.md:597` states the receive rule of
  V3 as this module's; since `10c25bd3` that holds for IM exchanges, not BDX.
- From fl-ci: whether a past pull request skipped the chip-tool suites
  through the `pipefail` flaw of `chiptool.yml:193` — the fix is `af647713`
  on this branch (the plan names the unit branch's `4fc21473`). `| head -1`
  under `pipefail` stays unguarded at `ci.yml:281` and
  `script/ble-virtual-test.sh:114`, `:135`, `:174`, `:410`, `:411`
  (at `ba06d591`).
- From fl-cli: the plan's acceptance "the helper at all four sites" is met at
  two; the other two sites arm no timer (measured). `transport/tcp/session_traffic_test.go:42`,
  `:110` step a minute in loops, not checked.
- From fl-cam: one unknown-session drop per run of
  `TestControllerServesTheCameraRequestor` remains (the test passes; not
  traced). The hand-over's "mode B, 35 s CASE timeout" is wrong (row
  R2-P7-fl-cam-1). Traced and closed in P3c (row R2-P7-fl-cam-3).

## Backlog round `review2/p7c` (2026-11-19)

Closed: sec-04, acl-07, req-05, req-06, V3-bdx, V3-ack (rows above); the
`client/peer` flake `TestOperationalHostLearned` (two save goroutines could
store an older descriptor last; one save worker per peer); `| head` under
`pipefail` at `script/ble-virtual-test.sh` (five sites, guard
`TestNoHeadAfterPipeUnderPipefail`; `ci.yml:281` runs without `pipefail`);
`transport/tcp/session_traffic_test.go:42`, `:110` checked, no defect. From
fl-ci, measured over 907 pull-request runs of `chiptool.yml`: #115 and #534
skipped the chip-tool suites though code changed (SIGPIPE inferred as the
trigger, not shown in the logs); main's scheduled runs after both were green.
New open row: R2-P7-V3-giveup (`notes/parity/matter_behaviour_findings.md`).
Next: decision 284 (a provider's completed CASE record no longer answers a
Sigma3 after the report's acknowledgement) in its own pull request; req-02,
the `node` race flake `TestPeerPathWithoutTCPRefusesTheSignal` (times out
under `-race` at a9658f58 too, not traced), the citation remnants and the
full-cut run 2 stay in the backlog.

## Backlog round `review2/p7e` (2026-11-19)

Closed: R2-P7-req-02 (row above; tests `TestConcurrentWritesStampTheirOwnAttributeData`,
`TestUnattributedHeldChangeAdvancesOnce`); go-fabric#554
(`PairOptions.CommissionTimeout`) and #555 (`softwareupdate.ProductCheckError`,
`ProductCheckErrors`), the two issues go-fabric-ui's review phase 4 handed
over; the `client/peer` test `TestPeerAddressMonitorVerifyReachability`
("close left the debounce armed", once in `make ci` under `-race`, not
reproduced in 30 isolated and 8 package runs) read the timers after one
`Yield` that may come before `close` ran — inferred from the code, the test
now waits for the stop. Left in the backlog: R2-P7-V3-giveup, the citation remnants, the
full-cut run 2, and the Fable note on `dropHandshakeNotBegun`'s "nothing is
sent".

## Backlog round pin lift b25ed960, wave P3c (2026-11-21)

Closed: R2-P7-V3-giveup (decision 401, `BD-Matter-GiveUp-NextMessageTaken`);
row 902 (`BD-Matter-ReadRequest-EmptyListLeftOut`, phase-6b N6b-cite-5); the
ADR 0028 consequences paragraph (the loopback slot); the `policy.go` part of
N6b-cite-7 (the file no longer exists) and `controller/open.go:28-30`
re-cited at `b25ed960`. Struck: CodeQL 57–59 (no open code-scanning alert,
`gh api`, 2026-11-21, the coordinator's measurement); TM R2.1 rest (fixed
`1b0b693a`, phase-6b register). Moved to P4-D: the peer-loss cutoff
(F-b25ed960-49, decision 405) and the BDX liveness kick (F-b25ed960-50,
N6b-cite-4, decision 407). The DAV alias (N6b-cite-8) stays labelled
db021da0 for the cite sweep.

The other units of the round (integration, 2026-11-21):

- P3c-A: the bridge's peer loss on a give-up of an exchange it opened now
  needs an exchange that heard nothing (F-b25ed960-51, closed, `b324e5ee`);
  `dropHandshakeNotBegun`'s "nothing is sent" corrected — the standalone
  ack follows from the exchange's ack timer — and closed as matching
  (`a423f8fb`, the Fable note of `review2/p7e`). New open row
  F-b25ed960-52 (peer loss on a failed receive), P4-D.
- P3c-B: R2-P6-conc-0306's TCP half fixed (`61e30f40`, phase-6a register).
  SO_RCVBUF (`transport/udp/listener.go`) closed as matching (decision
  402): matter.js sets no receive buffer
  (`packages/nodejs/src/net/NodeJsUdpSocket.ts:41-42`, `:119-126` at
  `b25ed960`; a `recvBufferSize` exists only as a type,
  `packages/react-native/src/net/UdpSocketReactNative.ts:45`),
  connectedhomeip sets none on its UDP sockets
  (`src/inet/UDPEndPointImplSockets.cpp:116-177`, `:267-275`, `:529-567`
  at `6170af84`); TestTMR37's overflow was a test burst, fixed in the test
  (`86099956`); no `udp.Config` option.
- P3c-C (machine job): R2-P5-tmut-18 rest closed — the wide run of the 28
  recorded mutants at `c8348b35` killed none, the recorded reasons stand
  (decision 403; phase-6a and phase-6b registers, N6b-tests-1).
- P3c-D: R2-P6-store-0448 closed by decision 404 (the bound stated beside
  the CHECK, `380f8ddd`; `sqlitestore.go`'s stale range comment,
  `294a26e5`, decision 408); N6b-gen-1 fixed (`4543ea2e`, phase-6b
  register).
- fl-cam and P3c-F: R2-P7-fl-cam-3 above; the PASE session cleared inside
  a CommissioningComplete answered OK (F-b25ed960-53, closed, `a4964f83`;
  decisions 409–411). New open row F-b25ed960-54 (the fail-safe-expiry
  close deferred for every interaction), P4-D (decision 412).

## Close-out C1: the held rows (2026-11-23)

Owner decision 513 (the close-out wizard, 2026-11-23): the rows phase 6
held back are released before the full-cut run 2. Read at go-fabric `f455c5883`,
matter.js `b25ed960`, connectedhomeip `6170af84`; every reference line below
was re-read at those pins (Fable), every go-fabric line at the branch. Rows
that stated a missing input now have it: the measurements are tests and
benchmarks on this branch (`d09a765bf`, `6f7257d09`, `30d15900a`), run on
darwin/arm64. Two rows stay held until their fix merges and go into the
full-cut run 2: N3-rwrace-1 (unit `ctl`) and U-ctr-1 rest (units `hs`,
`facade`).

### Closed by a reference read

| ID | verdict | lines |
| --- | --- | --- |
| R2-P3-rr-ctl-02 | accepted, no code (decision 247): the commissioning race replaces the first attempt in start order that heard nothing, so the replacement can end a genuine device's attempt while it waits out a silent first address; 16 places and the 16 s stagger ceiling (decision 55) unchanged. matter.js bounds neither | `client/discovery/session_kinds.go:121`, `:126`, `:378-397`; matter.js `ParallelPaseDiscovery.ts:102-103` |
| N3-ctl-3 | accepted: a repeated Sigma1 random is refused while pending and for 60 s (256 kept); the residue is the rule's stated cost, one handshake delayed for a sender already on the path. matter.js keeps the random only for the handshake in hand (`CaseServer.ts:407`); chip was not read for it | `client/handshake/server.go:136-137`, `:161-179`, `:388-393`; matter.js `CaseClient.ts:120` |
| N-net-1 (b) | mirrored: the mDNS receive path checks no hop limit, as both references (`BD-Matter-MdnsOnLinkSource`) | `mdns/socket.go:136-152`, `:589`, `:645`; matter.js `NodeJsUdpSocket.ts:225-232`; chip `UDPEndPointImplSockets.cpp:538-553` |
| N-rw3req-3 | mirrored: the unencrypted reception window accepts a forward jump past the window, as both references | `transport/mrp/window.go:133-155`; matter.js `MessageReceptionState.ts:193-218`; chip `PeerMessageCounter.h:283-303` |
| N-bridge2-3, TM R3b.4 | mirrored and bounded: the BDX responder's exchange exists before its first message is judged, as matter.js; at most 30 exchanges per secure session, the least recently active closed (R2-P6-bound-0307, R2-P6-sec-0302) | `bridge/bdx_responder.go:48-55`, `:240-255`; matter.js `BdxProtocol.ts:110`, `:130-137`, `ExchangeManager.ts:62`, `:587-605` |
| TM R3b.2 | nothing found: a group key holder reaches only the groups mapped to a key set holding its key, on that key's fabric; the ACL then needs a Group entry that names the group or lists no subject (`endpoint/dispatcher.go:1863`). The key set is the unit of trust in both references | `groups/decode.go:250-252`, `:283-301`, `:404-409`; `endpoint/dispatcher.go:1849-1880`; matter.js `GroupSession.ts:432-434`; chip `SessionManager.cpp:1139-1144` |
| N4-f3-2 | the replay half fixed (R2-P6-sec-0301); the rest is the exchange slot rule, as matter.js — and narrower since decision 277: a Sigma1 of other bytes reaches the slot rule only if it acknowledges the waiting reply or none waits | `bridge/receive.go:1441-1466`; `bridge/securechannel.go:1994-2008`, `:2024-2027`; matter.js `MessageExchange.ts:514-524`, `:534-547` |
| TM R3.2 | as chip for a node built through `node/`: the network commissioning commands need the fail-safe armed by the accessing fabric. A host that wires the fabric-blind fail-safe port instead gets a gate that names no fabric — taken into the full-cut run 2 (unit `coresec`) | `cluster/core/network_commissioning_wifi.go:1212-1224`; `cluster/core/general_commissioning.go:1678-1684`; `node/root.go:300`; chip `NetworkCommissioningCluster.cpp:155-157`, `:609` |
| TM R3.6 | nothing: the group reception state is kept per operational key, whose salt is the compressed fabric id — per fabric as in matter.js as long as no two fabrics of a node share a compressed id (inferred; the AddNOC conflict rule not re-read); the comment says so | `groups/decode.go:500-530`; `groups/keys.go:31-41`; matter.js `GroupSession.ts:294`, `FabricGroups.ts:207-225` |
| TM R3.3 | nothing: the ICD client quota is per fabric; the Check-In goes to a session's address on that fabric, else the DNS-SD name under that fabric's compressed id, as matter.js | `cluster/core/icd_management.go:1058-1063`, `:1074-1077`; `node/icd.go:213-231`; matter.js `IcdCheckInSender.ts:45-68` |
| TM R3.5 first half | mirrored by both references; recorded at `notes/parity/matter_behaviour_findings.md:609` | `cluster/core/ota_software_update_requestor.go:744-788`; matter.js `OtaSoftwareUpdateRequestorServer.ts:384-391`, `:423-438`; chip `DefaultOTARequestor.cpp:332-334` |
| TM R3.8 rest | nothing found: group state, group keys and persisted subscriptions of a removed fabric go with it (the stored group keys and key map by cascade, the subscription rows deleted explicitly, `bridge/subscription_persistence.go:480`); a binding's kept resolution of a removed fabric is dropped by the binding worker once the peer set no longer holds the address (R2-P6-bound-2104) — the residue is transient, its order against the peer delete inferred, not run | `bridge/bridge.go:2074-2083`; `bridge/subscription_persistence.go:467-487`; `groups/manager.go:770-796`; `store/schema.sql:104-116`, `:134-140`; `binding/resolve.go:583`, `:605-626`; `binding/manager.go:366-367` |

### Closed by a measurement

| ID | measurement | verdict |
| --- | --- | --- |
| U3-ctl-dev-1 second half, U-alloc-1 (device parts), U3-admin-1 (large path set) | `store` `BenchmarkServerSubscriptionSave`, `…LoadFabricQuota`: a request filling the default TCP payload carries at most 5816 concrete paths, stored as a 288 KB row in 1.3 ms; with concrete paths the 10 000-path ceiling (`im/read.go:934`, any path shape, `bridge/subscribe.go:2150`) needs a request larger than a default TCP message carries; paths naming fewer fields were not measured and may reach it | bounded (paths per row, 16 rows per fabric by default, fabrics); the load at start reads every row at once → R2-P7-C1-02 |
| U3-admin-1 (TCP) | `transport/tcp` `TestConnectionAtItsInFlightBound`: at 64 messages in flight (`transport/tcp/conn.go:36`) one goroutine each, ≈4.4 MB per connection; past it the reader waits for a slot and reads nothing more, and every message arrives in order once the slot frees | bounded |
| U3-lan-dev-1 (group decode) | `groups` `BenchmarkDecodeUnopenedDatagram`: a datagram no key opens costs ≈1 µs at a realistic key count and ≈0.29 ms at the maximum (254 fabrics × 19 key sets × 3 keys), linear in the keys, whatever its session id | bounded; the per-call rebuild of the candidates (`groups/decode.go:307`) → full-cut run 2, unit `hs` |
| U3-lan-dev-1 (truncated queries) | `mdns` `TestTruncatedQueryBesideAFullTable`: with the table of held truncated queries full (64 × 64 questions, `mdns/answer.go:83`, `:89`), a legitimate truncated query is answered at once with every record — only the known-answer suppression of its continuation is lost; the table empties after 500 ms | bounded |
| U3-ctl-lan-1 (4) | `secure/spake2` `BenchmarkPBKDF`: 0.26 ms at 1000 iterations, 26 ms at the maximum 100 000 (`secure/spake2/wire.go:484-502`, checked before any derivation, `client/handshake/pase.go:121`); at most 16 attempts of a commissioning race at once | bounded |
| U3-ctl-lan-1 (5) | `client/handshake` `BenchmarkFabricListDestinationLookup`, `node` `BenchmarkCaseResolveSigma1Destination`: ≈280 ns per fabric and key, a miss walks the whole list (70 µs at 254 fabrics on the controller, 283 µs at the node's maximum); the 32-byte compare showed no position dependence on arm64 | bounded; the lookup is linear in the fabric list. The timing of the lookup and of its compare, measured on arm64 only → full-cut run 2, units `chs`, `facade` |
| U3-ctl-lan-1 (3) | read in 6b: the border-router registry bounded at 256 entries and 512 instances | bounded |
| U3-net-1 (images) | `controller/softwareupdate` `TestImagesDownloadVolumeAboveTheBound`, `…RefusedByItsChecks`: nothing past the size bound + 1 reaches the store (`controller/dcl/ota.go:311-318`, `:345-375`), nothing stays after a refused check | bounded; the buffered store's memory → R2-P7-C1-01 |

### Raised by the measurements

| ID | sev | disposition | claim |
| --- | --- | --- | --- |
| R2-P7-C1-01 | low | open → full-cut run 2, unit `dcl` | With a ledger and no streaming store, an image download is held in a growing buffer and cloned into the memory store: a download allocated about four times the size bound (measured at a 4 MiB bound; ≈1 GB at the 256 MiB default by an ad-hoc run, not a test), and a refused checksum has held the whole image (`controller/softwareupdate/images.go:178`, `:1116`). The byte bound holds. matter.js applies no size bound (`DclOtaUpdateService.ts:711-724`). |
| R2-P7-C1-02 | low | open → full-cut run 2, unit `sub` | The persisted subscriptions are loaded and decoded all at once at start (`store/server_subscriptions.go:60-80`, `bridge/subscription_persistence.go:170-186`), and the per-fabric bound loads every fabric's rows on every save (`:336`). Inferred from the measured row size of concrete paths, not run: ≈37 MB at 254 fabrics on UDP, ≈2 GB with TCP on. matter.js loads everything too, with no cap on the number of stored subscriptions or their bytes in the lines read (`SubscriptionStore.ts:50-61`); chip is bounded by construction (`CHIPConfig.h:799`, `:935`, `:965`; `SimpleSubscriptionResumptionStorage.h:75-91`). |

## Close-out C3: the fix pull request of the full-cut run 2 (2026-11-23)

Owner decision 514 (close-out wizard W5): the run did not converge (11
medium confirmed by the Fable verify), so C3 fixes the mediums and every low
that survives a refutation, and run 3 follows as a delta run. Branch
`review2/p7-c3` from `c7531a5c9`; eleven units on disjoint paths (F1 core,
F2 appclim, F3 applight + appinfra, F4 spec + generators, F5a cpeer + cam,
F5b ctl + chs + dcl, F6 facade, F7a bridge + groups, F7b endpoint + im, F8
net + sec + radio, F9 examples + guards) and the follow-ups the decisions
opened (F1b, F3b, F5c, F6b, F7c, F8b, F8c). Per unit an Opus refutation read
every row at the head first (none refuted); each fixed row has a test that
failed before its fix; Fable read the diffs of F1, F1b, F5b, F6, F7a, F8, F8b
and F8c and the reference lines every entry below rests on. The commit ids
are those of the unit branches, merged onto `review2/p7-c3` (merges
`d23e49cfb` F1, `3160b565f` F2, `4941c5702` F5a, `e203e1f49` F8, `09e57c28a`
and `72d379b0f` the A follow-ups, `05d675f6a` F3, `f0d155df4` F4,
`29fe97d65` F6, `1b1f3efbe` F7b, `d8ae192ee` F5b, `8cc43d6d4` F7a,
`a4c462f38` F9, `676dc47c1` F7c, `05b2e8d5f` F6b, `155e3ca92` F3b,
`0cbc7e9a3` F8c, `75ec45c3b` F5c). Severities are the verify's. Not
reopened (decided before): R2-P6-sec-0104, R2-P6-par-0105 (decisions 139,
156), store-0408. The notes of the run are not fixed in C3.

### The rows

| ID | sev | disposition |
| --- | --- | --- |
| R2-C2-store-1001 | medium | fixed `d2a2a8351`: ConnectNetwork's switch-on of InterfaceEnabled is notified, so it is persisted |
| R2-C2-conc-1201 | medium | fixed `2af4bedc5`, `eecc05c4c`: a same-fabric cancel wins over a present in flight, answered SUCCESS (decision 521); a re-present re-checks the bound of eight. Regression R3-conc-3101 fixed (§ Run 3) |
| R2-C2-conc-1002 | low | fixed `8501be40e` |
| R2-C2-err-1003 | low | fixed `69574d9b9` |
| R2-C2-store-1004 | low | fixed `8a788ca8e`; the owed clear is held in memory only |
| R2-C2-conc-1005 | low | fixed `e604fbd02` |
| R2-C2-sec-1006, TM R3.2 | low | fixed as decided (515, 522) `3add1b0e7`, `5b9851c50`, `e1c409d39`: both fabric-blind `IsFailSafeArmed` ports deprecated, removable in v0.28.0, a once-log when the blind port answers the gate; `BD-chip-FailSafeOfTheAccessingFabric`. The gap itself closes with the removal |
| R2-C2-conc-1202 | low | fixed `f695dfca8` |
| R2-C2-store-1203 | low | fixed `94f4b93ae` |
| R2-C2-conc-1205 | low | fixed `33ebadd12`, `5c080466b`; the activation is skipped when the scene left the table during the apply, where matter.js activates without a second lookup — decision 547: `by_design` divergence line (§ Run 3) |
| R2-C2-store-1204 | low | as matter.js, a mirrored gap → findings register |
| R2-C2-conc-1501 | medium | fixed `34d24684f`, `b3caa0c2a`: the commit judges and stores the values staged when it began |
| R2-C2-store-1502 | medium | fixed `e9c078a8d` |
| R2-C2-fsm-1550 | medium | fixed `802d3fe3a`: Stop keeps a drive report as MoveTo and Calibrate do; the departure from chip in `BD-chip-ClosureControl-RulesInServer` |
| R2-P6-err-1560 | low | registered residue (decision 518): the findings row carries the reason a lock cannot close it |
| R2-C2-store-1555 | low | fixed `d2ef44038`. Regression R3-conc-3201 fixed (§ Run 3) |
| R2-C2-wire-1553 | low | fixed: Pump `28ebbc469` (F2); SmokeCoAlarm and Valve `e38ab7bd9`, `a17c7f4e6` (F3, decision 520). Events and ExpressedState still read the raw host values (not a row) |
| R2-C2-conc-1554 | low | fixed `aa9f2c91a` |
| R2-C2-api-1552 | low | fixed `745ec2534` |
| R2-C2-conc-1551 | low | fixed `4110bb86c` |
| R2-C2-fsm-1401 | low | fixed `8241ae731` |
| R2-C2-wire-1454 | low | fixed `7e832b9ce` |
| R2-C2-store-1453 | low | fixed as decided (526) `c40ceaf36`, `6724ef228`: the endpoint keeps an opted-in materialised server across rebuilds; the opt-in interface moves to `contract/` in the REG fix pass (decision 540) |
| R2-C2-err-1602 | low | fixed `6a515d59d` (WebRTC provider, push transport), `06116c31d` (AV streams, zones; decision 534); `BD-chip-PushAvStreamTransport-RulesInServer` |
| R2-P6-conc-1606 (follow-on) | low | fixed `ae05da993` → findings row closed |
| R2-C2-conc-1604 | low | fixed `4fd7708b5` |
| R2-C2-bound-1101 | low | fixed `77a1fe699`, `778bb46cc` (256 key sets, decision 533); an unknown GroupKeySetId stays accepted, as chip; `BD-chip-JointFabricDatastore-RulesInServer` |
| R2-C2-bound-1102 | low | fixed `c338f8a46`, `778bb46cc` (256 endpoints, decision 533) |
| R2-C2-fsm-1402 | low | as matter.js (close-out plan) → `BD-chip-Transition-ReplaceEndsAsCancel`, paragraph |
| R2-C2-wire-1605 | low | as chip's example delegates → `BD-chip-DeviceEnergyManagement-EnergyEvse-RulesInServer`, bullet |
| R2-C2-fsm-1451, -1452, -1458 | note, note, note | as chip → `BD-chip-AmbientContextSensing-RulesInServer`, paragraph |
| R2-C2-fsm-1601 | note | as chip's example delegate → `BD-chip-DeviceEnergyManagement-EnergyEvse-RulesInServer`, bullet |
| R2-C2-fsm-1603 | note | as chip → `BD-chip-PushAvStreamTransport-RulesInServer`, paragraph |
| R2-C2-par-1456 | note | as matter.js → `BD-Matter-ModeBaseRulesInServer`, paragraph |
| R2-P6-par-1360 | low | as matter.js, a mirrored gap; the findings row stays open |
| R2-C2-conc-1302 | low | fixed `38f536cee`, `8cab43437`; dependents (a value naming a sibling stored meanwhile) are not re-judged — not this row |
| R2-C2-api-1351 | low | fixed `c76b3041f` |
| R2-C2-test-2701 | low | fixed `f4d37d52b` (generated tests call `spectest.StateHoldsPatch`) |
| R2-C2-fsm-2506 | low | fixed `8c320e5ef` (template, regenerated) |
| R2-C2-bound-1301 | low | line only (decision 529). The *Ahead* row the decision names is not written: the tree has no cap (`cluster/spec/request_check.go` unchanged), and an *Ahead* row records an implementation — open for the coordinator |
| R2-C2-sec-1303 | low | fixed as decided (525) `4c3727988`, `9ebea724c` → `BD-Matter-SecretRedaction-ShapeMismatchFailsClosed`, *Ahead* row |
| R2-C2-conc-2101 | medium | fixed `7f912436d`, `8f4772b2e` |
| R2-C2-bound-2151 | medium | fixed `f06d95c13` |
| R2-C2-bound-2152 | medium | fixed `3d3eb9b81` (8 targets, decision 519) → `BD-Matter-Controller-HostDiscoveriesBounded`, paragraph |
| R2-C2-api-2201 | medium | fixed `14c78cf45`: one Service per controller, `ErrServiceInUse` |
| R2-C2-bound-2153 | low | fixed `d0a0e176c` → `BD-Matter-Controller-CommissioningRaceBounded`, paragraph. Regression R3-bound-3501 fixed (§ Run 3) |
| R2-C2-conc-2202 | low | fixed `bece8d3f7` |
| R2-C2-sec-1802 | low | fixed `fcf44b25e` |
| R2-C2-store-1801 | low | fixed `2611cf868` |
| R2-C2-bound-1901 | low | fixed `3079725fc`, `db840534a` → `BD-Matter-Controller-CrlDerNodeBudget`, *Ahead* row |
| R2-C2-bound-1902 | low | fixed `f2c61c0cf` → `BD-Matter-Controller-OtaVersionsPerCheckBounded`, *Ahead* row, with the result it changes |
| R2-C2-bound-1903 | low | fixed `704671c50`, `db840534a` → `BD-Matter-Controller-DclCertificatesPerAnswerBounded`, *Ahead* row |
| R2-C2-conc-1904 | low | fixed `edc238f2d` (10 s) |
| R2-C2-conc-1905 | low | fixed `d59348f25` |
| R2-P7-C1-01 | low | (a) in part `66cd7974d`: the buffered download is sized from the record (×5.07 → ×2.07 of the image); (b) and (c) → decision 542, a brief of its own; the `MemoryBlobs` streaming half of (a) is open with it |
| R2-C2-fsm-2302 | low | fixed `d6052a114`; a node deleted between the registry's open and the OTA start is still not forgotten (residue). Regression R3-fsm-3801 fixed (§ Run 3), which also closes the residue |
| R2-C2-conc-2301 | low | fixed `659f16939` |
| R2-C2-store-2350 | low | fixed `f77e14123`, `550cfeb19`: Register returns the store's error, the registration stays in memory, as matter.js |
| R2-C2-wire-2351 | low | fixed `a40a0ffa6` (the default subscription's filter saturates); the sustained re-subscription's own filter (`client/interaction/sustained.go`) wraps the same way — fixed in run 3 (`4f224d9cd`, § Run 3) |
| R2-C2-sec-2352 | low | as matter.js → `BD-Matter-Controller-CommissionableDiscoveryRefreshesCommissioned` |
| R2-C2-conc-2353 | low | fixed `8c274c0bd`, `3df29512e`: Start during Disable is refused, Enable is a no-op, the mark is set after the stop as matter.js |
| R2-C2-store-2401 | medium | fixed `4e4f56bdf`, `36c62ccfd` for a same-batch add. Regression R3-store-3701 fixed; the Replace, earlier-Add and cross-partition forms are R3-store-3702, fixed (§ Run 3). Tests: `TestForgetAndAddFormerPartKeyInOneBatch` (restored by decision 575), `TestForgetLetsANewDeviceTakeAFormerKeyNoEndpointServes`, `TestForgetSparesEveryServedEndpoint` |
| R2-C2-store-2402 | low | fixed `d8dedbfcc` |
| R2-C2-sec-2451 | low | fixed as decided (524) `e1ff62504`, `bb60dbc18`: session events carry their fabric, the retrieved log shows a fabric its own peers only → `BD-chip-DiagLogs-BDX`, paragraph |
| R2-C2-err-2456 | low | fixed `2522468d5` |
| R2-C2-test-2501 | low | fixed `884f82735` |
| R2-C2-test-2502 | low | fixed `046cf1a18`; its class in `Device.FactoryReset` `56dc9f7c3` (decision 532) |
| R2-C2-test-2503 | low | fixed `7046eff40` |
| R2-C2-fsm-0401 | low | fixed `d84739663` |
| R2-C2-conc-0402 | low | fixed `d84739663` |
| R2-C2-fsm-0350 | low | fixed `4f5dacb12`, `9da535654`; guard `TestNoWallClockIntervalsInBridge` |
| R2-C2-par-0353 | low | fixed `87609e5ee`, `8b13cdbf5` → `BD-Matter-ICD-CheckInAddressLastActive` |
| R2-C2-bound-0303 | low | fixed `7a144a78e`, `9da535654` |
| R2-C2-bound-0501 | low | in part `97c058f1c` (the per-save bound reads the bridge's own row keys); the load at start → decision 541, a unit of its own |
| R2-C2-api-0601 | low | fixed `60c8880e9` |
| R2-C2-bound-0301 | low | fixed `9f022633d`; closes the per-call rebuild of U3-lan-dev-1 (group decode), § Close-out C1 above |
| R2-C2-conc-0304 | low | fixed `33133ef1c` |
| R2-C2-bound-0302 | low | carried: the rate limit is a decision (phase-0 register); if taken, it routes through `warnPerDatagram` of R2-C2-bound-0303 |
| R2-C2-err-0452 | low | fixed `31dfd8048` |
| R2-C2-fsm-0451 | low | fixed `31dfd8048` |
| R2-C2-api-0651 | low | fixed `8df3559ee` |
| R2-C2-err-0450 | low | fixed `31dfd8048` (finishes R2-P6-err-0403). Regression R3-conc-3401 fixed (§ Run 3) |
| R2-C2-err-0453 | low | fixed `31dfd8048`, `ef55e7313`, `258d8e643`: `Assemble` refuses an endpoint that serves nothing (decision 528) |
| R2-C2-err-0455 | low | fixed `31dfd8048`, `7ffe0df79`: `ScenesConfig.ListFabrics`, FAILURE on the error, `Fabrics` deprecated (decision 527) |
| R2-C2-par-0454 | low | kept (decision 530), comment and pin test `31dfd8048` → `BD-Matter-Bridge-IdentifyOnEveryBridgedEndpoint` |
| R2-C2-wire-0551 | low | fixed `34f1128af` (fields not a structure), `e28d968a8` (a typed reject, decision 531); a response without CommandFields whose reader refuses `{}` → the REG fix pass (decision 535) |
| R2-C2-wire-0553 | low | fixed `34f1128af` |
| R2-C2-conc-0554 | low | fixed `34f1128af` |
| R2-C2-bound-0555 | low | fixed `dd71bb87e` |
| R2-C2-par-0502 | note | as matter.js → the findings row of R2-P6-bound-0405 (follow-on) closed |
| R2-C2-bound-0403 | note | open: the invoke half of R2-P6-bound-0405 — `bridge/receive_dispatch.go` reads the snapshot of every cluster an invoke names before the access check (cost only; nothing delivered); proposed fix: take the endpoints from `im.DispatchEndpoints`. No C3 unit owned `bridge/` for it |
| R2-C2-fsm-2001 | medium | fixed `532d4a4c6`, `f671b296c`, `0d406808b` (Linux tests run in Docker by the unit, CI runs them) |
| R2-C2-bound-0201 | low | fixed `e9242a8a5`, `f671b296c`. Regression R3-bound-3402 fixed (§ Run 3) |
| R2-C2-err-2002 | low | fixed `532d4a4c6` |
| R2-C2-bound-2003 | low | fixed `4d0d134b8`, `f671b296c`. Regressions R3-bound-3302 and R3-sec-3303 fixed (§ Run 3) |
| R2-C2-fsm-0205 | low | fixed `fea447c1c`, `784b8540f` |
| R2-C2-test-0251 | low | fixed `23e51ebff` |
| R2-C2-err-0252 | low | fixed `dc170dd03` |
| R2-C2-sec-0101 | low | fixed `8fc62b688`, `c9053a807`, `441307837`: a stamped record resumes only under a baseline of its fabric — an unstamped (0) or absent baseline included (decision 517); an unstamped record is still not compared |
| R2-C2-par-0150 | low | fixed `0d0df573a` (is-CA), `0d6578208` (decision 516), `778746a9e`, `dbdf8548c` (decision 523); the extendedKeyUsage refusal → the REG fix pass (decision 539) → `BD-chip-RCAC-RefusalsBothReferencesShare` |
| R2-C2-conc-2602 | low | fixed `12b1c7243` (closes the act-after-take residual of R2-P6-conc-2607 / -2651) |
| R2-C2-conc-2603 | low | fixed `47bd00c22` |
| R2-C2-err-2606 | low | fixed `50d98e112` |
| R2-C2-sec-2601 | low | fixed `62b9ac85b`, `47f628e2f`, `af1b4d7ac` |
| R2-C2-store-2605 | low | fixed `0aca76d5c` |
| R2-C2-err-2651 | low | fixed `d4d7d1b38` |
| R2-C2-err-2652 | low | fixed `22fed9904` |
| R2-C2-sup-2801 | low | fixed `67d5320e1` |
| R2-C2-test-2802 | low | the analyzer half fixed `cab3352b3` (`redundant_annotations`, ratchet 1106); the clustergen half → run 3, below |
| R2-C2-test-2803 | low | fixed `cab3352b3` |

### Carried to run 3, or to a unit of its own

| ID | where | what |
| --- | --- | --- |
| decision 537 | run 3, unit `cam` | A VideoStreamAllocate the port answers with a held stream's id and a disjoint frame-rate range is answered Success and serves MinFrameRate 30 > MaxFrameRate 10 (probe-measured by unit F3b); chip's `UpdateVideoStreamRangeParams` to read — **closed** in run 3 as R3-wire-3601, line only: chip intersects without an emptiness check and answers with the reused id, `by_design` sentences in `BD-chip-CameraAvStreamManagement-RulesInServer` and `BD-matterjs-server-CameraStreamManagement` (§ Run 3) |
| decision 538 | run 3, unit `sec` | `DecodeDER` keeps a key identifier of another length than 20 bytes for every certificate kind; chip's X.509 converter refuses it for every certificate (`CHIPCertFromX509.cpp:213`, `:232` at `6170af84`, Fable); matter.js's DER side needs a Fable note. The stale `ValidateRCAC` comment at `cluster/core/operational_credentials.go:3048-3049` → the REG fix pass — **closed** in run 3 as R3-par-3405, line only: the `by_design` sentence in `BD-chip-RCAC-RefusalsBothReferencesShare` (§ Run 3) |
| decision 541, R2-C2-bound-0501 remainder (with R2-P7-C1-02) | a unit of its own after C3, candidate for run 3 or an issue | the persisted-subscription load at start and at re-establishment streamed with a byte budget, a new optional port across `bridge`, `store` and `im/subscription`, and the value-field decode; the design states its architecture section |
| decision 542, R2-P7-C1-01 (b), (c) | a brief of its own, outside this pull request | Fable reads matter.js's SoftwareUpdateManager (retention, a download slot), then a wizard with the two values; the `MemoryBlobs` streaming question of (a) goes with it |
| R2-C2-test-2802, clustergen half | run 3, or the integration that regenerates `cluster/spec` (F4's paths) | `script/clustergen/gen.go` still writes the "package-level initializer" annotation. Measured by unit F9 on its analyzer: dropping it lowers the redundant annotations by 1 049, surfaces the 52 unreached exports the finding names (the unreached ratchet from 22 to about 74 unless tests or annotations with a true reason are added), takes `reachabilityWhitelistRatchet[generated]` from 1101 to about 0 and the redundant ratchet to 57 — all three ratchets move in one commit. The 57 redundant hand annotations are a question of their own |

### Raised in C3, not decided

Read by the units or by the Fable diff reads; each needs a disposition
(run 3, a row, or nothing):

- R2-C2-conc-1205: matter.js activates a recalled scene after the apply without a second lookup (`ScenesManagementServer.ts:461-462`, `:565-566` at `b25ed960`, Fable); this module skips the activation when the scene left the table during the apply — a `by_design` line if recorded as a divergence. Whether matter.js can reach the interleaving was not measured.
- R2-C2-store-2401: `Batch.Replace` and an endpoint served from an earlier batch still reach the erasure of a served key (Fable diff read of F6, N3, N4; inferred, not run).
- R2-C2-sec-2451: ring details outlive their fabric; a fabric index reused after a wrap within one ring's lifetime would read the old fabric's peers (Fable diff read of F7a, N4); the singleton handler's read-back of the session id (N3, older than C3).
- R2-C2-wire-2351: the sustained re-subscription's `EventMin` wraps at 2^64-1 (`client/interaction/sustained.go`; measured by unit F5b). → fixed in run 3.
- R2-C2-fsm-2302: a node deleted between the registry's open and the OTA start. → R3-fsm-3801, fixed in run 3.
- R2-C2-par-0353: a client whose newest session is TCP, and a client with no session held, get their Check-In elsewhere than in matter.js (Fable diff read of F7a, round 2) — in `BD-Matter-ICD-CheckInAddressLastActive`, older than C3.
- Unit F3: a CMAF `TrackName` of 17 characters passes every check before the port (unverified against chip). → R3-wire-3602: a direct `MatterInvoke` only; on the wire the generated decoder refuses 17 characters with CONSTRAINT_ERROR (probe of run 3, unit `cam`); a `by_design` line.

## Run 3 and its fix pull request (2026-11-23)

**Run 3** read the seven units with a confirmed C3 medium in full, plus the C3
fix diff, at `28255e842` (R3a, R3b and a third pass over appclim, facade and
cpeer; every unit read). Fable's verify confirmed **5 mediums** (R3-bound-3501,
a fix-regression of R2-C2-bound-2153; R3-store-3702, the carried remainder of
R2-C2-store-2401; R3-par-3051; R3-fsm-3301; R3-fsm-3350), **no high**, and
**8 fix-regressions of C3 at low** (R3-conc-3101, -3201, -3401, -bound-3302,
-3402, -sec-3303, -store-3701, -fsm-3801). R3-fsm-3251 was struck (it is
decision 150). Not converged, so decision 544 opened the fix pull request.

**The fix pull request** ran on branch `review2/p7-r3fix` from `3114e60ba`
(main after #586) in units on disjoint paths: G1 core, G2 appclim, G3 client,
G4 controller root + `controller/client` + `controller/camera`, G5 facade,
G6 request path, G7a `ble/bluez`, G7b `ble/esphome` + `thread/otbr`, G8 the
`dcl` move, G9 `controller/commissioner` (#587), and the follow-ups the
decisions opened (G2b, G3b, G3c, G4b, G5b to G5e, G6b, G7b2, G8b, G9b, G9c).
An Opus refutation read every row at the head first, a fix-regression being
only re-located (none refuted); each fixed row has a test that failed before
its fix; Fable read the diffs of G1, G3, G3b, G3c, G4, G5 to G5e, G6, G6b, G7b
and G8b and wrote the fact notes of G1, G2b and G4. Merges onto the branch:
`08c9e7d49` G1, `b7ab2aa7d` G9, `2ab9981a8` G5, `a9523ba5e` G3 (wave R3F-A);
`502e7a5c3` G3, `124189426` G5, `a60dfb7d1` G9, `8bb1c9efd` G2, `10bd28a61`
G4, `4b0623964` G7a, `678be12ff` G7b (R3F-A2/B); `cdc52404a` G3, `1794fb118`
G5, `607c220b6` G2, `67d109091` G4, `694a5ab0b` G9, `17bea4c88` G7b
(R3F-B2); `a2e7b5e0b` G6, `fa1101500` G5 (R3F-C); `831536094` G8,
`bcd620289` G6, `b6236ec07` G5 (R3F-C2). Severities are the verify's. Not
reopened: R3-fsm-3251 (decision 150), the R2-C2-store-1004 residual,
R2-C2-wire-0551's rest (decision 543). The notes of the run are not fixed.

### The rows

| ID | sev | disposition |
| --- | --- | --- |
| R3-par-3051 | medium | fixed `bedf73c67`: the Thread NetworkCommissioning server reports what the fail-safe's expiry, `Refresh` and the re-attach change, as chip reports at the same points; test `TestThreadNetworkCommissioningReportsChangesOutsideACommand`, guard `TestFailSafeParticipantsReportTheirChanges` |
| R3-conc-3101 | low (regression of R2-C2-conc-1201) | fixed `47c24ceae`, `56c6ad7b7` (Fable diff read B1: a refused present inherits a skipped take-down); tests `TestMessagesCancelledPresentLeavesALaterPresent`, `TestMessagesPresentWaitsForATakeDown` (synctest since `23cd22e8e`), `TestMessagesRefusedPresentInheritsTheTakeDown` |
| R3-conc-3102 | low | fixed `47c24ceae`, `56c6ad7b7`; test `TestMessagesRemovedPresentLeavesAReusedIndexPresent` |
| R3-conc-3103 | low | fixed `10eecc5f5`; test `TestOTAProviderDropWithdrawsTheScopeOfAnEndedAttempt` |
| R3-store-3052 | low | fixed `e4a16b88e`, `f80f31887`, the owed save the module's own mechanism (Fable fact note: matter.js strips on `deleting`, best-effort, no owed save — the row's reference cell "in one transaction" does not hold at the pin); tests `TestBindingDropOwesAFailedSave`, `TestBindingWriteSettlesAnOwedSave`; **fix-regression R4-store-4001 fixed** `29d6215ff` (run 4): an owed save is settled by the next write also when that write changes nothing; tests `TestBindingUnchangedWritesSettleAnOwedSave`, `TestBindingIndexReuseAfterTwoFailedDrops` |
| R3-err-3053 | low | fixed `7ffd1c5f2`: FAILURE for a store failure, CONSTRAINT_ERROR for an unknown fabric only (fact note); test `TestSignVIDVerificationRequestStoreFailureIsFailure` |
| R3-store-3151 | low | fixed `2e3a3d1f6`, `d92883796` (status only, as chip: CONSTRAINT_ERROR); test `TestSetDSTOffsetEmptyStoreFailureIsConstraintError` |
| R3-err-3152 | low | fixed `79fe8024e`; test `TestOTARequestor_StartAfterLoadFailureRetries` |
| R2-C2-conc-1205 / R3-conc-3104 | low / note | line only (decision 547): `BD-Matter-Scenes-RecallActivatesHeldScene` |
| R3-conc-3201 | low (regression of R2-C2-store-1555) | fixed `ab06b5053`; test `TestThermostatUIKeypadListenerSetsAgain`; C3's `TestThermostatUIKeypadLockoutSaveAndStoreAreOneStep` green |
| R3-store-3202 | low | fixed `ab06b5053`; test `TestThermostatUIEveryStorePathSavesKeypadLockout` |
| R3-conc-3203 | low | fixed `ddd4df8e3`; test `TestWrittenSensitivityFollowsTheServersState`; the verdict-table guard repaired by a `boolcfg.Server` case `c216b0bb9` |
| R3-conc-3252 | low | fixed `c5ab5ba3b`; tests `TestTemperatureControlCommandsStoreInTheOrderTheSetterHeard`, `TestTemperatureControlWaitingCommandEndsWithItsContext` |
| R3-store-3253 | low | fixed `9de50a81e`, and `revertAtomic` by `a7aca9303` (decision 570); tests `TestClearedActivePresetReachesTheStoreAfterAFailedSave`, `TestRevertedPresetsReachTheStoreAfterAFailedRestore` |
| R3-store-3254 | low | fixed `bed80b059` (key creation serialised per AuthStore) and `3f9c85c76` (`New` refuses an undecryptable stored credential with `ErrConfig`, decision 569) → paragraph in `BD-Matter-DoorLock-CredentialCipher`; tests `TestConcurrentLocksOnOneStoreShareOneCredentialKey`, `TestNewRefusesCredentialsTheLoadedKeyDoesNotOpen`. Fact note: matter.js generates the key once and never test-decrypts (now measured); "every PIN on the lost key is refused" describes the module, not matter.js |
| R3-conc-3207 | note | line only: `by_design` sentence in `BD-Matter-Thermostat-AtomicWritesPerServer` |
| R3-bound-3501 | medium (regression of R2-C2-bound-2153) | fixed `586407670`, `4ceea0c30`, `5509529a7` (decisions 552, 559): the oldest waiting candidate takes a place at once; an ended attempt gives its place up at its cancel while fewer than 16 unwind → `BD-Matter-Controller-CommissioningRaceBounded` and the limits page corrected; tests `TestRace_DeviceFoundBehindAStreamOfCandidatesStartsWithinItsCeiling`, `TestRace_DeviceInABurstStartsWithinItsCeiling`, `TestRace_OverflowWhileReplacedAttemptsHaveNotReturnedIsBounded`; C3's `TestRace_WaitingCandidatesAreBounded` green |
| R3-bound-3551 | low | fixed `62f4661a9` → sentence in `BD-Matter-SuspectProbeWalksAlternates`; test `TestMonitorTakesOnlyUnicastDestinations` |
| R3-bound-3552 | low | fixed `0529372aa` (no kept result, `seen` bounded), `68323f566`, `a2a529ed9`, `3b046227d` (at most 16 preparations, decisions 563, 565), `1f9543917` (the delivery queue bounded, decision 573) → `BD-Matter-Discovery-CommissionableSearchBounded`, three limits rows; tests `TestScanner_ContinuousSearchRetainsBoundedState`, `TestSession_ConcurrentPreparationsAreBounded`, `TestSession_PreparationBacklogEndsWithTheSearch`, `TestDeliveryQueue_BoundDropsTheOldest` |
| R3-api-3553 | low | fixed `cae01b74f` (doc) |
| R3-api-3580 | low | fixed `7e3946e67`, `686a73792` (clamp), `78d59e6cd` (`SubscribeRequest.Retries`, `DefaultSustainRetries` deprecated, decision 562), `d660766ec`, `5eb73faf9`, `28ec45e6c` (merged field by field, `NoMaximumInterval` / `NoJitter`, decision 566) → `BD-Matter-RetryScheduleInRange`; tests `TestRetrySchedule_NeverShrinksBelowItsFirstInterval`, `TestSustainRetries_NeverShrinkBelowTheFirstInterval`, `TestSustainRetriesMergeOverTheDefault`, `TestSustainedRetriesMergeOverTheDefault`; **note-level fix-regression R4-doc-4501 fixed** `4d0941897` (run 4, decision 588): the README's deprecation row of `DefaultSustainRetries`, held by `TestReadmeDeprecatedTable` |
| R2-C2-wire-2351 rest | low | fixed `4f224d9cd` (the sustained site saturates; closes the row with C3's `a40a0ffa6`) → `BD-Matter-Subscription-EventMinSaturates`; test `TestSustainedEventMinAtTheTopOfTheRange` |
| R3-bound-3555 | note | line only, mirrored, no entry: a peer's Thread channel selects a network profile `thread:<channel>` with neither validation nor bound, as matter.js `NetworkProfiles.forPeer` (`packages/protocol/src/peer/NetworkProfile.ts:194-199`, `:220` at `b25ed960`; a truthiness test, so channel 0 gets `thread`). A bound would be a hardening item with its own `by_design` line; not built |
| R3-fsm-3801 | low (regression of R2-C2-fsm-2302) | fixed `da7003c53`: every node the registry templates takes `HooksFor`'s hooks; tests `TestUnavailableNodeTakesItsHooksFromHooksFor`, `TestOTAForgetsADeletedNodeThatFailedToLoad` |
| R3-err-3651 | low | fixed `0c8e3f4cc`, `8f5812fe4` (decision 554, bytes) → `BD-Matter-Controller-CameraStringBytes`; test `TestStringBoundsCountBytes` |
| R3-wire-3601 | low | line only (as chip, the server half; as matterjs-server, the controller half) → `by_design` sentences; closes decision 537 |
| R3-wire-3602 | note | line only → `by_design` sentence (CONSTRAINT_ERROR at decode, from matter.js's schema; chip truncates) |
| R3-wire-3653 | note | line only, mirrored → `by_design` sentence |
| #584 | — | done per role (decisions 551, 561, 571): `node.NewAESGCMSealer`, `node.Reseal`, `node.ErrUnseal`, `node.ErrNoSealer` (`60ac6a3a6`, `f10571d39`); `controller.NewAESGCMSealer`, `controller.ErrUnseal`, `controller.ErrNoSealer`, `controller.ErrScrubIncomplete` (`f8e8ccdf7`, `b53c271c9`), beside the existing `controller.Reseal`; tests `TestFacadeAESGCMSealerIsTheStores`, `TestFacadeResealRotatesTheKey`, `TestFacadeSealedControllerDatabase`, `TestFacadeSealErrorsAreTheStores`; `docs/security.md` names the routes |
| R3-store-3702 | medium (remainder of R2-C2-store-2401) | fixed `93c88ae72`, `059814254`, `f4c1a3dd6`, `7fa2d9600` (every served endpoint held out of the erasure, number kept, decision 560), `52c8ec5b7`, `b5770037f` then `c054d85b4` (567 narrowed by 575: refused only while another endpoint serves the key), `46da4b6bc` (the crash window, decision 568), `2cb6299d5` (decision 576); tests `TestForgetSparesEveryServedEndpoint`, `TestForgetRefusesAPartKeyAnotherEndpointServes`, `TestForgetLetsANewDeviceTakeAFormerKeyNoEndpointServes`, `TestForgetCrashKeepsTheHeldEndpointsNumber`, `TestForgetPendingRecordOfTheOldFormat`, `TestForgetAndAddInOneBatchStartsNew` |
| R3-store-3701 | low (regression of R2-C2-store-2401) | fixed `93c88ae72`; tests `TestForgetBatchKeepsRetiredPartitionRetired`, `TestForgetBatchBeforeStartKeepsTheRetirement` |
| #585 | — | done `19841b924` (decision 550): a withheld `Replace` takes the endpoint off the wire as `Remove` does, the key keeps its number; a failed replacement leaves the served endpoint; test `TestReplaceByAWithheldDeclaration` |
| decision 580 (new row) | low | fixed `62e189f1d`: `Add` / `Replace` of a device whose own key or part key another endpoint serves is refused up front with `ErrDuplicateKey`; before, that reassembly and every later one failed ("two Specs share this StableKey", probe of G5d); test `TestAddOrReplaceRefusesAKeyAnotherEndpointServes`. Decision 582 fixed `efe287077` (G5f): a `Batch` is judged against its end state, the colliding calls held and checked at commit; test `node/batch_end_state_test.go`. Decision 585 fixed `1e8375077` (G5g): the own-key `Add` and the 567 `Forget` also judged at commit, the surface recomputed there, a call after `fn` answers `ErrBatchDone`, `dropWithheld` on a `Remove` of a held `Add`; tests `node/batch_commit_test.go`. Closing commits: `923876711` (a take that gains a served part key during `fn` is refused and undone; `TestBatchRefusesAPartAddedDuringFnThatAnotherEndpointServes`), `de3fb1448` (the takes judged again after a Replace is undone; `TestBatchRefusedReplaceIsPutBackWithoutACollision`), `f66143f1d` (`Batch.Remove` appends under the lock; `TestBatchRemoveRacingTheEndOfFn`), `ffb887c76` (held Forgets before takes, a Forget never refuses for or drops a device the batch added after it; `TestBatchForgetAndAddOfOneKeyIgnoreCallOrder`). Decision 586: an `Add(k)` and a `Forget(k)` of the same key are opposite intents, the later call wins, as built (`TestBatchHeldTakeFollowsLaterCalls/Add_then_Forget`) |
| R3-conc-3750 | low | fixed `8ab0e5b12`; test `TestRefreshIPKOverlapInstallsTheNewerKeySet` |
| R3-conc-3751 | low | fixed `29a143f66`; test `TestBasicWindowRefusedAfterItsInstallKeepsTheAdministratorsAcceptor` |
| R3-conc-3752 | low | fixed `ea8a45020`; test `TestBindingSyncFollowsTheNewestTopology` |
| R3-test-3802 | low | fixed `df04fb21e`, `5a9b50d18`; test `TestStartGivenUpLeavesTheBuildCountOnce` |
| R3-conc-3401 | low (regression of R2-C2-err-0450) | fixed `1ebfa9e65`; test `TestClusterServersLeavesTheSourceSliceAlone`; C3's `TestNilMeasurementServerIsDropped` green |
| R3-bound-3402 | low (regression of R2-C2-bound-0201) | fixed `11a1c2a3c` (option (b), `(*tcp.Conn).NoteSessionsEnded`), `7dacba4b5` (the two stale docs, decision 579); tests `TestLastSessionEndTellsTheConnection`, `TestSentMessagesAfterTheLastSessionEndedEarnNoPlace`; C3's `TestSentMessagesOfANotedConnectionKeepItsPlace` green |
| R3-bound-3451 | low | fixed `2bb786a09`: one ring event per busy claim; test `TestBusyPaseRequestsRecordOneRingEventPerClaim` |
| R3-sec-3403 | low | fixed `f78d3293b`, `e20df13fd`, `d1c3bb3b6` (decision 578, `diagevent.(*Ring).ForgetFabric`, copy-on-write after the Fable diff read); closes the R2-C2-sec-2451 residue; tests `TestRemovedFabricsEventsAreNotServedToItsIndexsNextHolder`, `TestFabricEventsRecordedBeforeTheDeferredCloseLeaveTheRing`, `TestForgetFabricRemovesOnlyThatIndex`, `TestForgetFabricUnderConcurrentRecording` |
| R3-sec-3404 | low | fixed `3bae6da9a`, `6d3553bab`: the Sigma3 step carries the session it established; closes R2-C2-sec-2451's N3; test `TestSigma3EventNamesTheSessionItsStepEstablished` |
| R3-par-3405 | note | line only (decision 538) → sentence in `BD-chip-RCAC-RefusalsBothReferencesShare`; closes decision 538's carried row |
| R3-par-3406 | note | recorded, no finding: `BD-Matter-ICD-CheckInAddressLastActive` unchanged |
| R3-fsm-3301 | medium | fixed `17bb663f7` (decision 555) → paragraph in `BD-Matter-BLEPeripheralOverBlueZ`: the BlueZ peripheral follows its adapter object, application before advertisement; `Adapter1.Powered` not followed (decision 574). **Open, unverified** until a bluetoothd probe measures it: that bluetoothd drops both registrations with the adapter object, and whether it sends `Release` on shutdown or `Powered=false`. Tests `TestPeripheralFollowsTheAdapter` and six more in `peripheral_adapter_linux_test.go`; **fix-regression R4-fsm-4301 fixed** `f96f302af` (run 4, decision 589): a signal naming one manager alone keeps the other half of the restore owed; the bluetoothd trigger stays unverified (decision 574); **second fix-regression R5-fsm-5502 fixed** `baf4248dd` (run 5, decision 639): `appLost` is settled only for the adapter generation the work started under; the bluetoothd trigger stays unverified (decision 574) |
| R3-test-3304 | low | fixed `89425fa6e` (test only); test `TestPeripheralStaleReleaseLeavesTheNewRegistration` |
| R3-err-3305 | note | line only: the BlueZ re-registration is retried without an end and without a trace; an optional logger is open |
| R3-conc-3306 | note | line only: `readvertise` and `followAdapter` hold `advMu` across BlueZ calls; a host call may wait beyond its context for up to one attempt; open |
| R3-fsm-3350 | medium | fixed `1107d514b` (decision 545, ahead of chip) → *Ahead* register row and `BD-Thread-TBRM-ChipLogic`; test `TestRevertTouchesOnlyAnUncommittedActivation` |
| R3-bound-3302 | low (regression of R2-C2-bound-2003) | fixed `fa5333693`, `5eb426a8e`, `0ee010b06` (the sleep ratchet); test `TestSameDeviceAliasesAreDialledOnce` |
| R3-sec-3303 | low (regression of R2-C2-bound-2003) | fixed `fa5333693` → sentence in `BD-Controller-BleOverEsphomeProxies`; tests `TestPlaintextMACDoesNotShadowAKeyedProxy`, `TestDiscoverPrefersTheKeyedEntry` |
| R3-api-3780 | low | fixed `ca0814b74`, `37fd1cc96` (decisions 546, 553, 556, 577, 583): `controller/dcl`'s ledger client, OTA and vendor info moved to the role-neutral `dcl/`, forwarders at the old path, the one-way seam `internal/dclseam`, the ADR 0020 forbidden-import rule in `script/archcheck/layers.json`; tests `TestLayering`, `TestCheckReportsForbiddenImports`, `TestADR0020SiblingRuleIsInTheRules`; **note-level fix-regression R4-doc-4802 fixed** `4d0941897` (run 4, decision 588): the README's row of the 40 `controller/dcl` forwarders; R4-test-4801 fixed `52bee0fd7` (decision 601): the forbidden rule judges transitive non-test dependencies |
| R2-C2-doc-2453 | — | superseded by R3-api-3780 |
| #587 | — | fixed `189a13da5`, `d1b61398f`, `d9da2552d` (decisions 557, 564, 572): a stored fabric label over 32 bytes is cut at load between two characters with a warning through `FabricConfig.Logger` (nil discards); tests `TestStoredFabricLabelOverTheBoundIsCutAtLoad`, `TestStoredFabricLabelCutIsWarnedAndSavedWithTheRotation`, `TestStoredFabricLabelCutWithoutLoggerIsDiscarded` |

### Carried to run 4, or to a row of its own

| ID | where | what |
| --- | --- | --- |
| resume-path read-back (candidate, low, sec; Fable diff read of G6, notes 2-3) | run 4, unit `diff-sec` | On `Sigma2Resume`, `settleHandshake` binds the route through the singleton `CaseAdapter`'s `establishedSession`, read back after `ProcessSigma1`; a Sigma3 or another resume in between makes the resume's source the route of another peer's session id — a misrouted reply address until the next authenticated message rebinds, no key or ACL state moves. `sigma3Step.PeerSessionParams` reads the handler back after the step in the same shape. Pre-existing; fix shape as R3-sec-3404 — **closed** in run 4 by R4-sec-4401 (`87e16afa2`) |
| R3-sec-3403 residue (Fable diff read of G6b, notes 2-3) | run 4 | A close that resolved the fabric before `CloseFabric` and records after the second forget leaves one event with the removed index (same 253-allocation precondition); a host on the bare bridge that calls `EmitFabricRemoved` without the context form, or a registry without `CloseFabric`, gets the first forget only — said in that method's doc |
| R3-fsm-3350 residue (Fable diff read of G7b, notes 1-2) | run 4, unit `radio` | A new activation set while a revert's `clear` runs can end with the flag `true` (fail-open; an activation counter would close it); at a firmware answering DELETE with 405 the flag returns to `true` while the dataset stays, and two comments say nothing is left — **closed** in run 4 by R4-fsm-4303 and R4-doc-4304 (`01abb0c8b`), except a cancelled activation not waited for (decision 603) |
| R3-fsm-3301, R3-err-3305, R3-conc-3306 | a bluetoothd probe (decision 574) | the trigger measurement, then `Powered`, the logger and the lock shape |
| Batch Add undo keeps no reservation tree (Fable final read, note 2) | run 4, unit `facade` | when a concurrent reassembly already served a take the batch then undoes, no reserve is queued, so a later Forget frees the key's number but not its parts' (read from the code, not run) — **closed** in run 4 by R4-store-4702 (`8e79877fc`) |
| `commitPending` final loop re-judges while ranging over `b.pending` (Fable final read, note 3) | run 4, unit `facade` | reachable only with a part mutation racing the commit (read from the code, not run) — **closed** in run 4 by R4-fsm-4701 (`4d1800e94`) |
| `Device.AddPart` of a colliding part on a served device outside a batch (Fable final read, note 6; path B of the G5e diff read) | run 4, unit `facade` | pre-existing, fail-closed: every later reassembly fails with "two Specs share this StableKey" (re-measured at the closing head) — **closed** in run 4 by R4-err-4704 (`ac505219c`, decision 599) |
| R3-store-3703 | run 4, unit `facade` | `servedInErasure` continues after a `reservedTree` read error (note, unchanged) |
| OTA requestor `fabricRemoved` (G1, unverified candidate) | run 4, unit `coresys` | the requestor persists at a fabric's removal only when the active state changed, so a failed persist is not retried by a later drop; not measured — **closed** in run 4 by R4-store-4102 (`110acbfc7`) |
| notes R3-doc-3255, -3280, -3282, -3285, -3452, -3581, -3781, -3782, -3783 | the scripted re-cite of the answered notes (fix plan §5) | Go doc comments outside this pull request's REG paths; not done here |

## Run 4 and its fix pull request (2026-11-23/24)

**Run 4** read at `5326e985e` (M4, main after #588) in two waves, R4a
(coresec, coresys, appclim, radio, diff-sec, each with a second pass) and
R4b (cpeer, cam, facade, diff-rest), and a third pass over coresys and
appclim as a doc and citation read (decision 590). Fable's verify
confirmed **1 medium** (R4-par-4052), **no high**, the **fix-regressions
at low** R4-store-4001 (of R3-store-3052) and R4-fsm-4301 (of R3-fsm-3301;
its conditional medium not confirmed, the bluetoothd trigger unverified),
and the **note-level** fix-regressions R4-doc-4501 and R4-doc-4802 (the
README's deprecation table; decision 588: fixed, not counted against
convergence). Pass 3 gave nine citation rows (R4-doc-4180 to 4184, 4280
to 4283), confirmed by Fable, none above low. R4-doc-4803 was struck. Not
converged, so decision 587 opened the fix pull request.

**The fix pull request** ran on branch `review2/p7-r4fix` from `5326e985e`
in units on disjoint paths: H1 coresec, H2 coresys, H3 appclim, H4
`ble/bluez`, H5 otbr, H6 `wifi/wpasupplicant`, H7 request path, H8
`controller/commissioner`, H9 facade, H10 guards, H11 issue #589, H12
issue #590 item 1, H13 issue #590 item 2, and the follow-ups the decisions
opened (H2b, H2c, H6b, H9b, H12b, H13b). An Opus refutation read every row
at the head first (the Fable-confirmed rows re-located only; none
refuted); each fixed row has a test that failed before its fix; Fable read
the diffs of H1, H2, H2b, H5, H6, H6b, H7, H8, H9, H9b, H11, H12, H13
and H13b and wrote the fact notes of H1 and H11. Merges onto the branch:
`4a4b28771` H1, `328d39818` H7, `21ba99974` H9, `337883cd7` H9 repair
(R4F-A); `d50fc4d60` H9b (R4F-A2); `c967694c7` H12, `a401cd3c6` H12b;
`c8c57c52c` H2, `f314fd783` H3, `30336f21c` H4, `bdfdf3b7c` H5 (R4F-B);
`48af40214` H6, `45204a080` H8, `999ccffb9` H10, `aebbf42fc` H11,
`cfc992aaf` H2b (R4F-C); `ef6b5979e` H13, `097072287` H6b, `23c90b73b` H2c
(R4F-D); `3efb507b3` the reference bridge's `Messages.SetLogger` (decision
635); `e795f4a84` H13b (decisions 632, 633; commits `911115086`,
`45ab3f354`, `549376080`, `7b7d92b4d`). Coordinator commits: `71dcb4300`
the remaining `WebRTCEndReasonEnum` hand constants take the generated
values (decision 636), `a695f5249` the guards after the units. Severities are the verify's. Not reopened: the R2-C2-bound-2153 →
R3-bound-3501 line (holds), the R2-C2-store-1004 residual, R2-P6-sup-1009,
R2-P6-fsm-1018, R4-api-4706 (decision 551's shape). The notes of the run
are not fixed (decision 602).

### The rows

| ID | sev | disposition |
| --- | --- | --- |
| R4-par-4052 | medium | fixed `11462af09`: a fabric removed outside the RemoveFabric command (a host's `RemoveFabric`, `NotifyFabricRemoved`) fires OperationalCredentials' change notification, so the remaining fabrics' subscriptions are reported Fabrics and CommissionedFabrics, as both references (fable-diff-h1); tests `TestFabricRemovalSurfacesNotifyChange`, on the wire `TestFabricRemovalReachesAnotherFabricsSubscription` (`c704a1f82`, `fa56a305e`) |
| R4-store-4001 | low (regression of R3-store-3052) | fixed `29d6215ff` (decision 603), the `MatterWriteChanged` doc `3154dfdc0`; tests `TestBindingUnchangedWritesSettleAnOwedSave`, `TestBindingIndexReuseAfterTwoFailedDrops`; R3-store-3052's `TestBindingWriteSettlesAnOwedSave` green; `CHANGELOG.md` line of R3-store-3052 now holds |
| R4-par-4002 | low | fixed `9b26a2c3c`, `06966a5ae`: the Thread NetworkCommissioning server clears the three Last… attributes at every fail-safe expiry that leaves no network, chip's condition; it reports all three when any held a value, a superset of chip's per-attribute marks (fable-diff-h1 note 3); test `TestThreadExpiryWithNoNetworkLeftClearsLast` |
| R4-par-4051 | low | fixed `84cc67e22` (AccessControl, fact note H1), `b63ad5fe6`, `e98a80cd7` (GroupKeyManagement, decision 614): a fabric's removal that shrinks the fabric-scoped lists advances the DataVersion once and reports what shrank, as matter.js; the last-fabric case is a sentence in `BD-Matter-LastFabricReopenWithoutErase`; tests `TestAccessControlFabricDropReportsWhatShrank`, `TestGroupKeyManagementFabricDropReportsWhatShrank`, the wire test of R4-par-4052 (Acl) |
| R4-store-4102 | low | fixed `110acbfc7`: an OTA requestor drop whose save the store refuses stays owed; tests `TestOTARequestorDropRefusedSaveStaysOwed`, `TestOTARequestorLaterSaveSettlesAnOwedDrop` |
| R4-conc-4101 | low | fixed `d2ea411fa`; test `TestMessagesRepresentWaitsForAVisibleCancel` |
| R4-fsm-4103 | low | fixed `d2ea411fa` (decision 598), `f50764a8a`, `e4c2ca8e3` (off the removal path, decision 624), `9694eba94` (`Messages.SetLogger`, decision 628), `3efb507b3` (the reference bridge wires it, decision 635) → *Ahead* row and `BD-Matter-Messages-RemovedFabricTakenDown`; tests `TestMessagesRemoveFabricTakesItsMessagesDown`, `TestMessagesRemoveFabricHoldsTheIDsUntilTheCancelReturned`, `TestMessagesRemoveFabricDoesNotWaitForThePresenter`, `TestMessagesSetLoggerReceivesTheTakeDownRefusal` |
| R4-store-4151 | low | fixed `297004415`: a TimeSynchronization drop whose store is refused stays owed; tests `TestTimeSyncDropRefusedStoreStaysOwed`, `TestTimeSyncOwedDropSettledByALaterStore` |
| R4-store-4152 | note | fixed `297004415` (decision 603): TrustedTimeSource is reported only after a successful store, as chip → sentence in `BD-chip-TimeSync-StateBeforePersist`; test `TestSetTrustedTimeSourceRefusedStoreReportsNothing` |
| R4-store-4190 (new row, decision 623) | low | fixed `297004415`: a cleared TrustedTimeSource was stored as JSON null and came back after a restart as a zero source of fabric 0; test `TestTimeSyncClearedSourceReloadsAsNone` |
| R4-bound-4153 | low | fixed `c8ddf3d50`: the scene table's pending removals are keyed; test `TestScenesPendingRemovalsAreKeyed` |
| R4-conc-4251 | low | fixed `8bf49a629`; test `TestPresetSinkStoresOnTheReReadState` |
| R4-conc-4252 | low | fixed `010f43169` (alarmbase), `6f4f29f55`, `1aef5d381` (boolcfg); tests `TestModifyEnabledAlarmsStoresInTheOrderTheDelegateHeard`, `TestEnableDisableAlarmStoresInTheOrderTheDelegateHeard`, `TestWaitingAlarmCommandEndsWithItsContext` (both packages); **fix-regression R5-conc-5501 fixed** `632627036` (run 5, decision 640), R5-err-5507 with it `096183ccc` |
| R4-fsm-4301 | low (regression of R3-fsm-3301) | fixed `f96f302af` (decision 589) → paragraph in `BD-Matter-BLEPeripheralOverBlueZ`; tests `TestPeripheralAdvertisingOnlySignalKeepsTheApplicationOwed`, `TestPeripheralGattOnlySignalKeepsTheAdvertisementOwed`, `TestPeripheralAdvertisingOnlySignalDuringTheRetry`; R3-fsm-3301's tests green. **Open, unverified:** the bluetoothd trigger (decision 574); **fix-regression R5-fsm-5502 fixed** `baf4248dd` (run 5, decision 639); the trigger stays unverified (decision 574) |
| R4-fsm-4302 | low | fixed `831496b97`, `ce54b86f7` (Fable diff read B1: a refused activation returns the flag to what it was) → decision 545's *Ahead* row and `BD-Thread-TBRM-ChipLogic` extended; tests `TestRevertTouchesOnlyAnUncommittedActivation` case (d), `TestActivationOfUnknownOutcomeKeepsTheRevertOwed`, `TestRefusedActivationKeepsAnEarlierUncommittedOne`; **fix-regression R5-fsm-5401 (incomplete) fixed** `c95751d51` (run 5, decision 640): the activations are counted one by one |
| R4-fsm-4303 | low | fixed `01abb0c8b` (the activation counter, decision 603); test `TestClearKeepsAnActivationThatOverlapsIt`; a cancelled activation not waited for stays (decision 603) |
| R4-doc-4304 | note | fixed `01abb0c8b` (the two comments) |
| R4-err-4351 | low | fixed `7cdcb1830`, `f910c6545` (a stalled read settled before the next join or at Close), `919192afb` (decision 625: no credential when the `Networks` read fails) → paragraph in `BD-chip-WpaSupplicantDriver`; tests `TestAnAddNetworkNobodyAnsweredIsRemoved`, `TestRefused`, `TestAJoinWithTheNetworksUnreadableSendsNoCredential` |
| R4-sec-4401 | low | fixed `87e16afa2`: the CASE step carries the session and the parameters it took (as R3-sec-3404); tests `TestResumeBindsTheSessionItsSigma1Established`, `TestSigma3StepKeepsTheParamsItTook`, `TestSigma1StepKeepsWhatItTook` |
| R4-sec-4402 | note | closed by `87e16afa2`; test `TestSigma3EstablisherNamesTheStepsSession` |
| R4-par-4403 | low | fixed `872479638` (decision 597): a stored fabric label over the bound is cut and saved once at load, as matter.js `FabricManager`; tests `TestStoredFabricLabelCutIsSavedOnceAtLoad`, `TestStoredFabricLabelCutSaveFailureIsWarned` |
| R4-fsm-4701 | low | fixed `4d1800e94`; test `TestBatchCommitFinalRoundJudgesNothingAgain` |
| R4-store-4702 | low | fixed `8e79877fc`; test `TestBatchAddUndoKeepsItsPartsReserved` |
| R4-api-4703 | low (known, unregistered until now; verify-r4b §4) | fixed `c66cf2a88`, `daf32c777`, `1c324b4c3` (Fable diff read B1: a value that cannot be compared, not only an uncomparable type): no `==` and no map key on a host `Endpoint` in the node; the Replace no-ops judge by `sameInstance`; tests `TestBatchUncomparableEndpoint`, `TestComparableValueJudgesTheValue` |
| R4-api-4753 | note | fixed with R4-api-4703 for the node's sites (`c66cf2a88`, `daf32c777`) and `38894653b` for the bridge's (`reconciled`, `sameNotifier`; decision 618); tests `TestUncomparableRootServerIsServed` (both shapes), `TestSameNotifierJudgesTheValue`, `TestReconciledLeavesOutAValueThatCannotBeCompared` |
| R4-err-4704 | low | fixed `ac505219c`, `e9f5b42b6` (decision 599); test `TestAddPartCollidingOnABoundDeviceIsRefused` |
| R4-api-4790 (new row, decision 617) | low | fixed `4d8137d17`: a tree that holds one key twice is refused with `ErrDuplicateKey` at Add, Replace, Batch.Add, AddPart and the late judgement, as matter.js refuses an inserted tree whose endpoints claim one number (`Parts.ts:195-203`); tests `TestTreeHoldingOneKeyTwiceIsRefused`, `TestBatchTakeGrowingOneKeyTwiceIsUndone` |
| R4-err-4751 | low | fixed `d7383d32a`, `01075d7d0` (decision 600), `7cff36db9`, `d8abfd714` (the exempt slot of `internal/serialqueue`, decision 615); the run-time rollback in `cluster/core` (4751b) `a76b7abf8` (decisions 616, 622); tests `TestOwedFabricRemovalAckedAfterTheQueuedHookRan`, `TestOwedFabricRemovalSurvivesAFullCallbackQueue`, `TestQueueExemptCallbacksAreNeverDropped`, `TestRunTimeRollbackAckedAfterTheQueuedHookRan`, `TestRunTimeRollbackSurvivesAFullCallbackQueue`; note-level fix-regression R5-doc-5207 (the `OnFabricRemoved` sentence) fixed `142fd9c2f` (run 5, decision 640; not counted, as 588) |
| R4-test-4801 | low | fixed `52bee0fd7` (decision 601); tests `TestCheckReportsTransitiveForbidden`, `TestLayering` |
| R4-doc-4501, R4-doc-4802 | note (fix-regressions of R3-api-3580, R3-api-3780) | fixed `4d0941897`, `d54687709`, `b475bf02b` (decisions 588, 596): the README table completed — also the three C3 deprecations `IsFailSafeArmed` (Wi-Fi, Thread) and `ScenesConfig.Fabrics` — and held by `TestReadmeDeprecatedTable` both ways; not counted against convergence |
| R4-doc-4601 | note | line only, re-cited `57bc099c2` (`cameraCommands.ts:304`, check `:309-311`, verify-r4b §3) |
| R4-doc-4180 to 4184, R4-doc-4280 to 4282 | low | line only, re-cited `57bc099c2` with the ranges Fable measured (verify-r4-pass3.md); R4-doc-4184's field doc now names `BD-Matter-BridgedDevice-ConfigurationVersionAlwaysServed`, the divergence it described as a mirror; R4-doc-4282's Interconnect rule follows chip, no `by_design` line |
| R4-doc-4283 | note | line only, re-cited `57bc099c2`; the unsourced quotation removed |
| R4-doc-4803 | — | struck (the citation holds) |
| #589 | — | fixed `91c9bacc8`, `d5f18171b`, `e363a9adc`, `fa56a305e` (decisions 591-595, 604, 626, 627): a same-key Replace (or Remove and Add in one batch) renews every cluster's DataVersion and reports every readable attribute but the changes-omitted ones; key-scoped state stays with the key → `BD-Matter-Bridge-ReplaceKeepsKeyScopedState`; new `endpoint.Spec.Instance`, `(*Endpoint).SameInstance`; tests `TestReplaceAnnouncesTheNewInstance`, `TestRemoveAndAddOfOneKeyInOneBatchAnnounces`, `TestInvokeInFlightAtTheSwapCompletesOnTheOldInstance`, `TestReplaceKeepsTheControllerWrittenLabel`, `TestNewInstanceRenewsTheTrackers`, the negative controls `TestSameInstanceReplaceAnnouncesNothing`, `TestUnrelatedReassemblyKeepsDataVersions`, `TestRefusedReplaceAnnouncesNothing`; **fix-regression R5-conc-5107 fixed** `034e783be` (run 5, decision 640): a key-held write through a superseded instance advances the served instance's DataVersion; guard `TestKeyStateFieldsAreClassified` |
| #590 item 1 | — | fixed `3a1746f04` (decisions 606-609), `3f4868212`, `6c01dfed6`, `349e8ab8a` (619-621, 610): `ProviderConfig.MaxSessions` / `MaxSessionsPerFabric`, also as `wpdef.Declare` fields; the reference daemon declares 5 and keeps no count → paragraph in `BD-chip-WebRtcTransportProvider-RulesInServer`, the *Ahead* row's source cell; tests `cluster/camera/provider_cap_test.go`, `TestProviderSessionBoundsThroughTheFacade`, `TestCameraSimWebRTCSessionBound` |
| #590 item 2 | — | fixed `8da0a37be`, `8a3e46a7a`, `634537416`, `004f19936` (decisions 605, 611-613, 630, 631, 634); the predicate under the provider's serialisation and the generated end reason are H13b's (`e795f4a84`, decisions 632, 633; `71dcb4300`, decision 636) → *Ahead* row and `BD-Matter-Camera-LostRequestorEndsSessions`, camera guide; tests `secure/operational/peer_gone_test.go`, `cluster/camera/provider_gone_test.go`, `node/camera_peergone_internal_test.go`; **fix-regression R5-conc-5301 fixed** (run 5, decisions 640, 650): PeerGone's wait for the provider's serialisation ends with its ctx (`opLock.LockContext`); the node's gone predicate reads the session table first and then the stop flag, so no WebRTC session of a lost requestor ends because Stop closed the node's sessions; the stop flag is a lock-free atomic, so the predicate adds no lock edge under the provider's serialisation — Stop no longer waits behind a held port call (`2faeaa14b`, `c26bcbd0a`, `e1adcf363`, `7f248ecc5`, `e033b15ef`) |

### Carried to run 5

| ID | where | what |
| --- | --- | --- |
| the run's notes (decision 602) | C5 | R4-doc-4003, R4-conc-4053, -4054, R4-err-4055, R4-conc-4056, R4-err-4104, R4-store-4154, R4-conc-4155, -4156, R4-api-4157, R4-test-4158, R4-store-4201, R4-doc-4202, R4-fsm-4253, R4-fsm-4305, R4-conc-4306, R4-conc-4352, R4-bound-4353, R4-fsm-4354, R4-err-4355, R4-doc-4404, R4-doc-4502, R4-test-4503, R4-fsm-4551, R4-conc-4552, R4-doc-4553, R4-doc-4705, R4-api-4752, R4-doc-4754, the pass-3 notes R4-doc-4185 to 4189 and 4284 to 4288, and the known notes `rows-r4.tsv` lists again (R2-C2-, R3- rows, R3-store-3703 among them): each closed as accepted or one follow-up issue per package |
| R3-sec-3403 residue (above, run 3) | C5 | a note; not fixed in run 4 |
| R3-fsm-3301, R3-err-3305, R3-conc-3306, R4-fsm-4301's trigger | the bluetoothd probe (decision 574) | as above |
| notes R3-doc-3255 and the eight others (above, run 3) | C5 | the scripted re-cite of the answered notes is still not done |
| `CaseAdapter` read-backs (candidate, low, sec, unverified; fix-h7, fable-diff-h7 N2-N4) | run 5, `diff-sec` | the resume arm's `r.PeerSessionID()` and Sigma3's `r.SessionKeys()` / `r.PeerSessionID()` are read from the shared responder after its step; `takeResumeInstall` takes the installed id from a single slot; `stepPeer` follows the adapter's order, not the responder's; singleton handler only — **closed** in run 5 by R5-sec-5101 to R5-sec-5103 (`feb44f5a9`, `0b31b3c2a`, `4b824917b`, `3c49c54f3`, `4ca6ce502`), except `stepPeer` (R5-conc-5104, carried to C5) |
| R4-par-4051 residues (fable-diff-h1 note 1, fix-h1, fable-diff-h2 N2) | run 5 | a fabric whose only Acl rows came through `NotifyLocalEntryInstalled` is unmarked and its removal not reported; `listRead` marks outside `writeMu` (a stale mark over-reports once); `removeGroupKeyMapping` keeps a stale GroupKeyMap mark (over-report once) |
| R4-err-4751b residue (fable-diff-h2b N1) | run 5 | the deferred ack selects by kind and fabric index, so a second rollback of the same kind on the same index in the window can be acknowledged with the first (lost only if the process ends in between; narrower than before) |
| #589 notes (fable-diff-h11 notes 1, 3, 7; r2 item 4) | run 5, `diff-sec` | an instance adopted on the live state before the assembly succeeded (over-renewal only); the announce's read depends on the caller's context; the report path's access control not re-read; why `Node.RemoveFabric` can return before its change is marked within one quiet `Step` |
| #590 notes (fable-diff-h12 S4, S6; fix-h13 left out) | run 5 | the shared End queue lets one fabric's slow node change another over-bound fabric's refusal form; a queued End can go out after the server is unmounted; no wire-level test through `closeLostPeer` or a real client TCP session; TC-WEBRTCP-2.12 / 2.16 in `chiptool.yml` before the pull request (decision 610) |
| fable-diff-h9b N3, N4 | run 5 | no test of the late-duplicate undo of a `Replace`; a tree with two key-less parts is refused with `ErrDuplicateKey` and an empty key in the message |
| releaseNotStated (fix-h10) | owners of the files | `Deprecated:` paragraphs without a release: `cluster/core.GeneralCommissioning.AutoArmOnPaseEstablished`, `groups.NoKeyError`, `im.EventLog.SetCounterPersistence` |
| stale `Datasource.ts` cites at `db021da0` (fix-h11 left out) | the scripted re-cite | `endpoint/dispatcher.go:55`, `:719`, `:732`, `endpoint/dataversion_every_cluster_test.go:18`, `endpoint/types.go:724`, `contract/dataversion.go:52`, `cluster/core/binding.go` (`Datasource.ts:1446-1457`, fable-diff-h2 N6) — no Fable line at `b25ed960` for them yet |

## Run 5 and its fix pull request (2026-11-24)

**Run 5** read the run-4 fix pull request at `25a78a453` (M5, main after
#591). Fable's verify (`r5/verify-r5.md`) confirmed **1 medium**
(R5-sec-5101), **no high**, the **fix-regressions at low** R5-fsm-5502 (of
R4-fsm-4301 — the **second** regression of the R3-fsm-3301 line, decision
639), R5-conc-5501 (of R4-conc-4252), R5-conc-5107 (of #589), R5-conc-5301
(of #590 item 2) and R5-fsm-5401 (of R4-fsm-4302, incomplete), and the
**note-level** fix-regression R5-doc-5207 (of R4-err-4751; decision 588:
fixed, not counted against convergence). Not converged; decisions 638 to
651 opened the fix pull request and set the release gate without a run 6
(decision 641).

**The fix pull request** ran on branch `review2/p7-r5fix` from `25a78a453`
in units on disjoint paths (`r5/fix-plan.md` §2): H1 sigma, H2 `ble/bluez`,
H3 boolcfg, H4 camera, H5 otbr, H6 endpoint, H7 the certification families
(decision 642), H8 tests, and the follow-ups H1b (R5-sec-5101 N1, N2 of
`fable-diff-h1`), H2b (refuted as posed, nothing changed) and the two
repairs of H4 (`fable-diff-h4`, `fable-diff-h4-r2`; the second as H4c under
decision 650). A refutation read every unit's rows at the head first
(`refute-h*.md`, the Fable-confirmed rows re-located only); each fixed row
has a test that failed before its fix, except where the row says otherwise;
Fable read the diffs of H1, H1b, H4 (three times), H5 and H6. Merges onto
the branch: `b69a77954` H1, `73030bc91` H2, `417550a9c` H6, `7b32ea7c4` H7
steps 1-2 (R5F-A); `4f24a8c23` H7 step 3 (R5F-C); `fd27b0dbd` H1b,
`9f1df025d` H3, `68590edaa` H5, `3f54c32b4` H8, `170211e44` H4 with its two
repairs (R5F-B). Coordinator commits: `fe8c4e289`, `8334e5b1c` (the coverage
guard's checkout skip in `environmentSkips`, decision 644), `e033b15ef` (the
stop-window test sets the stop flag too, `fable-diff-h4c` note 1),
`0a1eb38cb` (the harness image with the WebRTC TH, `chip-image.yml` run
45354504887, decisions 644, 647). Severities are the verify's. The notes of
the run are not fixed except where a unit carried them (decision 640 and
`fix-plan.md` §2).

### The rows

| ID | sev | disposition |
| --- | --- | --- |
| R5-sec-5101 | medium | fixed `feb44f5a9`, `4b824917b` (decisions 638, 643): a CASE session is installed from the value the handshake step that established it returns (`sigma.Established`, built under the responder's lock; `bridge.CaseAdapter.SetOnEstablished`), nothing read back off the responder; follow-up N1, N2 `3c49c54f3`, `4ca6ce502`: a Sigma3 step that built no value fails instead of reporting session 0. `CaseSessionEstablished`, `SetOnSessionEstablished` and `SnapshotResponder` deprecated, kept working (Removable in `v0.28.0`). → parity paragraph in `BD-Matter-CASE-RemovedFabricRefusedAtCompletion` (`CaseServer.ts:177-190`, `:314-327` at `b25ed960`, fable-diff-h1 §2); `CHANGELOG.md` Security line naming the reach (decision 646). Tests `TestCaseEstablishedIsTheStepsOwnSession`, `TestSigma3WithoutStepValueIsNoEstablishment`, `secure/sigma:TestProcessSigma3EstablishedReturnsTheStepsSession`, the node guard `node/security_established_r5_internal_test.go`; seen red by the unit's probe on an export of M5 |
| R5-sec-5102 | low | fixed `feb44f5a9` by construction: the resume arm and the deprecated callback take keys and peer session id from the value; test `TestCaseSessionEstablishedFedFromTheValue`; not reproducible deterministically at M5 (fix-h1) |
| R5-sec-5103 | low | fixed `0b31b3c2a`: the installed id travels in the step (`caseStepTaken.resumeInstalled`), the adapter's slot is gone; test `TestResumeAwaitsItsOwnInstalledSession` |
| R5-conc-5104 | note | not closed by the value hand-over (`stepPeer` untouched) → C5 |
| R5-fsm-5502 | low (regression of R4-fsm-4301; conditional medium, trigger unverified) | fixed `baf4248dd` (decision 639): `appLost` settled only for the adapter generation the work started under → paragraph in `BD-Matter-BLEPeripheralOverBlueZ`; test `TestPeripheralGattSignalDuringRegisterApplication` (red at M5 in `golang:1.27.4`); R4-fsm-4301's tests green; `CHANGELOG.md`'s R4-fsm-4301 line now holds. The bluetoothd trigger stays unverified (decision 574). H2b: the clear in `RegisterService` cannot drop a signal's flag (refuted as posed); the side window it found is decision 651's C5 issue |
| R5-conc-5501 | low (regression of R4-conc-4252) | fixed `632627036` (decision 640): a device-side setter the Delegate calls during a command publishes after the command released `cmd`; test `TestDelegateSetterListenerCommandCompletes` (four setters) |
| R5-err-5507 | note | fixed `096183ccc` (rides in H3): SuppressAlarm outside AlarmsSupported answers CONSTRAINT_ERROR before the command lock; test `TestSuppressAlarmOutsideSupportedAnswersWhileACommandRuns` |
| R5-conc-5107 | low (regression of #589) | fixed `034e783be` (decision 640): a key-held write through a superseded instance advances the served instance's DataVersion (`keyState.served`, `holdsCluster`); tests `TestLateWriteOnSupersededInstanceAdvancesServedVersion`, standing guard `TestKeyStateFieldsAreClassified` |
| R5-conc-5301 | low (regression of #590 item 2) | fixed `2faeaa14b`, `c26bcbd0a`, `e1adcf363`, `7f248ecc5`, `e033b15ef` (decisions 640, 650): PeerGone's wait ends with its ctx; the gone predicate reads the session table first, then a lock-free stop flag and the node's life, so no WebRTC session of a lost requestor ends because Stop closed the node's sessions, and the predicate adds no lock edge under the provider's serialisation; tests `TestCameraStopEndsThePeerGoneWait`, `TestCameraPeerLossAfterStopBeganEndsNothing`, `TestCameraPeerLossInStopsWindowEndsNothing`, `TestCameraPeerLossStopBetweenTheReadsEndsNothing`, `TestCameraPeerGoneTakesNoKeeperLock`, `cluster/camera:TestProviderPeerGoneWaitEndsWithItsContext` |
| R5-fsm-5401 | low (regression of R4-fsm-4302, incomplete) | fixed `c95751d51` (decision 640): activations counted one by one (`pending`) → decision 545's *Ahead* row and `BD-Thread-TBRM-ChipLogic` (`ThreadBorderRouterManagementCluster.cpp:232-235` at `6170af84`, fable-diff-h5); test `TestTwoOverlappingRefusedActivationsLeaveNothingArmed` |
| R5-doc-5207 | note (regression of R4-err-4751, doc only) | fixed `142fd9c2f` (decision 640): `node/observers.go`'s sentence matches the queue that never drops; not counted (as 588) |
| R5-doc-5303 | note | fixed `b9a43e606`: `ProviderPort`'s doc names the node's PeerGone end, `server_gen.go` regenerated |
| R5-test-5551 | note | fixed `8d5df8a19`: the cap test's End reason is the generated value |
| R5-test-5001 | low | fixed `ae5b8dc2b` (test only): the five Acl / GroupKeyMap mark sites held by write, empty write, Groupcast binding and read; tests `TestAccessControlHeldMarkFromReadAndWrite`, `TestGroupKeyManagementHeldMarkFromReadAndWrite`; each r5 mutation red |
| R5-test-5402 | low | fixed `e832c232b` (test only): `TestStoredFabricLabelCutSignerTakeoverSavesOnce` holds the `!saved` guard; the r5 mutation red |
| R5-test-5506 | note | fixed `6a4310d0e`: the reference bridge's camera test takes `uint8(wrdef.WebRTCEndReasonOutOfResources)` |
| R5-err-5403 | note | line only (REG): the premise that an `AddNetwork` answered with an error reply added nothing is labelled unverified in `BD-chip-WpaSupplicantDriver` and in `refused`'s doc (`wifi/wpasupplicant/driver.go`); not performable here (hostap not pinned, not read) |
| R5-642 (decisions 642, 644, 647, 648) | — | measured (`r5/fix-h7.md` §1): the image's TH could not import `matter.webrtc`, so the descriptor generator skipped 12 WEBRTCP cases and AVSM 2.16 / 2.17; SWTCH 2.3 / 2.4 were dropped by this harness's loader (run1 only). Fixed: the coverage guard `TestChipPythonCasesCovered` (`cc6ec81a2`) in `make chipcases-check`, part of `make ci-net` and the `chipdm` job (`a2ba70eea`); the loader takes the lowest-numbered run (`0b8510478`); a third controller with the WebRTC bindings and its own descriptor in the image (`f1f1861cc`, `ada4f842e`), pinned `0a1eb38cb`; the 16 leave the `absent` map (`c1e3cdf2a`). The families fixture run with `update_fixtures`, the golden counts and `docs/certifiability.md` (decision 649) are the coordinator's, after this section; 2.12 runs before the release |
| R5-err-5302 (= R5-api-5503) | low | register row owed (verify-r5 §3), open: `wpdef.Declare.MaxSessions` / `MaxSessionsPerFabric` beside a `HostServer`, or without a `ProviderPort`, are accepted and have no effect — a negative value too — where a kit port beside a `HostServer` is refused (`device/options.go:259-261`, `:290-301`; verify measured `newWith(no port, MaxSessions -1) err = <nil>`); a resource bound that fails open at configuration → C5 |
| R5-store-5205, R5-api-5206 | low | open → one C5 follow-up issue (decision 645): `node/aggregator.go` `refuseLateCollisionsLocked` |
| R5-652 (decision 652) | — | fixed in the sim (`examples/reference-bridge/camera_webrtc.go`, H9 27be241a4 + follow-up ac768cc9e; Fable read `r5/fable-diff-h9.md`, four citations corrected): synthetic SDP answer through the requestor's Answer, stream reference counts, privacy End; TC-AVSM 2.16 / 2.17 pass (chiptool.yml run 45371120681, measured); TC-WEBRTCP 2.22 / 2.23 / 2.33 stay excluded (harness: ICE + media, inferred from the case lines after the Answer, not run) |

### Carried to C5

| ID | where | what |
| --- | --- | --- |
| H9 follow-up (fable-diff-h9 (5)) | `cluster/camera/provider_peer.go:140-144` → § C5: #596 | `Provider.End` takes the session out of CurrentSessions only after the requestor's response; chip removes it independently of the response (`webrtc-provider-manager.cpp:1041`, `:1170-1185` at 6170af84, Fable, one link inferred) — a race for TC-AVSM-2.17 step 13 (passed in run 45371120681); the End doc's chip lines are off too |
| H9 follow-up | `examples/reference-bridge` camera sim → § C5: #596 | SolicitOffer sessions' stream counting (chip `:301`) not mirrored |
| R5-store-5205, R5-api-5206 | one follow-up issue (decision 645) → § C5: #601 | `refuseLateCollisionsLocked` (`node/aggregator.go:1069-1079`, `:1108-1122`, `:1195-1204` at M5); host-observable only; no run 6 reads a change to it |
| BlueZ `svcRegistering` window (fix-h2b "Adjacent window") | one follow-up issue (decision 651) → § C5: #610 | an adapter removal and re-addition both handled between a successful `RegisterApplication` reply and `RegisterService`'s state change (`ble/bluez/peripheral_linux.go:923-927` at `7b32ea7c4`) leave the service registered on no adapter: `adapterChanged` owes the application only for a live service (`:629`, `:643`). Read only; reachability unverified. Closing it touches the gate and the clear at `:927` |
| fable-diff-h1 N3 | C5 (secret hygiene) → § C5: #602 (decision 658) | every accepted resume copies the record's shared secret into `Sigma1ProcessResult.Established` (`secure/sigma/protocol.go:1210`), also when the adapter installs nothing; the copy is not zeroed and does not pass `dropSharedLocked`'s hook (see `BD-chip-HandshakeSecretsOverwritten`) |
| R5-conc-5104 | C5 → § C5: #602 | `stepPeer` is written in the adapter's order, not the responder's, and the resume rollback restores a `stepPeer` another Sigma1 may have written since; effect: the retransmission timing of one reply, clamped. Shape: correct `stepPeer`'s and `mu`'s docs, or take a Sigma3's pacing from `Established.PeerSessionParams` (fix-h1) |
| fable-diff-h1b A, B | C5 → § C5: #602 | the Sigma3 no-value branch's `handshakeFailed()` is not under test (no detach hook in the test); the error's parenthesis names one of its two causes |
| fable-diff-h1 §2, stale cites in `tryResume` | the scripted re-cite → § C5: accepted, the scripted re-cite | `CaseServer.ts` line 182-183 → `:193-194`, line 184 → `:195`, line 165 → `:176`, `:186-191` → `:196-201`, `:171-186` / `:212` → `:177-190` / `:214`, `:217` (at `b25ed960`, Fable's lines) |
| `node/metrics/expvar` `TestRoundTrip` under `-count>1` (fix-h4c) | C5 (test) → § C5: #609 | fails under `go test -count=3` (process-global expvar registration), independent of this pull request — measured there; a `-count=3` race guard over `./node/...` fails on that package |
| R5-fsm-5401 residue (fable-diff-h5 notes 1-3) | C5 → § C5: #612 (notes 1, 2), note 3 accepted | decision 2 of fix-h5 (an activation numbered after a commit began stays pending) has no test; `CommitActiveDataset`'s doc says "after the commit read the border router's state" where `since` is read before the GET ("after the commit began"); an activation landing in that window and attaching keeps `configured` false until the next fail-safe expiry reverts it (inferred, not run) |
| fix-h6 left out, fable-diff-h6 N2, N3 | C5 (probe first) → § C5: N2 accepted, N3 closed | host-side bump sites on an `*Endpoint` kept from a superseded topology (`bridge/receive.go:1037`, `:1064`, `Endpoint.IncreaseConfigurationVersion`): unverified; the invoke path advances the served topology's endpoint (measured by lines, not probed); fix-h6's "`SetNodeLabel`'s bump (`types.go:832`)" is `IncreaseConfigurationVersion`, `SetNodeLabel` is `:909` and advances nothing itself |
| fable-diff-h4c note 4 | C5 (note) → § C5: accepted | a Stop that fails at the bridge leaves the stop flag set and the node not stopped: no lost requestor's sessions end until the next Stop finishes (fail closed; as before with `stopping`) |
| chip Python cases without `ndef` (fix-h7 §1.6, step 2) | the `absent` map (class (c) harness) → § C5: accepted (the `absent` map) | DD 1.5, 3.23, 3.24 and IDM 10.7: the generator re-run fails with `No module named 'ndef'`, so the image descriptor does not file them; they stay `absent` until the image carries the module |
| the run's notes and the confirmed carried rows | C5 → § C5, per row | R5-conc-5002, R5-bound-5006, R5-store-5007, R5-store-5008, R5-par-5109, R5-fsm-5208, R5-conc-5209, R5-doc-5304, R5-test-5305, R5-test-5505; the rows verify-r5 §3-4 found open: R5-par-5003, R5-conc-5004, R5-par-5005, R5-doc-5009, R5-doc-5010, R5-par-5011, R5-test-5105, R5-par-5106, R5-fsm-5108, R5-doc-5151, R5-err-5201, R5-test-5202, R5-err-5203, R5-bound-5204, R5-fsm-5306, R5-bound-5307, R5-fsm-5308, R5-test-5309, R5-doc-5504 (releaseNotStated) |
| run 4's carried rows | C5 → § C5, per row | the list of § Run 4 "Carried to run 5" not closed above stands: decision 602's notes, the R3-sec-3403 residue, the bluetoothd probe (decision 574: R3-fsm-3301, R3-err-3305, R3-conc-3306, R4-fsm-4301's and R5-fsm-5502's trigger), the nine run-3 re-cites, the stale `Datasource.ts` cites |

### C5 (decision 602)

The 148 notes carried to C5 (`c5/inventory.tsv`: the rows of § Run 4
"Carried to run 5", § Run 5 "Carried to C5", the gate-641 items G641-1 to
G641-5, the TC-AVSM-2.17 flake and the C4 compare) were judged at
`d1d1212b9` by three Fable verdicts (`c5/verdict-cluster.md`,
`verdict-stack.md`, `verdict-radio.md`); the owner's decisions 656 to 665
settled their questions, decision 666 takes every other row as the verdicts
state it. Outcome per row in `c5/outcome.tsv`: **97 into 19 issues, 45
accepted, 5 closed, 1 fixed in this pull request** (R4-doc-4404). Line
numbers below are at `d1d1212b9`.

**Issues, one per package**

- `cluster/core` #595 (34): R4-doc-4003, R4-conc-4053, R4-conc-4054 (decision 660), R4-err-4055, R4-conc-4056, R4-err-4104, R4-store-4154, R4-conc-4155, R4-conc-4156, R4-api-4157 (decision 661), R4-test-4158, R4-doc-4185, R4-doc-4186, R4-doc-4187, R4-doc-4188, R4-doc-4189 (`cluster/wire`), R3-store-3001, R3-sup-3002, R3-fsm-3055, R3-conc-3056, R3-doc-3054, R5-conc-5002, R5-store-5007, R5-store-5008, R5-par-5003 = R4-par-4051-residue-1, R5-conc-5004, R5-par-5005, R5-doc-5009, R5-doc-5010, R5-err-5201 = R4-err-4751b-residue, R5-doc-5504 = releaseNotStated
- `cluster/camera` #596 (3): C5-h9-provider-end-order (decisions 654, 663), C5-h9-solicitoffer and the TC-AVSM-2.17 flake (`examples/reference-bridge`, decision 665)
- `cluster/thermo` #597 (3): R4-fsm-4253, R3-doc-3255, R3-doc-3282
- `cluster/lock` #598 (2): R4-store-4201, R4-doc-4202
- `cluster/closure` #599 (2): R3-doc-3280, R4-doc-4284
- `device` #600 (1): R5-err-5302 = R5-api-5503
- `node` #601 (14): R5-store-5205, R5-api-5206, R5-test-5202, R5-err-5203, R3-store-3703, R4-api-4752, R4-doc-4754 (decision 656), R4-api-4706 (decision 657), R5-doc-5304, R5-test-5309 = C5-590-closeLostPeer-test, R4-doc-4705, R3-doc-3782, R3-doc-3783
- `bridge` #602 (9): R5-par-5106 = C5-589-n3, R5-par-5109, fable-diff-h1 N3 = G641-1 (decision 658), R5-test-5105, fable-diff-h1b A, B, R5-conc-5104, the C4 compare (decision 664: finish the run at `28255e842` (still running at C5), repeat it at the release head, a `bridge` test or a recorded reason for every bridge-blind mutant)
- `client/discovery` #603 (4): R4-fsm-4551, R4-conc-4552, R4-test-4503, R4-doc-4502
- `client/peer` #604 (4): R2-C2-api-2157, R2-C2-bound-2159, R4-doc-4553, R2-C2-doc-2156
- `endpoint` #605 (3): R5-fsm-5108 = C5-589-n1, R3-doc-3452
- `client/interaction` #606 (2): R3-doc-3556, R3-doc-3581
- `contract` #607 (1): R3-doc-3781
- `controller/ble/bletest` #608 (1): R2-C2-test-2050
- `node/metrics/expvar` #609 (1): `TestRoundTrip` under `-count>1`
- `ble/bluez` #610 (7): the bluetoothd probe (decision 574) first, then R3-err-3305, R3-conc-3306, the `svcRegistering` window (decision 651), R4-conc-4306, R4-err-4355, R5-test-5505
- `ble/esphome` #611 (3): R4-conc-4352 (decision 659), R4-fsm-4305, R3-wire-3352
- `thread/otbr` #612 (2): R5-fsm-5401 residue notes 1, 2
- `wifi/wpasupplicant` #613 (1): R4-fsm-4354

**Accepted** (decision 666; R2-C2-doc-1503 decision 662)

| ID | reason | where recorded |
| --- | --- | --- |
| R2-C2-sup-1008 | two spellings of one rule (`cluster/core/commissioner_control.go:259-268`, `internal/caseauth/caseauth.go:23-33`) with no behaviour difference shown since run 2 | this row |
| R2-C2-doc-1009 | a lint annotation; the bulk-replace sentence is what the code does (`cluster/core/access_control.go:1293-1296`) | this row |
| R2-C2-fsm-1007 | a pure state reset on a host-called disarm costs one DataVersion step without a change | `cluster/core/general_commissioning.go:1429-1455` |
| R5-bound-5006 | bounded at 65 535 small closures per fabric, needs a store that refuses the load and Manage, and a fabric removal collapses the keys | this row |
| R2-C2-store-1004 residual | decided and not reopened; the start-up reconcile is the retry | § C3 |
| R2-P6-sup-1009 | the one slot is stated on both fields with chip's line (decision 150) | `cluster/core/commissioner_control.go:116-131` |
| R2-P6-fsm-1018 | one FabricUnderTest for the node, not cleared by the fabric's removal, as matter.js (`GroupcastServer.ts:404-430`, `:522-525` at `b25ed960`, Fable) | `cluster/core/groupcast.go:906-915` |
| R2-C2-doc-1503 | "Removable in v0.25.0" is true; removing the 235 fields is a release-plan item, not a review issue (decision 662) | `README.md:168-169` |
| R4-doc-4285 | the effective range is the one stated; the quoted constraint text goes into the scripted re-cite | the scripted re-cite |
| R4-doc-4286 | an incomplete list in a package doc | the scripted re-cite |
| R4-doc-4287 | wrong line only | the scripted re-cite |
| R4-doc-4288 | a field doc naming `alarmsOf` for `resetOf` / `maskOf` | the scripted re-cite |
| R3-doc-3285 | the three statements hold, the ranges are off by at most two lines | the scripted re-cite |
| R5-fsm-5208 | fails closed: the doubled key makes `Start` fail until the host removes one | this row |
| R5-bound-5307 = C5-590-S4 | decided (620): only a refusal's form changes, no accepted session | `cluster/camera/provider.go:71-76` |
| R5-fsm-5308 = C5-590-S6 | chip's `ScheduleEndSend` outlives its command too (`webrtc-provider-manager.cpp:892-917` at 6170af84, Fable); after Stop the send fails fast per the source row (`errNodeStopped`, `node/client.go:257`; the send path not re-read); at most the queue bound | this row |
| R2-C2-par-2155 | mirrors matter.js `ServerAddressSet.ts:179-181` at `b25ed960` (Fable) | this row |
| R2-C2-bound-2102 | the module's own bound; a sender that can squat four SRV targets can also announce addresses | `BD-Matter-Controller-HostDiscoveriesBounded` |
| R2-C2-par-2154 | mirrors matter.js `Peer.ts:150-158` at `b25ed960` (Fable; the iteration order is unverified) | this row |
| R5-conc-5209 | correct; cost only and unmeasured | this row |
| R5-test-5305 | the two non-blocking selects are weak, not wrong; the property is pinned elsewhere per the source row | this row |
| R5-bound-5204 | decided (615, 622), bounded by administered fabric changes | `node/listeners.go:70-74`, `:86-92` |
| C5-h4c-n4 | fail closed; the next `Stop` finishes | this row |
| C5-589-r2-4 | a test-harness ordering question; the wire behaviour is correct once awaited per the source row (unverified here: needs a traced `fabrictest` run of `Node.RemoveFabric`) | this row |
| G641-2 | deprecated (removable in v0.28.0) and the hazard is in the doc; no use in the four consumers at their local heads | `bridge/handlers.go:974-985` |
| R5-par-5011 | the list of root servers is open by its own wording | `docs/guides/ports.md:255-257` |
| R5-doc-5151 | the stated behaviour holds; the cite has no pin | the scripted re-cite |
| C5-h6-n2 | no bridge path keeps an endpoint across a swap; the rest is a host calling a method on an object it kept | this row |
| G641-3 | touches the replay-quiet comparison only; the adapter is made per handshake under the node (`node/security.go:1222`) | the R5-conc-5104 doc correction (#602) |
| G641-4 | fail closed, cosmetic | this row |
| R3-sec-3403-residue | documented in the method's doc; the residue needs an index to be reused | `bridge/bridge.go:2094-2103` |
| C5-stale-datasource-cites | line numbers only | the scripted re-cite |
| R5-fsm-5306 | decided (634); mirrors matter.js `Fabric.ts:422-429` at `b25ed960` (Fable) | `notes/parity/by_design.md:9800` |
| C5-5401-residue-n3 | fail closed: the worst case is a revert at the next fail-safe expiry | `thread/otbr/borderrouter.go:307-309` |
| G641-5 | a zero-value `BorderRouter` has a nil client and fails at its first call before `pending` is touched | this row |
| R2-C2-bound-2005 | bounded by count × frame from a proxy the host configured; the overrun ends the connection | this row |
| R2-C2-conc-2051 | test kit: two racing connects can exceed `Slots` by one in a fake; no product path | this row |
| R2-C2-conc-2052 | test kit: a window between `Accept` and the registration in `serve` | this row |
| R4-bound-4353 | mirrors matter.js `BorderRouterRegistry.ts:460-463`, `:470-472`, `:565-581` at `b25ed960` (Fable) | `thread/brdiscovery/registry.go:479-482` |
| R3-fsm-3351 | same structure in matter.js (`BorderRouterRegistry.ts:591-599`, `:470-472` at `b25ed960`, Fable); only at the 256 cap | this row |
| R2-C2-bound-2008 | bounded by existing caps (the observer's blocking, the 1 MiB body) | this row |
| C5-ndef-absent | classed harness in the table with its reason; lifts when the image carries the module | `internal/chiptool/families_table_test.go:308-309` |
| C5-tryresume-cites | line numbers only, no behaviour misstated | the scripted re-cite (mapping in § Run 5 "Carried to C5") |

**Closed**

| ID | by |
| --- | --- |
| R3-fsm-3301 | `17bb663f7`: `handle` follows the adapter object (`ble/bluez/peripheral_linux.go:287-314`); the trigger is #610's first step (the probe), `Powered` follows its result |
| C5-589-n2-quiescer | said in `contract/matter.go:1090-1094` |
| C5-589-n7 | the report path gates every result per subscriber: `bridge/subscribe.go:646-660`, `:668-696`, called at `:1100` |
| C5-h6-n3 | the wrong cite was in a local fix note; this register's row corrects it (§ Run 5 "Carried to C5", fix-h6 row) |
| C5-590-tc-webrtcp-2.12-2.16 | WEBRTCP runs in the `app-camera` group (`.github/workflows/chiptool.yml:255`); both cases are in the golden with 0 skipped steps |
| R4-doc-4404 | fixed in this pull request: `docs/getting-started/controller.md` says 32 bytes of UTF-8 and the cut at load (`controller/commissioner/fabric.go:114-133`) |

## Phase 8, wave 1: the C5 issues' first fix pull request (2026-11-24)

Phase 8 fixes the 19 issues of § C5 in two waves (decisions 667–680, in
`decisions.md`). Wave 1 ran on branch `phase8/wave1` from `5774823ec` in
nine units on disjoint paths (A1 `cluster/core` security, A2 `cluster/core`
rest, A3 camera, A4 thermo / lock / closure, A5 device / endpoint /
interaction / contract, A6 client discovery and peer, A7 bridge without the
C4 compare, A8 the radios and `bletest`, A9 node), integrated one by one and
closed by the REG step. Every fixed row has a test that failed before its
fix, except where the row says doc, test only or otherwise. Fable read the
diffs of A2, A3, A4, A7 and the reference statements of A6 and A8; its gate
reads (decision 672) of A1, of A7's and A2's repairs, of A9 and of the REG
text found four blocking items (a-B1, c-B1, e-B1, e-B2), closed by the gate
repair (decision 681).
Severities are those of `c5/inventory.tsv`. Wave 2 (pull request 2) takes
#610, the C4 compare of #602 and #596's AVSM count.

### The rows

| ID | sev | disposition |
| --- | --- | --- |
| R4-conc-4053 | note | fixed `dcf094eba`: UpdateFabricLabel checks and writes under `nocMu`; test `TestUpdateFabricLabelCheckAndWriteAreOneStepA1` |
| R3-conc-3056 | note | fixed `dcf094eba`: SetVIDVerificationStatement reads and writes under `nocMu`; test `TestSetVIDVerificationStatementReadAndWriteAreOneStepA1` (`-race`) |
| R4-doc-4003 | note | fixed: `vid_verification.go` cite `dcf094eba`; Thread driver ranges per fact note F1 `fa4f47565`, `7d7286817` (fable-diff-a2 N7); the failed attach reports 0 `fb29d20be` (decision 673), test `TestThreadNetworkCommissioningCommands` asserts the value |
| R5-err-5201 | low | fixed `c593b63da`: an owed fabric event's ack is bound to the IDs listed before the hooks ran; test `TestOwedFabricEventAckIsBoundToItsDeliveryA1`. Residual window (A1 report, assumption 2) → follow-up below |
| R5-conc-5004 | note | fixed `e34debac5`, repaired `5ce04dd9f` (gate a-B1, decision 681): the Acl read takes no `writeMu` — a write's event hook may read Acl on the goroutine that holds it — and marks only if the fabric's drop epoch (advanced by every drop, under `mu`) did not move since before its list; tests `TestAccessControlReadMarkDoesNotOutliveADropA1`, `TestAccessControlEventHookReadsAclDuringAWriteP8G`; gate re-read N1: clearing the mark (`markACLHeld(false)`, an Acl write of the empty list) advances the epoch too, test `TestAccessControlReadMarkDoesNotOutliveAnEmptyWriteP8G` (red before: the later drop reported Acl and moved the DataVersion) |
| R5-par-5003 | low | fixed `e34debac5`, call sites `5cb0eeb09`: `NotifyLocalEntryInstalledOn(ctx, fabricIndex)`; test `TestAccessControlLocalEntryMarksItsFabricA1` |
| R3-store-3001 | note | fixed `9edfd026f`; test `TestAdminEntryClearsAnExtensionThatFailedToLoadA1` |
| R4-err-4055 | note | fixed `54f520224`; test `TestAuxiliarySyncOwedByAFailedReadRunsAtTheNextReadA1` |
| R5-conc-5002 | note | fixed `249c67860`; test `TestGroupTableMarkFollowsTheLastChangeA1` |
| R5-par-5005 | note | fixed `d08621b31`; test `TestGroupKeyMappingRemovalClearsTheMarkA1` |
| R4-api-4157 | note | fixed `25a8c2985`, `768b7a659`, `30c52b741`, `5cb0eeb09` (decision 669): `NewAccessControlWith(ctx, AccessControlConfig{Store, Limits})`; `NewAccessControl` and `SetLimits` deprecated, removable in `v0.29.0`; tests `TestNewAccessControlWithJudgesTheLimitsA1`, `TestAccessControlLimitsJudgedOnce` |
| R3-doc-3054 | note | fixed `357dd3640` (package doc, `ARLClusterID` deprecated) and REG (`BD-Matter-ARL-NotMounted`, § C-L1-ARL) |
| R4-conc-4054 | note | fixed `e929200cf` (doc, decision 660) |
| R4-conc-4056 | note | fixed `d276e91d1`; test `TestICDStartDoesNotUndoARegistration` |
| R3-fsm-3055 | note | fixed `6cb33248d` (Thread), `35b3d941c` (the Wi-Fi sibling, fable-diff-a2 §(3)); tests `TestThreadNetworkCommandAfterTheWindowExpired`, `TestWiFiNetworkCommandAfterTheWindowExpired`. The CommissioningComplete sibling → follow-up below |
| R3-sup-3002 | note | fixed `93891e877`: `ThreadNetworkCommissioningConfig.Logger`; test `TestThreadNetworkCommissioningBlindFailSafePortLogsOnce` |
| R4-conc-4155 | note | fixed `18068d3df`; test `TestDiagLogsBDX_QuiesceCancelsTheStartingCollection` |
| R4-conc-4156 | note | fixed `619da5438`; test `TestBridgedReachableLastEventIsTheFinalValue` |
| R4-store-4154 | note | fixed `231f10594`; test `TestScenesForgetFabricOnAnUnloadedTable` |
| R5-store-5007 | note | fixed `a20514391`; test `TestOTARequestorRefusedSaveThenDropStoresTheDrop`. Residual (fable-diff-a2 N5) → follow-up below |
| R4-test-4158 | note | fixed `fe7126735` (test only; a mutant sink fails it) |
| R4-doc-4185 | note | fixed `80d9ce0cf` (`ahead.go`) and REG (`by_design.md` row `BD-chip-GeneralCommissioning-TermsAndConditions`: `:32`, 289 lines) |
| R4-doc-4186, R4-doc-4187, R4-doc-4188, R4-doc-4189, R4-err-4104, R5-store-5008, R5-doc-5009, R5-doc-5010 | note | fixed `80d9ce0cf` (doc) |
| R5-doc-5504 | low | fixed `80d9ce0cf` (the three paragraphs name `v0.25.0`) and REG (`releaseNotStated` emptied; `TestReadmeDeprecatedTable`) |
| C5-h9-provider-end-order | low | fixed `80c4dc344`, `faad6c119` (decisions 654, 663): `Provider.End` removes before it sends; test `TestProviderEndRemovesBeforeTheSendA3`; REG: `BD-chip-Camera-EndRemovesSessionWhenUnreachable` |
| C5-h9-solicitoffer | note | fixed `82f5fef5f`: the sim's SolicitOffer counts the session's streams; test `TestCameraSimSolicitOfferCountsStreamsA3`. The 30 s timer difference (fable-diff-a3 Part C) → `matter_behaviour_findings.md` § Certification harness |
| C5-avsm217-flake | low | step 1 done (decision 665): Debug lines on the Answer path `80c4dc344`, `82f5fef5f`, and through `ProviderConfig.Logger` `4c1bbc5f1` (decision 676); test `TestProviderSignalLogsThroughTheConfigLoggerA3`. Open: the AVSM dispatch count and a fix if it recurs → wave 2 (B3) |
| R4-fsm-4253 | note | fixed `aba8abbac`; test `TestCommitClearsAHandleTheHostSetMeanwhile` |
| R3-doc-3255 | note | fixed `aba8abbac`, `560c73521` (fable-diff-a4 B1, note 7) |
| R3-doc-3282 | note | fixed `aba8abbac` (doc) |
| R4-store-4201 | note | fixed `f0a76faaf`, `28aaae2c4`, `5cd97fe89`; tests `TestRefusedStartStoresNoCredentialKey`, `TestStartFailsClosedWhenTheKeyCannotBeStored`; REG: the decision-569 entry names it |
| R4-doc-4202 | note | fixed `f0a76faaf` (doc) |
| R3-doc-3280 | note | fixed `eeb406e6c`, `a6a1ba689` and REG (`by_design.md` § decision 150's closure paragraph); regression lock `TestStepFromAnOffGridCurrentPositionAnswersFailureAfterTheHandler`. The 100.00 % off-grid bound has no test → follow-up below |
| R4-doc-4284 | note | fixed `eeb406e6c` (doc) |
| R5-err-5302 (= R5-api-5503) | low | fixed `88cae01d1`; test `TestKitSettingsBesideHostServerOrWithoutPortRefused`; REG: the generated HostServer doc names the kit settings |
| R5-fsm-5108 | note | fixed `ca486d40c`; tests `TestFailedAssemblyAdoptsNoInstance`, `TestFailedFirstAssemblyLeavesNoState` |
| R3-doc-3452 | note | fixed `ca486d40c` (the orphan block deleted) |
| R3-doc-3556, R3-doc-3581 | note | fixed `7ab2189fb` (doc) |
| R3-doc-3781 | note | fixed `898fe4f51` (doc), and REG `cluster/dataversion.go` |
| R4-fsm-4551 | note | fixed `13165d964`; test `TestOperational_ResolveKeepsAHostWhoseSRVTargetDiffersInCase` |
| R4-conc-4552 | note | fixed `3bb3daaac`, `3833132d8`; test `TestStatus_ResolutionRestartsWhenNeededAgainBeforeItsCleanup`; REG: `BD-Matter-IpServiceStatus-RestartInCleanup` |
| R4-test-4503 | note | accepted (decision 674): the issue's fix shape leaves the probe red (12/12 runs with and without it, `phase-8/a6-4503/`); the window is `clocktest.Fake`'s relative arm; matter.js has no equivalent (`ParallelPaseDiscovery.ts:102-110` at b25ed960) |
| R4-doc-4502 | note | fixed `06aab68ce` (doc) and REG (`docs/guides/limits.md`, preparations row) |
| R2-C2-api-2157 | note | fixed `ad5a48f69`; test `descriptor_c5_a6_test.go` (every TXTData field copied) |
| R2-C2-bound-2159 | note | fixed `2a3e503b7`, `b6379a6f3`: `probeMaxReportChunks = 4`; test `TestProbeEndsAPeerThatKeepsChunking`; REG: `BD-Matter-PeerProbe-ChunkBound`, limits row |
| R4-doc-4553 | note | fixed `44db567c6` (doc) |
| R2-C2-doc-2156 | note | fixed `44db567c6`, `45037a4ea`, `b6379a6f3`: the four sleeping-LIT-ICD cases ported, `TestPeerAddressMonitorSleepingLITICD`; REG: `script/testparity/register.json`, missing ratchet 1009 → 1005 |
| R5-par-5106 (= C5-589-n3) | low | fixed `9d4e36db1`, `6aaf814b3` (decision 677); tests `TestReplaceUnderARefusingRequestAnnounces`, `TestAnnounceIgnoresTheReassemblyCallersRequest`; REG: `BD-Matter-Bridge-AnnounceListsByRead` |
| R5-par-5109 | note | fixed `f151e8a3e`, re-cite `88bb62bd2` (fact note F2, fable-diff-a7 §4); test `TestNewInstanceStartsAFreshQuietThrottle` |
| C5-h1-n3-secret-copy (= G641-1) | note | fixed `17712e456`, `5024ccfb2` (decision 658, and the three further drop sites of fable-diff-a7 N1); tests `TestUninstalledResumeClearsItsSecret`, `TestDroppedSessionValuesClearTheirSecret`; REG: `BD-chip-HandshakeSecretsOverwritten` names them |
| R5-test-5105 | low | fixed `17712e456` (test only); `TestCaseStepTakesTheStatedSessionParams`, mutation-checked |
| C5-h1b-A | note | fixed `17712e456` (test extended, mutation-checked) |
| C5-h1b-B | note | fixed `17712e456` (wording) |
| R5-conc-5104 | note | fixed `17712e456` (doc) |
| R2-C2-test-2050 | note | fixed `209afa3e2`, `c8aebc449`; test `TestSubscribeBeforeTheHandshakeRequestStartsNothing`; REG: `BD-Matter-BLETest-NoHandshakeTimeout` |
| C5-expvar-roundtrip | low | fixed `a13cf5abe`; `TestRoundTrip` under `-count=3` |
| R3-wire-3352 | note | fixed `12a8cf594`; test `TestFieldNumberBound` |
| R4-conc-4352 | note | fixed `b5307eae2` (decision 659, per proxy); test `TestSecondConnectForOneAddressIsRefused`. Across proxies → follow-up below (decision 675) |
| R4-fsm-4305 | note | fixed `50a4a409b`; test `TestAliasIsDialledWhenItsDeviceLeaves` |
| C5-5401-residue-n1 | low | fixed `f4d0c7f6f` (test); `TestCommitKeepsAnActivationThatOverlapsIt`, mutation-checked |
| C5-5401-residue-n2 | note | fixed `f4d0c7f6f` (doc) |
| R4-fsm-4354 | note | fixed `da84137e3`; test `TestAFailedJoinRestoresTheJoinedNetworkWhenTheCurrentOneIsUnreadable` |
| R5-store-5205, R5-api-5206, R3-store-3703 | low, low, note | fixed `0ded3f61d`, repaired `6440337f0` (gate c-B1: a joined reservation whose prior read fails keeps the error and reserves the op's tree un-joined; test `TestRemoveKeepsItsReservationWhenThePriorReadFailsP8G`); tests `TestBatchReplaceUndoKeepsItsPartsReserved`, `TestBatchUncomparableEndpoint` (subtest "Add then Replace of one key"), `TestForgetReadErrorErasesNothing` |
| R5-test-5202 | note | fixed `0ded3f61d` (test only; green at the base, as probe P3 measured) |
| R5-err-5203 | note | fixed `bebc752ad`; test `TestKeylessPartRefusedAtAdd`. The device layer's path → follow-up below |
| R4-api-4752 | note | fixed `c69fe1d19`; test `TestOpenOwnWindowRefusesNegativeTimeout` |
| R4-doc-4754 | note | fixed `c69fe1d19` (decisions 656, 680): premise corrected — below 1.5.1 the root keeps 0x0801 / 0x0802 "kept: mandatory at pin" (`surface.Evaluate`); the refusal follows level membership in `Config.Validate`; test `TestTLSRefusedBelowItsLevel` |
| R4-api-4706 | note | fixed `c69fe1d19` (decision 657): `node.Sealer`; compile-time test in `facade_c5a9_test.go` |
| R3-doc-3782 | note | fixed `4e09b67e9`; test `TestJointWindowIsCommissioningMode3` (green at the base) |
| R3-doc-3783, R4-doc-4705 | note | fixed `4e09b67e9` (doc) |
| R5-doc-5304 | note | fixed `6c2e1bdd9`, `34f44c4ac` (decision 679): `Provider.EndLostPeer`, `PeerGone` deprecated, removable in `v0.29.0`; tests `TestProviderEndLostPeerCountsTheEndedSessions`, `TestCameraPeerLossWithoutSessionsLogsNothing`, `TestProviderPeerGoneKeepsItsBehaviour` |
| R5-test-5309 (= C5-590-closeLostPeer-test) | note | fixed `da1052ea4`, `0e66f52f0` (test only); `TestCameraSignalToASilentRequestorEndsItsSessions` |

### Raised in wave 1, open

| ID | where | what |
| --- | --- | --- |
| P8-thread-3055-commissioning-complete (fable-diff-a2 N1) | `cluster/core/network_commissioning_thread.go` `OnCommissioningComplete` (`:790` at the REG head) | a command that passed the gate, then a CommissioningComplete, then the command's hold takes a backup and changes the staged network with no fail-safe armed; shape: a window generation that expiry and completion both advance (a second counter: `connect` / `reattachReverted` rely on `expiries == window+1`). Pre-existing. The Wi-Fi server has the same sibling (fable-diff-a2-repair N2, by reading, not reproduced: `network_commissioning_wifi.go` `OnCommissioningComplete` `:1483-1492` sets `committed` and does not move `expiries`); one row and one fix shape for both servers |
| P8-ota-5007-residual (fable-diff-a2 N5) | `cluster/core/ota_software_update_requestor.go:934` | `fabricRemoved` reads `saveOwed` under `mu` before `persistOwing` takes `persistSem`; a save in flight refused after that read sets the flag too late. Shape: decide "owed" inside the `persistSem` section. Read, not reproduced |
| P8-esphome-cross-proxy (decision 675) | `ble/esphome` | a second `Connect` for one address through a different proxy is not refused; decision 675: a Central-level reservation → wave 2 |
| P8-acl-admin-entry-mark (A1 report, Left out) | `cluster/core/access_control.go` `NotifyAdminEntryInstalled` (`:1602`; the mark at `:1616` after `writeMu` is released) | marks outside `writeMu`, the class of R5-conc-5004; not changed |
| P8-5201-window (A1 report, assumption 2; fable-diff-a1 §3) | `cluster/core/operational_credentials.go` `deliverOwedFabricEvent` | between a rollback landing under `nocMu` and the ID listing after release, a second rollback of the same fabric and kind can be listed and acknowledged by the first delivery; wider than assumption 2: FIFO orders the queue, not two deliveries, so a second delivery can list and acknowledge the first one's event before the first queued its asynchronous hooks. Both need a second fail-safe cycle with an UpdateNOC on the same fabric in that span and a crash after the acknowledgement; low. Closing shape: the IDs returned by `rollbackPendingLocked` with the records (five call sites) |
| P8-admitparts-nil-key (A9 report, Left out) | `node/lifecycle.go:65` `nodeHost.AdmitParts` | a part with a nil key is skipped (`keyString` → `return nil`), so a `device.AddPart` of a key-less part is not judged by R5-err-5203's rule |
| P8-closure-offgrid-ceiling (fable-diff-a4, re-read) | `cluster/closure` `step` | the 100.00 % bound off the grid (Resolution not dividing 10000, no LM) has no test here; the added step covers the floor only |
| P8-handshake-resume-established (gate b R2) | `client/handshake/server.go:433` (`ProcessSigma1WithResume`) | the other consumer of the step value reads `ResumeKeys` and `Sigma2Resume` and no `Established`, so on a resume that value's secret copy is dropped uncleared; `BD-chip-HandshakeSecretsOverwritten` scopes the clear to the CASE adapter. Grep only, not traced (unverified) |
| P8-deprecated-callback-subtests (gate b R3) | `bridge/case_c5_test.go` | no subtest drives a resume through the deprecated `CaseSessionEstablished` callback, and none an erroring deprecated callback (the double drop, harmless); covered by reading the wrapper only |
| P8-wifi-connect-refused-interface-enabled (gate d N1) | `cluster/core/network_commissioning_wifi.go` connect (`enableForConnect` `:1395` before the compare `:1398-1402`) | a ConnectNetwork that raced the fail-safe's expiry and is refused can leave `InterfaceEnabled` switched on and stored; a first compare before `enableForConnect` narrows it to the switch's duration. Low |
| P8-gkm-read-mark (gate a N8) | `cluster/core/group_key_management.go:776-782` | GroupKeyMap's read marks outside `writeMu`: the stale-mark-after-drop race R5-conc-5004 had, one spurious report at a later drop; if fixed, by the drop-epoch shape of decision 681, not a read under `writeMu` |
| P8-4055-warn-per-read (gate a N4) | `cluster/core/access_control_auxiliary.go` (`settleOwedAuxiliary`, the Warn of a failed source read) | while the auxiliary source keeps failing, every attribute read of the cluster retries it and logs one Warn — a wildcard read once per attribute; settle once per failure interval or log at the first failure only |
| P8-reserve-forget-remake (gate c N7, R3-store-3703 residue) | `node/reserve.go` (`servedInErasure`, the doc "the Forget can be made again") | a Forget that dropped a served endpoint carries that endpoint's tree only in the skipped erase op; the repeated `Forget(key)` erases the key alone, the dropped parts' records stay until forgotten by name. Shape: write a skipped op's non-empty tree as the key's reservation, or soften the sentence. Medium-low |
| P8-reserve-unserialised-ops (gate c N6, pre-existing) | `node/aggregator.go` (`applyReservations` after `a.mu` is released) | two batches' reservation ops are not serialised; a `Forget(key)` that runs wholly in that window erases without the keyOnly extras. Pre-existing class (the undone Add) |
| P8-reserve-keyonly-release (gate c N9) | `node/reserve.go` `release` | the release of a keyOnly tree blanks a part key's own reservation from an earlier, unrelated Remove; not constructed in a test (unverified), low |
| P8-ownwindow-sentinel (gate c N1) | `node/commissioning.go` `OpenOwnWindow` | the negative-timeout error has no sentinel (`OpenBasicWindow`'s wraps `ErrInvalidWindowCredentials`); a host cannot `errors.Is` it. Note |
| P8-reserve-unjoined-residual (gate re-read N2) | `node/reserve.go:150-163` | the un-joined reservation written when the prior read fails drops the unreadable prior tree's keys from under the key: a smaller leak in the same direction, reachable by a Forget of each key by name; never erases something kept (the un-joined tree is a subset of the joined one). Low |
| P8-reserve-acl-epoch-tests (gate re-read N3) | `cluster/core/acl_held_c5a_test.go`, `node/reserve*_test.go` | test gaps: the unconditional epoch advance for an unmarked fabric, the Extension write's event hook reading Acl, and the three join ops other than Remove (keyOnly, `replaceWithheldLocked`, the undone Add) under a failing prior read. Note |
| P8-3001-restart-residual (gate a §4) | `cluster/core/access_control.go` `NotifyAdminEntryInstalled` | fail-closed in the process; the only gap is the existing R2-C2-store-1004 residual (decided, not reopened), not new in wave 1. Note |
| P8-tls-policy-judged-twice (gate c N5) | `node/tls.go` `tlsLevelErrors` | a custom policy's `Judge` runs once more per `Validate`; harmless for a pure policy, not checked for a stateful one (unverified) |

### PR 1 review (decisions 682–684)

Opus's code review (`review-pr1-opus.md`) and Fable's bounded read (`fable-review-pr1.md`) of pull request 1 at `2ede7caab`.

| ID | sev | disposition |
| --- | --- | --- |
| P8-PR1-opus-M1 | medium | fixed `c59a3e48b` (decisions 682, 683): the camera session tables are kept between the store and the notification (`internal/specseam.SetAttributesStored`); tests `TestProviderSessionsShowTheChangeBeforeListenersRun`, `TestRequestorSessionsShowTheChangeBeforeListenersRun`, `TestCameraSimAnswerSurvivesASlowLaterListener`, `TestSetAttributesStoredRunsBetweenStoreAndNotification` |
| P8-PR1-fable-L3, P8-PR1-fable-L4 | low | fixed `deedd0a08` (cites at b25ed960) |
| P8-PR1-fable-L5 | low | fixed `deedd0a08` (the `Assembler` doc names #618) |
| P8-PR1-opus-L3 | low | fixed `deedd0a08` (test helper bounded, dump every 64th yield) |
| P8-PR1-fable-L1 | low | open → #618 (`endpoint/types.go:694-706`, a key's first state not shared by concurrent assemblies) |
| P8-PR1-fable-L2 | low | open → #619 (`cluster/core/access_control_auxiliary.go:156-169`, a failed sync puts a dropped fabric's owed context back) |
| P8-PR1-opus-L1 | low | open → #620 (`cluster/camera/provider_peer.go:155-163`, `End` drops the removal's error; no connector removes nothing) |
| P8-PR1-opus-L2 | low | open → #621 (`cluster/core/access_control.go:762`, `:824`, `:830`; also closes P8-4055-warn-per-read above) |
| P8-PR1-opus-L4 | low | open → #622 (`cluster/core/access_control.go:1682-1688`, `NotifyLocalEntryInstalled` undeprecated) |
| P8-PR1-opus-L5 | low | open → #623 (`client/discovery/status.go:176-185`, restart after a successful resolve; beyond `by_design.md:9822-9824`, Fable-confirmed) |

#596-B (AVSM count): the `chiptool.yml` dispatch run 45478705992 on `73e3a7cfe`, custom families including AVSM, succeeded; it counts toward #596-B.

## Phase 8, wave 2: the second fix pull request (2026-11-26)

Wave 2 ran on branch `phase8/wave2` from `4cd4e106e` (decisions 686–693, in
`decisions.md`): B1 `ble/bluez` (#610, on the bluetoothd probe of decision
574), B4 `cluster/core` AccessControl (#619, #621, #622), B5 `endpoint` and
`client/discovery` (#618, #623), B6 camera and the spec seam (#620, N1), B8
`ble/esphome` (decision 675), and B2 the C4 rows of #602 (section below).
Every fixed row has a test that failed before its fix, except where the row
says otherwise. Fable read the diffs of B1, B4, B5, B6 and B8 (decision 691:
decision 672's limit does not bind wave 2). A row closed here keeps its
earlier entry ("open", "→ #6xx") as it was raised; this table closes it.

### The rows

| ID | sev | disposition |
| --- | --- | --- |
| C5-bluetoothd-trigger (#610 row 1) | note | fixed `b1fa79c50`, `51e71abc4` (decision 678): the peripheral follows `GattManager1` and `LEAdvertisingManager1` each on its own, per the probe (BlueZ 5.72, CI run 45459009820); `Powered` logged, never written; tests `TestPeripheralReturnRegistersTheApplicationOnceW2B1`, `TestPeripheralAdvertisementWaitsForItsManagerW2B1`, `TestPeripheralReleaseRetryStopsWithoutTheManagerW2B1`, `TestPeripheralLogsPoweredEdgesW2B1`; `by_design.md` `BD-Matter-BLEPeripheralOverBlueZ` (the three sentences replaced by the measurement) and `BD-Matter-BLEPeripheral-PoweredNotWritten` |
| R3-err-3305 (#610 row 2) | note | fixed `b1fa79c50`: `PeripheralOptions.Logger`, `NewPeripheralWithOptions`; tests `TestPeripheralLogsRetriedRegistrationsW2B1`, `TestPeripheralLogsPoweredEdgesW2B1` |
| R3-conc-3306 (#610 row 3) | note | fixed `b1fa79c50`, `51e71abc4`: `advMu` is taken with the caller's context; `Close` and `Serve`'s end wait for it at most `peripheralTimeout`; tests `TestPeripheralStopAdvertisingHonoursItsContextW2B1`, `TestPeripheralCloseBoundsItsWaitForAdvMuW2B1`, `TestPeripheralServeEndBoundsItsWaitForAdvMuW2B1` |
| C5-bluez-svcregistering (#610 row 4, decision 651) | note | fixed `b1fa79c50`: `RegisterService` holds `advMu` and settles against the application generation; test `TestPeripheralAdapterMovesDuringRegisterServiceW2B1` |
| R4-conc-4306 (#610 row 5) | note | fixed `b1fa79c50` by row 4's serialisation; row 4's test |
| R4-err-4355 (#610 row 6) | note | fixed `c6ca3f380`: the central's `Close` sends `Device1.Disconnect` for every connection and every connect in flight before `bus.Close`; test `TestCentralCloseDisconnectsW2B1`. The effect of `Disconnect` on a `Connect` in flight is unmeasured (probe §4) |
| R5-test-5505 (#610 row 7) | note | fixed `b1fa79c50` (test infrastructure: `peripheralConfig.pause`, 10 ms in the tests) |
| P8-PR1-fable-L1 (#618) | low | fixed `8427547a0` (decision 687): `Assemble` takes a one-slot, context-honouring semaphore for its whole run; tests `TestConcurrentAssembliesShareTheFirstStateW2B5`, `TestAssembleWaitEndsWithContextW2B5` |
| P8-PR1-fable-L2 (#619) | low | fixed `1cf1c6402`, `9cba6de38`, `9d79fa5a3`: a failed sync puts back only the owed contexts of fabrics whose drop epoch did not move since the take; a drop clears the batch's deferred context, and a batch notes its opener's epoch at `beginAuxiliaryBatch`; tests `TestAccessControlFailedSyncKeepsNoDroppedFabricContextW2B4`, `TestAccessControlDropClearsTheBatchDeferredContextW2B4`, `TestAccessControlDropBeforeTheSyncsTakeIsSeenW2B4`, `TestAccessControlBatchClosedByTheDroppedFabricW2B4`. Residual → P8-619-actor-residual below |
| P8-PR1-opus-L1 (#620) | low | fixed `5c4a63317` (decision 686): `End` removes the session also without a connector; a refused removal is joined to the returned error, which is bare when the removal succeeds; tests `TestProviderEndWithoutConnectorRemovesW2B6`, `TestProviderEndReturnsSendAndRemovalErrorsW2B6`; `by_design.md` row of decision 663 extended |
| P8-PR1-opus-L2 (#621) | low | fixed `8ba6c39b1`: one filtered read settles once; Warn when a debt starts failing, Debug while it stays owed; tests `TestAccessControlFilteredReadSettlesOnceW2B4`, `TestAccessControlFailingSourceWarnsOncePerDebtW2B4` |
| P8-4055-warn-per-read | note | closed by #621 (`8ba6c39b1`) |
| P8-PR1-opus-L4 (#622) | low | fixed `3e22dc6e3` (decision 690): `NotifyLocalEntryInstalled` deprecated for `NotifyLocalEntryInstalledOn`, removable in `v0.29.0`; README row and CHANGELOG by REG. No use in openccu-loom (5a8727be), go-ha2fabric (ad41fb8), go-fabric-ui (0fb2ee0), go-fabric-server (d61a545) |
| P8-PR1-opus-L5 (#623) | low | fixed `c282ac5a1`: the cleanup restarts a resolution only when `stopResolving` cancelled it (`resolveStopped`); test `TestStatus_CompletedResolutionStartsNoneW2B5`; `BD-Matter-IpServiceStatus-RestartInCleanup` made precise |
| P8-PR1-repair-N1 (`fable-read-pr1-repair.md` N1) | low | fixed `299e0b5f7` (decision 689): the spec seam's `stored` runs under the server's lock in `storeWith`, after the store and the queued notification; tests `TestSetAttributesStoredInsideAnOpenWindowW2B6` and the lock-order tests of `cluster/camera/lockorder_w2b6_test.go`. No `by_design` row (fixed) |
| P8-esphome-cross-proxy (decision 675) | note | fixed `63ea13e73`: `Central.Connect` reserves the address before choosing the proxy; a second Connect through any proxy is refused while the first is in progress or up, released on failure and on the connection's end; test `TestConnectForOneAddressIsRefusedAcrossProxies` |

`ble-virtual.yml` run 45760478433 on `phase8/wave2` at `276f3cacd` (B1 integrated): success.

### Raised in wave 2, open

| ID | where | what |
| --- | --- | --- |
| P8-619-actor-residual (fable-diff-b4 4b, re-read 9d79fa5a3) | `cluster/core/access_control_auxiliary.go` (`syncAuxiliaryAs`) | a request of fabric f still running when f is dropped, without a batch: `syncAuxiliary(ctx of f)` with the source failing notes f's epoch at the run's own take, after the drop, so `auxOwedCtx[f]` holds the removed fabric's request context. A batch closes this case from its begin on (its opener's epoch is noted at `beginAuxiliaryBatch`); a drop while the opener still waits for the command lock (`cluster/core/groupcast.go:493-495`) is the same residual. Closing it needs the epoch noted at the request's start, a change of the sync path's shape. Bound: memory only; under `node` the install-time drop of the index (`node/node.go:1040-1046`) clears it before a new fabric at the index is announced; a `bridge` host without `node`: no such drop found (unverified). `aclDropEpoch` also advances on a cleared mark (an Acl-emptying write during a failing read), which drops that fabric's owed context — fails to no administrator named, kept |
| P8-camera-listener-under-pub (fable-diff-b6 Q2, pre-existing) | `cluster/camera/provider.go` `change` (`pub` held across `storeAt` → `told`) | on the path without an open write window the change listener is told with `pub` still held, so a listener that calls `Upsert` or `RemoveSession` on the same server synchronously blocks on `pub`. Not N1, not a regression; whether a doc states it was not checked (unverified) |
| P8-bluez-release-before-removal (fable-diff-b1 N1) | `ble/bluez/peripheral_linux.go` `readvertise` | when the `Release` handler runs before the `LEAdvertisingManager1` removal signal is handled (in-process order unmeasured), `readvertise` makes one `RegisterAdvertisement` call before it sees the manager gone on its next round — one call, not a retry series. Whether a call to an ownerless `org.bluez` activates bluetoothd stays open (probe §2). Note |
| P8-esphome-reserve-before-lookup (fable-diff-b8 note 1) | `ble/esphome/central.go` `Connect` (`reserve` before `choose`) | for an address that is held and no longer sighted, the answer is "already connected / in progress" where matter.js, which looks the peripheral up first (`NobleBleChannel.ts:163-164` at `b25ed960`), answers the scanner's error (`packages/protocol/src/common/BleScanner.ts:148`, "No device found for address …", or `:150-151`, "… is currently not reachable"). For a free address that the scanner does not know both report the unknown peripheral; which of the two a held, no longer sighted address gets is unverified. Note, no `by_design` row (Fable) |

### C4 (B2, wave 2)

C4 is the mutation sample of `bridge/` with `./node/` as the wide package
(decisions 664, 668, 685, 692). Line numbers are those of `5efa7460a`; the
non-test files of `bridge/` did not change between `5efa7460a` and the
units' bases, except `commissioning_window.go` by decision 688.

**The run.** `mutate.yml` run 45710987130 (dispatch on `main` at
`4cd4e106e`, ref `5efa7460a`, package `bridge`, wide `./node/`, timeout
120 s, `-p 4`), 29 of 30 shards: 3081 KILLED, 94 SURVIVED/KILLED
(bridge-blind, node kills), 1165 SURVIVED/SURVIVED, 8 INVALID. Against run
3 (`28255e842`): 74 killed → survived, 3 K→S, 13 S→B, 6 without a match.
The 74 are run-3 artefacts, not CI's: 73 survive `./node/` at `5efa7460a`,
two measured survive at `28255e842` too, and the 74th's only local kill was
a port-reuse flake of `TestStopWithDoneContextReleasesThePort` that did not
reproduce in two reruns. Why run 3's node runs failed is unverified (it kept
no test output).

**Shard 10** (`bridge/subscribe_dispatch.go`, 106 mutants) killed the CI
runner twice (lost communication; exit 143). It ran locally in Docker
(`5efa7460a`, `-p 2`, wide `./node/`, timeout 120 s, memory 6 GB): 69
KILLED, 2 KILLED by timeout (`:188` and `:229` guard off), 6
SURVIVED/KILLED, 29 SURVIVED/SURVIVED; the container's `OOMKilled` flag
was set. Measured alone: `:229` guard off runs away in memory — RSS 39 MB →
6.01 GB in 3 s (`primingSource.next` goes on after exhaustion; the zero
`ReadResult` is Success, so `buildInitialReport` appends empty reports
forever); `:188` guard off spins at a flat 25 MB. That `:229` caused the
OOM flag and the runner deaths is inferred. Decision 693: `script/mutate`
kills a mutant's process group above `-maxrss` (default 3 GiB) as KILLED,
note `memory`.

**Rows tested (B2a, `w2-b2a.md`).** The 10 + 1 marginal rows of the
result's §4 and the sibling `ota_provider_link.go:277` `>→>=`, each red on
its mutant (overlay) and green on the original: `ota_provider_link.go:964`
guard off, `securechannel.go:1715` guard off, `:2656` `==→!=`, `:1655`
second `&&→||` (marginal: a foreign `ProcessSigma3` returning 0x33 must not
panic), `pase_close.go:189`, `case_initiator.go:162`, `:472`,
`commissioning_window.go:520`, `:703`, `fields_reader_scenes.go:33`, `:74`
`!=→==`, `ota_provider_link.go:277` guard off and `>→>=` — commits
`acabd0098`, `857d2499e`, `de47b0583`, `ad3f5b620`, `a8cf42b9a` (the
closed-exchange subtest made deterministic: 30/30 kills, was 13–16/30).
Decision 688 (stopped > blocked > busy) was implemented in the same unit.

**Triage (B2b, `w2-b2b.md`, read by Fable, `fable-read-b2.md`).** The 74:
60 test gaps, 14 equivalent. Shard 10's 35 survivors: 26 test gaps (all 6
SURVIVED/KILLED among them, now killed in `bridge`), 9 equivalent. Code
defects: 0. Commits `84e91f5c1`, `9085f5e15`, `fdcbb77fd`, `3aea61630`,
and the follow-up `526436a08` (five rows first held equivalent were gaps:
`subscribe_dispatch.go:683`, `:761` guard off (err), `:241` both `&&→||`,
`:483` `&&→||`, and `ble.go:442` guard off). 15 of the gaps are **gap
(defensive)**: the kill calls a helper with a state no current caller
produces (a typed-nil route, no manager, nil source, a failure result with a
DataVersion); the guard is the helper's contract, reachability from
production is not measured, and a guard whose removal a direct call
observes is not an equivalent (Fable, Q1): `subscribe.go:2082`, `:2112`;
`conn.go:247`, `:253`, `:275` `&&→||`, `:436`, `:479`, `:535`;
`case_seam.go:16`; `subscribe_dispatch.go:158` (×2), `:241` (×2), `:799`
`&&→||`, `:883`, `:938`.

**Equivalent mutants and their reasons.**

| row | mutation | reason |
| --- | --- | --- |
| `bridge.go:2923` | `&&→\|\|`, `>→>=` | differ only for a nil address or port 0; every listener the bridge serves has a non-nil address with a port above 0 (`udp.New`; the one seam, `fabrictest`, port 5540) (`c4-triage.md` #1, #2) |
| `case_initiator.go:466` | guard off | the only call without opcodes computes the same `statusReportSuccess` on the same message before the same return (#4) |
| `fields_reader_scenes.go:33`, `:74` | guard off (err) | inferred: the decoder reads bytes just re-encoded from a tree that was read and checked, so `Next` has no error on this path (#9) |
| `securechannel.go:1719` | guard off | a failed comma-ok assertion leaves `a` nil; the caller acts only on a non-nil establisher (§3) |
| `subscribe.go:3344` | `\|\|→&&` (×2) | inferred from Go semantics: the mutants reach `a == b` only for different types or one comparable value, where `==` is false and cannot panic (§3) |
| `securechannel.go:1655` | first `&&→\|\|` | inferred: a foreign handler's step has `resumeInstalled == 0`, and `CaseAdapter.processSigma3` never returns 0x33 (§3) |
| `securechannel.go:2674` | guard off | read: `named` implies `outcome == sigma3Established` (§3) |
| `subscribe.go:1595` | `&&→\|\|` | `ok` is always true (the only writer is the Swap at `:1594`); the mutant adds a Delete only when `prevKey == key`, undone by the Store at `:1599`; the window exists only in the mutant, on an input no caller produces (that the allocator never repeats an id for consecutive reports is unverified) |
| `subscribe.go:2278` | `>→>=` | with no event request the priming events are nil; the chunker treats a nil and an empty events func alike |
| `subscribe.go:2394` | `!=→==` | feeds only `sourceSeen`, a counter nothing reads (not on the Info line); a dead counter |
| `subscribe.go:2397` | `!=→==` | log only: the `measurement_seen` field (`:2478`); no test or doc names the line |
| `subscribe.go:2417` | guard off | with no reportable path the notifier filter returns none, so nothing is wired; only `notifier_ok` (`:2479`) moves |
| `subscribe.go:2653`, `:2726` | guard off | `endpoint.ClusterServers(nil)` returns nil; the loop runs zero times |
| `ota_provider_link.go:748` | `&&→\|\|` | log only: the body is one Debug line; `enqueue` is evaluated once either way |
| `conn.go:246` | drop `!` | read: a loaded entry mapping to a route implies its `sessions ≥ 1` (writers `:248`, `:321`, `:325`; every decrement pairs with the removal of a counted entry), so the extra increment and release are a no-op |
| `bridge.go:3304` | guard off (err) | log only: both arms return; Debug vs Info |
| `group_messaging.go:316` | guard off | `UnmarshalProtocolHeader` refuses a header that does not fit and `protocolHeaderSize` counts the same fields, so the offset is within the payload |
| `device_load.go:61`, `:68` | `>→>=` | the boundary value maps to itself |
| `diag_session_fabric.go:28` | `&&→\|\|` | the reporters return (0, false) when nothing is named; (0, true) resolves to fabric 0 and adds nothing |
| `subscribe_dispatch.go:38` | `>→>=` | `buildInitialReport` has no production caller; with no event request both sides add nothing |
| `subscribe_dispatch.go:241` | `>→>=` | no filters → no match |
| `subscribe_dispatch.go:370` | first `>→>=` | adds only the event paths of no requests, which is 0 |
| `subscribe_dispatch.go:552` | `>→>=` | log only: the Info line when nothing was cleared |
| `subscribe_dispatch.go:569` | guard off | without a node-naming path the paths are copied unchanged; for no paths the result is empty instead of nil, and both consumers append onto nil |
| `subscribe_dispatch.go:591` | `>→>=` | an equal number sets the same value |
| `subscribe_dispatch.go:712` | guard off (err) | for a deterministic encoder: each report of a chunk was encoded alone by the chunker first, and an error there ends `Next` |
| `subscribe_dispatch.go:722` | drop `!` | log only: a Debug field |
| `subscribe_dispatch.go:808` | guard off (err) | read: `SubscribeResponse.MarshalTLV` opens and closes one struct around three unsigned puts; `Bytes` errs only on an open container |

Not triaged: the 1165 SURVIVED/SURVIVED rows of the CI run outside the 74
and shard 10, and the 13 S→B rows (CI's own wide kills; one measured as
spurious). The targeted re-run of the B2 mutants at the release head
(decision 668) is still to come.

## Phase 10: the final convergence run and its fix pull request (2026-11-28)

**The run** (decisions 749–753) read `d411dbdc5..d1ab4e970` (F, `main`
after #642) in three parallel workflows, 11 units, with Fable's verify in
two stages. Result (decision 754): **not converged** — 0 high, **2
medium**: P10-err-6401, a fix-regression of #625 (`b89d1b774`), and
P10-wire-6402, a residual of #625 (the refutation corrected "fix-regression":
the same bytes went out before `b89d1b774`, inferred). Graded below medium
by the verify: P10-conc-6501 medium → low (the re-entry deadlock is
measured, but it deadlocks at `d411dbdc5` too, so not introduced by #642);
P10-store-6803 low → note; P10-sup-7002 note → low. Guards at F: `make
ci-net` green; `make ci` green after one rerun of `cover-check` (an `mdns`
multicast test on `en0`; an environment flake, inferred).

**The fix pull request** ran on branch `review2/p10-fix` from `d1ab4e970`
(`phase-10/fix-plan.md`, local). Scope (decisions 758, 759): the 2 mediums
and every new low and note of the run, P10-fsm-6301 excepted (756); the 19
known rows keep their disposition. Units on disjoint paths: G1 `valueenc`,
G2 `node` requestor ACL, G3 `cluster/core`, G4 commissioner, G5 camera, G6
`ble/bluez` and the BLE citations, G7 `client/discovery`, G8 `script/mutate`
and `script/clustergen`, G9 the workflows, G10 the pending assembly (decision
760), and the follow-up rounds G1b (P10-sec-6403, P10F-err-6404), G2b
(`fable-diff-g2.md` N1, N4, N7), G9b (decision 763) and G10c
(P10F-fsm-6405, decision 765). Every fixed row has a
test that failed before its fix, except where the row says otherwise; Fable
read the diffs of G1, G1b, G2, G2b, G3, G4, G5, G10 and G10c. Merges onto the
branch: `d0e4675c1` G1, `56edf570b` G2, `86378fde6` G4 (P10F-A);
`85d11d2ec` G6, `ad32cefeb` G7, `efdc2b08f` G8, `457fa9793` G9 (P10F-C);
`451616aaf` G3, `01d5adfb0` G5, `32f2f4aaa` G10 (P10F-B); `e76b1ebf1` G1b,
`8e34fa384` G2b, `c39fdd3e0` G9b (P10F-B2); `e2cf0ef78` G10c. Severities
are the verify's.

After the merges, from Fable's read of G10c and the register texts
(`phase-10/fable-reg-g10c.md`, local): the apply after `Reassemble`
returned left a stage for another topology in place instead of dropping it,
so a concurrent `Node.Bridge().Reassemble` no longer loses the stage the
bridge then takes; only the apply inside the assembly slot drops one
(`34bfcd968`, P10F-fsm-6405's row, decision 765). `contract.ClusterServer`'s
MatterInvoke sentence, the EmitEvent sentence and seven internal comments
now name the container tag rule as the attribute sentence does (`c2a920f7f`,
P10-wire-6402).

### The rows

`ID · severity · disposition · commit`.

| ID | sev | disposition | commit |
| --- | --- | --- | --- |
| P10-err-6401 | medium (fix-regression of #625) | fixed: a comparable but unhashable panic value no longer escapes the tripwire's lookup; it costs its own path a FAILURE and counts as undeclared | `6c090256d` |
| P10-wire-6402 | medium (residual of #625) | fixed: an element whose members break its containers' tag rules is refused as `valueenc.ErrMalformed` and costs its path a FAILURE; `by_design.md` L3-ContainerTypeValidation rewritten; the invoke and event doc sentences name the rule (fable-reg-g10c.md Q3) | `b728687e2`, `c2a920f7f` |
| P10-sec-6403 | note | fixed: a report panic's log carries the value's type (a runtime error's bounded message), the stack at DEBUG | `882145d0c` |
| P10F-err-6404 | low (coordinator row, decision 764; inferred by `fable-diff-g1.md` note 1) | fixed: a recovered `runtime.Error` whose `Error` panics is contained | `ba9f73472` |
| P10-conc-6501 | low (verify: medium → low) | fixed: GrantFabric is asked after the reassembly lock is released; the regression test from the o-facade probe | `34f9bef50`, `a4bbe0c05` |
| P10-conc-6003 | low | fixed with 6501 | `34f9bef50`, `a4bbe0c05` |
| P10-doc-6002 | note | fixed (comment) | `34f9bef50` |
| P10-doc-6503 | note | fixed (citations at `db91886c`) | `b3f35ea5c`, `86477a4e2` |
| P10-doc-6504 | note | fixed (Batch doc, `leave`'s comment) | `f2d9bfcf2`, `65c28399a` |
| P10-sec-6502 | note | as the reference (verify-b): the entry is installed behind a duplicate check and never removed (`WebRtcTransportRequestorServer.ts:118-129`, `:143-181` at `db91886c`); `by_design.md` `:9318` names the reassembly re-add | — |
| P10-err-6102 | low | fixed: after a failed initial auxiliary sync, the first successful sync emits only for fabrics a context names | `9d542f3fa`, `331e74a07` |
| P10-conc-6101 | note | fixed: `ICDManagement.Start` re-checks `started` under the command lock | `80095ef54` |
| P10-store-6803 | note (verify: low → note) | fixed: a failed AddNOC acknowledges only the removal its rollback recorded | `09002efe7` |
| P10-test-6802 | note | fixed (test only) | `c6178ef9d` |
| P10-doc-6801 | note | fixed (doc) | `3b8e6b1bd` |
| P10-err-6202 | low | fixed: a panicking attestation store becomes the `ValidationError` finding | `6ad9a46c3` |
| P10-doc-6201 | note | fixed (doc) | `17258ba11` |
| P10-doc-6203 | note | fixed (citations at `db91886c`) | `0144ae85d` |
| P10-conc-6601 | low | fixed: a fabric removal waits for the fabric's signals at the requestor port | `345e6c134` |
| P10-err-6603 | note | fixed: `EndLostPeer` neither ends again nor counts a session the host removed meanwhile | `944aa346f` |
| P10-bound-6602 | note | fixed (decision 761): the provider's End queue is reserved per fabric | `16d338477`, `aa840d636` |
| P10-doc-6302 | note | fixed: the held-retry log only from the work that was not superseded | `f83e922db` |
| P10-doc-6303 | note | fixed (citations at `db91886c`) | `1c92772f5` |
| P10-doc-6304 | note | fixed: no advertisement after `Close` | `d6b799ccb` |
| P10-fsm-6301 | note | follow-up pull request before the release (decisions 756, 757 / 758): fixed there (section below) | `4d37e8ba1` |
| P10-api-6702 | note | fixed: a Cancel after the winner's attempt returned is logged at DEBUG as `cancel_after_outcome` | `ec69a9a93` |
| P10-fsm-6701 | note | as the reference (verify-b §2): matter.js has the same window at `db91886c` — `#maybeStartResolving` returns while `#resolveAbort` is set (`packages/general/src/net/dns-sd/IpServiceStatus.ts:153`), the resolution's `.finally` clears it and starts nothing (`:177-185`), and `connecting()` calls `#maybeStartResolving` once (`:149`); no change owed. Whether another task can run in that gap in practice: unverified | — |
| P10-fsm-6001 | low | fixed (decision 760): `(*endpoint.Assembler).AssemblePending` and `(*endpoint.Topology).Commit`; the bridge commits the assembly it swaps in | `2b08dce17` |
| P10F-fsm-6405 | low | fixed (decision 765; coordinator row from fable-diff-g10.md note 1, read, not run): node applies a snapshot's instances / touched / retired only once the bridge serves that topology; the apply after a returned reassembly leaves a mismatched stage for the snapshotter's (fable-reg-g10c.md Q1 note 1) | `f1f26157c`, `34bfcd968` |
| P10-doc-6004 | note | fixed (citations at `db91886c`) | `a1c2ccd99` |
| P10-conc-6901 | note | fixed: a cancelled mutant run kills its process group | `a87b1c1cd` |
| P10-sup-6902 | note | fixed: `-wide` refuses an empty or flag-shaped entry | `e335c16ff` |
| P10-test-6903 | low | fixed: a file outside the build is `NOTBUILT` | `10948ceb4` |
| P10-doc-6904 | note | fixed (stale directive) | `bf3b0f491` |
| P10-doc-6905 | note | fixed: no struct default for a nullable attribute; no generated file moved | `cd3bcccb7` |
| P10-sup-7001 | low | fixed (decision 763): a fixture update's family jobs carry a name suffix; replaces G9's run-name shape (`3e4ef0ab7`) | `577beab09`, `d75a5a60b` |
| P10-sup-7002 | low (verify: note → low) | fixed: no Go cache in the mutate shard job; a standing workflow guard | `90cfdc663`, `c31d45072` |
| P10-sup-7003 | note | fixed: the `wide` input refuses empty and `-`-led elements | `5edf425f4` |
| P10-sup-7004 | note | fixed: the release shape requires an unversioned local replace | `d3cc60bd1` |
| P10-doc-7005 | note | fixed (doc) | `f16f9115a` |
| Out-of-delta deadlock (verify-b, no ID) | — | an inline `OnSurfaceChanged` observer that calls `Aggregator.Add` deadlocks the reassembly; pre-existing at `d411dbdc5`. Follow-up pull request before the release (decisions 755, 757 / 758): ID P10-conc-6505 there, fixed (section below) | `6ca6e1f9e` |

**Known rows, unchanged** (decision 759; each re-found open by the run's
verify, their dispositions as registered):

| ID | sev | known as |
| --- | --- | --- |
| P10-acl-6107 | note | `P8-619-actor-residual` (§ Phase 8, wave 2, raised, open) |
| P10-conc-6105 | note | `P8-acl-admin-entry-mark` |
| P10-conc-6108 | note | `P8-gkm-read-mark` |
| P10-conc-6110 | note | `fable-diff-a1` N4 (phase 8) |
| P10-err-6104 | low | `P8-5201-window` |
| P10-fsm-6103 | low | `P8-thread-3055-commissioning-complete` |
| P10-fsm-6106 | low | `P8-wifi-connect-refused-interface-enabled` |
| P10-test-6109 | note | `P8-reserve-acl-epoch-tests` (the `cluster/core` half) |
| P10-bound-6005 | note | `phase-9/fable-post-P1-G.md` F7 (decision 744, no fix) |
| P8-handshake-resume-established | low | as registered |
| phase-9/p2-review.md N3 | note | as registered |
| P8-bluez-release-before-removal | note | as registered |
| P8-esphome-reserve-before-lookup | note | as registered |
| P8-camera-listener-under-pub | note | as registered |
| fable-diff-a2 N3 (phase 8) | note | as registered |
| fable-diff-a2 N4 (phase 8) | note | as registered |
| P8-ota-5007-residual | low | as registered |
| P8-5201-window | low | as registered |
| P8-closure-offgrid-ceiling | note | as registered |

### Raised in the fix pull request, not decided

Notes of the Fable diff reads and the fix reports, none blocking (local
files under `phase-10/`):

| source | where | what |
| --- | --- | --- |
| `fable-diff-g4.md` N3 | `controller/commissioner/flow.go:1301-1302`, `:1335-1336` | still cite `ControllerCommissioningFlow.ts` "at b25ed960"; unchanged lines outside row 6203 — for cite-check's list |
| `fable-diff-g4.md` N1, N2 | `controller/commissioner/flow.go` | the recovered attestation panic is reported by type only and its stack is logged nowhere; a `runtime.Goexit` in the store sends nothing, so the wait ends only with ctx (unchanged) |
| `fix-g8.md` Left out | `script/clustergen/gen.go:1324` | `//nolint:funlen` on `writeDefinition` reported unused by `nolintlint` — the class of 6904, no row |
| `fable-diff-g10.md` 2–4, `fix-g10.md` Left out | `bridge/bridge.go` swap → commit | the swap-to-commit window; `commitMu` not ctx-bound; a host assembling outside the bridge voids the served commit (documented) |
| `fable-diff-g5.md` 1–4 | `cluster/camera` | the End queue keeps head-of-line order; the queue bound is per fabric; `EndLostPeer`'s held check matches the id only; a fabric removal's fan-out now waits on the host's port |
| `fable-diff-g2.md` N3, N5, N6; `fable-diff-g2b.md` N1, N2 | `node/` requestor ACL | GrantFabric's Start / CommissioningComplete ask re-entering the Aggregator unverified; an ensure may write an entry for an endpoint a later reassembly removed; a GrantFabric that calls the Aggregator on every ask recurses; the ensure after `reassembleIfBehind` is pinned by no test; `leave`'s advice is conservative |
| `fable-diff-g1.md` 2, 3; `fable-diff-g1b.md` 2, 3, 5, 6 | `internal/valueenc`, `im/subscription` | that no module encoder now answers FAILURE is inferred, not measured; a mis-tagging response writer answers FAILURE through `payload_form.go`; a host `runtime.Error` chooses its own message; the 160-byte cut can split UTF-8; the DEBUG record repeats the message key |
| `fable-diff-g3.md` N1 | `cluster/core/access_control_auxiliary.go` | a change without a request context of its own fabric in the window between a failed initial sync and the first successful one is now silent for that fabric; the comment states it (this register's commit) |

**Held back (decision 25): 0.** Counted by hand over `phase-10/rows-p10.tsv`
(59 rows: 19 `known`, 38 `new` including the coordinator rows P10F-err-6404
and P10F-fsm-6405,
2 mediums): the rows whose ID carries `-sec-` are P10-sec-6403 (fixed
`882145d0c`) and P10-sec-6502 (as the reference); the rows still open after
this pull request are the 19 known rows, already public in this register or
the phase notes, P10-fsm-6301 (a BlueZ registration order) and the
out-of-delta deadlock (a host observer's re-entry) — none an open weakness
a party on the network could use. No `heldcheck.py` was run for this phase.

### The shrinking run over the fix pull request: converged (decision 766)

The run over the fix pull request's diff only (`plan.md` §6) read
`d1ab4e970..265bda71a` (S, the head of #646, CI green) in one workflow:
four Fable units by path — `s-node` (G2, G2b, G10, G10c), `s-val` (G1,
G1b), `s-core` (G3, G4), `s-cam` (G5) — and one Opus unit `o-rest` (G6–G9,
G9b, the register texts), nothing left unread, and Fable's verify (stage 1).
Result: **0 high, 0 medium** — no unit graded a row high or medium, so the
refutation (stage 2) had no input and nothing was struck. Every P10 row the
pull request fixed was graded closed by its unit; the verify re-read both
mediums at S and found them closed (P10-err-6401:
`internal/valueenc/tripwire.go:57-77`; P10-wire-6402:
`internal/valueenc/valueenc.go:175-177`). **Review II converges at
`265bda71a`** (merged as `1134d5cd5`). The 20 rows below (2 low, 18 note; the verify counted 19) go to the
follow-up pull request with decisions 755 and 756, before the next release
(decision 766). Severities are the units'; the verify re-read the two lows
and did not raise them. The verify ran no probe; the units measured 7101 (the
values), 7102, 7202, 7301, 7401 (the wait), 7501 and 7506 by probe or run; the
rest was read; 7101's race, 7405 (e) and 7502 are inferred, 7401's deadlock is
unverified.

| ID | severity | status | where (at S) | what | disposition |
| --- | --- | --- | --- | --- | --- |
| P10S-fsm-7101 | low | fix-regression of P10-fsm-6001 (`2b08dce17`) | `bridge/bridge.go:1604` → `:1609` | the topology is served before its commit runs: for a key's first state a read in the window answers the default NodeLabel / ConfigurationVersion, which then changes; a host's `IncreaseConfigurationVersions` in the window persists the raised default over the stored value and the raise is lost (values measured by probe, the race inferred) | follow-up PR (766): fixed `e285aa0eb` (form (b), decision 769); renewed-state window accepted |
| P10S-fsm-7102 | note | fix-regression of P10-fsm-6001 | `endpoint/assembler.go:294-297`, `:339-344` | a host assembly on the same assembler between the Snapshotter's return and the bridge's `Commit` voids the commit silently; the served topology's new keys keep their defaults | follow-up PR (766): fixed `e285aa0eb` |
| P10S-conc-7103 | note | fix-regression of P10-fsm-6001 | `endpoint/assembler.go:339-361` | `retain` closes removed keys' Identify under `commitMu`; a listener that calls `Assembler.Assemble` deadlocks with it on `commitMu`, which is not ctx-bound (read, not run; a host that drives its assembler from an attribute listener only) | follow-up PR (766): fixed `8a6b4f067` |
| P10S-doc-7104 | note | fix-regression of P10-fsm-6001 | `endpoint/assembler.go:183-186`, `:191-194`, `:529-531`, `:553-558`; `endpoint/types.go:685-691`, `:744-745` | six comments still describe the commit as part of the assembly | follow-up PR (766): doc `31bb4b962` |
| P10S-test-7105 | note | new | `node/aggregator.go:1714-1716` | the ensure after `reassembleIfBehind` is held by no test (`fable-diff-g2b.md` N1) | follow-up PR (766): fixed (test) `f19875bdd` |
| P10S-doc-7201 | note | fix-regression of P10-wire-6402 (`b728687e2`) | `bridge/value_compare.go:33-35` | the `attributeReading.wire` doc does not list the mis-tagged element among the failures | follow-up PR (766): doc `d052084e0` |
| P10S-test-7202 | note | new | `internal/valueenc/valueenc.go:175-177`, `tripwire.go:13-20` | the tripwire counts panics only; a module encoder's `ErrMalformed` answers FAILURE uncounted | follow-up PR (766): fixed `718c32cae`, `ac5227e59` |
| P10S-err-7301 | note | new (residual of P10-err-6102, same at F) | `cluster/core/access_control_auxiliary.go:245-256` | in the never-applied-baseline window a fabric a context names still gets `AuxiliaryAccessUpdated` with unchanged entries | follow-up PR (766): accepted (decision 770), comment `72ce12345` |
| P10S-err-7302 | note | new (`fable-diff-g4.md` N1) | `controller/commissioner/flow.go:1105-1109` | the recovered attestation panic is reported by type only, with no log line and no stack | follow-up PR (766): fixed `a94d13eed` |
| P10S-conc-7401 | low | fix-regression of P10-conc-6601 (`345e6c134`) | `cluster/camera/fabric_state.go:86` | `MatterDropFabric` takes `deliver` unconditionally, also on every fabric addition (`node/node.go:1046`); the wait is bounded by the host port, a deadlock is unverified | follow-up PR (766): fixed `b5ff51ebc` |
| P10S-doc-7402 | note | fix-regression of P10-bound-6602 (`16d338477`) | `docs/guides/camera.md:427-430` | the guide still describes one queue bound, not the bound per fabric | follow-up PR (766): doc `c7137857c`, `4922877a1` |
| P10S-err-7403 | note | new (`fix-g5.md` Differences) | `cluster/camera/provider_gone.go:78-85` | the held check and `port.EndSession` are two steps; a host `RemoveSession` between them still gets a second end | follow-up PR (766): accepted (decision 771), CHANGELOG `4922877a1` |
| P10S-err-7404 | note | new | `cluster/camera/provider_gone.go:79`, `:87-93` | `removeSessionReport` reports removed before the store; (a) on a refused store `EndLostPeer` counts a session that stayed; (b) the held check matches the id only, not (fabric, peer) as the snapshot does (`:67-71`), so an id the host removed and upserted for another requestor meanwhile gets ended (not opened by the diff: F ended every snapshot id) | follow-up PR (766): fixed `d0a3756f1` |
| P10S-bound-7405 | note | new (`fable-diff-g5.md` 1, 2; shape decided 620, 707, 761) | `cluster/camera/provider_cap.go:262`, `:361-372`, `:395-409` | (a) one sender, one FIFO: one fabric's unanswered Ends still delay another's (no starvation, no reorder); (b) a send that never returns stops every fabric's Ends; (c) the queue holds fabrics × bound in all; (e) `Provider.MatterDropFabric` does not purge the dropped fabric's queued Ends, so they and `held[f]` outlive the fabric and a reused index starts with the old count (inferred) | follow-up PR (766): (e) fixed `0e8fc3271`; (a)–(d) accepted (decision 772) |
| P10S-doc-7501 | note | new | `ble/bluez/peripheral_linux.go:853-858`, `:1041-1058` | a superseded registration that logged a retry Warn ends without a closing record | follow-up PR (766): fixed `4d37e8ba1` |
| P10S-sup-7502 | note | new | `script/mutate/main.go:194-197`, `watchdog_unix.go:22-28` | the group cancel applies only with the watchdog on; with `-maxrss 0` an orphan can keep `cmd.Wait` blocked | follow-up PR (766): fixed `abd9f3c76` |
| P10S-doc-7503 | note | new | `CHANGELOG.md:19`; `internal/valueenc/valueenc.go:33-37` | the 6402 line and the `ErrMalformed` doc claim a context-tagged Array member as new; that case answered FAILURE at F already | follow-up PR (766): doc `5724d3000`, `4922877a1` |
| P10S-doc-7504 | note | new | `notes/parity/by_design.md:1135` | cites `internal/reportchunk/invoke.go:56-58`; the construct is at `:57-59` | follow-up PR (766): doc `4922877a1` |
| P10S-doc-7505 | note | new | `notes/parity/by_design.md:5841-5843` | BD-Matter-WebRtcRequestor-ACLThroughNode omits the install after each successful reassembly | follow-up PR (766): doc `4922877a1` |
| P10S-doc-7506 | note | new | `script/clustergen/gen.go:1324` | `//nolint:funlen` on `writeDefinition` is unused (measured by `nolintlint`) | follow-up PR (766): fixed `fa27063c0`; `nolintlint` not enabled (decision 772) |

### The follow-up pull request (decisions 755, 756, 766)

Branch `review2/p10-followup` from `main` at `6f8dcf61e` (after #647); plan
`phase-10/f/fix-plan.md` (Fable), owner answers decisions 768–772. One wave
(P10F-A): five fix units F1–F5, each followed by a Fable diff read
(`phase-10/f/fable-diff-f1.md` … `-f5.md`, F5's bounded to
`controller/commissioner/flow.go`), 0 blocking; their notes are register rows
below, no repair round (decision 774). Work after the freeze, not counted for
convergence (766): no further review run reads this diff. 22 rows: fixed 14,
doc 6, accepted 2 (P10S-err-7301, P10S-err-7403), plus the accepted residues
inside fixed rows. The out-of-delta deadlock of decision 755 takes its ID
here: **P10-conc-6505**. Each "red at `6f8dcf61e`" is the fixer's run, not
repeated by the Fable read.

`ID · severity · disposition · commit`.

| ID | sev | disposition | commit |
| --- | --- | --- | --- |
| P10-conc-6505 | — (decision 755; verify-b, no ID before) | fixed (decision 768): `OnSurfaceChanged` is delivered by `deliverSurfaceChanges` after `reassembleMu` and `announceMu` are released, one change at a time in announcement order, one deliverer at a time; a cascade queues behind the observer that caused it. Tests `TestSurfaceObserverReentersAggregator`, `TestSurfaceObserverHoldsNoNodeLock` (red at `6f8dcf61e`); `by_design.md` BD-Matter-SurfaceChange-ConfigurationVersion | `6ca6e1f9e` |
| P10-fsm-6301 | note (decision 756) | fixed: the superseded addition work defers the advertisement only while `advLost` says a later work owes it (`followAdapter`); pinned by `TestPeripheralGattRemovalDuringTheAdvertisementDropP10` (red at `6f8dcf61e` in `GO_IMAGE`). **bluetoothd trigger unverified**: whether bluetoothd ever sends `InterfacesRemoved{GattManager1}` alone (decision 772); the test asserts the port's contract only | `4d37e8ba1` |
| P10S-fsm-7101 | low | fixed, form (b) (decision 769): a key's first state is restored at assembly, its install stays in the commit; shared states (adopted, renewed, unchanged) are restored at the commit. Test `TestFirstStateServesItsRestoreBeforeCommit` | `e285aa0eb` |
| P10S-fsm-7102 | note | fixed: `AssemblePending`'s doc names one assembler, one committer; the restore of a first state is served also after a void commit (`TestVoidCommitKeepsTheFirstStateRestore`) | `e285aa0eb` |
| P10S-conc-7103 | note | fixed: `retain` returns the dropped states; the commit closes them after `commitMu` is released (`TestCommitClosesDroppedStatesOutsideCommitMu`) | `8a6b4f067` |
| P10S-doc-7104 | note | doc: the six comments name the topology's commit (three of them reworded inside `8a6b4f067` / `e285aa0eb`) | `31bb4b962` |
| P10S-test-7105 | note | fixed (test): `TestWebRTCRequestorGrantFabricReentersAfterRefusedReassembly`; red with the ensure after `reassembleIfBehind` removed (fixer's mutation) | `f19875bdd` |
| P10S-doc-7201 | note | doc: `attributeReading.wire` names the mis-tagged element | `d052084e0` |
| P10S-test-7202 | note | fixed: `encodeOn` counts an `ErrMalformed` refusal on the tripwire unless a test declared the element's bytes (`valueenc.ExpectMalformed`); the three P10 tests declare; control `TestUndeclaredMalformedElementIsCountedP10S` (red at `6f8dcf61e`); the seven TestMain lines name malformed elements (decision 773) | `718c32cae`, `ac5227e59` |
| P10S-err-7301 | note | accepted (decision 770): no code change; the comment at `cluster/core/access_control_auxiliary.go` names the over-emission in the never-applied-baseline window | `72ce12345` |
| P10S-err-7302 | note | fixed: one DEBUG record `matter.controller.commissioning.attestation_panicked` with the type and the stack, never the value (`TestAttestationStorePanicIsAFinding`, red at `6f8dcf61e`) | `a94d13eed` |
| P10S-conc-7401 | low | fixed: `Requestor.MatterDropFabric` returns without taking `deliver` when the fabric holds neither a session nor a hold (`holdsFabric`); `TestRequestorDropFabricWithoutStateDoesNotWait` (red at `6f8dcf61e`). The hold term is kept: neither needed nor sufficient for the serialisation, conservative (fable-diff-f4) | `b5ff51ebc` |
| P10S-doc-7402 | note | doc: the `evict` and `refuseSolicitOffer` docs, `docs/guides/camera.md` and the camera row of `docs/guides/limits.md` name the fabric's share of the End queue | `c7137857c`, `4922877a1` |
| P10S-err-7403 | note | accepted (decision 771): `EndLostPeer` keeps EndSession, then the session leaves; the CHANGELOG line of P10-err-6603 is softened. Residue: a host `RemoveSession` between the held check and `port.EndSession` reaches the port a second time (not counted); a host that, inside `EndSession(id)`, removes `id` and registers it for another requestor has that new session removed and counted (`removeSessionReport` removes by id; fable-diff-f4 note 4) | `4922877a1` |
| P10S-err-7404 | note | fixed: `EndLostPeer` counts on `removed && err == nil`; the held check matches `Id`, `FabricIndex`, `PeerNodeId` (`TestProviderEndLostPeerCountsOnlyRemoved`, red at `6f8dcf61e`) | `d0a3756f1` |
| P10S-bound-7405 | note | (e) fixed: `Provider.MatterDropFabric` drops the fabric's queued Ends and gives back their share (`endQueue.dropFabric`; `TestProviderDropFabricPurgesItsQueuedEnds`, red at `6f8dcf61e`). (a)–(d) accepted without change (decision 772; the shape of 620, 707, 761): one sender, one FIFO (delay, no starvation or reorder); a send that never returns stops every fabric's Ends; the queue holds fabrics × bound in all; an across-fabric eviction is charged to the victim's fabric — (d) as `fix-f4.md` lists it, the row above names (a), (b), (c), (e) | `0e8fc3271` |
| P10S-doc-7501 | note | fixed: a superseded work that logged the retry Warn ends with one Info record (`retryLog.handedOn`); `TestPeripheralSupersededRetryLogsNoHeldP10` extended | `4d37e8ba1` |
| P10S-sup-7502 | note | fixed: `goTest` gives the run its own process group whenever `watchSupported` (`TestGoTestDeadlineKillsTheGroupWithoutWatchdogP10S`, red at `6f8dcf61e`) | `abd9f3c76` |
| P10S-doc-7503 | note | doc: the `ErrMalformed` doc and the CHANGELOG line of P10-wire-6402 name the anonymous Structure member and the profile-tagged Array member as new | `5724d3000`, `4922877a1` |
| P10S-doc-7504 | note | doc: `by_design.md` L3-ContainerTypeValidation cites `internal/reportchunk/invoke.go:57-59` | `4922877a1` |
| P10S-doc-7505 | note | doc: BD-Matter-WebRtcRequestor-ACLThroughNode names the install after each successful reassembly | `4922877a1` |
| P10S-doc-7506 | note | fixed: the unused `//nolint:funlen` on `writeDefinition` is gone, generated output unchanged; `nolintlint` not enabled module-wide (decision 772; its yield unmeasured) | `fa27063c0` |

**Accepted residues and the Fable diff reads' notes** (all low / note;
decision 774). Each is read from the lines, not run, unless it says so.

| Source | row | what | disposition |
| --- | --- | --- | --- |
| decision 769 | P10S-fsm-7101 | renewed-state window: a renewed state's `served` pointer is set only at its install (`endpoint/types.go`, `stateFor`), so a write through the superseded instance between the bridge's swap and its commit does not advance the new instance's DataVersion; closing needs the commit atomic with the swap (form (a)) | accepted |
| fable-diff-f1 N1, N2 | P10-conc-6505, 7105 | the report's line `:272` is `:273`; the commit message of `f19875bdd` names the base's `aggregator.go:1714-1716`, at that commit `:1716-1718` | no repo text affected |
| fable-diff-f1 N3 | P10-conc-6505 | one caller delivers for all: under a steady stream of concurrent reassemblies one caller's `Add` / `Replace` runs everyone's observers, past its own context, and its `ensureRequestorACL` waits behind them; fail-closed, better than the base | accepted |
| fable-diff-f1 N4 | P10-conc-6505 | an `ObserveAsync` hook is queued at delivery: a change delivered after the causing call returned, with a `Stop` in between, is not queued (measured in fable-reg.md: `internal/serialqueue/queue.go:110-112`) | CHANGELOG `### Changed` words it so (`4922877a1`) |
| fable-diff-f1 N5 | P10-conc-6505 | after an observer's `runtime.Goexit` the remaining changes wait for the next reassembly's delivery; with none they are never delivered (stated in the code comment) | accepted |
| fable-diff-f1 N6 | P10-conc-6505 | under hand-over a caller's `ensureRequestorACL` runs before its change's observers, else after them; no doc promises an order | accepted |
| fable-diff-f1 N7 | P10-conc-6505 | consumers of `OnSurfaceChanged` (grep, `*.go`): openccu-loom `11546663` one test file, not read; go-ha2fabric `ff4bc65` none; go-fabric-ui `e249f74` `fabricui/events.go:343-345` (`push` only, no call back into the Aggregator) and two test files; go-fabric-server `e4c6305` none | impact: the CHANGELOG `### Changed` line |
| fable-diff-f2 N1 | P10S-conc-7103 | `Assemble`'s own commit still closes inside the assembly slot: a listener that calls `Assemble` waits on the slot until its context ends (the state before, ctx-bounded; with `context.Background()` it does not end) | accepted |
| fable-diff-f2 N2 | P10S-conc-7103 | the unlock of `commitMu` is no longer deferred; a panic in a queued restore or install would leave it locked — no panic path found | accepted |
| fable-diff-f2 N3, N4 | P10S-fsm-7102 | `AssemblePending`'s doc names only the new keys (a void commit also drops existing keys' queued restores and installs); its first paragraph still lists the restored values among what `Commit` applies | accepted (true as far as it goes) |
| fable-diff-f3 N1 | P10S-doc-7501 | closed only for a supersession inside a round that succeeds; a work superseded during its pause or in a failing round leaves at the generation check without a record | accepted |
| fable-diff-f3 N2, fix-f3 | P10-fsm-6301 | in the 6301 path a failed `RegisterAdvertisement` of the superseded work logs "failed, retrying" and leaves without retrying; the advertisement waits for the next manager addition or host `Advertise` (the base behaviour of that branch) | accepted |
| fable-diff-f3 N3 | P10-fsm-6301 | an advertising addition whose work a `GattManager1`-only removal supersedes before it ran leaves `advLost` set, and the debt waits for the next addition (the 4301 rule; the same unverified bluetoothd trigger) | accepted |
| fable-diff-f4 note 1 | P10S-conc-7401 | `holdsFabric`'s doc reads as if the wait ordered a held signal; it does not | accepted (wording) |
| fable-diff-f4 notes 2, 3, fix-f4 | P10S-bound-7405 | an End of the dropped fabric in flight, or one deferred to its SolicitOffer's response at the drop, keeps its share and is sent after the removal, so an index handed out again may start at 1 | accepted; CHANGELOG words the in-flight End, the deferred one is this row only |
| fable-diff-f4 note 5 | — (pre-existing) | neither drop clears the fabric's `HoldUnknownSignals` holds; an index handed out again inherits them until released or `MatterQuiesce` | accepted |
| fable-diff-f5 N1–N3 | P10S-err-7302 | a host `slog.Handler` that panics would panic in the deferred recover (the same trust as the four sibling sites); `debug.Stack()` is taken also with DEBUG off; the stack's argument words are addresses and sizes, never content | accepted |
