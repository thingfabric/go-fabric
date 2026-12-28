# UC-20: An interrupted round of `IpService.addressChanges` loses the changes it had not yielded

**Target:** matter.js. **Read at:** matter.js `2fc8945be`, the module pin. Back to the [register](README.md).

File: `packages/general/src/net/dns-sd/IpService.ts`.

- **Verdict:** present at `2fc8945be`.
- **Evidence:** a round makes `knownAddresses` the whole set it has just read
  (`:160-162`) before it yields the first change. When the addresses change
  while it yields, it starts over (`:189-191`), and the next round compares with
  that set. An addition not yielded by then counts as known and is not yielded
  while the address stays advertised; a deletion not yielded is in neither set
  and is never yielded.
- **When:** the consumer is still taking the changes of one round as the next
  change arrives, which a record that comes and goes brings about.
- **Suggestion:** compare with the addresses that were yielded, not with the set
  that was read.
- **Evidence kind:** code reading; not run.
- **Duplicates:** not searched.
- **Source spots:** `client/discovery/service.go` (`AddressChanges`, which compares
  with what was delivered); `BD-Matter-Discovery-InterruptedRound` in `notes/parity/by_design.md`.

## Raw data: links at the commit read

- [`IpService.ts:160-162`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/general/src/net/dns-sd/IpService.ts#L160-L162)
- [`IpService.ts:189-191`](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/packages/general/src/net/dns-sd/IpService.ts#L189-L191)
