# UC-12: A pairing hint above 16 bits is read as 0

**Target:** connectedhomeip. **Read at:** connectedhomeip `043d5633` (harness pin) and HEAD `9a881e527`. Back to the [register](README.md).

chip reads `PH` as `uint16`
(`src/lib/dnssd/TxtFields.cpp:104-108`, `:195-198`; `Types.h:240`) and drops a
larger value to 0; matter.js defines bits 16–22
(`PairingHintBitmap.ts:108-145`, PR #2693). Source spot
`notes/parity/matter_behaviour_findings.md:425`.

- **Verdict:** not established; which side is right depends on the specification's PH width, not read.
- **Status:** parked.
