# UC-02: The OTA requestor reaches Idle sooner than the 300 s TC-SU-2.2 asserts

**Target:** matter.js / connectedhomeip test case. **Read at:** matter.js `e988e922b` (HEAD 2026-12-21) and the module pin `effbe2151`; connectedhomeip `043d5633` (harness pin) and HEAD `9a881e527`. Back to the [register](README.md).

matter.js
gives up after three attempts
(`OtaSoftwareUpdateRequestorServer.ts:1010`), chip's `TC_SU_2_2.py:898` asserts
at least 300 s; matter.js's own port treats the step as not applicable
(`support/chip-testing/test/cert/TC-SU-2.7.test.ts:440-453`).

- **Verdict:** not established; the deciding specification section is not available.
- **Source spots:** `notes/handover.md:178-180`; `notes/parity/by_design.md` `BD-Spec-OTARequestor-BDXIdleTimeOut`.
- **Status:** parked until the specification section is read.
