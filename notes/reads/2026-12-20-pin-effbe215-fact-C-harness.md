# Fact note C — matter.js tests, CHIP harness (support/chip-testing), CI: db91886c → effbe2151

Read 2026-12-20. matter.js at effbe2151 (`git -C ../matter.js rev-parse`), go-fabric at 1a9940af8
(wave/2026-12-20-pin-effbe215), ../connectedhomeip at 6170af8461b (= `CHIP_TEST_IMAGE_COMMIT`, Makefile:382).
All 20 commits are in db91886c..effbe2151 (94 commits; `merge-base --is-ancestor` each).
"measured" = read from the cited line; "inferred" is marked.

Frame, measured:
- No `TC-*.test.ts` under `support/chip-testing/test/cert` was added, removed or modified in the range (only
  AGENTS.md and six `tc-*-support.ts`), so `internal/chiptool/testdata/matterjs-cert-cases.json` changes only its
  `commit` field.
- matter.js `support/chip/sha.txt`: 2f7ff9bd (db91886c) → 043d5633 (effbe2151), 15 `[CHIP BUILD]` steps.
  go-fabric's harness stays at CHIP 6170af84 (Makefile:380-382) — the CHIP image is lifted separately
  (Makefile:376-379). Several commits below only follow CHIP commits newer than 6170af84; for those the verdict
  is "n/a now", with the item for the next CHIP image lift named.
- Precedent for harness-only commits: `notes/parity/pin-lifts.md:139`, `:370-405` ("not applicable — matter.js's
  own chip-testing harness").

## Commits

### 77961c0af test(cert): wait until the previous device's mDNS records expire (#5157)
- matter.js: `MdnsWithdrawal` (`packages/testing/src/chip/mdns-withdrawal.ts:13` `WITHDRAWN_RECORD_LIFETIME_MS = 1_250`, class `:30-55`); `State.deactivateSubject` stamps `deviceClosed()` (`state.ts:408`); every cert case awaits `recordsExpired()` before its first device starts (`cert/cert-dsl.ts:632`). Reason: all primary THs advertise discriminator 3840 and the process-wide mDNS cache keeps a withdrawn record 1 s (RFC 6762 §10.1).
- go-fabric: the Go TH starts one daemon per case on port 5540 with the default discriminator (`internal/chiptool/gocert_test.go:581-590`), and identifies it by port + host address (+ instance names) (`gocontroller_test.go:187-189`, `gocert_sc_test.go:98`). Its DNS-SD cache is opened per call, not shared across cases (`gocert_sc_test.go:49-56`). The chip-tool/avahi legs handle the stale-record race by a stable port (`bridge_test.go:254-262`, `:392-397`). No inter-case wait exists (grep `goodbye|withdraw|RFC 6762` in internal/chiptool: comments only).
- Verdict: n/a — inferred, not measured: the hazard is a cache shared across cases; the Go TH's is per case and the previous daemon is dead. A previous daemon's record would pass `isDaemon` (same host, port, discriminator) if it ever reached a new cache; no run shows that.
- Unit: none. (If a Go-TH case ever commissions "the daemon of the case before", this is the fix to copy.)

### 83f5c13a0 test(chip-testing): wait for the BlockAckEOF lines the BDX cases read (#5158)
- matter.js: `endOfTransferLines` waits for chip's `[DMG]` dump header + `BlockCounter` instead of the `[ATM]` lines (`support/chip-testing/test/cert/tc-bdx-support.ts:452-459`, `chipDumpHeader :301-307`); the `[ATM]` reader (`chipLines`, `chipSequence`) is deleted. Log-timing fix on the chip TH leg.
- go-fabric: the Go TH reads BDX messages off its own end of the transfer, no device log (`internal/chiptool/gocert_bdx_test.go:21-23`, `:48`, `:289`).
- Verdict: n/a (no log to wait for). Citations into this file stay valid where measured: `tc-bdx-support.ts:48` (`BDX_RECEIVER_ROLES`), `:117` (`serveOtaTransfer`); `gocert_su_test.go:261` cites `:271-294` (message kinds) — lines moved, re-check in the citation unit.
- Unit: citation unit (below).

### 22c01bd65 test(cert): report every commissionable node chip-tool discovers (#5154)
- matter.js: chip-tool adapter runs `discover … --discover-once false`, de-duplicates by instance name, rejects only when no node was recorded (`support/chip-testing/src/cert/ChipToolControllerAdapter.ts:2198`).
- go-fabric: none — no `discover` invocation of chip-tool in `internal/chiptool` (grep `"discover"|find-commissionable|discover-once`: 0 hits).
- Verdict: n/a (matter.js's chip-tool controller adapter).

### 612c71938 fix(chip-testing): add basic-video-player to the all-devices test app (#5151)
- matter.js: new test-app device `basic-video-player` (`support/chip-testing/src/devices/BasicVideoPlayerEndpoint.ts:123`; OnOff on, Play/Pause/Stop refused with InvalidStateForCommand while off, KeypadInput key list with CHIP's status codes), because CHIP's runner at a newer commit runs Test_TC_OO_2_2 against `all-devices --device basic-video-player` (commit message, connectedhomeip#75833). Also removes a duplicate CHANGELOG line.
- go-fabric: none; `grep -rn 'basic-video-player' ../connectedhomeip/src/python_testing ../connectedhomeip/scripts/tests` at 6170af84: 0 hits. The daemon's media device is the casting video player (`internal/chiptool/families_table_test.go:1076-1101`).
- Verdict: n/a now (test-app device for a CHIP run that does not exist at the harness commit; precedent pin-lifts.md:139).
- Unit: CHIP-image-lift note (below).

### 453698bff test(chip-testing): request a video stream bitrate the CHIP camera app accepts (#5139)
- matter.js: `VIDEO_STREAM.minBitRate/maxBitRate` 10000 → 500000 (`support/chip-testing/test/cert/tc-webrtcr-support.ts:88-89`), because CHIP raised `kMinBitRateBps` to 500000 (commit message, connectedhomeip#75600).
- go-fabric: chip-camera-app in the harness is built at 6170af84 (`internal/chiptool/gocert_camera_test.go:37`), where `kMinBitRateBps = 10000` (`../connectedhomeip/examples/camera-app/linux/include/camera-device.h:62`, measured). The daemon's own camera mirrors that value (`examples/reference-bridge/camera.go:104` `camMinBitRate = 10000`, `:331`). Citation `tc-webrtcr-support.ts:139-145` (gocert_camera_test.go:38, families_table_test.go:82) still lands on `cameraAppPath` (`:143`), values replaced in place.
- Verdict: n/a now (follows a CHIP commit newer than the harness's).
- Unit: CHIP-image-lift note: `camMinBitRate` and any stream request of the CAMERA-GO leg against chip-camera-app must be re-read against `kMinBitRateBps` at the new commit.

### 1504c984a test(chip-testing): add the power-source-simulated device and update the CHIP SHA (#5104)
- matter.js: test-app device `power-source-simulated`, a battery losing 2.5 %/s to null with voltage 3.0→2.0 V (`support/chip-testing/src/devices/PowerSourceEndpoint.ts:31-63`, `:125-136`) for CHIP's TC_PS_2_3 (10 s Q-quality limit); `PWRTL/2.2/run2` excluded (`test/core/PWRTL.test.ts:13-14`); CHIP removed rvc-app — image installs the RVC PICS from the all-devices-app tree and at the former rvc-app path (`support/chip/Dockerfile:266-273`), workflows drop `--app-path rvc:`; sha.txt moved.
- go-fabric: at 6170af84 TC_PS_2_3 runs on `${ALL_CLUSTERS_APP}` and its PICS is `PWRTL.S` (`../connectedhomeip/src/python_testing/TC_PS_2_3.py:24`, `:53-54`), row `PS/2.3` "not applicable" (`docs/certifiability.md:588`); `examples/rvc-app` exists at 6170af84 (`ls ../connectedhomeip/examples`), cited in `cluster/modebase/modebase_server.go:875`, `examples/reference-bridge/control.go:472-473`.
- Verdict: n/a now (CHIP-commit follow-up; nothing of it exists at the harness commit).
- Unit: CHIP-image-lift note: (a) a decreasing-battery mode on the daemon's PowerSource device so PS/2.3 has changes to rate-limit; (b) every `examples/rvc-app/...` citation moves to all-devices-app's robotic-vacuum-cleaner.
- Side finding (existing text, for the Fable re-read): `families_table_test.go:873` / `docs/certifiability.md:590` say of PWRTL/2.2 "matter.js test/core/PWRTL.test.ts excludes it for the same reason". Measured: at db91886c PWRTL.test.ts excludes only `PWRTL/2.1/run1`; at effbe2151 it excludes `PWRTL/2.2/run2` with the reason "targets an all-devices-app device type that matter.js does not implement" (`:13-14`) — not the ElectricalCircuit-feature reason. The parenthesis does not hold at either pin. The schema half still holds at effbe2151 (`packages/model/src/standard/elements/power-topology.element.ts:22-25`: NODE, TREE, SET, DYPF).

### c2abffc78 test(chip-testing): run SOIL 2.2 with a SetSimulatedSoilMoisture backchannel (#5079)
- matter.js: backchannel command `setSimulatedSoilMoisture` (`packages/testing/src/device/backchannel.ts:24`, `:141-145`); the soil-sensor test device sets `soilMoistureMeasuredValue` (null allowed) for its own endpoint (`support/chip-testing/src/devices/SoilSensorEndpoint.ts:33-39`); SOIL/2.2 runs on the all-devices soil sensor (`test/app-fast/SOIL.test.ts:11-17`); unit cases `all-devices-test-instance.test.ts:426-460`.
- go-fabric: already — app-pipe `SetSimulatedSoilMoisture` (`examples/reference-bridge/control.go:296-298`, `control_actions.go:28-49`, after chip's AllClustersCommandDelegate), test `examples/reference-bridge/fleet_node_test.go:22-26`, family row `internal/chiptool/families_table_test.go:789-792`.
- Verdict: already (go-fabric was ahead; chip is its source). Difference, measured: matter.js ignores a command for another endpoint (`SoilSensorEndpoint.ts:36` returns undefined), go-fabric refuses it (`control_actions.go:43-45`) as chip does — harness app, no by_design weight.

### 1c7fda6b7 test(chip-testing): probe mDNS presence and withdrawal on the wire (#5085)
- matter.js: the cert harness's mDNS evidence no longer reads a cache. `probeMdns` (`support/chip-testing/src/cert/mdns-probe.ts:250`) sends its own queries without known answers and counts only answers received inside a probe's grace; verdict rule in `Observation.stateAt` (`:176-189`): presence = an answer with TTL>0 inside a round's send→grace window; absence = 2 silent probes (`SILENT_PROBES :43`, interval 2 s `:33`, grace 1 s `:40`) on proven interfaces. An absence is checked together with a record that must answer (`MdnsControl :96`, `assertProbeOptions :372`; missing control throws). Consequences in the cases: `recordUnpair` now proves the removed fabric's operational instance answers before `decommission()` and stops answering within 10 s (`test/cert/tc-dd-support.ts:1620-1672`); `fabricRemovalCase` step 7 is the control of step 10 (`tc-cadmin-support.ts:735`, `:747`); `checkWindowAdvertised` keeps the control for `noRecordOrNoPase` (`:294-299`, `:364-376`); the check that nothing is commissionable no longer has instance names; `operationalRecords` is all-or-none. `mdns-check.ts` rewritten (`expectMdns :57`, `checkMdns :92`, `discoverCommissionable :191`). Recorded reasons (cert/AGENTS.md): a cache-based probe passed TC-DD-3.20 step 4 35 ms before the device published; a cache-based absence check failed CADMIN-1.17/1.18 step 10 on chip-local by waiting out a TTL.
- go-fabric: the Go TH's checks are cache-based: `goTH.commissionable` → `discovery.Scanner.FindCommissionable` (`internal/chiptool/gocert_sc_test.go:58-117`); `awaitOperational` → `Names.Browse`, where "the instances already cached from an earlier browse count at once" (`gocert_sc_test.go:270-288`, `client/discovery/browse.go:36-44`). Absence checks without a preceding presence control: `noRecordOrNoPase` (`gocert_commissioning_test.go:551-566`), TC-DD-3.20 step 3 (`gocert_dd_test.go:286-312`, no "answers before removal"), CADMIN-1.17 step 10 (`gocert_app_test.go:214-225`). Go already checks the withdrawal on the network where matter.js at db91886c took only the log.
- Verdict: copy-to-harness. The mirrored helpers changed meaning at the pin (evidence rule, positive control, recordUnpair's third proof, step 7 as control of step 10); go-fabric's comments cite the old bodies (`mdns-check.ts:171`, `:79`, `:139-159`, `:162-164` at gocert_sc_test.go:59-72; `tc-cadmin-support.ts:266-302`, `:685-1002`; `tc-dd-support.ts:1621-1651`).
- Unit: "Go-TH mDNS evidence": presence check before every absence check (DD-3.20 step 3, CADMIN-1.17/1.18 step 7→10, window checks before `noRecordOrNoPase`), absence judged on answers received after the action; decide whether `internal/chiptool` gets a wire probe of its own or `client/discovery` a fresh-answer mode. Fable verdict first: whether the Go cache path can show the two failure modes matter.js recorded (not measured here).

### 12dac8568 test(chip-testing): prove mDNS presence and withdrawal from fresh evidence (#5084)
- matter.js: first form of the above (`mdns-evidence.ts`, dated cache records); added and then deleted inside the range by #5085 (file absent at effbe2151; `git diff --name-status` shows neither A nor D).
- go-fabric: as #5085.
- Verdict: n/a (superseded inside the range; read #5085).

### cc145ac79 test(chip-testing): claim the chip-tool commissioner name in start() (#5078)
- matter.js: `ChipToolControllerAdapter` claims its commissioner name (alpha/beta/gamma pool) in `start()`, refuses a second start and use while not running; cert/AGENTS.md notes on N `onUpdate` calls per chip-tool subscription on one path and on steps after a capability-skipped step.
- go-fabric: `--commissioner-name` is a per-call field (`internal/chiptool/controller_test.go:71-76`, `interactive_test.go:144-145`); no pool, no adapter lifecycle.
- Verdict: n/a (adapter-internal resource handling).

### 807ae86bf test(chip-testing): run TC-WEBRTCR on the matterjs-server controller leg (#5086)
- matter.js: matterjs-server adapter loses the `webrtc-requestor` capability gap (`support/chip-testing/src/cert/MatterServerControllerAdapter.ts:346-363`, `:432`); endpoint number read from the server's log; server takes the early-signal hold itself (cert/AGENTS.md).
- go-fabric: WEBRTCR rows stay "(c) harness — prompt-driven runner is a follow-up" (`internal/chiptool/families_table_test.go:62-68`, `:79-87`); the Go acceptance is CAMERA-GO (`gocert_camera_test.go:32-44`). The row text cites `prompt-driven-python-test.ts:41` — the class is at `:47` at effbe2151 (shifted by #5089).
- Verdict: n/a for the module (another controller's adapter; whether go-fabric-server wants a matterjs-server-style leg is that repository's question, not read here).
- Unit: citation unit.

### 7cce397c3 test(node): hold the re-announcement open in the OTA consent-during-update cases (#5107)
- matter.js: test helper answers only the first intercepted announcement and keeps later ones open (`packages/node/test/behaviors/ota/OtaTest.ts:4287-4290` region; diff hunk @@ -4284); determinism on Node 20, no assertion changed.
- go-fabric: `OtaTest.ts` is `partial` (43 Go tests, 70 missing; `script/testparity/register.json`); the cases this helper serves ("…consented while it applied/ran…") are in `missing`.
- Verdict: n/a (no behaviour, no assertion; cases not ported yet).

### bcd317933 test(node): make the OTA stall-check test independent of host speed (#5100)
- matter.js: the case "resets an update that followed an ended attempt when the stall check finds no new attempt, failed ${failed}" intercepts the announcer after the restart and asserts `announcements: failed ? 0 : 1` (`OtaTest.ts` hunk @@ -5184; one new expectation).
- go-fabric: that case is in `missing`; the register's reason names the group "the two cases of OtaTest.ts:5122 (the controller stops and starts; Go's Manager is terminal after Close)".
- Verdict: n/a now. When the case is ported or its exclusion re-stated, the announcement count belongs to it. The register's line `OtaTest.ts:5122` must be re-read at the pin (file grew by 435 lines in the range).

### a7ec76e6a test(chip-testing): run the unit specs no CI job ran and type the chip verdict errors (#5089)
- matter.js: three unit specs moved to `test/cert-framework/`; typed errors `ChipTestNoVerdictError`, `ChipCertTestSkippedError`, `ChipCertTestUndrivenError` (`packages/testing/src/chip/chip-test-common.ts:84`, `:98`); verdict parsing itself unchanged; `CNET/4.1, 4.9, 4.15, 4.16` now run with `--endpoint 0` and skip themselves, `CNET/4.23` and `CNET/4.11.provisional` stay excluded (`support/chip-testing/test/core/CNET.test.ts:8-31`).
- go-fabric: verdict reading `internal/chiptool/chipcases_test.go:343`, `:368` (unchanged meaning). CNET: 4.1/4.9/4.15/4.16/4.23 are PICS-not-applicable rows (`docs/certifiability.md:443-462`); `--endpoint 0` for 4.25-4.29 (`families_table_test.go:526-535`).
- Verdict: n/a (runner error classes; CNET list follows a CHIP commit where 4.11 is `4.11.provisional`).
- Side finding for the Fable re-read: `families_table_test.go:516` "matter.js test/core/CNET.test.ts excludes the same set" and `:529` "passes it to 4.29" — at effbe2151 the excluded-and-not-run set is {4.23, 4.11.provisional}, and `--endpoint 0` goes to eight cases (`CNET.test.ts:28-31`); the comment needs restating at the pin.

### df21a4512 test(chip-testing): say what an unverified apply and the unattributed chunk text mean (#5105)
- matter.js: wording of the unverified-apply detail now covers "deferred or refused" (`tc-bdx-support.ts:214-216`); comment fixes in `InProcessControllerAdapter.ts` and `tc-support.ts:2571`.
- go-fabric: the matching note carries the old wording (`internal/chiptool/gocert_bdx_test.go:51-52`: "had not asked to apply the image when the TH stopped waiting").
- Verdict: n/a (evidence wording). Whether Go's `s.applied == false` also covers a deferred/refused apply was not read; if so the note's text is as incomplete as matter.js's was.
- Unit: citation unit (re-word with it, optional).

### 688e33db4 fix(chip): read no slow_tests list in the test descriptor generator (#5092)
- matter.js: `support/chip/support/generate-test-descriptor` no longer reads `test_metadata.yaml`'s `slow_tests` nor emits `isSlow` (hunks @@ -272, @@ -437), because CHIP replaced the list by run tags (commit message).
- go-fabric: reads the image's `/bin/generate-test-descriptor`, "byte-identical to matter.js 862ad75f's" (`internal/chiptool/chipcoverage_test.go:40-41`, `families_table_test.go:304-305`); `isSlow` is read nowhere (grep: 0 hits); the image is unchanged.
- Verdict: n/a now. At the next CHIP image lift the generator in the base image differs from 862ad75f, and the cited lines (`generate-test-descriptor:290`, `:344-345`, `:401`, `:494`) shift by −3 after `:272`.

### 53212269d test(chip-testing): follow new CHIP test runs and update the CHIP SHA (#5072)
- matter.js: test-app smoke-co-alarm adds a battery Power Source on a sibling endpoint with position tag Middle, power-source Top (`support/chip-testing/src/devices/SmokeCoAlarmEndpoint.ts:24`, `PowerSourceEndpoint.ts:120`); `PS/2.1` registered without a forced endpoint (`test/app-slow/PS.test.ts`); solar-power runs excluded (`DESC/2.3/run4`, `IDM/10.2|10.3|10.5|10.6|14.1/run4`, `PWRTL/2.1/run3`); `CNET/4.11.provisional` excluded; sha.txt moved.
- go-fabric: the daemon's smoke alarm already carries its PowerSource part (`examples/reference-bridge/fleet.go:1200-1203`), PS runs on `dtPowerSource` (`internal/chiptool/families_table_test.go:968-972`); `IDM/10.5` flag as matter.js (`:648-652`, still true: `IDM.test.ts` passes `fail_on_extra_clusters:False`). `solar-power`: 0 hits in ../connectedhomeip python tests at 6170af84.
- Verdict: n/a now (run list of a newer CHIP commit); the composition half is already there.
- Unit: CHIP-image-lift note: duplicate PowerSource device types among siblings need distinct Descriptor TagList (CHIP's topology check, commit message) — check the daemon's composition then; not checked now.

### eb0135e9f ci: run the YAML tests on the CHIP commit of the image (#5182)
- matter.js: YAML and python-repl CI jobs build chip-tool at `support/chip/sha.txt` instead of CHIP master (`.github/actions/prepare-chip-testing/action.yml:48-53`); caches keyed by commit; path filter fixed.
- go-fabric: already the design — one image is the single source for commissioner, cases and apps (Makefile:353-356), CHIP source checked out at `CHIP_TEST_IMAGE_COMMIT` (Makefile:382, `:428`).
- Verdict: already.

### 40cfe90f6 ci: test a new CHIP SHA in its PR before the image is published (#5175) / 04ce6f2ef ci: publish the image of the merged CHIP SHA PR without building it again (#5180)
- matter.js: publishing split into `publish-manifest <tag>` and `publish-latest` (`support/chip/bin/publish-latest:20-23` still tags `ghcr.io/matter-js/chip:latest` and `:<CHIP commit>`); images identified by a content hash of `support/chip` (`.github/scripts/chip-image.sh`); SHA PR tested before publish, artifact reused on main.
- go-fabric: `CHIP_BASE_IMAGE ?= ghcr.io/matter-js/chip@sha256:d6f1de89…` and `CHIP_TEST_IMAGE ?= ghcr.io/thingfabric/go-fabric-chip@sha256:a22ed731…` (Makefile:380-381); the image Dockerfile takes the base by the same digest (`internal/chiptool/image/Dockerfile:53`, `:202`) and three build scripts from matter.js at 862ad75f (`:54`, `:79-81`: clone-chip, bootstrap-chip, build-one — none of them changed in the range; `git diff --stat db91886c effbe2151 -- support/chip/` lists only AGENTS.md, Dockerfile, README.md, bin/publish-*, sha.txt, support/generate-test-descriptor).
- Verdict: n/a — `CHIP_TEST_IMAGE` is not affected: it is the module's own image, pinned by digest, built from a digest-pinned base; repository name and tag scheme of the base are unchanged. Not measured: that the registry still serves digest d6f1de89… (no pull or manifest inspect was run; unverified).

## Test files changed under `packages/*/test` (db91886c..effbe2151)

`git -C ../matter.js diff --stat db91886c effbe2151 -- 'packages/*/test/*'`: 49 files, +10182 −691.
(The pathspec `'packages/*/test'` without `/*` matches nothing — it printed an empty stat.)
Register = `script/testparity/register.json` (entry per path, `snapshotSha`), snapshot = `script/testparity/matterjs_tests.json`
(commit db91886c, roots: general, model, node, nodejs, nodejs-ble, protocol, thread-br-client, types).

Modified, tracked (snapshot + register; `snapshotSha` drifts, entry to re-read) — 36:

| File | Register status |
| --- | --- |
| general/test/log/LoggerTest.ts (+381) | excluded js-runtime-only |
| general/test/transaction/TransactionTest.ts (+148) | excluded js-runtime-only |
| general/test/util/DeepCopyTest.ts, DeepEqualTest.ts, NumberTest.ts | excluded js-runtime-only |
| general/test/util/MockFetchTest.ts | excluded test-infrastructure |
| node/test/behavior/cluster/BehaviorSchemaValidationTest.ts | excluded js-runtime-only |
| node/test/behavior/cluster/ClusterBehaviorFeaturesTest.ts | partial (1 Go) |
| node/test/behavior/cluster/ClusterBehaviorTest.ts | ported (1) |
| node/test/behaviors/color-control/ColorControlServerTest.ts (+2844) | partial (5) |
| node/test/behaviors/descriptor/DescriptorServerTest.ts (−92) | ported (17) |
| node/test/behaviors/group-key-management/GroupKeyManagementServerTest.ts (+320) | partial (5) |
| node/test/behaviors/groupcast/GroupcastServerTest.ts (+138) | partial (30) |
| node/test/behaviors/identify/IdentifyServerTest.ts (+320) | partial (1) |
| node/test/behaviors/level-control/ColorTemperatureCouplingTest.ts (+343) | partial (2) |
| node/test/behaviors/level-control/LevelControlServerTest.ts (+1299) | ported (4) |
| node/test/behaviors/level-control/OnOffCouplingTest.ts | partial (3) |
| node/test/behaviors/ota/OtaTest.ts (+435) | partial (43; 70 missing) |
| node/test/behaviors/thermostat/AtomicWriteHandlerTest.ts, PresetsAtomicWriteTest.ts, SchedulesConfigurationTest.ts | partial |
| node/test/behaviors/thermostat/PresetsConfigurationTest.ts, SchedulesAtomicWriteTest.ts, ThermostatSuggestionsTest.ts | ported |
| node/test/endpoint/server/InteractionProtocolTest.ts | partial (22) |
| node/test/node/ClientChunkedWriteTest.ts | ported (2) |
| node/test/node/PeerBehaviorTest.ts | partial (1) |
| nodejs-ble/test/NobleBleChannelTest.ts | ported (3) |
| protocol/test/action/client/InputChunkTest.ts (+108) | ported (5) |
| protocol/test/bdx/BdxTest.ts (+1647) | partial (13) |
| protocol/test/ble/BtpSessionHandlerTest.ts (+99) | ported (37) |
| protocol/test/codec/MessageCodecTest.ts | partial (8) |
| protocol/test/common/BleScannerTest.ts | partial (29) |
| protocol/test/interaction/InteractionClientMessengerTest.ts (+147) | partial (10) |
| protocol/test/mdns/CommissionableMdnsScannerTest.ts (+60) | ported (3) |
| protocol/test/mdns/MdnsServerTest.ts (+52) | partial (15) |

New, inside the roots, NOT in snapshot or register (each needs an entry) — 10:
`node/test/behavior/internal/BehaviorBackingTest.ts`, `node/test/behaviors/access-control/AccessControlEventTest.ts`,
`node/test/behaviors/color-control/ColorControlScenesTest.ts`, `node/test/behaviors/dishwasher-mode/DishwasherModeServerTest.ts`,
`node/test/behaviors/level-control/LevelControlScenesTest.ts`, `node/test/behaviors/mode-select/ModeSelectServerTest.ts`,
`node/test/endpoint/properties/CommandsTest.ts`, `node/test/node/PasePairingTimeoutTest.ts`,
`nodejs-ble/test/BlenoBleServerTest.ts`, `protocol/test/session/secure/CaseServerTest.ts`.

Not tracked by design — 3: `protocol/test/bdx/bdx-helpers.ts` (M; no snapshot entry — a helper, not a `*Test.ts`),
`packages/testing/test/chip/ChipTestCommonTest.ts` (M) and `packages/testing/test/chip/MdnsWithdrawalTest.ts` (A):
`packages/testing` is outside the roots (`script/testparity/render.go:74-77`).

Removed files under `packages/*/test`: none (`--diff-filter=D` empty).

## `support/chip-testing/test` (not a testparity root: 0 hits for `support/chip-testing` in register.json and matterjs_tests.json)

- `test/cert/`: no file added or removed; modified AGENTS.md, tc-bdx-support.ts, tc-cadmin-support.ts,
  tc-cadmin-window-support.ts, tc-dd-support.ts, tc-support.ts, tc-webrtcr-support.ts. Tracked by
  `internal/chiptool/testdata/matterjs-cert-cases.json` only as the list of `TC-*.test.ts` — unchanged.
- `test/cert-framework/`: added `basic-video-player.test.ts`, `mdns-probe.test.ts`; moved in from `test/`:
  `EndpointValidation.test.ts`, `GenericTestApp.test.ts`, `NamedPipeCommandHandler.test.ts`; `mdns-evidence.test.ts`
  added and deleted inside the range. Not tracked by any register. One go-fabric citation into this directory:
  `examples/reference-bridge/fleet_energy_reporting_test.go:71`, `:243-244` cite `all-devices-test-instance.test.ts:244-348`
  — the electrical-sensor describe is at `:319-424` at effbe2151.
- `test/core`, `app-fast`, `app-slow`: CNET, DESC, IDM, PWRTL, SOIL, PS run lists (see #5072, #5079, #5089, #5104).

## Citations into changed harness files (go-fabric, `at db91886c`), to re-range

Counts of mentions (grep -F, without docs/history): tc-dd-support 52, InProcessControllerAdapter 50, tc-cadmin-support 32,
tc-support.ts 25, controller-adapter 22, python-test 21, generate-test-descriptor 17, tc-cadmin-window-support 13,
tc-webrtcr-support 12, all-devices 12, PowerSourceEndpoint 11, backchannel.ts 11, tc-bdx-support 9, cert-dsl 8, state.ts 7,
SoilSensorEndpoint 6, MatterServerControllerAdapter 6, mdns-check 3. Measured shifts: `fabricRemovalCase` 685 → 735;
`discoverCommissionable` mdns-check.ts 171 → 191; `recordUnpair` 1621 → 1620; `recordBackInCommissioningMode` 1679 → 1691;
`backchannel.ts` +1 line after `:24` and +10 after `:141`; `PromptDrivenPythonTest` 41 → 47; `cert-dsl.ts` +2 after `:629`.

## Summary

1. 20 commits: 1 copy-to-harness (#5085, with #5084 superseded inside the range), 2 already (#5079 SOIL backchannel, #5182 image-commit runs), 0 port, 17 n/a — of these 6 are "n/a now" because they follow CHIP commits newer than the harness's 6170af84 (#5151, #5139, #5104, #5072, #5092, CNET part of #5089).
2. Proposed units: (U1) Go-TH mDNS evidence — presence control before every absence check, fresh answers (DD-3.20 step 3, CADMIN-1.17/1.18 steps 7/10, `noRecordOrNoPase`), Fable verdict first; (U2) testparity snapshot refresh: 36 tracked files with drifted sha to re-read, 10 new files to classify (ColorControlScenes, LevelControlScenes, ModeSelectServer, DishwasherModeServer, AccessControlEvent, CaseServer, PasePairingTimeout, Commands, BehaviorBacking, BlenoBleServer); (U3) citation re-range for the harness files listed above plus `matterjs-cert-cases.json` commit field (case list unchanged).
3. Two existing reference statements do not hold at the pin and need the Fable re-read with U3: PWRTL/2.2 "matter.js PWRTL.test.ts excludes it for the same reason" (families_table_test.go:873, certifiability.md:590 — false at both pins) and CNET "excludes the same set / passes it to 4.29" (families_table_test.go:516, :529).
4. `CHIP_TEST_IMAGE` is not affected by #5175/#5180 (own image, digest-pinned base, build scripts fetched at 862ad75f and unchanged); unverified only that the registry still serves the base digest. A CHIP image lift (6170af84 → 043d5633 is 15+ CHIP steps) would bring: rvc-app removed, camera `kMinBitRateBps` 500000, PS/2.3 on a decreasing battery, solar-power/basic-video-player runs, `4.11.provisional`, descriptor generator without `slow_tests`.
5. Owner decision: none critical from group C. The one choice with weight — whether the CHIP image lift joins this wave or stays a separate one — is effort that would break the wave plan if joined; recommendation: separate wave, this lift records the six items above in pin-lifts.md.
