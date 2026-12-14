# Diagnostic reports

A failed pairing used to leave one line in the diagnostic trace and the
name of the step that failed. A **diagnostic report** keeps the whole
attempt: what was asked, what the host looked like, every step with its
duration and typed error data, every message at header level, the log at
debug level, and a diagnosis — a stable code, who acts on it, and what to
try. Package [`diagreport`](../../diagreport/doc.go) holds the format,
the classifier and the renderings; the controller records the reports.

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
records `pairing` on the controller; the device side and further kinds
(reachability, composition, command, OTA, camera, startup) follow.

This goes beyond matter.js, which keeps a per-step result code without
time or error and folds every error StatusReport during PASE into "unreachable"
(register row `BD-Matter-DiagnosticReport` in `notes/parity/by_design.md`).
