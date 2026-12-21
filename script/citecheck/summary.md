# matter.js citation check

Pin: `effbe215178f50e654c72b67f8f1df3b32d4b258` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
| Citations | 12357 |
| Go files citing | 2010 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3601 |
| Resolved: unique suffix | 278 |
| Resolved: unique basename | 8478 |
| Checked at their own `at <sha>`, the pin | 1095 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 4906 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 668 |
| Drift-checked (the sentence names a name the file contains) | 5603 |
| Hard-checked only | 6754 |
| **Hard errors** | 0 |
| **Drift** | 369 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `862ad75f` | 0 | 1 |
| `b25ed960` | 7 | 0 |
| `d87d1de4` | 2 | 0 |
| `db021da0` | 1 | 0 |
| `db91886c` | 4895 | 337 |
| `e812bd07` | 1 | 0 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 2861 |
| … whose sentence names another matter.js commit | 733 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 685 |
| … checked at another matter.js commit | 338 |
| … with a hard error at the commit it was checked at | 3 |
| A bare line part after a .ts citation or after no file (not checked) | 3371 |
| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 2759 |
| … naming a commit that is no matter.js commit | 1186 |
| … at a commit other than the harness commit `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT) | 1021 |

| chip commit | chip citations |
|---|---|
| `3c40a354` | 2 |
| `443f6934` | 4 |
| `6170af84` | 994 |
| `6170af8461b10b1766044122ac83332c6d00ab20` | 17 |
| `645b267a` | 2 |
| `6d3d778` | 1 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |
