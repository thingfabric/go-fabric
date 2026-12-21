# U0 fact note (b)-(e) — certification wave 2026-12

Read 2026-12-21, only through `git show` at the pins. Nothing was run; every "would/now stops" is **inferred from
the read**, marked so. Line numbers are those of the file at the pin.

- **PT** = `src/python_testing/` @ connectedhomeip `043d5633`
- **CERT** = `src/app/tests/suites/certification/` @ `043d5633`
- **MT** = `src/python_testing/matter_testing_infrastructure/matter/testing/` @ `043d5633`
- **MJS** = matter.js @ `effbe2151`
- **PICS file** = `CERT/ci-pics-values`
- Header = the `=== BEGIN CI TEST ARGUMENTS ===` block. All python headers below: `factory-reset: true`,
  `--commissioning-method on-network` (unless stated), `--discriminator 1234 --passcode 20202021`.

## (b) P1 families: CI header and what the DUT must do

Flags: **PIPE** = needs an app-pipe command · **RESTART** = power cycle step · **TH-TIME** = judged against the TH
clock · **TET** = GeneralDiagnostics TestEventTrigger with enable key · **TH2** = second fabric/controller ·
**CHECKIN** = real Check-In message received by the TH · **MDNS** = TH browses DNS-SD.

### TIMESYNC (13 py + 1 yaml)

Common header: app `${ALL_CLUSTERS_APP}`, app-args `--discriminator 1234 --KVS kvs1 --trace-to …`, `--PICS
CERT/ci-pics-values`, no `--endpoint` (except 2.1), no app-pipe, no restart (e.g. `PT/TC_TIMESYNC_2_2.py:21-36`).
Every case hard-codes endpoint 0 (`TC_TIMESYNC_2_2.py:62-63`, `2_4.py:76-77`). PICS file: `TIMESYNC.S=1`,
`F00=1`, `F01=1`, `F02=0`, `F03=1` (`ci-pics-values:2254-2258`). No case uses an NTP server or any time source
other than the TH's own clock (`utc_time_in_matter_epoch()`); 2.6 sends `"time.nist.gov"` only as a string.

| Case | Header / PICS | DUT must | Flags |
| --- | --- | --- | --- |
| 2.1 `TC_TIMESYNC_2_1.py` | `:21-37`, `--endpoint 0` (`:27`); no pics fn, `run_if_endpoint_matches(has_cluster(TimeSynchronization))` `:57` | Reads only, gated by FeatureMap bits read at `:60-65`: Granularity < unknown (`:74-76`); TimeSource if in AttributeList (`:79-82`); TrustedTimeSource fabricIndex 1..0xFE (TSC, `:85-91`); DefaultNTP ≤128, IPv6 or contains "." (NTPC, `:94-106`); TimeZone 1..2 entries, offset −43200..50400, name ≤64, `[0].validAt==0`, `[1].validAt!=0` (TZ, `:109-121`); DSTOffset sorted, null validUntil only last (`:124-136`); UTCTime null ⇔ NoTimeGranularity, else within 1 min of TH (10 min at MinutesGranularity) (`:139-150`); LocalTime null if UTC null or DST table empty (`:153-165`); TimeZoneDatabase (`:168-171`); NTPServerAvailable (NTPS, `:174-176`); TimeZoneListMaxSize 1..2 (`:179-182`); DSTOffsetListMaxSize ≥1 (`:185-187`); SupportsDNSResolve (NTPC, `:191-192`). Note `:162` calls `abs(a, b)` — a TypeError if reached (UTC set, DST non-empty). | TH-TIME |
| 2.2 `_2_2.py` | `:21-36`; `["TIMESYNC.S"]` `:56-57` | SetUTCTime(TH now, ms granularity): success if UTCTime was null, success or FAILURE(1) otherwise (`:77-89`); then Granularity ≠ NoTime (`:92-95`), UTCTime non-null within 1 min (`:98-105`), TimeSource == Admin if it was null and the attribute exists (`:108-111`). | TH-TIME |
| 2.3 `CERT/Test_TC_TIMESYNC_2_3.yaml` | no `CI:` block; PICS `TIMESYNC.S`, `.F03`, `.C01.Rsp`, `.C00.Rsp`, `.A0001`, `.A0000` (`:17-23`); endpoint 0 (`:28`); listed `src/app/tests/suites/ciTests.json:137` | SetTrustedTimeSource{NodeID: commissioner node id, Endpoint 0} (`:51`); TrustedTimeSource reads back {FabricIndex = CurrentFabricIndex, NodeID, Endpoint 0} (`:60-68`); SetTrustedTimeSource(null) → attribute null (`:75-83`). | — |
| 2.4 `_2_4.py` | `:21-36`; `["TIMESYNC.S.F00"]` `:70-71` | SetTimeZone: response `DSTOffsetRequired==true` for offset 0 / name "" / −43200 / 50400 / unknown name (`:92-114`), for "Europe/Dublin" only if TimeZoneDatabase==None (`:117-120`); two entries accepted if TimeZoneListMaxSize==2 (`:123-126`); CONSTRAINT_ERROR for first entry validAt≠0 (`:129-130`), second validAt==0 (`:133-135`), offset −43201 / 50401 (`:138-143`), name 65 chars (`:151-152`; 64 accepted `:146-148`); RESOURCE_EXHAUSTED for max+1 entries (`:155-170`). | TH-TIME (validAt) |
| 2.5 `_2_5.py` | `:21-36`; `F00` `:66-67` | SetDSTOffset: empty list ok and reads empty (`:87-92`); CONSTRAINT_ERROR and list unchanged for unsorted, overlapping, two null validUntil, null not last (each only if DSTOffsetListMaxSize>1, `:95-140`); RESOURCE_EXHAUSTED for max+1 (`:143-155`); valid lists (null and non-null validUntil, max entries) read back equal (`:158-188`). | — |
| 2.6 `_2_6.py` | `:21-36`; `["TIMESYNC.S.F01"]` `:65-66` | SetDefaultNTP(null) → DefaultNTP null (`:82-86`); "time.nist.gov" accepted iff SupportsDNSResolve, else INVALID_COMMAND and attribute null (`:88-98`); INVALID_COMMAND + attribute stays null for "RandomString", "fe80:1", "fz80::1" (`:108-126`); a good IPv6 stored verbatim (`:128-134`). | — |
| 2.7 `_2_7.py` | `:21-38` (slow, ~26 s); `F00` `:75-76` | After SetTimeZone/SetDSTOffset/SetUTCTime, LocalTime = UTC + tz offset + dst offset; with two TZ entries the second takes effect at its validAt — re-read after a 15 s sleep (`:135-155`). Comparison lines `:108-170` read by step label only; tolerances **not read**. | TH-TIME, 15 s wait |
| 2.8 `_2_8.py` | `:21-38` (slow, ~1.7 min); `F00` `:79-80` | LocalTime follows the DST list over time: becomes **null** when the DST item expires (`:132-141`, `:191-198`), switches between items, six 15 s sleeps (`:133, :152, :175, :184, :193, :218`). Offsets/values **not read**. | TH-TIME, waits |
| 2.9 `_2_9.py` | `:21-36`; `F00` `:72-73` | LocalTime recomputed after each SetTimeZone / SetDSTOffset (steps `:89-160`); values **not read**. | TH-TIME |
| 2.10 `_2_10.py` | `:21-38` (slow, ~28 s); `F00` `:67-68` | Event **DSTTableEmpty**: TH subscribes (urgent, reportInterval [1,3], `:95-100`); SetTimeZone must emit it within 5 s (`:102-108`); a DST item expiring in 10 s must emit it again by th_utc+20 s (`:110-125`). | TH-TIME, event timing |
| 2.11 `_2_11.py` | `:21-38` (slow, ~40 s); `F00` `:96-97` | Event **DSTStatus**: `DSTOffsetActive=true` within 5 s of SetDSTOffset (`:150-151`), false by +20 s, true again by +35 s when DSTOffsetListMaxSize>1 (`:161-175`). | TH-TIME, event timing |
| 2.12 `_2_12.py` | `:21-38` (slow, ~27 s); `F00` `:96-97` | Event **TimeZoneStatus** {offset 3600, name "Not/Real"} within 5 s of SetTimeZone (`:152-153`), then {7200, "Un/Real"} by +20 s when the second entry becomes valid (`:163-165`). | TH-TIME, event timing |
| 2.13 `_2_13.py` | `:21-36`; `["TIMESYNC.S.F03"]` `:75-76` | TH1 opens ECM window (`:85-87`), TH2 (fabric 2) commissions (`:89-96`) and sets TrustedTimeSource to itself (`:102-104`); TH1 RemoveFabric(TH2) → event **MissingTrustedTimeSource** within 5 s (`:113-117`); TH1 sets its own, waits 5 s, sets null → the event again within 5 s (`:119-131`). | TH2 |
| 3.1 `_3_1.py` | `:21-35`, **no `--PICS`**; `["TIMESYNC.S"]` `:47-48` | Wildcard read: the cluster is on exactly one endpoint and that is 0 (`:52-56`); ServerList of EP0 contains it, of others not (`:58-68`). | — |

### ICDM (6 py + 1 yaml) and ICDB (8 py files, 9 cases)

All: app `${LIT_ICD_APP}`, endpoint 0 (root), PICS file `ICDM.S=1`, `F00..F03=1`, `ICDB.S=1`,
`PICS_SDK_CI_ONLY=1` (`ci-pics-values:2750, :2776-2779, :2782, :58`). Trigger ids: `0x0046000000000001`
AddActiveModeReq … `…07` DSLSWithdrawSitMode (`PT/support_modules/icd_support.py:51-66`).

| Case | Header / PICS | DUT must | Flags |
| --- | --- | --- | --- |
| ICDM/2.1 `TC_ICDM_2_1.py` | `:21-36` app-args plain; `["ICDM.S"]` `:124-128` | Reads: ActiveModeThreshold uint16, ≥5000 for LIT (`:149-163`); ActiveModeDuration uint32 (`:167-175`); IdleModeDuration 1..64800 and ≥ ActiveModeDuration (`:179-191`); ClientsSupportedPerFabric ≥1 (`:195-204`); RegisteredClients (`:208`); ICDCounter (`:217-223`); UserActiveModeTriggerHint ≤0x1FFFF, at most one instruction-dependent bit (`:227-240`); UserActiveModeTriggerInstruction utf-8 ≤128, format per hint (`:244-272`); OperatingMode 0/1 (`:276-284`); MaximumCheckInBackOff ≥ IdleModeDuration, ≤64800 (`:286-294`). Attribute steps gated by `ICDM.S.A000x` PICS. | — |
| ICDM/3.1 `TC_ICDM_3_1.py` | `:22-43`, app `--enable-key 000102…0f`, script `--hex-arg enableKey:…`; `["ICDM.S"]` `:128-132`; skips all if CIP bit unset (`:150-154`) | TestEventTriggersEnabled true, TestEventTrigger AddActiveModeReq accepted (`:156-162`); RegisterClient returns ICDCounter ≥ read value (`:181-194`); fill to ClientsSupportedPerFabric (`:212-236`); one more → RESOURCE_EXHAUSTED (`:254-262`); UnregisterClient of unknown id → NOT_FOUND (`:264-268`, `:302-306`); RemoveActiveModeReq at the end (`:318`). | TET |
| ICDM/3.2 `TC_ICDM_3_2.py` | `:22-37` plain; `["ICDM.S","ICDM.S.F00"]` `:176-181` | RegisterClient / re-register same CheckInNodeID with other subject+key as **admin**: succeeds even with invalid or wrong VerificationKey (`:282-311`); entry persists over step 2c "Power cycle DUT" (`:238-258`); after TH's ACL is cut to **Manage** on ICDM (ACL write `:342-366`), re-register with invalid/wrong key → FAILURE (`:377-387`), with the right key → success (`:391-394`); UnregisterClient with key (`:398-401`). | **RESTART** — in CI (`PICS_SDK_CI_ONLY`) steps 2c/2d do nothing (`:189, :240-245`); outside CI `PIXIT.WAITTIME.REBOOT` is required (`:191-198`) and the operator restarts (`:241`) |
| ICDM/3.3 `TC_ICDM_3_3.py` | `:22-37`; `["ICDM.S","ICDM.S.F00"]` `:158-163` | UnregisterClient unknown → NOT_FOUND (`:193-196`, `:223-226`); as admin, invalid/wrong VerificationKey still succeeds (`:265-268`, `:300-303`); with Manage privilege invalid/wrong key → FAILURE (`:346-356`), right key → success (`:359-362`). | — |
| ICDM/3.4 `TC_ICDM_3_4.py` | `:22-37`; `["ICDM.S","ICDM.S.F00"]` `:82-87` | ICDCounter after a power cycle ≥ before (rollover tolerated in the step text `:77-79`, assert `:131-133`). | **RESTART** — skipped in CI (`:95, :114-118`); outside CI operator prompt + `PIXIT.WAITTIME.REBOOT` (`:97-104`) |
| ICDM/4.1 `CERT/Test_TC_ICDM_4_1.yaml` | `CI:` app `lit-icd` (`:77-79`); PICS `ICDM.S`, `ICDM.S.F02` (`:18-20`); endpoint 0 (`:25`) | StayActiveRequest(30000) → PromisedActiveDuration ≥29995 (`:36-50`); TH waits that long (`:52-58`); StayActiveRequest(20000) → ≥19995 (`:60-72`). | — |
| ICDM/5.1 `TC_ICDM_5_1.py` | `:21-36`; `["ICDM.S","ICDM.S.F02"]` `:147-152` | No client: OperatingMode SIT and operational DNS-SD TXT `ICD=0` (`:177-182`); after RegisterClient: LIT and `ICD=1` (`:186-197`); after UnregisterClient: SIT, `ICD=0` (`:201-212`). TXT read by browsing operational services, up to 240 s (`:94-123`). | MDNS |
| (`TC_ICDManagementCluster.py`) | `:20-39`, enable key; no pics fn — an SDK test, not a numbered case | Triggers InvalidateHalf/AllCounterValues move ICDCounter by 2^31 / 2^32−1 mod 2^32 (`:96-121`). | TET |
| ICDB/1.1 `TC_ICDB_1_1.py` | `:21-44`, app `--enable-key … --icdIdleModeDuration 10 --icdActiveModeDurationMs 10000`; `"ICDB.S","ICDM.S.F00"` `:110-111` | RegisterClient(TH node id, Permanent) returns ICDCounter (`:140-150`); after one full cycle (active_ms/1000 + 1 + idle_s + 1 s, `icd_support.py:271`) **ICDCounter greater** — the check-in is inferred from the counter (`:152-161`); ActiveModeThreshold unchanged (`:163-168`). | idle/active cycle ≈22 s |
| ICDB/1.2 `TC_ICDB_1_2.py` | `:21-43`, enable key, `--icdActiveModeDurationMs 10000` (no idle arg); `:109-110` | As 1.1, but the idle→active transition is forced: in CI wait 10 s then TestEventTrigger **AddActiveModeReq** (`:184-194`, only the first UAT hint `:167`), outside CI the operator performs each UAT method (`:197-201`); ICDCounter must increase each time (`:203-205`). | TET (CI) / operator |
| ICDB/2.1 `TC_ICDB_2_1_2_2.py` | `:21-41`, `--icdIdleModeDuration 10 --icdActiveModeDurationMs 10000`, **no `--commissioning-method`** — the test commissions itself in `setup_class` (`:75-93`); `:126-127`; timeout 5 min (`:69-70`) | Registered, no subscription: ICDCounter increases over a full cycle; after UnregisterClient it stays unchanged over a full cycle (steps `:107-121`). | — |
| ICDB/2.2 same file | same run; `:256-257` | With a subscription (NodeLabel, MaxIntervalCeiling = IdleModeDuration, `:311-318`): ICDCounter **unchanged** over a cycle (`:337-344`); a NodeLabel write is reported within MaxInterval+1 s (`:359-369`); after `subscription.Shutdown()` the counter increases again (`:378-390`). | subscription-aware check-in suppression |
| ICDB/2.3 `TC_ICDB_2_3.py` | `:20-37`, idle 10 / active 10000, no commissioning-method; `:158-159` | Two fabrics (TH2 via ECM window, `:112-121`), each registers; counter rises while either is registered (steps 4, 6), stops after both unregister (step 8) (`:134-153`). | TH2 |
| ICDB/2.4 `TC_ICDB_2_4.py` | `:21-41`, idle 10 / active 10000; `:175-176` | Both THs register **during commissioning** (`EnableICDRegistration`, `:108, :124`); both subscribe to ICDCounter; heartbeat within MaxInterval and counter unchanged (`:288-296`); after TH1's subscription is shut down the DUT must send a **Check-In the TH decrypts** (`WaitForCheckIn`, `icd_support.py:328-339`; `:305-313`) while TH2 still gets reports (`:316`); then both (`:322-331`). | TH2, **CHECKIN**, commissioning-time ICD registration |
| ICDB/2.5 `TC_ICDB_2_5.py` | `:21-41`; `:132-133` | TH1 registered + subscribed, TH2 unregistered + subscribed: both get reports within MaxInterval, ICDCounter unchanged (steps `:143-241`). | TH2 |
| ICDB/3.1 `TC_ICDB_3_1.py` | `:21-43`, enable key, active 10000; `"ICDB.S","ICDM.S.F02","ICDM.S.F03"` `:127-129` | SIT + TXT `ICD=0` unregistered; LIT + `ICD=1` after RegisterClient (`:196-200`); **DSLS**: trigger `kDSLSForceSitMode` → SIT/`ICD=0`, `kDSLSWithdrawSitMode` → LIT/`ICD=1` (`:204-232`); back to SIT after UnregisterClient (`:258`). In CI the trigger is sent, otherwise an operator prompt (`icd_support.py:180-201`). | TET (CI), MDNS |
| ICDB/3.2 `TC_ICDB_3_2.py` | `:21-43`, enable key; `:105-107` | Unregistered: SIT, `ICD=0`; `kDSLSWithdrawSitMode` must **not** move it to LIT (steps `:89-100`, trigger `:145`). | TET (CI), MDNS |

No ICDM/ICDB case uses an app-pipe.

### TSTAT/4.5 — `PT/TC_TSTAT_4_5.py` (2486 lines; read by step text and status lines, not line by line)

Header `:20-50`: run1 `${ALL_CLUSTERS_APP}`, run2 `${ALL_DEVICES_APP} --device thermostat:1`; both `--endpoint 1`,
`--PICS CERT/ci-pics-values`. `@pics("TSTAT.S", "TSTAT.S.F07")` `:92`; PICS file `TSTAT.S.F07=1`
(`ci-pics-values:1935`). Without the MSCH bit steps 2b-8d are skipped (`:656-662`). No pipe, no restart.

DUT must: serve NumberOfSchedules 1..255, NumberOfScheduleTransitions 1..255, NumberOfScheduleTransitionPerDay
null or 1..255, ScheduleTypes ≥1 entry consistent with the features, Schedules, ActiveScheduleHandle null or ≤16
bytes matching a schedule (`:739-903`); SetActiveScheduleRequest success + event **ActiveScheduleChange**
(`:947-979`), INVALID_COMMAND / INVALID_IN_STATE refusals (`:1030, :1045`); Schedules writes only inside
**AtomicRequest** BeginWrite/CommitWrite/RollbackWrite (step 4a `:1041`), with either write-time or commit-time
validation accepted (`:541-569`); a second fabric's BeginWrite → BUSY (`:1285-1291`), its write →
INVALID_IN_STATE (`:1302`); RemoveFabric of the fabric holding the atomic write releases it (`:1308-1328`);
CONSTRAINT_ERROR for BuiltIn changes, duplicate handles, unsupported SystemMode, names/presets/setpoints the
ScheduleType does not support, empty transitions, DayOfWeek bit 7, TransitionTime >1439, duplicates
(`:1361-2329`); NOT_FOUND for an unknown handle (`:1387`); removing the active schedule → INVALID_IN_STATE at
commit (`:1538-1544`); RESOURCE_EXHAUSTED for the four count limits (`:2360-2479`). Flag: **TH2** (commissioned
in the test, `:1260-1271`).

### DISHM

| Case | Header / PICS | DUT must | Flags |
| --- | --- | --- | --- |
| 1.2 `PT/TC_DISHM_1_2.py` | `:18-37`: `${ALL_DEVICES_APP}`, `--device dishwasher --KVS kvs2`, `--endpoint 1`, no `--PICS`; `["DISHM.S"]` `:68-69` | SupportedModes pass the ModeBase common checks and carry the **Normal** tag (`:84-89`); CurrentMode valid (`:91-92`). | — |
| 2.1 `PT/TC_DISHM_2_1.py` | `:18-42`: same app, `--app-pipe /tmp/dishm_2_1_fifo` on app and script, `--endpoint 1`, `--int-arg PIXIT.DISHM.MODE_CHANGE_OK:0 PIXIT.DISHM.MODE_CHANGE_FAIL:2`, `--PICS`; `["DISHM.S"]` `:98-99`; `DISHM.S.M.CAN_TEST_MODE_FAILURE=1`, `CAN_MANUALLY_CONTROLLED=1` (`ci-pics-values:335-336`) | ≥2 modes incl. the FAIL mode (`:147-151`); ChangeToMode(current) → SUCCESS (`:168-174`); after the pipe command ChangeToMode(FAIL) → status GenericFailure / InvalidInMode / 0x80-0xBF with StatusText 1..64 chars, CurrentMode unchanged (`:203-231`); after the pipe command again ChangeToMode(OK) → SUCCESS and CurrentMode==OK (`:254-271`); unknown mode → UnsupportedMode, CurrentMode unchanged (`:276-290`). | **PIPE**: `{"Name":"ModeChange","Device":"DishWasher","Type":"ToggleFailTransition"}` at steps 5 and 9 in CI (`:187, :238`); operator prompt otherwise (`:189, :240`) |

### ACS (4 py) — all **PIPE**

Common: `${ALL_DEVICES_APP}`, `--device ambient-context-sensor --KVS kvs1 --app-pipe /tmp/acs_fifo`, script
`--endpoint 1 --app-pipe /tmp/acs_fifo --bool-arg simulate_ambientsensing:True` (`PT/TC_ACS_2_1.py:20-35`). The
pipe path is taken on `simulate_ambientsensing`, not on `PICS_SDK_CI_ONLY` (`TC_ACS_2_1.py:76`); without it every
trigger is an operator prompt. `ci-pics-values` has **no `ACS.` line at all** (`grep '^ACS\.'`: no hit) while
3.1-3.3 pass `--PICS` and name `ACS.S`; how the runner treats a PICS absent from the file: **not read**. 2.1
passes no `--PICS`.

Pipe commands (all with `"EndpointId"`): `SetAmbientContextSupport` {AmbientContextType: [{TypeId, TagId}…]}
(`TC_ACS_2_1.py:108-112`), `SetSensorFusionSupported` (`:119-123`), `AddAmbientContextDetect` (`:126-130`),
`SetObjectCount` {ObjectCount} (`TC_ACS_3_3.py:501-505`).

| Case | Header / PICS | DUT must |
| --- | --- | --- |
| 2.1 `TC_ACS_2_1.py` | `:20-35`, no `--PICS`; `@pics('ACS.S')` `:78` | Attribute reads per feature: the three booleans, AmbientContextTypeSupported, AmbientContextType (size < SimultaneousDetectionLimit), ObjectCountThresholdReached, ObjectCountConfig, ObjectCount, SimultaneousDetectionLimit 1..10, HoldTime within HoldTimeLimits, HoldTimeLimits (min ≥1, max ≥ max(min,10), default between), PredictedActivity, SensorFusionSupported ≤50 (steps `:137-435`). |
| 3.1 `TC_ACS_3_1.py` | `:20-42`, `--PICS`, PIXIT Event1..3 NSID/TAGID, `PIXIT.ACS.Holdtime:30`; `['ACS.S']` `:75-76` | Skips if SimultaneousDetectionLimit==1 (`:108`); HoldTime writable (`:138`); two (limit 2) or three (limit ≥3) overlapping detections appear in AmbientContextType (`:228, :400`); after HoldTime, event **AmbientContextDetectEnded** (`:286-300`, `:481-496`); then list empty and booleans false (`:498`). Waits ≈ HoldTime (30 s). |
| 3.2 `TC_ACS_3_2.py` | `:20-41`, Event1 only, Holdtime 30; `:72-73` | A re-trigger of the same type within HoldTime keeps one entry and restarts the hold (`:205-223`); after HoldTime from the second trigger the boolean is false (`:256-266`). |
| 3.3 `TC_ACS_3_3.py` | `:20-42`, Holdtime **10**; `:85-86` | Per feature (human activity, object identification, audio): attribute report of the boolean + AmbientContextType, event **AmbientContextDetectStarted** with the tag, after HoldTime **AmbientContextDetectEnded** whose EventStartTimePos/Sys equals the start event's (`:221-264`, `:311-353`, `:400-443`); ObjectCountConfig writable (threshold 2), `SetObjectCount` 2 → ObjectCountThresholdReached true, Started with ObjectCount ≥2, Ended (`:478-555`). |

### ILL, PRS, WIFINM (yaml)

| Case | CI / PICS | DUT must | Flags |
| --- | --- | --- | --- |
| ILL/2.1 `CERT/Test_TC_ILL_2_1.yaml` | `CI:` app `all-devices --device light-sensor` (`:17-22`); `ILL.S` (`:24-25`); endpoint 1 (`:30`) | MinMeasuredValue 1..65533 (`:46-53`), MaxMeasuredValue 2..65534 (`:58-65`), MeasuredValue 0..65534 (`:69-76`), Tolerance 0..2048 (`:79-86`), LightSensorType 0..254 (`:89-96`); each gated by `ILL.S.A000x` (all 1, `ci-pics-values:1469-1473`). | — |
| ILL/2.2 `Test_TC_ILL_2_2.yaml` | **no `CI:` block**; `ILL.S` (`:18-19`); endpoint 1 (`:24`); in `ciTests.json:42` | Reads Min/Max (`:37-53`); operator darkens / lights the sensor (`UserPrompt`, `PICS_USER_PROMPT`, `:55-66`, `:87-98`); MeasuredValue reads gated `PICS_SKIP_SAMPLE_APP` (`:79`, `:111`) — both PICS 0 in CI (`ci-pics-values:56-57`), so CI only reads Min/Max. | operator (manual part) |
| PRS/2.1 `Test_TC_PRS_2_1.yaml` | `CI:` `all-devices --device pressure-sensor` (`:17-22`); `PRS.S` (`:24-25`); endpoint 1 (`:30`) | MinMeasuredValue −32767..32766 (`:44-52`), Max ≥ Min+1 (`:55-63`), MeasuredValue within (`:66-73`), Tolerance 0..2048 (`:76-83`); scaled set `A0010-A0014` (`:86-135`) — PICS 0 in CI (`ci-pics-values:595-600`). | — |
| PRS/2.2 `Test_TC_PRS_2_2.yaml` | no `CI:` block; `PRS.S`; endpoint 1 (`:24`); `ciTests.json:105` | MeasuredValue read (`:37-42`); operator changes the pressure (`PICS_USER_PROMPT && PRS.M.PressureChange`, `:47`), second read gated `PRS.M.PressureChange` (`:66`) — 0 in CI (`ci-pics-values:602`). | operator |
| WIFINM/2.1 `Test_TC_WIFINM_2_1.yaml` | `CI:` `network-manager` and `all-devices --device network-infrastructure-manager` (`:67-72`); `WIFINM.S` (`:17-18`); endpoint 1 (`:23`) | SSID octstr 1..32 with a value (`:36-44`); PassphraseSurrogate uint64 with a value (`:46-52`); NetworkPassphraseRequest → Passphrase 8..64 bytes (`:54-63`). So the DUT needs a configured SSID + passphrase at start. | — |
| WIFINM/2.2 `Test_TC_WIFINM_2_2.yaml` | `CI:` same two (`:92-97`); `WIFINM.S` (`:19-20`); endpoint 1 (`:25`) | OpenCommissioningWindow with a given verifier (`:46-62`); a second identity establishes **PASE** (`:64-74`); NetworkPassphraseRequest over PASE → UNSUPPORTED_ACCESS (`:76-82`); RevokeCommissioning (`:84-87`). | PASE-session invoke |

`WIFINM.S=1` (`ci-pics-values:3096`). Which app `ciTests.json` runs the block-less yaml (ILL/2.2, PRS/2.2,
TIMESYNC/2.3) against: **not read**.

### DGSW/2.3 — `PT/TC_DGSW_2_3.py`

Header `:21-36`: `${ALL_CLUSTERS_APP}`, `--endpoint 0`, no `--PICS`, no pipe. `["DGSW.S","DGSW.S.F00"]` `:64`;
runs only if the Watermarks feature is set (`:86`). DUT must: ThreadMetrics a list if present (`:96-100`);
CurrentHeapUsed and CurrentHeapHighWatermark valid uint64, watermark ≥ used (`:104-120`); **ResetWatermarks**
succeeds (`:125`); afterwards watermark ≥ current used and ≤ the watermark read before (`:128-146`).

### Flag summary

- **App-pipe needed:** DISHM/2.1, ACS/2.1, 3.1, 3.2, 3.3. Nothing else in the P1 set.
- **Restart:** ICDM/3.2 (step 2c), ICDM/3.4 (step 2a) — both no-ops under `PICS_SDK_CI_ONLY`.
- **TH time:** TIMESYNC 2.1, 2.2, 2.4, 2.7-2.12 (the TH's wall clock via SetUTCTime / tolerance checks). **No NTP
  source** in any case.
- **TestEventTrigger + enable key:** ICDM/3.1, ICDB/1.1 (header only), 1.2, 3.1, 3.2.
- **Real Check-In received by the TH:** ICDB/2.4 only; ICDB 1.1, 1.2, 2.1-2.3, 2.5 judge by ICDCounter.
- **Operational DNS-SD `ICD` TXT key:** ICDM/5.1, ICDB/3.1, 3.2.

## (c) F2-F5

### F2 — `packages/node/src/behaviors/binding/BindingManager.ts`

| | at MJS `effbe2151` | at `0ceb202d` |
| --- | --- | --- |
| `#resolveAndEmit` | `:239-337` | `:255-353` |
| `#parkUnlessListened(item)` call inside it | `:287-289` | `:303-305` |
| `#selectClientClusters` | `:547-561` (doc comment `:540-546`) | `:563-577` (doc comment `:556-562`) |
| file length | 720 | 737 |

`git diff 0ceb202d effbe2151` on the file is 17 deletions, no additions: `:87`, `:91-105` (the `#fabricReplaced`
handler) and `:695` of the old file; `0ceb202d` is an ancestor of `effbe2151`. So every position after old `:105`
and before old `:695` moved up by exactly 16.

- `binding/doc.go:6` pins the package's file "at 0ceb202d". At that commit `resolve.go:68` (`:255-353`), its
  inline `// :303-305` and `resolve.go:172` (`:556-577`, doc comment + body) are **correct**. They are stale only
  against `effbe2151`.
- To cite the pin: `doc.go:6` → `at effbe2151`; `resolve.go:68` → `:239-337` (inline `:287-289`);
  `resolve.go:172` → `:540-561` (or `:547-561` for the body alone).
- The package mixes commits: `manager.go:67` and `reason.go:16` say "at effbe2151", `resolve.go:549` "at
  db91886c", the bare ones follow `doc.go`. Moving `doc.go:6` to effbe2151 means **every bare
  `BindingManager.ts` range in the package between old `:106` and `:694` shifts by −16** (e.g. `resolve.go:197`
  `:385-424` → `:369-408`); ranges ≤ old `:86` are unchanged. Each range individually: **not read** beyond the
  three above — the −16 rule follows from the diff, the constructs under the shifted ranges were not re-read.
- Whether cite-check binds bare ranges to `doc.go`'s commit: **not read** (repo tooling, plan §1.6 F2).

### F3 — `packages/node/src/behaviors/groupcast/GroupcastServer.ts` @ `effbe2151`

- **Sender refusal:** `:265-268` — `if (!this.features.sender && endpoints.length === 0) throw …
  ConstraintError` ("Empty endpoint list requires Sender feature").
- **Empty target writes nothing to the group table:** `:313-328` — the Listener block; `target` `:318`, removal
  loop `:320-324`, `addEndpointForGroup` loop `:325-327` (no iteration for an empty target).
- **Retained sender-only:** computed `:319` (`keepsSenderOnly = target.length === 0 && existingEndpoints.length >
  0`); mark added last `:339-342` (joinGroup) and `:363-368` (leaveGroup); `#leave` sets it `:396-400`; the
  `groupTable$Changed` prune spares a marked group and consumes the mark `:708-712`, deletes consumed marks
  `:730-732`; field + doc `:916-922`; reactor registered `:210`.

Repo:
- `cluster/core/groupcast.go:581` cites `:268-277` for "an empty target writes nothing there (sender-only)". At
  the pin `:268` is the closing brace of the Sender refusal and `:270-277` the PerGroup policy check — the range
  does **not** show the statement. Should cite **`:313-328`** (or `:318, :325-327`), `at effbe2151`.
- `cluster/core/groupcast.go:709` cites `:269, :290-292` for `retainedSenderOnly`. Stale. Should cite
  **`:319, :339-342`** for the mark and **`:708-712`** for "the groupTable$Changed prune spares its properties".
- Not asked, seen on the way, both stale at the pin: `groupcast.go:632` cites `:206-209` for "refuses it only
  without Sender" — at the pin `:204-210` is reactor registration, the refusal is **`:265-268`**;
  `groupcast.go:661` (`joinTarget`, "Mirrors GroupcastServer.ts:268") — the target expression is **`:318`**.

### F4 — `MT/linux/wifi.py`, 043d5633 (929 lines) vs 6170af84 (768 lines)

At `6170af84`: `AddNetwork` ignores its arguments and returns the one network (`:415-417`); `SelectNetwork`
always walks "associating" → "associated" → "completed" (`:419-438`). The repo's reason text matches that file.

At `043d5633` the mock validates both credentials:
- `AddNetwork` stores the request's `ssid` and `psk` (`:458-473`).
- `SelectNetwork.associate` (`:477-531`): configured SSID ≠ the mock's SSID → State **"scanning"** and return, no
  association, no disconnect (`:489-498`; class doc `:262-265`). PSK ≠ the mock's password → "associating",
  "associated", `DisconnectReason = -23` (`WLAN_REASON_IEEE_802_1X_AUTH_FAILED`, `:42-44`), "disconnected",
  network disabled, CurrentNetwork "/" (`:500-513`). Match → "associated", reason 0, link up, "completed"
  (`:515-523`).

What TC-CNET-4.23 asserts (`PT/TC_CNET_4_23.py`; header `:20-39`: `${ALL_DEVICES_BLE_WIFI_APP}`, `--ble-controller
0 --wifi`, script `--in-test-commissioning-method ble-wifi --ble-controller 1 --wifi-ssid MatterAP
--wifi-passphrase MatterAPPassword --endpoint 0`; PICS `['CNET.S.F00']` `:310-311`):
- step 0 commissions with a **wrong passphrase injected** so the flow fails at Wi-Fi enable and PASE stays
  (`:325-343`), then ArmFailSafe 300 (`:346-350`);
- step 3 ConnectNetwork(wrong SSID) → NetworkingStatus ≠ Success (`:383-389`, `:209-212`);
- **step 4 LastNetworkingStatus == kNetworkNotFound** (`:392-394`);
- step 9 ConnectNetwork(wrong password) ≠ Success (`:431-437`);
- **step 10 LastNetworkingStatus ∈ {kAuthFailure, kOtherConnectionFailure}** (`:440-446`);
- step 11 ScanNetworks finds the SSID (`:448-479`); steps 13-15 connect, kSuccess, `connected` (`:492-511`);
  step 16 mDNS discovery, BLE closed, CommissioningComplete over CASE (`:514-540`).

chip's own Linux driver changed with the mock
(`src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp` @ 043d5633): a disconnect
after association started reports `kOtherConnectionFailure` by default (`:332`) and `kAuthFailure` for reasons
2, 3, 15, 16, 23 (`:371-379`); a connect timer of `kWiFiConnectNetworkTimeoutSeconds = 30`
(`NetworkCommissioningDriver.h:61`) is started per attempt (`:922-925`) and reports **`kNetworkNotFound` when
association never started**, else `kOtherConnectionFailure` (`:938-963`). At `6170af84` the same file reported
`kUnknownError` for a disconnect (`:379`) and had no connect timer (grep: no `OnWiFiConnectTimeout`).

Repo side (read, go-fabric-cert): `wifi/wpasupplicant/driver.go:583-585` mirrors that file "at 6170af84";
`await` returns `statusUnknown` on the timeout (`:1009-1012`) and on "disconnected" with the reason as
errorValue (`:1030-1048`); `statusUnknown` is `NetworkCommissioningStatusUnknownError` (`:87`);
`DefaultConnectTimeout` 20 s (`:67`).

**Verdict (inferred, not run):** step 3 no longer fails — the mock leaves the wrong SSID in "scanning", the
driver times out, ConnectNetwork answers UnknownError, and step 3 only asserts ≠ Success. The case now stops at
**step 4**: it requires `kNetworkNotFound`, the module reports UnknownError. If step 4 were met, **step 10**
would stop it the same way (UnknownError ∉ {AuthFailure, OtherConnectionFailure}). The cause is no longer the
harness: chip's driver at 043d5633 produces exactly the statuses the case asks for, so the control
(all-devices-ble-wifi) is expected to pass — **not measured**. The class moves from (c) harness to a module
gap: the driver mirrors chip at 6170af84 where chip at 043d5633 maps the failure. Not checked: that step 0's
injected-wrong-password commissioning leaves the Go DUT's PASE session and fail-safe in the state the case
needs (`:327-343`), and how the server's ConnectMaxTimeSeconds bound interacts with the 20 s driver timeout.

`blecases_test.go:93` and `certifiability.md:1057`: the cited `wifi.py:415-440 at 6170af84` is right for that
commit and wrong for the harness pin; at 043d5633 the lines are `wifi.py:458-473` (AddNetwork), `:489-498` (SSID),
`:500-513` (PSK).

### F5 — `PT/TC_CNET_4_11_provisional.py` @ 043d5633 (1485 lines)

- **No CI header** (0 `BEGIN CI TEST ARGUMENTS`). `PT/test_metadata.yaml:46-48`: "Executed in Cirque CI
  (WiFiSwitchNetworkTest), requires dual Wi-Fi APs".
- Class `MatterTestCommissionedDevice`-based; step 0 is `commission_if_required` (`:1056`) — the case does not
  itself commission over BLE; the transport is whatever `--commissioning-method` gives. PICS `['CNET.S.F00']`
  (`:1115-1116`), `run_if_endpoint_matches(has_feature(NetworkCommissioning, kWiFiNetworkInterface))` (`:1123`).
- **Args:** `--wifi-ssid` / `--wifi-passphrase` = first AP (`:1131-1132`); two mandatory PIXITs in one
  `--string-arg`: `PIXIT.CNET.WIFI_2ND_ACCESSPOINT_SSID`, `PIXIT.CNET.WIFI_2ND_ACCESSPOINT_CREDENTIALS`
  (`:69-72`, `@pixit` `:1118-1122`). Timeout 900 s (`:44`, `:1051-1052`). Wildcard subscription disabled (`:1015`).
- **TH host requirements:** a Wi-Fi interface of its own that it re-associates between the two APs
  (`connect_wifi_linux` `:406`, via wpa_supplicant's control socket `/var/run/wpa_supplicant/<iface>` `:352-360`,
  `ip link`, `dhclient`/`dhcpcd` `:288-298`; macOS `networksetup` `:574-601`); on Linux `setup_class` **removes
  the LAN default route** (privileged) to force traffic through Wi-Fi and restores it in teardown (`:1018-1040`);
  mDNS discovery of the DUT after each switch (`:218`).
- **Steps required of the DUT** (`:1056-1108`): ArmFailSafe 900; Networks read; RemoveNetwork(1st SSID);
  AddOrUpdateWiFiNetwork(2nd AP); ConnectNetwork(2nd, breadcrumb 2) and be **reachable operationally on the 2nd
  AP** (steps 7-8), Breadcrumb == 2 (step 9); ArmFailSafe 0 → **revert to the 1st AP** and be reachable there
  (steps 10-12); again remove/add/connect (breadcrumb 3), reachable on the 2nd AP, CommissioningComplete, Networks
  shows the 2nd AP connected (steps 13-20).
- **Over BLE:** BLE would only cover step 0. Steps 7-17 need two real (or simulated) access points on distinct
  networks and a TH whose own Wi-Fi follows — chip's mock has one network (`MT/linux/wifi.py:896`, constructor
  takes one `ssid`/`password`; `:489` compares against that one SSID). With the repo's BLE leg as it is (one
  mocked AP, TH without Wi-Fi) the case is **not runnable**; that is a (c) harness row, matching the comment at
  `blecases_test.go:79-81`. The body of `change_networks` (`:699-820`) and `verify_operational_network`
  (`:946-…`): **not read**.

## (d) IDM/10.5 — does the device-type check read the declared revision?

At `043d5633`: **yes.**

- `MT/conformance.py:162-167`: `ConformanceAssessmentData` has `cluster_revision` and a new
  `device_type_revision: uint | None`.
- `:171-177`: `EmptyClusterGlobalAttributes(device_type_revision=uint(1))` — `cluster_revision` stays 1, the
  device-type revision is a parameter.
- `:329-336`: `class device_type_revision(revision)` — "current" (`Rev`) returns
  `conformance_assessment_data.device_type_revision`; the plain `revision` still returns `cluster_revision`
  (`:323-326`).
- `:640-647`: a `<revision>` tag parses to `device_type_revision` when `context ==
  ConformanceParseContext.DEVICE_TYPE`; `MT/spec_parsing.py:1841-1846` parses every device-type cluster
  requirement with that context (`parse_callable_from_xml` passes it on, `conformance.py:727-731`, children
  `:774`).
- `MT/device_conformance_tests.py:421-424`: `check_device_type` evaluates each cluster requirement with
  `EmptyClusterGlobalAttributes(device_type_revision=uint(device_type.revision))`, `device_type` being the
  endpoint's own DeviceTypeList entry (`:396-399`, loop `:406`); the element overrides get it too (`:478-480`).
- `PT/TC_DeviceConformance.py:137-148`: `test_TC_IDM_10_5` runs `check_device_type` and
  `check_device_type_revisions`; the latter compares the declared revision with the data model's
  (`device_conformance_tests.py:338-360`).

**Verdict: the finding closes** (as read; the case was not run). The cause recorded in
`notes/parity/matter_behaviour_findings.md:563-581` — `[Rev >= v2]` judged against revision 1 (`conformance.py
:139-147, :277-294` at 6170af84) — no longer exists: a revision-2 Casting Video Player evaluates `Rev` as 2.
Its route ("when the check reads the endpoint's declared revision, Messages returns to the default player") is
now open; the default-composition change needs a run of IDM/10.5 to confirm. Consequence to carry: since
`check_device_type_revisions` is part of the same case, a DeviceTypeList revision that differs from chip's data
model fails IDM/10.5 by itself (`:359-360`; the comparison's exact operator **not read**).

## (e) PDC in matter.js at effbe2151

**No — neither behaviour nor schema.**

- `packages/node/src/behaviors/network-commissioning/NetworkCommissioningServer.ts:18`: `export class
  NetworkCommissioningServer extends NetworkCommissioningBehavior {}` — the empty generated subclass (`:7` "THIS
  FILE WILL BE REGENERATED…"); this is the matter.js marker.
- `packages/model/src/standard/elements/network-commissioning.element.ts:22-27`: FeatureMap has three fields, WI
  (bit 0), TH (1), ET (2); no PDC bit. A grep of the file for `QueryIdentity`, `NetworkIdentity`,
  `ClientIdentity`, `PerDevice`, `PDC` has no hit (the only `AddOrUpdateWiFiNetwork` is `:106`). ClusterRevision
  default 2 (`:20`).
- `git grep -iE 'PerDeviceCredentials|"PDC"|QueryIdentity'` over `packages/node/src`, `packages/protocol/src`,
  `packages/nodejs/src`, `support/chip-testing`, `examples` at the pin: no hit. The only text mentioning
  `ClientIdentifier` is spec prose in `support/models/src/v1.x/spec.ts` (e.g. `v1.6/spec.ts:36359-36360`).
- The test servers override only scan/add/remove/connect/reorder:
  `support/chip-testing/src/cluster/TestNetworkCommissioningServer.ts:179-201` (Wi-Fi), `:217-247` (Thread).

So PDC in the module would be *Ahead of matter.js* with a schema gap on top (the snapshot carries no PDC
elements to take verbatim) — chip would be the behavioural authority. chip's PDC server code and the cases
TC_CNET_4_25-4_29: **not read**.

## Not read (summary)

- TIMESYNC 2.7-2.9: the compared values and tolerances (step labels only). 2.3's app in `ciTests.json`.
- TSTAT/4.5: read by step text and status lines; the helper bodies `:96-640` not line by line.
- ACS: assertion bodies between the steps; only headers, step texts, pipe commands and event names.
- ICDB/2.5 beyond steps and the two asserts; `icd_support.py:288-327` (`checkin_resume_wait_s`).
- `all-devices` / `lit-icd` app sources (what each `--device` composes, how the pipe commands are handled).
- chip's PDC server and CNET 4.25-4.29; `TC_CNET_4_11_provisional.py:699-1010`.
- U0(a) and U0(f) are other agents' parts.
