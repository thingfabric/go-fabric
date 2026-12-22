# Fact note — `ota` and `camera` reports (wave E), reference read

2026-12-14. Reader: Fable. For `docs/history/concept-v14-pairing-report.md` §H rows `ota` (both roles) and
`camera` (controller); frame `diagreport/report.go`, `diagreport/code.go` (worktree at 8e97eb76).

Pins: matter.js `db91886c` (`git show db91886c:packages/<path>`), connectedhomeip `6170af84`
(`git show 6170af84:<path>`). Line numbers are file lines at the pin.

**Not read, so no statement covers it** (after the second pass, §D): matter.js
`OtaImageReader.ts`/`OtaImageHeader.ts` bodies (only the list of `OtaImageError` throw sites),
`OtaUpdateAttempts.ts` beyond `isStale`/`toString`, `DclCertificateService.ts`,
`DclVendorInfoService.ts`, `cmd_ota.ts`, `OtaTest.ts`, `support/chip-testing/*` beyond a grep of
`matter-server-webrtc.ts`; the generated cluster elements for Camera AV Stream Management and Push AV.
chip: every platform `OTAImageProcessor` **other than Linux**, `DefaultOTARequestorStorage`,
`OTARequestorCluster.cpp`, `AsyncTransferFacilitator`, `TransferFacilitator`, `BdxMessages.cpp`, the
Darwin OTA provider delegate and libdatachannel (both skipped on instruction),
`examples/camera-controller/device-manager/*`, the camera app's `webrtc-provider-manager.cpp` beyond
the cited ranges, the Push AV cluster beyond its status sites. matterjs-server (the reference of this
module's `controller/camera`, at 0bd06f22): read for its failure classes and client reports only (§E);
its stream policy, window search, SDP constraints, session registry and watch bodies were not read. No closed controller or ecosystem hub. **Neither tree shows an
ecosystem-specific OTA or camera behaviour**; none is stated below.

Short names — matter.js: `PS` = `node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts`,
`SUM` = `node/src/behavior/system/software-update/SoftwareUpdateManager.ts`, `OA` = `…/OtaAnnouncements.ts`,
`OP` = `…/OtaProgress.ts`, `OUA` = `…/OtaUpdateAttempts.ts`, `RQ` =
`node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts`, `RRA` =
`protocol/src/peer/RebootResubscribeArmer.ts`, `BM` = `protocol/src/bdx/BdxMessenger.ts`, `BP` =
`protocol/src/bdx/BdxProtocol.ts`, `BSI` = `protocol/src/bdx/bdx-session-initiator.ts`, `BSC` =
`protocol/src/bdx/BdxSessionConfiguration.ts`, `BS` = `protocol/src/bdx/BdxSession.ts`, `BT` =
`types/src/protocol/definitions/bdx.ts`, `DOS` = `protocol/src/dcl/DclOtaUpdateService.ts`, `DC` =
`protocol/src/dcl/DclClient.ts`, `WRQ` =
`node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts`, `WDef` =
`model/src/standard/elements/web-rtc-transport-definitions.element.ts`. chip: `DOR` =
`src/app/clusters/ota-requestor/DefaultOTARequestor.cpp`, `DORD` = `…/DefaultOTARequestorDriver.cpp`
(`.h` = its header), `XD` = `…/ExtendedOTARequestorDriver.cpp`, `BXD` = `…/BDXDownloader.cpp`, `OPC` =
`src/app/clusters/ota-provider/OTAProviderCluster.cpp`, `TS` = `src/protocols/bdx/BdxTransferSession.cpp`,
`OPE` = `examples/ota-provider-app/ota-provider-common/OTAProviderExample.cpp`, `BOS` =
`…/BdxOtaSender.cpp`, `WTP` =
`src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.cpp`, `WTR` =
`src/app/clusters/webrtc-transport-requestor-server/WebRTCTransportRequestorCluster.cpp`, `AVSM` =
`src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.cpp`, `PAV` =
`src/app/clusters/push-av-stream-transport-server/PushAVStreamTransportLogic.cpp`, `CamAV` =
`examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp`, `CamW` =
`examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp`, `CCM` =
`examples/camera-controller/webrtc-manager/WebRTCManager.cpp`, `CCP` =
`examples/camera-controller/webrtc-manager/WebRTCProviderClient.cpp`.

---

## A. `ota`

### A.1 QueryImage — what the provider answers and what the requestor does with it

| Point | matter.js provider (`PS`) | chip example provider (`OPE`) |
| --- | --- | --- |
| No image / no consent | `NotAvailable`, no delay (`PS:173-178`). Reasons, each only a log line: peer's VID/PID/version do not match the cached Basic Information (`SUM:677-682`), no stored candidate (`SUM:693-696`), candidates but no consent and no delegation (`SUM:702-705`). | `NotAvailable` is the default state (`OPE:93`). |
| Transfer of that peer running | `Busy`, DelayedActionTime 120 s (`PS:189-194`; rule table `SUM:1805-1818`, log "already in progress" `SUM:1853`). | `Busy` when another BDX transfer is in progress (`OPE:338-342`), delay sent only for Busy (`OPE:345-348`). |
| BDX scope cannot be enabled | `Busy`, 300 s (`PS:255-268`). | command status `Failure` when the transfer cannot be prepared (`OPE:326-330`). |
| Consent being obtained (provider asks) | `Busy` with the delay the hook returns, default 120 s (`PS:205`, `:218-222`); denied or unknown → `NotAvailable` (`PS:223-229`). The default hook answers Unknown (`PS:387-393`). | granted → `UpdateAvailable`, obtaining → `Busy`, denied/unknown → `NotAvailable` (`OPE:471-490`). |
| Consent delegated to the requestor | `UserConsentNeeded=true` only when delegated (`PS:201`, `:312`); delegation is off by default (`SUM:2171`). | `userConsentNeeded` true only when configured and `requestorCanConsent` (`OPE:353-360`). |
| No common protocol | `DownloadProtocolNotSupported` (`PS:235-244`); BDX is preferred, the stored image is never offered over HTTPS by the default (`SUM:712`). | — |
| Offer | `UpdateAvailable`, ImageURI `bdx://<16-hex provider node id>/<designator>` (`PS:300`, `FileDesignator.ts:71-73`), 32 random token bytes (`PS:41`, `:196-197`). | same URI form (`src/protocols/bdx/BdxUri.cpp`), block size 1024, BDX timeout 300 s (`OPE:66-67`). |
| Input validation (chip cluster) | — | token outside 8…32 bytes, location ≠ 2 chars, metadata > 512 → `InvalidCommand` (`OPC:30-33`, `:118-121`, `:221-232`). |

Requestor reaction:

| Status | matter.js requestor (`RQ`) | chip requestor |
| --- | --- | --- |
| `Busy` | retry at max(DelayedActionTime, 120 s), at most 3 times, state `DelayedOnQuery` reason `DelayByProvider` (`RQ:61`, `:669-688`, `:1335`); then Idle. | retry at max(120 s, delay) on the same provider up to 3 times, then another provider (`DORD:57`, `:222-229`, `DORD.h:117`); `DelayedOnQuery`/`DelayByProvider`, or Idle/`Success` when retries are exhausted (`DOR:222-233`). |
| `NotAvailable` | provider marked, Idle reason `Success` (`RQ:689-690`). | next provider if any; Idle/`Success` (`DOR:236-240`, `DORD:231-235`). |
| `DownloadProtocolNotSupported` | provider removed, Idle/`Success` (`RQ:691-698`). | falls into `default`: `RecordErrorUpdateState(BAD_REQUEST)` (`DOR:242-244`). |
| Offer incomplete / URI names another node / version not newer | Idle reason `Failure` for the first two (`RQ:700-726`), Idle/`Success` for "not newer" (`RQ:728-736`). | invalid fields or wrong node id → error record (`DOR:150-175`); version ≤ current → Idle/`Success` (`DOR:210-218`). |
| Provider unreachable / command fails | log "OTA provider communication failed", provider marked, **Idle with reason `Success`** (`RQ:628-640`, `:1206-1208`). | connection failure or command failure → `RecordErrorUpdateState` (`DOR:248-263`, `:508-527`); a response **timeout** tears the CASE session down and re-queries once (`DOR:256-261`, `DORD:50`, `:157-171`). |

**Verdict:** the QueryImage status and DelayedActionTime are the provider's own decision and are
unambiguous on the provider side only when the *reason* is recorded with them — the wire carries
`NotAvailable` for "no image", "VID/PID mismatch", "no consent" and "consent denied" alike, and `Busy`
for "transfer running", "consent pending" and "BDX scope taken". On the requestor side a matter.js
node turns an unreachable provider into the same Idle/`Success` transition as `NotAvailable`; only the
step error distinguishes them.

### A.2 Consent

- Controller-side consent in matter.js is a per-peer record for one target version: `addUpdateConsent`
  / `forceUpdate` / `removeConsent` (`SUM:1482`, `:1562`, `:1670`), **not persisted** (`SUM:1558`); a
  failed update keeps its consent 24 h (`SUM:124`). Without consent and without delegation nothing is
  offered (A.1). Removing the consent after the offer makes the apply `Discontinue` (`SUM:1946-1956`).
- Requestor-side consent: matter.js enters `DelayedOnUserConsent` (reason `Success`), asks
  `requestUserConsent`, denial → Idle/`Success`, exception → Idle/`Failure` (`RQ:880-899`); default
  `canConsent=false` (`RQ:1381`) and the default hook throws (`RQ:1297-1304`); `userConsentNeeded`
  while it cannot consent → update ignored, with LocalConfigDisabled → Idle/`Failure` (`RQ:738-752`).
  chip: `DelayedOnUserConsent`, poll every 30 s while obtaining, denied → `CancelImageUpdate`
  (`XD:28`, `:97-132`, `DOR:586-589`).

**Verdict:** "consent missing" is unambiguous on our provider (we decide it). On our requestor it is
unambiguous only for delegated consent (`DelayedOnUserConsent`); provider-side missing consent arrives
as plain `NotAvailable` or `Busy`.

### A.3 BDX

| Point | matter.js | chip |
| --- | --- | --- |
| Roles | requestor initiates `ReceiveInit`, receiver drive (`RQ:969-977`); provider enables the peer for receiver drive (`PS:256-261`). | `kReceiverDrive`, only `BDXSynchronous` announced (`DOR:747`, `:820`). |
| Block size | requestor asks 1024, on TCP 8192 (`RQ:54-55`, `:975-976`); proposal capped at transport payload − 4 (`BSI:20-26`, `:155-166`); responder takes min(peer, transport cap, configured cap) (`BSI:184-202`); provider cap `maxBdxBlockSize`, per consent or global, default none (`SUM:1530-1535`, `:2180`). | requestor 1024 (`DORD.h:115`); responder min(own, proposed) (`TS:556`); an Accept above the proposal is answered `BadMessageContents` (`TS:596`). |
| Idle timeout | 5 min per awaited message (`BM:37`, `:86-93`; provider sets it explicitly `PS:259`). | 5 min (`DOR:54`); checked as "block counter did not advance" (`BXD:67-79`) and in the session (`TS:77-79`). |
| Retries | requestor: 3 download attempts, each a fresh exchange (`RQ:959-1006`). | none in the downloader; the driver's periodic query (24 h, `DORD.h:112`) or watchdog (6 h, `DORD.h:114`, `DORD:412-424`) restarts. |
| Limits | max transfer 100 MB (`BSC:110`), async refused (`BSC:47-49`). | — |

StatusReport: general `Failure`, protocol BDX, code (`BM:257-259`; chip `TS:882`). Codes (`BT:22-104`,
chip `src/protocols/bdx/StatusCode.h:28-41`) and where each is produced:

| Code | matter.js sends it when | chip sends it when |
| --- | --- | --- |
| `FileDesignatorUnknown` 0x51 | the designator's scope is not enabled **for this peer** — also after the provider disabled it at ApplyUpdateRequest or on a restart-detecting query (`BP:129-137`, `PS:334-340`, `SUM:1864`) | file cannot be opened/read, designator mismatch (`BOS:149`, `:187`, `:195`, `:210`) |
| `UnexpectedMessage` 0x18 | non-init message on a new exchange, second session on an exchange (`BP:167-181`) | wrong state/role (`TS:539-547`, `:584-585` …) |
| `BadBlockCounter` 0x17 | counter out of order (`BM:233-235`) | (`TS:669`, `:706`, `:779`) |
| `BadMessageContent` 0x16 | empty block, malformed init/accept (`BM:206`, schema files) | decode errors, block longer than negotiated (`TS:552`, `:707-708`); **receiver abort with `INVALID_FILE_IDENTIFIER`** (`BXD:198-201`) |
| `TransferFailedUnknownError` 0x1F | (`flow/FollowingReceivingFlow.ts:30`) | **receiver abort with `WRITE_FAILED`** (`BXD:202-205`) |
| `LengthTooLarge/TooShort/Mismatch` | (`flow/InboundFlow.ts:91`, `flow/OutboundFlow.ts:78-104`, `BSI:93-95`) | (`TS:714`, `:748`, `BOS:202`) |
| `TransferMethodNotSupported` 0x50 | no common drive mode (`BSI:195`, `:235-237`) | (`TS:816`, `:825`, `:871`) |
| `Unknown` 0x5F | default of `BdxError` (`BdxError.ts:16`) | any other receiver abort (`BXD:197`), sender prepare failure (`BOS:180`, `:225`) |

What each side observes:

- matter.js provider: session start → attempt `Downloading`; progress touches the attempt; finished →
  `WaitForApply`; cancelled or closed early → `Cancelled` (`PS:271-294`), which resets the queued
  update for a retry (`SUM:2038`). A peer StatusReport surfaces as `BdxStatusResponseError`
  (`BM:278-297`), logged "Error processing BDX transfer" (`BP:154-158`).
- matter.js requestor: after the third failed attempt a `DownloadError` event with
  `platformCode` = the BDX status code of the last error, or 0 (`RQ:992-1003`, `:921-930`,
  `:1222-1232`), Idle reason `Failure`, partial file deleted (`RQ:930-936`).
- chip requestor: peer StatusReport or internal error → Idle reason `Failure`; timeout → reason
  **`TimeOut`** (`BXD:171-183`, `:288-299`, `DOR:632-651`).

**Verdict:** a BDX StatusReport is an unambiguous protocol signal, but two codes are overloaded:
`FileDesignatorUnknown` from our provider also means "this peer's transfer window was closed"
(late or repeated download after apply/restart), and `Unknown` is the catch-all on both sides. 0x16 /
0x1F received **from a chip-SDK requestor** mean "image identifier rejected" / "write failed" as far as
`BXD:191-217` goes; which platform condition raises them (bad header, signature, flash full) is in
the platform image processors, not read.

### A.4 Download stalled

- matter.js provider: an update with no status change and no BDX byte-counter change for 15 min is
  stalled (`OP:14`, `SUM:444-474`, `OUA:108-109`; an applying attempt adds its apply delay); an
  announcement gets 15 min for an answer (`SUM:1390`, `:1431-1433`). A stall is noticed with the
  node's next query, not before (`SUM:1824-1830`).
- matter.js docs: Thread 10–30+ min, Wi-Fi 5–15 min, battery devices longer (`docs/OTA.md:204-206`);
  a cancelled update blocks the device 5–15 min (`docs/OTA.md:196`).
- chip requestor: 5 min without block progress → `TimeOut` (A.3); watchdog 6 h for a state stuck
  outside Idle (`DORD:412-424`).

**Verdict:** "stalled" is derivable and unambiguous on our provider (bytes and time since last block);
its cause is not (radio, sleep, device fault). Record block size, bytes, blocks, last-block time, MRP
retransmissions per transfer.

### A.5 Image verification

- matter.js requestor: after download the file's header is parsed and its software version must equal
  the offered one; an existing file must be newer than the running version (`RQ:1109`, `:1124-1158`).
  A signature check is left to an override (`RQ` comment above `:1124`). Failure → `OtaDownloadError`
  with code 0 and `bytesTransferred` = file size → `DownloadError` event, Idle/`Failure`
  (`RQ:1146-1157`, `:921-930`). Reader errors include payload-size and digest mismatch
  (`protocol/src/ota/OtaImageReader.ts:259-274`, `:317-326`).
- matter.js provider side (DCL image store): header VID, PID and version must match the DCL record,
  the DCL checksum is verified when present (`DOS:410-446`).
- chip: the platform image processor decides (`BXD:274-284`); an abort it requests goes out as 0x16 or
  0x1F (A.3) and sets the downloader idle with reason **`Success`**, which `OnDownloadStateChanged`
  does not turn into an error record (`BXD:217`, `DOR:641-648`). What then resets the cluster's
  UpdateState is not shown by the files read.
- chip `DownloadError`: generated by **every** `RecordErrorUpdateState` — also QueryImage, connection
  and apply failures — with `platformCode` declared and never set, so always null (`DOR:704-722`).

**Verdict:** "image rejected" is unambiguous on our own requestor (we raise it) and on our provider
only as BDX 0x16 from the peer. A `DownloadError` event from a chip-SDK device does **not** prove a
download ran — `bytesDownloaded`/`progressPercent` must be read with it. `platformCode` is not
comparable across stacks (matter.js: BDX code, HTTP status or 0; chip: null).

### A.6 ApplyUpdateRequest, NotifyUpdateApplied, restart

- matter.js provider: closes the peer's BDX window (`PS:334-344`); `Proceed` with DelayedActionTime =
  `applyDelay` (default 0, cap 86 400 s) or `Discontinue` with 120 s (`PS:39`, `:346-362`, `:434`).
  Refused: another version than offered under the token, consent removed, version 0 under an unknown
  token; an **unknown token with a version > 0 is allowed** (`SUM:1921-1956`, table `:1899-1911`).
  `Proceed` arms a fast resubscription for the restart (`SUM:2045`).
- Requestor: matter.js `Proceed` → optional `DelayedOnApply`; `AwaitNextAction` → `DelayedOnApply`,
  re-ask after max(delay, 120 s) capped 24 h; `Discontinue` → file deleted, Idle/`Success`; command
  failure → Idle/`Failure` (`RQ:767-838`, `:1346`). chip the same three (`DOR:275-290`), suspended
  re-ask ≥ 120 s (`DORD:251-260`); `Apply()` failure → `CancelImageUpdate` (`DORD:192-201`).
- After the restart, requestor side: matter.js compares the running version with the recorded target —
  equal → `VersionApplied`, `StateTransition` Applying→Idle/`Success`, then NotifyUpdateApplied whose
  failure is only logged; different → Applying→Idle/`Failure` and a re-query in 120–719 s
  (`RQ:255-313`). chip: first run of the image → `ConfirmCurrentImage` → `VersionApplied` event →
  NotifyUpdateApplied; not a first run but state ≠ Idle → silent `Reset()` to Idle/`Success`
  (`DORD:73-93`, `DOR:312-317`, `:601-620`). chip fills an empty token with **its own node id, 8 bytes**
  (`DOR:725-741`), so a notify after a restart can arrive under a token the provider never issued.
- After the restart, provider side (matter.js), in order of strength: NotifyUpdateApplied with version
  ≥ target → done (`SUM:1970-1993`); Basic Information `softwareVersion` change ≥ target → done
  (`SUM:1071-1076`); `startUp` event with a lower version while `Applying` → **failed to apply**
  (`SUM:1062-1069`); resubscription after `applyDelay + 3 min` still below target → failed
  (`SUM:1098-1118`, `RRA:27`, `:112-114`); a new QueryImage below the target after `Applying` → failed
  (`SUM:1838-1848`). A NotifyUpdateApplied below the target keeps the update queued (`SUM:1994-1998`).
  The provider's own TODO notes that notify was formerly optional (`PS:376-377`).

**Verdict:** "applied but version unchanged" is unambiguous on the provider when one of the three
failure signals fires — all three need a live subscription or a new query from the device, so a device
that stays away after `Proceed` is "restart not observed", not "apply failed". NotifyUpdateApplied is
neither necessary nor sufficient: its absence is normal, its token may be foreign, its version decides.
`Discontinue` and a silent chip `Reset()` both end in Idle/`Success`.

### A.7 Requestor attributes and events, summary

- `UpdateState`/`StateTransition` reasons actually produced: matter.js only `Success`, `Failure`,
  `DelayByProvider` (every site in `RQ`); chip additionally `TimeOut` (`BXD:183`, `:298`). No tree
  produces `Unknown` as a reason.
- `UpdateStateProgress`: matter.js 0…99 during download, 100 after validation, null when querying
  (`RQ:612`, `:1064-1070`, `:1112`); chip null outside `Downloading` (`DOR:675-679`).
- `targetSoftwareVersion` is set only for Downloading/Applying/RollingBack (`RQ:1164-1181`,
  `DOR:681-687`).

### A.8 Announcement and reachability of the requestor (controller flow)

- matter.js offers only what its last check stored; a query never triggers a DCL lookup
  (`SUM:684`). A node is updatable only with Basic Information, an **active subscription**, not
  disabled, and an OTA Requestor cluster (`OA:208-241`). The controller writes itself into
  `DefaultOTAProviders` (failure only logged, retried after 24 h, `OA:166-198`), installs an Operate
  ACL entry for the provider cluster (`PS:111-139`), then invokes AnnounceOTAProvider with
  `UpdateAvailable` (`SUM:1417-1425`, `OA:258-272`).
- After the announcement the node queries after a random 1–600 s (matter.js `RQ:410`); chip ignores an
  announcement while not Idle (`DORD:329`).
- A query whose image is gone fails the queued update (`SUM:2105-2125`).

**Verdict (battery/ICD):** neither tree treats an ICD specially in the OTA path (no ICD reference in
chip's `ota-requestor` directory or in matter.js's software-update and OTA behaviours; the only
statement is `docs/OTA.md:206`). "Asleep" is therefore an inference: no active subscription
(`OA:214-226`), an announcement without answer in 15 min, or no query after a delivered announcement —
combined with the node's ICD data from the reachability report. Ambiguous against "unreachable".

### A.9 DCL

- Lookup timeout 5 s per request (`DC:39`, `:95-101`); any fetch error becomes a
  `MatterDclResponseError` with code 500 (`DC:108-119`). Image download timeout 5 min (`DOS:53`, `:636`).
- In the update check a DCL error is logged at info ("Failed to check for updates for VID…") and the
  result is "no update"; only 404 is told apart (`DOS:278-286`); per-product errors are swallowed with a
  warning (`SUM:860-866`).
- A version is applicable only if `softwareVersionValid`, the OTA URL is https, and the running version
  is within min/max applicable (`DOS:807-836`). Download failures: HTTP status, no body, offline mode
  (`DOS:670-729`). Test-net and local images only with `allowTestOtaImages` (`SUM:2144`).

**Verdict:** "DCL unreachable" and "no update published" are indistinguishable after matter.js's
handling; our report must record the lookup itself (host class, HTTP status or timeout, per VID/PID)
to tell them apart. "Published but not applicable" (version window, invalid flag, non-https URL) is a
third, vendor-side outcome.

### A.10 Diagnosis candidates

| Code (candidate) | Signal | Unambiguous? | Step for the user |
| --- | --- | --- | --- |
| `ota-no-image` | provider answered `NotAvailable` with reason "no stored candidate" | yes, provider side | nothing to do / check for updates |
| `ota-dcl-unreachable` | lookup timeout or non-404 error | yes — this module already keeps the per-product error (`ProductCheckError`, §D.4) | internet access of the host, retry |
| `ota-not-applicable` | DCL record outside version window / invalid / non-https | yes | vendor; intermediate version first |
| `ota-consent-missing` | no consent and no delegation; or `DelayedOnUserConsent` | provider: yes; requestor: only delegated | approve the update |
| `ota-device-not-querying` | announced, no QueryImage in 15 min, or no subscription | no: asleep vs. unreachable vs. ignores (not Idle) | wake the device, keep it powered, see reachability |
| `ota-provider-unreachable` (our node as requestor) | CASE/command failure to the provider | yes as step error; not from the event | controller online?, ACL for the provider cluster |
| `ota-provider-busy` | `Busy` × 3 | yes; cause needs the provider's report | wait, one transfer per provider |
| `ota-download-stalled` | no block for 5 min (BDX timeout) / 15 min (provider) | signal yes, cause no | range, mesh, power; retry |
| `ota-transfer-aborted` | BDX StatusReport, code recorded | code yes; 0x51 and 0x5F overloaded | per code |
| `ota-image-rejected` | own validation failed; BDX 0x16 from the peer | own: yes; peer: on chip Linux exactly "OTA header did not parse" (§D.2), other platforms not read | vendor / other image |
| `ota-storage-failed` | BDX 0x1F from the peer | on chip Linux exactly "write of a block failed" (§D.2); from a matter.js peer 0x1F means a bad `BytesToSkip` instead (§D.1) — so read with the peer's stack | free space / power-cycle the device |
| `ota-apply-refused` | `Discontinue` with reason | yes, provider side | give consent again, check version |
| `ota-applied-version-unchanged` | startUp below target / resubscribed below target / re-query below target | yes | power-cycle; vendor |
| `ota-restart-not-observed` | `Proceed`, then no session within delay + 3 min | no: still applying vs. offline | wait, then reachability |
| `ota-peer-stuck-downloading` | peer aborted with 0x16/0x1F and its UpdateState stays `Downloading` | yes for chip Linux (§D.2): cleared only by its 6 h watchdog or a restart | power-cycle the device before retrying |

---

## B. `camera` (controller side)

### B.1 What exists where

- **matter.js implements only the WebRTC Transport Requestor server** (`WRQ`, 460 lines): session
  tracking and re-emitting the peer's signals. WebRTC Transport Provider, Camera AV Stream Management
  and Push AV Stream Transport servers are generated empty classes
  (`node/src/behaviors/web-rtc-transport-provider/WebRtcTransportProviderServer.ts:14`,
  `…/camera-av-stream-management/CameraAvStreamManagementServer.ts:18`,
  `…/push-av-stream-transport/PushAvStreamTransportServer.ts:14`). matter.js contains no WebRTC stack,
  no SDP or ICE handling and no media path; the application drives its own peer connection (`WRQ:26-47`).
- **chip only:** the provider, AVSM and Push AV cluster servers with their status logic, the camera
  app's delegates, and a controller with a real peer connection (libdatachannel) in
  `examples/camera-controller` and `src/controller/webrtc`. SFrame configuration on
  SolicitOffer/ProvideOffer is validated in chip (`WTP:616-621`, `:715-721`); matter.js's provider
  element at the pin names no SFrame field (grep, no hit).

### B.2 Session setup as the trees show it

1. Allocate streams on the camera (AVSM `VideoStreamAllocate` / `AudioStreamAllocate`), or let the
   provider pick: a null stream id means automatic selection (`WTP:506-519`).
2. `SolicitOffer` (camera makes the offer) or `ProvideOffer` (controller makes it), carrying
   StreamUsage, stream ids, OriginatingEndpointID, optional ICEServers and ICETransportPolicy
   (`CCP:45-78`, `:87-124`). The provider allocates the WebRTCSessionID (`WTP:744-750`).
3. The camera invokes `Offer` or `Answer` on the controller's Requestor cluster, then `ICECandidates`;
   the controller sends `ProvideAnswer` / `ProvideICECandidates` (`CCM:135-224`, `:452-489`).
4. `End` / `EndSession` with a `WebRTCEndReasonEnum` (`WDef:17-30`).

Ordering hazard: the camera may invoke Offer/Answer/ICECandidates/End **before** the
SolicitOfferResponse or ProvideOfferResponse arrives; matter.js holds such signals up to 5 s while a
hold for the peer exists, otherwise answers `NotFound` and emits `refused` (`WRQ:23-24`, `:59-69`,
`:306-336`, `:362-389`). Sessions are keyed by (id, fabric index, peer node id) (`WRQ:397-408`); events
of one session are not ordered (`WRQ:428-430`). chip's controller waits 5 s for the Offer/Answer, 30 s
for a deferred offer (`CCP:29-30`, `:451-466`, `:501-504`, `:398-411`).

### B.3 Statuses the controller can receive

Provider (`SolicitOffer` / `ProvideOffer`, chip):

| Status | Cause | Lines |
| --- | --- | --- |
| `InvalidInState` | hard privacy on; soft livestream privacy with LiveView; soft recording privacy with Recording/Analysis; `turns:`/`stuns:` URL while the camera's UTCTime is null; automatic stream requested with nothing allocated | `WTP:409-441`, `:486-490`, `:512-517` |
| `DynamicConstraintError` | stream id not among the allocated streams; StreamUsage not in StreamUsagePriorities; SFrame configuration rejected; **SolicitOffer** cannot serve the usage | `WTP:526-531`, `:582-587`, `:656-659`, `:718-721`, `:733-739` |
| `ResourceExhausted` | **ProvideOffer** cannot serve the usage or another session | `WTP:1018-1025` |
| `NotFound` | session id unknown or owned by another node/fabric (re-offer, ProvideAnswer, ProvideICECandidates, EndSession) | `WTP:916-922`, `:1141-1145`, `:1187`, `:1211` |
| `ConstraintError` | invalid StreamUsage, > 10 ICE servers or URLs, URL > 2000, username > 508, credential > 512, ICETransportPolicy > 16, SFrame constraints, empty SDPMid, invalid end reason | `WTP:140-196`, `:602-605`, `:616-621`, `:640-643`, `:1167-1170`, `:1202-1205` |
| `InvalidCommand` | no stream field at all; both list and single-id forms; malformed lists | `WTP:610-613`, `:665-668`, `:675-678` |
| `AlreadyExists` | duplicate stream ids | `WTP:572-576` |

Note the asymmetry: the same resource condition is `DynamicConstraintError` on SolicitOffer and
`ResourceExhausted` on ProvideOffer in chip.

AVSM allocation (chip): `ConstraintError` for an unknown codec, bad frame-rate/resolution/bit-rate
ranges, bad channel count/bit depth (`AVSM:2083-2116`, `:2264-2292`); `InvalidInState` when the
StreamUsage is not in StreamUsagePriorities (`AVSM:2118-2123`, `:2300`); `InvalidCommand` when
Watermark/OSD presence does not match the feature (`AVSM:2076-2081`). The delegate adds, in the camera
app: `DynamicConstraintError` when **no available stream is compatible** with the requested codec and
ranges, `ResourceExhausted` when a compatible stream exists but the encoder budget or every compatible
stream is taken (`CamAV:350-410`). A matching allocated stream is reused, with its ranges widened
(`AVSM:2143-2172`, `CamAV:367-374`).

Push AV (chip only; `AllocatePushTransport` and siblings): cluster statuses `InvalidTLSEndpoint`,
`InvalidStream`, `InvalidURL`, `InvalidZone`, `InvalidCombination`, `InvalidStreamUsage`,
`InvalidOptions`, `InvalidPreRollLength`, `DuplicateStreamValues`, `InvalidTransportStatus`,
`InvalidTriggerType` (`PAV:710-1175`, `:1506-1514`), plus `ResourceExhausted` (`PAV:903`, `:1105`,
`:1188`), `Busy` (`PAV:1252`, `:1313`, `:1500`, `:1629`) and `NotFound`. The URL must be https, with a
host, ending in `/`, without a query (`PAV:293-343`).

Requestor (our controller answering the camera): `NotFound` for an untracked session (matter.js
`WRQ:315`, `:334`; chip `WTR:153`, `:200`, `:251`, `:275`), `ConstraintError` for an empty candidate
list or empty SDPMid (`WRQ:280-284`, `WTR:224-225`, `:242-243`).

**Verdict (codec/resolution):** negotiation is two-layered. Matter decides stream parameters at
`VideoStreamAllocate` — a mismatch is `DynamicConstraintError` there in chip's app — and the SDP
decides the RTP payload; an SDP-level codec mismatch produces **no Matter status** and shows only as a
peer connection without media. The trees show no Matter signal for it; chip's camera only checks that
an SDP carries `a=ice-ufrag:` and `a=ice-pwd:` (`CamW:59-98`).

### B.4 What the controller can observe for NAT/ICE failures

- Matter-level: the candidates each side sent (count, type host/srflx/relay, address class), whether
  ICE servers were supplied, and the `End` reason. The enum has `IceFailed`, `IceTimeout`,
  `MediaTimeout`, `OutOfResources`, `PrivacyMode`, `LowPower` and others (`WDef:17-30`).
- chip's camera does **not** report an ICE failure: a session not connected within 30 s is cleaned up
  locally with only a log line (`CamW:40`, `:1408-1420`); a closed peer connection removes the session
  without an `End` command (`CamW:1157-1184`); the `End` it does send carries only `OutOfResources` or
  `PrivacyMode` (`CamW:989-999`). Without ICE servers in the request it gathers host candidates only
  (`CamW:276`, `:496`).
- chip's controller sends no ICEServers (`CCP:67-68`, `:113-114`), uses one hard-coded public STUN
  server (`CCM:291`), and learns of failure only from its own peer connection state
  (`Failed`/`Closed` → disconnect, `CCM:569-594`).
- matter.js offers nothing here beyond the `end` reason it passes on (`WRQ:292-297`).

**Verdict:** ICE failure is unambiguous only from the controller's **own** WebRTC stack (connection
state, gathering state, selected pair), which is the host's — the module sees signalling only. From
signalling alone the report can state: "signalling completed, no `End`, camera dropped the session
from CurrentSessions" (consistent with ICE failure on a chip-SDK camera, not proof), or an explicit
`IceFailed`/`IceTimeout` reason. Candidate analysis gives a hint, not a diagnosis: only host
candidates on both sides and different networks → NAT traversal impossible without STUN/TURN.

### B.5 Diagnosis candidates

| Code (candidate) | Signal | Unambiguous? | Step |
| --- | --- | --- | --- |
| `camera-privacy-mode` | module `PrivacyError` (switches read **after** an `InvalidInState`, §E); `End` reason `PrivacyMode` | yes | disable privacy mode on the camera |
| `camera-time-not-set` | `InvalidInState` that stays after the clock-push retry, no privacy switch on, and a `turns:`/`stuns:` URL was sent | inference — the reference passes this on as the raw device error (§E) | time sync on the camera; use `turn:`/`stun:` |
| `camera-stream-unsupported` | `DynamicConstraintError` at stream allocation; or this module's `IncompatibleError` with its reason (codec, bounds, feature, capability, offer, no_media, level), decided before or after asking the camera (§D.4) | yes — the module's reason is ours and exact | other codec/resolution; fix the offer |
| `camera-out-of-resources` | `ResourceExhausted` (allocate, ProvideOffer); `DynamicConstraintError` on SolicitOffer; `End` `OutOfResources` | partly — SolicitOffer overloads the status | close other viewers |
| `camera-stream-usage-unsupported` | `InvalidInState` at allocate / `DynamicConstraintError` at offer for the usage | yes with StreamUsagePriorities read | other usage |
| `camera-signalling-timeout` | no Offer/Answer after the response (5 s / 30 s deferred) | signal yes; cause no (ACL on our Requestor cluster, camera cannot reach us, standby) | reachability, ACL |
| `camera-signal-refused` | we answered `NotFound` to the camera (`refused`) | yes — ordering or stale session | retry; module defect if repeated |
| `camera-ice-failed` | host stack reports failed; or `End` `IceFailed`/`IceTimeout` | yes from the host section only | same network / TURN server |
| `camera-no-media` | connected, no RTP | host only; an offer that rules a track out is caught earlier as `camera-stream-unsupported` (reason offer/no_media) | codec |
| `camera-session-dropped` | session vanished from CurrentSessions without `End` (module cause `EndCameraDropped`) | ambiguous: on a chip-SDK camera the 30 s connection timeout and a closed peer connection both look like this | retry; same network / TURN |
| `camera-restarted` | module cause `EndCameraRestarted` (StartUp event seen) | yes | wait, retry |
| `camera-tcp-unavailable` | ProvideOffer/SolicitOffer could not get a large-payload session (§D.3); module needs outgoing TCP | step error yes; cause (camera without TCP, firewall) no | enable outgoing TCP; network |
| `camera-host-not-reading` | module cause `EndSignalOverflow` | yes — host defect | report to the host project |
| `camera-not-supported` | module `NotSupportedError` with the missing cluster ids | yes | not a streaming camera endpoint |
| `camera-stream-in-use` | module `InUseError` (release refused, `InvalidInState` at deallocate) | yes | stop the other viewer first |
| `camera-protocol-violation` | module `StackError`: allocate/offer answered without an id, incomplete snapshot response, session given up while the camera was establishing it | yes; device or timing defect | retry; vendor |

The ICE and media rows need a **host section** (§I.3 of the concept): the WebRTC stack is not in this
module, as it is not in matter.js.

---

## C. Secrets and identifiers

**Never, in either variant:**

- ICE server `Credential` — marked `isSecret` in matter.js's model (`WDef:40`) — and `Username`
  (`WDef:39`); TURN URLs with embedded user info.
- SDP bodies: they carry `a=ice-ufrag`/`a=ice-pwd` and the DTLS fingerprint. matter.js logs only the
  SDP length (`WRQ:258`, `:268`); chip's camera and controller log whole SDPs and candidates
  (`CamW:98`, `CCM:501-515`, `:562-564`, `src/controller/webrtc/WebRTCClient.cpp:89`) — not to be
  mirrored. Record per SDP: length, media lines, codec names, direction, presence of ufrag/pwd/fingerprint.
- SFrame base keys (`CamW:815-822`, `WTP:616-621`) and any Push AV encryption key; Invoke request
  payloads of SolicitOffer/ProvideOffer/AllocatePushTransport are not decoded beyond named fields
  (consistent with §D.3).
- The update token as bytes. It authorises ApplyUpdateRequest for a version (`SUM:1921-1944`).
  matter.js logs it in hex at info (`PS:210-214`, `SUM:1925-1927`, `OUA:132-135`) — a divergence we
  want; chip logs only its length (`DOR:79`, `OPC:139`). Record length and a per-report hash.
- `MetadataForProvider` / `MetadataForRequestor` / `MetadataForNode` contents (opaque vendor data;
  chip logs sizes only, `DOR:87-88`, `OPC:218`).

**Replaced in the Public variant (hashed per report):**

- ImageURI: a `bdx://` URI embeds the provider's node id (`FileDesignator.ts:71-73`) and a file
  designator that in matter.js is `ota/<filename>` built from the stored image (`SUM:711`); an
  `https://` URI may carry credentials, tokens in the query, and a vendor host. Keep scheme and, for
  https, the host class; drop user info, path and query. The DCL `otaUrl` likewise — matter.js logs it
  whole (`DOS:707`).
- A chip requestor's fallback token **is its node id** (`DOR:725-741`) — one more reason to hash tokens
  rather than print them even in the Full variant's summary line.
- ICE candidates: IP addresses (keep class and candidate type host/srflx/relay, transport, port
  dropped), mDNS `.local` candidate names, ufrag in candidate lines; ICE server URLs: **decided for the wave — STUN/TURN
  hosts are hashed in the Public variant, scheme and port kept** (given by the coordinator, 2026-12-14).
- Provider node id, endpoint, fabric index in `DefaultOTAProviders`/ProviderLocation; peer node id and
  WebRTCSessionID are identifiers of the session (session id may stay, it is a 16-bit counter).
- Push AV transport URL and TLS endpoint id (`PAV:293-343`); stream ids may stay.
- Location (country code) from QueryImage and the software version string may stay; VID/PID stay (as
  §D.3).

---

## Frame fit (observation, not a reference fact)

`diagreport/report.go` has `Kind`, `Role`, `Step`/`StepError`, `StatusReport` (general, protocol id,
protocol code — fits BDX as is) and `Message`. `ErrorKind` has no OTA or camera classes
(`report.go:315-346`); `code.go:13-39` has pairing codes only. Per-kind data both kinds need beyond the
frame: for `ota` a transfer record (negotiated block size, drive mode, bytes/blocks, last-block time,
retries) and the provider's *reason* next to each QueryImage/ApplyUpdate status; for `camera` the
signalling sequence with arrival order and a host section for the peer connection.

---

## D. Second pass (2026-12-14): the unread items closed

### D.1 matter.js BDX flow classes and `OtaDownloadError`

- `OtaDownloadError` has `code`, `bytesTransferred` (default **0**) and `totalBytesLength` (`RQ:97-107`).
  The requestor's BDX wrapper builds a fresh error after the third attempt and copies only the code
  (`RQ:994-1002`), so a `DownloadError` event after a BDX failure carries **`bytesDownloaded` 0**
  whatever was received; only the HTTPS path and the validation path fill it (`RQ:1058-1059`,
  `:1153-1155`). The session does record the real count on the `BdxError` itself (`BS:193-194`).
- Receiving flows (`flow/InboundFlow.ts`): blocks are queued into a write stream (`:72-82`); the write
  result is awaited only in `finalizeTransfer`, before `BlockAckEOF` (`:65-70`). A storage failure
  therefore surfaces **at the end of the transfer**, and as a non-`BdxError`, for which the session
  sends **no StatusReport** (`BS:186-196`) — the sender sees its `BlockAckEOF` wait time out.
  `BlockEOF` with bytes outstanding → `LengthTooShort`/`LengthTooLarge` (`:87-93`).
- Receiver drive, receiver side (`flow/DrivingReceivingFlow.ts:17-42`): `BlockQuery`, then a `Block`
  whose counter must equal the query's (`BadBlockCounter`, `flow/Flow.ts:103-110`). Sender side
  (`flow/FollowingReceivingFlow.ts:21-55`): a `BlockQueryWithSkip` whose `BytesToSkip` is not a safe
  number is the **only** matter.js source of `TransferFailedUnknownError` (`:26-31`); a source shorter
  or longer than announced → `LengthTooShort`/`LengthTooLarge` (`flow/OutboundFlow.ts:70-110`).
- Progress: an event per chunk and once more at the end; a closed flow or any throw emits
  `progressCancelled` (`flow/Flow.ts:121-147`).

**Verdict:** 0x1F is not comparable across stacks (matter.js: bad skip; chip Linux: write failed). A
matter.js requestor that cannot store the image sends nothing on BDX; its provider sees a timeout.

### D.2 chip Linux `OTAImageProcessorImpl` (`src/platform/Linux/OTAImageProcessorImpl.cpp` = `LIP`)

- Prepare: the output file is unlinked and opened; failure → `OnPreparedForDownload(OPEN_FAILED)`
  (`LIP:123-135`) → downloader Idle with reason `Failure`, **no BDX exchange at all** (`BXD:131-147`).
- Per block: the OTA header is accumulated and decoded; a decode error → "Image does not contain a
  valid header" → `EndDownload(INVALID_FILE_IDENTIFIER)` → BDX **0x16** (`LIP:200-205`, `:218-234`,
  `BXD:198-201`). Then the block is written; a failed stream write → `EndDownload(WRITE_FAILED)` →
  BDX **0x1F** (`LIP:208-212`, `BXD:202-205`). Nothing else is checked: no digest, no signature, no
  VID/PID/version comparison in this file.
- Neither abort path calls the requestor; with `BXD:217` (Idle/`Success`) and `DOR:641-648` the
  cluster's UpdateState is left at `Downloading` until the 6 h watchdog (`DORD:412-424`,
  `DORD.h:114`) or a restart, and announcements are ignored meanwhile (`DORD:329`).
- Apply: the file is renamed over the executable path and the stack shuts down (`LIP:152-170`) — no
  check that the image can run. After restart, "first run" is "UpdateState is `Applying`"
  (`LIP:77-86`); `ConfirmCurrentImage` fails when the running version ≠ target version
  (`LIP:88-107`), which makes the driver `Reset()` without NotifyUpdateApplied (`DORD:77-83`).

**Verdict (Linux only):** 0x16 = header did not parse; 0x1F = block write failed (disk full or I/O);
file cannot be opened = no transfer starts and the provider only sees no `ReceiveInit`. A wrong but
well-formed image is accepted, applied, and shows up as "version unchanged" after the restart.

### D.3 chip `src/controller/webrtc` (`CWP` = `WebRTCTransportProviderClient.cpp`, `CWC` = `WebRTCClient.cpp`, `CWR` = `WebRTCTransportRequestorManager.cpp`)

- SolicitOffer and ProvideOffer are sent over a session established with
  `TransportPayloadCapability::kLargePayload` (`CWP:236-237`, `:283-284`); a connection failure is
  reported as the command's error (`CWP:185-191`). One command at a time ("another sync is in
  progress", `CWP:204-208`, `:246-250`). No ICEServers are sent (`CWP:222-223`, `:269-270`).
- A non-success status is passed up unchanged with IM status and cluster status (`CWP:81-87`,
  `:143-158`); the controller adds no status of its own. On success the session is upserted into the
  requestor's table from the response (`CWP:312-369`); with `DeferredOffer` false and neither stream id
  the response is dropped with a log line (`CWP:358-365`).
- Requestor side: a callback that returns non-zero becomes `INCORRECT_STATE`, an empty candidate list
  `INVALID_ARGUMENT` (`CWR:76-131`).
- Teardown: the peer connection states Disconnected, Failed and Closed only close the local RTP
  sockets (`CWC:148-155`); the files read send no `EndSession` on them. The requestor endpoint gets
  its own access-control override up to Operate (`access_control/WebRTCAccessControl.cpp:51-65`).

**Verdict:** chip's controller decides no session status itself — statuses are the camera's (§B.3) —
and adds one transport precondition the report must show: the large-payload (TCP) session.

### D.4 What this module's recorder can see (worktree at 8e97eb76; module facts, not reference facts)

OTA, controller as provider (`controller/softwareupdate`, `controller/internal/updates`,
`cluster/core/ota_provider.go`, `bdx/`):

- A typed event stream already exists (`controller/softwareupdate/events.go:33-99`,
  `SoftwareUpdates.Observe`, `controller/software_updates.go:52`): available, consent changed, check
  finished **with per-product errors** (`check_error.go:20-43`), queued, transfer started, transfer
  progress (bytes/length, 1/s), every attempt status, applying, done, failed (`ErrNotApplied`,
  `ErrUpdateCancelled`, `events.go:152-158`).
- The reasons behind a status are slog records only, e.g. `ota.manager.no_candidate`,
  `peer_details_mismatch`, `no_consent`, `query_busy`, `announce_unanswered`, `stalled_reset`,
  `apply_failed_reboot`, `apply_failed_resubscribed`, `apply_failed_query`, `undeliverable`,
  `not_applicable`, `no_requestor` (`controller/internal/updates/*.go`), and `bdx.transfer_failed`,
  `bdx.session_failed`, `bdx.enable_refused` (`bdx/responder.go`). BDX failures are typed:
  `bdx.Error{Code, BytesTransferred, TotalBytesLength}` and `bdx.StatusResponseError{GeneralStatus,
  ProtocolStatus}` (`bdx/errors.go:18-31`, `:78-82`).
- **Leak in the log path:** `cluster/core/ota_provider.go:507` logs the update token in hex under the
  key `token` (as matter.js does). The token key must be on the sensitive-attribute list, or the line
  changed, before an `ota` report captures logs.

OTA, node as requestor (`cluster/core/ota_software_update_requestor.go`, `ota_requestor_query.go`):
state transitions and events are the node's own; causes are slog records (`matter.ota.provider_failed`,
`download_failed`, `bdx_attempt_failed`, `file_invalid`, `uri_node_mismatch`, `response_incomplete`,
`consent_impossible`, `apply_request_failed`, `notify_applied_failed`, …). The host's
`OtaApplier.ApplyUpdate`/`RequestUserConsent` results are host answers (`…requestor.go:247-258`).

Camera (`controller/camera`, a port of matterjs-server, `doc.go:3-10`):

- Typed refusals decided by the module: `IncompatibleError` with reason and bound, `ExhaustedError`
  with the occupying streams, `InUseError`, `NotSupportedError`, `PrivacyError` naming the switch
  (`errors.go:24-64`, `:104-250`). The SDP policy reads the offer's media sections and codec levels
  (`doc.go:16-21`), so an offer-level codec problem **is** visible to the module — a correction of the
  §B.3 verdict, which holds for matter.js and chip only.
- Session ends with a cause: peer `End` with its reason, other owner, camera restarted, camera
  dropped, node removed, released, signal overflow (`service.go:107-136`); refused signals via
  `Observer.Signal` (`service.go:101-104`).
- Built in: the UTC-time retry (`provider_sessions.go:176-182`) and the need for outgoing TCP
  (`doc.go:63-65`).
- Not visible: ICE and media state — the peer connection is the host's.

**Verdict:** for both kinds the recorder should subscribe to what exists (the OTA event stream, the
camera `Observer`, the typed errors) and lift the slog-only *reasons* into structured step data; it
does not need new protocol taps except the BDX message timeline. Missing today as structured data:
the reason next to each QueryImage/ApplyUpdate answer, negotiated BDX parameters, and the signalling
order of a camera session.

### D.5 Code names (checked against `diagreport/code.go` at 8e97eb76: no collision, prefixes `ota-` and `camera-` are unused)

`ota-no-image`, `ota-dcl-unreachable`, `ota-not-applicable`, `ota-consent-missing`,
`ota-device-not-querying`, `ota-provider-unreachable`, `ota-provider-busy`, `ota-download-stalled`,
`ota-transfer-aborted`, `ota-image-rejected`, `ota-storage-failed`, `ota-apply-refused`,
`ota-applied-version-unchanged`, `ota-restart-not-observed`, `ota-peer-stuck-downloading`;
`camera-privacy-mode`, `camera-time-not-set`, `camera-stream-unsupported`, `camera-out-of-resources`,
`camera-stream-usage-unsupported`, `camera-signalling-timeout`, `camera-signal-refused`,
`camera-ice-failed`, `camera-no-media`, `camera-session-dropped`, `camera-restarted`,
`camera-tcp-unavailable`, `camera-host-not-reading`, `camera-not-supported`, `camera-stream-in-use`,
`camera-protocol-violation` (the last three from §E). The generic `cancelled` and `internal` of
`code.go` are reused, not duplicated. `camera-time-not-set` is expected to be rare here: the module
retries with a clock push first.

---

## E. matterjs-server at 0bd06f22 — the reference of `controller/camera` (failure classes and client reports only)

Short names: `WSM` = `packages/ws-controller/src/types/WebSocketMessageTypes.ts`, `MM` =
`packages/ws-client/src/models/model.ts`, `CSM` = `packages/ws-controller/src/camera/CameraStreamManager.ts`,
`DS` = `packages/ws-controller/src/camera/deviceStatus.ts`.

- **Five camera error codes**, each with a JSON detail (`WSM:108-116`, `:300-341`): 102 incompatible
  (`reason` codec / bounds / feature / capability / offer / no_media / level, optional `track`,
  `feature`, `bound`, the camera's and the requested codec names, `device_status`; `WSM:118-155`,
  `MM:780-805`), 103 resource exhausted (occupying streams with kind and reference count, encoder and
  pixel-rate limits), 104 stream in use, 105 not supported (`missing_clusters`), 106 privacy (`modes`,
  `device_status`). Argument faults are error 8, everything else error 7 (`WSM:94-96`).
- **One place maps a device status to a class** (`CSM:157-172`): `DynamicConstraintError` → the window
  is unservable (next window, finally 102 bounds), `ResourceExhausted` → 103, `ConstraintError` → 102,
  **any other status is passed on unchanged**. `device_status` is the status the device sent, absent
  for a local encode failure (`DS:13-19`).
- **Privacy is decided after the refusal:** an `InvalidInState` makes the server read the privacy
  switches; with one on → 106, with none on or the read failing the device error is returned as it is,
  because that status has other causes (`CSM:940-966`). It is never checked before the invoke.
- **Error 7 cases it words itself:** start cancelled before the offer, session given up while the
  camera was establishing it (with whether `EndSession` was confirmed, timed out or answered
  `NOT_FOUND`), an allocate or offer response without an id, an incomplete snapshot response
  (`CSM:118-150`, `:1332`, `:1608`, `:1846`, `:2106`, `:2685`).
- **Session-end causes reported to clients** (`camera_session_ended`, `MM:807-836`): `peer` (with the
  camera's `WebRTCEndReasonEnum` value when stated), `other_connection`, `camera_restarted` (first
  CurrentSessions change within 30 s after StartUp, or the id reused), `camera_dropped`,
  `node_removed`. A second event: `camera_stream_evicted`.
- **Not distinguished by the reference:** ICE or media failure, a signalling timeout (no Offer/Answer
  after the response), TCP unavailability, UTCTime unset. `CSM` has no ICE and no signalling timer;
  its only timer is the cleanup budget for `EndSession`.

**Coverage by this module's port:** complete. `IncompatibleError` carries reason, track, feature,
bound, both codec lists and `DeviceStatus` (`controller/camera/errors.go:104-123`); `ExhaustedError`
the occupying streams and both limits (`:159-167`); `InUseError`/`ErrStreamInUse` (`:176-198`);
`NotSupportedError.Missing` (`:204-207`); `PrivacyError` modes and status (`:233-239`);
`ErrInvalidArgument` (`field_ranges.go:181`); `StackError` for the error-7 wordings
(`manager.go:627-630`, `manager_session.go:93-125`); the status ladder (`manager.go:666-690`); all
five end causes (`service.go:113-126`). The port adds `EndReleased`, `EndSignalOverflow`,
`ErrTCPRequired` and `ErrNoRequestor` (`service.go:29-32`, `:127-135`), which the reference does not
spell.

**Verdict:** every failure class the reference distinguishes has a typed counterpart here, so the
`camera` classifier can be a pure mapping from these types — no status re-interpretation in
`diagreport`. The gaps of §B.5 (signalling timeout, ICE, media, time-not-set) are gaps of the
reference too: the first is a timer the recorder must add itself, ICE and media need the host section,
and time-not-set stays an inference from a raw `InvalidInState`.
