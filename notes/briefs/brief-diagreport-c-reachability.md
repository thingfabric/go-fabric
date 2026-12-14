# Brief C — reachability report, both roles (concept v14 §H row `reachability`, §I.1, §I.4, §I.5)

Branch `feat/pairing-report-node` (one PR for waves B–F, owner 2026-12-14), commits on top of the previous wave; worktree `../go-fabric-pairreport`. Release v0.40.0. Slow machine: targeted checks only (list in the lessons below); CI runs the full set.

## Read first (only these)

- `notes/reads/2026-12-14-fact-reachability-report.md` — the spec: §1 signals (both stacks, both roles), §2 fabric lifecycle, §3 catalogue as updated by **§7.7 final code names (authoritative)**, §4 probes, §5 secrets, §7 the closed gaps. Every reference statement takes its lines from this note.
- The frame and both pairing recorders as merged: `diagreport/`, `controller/diagreport*.go`, the node-side recorder from PR-B.
- Existing sources of the signals: `diagevent` ring and `controller/diagnostics.go` (sessions, reachability verdicts, ICD watch, `DiagnoseMDNS`), `client/peer` (contact attempts, address monitor), `im/` subscription server and client, `secure/` session table and resumption, `mdns/` responder and browser, the fabric table / OperationalCredentials server. Find call sites with `grep`; do not survey.

## Scope

1. Kind `reachability`, both roles. A rolling per-peer record (bounded ring per fabric on the node, per node on the controller) feeding a report on demand (`DiagnosticReport` for a fabric/node) and automatically on an offline transition (controller: node verdict unreachable; node: a fabric's subscriptions all lost and no Sigma1 within the max interval). Retention per kind as the frame does it.
2. Record what note §1/§7 names: subscriptions (negotiated intervals, last report/keep-alive, teardown reason, resubscribe attempts and backoff), CASE sessions (establish, resume, evict, peer close, idle/active intervals), MRP give-ups, operational DNS-SD (announce, goodbye, re-announce, address changes; queries seen where the responder can see them — otherwise the finding `mdns-queries-not-observable`), StartUp events (`peer-restarted`), ICD state (never probe a LIT ICD).
3. Fabric lifecycle (§2): AddNOC / UpdateNOC / RemoveFabric with the **accessing fabric** of the command (remover named; ecosystem via AdminVendorID / RCAC VendorID), fail-safe rollback, host call, reset — the references record none of it.
4. Classifier: the 16 node and 17 controller codes and 3 findings of §7.7; `host-no-ipv6` becomes a shared code like `cancelled`/`internal` (no second name). Each "likely" verdict is marked as such; the five stated ambiguities are written into the diagnosis, never guessed away.
5. Probes on demand (§4): empty-read liveness and alternate-address resolution (as matter.js `PeerAddressMonitor.ts`), operational resolve, and ours alone: multicast loopback, self-resolve of our own record, route check per interface, mDNS send result per interface (`mdns-send-failed`), clock plausibility. Findings in the frame's `Finding` shape.
6. Secrets/identifiers (§5): resumption secret, IPK, ICD key never; resumption id/MIC and Sigma1 destination id not recorded; DNS-SD instance name hashed whole, `_I` subtype, host names and the remover's node id hashed; IPs by class + salted token.
7. Facade: reuse the frame's `DiagnosticReports`/`DiagnosticReport`/`OnDiagnosticReport` with `kind=reachability`; one extra entry point if needed for "report for node/fabric X now" — choose the best shape and record it.
8. Behaviour gap found by the note (§7.1): our subscription server should end a subscription when its session closes, as matter.js does. Check our `im/` server; if it does not, do **not** change behaviour in this PR — add a `notes/parity/matter_behaviour_findings.md` entry with the note's lines.
9. Tests: classifier table over every code; site tests with fabrictest for subscription lost, peer restarted, session evicted, fabric removed by another admin / by itself, node unreachable with alternate address, mdns send failure (injected); leak test for the identifiers of §5; docs guide section; by_design register row extended; CHANGELOG.

## Lessons from PR-A/PR-B (apply up front)

Targeted `go test`, golangci-lint, gofumpt, vet (+ `GOARCH=386`) on touched packages; `go test ./script/loggercheck ./script/slogkeys ./script/docscheck ./clock`; `make reachability`, `make surface`, `make cite-report` (commit diffs; ratchets only when their tests ask); cover floors per touched package; facade aliases for public types; new identifier keys into the Public allow-list; no nil paths in tests that build config without logger/recorder. Named-path commits, no push, no PR; report in the fixed shape with every reference comment (file:line) for the Fable read.
