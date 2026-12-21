# UC-01: The commissionable scanner can leave an earlier `IpService` unclosed when a name was pending twice

**Target:** matter.js. **Read at:** matter.js `e988e922b` (HEAD 2026-12-21) and the module pin `effbe2151`. Back to the [register](README.md).

File: `packages/protocol/src/mdns/CommissionableMdnsScanner.ts`.

- **Verdict:** still present at `effbe2151` and HEAD (file unchanged).
- **Evidence:** `#onDiscovered` guards only on the cache (`:343-345`), creates
  an `IpService` (`:347`) and, while the TXT lacks `D`/`CM`, registers a
  pending observer (`:363-375`); it runs for the announcement (`:105`) and
  again for every known name at each search start (`:172-174`). When the TXT
  becomes valid each pending observer caches (`:371-372`, `:395` overwrites);
  only the cached service is closed (`:132-135`, `:381-389`).
- **Evidence kind:** code reading. matter.js-only repro possible ([fact note](../reads/2026-12-21-upstream-candidates-fact.md)); the observable cost is not measured.
- **Duplicates:** none (nearest PR #3405, #3562, #3695).
- **Source spots:** `notes/parity/by_design.md` (the commissionable-scanner entry pinned by `TestScanner_InvalidTXTNeverBuildsAndNameExpiryDropsTheCache`; report AE, question 1); `client/discovery/scanner.go:366`, `:739-776`.

## Raw data: links at the commits read

- [`CommissionableMdnsScanner.ts:343-345`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L343-L345)
- [`CommissionableMdnsScanner.ts:347`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L347)
- [`CommissionableMdnsScanner.ts:363-375`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L363-L375)
- [`CommissionableMdnsScanner.ts:105`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L105)
- [`CommissionableMdnsScanner.ts:172-174`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L172-L174)
- [`CommissionableMdnsScanner.ts:395`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L395)
- [`CommissionableMdnsScanner.ts:132-135`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L132-L135)
- [`CommissionableMdnsScanner.ts:381-389`](https://github.com/matter-js/matter.js/blob/e988e922b1aa0fe82a525a819df79198fd61f1d0/packages/protocol/src/mdns/CommissionableMdnsScanner.ts#L381-L389)
