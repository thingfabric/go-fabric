## Diagnostic report `0123456789abcdef` (pairing)

**Outcome:** failed — **Diagnosis:** `pase-no-response` (environment, user)

> The device was found but did not answer the pairing request.

### What to try

1. Check that the pairing window is open: on the device, or in the app of the ecosystem it is already paired with ("share device" / "pairing mode").
2. Make sure no other app or controller is pairing the device at the same time.
3. Check that the device is reachable from this host (same network, IPv6).

### Evidence

- Step 2.2 PASE failed.
- PBKDFParamRequest was acknowledged but not answered: the device is there and not listening for pairing.

### Attempt

| | |
| --- | --- |
| Role | controller |
| Report | `go-fabric.diagreport/v1`, public variant |
| Module | v0.40.0, go1.25.5, linux/amd64 |
| Started | 2026-12-14T10:00:00Z |
| Duration | 30.5s |
| Kind | pairing |
| Input | pair, qr code, discriminator 3840, VID/PID 0xFFF1/0x8000, transport search, network wifi ssid-7b880e74 |
| Error | commissioner: none of the device's addresses completed PASE |

### Steps

| # | Step | Result | Duration | Error |
| --- | --- | --- | --- | --- |
| 2.1 | Discovery | succeeded | 800 ms |  |
| 2.2 | PASE | failed | 29700 ms | boom |

### Discovery

Searched: true, 800 ms, 1 candidate(s).

- ip `instance-5dd45905` D=3840 CM=1 link-local-267803e1 (link-local) → failed

### Fabrics

- index 1, admin vendor 0xFFF1, root vendor 0xFFF1, ecosystem test (this controller)

What an ecosystem decides internally is not visible to this report.

### Mapping (host)

- entity: v-2ab70ff9
- address: ipv4-private-d67c0f89

mapped as dimmable light on ssid-7b880e74

### Environment

IPv6: true, multicast: true, mDNS: go-fabric client/discovery, BLE: false, clock: system.

- eth0: up=true multicast=true [link-local, ipv4-private]

<details><summary>Messages (last 2 of 2)</summary>

| Time | Dir | Session | Exchange | Message | Counter | Ack | Retx | Bytes |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 10:00:01.000 | out | unsecured 0 | 0 | 0x0000/0x20 | 7 |  | 0 | 0 |
| 10:00:01.001 | in | unsecured 0 | 0 | StandaloneAck | 0 | 7 | 0 | 0 |

</details>

<details><summary>Log (last 1 of 1)</summary>

```text
10:00:00.900 WARN  matter.controller.commissioning.address_unreachable peer=[link-local-267803e1]:5540 candidate=instance-5dd45905 ssid=ssid-7b880e74
```

</details>
