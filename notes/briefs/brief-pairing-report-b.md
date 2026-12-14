# Brief PR-B — pairing report, commissionee side (concept v14 §D.2 Geräteseite, §I.2)

Branch: stacked on `feat/pairing-report` after PR-A's review fixes (new branch `feat/pairing-report-node` from its head), worktree `../go-fabric-pairreport` reused. Release v0.40.0. Machine is slow: targeted `go test`/lint only; CI runs the full guard set.

## Read first (only these)

- `notes/reads/2026-12-14-fact-pairing-report-node.md` — the spec of the signals: §1 observation points, §2 BLE, §3 Wi-Fi, **§4 the classifier matrix (authoritative; it replaces the concept's device-side table)**, §5 secrets, §6 corrections. Every reference statement or `// Mirrors` comment takes its lines from this note.
- The frame as PR-A left it: `diagreport/` (Kind, Role `commissionee`, Classifier interface, redaction, variants, retention), `controller/diagreport*.go` as the pattern for the recorder, capture and keep.
- Node-side code paths: find with `grep` the commissioning window, the commissionable responder (`mdns`), the PASE responder, the fail-safe context, `cluster/core` GeneralCommissioning / OperationalCredentials / NetworkCommissioning (`network_commissioning*.go`), the CASE responder, the BLE peripheral path (`contract.BLEPeripheral`, `ble/`), `wifi/wpasupplicant`. Do not survey the tree.

## Scope

1. Recorder for `Role: commissionee`, one per commissioning window (and per PASE attempt inside it), in `node/` (+ `bridge/` where the wire is): window open/close **with reason** (hook every caller — the references drop it, note §1.1), advertisement (BLE fields of note §2.1, DNS-SD records, queries seen by our responder as a hint), PASE responder signals (note §1.3, incl. "Pake2 sent, InvalidParam instead of Pake3" as the primary wrong-passcode signal), fail-safe arm/extend/end **with cause** (timer, cumulative timer, ArmFailSafe(0), PASE session closed, RevokeCommissioning, shutdown, restart while fail-safed — hook at the entry points of note §1.4), every commissioning command with our answer, NetworkCommissioning results recorded at the connect callback (the Last* attributes are cleared on rollback), BTP handshake and typed close reason (chip's enum, note §2.3), BLE→IP handover in both shapes (§2.4), CASE on the new fabric, first subscription, the new admin's ecosystem from AddNOC's AdminVendorID.
2. Classifier for commissionee reports: the codes and matrix of note §4 (incl. `ble-transport-failed`, device-side network codes, `network-provisioning-abandoned`, `noc-rejected`, `controller-stopped-early`, `controller-stopped-before-noc`, `controller-stopped-after-attestation` worded as the chip commissioner's pattern, `cancelled` for revoke/shutdown/restart). Radio state is its own axis. User steps per code; the "add anyway / allow uncertified" step only where note §4 allows it.
3. Facade on `node` mirroring the controller's (`DiagnosticReports`, `DiagnosticReport`, `OnDiagnosticReport`, `AddDiagnosticSection`) — the same shape, one place for shared code; retention 20 per kind, persisted.
4. Secrets (note §5): the node's own onboarding log line (passcode/QR) must never enter the capture — redact at the source; Wi-Fi credentials at the driver seam; raw BLE characteristic payloads never recorded; OpenCommissioningWindow verifier/salt; Thread dataset as in PR-A. Leak test over a full BLE+Wi-Fi commissioning of the node with known secrets, both variants, log included.
5. Wi-Fi status on the wire stays as it is (chip's Linux shape: UnknownError + 802.11 reason); the report records the status, `errorValue` and the supplicant's reason/state, and the classifier maps from those. Typed statuses on the wire are a separate question, not this PR.
6. Tests: classifier table over the whole matrix; site tests with fabrictest/the BLE test peripheral for wrong passcode, controller stop after attestation (disarm and disarm-after-extension), never operational, complete missing, BLE transport failure, Wi-Fi auth failure / not found, revoke; race-clean by construction.
7. Docs: extend `docs/guides/diagnostic-reports.md` (device side), by_design register row extended (cause of the fail-safe end and of the window close are recorded — ahead of both references), CHANGELOG.

## Out of scope

The kinds of waves C–F; server, UI; typed Wi-Fi statuses on the wire.

## Rules

As brief A: decisions into `notes/review/wave-plan.md` § Kopplungsbericht; named-path commits; no push, no PR; report in the fixed shape with the list of reference comments for the Fable read.
