# Brief E — OTA and camera reports (concept v14 §H rows `ota`, `camera`; §I.3)

Branch `feat/pairing-report-node` (one PR for waves B–F, owner 2026-12-14), commits on top of the previous wave; worktree `../go-fabric-pairreport`. Release v0.40.0. Slow machine: targeted checks only; CI runs the full set.

## Read first (only these)

- `notes/reads/2026-12-14-fact-ota-camera-report.md` — the spec: §A OTA (statuses and their overloads, BDX, apply verification, consent, DCL), §B camera, §C secrets, **§D and §E (second and third pass, authoritative where they update A–C; §D.5/§E final code names: 15 `ota-*`, 16 `camera-*` incl. `camera-not-supported`, `camera-stream-in-use`, `camera-protocol-violation`)**. Every reference statement takes its lines from this note.
- The frame and recorders as merged; wave C's rolling ring and wave D's per-endpoint ring as patterns.
- This module's paths (note §D.4): the OTA event stream and `ProductCheckError` (`controller/ota.go`), `cluster/core/ota_provider.go`, the requestor side in `node/`, `bdx/` (`bdx.Error`, `bdx.StatusResponseError`), `controller/camera` (`IncompatibleError`, `PrivacyError`, `ExhaustedError`, end causes, SDP policy, UTC retry). Find with `grep`.

## Scope

1. **Fix first, own commit:** `cluster/core/ota_provider.go:507` logs the update token in hex under key `token` — remove the value from the log (log presence/length only) and add `token` to the secret keys of the capture. CHANGELOG `### Fixed` (an update token is a capability).
2. Kind `ota`, all roles the module plays (our provider, our node as requestor, the controller's update flow): one report per update attempt. Record the provider's **reason** beside every overloaded status (NotAvailable, Busy, Discontinue — today slog-only, §D.4 → step data), the DCL lookup itself (outcome, duration, 5 s timeout), BDX per transfer (blocks, bytes, idle time, StatusReport with its per-stack meaning §D.1–D.2), requestor state transitions and events (beware `bytesDownloaded` 0 in matter.js's DownloadError), consent state, apply verification by the three provider signals (§A), and the 6 h stuck-downloading pattern (`ota-peer-stuck-downloading`). ICD "asleep" is worded as likely.
3. Kind `camera` (controller): one report per stream session — SolicitOffer/ProvideOffer/answer/ICE/end with status and the module's typed errors and end causes, the TCP large-payload requirement (`camera-tcp-unavailable`), privacy/UTC conditions, offer-level codec checks. ICE and media state come from the host through the frame's section hook (`camera-host-not-reading` when the host supplies none). The camera classifier is a pure mapping from the module's typed errors and end causes (§E.5: our port covers every matterjs-server failure class); the signalling timeout is a timer the recorder adds itself (§E.6); `camera-time-not-set` is worded as an inference (§E.3).
4. Public variant (§C): never ICE Credential/Username, SDP bodies, SFrame/Push AV keys, update token bytes, metadata blobs; hashed: ImageURI, tokens' identity, candidate IPs (class and type kept), STUN/TURN hosts (scheme and port kept — decided), Push AV URL.
5. Tests: classifier tables for both kinds; site tests for OTA (no update vs. DCL unreachable, consent missing, BDX stall, version unchanged after apply) and camera (incompatible, privacy, exhausted, TCP unavailable, host section); leak test with a known update token, ICE credential and SDP.
6. Docs guide sections, by_design register row extended, CHANGELOG.

## Lessons from earlier waves (apply up front)

Targeted `go test`, golangci-lint, gofumpt, vet (+ `GOARCH=386`) on touched packages; `go test ./script/loggercheck ./script/slogkeys ./script/docscheck ./clock`; `make reachability`, `make surface`, `make cite-report` (commit diffs; ratchets only when their tests ask); cover floors per touched package; facade aliases for public types; new identifier keys into the Public allow-list; no nil paths in tests that build config without logger/recorder. Named-path commits, no push, no PR; report in the fixed shape with every reference comment (file:line) for the Fable read.
