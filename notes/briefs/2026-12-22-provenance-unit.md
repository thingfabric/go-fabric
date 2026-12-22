# Provenance unit: file headers, attribution, neutral register wording (2026-12-22)

One pull request, after the certification wave (#838) and before the next one: it touches line 2 of every Go file.

## Owner decisions

- **P1 (2026-12-21):** header "Copyright (C) 2026 The go-fabric Authors", with an `AUTHORS` file; `NOTICE` keeps
  naming the CLA licensee.
- **P2 (2026-12-21):** a file that ports a matter.js file says "Portions derived from matter.js, Copyright
  2022-2026 Matter.js Authors, Apache-2.0"; a script selects the files, a guard holds the result.
- **P3 (2026-12-22):** the same rule for connectedhomeip ("Project CHIP Authors") and matterjs-server ("Open Home
  Foundation"), per file; `NOTICE`, `THIRD-PARTY-NOTICES.md` and `licenses/` are corrected to match.
- **P4 (2026-12-22):** test data that originates in the specification is not committed. The tests mint their own
  certificates of the same shape; the comparison with the original values reads them from the matter.js checkout at
  the pin (`make pinned-examples-check`, in `make ci-net`).

## Units

- **T, texts:** stale register entries, neutral wording, retired labels, port statements, notices.
- **H, headers:** the selection, the guard, the generators and templates; applied to the tree last.

## Angenommene Entscheidungen

| # | Question | Options | Choice | Reason | Cost of reversing |
| --- | --- | --- | --- | --- | --- |
| D1 | Where the attribution stands | own line / on the copyright line | on the copyright line | no line of any file moves, so every `file:line` reference to this module stays valid | a script run |
| D2 | How a file is selected | file name / what the file says / measured overlap | what the file says (generated header, a named test file of the source, a port statement in the file or its package comment), plus an explicit list of path and source file | 165 of 611 `*parity_matterjs_test.go` name no matter.js test; the list holds the files the first three rules cannot see | low |
| D3 | A package with a port statement also holds files without carried text | list exceptions / accept | accept: the package comment is the statement | naming a source once too often harms nothing | low |
| D4 | Comment text close to matter.js's generated cluster documentation (15 files) | attribute / reword | reword in own words | the specification's text is never committed (`AGENTS.md`) | none |
| D5 | Files with three or more carried comment blocks | list / port statement | a port statement in the file, which selects it | the file says itself where it comes from | low |
| D6 | The ID `BD-Matter-OTA-MirroredQuirks` | keep / rename | `BD-Matter-OTA-MirroredBehaviour`, everywhere it is cited | the entry holds one mirrored behaviour; the ID says so | a script run |
| D7 | Four files transcribed rule by rule from connectedhomeip (`cluster/energy/devicemanagement.go`, `evse.go`, `cluster/core/diagnostic_logs.go`, `examples/reference-bridge/fleet_energy.go`) | "mirrored" / "ported" | ported: a port statement in each file, listed in `NOTICE` and `THIRD-PARTY-NOTICES.md` | the files describe themselves as transcriptions; the statement selects them (D2) | low |
| D8 | Test data that the specification and connectedhomeip both carry | replace / keep | keep: test data published by connectedhomeip under Apache-2.0 counts as its data; the test and `THIRD-PARTY-NOTICES.md` name the connectedhomeip file. What only matter.js carries falls under P4 | the source and its licence are stated where the value stands | low |
