# Third-Party Notices — `ble/bluez`

`thingfabric.dev/go-fabric/ble/bluez` is licensed under the Apache License
2.0 (see [`LICENSE`](./LICENSE) and [`NOTICE`](./NOTICE)). It requires the main
module `thingfabric.dev/go-fabric`, whose own
[`THIRD-PARTY-NOTICES.md`](../../THIRD-PARTY-NOTICES.md) covers everything that
module links. This file records only what this module adds to a build.

`peripheral_linux.go` holds a part ported from connectedhomeip
(https://github.com/project-chip/connectedhomeip) at `043d5633`,
`src/platform/Linux/bluez/BluezEndpoint.cpp`: the methods AcquireWrite and
AcquireNotify with their error texts. That file carries two notices:
"Copyright (c) 2020-2022 Project CHIP Authors", Apache-2.0 (the text is this
module's [`LICENSE`](./LICENSE), the project's notice is reproduced in
[`licenses/NOTICE-connectedhomeip.txt`](./licenses/NOTICE-connectedhomeip.txt)),
and "Copyright (c) 2016-2019, The OpenThread Authors.", BSD-3-Clause, reproduced
in [`licenses/LICENSE-openthread.txt`](./licenses/LICENSE-openthread.txt).

No other third-party source is copied into this tree. The D-Bus mapping is written
from the BlueZ API documents (https://github.com/bluez/bluez/tree/master/doc)
and cites them by file and section; BlueZ itself is a system service reached
over the bus, not linked.

## Go module dependencies

The license family below was read from the module's own `LICENSE` file in the
module cache, and the copyright line is quoted verbatim from it.

| Module | License | Why |
| --- | --- | --- |
| `github.com/godbus/dbus/v5` | BSD-2-Clause | the system-bus client this module speaks BlueZ through (ADR 0024 decision 3) |
| `golang.org/x/sys` | BSD-3-Clause | required by `godbus/dbus/v5`; already linked by the main module and listed in its notices |

The package `bluez` links only those two beside the main module.
`cmd/reference-controller` is the reference controller with BLE and links,
besides, what `examples/reference-controller` links in the main module — the
SQLite driver `modernc.org/sqlite` and its dependencies (`modernc.org/libc`,
`modernc.org/mathutil`, `modernc.org/memory`, `github.com/dustin/go-humanize`,
`github.com/google/uuid`, `github.com/mattn/go-isatty`,
`github.com/ncruces/go-strftime`, `github.com/remyoudompheng/bigfft`), all
MIT or BSD-3-Clause and recorded with their copyright lines in the main
module's notices.

### Verbatim copyright notices

```
github.com/godbus/dbus/v5          Copyright (c) 2013, Georg Reinke (<guelfey at gmail dot com>), Google
golang.org/x/sys                   Copyright 2009 The Go Authors.
```

## github.com/godbus/dbus/v5 — BSD-2-Clause

- Source: https://github.com/godbus/dbus
- License: BSD-2-Clause — the upstream text is reproduced verbatim at
  [`licenses/LICENSE-godbus-dbus.txt`](./licenses/LICENSE-godbus-dbus.txt),
  as its clause 2 requires for a binary redistribution.
