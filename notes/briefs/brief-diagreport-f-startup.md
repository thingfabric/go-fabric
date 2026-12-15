# Brief F — startup self-test report, both roles (concept v14 §H row `startup`, §I.4)

Branch `feat/pairing-report-node` (one PR for waves B–F, owner 2026-12-14), commits on top of the previous wave; worktree `../go-fabric-pairreport`. Release v0.40.0. Slow machine: targeted checks only; CI runs the full set.

## Read first (only these)

- `notes/reads/2026-12-14-fact-startup-report.md` — the spec: §1 what the references check at start (fatal vs. silent), §2 this module's signals, §3 codes, §5 Public variant, §7 not read. Probes already specified in `notes/reads/2026-12-14-fact-reachability-report.md` §4/§7 — reuse, do not re-implement.
- The frame and recorders as merged (all earlier kinds).
- This module's start paths named in note §2 (`node/`, `bridge/`, `transport/udp/listener.go`, `mdns/`, `store/`, `endpoint/sqlitestore`, `controller/controller.go` New/Start, `internal/netwatch`).

## Decisions taken for this wave (coordinator, recorded in the wave plan)

1. `Responsibility` gains `host` (the embedding application: configuration, platform) — note §14.
2. **Instance lock on the store**, mirroring matter.js `lock-utils.ts:136-140` (a live second process is refused with its pid); stdlib only, build-tagged per OS; `store-locked` then means "second instance". Own commit, CHANGELOG `### Changed` (a second process on the same store now fails at start).
3. **Schema version stamp** in the store, written at open; a store stamped newer than the code is refused (`store-schema-newer`) instead of being read silently. Ahead of matter.js → register row. Own commit.
4. **Clock plausibility:** floor = build time, plus a persisted last-known-good time following chip `LastKnownGoodTime.cpp:88-121` (init non-fatal); finding `clock-implausible`. Ahead of matter.js → register row.
5. **One UDP socket vs. the references' IPv6-only + IPv4 pair** (note §7 item): not changed here — a `notes/parity/matter_behaviour_findings.md` entry with the note's lines.
6. Store paths leave error strings as typed attributes (`store/sqlite.go:66,79`) so the Public variant can hash them; interface names that embed a MAC (`enx…`, `wlx…`) are hashed in Public, others kept; per-group multicast addresses (encode the fabric id) hashed.
7. Check whether the per-fabric degraded start (`ErrStartIncomplete`) already has a `by_design` row; add one if not (both references are all-or-nothing).

## Scope

1. Kind `startup`, both roles: one report per start (compact on success, full on any finding), plus a self-test on demand. Records every start step of note §2 with outcome and duration, including the log-only degradations of note §1.11 (no IPv6, multicast join refused, BLE adapter missing/off where observable, mDNS publish failure, clock, attestation test chain as a finding, per-fabric load failures).
2. Probes: reuse wave C's (multicast loopback, self-resolve, route check, mDNS send result); add `mdns-name-conflict` via the self-query probe, ignoring identical rdata from a foreign source (note §1).
3. Codes of note §3 (shared `host-no-ipv6`/`host-no-ble`; reused `mdns-send-failed`/`mdns-self-unresolvable`), plus `store-locked`, `store-schema-newer` enabled by decisions 2–3; `ble-adapter-off` only if the signal is verified in our BLE path, else left out and noted.
4. Tests: classifier table; site tests: port in use, second instance, newer schema, clock before build time, no IPv6 (injected interfaces), multicast join refused (injected), per-fabric load failure; leak test for paths, host name, MACs, interface names.
5. Docs guide section (and the operations note for the lock and the stamp), by_design rows, CHANGELOG.

## Lessons from earlier waves (apply up front)

Targeted `go test`, golangci-lint, gofumpt, vet (+ `GOARCH=386`, and a `GOOS=windows`/`darwin` build of `store` for the lock's build tags) on touched packages; `go test ./script/loggercheck ./script/slogkeys ./script/docscheck ./clock`; `make reachability`, `make surface`, `make cite-report` (commit diffs; ratchets only when their tests ask); cover floors per touched package; facade aliases for public types; new identifier keys into the Public allow-list; no nil paths in tests that build config without logger/recorder. Named-path commits, no push, no PR; report in the fixed shape with every reference comment (file:line) for the Fable read.
