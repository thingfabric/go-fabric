# Upstream findings

Questions about matter.js and connectedhomeip found while comparing this
module with them. Each open finding has its own document with the evidence
and the raw data; the commits it was read at are named there.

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

The detailed read behind every verdict, with each line quoted:
[`notes/reads/2026-12-21-upstream-candidates-fact.md`](../reads/2026-12-21-upstream-candidates-fact.md).
