# ADR 0039 — One preview level above the pin

- **Status**: Accepted (owner, 2026-12-29: the selectable preview beside the
  default 1.6.1, the overlay and its source, decision 8, the rule for gaps).
  Decisions 1 to 5, 9 and 11, and a test as a source in decision 6, are the
  design that follows, open to the owner's review
- **Date**: 2026-12-29
- **Related**:
  [ADR 0015 — the CHIP data model is read at test time](./0015-chip-data-model-read-at-run-time.md) (addendum of 2026-12-29),
  [ADR 0030 — the served surface is a value under policies](./0030-the-served-surface-is-a-value-under-policies.md) (decisions 3 and 5 amended),
  [ADR 0037 — spec over matter.js](./0037-spec-over-matterjs-when-a-certification-case-tests-it.md)

## Context

connectedhomeip serves Matter 1.7: at `043d5633` its revisions are the
SpecificationVersion `0x01070000`, data model 22 and interaction model 14
(`src/app/SpecificationDefinedRevisions.h`). matter.js, the source of this
module's schema, models 1.6.1 at `2fc8945be`
(`packages/model/src/common/Specification.ts:75`). No publication of 1.7 was
found on 2026-12-29.

The roadmap had 1.7 wait for matter.js. The owner wants a host to be able to
choose the version it serves, 1.6.1 or 1.7, before that.

The setting a host has, `surface.Policies.Level`, only looks down: below the
pin it removes optional elements, while cluster revisions, the
SpecificationVersion and the protocol revisions stay the pin's. A node that
says 1.7 needs all of them to move together.

## Decision

1. **One axis.** `surface.Policies.Level` also takes the preview level. There
   is no second switch: two settings could contradict each other.

2. **A level is a ceiling, the pin or the preview.** Below the pin, ADR 0030
   holds unchanged. The pin is the default (`""`). There is at most one
   preview level, the revision after the pin.

3. **The preview is a whole profile.** It decides together: the elements, the
   cluster and device type revisions, SpecificationVersion,
   DataModelRevision, the interaction model revision in every message, and the
   session parameters. The revisions come from one generated table by level;
   the interaction model revision becomes a value of the node and of the
   controller instead of a package constant.

4. **The sender follows the peer, the receiver is tolerant.** From
   interaction model 14 on a sender may leave out a SuppressResponse or
   TimedRequest that is false, and does so only toward a peer whose revision
   is known to be 14 or later, never in a group. A receiver reads an absent
   flag as false at every level, except in a group write, where an absent
   SuppressResponse counts as true, as today (matter.js
   `packages/node/src/node/server/InteractionServer.ts:410-413`).

5. **The level is fixed from `New` to `Stop`.** Peers learn it in the
   handshake. Persisted state an older level does not know is kept and not
   served, so moving up again finds it. ADR 0030 decision 6 announces
   the change of the surface to a paired controller; the data version of
   BasicInformation is raised as well when the versions it states change.

6. **The definitions of the preview are an overlay.** The matter.js snapshot
   stays the base and the only source of 1.6.1. `parity/preview/<level>.json`
   holds only what the preview changes. Its structure comes from
   connectedhomeip's ZAP XML
   (`src/app/zap-templates/zcl/data-model/chip/`), whose files carry an
   Apache-2.0 header; its description texts are never taken. What the ZAP XML
   does not carry comes from Apache-2.0 code or tests of connectedhomeip, each
   value with its line. An aspect the preview does not change keeps the base's
   value. Every ZAP file must carry the expected specification
   stamp or stand on a list with its reason.

7. **A gap is stated, not filled.** `internal/chipdm` compares the overlay
   with `data_model/<level>` at test time. A finding never supplies the value.
   Without an allowed source, a changed aspect of an existing element keeps
   the base's value and stands on a list the guard holds, with its reason; a
   new cluster, or an aspect that changes what goes over the wire, is
   withheld, and a device that needs it too (`ErrWithheld`).

8. **Groups stays complete.** At 1.7 the full Groups server reports revision
   4, as connectedhomeip's full implementation does
   (`src/app/clusters/groups-server/GroupsClusterImpl.cpp:201-207`).
   Revision 5 as connectedhomeip serves it refuses most group commands
   (`StubbedGroupsCluster.cpp:103-118`), which would shut out a controller
   without Groupcast. The certification case that compares the revision
   (TC-IDM-10.3) fails for it; it is a `by_design` entry. ADR 0037 does not
   apply: matter.js has no 1.7 model it could depart from.

9. **The preview is marked and promises no stability.** The report says so, a
   node logs it at the start, a user interface shows it. A change of the
   preview is announced in the CHANGELOG under "Preview" and is no break of
   the API.

10. **The preview dissolves at the pin lift.** Each part is a row of the
    *Ahead of matter.js* register. When matter.js models 1.7, its model
    replaces the overlay, its behaviour decides where the two differ (ADR 0037
    excepted), and 1.6.1 becomes a ceiling. A host's setting `"1.7"` keeps its
    meaning.

11. **The level is resolved once.** A node and a controller turn the level into
    the profile when they are built. A server asks the profile what holds and
    never compares a level or a version; a guard holds the code to it. The
    report states two values, the level chosen and the version the node
    advertises, because below the pin they differ: a node at level 1.4 still
    advertises the pin's version.

## Comparison

- **matter.js** has one revision a release and names single features ahead of
  it (`ForwardFeature`, `Specification.ts:95`). A node here moves as a whole,
  so what it advertises is consistent.
- **connectedhomeip's apps** fix the version when they are compiled. Here the
  host chooses at the start.
- **Before**, a level was a filter downwards. The preview adds the direction
  upwards under the same setting, and no host breaks.
- **The cut:** the module owns the mechanism, the table, the overlay and the
  report; the host owns the setting and the mapping of its devices; the user
  interface shows what the report says.

## Consequences

- Two sets of definitions are generated and tested; only what the preview
  changes is doubled.
- The certification families run at both levels on one harness image, which
  picks the data model by the node's SpecificationVersion.
- How a paired ecosystem reacts to a version that rises or falls is not
  measured; a test with a real one comes before any recommendation to users.

## Alternatives considered

- **Wait for matter.js.** No double work, and no version choice until then.
- **The ZAP XML alone.** It lacks the qualities nonvolatile, quieter and
  scene, most conformance of fields and the relational constraints, and is
  ahead of 1.7 in single clusters.
- **An extract of `data_model/1.7`.** Not allowed by its notice (ADR 0015).
- **A switch of its own for the preview.** Allows a level below the pin and a
  preview above it at once.
- **Every level a full profile.** The cleaner form: a level would mean the same
  below the pin and above it. It needs the behaviour of every old revision
  built and tested, which this module does not have.
