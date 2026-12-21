# UC-03: `GroupKeyMulticastPolicy` keeps conformance `O` where the 1.6 scrapes say `D`

**Target:** matter.js. **Read at:** matter.js `e988e922b` (HEAD 2026-12-21) and the module pin `effbe2151`. Back to the [register](README.md).

matter.js
`support/models/src/local/GroupKeyManagementOverrides.ts:14-15`, `:25`
overrides the field to `conformance: "O"` without a revision bound; the 1.6 and
1.6.1 scrapes say `D` (`v1.6.1/spec.ts:35289-35290`); the server already
treats the field as on its way out (`GroupKeyManagementServer.ts:48-49`, PR #4595).

- **Verdict:** still present; model only, no wire effect shown.
- **Source spots:** `docs/chip-datamodel-crosscheck.md:303-307`; `internal/chipdm/acknowledged.go:237-247`.

## Raw data: links at the commits read

- [`GroupKeyManagementOverrides.ts:25`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/support/models/src/local/GroupKeyManagementOverrides.ts#L25)
- [`GroupKeyManagementOverrides.ts:14-15`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/support/models/src/local/GroupKeyManagementOverrides.ts#L14-L15)
- [`v1.6.1/spec.ts:35289-35290`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/support/models/src/v1.6.1/spec.ts#L35289-L35290)
- [`group-key-management.element.ts:132-135`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/model/src/standard/elements/group-key-management.element.ts#L132-L135)
- [`GroupKeyManagementServer.ts:48-49`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts#L48-L49)
