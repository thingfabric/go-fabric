# Fact note — pairing report, commissionee side (PR-B), reference read

2026-12-14. Reader: Fable. For `docs/history/concept-v14-pairing-report.md` §D.2 "Geräteseite", §H, §I.2
(worktree `feat/pairing-report` at efad3980). Builds on
`notes/reads/2026-12-14-fact-pairing-report.md` §2.2 and §3; nothing from there is repeated, two
statements of it are corrected (§6).

Pins: matter.js `db91886c` (`git show db91886c:<path>`; paths under `packages/` unless they start
with `examples/`), connectedhomeip `6170af84` (`git show 6170af84:<path>`; paths under `src/`).

Not read, so no statement covers it: chip's Thread drivers and OpenThread glue; chip platforms other
than Linux, except the one ESP32 function cited in §3; BlueZ itself and what it does to an
advertisement when a central connects; `wpa_supplicant` itself (only chip's D-Bus client of it);
matter.js `packages/react-native`; any closed commissioner. Where a row says "not in the trees", the
two trees do not show it.

Short names: `DC.ts` = `protocol/src/protocol/DeviceCommissioner.ts`, `FC.ts` =
`protocol/src/common/FailsafeContext.ts`, `FT.ts` = `protocol/src/common/FailsafeTimer.ts`, `GCS.ts` =
`node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts`, `OCS.ts` =
`node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts`, `PS.ts` =
`protocol/src/session/pase/PaseServer.ts`, `CS.ts` = `protocol/src/session/case/CaseServer.ts`,
`BSH.ts` = `protocol/src/ble/BtpSessionHandler.ts`, `Bleno.ts` = `nodejs-ble/src/BlenoBleServer.ts`,
`SNR.ts` = `node/src/behavior/system/network/ServerNetworkRuntime.ts`, `CCF.ts` =
`protocol/src/peer/ControllerCommissioningFlow.ts`; chip `CWM` =
`app/server/CommissioningWindowManager.cpp`, `FSC` = `app/FailSafeContext.cpp`, `GCC` =
`app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp`, `OCC` =
`app/clusters/operational-credentials-server/OperationalCredentialsCluster.cpp`, `NCC` =
`app/clusters/network-commissioning/NetworkCommissioningCluster.cpp`, `PASE` =
`protocols/secure_channel/PASESession.cpp`, `BEP` = `ble/BLEEndPoint.cpp`, `WPA` =
`platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp`.

---

## 1. Observation points, in commissioning order

Each row: what the reference device stacks observe there, and what the recorder can keep.

### 1.1 Commissioning window

| Point | matter.js | chip | Record |
| --- | --- | --- | --- |
| Open | `DC.ts:213-259` (`#open`), `:269-301` (`#openWindow`: enters commissioning mode, starts the window timer). Basic with the node's own passcode `:129-136`; enhanced with an administrator's verifier `:108-119`. Own window lasts 15 min with a fabric, else `advertisementWindow` or the 48 h maximum `:344-349`. | `CWM:258-272` (`OpenCommissioningWindow`: refuses unless the fail-safe is fully disarmed `:263`), `:332-359` basic, `:373-410` enhanced; delegate `OnCommissioningWindowOpened` `:545-548`. A window opened through the cluster is DNS-SD only (`:361-365` basic, `:377-379` enhanced: "commissioned into subsequent fabrics using the operational network only"). | who opened (node / administrator fabric + vendor), kind (basic/enhanced), duration, transports advertised. |
| Refused open | AdministratorCommissioning `Busy` while the fail-safe is armed or an administrator window is open or pending (`node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:216-224`). | `Busy` on either condition (`app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:53-55`, `:93-94`). | the refusal and its reason. |
| Close — five reasons | (1) window timer `DC.ts:294-296`; (2) 20 failed attempts `:191-198`; (3) commissioned `:164` → `endCommissioning` `:354-359`; (4) RevokeCommissioning (`AdministratorCommissioningServer.ts:134-161`); (5) node close `DC.ts:361-375`; plus (6) replaced by an administrator `:238-240`. All run through one `#closeWindow` `:318-334` that logs "No longer commissioning" with **no reason**. | (1) `HandleCommissioningWindowTimeout` `CWM:616-621`; (2) attempt limit `:169-191`; (3) `kCommissioningComplete` `:67-83`; (4) `CloseCommissioningWindow` from RevokeCommissioning (`AdministratorCommissioningLogic.cpp:113-121`); (5) `Shutdown` `:114-121`. All end in `Cleanup`/`ResetState` `:123-152`; the delegate gets `OnCommissioningWindowClosed` `:598-601` without a reason. | **the reason** — neither stack keeps it. Hook at each caller, not at the common close. |

A window timeout does not end an established PASE session: matter.js removes the PASE server and the
advertisement (`DC.ts:326-330`) and leaves the session to its fail-safe; chip's `Cleanup` resets the
window (`CWM:148-152`) and closes BLE only while still listening (`:431-438`). A later fail-safe end
then finds no window: chip's `AdvertiseAndListenForPASE` returns `INCORRECT_STATE` (`:276`) and the
session is "stopped" (`:181-191`); matter.js skips the count (`DC.ts:182-184`). The record needs both
ends, in that order.

### 1.2 Commissionable advertisement and queries for it

- DNS-SD record: matter.js `protocol/src/advertisement/mdns/CommissionableMdnsAdvertisement.ts:43-71`
  (PTR set incl. `_L`, `_S`, `_CM`, `_T`, `_V` subtypes), TXT `DN DT D CM PH PI` and `VP` unless
  privacy-masked `:73-99`; `CM` = 1 basic, 2 enhanced (`advertisement/CommissioningMode.ts:7-11`).
  chip `app/server/Dnssd.cpp:250-421` (same keys; rotating device id `:341-343`), mode from
  `CWM:477-500` — **`kDisabled` as soon as PASE is no longer listened for** (`:479-485`), i.e. while one
  commissioner holds PASE the node advertises CM=0.
- Queries: both responders see every query — chip logs "Received an mDNS query from %s"
  (`lib/dnssd/Advertiser_ImplMinimalMdns.cpp:326-334`) and answers in `OnQuery` `:346-361`; matter.js
  answers inside `protocol/src/mdns/MdnsServer.ts` and exposes **no observable** for a received query
  (none declared in that file at the pin). Neither stack attributes a query to a service or keeps a
  count.
- **Verdict:** "was our commissionable record queried" is observable only in our own responder; it is
  a hint, not a verdict — a query for `_matterc._udp` proves a browser on the link, not that this
  commissioner looked for this node. Record: count, first/last time, source address class, whether the
  query named our instance or a subtype we publish (`_L<disc>`, `_S<short>`).

### 1.3 PASE responder

| Point | matter.js | chip |
| --- | --- | --- |
| PBKDFParamRequest with no window | StatusReport InvalidParam (`protocol/src/securechannel/SecureChannelProtocol.ts:121-128`). | no handler, MRP ack only (earlier note §2.1). |
| PBKDFParamRequest while another PASE runs or a PASE session exists | ignored silently, three log lines for three sub-cases `PS.ts:84-90`. | handler unregistered at the first request `CWM:734`, and after PASE `:560-562`. |
| 60 s establishment timer | started **when the exchange is accepted, before the request is read** `PS.ts:127-131`, `:33`. | started **after PBKDFParamResponse was sent** `PASE:447-450` → `CWM:194-202`. A malformed request therefore never starts it, but still counts as a failed attempt (`PASE:454-457`, `:992-998`). |
| Wrong passcode id | `UnexpectedDataError` `PS.ts:144-146` → InvalidParam `:213`. | `CHIP_ERROR_INVALID_PASE_PARAMETER` `PASE:430` → InvalidParam `:456`. |
| Pake3 `cA` mismatch | `PS.ts:178-181` → InvalidParam. | `KeyConfirm` `PASE:833` → InvalidParam `:845`. |
| Peer StatusReport during PASE | `ChannelStatusResponseError`; no report sent back `PS.ts:104-106`. | `OnFailureStatusReport` `PASE:855-888` (InvalidParam → `INVALID_PASE_PARAMETER`). |
| Per-message response timeout | MRP of the exchange. | `OnResponseTimeout` `PASE:296-308` → `CHIP_ERROR_TIMEOUT`, logs the expected message type. |
| Failure counting | `pairingFailed` only when no session was established `PS.ts:116-118` → `DC.ts:251`, `:181-199`. | `OnSessionEstablishmentError` → `HandleFailedAttempt` `CWM:154-192`; closes every BLE connection `:164-166`, re-advertises below the limit `:169-174`. |
| 20-attempt limit | `DC.ts:44`, `:191-198`. | `CWM:44`, `:169`, `:181-191`. |
| Success | session created `PS.ts:184-196`, then StatusReport Success `:204`. | `OnSessionEstablished` `CWM:211-256`: **stops the advertisement** `:224`, arms the 60 s fail-safe `:236`. |

**Correction to the earlier note and the concept (load-bearing).** A conformant commissioner never
sends Pake3 with a wrong passcode: it verifies our `cB` in Pake2 first — matter.js
`protocol/src/session/pase/PaseClient.ts:184-190`, chip `PASE:769` — and then sends StatusReport
InvalidParam itself (`PaseClient.ts:94-108`, `PASE:795-798`). On the device the wrong passcode
therefore shows as **"Pake2 sent, StatusReport InvalidParam received instead of Pake3"**. A Pake3
`cA` mismatch needs an initiator that skips its own check. The same StatusReport is what matter.js
sends on any abort (`PaseClient.ts:95-98`), so its **stage** decides: after our Pake2 → wrong
passcode (strong); before Pake1 → abandoned/cancelled.

Both stacks count a fail-safe that ends without commissioning as one more failed attempt of the
window (matter.js `DC.ts:167-173`; chip `CWM:84-92`, with `CHIP_ERROR_TIMEOUT` whatever the cause).
So the 20 of `window-closed-after-failures` mixes PASE failures and abandoned commissionings; the
record must keep the per-attempt reasons.

### 1.4 Fail-safe: arm, extend, end

- Arm on PASE: 60 s, autonomously — matter.js `GCS.ts:56-67`, chip `CWM:46-48`, `:236`.
- ArmFailSafe: matter.js `GCS.ts:69-133` (extend `:90-95`, new context `:101-115`); chip `GCC:399-452`.
  BusyWithOtherAdmin: over CASE with an open window and no fail-safe (`GCS.ts:82-88`, `GCC:424-427`),
  or the fail-safe is held by another fabric (`FT.ts:53-57` → `GCS.ts:122-129`; `GCC:419-420`,
  `:446-448`) or, in chip, still cleaning up (`IsFailSafeBusy`, `GCC:419`; set in `FSC:81-84`).
- Maximum cumulative timer: started once at the first arm and **not** restarted by an extension —
  matter.js `FT.ts:33-35`, chip `FSC:112-116`; 900 s default both (`GCS.ts:45-48`,
  `include/platform/CHIPDeviceConfig.h:323`).

**The cause is dropped — confirmed, with more causes than the concept lists.** The ends:

| Cause | matter.js enters at | chip enters at |
| --- | --- | --- |
| expiry timer | `FT.ts:96-99` | `FSC:37-41` |
| maximum cumulative timer | `FT.ts:33-35` | `FSC:43-47` |
| ArmFailSafe(0) | `FT.ts:61-65` | `GCC:429-435` |
| PASE session closed by the peer (CloseSession) | `FC.ts:77-86` (`closedByPeer`, emitted in `protocol/src/session/NodeSession.ts:406-408`) | `CWM:623-637` (`OnSessionReleased`) |
| RevokeCommissioning by an administrator | `AdministratorCommissioningServer.ts:143-154` | `AdministratorCommissioningLogic.cpp:113` → `CWM:650-657` |
| node shutdown | `DC.ts:370-372` | (not read) |
| restart while fail-safed | (not in the tree read) | `app/server/Server.cpp:666-679` |
| CommissioningComplete (success) | `FC.ts:138-160` | `GCC:559` |

All non-success causes converge: matter.js on `#failSafeExpired` → `close` → `rollback`
(`FC.ts:269-273`, `:198-208`, `:275-323`), logged "Failsafe timer expired; resetting fabric builder"
whatever the cause, and `DC.ts:171` records the fixed string "fail-safe ended without commissioning";
chip on `FailSafeTimerExpired` → one `kFailSafeTimerExpired` event (`FSC:66-104`) whose payload has
no cause field (`:88-95`), logged "Fail-safe timer expired" (`:75`) and again "Failsafe timer
expired" (`CWM:86`).

**Where we must hook:** at the entry points of the table, before the common path — the cause cannot
be recovered afterwards. Record with it: the last commissioning command, whether AddNOC had
succeeded, the fabric index rolled back, and the remaining time of both timers.

A BLE link loss is **not** a cause in either tree: matter.js ends the fail-safe only on
`closedByPeer`; chip's BLE transport close only resets transport state
(`transport/raw/BLE.cpp:197-206`). After a dropped link the fail-safe runs to its timer. The radio
state is therefore a separate axis of the classifier (§4), not a fail-safe cause.

### 1.5 Commissioning commands and our answers

| Command | matter.js | chip |
| --- | --- | --- |
| ArmFailSafe | §1.4. | §1.4; logs the requested seconds `GCC:406-407`. |
| SetRegulatoryConfig | `GCS.ts:140-217`; ValueOutsideRange for a refused country code or location `:153-166`, `:190-205`. | `GCC:570-613`; ConstraintError for a country code of the wrong length `:578-582`. |
| SetTCAcknowledgements | **no server logic at the pin** (no occurrence under `node/src`, `protocol/src`). | `GCC:616-675` (TCMinVersionNotMet `:638-643`, RequiredTCNotAccepted `:645-650`); CommissioningComplete re-checks `:475-510`. |
| AttestationRequest | `OCS.ts:96-117`; InvalidCommand on nonce length. | `OCC:1038-1113`. |
| CertificateChainRequest | `OCS.ts:153-168`. | `OCC:943-1035`; logs DAC or PAI `:988`, `:999`. |
| CSRRequest | `OCS.ts:119-151`. | `OCC:308-430`; FailsafeRequired `:341`. |
| AddTrustedRootCertificate | `OCS.ts:435-476`. | `OCC:741-791`; FailsafeRequired `:760`. |
| AddNOC | `OCS.ts:209-316`; status codes `:170-205`, `:234-261`; logs AdminVendorId and CaseAdminSubject `:308-310`; the PASE session adopts the fabric `:281-284`. | `OCC:432-611`; FailsafeRequired `:472`; PASE adopts the fabric `:543-547`; **starts operational advertising at once** `:563-568`. |
| UpdateNOC | `OCS.ts:318-389`. | `OCC:613-696`. |
| ScanNetworks, AddOrUpdate*, ConnectNetwork | **no server logic**: `node/src/behaviors/network-commissioning/NetworkCommissioningServer.ts:18` is the empty generated class; only an example stub exists. | §3. |
| CommissioningComplete | `GCS.ts:219-269`: InvalidAuthentication over PASE or group `:222-227` or on the wrong fabric `:240-246`; NoFailSafe `:233-235`. | `GCC:454-568`: NoFailSafe `:468-473`; InvalidAuthentication `:531-540`; commit of the fabric `:543-556`. |

AddNOC's `AdminVendorID` is the device side's ecosystem identification point (concept §I.5): it is
the one field of that request the report may keep.

### 1.6 CASE on the new fabric and the first subscription

- Sigma1: matter.js `CS.ts:104-148`; no fabric for the destination id → StatusReport NoSharedTrustRoots
  `:90-92`; any other failure → InvalidParam `:94-96`, skipped when the exchange is closing or a send is
  unacked `:86-88`. chip `protocols/secure_channel/CASESession.cpp:888-943` (NoSharedRoot `:934-937`,
  InvalidParam `:939-942`); a second Sigma1 during a handshake gets **Busy** with a wait time
  (`protocols/secure_channel/CASEServer.cpp:85-127`) — matter.js has no such answer.
- Sigma3: matter.js verifies the chain, the fabric id and the signature `CS.ts:290-307`, then sends
  SigmaFinished `:331`; chip `CASESession.cpp:1909` ff., failure → InvalidParam `:2024`, `:2157`.
- A new session: matter.js `sessions.added` (used in `protocol/src/protocol/DeviceAdvertiser.ts:116-129`);
  chip `CASEServer::OnSessionEstablished` (`CASEServer.cpp:217-223`).
- First subscription: matter.js `SessionManager.subscriptionsChanged`
  (`protocol/src/session/SessionManager.ts:287`, `:316-325`); chip
  `ReadHandler::ApplicationCallback::OnSubscriptionEstablished` (`app/ReadHandler.h:129`).
- **Verdict:** all four are observable. Neither stack ties them to the commissioning attempt; the
  recorder must (fabric index of the fail-safe = fabric of the session). The first subscription comes
  after CommissioningComplete and is outside the fail-safe: record it as the attempt's closing
  observation with a bounded wait, not as a step that can fail the attempt.

---

## 2. BLE on the device side

### 2.1 Advertising

- Payload: flags, service data for UUID `0xFFF6`: opcode `0x00`, 12-bit discriminator with the
  advertisement version in the top 4 bits, vendor id, product id, one flags byte — bit 0 additional
  data (the C3 characteristic), bit 1 extended announcement. matter.js
  `protocol/src/codec/BtpCodec.ts:296-316`; chip `ble/CHIPBleServiceData.h:53-68`, `:97-133`,
  `platform/Linux/bluez/BluezAdvertisement.cpp:154-179`.
- **There is no CM field in the BLE advertisement.** `CM` is a DNS-SD TXT key; over BLE the
  advertisement's presence is the commissioning mode. The concept's "(discriminator, CM, extended
  data)" should read "(discriminator, VID/PID, additional-data flag, extended-announcement flag)".
- Extended announcement: after 15 min, VID and PID are zeroed and bit 1 set — matter.js
  `advertisement/Advertisement.ts:180-191`, `advertisement/ble/BleAdvertisement.ts:52-56`,
  `BtpCodec.ts:312-314`; chip `BluezAdvertisement.cpp:165-173` (off by default,
  `CHIPDeviceConfig.h:756`).
- Intervals: matter.js 20 ms for 30 s, 150 ms to 15 min, 1285 ms after
  (`advertisement/ble/BleAdvertiser.ts:100-107`, `BleAdvertisement.ts:14-20`, `:43-47`); chip fast for
  30 s then slow (`platform/Linux/BLEManagerImpl.cpp:258-265`, `:873-890`; values
  `CHIPDeviceConfig.h:693-744`).
- When: matter.js only for a **basic** window (`BleAdvertiser.ts:40-42`) and only while uncommissioned
  (`SNR.ts:271-274`); chip only for a window opened on all transports (`CWM:337-343`, `:509-522`),
  never for a cluster-opened one (§1.1).
- Adapter not ready: matter.js defers and logs at notice (`Bleno.ts:370-376`, resumed `:178-183`);
  chip disables the service on an error (`BLEManagerImpl.cpp:824-825`).
- Record: adapter state, start/stop with reason, the payload's derived fields, interval phase.

### 2.2 BTP handshake

| | matter.js | chip |
| --- | --- | --- |
| Request recognised | C1 write of 9 bytes starting `65 6c` (`Bleno.ts:256-263`); kept until the C2 subscribe. | `BEP:974-1049`. |
| Versions | only 4 (`ble/BleConsts.ts:73`); none in common → disconnect and `BtpProtocolError` (`BSH.ts:105-109`). | only 4 (`ble/BleLayer.h:89-96`); none in common → response still sent, then close (`BEP:1025-1032`, `:236-246`). |
| Segment size | 20 if the link MTU is unknown; else min(request MTU, link MTU − 3, 244), or min(link, 244) when the request says ≤ 20 (`BSH.ts:111-120`, `Bleno.ts:300`). | the central's MTU if it gave one, else the platform's; minus 3, clamped to 244; 20 if unknown (`BEP:990-1010`, `ble/BtpEngine.cpp:69-71`). |
| Window | min(255, client's) (`BSH.ts:123`, `BleConsts.ts:44`). | min(client's, 6) (`BEP:1014-1017`, `ble/BleConfig.h:166`). |
| Response | on the C2 subscribe (`Bleno.ts:288-327`). | on the subscribe (`BEP:202-253`). |
| Handshake timeout | 15 s from the request to the subscribe (`Bleno.ts:148`, `:413-416`; `BleConsts.ts:56`). | 15 s (`BEP:1047-1048`, `:1333-1341`; `BleConfig.h:215`). |

matter.js tolerates a segment up to 3 bytes over the negotiated size with the source comment "Apple
seems to interpret the ATT_MTU as the maximum size of a single ATT packet" (`BSH.ts:241-252`) — the
only ecosystem-named BLE behaviour in either tree.

Record: the request (versions, MTU, window), the link MTU, the response, time from connect to
request and from request to subscribe.

### 2.3 BTP close reasons

chip has typed reasons (`ble/BleError.h:58-300`); matter.js has **one untyped `close()`**
(`BSH.ts:519-532`) and distinct log lines only.

| Reason | chip | matter.js |
| --- | --- | --- |
| central unsubscribed | `BLE_ERROR_CENTRAL_UNSUBSCRIBED` (`ble/BleLayer.cpp:573-583`) | C2 unsubscribe → close (`Bleno.ts:81-84`) |
| link lost | `BLE_ERROR_REMOTE_DEVICE_DISCONNECTED` (`BEP:373`) | `disconnect` event (`Bleno.ts:195-213`) |
| we closed | `BLE_ERROR_APP_CLOSED_CONNECTION` (`BEP:373`) | `close()` caller |
| handshake not completed | `BLE_ERROR_RECEIVE_TIMED_OUT` (`BEP:1441-1451`) | `Bleno.ts:413-416` |
| no common version | `BLE_ERROR_INCOMPATIBLE_PROTOCOL_VERSIONS` | `BSH.ts:106-109` |
| ack not received in 15 s | `BLE_ERROR_FRAGMENT_ACK_TIMED_OUT` (`BEP:1454-1465`; `BleConfig.h:226`) | `BSH.ts:647-663`; if nothing at all arrived since the handshake it reports a **stall** instead and suspends without disconnecting (`:651-659`) |
| invalid ack / sequence / flags / reassembly | `BLE_ERROR_INVALID_ACK`, `…_INVALID_BTP_SEQUENCE_NUMBER`, `…_INVALID_BTP_HEADER_FLAGS`, `…_REASSEMBLER_*` (`BtpEngine.cpp:169`, `:263-351`) | `BtpProtocolError` variants `BSH.ts:267-346`, all → close `:363-365` |
| indication failed | `BLE_ERROR_GATT_INDICATE_FAILED` (`BEP:684`) | `#handleFailedWrite` `BSH.ts:539-554` |
| idle 60 s | — | central role only (`BSH.ts:48-51`, `:495-501`) — not on the device |

**Verdict:** take chip's reasons as the recorded enum; matter.js gives the events but not the type.

### 2.4 BLE → IP handover

- chip, concurrent (default, `CHIPDeviceConfig.h:337`): advertising stops when PASE is established
  (`CWM:224` → `:574-581`); BLE stays for the rest of commissioning; all BLE connections are closed on
  `kCommissioningComplete` (`CWM:75-78`), on every failed attempt (`:164-166`) and when a window closes
  while still listening (`:431-438`). Operational advertising starts at AddNOC (`OCC:563-568`) and again
  when the network is up (`CWM:93-104`). So the IP side must be up **between ConnectNetwork's success
  and the end of the fail-safe**, and CommissioningComplete arrives over CASE on IP while BLE is still
  connected.
- chip, non-concurrent: ConnectNetwork over PASE is answered Success **before** anything is tried
  (`NCC:671-676`, `:229-247`), BLE is marked closing (`:239`), and the join starts from a later platform
  event (`:975-981`) once BLE is down (`platform/Linux/BLEManagerImpl.cpp:838-859`).
- matter.js: the mDNS advertiser is ensured when the first fabric is added (`SNR.ts:280-287`,
  `node/src/behavior/system/network/NetworkServer.ts:57`, `:69-71`); BLE advertiser and transport are
  deleted on `commissioned` (`SNR.ts:294-308`). Nothing stops the BLE advertisement at PASE; a closed
  PASE session restarts the commissioning advertisement
  (`protocol/src/protocol/DeviceAdvertiser.ts:152-161`).
- The commissioner side that shapes what we see: matter.js re-arms the fail-safe every 25 s while on
  BLE (`CCF.ts:308`, `:951-960`) and, before ConnectNetwork, arms it to ConnectMaxTime + 5 min whenever
  BLE is in play, "because some devices report concurrent support but behave non-concurrent in
  practice" (`CCF.ts:1005-1024`, `:311`); chip arms once more before the enable step
  (`controller/AutoCommissioner.cpp:608-616`).
- Record: time of ConnectNetwork, time the interface got its first usable IPv6 address, time
  operational advertising started, time BLE closed and why, time of the first Sigma1.

---

## 3. Wi-Fi provisioning on the device

matter.js gives no behaviour (§1.5); chip is the authority, and go-fabric's server is an *Ahead of
matter.js* implementation by the project's own rule.

**Attributes.** `LastNetworkingStatus`, `LastNetworkID`, `LastConnectErrorValue` start null/empty
(`NCC:204-206`). They are written by: a scan result (`NCC:918`, `:951`; an oversized SSID sets
UnknownError `:336`); a connect result — id of the network tried, status, and the error value only
on failure, null on success (`NCC:865-878`); a driver status change outside any command
(`NCC:283-307`; on Linux after every disconnect or association, `WPA:262-285`, `:388`, `:400`).
They are **cleared** when RemoveNetwork leaves no network (`NCC:618-629`) and when the fail-safe
ends and no network is left (`NCC:992-1013`).

**Consequence for the recorder:** after a rollback the evidence of the failed connect is gone from
the attributes. Record the connect result at `OnResult`, not by reading the attributes afterwards.

**When the device reports a connect result.**

| Mode | Response to ConnectNetwork | Where the real result is |
| --- | --- | --- |
| concurrent (default) | sent from the driver's callback with status, debug text and, on failure, `errorValue` (`NCC:663`, `:843-892`); a second command meanwhile gets IM Busy (`NCC:1144`). | in the response. |
| non-concurrent, over PASE | Success, immediately (`NCC:671-676`). | only in the three attributes, readable only if the commissioner reaches the node operationally (`NCC:874-887`). |
| non-concurrent, over CASE | from the callback (`NCC:677-680`, `:685-710`). | in the response. |

**Statuses chip's cluster and Linux driver produce.**

| Status | Produced at | Diagnosis |
| --- | --- | --- |
| IM `FAILSAFE_REQUIRED` | AddOrUpdate*, ConnectNetwork without a fail-safe for the fabric (`NCC:155-163`, `:380`, `:568`, `:644`) | `failsafe-expired` on the commissioner; on our side: command after the fail-safe ended — record the cause of §1.4. |
| IM `CONSTRAINT_ERROR` | SSID empty or too long `:382-386`; credential length not 0, 5, 8–63 or 64 hex `:411-431`; network id too long `:639-642` | controller sent malformed data → `internal`-class for the controller, not the user. |
| `BoundsExceeded` | a second, different network (`platform/Linux/NetworkCommissioningWiFiDriver.cpp:180`) | capacity; not a user fault. |
| `OutOfRange` | credential or SSID over the driver's buffer `:183-184` | as above. |
| `NetworkIdNotFound` | ConnectNetwork for an id never added `:227` | controller ordering. |
| `NetworkNotFound` | a directed scan with no result — the cluster forces it when the driver does not (`NCC:944-949`) | SSID not visible: 2.4 GHz, range, hidden SSID, typo. **This is the pre-connect signal for `network-not-found`.** |
| `UnknownError` + `errorValue` | **every** failed association on Linux (`WPA:378-379`); also a refused join call (`NetworkCommissioningWiFiDriver.cpp:249-257`, error value 0) | see below. |
| `Success` | state `completed` after an association we started (`WPA:402-414`) | — |

**chip's Linux driver never returns AuthFailure, NetworkNotFound, UnsupportedSecurity or
IpBindFailed from a connect.** The class is only in `errorValue` = wpa_supplicant's
`DisconnectReason`, an IEEE 802.11 reason code, negative when locally generated (`WPA:1216-1225`).
chip's own grouping of those codes, used for the Wi-Fi diagnostics event, is the only mapping in the
Linux tree (`WPA:351-369`):

| wpa_supplicant signal | chip's class | Diagnosis |
| --- | --- | --- |
| reason `PREV_AUTH_NOT_VALID`, `DEAUTH_LEAVING`, `IEEE_802_1X_AUTH_FAILED` | AuthenticationFailed, with the auth status code | `network-auth-failed` |
| reason `DISASSOC_DUE_TO_INACTIVITY`, `DISASSOC_AP_BUSY`, `DISASSOC_STA_HAS_LEFT`, `DISASSOC_LOW_ACK`, `BSS_TRANSITION_DISASSOC` | AssociationFailed, with the assoc status code | `network-connect-failed` (AP side) |
| assoc status `AUTH_TIMEOUT` | retried silently, no result yet (`WPA:324-348`) | record the retries; no verdict |
| any other reason | Unknown | `network-connect-failed`, carry the code |
| interface blocked (rfkill) | join refused (`WPA:859`) | host: radio disabled |
| `add_network` / `select_network` failed | join refused (`WPA:881-884`, `:898-901`) | host: wpa_supplicant |
| states `associating` → `associated` → `completed` | `WPA:297-299`, `:393-401`, `:402-417` | timeline |

A mapping to the spec's statuses exists on another platform: ESP32 maps auth-fail, 4-way-handshake
timeout, handshake timeout, MIC failure, connection-fail and 802.1X-auth-failed to `AuthFailure`, and
no-AP-found to `NetworkNotFound`, everything else to `OtherConnectionFailure`
(`platform/ESP32/NetworkCommissioningDriver.cpp:640-656`) — and sends error value 0, keeping the
reason only in its log (`:636-638`, `:657`).

**Verdicts.**

1. What a wpa_supplicant-based device should *answer* is a decision the trees do not settle: chip
   Linux says `UnknownError` + reason, chip ESP32 says a typed status + 0. For the report it does not
   matter — record both the typed class and the raw reason, the auth and the assoc status code.
2. A wrong Wi-Fi password is not one signal. With WPA2-PSK it is a 4-way-handshake timeout or a
   deauthentication with a reason of the first group; the report can say "authentication failed —
   most likely the password", not "password wrong".
3. `IpBindFailed` is produced nowhere in `src/platform/Linux` or the cluster at the pin. "Associated,
   no usable IPv6 address before the fail-safe ended" is a diagnosis only our recorder can make
   (interface address observation after `completed`) → `network-ip-failed`.
4. `UnsupportedSecurity` and `RegulatoryError`: not produced by the Linux path either; chip offers
   `key_mgmt` "SAE WPA-PSK" for every credential (`WPA:938-940`).

---

## 4. The classifier matrix

Key: **(last commissioning command received and answered Ok) × (how the fail-safe or the attempt
ended, §1.4) × (radio state)**. Radio state is one of: `ip` (attempt ran on IP), `ble-up`,
`ble-closed:<reason of §2.3>`, `wifi:<last state of §3>`.

Rows before a fail-safe exists (the end is a PASE or window event):

| Last thing seen | End | Radio | Code | Sub-signal to carry |
| --- | --- | --- | --- | --- |
| window open, nothing | window timer | ip | `controller-never-connected` | commissionable record queried: yes/no/unknown |
| window open, nothing | window timer | BLE advertised, no central connected | `controller-never-connected` | `ble-not-connected`; adapter state |
| central connected, no BTP request or no subscribe | 15 s handshake timer / link lost | ble | **new `ble-transport-failed`** | close reason; MTU |
| BTP up, no PBKDFParamRequest | link lost / unsubscribed / window timer | ble-closed | **`ble-transport-failed`** if a BTP error, else `pase-abandoned` with `no-request` | close reason |
| PBKDFParamRequest refused as malformed or wrong passcode id | we sent InvalidParam | any | `internal` (controller protocol error) | which field |
| PBKDFParamResponse sent, no Pake1 | 60 s timer / response timeout | any | `pase-abandoned` | `timer` vs `response-timeout`; acked or not |
| PBKDFParamResponse sent | peer StatusReport InvalidParam before Pake1 | any | `pase-abandoned` | `peer-cancelled` |
| Pake2 sent | **peer StatusReport InvalidParam instead of Pake3** | any | **`passcode-attempts`** | `peer-rejected-confirmation` (strong) |
| Pake3 received | `cA` mismatch | any | `passcode-attempts` | `confirmation-mismatch` (certain) |
| Pake2 sent, nothing | 60 s timer | ble-closed | `ble-transport-failed` | close reason |
| Pake2 sent, nothing | 60 s timer | ip / ble-up | `pase-abandoned` | `timer` |
| any of the above, 20th time | limit | any | `window-closed-after-failures` | the per-attempt reasons, incl. ended fail-safes (§1.3) |

Rows with a fail-safe (last command × end):

| Last command answered Ok | timer | max cumulative | ArmFailSafe(0) | PASE closed by peer | BLE closed first, then timer |
| --- | --- | --- | --- | --- | --- |
| none (PASE only, 60 s fail-safe) | **new `controller-stopped-early`**: `timer-expired` | — | `disarmed` | `session-closed` | `ble-transport-failed` |
| ArmFailSafe / SetRegulatoryConfig / reads only | `controller-stopped-early` | same | `disarmed` | `session-closed` | `ble-transport-failed` |
| AttestationRequest (and CertificateChainRequest) | `controller-stopped-after-attestation` : `timer-expired` (= lost contact) | `timer-expired` | `disarmed`; `disarmed-after-extension` if an ArmFailSafe with a new expiry came between AttestationResponse and the disarm | `session-closed` | `ble-transport-failed` |
| CSRRequest / AddTrustedRootCertificate | **new `controller-stopped-before-noc`** (controller's CA or fabric side) | same | `disarmed` | `session-closed` | `ble-transport-failed` |
| AddNOC answered with a status ≠ Ok | **new `noc-rejected`**, carry the status (TableFull, FabricConflict, InvalidNoc, MissingCsr, InvalidAdminSubject, …) — our answer, not an inference | | | | |
| AddNOC Ok, no network step, no Sigma1 | `controller-never-operational` | same | `disarmed` → `controller-stopped-early`-class, not "never operational" | `session-closed` | on BLE: see next rows |
| AddOrUpdateWiFiNetwork / AddOrUpdateThreadNetwork Ok, no ConnectNetwork | **new `network-provisioning-abandoned`** | same | `disarmed` | `session-closed` | `ble-transport-failed` |
| ConnectNetwork, join failed | **new device-side `network-*`** — the same five codes as the controller table, from §3's class | | | | |
| ConnectNetwork, join succeeded, no usable address | `network-ip-failed` | | | | |
| ConnectNetwork Ok, address up, no Sigma1 | `controller-never-operational` | same | — | — | expected: BLE closes after the handover |
| Sigma1 received, CASE failed with NoSharedRoot | `internal` — unless the fail-safe had already ended (then the row of that end) | | | | |
| Sigma1 received, CASE failed otherwise | `internal` | | | | |
| CASE on the new fabric, no CommissioningComplete | `commissioning-complete-missing` | same | `disarmed` (deliberate) | — | — |
| CommissioningComplete answered InvalidAuthentication / NoFailSafe / a TC code | `commissioning-complete-missing` with sub-case `refused`, carry the error code | | | | |

RevokeCommissioning, node shutdown and a restart are ends of their own in every row: `cancelled`
(responsibility none), with the cause — never one of the controller codes.

**Ecosystem-typical flows.** The trees name ecosystems in exactly three places relevant here, none
of which distinguishes a commissioning *flow*: the ATT-MTU tolerance attributed to Apple (§2.2); "a
popular commissioner is passing a null SSID" in ScanNetworks on Thread, unnamed (`NCC:351-354`); and
"some devices report concurrent support but behave non-concurrent" (`CCF.ts:1007-1008`, about
devices). **How Apple Home, Google Home or Alexa order their commands, how long they arm the
fail-safe, whether they disarm on a user "cancel", or what they do after a failed attestation is not
in the trees.** The only readable commissioner behaviours are matter.js's and chip's (earlier note
§2.2 points 1–4; §2.4 here). The report must present `disarmed-after-extension` as "the pattern
chip's commissioner shows when it asks the user", not as "the ecosystem rejected attestation", and
identify the ecosystem only from AddNOC's AdminVendorID — which exists only in rows from AddNOC on.
For every earlier row the ecosystem is unknown to the device, and the report should say so.

---

## 5. Secrets on the device side, beyond the earlier §3

1. **The node's own onboarding data in its start-up log.** matter.js logs passcode, manual code, the
   rendered QR code and a URL containing the QR payload at notice level when it enters commissionable
   mode (`node/src/behavior/system/commissioning/CommissioningServer.ts:338-355`); chip logs the
   manual code and the QR string (`setup_payload/OnboardingCodesUtil.cpp:69`, `:83`) and the setup PIN
   (`include/platform/internal/GenericConfigurationManagerImpl.ipp:797`). A device-side attempt
   capture that starts at "window opened" sits right on such a line. The capture must never include
   the host's or our own onboarding log record; the redaction test of §D.3 needs a device-side case.
2. **The node's PASE verifier material**: `w0` and `L` held by the PASE server (`PS.ts:51-65`, `:69-70`),
   chip's serialized verifier and salt from the commissionable data provider (`CWM:292-310`). Never.
3. **OpenCommissioningWindow** request: `PAKEPasscodeVerifier`, `Salt`, `Iterations`, `Discriminator`
   (`AdministratorCommissioningServer.ts:70-104`; chip keeps verifier and salt in the window manager,
   `CWM:384-394`, and zeroes them on close `:139-140`). Verifier never; salt and iterations are sent in
   the clear in PBKDFParamResponse later but are still not report material; the discriminator of an
   enhanced window is an identifier (public version: hashed). The report may keep: timeout, opener
   fabric index, opener vendor id.
4. **AddOrUpdateWiFiNetwork `Credentials`**: on the device it is not only in the invoke payload — it
   is copied into the driver's staging network (`NetworkCommissioningWiFiDriver.cpp:186-187`), persisted
   on commit (`:161`) and passed to wpa_supplicant as `psk` (`WPA:938-939`). So the Wi-Fi driver seam
   (`wifi/wpasupplicant`) is a second leak path beside the IM layer: no log record, error string or
   D-Bus trace from it may carry the arguments of the add-network call. matter.js's example server
   prints the credentials in hex (`examples/device-onoff-advanced/src/cluster/DummyWifiNetworkCommissioningServer.ts:61-63`)
   — a pattern not to copy. The credential **length** is safe and useful (0 = open, 64 = raw PSK).
5. **SSID in device logs.** chip logs it in clear (`NCC:705-706`,
   `NetworkCommissioningWiFiDriver.cpp:241-242`) and the Thread network id in hex (`NCC:690-696`). SSID
   and network id are attributes of ours only as typed attributes, hashed in the public version (§D.3
   already says so for the controller; it holds for every driver log line too).
6. **AddOrUpdateThreadNetwork `OperationalDataset`**: handed whole to the driver (`NCC:574-575`). The
   earlier allow-list (channel, active timestamp) applies unchanged on the device.
7. **Per-device credentials (PDC)**: the client identity key pair is generated on the device and
   serialized to storage (`NetworkCommissioningWiFiDriver.cpp:140-150`); `QueryIdentity`'s
   `possessionNonce` and signature (`NCC:733-812`). Out, should the path ever be served.
8. **The operational key pair and the NOCSR.** The CSR and its nonce are public; the pending
   operational private key (`OCC:355-378`) never leaves the keystore and must not appear in any error.
9. **AddNOC on the receiving side**: `IPKValue` (`OCS.ts:212`, `FC.ts:233`, `:257`). Keep from the
   request only `AdminVendorID`, the lengths, and whether an ICAC was present; `CaseAdminSubject` is a
   node id or CAT → identifier, hashed in the public version.
10. **Attestation on the device**: the DAC private key signs with the attestation challenge
    (`OCS.ts:114`); neither may appear. The certification declaration and the DAC/PAI are public but
    identify the unit (earlier §3 item 9).
11. **CASE resumption, with lines now.** matter.js logs the peer's resumption id and resume MIC on a
    failed resumption (`CS.ts:137-145`) — both are linkable identifiers; the record's shared secret
    (`CS.ts:155`) never. This closes the "not read for line numbers" gap of the earlier §3 item 8.
12. **BLE pairing data.** Matter over BLE uses no BLE-level pairing or bonding in either tree: the
    GATT service is three plain characteristics (`ble/BleConsts.ts:28-30`), so there is no LTK/IRK to
    protect. What exists: the **central's address** (`Bleno.ts:189-191`, logged at debug) → public
    version: hashed, and it may be a resolvable private address anyway; our adapter address (earlier
    §3 item 14); the **C3 additional data** = rotating device identifier (`Bleno.ts:101-105` logs it in
    hex) → a tracking identifier, public version: dropped, as TXT `RI`; and **raw C1/C2 payloads** —
    matter.js logs every C1 write in hex at debug (`Bleno.ts:49`, `:267`), which over BLE includes
    PASE messages and the encrypted IM traffic. The BLE record is header-level only (BTP flags, ack,
    sequence, length), never the segment payload.
13. **TC acknowledgements** (`TCUserResponse`, `TCVersion`, `GCC:629`): not secret, user-consent data —
    full version only.
14. **RSSI** of the central (`Bleno.ts:215-217`) and of scanned networks: not secret, useful for
    "range" diagnoses; scan results stay under the earlier §3 item 11.

---

## 6. Verdicts and corrections

| Item | Verdict |
| --- | --- |
| Observation points (§1) | All named points are observable in at least one stack. **Not kept by either:** the reason a window closed, the cause of a fail-safe's end, the link between a CASE session or subscription and the attempt, and which service a DNS-SD query was for. |
| Fail-safe cause "dropped" | **Confirmed**, and the concept's three causes are incomplete: add maximum-cumulative timer, RevokeCommissioning, shutdown, restart. Hook at the entries of §1.4's table. A BLE link loss is not a cause in either tree. |
| `controller-never-connected` | Keep. Split by transport; on BLE "no central connected" is a sub-signal, "connected but BTP failed" is a different code. The DNS-SD query observation is a hint only. |
| `passcode-attempts` | **Signal wrong as written.** Primary signal: StatusReport InvalidParam from the peer after our Pake2 (conformant commissioners never send Pake3 with a wrong passcode). Pake3 `cA` mismatch stays as the certain, rare case. This also corrects the earlier note §2.2 row. |
| `pase-abandoned` | Keep; "InvalidParam vom Peer" must be restricted to **before Pake2 was sent** (after it, it is the row above). Carry `timer` / `response-timeout` / `peer-cancelled`. Note the 60 s timer starts at different points in the two stacks (§1.3) — ours should follow matter.js (at the request), recorded as such. |
| `window-closed-after-failures` | Keep; the count includes fail-safes that ended without commissioning, in both stacks. |
| `controller-stopped-after-attestation` | Keep with its sub-signals; restrict to "AttestationRequest answered, no CSRRequest". Wording: chip-commissioner pattern, not ecosystem fact. `timer-expired` on BLE with a prior BTP close → `ble-transport-failed`. |
| `controller-never-operational` | Keep; split the radio case: after ConnectNetwork the first question is whether **we** joined and got an address (`network-*`), only then whether the controller came. A disarm after AddNOC is a deliberate stop, not "never operational". |
| `commissioning-complete-missing` | Keep; the refused sub-case carries the error code (InvalidAuthentication, NoFailSafe, and with TC the three TC codes). |
| Missing codes | `ble-transport-failed`; device-side `network-auth-failed` / `network-not-found` / `network-unsupported` / `network-ip-failed` / `network-connect-failed`; `network-provisioning-abandoned`; `noc-rejected`; `controller-stopped-early`; `controller-stopped-before-noc`; `cancelled` for revoke, shutdown and restart. |
| BLE (§2) | "CM" is not a BLE advertisement field. Take chip's typed close reasons; matter.js has none. The handover has two shapes (concurrent / non-concurrent) and the report must say which one the node runs. |
| Wi-Fi (§3) | matter.js: no behaviour. chip Linux collapses every failed association to `UnknownError` + 802.11 reason; typed statuses exist only on other platforms. Record class **and** raw codes; `network-ip-failed` is ours to observe. Attributes are cleared on rollback — record at the callback. |
| Ecosystem flows | **Not in the trees**, beyond the three remarks cited in §4. |
| Secrets (§5) | Add items 1–14; the three that would actually leak on the device side are the onboarding log line, the Wi-Fi driver seam, and raw BLE characteristic payloads. |
