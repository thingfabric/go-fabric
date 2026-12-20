# Pin lift matter.js db91886c → effbe2151 (wave 2026-12-20)

Owner 2026-12-20: "setz den Pin-Lift vollständig um". Branch
`wave/2026-12-20-pin-effbe215`, one combined pull request (as the lift
db91886c, `notes/parity/pin-lifts.md`). Fact notes (Fable, read-only):
`notes/reads/2026-12-20-pin-effbe215-fact-{A-protocol,B-device,C-harness}.md`.

## Units

| Agent | Units (fact-note ids) | Paths |
| --- | --- | --- |
| P0 (coordinator) | snapshot + Thermostat atomic types (S, b04c5aa9e) — done `eafc4f3e1`; citation relabel, ahead-check rows, `pin-lifts.md` section, CHANGELOG | `parity/`, generated, `notes/parity/pin-lifts.md` |
| BDX/OTA | U-A3, U-A5, U-A4, U-A6; the three caught-up Ahead rows (BlockPastLengthRefusedBeforeWrite, OTARequestor-BDXSizeCap, BDX-SendInitLengthHeld) reconciled | `bdx/`, `cluster/core/ota_*`, OTA requestor |
| Protocol | U-A1, U-A2 (+ row MdnsTruncatedQueryBounds narrowed), U-A7, U-A8, U-A9; G (GKM KeySetWrite order) | `bridge/handlers.go`, `mdns/`, `ble/`·BTP, `im/write*`, `client/interaction`, `cluster/core/group_key*` |
| Light | T (`cluster/transition`), then L (LevelControl), C (ColorControl + scenes) | `cluster/transition`, `cluster/level*`, `cluster/light`, `device/defaults.go` |
| Device rest | I (Identify), M (ModeBase start-up), 33a4f081e text | `cluster/core/identify*` or its package, `cluster/modebase` |
| Harness | U1 (Go-TH mDNS evidence), U2 (testparity snapshot + 10 new files), U3 (harness citations), PWRTL/2.2 + CNET statements corrected | `internal/chiptool/`, `script/testparity/` |

## Angenommene Entscheidungen

| # | Question | Options | Choice | Reason | Cost of reversing |
| --- | --- | --- | --- | --- | --- |
| 1 | OTA download cap default | matter.js 102,400,000 B, configurable, one value for BDX and HTTPS / keep 256 MiB | matter.js | matter.js models it; a looser cap on a security path would be a divergence without a reason | one constant |
| 2 | BDX scope API break (`EnablePeerForScope` result, default-deny SendInit) | break now / compat shim | break now | owner 2026-12-04: no deprecation window before v1.0.0; matter.js's shape | migration in CHANGELOG |
| 3 | CHIP image lift 6170af84 → 043d5633 in this wave | yes / separate wave | separate wave | the image is its own guard surface; `pin-lifts.md` records what it brings | none |
| 4 | Thermostat `AtomicResponseAttributeStatusEntry` → `AtomicAttributeStatusStruct`, `RequestType` typed | generated rename / alias | generated rename | schema is generated verbatim; no alias before v1.0.0; consumer openccu-loom one test line | regenerate |

## Owner decisions

- 2026-12-20, wizard (asked twice; the second answer counts): `BD-chip-ColorControl-MoveColorTemperatureStop` (decision 149) **revised — follow matter.js**: Stop ends only the colour temperature movement of its own mode, hue and saturation keep moving, as matter.js at effbe2151; the row closes. Exception under ADR 0037: if a CSA certification case at the harness commit tests chip's behaviour, the specification is followed and put to the owner.
