# UC-18: UpdateTwoDCartesianZone can leave a trigger on a zone that is no Motion zone

**Target:** matter.js. **Read at:** matter.js `e988e922b` (HEAD 2026-12-21) and the module pin `effbe2151`. Back to the [register](README.md).

File: `packages/node/src/behaviors/zone-management/ZoneManagementServer.ts`.

- **Verdict:** still present at `effbe2151` and HEAD (file unchanged).
- **Evidence:** `createOrUpdateTrigger` refuses a zone whose use is not Motion
  (`:158-161`). `updateTwoDCartesianZone` (`:109-121`) checks the zone's owner,
  its type, the Focus feature and the vertices, then replaces the zone, its use
  included; it does not look at the triggers. A Motion zone with a trigger can
  become a Privacy zone and keep the trigger. `removeZone` does look at them
  (`:125`).
- **connectedhomeip:** answers INVALID_IN_STATE for the update
  (`ZoneManagementCluster.cpp:610-617` at `043d5633`; its case
  `TestZoneManagementCluster.cpp:658-713`).
- **Specification:** App Cluster §2.14.7.3.3 names no refusal of an update for a
  zone a trigger uses; no expectation of one was found in `TC_ZONEMGMT_2_3.py`
  and `TC_ZONEMGMT_2_5.py`.
- **Evidence kind:** code reading; not run.
- **Duplicates:** not searched.
- **Source spots:** `cluster/camera/zone.go` (`updateTwoDCartesianZone`, which
  does as matter.js); `cluster/camera/zone_chip_test.go`, the header.

## Raw data: links at the commits read

- [`ZoneManagementServer.ts:109-121`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/node/src/behaviors/zone-management/ZoneManagementServer.ts#L109-L121)
- [`ZoneManagementServer.ts:125`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/node/src/behaviors/zone-management/ZoneManagementServer.ts#L125)
- [`ZoneManagementServer.ts:158-161`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/node/src/behaviors/zone-management/ZoneManagementServer.ts#L158-L161)
- [`ZoneManagementCluster.cpp:610-617`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/app/clusters/zone-management-server/ZoneManagementCluster.cpp#L610-L617)
