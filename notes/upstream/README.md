# Upstream findings

Questions about matter.js and connectedhomeip found while comparing this
module with them. An open finding has its own document with the evidence
and the raw data, or names the entry of `notes/parity/by_design.md` that holds
the evidence; the commits it was read at are named there.

| Id | Target | Finding | State upstream | Status |
| --- | --- | --- | --- | --- |
| [UC-01](uc-01-commissionable-scanner-pending-service.md) | matter.js | the commissionable scanner can leave an earlier `IpService` unclosed when a name was pending twice | present at `e988e922b` | open |
| [UC-02](uc-02-ota-requestor-idle-after-failed-download.md) | matter.js / chip case | the OTA requestor reaches Idle sooner than the 300 s TC-SU-2.2 asserts | not established (specification section not read) | parked |
| [UC-03](uc-03-group-key-multicast-policy-conformance.md) | matter.js | `GroupKeyMulticastPolicy` keeps conformance `O` where the 1.6 scrapes say `D` | present at `e988e922b` | open |
| [UC-04](uc-04-chip-large-message-gate-generated-metadata.md) | connectedhomeip | the generated metadata lacks `kLargeMessage`; TC-PAVST-2.8 step 4 relies on that | present at `043d5633` and `9a881e527` | open |
| UC-05 | matter.js | the CA writes a TLV certificate serial without the DER sign byte (`CertificateAuthority.ts:228`, `:258`, `:299`) | present | recorded in `notes/parity/by_design.md` only |
| UC-06 | matter.js | the OTA provider reset its consent when a transfer started | fixed by #4826 (`2ae4f2b99`) | closed |
| [UC-07](uc-07-operational-dataset-redact-keeps-raw.md) | matter.js | `OperationalDataset.redact` keeps `raw`, which holds the keys | present at `e988e922b` | open |
| UC-08 | matter.js | ColorControl XY → hue/saturation | fixed by #5094 (`b5524e573`) | closed |
| [UC-09](uc-09-chip-pics-feature-code-spelling.md) | connectedhomeip | `TC_EGC_2_3.py` and `TC_SEPR_2_3.py` gate on `EGC.F00` / `SEPR.F00` | present at `043d5633` and `9a881e527` | open |
| UC-10 | matter.js | the ACL Removed event carried another fabric's entry | fixed by #5113 (`86c0a8427`) | closed |
| UC-11 | matter.js | FQ64 tags were not decoded | fixed by #4514 (`e21a1e724`) | closed |
| [UC-12](uc-12-chip-pairing-hint-above-16-bits.md) | connectedhomeip | a pairing hint above 16 bits is read as 0 | not established (specification PH width not read) | parked |
| [UC-13](uc-13-conformance-comparison-with-null.md) | matter.js | a conformance comparison with `null` never conforms | present at `e988e922b` | open |
| UC-14 | matter.js | `sendStandaloneAck` stops the send-ack timer after its write, also for a packet that arrived during the write (`BtpSessionHandler.ts:651`) | present at `effbe2151` and `e988e922b`; the effect is inferred, not run | open; recorded in `notes/parity/by_design.md` (`BD-Matter-BTP-AckDuringAckWrite`) only |
| UC-15 | matter.js | a sustained subscription keeps `awaitFreshSignal` set when the peer no longer requires await at the next iteration (`SustainedSubscription.ts:171`, `:254`, `:278-280`) | lines present at `effbe2151` and `e988e922b`; no way to reach it found, as nothing is awaited between `:247` and `:163` | parked; recorded in `notes/parity/by_design.md` (`BD-Matter-SustainedSubscription-AwaitEndsAfterFailure`) only |
| UC-16 | matter.js | a sustained subscription records a subscription whose closed callback has already run, with its id and its hold (`SustainedSubscription.ts:151-157`, `:224-228`) | present at `effbe2151` and `e988e922b`; whether it can close in that time is not established | open; recorded in `notes/parity/by_design.md` (`BD-Matter-SustainedSubscription-ClosedAtOnce`) only |
| UC-17 | matter.js | a sustained subscription does not see a mode change that comes while its observers are told it is active (`SustainedSubscription.ts:282`, `:287`, `:498`) | present at `effbe2151` and `e988e922b`; the effect is inferred, not run | open; recorded in `notes/parity/by_design.md` (`BD-Matter-SustainedSubscription-ModeChangeWhileTold`) only |
| [UC-18](uc-18-zone-update-leaves-trigger.md) | matter.js | UpdateTwoDCartesianZone gives a zone with a trigger another use than Motion, which CreateOrUpdateTrigger refuses | present at `effbe2151` and `e988e922b` | open |
| UC-19 | matter.js | a read path with a ListIndex and no attribute, which Core §10.6.2.4 has no form for, is answered as the wildcard (`AttributeReadResponse.ts:88-92`) | present at `effbe2151` and `e988e922b` | open; recorded in `notes/parity/by_design.md` (`BD-chip-Read-ListIndexWithoutAttribute`) only |
| [UC-20](uc-20-address-changes-interrupted-round.md) | matter.js | `IpService.addressChanges` loses the changes it had not yielded when the addresses change during a round | present at `2fc8945be` | open |
| [UC-21](uc-21-custom-clusters-const-enums.md) | matterjs-server | the names of eight enumerations of the custom clusters are `const enum` declarations, which the model does not hold | present at `9df552b` | open |
| [UC-22](uc-22-read-answer-over-newer-report.md) | matter.js | a read's answer overwrites the value of a subscription report that came while the read was under way | present at `2fc8945be` | open |
