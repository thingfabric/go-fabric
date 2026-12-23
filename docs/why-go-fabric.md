# Why go-fabric, and its relation to matter.js

go-fabric is a Go implementation of Matter that follows
[matter.js](https://github.com/matter-js/matter.js) as its reference
implementation. This page says what that means in the code, where the module
came from, and why it exists beside matter.js.

## What go-fabric takes from matter.js

The relation is a dependency, and the module states it plainly. Four things
come from matter.js, each with a fixed word for it:

| What | Word | Where it is visible |
| --- | --- | --- |
| The Matter data model — cluster and device-type definitions, ids, revisions, conformance, constraints, defaults, access | **extracted** from matter.js at a pinned commit and shipped embedded | [`parity/schema.json`](https://github.com/thingfabric/go-fabric/blob/main/parity/schema.json) (`matter.sourceCommit`); `schema/`, `cluster/spec/` and `device/` are generated from it |
| Behaviour — defaults, status codes, wire shape, ordering, what matter.js adapted to the ecosystems it was tested with (its [README](https://github.com/matter-js/matter.js/blob/effbe215178f50e654c72b67f8f1df3b32d4b258/README.md#compatibility-with-popular-ecosystems)) | **mirrored**; a comment names the matter.js file and function | `// Mirrors matter.js …` comments; the [parity contract](matter-parity-contract.md) |
| Tests | **ported** by meaning | the `*parity_matterjs_test.go` files; [`notes/parity/matterjs_tests.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/matterjs_tests.md) counts them against matter.js's test files at the pin |
| Several packages, among them `cluster/switch`, `controller/dcl` and the commissioner's NOC update | **a port of** a named matter.js file, function by function, with matter.js's comment sentences carried over where they explain the same step | the package doc or the file's comments name the matter.js source file; the commit is named where a citation carries line numbers |

What is this module's own: the architecture and the public API (the `node`
and `device` facades, the `contract/` ports a host implements, the
composition root in `bridge/`), the concurrency model, the protocol core
that came with the module's origin (`tlv/`, `im/`, the handshakes in
`secure/sigma`, `transport/mrp`), and the guards that hold the parity. No
matter.js source file is in the tree and the library is Go only; the
TypeScript in `script/` and `notes/parity/matter/` is this module's own
extraction and fixture tooling, run against a matter.js checkout.

Where go-fabric differs from matter.js, the difference is recorded rather
than left implicit: deliberate divergences and the cases where the module
goes beyond what matter.js implements are entries in
[`notes/parity/by_design.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/by_design.md),
and the narrow rule for following the specification over matter.js is
[ADR 0037](adr/0037-spec-over-matterjs-when-a-certification-case-tests-it.md).
Gaps that are not deliberate are tracked in
[`notes/parity/matter_behaviour_findings.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/matter_behaviour_findings.md).

## Licence and attribution

matter.js is Apache-2.0, and so is go-fabric since `v0.5.0`
([ADR 0023](adr/0023-apache-2-and-the-cla.md)). The
[`NOTICE`](https://github.com/thingfabric/go-fabric/blob/main/NOTICE) names
matter.js and the parts derived from it; matter.js's own `NOTICE` is
reproduced unchanged in
[`licenses/NOTICE-matter.js.txt`](https://github.com/thingfabric/go-fabric/blob/main/licenses/NOTICE-matter.js.txt);
[`THIRD-PARTY-NOTICES.md`](https://github.com/thingfabric/go-fabric/blob/main/THIRD-PARTY-NOTICES.md)
quotes its copyright line, "Copyright 2022-2026 Matter.js Authors". `NOTICE` and
`THIRD-PARTY-NOTICES.md` also name what is ported from connectedhomeip (joint
commissioning, the energy management and diagnostic logs servers, unit
tests) and from matterjs-server (the controller's camera and topology
packages), both Apache-2.0; connectedhomeip's `NOTICE` is reproduced in
[`licenses/NOTICE-connectedhomeip.txt`](https://github.com/thingfabric/go-fabric/blob/main/licenses/NOTICE-connectedhomeip.txt).
`v0.2.0` to `v0.4.0` were released under MIT. `THIRD-PARTY-NOTICES.md` and
the reproduced matter.js NOTICE were in the tree from the first commit;
`NOTICE` came with the licence change.

## Where it came from

go-fabric began as the Matter bridge inside
[OpenCCU-Loom](https://github.com/SukramJ/openccu-loom), a Go daemon that
brings Homematic and Homematic IP devices to MQTT, REST, a web UI and Matter,
including on small CCU hardware. Loom chose a Go implementation over running
matter.js beside the daemon: one runtime, no inter-process interface to
version, one security-patching pipeline
([Loom ADR 0012](https://github.com/SukramJ/openccu-loom/blob/main/docs/adr/0012-matter-pure-go-implementation.md)).
matter.js was its reference from the start. In September 2026 the Matter
stack was extracted into this module, and its scope has since grown to
Matter wherever matter.js implements it, with the device layer and the
controller role.

## Why it exists beside matter.js

For a Go program, matter.js means a second runtime and a process boundary.
go-fabric gives a Go host the same Matter behaviour in-process, behind a
typed API: a host supplies a device type and a handful of callbacks, builds
with `CGO_ENABLED=0`, and ships one binary. Its hosts today are OpenCCU-Loom,
go-fabric-server and go-ha2fabric. For a Node.js program, matter.js remains
the natural choice, and go-fabric does not try to replace it there.

What go-fabric adds is on the embedding side and in the guards: the port
contracts for a host, standing parity tests against matter.js and against
connectedhomeip's certification cases, and the registers that record each
deliberate difference and each known gap. On the wire it aims to behave as matter.js does.

## What flows back

Planned: comparing the two implementations closely turns up questions about
matter.js and connectedhomeip as well. They are collected with their evidence
in [`notes/upstream/`](https://github.com/thingfabric/go-fabric/tree/main/notes/upstream)
and will be offered to the maintainers of both projects, following their
contribution rules.

## Supporting matter.js

go-fabric would not exist in this form without matter.js. If this module is
useful to you, please consider supporting
[matter.js](https://github.com/matter-js/matter.js) and
[its contributors](https://github.com/matter-js/matter.js/graphs/contributors)
as well.
