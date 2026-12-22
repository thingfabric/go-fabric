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
| D9 | A test the registers of ported tests record | the comment decides / the register too | the register gives the attribution, and a recorded test that is nowhere fails | the register is the same statement as data; 150 files were without it | low |
| D10 | A production file annotated line by line with a source (from 5 code lines or 3 declarations) | review / guard | undecided until it states its port or a row says what was read; per source, up to the number read | nothing else shows a port that does not say so | low |
| D11 | Error and log texts that stand in a source | leave / attribute | measured from 6 words on in production code, and attributed; 8 files with common words have an exemption | they are the source's text as a comment is; about 35 files were without the attribution | low |
| D12 | A project whose licence is not Apache-2.0, MIT or BSD | review / guard | cited for facts, never as the origin of code; `licences.tsv` is the list | the licence of the module does not cover it | low |
| D13 | The camera simulation's session descriptions | keep / rewrite | written from the RFCs, with an order of their own; the tests hold the rules, not an order of lines | the RFCs define the format | none |
| D14 | `AI_POLICY.md` | name its model / own text | own text, every rule kept | the model is under a NonCommercial licence | none |
| D15 | Files with one small fragment (borderline) | leave / attribute | attribute | naming a source once too often harms nothing (D3) | low |
