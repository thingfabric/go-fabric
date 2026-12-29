# UC-22: A read's answer overwrites the value of a newer subscription report

**Target:** matter.js. **Read at:** matter.js `2fc8945be`, the module pin. Back to the [register](README.md).

File: `packages/node/src/storage/client/DatasourceCache.ts`.

- **Verdict:** present at `2fc8945be`.
- **Evidence:** `#settle` overwrites the version and the values with what arrives
  (`:178-196`) and compares nothing. A read feeds `mutate` as its chunks arrive
  (`packages/node/src/node/client/ClientNodeInteraction.ts:96-98`,
  `packages/protocol/src/action/client/ClientInteraction.ts:350-353`), a
  subscription's report does likewise (`ClientNodeInteraction.ts:147-153`), and the
  `Mutex` in `mutate` is made per call
  (`packages/node/src/node/client/ClientStructure.ts:433`).
- **When:** the device answers a read, an attribute changes, and the report of the
  change is applied before the answer is. The cache then holds the value from before
  the change until the attribute changes again or is read again.
- **Suggestion:** extend the guard that writes have to reads. The arrival stamp
  `#settledAt` (`:54-62`, `:179-185`) makes an accepted write skip an attribute that
  was settled since (`:134`, `:144-146`); a read can note the same count before its
  request leaves.
- **Evidence kind:** code reading; not run.
- **Duplicates:** not searched.
- **Source spots:** `controller/client/report_stamps.go`;
  `BD-Matter-ClientCache-ReportBeforeRead` in `notes/parity/by_design.md`.

## Raw data: links at the commit read

- [`DatasourceCache.ts:54-62`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/node/src/storage/client/DatasourceCache.ts#L54-L62)
- [`DatasourceCache.ts:134-146`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/node/src/storage/client/DatasourceCache.ts#L134-L146)
- [`DatasourceCache.ts:178-196`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/node/src/storage/client/DatasourceCache.ts#L178-L196)
- [`ClientNodeInteraction.ts:96-98`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/node/src/node/client/ClientNodeInteraction.ts#L96-L98)
- [`ClientNodeInteraction.ts:147-153`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/node/src/node/client/ClientNodeInteraction.ts#L147-L153)
- [`ClientInteraction.ts:350-353`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/protocol/src/action/client/ClientInteraction.ts#L350-L353)
- [`ClientStructure.ts:433`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/node/src/node/client/ClientStructure.ts#L433)
