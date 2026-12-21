# UC-07: `OperationalDataset.redact` keeps `raw`, which holds the keys

**Target:** matter.js. **Read at:** matter.js `e988e922b` (HEAD 2026-12-21) and the module pin `effbe2151`. Back to the [register](README.md).

File: `packages/protocol/src/thread/OperationalDataset.ts`.

- **Verdict:** still present (file unchanged since `e2679210a`).
- **Evidence:** `raw` on the interface (`:41`), set in `decode` (`:60`); the doc says "secret material is removed" (`:94`); `redact` returns `{ ...ds, pskc: undefined, networkKey: undefined }` (`:100-102`), so `raw` — the undecoded dataset with both keys — stays. The tests use an empty `raw` (`test/thread/OperationalDatasetTest.ts:156-200`). No caller in `packages/**/src` today.
- **Evidence kind:** code reading; a three-line script shows it, no log can.
- **Duplicates:** none; nearest #4827 / PR #4931 (another redaction path).
- **Source spots:** `thread/dataset.go:160-176` (we drop `raw`); `notes/briefs/reports/BH.md:360-362` (outdated).

## Raw data: links at the commits read

- [`redact()`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/thread/OperationalDataset.ts#L94-L102)
- [`OperationalDataset.ts:41`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/thread/OperationalDataset.ts#L41)
- [`OperationalDataset.ts:60`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/thread/OperationalDataset.ts#L60)
