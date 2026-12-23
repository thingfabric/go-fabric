# #689 fact note — removing the singleton PASE/CASE slots

Read at go-fabric `0704f6318`, matter.js `db91886c` (= `parity/schema.json:7`, local HEAD), connectedhomeip `6170af84` (local HEAD). `S` = `bridge/securechannel.go`. Not run: no test, no guard.

## Verdict

Removal is behaviour-neutral for production: **yes**.
- The slots hold only noops (`bridge/bridge.go:1036-1037`); the only writers are `bridge/singleton_handlers_internal_test.go:24-74`. Production wires providers only (`node/security.go:713-715`, `node/commissioning.go:508-511`).
- A noop never begins or completes a handshake: it returns `ErrCaseHandlerMissing`/`ErrPaseHandlerMissing` (`S:104-131`), `sigma1Began` is false for an error that is not `sigma.ErrSessionState` (`S:2237-2240`), the record is forgotten (`S:2203-2205`). So no production record has `bySingleton` or `completed.bySingleton` set, and every `runBySingleton()` gate is false.
- It is **not** neutral for the in-package tests: a singleton record ends by its own events, a provider record only at `ForgetSigma1Replied` (`S:2343-2346`, `S:2656`).

## 1. Singleton-only code: dead vs port

| Code | What it does | After removal |
| --- | --- | --- |
| `S:2449-2452` | stamps `sigma2AckedAt` on a singleton record in progress; only reader is the Sigma3 wait in `sigma1RecordOver` (`S:2355-2356`, `S:2432`) | dead. The provider path has no equivalent and does not need one for neutrality: its record ends with the adapter (`bridge/case_provider.go:186-199`, `:233-248`, reaper `:321`) |
| `S:2211-2219`, `caseHandlerSwappedSince` `S:278-284`, `endHandshakeOfReplacedHandler` `S:2012-2024`, `caseHandlerGen` | ends a handshake whose singleton handler was replaced while it judged the Sigma1 | dead: the generation never moves. `AttachCaseHandlerProvider` (`S:238-242`) ends no record today; not part of #689 |
| `runBySingleton` `S:2141-2143`, `completedSigma3.bySingleton` `S:2506-2510`, call sites `S:676`, `S:2210`, `S:2225` | gate for the event-driven record end | dead. `completedSigma3` can become a bare marker (`rec.completed != nil` is still read: `S:2515-2520`, `S:2001`) |
| `sigma1RecordOver` `S:2343-2362`, `endSigma1Record` `S:2369-2381`, `endOverSigma1Records` `S:2385-2404`, fields `answeredAt`/`overConn`/`sigma2AckedAt` `S:2134-2136` | event-driven end: success report acked/given up, Sigma3 wait, Sigma2 give-up | dead. `sigma1RecordHeld` (`S:2282-2295`) reduces to "record exists"; callers `bridge/receive.go:542`, `:587` |
| `unsecuredReplyGivenUp` `S:2418-2435`, `unsecuredReplyAcknowledged` `S:2442-2455` | singleton record end at give-up / ack | keep only `endAwaitedResume` (`S:2421`) and `armResumeDeadline` (`S:2445-2447`); callers `bridge/ackpump.go:712`, `bridge/receive.go:295` |
| `paseWindowClosed` `S:341-352` | a non-noop singleton counts as an acceptor | singleton clause dead; `provider != nil \|\| win == nil → false`, else `!win.IsOpen()` |
| `awaitingResumeAdapter` `S:1720-1733` | falls back to the singleton | nil unless provider set and record held |

**Must stay (not singleton-only, although the comments say "singleton"):**
- `sigma3OfCompleted` branch `S:658-669`: the outcome comes from the adapter (`bridge/handlers.go:1290`), not from the slot.
- Step-value discipline `caseStepTaken`/`sigma1Step`/`sigma3Step` (`S:2522-2625`), `sigma3EstablisherOf` (`S:1632-1650`), the `awaitResumeSuccess` prev-wait at `S:1590-1594`: `CaseHandlerProvider` is public (`S:232`) and may return one handler for several keys, so the shared-handler hazard (R3-sec-3404, R4-sec-4401/4402, R5-sec-5101/5103) outlives the slot.
- `caseSigma3Wait` `S:2486-2502`: still used by `armResumeDeadline` (`S:1754`).
- Resumption recorded as completed at its Sigma1 (`S:2220-2226`); `sigma3Handled` (`S:2261-2274`); `abortFabricHandshakes` (`S:2040-2079`).

**Nothing has to be ported for neutrality.** The event-driven record end is the closer mirror of matter.js (section 3) but runs only in tests today; putting it on the provider path would change production behaviour and is a separate decision, not #689.

## 2. Tests

`bridge/case_singleton_record_end_test.go`
- Delete: `TestSingletonUnfinishedHandshakeEndsAtTheSigma3Wait` (3 subtests, `:112`), `TestSingletonCompletedRecordEndsAtItsAcknowledgement` (`:204`), `TestSingletonRecordEndsAtTheGiveUpOfItsReply` (`:274`).
- Port: `TestSingletonHandshakeErrorEndsItsRecord` (`:78`) — a Sigma3 the handler fails with an error ends the record (generic, `S:2272-2273`). It reads `b.caseHandler` at `:82`.
- Split: `TestSingletonResumedHandshakeEndsWithItsAcknowledgement` (`:40`) — port "resumption is recorded as completed at its Sigma1, one session installed"; the end at the acknowledgement is singleton-only.

`bridge/case_sigma3_after_completion_test.go`
- Delete: `TestSingletonCompletedRecordEndsWithItsHandler` (`:476`), `TestSingletonCompletedHandshakesHoldNoWindows` (`:647`), `TestAttachCaseHandlerEndsTheReplacedHandlersHandshakes` (`:719`); in `TestSingletonCompletedRecordEndsWithItsSuccessReport` (`:577`) the two singleton subtests (`:579`, `:598`).
- Keep the provider case, drop the singleton row: `TestSigma3AfterCompletionChangesNothingAboutTheSession` (`:253`), `TestSigma3AfterCompletionKeepsTheSuccessReportPending` (`:426`), `TestSigma1ThatBeginsNothingKeepsACompletedHandshake` (`:512`), `TestSigma1AgainAfterCompletionBeginsAfresh` (`:806`), the subtest "acknowledged, through a provider" (`:617`, rename its parent). `TestSigma3RetransmissionKeepsNoRecordAlive` (`:365`) is provider-only already.
- Port: `TestSigma3OfACompletedHandshakeIsAcknowledgedOnly` row "through the singleton handler, its record ended" (`:319`) — a Sigma3 on a key whose record is gone, as "through a provider, its adapter reaped"; `TestSigma1AgainAfterCompletionBeginsAfresh` subtest "over TCP, through the singleton handler" (`:862`) — the connection hold is taken by the Sigma1 and released by the failed Sigma3.
- Helpers: `completeCASE`/`beginCASE` lose `viaProvider` (`:59`, `:74`, `:102-109`).

Unverified: whether another file already pins a "port" item on the provider path. The other ~30 files were counted, not read.

## 3. References

matter.js at `db91886c`, `packages/protocol/src/session/case/CaseServer.ts`:
- One CASE server run per opening Sigma1: `SecureChannelProtocol.ts:132-133` → `onNewExchange` `:62-103`. No singleton slot, no generation, no Sigma1 record.
- Lifecycle by the handshake's own events: `sendSigma2` `:265`, then `readSigma3` `:277`; `sendSuccess` `:331`; resumption `sendSigma2Resume` `:197`, `waitForSuccess` `:205`, force close on error `:209`; `finally` detaches and closes the unsecured session `:97-101`; without an error report on a closing exchange or one that is owed an ack `:84-88`.
- Not re-read at `db91886c`: `MessageExchange.ts`, `MRP.ts`, `SecureChannelMessenger.ts`, `UnsecuredSession.ts`. The removed comments cite them at `db021da0`/`b25ed960`.

connectedhomeip at `6170af84`:
- `CASEServer` runs one `CASESession`; a Sigma1 while it is not `kInitialized` gets a Busy report (`src/protocols/secure_channel/CASEServer.cpp:85-126`); re-armed on error and on establishment (`:208-223`).
- A response timeout aborts the establishment (`CASESession.cpp:575-585`, `:587-596`); in `kSentSigma2` only Sigma3 or a StatusReport is taken (`:2566-2581`).
- The removed slot never mirrored chip's single session: it sent no Busy.

Citations:
- **Stay** (their functions stay): `handleSigma1` doc `S:2172-2182`; `resolveCaseContinuation` `S:300-303`; `resolvePaseContinuation` `S:320-322`; `abortFabricHandshakes` `S:2031-2038`; `endsAwaitedResume` `S:1705-1706`; `armResumeDeadline` `S:1737-1741`; `caseSigma3Wait` + constants `S:2457-2485`.
- **None moves to provider code**: the provider path does not implement what they describe.
- **Go with the code**: `sigma1RecordOver` doc `S:2297-2342`; the "Mirrors matter.js" sentence in `unsecuredReplyGivenUp` `S:2413-2417` (it justifies the record end, not `endAwaitedResume`); the citations in the deleted tests.
- **Reword**: `caseSigma3Wait` doc (`S:2457-2463`, `S:2470-2485`) names the wait for Sigma3; its remaining caller is the wait for the resumption's Success. Reference text, so by fact note.
- **Stale after removal**: `sigma3Handled` doc `S:2254-2258`; `bridge/receive.go:581-585`; `resolve*` docs `S:201-204`, `S:244-262`; comments `S:660-661`, `S:1592`, `S:1636`, `S:2525`; `bridge/bridge.go:492-495`, `:646-650`.
- `notes/parity/by_design.md`: `BD-Matter-CASE-EvictedSigma2HoldsSingletonRecord` (`:9459-9461`) loses its subject and its pins; `BD-Matter-CaseHold-BoundedByEvictionOnly` (`:3076-3082`) and `BD-Matter-CASE-Sigma1OverCompletedAcknowledgedOnly` (`:9453`) drop their singleton clauses. What is left is the provider lifecycle: the record ends at the adapter's eviction, where matter.js ends at `CaseServer.ts:97-101`.

## 4. Acceptance checks (security path)

1. No provider, or a provider returning nil: every PASE and CASE opcode fails with `ErrPaseHandlerMissing`/`ErrCaseHandlerMissing`, no record, no reply (`S:205-216`, `S:264-276`); pinned on the provider path (`bridge/securechannel_noop_test.go` uses the singleton attach 5 times).
2. Sigma1 replay and duplicate handling unchanged: `markSigma1Replied` (`S:1967-1987`) and `sigma1BeganNothingOverRecord` untouched; a Sigma1 that begins nothing over a record is acknowledged only (`S:2199-2202`).
3. A Sigma3 without a begun record reaches no handler, and the provider is not asked (`S:304-313`); a Sigma3 of a completed record is acknowledged only (`S:640-642`).
4. A failed Sigma3 deletes the record; an established one marks it completed, also at a Sigma2_Resume (`S:2261-2274`, `S:2220-2226`).
5. A provider record ends only through `ForgetSigma1Replied`, which also releases the connection hold and the pending replies (`S:2656-2662`), and through `boundSigma1Records`/`abortFabricHandshakes`.
6. Session, route and SessionParameters still come from the step, never read back from the handler; the R3/R4/R5 tests are ported with a provider that returns one shared handler for every key, not deleted.
7. `paseWindowClosed`: closed window and no provider refuses; a provider attached does not (`bridge/pase_window_closed_test.go`).
8. Test migration: `attachPaseHandler(h)` equals `AttachPaseHandlerProvider(func…{return h})` (same resets, `S:189-199` vs `singleton_handlers_internal_test.go:24-38`). `attachCaseHandler(h)` does **not** equal a constant provider: no event-driven record end, no record end on re-attach (`singleton_handlers_internal_test.go:49-74`). Tests asserting "no handshake state" after an acknowledgement need `PerExchangeCaseProvider` + `SetOnEvict` + `Forget`/reap, or the assertion goes.
9. `make race` on `./bridge/...`; `cover-check`, `reachability`, `cite-check` snapshots move.

## Open (owner, not #689)

After removal no code ends a CASE record by the handshake's own events; the provider TTL is the only lifecycle, further from matter.js `CaseServer.ts:97-101` than the deleted test-only path. Port the event-driven end onto the provider path, or keep the recorded divergence?
