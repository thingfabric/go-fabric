# Certification wave 2026-12: missing certification cases and tests (wave plan)

Planned 2026-12-21 (Fable, read-only) on `wave/2026-12-21-certification` = main `13fb05658`; harness
connectedhomeip `043d5633`, matter.js pin `effbe2151`. Owner order 2026-12-20/21: "plane mit Fable die
fehlenden Zertifizierungsfälle und Tests"; the release waits for this wave. "measured" = read from the cited
line or command; "inferred" and "not measured" are marked. No reference statement in this plan is a citation
for the repo: U0's fact note is.

## 1. Inventory (measured)

**1.1 Family run** — `docs/certifiability.md` status block (`:243-389`, generated, harness image
`…@sha256:b29ace8e…`), summed with `awk` over the table rows = the `**all**` row:
137 family rows, **866 cases, 604 passed**, 0 recorded gap, 0 not ported yet, **(a) 2, (b) 153, (c) 107**, (d) 0.
"Cases not run" (`:390-656`), grouped by reason prefix (`awk -F'|' … | sort | uniq -c`):

| Class | Count | What it is | Moves certifiability? |
| --- | ---: | --- | --- |
| (b) PICS false for the reference DUT | 138 | an optional feature/role the daemon does not declare | only where the **module serves** it and no variant declares it: then shipped code is unmeasured (§2 P1) |
| (b) other | 15 | 8 per-device-credential rows (CNET/CNETWIFI 4.25-4.29: "the module serves no PDC"), BRBINFO/4.1, CNET/4.11, MESS/1.1, PAVST/2.15, PWRTL/2.2, SWTCH/2.2, 2.6 | PDC: a module gap, reference not read; rest composition or model |
| (c) manual case (test-lab operator) | 69 | nothing to automate | no |
| (c) other | 38 | JF pigweed RPC 9; second AP / BLE TH 3 (CNETWIFI 4.11, 4.11.provisional, 4.23); Go-TH observability 5 (DA/1.3, 1.4, 1.8, OPCREDS/3.3, CNET/4.21); WEBRTCP media stack 3; operator value change 3 (FLW, RH, TMP 2.2); CC/9.1-9.3; bridge restart 2 (CC/6.5, OO/2.4); ECOINFO 2; SU/2.2, 2.5; G/2.2, I/2.4, OO/2.8, PAVST/2.8, TBRM/2.2, MEDIAPLAYBACK/6.8 | SU and the Go-TH five: yes |
| (a) defect | 2 | TLSCERT/2.2, 2.9 (certificates on every transport, owner decision 2026-10-28) | yes — the only (a) |

The 138 by family (PICS codes from the rows): TIMESYNC 11 (F00 TZ, F01 NTPC, F03 TSC) · CNET 15 + CNETWIFI 9
(Wi-Fi/Thread/PDC/client) · CGEN 7 (covered by CGENTC) · ICDM 7 (`ICDM.S`) · `.Simulated`/client rows 13
(CC.C 6, WNCV.C 2, DGETH/DGSW/DGWIFI/DGTHREAD/OO/TBRM.C; the Go-TH runs CC, OO, WNCV, DGWIFI under the plan
id, `:754-775`) · WEBRTCP 8 + WebRTCP 1 · CLCTRL 5 · CLDIM 5 · FAN 5 · MOD 5 · DA 5 · EEM 3 · TSTAT 3 · MESS 3 ·
CONTENTLAUNCHER 3 · SC 3 · DEM 2 · DRLK 2 · BINFO 2 · BRBINFO 2 · MEDIAPLAYBACK 2 · TCTL 2 · DGSW 2 · one each:
ACL, ALOGIN, DD, LVL, OO, OPCREDS, OVENOPSTATE, PS, REFALM, S, SEPR, ZONEMGMT. **Not measured: which of the
codes the module serves** — the rows state the PICS, not the module's capability (U0a).

**1.2 Outside the status block** (`:777-860`): controller-role not run 8 (TBRM/3.1, WEBRTCR/2.1-2.7 — the
prompt-driven runner); matter.js cert cases 121, Go controller runs 102, 10 controller-role, **9 unmeasured, 0
"not ported yet"** (`:820-834`: CHANNEL/5.8, DGETH/3.2, DGSW/3.2, DGTHREAD/3.4 + the Go-TH five above); 7 cases
the descriptor never files (DD/1.5, 3.23-3.27, IDM/10.7: `ndef` missing in the image; "in the 043d5633 image
not re-measured").

**1.3 Families not run** (`:862-883`), case files at 043d5633 (`git ls-tree -r 043d5633 src/python_testing
src/app/tests/suites/certification | grep -c TC_<P>_`): served but not composed — ILL 2 yaml, PRS 2 yaml,
DISHM 2 py, ACS 4 py, WIFINM 2 yaml, CCTRL 3 py, ICDM 6 py + 1 yaml / ICDB 7 py (`--icd-lit` exists, no family
row uses it), TSTAT/4.5 against `--thermostat-schedules` (flag exists), TIMESYNC's TZ/NTPC/NTPS/TSC cases
(13 py + 1 yaml in the family; served since wave 27-B, no flag). CONCON 0 cases. 11 clusters absent from the
snapshot — re-measured at effbe2151 (`parity/schema.json` name search: all 11 absent, also
`UpdateMotionZoneOptions`, `ElectricalCircuit`); the doc row still says `db021da0`. WEBRTC/WEBRTCR harness;
Thread radio (d).

**1.4 Open findings** (`matter_behaviour_findings.md:515-598`): camera simulation's 30 s timer (no case waits
for it), TLSCERT/2.2+2.9, IDM/10.5 (TH limitation, "re-read at the next harness pin lift" — **the lift
happened, the re-read is not recorded**), chipdm class (ii) 3 entries, device-type departures 0.

**1.5 testparity** (`script/testparity/register.json`, python over `entries`; ratchets
`register_test.go:90, :297-298, :424`): 652 files — ported 183, partial 161, planned 6, excluded 302
(js-runtime-only 227, device-ble-thread 67, test-infrastructure 8). **"missing" = 1152 `it` cases named in
`missing` of the 161 partial files** — not unported files; a case moves to a Go test or to `left` (803 today)
with a class (`main.go:87-109`). Heaviest: MdnsServerTest 100, OtaTest 69, ListManagerTest 63,
ColorControlServerTest 59, ExchangeManagerTest 48, LevelControlServerTest 40, DnssdNamesTest 25,
ClientNodeTest 23, MdnsSocketTest 23, DistinguishedNameTest 21, DclBehaviorTest 20,
OperationalCertificateVerifyTest 19, GroupKeyManagementServerTest 17. Planned 6: AccessControlEventTest,
ModeSelectServerTest, BlenoBleServerTest (reasons name units of the effbe2151 lift that is merged — still
planned), SecretLoggingTest (reason: "no model-driven redaction"; `cluster/spec/redact.go` exists — stale,
inferred from the file), AccessControlCustomExtensionTest, SemanticNamespaceTest (no subject). 10 FixMe skips.
matterjs-server register: planned 0, missing 1.

**1.6 Follow-ups of 2026-12-21** (each has a unit in §4 or a "not now" in §3):

| # | Item | Measured today |
| --- | --- | --- |
| F1 | citecheck binds a chip citation only in a sentence with "chip" | `chipFileRE` `script/citecheck/collect.go:121`, used `:438`; the 6 files: lift brief U4 |
| F2 | `binding/` BindingManager.ts lines | at effbe2151 `#resolveAndEmit` is `:239`, `binding/resolve.go:68` cites `:255-353` (16 off); `#selectClientClusters` `:547`, `resolve.go:172` cites `:556-577`. `binding/doc.go:6` names the file "at 0ceb202d" — whether cite-check binds the package's bare citations to that commit is **not measured** (the likely reason it is silent) |
| F3 | `cluster/core/groupcast.go:581`, `:709` | `:709` cites `GroupcastServer.ts:269, :290-292` for `retainedSenderOnly`; at effbe2151 that is `:341`, `:366` — stale. `:581` (`:268-277`): `:266-268` is the Sender refusal — doubtful |
| F4 | TC-CNET-4.23 BLE reason | `blecases_test.go:93` and `certifiability.md:1057` cite `wifi.py:415-440` at 6170af84; the 043d5633 mock validates SSID/PSK (lift brief E6), failing step open |
| F5 | TC_CNET_4_11_provisional.py over BLE | named in a comment `blecases_test.go:81`, no row |
| F6 | `controller/link` dropGrants | `plan.go:441-454`: a drop is applied only if `keepsCovered(candidate, keep)`; one keep pair uncovered **before** the drop fails every candidate, so no grant is dropped (read from the code, no test run) |
| F7 | CI `reachability` lost its runner twice | `ci.yml:240-263`, `ubuntu-latest`, no memory figure — cause not measured |
| F8 | SU/2.2, SU/2.5 kept at matter.js | ADR 0037 condition 1 not performable: the specification section is not available (lift brief E4, E5) |

## 2. Prioritisation

- **P1 — measure what the module already ships** (composition; daemon + table only, no module behaviour):
  TIMESYNC variant (up to 11), ICDM/ICDB against `--icd-lit` (7 + 7 files), TSTAT against
  `--thermostat-schedules`, ILL/PRS/DISHM/ACS/WIFINM endpoints (12 files), DGSW watermarks (DGSW/2.3, 3.2),
  CHANNEL/5.8, DGTHREAD/3.4 in the Go-TH leg, and every other PICS-false row U0a shows the module serves.
  Highest yield per effort: each is a flag or an endpoint, and a failing case is a real finding in shipped code.
- **P2 — mandatory-spec gaps:** the two (a) rows and SU/2.2, SU/2.5. Blocked on one input, the specification
  sections (W1). Nothing else in the block is a known Mandatory violation; PDC is the one unread candidate.
- **P3 — tests:** resolve the 6 planned files; triage `missing` into port / `left`, port the server and
  protocol files whose subject a certification family exercises (OTA, ColorControl, LevelControl, GKM, mDNS,
  exchange): 392 of 1152 cases in 9 files.
- **P4 — correctness debts** F1-F7: small, and F2/F3/F4 are statements about a reference that are wrong today.
- **P5 — harness capability** (new TH observability, runners, image builds): real coverage, but each is a
  harness feature with its own design — next wave.

## 3. The cut

- **This wave:** P1, P2's read (and its fix only if W1/W1b say so), P3 as cut in U5/U6, P4.
- **Next wave (harness capability):** Go-TH observability for DA/1.3, 1.4, 1.8, OPCREDS/3.3 (nonce, CSR and
  AddNOC fields observable; a daemon per attestation vector with its product id); CNET/4.21 (Thread
  NetworkCommissioning composition); the prompt-driven runner (WEBRTCR/2.1-2.7); CCTRL + ECOINFO (fabric-sync
  TH); `ndef` and an `${ALL_DEVICES_APP}` build in the image (7 unfiled cases; one image rebuild for both);
  the remaining ~760 `missing` cases; PDC if U0 finds matter.js serves it.
- **Not now:** Thread radio (d, decision). JF pigweed RPC (9; an SDK test interface outside Matter). WEBRTCP
  2.22/2.23/2.33 (no media stack in the module, by design). The 11 clusters absent from the snapshot (schema
  values come from matter.js). The 69 manual cases. CC/9.1-9.3, I/2.4 (matter.js excludes them), G/2.2 (chip
  refuses too), OO/2.8, PAVST/2.8 (owner decision 183), TBRM/2.2, CC/6.5 + OO/2.4 (bridge restart is not a
  power cycle), MEDIAPLAYBACK/6.8, FLW/RH/TMP 2.2 (operator), CNETWIFI 4.11 (second real AP), CONCON (no
  case), the camera 30 s timer (no case needs it), AccessControlCustomExtensionTest and SemanticNamespaceTest
  (no subject; stay `planned` with their reasons).

## 4. Units

Fable's note first; it is the only source of matter.js/chip statements the others write. One implementer per
unit, paths disjoint; the chip-tool harness is U3's alone.

| Unit | Model | Paths | Does | References | Guards / acceptance |
| --- | --- | --- | --- | --- | --- |
| **U0 fact note** | Sonnet map → **Fable**, bounded | `notes/reads/2026-12-21-cert-wave-fact.md` | (a) Sonnet: per PICS-false row, the feature → the module's server/config field or "none" (`cluster/…`, `node.Config`), `file:line`; Opus spot-checks; Fable only the rows a reference decides. (b) per P1 family: chip's CI header (app, args, PICS, pipes) of each case at 043d5633 and what the DUT must do. (c) F2, F3 lines at effbe2151; F4 `wifi.py` at 043d5633 and the step TC-CNET-4.23 now stops at; F5 what `TC_CNET_4_11_provisional.py` needs over BLE. (d) IDM/10.5: `conformance.py`, `device_conformance_tests.py` at 043d5633 — does the check read the declared revision now? (e) PDC: does matter.js serve NetworkCommissioning PDC at the pin? (f) with W1's sections: SU/2.2, SU/2.5, TLSCERT 2.2/2.9 verdicts in ADR 0037's shape (spec §, case `file:line`, matter.js line, interop reservation) | `TC_TIMESYNC_2_*.py`, `TC_ICDM_*.py`, `TC_ICDB_*.py`, `TC_TSTAT_4_5.py`, `TC_DISHM_*.py`, `TC_ACS_*.py`, `Test_TC_{ILL,PRS,WIFINM}_*.yaml`, `TC_DGSW_2_3.py`; `BindingManager.ts`, `GroupcastServer.ts`; `matter/testing/linux/wifi.py`; `OtaSoftwareUpdateRequestorServer.ts:600-618, :795-798, :1007-1027`; `TLSCertificateManagementCluster.cpp:108-166` | note with lines; every "not read" stated |
| **U1 citations + citecheck** | Opus; Fable reads the finished comments against U0(c) | `script/citecheck/`, `binding/*.go` comments, `cluster/core/groupcast.go:581, :709` | F1: bind chip mentions per file, not per sentence with "chip" (the union the lift's U4 used), counts regenerated; F2/F3 lines from U0(c); if `binding/` is bound to 0ceb202d, move it to the pin so cite-check holds it | lift brief U4, `collect.go:121, :438` | `make cite-report`, `cite-check`; `summary.md` diff read |
| **U2 daemon** | Opus | `examples/reference-bridge/` | `--timesync` (TZ, NTPC, NTPS, TSC after U0b); illuminance, pressure, dishwasher-mode, ACS and WIFINM devices (D2); a WatermarkReporter; ChannelGuide/ChannelRecorder on the player if U0a confirms; further features U0a marks "served, not declared" (D3) | U0 (a), (b) | package `make test race`; `make surface` — the default composition moves, so a full fixture run |
| **U3 harness** | Opus (the one chip-tool agent) | `internal/chiptool/*_test.go`, `testdata/pics-*`, `docs/certifiability.md`, `matter_behaviour_findings.md` §harness | rows: `TIMESYNCFULL`, `ICDM`/`ICDB` on a `variantICD`, `TSTATMSCH`, ILL, PRS, DISHM, ACS, WIFINM; Go-TH DGSW/3.2, CHANNEL/5.8, DGTHREAD/3.4 after matter.js's TS files; F4 reasons, F5 row; IDM/10.5 by U0(d); the stale prose (`:870-883` `db021da0`, DLOG/2.1 "class (c)" in the SU paragraph against a passed row); classify what the run shows — a failure is a finding or a fix in U4, never an acknowledged pass | U0 (b)-(d); `TC-DGSW-3.2.test.ts:19`, `TC-CHANNEL-5.8.test.ts:24`, `TC-DGTHREAD-3.4.test.ts:27` | `chiptool.yml` with `update_fixtures` (all groups: the default composition moved), then a plain run; `make chipcases-check`, `TestUnfamiliedPrefixes`, the document test |
| **U4 module fixes** | Opus; Fable diff read (ACL, OTA are security paths) | `controller/link/`, plus `cluster/…` only for what U3's run or W1b decides | F6: drop judged per pair against the coverage before the drop (a keep pair already uncovered blocks nothing), with the test that fails today; fixes for cases P1 turns red; SU/TLSCERT only after W1b | `plan.go:438-470`; U0 (f) | `make ci`; parity case per fix; `by_design.md` *Spec over matter.js* row per ADR 0037 instance |
| **U5 testparity: servers** | Sonnet triage → Opus ports | `cluster/**/_test.go` (not `controller/link`), `script/testparity/register.json` rows of its files | planned: AccessControlEventTest, ModeSelectServerTest, SecretLoggingTest; partial: OtaTest 69, ColorControlServerTest 59, LevelControlServerTest 40, GroupKeyManagementServerTest 17, Identify 11 — each case a Go test or a `left` row with class and reason | the TS files under `packages/node/test/behaviors/…` at effbe2151 | `make testparity-check` (ratchets in the same commit), `reachability`, `cite-check`, `cover-check` |
| **U6 testparity: protocol** | Sonnet triage → Opus ports | `mdns/`, `transport/`, `client/exchange`, `transport/btp` tests; its register rows | planned: BlenoBleServerTest; partial: MdnsServerTest 100, ExchangeManagerTest 48, DnssdNamesTest 25, MdnsSocketTest 23 | `packages/protocol/test/mdns`, `…/protocol`, `general/test/net/dns-sd`, `nodejs-ble/test` | as U5, plus `make race` |
| **U7 CI** | Opus | `.github/workflows/ci.yml` (`reachability`) | F7: read the two failed runs' logs (once, to a file, grep) and the job's peak RSS; fix by measurement — no runner change on a guess | `gh run view` of the two runs | the job green twice |
| **U8 records** | coordinator | `CHANGELOG.md`, `notes/parity/pin-lifts.md`, this file's "Angenommene Entscheidungen", memory | | | `make ci`, `make ci-net`, docs strict build |

Order: U0 ‖ U1(F1) ‖ U5 ‖ U6 ‖ U7 at once (disjoint; U5 and U6 edit different rows of `register.json` — the
coordinator merges, ratchets summed) → U2 after U0(a,b) → U3 after U2, fixture run → U4 on what the run shows
(F6 at once) → U1's F2/F3 after U0(c) → U8, guards, one pull request. Fixture run: **required** (U2).
Skipped, with reason: schema regeneration (the snapshot does not move), a CHIP image build (no Dockerfile change).

## 5. Decisions

**Owner (critical) — the wizard, recommendation first:**

- **W1 — the specification sections for the ADR 0037 checks.** SU/2.2 (≥ 300 s before Idle), SU/2.5 (a new
  download after a failed apply; security-relevant: an image applied without the provider's Proceed) and
  TLSCERT/2.2+2.9 (ids only outside a large-payload transport; the module's only (a) rows, kept by the owner's
  decision of 2026-10-28) cannot be judged: condition 1 needs the section, and it is not available to a session.
  (1) **Recommended: the owner supplies the sections for the read** (OTA Requestor: download failure and
  ApplyUpdateResponse handling; TLS Certificate Management: the two list attributes), uncommitted; Fable gives
  the verdict in U0(f). Best architecture: the exception exists exactly for this and stays evidence-bound.
  (2) Keep all four as they are, recorded as "not performable". (3) Follow chip without the section — not an
  option the standard allows (a reading, not evidence).
- **W1b — only if U0(f) finds a Mandatory requirement:** follow the specification (recommended by ADR 0037;
  TLSCERT reverses the 2026-10-28 decision and needs the session's transport on the read path; SU/2.5 is on a
  security path) / keep matter.js with the row as it is. Asked per instance when the note exists, not before.
- **W2 — what the release waits for.** (1) **Recommended: release after this wave as cut in §3**; the
  harness-capability wave follows on a released base. Four merged breaks (schema v13, `GroupName *string`, the
  Thermostat removals) are unreleased; every further week widens what consumers migrate at once, and P5
  changes no module API. (2) The release also waits for the harness-capability wave.

**Coordinator (recorded below when taken):**

- **D1 one fact note, Sonnet map first** — recommended; the 138 rows are a repo lookup, Fable reads only the
  reference parts. Alternative: Fable reads everything (cost without gain).
- **D2 served-but-uncomposed clusters join the default fleet as devices** (ILL, PRS, DISHM, ACS, WIFINM) —
  recommended: the daemon is the module's reference composition and chip's all-clusters does the same; a
  variant per cluster multiplies PICS sets and fixture time. Cost: every PICS file and golden moves once.
- **D3 features that exclude the default's** (latching against momentary switch, a second FAN/MOD/closure
  profile) — a second device beside the first where the PICS can be endpoint-scoped, a variant flag only
  where they are node-wide (TIMESYNC, ICD); U0a states which, U3 decides per row. Not a `--all-features` flag:
  it would declare combinations no device has.
- **D4 testparity cut** — the 9 files of U5/U6 and 4 planned; target ratchet ≤ 760 missing, planned 2. A case
  that cannot be ported becomes `left` with its class, never silently dropped.
- **D5 F6 is a fix, not a divergence** — tightening to least privilege on the module's own operation
  (matter.js has no link operation); Fable reads the diff. Consistent with the #834 answer (grants withdrawn).
- **D6 F1 by file, not by sentence** — recommended over widening the keyword list (a second convention).
- **D7 a case P1 turns red** — fixed in this wave when the module is wrong against matter.js or the
  specification; a divergence from matter.js on a security path is a wizard; otherwise a finding with its row.

## 6. Risks

- **U0a is the hinge.** If most of the 138 rows are "module does not serve it", P1 shrinks to the families of
  §1.3; the plan holds, the yield is smaller. No count is promised before the note.
- **ICDM/ICDB against `--icd-lit`:** chip's CI runs them against its lit-icd-app with its own triggers and
  restarts (U0b); cases may need app-pipe commands the daemon lacks — then rows, not passes.
- **TIMESYNC** cases reach DST/time-zone state and a TH NTP/trusted-time source; the simulated sources in the
  daemon are TESTING ONLY and must say so.
- **Default composition moves (D2):** a full `update_fixtures` run incl. the 3 h `long` group; IDM/10.x and
  DESC conformance cases judge every new endpoint — a TagList or device-type problem shows there first.
- **`register.json` is one file for U5 and U6;** the ratchet constants are edited once, by the coordinator.
- **W1 unanswered:** the (a) rows and SU stay as they are; the wave still closes, with F8 "not performable".
- **F2 hypothesis** (binding bound to 0ceb202d) is not measured; if wrong, cite-check has a hole U1 must find.
- **F7:** two lost runners are not a diagnosis; a memory fix without the measurement is a guess.

## Angenommene Entscheidungen

Taken 2026-12-21 14:30 (coordinator, Opus), each: question → choice; reason; cost of reversing.

- **D1** one fact note, Sonnet map first → taken, split into three reads: U0a (Sonnet, the PICS-false map),
  U0(b-e) (Fable, chip/matter.js at the pins), U0(f) (Fable, the specification). Reason: (f) reads the PDFs
  (extracted to text in the session scratchpad, never into the repo), disjoint from (b-e); parallel. Cost: none.
- **D2** served-but-uncomposed clusters join the default fleet as devices → taken as recommended (U2). Cost:
  one more composition change.
- **D3** a second device where the PICS is endpoint-scoped, a variant flag only where node-wide → taken. Cost: low.
- **D4** testparity cut = the 9 files + 4 planned of U5/U6 → taken; a port that disagrees with matter.js is a
  finding, not a production change in U5/U6 (fixes go through U4). Cost: none.
- **D5** F6 is a fix → taken; started at once in parallel (plan order "F6 at once"). Cost: none.
- **D6** F1 by file → taken (U1). Cost: a revert of the collector change.
- **D7** a red case → fix / wizard on a security divergence / finding → taken. Cost: none.
- **D8** U5/U6/U1/U4-F6/U7 each in an agent worktree from the wave tip `48a288717`, guards per package and
  the ratchets each needs; the coordinator runs `make ci` + `make ci-net` once on the integrated branch and
  re-sums the testparity ratchets. Reason: five full `make ci` runs in parallel cost hours of CPU and say
  nothing the integrated run does not. Cost: a conflict found at merge instead of in the agent.

- **D9** (U1 question) citecheck resolves chip names against the harness tree → yes, from the source the
  ci-net chip guards already use; not-chip names drop out, chip line drift becomes measurable, ratcheted at
  the measured values (no failure on existing drift in this wave). Alternative: count only (77 false
  positives, drift invisible). Reason: a citation the guard cannot check is a convention, not a measurement.
  Cost of reversing: the resolver is one function.
- **D10** (U1 question) the 94 newly bound `6170af84` labels → relabelled to 043d5633 only where the file is
  byte-identical at both commits (lift rule D1); the rest listed. Cost: none.
- **D11** (F6 agent) `Evaluate`'s Orphan check shares `keepsCovered` and had the same defect → fixed with it,
  so `Evaluate` and `PlanRemoval` agree. Cost: one line.

- **D12** (U5 question 1) OtaTest's 66 controller update-manager cases (`controller/internal/updates`) → next
  wave, stay `missing` with that note; not this wave's cut (§3 named OtaTest for the server side). Cost: none.
- **D13** (U5 question 3) U5's four Go ≠ matter.js findings → Fable reads first; confirmed ones are fixed in
  this wave under D7 (not a security path), the rest go to the findings register. Cost: none.
- **D14** (F4, Fable F4-fable.md) the Wi-Fi driver mirrors chip 043d5633 fully: five association-start
  states, "completed" → Success, connect time-out and ConnectMaxTimeSeconds 20 → 30 s (chip DRV:60-61; matter.js
  does not model it). Moves an advertised attribute of the reference daemon — covered by the full fixture run.
  Cost: one constant.
- **D15** generated snapshots (reachability, citecheck summary) are regenerated once on the integrated branch,
  not per merge. Cost: none.
- **D16** TLSCERT (agent): report transport judged per report from its route, not frozen at Subscribe; NULL
  ClientCertificate omitted over non-Large; new by_design prefix `BD-Spec-`; FindRoot/ClientCertificate
  command responses unfiltered (U0(f) covers the attributes only). Exclusions of TLSCERT/2.2, 2.9 in
  `families_table_test.go:1220-1221` → U3 drops them at the fixture run and classifies what the run shows.

- **D17** (U7) the reachability job's "lost runner" was the analyzer's live heap (16.4 GB peak, measured;
  `Killed` after "RTA complete" in job 156713546944) → fixed in the tool (RTA without a call graph, `rtaEdges`;
  10.3 GB, inventory byte-identical), no runner change, no retry-on-loss; an equivalence test pins `rtaEdges`
  against x/tools' graph walk. Cost of reversing: one commit.
- **D18** (U2) D-U2-1..7 accepted: NTPS not declared (no NTP server); ACS as HostServer on the Hall Motion
  OccupancySensor (0x0150 absent from the snapshot); WIFINM on a simulated border router without radio; no
  PowerTopology on the PowerSource endpoint; camera battery PowerSource on the root (the cases read ep 0);
  `node.Config.HeapWatermarks bool` instead of a host reporter (the watermark must come from the node's own
  heap reading); Cooktop/CookSurface carry OFFONLY and TL. Cost: per item one composition change.
- **D19** (U2 Q1) `node.BasicInformation` gains ProductAppearance (public API addition) for BINFO/3.1.
  (Q2) FAN/4.1 Fan↔OnOff coupling → Fable read, then U4. (Q3) ACS's provisional features flagged by DESC/IDM →
  decided when the run shows it.

- **D20** (FAN/4.1, Fable FAN-fable.md) Fan↔OnOff coupling → host behaviour in the reference daemon, no
  module change: matter.js has none (FanControlServer.ts:13-19), chip implements it in the app delegate, not
  the cluster server (LoggingFanDelegate.cpp:55-80), the Device Library text has no SHALL. Rich model, dumb
  bridge: the currents are the host's `StateSource`. Cost: none.
- **D21** testparity ratchets re-summed after U5+U6 (measured by `go test ./script/testparity`): planned 2,
  ported 187, missing 876, left 873 — D4's target ≤ 760 missing is not reached (U5 left 66 controller OTA
  cases for the next wave, D12). Cost: none.
- **D22** U6's group R/A finding (F1, security path) → Fable reads it and chip/spec first; aligning with
  matter.js (drop before the counter) tightens a security property and is no divergence, so under D7 it is a
  fix, not a wizard — unless Fable shows matter.js and chip disagree. Cost: none.

- **D23** (U1 part 2) chip citations resolved at the harness commit (`CHIP_ROOT`, as chipdm/chipcases): 304
  hard errors and 112 drifts measured, held exactly by `citecheckChipHardRatchet`/`citecheckChipDriftRatchet`,
  reported in `chip.json`, not failing; their repair is a reference read → next wave. The 128 ambiguous bare
  basenames stay hard errors (as matter.js resolution). The 7 dropped real citations of files gone at 043d5633
  (U1.md) → next wave with the repair. Agent's widened drop rule and "chip in a file name is no chip sentence"
  accepted. Cost of reversing: one condition each.
- **D24** (F4) "completed" without association-start is accepted only at the deadline via a live State read
  (b), because a stale godbus signal can arrive after the drain (v5.2.4 default_handler.go:316-333); chip's
  instant Success (:419-434) is the recorded difference. Cost: one branch.

- **D25** (U2 round 2) D-U2-8..10 accepted: one shared ProductAppearance value for root and Desk Lamp; the
  fan's OnOff starts off, gate read from the OnOff server at build time (as chip at start-up); the air purifier
  gets no OnOff. PS/2.3 stays not declarable (no PowerTopology on the PowerSource endpoint, D18).
- **D26** U3 split into a static part (rows, PICS, families, prose — checkable on macOS) started now, and the
  classification of one full `update_fixtures` run started after U4's remaining fixes (U5/U6 findings, SU
  round 2) are merged, so the run measures the final composition once. Cost: none.

- **D27** (Fable batch read) u6fix merges after round 2: F3's refresh narrowed to the node id (no Groupcast
  observers under the NOC lock, no DataVersion bump per UpdateNOC — Fable: "optional", taken as the better
  shape); CheckFixedHeader names the callers holding the unicast-privacy rule (no receive-path gap: Fable,
  bridge/receive.go:142-144); SU's silent window reopens after a provider status. `identify.go:225, :470,
  :490, :680, :787` stale db91886c lines → the next wave's citation run (with D23). Cost: none.

- **D28** (U3 Q1) the certifiability generator counted a case as passed when a Go-TH port carried it, even
  with every step skipped (SU/2.2, 2.5 rendered 12 of 12) → a case passes only from a measured pass; the
  family run ranks first; a fully skipped port is "not run" with its reason. A measurement that cannot fail
  is no measurement. D-U3-1..6 accepted (TIMESYNC/TSTAT second rows, one ICD variant 10 s/10000 ms, Messages
  on the default player via the harness, 4.11.provisional a doc row, SU/TLSCERT exclusions dropped, generated
  block left to the run). Go-TH ports DGSW/3.2, CHANNEL/5.8, DGTHREAD/3.4 added in U3. Measured after the change: no case changes
  class at today's golden (U3 had misread `steps` as total; SU/2.2 passed 4 of 8 steps) — the rule guards
  the future, a negative control showed the test reacts. Cost: none.
- **D29** (U3 run 50838531641, Q1) cases that commission themselves are taken from the test descriptor's
  `startUncommissioned`, as matter.js's runner does, instead of hand entries in the family table's
  `uncommissioned` map; ICDB's entries removed. Other rows keep the map until the next wave reads each against
  the descriptor (one source, not two). Cost of reversing: re-add the entries.
- **D30** (U3) SetTimeZone with more than two entries answers RESOURCE_EXHAUSTED as chip does (a clustergen
  relaxation; the feature is Ahead of matter.js, chip is the authority); BD-chip-TimeSynchronization-Features
  amended. Cost: drop the relaxation row, regenerate.
- **D31** (U3) the camera sim answers SolicitOffer with an Offer as chip's camera-app does; FAN/3.5 runs on
  the air purifier (the case's CI subject has no OnOff) instead of changing the ceiling fan's OnOff gate;
  ACS/2.1 class (c) pending Fable's verdict; TC-CNET-4.23 stays a BLE pass row, the leg now prints both
  verdicts so the next run decides fix or (c). A fixed case without a measurement stays unclassified (no
  guessed class).
- **D32** (U3 Q3) saveGolden writes without HTML escaping, as the committed golden file and prefixes_test.go
  do, so an update run moves only the entries that changed. Cost: none.
- **D33** (U3) every error of an OTA query ends in Idle with reason Failure, not only the unanswered query
  TC-SU-2.2 step 6 tests; an answer without an update stays Success; no DownloadError event as chip emits.
  One handler, one meaning of Reason (Core §11.20.7). Reversing: one line and its register row.
- **D34** (U3) TC-SU-2.5 is pointed at the daemon's download directory by a case edit and a link the runner
  sets, not by a daemon that downloads to `/tmp/test.bin`: the path is chip's app's default, not a requirement,
  and the image is a `.part-*` file while it downloads. Reversing: drop the edit.
- **D35** (U3) a family case that failed is recorded in the golden file (`failed`) by the update run and outranks
  every Go-TH port; the page lists it and `TestCertifiabilityDocument` fails until it passes or is classified.
  An update run with a red case therefore cannot be committed green. Reversing: drop the key.
- **D36** (Fable verdict on SU/2.2) the ADR 0037 exception holds. Two neighbours it does not reach stay as
  matter.js has them and are findings F-effbe2151-2 and -3 (no case found that checks them). The data-model
  sweep reads "P" as matter.js does; chip's own reading for certification is stricter, and its check TC-IDM-10.2
  passes on the daemon with endpoints 19 and 49 (run 50838531641). Reversing: one reason constant each.

## Owner-Entscheidungen

- **W1, 2026-12-21:** the specification is available locally — `../matter-spec/` (the owner's private Forgejo
  repository `SukramJ/matter-spec` on homer, checked out beside go-fabric; Matter 1.6.1 Core, Application Cluster,
  Device Library, Standard Namespaces; PDFs). Never inside this repository (a copy in `spec/` is excluded by
  `.git/info/exclude`); never committed here, never quoted beyond the section number and a short phrase in
  the repo (CSA licence). U0(f): Fable reads the OTA Requestor sections (SU/2.2, SU/2.5) and TLS Certificate
  Management's list attributes (TLSCERT/2.2, 2.9) for the ADR 0037 verdict; W1b per instance only if a
  Mandatory requirement is found.
- **W2, 2026-12-21:** release after this wave (owner wizard "Erst Zertifizierungs-Welle"); consumers migrate
  with it (loom test line `daemon_matter_thermostat_schedules_test.go:259` + store schema v13
  `group_name_absent`, server schema pin, go-fabric-ui#161 on `controller/link`).
- **W1b, 2026-12-21 14:45** (wizard after U0(f), Fable note in the session scratchpad
  `reports/U0f-spec-verdicts.md`): **TLSCERT/2.2+2.9 follow the specification** (Core §14.4.4.3/.4,
  §14.4.5.2/.4 SHALL NOT; ADR 0037 instance, reverses the 2026-10-28 decision; the read subject carries
  `LargeMessage`); **SU/2.2 follow the specification** (Core §11.20.3.5, BDX idle ≥ 5 min, reason TimeOut;
  ADR 0037 instance, Fable: borderline on condition 1, medium confidence); **SU/2.5 chip's shape (c)** —
  after a failed ApplyUpdateRequest the image is dropped and the download starts over, never applied without
  the provider's Proceed (no Mandatory requirement: an ordinary owner-decided divergence from matter.js on a
  security path, `by_design.md`, not *Spec over matter.js*).

## Offen in dieser Welle

Measured in the CI runs, in no unit report and not classified; the coordinator decides:

- **TC-SU-2.2 step 6 and TC-SU-2.5 step 3** failed in family run 50838531641: closed. 2.2 was the module (a
  failed query reported Success, `BD-Spec-OTARequestor-QueryFailureReason`), 2.5 the case's fixed
  `/tmp/test.bin` (case edit). Both cases passed in full in a local run of the harness image; the CI run is owed.
  The guard gap beside them is closed too: an update run records a failed family case (`failed` in
  `chip-cases.golden.json`), and a Go-TH port no longer covers it.
- **`TestChipToolSuite/datamodel`** (AmbientContextSensing ep 19, ThreadNetworkDiagnostics ep 49): closed. The
  check departed from matter.js, not the composition: it read "P" as disallowed, matter.js makes it optional under the
  condition after it (`Conformance.ts:923-959` at `effbe2151`).
- **Runs still owed:** SU and the chip-tool suite's data-model sweep. WEBRTCP/2.11 (case edit) and TC-CNET-4.23
  over BLE (in-test commissioning) passed in run 50886669957.

## Nächste Welle

- The chip citation ratchets: 303 hard errors, 112 drifted (`script/citecheck/chip.json`, D23), with the 7
  citations of files gone at 043d5633.
- The stale `db91886c` lines in `cluster/core/identify.go` (D27).
- The 66 controller update-manager cases of matter.js's OtaTest (D12).
- P5, the harness capability wave (§3).
- F-effbe2151-1: LevelControl's OnOffTransitionTime and DefaultMoveRate, still open.
- The family table's remaining `uncommissioned` entries, each read against the test descriptor's
  `startUncommissioned` (D29).
- Upstream candidates: the cases TC-ACS-2.1 (step 9) and TC-WEBRTCP-2.11 (the originating endpoint).
