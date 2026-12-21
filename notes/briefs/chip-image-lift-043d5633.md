# CHIP image lift 6170af84 → 043d5633 (wave plan)

Planned 2026-12-21 (Fable, read-only). Harness commit today `6170af8461b10b1766044122ac83332c6d00ab20`
(`Makefile:382`), target `043d5633caf595cf69465d9fe9ae69d58b729ab9` (matter.js effbe2151
`support/chip/sha.txt`). Read at: `../connectedhomeip` (objects of both commits, 797 commits apart —
`git rev-list --count`), `../connectedhomeip-043d5633` (worktree of the same repository), `../matter.js`
at effbe2151. "measured" = read from the cited line or command; "inferred" and "not measured" are marked.

**This is the module's first CHIP commit lift** — measured: `git log -G'^CHIP_TEST_IMAGE_COMMIT' -- Makefile`
lists one commit (65d719075, #23). There is no precedent section in `notes/parity/pin-lifts.md` and no chip
relabel mechanism (§3).

## 0. Correction to the coordinator's measurement

`make chipcases-check chipdm-check CHIP_ROOT=../connectedhomeip-043d5633` exit 0 says **nothing about
043d5633**. Measured: both guards read the object store at the Makefile's `CHIP_TEST_IMAGE_COMMIT`, not the
working tree (`internal/chiptool/chipcoverage_test.go:93-110` `git ls-tree <commit>` / `cat-file --batch`;
`:160` `harnessChipCommit`; `internal/chipdm/crosscheck_test.go:90`, `:99-104` `ReadChipModel(root, pin, …)`),
and the worktree shares `../connectedhomeip/.git` (`git rev-parse --git-common-dir`). The run re-measured
6170af84. What holds instead:

- chipdm: `git diff --stat 6170af84 043d5633 -- data_model/{1.4,1.4.1,1.4.2,1.5.1,1.6,1.6.1}` is empty
  (measured) — the six trees are identical, so `chipdm-check` keeps its result. `acknowledged.go` does not move.
- chipcases: **will fail** once the commit moves, until the golden file and the table follow (§2.3).

## 1. The image (`internal/chiptool/image/Dockerfile`)

Measured:

- `git -C ../matter.js diff --stat 862ad75f effbe2151 -- support/chip/` lists AGENTS.md, Dockerfile, README.md,
  `bin/publish-{arch,latest,manifest}`, `sha.txt`, `support/generate-test-descriptor`. **clone-chip,
  bootstrap-chip, build-one, install-chip-python are unchanged** — `MATTERJS_COMMIT` (`Dockerfile:54`) can move
  to effbe2151 with byte-identical scripts (`:79-81`), and every `build-one:NN` / `install-chip-python`
  line cited in the header and stage comments stays valid; only the `862ad75f` labels move.
- Build targets at 043d5633 under the names the Dockerfile uses: `examples/jf-admin-app/linux/BUILD.gn:37`
  `executable("jfa-app")`; `examples/jf-control-app/BUILD.gn:169` `executable("jfc-app")`;
  `examples/chip-tool/BUILD.gn:151` `chip-tool`; `examples/all-clusters-app/linux/BUILD.gn:165`
  `chip-all-clusters-app`; `src/tools/push_av_server/{requirements.txt,hypercorn.patch,src/server.py}` exist;
  `src/controller/flags.gni:25` `chip_support_webrtc_python_bindings = false` (same line).
- What moved under the Dockerfile's assumptions:
  - `scripts/setup/constraints.txt` is **gone**; bluezoo's pin is `scripts/setup/requirements.constraints.txt:25`
    (`bluezoo==1.0.2`, same version) — header comment `Dockerfile:22` re-cited, the `pip install bluezoo==1.0.2`
    (`:216`) unchanged.
  - `.github/workflows/tests.yaml`: `JF_ADMIN_APP`/`JF_CONTROL_APP` 1192-1193 → `:1314-1315`, `PUSH_AV_SERVER`
    1199 → `:1321` (Dockerfile `:10`, `:14`; `chipcases_test.go:273`). `tests.yaml:301-302, :486-488` (ble-wifi
    build, Dockerfile comment before `ble_one`) — **not re-read**.
  - `src/controller/python/BUILD.gn`: the four `sed` deletions still have targets (`:325` ipdb, `:456` ipython,
    `:458` ipykernel, `:461` pygobject) and `dbus-python==1.2.18` is still at `:460`; the file moved by
    +1/−2 lines elsewhere, so the cited `:122-129, :147-150, :183-192, :286-300` need a re-read.
  - `src/tools/push_av_server/requirements.txt` gained `opentelemetry-api!=1.46.0`; README's patch command moved
    to `:20-25` (Dockerfile cites `:19-25`).
  - `examples/jf-admin-app/linux/args.gni` now imports `examples/platform/linux/openthread.gni`, and both JF
    apps set `pw_rpc_CONFIG = …:large_encoding_buffer` (`with_pw_rpc.gni`). clone-chip drops the `openthread`
    submodule (`clone-chip:30`) and build-one passes `chip_enable_thread=false` (`build-one:62`). **Not measured:
    that `jfa-app` still generates and links without that submodule.** The jf-admin-app tree was restructured
    (`linux/JFAManager.cpp`, `JFADatastoreSync.cpp` deleted, moved to `jfa-common/`; 30 files, +4906/−1192).
  - `.gitmodules`: pigweed now from `github.com/google/pigweed`, mbedtls 3.6 — bootstrap-chip's behaviour on
    it is covered only by matter.js having built its image at this commit (inferred, base image exists).
- Base image content that changes with `ghcr.io/matter-js/chip@sha256:85ca8edc…` (matter.js Dockerfile diff
  862ad75f..effbe2151, measured): adds `/bin/chip-tv-app` (`:173`), `/bin/chip-lock-app` (`:177`),
  `/credentials/development/commissioner_dut` (`:257`), the RVC PICS at both the all-devices path and the former
  rvc-app path (`:266-273`). **It builds no all-devices-app** (no `build-one all-devices-app` line; `grep
  all-devices` hits only the PICS copies) and no `lighting-app-data-mode-no-unique-id`.
- The base image's `/bin/generate-test-descriptor` is no longer "byte-identical to 862ad75f's"
  (`chipcoverage_test.go:40-41`, `families_table_test.go:304-305`). At effbe2151: glob `:279` (was :290),
  import-failure `except` `:284` (was :290-296 range), `get_existing_test_names` `:341` (was :344-345),
  `removeprefix` `:394` (was :401), `semantic_name_pattern` `:485` (was :494). `isSlow` gone (read nowhere in
  go-fabric). `normalize_app_name` removed: the descriptor's `app` is now the raw `${…_APP}` string —
  go-fabric's `descriptorNode` has no `app` field (`chipcases_test.go:98-106`), so no effect. YAML run arguments
  now `shlex.split` (`:167`) — arrive as lists, which `descriptorArgs` takes (`chipcases_test.go:257-270`).
  New: a class loaded once (`loaded_classes`, `:303-309`).
- `chip-image.yml` passes `CHIP_TEST_IMAGE` and `CHIP_COMMIT` from the Makefile as build args (`:45-51`), not
  `MATTERJS_COMMIT` — that one is the Dockerfile default alone.

## 2. What 6170af84..043d5633 touches in what go-fabric runs

### 2.1 Reference apps and chip-tool

- chip-tool (`git diff --stat -- examples/chip-tool`: 7 files, +114/−29, measured): only additions —
  `delay-report-min-ms`, `delay-report-jitter-ms` (ClusterCommand.h), `dcl-disable-https-validation`,
  a `Shutdown` in discover, `ResetArguments` after a failed interactive parse. No argument removed or renamed
  in the diff; `commands/common/CHIPCommand.cpp` (storage, argv handling) is not in the stat. Inferred: the
  suite's invocations (`harness/chiptool.go`) need no change. `--delay-report-*` is a new lever for the
  DelayReportData cases — certification wave, not this one.
- Examples removed at 043d5633 (`git ls-tree` both commits): `air-purifier-app`, `air-quality-sensor-app`,
  `dishwasher-app`, `rvc-app`, `window-app`. go-fabric starts none of them (grep of `internal/chiptool/*.go`,
  `chiptool.yml`, Makefile: only comments name rvc-app).
- chip-camera-app (`examples/camera-app/linux/include/camera-device.h`, measured diff): `kMinBitRateBps`
  10000 → 500000 (`:65`), **`kMinResolutionHeight` 480 → 360** (`:55`, not in the fact note), chime manager
  removed from the camera app (CHIME cases now run on `all-devices --device chime`), privacy-zone masking and
  ambient-context sensing added.

### 2.2 Python case headers — run1 (what `firstRun` keeps, `chipcases_test.go:215-231`)

Measured with a script over `src/python_testing/*.py` at both commits (CI block parsed as YAML, lowest
`run<N>`): run1 `app` changed in 98 files (mostly `${ALL_CLUSTERS_APP}` → `${ALL_DEVICES_APP}`, FAN/CHIME →
all-devices, CC/LVL/OO → `${LIGHTING_APP_NO_UNIQUE_ID}`), `app-args` in 90 (adds `--device …`). go-fabric
ignores both except the three mirrored camera switches (`chipcases_test.go:310-321`) — `TC_AVSM_2_10` run1
gains `--camera-test-videosrc`, which the daemon then receives.

`script-args` after `scriptArgs`' filter (`chipcases_test.go:823-860`) differ in:

| Case file | Change | Effect here |
| --- | --- | --- |
| TC_CCTRL_2_2/2_3, TC_ECOINFO_2_1/2_2, TC_MCORE_FS_1_1/1_2/1_5 | `th_server_app_path:${ALL_CLUSTERS_APP}` → `${ALL_DEVICES_APP}` | `harnessAppPaths` (`chipcases_test.go:277-283`) has no `${ALL_DEVICES_APP}` and the image carries no such binary: a case that runs passes the literal on. ECOINFO is excluded (`families_table_test.go:763-767`); CCTRL / MCORE rows to be read by the unit |
| TC_SU_2_2 | adds `provider_app_pipe:/tmp/provider_2_2_fifo`, `provider_app_pipe_out:…`, timeout 2100 → 3100 | OTA plumbing (`otaplumbing_test.go:64-98` keeps unknown args; the pipes must exist) |
| TC_SU_2_5 | drops `ota_image_download_timeout:300` | none expected |
| TC_SU_2_7 | file deleted (also `Test_TC_SU_2_5.yaml`, `Test_TC_SU_2_7.yaml`) | row `SU/2.7`, the comment `otaplumbing_test.go:66` |
| TC_OCC_2_3 | drops `--bool-arg simulate_occupancy:true` | the case takes its non-simulated path — read it |
| TC_DISHALM_2_1, TC_DeviceConformance | flag renamed `…_test_event_and_sve_only_disallowed_for_certification` | passed through; grep the table for the old names |
| TC_FAN_2_1/3_1/3_3/3_4/3_5, TC_PS_2_3 | `--endpoint` none → 1 | dropped by `scriptArgs`; `descriptorEndpoint` matters only for deviceType 0 rows (`familyrun_test.go:479`) |
| TC_VALCC_3_3/3_4 | `--endpoint` 1 → 3 | same |
| TC_CNET_4_1/4_4/4_9/4_15/4_23 | had no CI block, now `run1` | descriptor shape changes from `py` to `suite`; args appear |

Support modules moved to `src/python_testing/support_modules/` (39 renames, e.g. `TC_SUTestBase.py` →
`su_support.py`, `TC_OpstateCommon.py` → `opstate_common.py`) — go-fabric cites six of the old names
(§3 "gone"). Whether the family runner's working directory / `PYTHONPATH` resolves `support_modules` in the
image: not measured; matter.js runs the same cases from the same image (inferred fine).

### 2.3 Cases added / removed (static read by `chipPythonCases`' own rule, script over both commits)

618 → 630 Python case ids. **Added (15):** `CNET/4.11.provisional`, `CNET/4.12.provisional`, `CNET/4.28`,
`CNET/4.30`, `DD/1.11`, `DD/3.25`, `DD/3.26`, `DD/3.27`, `DGSW/2.3`, `DGWIFI/2.2`, `DLOG/2.1`,
`FAN/3.5.provisional`, `TSTAT/2.3`, `TSTAT/4.5`, `ZONEMGMT/2.5`. **Removed (3):** `CNET/4.11`, `CNET/4.12`
(renamed `_provisional`), `SU/2.7`. YAML (`git diff --name-status -- src/app/tests/suites/certification`):
added `Test_TC_CNET_4_11.yaml`, `Test_TC_CNET_4_12.yaml`, `Test_TC_WTLREPMON_2_1.yaml`; deleted
`Test_TC_DD_1_11`, `DGSW_2_3`, `DGWIFI_2_2`, `DLOG_2_1` (now Python), `SU_2_5`, `SU_2_7`. So `CNET/4.11`
and `4.12` exist as YAML **and** as `.provisional` Python.

Each added id must be in the golden families list or in the row's `absent` map, each removed id out of
both (`chipcoverage_test.go:194-240`); `chip-prefixes.json` regenerates (`prefixes_test.go:81-93`,
`-update-chip-prefixes`). matter.js's own cert list is unchanged (fact note C :12-14).

### 2.4 Case edits (`edit.old` must occur, `families_table_test.go:100-108`)

Script over the 28 edit literals: every anchor's file set is unchanged at 043d5633 **except
`families_table_test.go:921`** — `self.write_user_max_charge(1, user_max_charge_current)` no longer occurs in
`TC_EEVSE_2_2.py` (nor anywhere under the two case directories). The check binds an anchor to "the files that
contained it", not to the row's case; the short anchors (`EGC.F00`, `value: 30000`) are confirmed only at that
granularity.

## 3. Citations of chip at 6170af84

- Mechanism (measured): citecheck does **not** resolve chip citations. It counts them and, of those naming a
  non-matter.js sha, how many are not a prefix of the Makefile's commit (`script/citecheck/main.go:331`,
  `:362-397`; `summary.md` "Counted, not ratcheted": 1927 chip citations, 990 naming a commit, 5 off the
  harness). After the lift every `6170af84` label counts as off-harness (5 → ~990): `summary.md` moves and
  `cite-check` fails until it is regenerated and committed (`Makefile:339`); no ratchet, no hard error.
  No relabel script exists in the tree (`grep -rl relabel script/`: only `citecheck_test.go`); the matter.js
  lift's was a one-off by decision 309's rule (`pin-lifts.md:78`).
- Counts (main tree, `grep`): `6170af84` on 906 Go lines in 462 files, 722 of them `at 6170af84`; 147 Go
  lines say "harness pin/commit" without a sha. Markdown lines: CHANGELOG 36, docs 54 (adr 12, guides 20,
  certifiability 8, history 8, rest 6), notes 782 (parity 396, briefs 182, review 175, reads 27). Other files:
  `internal/chiptool/testdata/{blecases_driver,blewifi_driver,provision_wifi}.py`, `long-exercised-paths.txt:24`,
  `chip-prefixes.json`, `chip-cases.golden.json` (image digest), `script/otbr-virtual-test.sh:7`,
  `.github/workflows/otbr-virtual.yml:3`, `wifi/wpasupplicant/README.md:25`, `THIRD-PARTY-NOTICES.md:51`,
  `controller/attestation/testdata/chip-commissioner-dut/vectors.json:116`, `script/testparity/register.json` (3).
- Which would survive a file-identity relabel — **approximate**, my own resolver (citecheck's chip file
  regex on Go comment lines, exact path / unique suffix / unique basename in the 6170af84 tree), not
  citecheck's sentence binding: 2295 chip file mentions resolve; **935 on files byte-identical** at 043d5633;
  **1317 on 260 changed files** (995 with a line part); **43 on 15 files that no longer exist** (38 with a
  line part: commodity-metering-server.cpp 9, `jf-admin-app/linux/JFADatastoreSync.cpp` 7, messages-server.cpp
  4, camera chime-manager.{h,cpp} 7, `JFAManager.cpp` 3, application-launcher-server.cpp 3, rvc-device.cpp 2,
  `TC_SUTestBase.py` 2, `TC_SU_2_7.py`, `TC_EGCTestBase.py`, channel-server.cpp, meter-identification-server.cpp,
  `TC_MTRIDTestBase.py`, `TC_OpstateCommon.py` 1 each). 187 mentions ambiguous, not classified. Heaviest changed
  files: webrtc-provider-manager.cpp 40, NetworkCommissioningCluster.cpp 37, CASESession.cpp 35,
  TimeSynchronizationCluster.cpp 33, OperationalCredentialsCluster.cpp 31, CommissioningWindowManager.cpp 30,
  CHIPCert.cpp 29, WriteHandler.cpp 28. By directory: `examples/reference-bridge` 198, `cluster/core` 191,
  `cluster/camera` 112, `internal/chiptool` 84, `cluster/jointfabric` 72.
- The trap: "at the harness pin" (147 lines) changes meaning silently when the commit moves. Where the cited
  file changed, such a phrase must become `at 6170af84`, or the line re-read.

## 4. The six known items

| Item | Deciding line (measured) | go-fabric files | Note |
| --- | --- | --- | --- |
| rvc-app removed | `examples/rvc-app` absent at 043d5633; successor `examples/all-devices-app/all-devices-common/device/types/robotic-vacuum-cleaner/` (`RoboticVacuumCleaner.cpp`, `pics/robotic-vacuum-cleaner-pics-values`); matter.js `support/chip/Dockerfile:266-273` keeps the old PICS path too | `cluster/modebase/modebase_server.go:896`, `examples/reference-bridge/control.go:472-473`, `fleet_appliances.go:657`, `:676`, `families_table_test.go:987` | citations only; the old-path PICS file still exists in the image. Whether the all-devices RVC keeps rvc-app's mode set and error names (`control.go` rvcErrors, the `1-3` of `:987`): Fable read |
| camera bitrate | `camera-device.h:65` `kMinBitRateBps = 500000`, `:66` max 2000000; used `camera-device.cpp:2498`, `:3048-3089`; matter.js `tc-webrtcr-support.ts:88-89` | `examples/reference-bridge/camera.go:104` (`camMinBitRate = 10000`), `:331` (literal `10000` in the rate-distortion point), `:257`; `internal/chiptool/gocert_camera_test.go:37` ("built at 6170af84") and the stream request the CAMERA-GO leg sends | plus `kMinResolutionHeight` 360 (`:55`) against `camMinHeight 480` (`camera.go:97`) — same unit |
| TC_PS_2_3 | 043d5633 `TC_PS_2_3.py:22-26` run1 `${ALL_DEVICES_APP}` `--device power-source-simulated:1`, `--endpoint 1`; `:59-60` `pics_TC_PS_2_3` → `PWRTL.S`; matter.js `PS.test.ts:11`, `:33` | `families_table_test.go:976` (PS row), `docs/certifiability.md:588` ("not applicable: PICS `PWRTL.S` false") | **the PICS is still `PWRTL.S`**: if the daemon's PowerSource endpoint keeps it false, the row stays not applicable and no decreasing battery is needed (inferred from the two lines; the unit measures the endpoint's PICS first). A simulated battery is only needed to make the case run — coordinator decision D3 |
| solar-power / basic-video-player runs | `Test_TC_OO_2_2.yaml:25-29` (run3), KEYPADINPUT_3_2/3_3, MEDIAPLAYBACK_6_1; `solar-power` in TC_DEM_2_1/2_2/2_10, EEM_2_1…2_5, EPM_2_1/2_2, PWRTL_2_1, DeviceConformance | none | go-fabric keeps run1 only (`chipcases_test.go:215-231`); these are later runs. Verify in the fixture run that no affected case's lowest run changed (the script of §2.2 shows none of these in the script-args list) |
| `CNET/4.11.provisional` | `TC_CNET_4_11.py` → `TC_CNET_4_11_provisional.py` (R096), `4_12` likewise; new `Test_TC_CNET_4_11.yaml`, `_4_12.yaml`; matter.js `CNET.test.ts:13` excludes `4.11.provisional` | `families_table_test.go:513-575`: exclude `"4.11"` rows (`:523`, `:558`), `wifiCaseArgs` `:571`, the comment `:516-518`, the cited `TC_CNET_4_11.py:1107-1112` | `4.11`/`4.12` are now the YAML cases, the Python ones are `.provisional`; plus new `4.28`, `4.30` |
| descriptor generator | §1 line table; matter.js 688e33db4 | `chipcoverage_test.go:40-41, :48, :55, :90`, `families_table_test.go:304-311` | text + lines |
| duplicate PowerSource siblings | 043d5633 `matter/testing/taglist_and_topology_test.py:213-245` (`find_tag_list_problems`: ≥2 endpoints of one device type under a root need TagList feature, a non-empty and distinct TagList); file changed +335/−161 | `examples/reference-bridge/fleet.go:1200-1245` (smoke alarm battery part, `numberPowerSources`, bridgeSim's) | which parents carry two PowerSource parts was not read; the check is per root/parent over its direct children (`:186-191`) |

## 5. Units

One implementer each; paths disjoint. Fable first (U0), its fact note is the only source of chip statements
the others write.

| Unit | Model | Paths | Does | References | Acceptance |
| --- | --- | --- | --- | --- | --- |
| **U0 fact note** | Fable, bounded | `notes/reads/2026-12-21-chip-043d5633-fact.md` | (a) RVC: all-devices RoboticVacuumCleaner vs rvc-app — modes, error names, pipe commands; (b) camera constants and what chip-camera-app refuses below them; (c) `TC_PS_2_3.py` + power-source-simulated; (d) `find_tag_list_problems`; (e) `TC_OCC_2_3`, `TC_SU_2_2` new args, `TC_EEVSE_2_2` (the vanished edit anchor: fixed upstream or moved?); (f) the 15 new cases: PICS gate, app, what each needs of the DUT; (g) every *Spec over matter.js* register row (ADR 0037 cond. 4): its certification case re-read at 043d5633; (h) by_design / Ahead rows whose chip source is among the 15 vanished files | §2, §4 lines | note with file:line at both commits; verdict per item |
| **U1 image** | coordinator (Opus) | `Makefile:380-382`, `internal/chiptool/image/Dockerfile`, `internal/chiptool/testdata/chip-prefixes.json` | `CHIP_BASE_IMAGE` → `ghcr.io/matter-js/chip@sha256:85ca8edc…` (the index digest the coordinator measured; `chip-image.yml:46` requires the digest form), commit → 043d5633; Dockerfile ARGs `:53`, `:54` (effbe2151), `:77`, `:202`, the header/stage comments of §1; `-update-chip-prefixes`; dispatch `chip-image.yml` on the wave branch; pin the digest it prints (`chip-image.yml:53-60`) | §1 | the workflow run green (its in-image asserts: BlueZ, wpa_supplicant, `matter.webrtc`, the two WebRTC case files); `TestMakefileImagesPinnedByDigest`; `/etc/chip-version` = 043d5633 |
| **U2 daemon** | Opus | `examples/reference-bridge/` | camera constants (min bitrate, min height, the RDT literal); TagList on duplicate PowerSource siblings if U0(d) finds any; battery simulation only if D3 says so; own chip citations by U4's rule | U0 (a)-(d) | `make test race` for the package; `make surface` — a composition change is covered by the fixture run |
| **U3 harness table** | Opus | `internal/chiptool/*_test.go` (not `image/`), `docs/certifiability.md` | rows for the 15 added / 3 removed ids; CNET block; `harnessAppPaths` for the new `${…}` names (fail-loud, as `expandAppPaths` does) ; the EEVSE 2.2 edit; SU 2.2 pipes, SU 2.7 gone; OCC 2.3; descriptor-generator text and lines; `gocert_camera_test.go` stream request; then the golden from the fixture run | §2, §4, U0 (e)-(f) | `make chipcases-check` (now really at 043d5633), `TestUnfamiliedPrefixes`, certifiability doc test, `chiptool.yml` with `update_fixtures` green, then a plain run green |
| **U4 citations** | script + Opus, Fable for the doubtful | every other directory's comments; `script/citecheck/summary.md`; the non-Go files of §3 | rule (D1): a Go file's chip labels move to 043d5633 only where every chip file it cites is byte-identical between the commits (script, resolver = citecheck's own `chipMentions`, not the approximation of §3); otherwise labels stay `6170af84` and "harness pin" phrases on changed files become `at 6170af84`; the 43 mentions of vanished files get the commit pinned explicitly; `make cite-report` | §3 | `make cite-check`; `summary.md`'s off-harness table = the files left at 6170af84, count stated in `pin-lifts.md` |
| **U5 records** | coordinator | `notes/parity/pin-lifts.md` (a "CHIP harness" section — first of its kind), `CHANGELOG.md`, `docs/guides` lines naming the commit, wave plan "Angenommene Entscheidungen" | | | `make ci`, `make ci-net`, docs strict build |

Order: U0 ‖ U1 (image build up to 360 min, `chip-image.yml:27`) → digest pinned → U2 ‖ U3 (U3's first fixture
run needs the image and U2's daemon) → `chiptool.yml` `update_fixtures` in the PR → U3 classifies what the
run shows → U4 last, on the integrated branch (it touches comments everywhere) → U5, guards, PR.
The chip-tool harness is one agent's at a time (U3).

Between U1's commit and U3's golden, `chipcases-check`, the prefix test and `cite-check` are red by
construction — one wave branch, no intermediate PR.

## 6. Decisions

Owner (critical) — none is certain today; two are conditional:

- **If U0(g) finds a *Spec over matter.js* row whose certification case no longer checks the requirement at
  043d5633**, the exception loses its basis (ADR 0037 cond. 1); on a security path that is the owner's wizard
  (cond. 5).
- **If a new case fails on a security path** (DD 3.25-3.27, CNET 4.28/4.30 touch commissioning) and the fix
  would diverge from matter.js: wizard. A failure recorded as a finding is not.

Coordinator (recorded under "Angenommene Entscheidungen"):

- **D1 citation rule** — file-identity relabel, rest stays `6170af84` (recommended: truthful, nothing guessed,
  the matter.js lift's rule) / re-read all ~1000 line citations on changed files now (weeks of Fable reads) /
  blanket relabel (false statements). Cost of reversing: rerun the script.
- **D2 scope of new cases** — this wave classifies the 15 honestly (passed, gap class, or `not ported yet`);
  fixes for failing ones belong to the certification wave the owner already ordered next. Recommended.
- **D3 PS/2.3** — keep "not applicable" if the PICS is still false (recommended; matter.js's simulated battery
  is its test app's, not a behaviour) / add a decreasing-battery mode to the daemon so the case runs.
- **D4 all-devices-app as TH** — leave cases that start `${ALL_DEVICES_APP}` as TH failing loud with a
  (c) harness row (recommended for this wave) / add a fifth CHIP build to the image (the job is at four builds
  against a 360-minute limit, `chip-image.yml:26-27`).
- **D5 mirrored chip behaviour** — the lift moves the harness, not the module's behaviour: an Ahead-of-matter.js
  implementation keeps citing chip at 6170af84 unless a family run at 043d5633 changes its verdict; only then
  is chip re-read. Recommended; AGENTS.md step 5 ties the re-read to the matter.js marker, not to chip's commit.

## 7. Risks

1. **JF apps do not build** without the openthread submodule or with pigweed's new RPC config (not measured);
   found only hours into `chip-image.yml`. Mitigation: a local `docker buildx build --target bins` on an amd64
   host before the dispatch, or accept one failed run.
2. **JFADMIN/JFDS, PAVST verdicts move**: jf-admin-app rewritten, jf-control-app pairing +493 lines, push_av
   server validation changed. The fixture run shows it; budget for it in U3.
3. **Silent case loss**: the base descriptor skips a file whose import raises (generator `:284`). New imports
   (`support_modules`, new packages) can drop cases; `chipcases-check` catches Python ones, nothing catches a
   YAML one — compare the YAML ids of old and new golden by hand in U3.
4. **firstRun picks another DUT shape**: 98 run1 app changes are ignored by design, but a case whose run1
   now assumes an all-devices composition (endpoint 1 on-off-light, `--device "*"` for TC_IDM_2_3) may fail
   against the daemon where it passed before. Expect new (c) harness rows.
5. **`update_fixtures` relaxes the drift checks** (`chiptool.yml:772`): a regression can be written into the
   golden. U3 reads the golden diff case by case (steps, stepsSkipped), not the job colour.
6. **The descriptor's citations** were pinned as "byte-identical to 862ad75f"; after the lift the image's
   generator is matter.js's at the commit the base image was built from — which commit that is was not read
   (label `org.opencontainers.image.revision` is the CHIP commit, not matter.js's). U1 diffs
   `/bin/generate-test-descriptor` in the image against effbe2151's and states the result.
7. **Citation counts in §3 are approximate** (own resolver); U4's script must use citecheck's binding and
   report its own numbers.
8. arm64 fallback `CHIP_CERT_BINS_IMAGE` (`Makefile:365`, commit 6feac778) is a different commit already and
   stays; say so in U5 rather than leave it implied.

## Angenommene Entscheidungen (U3)

Taken by the coordinator (E1–E8) and the U3 implementer (E3a–E8a) on the fact note
`notes/reads/2026-12-21-chip-043d5633-u3-fact.md`; the owner reviews before the merge.

- **E1 DLOG/2.1 unknown enum.** Q: how RetrieveLogsRequest answers an Intent/RequestedProtocol outside its
  enum. Options: whole-command `relaxRefusal` / a refusal limited to the unknown-enum error / the gate
  leaving the two fields to the server. Choice: the last, as two `relaxRequestField` entries
  (`script/clustergen/relaxed.go`, regenerated). Reason: the existing seam the Identify and Groups fields
  use; the server already answers INVALID_COMMAND (`cluster/core/diagnostic_logs.go`), so no new mechanism,
  and the designator keeps its constraint (step 14 CONSTRAINT_ERROR); `relaxRefusal` would rewrite that
  too (`cluster/spec/model.go:441-449`). Reversal: drop two table rows, regenerate.
- **E2 FAN/3.5.provisional Step from 0.** Q: Increase from SpeedSetting 0 without LowestOff. Options: 2
  (clamp first) / 1 (chip `LoggingFanDelegate.cpp:116-125`). Choice: 1. Reason: chip is the authority for
  this Ahead server; matter.js has no Step. Reversal: one branch in `stepValue`.
- **E3 SC/5.1 GroupName absent.** Q: the GroupTable entry of a group JoinGroup created. Choice: no
  GroupName, carried over for an existing entry, as matter.js (`GroupKeyManagementServer.ts:610-615`,
  `:639-644`; `GroupcastServer.ts:317`, `:326`). Reason: closes a gap towards matter.js.
- **E3a (U3) the shape of "absent".** Options: `GroupName *string` in store, groups and core / a
  `Named bool` beside the string / derive absence at encode time. Choice: `*string` end to end, schema v13
  (`matter_group_table.group_name_absent INTEGER NOT NULL DEFAULT 0`, an ADD COLUMN as v12). Reason: Go's
  form of `groupName?: string`, as the generated optional fields; absence must survive a restart, so the
  store carries it; ADD COLUMN keeps rows of earlier releases named, as they were reported. Not a nullable
  `group_name`: that needs a table rebuild (as v3) for no gain the API sees. Cost of reversing: a v14 and
  an API break back; no consumer of the four uses the three types (grep in the U3 report).
- **E4 SU/2.2.** Keep matter.js (three attempts, no five-minute wait); exclude row class (c) citing
  `TC_SU_2_2.py:898` and `OtaSoftwareUpdateRequestorServer.ts:1007-1027`; ADR 0037 not shown to apply (the
  specification section is not available to the check). The two step-3 edits stay: steps 0-3 pass with them
  and the note does not call them dead. Reversal: drop the row once a spec read shows the wait mandatory.
- **E5 SU/2.5.** Keep matter.js (apply a valid downloaded image at the next query); exclude row class (c)
  citing `TC_SU_2_5.py:519-537` and `OtaSoftwareUpdateRequestorServer.ts:600-618`, `:795-798`. The note
  flags the path as security-relevant (an image applied without the provider's Proceed); an owner wizard
  question if the specification read says otherwise.
- **E3b/E1b/E2b (U3) run pending.** DLOG/2.1, FAN/3.5.provisional and SC/5.1 are `runPending` exclude rows
  with their unit tests in `runPendingEvidence` until the next family run measures them. Reason: the table's
  own status for a fix in the tree without a run (owner decision 82). Reversal: the run removes them.
- **E6 BLE leg.** TC-CNET-4.4 → `bleCasePass`, reason dropped. TC-CNET-4.11's row removed (its file is gone
  at 043d5633) and the leg now fails before the first case when a listed script is missing
  (`bleCaseScriptsMissing`): the harness had no mechanism for a removed case, and exit 2 on both legs read
  as a (c) row. TC-CNET-4.23's reasons left as they are: the note states the new mock validates SSID/PSK
  but not at which step the case now fails — open. TC_CNET_4_11_provisional.py over BLE is not in the list
  — open (needs a read of its lines).
- **E7 unnumbered runs.** A multi-run case without run<N> names (DA/1.10, DA/1.12, OPCREDS/3.9: runs
  ml-dsa-44, ml-dsa-65) enters its family with the PICS its runs share and no run's arguments
  (`unnumberedRuns`); an applicable one fails (`runUnchosen`). Reason: the header names no run the first,
  so choosing one is not performable; the generator copies one method's PICS into every run
  (generate-test-descriptor:393-462), so applicability is decidable without a choice. The golden moves on
  the next fixture run; `TestChipPythonCasesCovered` stays red until then.
- **E8 TSTAT/4.5.** The class-level `@pics` does not reach the descriptor (decorators.py:410-415,
  matter_testing.py:2125-2126 read the method's `_pics`), so the harness's reader cannot see it by
  construction; a `picsEdits` row supplies `TSTAT.S & TSTAT.S.F07`, and an empty `old` now holds only
  while the descriptor gives no expression. Reason: the run then files the case notApplicable (generated),
  as TSTAT/2.3; a selfSkip row would fail (the case runs one test). Reversal: drop the row.

## Angenommene Entscheidungen (Koordinator)

- **D1–D5** as recommended in §6 (citation rule by file identity; new cases classified honestly; PS/2.3 stays
  not applicable; `${ALL_DEVICES_APP}` as TH fails loud; mirrored chip behaviour stays cited at 6170af84).
  Cost of reversing: per decision as §6 states.
- **K1 fixture merge.** Each family group's artifact rewrites only the cases and PICS slices it ran; the groups
  were merged three-way against the committed files (a file or golden key taken from the one group that changed
  it, a conflict fails the merge; none occurred), output byte-identical in format to the generator's. Options:
  one group's artifact wholesale (loses the other groups) / a full local run (Linux only). Cost of reversing: none.
- **K2 targeted second run.** After the fixes, the fixture run took only the families they touch (ACE, G, RR,
  S, SC, GRPKEY, DLOG, FAN, TSTAT, DA, OPCREDS; the cases reading GroupTable found by grep at 043d5633), not
  every group (saves the 3 h `long` group); the pull request's own run covers every group but `long`.
- **K3 SU/2.2, SU/2.5** kept at matter.js (E4, E5): keeping the reference is no divergence, so no wizard.

