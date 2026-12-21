# Fact note — TC-TSTAT-4.3 step 4a against the host-clock suggestions; citation read

- Date: 2026-12-21 (Fable, reference read; nothing run, no harness, no wire capture)
- go-fabric `followup/2026-12-21-suggestions-gkm` @ `195ac9a88`
- matter.js @ `effbe2151` (older lines via `git show b25ed960:`)
- connectedhomeip @ `6170af84` (harness commit) and `043d5633` (next harness commit)
- The specification was not read (not available). Every statement about it is
  marked as such.

"Measured" below means: read at the line named. "Inferred" means: concluded
from those lines, not observed in a run.

## Part 1 — TC-TSTAT-4.3 step 4a

### (a) What the case checks, and its gating

`src/python_testing/TC_TSTAT_4_3.py` at `6170af84`:

- Case PICS: `["TSTAT.S", "TSTAT.S.F08", "TSTAT.S.F0a"]` (`pics_TC_TSTAT_4_3`).
- Step 3 (`:169-175`): `has_valid_time = True`; only under
  `pics_guard(check_pics("TIMESYNC.S.A0000"))` it reads
  `TimeSynchronization.UTCTime` on **endpoint 0** and sets
  `has_valid_time = False` when the value is null/None.
- Step 4a (`:177-196`), only when `has_valid_time` is false: reads
  ActivePresetHandle, picks another preset, sends AddThermostatSuggestion
  (EffectiveTime = TH's now, 30 min) with `expected_status=Status.InvalidInState`.
- Step 4b (`:198-210`), under `TIMESYNC.S.C00.Rsp`: SetUTCTime, must succeed
  ("Thermostat suggestions feature needs UTCTime", `:210`).
- Else (`:211-215`): steps 4a and 4b are skipped.
- The case's own texts: step 3 "TH checks if the Thermostat does not have a
  valid UTC time", step 4a "Verify that the AddThermostatSuggestion command
  returns INVALID_IN_STATE". The description is "3.1.5 [TC-TSTAT-4-3]" (a
  test-plan number). **The case cites no specification section.**
- `043d5633`: the only change to the file is step 1 losing
  `is_commissioning=True` (`git diff 6170af84 043d5633`). Steps 3/4a/4b are
  unchanged.

### (b) Does the reference daemon run step 4a?

Measured:

- The thermostat is endpoint 15: `internal/chiptool/testdata/pics/ep15.txt`
  has `TSTAT.S=1`, `TSTAT.S.F08=1`, `TSTAT.S.F0a=1` (`:1971`, `:2071`,
  `:2073`) and `TIMESYNC.S.A0000=0` (`:1910`).
- The harness hands a bridged endpoint the **union** with the root slice
  (`internal/chiptool/familyrun_test.go:343-358`); `ep0.txt` has
  `TIMESYNC.S=1`, `TIMESYNC.S.A0000=1`, `TIMESYNC.S.C00.Rsp=1` (`:1909`,
  `:1910`, `:1923`). So the step-3 guard is true and UTCTime is read.
- The module's UTCTime is null only while Granularity is NoTimeGranularity
  or before the Matter epoch (`cluster/core/time_synchronization.go:109-119`,
  `:202-206`); by default the host clock is the source
  (MillisecondsGranularity, `:196-199`). `examples/reference-bridge/*.go`
  has no `PlatformTime` setting (grep, non-test files).
- `chip-cases.golden.json:2433-2437`: TSTAT/4.3 `steps 19, stepsSkipped 4`;
  the branch does not touch `internal/chiptool/` (`git diff main...HEAD --stat`).

Inferred: on the reference daemon UTCTime is non-null, `has_valid_time`
stays true, 4a and 4b are skipped, and the change does **not** turn
TSTAT/4.3 red. Not run here. The golden's 4 skipped steps were not
attributed: 4a and 4b are two; the other two are unverified (the framework
has two "**** Skipping" log sites, `matter_testing.py:2189` and
`runner.py:176`, which may count each skip twice — unverified).

Where it would be red (inferred):

1. A node whose TimeSynchronization serves UTCTime null while the host clock
   reads >= 2025 (host clock declared no time source, before SetUTCTime):
   step 4a gets SUCCESS instead of INVALID_IN_STATE.
2. A host clock in [2000, 2025): UTCTime is non-null, 4a is skipped, and the
   later steps that expect success get INVALID_IN_STATE.

### (c) What time chip's server gates on

- `ThermostatClusterSuggestions.cpp:173-178` at `6170af84`: "If time is not
  synced, return INVALID_IN_STATE" — the test is
  `System::Clock::GetClock_MatterEpochS(...) != CHIP_NO_ERROR`. Same lines at
  `043d5633` (the diff there only changes the preset lookup, `:180-186`).
- `src/system/SystemClock.cpp:284-306`: `GetClock_MatterEpochS` reads
  `SystemClock().GetClock_RealTimeMS` and converts to the Matter epoch.
- Linux: `src/platform/Linux/SystemTimeSupport.cpp:53-66` —
  `gettimeofday`, `CHIP_ERROR_REAL_TIME_NOT_SYNCED` below
  `CHIP_SYSTEM_CONFIG_VALID_REAL_TIME_THRESHOLD` = 946684800, 2000-01-01
  (`src/system/SystemConfig.h:682`).
- chip's UTCTime attribute is a different predicate: null while
  `mGranularity == kNoTimeGranularity`, else the system clock
  (`TimeSynchronizationCluster.cpp:255-267`); granularity starts NoTime
  (`:355`) and the default delegate sets Milliseconds when the system clock
  reads, unless `GetSimulateNoInternalTime()`
  (`DefaultTimeSyncDelegate.cpp:42-56`).

So chip's thermostat gates on the **platform real-time clock** (threshold
2000), not on the TimeSynchronization cluster's UTCTime or Granularity.
Inferred: chip's own app with "simulate no internal time" on a host with a
valid clock would answer SUCCESS in step 4a; the case passes on chip because
its CI app has a non-null UTCTime (4a skipped) or no clock at all.

### (d) ADR 0037

- matter.js at the pin: `hasSynchronizedTime` is
  `Time.nowMs >= EARLIEST_SYNCHRONIZED_TIME_MS` (`ThermostatServer.ts:689-691`,
  constant `:67`); its doc (`:673-688`) says "Without synchronized time
  AddThermostatSuggestion fails with INVALID_IN_STATE" and cites § 4.3.4.3.
  The file names no TimeSynchronization at `effbe2151` (grep: no hit).
  `ThermostatSuggestionsTest.ts:798-809` asserts the state step 4a tests:
  a node with a TimeSynchronizationServer whose `utcTime` is null accepts
  AddThermostatSuggestion and the entry becomes current.
- matter.js before: at `b25ed960` `hasSynchronizedTime` (`:701-707`) was
  "UTCTime of a TimeSynchronization cluster on the node when there is one,
  otherwise the host clock >= 2025" — exactly option (3) — with a reaction on
  `utcTime$Changed` (`:2356-2357`).
- Why it changed: commit `33a4f081e` (#5112, 2026-12-04, "fix(node): use the
  host clock for thermostat suggestions", fixes #5064): the reaction ran
  synchronously in the transaction that changed UTCTime and failed with
  synchronous-transaction-conflict while a command held the thermostat. A
  runtime bug fix. **No ecosystem (Apple/Google/Alexa) is named.**
- Condition 1 (mandatory requirement, shown by a spec section **and** the
  case): not met on the evidence available. matter.js does return the
  status code; what differs is the predicate "time synchronised". Whether
  the specification ties that predicate to the node's UTCTime attribute is
  not shown: the case cites no section, the specification was not read, and
  chip's server does not implement that tie (c).
- Condition 2 (interop reservation): does not block — not an ecosystem
  adaptation.
- Condition 5: not a security path.

### Verdict

**(2): ADR 0037 is not shown to apply; matter.js's time base stays** (owner
decision 2026-12-20, A1). The cert run of the reference daemon stays green
(4a/4b skipped, inferred from (b), not run). Step 4a is a recorded
divergence for one configuration only — a node that serves UTCTime null
while its host clock is valid — and the entry should say that chip's own
server has the same gap between its gate and the case's read (c).

Option (3) is the shape that passes the case in every configuration and is
what matter.js itself did at `b25ed960`; matter.js dropped it for a
transaction bug this module does not have. It is the stronger design for a
node that owns its TimeSynchronization (one time per node; after SetUTCTime
with an offset the node's UTC and the suggestions' clock differ here). But
it reverses A1 and contradicts matter.js's test `:798`, so it is an owner
wizard, not an assumed decision. Until then the seam covers it: a host
whose clock is no time source sets `ThermostatConfig.SuggestionTime` to
`TimeSynchronization.MatterEpochSeconds` and calls `ReevaluateSuggestions`.

## Part 2 — finished text against the references

| Where | Claim | Result |
| --- | --- | --- |
| `controller/commissioner/network.go:440-441` | matter.js compares scan results by network name only, `ControllerCommissioningFlow.ts:1957-1958` at `effbe2151` | correct (`find(({networkName: scanned}) => scanned === networkName)`) |
| `network.go:438` | "the Thread scan of :1822-1859" | **wrong at effbe2151**: those lines are the Wi-Fi path there; the Thread scan is `:1935-1970`. The line is older text at the file header's pin (`db91886c`, `:29-30`); the comment now mixes two pins without saying so. Either re-cite at `effbe2151` or name the pin. `db91886c` not re-read. |
| `network.go:520-525` | chip `GenericThreadStackManagerImpl_OpenThread.hpp:668` at `6170af84`, `Encoding::BigEndian::Get64` of `mExtendedPanId` | correct |
| `network.go:524-525` | `cluster/core/network_commissioning_thread.go` `scanResult` encodes the same | correct (`scanResult` `:521`, `binary.BigEndian.Uint64(xp)` `:534`) |
| `cluster/thermo/suggestions.go:296-298` | `ThermostatServer.ts:67` | correct |
| `suggestions.go:312-315` | `:689-691`, reads no TimeSynchronization cluster | correct |
| `suggestions.go:338-341` | `:666-671` reevaluateThermostatSuggestions, ImplementationError without the feature | correct (`:666-671`, throw `:667-669`) |
| `suggestions.go:46-48` | `:666-691` | correct |
| `suggestions.go:157` | `#nodeOnline`, `ThermostatServer.ts:393-403 at effbe2151` | **wrong**: `#nodeOnline` is `:391-400` |
| `suggestions.go:158` | "re-evaluates there unconditionally (:399-402)" | **wrong line**: `:397-399`. And **overclaims**: it is under `if (this.features.thermostatSuggestions)`; say "whenever the feature is on, without looking at the list" |
| `cluster/thermo/events.go:280-281` | `#nodeOnline`, `:393-403 at effbe2151` | **wrong**: `:391-400` |
| `cluster/thermo/thermostat_server.go:258-263` | `:67`, `:689-691`; override calls reevaluate `(:673-683)` | correct (the sentence itself is `:680-682`) |
| `thermostat_server.go:19` | ThermostatSuggestions "after connectedhomeip's ThermostatSuggestions" | **doubtful/stale** (older wording, kept): the register row BD-chip-Thermostat-Suggestions (`by_design.md:4126`) says the server was reconciled onto matter.js; the sentence now also says "on the host clock", which is matter.js's rule, not what the sentence attributes |
| `by_design.md:10252` difference (1) | `:689-691`; #5112 `33a4f081e`; `b25ed960` `:701-707` and UTCTime re-evaluation; test names; `:67`; `:666-683`; `:667-669`; quote `:677-678`; `TlvNumber.ts:369-386` | all correct (test at `ThermostatSuggestionsTest.ts:798`; removed test at `b25ed960` `:797`; `b25ed960` reaction `:2356-2357`) |
| `by_design.md:10252` (1) | — | **missing**: TC-TSTAT-4.3 step 4a (Part 1) is not recorded |

Outside the named scope, seen while reading:

- `examples/reference-bridge/fleet_climate.go:204-206` still says the
  suggestions run "on the node's Matter time — the root TimeSynchronization's
  UTCTime, the host clock (owner decision 336)" with a `db91886c` citation:
  stale after this change.
- `suggestions.go:34-40` header block is at `db91886c`; its line ranges were
  not re-read at `effbe2151`.
