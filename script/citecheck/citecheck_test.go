// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// The ratchet tests in this file check the COMMITTED drift.json and
// summary.md: that they parse, agree with each other, and that the number of
// drifted citations sits exactly on its ratchet. Like the reachability
// inventory's tests they do not re-run the check — that needs the matter.js
// clone; `make cite-check` and the cite-check CI job regenerate the
// artefacts and fail when they moved. The other tests run the collector and
// the checker against testdata/sample.go.txt and an in-memory tree.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// citecheckDriftRatchet is the number of citations the committed drift.json
// is allowed to list as drifted.
//
// It is an exact ratchet, checked in both directions on purpose, as
// reachabilityUnreachedRatchet is: growth has to be justified in the commit
// that raises it, and a drop has to be locked in by lowering it.
//
// Set to 266 by the first measurement, at matter.js 862ad75f (brief BD,
// 2026-10-18), after the wave's scripted corrections: 3 716 citations in
// 643 Go files, 1 762 of them drift-checked (their sentence names a name the
// cited file contains), 266 of those with no such name within ±15 lines of
// the cited range. Before the corrections the same rules measured 284. The
// number was measured, not tuned: no citation was edited to leave the list
// other than by the brief's rules, and five derived moves the review found
// wrong were left in place (and on the list) rather than applied. The goal
// is 0; each correction lowers it.
//
// 265 after brief BH-1: the report assembler's InteractionMessenger.ts
// citation moved to the lines that name what it mirrors.
//
// 262 after brief BV-1: the NativeSwitcher doc moved into the generator
// (levelcontroldef) and its LevelControlServer.ts:529-550 citation now names
// transition there and #turnOnForLevel at :597.
//
// 251 after review 2026-11 W6-reg-13: the drifted citations of
// bridge/securechannel.go (ExchangeManager.ts #sendCloseSession),
// cluster/core/general_commissioning.go (the PASE auto-arm),
// controller/client/fabricops.go (CommissioningClient.ts) and im/client.go
// (InteractionMessenger.ts) re-read and re-cited at the pin.
//
// 254 after phase 31: four citations of the IM tranche drift (drift.json
// names them: bridge/interaction_protocol_parity_matterjs_test.go,
// bridge/subscribe_dispatch.go, bridge/suppress_response_parity_matterjs_test.go,
// im/write.go); each is to be re-read at the pin and re-cited.
//
// 253 after phase 33's TLV root: the TlvStringTest.ts citation of
// tlv/codec_parity_test.go re-cited at the pin.
//
// 419 after the pin lift to db021da0 (#434, f24d83f1), up from 253: the
// bare citations resolve at the new pin and 166 of them drifted with it —
// a citation whose line moved without changing what it says drifts, and a
// lift moves many at once (notes/parity/pin-lifts.md). They are worked
// off as the files are touched.
//
// 418 after pin lift wave P2 (#431): the testSignerInfo citation of
// controller/attestation/store.go left with the built-in test CD signer.
//
// 416 after pin lift wave P4 (#433): the retransmissionRestartSaving and
// #recomputeConnectionState citations re-cited at db021da0.
//
// 413 after review II, phase 0: four citations re-cited at the pin with
// their fixes (bridge/im_gate.go, endpoint/dispatcher.go, node/node.go and
// its parity test) and one new one left on the ratchet.
//
// 410 after review II, phase 1: the citations the phase's fixes touched
// were re-read and re-cited at the pin (41 comments in 29 files).
//
// 404 after review II, phase 2, and 403 after phase 3: the citations each
// phase's fixes touched were re-read and re-cited at the pin.
//
// 406 after review II, phase 4: by file, citation and identifier, 40 rows
// of the committed list are gone with the phase's fixes and its five
// citation passes and 43 are new. Each of the 43 was read at the pin and
// its citation holds: the sentence names a word the cited range does not
// carry — the construct of a neighbouring citation, the function the range
// lies in, or a model name the source writes in another case.
//
// 380 after review II, phase 6a (unit secure): the #evictExcessSessionsFor
// citation of secure/operational/manager.go re-cited at the pin
// (R2-P6-doc-0116).
//
// 377 after review II, phase 6a wave 1: the drifting citation of
// groups/decode.go was rewritten with net's groups fixes, and the two of
// schema/fabric_scoped.go went with the hand-written tables the generated
// fabric-scope tables replaced.
//
// 374 after review II, phase 6b wave 1, two rows new and none gone. The
// rewritten addNOCRequest sentence of controller/commissioner/wire.go
// names AddNoc, which its cited line does not carry at the pin: that line
// is the addTrustedRootCertificate invoke, the addNoc invoke eleven lines
// below it (an off-pin citation, open for its re-cite). The cap comment of
// controller/dcl/certstore.go names GitHub for its second range; its
// first, the root loop, holds. The lines are in the raising commit.
//
// 343 after review II, phase 6b wave 3: a citation whose sentence spells a
// name in Go's form (AddNoc, IcacValue, OnOff) is kept when the cited file
// spells it in matter.js's lower camel case ("addNoc", icacValue, onOff)
// next to the cited line (lowerCamel). 31 rows go, among them
// controller/commissioner/wire.go's re-cited AddNoc sentence, whose line
// 1466 is the icacValue field of the addNoc invoke; none is new.
//
// 340 after review II, phase 6b wave 4, unit sec: a .ts file a sentence
// names without a line now takes the names nearest to it, as a bare part or
// another language's citation does (R2-P6-test-3202), so a name given for
// it no longer drifts the citation beside it. Three rows go —
// bridge/bridge.go (CloseSession, beside Session.ts),
// bridge/subscribe_dispatch.go (AttributeReadResponse, its own file named
// with its lines broken off) and cluster/levelcontrol/native.go
// (targetValue, beside Transitions.ts); none is new. Rows whose sentence
// now names its commit carry it in "at".
//
// 305 after the Fable wave-4 read applied (review II, phase 6b): the rows
// it corrected go, two heuristic rows come (client/interaction/server.go,
// cluster/spec/decode_value.go: a name the sentence gives for another
// part); none is a moved citation.
//
// 441 at the pin lift db021da0 → b25ed960: the pin moved, and every
// citation whose sentence names no commit is now read at b25ed960, where
// 448 drifted before the lift's re-cites (17 hard errors, the stale
// comments of the lift's P0 list); 441 after them. The remaining rows are
// citations into files the lift moved that their reconcile units (P1–P5)
// re-read, not new citations. 429 after wave P2b (E, A, B, K merged);
// 433 after its units I and F: four new rows whose sentence names the
// construct the cited range sits in, read at b25ed960 — writeValue
// (AttributeWriteResponse.ts:419) around :446-460, expectChunkedWrite
// (tc-idm-3.1-support.ts:119) around :158-162, listLongOctetString beside
// LONG_OCTET_STRING_ENTRY (unit-testing-cluster.ts:66-70), the describe
// LocalizationConfigurationServer of its test file; none is a moved line.
// 435 after P2b-F's follow-up: two rows naming writeValue
// (AttributeWriteResponse.ts:419) around its catch block :463-470, read.
// 434 after wave P3: one row fewer after P3-A's citation corrections in
// cluster/thermo (measured by make cite-report).
// 432 after wave P3b: the pinned re-reads of presets.go's
// setActivePresetRequest (:551-553) and subscription.go's activate()
// (:415/:433) leave the drift list (measured by make cite-report).
// 426 after wave P4-S: the DAV: lines of controller/attestation
// renumbered to DeviceAttestationValidator.ts at db91886c leave six rows
// (measured by make cite-report). 423 after P4b-C. 422 after P4b-REG:
// script.go's scripted applyDelay re-cited to InProcessControllerAdapter.ts
// :775-789 at b25ed960 leaves the list (measured by make cite-report).
// 420 after P5-C: the CloseSession cites of
// securechannel_close_parity_test.go and fabric_session_close_test.go
// re-read at b25ed960 leave two rows (measured by make cite-report).
// 415 after P5-A: controller/softwareupdate's cites re-pointed at b25ed960.
// 412 after P5-S: client/interaction/interaction.go's #network, #interactions and ClosedError cites re-read at b25ed960.
// 413 after R3-err-3053: cluster/core/vid_verification.go's cite of
// OperationalCredentialsServer.ts:485-488 at b25ed960, confirmed by
// fable-diff-g1 (statement 2), is drift only because its sentence names
// ConstraintError and the collector finds that name nearest at :453
// (measured by make cite-report).
// 411 after the run-4 fix PR's REG: thermostat_server.go's two cites
// re-read at b25ed960 (R4-doc-4280, verify-r4-pass3.md) leave the drift
// rows; bridge/bridge.go's #589 announce cite of ProtocolService.ts:290-296
// at b25ed960, confirmed by fable-diff-h11 (statement 4), is drift only
// because the collector finds addCluster nearest at :261 (measured by make
// cite-report).
// 410 after phase 8 wave 1's REG: client/peer/probe.go's InteractionMessenger
// cite re-read at b25ed960 (fable-read-a6-a8 A6 (b), :1019-1054) leaves the
// drift rows.
// 411 after phase 8's gate repair: client/peer/probe.go's "tracked, not
// awaited" cite re-pinned to InteractionMessenger.ts:1035-1048 at b25ed960
// (fable-read-reg-w1 stale pin (b)) is drift only because its sentence
// names StatusResponse and the collector finds that name nearest at :999
// (measured by make cite-report).
// 416 at the pin lift b25ed960 → db91886c (phase 9 P0): the changed
// upstream files move ten citations into the drift rows (client/interaction
// write.go, the write/invoke/report parity tests, client/peer/connection.go,
// client/handshake/case.go, controller/client/cluster.go,
// controller/attestation/policy_test.go, cluster/camera's requestor parity
// test) and four out of it; the P1 units that touch those files re-read
// them (measured by make cite-report).
// Phase 9 P1-G re-cuts cluster/camera's requestor citations to db91886c: 415.
// Issue 682 removes the deprecated surface and the citations on it: 411;
// its follow-up re-cuts secure/operational's peer-loss parity comments to
// db91886c: 408.
// The E18 integration (PR A part 2: device side, client stack, typed
// Secure Channel opcodes) leaves two GeneralStatusCode citations of
// client/exchange/manager.go and client/peer/connection.go out of the
// drift rows: 404 (measured by make cite-report).
// E8 (PR A part 2, B2) removes cluster/wire/modebase.go's
// mode-base.element.ts:44-56 and cluster/thermo/thermostat_server.go's
// thermostat-cluster.element.ts:322-323 drift rows: 402.
// The D9 fix round drops opcreds' free-standing ConstraintError paragraph,
// and with it its OperationalCredentialsServer.ts:247-252 drift row: 398.
// The B-2 review lifts bridge.go's fabric-close citations to db91886c,
// which closes its NodeSession.ts initiateForceClose drift row: 397.
// B-4a (#169) moves client.Config's AutoSubscribe and
// DefaultSubscription fields into the internal nodeSpec without their
// NetworkClient citations, which closes their two drift rows; B-3's
// security-path citations lifted to the pin close five more: 390.
// The C-S2 final citation read lifts transport/mrp/ack.go's
// MessageExchange.ts:428-433 to :514-523 at the pin, which closes its
// drift row: 389.
// Review wave C, charge 2 (C-B, C-U, C-G3, C-S3 on one branch): C-G3's
// IM server moves client/interaction/server.go's InteractionServer.ts
// onNewExchange citation off the drift rows, and the final citation read
// names handleRequest's `default` case in client/interaction/handler.go,
// which keeps its row out: 388 (measured by make cite-report on the
// charge-2 integration).
// Review wave C, charge 3 (C-K and C-G1 on one branch): C-K's
// BindingManager.ts entryKey citation in cluster/core/binding.go, lifted
// to the pin, closes its drift row — not a chip line, which citecheck
// does not count: 387 (measured by make cite-report on the charge-3
// integration).
// Review wave C, charge 4 (#28 rest): the ChangeType constants of
// cluster/core/access_control.go leave with their matter.js model
// citation, which closes its drift row: 386.
// #817 point 3: the SessionManager citation of client/peer/set.go moves
// to the pin, which closes its fabricFor drift row: 385.
// #822, the 138 reset comment blocks lifted to the pin (Fable,
// fable-822-blocks-1/2): four rows close at the lines Fable located —
// client/interaction/write.go (InteractionMessenger.ts, StatusResponse),
// cluster/thermo/thermostat_server.go (thermostat-cluster.element.ts,
// SetpointRaiseLowerModeEnum), mdns/records.go (MdnsTest.ts,
// expectMessage) and script/clustergen/hull.go (Datasource.ts,
// $Changed): 381 (measured by make cite-report).
// The pin lift db91886c → effbe2151: the 79 citations that drifted at the
// new pin re-read against both pins and re-ranged, named or labelled
// `at db91886c` (see citecheckOffPinRatchet): 369 (measured by make
// cite-report).
// binding/ moved to the pin effbe2151 (BindingManager.ts −16 between old
// :106 and :694) and the stale groupcast.go GroupcastServer.ts ranges
// re-cited (cert wave U1 F2/F3): 362 (measured by make cite-report).
// 246 after -moves: citations without a commit followed from the pin they
// were read at to effbe2151.
// Lower with the reading of the rows -moves left: ranges corrected at the
// pin, unit by unit.
const citecheckDriftRatchet = 171

// citecheckOffPinRatchet is the number of line citations checked at a
// matter.js commit other than the pin: their sentence names that commit
// (`at <sha>`, a sha opening or closing a parenthesis, "matter.js <sha>",
// "pin <sha>", "HEAD <sha>"), so they are
// measured there and not at the pin (R2-P6-test-3201, decision 123). The
// committed summary.md carries the count and the rows per commit; exact in
// both directions, as citecheckDriftRatchet: a new off-pin citation needs
// its justification in the commit that raises it, and a citation re-read
// and re-labelled at the pin lowers it in the same commit. The goal is 0.
// File-only mentions, bare line parts and chip citations at a commit other
// than the harness commit are counted in summary.md beside it, not held.
//
// 1216 at the first measurement, review II phase 6b wave 4, unit sec: 1327
// with the forms the collector learnt in the same change ("(0ceb202d, …",
// "matter.js 0ceb202d …"; 115 citations that read as the pin's before),
// less the unit's own rows re-read and re-labelled at db021da0. The cite
// unit counted 1211 at dd17ab06 in the old forms. 151 after the five
// wave-4 units; 122 after the Fable wave-4 read applied, with the forms
// of F3 (a sha closing a parenthesis after a comma, "pin <sha>",
// "HEAD <sha>") counted.
//
// 3946 at the pin lift db021da0 → b25ed960: the 3822 line citations
// labelled "at db021da0", checked at the pin until now, are checked at a
// commit other than the pin from this lift on, with no text changed; the
// other 124 are the earlier rows at older commits. Re-reading them at
// b25ed960 lowers the ratchet, unit by unit.
//
// 2889 after the scripted relabel of the same lift, by the whole-file
// rule: an "at db021da0" became "at b25ed960" only where every citation,
// bound bare part and file-only mention the collector binds to that one
// label (those whose commit moves when that label alone is rewritten)
// names a matter.js file byte-identical between the two commits (git diff
// --quiet) that resolves to the same path at b25ed960 — no range-identity
// shortcut, as a claim of absence reads the whole file. 1057 line
// citations relabelled (1001 labels in 499 Go files; 238 more in the
// registers); 2765 remain at db021da0: 2067 cite a file that changed
// upstream (130 files, most of them the Datasource, MessageExchange,
// ServerSubscription and ExchangeManager sources), 693 cite an identical
// file but share their label with a changed one or with a bare line part
// after a citation, whose file the collector does not carry (313 labels
// held by such a part alone), and 5 no longer resolve at b25ed960. A label
// binding no .ts file stays as written. The registers' 308 citations moved
// with the same rule; their ratchet did not move. P1-B (pin lift
// b25ed960, #5012) re-read and relabelled 37 more in the request-check
// files it rewrote (2728 at db021da0 remain). Wave P2b relabelled 10
// more at b25ed960 in the files its units touched (E, A, B); P2b-L2 one
// more (client/exchange/manager.go). The P2b register commit relabelled
// one more (controller/commissioner/fabric.go's MaxLabelLength). Wave P3
// relabelled 15 more at b25ed960 in the files its units touched (A 10, C 2,
// D 3). Wave P3c relabelled 27 more (units A, E, F and the register pass).
// Wave P4-S relabelled 12 more at db91886c: bridge/conn.go's eight
// ExchangeManager.ts citations and four in controller/attestation
// (validate.go 3, policy.go 1). Wave P5-C relabelled 3 more at db91886c
// (bridge/securechannel.go's CloseSession sender), its fix round 8 more
// (securechannel.go #deleteSession, bridge.go's two ExchangeManager.ts
// cites, the CloseSession tests, commissioning_window.go's
// PaseSessionCloser). Wave P5-B relabelled 3 more (controller/client
// fabricops.go, client/interaction/interaction.go, controller/client/node.go). Wave P5-A re-pointed controller/softwareupdate's
// cites at b25ed960. Wave P5-S re-pointed images.go's and interaction.go's remaining cites at b25ed960 (2675; images.go's checkForUpdate cite labelled at db021da0, its selection not yet the pin's).
// Wave P5-A2 moved checkForUpdate onto the pin's findApplicable selection and its cite to b25ed960 (2674).
// Wave P6-B relabelled im/subscription/manager.go's flush cites at b25ed960 (2668).
// Wave P6-C relabelled bridge cites at b25ed960 (2658).
// Review II run-3 fix close: node's Add/Replace/Forget Endpoint.ts cites
// re-pinned at b25ed960 per fable-diff-g5c/g5d/g5e (2655).
// Review II run-4 fix PR's REG: the cites re-read at b25ed960 by
// verify-r4-pass3.md and fable-diff-h11 note 6 (2653).
// Review II phase 8 wave 1's REG: the wave re-cited lines at b25ed960
// (measured by make cite-report: 2653 → 2650; which cites moved is not
// itemised) (2650).
// Phase 8's gate repair: the stale pins of fable-read-reg-w1 and
// fable-diff-a1 N7 re-cited at b25ed960 (measured by make cite-report:
// 2650 → 2641) (2641).
// 3372 at the pin lift b25ed960 → db91886c (phase 9 P0): the 2692
// citations labelled "at b25ed960" were checked at a commit other than the
// pin from this lift on; the scripted relabel by the same whole-file rule
// as the lift before (the helper of pin-b25ed960, re-run) rewrote 2292
// labels "at b25ed960" → "at db91886c" (1958 line citations, now at the
// pin); 734 stay at b25ed960 because a bound file changed upstream or a
// bare part binds no file. binding/manager.go's ClientGroupInteraction.ts
// range is re-cut to :33-81 (#5069 shortened the class by one line).
// Pin lift db91886c (review II phase 9): the units P1-A…F and P1-H/I re-read
// the citations their changes touch and relabel them at db91886c (client/peer
// Busy, ClusterDerivation.ts, SelectDefaultValue.ts, ClientStructure.ts, the
// Thermostat MSCH/TSUGGEST ones, the im request codecs, client/interaction's
// report interruption, the commissioner's cancel and expiry); the forward-gate
// citations are gone with the gate; P1-G moves the WebRtcTransportRequestorServer.ts
// citations of controller/serve.go, controller/camera and node/ from db021da0 to the pin: 3305 (measured after merging P1-G).
// Issues 664-667: controller.Trust's DclCertificateService citation moves
// from db021da0 to the pin: 3292. DefaultPairTimeout's CommissioningDiscovery.ts
// citation moves to the pin: 3291. Issue 668: node/reserve.go's Endpoint.ts
// citations move from b25ed960 to the pin: 3289.
// Issue 682 removes the deprecated surface and the citations on it: 3275.
// 3219 after the E18 integration (PR A part 2), measured by make
// cite-report. 3216 after E8 (B2) and the follow-up that cites
// client/discovery's Service.Resolve at the pin (measured by make
// cite-report).
// 3215 after O6 (ec46578fb). 3218 after #131 (ef249d06f): the bridge
// comment on the CommissioningComplete close carried its
// NodeSession.ts/Session.ts lines with their `at b25ed960` in one sentence,
// checked at that commit instead of as bare line parts; no citation was
// new. 3208 after the review of PR A: the Fable reads moved the citations
// whose lines hold at db91886c onto the pin (FailsafeContext.ts,
// Session.ts, GroupKeyManagementServer.ts, MessageCodec.ts,
// NodeSession.ts, ExchangeManager.ts, MessageChannel.ts, MessageExchange).
// 3184 after B7 (IM-Subject): the context-stamp helpers of im/fabric_context.go
// and their comments were removed, with the db021da0 lines they carried; no
// citation moved off the pin.
// 3173 after W10: the two Observable.ts :55/:70 citations in node/node.go and
// node/observers.go lifted to db91886c (fact-w2-b5).
// 3171 after the Fable read of W10: contract/description.go's
// CommandInvokeResponse.ts and node/observers.go's FabricManager.ts
// citations lifted to db91886c (fact-w10 marke 6, P14).
// 3150 after PR D fix 1: the AdministratorCommissioning, DeviceAttestationValidator
// and GeneralCommissioning citations that still named db021da0 lifted to the pin
// (fact-pr-d-w1, corrections a-h). 3144 after PR D wave 2: D5 and D6 lifted the
// BridgedDeviceBasicInformation and FailsafeContext citations they touched to the pin.
// 3138 after the PR D wave 3 last fix round: GeneralDiagnosticsServer.ts in
// cluster/core/general_diagnostics.go and Datasource.ts in node/nonvolatile.go lifted
// to the pin (fact-pr-d-w3-read, Gegenlese Fix-Runde (a) and the margin notes).
// 3126 after PR D wave 5 (D10b): the FailsafeContext.ts, OperationalCredentialsServer.ts,
// SessionManager.ts, Fabric.ts, AdministratorCommissioningServer.ts and
// administrator-commissioning.element.ts citations of cluster/core's
// operational_credentials*.go and administrator_commissioning.go lifted to the pin
// (fact-pr-d-w5 §9).
// 3117 after review wave B, PR B-2: the fabric-close citations of bridge.go
// (EmitFabricRemoved, CloseFabricSessions*) lifted to the pin (review of B-2, item 4).
// 3115 after review wave B, PR B-4a: Node.MaxPathsPerInvoke's
// PeerExchangeProvider and ClientInteraction citations in
// controller/client/interact.go lifted to the pin (Fable read of #758);
// 3110 with B-3's security-path citations lifted to the pin.
// 3106 after review wave C, PR C-S1: its fix round lifted citations in
// secure/sigma, bridge/handlers.go and client/handshake/server.go to the
// pin, four fewer off-pin (measured on the charge-1 integration).
// 3097 after review wave C, charge 2: C-G3's fix round lifted its
// reference lines to the pin (3106 -> 3102 on its branch), C-S3 moved
// snapshot.Vendor's and upperCodecs' citations with StaticVendors and
// lifted its fix round's pins, C-B's AllocateNumber and the final
// citation read lifted endpoint/allocate.go and
// controller/client/interact.go to the pin (measured by make cite-report
// on the charge-2 integration).
// 3088 after review wave C, charge 5 (C-E3): the Sigma1 dedupe citations
// of bridge.go (sigma1Replied) and securechannel.go lifted to the pin
// (fact-ce3 §1). 3087 with the change-wiring citation of subscribe.go
// moved from ThermostatServer.ts at db021da0 to the chain at the pin
// (fact-ce3 §2, judgement 6). 3083 after review wave C, charge 6: the
// defaultFabric citation of controller.go and the setLabel citation of
// controller/commissioner/fabric.go lifted to the pin (review C6 N8).
// 3079 with the pairing report: controller/commissioner/attestation/check.go
// cites DeviceAttestationValidator.ts at db91886c, the pin (Fable,
// fact-pairing-report).
// 2927 with #817 point 3: the matter.js citations of client/peer,
// client/discovery and controller/client/sqlstore read at the pin
// db91886c (Fable, fable-817-pins; measured by make cite-report).
// 299 with #822: the head citations lifted to the pin db91886c (Fable,
// fable-822-part1/part2/bare; block-identical ranges by script, a sample
// of 40 read), and the bare sub-citations of a sentence lifted with its
// head where the comment block cites one file only, or the sub follows its
// head directly, at the range the old lines stand at the pin (Fable review,
// rev/subs.py). The 138 comment blocks whose subs could not be lifted
// without a read were then read whole (Fable, fable-822-blocks-1/2: each
// bare sub bound to its file, its lines located at the pin) and lifted,
// all but this file's own history comment: 11 (measured by make
// cite-report). They stay at their old commit on purpose: the seven
// b25ed960 citations of the history comment above (lines 142-178), which
// record what a past step cited and where; the test port's head in
// controller/client/connection_state_address_parity_matterjs_test.go,
// which names the commit #4808's cases were added at (db021da0); and
// three in internal/chipdm/levels_acknowledged.go, which names the
// GetRelayStatusLogResponse of v0.13.0, v0.14.0 and v0.16.0, which the pin
// no longer has.
// 4915 with the pin lift db91886c → effbe2151: the citations not re-read
// at the new pin keep the commit they were read at (`at db91886c`, 4899 in
// the relabel commit), and the 79 that drifted at the lift were re-read —
// 70 re-ranged to effbe2151, six correct there already (labelled or
// named), and three whose cited behaviour changed at effbe2151
// (bdx/errors.go, bridge/handshake_retransmit_parity_matterjs_test.go,
// device/defaults_ports.go; five line citations in their sentences)
// labelled `at db91886c` until a Fable read (measured by make cite-report).
// 4908 with the Light unit's fixes of the pin lift: those three sentences
// rewritten to effbe2151 where Go now does what matter.js does, and the
// stale LevelControl citations of native.go and transitions.go re-read and
// relabelled at effbe2151 (measured by make cite-check).
// 4906 with the ThermostatSuggestions host-clock follow-up: two db91886c
// citations of the removed AttachMatterTime doc (#nodeOnline, the
// package doc) rewritten at effbe2151.
// 4904 with the certification wave's U5 findings fixes: the Identify
// Close and MatterClose docs' db91886c citations of [Symbol.asyncDispose]
// rewritten at effbe2151 (awaitsStop, IdentifyServer.ts:118-123,
// :134-138), measured by make cite-check.
// 4903 with cert wave U4 (U6 findings): the fixed-header rules of
// transport/message (MessageCodec.ts, cited at db91886c) re-ranged at
// effbe2151 when they moved into CheckFixedHeader.
// 4902 with the OTA requestor's failed query: diagreport's citation of
// matter.js's catch re-ranged at effbe2151 with the behaviour it explains.
// 4899 with the provenance unit: port statements name their source file
// without a line where they had cited it at db91886c.
// 4883 with cluster/core/identify.go re-read at effbe2151.
// 449 after -moves: the sentences whose cited text is the same at
// effbe2151, moved there. What is left is to be read: a text the lift
// changed, a line part whose file the sentence leaves open, a sentence
// comparing commits, a citation recorded as wrong.
// Lower with that reading. What stays off the pin says where a test port
// was taken from, compares commits, or waits for a change of the code.
const citecheckOffPinRatchet = 149

// offPinRowRE reads the off-pin row of summary.md.
var offPinRowRE = regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(offPinRow) + ` \| (\d+) \|$`)

func TestCitecheckOffPinOnRatchet(t *testing.T) {
	data, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatalf("read the committed summary.md: %v", err)
	}
	m := offPinRowRE.FindSubmatch(data)
	if m == nil {
		t.Fatal("summary.md carries no off-pin row (regenerate with make cite-report)")
	}
	n, _ := strconv.Atoi(string(m[1]))
	if n != citecheckOffPinRatchet {
		t.Errorf("summary.md counts %d line citations checked at a matter.js commit other than the pin, the ratchet is %d: a rise needs its justification in the commit, a drop lowers citecheckOffPinRatchet in the same commit", n, citecheckOffPinRatchet)
	}
	// The rows per commit add up to the count.
	sum := 0
	for _, row := range regexp.MustCompile("(?m)^\\| `([0-9a-f]+)` \\| (\\d+) \\| (\\d+) \\|$").FindAllSubmatch(data, -1) {
		k, _ := strconv.Atoi(string(row[2]))
		sum += k
	}
	if sum != n {
		t.Errorf("the off-pin rows per commit add up to %d, the count is %d", sum, n)
	}
}

func readDrift(t *testing.T) []driftEntry {
	t.Helper()
	data, err := os.ReadFile("drift.json")
	if err != nil {
		t.Fatalf("read the committed drift.json: %v (regenerate with make cite-report)", err)
	}
	var drift []driftEntry
	if err := json.Unmarshal(data, &drift); err != nil {
		t.Fatalf("drift.json does not parse: %v", err)
	}
	return drift
}

func TestCitecheckDriftOnRatchet(t *testing.T) {
	drift := readDrift(t)
	if got := len(drift); got != citecheckDriftRatchet {
		t.Errorf("drift.json lists %d drifted citations, the ratchet is %d: a rise needs its justification in the commit, a drop lowers citecheckDriftRatchet in the same commit", got, citecheckDriftRatchet)
	}
	sorted := sort.SliceIsSorted(drift, func(i, j int) bool {
		a, b := drift[i], drift[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Citation < b.Citation
	})
	if !sorted {
		t.Error("drift.json is not sorted by file, line and citation")
	}
	for _, d := range drift {
		if d.File == "" || d.Line < 1 || d.Citation == "" || d.Resolved == "" || d.Identifier == "" || d.Nearest < 1 {
			t.Errorf("incomplete drift entry %+v", d)
		}
	}
}

func TestCitecheckSummaryAgreesWithDrift(t *testing.T) {
	data, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatalf("read the committed summary.md: %v", err)
	}
	m := regexp.MustCompile(`\| \*\*Drift\*\* \| (\d+) \|`).FindSubmatch(data)
	if m == nil {
		t.Fatal("summary.md carries no Drift row")
	}
	n, _ := strconv.Atoi(string(m[1]))
	if got := len(readDrift(t)); n != got {
		t.Errorf("summary.md says %d drifted, drift.json lists %d", n, got)
	}
	pin, err := readPin(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "`"+pin+"`") {
		t.Errorf("summary.md was not measured at the pin %s", pin)
	}
}

// fakeTree is an in-memory matter.js tree.
type fakeTree map[string][]string

func (f fakeTree) files() []string {
	out := make([]string, 0, len(f))
	for p := range f {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (f fakeTree) content(p string) ([]string, error) {
	lines, ok := f[p]
	if !ok {
		return nil, fmt.Errorf("%s: missing", p)
	}
	return lines, nil
}

// file returns n filler lines with the given lines set (1-based).
func file(n int, set map[int]string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "  // filler"
	}
	for l, s := range set {
		out[l-1] = s
	}
	return out
}

func sampleTree() fakeTree {
	return fakeTree{
		"packages/core/src/Widget.ts":  file(70, map[int]string{1: "export class Widget {", 2: "  run() {}", 3: "  stop() {}", 60: "  runFast() {}"}),
		"packages/core/src/Gadget.ts":  file(40, map[int]string{1: "// knot", 2: "export class Gadget {", 30: "  #tie() {}"}),
		"packages/other/lib/Gadget.ts": file(5, nil),
		"packages/a/index.ts":          file(3, nil),
		"packages/b/index.ts":          file(3, nil),
		"packages/protocol/src/certificate/DeviceAttestationValidator.ts": file(40, map[int]string{30: "function idHex() {}"}),
	}
}

func sampleCitations(t *testing.T) []citation {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "sample.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	cites, _ := collectFile("sample.go", string(src))
	return cites
}

// expectation is testdata/expect.json: what sample.go.txt yields against
// sampleTree. The citation texts live there, not here, so the guard does
// not read them as the module's own.
type expectation struct {
	Citations []struct {
		Line     int      `json:"line"`
		Text     string   `json:"text"`
		Path     string   `json:"path"` // compared when set
		Bare     bool     `json:"bare"`
		Idents   []string `json:"idents"`
		Attached []string `json:"attached"`
		Shas     []string `json:"shas"`
	} `json:"citations"`
	Results map[string]string `json:"results"`
	Fixes   map[string]string `json:"fixes"`
	Owner   []string          `json:"owner"`
}

func readExpectation(t *testing.T) expectation {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "expect.json"))
	if err != nil {
		t.Fatal(err)
	}
	var e expectation
	if err := json.Unmarshal(data, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestCollect(t *testing.T) {
	wants := readExpectation(t).Citations
	got := sampleCitations(t)
	if len(got) != len(wants) {
		for _, c := range got {
			t.Logf("%d %s %v", c.Line, c.Text, c.Idents)
		}
		t.Fatalf("collected %d citations, want %d", len(got), len(wants))
	}
	for i, w := range wants {
		c := got[i]
		if c.Line != w.Line || c.Text != w.Text || c.Bare != w.Bare || w.Path != "" && c.Path != w.Path ||
			!slices.Equal(c.Idents, w.Idents) || !slices.Equal(c.Attached, w.Attached) || !slices.Equal(c.Shas, w.Shas) {
			t.Errorf("citation %d = line %d %q path %q bare %v idents %v attached %v shas %v, want %+v", i, c.Line, c.Text, c.Path, c.Bare, c.Idents, c.Attached, c.Shas, w)
		}
	}
}

func TestCheckAndDerive(t *testing.T) {
	e := readExpectation(t)
	tr := sampleTree()
	cites := sampleCitations(t)
	results := make([]result, 0, len(cites))
	for _, c := range cites {
		results = append(results, check(tr, c))
	}
	by := func(kind string) result {
		for _, r := range results {
			if fmt.Sprintf("%d %s", r.cite.Line, r.cite.Text) == e.Results[kind] {
				return r
			}
		}
		t.Fatalf("no result for %s (%s)", kind, e.Results[kind])
		return result{}
	}
	if r := by("basename"); r.rule != ruleBasename || r.drift == nil || r.drift.Nearest != 60 || r.drift.Occurrences != 1 || !r.attached {
		t.Errorf("basename: %+v, want attached drift to 60", r)
	}
	if r := by("exact"); r.rule != ruleExact || r.drift != nil || r.hard != "" || !r.checked {
		t.Errorf("exact: %+v", r)
	}
	if r := by("suffix"); r.rule != ruleSuffix || r.drift == nil || r.attached {
		t.Errorf("suffix: %+v, want unattached drift", r)
	}
	if r := by("ambiguous"); r.hard != errAmbiguous || len(r.candidates) != 2 {
		t.Errorf("ambiguous: %+v, want two candidates", r)
	}
	if r := by("beyond"); r.hard != errLine || r.length != 70 {
		t.Errorf("beyond: %+v, want beyond 70 lines", r)
	}
	if r := by("unnamed"); r.checked || r.hard != "" {
		t.Errorf("a citation without names is checked hard only: %+v", r)
	}
	// An alias resolves to the file it stands for, and its fix keeps the
	// alias (expect.json, "fixes").
	if r := by("alias"); r.rule != ruleExact || r.drift == nil || r.drift.Nearest != 30 || !r.attached {
		t.Errorf("alias: %+v, want an exact path with attached drift to 30", r)
	}

	sum := summarise("pin", results)
	if sum.citations != 21 || sum.files != 1 || len(sum.hard) != 4 || len(sum.drift) != 3 {
		t.Errorf("summary: %d citations, %d files, %d hard, %d drift; want 21, 1, 4, 3", sum.citations, sum.files, len(sum.hard), len(sum.drift))
	}
	// The two bare parts are checked and counted on their own: never a
	// citation, a hard error or a drift of the run.
	if sum.bare != 2 || sum.bareHard != 0 {
		t.Errorf("summary: %d bare parts, %d with a hard error; want 2, 0", sum.bare, sum.bareHard)
	}
	dir := t.TempDir()
	if err := writeArtefacts(dir, sum); err != nil {
		t.Fatal(err)
	}
	md, _ := os.ReadFile(filepath.Join(dir, "summary.md"))
	if !strings.Contains(string(md), "| **Drift** | 3 |") || !strings.Contains(string(md), "## Hard errors") {
		t.Errorf("summary.md:\n%s", md)
	}

	fixes, owner, err := derive(tr, results)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixes) != len(e.Fixes) {
		t.Errorf("fixes = %+v, want %v", fixes, e.Fixes)
	}
	for _, f := range fixes {
		if want := e.Fixes[fmt.Sprintf("%d %s", f.Line, f.Old)]; f.New != want {
			t.Errorf("fix %+v, want new %q", f, want)
		}
	}
	problems := make([]string, 0, len(owner))
	for _, o := range owner {
		problems = append(problems, fmt.Sprintf("%d %s %s", o.Line, o.Citation, o.Problem))
	}
	sort.Strings(problems)
	if !slices.Equal(problems, e.Owner) {
		t.Errorf("owner = %v, want %v", problems, e.Owner)
	}
	if err := writeFixes(filepath.Join(dir, "fixes.json"), tr, results); err != nil {
		t.Fatal(err)
	}
}

func TestResolveAndSuffix(t *testing.T) {
	tr := sampleTree()
	for _, tc := range []struct{ cited, resolved, rule string }{
		{"../matter.js/packages/core/src/Widget.ts", "packages/core/src/Widget.ts", ruleExact},
		{"matter.js/packages/core/src/Widget.ts", "packages/core/src/Widget.ts", ruleExact},
		{"core/src/Widget.ts", "packages/core/src/Widget.ts", ruleSuffix},
		{"Widget.ts", "packages/core/src/Widget.ts", ruleBasename},
		{"packages/core/Widget.ts", "", ruleExact},
		{"re/src/Widget.ts", "", ruleSuffix}, // suffixes end on a path element
	} {
		got, rule, _ := resolve(tr, tc.cited)
		if got != tc.resolved || rule != tc.rule {
			t.Errorf("resolve(%q) = %q, %s; want %q, %s", tc.cited, got, rule, tc.resolved, tc.rule)
		}
	}
	if got := uniqueSuffix(tr.files(), "packages/a/index.ts"); got != "a/index.ts" {
		t.Errorf("uniqueSuffix = %q", got)
	}
}

func TestOccurrencesLooseAndStrict(t *testing.T) {
	lines := []string{"interface BdxReceiveAccept {", "class ReceiveAcceptSchema {}", "  #tie = 1;", "  tie2"}
	if got := occurrences(lines, "ReceiveAccept", true); !slices.Equal(got, []int{1}) {
		t.Errorf("loose = %v, want the prefixed type", got)
	}
	if got := occurrences(lines, "ReceiveAccept", false); len(got) != 0 {
		t.Errorf("strict = %v, want none", got)
	}
	if got := occurrences(lines, "#tie", false); !slices.Equal(got, []int{3}) {
		t.Errorf("#tie = %v", got)
	}
	// Go's exported name is matter.js's lower-camel one: lowerCamel finds
	// "addNoc" and icacValue for AddNoc and IcacValue
	// (controller/commissioner/wire.go's citation of the addNoc invoke);
	// occurrences, which decides whether a citation is drift-checked, does not.
	invoke := []string{`command: "addNoc",`, "icacValue: this.ca.icacCert,", "readdNocx"}
	if got := lowerCamel(invoke, "AddNoc"); !slices.Equal(got, []int{1}) {
		t.Errorf("lowerCamel AddNoc = %v, want the invoke", got)
	}
	if got := lowerCamel(invoke, "IcacValue"); !slices.Equal(got, []int{2}) {
		t.Errorf("lowerCamel IcacValue = %v", got)
	}
	if got := occurrences(invoke, "AddNoc", true); len(got) != 0 {
		t.Errorf("loose AddNoc = %v, want none", got)
	}
}

func TestRunWithoutTheClone(t *testing.T) {
	code, err := run(filepath.Join("..", ".."), filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "none"), "", t.TempDir(), "")
	if code != 2 || err == nil {
		t.Errorf("run without a clone = %d, %v; want exit 2", code, err)
	}
	if code, _ := run(t.TempDir(), t.TempDir(), t.TempDir(), "", t.TempDir(), ""); code != 2 {
		t.Errorf("run without parity/schema.json = %d, want 2", code)
	}
}

// gitInit makes a one-commit repository in a temporary directory holding
// files and returns it with the commit id.
func gitInit(t *testing.T, files map[string]string) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &gitRepo{dir: dir}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "fixture"},
	} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := r.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return dir, strings.TrimSpace(string(out))
}

// TestCitecheckSecondTree pins the routing of brief M9-module §1: a
// sentence naming matterjs-server is checked against the second clone at
// its own `at <sha>` (a file absent from matter.js resolves), never at the
// matter.js pin; one naming no commit of it is a hard error; and without
// the clone the run is exit 2, as without matter.js.
func TestCitecheckSecondTree(t *testing.T) {
	// The fixture's citations are spelt in pieces: written whole, this
	// file's literals would be citations of the module itself.
	const ts = ".t" + "s"
	body := strings.Repeat("// line\n", 20)
	matter, pin := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: body})
	server, sha := gitInit(t, map[string]string{"packages/ws-controller/src/Foo" + ts: body})

	module := func(src string) string {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "parity"), 0o750); err != nil {
			t.Fatal(err)
		}
		schema := fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin)
		if err := os.WriteFile(filepath.Join(root, "parity", "schema.json"), []byte(schema), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		return root
	}
	good := fmt.Sprintf("package a\n\n// Mirrors matter.js Bar"+ts+":3.\n\n// After matterjs-server at %s, packages/ws-controller/src/Foo"+ts+":5.\n", sha[:8])
	root := module(good)
	out := t.TempDir()
	if code, err := run(root, matter, server, "", out, ""); code != 0 {
		t.Fatalf("run = %d, %v; want 0", code, err)
	}
	sum, err := os.ReadFile(filepath.Join(out, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| Citations | 2 |", "| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 1 |", "| **Hard errors** | 0 |"} {
		if !strings.Contains(string(sum), want) {
			t.Errorf("summary.md lacks %q:\n%s", want, sum)
		}
	}

	if code, err := run(root, matter, filepath.Join(t.TempDir(), "none"), "", t.TempDir(), ""); code != 2 || err == nil {
		t.Errorf("run without the matterjs-server clone = %d, %v; want exit 2", code, err)
	}

	noSha := module("package a\n\n// After matterjs-server, packages/ws-controller/src/Foo" + ts + ":5.\n")
	out = t.TempDir()
	if code, _ := run(noSha, matter, server, "", out, ""); code != 1 {
		t.Errorf("run with a matterjs-server citation naming no commit = %d, want 1", code)
	}
	if sum, _ := os.ReadFile(filepath.Join(out, "summary.md")); !strings.Contains(string(sum), errNoServerCommit) {
		t.Errorf("summary.md does not name %q:\n%s", errNoServerCommit, sum)
	}

	wrongTree := module(fmt.Sprintf("package a\n\n// After matterjs-server at %s, packages/a/src/Bar"+ts+":3.\n", sha[:8]))
	if code, _ := run(wrongTree, matter, server, "", t.TempDir(), ""); code != 1 {
		t.Errorf("a matter.js path cited as matterjs-server's = %d, want 1 (not found in the second tree)", code)
	}
}

// TestCitecheckOffPinCounts runs the tool over a module whose citations
// name a matter.js commit other than the pin in each form decision 123
// counts (R2-P6-test-3201, -3202): the line citation at the older commit
// is the one off-pin row of summary.md, under its commit; one naming the
// pin counts at the pin; the bare parts after a file named without a line
// are checked at that commit and counted beside it — one beyond the end of
// the file is no hard error of the run; and a chip citation at a commit
// other than the Makefile's harness commit is counted under its commit.
func TestCitecheckOffPinCounts(t *testing.T) {
	// Spelt in pieces, as in TestCitecheckSecondTree.
	const ts = ".t" + "s"
	matter, old := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: strings.Repeat("// line\n", 20)})
	r := &gitRepo{dir: matter}
	if err := os.WriteFile(filepath.Join(matter, "packages/a/src/Bar"+ts), []byte(strings.Repeat("// line\n", 21)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "pin"},
	} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := r.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	pin := strings.TrimSpace(string(out))
	const harness = "6170af8461b10b1766044122ac83332c6d00ab20"

	module := func(makefile bool) string {
		root := t.TempDir()
		files := map[string]string{
			"parity/schema.json": fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin),
			"a.go": "package a\n\n" +
				"// At the pin: Bar" + ts + ":3.\n\n" +
				"// Named: Bar" + ts + ":5 at " + pin[:8] + ".\n\n" +
				"// Older: Bar" + ts + ":4 at " + old[:8] + ".\n\n" +
				"// Parts: Bar" + ts + " at " + old[:8] + ": :6, :7 and :99.\n\n" +
				"// chip at 645b267a: Foo.cpp:12. chip at 6170af84: Foo.cpp:13.\n",
		}
		if makefile {
			files["Makefile"] = "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n"
		}
		for name, body := range files {
			p := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	dir := t.TempDir()
	if code, err := run(module(true), matter, filepath.Join(t.TempDir(), "none"), "", dir, ""); code != 0 {
		t.Fatalf("run = %d, %v; want 0: a bare part beyond the file is no hard error", code, err)
	}
	sum, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"| Citations | 3 |",
		"| Checked at their own `at <sha>`, the pin | 1 |",
		"| " + offPinRow + " | 1 |",
		"| `" + old[:8] + "` | 1 | 3 |",
		"| A .ts file named without a line part | 1 |",
		"| … whose sentence names another matter.js commit | 1 |",
		"| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 3 |",
		"| … checked at another matter.js commit | 3 |",
		"| … with a hard error at the commit it was checked at | 1 |",
		"| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 2 |",
		"| … at a commit other than the harness commit `6170af84` (Makefile CHIP_TEST_IMAGE_COMMIT) | 1 |",
		"| `645b267a` | 1 |",
		"| **Hard errors** | 0 |",
	} {
		if !strings.Contains(string(sum), want) {
			t.Errorf("summary.md lacks %q:\n%s", want, sum)
		}
	}
	if m := offPinRowRE.FindSubmatch(sum); len(m) < 2 || string(m[1]) != "1" {
		t.Errorf("offPinRowRE does not read the off-pin row of a written summary.md: %q", m)
	}

	dir = t.TempDir()
	if code, err := run(module(false), matter, filepath.Join(t.TempDir(), "none"), "", dir, ""); code != 0 {
		t.Fatalf("run without a Makefile = %d, %v", code, err)
	}
	if sum, _ := os.ReadFile(filepath.Join(dir, "summary.md")); !strings.Contains(string(sum), "not measured: the Makefile names no CHIP_TEST_IMAGE_COMMIT") {
		t.Errorf("summary.md without a harness commit:\n%s", sum)
	}
}

// citecheckRegisterRatchet is the number of citations in the parity
// registers (notes/parity/*.md) that do not resolve: the cited file is not
// in the tree at the commit the sentence is checked at, or lacks the cited
// lines (registers.json, written by `make cite-report`; review II,
// W6-reg-12). Exact in both directions, as citecheckDriftRatchet is: a new
// one fails, and a corrected one fails until the constant is lowered in
// the same commit. The goal is 0.
//
// 20 at the first measurement, at matter.js db021da0 (2026-11-13): 17 in
// by_design.md and 3 in the findings register; 8 "file not found", 7
// "ambiguous", 4 "line beyond end of file" and 1 "no matterjs-server
// commit"; 7 of them cite matterjs-server.
//
// 16 after review II, phase 4: four citations of by_design.md corrected
// with the phase's re-read of the register (13 left there, 3 in the
// findings register; 7 "file not found", 5 "ambiguous", 3 "line beyond end
// of file" and 1 "no matterjs-server commit").
//
// 15 after review II, phase 6b wave 4, unit sec: the collector reads a sha
// opening a parenthesis, so by_design.md's controller-diagnostics row
// ("matterjs-server (`0bd06f2`)") names its matterjs-server commit and its
// WebSocketControllerHandler citation resolves.
const citecheckRegisterRatchet = 15

func TestCitecheckRegistersOnRatchet(t *testing.T) {
	data, err := os.ReadFile("registers.json")
	if err != nil {
		t.Fatalf("read the committed registers.json: %v (regenerate with make cite-report)", err)
	}
	var entries []registerEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("registers.json does not parse: %v", err)
	}
	if got := len(entries); got != citecheckRegisterRatchet {
		t.Errorf("registers.json lists %d citations of the parity registers that do not resolve, the ratchet is %d: a new one is corrected in the register, a drop lowers citecheckRegisterRatchet in the same commit", got, citecheckRegisterRatchet)
	}
	sorted := sort.SliceIsSorted(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Citation < b.Citation
	})
	if !sorted {
		t.Error("registers.json is not sorted by file, line and citation")
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.File, registerDir+"/") || e.Line < 1 || e.Citation == "" || e.Error == "" {
			t.Errorf("incomplete register entry %+v", e)
		}
	}
}

// TestCitecheckRegisters runs the tool over a module with one register:
// a citation that resolves leaves no row, one beyond the file's end and
// one of a file the tree lacks are rows of registers.json — in a
// paragraph that wraps, a table row, a list item and a fenced block —
// and none of them is a hard error of the run or a citation of summary.md.
func TestCitecheckRegisters(t *testing.T) {
	// Spelt in pieces, as in TestCitecheckSecondTree.
	const ts = ".t" + "s"
	matter, pin := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: strings.Repeat("// line\n", 20)})
	root := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("parity/schema.json", fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin))
	write("a.go", "package a\n")
	write(registerDir+"/reg.md", strings.Join([]string{
		"# Register",
		"",
		"A paragraph that cites Bar" + ts + ":3 and wraps packages/a/",
		"src/Bar" + ts + ":4 over two lines.",
		"",
		"| ID | where |",
		"| --- | --- |",
		"| X | `Bar" + ts + ":99` |",
		"",
		"- an item citing Gone" + ts + ":1",
		"  and continuing",
		"",
		"```",
		"Bar" + ts + ":21",
		"```",
		"",
	}, "\n"))
	write("notes/other/unread.md", "Gone"+ts+":7 is outside the registers.\n")

	out := t.TempDir()
	if code, err := run(root, matter, filepath.Join(t.TempDir(), "none"), "", out, ""); code != 0 {
		t.Fatalf("run = %d, %v; want 0: a register's failure is not a hard error of the run", code, err)
	}
	data, err := os.ReadFile(filepath.Join(out, "registers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got []registerEntry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []registerEntry{
		{File: registerDir + "/reg.md", Line: 8, Citation: "Bar" + ts + ":99", Error: errLine},
		{File: registerDir + "/reg.md", Line: 10, Citation: "Gone" + ts + ":1", Error: errNotFound},
		{File: registerDir + "/reg.md", Line: 14, Citation: "Bar" + ts + ":21", Error: errLine},
	}
	if !slices.Equal(got, want) {
		t.Errorf("registers.json = %+v\nwant %+v", got, want)
	}
	sum, err := os.ReadFile(filepath.Join(out, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sum), "| Citations | 0 |") {
		t.Errorf("the register's citations are counted in summary.md:\n%s", sum)
	}
}

// unreadableTree lists a.ts but cannot read it: a lazy blob fetch failed.
type unreadableTree struct{}

func (unreadableTree) files() []string { return []string{"packages/x/src/a.ts"} }

func (unreadableTree) content(p string) ([]string, error) {
	return nil, fmt.Errorf("%w: %s: fetch failed", errEnv, p)
}

// TestUnreadableBlobIsNoVerdict: a listed file that cannot be read gives no
// hard error ("file not found") but the run's exit 2 (R2-P6-err-2812).
func TestUnreadableBlobIsNoVerdict(t *testing.T) {
	// The text is split so that citecheck does not collect it as a citation.
	r := check(unreadableTree{}, citation{File: "x.go", Line: 1, Text: "a" + ".ts" + ":3", Path: "a.ts", Lo: 3, Hi: 3})
	if r.hard != "" || !errors.Is(r.env, errEnv) {
		t.Errorf("hard %q, env %v; want no hard error and an environment error", r.hard, r.env)
	}
}

// TestCatFileOutOfStepStaysDead: after a read that left the batch pipe out
// of step, every later read fails with that error instead of taking the
// next object's bytes as its own; "missing" keeps the pipe in step
// (R2-P6-err-2812).
func TestCatFileOutOfStepStaysDead(t *testing.T) {
	c := &catFile{in: nopWriteCloser{}, out: bufio.NewReader(strings.NewReader(
		"a missing\nb blob 10\nsho"))} // the stream ends inside b: a failed fetch
	if _, err := c.show("a"); !errors.Is(err, errMissing) || c.dead != nil {
		t.Fatalf("missing: %v, dead %v", err, c.dead)
	}
	if _, err := c.show("b"); err == nil || c.dead == nil {
		t.Fatalf("short read: %v, dead %v", err, c.dead)
	}
	if data, err := c.show("c"); err == nil {
		t.Errorf("read after the pipe went out of step: %q", data)
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

// TestChipBoundPerFile: a Go file that cites connectedhomeip in one
// sentence binds every chip file its prose names (certification wave F1),
// also in a sentence without "chip"; a file of this repository, a file on
// a line of code outside a literal and a file of a Go file without any
// chip sentence are not bound. The names are spelt in pieces, so the
// guard does not read them as this file's own.
func TestChipBoundPerFile(t *testing.T) {
	const cpp, py, jsn = ".c" + "pp", ".p" + "y", ".js" + "on"
	root := t.TempDir()
	files := map[string]string{
		"a/a.go": "package a\n\n" +
			"// As connectedhomeip's Bound" + cpp + ":10 at 043d5633.\n\n" +
			"// The refusal follows Unkeyed" + cpp + ":20-24 at 043d5633.\n\n" +
			"// The vectors are testdata/vectors" + jsn + ", ours.\n\n" +
			"// The golden is chip-cases" + jsn + ".\n\n" +
			"var x = m.Load(\"Lit" + py + "\") + Code" + py + "\n",
		"a/testdata/vectors" + jsn: "{}",
		"b/b.go":                   "package b\n\n// The refusal follows Other" + cpp + ":5.\n",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, ments, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ments {
		if m.Kind == mentionChip {
			got = append(got, fmt.Sprintf("%s:%d %s %v byFile=%v", m.File, m.Line, m.Text, m.Shas, m.ByFile))
		}
	}
	sort.Strings(got)
	want := []string{
		"a/a.go:11 Lit" + py + " [] byFile=true",
		"a/a.go:3 Bound" + cpp + ":10 [043d5633] byFile=false",
		"a/a.go:5 Unkeyed" + cpp + ":20-24 [043d5633] byFile=true",
		"a/a.go:9 chip-cases" + jsn + " [] byFile=true",
	}
	if !slices.Equal(got, want) {
		t.Errorf("chip citations:\n got %q\nwant %q", got, want)
	}
}

// TestCitecheckChipTree: chip citations are resolved and checked in a
// connectedhomeip clone at the Makefile's harness commit — a line beyond
// the file and a name away from the cited lines are counted (chip.json),
// a file bound by the Go file that the tree lacks is dropped unless a chip
// sentence names it, a citation at another chip commit is not checked —
// and a clone without the harness commit is exit 2. Spelt in pieces, as
// in TestCitecheckSecondTree.
func TestCitecheckChipTree(t *testing.T) {
	const cpp = ".c" + "pp"
	body := strings.Repeat("// line\n", 34) + "void HandleFoo() {}\n" + strings.Repeat("// line\n", 5)
	chip, harness := gitInit(t, map[string]string{"src/app/Foo" + cpp: body})
	root := t.TempDir()
	files := map[string]string{
		"Makefile": "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n",
		"a.go": "package a\n\n" +
			"// chip's Foo" + cpp + ":35 (`HandleFoo`) at " + harness[:8] + ".\n\n" +
			"// chip's Foo" + cpp + ":2 (`HandleFoo`).\n\n" +
			"// chip's Foo" + cpp + ":99.\n\n" +
			"// chip: Short" + cpp + " is our name for it.\n\n" +
			"// As Short" + cpp + ":1 says.\n\n" +
			"// The vectors follow Gone" + cpp + ":3.\n\n" +
			"// chip at 6170af84: Foo" + cpp + ":5.\n\n" +
			"// The old server is Gone" + cpp + ":7 at 6170af84.\n",
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, ments, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) string { return "" }
	kept, sum, err := checkChip(chip, readHarness(root), ments, none)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range kept {
		if m.Kind == mentionChip {
			texts = append(texts, m.Text)
		}
	}
	if slices.Contains(texts, "Gone"+cpp+":3") || !slices.Contains(texts, "Short"+cpp+":1") || !slices.Contains(texts, "Gone"+cpp+":7") {
		t.Errorf("kept chip citations %q: want Gone:3 dropped, Short:1 and Gone:7 (a chip commit of the file) kept", texts)
	}
	if sum.dropped != 1 || sum.offHarness != 2 || sum.checked != 5 || sum.driftChecked != 2 || sum.noLine != 0 {
		t.Errorf("summary %+v: want 1 dropped, 2 off the harness, 5 checked, 2 drift-checked", sum)
	}
	hard := make([]string, 0, len(sum.hard))
	for _, h := range sum.hard {
		hard = append(hard, h.Citation+" "+h.Kind)
	}
	wantHard := []string{"Foo" + cpp + ":99 " + errLine, "Short" + cpp + " " + errNotFound, "Short" + cpp + ":1 " + errNotFound}
	sort.Strings(hard)
	sort.Strings(wantHard)
	if !slices.Equal(hard, wantHard) {
		t.Errorf("chip hard errors %q, want %q", hard, wantHard)
	}
	if len(sum.drift) != 1 || sum.drift[0].Citation != "Foo"+cpp+":2" || sum.drift[0].Tree != chipTreeName || sum.drift[0].Nearest != 35 {
		t.Errorf("chip drift %+v: want Foo:2 drifted, nearest 35", sum.drift)
	}
	other, _ := gitInit(t, map[string]string{"x": "y"})
	if _, _, err := checkChip(other, harness, ments, none); !errors.Is(err, errEnv) {
		t.Errorf("a clone without the harness commit: %v, want errEnv", err)
	}
	if _, s, err := checkChip("", harness, ments, none); err != nil || s.why == "" {
		t.Errorf("no clone: %v, %+v; want the check skipped with its reason", err, s)
	}
}

// The chip ratchets: chip.json's hard errors and drift at the harness
// commit (certification wave F1). Not hard errors of the run; a rise needs
// its justification in the commit, a drop lowers the ratchet in the same
// commit.
// 303 / 112 measured on the integrated certification-wave branch: one
// ambiguous citation gone (304 → 303); the three drifts merges had added
// (cluster/tls, examples/reference-bridge, internal/chiptool) were correct
// citations the drift heuristic could not anchor, now named by an
// identifier inside their cited lines.
// 303 / 92 with the provenance unit: the unit test ports of im and store
// cite the lines of TestCommandInteraction, TestReadInteraction,
// TestWriteInteraction and TestFabricTable at the harness commit.
// 293 / 92: the camera simulation's session descriptions cite the RFCs, no
// file outside connectedhomeip.
// 292 / 92 with ThreadBorderRouterManagement re-read at 043d5633: one
// ambiguous citation gone.
// 74 / 113 with the names the Go files give chip's files read
// (chipNames.resolve): 218 hard errors were a short name its Go file
// defines, a base name it writes out elsewhere, a file of this repository
// or of the harness image. 21 of the citations now resolved have drifted.
// 66 / 124 after -moves: ambiguous names written out once per Go file; 618
// more citations are at the harness commit and so checked.
// The reading of the rows -moves left lowers the first. The second grows
// where a citation moved to the harness commit is checked for the first
// time: each new row was read, and its lines hold the statement although no
// name of the sentence stands near them.
const (
	citecheckChipHardRatchet  = 33
	citecheckChipDriftRatchet = 129
)

func TestCitecheckChipOnRatchet(t *testing.T) {
	data, err := os.ReadFile("chip.json")
	if err != nil {
		t.Fatalf("read the committed chip.json: %v (regenerate with make cite-report)", err)
	}
	var a chipArtefact
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatalf("chip.json does not parse: %v", err)
	}
	if len(a.Hard) != citecheckChipHardRatchet {
		t.Errorf("chip.json lists %d chip hard errors, the ratchet is %d", len(a.Hard), citecheckChipHardRatchet)
	}
	if len(a.Drift) != citecheckChipDriftRatchet {
		t.Errorf("chip.json lists %d drifted chip citations, the ratchet is %d", len(a.Drift), citecheckChipDriftRatchet)
	}
	sum, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	for row, n := range map[string]int{chipHardRow: len(a.Hard), chipDriftRow: len(a.Drift)} {
		if !strings.Contains(string(sum), fmt.Sprintf("| %s | %d |", row, n)) {
			t.Errorf("summary.md's %s row does not say %d, chip.json's count", row, n)
		}
	}
}

// citecheckBareRatchet is the number of bare line parts (":12-14") that cite
// nothing a reader can open: no file stands before them in their paragraph,
// or the file or the lines do not exist (bare.json, counted per Go file).
// Exact in both directions, as citecheckDriftRatchet: a new one names its
// file. The goal is 0.
//
// 5080 at the first measurement: 4955 without a file, 30 with an unknown or
// ambiguous one, 95 beyond its end.
// 5090 after -moves: parts read at the harness commit for the first time.
// Lower with the reading of the rows -moves left.
const citecheckBareRatchet = 5019

func TestCitecheckBareOnRatchet(t *testing.T) {
	data, err := os.ReadFile("bare.json")
	if err != nil {
		t.Fatalf("read the committed bare.json: %v (regenerate with make cite-report)", err)
	}
	var s bareSummary
	if err := json.Unmarshal(data, &s.files); err != nil {
		t.Fatalf("bare.json does not parse: %v", err)
	}
	if got := s.findings(); got != citecheckBareRatchet {
		t.Errorf("bare.json counts %d bare line parts that cite nothing a reader can open, the ratchet is %d: a new one names its file, a drop lowers citecheckBareRatchet in the same commit", got, citecheckBareRatchet)
	}
	sum, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	if row := fmt.Sprintf("| %s | %d |", bareRow, citecheckBareRatchet); !strings.Contains(string(sum), row) {
		t.Errorf("summary.md lacks %q", row)
	}
}
