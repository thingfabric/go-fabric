# Fact note: the DNS-SD cache's batches, streams and resolutions

Fable, 2026-12-22. Pins: matter.js `effbe2151` (`packages/general/src/net/dns-sd/` is identical at `db91886c`),
connectedhomeip `043d5633`, go-fabric `8699bb3fe` (its line numbers in the table). The names in brackets are the
`TestCharacterization_` tests of `client/discovery`.

| # | Behaviour | matter.js at the pin | Verdict | Keep or change |
| --- | --- | --- | --- | --- |
| 3 | A stream round interrupted by a change counts its unsent addresses as known; they are never delivered as an add | `IpService.ts:159-162` fills the new known set with every address of the round before the first `yield`; `:188-191` restarts on a change (`continue loop`) and drops the rest of `changes`; in the next round `:164-167` skips them as known. A later deletion yields a `delete` for an address never added (`:173-177`). | **Same as matter.js.** Go `service.go:340-341` (`known = next` before delivery), `:354-364`. | **Keep**, mirrored and pinned (`AddressStreamRestart`). Changing it here is a divergence with a `by_design.md` entry; none proposed. |
| 4 | An SRV without a TXT or address change starts no host query in a running resolution | `IpService.ts:249-277` `#updateService`: an SRV for a known target returns at `:259`; for a new target it registers the host and replays its records (`:274`); `#notify` runs only from `#updateAddress`/`#deleteAddress` (`:327`, `:339`) and from a parameter change (`:231-236`). `IpServiceResolution.ts:88-117` updates its host set only inside the `service.changed` observer; the initial hosts are read once (`:78-84`). So a new target without known addresses raises no `changed`, and no host discovery starts (`:39-64`) until the next change. | **Same as matter.js.** | **Keep**, mirrored and pinned (`ResolutionPackets`). |
| 7 | One received packet can cause two query packets | The solicitor sends once per loop iteration: wait for names, one `Time.sleep(0)`, gather, send (`DnssdSolicitor.ts:213-230`); a service notifies after its own `Time.sleep(0)` (`IpService.ts:351-354`); the resolution's observer then starts a host discovery, which solicits at once (`IpServiceResolution.ts:55-58`, `DnssdSolicitor.ts:194`) and wakes the next iteration (`:152`). | **Same as matter.js**: the second packet is a later iteration. | **Keep**; a turn can send two packets. |
| — | `Peer.connect` loops until a session exists | `Peer.ts:428-481` (`while (true)`; waits on `#connecting?.done`, `:478`). `addressChanges` ends only on abort (`IpService.ts:184-186`, `:195-198`); it has no "service or cache closed" exit. | The loop shape is matter.js's; **the spin is this module's**: the Go stream also ends when the service or the cache closes (`service.go:337`, `:348`, `:372`), an end matter.js's stream does not have, and `Connect` does not tell it from an attempt that ended. | **Change**: a process whose stream ended while its own context lives ends with `ErrClosed`. |
| — | chip | `Resolver_ImplMinimalMdns.cpp:368-383` asks for the target host's addresses whenever a resolver still lacks an address and an active resolve or browse wants it — at once with the SRV. chip has no address stream. | chip differs from matter.js on finding 4; matter.js models the behaviour, so it decides (order of authority 1). No certification case was looked for; ADR 0037 is not invoked. | — |

## Correction, 2026-12-22: row 7 does not hold

matter.js at `effbe2151` sends **one** packet for such a response, not two. Measured with
`notes/parity/matter/dnssd-query-packets.ts` on Node v26.15.1, `packages/general` transpiled from the pin's
sources: a response with the SRV and TXT of a resolving service and a PTR whose target is asked for, in three record
orders, 40 runs each, gives `[instance SRV, instance TXT, host A, host AAAA]` every time. The lines the row cites are
right; the conclusion missed the order of the two pauses. `Time.sleep` is a one-shot timer (`Time.ts:101-119`,
`StandardTime.ts` `StandardTimer`), the service starts its pause from the name's notification (`IpService.ts:342-354`),
and the solicitor starts its own only after it has woken (`DnssdSolicitor.ts:216-221`). So the service tells its change
first, and what that asks for joins the pending query. The commissionable scanner was represented by an observer of
`discovered`; it was not part of the run. `client/discovery` sends one packet since this correction
(`TestParityDiscovery_OneQueryPerResponse`).

## Addition, 2026-12-22: retries due together

The same script, part "retries": two names discovered from one task, without jitter. Their first query and the retries
after 1 s and 3 s are one packet each, in 120 runs of 120: Node runs the timers due at one time in one pass, and the
solicitor's pause (`DnssdSolicitor.ts:219-221`) begins with the first of them. With the second discovery begun 1, 2 or
5 ms later the answer varies from run to run, one packet or two: it depends on Node's timers, whose resolution is a
millisecond and which `Time.sleep(…, 0)` waits for as well (`StandardTime.ts` `#arm`, a `setTimeout`).
`client/discovery` sends one packet for timers due at one instant (`TestParityDiscovery_RetriesDueTogether`) and one for
each instant otherwise. The scanner's search is such a case: it discovers its two names in one call
(`packages/protocol/src/mdns/CommissionableMdnsScanner.ts:453-466`).
