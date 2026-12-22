# Upstream candidates — fact note

**Correction (re-read):** C-03 lines at `e988e922b` are `GroupKeyManagementOverrides.ts:14-15` (comment) and `:25` (field), not `:15-16`, `:26`.

Read 2026-12-21 (15:57). Every source spot below was read at the commits listed.

| Tree | Commit read |
| --- | --- |
| go-fabric-rationale | `13fb05658` (branch `docs/rationale-upstream`) |
| matter.js HEAD | `e988e922b1aa` (2026-12-21) |
| matter.js pin | `effbe215178f` (2026-12-19); older pins `db91886cbe74`, `db021da0` where an entry cites them |
| connectedhomeip HEAD | `9a881e527028` (2026-12-21) |
| connectedhomeip harness pin | `043d5633caf5` (2026-12-18), present as a commit in the checkout |

Marks: **M** read from the lines cited; **I** inferred; **U** unverified / not performable.
Nothing was run; no matter.js or chip process was started. The specification is not
available to this read, so every "which side does the specification support" is **U**.

Duplicate search: `gh search issues --include-prs --repo <repo> <terms as separate words>`
(open and closed, issues and PRs). A first round with the terms in one quoted argument was a
phrase search and is not counted. `gh search issues --author SukramJ --repo matter-js/matter.js`
returned nothing.

## Summary

| Id | Target | Verdict |
| --- | --- | --- |
| C-01 | matter.js | still present (pin and HEAD) |
| C-02 | matter.js / chip case | not established — needs the specification section |
| C-03 | matter.js | still present; model only, no wire effect shown |
| C-04 | connectedhomeip | still present (pin and HEAD); owner decided to report (decision 183) |
| C-05 | matter.js | still present; **owner decided not to report** |
| C-06 | matter.js | fixed upstream (#4826, in the pin) |
| C-07 | matter.js | still present (pin and HEAD) |
| C-08 | matter.js | fixed upstream (#5094) |
| C-09 | connectedhomeip | still present (pin and HEAD) |
| C-10 | matter.js (ACL Removed event) | fixed upstream (#5113, in the pin) |
| C-11 | matter.js (FQ64 tag) | fixed upstream (e21a1e724, in the pin) |
| C-12 | connectedhomeip (PH above 16 bits) | still present in chip; which side is right is U |
| C-13 | matter.js (conformance compared with null) | still present (pin and HEAD) |
| C-14 | connectedhomeip (`SEPR.F00`), missed by the sweep | still present (pin and HEAD) |

## C-01 — commissionable scanner: one pending pair per `#onDiscovered` call

- Verdict: **still present** at `effbe2151` and HEAD (file unchanged between them, `git diff --stat` empty).
- M: `packages/protocol/src/mdns/CommissionableMdnsScanner.ts` at HEAD. `#onDiscovered` returns only for a
  cached name (`:343-345` `if (this.#cache.has(lower)) { return; }`); there is no pending guard. It then
  always creates `new IpService(...)` (`:347`), and when `buildCommissionableDevice` is undefined (`:351`,
  `D` or `CM` missing, `:474-476`) registers `pendingObserver` (`:363-375`).
- M: it is called from the `names.discovered` observer (`:105`) and again for every discovered name at each
  search start (`:172-174`, `for (const name of this.#names.discoveredNames) { this.#onDiscovered(name); }`).
  So one announcement plus one search is already two pairs.
- M: when the TXT becomes valid each pending observer calls `#cacheDevice` (`:371-372`); `#cache.set(lower, cached)`
  (`:395`) overwrites; the expiry path closes only the entry now in the cache (`:381-389`), and `close()` closes
  only `this.#cache.values()` (`:132-135`) — the earlier `IpService` is closed nowhere; pending `IpService`s
  are not closed by `close()` either. `#observers.close()` (`:131`) does drop the observers at scanner close.
- I: "the name is never evicted": `DnssdName.ts:270`, `:281` keep a name while `isObserved || isDiscovered`;
  not traced further.
- go-fabric: `notes/parity/by_design.md:3538-3555`; `client/discovery/scanner.go:366`, `:739-776` (one pending
  entry per name). The entry cites `:344-376` at `0ceb202d`; at HEAD the lines are `:343-376`, `:172-174`.
- Evidence kind: code reading only. Reproducible with matter.js alone: a responder announcing a `_matterc._udp`
  instance without `D`/`CM`, two `findCommissionableDevicesContinuously` calls, then a valid TXT, then expiry —
  whether the debug log shows the surplus service is **U** (no log line was looked for).
- Duplicates: none. Terms `commissionable scanner leak`, `CommissionableMdnsScanner IpService`,
  `scanner pending observer`. Nearest: PR #3405 (merged, introduced the scanner), #3562 (merged, "A/AAAA
  records arrive after SRV/TXT"), #3695 (merged, stale cache entries).
- Gaps: no run; the observable cost (sockets, queries, memory) is not measured.

## C-02 — TC-SU-2.7 (now TC-SU-2.2 step 4): Idle sooner than 300 s after a failed download

- Verdict: **not established as a defect of either side.** matter.js's requestor gives up after three failed
  attempts without a wait; chip's case asserts at least 300 s. The specification section that would decide is
  not available (U) — the existing note says the same (`notes/reads/2026-12-21-chip-043d5633-u3-fact.md:74-96`).
- M: matter.js HEAD `packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:1010`
  `if (++downloadTryCount >= 3 || exceedsMaxDownloadSize) {` then `throw bdxError` (`:1026`); unchanged since the pin.
- M: chip `043d5633:src/python_testing/TC_SU_2_2.py:898`
  `asserts.assert_greater_equal(total_time_to_kidle, 300, "Time to UpdateState kIdle was less than 5 minutes.")`;
  `:947` `asserts.assert_greater(event_download_error.bytesDownloaded, 0, ...)`. Same at chip HEAD (`:898`, `:947`).
- M: matter.js's own port marks the step not applicable: `support/chip-testing/test/cert/TC-SU-2.7.test.ts:440-453`
  ("Wait for the Idle timeout which should be no less than 5 minutes" — "should", plan wording; step 3 `:414-424`).
- M: HEAD sets `bdxError.bytesTransferred` (`:1021-1024`), so the `by_design` clause "a BDX failure's DownloadError
  carries no byte count" (`by_design.md:4588-4589`, at `db021da0`) needs a re-read at the pin; not done here.
- go-fabric: `notes/handover.md:178-180`, `by_design.md:4581-4596`, `internal/chiptool/families_table_test.go:788`
  (run 50727187584, 123 s — a go-fabric daemon log, not a matter.js one).
- Evidence kind: needs chip harness for the case; the 3-attempt behaviour is reproducible with matter.js alone
  (a matter.js requestor whose provider is killed mid-transfer; time from kill to Idle in the log).
- Duplicates: none. matter.js terms `OTA requestor download retry idle`, `TC-SU-2.7 idle`,
  `OtaSoftwareUpdateRequestor download failed retry` → PR #4582 (merged, "feat(cert): TC-SU-2.7 …"), #5075
  (merged), issue #4718 (closed, other subject). chip terms `TC_SU_2_2 Idle 5 minutes`, `TC_SU_2_7 idle timeout` →
  PR #74067 (merged, merges 2.7 into 2.2), #71587 (merged), issue #43159 (closed, other subject).
- Gaps: the specification section (the test names 11.19.7.8); matter.js's own time from provider loss to Idle.

## C-03 — GroupKeySetStruct.GroupKeyMulticastPolicy forced to O

- Verdict: **still present** (override file unchanged pin → HEAD). Model-level only.
- M: `support/models/src/local/GroupKeyManagementOverrides.ts:15-16`
  `// Conformance of this field in the struct is "provisional, mandatory" which in fact means "optional"` /
  `// TODO: We should do this already in the conformance interpreter`; `:26`
  `{ tag: "field", id: 0x8, name: "GroupKeyMulticastPolicy", conformance: "O", default: 0 },` — no `until`.
- M: scrapes: `support/models/src/v1.4/spec.ts` … `v1.5.1` `conformance: "P, M"`; `v1.6` and
  `v1.6.1/spec.ts:35289-35290` `conformance: "D"`. Result `packages/model/src/standard/elements/group-key-management.element.ts:133-134`
  `conformance: "O", default: 0`.
- M: chip `043d5633:data_model/1.6.1/clusters/Group-Key-Management-Cluster.xml:178-180` `<deprecateConform/>`.
- M: matter.js's server already treats the field as on its way out:
  `packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:48-49`
  ("reported as the PerGroupID default until the field is obsolete"). PR #4595 (merged) is that change.
- go-fabric: `docs/chip-datamodel-crosscheck.md:303-307`, `internal/chipdm/acknowledged.go:237-247`.
- Evidence kind: code reading only; no wire behaviour differs (a D field may still be sent), so no log shows it.
- Duplicates: none. Terms `GroupKeySetStruct conformance`, `GroupKeyMulticastPolicy deprecated`,
  `GroupKeyMulticastPolicy` → PR #4595 (merged), PR #2104 (merged, unrelated).
- Gaps: whether the maintainers keep O on purpose for older controllers that send the field.

## C-04 — chip: the Large Message gate is inert for code-driven clusters; TC-PAVST-2.8 step 4 depends on it

- Verdict: **still present** at `043d5633` and chip HEAD. Owner decision 183 says "reported upstream"
  (`notes/review/2026-11-13/decisions.md:281`); `by_design.md:10129` says "drafted, not filed" — no draft text is
  in the repo (grep `kLargeMessage` over `notes docs`: three files, none a draft).
- M (lines at `043d5633`; identical at HEAD): `src/app/InteractionModelEngine.cpp:1890-1895`
  `if (entry.HasFlags(DataModel::CommandQualityFlags::kLargeMessage) && !CurrentExchange()->GetSessionHandle()->AllowsLargePayload()) { return Status::InvalidTransportType; }`;
  `scripts/py_matter_idl/matter/idl/generators/cpp/sdk/sdk_generator.py:67` `# TODO: kLargeMessage is not available`;
  `zzz_generated/app-common/clusters/PushAvStreamTransport/Metadata.h:82-83` FindTransport entry
  `kFabricScoped`, `kOperate` only; `git grep -c kLargeMessage -- zzz_generated` has no hit; the flag is set
  only at `src/data-model-providers/codegen/CodegenDataModelProvider.cpp:72` and
  `examples/common/server-cluster-shim/ServerClusterShim.cpp:144`.
- M: the cluster is code-driven: `src/app/clusters/push-av-stream-transport-server/PushAVStreamTransportCluster.cpp:46`
  uses `FindTransport::kMetadataEntry`; WebRTCTransportProvider likewise (`WebRTCTransportProviderCluster.cpp:43-44`,
  `Metadata.h:47`).
- M: the case: `src/python_testing/TC_PAVST_2_8.py:98-100` step 4 "TH2 sends the FindTransport command … DUT responds
  with NOT_FOUND status code", `:181-187`; helper `src/python_testing/support_modules/pavst_testbase.py:352-368`
  accepts only `Status.NotFound` as an error; CI arguments `:20-37` run it against `${CAMERA_APP}`.
- U: that the helper's `send_single_cmd` uses an MRP session by default (`matter_testing.py:3105` in the entry) was
  not re-read at `043d5633`. I: once the generator emits the flag chip's own DUT answers 0xD1 to step 4 (not run).
- Stale line numbers: `by_design.md:10129` and `docs/certifiability.md:592` cite `6170af84`
  (`InteractionModelEngine.cpp:1875-1884`, `sdk_generator.py:62`, `CodegenDataModelProvider.cpp:66`, `Metadata.h:79-81`,
  `TC_PAVSTTestBase.py:352-368`). At the harness pin `043d5633` they are `:1885-1895`, `:67`, `:72`, `:82-83`, and the
  helper moved to `support_modules/pavst_testbase.py:352-368`. A report must cite a current commit.
- Evidence kind: code reading, plus the harness: go-fabric's runs show 0xD1 at step 4 (CI run 44018148063,
  `notes/review/2026-11-13/phase-6a-register.md:1152`) — that is go-fabric's behaviour, not a chip reproduction.
  A chip-only reproduction (camera-app, FindTransport over UDP answered NOT_FOUND instead of 0xD1) was not run.
- Duplicates: none for the generator gap. Terms `kLargeMessage sdk_generator`, `LargeMessage quality Metadata`,
  `TC_PAVST_2_8 FindTransport`, `FindTransport INVALID_TRANSPORT_TYPE`, `kLargeMessage`. Related: issue #71495 (open,
  2026-04-10, "[Android] ProvideOffer fails with INVALID_TRANSPORT_TYPE …" — the gate firing on a device, version
  not stated; shows the gate has fired for a WebRTC command somewhere, which the "inert for all seven clusters"
  statement holds only for the pins read); PR #38293 (merged, added the gate), PR #36310 (merged, the XML quality);
  issue #40809 (closed, PAVST 2.5/2.7/2.8 script vs plan).
- Gaps: what the test plan says for step 4 (transport of TH2); which chip version #71495 ran.

## C-05 — CA writes the TLV serial without the DER sign byte

- Verdict: **still present** in matter.js (no change `db91886c` → HEAD in either file), and
  **the owner decided not to report**: `notes/briefs/693-fact-note.md:211` "3. No upstream report to matter.js. The
  divergence is recorded in by_design.md only." (2026-12-04).
- M: `packages/protocol/src/certificate/CertificateAuthority.ts:228`, `:258`, `:299`
  `serialNumber: Bytes.fromHex(toHex(certId))` (`toHex`, `packages/general/src/util/Number.ts:46-49`: minimal
  unsigned hex, 128 → `80`); the DER side `packages/general/src/codec/DerCodec.ts:385-398` `#encodeInteger` prepends
  a zero byte and strips redundant ones (`80` → `02 02 00 80`). `#nextCertificateId` starts at 1 and counts up
  (`:56`, `:252`, `:294`), so the 128th certificate is the first affected.
- M: chip copies the TLV bytes verbatim into the INTEGER: `043d5633:src/credentials/CHIPCertToX509.cpp:503-506`.
- Evidence kind: code reading plus the field reports in go-fabric issue 693 (not re-read). Reproducible with
  matter.js as commissioner against a CHIP-SDK device once the CA's certificate id reaches 128.
- Duplicates: none. Terms `certificate serial number`, `serialNumber DER`, `NOC serial rejected`. Nearest: PR #3617
  (merged, "accept operational certs with serial numbers > 20 octets" — other subject), PR #816 (merged).
- Gaps: none on the matter.js lines; §2 of the 693 note (the computed values) was not re-read.

## C-06 — OTA provider: consent reset when the transfer starts

- Verdict: **fixed upstream**, and the fix is inside the pin. `directConsentObtained` does not exist at
  `effbe2151` or HEAD (`git grep`: no hit); removed by `2ae4f2b99` (2026-11-13, #4826, "offer stored OTA images
  consistently and end undeliverable updates"; ancestor of `effbe2151`).
- M: the old code, `db021da0:…/OtaSoftwareUpdateProviderServer.ts:596-603`, `:627` (`directConsentObtained = false`
  default, `details.directConsentObtained = directConsentObtained`). HEAD: consent is per peer in the manager
  (`packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:79-82`, `:698-713`);
  `userConsentNeeded: delegated ? true : undefined` (`OtaSoftwareUpdateProviderServer.ts:319`), so the second quirk
  of the entry is gone too.
- go-fabric: `notes/briefs/reports/AQ.md:238-242`; `notes/parity/pin-lifts.md:425` records #4826 as closed in P4b/P5-A;
  `cluster/core/ota_provider.go:550` already follows the new shape.
- **Stale:** `by_design.md:4581-4587` (`BD-Matter-OTA-MirroredBehaviour`) still states both consent clauses "as matter.js
  has them at `db021da0`". Ours to fix (the entry), not upstream.

## C-07 — `OperationalDataset.redact` keeps `raw`

- Verdict: **still present** at pin and HEAD (file last changed `e2679210a`, 2026-07-06).
- M: `packages/protocol/src/thread/OperationalDataset.ts:41` `raw: Bytes;` on the interface; `:60` `raw: blob.slice(),`
  in `decode`; `:94` "Safe to log or expose via the public API — secret material is removed"; `:100-102`
  `return { ...ds, pskc: undefined, networkKey: undefined };` — the spread keeps `raw`, the undecoded dataset with
  the network key and PSKc. The tests build their input with `raw: new Uint8Array()`
  (`packages/protocol/test/thread/OperationalDatasetTest.ts:156-200`), so they do not see it.
- M: no caller of `OperationalDataset.redact` in `packages/**/src` (grep) — no matter.js log line prints it today.
- go-fabric departs: `thread/dataset.go:160-176` drops `Raw` (`BD-Matter-OperationalDataset-RedactDropsRaw`). The map's
  spot `notes/briefs/reports/BH.md:360-362` ("keeps Raw as matter.js does") is older than that.
- Evidence kind: code reading; reproducible with matter.js alone as a three-line script
  (`redact(decode(hex)).raw` equals the input) — that is a script output, not a debug log.
- Duplicates: none. Terms `OperationalDataset redact`, `redact raw`. Nearest: issue #4827 (closed 2026-11-10,
  "Controller logs the Thread network key (and Wi-Fi password) at INFO when commissioning") — another leak path;
  PR #4931 (`83a06054f`, "redact secret fields in log output", same day) is its fix by date and title (I).
- Gaps: whether a consumer (matterjs-server) logs or serves a redacted dataset — not read.

## C-08 — ColorControl XY → hue/saturation

- Verdict: **fixed upstream.** M: `effbe2151:packages/node/src/behaviors/color-control/ColorControlServer.ts:1599`
  `const [hue, saturation] = xyToHsv(this.x, this.y);`; commit `b5524e573` (2026-12-03), PR #5094 (merged,
  "fix(node): recall the color of a scene on every color light"). `by_design.md:4155` records "Caught up".

## C-09 — chip: `TC_EGC_2_3.py` gates on `EGC.F00`

- Verdict: **still present** at `043d5633` and chip HEAD.
- M: `src/python_testing/TC_EGC_2_3.py:59-64` `return [ "EGC.S", "EGC.F00" ]`; the siblings gate on `"EGC.S"` only
  (`TC_EGC_2_1.py:64`, `TC_EGC_2_2.py:64`). `git grep 'EGC\.F00|EGC\.S\.F00'` over the whole tree at both commits:
  that one line. Across `src/python_testing` the form `"X.S.F0n"` occurs 366 times, the form `"X.F0n"` twice
  (`EGC.F00`, `SEPR.F00` — see C-14). `ci-pics-values` has no `EGC` line at the pin.
- go-fabric: `internal/chiptool/families_table_test.go:970-981` (the `picsEdits`/`edits` pair), `notes/briefs/reports/O.md:38-43`,
  `:167-170`.
- U: the official PICS definition for the cluster (CSA test plan XML, not in the chip tree). That `EGC.S.F00` is the
  intended code is I, from the 366:2 naming and go-fabric's device-generated `testdata/pics/ep0.txt` (not re-read).
- Evidence kind: code reading only. Effect: with a PICS file that follows the usual naming the case is skipped.
- Duplicates: none. Terms `TC_EGC_2_3`, `EGC.F00`, `EGC PICS`. Nearest: issue #39937 (closed, EGC 2.1/2.3 validation,
  other subject), PR #38893 (merged, "Misc fixes for TC_EGC and TC_SEPR test cases").
- Gaps: the PICS XML; whether chip's newer device-requirement markers (PR #73243, merged) supersede `pics_TC_*`.

## C-10 — ACL Removed event carried another fabric's entry (`by_design.md:9871-9873`)

- Verdict: **fixed upstream**, inside the pin. M: HEAD and `effbe2151`
  `packages/node/src/behaviors/access-control/AccessControlServer.ts:334` `latestValue: oldFabricAcls[j],`; at
  `db91886c` `:335` `latestValue: oldValue[j],`. Commit `86c0a8427` (2026-12-04), PR #5113 (merged, "fix(node): report
  the removed ACL entry of the writing fabric").
- **Stale:** `BD-Matter-ACLRemovedEventEntry` still calls it "a defect in matter.js" at `db91886c`; at the pin the two
  agree. Ours to fix (retire the entry as caught up).

## C-11 — FQ64 tag decoding (`by_design.md:1282`)

- Verdict: **fixed upstream**, inside the pin. M: HEAD and `effbe2151` `packages/types/src/tlv/TlvCodec.ts:174-175`
  `case TagControl.FullyQualified64: return { profile: reader.readUInt32(), id: reader.readUInt32() };`; commit
  `e21a1e724` (2026-09-24, #4514; pickaxe on the case line).
- **Stale:** row `L3-FQ64-Decoder` ("matter.js never decodes FQ64 tags"). Ours to fix. The neighbouring row
  `L3-ImplicitProfile-Decode` still holds (`:169-171` throws `UnexpectedDataError`); whether that is a defect is not
  judged here.

## C-12 — pairing hint above 16 bits (`matter_behaviour_findings.md:425`, F-db021da0-53)

- Verdict: **still present in chip** (pin and HEAD); **which side is right is U.**
- M: chip `src/lib/dnssd/TxtFields.cpp:104-108` `MakeU16FromAsciiDecimal` returns 0 when the value does not fit
  16 bits; `:195-198` `GetPairingHint` uses it; `:275`; `src/lib/dnssd/Types.h:240` `uint16_t pairingHint`;
  `src/protocols/user_directed_commissioning/UserDirectedCommissioning.h:132-133`, `:326` `uint16_t mPairingHint`.
- M: matter.js `packages/protocol/src/advertisement/PairingHintBitmap.ts:108-145` defines bits 16 to 22; PR #2693
  (merged) "Adjusts PI/PH logic according to Matter 1.4.2 Specs".
- I: if the specification defines hint bits 16 and above, chip's reader drops the whole hint and it is a chip
  candidate; not performable here — the PH table is not available.
- Evidence kind: code reading only; reproducible with chip alone (a commissionable advertisement with `PH=65536`
  read by chip-tool discovery).
- Duplicates: none. chip terms `pairing hint uint16`, `PairingHint bits TXT`; matter.js term `pairing hint`.

## C-13 — a conformance comparison with null never conforms (`matter_behaviour_findings.md:427`, R2-P6-par-1360)

- Verdict: **still present** at pin and HEAD (file unchanged between them).
- M: `packages/node/src/behavior/state/validation/conformance-util.ts:198-206`: conformant only when
  `lhs.value !== undefined && lhs.value !== null && rhs.value !== undefined && rhs.value !== null && operator(...)`,
  so `X == null` is never conformant. Reach, M: five fields, one definition —
  `packages/model/src/standard/elements/web-rtc-transport-provider.element.ts:84`, `:85`, `:99`
  (`MetadataEnabled`, `"METADATA & WebRTCSessionID == null"`), `:104`, `:112`.
- U: what matter.js does at run time with a ProvideOffer that carries `MetadataEnabled` and a null session id
  (refuses or accepts) — not traced; the findings row describes this module's log line, not matter.js's.
- Evidence kind: code reading; reproducible with matter.js alone (a node with WebRtcTransportProvider and
  METADATA, ProvideOffer with a null `webRtcSessionId` and `metadataEnabled`), which would give a real log.
- Duplicates: none. Terms `conformance null comparison`, `ProvideOffer conformance`. Nearest: issue #4194 (closed,
  feature-conditional struct field dropped — other subject), PR #3179 (merged).
- Gaps: the run-time effect in matter.js.

## C-14 — chip: `TC_SEPR_2_3.py` gates on `SEPR.F00` (missed by the sweep)

- Verdict: **still present** at `043d5633` and chip HEAD. M: `src/python_testing/TC_SEPR_2_3.py:74-77`
  `return [ "SEPR.S", "SEPR.F00", ]`; the only other `"X.F0n"` code besides C-09. go-fabric records the expression
  (`internal/chiptool/testdata/chip-cases.golden.json:3990` `"SEPR/2.3": "SEPR.S & SEPR.F00"`) and the `SEPR` family
  row has no edit (`families_table_test.go:950`), so the case does not run there (I, from the golden).
- U: same PICS-definition gap as C-09. PR #73498 (merged, "Fix TC_SEPR_2_3 TCP support gating and rename
  MCORE.SC.TCP PICS") touched the function and left the code.

## Not candidates

- `matter_behaviour_findings.md:87`, `:89`: this module's gaps against matter.js, not matter.js's.
- `by_design.md:1284` (implicit-profile tags): matter.js throws, the module decodes; no judgement asked or given.

## Stale register text found while reading (ours)

1. `by_design.md:9871-9873` `BD-Matter-ACLRemovedEventEntry` — matter.js caught up (#5113), C-10.
2. `by_design.md:1282` `L3-FQ64-Decoder` — matter.js caught up (`e21a1e724`), C-11.
3. `by_design.md:4581-4587` `BD-Matter-OTA-MirroredBehaviour`, the two consent clauses — gone with #4826, C-06; the
   byte-count clause needs a re-read (C-02).
4. `by_design.md:3538-3541` cites `0ceb202d`; lines moved by one at the pin (C-01).
5. `by_design.md:10129`, `docs/certifiability.md:592` cite chip `6170af84`; lines and one path moved at `043d5633` (C-04).
6. `notes/briefs/reports/BH.md:360-362` is superseded by `thread/dataset.go:160-176` (C-07).
