# Brief PR-A — diagnostic report frame + pairing, controller side (concept v14)

**Changed 2026-12-14 (owner):** the package is the general frame `diagreport/` (concept §H), not `pairreport/`. Pairing is its first `Kind`; the frame must carry the later kinds of §H (reachability, composition, command, ota, camera, startup) without a break — design the envelope, recorder, log capture, redaction, variants, retention and the per-kind classifier interface for them, but implement only `pairing`. Facade names follow: `Controller.DiagnosticReports(kind)`, `DiagnosticReport(id)`, `OnDiagnosticReport` (or a better shape — record it). Wherever this brief says `pairreport`, read `diagreport`.

Branch `feat/pairing-report`, worktree `../go-fabric-pairreport`, base v0.39.0 (43355a07). Release target v0.40.0 (PR-B, the node side, follows on the same branch or a stacked one — not in this brief).

## Read first (only these)

- `docs/history/concept-v14-pairing-report.md` — §C, §D.1–D.4 are the spec of this PR (controller rows of §D.2).
- `notes/reads/2026-12-14-fact-pairing-report.md` — §2.1 (signals), §3 (secrets). Every `// Mirrors …` or reference statement you write takes its lines from this note; do not invent reference facts.
- `controller/diagnostics.go` (pairTrace, traceSteps, recordPairFailed), `controller/controller.go:1190-1480` (PairOptions, Pair, PairDiscovered, runPairing), `controller/commissioner/progress.go`, `controller/commissioner/errors.go`, `diagevent/ring.go`, `logring/logring.go`.
- Where the wire signals live (PASE initiator StatusReport/Pake2 confirm, ArmFailSafe/NOCResponse/NetworkConfigResponse codes, attestation verdicts, operational discovery, CASE StatusReport): find the call sites with `grep`; do not survey the tree.

## Scope

1. New public package `pairreport/`: `Report` (schema id `go-fabric.pairing-report/v1`), `Step`, `Message` (header level), `LogRecord`, `Environment`, `Diagnosis{Code, Responsibility, Steps []StepHint, Evidence}`; typed `Code` and `Responsibility` constants; `Classify(*Report) Diagnosis`; `(*Report).JSON(Variant)` and `Markdown(Variant)` with `Full` and `Public`; the public-variant redaction of §D.3 with per-report stable hashes. English default texts per code/step.
2. Recorder in `controller/`: one per Pair/PairDiscovered; records discovery candidates, steps with time/duration/typed error data, the attempt's messages at header level, environment, and an attempt-bound slog capture at Debug irrespective of the host level (a handler tee keyed by the attempt, attribute-level redaction at the source). Replaces `pairTrace`. Size cap 2 MiB, truncation marked.
3. Where an error type collapses a wire signal (PASE StatusReport vs. silence, quittiert vs. unquittiert, Pake2 cB mismatch), record the signal in the recorder; do not change public error types unless needed — if you must, it is a CHANGELOG break.
4. Facade: `Controller.PairingReports() []pairreport.Summary`, `PairingReport(id) (*pairreport.Report, bool)`, `OnPairingReport(func(pairreport.Summary)) (unsubscribe func())`; the returned `Pair` error carries the report id (an `errors.As`-able type or a field — choose the better API shape and record it).
5. Retention: last 20 via `store` (persisted, survives restart); successes compact (no log/messages).
6. Tests: classifier table test, one case per controller code, built from fabrictest/in-process commissioning scenarios where the wire allows it (passcode mismatch, closed window, BusyWithOtherAdmin, TableFull, FabricConflict, AuthFailure/NetworkNotFound, attestation test device, cancel, timeout), synthetic reports for the rest; the leak test of §D.3 (known passcode, Wi-Fi password, dataset with network key and PSKc, IPK — none appears in either variant, including the log capture); JSON golden for the schema; race-clean.
7. Register: an *Ahead of matter.js* row in `notes/parity/by_design.md` (marker: matter.js's per-step `{code, breadcrumb}` map only, `ControllerCommissioningFlow.ts:180-194`, and the PASE collapse `ControllerCommissioner.ts:504-510`, both from the note). Docs page under `docs/` (what is recorded, the two variants, the code catalogue), `mkdocs.yml` nav, CHANGELOG `[Unreleased]` `### Added`. `README.md` §API stability if the guard asks for the new package.
8. Guards: `make ci` green (cover floor for the new package, reachability/surface/apidiff snapshots regenerated with the diff read), `make race` included.

## Out of scope

Node side (PR-B), go-fabric-server, go-fabric-ui, release, tag.

## Rules

Opus implements; Fable reads the finished `by_design` row and every `// Mirrors` comment against the note before the PR. Decisions you take: append to `notes/review/wave-plan.md` § Kopplungsbericht → Angenommene Entscheidungen. Commit regularly with named paths (never `git add -A`). Do not push, do not open a PR. Report in the fixed shape: per § of this brief, guards with HEAD, differences, decisions, left out, questions, by_design candidates.
