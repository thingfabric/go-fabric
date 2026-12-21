# ADR 0023 — Apache License 2.0 and a contributor licence agreement

- **Status**: Accepted (2026-10-15)
- **Date**: 2026-10-15
- **Related**: [ADR 0011 — certifiability is a goal](./0011-certifiability-is-a-goal.md),
  `THIRD-PARTY-NOTICES.md`, `CLA.md`

## Context

go-fabric was released under MIT (`v0.2.0` to `v0.4.0`). It is a semantic
port of matter.js, which is Apache-2.0, as is connectedhomeip; both chose
Apache for its patent grant (§3), which matters in a protocol standardised
by a consortium with patent pools. The owner weighed restricting commercial
use (PolyForm Noncommercial, or AGPL with dual licensing) on 2026-10-15 and
decided against it: the module's value is its upkeep and parity guards, not
the code, which anyone can obtain from matter.js; the ecosystem proofs and
certifiability (ADR 0011) need users more than control; a restriction would
drop the module from pkg.go.dev's rendered docs and from any Home Assistant
Core dependency list; and the released MIT versions cannot be withdrawn.
What the owner wants to keep is the option to license the whole module
under other terms later, which is lost the moment an outside contribution
arrives without a rights grant.

## Decision

1. **Apache License 2.0** from the next release: `LICENSE` is the Apache
   text, `NOTICE` names the copyright and the matter.js lineage with its
   reproduced NOTICE, every Go file's SPDX header reads `Apache-2.0`, and
   `TestLicenseHeaderOnEveryGoFile` enforces it. Generated files carry the
   same header from their generators.
2. **The released MIT versions stay MIT.** A licence already granted is
   not revoked; `v0.4.0` and earlier remain available under MIT.
3. **A contributor licence agreement** (`CLA.md`): every contribution
   grants the owner a copyright licence that allows sublicensing under any
   terms, a patent licence with a litigation termination clause, and the
   usual representations. Agreement is a line in the first pull request
   (`.github/PULL_REQUEST_TEMPLATE.md`); pull requests without it are not
   merged. Dependabot's changes are mechanical and carry no authorship.
4. **Dependencies stay permissive** (MIT, Apache-2.0, BSD): nothing in
   this decision opens the door to copyleft.

## Consequences

- Apache-2.0 is MIT's superset for consumers: notices travel
  (`NOTICE`, `THIRD-PARTY-NOTICES.md`), modified files need no change
  marks beyond the header, and the patent grant protects users of the Go
  code as it does users of matter.js.
- Relicensing later stays possible for the whole module as long as every
  contribution came under the CLA.
- `CLAUDE.md`, `CONTRIBUTING.md` and `README.md` §Licence name the
  licence and the agreement; the changelog announces the change as a
  consumer-visible one.

## Note of 2026-12-21 — wording of the Context

The Context calls go-fabric "a semantic port of matter.js" and says the
module's value is "not the code, which anyone can obtain from matter.js".
That sentence argued against a commercial-use restriction: the Matter
behaviour is openly available in matter.js, so restricting this module's
licence would have protected nothing. It is not a statement that the Go code
is matter.js's code. The module's relation to matter.js is now stated in one
vocabulary — a Go implementation that follows matter.js as its reference
implementation, with the derived portions named — in `NOTICE`,
`THIRD-PARTY-NOTICES.md` and [Why go-fabric](../why-go-fabric.md). The
decision is unchanged.

## Note of 2026-12-21 — what the relicensing option covers

Decision 3 keeps the option to license "the whole module" under other
terms. That option covers this module's own work and the contributions
made under the CLA. The portions derived from matter.js (listed in
`NOTICE`) stay under matter.js's Apache-2.0 licence and its NOTICE under
any terms go-fabric is distributed with; the same holds for the MIT
releases `v0.2.0` to `v0.4.0`. The decision is unchanged.
