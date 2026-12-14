# Diagnostic reports

A failed pairing used to leave one line in the diagnostic trace and the
name of the step that failed. A **diagnostic report** keeps the whole
attempt: what was asked, what the host looked like, every step with its
duration and typed error data, every message at header level, the log at
debug level, and a diagnosis — a stable code, who acts on it, and what to
try. Package [`diagreport`](../../diagreport/doc.go) holds the format,
the classifier and the renderings; the controller records the reports of
its pairings, and a node those of being commissioned.

## What the controller records

Every `Controller.Pair` and `Controller.PairDiscovered` that gets as far
as its first step leaves one report of kind `pairing`. An entry that
refuses its arguments before any step (a malformed code,
`ErrConfiguration`) leaves none.

| Section | Content |
| --- | --- |
| Head | id, kind, role (`controller`), start, end, outcome, module version, Go version, OS/arch |
| `pairing.input` | the entry, the code's kind, discriminator, VID/PID and discovery capabilities, the transport, the network (Wi-Fi SSID, Thread channel and active timestamp), the bounds — never the passcode or the code itself |
| `environment` | the interfaces with their address classes, whether one carries IPv6 with multicast, the DNS-SD stack, BLE, the clock, the host name |
| `pairing.discovery` | every candidate tried (transport, instance, host, addresses, CM, TXT), its result and error, the winner |
| `steps` | the commissioning steps under matter.js's names plus Discovery 2.1, PASE 2.2 and Subscribe 21.1: start, duration, result, typed error (error classes, Secure Channel status, IM and cluster status, GeneralCommissioning code, terms version, attestation check) and the step's data (NetworkingStatus and error value, scan result, NOC status, fabric counts, attestation verdict with DAC/PAI, the reconnect probe) |
| `messages` | the attempt's messages: time, direction, session kind, exchange, protocol and opcode, counters, acknowledgement, retransmission, size; the payload never, only the status of a StatusReport or StatusResponse |
| `log` | every log record of the attempt at debug level, whatever the host's level |
| `fabrics` | the controller's fabric with its vendor ids and ecosystem; what an ecosystem decides internally is not visible and the report says so |
| `sections` | what the host added (below) |
| `diagnosis` | the code, the responsibility, the guided steps, the evidence |

A report is capped at 2 MiB: the middle of the log and the messages is
dropped first, and `truncated` names the cut. The controller keeps the
newest 20 reports per kind in its store, so they survive a restart; a
successful attempt is kept compact, without messages and log.

```go
n, err := c.Pair(ctx, code, controller.PairOptions{})
if id, ok := diagreport.ReportID(err); ok {
	r, _ := c.DiagnosticReport(id)
	fmt.Println(r.Diagnosis.Code, r.Diagnosis.Summary)
	issue := r.Markdown(diagreport.Public)
	attachment, _ := r.JSON(diagreport.Public)
	_, _ = issue, attachment
}
```

`Controller.DiagnosticReports(kind)` lists the kept reports' heads,
`OnDiagnosticReport` tells a host of each new one. The error `Pair`
returns is a `*diagreport.Error` carrying the report's id; `errors.Is` and
`errors.As` see through it to the cause as before.

## What the node records

A node records the same kind, `pairing`, from the other side: role
`device`, the body `commissionee`. It cuts one report per **attempt** —
from a central's BLE connection or a PBKDFParamRequest to the end of the
fail-safe that followed — and one for a commissioning **window** that
closed with no attempt to blame: no controller came (timeout), or too many
attempts failed. A refused PASE request (window closed, another pairing,
the lockout) is listed in the window's attempts and makes no report of
its own.

| Section | Content |
| --- | --- |
| `commissionee.window` | basic or enhanced, opened and closed, **why it closed** (`timeout`, `commissioned`, `failed-attempts`, `revoked`, `replaced`, `host-closed`, `blocked`, `open-failed`, `shutdown`), the timeout, the transports (IP, BLE), the administrator that opened it, the failed attempts it counted; an enhanced window's discriminator — never its verifier, salt or iterations |
| `commissionee.advertisement` | the commissionable record (instance, CM, discriminator, VID/PID) and whether the window was on BLE; the public variant drops the discriminator |
| `commissionee.attempts` | each PASE attempt: transport, peer, the last message each way, the result and its sub-signal (`peer-rejected-confirmation`, `confirmation-mismatch`, `peer-cancelled`, `timer`, `malformed`, `no-request`, a refusal's reason), the peer's StatusReport, and how a fail-safe it armed ended |
| `commissionee.fail_safe` | every arm and extension (on PASE or by ArmFailSafe, the seconds) and the end **with its cause**: `timer-expired`, `max-cumulative`, `disarmed` (ArmFailSafe 0), `revoked`, `session-closed` (the peer closed the PASE session), `shutdown`, `restart`, `fabric-removed`, `commissioned`; at an end that was not a timer's, both timers' rest |
| `commissionee.commands` | every command of GeneralCommissioning, OperationalCredentials, NetworkCommissioning and AdministratorCommissioning the node answered, with the answer (IM status, the ErrorCode, StatusCode or NetworkingStatus, error value, debug text); of a request only what is no secret: ArmFailSafe's expiry, AddNOC's AdminVendorID, NOC length and whether an ICAC came, AddOrUpdateWiFiNetwork's SSID and credential length |
| `commissionee.network` | each Wi-Fi connect result as the driver answered it — status, error value (wpa_supplicant's 802.11 reason), debug text, duration — recorded when the server received it, because the NetworkCommissioning attributes are cleared on a rollback |
| `commissionee.ble` | the BLE connection at header level: connect, handshake request (versions, MTU, window), session (link MTU, segment size), close with connectedhomeip's typed reason (`central-unsubscribed`, `remote-device-disconnected`, `app-closed-connection`, `receive-timed-out`, `incompatible-protocol-versions`, `fragment-ack-timed-out`, `protocol-error`, `gatt-indicate-failed`); never a characteristic's payload |
| `commissionee.window_ble` | BLE connection events that belong to no BLE attempt — a central that connected or dropped while an attempt ran over IP: evidence only, never the attempt's radio state |
| `commissionee.handover` | over BLE: when ConnectNetwork came, when the host had a usable IPv6 address, when BLE closed and why, when the first Sigma1 came |
| `commissionee.operational` | the first Sigma1, CASE on the new fabric (or the status the responder refused it with), the first subscription (waited for 30 s after CommissioningComplete, never a reason to fail); only after AddNOC, and CASE and the subscription only on the fabric AddNOC added — another fabric reconnecting meanwhile is not the attempt's. A restart in the 30 s wait keeps a succeeded report |
| `commissionee.admin_vendor_id`, `ecosystem` | AddNOC's AdminVendorID and its ecosystem — the one identification of the commissioner a device has; `unknown` before AddNOC |

The device-side classifier reads three axes: the furthest commissioning
command answered with success, how the fail-safe or the attempt ended,
and the radio state (IP, BLE not connected, BLE up, BLE closed with its
reason). Its codes:

| Code | When |
| --- | --- |
| `controller-never-connected` | the window timed out with no attempt; over BLE no central connected. The DNS-SD queries the responder saw are a hint only |
| `ble-transport-failed` | a central connected and the BTP session failed (handshake bound, link lost, protocol error), or BLE failed before the fail-safe timer ended an attempt |
| `pase-abandoned` | the controller stopped before the setup code was checked |
| `passcode-attempts` | the controller answered our Pake2 with InvalidParam instead of Pake3 (how a wrong setup code shows on the device), or a Pake3 did not verify |
| `window-closed-after-failures` | the window closed after the attempts limit; the attempts' reasons are listed |
| `controller-stopped-early` | the fail-safe ended before the attestation; also a disarm after AddNOC |
| `controller-stopped-after-attestation` | the attestation was the furthest step. A disarm after an extension (`disarmed-after-extension`) is the pattern chip's commissioner shows when, with an attestation delegate, it asks the user whether to accept a device it does not trust; a plain disarm is a deliberate stop, which chip's and matter.js's commissioners make when a step fails. Only after a disarm the report offers the step to allow uncertified devices in the ecosystem's app. The device cannot see the controller's reason |
| `controller-stopped-before-noc` | CSRRequest or AddTrustedRootCertificate was the furthest step |
| `noc-rejected` | the node refused AddNOC; the status is carried |
| `network-provisioning-abandoned` | a network was added and no ConnectNetwork followed |
| `network-auth-failed`, `network-not-found`, `network-unsupported`, `network-ip-failed`, `network-connect-failed` | the join failed: from a typed NetworkingStatus, else from the driver's 802.11 reason (an authentication reason, among them the four-way-handshake timeout of a wrong WPA2 passphrase, is `network-auth-failed`); joined but no usable IPv6 address is `network-ip-failed` |
| `controller-never-operational` | AddNOC (and, on Wi-Fi, the join) succeeded and no Sigma1 came |
| `commissioning-complete-missing` | CASE on the new fabric was established and no CommissioningComplete came, or it was refused (its code is carried) |
| `cancelled` | the node's side ended it: a revoke, a shutdown, a restart while fail-safed, the host closing the window |
| `internal` | a controller protocol error the node refused, or CASE that failed otherwise |

The Wi-Fi status on the wire is unchanged (UnknownError with the 802.11
reason, as connectedhomeip's Linux driver answers); the report records the
status, the error value and the debug text, and classifies from them.

What the capture never holds: the node's passcode, its QR payload and
manual code (the configured ones and an open window's), the Wi-Fi
credentials (handed to the capture before AddOrUpdateWiFiNetwork is
handled, so a line the handling logs is scrubbed too), an
OpenCommissioningWindow verifier and salt, BLE payloads.

The node's log is captured down to Debug only from an attempt's start.
While a window is open and no attempt runs, the capture keeps the last
200 records at Info and above, which become the start of the next
attempt's log; an open window does not turn Debug logging on.

```go
n.OnDiagnosticReport(func(s node.DiagnosticReportSummary) {
	if s.Outcome != diagreport.OutcomeSucceeded {
		r, _ := n.DiagnosticReport(s.ID)
		log.Println(r.Diagnosis.Code, r.Diagnosis.Summary)
	}
})
```

`Node.DiagnosticReports`, `DiagnosticReport`, `OnDiagnosticReport` and
`AddDiagnosticSection` have the controller's shape. The node keeps the
newest 20 reports per kind in its store (`node.diagreport.…`).

## Two variants

- **Full** — no secret, every identifier: for the host, its operator, an
  assistant they trust. It also carries the report's random salt, so
  whoever holds the full report can link the public variant's hashes to
  their values; share the public variant.
- **Public** — every identifier replaced by a hash that is stable within
  the report (addresses keep their class: `link-local-…`, `global-…`):
  SSIDs, instance and host names, MACs, the host name, certificate
  subjects, serials and key ids, node and fabric ids; the TXT keys DN and
  RI are dropped; the Thread network name and Extended PAN ID are hashed
  like the SSID. VID/PID, the ecosystem and the codes stay. A log or
  section attribute keeps its value only when its key is a known
  descriptive one (`err`, `reason`, `step`, `state`, …) or the value is a
  number, a boolean or a duration; every other value is hashed, so a key
  added later is hidden until it is classified. Free text (errors, log
  messages) has every identifier the report names replaced by the same
  hash, and any further IP or MAC address by its own.

Secrets are in neither: the passcode and the onboarding code, Wi-Fi
credentials, the Thread dataset beyond channel, active timestamp, network
name and Extended PAN ID,
PASE/CASE key material, the IPK. The recorder redacts at the source — a
log attribute whose key names a secret (`passcode`, `credentials`,
`pskc`, …) is replaced, and the attempt's own secret values are scrubbed
from every text — and a test pairs with a known passcode, a Wi-Fi password
and a Thread dataset and finds none of them in either variant.

## Host sections

A host adds its own view of an operation — a mapping decision, a channel —
with `Controller.AddDiagnosticSection(kind, source)`. The source gets a
copy of the finished report and returns `diagreport.Section`s, structured
and free of secrets; it runs before the report is kept, bounded by 2 s.
The public variant redacts sections again.

## The pairing codes

The classifier reads the recorded wire signals, not only the error's type:
the StatusReport a device answered PBKDFParamRequest with, an
acknowledgement without an answer, a Pake2 confirmation that did not
verify, the GeneralCommissioning, NetworkCommissioning and
OperationalCredentials codes, the attestation findings.

| Code | Responsibility | Signal |
| --- | --- | --- |
| `device-not-found` | environment, user | The search found no candidate. |
| `pase-refused` | user | The device answered PBKDFParamRequest with a StatusReport (InvalidParam). |
| `pase-no-response` | environment, user | A candidate was found, the PBKDFParamRequest was acknowledged or not, no PBKDFParamResponse came. |
| `window-closed` | user | As above, and a candidate advertises CM=0. |
| `passcode-mismatch` | user | Pake2 arrived and its confirmation did not verify against the setup code. |
| `device-busy` | user, device | ArmFailSafe answered BusyWithOtherAdmin, or PASE or CASE a Busy StatusReport. |
| `attestation-test-device` | user | A test PAA, the test CD signer, or a CD of type test or provisional. |
| `attestation-untrusted` | user, vendor | PAA unknown, CD signer unknown. |
| `attestation-revoked` | device, vendor | DAC or PAI revoked. No bypass step. |
| `attestation-invalid` | device | Signature, nonce, chain, VID/PID mismatch. No bypass step. |
| `attestation-unverifiable` | environment | DCL unreachable, trust store and clock disagree, a certificate id not verified. |
| `network-auth-failed` | user | NetworkingStatus AuthFailure. |
| `network-not-found` | user, environment | NetworkingStatus NetworkNotFound. |
| `network-unsupported` | environment | UnsupportedSecurity, RegulatoryError. |
| `network-ip-failed` | environment | IpBindFailed. |
| `network-connect-failed` | open | OtherConnectionFailure, UnknownError; the error value is kept. |
| `operational-not-discovered` | environment | After AddNOC no Sigma1 was sent: the device was not found on the operational network. A Sigma1 answered with Sigma2 or another StatusReport is `internal`, with its evidence. |
| `operational-no-response` | environment | Sigma1 sent, not answered. |
| `failsafe-expired` | device, environment | NoFailSafe, FAILSAFE_REQUIRED, or CASE NoSharedRoot; the evidence names which. |
| `commissioning-timeout` | environment | The commissioner's own budget or the caller's deadline ran out. |
| `fabric-table-full` | user | AddNOC TableFull, or CommissionedFabrics ≥ SupportedFabrics. |
| `already-on-this-fabric` | user | AddNOC FabricConflict. |
| `terms-required` | user | ErrorCode 5/6/7, or the device requires terms the attempt did not acknowledge. |
| `host-no-ipv6` | environment | No interface is up with IPv6 and multicast. |
| `host-no-ble` | environment | The QR code names BLE only and no BLE central is configured. |
| `cancelled` | none | The caller cancelled. |
| `internal` | module | Anything else: download the report and open an issue. |

Each code carries English default texts and guided steps with stable ids
(`diagreport.Describe`); a user interface translates by code and step id.
A revoked or invalid attestation never offers the step that allows
uncertified devices.

## Further kinds

The frame is the same for every kind: the head, the environment, the
steps, the messages, the log capture, the diagnosis, the variants, the
retention, host sections, ecosystem fabrics and probe `findings`. A kind
adds its body and its classifier (`diagreport.Classifier`). This release
records `pairing` on the controller and on the device; further kinds
(reachability, composition, command, OTA, camera, startup) follow.

This goes beyond matter.js, which keeps a per-step result code without
time or error and folds every error StatusReport during PASE into "unreachable";
on the device side neither matter.js nor connectedhomeip keeps why a
window closed or what ended a fail-safe, which the node records
(register row `BD-Matter-DiagnosticReport` in `notes/parity/by_design.md`).
