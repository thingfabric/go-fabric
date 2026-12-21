# UC-13: A conformance comparison with `null` never conforms

**Target:** matter.js. **Read at:** matter.js `e988e922b` (HEAD 2026-12-21) and the module pin `effbe2151`. Back to the [register](README.md).

matter.js
`packages/node/src/behavior/state/validation/conformance-util.ts:198-206`
requires both sides non-null before comparing, so `X == null` is never
conformant; it is used by five WebRtcTransportProvider fields
(`web-rtc-transport-provider.element.ts:84`, `:85`, `:99`, `:104`, `:112`).

- **Verdict:** still present (unchanged pin → HEAD). The run-time effect in matter.js is not traced.
- **Evidence kind:** code reading; matter.js-only repro possible ([fact note](../reads/2026-12-21-upstream-candidates-fact.md)), which would give a real log.
- **Duplicates:** none (nearest #4194, PR #3179).
- **Source spot:** `notes/parity/matter_behaviour_findings.md:427`.

## Raw data: links at the commits read

- [`conformance-util.ts:198-206`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/node/src/behavior/state/validation/conformance-util.ts#L198-L206)
- [`web-rtc-transport-provider.element.ts:99`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/model/src/standard/elements/web-rtc-transport-provider.element.ts#L99)
