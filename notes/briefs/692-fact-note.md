# #692 fact note — CASE handshake records end by the handshake's own events (provider path)

Read at go-fabric `0704f6318` (main; `S` = `bridge/securechannel.go` there) and the #689 branch commit `5631cc2fb` (`689:` = `bridge/securechannel.go` there), matter.js `db91886c` (local HEAD), connectedhomeip `6170af84` (local HEAD). matter.js paths are under `packages/protocol/src/`. Not run: no test, no guard. Consumers grepped for `ForgetSigma1Replied|PerExchangeCaseProvider|CaseHandlerProvider|AttachCaseHandlerProvider`: openccu-loom `299ca47b`, go-ha2fabric `c6a2ad7`, go-fabric-ui `0eb60f8`, go-fabric-server `fe322ae` — no hit in any of the four.

## 1. Reference facts (matter.js decides; chip where noted)

Frame. One CASE run per opening Sigma1 (`securechannel/SecureChannelProtocol.ts:132-133` → `session/case/CaseServer.ts:62-102`). The run's state is its locals; the server object holds only `#sessions` and `#fabrics` (`CaseServer.ts:54-55`). Every end goes through `finally`: release the channel, close the unsecured session (`:97-100`), which leaves the manager's table (`session/UnsecuredSession.ts:94-102`). `exchange.send` returns only at the acknowledgement (`protocol/MessageExchange.ts:799-819`, `:846-852`); CASE sends and reads use `EXPECTED_CRYPTO_PROCESSING_TIME` = 35 s (`securechannel/SecureChannelMessenger.ts:55`, `:65`, `:83-89`, `:160-164`); a StatusReport send passes none, so 2 s applies (`SecureChannelMessenger.ts:228-244`, `MessageExchange.ts:688`, `protocol/MRP.ts:55`).

| Event | What ends, when | Peer sees |
| --- | --- | --- |
| **A. Sigma2 never acknowledged** | `sendSigma2` (`CaseServer.ts:265`) throws `PeerAckMissingError` (`MessageExchange.ts:817-819`, `:996-998`). Not at the last backoff: after `MAX_TRANSMISSIONS` = 5 (`MRP.ts:33`, `MessageExchange.ts:939-941`) a **final wait** runs first — `maxPeerResponseTimeOf` (own schedule + 35 s + 5 s, peer direction left out) minus the last interval (`MessageExchange.ts:965-992`, `MessageChannel.ts:231-249`, `MRP.ts:101-109`). A Sigma3 or ack inside that wait still completes the send (`:549-555`). Then `finally`. | No report: `hasUnackedMessage` is still true (`MessageExchange.ts:856-857`, `:463-465`; `CaseServer.ts:86-88`). |
| **B. Sigma2 acknowledged, no Sigma3** | `readSigma3` (`CaseServer.ts:277`) times out with `PeerMessageMissingError` after `maxPeerResponseTimeOf` from the read's start, i.e. from the ack (`MessageExchange.ts:895-917`): UDP own schedule + 35 s + 5 s; TCP max(30 s, 35 s) + 5 s = 40 s (`MRP.ts:90-92`). Then `finally`. | No report: `PeerUnresponsiveError` is excluded (`CaseServer.ts:94`; `peer/PeerCommunicationError.ts:40`, `:55`). |
| **C. Sigma3 fails** (decrypt, credentials, fabric id, signature: `CaseServer.ts:283-307`); also another message type read in its place (`SecureChannelMessenger.ts:95-98`) | Catch sends `InvalidParam` reliably and waits for its ack or give-up (`CaseServer.ts:94-96`, `SecureChannelMessenger.ts:170-172`), then `finally`. A peer StatusReport instead of Sigma3 throws `ChannelStatusResponseError` (`SecureChannelMessenger.ts:247-272`): no report back (`CaseServer.ts:93-94`). | `InvalidParam`, retransmitted. |
| **D. Sigma3 verified** | Session created establishing (`CaseServer.ts:314-327`), established at the Success's first transmission (`:331`; `MessageExchange.ts:830-833`). Run ends when the Success is acknowledged, **or** its ack wait is given up — same outcome, session stays (`CaseServer.ts:332-343`); then `messenger.close()` and `finally` (`:356`, `:97-100`). Over a channel without MRP no ack is awaited (`MessageExchange.ts:706`, `:799`; `session/Session.ts:368-370`): the run ends at the send. | Success; a duplicate Sigma3 while the run lives gets a standalone ack only (`MessageExchange.ts:514-524`; the early retransmission is BDX-only, `:593-596`). |
| **E. Resumption** | Session created establishing (`CaseServer.ts:177-190`); `sendSigma2Resume` waits for its ack (`:197`); `waitForSuccess` reads with the event-B timeout (`:205`); Success → established (`:206`), exchange closed (`:216`), `finally`. Ack missing, timeout, a failure report or another message: session force-closed (`:207-210`), then catch and `finally`. | Report only for "another message" (`InvalidParam`, `:94-96`); none for ack missing, timeout or a peer report. |
| **F. Sigma1 again** | Same counter while the run lives: duplicate, standalone ack, never read (`protocol/ExchangeManager.ts:353-359`, `MessageExchange.ts:514-524`). New counter, same exchange, Sigma2 unacked: flow error, logged, run goes on (`MessageExchange.ts:534-538`; `ExchangeManager.ts:429-431`). New counter after the Sigma2's ack: read as "not Sigma3" → event C. After the run ended: new unsecured session with fresh reception state, new exchange, **fresh handshake** (`ExchangeManager.ts:311-326`, `:455-489`). A Sigma3 after the end opens an exchange SecureChannel does not take (`SecureChannelProtocol.ts:138-139`, `:44-49`). | — |

matter.js sends no Busy on the CASE responder: `sendBusy` (`SecureChannelMessenger.ts:186`) has no caller under `packages/protocol/src` (grep; other packages unverified). Runs are concurrent, one per exchange.

connectedhomeip: one `CASESession` at a time, Busy for a Sigma1 while it is not `kInitialized` (`CASEServer.cpp:85-126`, cited from the 689 note, the block re-read); a response timeout aborts without a report (`CASESession.cpp:575-596`); its Sigma2 response timeout uses 30 s (`:154`, `:2645-2648`). **Not followed**: matter.js models all of it (concurrent runs, 35 s), and it is first in the order of authority.

Unverified: whether a failed run's exchange object is closed explicitly; what a second exchange on the same unsecured session does when the first run's `finally` detaches the channel; `Session.usesMrp` for BLE.

## 2. go-fabric today (provider path)

| Event | Today | Gap |
| --- | --- | --- |
| A | Tracker gives the Sigma2 up at the last backoff, no final wait (`bridge/outbound_reliable.go:1190-1196`), or drops it at 60 s (`:1182-1185`); `unsecuredReplyGivenUp` ends only an awaited resume on the provider path (`S:2421`, `S:2426`; `689:2200-2204`). Record, adapter, staked id, TCP hold stay until the adapter is reaped: TTL 60 s from the Sigma1 that began, looked at every 15 s (`node/security.go:1612-1615`, `bridge/case_provider.go:321-345`, `:128-129`). | Ends by TTL, not by the event. |
| B | Nothing: `sigma2AckedAt` was singleton-only (`S:2449-2452`). TTL. | Same. The TTL can also be *shorter* than matter.js's wait (ack at 30 s → matter.js waits to ~74 s, the reaper ends at 60-75 s). |
| C | Mirrors already: the adapter leaves its provider and returns its id (`bridge/handlers.go:1298`, `:849-858` → `case_provider.go:186-199` → `ForgetSigma1Replied`, `S:2656-2662`), the record is deleted (`S:2273-2274`), the report is sent reliably (`S:1545`). A handler error likewise (`S:676`). | None. |
| D | Record marked completed (`S:2268-2272`), session established at the Success's first send (`S:1616-1627`), TCP hold released at completion (`bridge/conn.go:449-456`). The record and the adapter then stay until the reaper. | Ends by TTL. In that span a Sigma1 again is acknowledged only or dropped (`S:1970-1972`, `S:2199-2202`), where matter.js begins afresh. |
| E | The *session's* wait is event-driven on the provider path already: wait set before the send (`S:1590`), deadline armed at the send and re-armed once at the ack (`S:1595`, `S:1750-1763`, `S:2445-2447`), settled by the peer's report (`S:1681-1697`), failed by give-up (`S:2421`), by another message (`S:1707-1713`, `S:546`) and by the deadline (`S:1758-1762`). The record (completed at the Sigma1, `S:2220-2226`) and the adapter stay until the reaper. | Record/adapter only. The resume give-up has no final wait either (same family as A). |
| F | Same bytes while the record stands: dropped (`S:531-537`). After the record's end the source's duplicate window goes only at the next sweep, which runs when a *new* source's window is made (`bridge/receive.go:413-424`, `:541-577`). | A retransmission under the old counter stays a duplicate until that sweep; matter.js takes it afresh at once. |

No hook exists for "the Success was acknowledged" on the provider path; the two call sites that carry the events survive #689: `bridge/ackpump.go:712` (give-up, expiry) and `bridge/receive.go:294-295` (ack).

## 3. Design

**Where.** The decision lives in the router (`securechannel.go`): the events are tracker and clock knowledge, and `CaseHandlerProvider` is a public func type that may return any `CaseHandler` (`S:232`). The execution reaches the adapter through its existing unexported `detach` (`handlers.go:657-659`, `:798-802`). No new public API; `PerExchangeCaseProvider` needs none.

**The rule (one predicate, evaluated at every event).** A record is over when no reply of its handshake is tracked (`holdsUnsecuredExchange`, `outbound_reliable.go:768-777`) and:
1. completed by Sigma3 → over;
2. completed by resumption → over once no session waits for the Success on its key (`takeAwaitedResume` succeeded or nothing waits, `handlers.go:769-779`); a host that installs established (`completesEstablishment` false, `:761-765`) has no wait → as 1;
3. in progress → over at its deadline.

**Events that evaluate it:** `unsecuredReplyAcknowledged` (D ack, and stamps B's re-arm); `unsecuredReplyGivenUp` (D give-up; A arms the final wait instead of ending); after `handleCase` sent a reply that is not tracked (TCP: D ends at the send) or could not send it (`S:1599-1615`); after every end of a resume wait — `settleAwaitedResume`, `endAwaitedResume`, the resume deadline's expiry (`S:1681`, `S:1771`, `S:1758`); the record's own deadline.

**Deadline — eager, one per record, on `b.clk()`** (precedent: `armAwaitedResume`, `handlers.go:736-749`). Invariant: every record has exactly one armed deadline, so none outlives it whatever the host's reaper does.
- Sigma2 sent, UDP: `caseSigma3Wait(false) + unsecuredEntryLifetime` (the no-event bound for a Sigma2 evicted from the table — the shape `armResumeDeadline` already uses, `S:1754-1757`).
- Sigma2 acknowledged: re-armed once to `caseSigma3Wait(false)` from the ack (event B).
- Sigma2 given up or expired: re-armed to the final wait, `caseSigma3Wait(false)` minus the last retransmission interval (event A, `MessageExchange.ts:968-978`). The tick result must carry that interval (`outboundTickResult`, `outbound_reliable.go:1138-1143`); if it cannot, use the full `caseSigma3Wait(false)` and record the over-hold of one interval — do not guess the interval.
- Sigma2 sent, TCP: `caseSigma3Wait(true)` = 40 s.
- Completed: `unsecuredEntryLifetime` (bound for a Success evicted from the table).
- Expiry of an in-progress record = timeout: no report (events A, B).

**What "end" does** — the shape of `abortFabricHandshakes` (`S:2059-2073`), which is on the provider path today:
1. under `b.mu`: delete the record only if `seq` and `completed` are unchanged (the CAS of `endSigma1Record`, `S:2370-2374`), stop its timer;
2. in progress only: `releaseCASEHandshakeEverywhere` + `abandonHandshakeReplies` (`S:2376-2379`);
3. the adapter leaves its provider: `handshakeFailed()` for an unfinished one (returns the staked id), a new sibling for a completed one (no id returned: `handlers.go:835`). The eviction hook then calls `ForgetSigma1Replied` (`case_provider.go:194-198`), a no-op on the already-ended record.
4. prune the source's duplicate window when no other exchange of that source is live (event F; `receive.go:541-577` does it for all sources) — or record the lazy sweep as a difference.

The adapter must go with the record, not wait for the TTL: an adapter left in the provider answers a copy of its Sigma1 with the old Sigma2 (`BD-Matter-CASE-Sigma1RepeatedWhileInProgress`) and would revive a handshake matter.js has ended.

**Step-value discipline.** The end acts on the adapter the Sigma1's own step ran on: put it on the record in `sigma1BeganHandshake` from `step.handler` (`S:2188`, `S:1992-2006`; `689:1952`). Do not call the provider at the end: `Resolve` builds an adapter for an unknown key (`case_provider.go:105-112`) and a public provider may answer several keys with one handler. Timer closures capture `(key, seq)` and CAS.

**`markSigma1Replied` / duplicate Sigma1.** Unchanged while the record stands. After the end a Sigma1 on the key makes a new record and a fresh adapter — matter.js's fresh handshake (F). The cross-key replay check (`S:1973-1977`) no longer sees an ended record's hash; matter.js has no such check, so no reference loss, but say so in the entry.

**`ForgetSigma1Replied` and the TTL.** Keep both. The reaper stays the owner of adapters whose Sigma1 never began a handshake and the backstop for everything else; `Forget`/`Reset` keep working. `ForgetSigma1Replied` deletes by key without a CAS (`S:2639-2643`) — existing behaviour, see risk R1.

**From the removed code** (`git show 0704f6318:bridge/securechannel.go`):
- Resurrect: the predicate's shape (`sigma1RecordOver` `S:2343-2362`), the CAS end (`endSigma1Record` `S:2368-2380`), the two hooks (`unsecuredReplyGivenUp` `S:2418-2435`, `unsecuredReplyAcknowledged` `S:2442-2455`), `sigma2AckedAt`/`answeredAt`/`overConn` as inputs of the deadline, `caseSigma3Wait` (kept by #689, `689:2246`).
- Must differ: (1) no `runBySingleton` gate; (2) a resumption ends with its *wait*, not at the Sigma2_Resume's ack (`S:2318-2324` admits matter.js holds longer; ending at the ack would run `endAwaitedResume` through `abandonHandshakeReplies`, `S:1098`, and close the session being resumed); (3) deadlines are timers — the removed ones were read only in the sweep and in `sigma1RecordHeld`, while `resolveCaseContinuation` reads the map directly (`S:305-307`), so a Sigma3 after the deadline still reached the handler; (4) a give-up of the Sigma2 arms the final wait instead of ending (`S:2432` ended at once); (5) the end drops the adapter; (6) one delete helper for all sites that delete a record, so the timer stops with it (`S:2106`, `S:2063`, `S:2274`, `S:2373`, `S:2642`).

## 4. `notes/parity/by_design.md` (line numbers at main; #689 shifts them)

- `BD-Matter-CaseHold-BoundedByEvictionOnly` (`:3066-3084`): the divergence closes. The hold of an abandoned Sigma1 ends at the responder's own wait (40 s over TCP), where matter.js releases the channel (`CaseServer.ts:99`). Rewrite as that, keep the sentence that an eviction releases it too; the title no longer holds.
- `BD-Matter-CASE-Sigma1OverCompletedAcknowledgedOnly` (`:9453`): replace "through a provider until the provider lets the handshake's adapter go, its TTL" and "for the rest of the adapter's TTL, which is past the point where matter.js would begin afresh" by the event rule. Its "unverified" TCP sentence is now read: no ack is awaited without MRP (`MessageExchange.ts:706`, `:799`, `Session.ts:368-370`). The recorded divergence (a Sigma1 or Sigma2_Resume that passes the receive rules is acknowledged, not answered with `InvalidParam`) stays, with owner decisions 51 and 70.
- `BD-Matter-CASE-EvictedSigma2HoldsSingletonRecord` (`:9459-9461`, deleted by #689): returns without the singleton, for Sigma2 and Success: an evicted reply has no event; the record ends at the deadline armed at its send. Module's own, no register row.
- `BD-Matter-CASE-ResumeWaitSigma1Copies` (`:9808`): "while the Sigma1's record lives (a provider's adapter)" becomes "for the whole wait".
- New entry — give-up without the final wait: the tracker gives up at the last backoff (`outbound_reliable.go:1190-1196`), matter.js after the final wait (`MessageExchange.ts:965-992`). Mirrored for the Sigma2 by the deadline; not for the Success, a failure report and (decision D3) the Sigma2_Resume. Residue: a standalone ack inside the final wait does not restart the Sigma3 wait here, the entry being gone. Who sees it: nobody for Success and failure reports (the record ends seconds earlier).
- If step 4 of "end" is not built: one sentence in the rewritten `:9453` entry on the lazy window sweep.
- No *Ahead of matter.js* row, no findings row found (`notes/parity/matter_behaviour_findings.md` grepped for `692`, `CaseHold`, `TTL`).
- Also stale after the change: `docs/guides/limits.md:35-36` ("until the provider's adapter goes"); `case_provider.go:30-42`, `:211-219` (the "Mirrors matter.js … GC" sentence is not what `CaseServer.ts:54-55`, `:97-100` show — reword from this note); `S:2645-2655`; `conn.go:345-346`; `receive.go:579-585`; CHANGELOG `### Changed`.

## 5. Acceptance checks

Templates: the deleted tests at `0704f6318` (`bridge/case_singleton_record_end_test.go`, `case_sigma3_after_completion_test.go`), run through `PerExchangeCaseProvider` + `SetOnEvict`, fake clock.
1. Completed, Success acknowledged: record gone, adapter gone (`Active()` 0), session alive, staked id not returned.
2. Completed, Success given up / expired: same.
3. Completed over TCP: ends at the send.
4. Completed, Success evicted from the table: ends at 60 s, not before.
5. Sigma2 acknowledged, no Sigma3: ends at `caseSigma3Wait(false)` from the ack; one tick earlier a Sigma3 still completes; after it a Sigma3 is acknowledged only and reaches no handler; id returned; no report sent.
6. Sigma2 given up: record still there; a Sigma3 inside the final wait completes; ends at the final wait.
7. Sigma2 over TCP, no Sigma3: ends at 40 s and the connection's hold is released.
8. Sigma2 evicted from the table: ends at the at-send bound.
9. Resumption: record stands through the wait; ends at the peer's Success (session established), at a failure report, at the deadline, at the Sigma2_Resume's give-up, at another message (session closed in each of those four); ending never closes an established session.
10. Sigma1 again after an event-driven end: fresh adapter, fresh Sigma2 (not the old bytes), one new record.
11. Record replaced by a Sigma1 over it: the old record's deadline ends nothing (CAS).
12. `Forget`, `Reset`, the reaper, `boundSigma1Records`, `abortFabricHandshakes` and `Stop` leave no armed timer.
13. A custom provider returning one shared handler for every key (the R3/R4/R5 tests): the end of one key ends that key's record only.
14. `-race`: ack vs give-up vs deadline on one record; deadline vs a Sigma3 in dispatch (see R2); end vs a Sigma1 on the same key (R1); provider reaper vs event end. `make race` on `./bridge/... ./node/...`.
15. `cover-check`, `reachability`, `cite-check` move; `make ci` and `make ci-net` before the pull request.

chip-tool / Go-TH. Wire bytes do not change on the happy path, and composition and FeatureMap do not move: no fixture run. But every case opens CASE or resumes, so the suite and the `gocert` legs must be green on the pull request (whether `chiptool.yml`'s `code touched` job selects them for a `bridge/` change was not read — check its `groups` step, `.github/workflows/chiptool.yml:159`). Visible timing changes: a handshake abandoned after the Sigma2's ack ends at ~44 s (`docs/guides/limits.md:35`) instead of 60-75 s; a TCP hold at 40 s; a Sigma1 on a finished key begins afresh at once.

## 6. Risks and decisions for the owner

Risks (implementer and the Fable diff read):
- **R1** — between the CAS delete and the adapter's drop a Sigma1 can begin a handshake on the same key; `ForgetSigma1Replied` then deletes the new record by key. The same window exists today in `abortFabricHandshakes` and the reaper; events make the path frequent. Needs a `-race` test; the worst outcome must be one failed handshake that retries, never a session on freed state.
- **R2** — deadline vs Sigma3 in dispatch: `releaseStakedID` and `processSigma3` both take `a.mu` (`handlers.go:833-840`, `:1274-1323`), so an id can be returned and a session then established under it. Same window today with the reaper. Recommended: an `ended` mark on the adapter set in that critical section; a Sigma1 or Sigma3 on an ended adapter fails closed. How the session manager treats a returned stake was not read (unverified).
- **R3** — without the final wait (D3 option c) a slow initiator regresses against today: its Sigma3 arriving after the tracker's give-up (seconds) completes today (TTL 60 s) and would not afterwards.
- **R4** — timers under the fake clock; lock order (`b.mu` never held into adapter or provider calls, as `S:2059-2073`).

Decisions (wizard, recommendation first):
- **D1 — the adapter goes with the record** (recommended) vs. only the router's record ends and the adapter waits for the TTL. Best architecture: one lifetime for one handshake, as matter.js's run; the alternative leaves keys and a staked id behind an ended handshake and lets a Sigma1 copy revive it.
- **D2 — TTL as a pure backstop, above the longest event deadline** (recommended; the CASE TTL derived from the bridge's own bound through `internal/bridgeseam`, held by a test) vs. keep 60 s (the reaper pre-empts the slow tail and the divergence stays recorded) vs. the reaper skips begun entries. Best architecture: the events decide, the backstop never does; a derived value, not a second constant.
- **D3 — final wait after a give-up: Sigma2 only** (recommended) vs. Sigma2 and Sigma2_Resume vs. none. Sigma2 is where the initiator's heavy work sits and where R3 bites; the resume give-up closes a session (F-b25ed960-38) and is better moved in its own change, recorded until then.
- **D4 — no public end-of-handshake hook for custom providers** (recommended) vs. adding one. A custom provider gets no failure signal today either; a hook is public API in a release-bound security change and can follow with a concrete embedder need.

## Owner decisions (2026-12-04)

- D1: the adapter ends with the record (one lifetime per handshake).
- D2: the TTL is a pure backstop above the longest event deadline, derived through internal/bridgeseam and held by a test.
- D3: the final wait after a give-up applies to Sigma2 only; Sigma2_Resume stays out (its own change, recorded as a divergence).
- D4: no public end-of-handshake hook; the end goes through the adapter's unexported `detach`.
- #692 is in release v0.34.0.
