# ADR 0037 — Spec over matter.js, when a certification case tests the obligation

- **Status**: Accepted (owner, 2026-12-09)
- **Date**: 2026-12-09
- **Amends**: the order of authority in [`CLAUDE.md`](../../CLAUDE.md) and
  [`../matter-parity-contract.md`](../matter-parity-contract.md) §1
- **Related**: [ADR 0011 — Certifiability is a goal](./0011-certifiability-is-a-goal.md),
  `notes/parity/by_design.md` (*Spec over matter.js — register*, next to the
  *Ahead of matter.js* register)

## Context

Two goals stood side by side without a rule for their conflict: matter.js
HEAD as the executable specification ("where the spec text and matter.js's
behaviour diverge, matter.js wins") and certifiability
([ADR 0011](./0011-certifiability-is-a-goal.md)). When matter.js departs from a
mandatory requirement of the specification and a CSA certification case
checks exactly that requirement, following matter.js means a product built on
this module fails that case. The order of authority did not decide that case.

## Decision

The module follows the specification instead of matter.js when **all** of
the following hold:

1. **Evidence, not a reading.** The obligation is mandatory — a Mandatory
   conformance, a required status code, a mandatory attribute — and is shown
   by its specification section **and** a concrete certification case in
   connectedhomeip at the harness commit (YAML, Python or data-model check)
   with `file:line`. An interpretation of the specification text alone does
   not qualify.
2. **Interop reservation.** If matter.js's behaviour is shown to be an
   ecosystem adaptation (Apple Home, Google Home, Alexa), the exception does
   not apply; the question goes to the owner as a wizard.
3. **Verdict by Fable.** Fable gives the verdict as a fact note with the
   lines of all three sources: the matter.js marker, the certification case,
   the specification section.
4. **Record.** Each instance is a `by_design.md` entry of its own class
   (*Spec over matter.js*), with a row in the register built like the
   *Ahead of matter.js* register: matter.js marker, certification case,
   specification section. Every pin lift re-reads the rows; when matter.js
   catches up, the row closes and the code is reconciled onto matter.js.
5. **Security path.** A conflict on a security path (`secure/`,
   `commissioning/`, ACL, the handshakes, sessions) stays a critical decision
   for the owner's wizard, whatever the evidence.

Outside this exception the order of authority is unchanged: matter.js HEAD
decides wherever it models something, connectedhomeip where matter.js leaves
a behaviour open, the specification is the frame both are read against.

## Consequences

- A conflict between matter.js and a tested mandatory requirement is
  decidable and reviewable instead of resolved case by case.
- The threshold — a mandatory requirement *and* a certification case that
  checks it — keeps the exception narrow; matter.js remains the gold standard
  in the normal case.
- Because each instance is a register row re-read at every pin lift, the
  exception cannot grow into a silent fork: what matter.js fixes flows back.
- The register starts empty. Its rows are machine-read once the first row
  exists: `script/aheadcheck` (or a sibling) is extended to check its
  markers at the pin and the ref, as for the *Ahead of matter.js* register.

## Compared with the comparison targets and with before, the right cut

- **matter.js** has no such rule — it is the reference, not a consumer of
  one. **chip's apps** follow the specification by construction. This module
  sits between the two and is the only one that has to decide; the rule
  decides it with evidence instead of preference.
- **Before**, a tested mandatory gap was either mirrored (a known
  certification failure) or fixed ad hoc (a divergence without a trigger to
  reconcile). Now it is one recorded, re-read class.
- **The cut** stays in this module: it is wire and conformance behaviour, not
  host projection.
