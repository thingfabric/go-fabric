# ADR 0039 — Matter versions: the current one and its predecessor, complete

- **Status**: Accepted (owner, 2026-12-29: complete versions instead of
  filters, the version apart from the level, the support policy, a version the
  host always names, a preview from an overlay and its source, decision 9, the
  rule for gaps). Decisions 3, 5 and 11, the names, the notice period in
  decision 2 and a test as a source in decision 7 are the design that follows,
  open to the owner's review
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
(`REVISION`, `packages/model/src/common/Specification.ts:75`). No publication of 1.7 was
found on 2026-12-29.

A Matter version is three things that fit together: the protocol, the device
types and the clusters, the last two with a revision of their own each. A
controller relies on the fit. Apple Home was observed to abort when it did not
know a device type at the revision it was told, and when it met a cluster it
did not know ([observations](../matter-ecosystem-observations.md), 2026-05-31,
no log kept). How Google Home and Alexa react is not measured.

The setting a host has, `surface.Policies.Level`, removes optional elements a
level does not know. Cluster revisions, the SpecificationVersion and the
protocol revisions stay those of the newest version. Such a node corresponds
to no version as a whole. If the module moved to 1.7 and left 1.6 to that
setting, a host that wants 1.6 would tell its controllers the revisions of 1.7.

## Decision

1. **The version and the level are two settings.** The version says what the
   node is: `surface.Policies.Version`, a line such as `"1.6"` or `"1.7"`,
   served at the newest patch the module implements. The level,
   `surface.Policies.Level`, stays what it is, a limit on optional elements
   within the version, for a controller that does not cope with them. A level
   above the version is refused.

2. **The current version and its predecessor are complete.** This is the
   support policy. *Complete* is shown, not claimed: own definitions, no open
   gap, the certification families green at that version. The current version
   is the newest that is complete; a preview does not count. When a version
   becomes current, the one before the predecessor leaves, which the CHANGELOG
   announces at least one minor release ahead; it remains available as a
   level. The policy begins with 1.6; no version before it is built up again.

3. **A version is a whole profile.** It decides together: the elements, the
   cluster and device type revisions, SpecificationVersion,
   DataModelRevision, the interaction model revision in every message, and the
   session parameters. The revisions come from one generated table by version;
   the interaction model revision becomes a value of the node and of the
   controller instead of a package constant.

4. **One code, facts by version.** There is no second copy of a cluster. The
   version is turned into the profile once, when a node or a controller is
   built; a server asks the profile what holds and never compares a version or
   a level, and a guard holds the code to it. Behaviour differs only where the
   specification changed it.

5. **The sender follows the peer, the receiver is tolerant.** From
   interaction model 14 on a sender may omit SuppressResponse and TimedRequest
   while they are false, and does so only toward a peer whose revision
   is known to be 14 or later, never in a group. Senders follow this rule on
   their own; `OmitFalseFlags` is a caller's explicit claim about its
   receivers and still leaves the flags out, groups included. A receiver
   reads an absent flag as false in every version, except in a group write,
   where an absent SuppressResponse counts as true, as today (matter.js
   `handleWriteRequest`,
   `packages/node/src/node/server/InteractionServer.ts:410-413`).

6. **The host always names the version.** There is no default: a node or a
   controller built without one is refused with an error that lists the
   versions the module serves, as a missing port is. So an update of the
   module never moves a node to another version; within the line it may bring
   a newer patch, which the CHANGELOG states. The module offers the versions it
   serves, each with its state, complete or preview, for a host that leaves the
   choice to its user; a default for that user is the host's. A version that has
   left the support is refused the same way, and the host decides what its
   nodes move to.

   A device is composed when it is built, before a node has it, so its
   options carry the same policies value and with it the version. Without one
   the device is refused, and a node refuses a device of another version, as it
   does one of other policies today (ADR 0030 decision 4). A host states the
   value once and passes it on.

   The version is fixed from `New` to `Stop`. The store records it only to
   notice a change, which raises the ConfigurationVersion (ADR 0030
   decision 6) and the data version of BasicInformation. Persisted state a
   version does not know is kept and not served.

7. **The definitions of the preview are an overlay.** The matter.js snapshot
   stays the base and the only source of 1.6. `parity/preview/<version>.json`
   holds only what the preview changes. Its structure comes from
   connectedhomeip's ZAP XML
   (`src/app/zap-templates/zcl/data-model/chip/`), whose files carry an
   Apache-2.0 header; its description texts are never taken. What the ZAP XML
   does not carry comes from Apache-2.0 code or tests of connectedhomeip, each
   value with its line. An aspect the preview does not change keeps the base's
   value. Every ZAP file must carry the expected specification
   stamp or stand on a list with its reason.

8. **A gap is stated, not filled.** `internal/chipdm` compares the overlay
   with `data_model/<version>` at test time. A finding never supplies the value.
   Without an allowed source, a changed aspect of an existing element keeps
   the base's value and stands on a list the guard holds, with its reason; a
   new cluster, or an aspect that changes what goes over the wire, is
   withheld, and a device that needs it too (`ErrWithheld`).

9. **Groups stays complete.** At 1.7 the full Groups server reports revision
   4, as connectedhomeip's full implementation does
   (`GroupsClusterImpl::ReadAttribute`,
   `src/app/clusters/groups-server/GroupsClusterImpl.cpp:201-207`).
   Revision 5 as connectedhomeip serves it refuses most group commands
   (`StubbedGroupsCluster::InvokeCommand`,
   `src/app/clusters/groups-server/StubbedGroupsCluster.cpp:103-118`), which would shut out a controller
   without Groupcast. The certification case that compares revisions
   (TC-IDM-10.3) does not judge it in the harness: the run carries the
   arguments of connectedhomeip's CI, which set
   `ignore_in_progress_test_event_only_disallowed_for_certification_and_sve`
   (`src/python_testing/TC_DeviceConformance.py:35`, and the same in its other
   run blocks), and
   with that argument the case leaves Groups and five more clusters out of the
   comparison
   (`src/python_testing/matter_testing_infrastructure/matter/testing/device_conformance_tests.py:306-311`
   `in_progress_revisions`, `:323-324` `ignore_revisions`). Without the argument, which is the case's default
   (`TC_DeviceConformance.py:129-132` `test_TC_IDM_10_3`), revision 4 is compared with the
   revision 1.7 gives Groups and is expected to fail; that run has not been
   made. It is a `by_design` entry. ADR 0037 does not
   apply: matter.js has no 1.7 model it could depart from.

10. **A new version is a preview first.** The report says so, a node logs it
    at the start, a user interface shows it, and it promises neither
    completeness nor stability; a change is announced in the CHANGELOG under
    "Preview" and is no break of the API. It becomes complete when the version
    is published, the list of gaps is empty and the certification families are
    green; matter.js moving on is no reason of its own. The module's examples
    and guides move to it only after pairings with Apple Home, Google Home and
    Alexa have been measured.

11. **matter.js's model replaces the overlay.** Each part of a preview is a row
    of the *Ahead of matter.js* register. When matter.js models the version,
    its model takes the overlay's place and its behaviour decides where the
    two differ (ADR 0037 excepted). The snapshot of the predecessor is then
    kept beside the new one, at the last matter.js commit that models it.

12. **The report states** the version, the level, and whether the version is
    complete or a preview.

## Comparison

- **matter.js** has one revision a release and names single features ahead of
  it (`ForwardFeature`, `Specification.ts:95`). A node there changes its
  version with the update of the library; here a host chooses.
- **connectedhomeip's apps** fix the version when they are compiled.
- **Before**, the newest version was the only complete one and a level a
  filter on it. The level keeps its meaning; every host adds the version, to
  its node, its controller and the options of each device.
- **The cut:** the module owns the versions, their definitions and the report;
  the host owns the choice and the mapping of its devices; the user interface
  shows what the report says.

## Consequences

- A node shows one version to every fabric. A host that wants different
  versions for different ecosystems runs a node for each.
- Definitions, behaviour and tests are kept for two versions, and for a third
  while a preview is open. The certification families run at each.
- A device type or a cluster only the newer version has is withheld in the
  older one, with its reason in the report.
- The reaction of a paired ecosystem to a version that rises or falls is not
  measured; a test with a real one comes before any recommendation to users.

## Alternatives considered

- **Only the newest version complete, older ones as a level.** Half the work,
  and the revisions a controller may not know cannot be avoided.
- **Version and level in one setting.** `"1.7"` would switch the whole version
  and `"1.4"` only leave functions out.
- **A default version.** One line less for a host, and either an update changes
  the node or the module has to remember a choice the host does not see.
- **The node composes its devices when they are added,** as matter.js does, and
  is the only place that names the version. The cleaner form, which ADR 0030
  defers to v1.0: a device would have no servers before it is added, and what
  a host declares wrongly would show there and not where it is declared.
- **Every version since 1.4 complete.** The definitions exist; a checked model
  of the behaviour of that time does not, so completeness could not be shown.
- **Wait for matter.js.** No double work, and no 1.7 until then.
- **The ZAP XML alone.** It lacks the qualities nonvolatile, quieter and
  scene, most conformance of fields and the relational constraints, and is
  ahead of 1.7 in single clusters.
- **An extract of `data_model/1.7`.** Not allowed by its notice (ADR 0015).
