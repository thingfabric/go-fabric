# Brief D — composition and command reports, device side (concept v14 §H rows `composition`, `command`; §I.3)

Branch `feat/pairing-report-node` (one PR for waves B–F, owner 2026-12-14), commits on top of the previous wave; worktree `../go-fabric-pairreport`. Release v0.40.0. Slow machine: targeted checks only; CI runs the full set.

## Read first (only these)

- `notes/reads/2026-12-14-fact-composition-command-report.md` — the spec: A composition, B command (incl. the check order and the origin of each status), C Public variant, D code list, **§E closed points (authoritative where it updates A–D)**. Every reference statement takes its lines from this note.
- The frame and recorders as merged (`diagreport/`, the node-side recorder, wave C's rolling ring as the pattern for a per-endpoint ring).
- Where the signals arise in this module: `bridge/` (Reassemble, receive path, `im_gate.go`), `endpoint/dispatcher.go` (ACL, privilege, path checks), `im/` (Invoke, Write, Timed), `cluster/core` BasicInformation / BridgedDeviceBasicInformation / Descriptor, the host ports in `contract/` that answer commands and writes. Find with `grep`.

## Scope

1. Kind `composition`: a record per Reassemble — composition before/after (endpoints, device types, PartsList), UniqueID / NodeLabel / Reachable changes, ConfigurationVersion when the host raises it, and per fabric whether the change was delivered (report acknowledged on a running subscription, or no subscription), and whether a controller used the new endpoint afterwards. Codes of note D/§E (`composition-not-delivered`, `composition-delivered-unused`, `composition-in-use`, `stale-endpoint-use`, `endpoint-reused`, `unique-id-changed`, `stale-name`, `reachable-flapping`). Codes resting on closed controllers' app layers are worded as "likely" (§E.4).
2. Kind `command`: a bounded ring per endpoint of Invoke / Write / Timed with the status **and its origin** (`acl|path|timed|message|validation|server|host`, recorded where the status is created), host-port duration and answer, and the observation window `W(S)` of §E.5 for `accepted-not-applied` (compare attribute state, not a report) and `accepted-then-reverted`. Codes of note D (`acl-denied` with sub-reason `restricted`, `timed-*`, `path-unknown`, `payload-invalid`, `constraint-refused`, `host-refused`, `host-error`, `host-slow`, `accepted-not-applied`, `accepted-then-reverted`, `request-not-received`, `write-busy`, `device-unreachable-command`). A report on demand per endpoint and on a host-port failure.
3. Host sections (§I.3): the command report offers the host's reason for a host refusal through the frame's section hook — the contract stays stdlib+datatype; the facade carries the hook.
4. Public variant (note C, §E.1): no payload values — ids, field names, size, salted hash; fields marked `isSecret` in `parity/schema.json` (request **and** response payloads and structs, at any depth) appear in neither variant; NodeLabel, location, UniqueID, SerialNumber and host ids hashed.
5. Tests: classifier table per code; site tests: Reassemble with and without a subscriber, ACL denial, timed mismatch, constraint error, host refusal with host section, slow host beyond W, accepted-then-reverted; leak test with an isSecret field (e.g. DoorLock credential) in a request.
6. Docs guide section, by_design register row extended, CHANGELOG.

## Lessons from earlier waves (apply up front)

Targeted `go test`, golangci-lint, gofumpt, vet (+ `GOARCH=386`) on touched packages; `go test ./script/loggercheck ./script/slogkeys ./script/docscheck ./clock`; `make reachability`, `make surface`, `make cite-report` (commit diffs; ratchets only when their tests ask); cover floors per touched package; facade aliases for public types; new identifier keys into the Public allow-list; no nil paths in tests that build config without logger/recorder. Named-path commits, no push, no PR; report in the fixed shape with every reference comment (file:line) for the Fable read.
