# ADR 0015 — The CHIP data model cross-check reads connectedhomeip at test time

- **Status**: Accepted
- **Date**: 2026-10-06
- **Related**:
  [`../chip-datamodel-crosscheck.md`](../chip-datamodel-crosscheck.md),
  [ADR 0011 — certifiability is a goal](./0011-certifiability-is-a-goal.md),
  [ADR 0013 — cluster definitions generated from the matter.js model](./0013-generated-cluster-definitions.md)

## Context

matter.js stays the source of the schema snapshot and of the cluster
definitions generated from it. The CSA's Python certification cases judge a
device against connectedhomeip's data model XML (`data_model/<version>/`),
derived from the specification by a different scraper. `internal/chipdm`
compares the whole snapshot — every cluster and device type — with that XML.

The comparison needs the XML. Two ways to provide it:

1. **Commit a reduced extract** of the XML under `internal/chipdm/testdata/`,
   so the check runs in every `go test ./...` with no checkout.
2. **Read a connectedhomeip checkout at test time**, as matter.js's own
   comparison does (`support/codegen/src/chipdm/chip-data-model.ts` fetches
   the XML into a cache and commits nothing of it).

Every `data_model` XML file carries a Connectivity Standards Alliance notice.
It grants use for the licensee's own internal purposes only, and the
licensee warrants, under (b), not to publish the file and, under (c), not to
change it or make a derivative work of it.

A structured extract of those files, committed to a public MIT-licensed
repository, is both a publication and a derivative work.

## Decision

Read at test time (2); commit nothing taken over from the XML: no file of it,
no extract and no list it enumerates. A finding of the comparison may name the
element's path and the two values that differ (amended 2026-12-23, below).

- The cross-check reads `data_model/<CHIP_DATA_MODEL_VERSION>` at the
  Makefile's `CHIP_TEST_IMAGE_COMMIT` from a connectedhomeip checkout:
  `GOFABRIC_CHIP_ROOT` (the variable the chip-tool harness reads), else
  `../connectedhomeip` beside the main checkout (found through git's common
  directory, so a linked worktree finds it too). It reads the pinned commit
  with `git archive`, so the checkout's HEAD and sparse set do not matter.
  The model lives in memory only.
- Without such a checkout the tests that need it skip, naming
  `make chiptool-setup` (which adds `data_model/<version>` to its sparse
  set). With `GOFABRIC_CHIP_REQUIRED=1` the skip is a failure.
- CI runs it in its own job (`ci.yml`, "chip data model cross-check"): a
  blob-filtered, depth-1 partial clone of the pinned commit with only
  `data_model/<version>` checked out (about 8 MB), cached by pin, then
  `make chipdm-check`, which sets `GOFABRIC_CHIP_REQUIRED`. Every other job
  sees no checkout; there the cross-check skips and the parser and comparer
  are held by unit tests on fixtures written for them.
- What is committed is this module's own analysis: the comparison code, the
  acknowledged-differences table (per entry only the element path, the two
  differing values, the class, the reason and a citation), small synthetic
  XML fixtures authored for the unit tests, and the generated report's
  counts, provenance and classified entries — never the model.

## Consequences

- A contributor without the checkout gets a skip, not a false green; CI
  never skips. `make chipdm-check` / `make chipdm-report` run it locally.
- A harness image bump (`CHIP_TEST_IMAGE_COMMIT`) or a new Matter revision
  (`CHIP_DATA_MODEL_VERSION`, held to the snapshot by
  `TestChipDataModelPins`) re-runs the comparison on the next CI run; what the
  new CHIP commit says differently surfaces as unexplained or stale table
  entries and as a diff of the report's generated block.
- Coverage differs between a run with and without the checkout (the
  cross-check's own path); the floor is set to the checkout-less number,
  which is what the coverage job measures.
- Nothing derived from connectedhomeip's data model is distributed with this
  module (`THIRD-PARTY-NOTICES.md`).

## Addendum 2026-10-30 — specification levels

ADR 0030 decision 5 adds a second use of the per-version data model:
the specification-level table the surface policy filters by
(`parity/levels/<level>.json`, `schema/levels_gen.go`). That table is
**not** derived from the XML. It is extracted from matter.js's tagged
releases, whose `Specification.REVISION` names the revision each tag
models (v0.13.0 = 1.4, v0.14.0 = 1.4.1, v0.16.0 = 1.4.2, v0.17.0 =
1.5.1, v0.17.9 = 1.6.0, v0.18.0 = 1.6.1), under Apache-2.0, by
`script/extract-levels-from-matter-js.ts`. The XML's role is
unchanged: `internal/chipdm` compares the level files with
`data_model/<level>` at test time, from the checkout, in memory, and
commits only the acknowledged-difference table. The decision above
— read at test time, commit nothing derived from the XML — holds for
the levels as for the pin.

## Amendment 2026-12-23 — what a finding may carry

The decision's sentence was "commit nothing derived from the XML", while the
list below it has always let an entry of the acknowledged-differences table
name the path and the two differing values. The sentence now says what the
list says: a finding is a result of the comparison, about one element, with
this module's class and reason. What stays out is what the XML enumerates,
whatever its form:

- the report counts the clusters CHIP marks provisional and does not name
  them; the test logs the names;
- an acknowledged difference of the specification levels says that the two
  sides differ and does not list which of CHIP's levels hold an element;
- a PICS slice (`internal/chiptool/testdata/pics*/`) holds the codes of what
  the endpoint has. The codes of everything else, which CHIP's parser reads
  out of the XML, are added inside the harness image for a run
  (`testdata/gen_pics.py`). `TestSlicesHoldOnlyWhatTheDeviceHas` and
  `TestNoFileListsCodesTheDeviceLacks` hold the tree to it.

## Addendum 2026-12-29 — a version in preview

[ADR 0039](./0039-matter-versions.md) has the cross-check also read
`data_model/<preview>` and compare it with the overlay of the version in preview.
The rule is the same: read at test time, in memory, nothing derived from the
XML committed. A finding shows that a value of the overlay differs; it is never
the source of the value.
