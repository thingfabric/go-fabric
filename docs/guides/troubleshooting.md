# Troubleshooting

When something fails — a pairing, a device an ecosystem shows as "No
response", an update that does not finish — the module has usually
already recorded why. This page starts from the symptom and leads to the
diagnosis code a [diagnostic report](diagnostic-reports.md) carries, what
that code means, who acts on it and the steps to try, in order.

The part below the symptom index is generated from the code catalogue of
package [`diagreport`](../../diagreport/code.go) (`Codes`, `Describe`) and
held to it by `TestTroubleshootingDocument`
([`diagreport/troubleshooting_doc_test.go`](../../diagreport/troubleshooting_doc_test.go)):
a code added without its section fails the test. A user interface
translates by the code and the step ids; the texts here are the English
defaults the module ships.

## Get a diagnostic report first

Every failed operation leaves one report, on the side that ran it; the
[diagnostic reports guide](diagnostic-reports.md) describes each kind
and what it records.

- **Controller.** An error from `Controller.Pair` carries the report's id
  (`diagreport.ReportID(err)`); `Controller.DiagnosticReport(id)` returns
  the report, `Controller.DiagnosticReports(kind)` lists the kept ones and
  `Controller.OnDiagnosticReport` announces each new one.
- **Node.** `Node.DiagnosticReports`, `Node.DiagnosticReport` and
  `Node.OnDiagnosticReport` have the controller's shape.
- **Startup.** `Node.DiagnoseStartup(ctx)` and
  `Controller.DiagnoseStartup(ctx)` run the startup checks on demand.

`r.Diagnosis.Code` is the code to look up below. For an issue, attach the
public variant (`r.Markdown(diagreport.Public)` or
`r.JSON(diagreport.Public)`): it replaces every identifier that points at
a home or a person ([Two variants](diagnostic-reports.md#two-variants)).

## Symptom index

| Symptom | Report kind | Codes to look at first |
| --- | --- | --- |
| Pairing from this controller fails | [`pairing`](#kind-pairing) | [`device-not-found`](#device-not-found), [`pase-no-response`](#pase-no-response), [`passcode-mismatch`](#passcode-mismatch), [`attestation-untrusted`](#attestation-untrusted), [`network-auth-failed`](#network-auth-failed), [`operational-not-discovered`](#operational-not-discovered), [`thread-isolated-partition`](#thread-isolated-partition) |
| An ecosystem cannot pair this device | [`pairing`](#kind-pairing) | [`controller-never-connected`](#controller-never-connected), [`pase-abandoned`](#pase-abandoned), [`passcode-attempts`](#passcode-attempts), [`controller-stopped-after-attestation`](#controller-stopped-after-attestation), [`controller-never-operational`](#controller-never-operational) |
| An ecosystem shows this device as "No response" | [`reachability`](#kind-reachability) | [`fabric-removed`](#fabric-removed), [`controller-silent`](#controller-silent), [`handshake-not-completing`](#handshake-not-completing), [`mdns-announce-missing`](#mdns-announce-missing) |
| This controller cannot reach a paired device | [`reachability`](#kind-reachability) | [`peer-not-advertising`](#peer-not-advertising), [`peer-no-response`](#peer-no-response), [`peer-left-fabric`](#peer-left-fabric), [`icd-asleep`](#icd-asleep), [`ipv6-route-missing`](#ipv6-route-missing) |
| Bridged devices are missing or stale in an ecosystem | [`composition`](#kind-composition) | [`composition-not-delivered`](#composition-not-delivered), [`composition-delivered-unused`](#composition-delivered-unused), [`stale-endpoint-use`](#stale-endpoint-use), [`stale-name`](#stale-name) |
| A command or write does nothing or is refused | [`command`](#kind-command) | [`acl-denied`](#acl-denied), [`timed-required`](#timed-required), [`host-refused`](#host-refused), [`host-slow`](#host-slow), [`accepted-not-applied`](#accepted-not-applied) |
| A software update does not start or is stuck | [`ota`](#kind-ota) | [`ota-no-image`](#ota-no-image), [`ota-consent-missing`](#ota-consent-missing), [`ota-device-not-querying`](#ota-device-not-querying), [`ota-download-stalled`](#ota-download-stalled), [`ota-peer-stuck-downloading`](#ota-peer-stuck-downloading) |
| A camera stream does not start or drops | [`camera`](#kind-camera) | [`camera-privacy-mode`](#camera-privacy-mode), [`camera-stream-in-use`](#camera-stream-in-use), [`camera-ice-failed`](#camera-ice-failed), [`camera-no-media`](#camera-no-media), [`camera-session-dropped`](#camera-session-dropped) |
| The node or controller does not start, or starts degraded | [`startup`](#kind-startup) | [`store-locked`](#store-locked), [`port-in-use`](#port-in-use), [`host-no-ipv6`](#host-no-ipv6), [`host-no-multicast-interface`](#host-no-multicast-interface), [`mdns-name-conflict`](#mdns-name-conflict), [`start-incomplete`](#start-incomplete) |

A report whose code is [`internal`](#internal) failed for a reason the
module does not classify: it belongs in an issue, with the public variant
attached.

## A stale Thread dataset

A Thread network can move: its border routers change channel and raise
the active timestamp, keeping the network name and the Extended PAN ID.
A dataset taken before the move still names the network, and a device
given it joins nothing and forms a partition of its own. The pairing
report reads that in two places:

- **The scan (step 16.3).** Beside matter.js's comparison by network name
  (`scan_matched`), the commissioner compares the scan results with the
  dataset by Extended PAN ID and channel and records the comparison in
  the step's data: `dataset_channel`, `scan_ext_pan_id_matched` and
  `scan_channels` (the channels the dataset's Extended PAN ID was found
  on). The dataset's network found on another channel is a hint such as
  `network found on channel 25, dataset says 11`; a network of the
  dataset's name with another Extended PAN ID is one too. The hint is
  logged (`matter.controller.commissioning.thread_scan`), named in a
  network step's failure and in the diagnosis's evidence; it never fails
  the step.
- **The reconnect (step 18.1).** The reconnect probe's last reading is
  step data (`reconnect`: `thread_role`, `thread_channel`, `connected`,
  `routable_addresses`, `mesh_local_addresses`) beside its sentence
  (`reconnect_probe`). A device that reads as Thread `Leader` with its
  interfaces read and no routable address is diagnosed
  [`thread-isolated-partition`](#thread-isolated-partition) instead of
  [`operational-not-discovered`](#operational-not-discovered) or
  [`operational-no-response`](#operational-no-response), stated as likely:
  a Thread network without a border router that advertises an
  off-mesh-routable prefix reads the same.

*Source: `controller/commissioner/network.go` (`threadScanHint`,
`datasetScan`), `controller/commissioner/reconnect_probe.go`
(`deviceNetworkReport.state`), `diagreport/classify.go`
(`classifyOperational`, `isolatedPartition`, `scanDatasetNote`).*

## Ecosystem notes

What a controller decides internally is not visible from the device; a
report says so where it matters (the device-side pairing codes whose
responsibility is `open`, for instance). What is known about how Apple
Home, Google Home, Alexa and other ecosystems behave towards a Matter
device — with its confidence and its source — is collected in
[Matter ecosystem observations](../matter-ecosystem-observations.md).
Read it before concluding that a code points at this module.

## How to read a code's section

- **Reported in** names each report kind whose code list holds the code,
  and whether it is a *diagnosis* (the report's verdict) or a *finding*
  (a probe result that stands beside the verdict). For reachability it
  names the role whose classifier returns it.
- **Responsibility** is who acts first, and who shares it: `user`,
  `environment` (the network or the host), `device`, `vendor`, `module`
  (this software: open an issue), `host` (the application that embeds
  this module), `open` (the signal does not say) or `none`.
- **Steps** are the guided steps in the order to try them; the id in
  parentheses is the stable key a user interface translates by.

<!-- BEGIN GENERATED by diagreport TestTroubleshootingDocument; do not edit -->

169 codes in 7 report kinds.

## Kind `pairing` {#kind-pairing}

`KindPairing`, 40 codes: [`device-not-found`](#device-not-found), [`pase-refused`](#pase-refused), [`pase-no-response`](#pase-no-response), [`window-closed`](#window-closed), [`passcode-mismatch`](#passcode-mismatch), [`device-busy`](#device-busy), [`attestation-test-device`](#attestation-test-device), [`attestation-untrusted`](#attestation-untrusted), [`attestation-revoked`](#attestation-revoked), [`attestation-invalid`](#attestation-invalid), [`attestation-unverifiable`](#attestation-unverifiable), [`network-auth-failed`](#network-auth-failed), [`network-not-found`](#network-not-found), [`network-unsupported`](#network-unsupported), [`network-ip-failed`](#network-ip-failed), [`network-connect-failed`](#network-connect-failed), [`operational-not-discovered`](#operational-not-discovered), [`operational-no-response`](#operational-no-response), [`thread-isolated-partition`](#thread-isolated-partition), [`failsafe-expired`](#failsafe-expired), [`commissioning-timeout`](#commissioning-timeout), [`fabric-table-full`](#fabric-table-full), [`already-on-this-fabric`](#already-on-this-fabric), [`terms-required`](#terms-required), [`host-no-ipv6`](#host-no-ipv6), [`host-no-ble`](#host-no-ble), [`cancelled`](#cancelled), [`internal`](#internal), [`controller-never-connected`](#controller-never-connected), [`ble-transport-failed`](#ble-transport-failed), [`pase-abandoned`](#pase-abandoned), [`passcode-attempts`](#passcode-attempts), [`window-closed-after-failures`](#window-closed-after-failures), [`controller-stopped-early`](#controller-stopped-early), [`controller-stopped-after-attestation`](#controller-stopped-after-attestation), [`controller-stopped-before-noc`](#controller-stopped-before-noc), [`noc-rejected`](#noc-rejected), [`controller-never-operational`](#controller-never-operational), [`network-provisioning-abandoned`](#network-provisioning-abandoned), [`commissioning-complete-missing`](#commissioning-complete-missing).

### `device-not-found` {#device-not-found}

No device answered the search for this code.

- Constant: `CodeDeviceNotFound` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`, shared with `user`
- Steps, in the order to try them:
    1. Put the device into pairing mode (see its manual), or factory-reset it if it was paired before. (`commissioning-mode`)
    2. Keep the device and this host on the same network segment (no guest network, no separating VLAN). (`same-network`)
    3. Make sure IPv6 and multicast (mDNS) pass between the host and the device; some routers and access points filter them. (`ipv6-multicast`)
    4. Bring the device within Bluetooth range of the host's adapter. (`ble-range`)

### `pase-refused` {#pase-refused}

The device refused to start pairing: its pairing window is closed, or another attempt just failed.

- Constant: `CodePASERefused` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Open the device's pairing window again, then retry. (`reopen-window`)
    2. Make sure no other app or controller is pairing the device at the same time. (`other-attempt`)

### `pase-no-response` {#pase-no-response}

The device was found but did not answer the pairing request.

- Constant: `CodePASENoResponse` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`, shared with `user`
- Steps, in the order to try them:
    1. Check that the pairing window is open: on the device, or in the app of the ecosystem it is already paired with ("share device" / "pairing mode"). (`window-open`)
    2. Make sure no other app or controller is pairing the device at the same time. (`other-attempt`)
    3. Check that the device is reachable from this host (same network, IPv6). (`reachability`)

### `window-closed` {#window-closed}

The device is not in pairing mode.

- Constant: `CodeWindowClosed` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Check that the pairing window is open: on the device, or in the app of the ecosystem it is already paired with ("share device" / "pairing mode"). (`window-open`)

### `passcode-mismatch` {#passcode-mismatch}

The device refused the setup code: it is another device's, or was mistyped.

- Constant: `CodePasscodeMismatch` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Scan or type the setup code again; check that it is the code of this device. (`rescan-code`)
    2. Make sure no other device is in pairing mode nearby: the attempt may have reached a different one. (`right-device`)

### `device-busy` {#device-busy}

The device is busy with another administrator.

- Constant: `CodeDeviceBusy` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`, shared with `device`
- Steps, in the order to try them:
    1. Another ecosystem is configuring the device: finish or cancel that, wait a minute, then retry. (`close-other-admin`)

### `attestation-test-device` {#attestation-test-device}

The device is a development or test device, which is not accepted by default.

- Constant: `CodeAttestationTestDevice` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. This is a development or test device: allow uncertified devices in the settings to pair it. (`allow-uncertified`)

### `attestation-untrusted` {#attestation-untrusted}

The device's certificates are not trusted by this controller.

- Constant: `CodeAttestationUntrusted` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`, shared with `vendor`
- Steps, in the order to try them:
    1. The device's attestation root is not trusted: check the trust store / DCL settings, or ask the manufacturer. (`trust-store`)

### `attestation-revoked` {#attestation-revoked}

The device's certificate has been revoked.

- Constant: `CodeAttestationRevoked` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `device`, shared with `vendor`
- Steps, in the order to try them:
    1. Contact the device's manufacturer: its certificates are not acceptable. Do not bypass this check. (`manufacturer`)

### `attestation-invalid` {#attestation-invalid}

The device's attestation is invalid.

- Constant: `CodeAttestationInvalid` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `device`
- Steps, in the order to try them:
    1. The device's attestation does not verify; it may be faulty or counterfeit. Do not bypass this check. (`counterfeit`)
    2. Contact the device's manufacturer: its certificates are not acceptable. Do not bypass this check. (`manufacturer`)

### `attestation-unverifiable` {#attestation-unverifiable}

The device's attestation could not be verified right now.

- Constant: `CodeAttestationUnverifiable` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check the host's internet connection: the attestation check needs the Distributed Compliance Ledger. (`internet`)
    2. Check the host's date and time. (`host-clock`)

### `network-auth-failed` {#network-auth-failed}

The device could not authenticate to the network.

- Constant: `CodeNetworkAuthFailed` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Check the Wi-Fi password (or the Thread dataset). (`wifi-password`)

### `network-not-found` {#network-not-found}

The device did not find the network.

- Constant: `CodeNetworkNotFound` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`, shared with `environment`
- Steps, in the order to try them:
    1. Check the network name; most devices join 2.4 GHz networks only. (`wifi-ssid`)
    2. Move the device closer to the access point or border router. (`wifi-range`)

### `network-unsupported` {#network-unsupported}

The device does not support the network's security or regulatory settings.

- Constant: `CodeNetworkUnsupported` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Use a security mode the device supports (WPA2-Personal is the common one) and check the regulatory country setting. (`security-mode`)

### `network-ip-failed` {#network-ip-failed}

The device joined the network but got no IP address.

- Constant: `CodeNetworkIPFailed` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check that the network hands out addresses (DHCP / IPv6 SLAAC). (`dhcp`)

### `network-connect-failed` {#network-connect-failed}

The device could not connect to the network.

- Constant: `CodeNetworkConnectFailed` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Restart the device and the access point, then retry. (`restart-device-ap`)
    2. Move the device closer to the access point or border router. (`wifi-range`)

### `operational-not-discovered` {#operational-not-discovered}

After joining the network the device could not be found on it.

- Constant: `CodeOperationalNotDiscovered` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check that mDNS passes between the device's network and the host; for Thread, check the border router. (`mdns`)
    2. Keep the device and this host on the same network segment (no guest network, no separating VLAN). (`same-network`)

### `operational-no-response` {#operational-no-response}

The device was found on its network but did not answer the secure connection.

- Constant: `CodeOperationalNoResponse` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check IPv6 routing between the host and the device's network (for Thread: the border router's route). (`ipv6-routing`)

### `thread-isolated-partition` {#thread-isolated-partition}

The device joined no border router's Thread network: it leads a partition of its own, likely from a stale dataset.

- Constant: `CodeThreadIsolatedPartition` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`, shared with `user`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. The Thread dataset handed to the device does not match the border routers' active dataset (channel, active timestamp, network key): the device formed a network of its own. (`thread-dataset`)
    2. Compare the dataset this controller holds with the border router's active dataset, take the border router's current one, then pair again. (`compare-dataset`)

### `failsafe-expired` {#failsafe-expired}

The device gave up the pairing (its fail-safe expired) before it was finished.

- Constant: `CodeFailsafeExpired` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `device`, shared with `environment`
- Steps, in the order to try them:
    1. Restart the device, keep it close, and pair again. (`restart-device`)

### `commissioning-timeout` {#commissioning-timeout}

The pairing did not finish in time.

- Constant: `CodeCommissioningTimeout` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Retry the pairing; restart the device first if it is still in a half-finished state. (`retry`)

### `fabric-table-full` {#fabric-table-full}

The device cannot join another ecosystem.

- Constant: `CodeFabricTableFull` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. The device is paired with as many ecosystems as it supports: remove it from one of them, then retry. (`remove-fabric`)

### `already-on-this-fabric` {#already-on-this-fabric}

The device is already paired with this controller.

- Constant: `CodeAlreadyOnThisFabric` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. The device is already paired with this controller; nothing to do. (`already-paired`)

### `terms-required` {#terms-required}

The device requires its terms and conditions to be accepted.

- Constant: `CodeTermsRequired` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Read and accept the device's terms and conditions, then pair again. (`accept-terms`)

### `host-no-ipv6` {#host-no-ipv6}

This host has no network interface with IPv6 and multicast.

- Constant: `CodeHostNoIPv6` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis); [`reachability`](#kind-reachability) (diagnosis, device side and controller); [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Enable IPv6 on a network interface of this host that reaches the device. (`host-ipv6`)

### `host-no-ble` {#host-no-ble}

This code pairs over Bluetooth, and the host has no Bluetooth adapter configured.

- Constant: `CodeHostNoBLE` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. This code pairs over Bluetooth only: configure a Bluetooth adapter for the host. (`host-ble`)

### `cancelled` {#cancelled}

The pairing was cancelled.

- Constant: `CodeCancelled` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `none`
- Steps: none

### `internal` {#internal}

The pairing failed for a reason this software does not classify.

- Constant: `CodeInternal` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `module`
- Steps, in the order to try them:
    1. Download the report and open an issue with it. (`report-issue`)

### `controller-never-connected` {#controller-never-connected}

No controller connected while the pairing window was open.

- Constant: `CodeControllerNeverConnected` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`, shared with `environment`
- Steps, in the order to try them:
    1. Start the pairing in the ecosystem's app ("add device") while the pairing window is open, and scan this device's code. (`start-pairing`)
    2. Make sure the phone or hub is on the same network as this device, with IPv6 and mDNS passing. (`controller-network`)
    3. Keep the phone or hub that pairs within Bluetooth range of this device, and retry. (`controller-range`)

### `ble-transport-failed` {#ble-transport-failed}

The Bluetooth connection to the controller failed during pairing.

- Constant: `CodeBLETransportFailed` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Keep the phone or hub that pairs within Bluetooth range of this device, and retry. (`controller-range`)
    2. Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point. (`retry-pairing`)

### `pase-abandoned` {#pase-abandoned}

A controller started pairing and stopped before the setup code was checked.

- Constant: `CodePASEAbandoned` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point. (`retry-pairing`)
    2. Make sure the phone or hub is on the same network as this device, with IPv6 and mDNS passing. (`controller-network`)

### `passcode-attempts` {#passcode-attempts}

The controller's setup code did not match this device.

- Constant: `CodePasscodeAttempts` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Check that the code the app scanned or typed is this device's setup code. (`check-code`)

### `window-closed-after-failures` {#window-closed-after-failures}

The pairing window closed after too many failed attempts.

- Constant: `CodeWindowClosedAfterFailures` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Check that the code the app scanned or typed is this device's setup code. (`check-code`)
    2. Open the pairing window again, then retry. (`reopen-own-window`)

### `controller-stopped-early` {#controller-stopped-early}

The controller stopped pairing before it checked the device's attestation.

- Constant: `CodeControllerStoppedEarly` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Check the ecosystem app's message or log: the controller stopped, and the device cannot see why. (`controller-log`)
    2. Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point. (`retry-pairing`)

### `controller-stopped-after-attestation` {#controller-stopped-after-attestation}

The controller stopped after reading the device's attestation. A controller that does not accept a device's certificates stops here; chip's commissioner, when it has an attestation delegate, asks the user first (CHIPDeviceController.cpp:1652-1657, :1814-1829). The device cannot see the controller's reason.

- Constant: `CodeControllerStoppedAfterAttestation` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Check the ecosystem app's message or log: the controller stopped, and the device cannot see why. (`controller-log`)

### `controller-stopped-before-noc` {#controller-stopped-before-noc}

The controller stopped before it sent the device its operational certificate.

- Constant: `CodeControllerStoppedBeforeNOC` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller stopped before issuing the device its certificate: check the ecosystem's account and hub, then retry. (`ecosystem-ca`)
    2. Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point. (`retry-pairing`)

### `noc-rejected` {#noc-rejected}

The device refused the operational certificate the controller sent.

- Constant: `CodeNOCRejected` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `device`, shared with `user`
- Steps, in the order to try them:
    1. The device refused the certificate the controller sent; the status says why (a full fabric table: remove the device from an ecosystem first). (`noc-status`)

### `controller-never-operational` {#controller-never-operational}

The device was given its certificate, but the controller never connected to it on its operational network.

- Constant: `CodeControllerNeverOperational` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check that the controller reaches the device on its operational network (same network, IPv6 routing, mDNS). (`operational-reach`)
    2. Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point. (`retry-pairing`)

### `network-provisioning-abandoned` {#network-provisioning-abandoned}

The controller stored the network but never asked the device to join it.

- Constant: `CodeNetworkProvisioningAbandoned` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller stored the network but did not ask the device to join it: check the network settings in the ecosystem's app, then retry. (`network-credentials`)

### `commissioning-complete-missing` {#commissioning-complete-missing}

The controller connected to the device operationally but did not complete the pairing.

- Constant: `CodeCommissioningCompleteMissing` ([`diagreport/code.go`](../../diagreport/code.go))
- Reported in: [`pairing`](#kind-pairing) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller reached the device operationally but did not finish: retry the pairing; if it repeats, report it with the ecosystem's log. (`complete-missing`)

## Kind `reachability` {#kind-reachability}

`KindReachability`, 34 codes: [`fabric-removed`](#fabric-removed), [`fabric-rolled-back`](#fabric-rolled-back), [`fabric-noc-updated`](#fabric-noc-updated), [`sigma1-unknown-fabric`](#sigma1-unknown-fabric), [`case-rejected-by-us`](#case-rejected-by-us), [`controller-silent`](#controller-silent), [`controller-resolving-not-connecting`](#controller-resolving-not-connecting), [`handshake-not-completing`](#handshake-not-completing), [`controller-session-churn`](#controller-session-churn), [`session-evicted`](#session-evicted), [`node-restarted`](#node-restarted), [`subscription-refused-by-peer`](#subscription-refused-by-peer), [`mdns-announce-missing`](#mdns-announce-missing), [`mdns-send-failed`](#mdns-send-failed), [`peer-left-fabric`](#peer-left-fabric), [`peer-not-on-fabric`](#peer-not-on-fabric), [`peer-closed-session`](#peer-closed-session), [`peer-not-advertising`](#peer-not-advertising), [`peer-no-response`](#peer-no-response), [`peer-address-changed`](#peer-address-changed), [`peer-restarted`](#peer-restarted), [`session-lost`](#session-lost), [`case-rejected-by-peer`](#case-rejected-by-peer), [`peer-busy`](#peer-busy), [`ipv6-route-missing`](#ipv6-route-missing), [`icd-asleep`](#icd-asleep), [`icd-checkin-missed`](#icd-checkin-missed), [`icd-not-registered`](#icd-not-registered), [`retry-pending`](#retry-pending), [`host-no-ipv6`](#host-no-ipv6), [`mdns-self-unresolvable`](#mdns-self-unresolvable), [`ipv6-link-local-only`](#ipv6-link-local-only), [`clock-implausible`](#clock-implausible), [`mdns-queries-not-observable`](#mdns-queries-not-observable).

### `fabric-removed` {#fabric-removed}

The fabric was removed from this device by a RemoveFabric command.

- Constant: `CodeFabricRemoved` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Pair the device again with the ecosystem whose fabric was removed, if the removal was not intended; the report names who removed it. (`pair-again-ecosystem`)

### `fabric-rolled-back` {#fabric-rolled-back}

The fabric was added during a pairing and rolled back when the fail-safe expired: the pairing never finished.

- Constant: `CodeFabricRolledBack` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The pairing did not finish: see the pairing report of that attempt. (`see-pairing-report`)

### `fabric-noc-updated` {#fabric-noc-updated}

The fabric's certificate was updated (UpdateNOC), which closes its sessions on purpose.

- Constant: `CodeFabricNOCUpdated` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do: the controller reconnects on its own. (`none`)

### `sigma1-unknown-fabric` {#sigma1-unknown-fabric}

A controller tried to connect for a fabric this device does not hold.

- Constant: `CodeSigma1UnknownFabric` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `open`
- Steps, in the order to try them:
    1. If an ecosystem lost this device (a reset of its hub or app), pair the device again there. (`pair-again-lost`)

### `case-rejected-by-us` {#case-rejected-by-us}

This device rejected a controller's secure connection; its own error names the reason.

- Constant: `CodeCASERejectedByUs` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Act on the reason this device gave for the rejection (certificate chain, signature, resumption); this device does not reject a certificate for its validity period, so its clock is not the cause. (`reject-reason`)

### `controller-silent` {#controller-silent}

The controller stopped acknowledging this device's reports and has not tried to connect since.

- Constant: `CodeControllerSilent` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `environment`, shared with `open`
- Steps, in the order to try them:
    1. Restart the ecosystem's hub or controller, or wait: a controller may wait an hour or more (up to about 90 minutes) before it tries again. (`restart-hub`)
    2. Check that the hub and this device are on one network, with IPv6 and multicast passing. (`one-network`)

### `controller-resolving-not-connecting` {#controller-resolving-not-connecting}

Likely: a controller looks this device up by name but its connection never arrives — unicast to the advertised address fails.

- Constant: `CodeControllerResolvingNotConnecting` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `environment`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Check the addresses this device advertises: the controller must be able to route to one of them. (`advertised-addresses`)
    2. Check that no firewall blocks the Matter UDP port (5540 by default; the report's addresses show the one in use) in either direction. (`firewall-udp`)
    3. Check IPv6 routing between the host and the device's network (for Thread: the border router's route). (`ipv6-routing`)

### `handshake-not-completing` {#handshake-not-completing}

A controller starts the secure connection repeatedly, but this device's answers do not reach it.

- Constant: `CodeHandshakeNotCompleting` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. This device's answers do not reach the controller: check the return path (asymmetric routing, the source address, a firewall on the way back). (`return-path`)
    2. Check that no firewall blocks the Matter UDP port (5540 by default; the report's addresses show the one in use) in either direction. (`firewall-udp`)

### `controller-session-churn` {#controller-session-churn}

A controller opens new sessions in a loop, evicting its own older ones.

- Constant: `CodeControllerSessionChurn` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `open`
- Steps, in the order to try them:
    1. A controller opens sessions in a loop: restart it; if it repeats, report it to the ecosystem. (`controller-loop`)

### `session-evicted` {#session-evicted}

This device closed a controller's least recently used session to stay within a session limit (per peer, or the full session table).

- Constant: `CodeSessionEvicted` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do: the controller reconnects on its own. (`none`)

### `node-restarted` {#node-restarted}

This device restarted and the controller has not reconnected since.

- Constant: `CodeNodeRestarted` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `none`, shared with `environment`
- Steps, in the order to try them:
    1. Wait for the controller's next attempt, or restart the hub; this device announced itself again after its restart. (`restarted-wait`)

### `subscription-refused-by-peer` {#subscription-refused-by-peer}

The controller refused one of this device's reports, which ends the subscription; it subscribes again.

- Constant: `CodeSubscriptionRefusedByPeer` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do: the controller reconnects on its own. (`none`)

### `mdns-announce-missing` {#mdns-announce-missing}

This host's addresses changed and no DNS-SD announcement followed.

- Constant: `CodeMDNSAnnounceMissing` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side)
- Responsibility: `module`
- Steps, in the order to try them:
    1. Restart this software; if the announcement is missing again, report it as a defect. (`mdns-defect`)
    2. Download the report and open an issue with it. (`report-issue`)

### `mdns-send-failed` {#mdns-send-failed}

A DNS-SD announcement of this device reached no network interface.

- Constant: `CodeMDNSSendFailed` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side); [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check the network interfaces the announcement failed on: they are down, have no address, or refuse multicast. (`interface-up`)
    2. Give a container host networking, and allow UDP 5353 and IPv6 multicast (check IGMP/MLD snooping on switches and access points). (`host-multicast`)

### `peer-left-fabric` {#peer-left-fabric}

The device announced that it left this controller's fabric (Leave event).

- Constant: `CodePeerLeftFabric` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Retry the pairing in the ecosystem's app; restart the app if it keeps stopping at the same point. (`retry-pairing`)

### `peer-not-on-fabric` {#peer-not-on-fabric}

The device answers but no longer holds this controller's fabric.

- Constant: `CodePeerNotOnFabric` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `user`, shared with `open`
- Steps, in the order to try them:
    1. Reset the device and pair it again; the cause (another administrator, a reset, lost storage) is not visible from here. (`pair-again-reset`)

### `peer-closed-session` {#peer-closed-session}

The device closed its secure session with this controller (CloseSession).

- Constant: `CodePeerClosedSession` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do now: the controller reconnects; if it repeats, look at what follows the close. (`watch-following`)

### `peer-not-advertising` {#peer-not-advertising}

Likely: the device is not on the network — no operational record answered, and its last address is silent.

- Constant: `CodePeerNotAdvertising` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `device`, shared with `environment`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Check the device's power and network, and an mDNS reflector if the device sits on another VLAN. (`power-network`)
    2. Check that mDNS passes between the device's network and the host; for Thread, check the border router. (`mdns`)

### `peer-no-response` {#peer-no-response}

Likely: the device is advertised but does not answer the secure connection on any of its addresses.

- Constant: `CodePeerNoResponse` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `device`, shared with `environment`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Power-cycle the device; for Thread, check the border router. (`power-cycle`)
    2. Check that no firewall blocks the Matter UDP port (5540 by default; the report's addresses show the one in use) in either direction. (`firewall-udp`)

### `peer-address-changed` {#peer-address-changed}

The device's address changed; the session moved to the new address.

- Constant: `CodePeerAddressChanged` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do: the controller reconnects on its own. (`none`)

### `peer-restarted` {#peer-restarted}

The device restarted.

- Constant: `CodePeerRestarted` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `none`
- Steps, in the order to try them:
    1. The device restarted; if it restarts often, check its power supply. (`restart-count`)

### `session-lost` {#session-lost}

Likely: the session was lost without a restart of the device; a new session and subscription followed.

- Constant: `CodeSessionLost` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `environment`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. If this repeats, check the network's quality between the host and the device. (`network-quality`)

### `case-rejected-by-peer` {#case-rejected-by-peer}

The device rejected this controller's secure connection (InvalidParam); it does not say why.

- Constant: `CodeCASERejectedByPeer` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Check this host's clock; if it is right, the device's clock or the validity of this controller's certificates. (`clocks`)

### `peer-busy` {#peer-busy}

The device answers Busy repeatedly.

- Constant: `CodePeerBusy` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `device`
- Steps, in the order to try them:
    1. Wait: the device asked for a delay; the next attempt is in the report. (`wait-busy`)

### `ipv6-route-missing` {#ipv6-route-missing}

This host has no IPv6 route to the device's address.

- Constant: `CodeIPv6RouteMissing` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check the border router and the router advertisements, and that the host accepts RA routes. (`router-adverts`)
    2. Check IPv6 routing between the host and the device's network (for Thread: the border router's route). (`ipv6-routing`)

### `icd-asleep` {#icd-asleep}

The device is an intermittently connected device and sleeps; its next check-in is not due yet.

- Constant: `CodeICDAsleep` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Wake the device (press its button), or wait for its next check-in. (`wake-device`)

### `icd-checkin-missed` {#icd-checkin-missed}

The device missed its expected check-in.

- Constant: `CodeICDCheckInMissed` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `device`
- Steps, in the order to try them:
    1. Wake the device or replace its battery; if it is awake, register this controller as its check-in client again. (`battery`)

### `icd-not-registered` {#icd-not-registered}

The device sleeps long and this controller holds no check-in registration: no wake signal will come.

- Constant: `CodeICDNotRegistered` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `module`, shared with `user`
- Steps, in the order to try them:
    1. Register this controller as the device's check-in client. (`register-check-in`)

### `retry-pending` {#retry-pending}

No attempt runs now; the controller tries again later.

- Constant: `CodeRetryPending` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, controller)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Ask the controller to connect now instead of waiting for the next attempt. (`connect-now`)

### `mdns-self-unresolvable` {#mdns-self-unresolvable}

This host cannot resolve its own DNS-SD record over multicast.

- Constant: `CodeMDNSSelfUnresolvable` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (diagnosis, device side and controller); [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Give a container host networking, and allow UDP 5353 and IPv6 multicast (check IGMP/MLD snooping on switches and access points). (`host-multicast`)

### `ipv6-link-local-only` {#ipv6-link-local-only}

This host has only link-local IPv6 addresses.

- Constant: `CodeIPv6LinkLocalOnly` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (finding); [`startup`](#kind-startup) (finding)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Give the host a routable IPv6 address (ULA or global) if a hub needs one. (`routable-address`)

### `clock-implausible` {#clock-implausible}

This host's clock is implausible.

- Constant: `CodeClockImplausible` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (finding); [`startup`](#kind-startup) (finding)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Set this host's clock (NTP). (`set-clock`)

### `mdns-queries-not-observable` {#mdns-queries-not-observable}

DNS-SD queries for this device are not observable here: absent queries prove nothing.

- Constant: `CodeMDNSQueriesNotObservable` ([`diagreport/code_reachability.go`](../../diagreport/code_reachability.go))
- Reported in: [`reachability`](#kind-reachability) (finding)
- Responsibility: `none`
- Steps, in the order to try them:
    1. A system DNS-SD responder answers for this device: queries are not visible to it. (`system-responder`)

## Kind `composition` {#kind-composition}

`KindComposition`, 8 codes: [`composition-not-delivered`](#composition-not-delivered), [`composition-delivered-unused`](#composition-delivered-unused), [`composition-in-use`](#composition-in-use), [`stale-endpoint-use`](#stale-endpoint-use), [`endpoint-reused`](#endpoint-reused), [`unique-id-changed`](#unique-id-changed), [`stale-name`](#stale-name), [`reachable-flapping`](#reachable-flapping).

### `composition-not-delivered` {#composition-not-delivered}

A composition change did not reach a fabric's controllers: no subscription acknowledged it.

- Constant: `CodeCompositionNotDelivered` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `environment`, shared with `open`
- Steps, in the order to try them:
    1. Open the ecosystem's app or restart its hub: a controller learns the change when it subscribes again; the reachability report of the fabric says whether it is reachable. (`open-ecosystem-app`)

### `composition-delivered-unused` {#composition-delivered-unused}

Likely: the change reached the controller, which has not used the new endpoint since; what the ecosystem shows is its own decision.

- Constant: `CodeCompositionDeliveredUnused` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `open`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Look for the device in the app's default or unassigned room; check that the ecosystem supports its device type. (`unassigned-room`)
    2. Restart the ecosystem's hub or controller, or wait: a controller may wait an hour or more (up to about 90 minutes) before it tries again. (`restart-hub`)

### `composition-in-use` {#composition-in-use}

The change reached the controllers and they use the new endpoint.

- Constant: `CodeCompositionInUse` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do. (`nothing`)

### `stale-endpoint-use` {#stale-endpoint-use}

Likely: a controller still uses an endpoint whose removal it acknowledged; its cache was not pruned.

- Constant: `CodeStaleEndpointUse` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `open`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Restart the controller; if the removed device still shows, remove it in the ecosystem's app. (`remove-stale`)

### `endpoint-reused` {#endpoint-reused}

An endpoint number now names another device than before.

- Constant: `CodeEndpointReused` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. An endpoint number now names another device: a controller may show the old device's name and room on it until it reads it again. Check the host's device keys and its endpoint store; remove and add the device in the app if it shows wrong. (`endpoint-reused`)

### `unique-id-changed` {#unique-id-changed}

A bridged device kept its host key and got a new UniqueID.

- Constant: `CodeUniqueIDChanged` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. The device kept its host key but got a new UniqueID: controllers may treat it as a new device and show a duplicate. Check that the host persists the UniqueID; remove the duplicate in the app. (`unique-id-changed`)

### `stale-name` {#stale-name}

The name this device serves is not the host's: a controller wrote the label, and a written label outlives the host's name.

- Constant: `CodeStaleName` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Rename the device in the ecosystem's app: a label a controller wrote outlives the host's name, and ecosystems may keep names of their own. (`rename-in-app`)

### `reachable-flapping` {#reachable-flapping}

A bridged device changes between reachable and unreachable repeatedly.

- Constant: `CodeReachableFlapping` ([`diagreport/code_composition.go`](../../diagreport/code_composition.go))
- Reported in: [`composition`](#kind-composition) (diagnosis)
- Responsibility: `host`, shared with `device`
- Steps, in the order to try them:
    1. The host reports the device unreachable and reachable again in quick succession: check the host's link to the device (the host's section says why it reports it). (`host-reachability`)

## Kind `command` {#kind-command}

`KindCommand`, 21 codes: [`acl-denied`](#acl-denied), [`timed-required`](#timed-required), [`timed-mismatch`](#timed-mismatch), [`timed-expired`](#timed-expired), [`path-unknown`](#path-unknown), [`not-writable`](#not-writable), [`payload-invalid`](#payload-invalid), [`constraint-refused`](#constraint-refused), [`data-version-mismatch`](#data-version-mismatch), [`write-busy`](#write-busy), [`no-accessing-fabric`](#no-accessing-fabric), [`transport-unsupported`](#transport-unsupported), [`interaction-busy`](#interaction-busy), [`server-refused`](#server-refused), [`host-refused`](#host-refused), [`host-error`](#host-error), [`host-slow`](#host-slow), [`accepted-not-applied`](#accepted-not-applied), [`accepted-then-reverted`](#accepted-then-reverted), [`request-not-received`](#request-not-received), [`device-unreachable-command`](#device-unreachable-command).

### `acl-denied` {#acl-denied}

The access check refused the controller's request.

- Constant: `CodeACLDenied` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `user`, shared with `open`
- Steps, in the order to try them:
    1. The controller's fabric holds no privilege for this endpoint or cluster: check its access control entries (the reachability report lists who wrote them). (`check-acl`)

### `timed-required` {#timed-required}

The request needs a timed interaction and came without one.

- Constant: `CodeTimedRequired` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller sent a request this device must refuse: restart the controller; if it repeats, report it to the ecosystem. (`controller-defect`)

### `timed-mismatch` {#timed-mismatch}

The request's timed flag did not match the Timed Request before it.

- Constant: `CodeTimedMismatch` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller sent a request this device must refuse: restart the controller; if it repeats, report it to the ecosystem. (`controller-defect`)

### `timed-expired` {#timed-expired}

The timed action arrived after the window its Timed Request opened.

- Constant: `CodeTimedExpired` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `environment`, shared with `open`
- Steps, in the order to try them:
    1. The timed action came after its window: the controller sent it late or the network between it and this device is slow; the report shows by how much. (`timed-latency`)

### `path-unknown` {#path-unknown}

The request names an endpoint, cluster, command or attribute this device does not serve.

- Constant: `CodePathUnknown` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Restart the controller; if the element should exist, check the host's mapping of the device. (`stale-controller`)

### `not-writable` {#not-writable}

The request writes an attribute that is not writable.

- Constant: `CodeNotWritable` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller sent a request this device must refuse: restart the controller; if it repeats, report it to the ecosystem. (`controller-defect`)

### `payload-invalid` {#payload-invalid}

The request's payload does not decode as the command or attribute defines it.

- Constant: `CodePayloadInvalid` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller sent a request this device must refuse: restart the controller; if it repeats, report it to the ecosystem. (`controller-defect`)

### `constraint-refused` {#constraint-refused}

A value of the request is outside what the device declares (CONSTRAINT_ERROR).

- Constant: `CodeConstraintRefused` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `user`, shared with `host`
- Steps, in the order to try them:
    1. The value is outside the range the device declares; if the range is wrong, check the host's mapping of the device. (`value-range`)

### `data-version-mismatch` {#data-version-mismatch}

The write named a DataVersion the attribute no longer has.

- Constant: `CodeDataVersionMismatch` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do once; if it repeats, likely two controllers write the same attribute. (`transient`)

### `write-busy` {#write-busy}

Another write held the attribute (BUSY).

- Constant: `CodeWriteBusy` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do once; if it repeats, likely two controllers write the same attribute. (`transient`)

### `no-accessing-fabric` {#no-accessing-fabric}

The request names a fabric-scoped element on a session without an accessing fabric (UNSUPPORTED_ACCESS).

- Constant: `CodeNoAccessingFabric` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The controller sent a fabric-scoped request on a session without a fabric (before AddNOC, over PASE): an ordering defect of the controller. (`no-fabric`)

### `transport-unsupported` {#transport-unsupported}

The command needs a transport for large messages, and the session has none (INVALID_TRANSPORT_TYPE).

- Constant: `CodeTransportUnsupported` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The command needs a session that carries large messages (TCP); the controller sent it on one that does not. (`large-message`)

### `interaction-busy` {#interaction-busy}

The session already held as many batched or chunked interactions as this device serves at once (BUSY).

- Constant: `CodeInteractionBusy` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do once; if it repeats, the controller sends more batched or chunked requests on one session at once than this device takes. (`session-busy`)

### `server-refused` {#server-refused}

The device's cluster logic refused the request with a status of its own.

- Constant: `CodeServerRefused` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The device's own logic refused the request in its current state: the status names why. (`device-logic`)

### `host-refused` {#host-refused}

The host refused the request with a status it chose.

- Constant: `CodeHostRefused` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. The host refused or failed the request: its section of this report says why; the host's repository is where it belongs. (`host-repository`)

### `host-error` {#host-error}

The host failed the request with an error of no status (answered FAILURE).

- Constant: `CodeHostError` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. The host refused or failed the request: its section of this report says why; the host's repository is where it belongs. (`host-repository`)

### `host-slow` {#host-slow}

Likely: the host answered after the controller stopped waiting, so the controller reported a timeout.

- Constant: `CodeHostSlow` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `host`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. The host answered after the controller likely gave up waiting: the controller reported a timeout although the action may have happened. Make the host answer within the budget the report shows. (`host-slow`)

### `accepted-not-applied` {#accepted-not-applied}

The request was accepted, and the target attribute did not change within the window.

- Constant: `CodeAcceptedNotApplied` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `host`, shared with `device`
- Steps, in the order to try them:
    1. The host accepted the request, but the device's state did not change: a controller's view may flip back. Check that the host passes the request to the device. (`device-did-not-act`)

### `accepted-then-reverted` {#accepted-then-reverted}

The request was accepted; the target attribute changed and came back within the window.

- Constant: `CodeAcceptedThenReverted` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `device`, shared with `host`
- Steps, in the order to try them:
    1. The device took the new state and went back: it refused or was overridden (a local control, an automation); the host's section may say why. (`device-overridden`)

### `request-not-received` {#request-not-received}

Likely: no request for this endpoint arrived in the window asked about; it did not reach this device.

- Constant: `CodeRequestNotReceived` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `environment`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. No request for this device arrived in that time: it never reached this device; see the reachability report of the controller's fabric. (`request-never-came`)

### `device-unreachable-command` {#device-unreachable-command}

The request came while the bridged device was unreachable.

- Constant: `CodeDeviceUnreachableCommand` ([`diagreport/code_command.go`](../../diagreport/code_command.go))
- Reported in: [`command`](#kind-command) (diagnosis)
- Responsibility: `device`
- Steps, in the order to try them:
    1. The bridged device is unreachable: check it and the host's link to it. (`bridged-device-down`)

## Kind `ota` {#kind-ota}

`KindOTA`, 15 codes: [`ota-no-image`](#ota-no-image), [`ota-dcl-unreachable`](#ota-dcl-unreachable), [`ota-not-applicable`](#ota-not-applicable), [`ota-consent-missing`](#ota-consent-missing), [`ota-device-not-querying`](#ota-device-not-querying), [`ota-provider-unreachable`](#ota-provider-unreachable), [`ota-provider-busy`](#ota-provider-busy), [`ota-download-stalled`](#ota-download-stalled), [`ota-transfer-aborted`](#ota-transfer-aborted), [`ota-image-rejected`](#ota-image-rejected), [`ota-storage-failed`](#ota-storage-failed), [`ota-apply-refused`](#ota-apply-refused), [`ota-applied-version-unchanged`](#ota-applied-version-unchanged), [`ota-restart-not-observed`](#ota-restart-not-observed), [`ota-peer-stuck-downloading`](#ota-peer-stuck-downloading).

### `ota-no-image` {#ota-no-image}

No update was offered: the provider answered that none is available.

- Constant: `CodeOTANoImage` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Nothing to do here: the provider holds no update for this device. Check for updates again later. (`ota-check-updates`)

### `ota-dcl-unreachable` {#ota-dcl-unreachable}

The update check could not reach the ledger, so no update was found.

- Constant: `CodeOTADCLUnreachable` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check this host's internet connection to the Distributed Compliance Ledger, then check for updates again. (`ota-internet`)

### `ota-not-applicable` {#ota-not-applicable}

Newer versions are published, but none applies to the version the device runs.

- Constant: `CodeOTANotApplicable` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `vendor`
- Steps, in the order to try them:
    1. The update is published but does not apply to the version the device runs: ask the manufacturer, or install an intermediate version first. (`ota-vendor`)

### `ota-consent-missing` {#ota-consent-missing}

The update needs a consent that was not given.

- Constant: `CodeOTAConsentMissing` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Approve the update for this device. (`ota-approve`)

### `ota-device-not-querying` {#ota-device-not-querying}

Likely: the device did not ask for the update — it was asleep, unreachable, or busy with another update.

- Constant: `CodeOTADeviceNotQuerying` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `device`, shared with `environment`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Wake the device or keep it powered while it updates; the reachability report tells whether it is reachable. (`ota-wake-device`)

### `ota-provider-unreachable` {#ota-provider-unreachable}

This node could not reach its OTA provider.

- Constant: `CodeOTAProviderUnreachable` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check that the controller that offers the update is online and that its access control admits this node on its OTA Provider cluster. (`ota-controller-online`)

### `ota-provider-busy` {#ota-provider-busy}

The provider answered Busy: it was serving another transfer or could not start one.

- Constant: `CodeOTAProviderBusy` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `none`
- Steps, in the order to try them:
    1. Wait and let the device query again: a provider busy with a transfer answers so. (`ota-wait`)

### `ota-download-stalled` {#ota-download-stalled}

The image transfer stopped moving: no block for longer than its bound.

- Constant: `CodeOTADownloadStalled` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `environment`, shared with `device`
- Steps, in the order to try them:
    1. Keep the device powered and close to the network (Thread border router, access point), then retry the update. (`ota-range`)

### `ota-transfer-aborted` {#ota-transfer-aborted}

The image transfer was aborted with a BDX status.

- Constant: `CodeOTATransferAborted` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The transfer ended with the BDX status the report shows; retry the update. (`ota-status`)

### `ota-image-rejected` {#ota-image-rejected}

The image was refused as invalid.

- Constant: `CodeOTAImageRejected` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `device`, shared with `vendor`
- Steps, in the order to try them:
    1. The device refused the image: check that it is the right image for this device, or ask the manufacturer. (`ota-other-image`)

### `ota-storage-failed` {#ota-storage-failed}

The image could not be stored.

- Constant: `CodeOTAStorageFailed` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `device`
- Steps, in the order to try them:
    1. The device could not store the image: power-cycle it (and free space where it offers that), then retry. (`ota-free-space`)

### `ota-apply-refused` {#ota-apply-refused}

The provider refused the apply (Discontinue).

- Constant: `CodeOTAApplyRefused` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Approve the update again and check that the version offered is the one the device asked to apply. (`ota-consent-again`)

### `ota-applied-version-unchanged` {#ota-applied-version-unchanged}

The device applied the update and came back with a version below the target.

- Constant: `CodeOTAAppliedVersionUnchanged` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `device`, shared with `vendor`
- Steps, in the order to try them:
    1. Power-cycle the device and retry; if it still runs the old version, ask the manufacturer. (`ota-power-cycle`)

### `ota-restart-not-observed` {#ota-restart-not-observed}

Likely: the device was allowed to apply the update and has not been seen since — still applying, or offline.

- Constant: `CodeOTARestartNotObserved` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `open`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Give the device a few more minutes to restart; then see its reachability report. (`ota-wait-restart`)

### `ota-peer-stuck-downloading` {#ota-peer-stuck-downloading}

The device aborted the transfer and still reports Downloading.

- Constant: `CodeOTAPeerStuckDownloading` ([`diagreport/code_ota.go`](../../diagreport/code_ota.go))
- Reported in: [`ota`](#kind-ota) (diagnosis)
- Responsibility: `device`
- Steps, in the order to try them:
    1. Power-cycle the device before retrying: it stays in its download state until a restart or its own watchdog clears it. (`ota-stuck`)

## Kind `camera` {#kind-camera}

`KindCamera`, 17 codes: [`camera-privacy-mode`](#camera-privacy-mode), [`camera-time-not-set`](#camera-time-not-set), [`camera-stream-unsupported`](#camera-stream-unsupported), [`camera-out-of-resources`](#camera-out-of-resources), [`camera-stream-usage-unsupported`](#camera-stream-usage-unsupported), [`camera-signalling-timeout`](#camera-signalling-timeout), [`camera-signal-refused`](#camera-signal-refused), [`camera-ice-failed`](#camera-ice-failed), [`camera-no-media`](#camera-no-media), [`camera-session-dropped`](#camera-session-dropped), [`camera-restarted`](#camera-restarted), [`camera-tcp-unavailable`](#camera-tcp-unavailable), [`camera-host-not-reading`](#camera-host-not-reading), [`camera-not-supported`](#camera-not-supported), [`camera-stream-in-use`](#camera-stream-in-use), [`camera-protocol-violation`](#camera-protocol-violation), [`camera-invalid-request`](#camera-invalid-request).

### `camera-privacy-mode` {#camera-privacy-mode}

The camera's privacy mode refused the stream.

- Constant: `CodeCameraPrivacyMode` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Turn off the camera's privacy mode, then start the stream again. (`camera-privacy`)

### `camera-time-not-set` {#camera-time-not-set}

Likely: the camera has no time set and refused the secure ICE server URL (turns:/stuns:).

- Constant: `CodeCameraTimeNotSet` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `device`, shared with `user`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Let the camera synchronise its time, or use turn:/stun: ICE server URLs in place of turns:/stuns:. (`camera-time`)

### `camera-stream-unsupported` {#camera-stream-unsupported}

The camera cannot serve the stream asked for (codec, resolution, feature or offer).

- Constant: `CodeCameraStreamUnsupported` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `user`, shared with `device`
- Steps, in the order to try them:
    1. Ask for another codec or resolution, or fix the offer: the report names what did not fit. (`camera-codec`)

### `camera-out-of-resources` {#camera-out-of-resources}

The camera has no capacity for another stream.

- Constant: `CodeCameraOutOfResources` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `device`
- Steps, in the order to try them:
    1. Close other viewers of the camera, then start the stream again. (`camera-viewers`)

### `camera-stream-usage-unsupported` {#camera-stream-usage-unsupported}

Likely: the camera refused the stream usage in its current state.

- Constant: `CodeCameraStreamUsageUnsupported` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `user`
- Stated as likely, never as certain: the verdict rests on a correlation the signal does not prove
- Steps, in the order to try them:
    1. Use another stream usage (live view, recording) that the camera supports. (`camera-usage`)

### `camera-signalling-timeout` {#camera-signalling-timeout}

The camera accepted the session but did not send its offer or answer in time.

- Constant: `CodeCameraSignallingTimeout` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `environment`, shared with `device`
- Steps, in the order to try them:
    1. Check that the camera reaches this controller and is not in standby; see the camera's reachability report. (`camera-reach`)

### `camera-signal-refused` {#camera-signal-refused}

This controller does not know the session of a signal the camera sent, and refused it.

- Constant: `CodeCameraSignalRefused` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Start the stream again; if it repeats, report it with this report. (`camera-retry`)

### `camera-ice-failed` {#camera-ice-failed}

The peer connection could not be established (ICE failed).

- Constant: `CodeCameraICEFailed` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Put the viewer and the camera on the same network, or configure a TURN server. (`camera-network`)

### `camera-no-media` {#camera-no-media}

The peer connection was established, but no media arrived.

- Constant: `CodeCameraNoMedia` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. The connection stood but no media arrived: check the codecs the offer and the answer agreed on. (`camera-media`)

### `camera-session-dropped` {#camera-session-dropped}

The camera dropped the session without ending it.

- Constant: `CodeCameraSessionDropped` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Start the stream again; if it repeats, report it with this report. (`camera-retry`)
    2. Put the viewer and the camera on the same network, or configure a TURN server. (`camera-network`)

### `camera-restarted` {#camera-restarted}

The camera restarted during the session.

- Constant: `CodeCameraRestarted` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `device`
- Steps, in the order to try them:
    1. Wait until the camera is back, then start the stream again. (`camera-wait`)

### `camera-tcp-unavailable` {#camera-tcp-unavailable}

The session needs a TCP connection to the camera, and none could be had.

- Constant: `CodeCameraTCPUnavailable` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Allow outgoing TCP from this host to the camera: the stream commands need a session for large messages. (`camera-tcp`)

### `camera-host-not-reading` {#camera-host-not-reading}

The application stopped reading the session's signals, so the session was ended.

- Constant: `CodeCameraHostNotReading` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. The application did not read the session's signals: report it to the application's project. (`camera-host`)

### `camera-not-supported` {#camera-not-supported}

The endpoint lacks a cluster camera streaming needs.

- Constant: `CodeCameraNotSupported` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. This endpoint is not a streaming camera: pick the camera's streaming endpoint. (`camera-endpoint`)

### `camera-stream-in-use` {#camera-stream-in-use}

The stream is in use by another session and could not be released.

- Constant: `CodeCameraStreamInUse` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `user`
- Steps, in the order to try them:
    1. Stop the other viewer that uses the stream first. (`camera-other-viewer`)

### `camera-protocol-violation` {#camera-protocol-violation}

The camera answered in a way the protocol does not allow, or gave the session up while it was being set up.

- Constant: `CodeCameraProtocolViolation` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `device`, shared with `vendor`
- Steps, in the order to try them:
    1. The camera answered out of protocol: retry; if it repeats, report it to the manufacturer with this report. (`camera-vendor`)

### `camera-invalid-request` {#camera-invalid-request}

The application's start request was invalid; the camera was not asked.

- Constant: `CodeCameraInvalidRequest` ([`diagreport/code_camera.go`](../../diagreport/code_camera.go))
- Reported in: [`camera`](#kind-camera) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. The application's start request was invalid before the camera was asked: report it to the application's project. (`camera-request`)

## Kind `startup` {#kind-startup}

`KindStartup`, 40 codes: [`store-locked`](#store-locked), [`store-schema-newer`](#store-schema-newer), [`store-missing`](#store-missing), [`store-corrupt`](#store-corrupt), [`store-foreign-keys-off`](#store-foreign-keys-off), [`store-seal-key-missing`](#store-seal-key-missing), [`store-seal-key-mismatch`](#store-seal-key-mismatch), [`store-open-failed`](#store-open-failed), [`store-migration-failed`](#store-migration-failed), [`port-in-use`](#port-in-use), [`listen-address-unavailable`](#listen-address-unavailable), [`port-bind-denied`](#port-bind-denied), [`host-wiring-incomplete`](#host-wiring-incomplete), [`attestation-files-invalid`](#attestation-files-invalid), [`attestation-product-mismatch`](#attestation-product-mismatch), [`start-failed`](#start-failed), [`host-no-ipv6`](#host-no-ipv6), [`host-no-multicast-interface`](#host-no-multicast-interface), [`multicast-join-failed`](#multicast-join-failed), [`interface-not-found`](#interface-not-found), [`interface-filtered`](#interface-filtered), [`interface-no-addresses`](#interface-no-addresses), [`mdns-port-unavailable`](#mdns-port-unavailable), [`mdns-publish-failed`](#mdns-publish-failed), [`mdns-send-failed`](#mdns-send-failed), [`mdns-name-conflict`](#mdns-name-conflict), [`mdns-self-unresolvable`](#mdns-self-unresolvable), [`fabric-load-failed-all`](#fabric-load-failed-all), [`fabric-load-failed`](#fabric-load-failed), [`start-incomplete`](#start-incomplete), [`multicast-join-partial`](#multicast-join-partial), [`container-network`](#container-network), [`attestation-test-chain`](#attestation-test-chain), [`store-unlocked`](#store-unlocked), [`probe-not-run`](#probe-not-run), [`commissioning-unfinished`](#commissioning-unfinished), [`certificate-expiring`](#certificate-expiring), [`certificate-not-renewed`](#certificate-not-renewed), [`clock-implausible`](#clock-implausible), [`ipv6-link-local-only`](#ipv6-link-local-only).

### `store-locked` {#store-locked}

The database is in use by another process.

- Constant: `CodeStoreLocked` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`, shared with `environment`
- Steps, in the order to try them:
    1. Stop the other process that has the database open (a second instance of this software, a backup, an sqlite3 shell), then start again. (`second-instance`)

### `store-schema-newer` {#store-schema-newer}

The database was written by a newer release than this one.

- Constant: `CodeStoreSchemaNewer` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `user`, shared with `host`
- Steps, in the order to try them:
    1. This database was written by a newer release: run that release again, or restore the snapshot taken before the update. Do not delete the database. (`newer-release`)

### `store-missing` {#store-missing}

The database is missing or empty, and this software was told that it exists.

- Constant: `CodeStoreMissing` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `user`, shared with `host`
- Steps, in the order to try them:
    1. Check the database path and that its volume is mounted: the file is missing, empty, or was never used. Only for a first start, allow a new database in the host's settings. (`store-missing`)
    2. Restore the database from a snapshot (store.Restore); by hand, first delete the database's -wal, -shm and -journal files, which would damage the copy. Without a snapshot the fabrics are lost and every ecosystem must pair the device again. (`restore-snapshot`)

### `store-corrupt` {#store-corrupt}

The database file is damaged or is not a database.

- Constant: `CodeStoreCorrupt` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Restore the database from a snapshot (store.Restore); by hand, first delete the database's -wal, -shm and -journal files, which would damage the copy. Without a snapshot the fabrics are lost and every ecosystem must pair the device again. (`restore-snapshot`)

### `store-foreign-keys-off` {#store-foreign-keys-off}

The database handle has foreign keys off.

- Constant: `CodeStoreForeignKeysOff` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Open the database handle with foreign_keys(1) on every connection (store.OpenSQLite does). (`foreign-keys`)

### `store-seal-key-missing` {#store-seal-key-missing}

The database is sealed, and no key was supplied to open it.

- Constant: `CodeStoreSealKeyMissing` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Supply the key the database was sealed with; without it the credentials in it cannot be read. (`seal-key`)

### `store-seal-key-mismatch` {#store-seal-key-mismatch}

The database is sealed under another key than the one supplied.

- Constant: `CodeStoreSealKeyMismatch` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Supply the key the database was sealed with; without it the credentials in it cannot be read. (`seal-key`)

### `store-open-failed` {#store-open-failed}

The database could not be opened.

- Constant: `CodeStoreOpenFailed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`, shared with `host`
- Steps, in the order to try them:
    1. Check the database path: that the directory exists, is writable by this process, and that the disk is neither full nor read-only. (`store-path`)

### `store-migration-failed` {#store-migration-failed}

The database could not be brought to this release's schema.

- Constant: `CodeStoreMigrationFailed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `module`
- Steps, in the order to try them:
    1. Do not delete the database; keep a copy and report the failed step with this report. (`report-store`)

### `port-in-use` {#port-in-use}

The configured port is in use by another process.

- Constant: `CodePortInUse` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`, shared with `host`
- Steps, in the order to try them:
    1. Stop the other process on the port (a second instance, another Matter device or bridge on this host), or configure another port. (`other-matter`)

### `listen-address-unavailable` {#listen-address-unavailable}

The configured listen address is not an address of this host.

- Constant: `CodeListenAddressUnavailable` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`, shared with `environment`
- Steps, in the order to try them:
    1. Correct the configured listen address: it is not an address of this host (any more). (`listen-address`)

### `port-bind-denied` {#port-bind-denied}

The system refused the port to this process.

- Constant: `CodePortBindDenied` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`, shared with `host`
- Steps, in the order to try them:
    1. The system refused the port: check the container or sandbox policy, and that a port below 1024 is allowed to this process. (`bind-policy`)

### `host-wiring-incomplete` {#host-wiring-incomplete}

The embedding application did not wire a part the start needs.

- Constant: `CodeHostWiringIncomplete` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. The application embedding this software leaves a required part unwired: report it to its developer with this report. (`host-wiring`)

### `attestation-files-invalid` {#attestation-files-invalid}

The configured attestation files did not load.

- Constant: `CodeAttestationFilesInvalid` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Check the configured attestation files (DAC, its key, PAI, Certification Declaration): that they exist, load, and belong to this product's vendor and product id. (`attestation-files`)

### `attestation-product-mismatch` {#attestation-product-mismatch}

The configured attestation chain belongs to another vendor or product id.

- Constant: `CodeAttestationProductMismatch` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Check the configured attestation files (DAC, its key, PAI, Certification Declaration): that they exist, load, and belong to this product's vendor and product id. (`attestation-files`)

### `start-failed` {#start-failed}

The start failed for a reason this software does not classify.

- Constant: `CodeStartFailed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Report the failed start with this report. (`start-report`)

### `host-no-multicast-interface` {#host-no-multicast-interface}

No multicast-capable network interface is up.

- Constant: `CodeHostNoMulticastInterface` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check that a network interface other than loopback is up; a container needs host networking. (`network-up`)

### `multicast-join-failed` {#multicast-join-failed}

Every multicast group join was refused although multicast interfaces exist.

- Constant: `CodeMulticastJoinFailed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Act on the error the join returned: the interface went away (ENODEV), a membership is stale (EADDRINUSE: restart), the membership limit is reached (ENOBUFS), or a policy refuses it (EPERM). (`join-errno`)
    2. Give a container host networking, and allow UDP 5353 and IPv6 multicast (check IGMP/MLD snooping on switches and access points). (`host-multicast`)

### `interface-not-found` {#interface-not-found}

The advertiser is restricted to an interface this host does not have.

- Constant: `CodeInterfaceNotFound` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Correct the interface allow-list: name this host's LAN interface. (`allow-list`)

### `interface-filtered` {#interface-filtered}

The advertiser is restricted to a container or virtualisation bridge, which the default filter keeps out.

- Constant: `CodeInterfaceFiltered` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`
- Steps, in the order to try them:
    1. Correct the interface allow-list: name this host's LAN interface. (`allow-list`)

### `interface-no-addresses` {#interface-no-addresses}

The advertiser is restricted to an interface that carries no address it publishes.

- Constant: `CodeInterfaceNoAddresses` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `host`, shared with `environment`
- Steps, in the order to try them:
    1. Correct the interface allow-list: name this host's LAN interface. (`allow-list`)
    2. Check the network interfaces the announcement failed on: they are down, have no address, or refuse multicast. (`interface-up`)

### `mdns-port-unavailable` {#mdns-port-unavailable}

The DNS-SD port 5353 could not be opened for either address family.

- Constant: `CodeMDNSPortUnavailable` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Another responder holds UDP 5353 exclusively: let it share the port, or run with host networking. (`mdns-port`)

### `mdns-publish-failed` {#mdns-publish-failed}

The DNS-SD publication at start failed.

- Constant: `CodeMDNSPublishFailed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`, shared with `open`
- Steps, in the order to try them:
    1. Check the error of the publication; the device is not discoverable until it goes out. (`mdns-publish`)

### `mdns-name-conflict` {#mdns-name-conflict}

Another device answers for this device's DNS-SD name with other data.

- Constant: `CodeMDNSNameConflict` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Another device answers for this device's name: a cloned network address (a copied VM or container image) or a second instance on a copy of the database. (`name-conflict`)

### `fabric-load-failed-all` {#fabric-load-failed-all}

None of the stored fabrics loaded; the device is not opened for commissioning either.

- Constant: `CodeFabricLoadFailedAll` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. Restore a snapshot of the database; otherwise reset the device and pair it again in every ecosystem. (`factory-reset`)

### `fabric-load-failed` {#fabric-load-failed}

A stored fabric did not load; its ecosystem cannot reach the device.

- Constant: `CodeFabricLoadFailed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `open`
- Steps, in the order to try them:
    1. That ecosystem shows the device as unreachable: remove the device there and pair it again; the other ecosystems are not affected. (`repair-ecosystem`)

### `start-incomplete` {#start-incomplete}

The start finished with steps that failed closed.

- Constant: `CodeStartIncomplete` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (diagnosis)
- Responsibility: `module`
- Steps, in the order to try them:
    1. Report the failed start with this report. (`start-report`)

### `multicast-join-partial` {#multicast-join-partial}

Some interfaces refused the multicast group join; the device is not discoverable on them.

- Constant: `CodeMulticastJoinPartial` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Check the network interfaces the announcement failed on: they are down, have no address, or refuse multicast. (`interface-up`)

### `container-network` {#container-network}

The advertisement carries container-internal addresses a controller on the LAN cannot reach.

- Constant: `CodeContainerNetwork` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `environment`
- Steps, in the order to try them:
    1. Give a container host networking, and allow UDP 5353 and IPv6 multicast (check IGMP/MLD snooping on switches and access points). (`host-multicast`)

### `attestation-test-chain` {#attestation-test-chain}

The device attests with the CSA test chain: ecosystems show it as a test device.

- Constant: `CodeAttestationTestChain` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `none`
- Steps: none

### `store-unlocked` {#store-unlocked}

This operating system offers no instance lock: a second process on the database file is not refused.

- Constant: `CodeStoreUnlocked` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `none`
- Steps: none

### `probe-not-run` {#probe-not-run}

A check did not run or could not observe what it checks.

- Constant: `CodeProbeNotRun` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `none`
- Steps: none

### `commissioning-unfinished` {#commissioning-unfinished}

A device may be on this controller's fabric whose pairing did not come to its end.

- Constant: `CodeCommissioningUnfinished` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `user`, shared with `host`
- Steps, in the order to try them:
    1. Resume the pairing of the named device while it is on. If that fails for good, the device is not on the fabric: remove it here and pair it again. (`resume-pairing`)

### `certificate-expiring` {#certificate-expiring}

The validity of a certificate this controller's fabric rests on ends within a year, or has ended.

- Constant: `CodeCertificateExpiring` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `user`, shared with `host`
- Steps, in the order to try them:
    1. Plan a new fabric: reset this controller and pair the devices again. A device that checks the dates may refuse the controller once the certificate has ended. (`new-fabric`)

### `certificate-not-renewed` {#certificate-not-renewed}

The controller could not renew its own certificate and goes on with the stored one.

- Constant: `CodeCertificateNotRenewed` ([`diagreport/code_startup.go`](../../diagreport/code_startup.go))
- Reported in: [`startup`](#kind-startup) (finding)
- Responsibility: `user`, shared with `host`
- Steps, in the order to try them:
    1. Act on the error: make room on the disk or make the database writable, or bring the certificate signer back. Then restart the controller; each start tries again. (`certificate-renewal`)


<!-- END GENERATED -->
