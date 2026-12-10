# Seams verdict — `internal/*seam*`

Read at `cb0801c49` (main), 2026-12-05. Read: the 14 `internal/*seam/*seam.go`
files, every assigning file, the call sites named below, ADR 0002, 0003, 0008.
Import facts are `go list -deps ./<pkg>` output at that commit (transitive).
Not read, so **unverified** wherever a verdict leans on it: the bodies behind
the hooks, `node`/`cluster/core` construction code, ADR 0033 (cited by
`internal/vocabseam/vocabseam.go:6`), the four consumer repositories.

## Corrections to the brief's premises

- **Count.** The brief states 24 variables, 21 taking `any`. The files carry
  **76** exported seam variables (bridgeseam 8, coreseam 2, dclseam 5,
  deviceseam 4, exchangeseam 5, fabrictestseam 12, facadeseam 7, nodeseam 4,
  sealseam 5, sessionseam 4, specseam 6, surfaceseam 1, udpseam 1,
  vocabseam 12); **61** erase a type of the implementing package to `any`
  (parameter, result, or — vocabseam's seven — the function value itself).
  Every one is tabled below.
- **ADR 0002 did not introduce this pattern.** Its "seam" is a testable gate
  inside `handleIMOpcode` (`docs/adr/0002-im-opcode-dispatch-seam.md:34-38`),
  and it *rejects* a seam that "would need type erasure (`any`) and lose the
  compile-time typing" (`:117-119`). ADR 0003 rejects test-only seams in
  security-critical code (`docs/adr/0003-sigma-resume-extraction.md:62-65`,
  `:82-83`). ADR 0008 mentions a seam only as a link to ADR 0006 (`:22`).
  None of the three decides the `internal/*seam` function-variable pattern;
  the reasons are in the package docs (first: `internal/bridgeseam/bridgeseam.go:14-23`).
  No ADR for the pattern was found in the three read.
- **Only one seam breaks an import cycle.** `specseam.LeaveSessionTurn`:
  `bridge` depends on `cluster/camera` (measured), so `cluster/camera → bridge`
  would cycle. For the other 75 the caller already imports the implementer
  (measured pairs: bridgetest→bridge, fabrictest→bridge/node/udp, node→bridge/
  cluster/core/device/secure/operational, controller/dcl→dcl,
  client/handshake→client/exchange, client/peer→client/exchange,
  controller→store/sqlstore, cluster/{camera,sensing,energy,alarmbase,boolcfg}→
  cluster/specserver, cluster/specserver→cluster/spec, surfacetest→surface).
  What they break is **visibility** (Go has no module-private level on a
  public type); the `any` comes from the seam's own back-edge: implementer
  imports seam to install, so seam cannot name the implementer's type.

## Can `any` become the concrete type?

Not in the seam variable's declaration — that is the back-edge cycle above
(stated in `bridgeseam.go:35-37`, `sessionseam.go:13-16`, `vocabseam.go:18-22`).
It can be confined, two ways, neither reintroducing a cycle:

- **R — one resolver per subject type.** The seam package declares a typed
  interface (or struct of typed funcs) over lower-package types and one hook
  `Of func(x any) (T, bool)`; the implementer satisfies it with an unexported
  adapter. One `any`, one `ok`, typed afterwards. Today each hook asserts on
  its own and each caller re-asserts the result
  (`node/security.go:1340-1344`, `fabrictest/net.go:159`,
  `surface/surfacetest/surfacetest.go:88-93`).
- **V — assert once at consumer init**, as `cluster/specserver/vocabseam.go:18-24`
  already does: the hook is held as `any`, the consumer asserts the full
  function type into an unexported typed var at package init; a mismatch
  fails the first test that links it.

Where the verdict is (a) or (b) the `any` disappears entirely.

## Table

Verdicts: **a** recut to a plain import · **b** typed shape, injected or public ·
**c** keep (with form R or V where `any` is involved).
"vis." = no import cycle between caller and implementer, visibility only.
T = `_test.go` callers only.

| Seam | Boundary broken | Setter | Callers | Verdict | Shape / reason |
| --- | --- | --- | --- | --- | --- |
| bridgeseam.CaseResponder | vis. node tests → bridge.CaseAdapter | bridge/seam.go:25 | T: node/case_resumption_after_update_internal_test.go:86 (8 uses) | c | Test read of adapter state; R: `bridgeseam.AdapterOf(a)` |
| bridgeseam.AckPumpTick | vis. bridgetest → bridge | bridge/seam.go:51 | bridge/bridgetest/bridgetest.go:61 | c | Test drive of one tick; R: `bridgeseam.Of(b)` |
| bridgeseam.ServeConn | vis. bridgetest → bridge | bridge/seam.go:33 | bridge/bridgetest/conn.go:42 | c | R, same resolver |
| bridgeseam.SubscriptionPersistence | vis. bridgetest → bridge | bridge/seam.go:63 | bridge/bridgetest/bridgetest.go:76 | c | R, same resolver |
| bridgeseam.UseListener | vis. fabrictest → bridge | bridge/seam.go:42 | fabrictest/device.go:261; T: bridge/memnet_bubble_test.go:86, node/stop_done_context_test.go:147 | b | Public "bring your own socket": a listener factory on bridge's config/port (`func() (*udp.Listener, error)`), with udpseam.NewListener made public. Owner decision: reverses `udpseam.go:9-11` |
| bridgeseam.SetCaseEstablishmentCompletion | vis. node → bridge.CaseAdapter (production) | bridge/case_seam.go:20 | node/security.go:1413; T: bridge/mutant_c4_decoders_w2b2b_test.go:118 | b | Public `CaseAdapter` completion callback, with the establishing install below: a host on `bridge` without `node` cannot build the establishing responder today (`bridgeseam.go:94-96`). Owner decision |
| bridgeseam.CaseHandshakeLifetime | vis. node → bridge (production) | bridge/case_seam.go:28 | node/security.go:1636; T: node/case_adapter_ttl_internal_test.go:26 | b | Public read-only `(*Bridge).CaseHandshakeLifetime() time.Duration`; any host with its own reaper needs the same bound |
| bridgeseam.WindowStateOf | vis. node → bridge.CommissioningWindow (production) | bridge/case_seam.go:35 | node/commissioning.go:453 | b | Public `(*CommissioningWindow).Snapshot()`; `WindowState` moves to bridge (it is built there already, bridge/commissioning_window.go:386-389) |
| coreseam.SetSpecificationVersion | vis. node → core.BasicInformation | cluster/core/seam.go:13 | node/root.go:184 (only when nodeseam marked the config, `coreseam.go:15-17`) | c | Testing-only knob; V |
| coreseam.ObserveICDRegistrations | vis. controller/client tests → core.ICDManagement | cluster/core/seam.go:23 | T: controller/client/icd_seam_parity_matterjs_test.go:25 | c | Test hook; V |
| dclseam.LedgerURLClient | vis. controller/dcl → dcl.Client (production) | dcl/seam.go:18 | controller/dcl/ledger.go:24 | c | Needs the client's unexported state; R: `dclseam.Of(c)` with typed methods. A public guarded-fetch method on `dcl.Client` would be (b) — unverified, download code not read |
| dclseam.HTTPClient | same | dcl/seam.go:22 | controller/dcl/ledger.go:28 | c | R, same resolver |
| dclseam.MaxResponseBody | vis., no `any` | dcl/seam.go:26 | controller/dcl/ledger.go:32 | a | Constant moves to a leaf `internal/dclguard` both import |
| dclseam.IsDestinationRefused | vis., no `any` | dcl/seam.go:27 | T: controller/dcl/guard_proxy_dial_test.go:45 (12 uses) | a | Sentinel error moves to `internal/dclguard`; callers use `errors.Is` |
| dclseam.SetTestGuard | vis. controller/dcl tests → dcl.Client | dcl/seam.go:28 | T: controller/dcl/helpers_test.go:495 | c | Test hook; R (`GuardConfig` moves with the guard to `internal/dclguard`) |
| deviceseam.Attach | vis. node → device (production); `ep any` is real polymorphism (`deviceseam.go:68-72`) | device/lifecycle.go:50 | node/aggregator.go:1617; T: device/composition_internal_test.go:37 | c | Already typed where it can be (`Host`, `deviceseam.go:24-66`); keeps "one way to add a device" (`:6-7`) |
| deviceseam.Composing | vis. node → device's composition lock | device/lifecycle.go:44 | node/lifecycle.go:52,56 | c | Typed. Lock-lending across packages; acceptable while Attach stays a seam |
| deviceseam.OwnSpec | vis. node → device | device/lifecycle.go:49 | node/setindex.go:77 | c | Typed predicate over `any` endpoint (legitimate) |
| deviceseam.AheadRows | vis., no `any` | device/lifecycle.go:43 | node/surface.go:71 | c | Typed; `node.AheadRows` is the one public answer (`deviceseam.go:91-94`) |
| exchangeseam.NotifyActivity | vis. client/peer tests → exchange.Session | client/exchange/seam.go:17 | T: client/peer/set_test.go:352 | c | Test hook; V |
| exchangeseam.NewEstablishingSecureSession | vis. client/handshake → client/exchange (production) | client/exchange/seam.go:22 | client/handshake/case.go:323, server.go:601 | c | Handshake is the one caller (`exchangeseam.go:31-32`); V removes the double erasure of `mgr, cfg any` → `any` |
| exchangeseam.ActivateSecureSession | same | client/exchange/seam.go:37 | client/handshake/case.go:355 | c | V |
| exchangeseam.CompleteSecureSessionEstablishment | same | client/exchange/seam.go:53 | client/handshake/server.go:567, :620 | c | V |
| exchangeseam.SendNotifyingTransmission | same | client/exchange/seam.go:42 | client/handshake/server.go:564 | b | `OnTransmitted func()` as a field of public `exchange.SendOptions`; the seam's own doc names it an option of the send options it mirrors (`exchangeseam.go:60-66`) |
| fabrictestseam.Advertiser | vis. module tests → fabrictest.Device | fabrictest/seam.go:24 | T: controller/pair_address_test.go:30 | c | R: `DeviceOf(d) DeviceParts{Advertiser, Endpoints}` — every result type is a lower package the seam imports already (`fabrictestseam.go:19-28`) |
| fabrictestseam.Endpoints | same | fabrictest/seam.go:30 | T: node/tls_test.go:89 | c | R, `DeviceOf` |
| fabrictestseam.Exchanges | vis. tests → fabrictest.Controller | fabrictest/seam.go:36 | T: node/bdx_mrp_delay_test.go:123, controller/client/… | c | R: `ControllerOf(c) ControllerParts` |
| fabrictestseam.Names | same | fabrictest/seam.go:42 | T: client/discovery/cancel_device_parity_matterjs_test.go:121 | c | R, `ControllerOf` |
| fabrictestseam.Peers | same | fabrictest/seam.go:48 | T: controller/client/peer_descriptor_parity_matterjs_test.go:55 (20 uses) | c | R, `ControllerOf` |
| fabrictestseam.Resumption | same | fabrictest/seam.go:54 | T: controller/client/client_node_parity_matterjs_test.go:527 | c | R, `ControllerOf` |
| fabrictestseam.Subscriptions | same | fabrictest/seam.go:60 | T: controller/client/client_event_notification_local_parity_matterjs_test.go:120 | c | R, `ControllerOf` |
| fabrictestseam.Peer | vis. tests → fabrictest.Pair | fabrictest/seam.go:66 | T: node/sessions_parity_matterjs_test.go:40 | c | R: `PairOf(p) Pair` (interface: Peer, Interaction, PASESession, Connect, Exchange) |
| fabrictestseam.Interaction | same | fabrictest/seam.go:67 | T: node/commissioning_window_lifetime_parity_matterjs_test.go:203 | c | R, `PairOf` |
| fabrictestseam.PASESession | same | fabrictest/seam.go:68 | fabrictest/pase.go:19 (own package); T: node/reported_session_parameters_parity_matterjs_test.go:85 | c | R, `PairOf` |
| fabrictestseam.Connect | same | fabrictest/seam.go:69 | fabrictest/wire.go:44 (own package); T: cluster/thermo/preset_helpers_parity_matterjs_test.go:255 | c | R, `PairOf` |
| fabrictestseam.Exchange | same | fabrictest/seam.go:72 | fabrictest/raw.go:14 (own package); T: node/system_set_wiring_test.go:140 | c | R, `PairOf` |
| facadeseam.SetOnCommissioningComplete | vis. node → core.GeneralCommissioning (production) | cluster/core/facade_seam.go:14 | node/root.go:261, :320 | b | Replace "public Set… + hidden facade slot" (`facadeseam.go:8-13`) by one public subscribing hook (`On…(fn) (remove func())`, run in registration order); node subscribes at construction, a host adds — one shape, no second slot |
| facadeseam.SetOnFabricRemoved | vis. node → core.OperationalCredentials (production) | cluster/core/facade_seam.go:24 | node/node.go:494 | b | Same observer shape |
| facadeseam.SetOnFabricUpdated | same | cluster/core/facade_seam.go:34 | node/node.go:498 | b | Same observer shape |
| facadeseam.SetTransitionHook | vis. node → bridge.CommissioningWindow (production) | bridge/facade_seam.go:9 | node/commissioning.go:144 | b | Same observer shape |
| facadeseam.SetOwedFabricEvent | vis. node → core.OperationalCredentials (production), facade-only slot (`facadeseam.go:40-49`) | cluster/core/facade_seam.go:44 | node/node.go:501 | c | Sequencing contract between node and the server, no host use stated; V/R |
| facadeseam.OwnFabricState | vis. node → bridge (production) | bridge/facade_seam.go:19 | node/node.go:497 | c | A host setting it without dropping the state itself would leak a removed fabric's state; not a public knob. R on the bridge resolver |
| facadeseam.WithACLWriteLock | vis. node → core.AccessControl (production) | cluster/core/facade_seam.go:54 | node/local_acl.go:34 | b | Public atomic operation on `AccessControl` (update a fabric's entries under the write lock) instead of lending the lock through a callback; whether one exists already is unverified |
| nodeseam.UseClientListener | vis. fabrictest → node.Config | node/seam.go:13 | fabrictest/device.go:403 | b | Same public socket-factory shape as bridgeseam.UseListener, on `node.ClientConfig` |
| nodeseam.UsePeerClient | vis. fabrictest → node.Node | node/seam.go:24 | fabrictest/device.go:422, :427; T: node/ota_live_test.go:265 | b | Same; the peer path's `Names`/`Listen`/factory become configuration |
| nodeseam.UseOTAHarness | vis. tests and the reference daemon → node.Config | node/seam.go:34 | examples/reference-bridge/main.go:599; T: controller/ota_e2e_test.go:65, node/ota_live_test.go:251 | c | TESTING ONLY by declaration (`nodeseam.go:39-44`); V. Note: a host outside the module cannot run the harness mode (`examples/reference-bridge/main.go:36`) |
| nodeseam.UseSpecificationVersion | vis. tests → node.Config | node/seam.go:44 | T: controller/client/icd_client_parity_matterjs_test.go:367 | c | TESTING ONLY; V |
| sealseam.RegistryDropEmptySealMark | vis. controller → sqlstore; no `any` | controller/client/sqlstore/seal.go:22 | controller/erase.go:78 | c | Typed; a step that must not be callable alone (`sealseam.go:13-18`) |
| sealseam.StoreResealTx | vis. controller → store; no `any` | store/seal.go:725 | controller/reseal.go:48 | c | Same; the model seam of the set |
| sealseam.StoreDropScrubOwed | same | store/seal.go:728 | controller/reseal.go:60 | c | Same |
| sealseam.RegistryResealTx | vis. controller → sqlstore; no `any` | controller/client/sqlstore/seal.go:23 | controller/reseal.go:51 | c | Same |
| sealseam.RegistryDropScrubOwed | same | controller/client/sqlstore/seal.go:26 | controller/reseal.go:60 | c | Same |
| sessionseam.OpenAt | vis. tests → operational.Manager | secure/operational/seam.go:28 | T: bridge (9 files, e.g. exchange_session_end_test.go:99), secure/operational/manager_session_id_lifecycle_test.go:33 | c | Deliberately out of reach (`sessionseam.go:18-24`); V |
| sessionseam.CloseEntry | vis. node → operational.Manager (production) | secure/operational/seam.go:39 | node/security.go:389, :1058, :1449 | b | Public `(*Manager).CloseEntry(*Entry) bool`: stricter than `Close(id)`, and any host that installs sessions has the same id-reuse race |
| sessionseam.OpenEstablishing | vis. node → operational.Manager (production) | secure/operational/seam.go:47 | node/security.go:1340 | b | Public install "establishing under a Stake" — it takes the stake, so it is not the bare-id install the seam doc excludes. Owner decision, with SetCaseEstablishmentCompletion |
| sessionseam.CompleteEstablishment | same | secure/operational/seam.go:62 | node/security.go:1453 | b | Public `(*Manager).CompleteEstablishment(*Entry) bool`, same decision |
| specseam.LeaveSessionTurn | **cycle**: cluster/camera → bridge, bridge → cluster/camera (transitive) | bridge/session_order.go:44 | cluster/camera/requestor.go:640 | a | Move the context key and `Leave(ctx)`/`With(ctx, release)` (bridge/session_order.go:40, :49-60) to a leaf `internal/sessionturn`; both import it; no mutable global, no nil check at the call site |
| specseam.SetAttributesStored | vis. cluster/camera → specserver.Server (production) | cluster/specserver/specseam.go:15 | cluster/camera/provider.go:355, requestor.go:364 | b | Folds into the public transaction below (store in the tx, update the own copy, commit tells). Whether the "under the server's lock" clause (`specseam.go:52-55`) survives that is unverified |
| specseam.Begin | vis. cluster/{alarmbase,boolcfg,energy,sensing} → specserver.Server (production) | cluster/specserver/specseam.go:22 | cluster/alarmbase/typed.go:76, boolcfg/typed.go:113, energy/evse_typed.go:74, sensing/occupancy.go:523 | b | Public `(*Server).Begin() *Tx` with a public Tx type: today the module's own servers can commit one host set once and a third-party server on the same public runtime cannot. Owner decision: reverses `specseam.go:27-30` |
| specseam.SetAttributesIn | same | cluster/specserver/specseam.go:28 | cluster/alarmbase/alarmbase.go:406, sensing/occupancy.go:469, boolcfg/boolcfg.go:304, energy/devicemanagement.go:484 | b | `Tx.SetAttributes(origin, values)` |
| specseam.MarkChangedIn | same | cluster/specserver/specseam.go:35 | cluster/sensing/occupancy.go:471 | b | `Tx.MarkChanged(ids...)` |
| specseam.MarkQuietChangedIn | same | cluster/specserver/specseam.go:42 | T only: cluster/specserver/set_one_commit_test.go:115 — no production caller found | b | `Tx.MarkQuietChanged(id)`; until then it is a seam without a production user |
| surfaceseam.WithProfiles | vis. surfacetest → surface.Policies | surface/profile.go:288 | surface/surfacetest/surfacetest.go:88 | c | Test injection; V. The variable is overwritten by a test (surface/surfacetest/withprofiles_test.go:27-28) — the cost of a mutable global |
| udpseam.NewListener | vis. fabrictest → transport/udp | transport/udp/listener.go:179 | fabrictest/net.go:159; T: bridge/memnet_bubble_test.go:70, controller/diagnostics_site_test.go:216 | b | Public `udp.NewFromConn(PacketConn) *Listener`, `PacketConn`/`Handled` public in udp: accept-an-interface constructor, also the entry for a pre-bound or userspace socket. Owner decision: reverses `udpseam.go:9-11` |
| vocabseam.Held | vis. cluster/specserver → cluster/spec unexported helper | cluster/spec/vocabseam.go:11 | cluster/specserver/vocabseam.go:18 | c | Already form V; the model for the others. Signature names spec types, so no leaf package can hold it |
| vocabseam.Stored | same | cluster/spec/vocabseam.go:12 | cluster/specserver/vocabseam.go:19 | c | V |
| vocabseam.Arg | same | cluster/spec/vocabseam.go:13 | cluster/specserver/vocabseam.go:20 | c | V |
| vocabseam.LHSOf | same | cluster/spec/vocabseam.go:14 | cluster/specserver/vocabseam.go:21 | c | V |
| vocabseam.RHSOf | same | cluster/spec/vocabseam.go:15 | cluster/specserver/vocabseam.go:22 | c | V |
| vocabseam.CheckElementIDs | same | cluster/spec/vocabseam.go:16 | cluster/specserver/vocabseam.go:23 | c | V |
| vocabseam.FeaturesOnly | same | cluster/spec/vocabseam.go:17 | cluster/specserver/vocabseam.go:24 | c | V |
| vocabseam.NullValue | same; typed | cluster/spec/vocabseam.go:19 | cluster/specserver/vocabseam.go:26 | c | Depends on spec's unexported `nullable` (cluster/spec/vocabseam.go:20) |
| vocabseam.NullableType | same; typed | cluster/spec/vocabseam.go:27 | cluster/specserver/vocabseam.go:27 | c | Same dependency (unverified: definition not read) |
| vocabseam.Underlying | vis.; signature names no spec type | cluster/spec/vocabseam.go:18 | cluster/specserver/vocabseam.go:25 | a | Leaf `internal/…` package imported by both — **if** the body names no spec type (unverified, body not read) |
| vocabseam.BitWidth | same | cluster/spec/vocabseam.go:28 | cluster/specserver/vocabseam.go:28 | a | Same condition |
| vocabseam.FabricIndexFieldID | same; a constant | cluster/spec/vocabseam.go:29 | cluster/specserver/vocabseam.go:30 | a | Same condition |

Tally: **a 6 · b 21 · c 49** (76).

## Recommendation

1. The mechanism is sound for what it is mostly used for: 28 of the 76 are read only by tests, the test-support packages (bridgetest, fabrictest, surfacetest) or, for one, the reference daemon, and a module-private hook is the only way to keep those off public types. Keep it (c) — but not in its present form.
2. The form is below the bar: 61 type-erased hooks, each with its own "not a X" branch and most callers asserting the result back, are 61 places where the compiler checks nothing. Adopt one form module-wide: resolver per subject (R) or assert-once (V, already in `cluster/specserver/vocabseam.go`). No `any` past one line per consumer.
3. The 21 (b) rows are the architectural finding: production code in `node`, `client/handshake` and the `cluster/*` servers reaches behaviour through a private door that an embedder composing `bridge`, `secure/operational` or `cluster/specserver` directly cannot open. For a public API "designed for the unknown embedder" that is a two-class API. Each (b) group is a typed public shape that is also the better design on its own: observer hooks instead of two slots, a transaction on `specserver.Server`, the establishing-session install, an injected socket.
4. Four (b) groups reverse recorded decisions (socket factory, establishing sessions, specserver Tx, hook slots) and are the owner's to take; the read-only getters, `CloseEntry` and `OnTransmitted` are not contentious.
5. This is the best architecture in my judgement; the alternative "sealed public method taking an internal token type" gives full typing but puts uncallable methods into every public godoc, which the bar excludes.

## Migration sketch, in order

1. `specseam.LeaveSessionTurn` → `internal/sessionturn` (the one real cycle; no API change).
2. `internal/dclguard` for the constant and the sentinel; conditional leaf move of the three vocabseam helpers after reading their bodies.
3. Convert the remaining (c) hooks to R/V, one seam package per commit; delete the `ok bool` results and the callers' re-assertions. fabrictestseam 12 → 3, bridgeseam test hooks → 1 resolver.
4. Uncontentious (b): `Bridge.CaseHandshakeLifetime`, `CommissioningWindow.Snapshot`, `Manager.CloseEntry`, `SendOptions.OnTransmitted`. CHANGELOG `### Added`.
5. Owner wizard, one step each: observer hooks (facadeseam ×4 + ACL operation); injected socket (udpseam, bridgeseam.UseListener, nodeseam ×2); establishing-session API (sessionseam ×2, bridgeseam.SetCaseEstablishmentCompletion); `specserver` transaction (specseam ×5).
6. After each step: `make ci` (apidiff, reachability and docscheck's `internal/` list move), consumers grepped in all four repositories for the changed public hooks.
