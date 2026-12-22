# matter.js citation check

Pin: `effbe215178f50e654c72b67f8f1df3b32d4b258` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
| Citations | 12483 |
| Go files citing | 2033 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3618 |
| Resolved: unique suffix | 278 |
| Resolved: unique basename | 8585 |
| Checked at their own `at <sha>`, the pin | 1163 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 4898 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 668 |
| Drift-checked (the sentence names a name the file contains) | 5645 |
| Hard-checked only | 6836 |
| **Hard errors** | 2 |
| **Drift** | 362 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `862ad75f` | 1 | 1 |
| `b25ed960` | 7 | 0 |
| `d87d1de4` | 2 | 0 |
| `db021da0` | 1 | 0 |
| `db91886c` | 4886 | 341 |
| `e812bd07` | 1 | 0 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 3117 |
| … whose sentence names another matter.js commit | 733 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 701 |
| … checked at another matter.js commit | 342 |
| … with a hard error at the commit it was checked at | 2 |
| A bare line part after a .ts citation or after no file (not checked) | 3388 |
| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 2867 |
| … naming a commit that is no matter.js commit | 1280 |
| … at a commit other than the harness commit `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT) | 992 |

| chip commit | chip citations |
|---|---|
| `6170af84` | 970 |
| `6170af8461b10b1766044122ac83332c6d00ab20` | 19 |
| `645b267a` | 2 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |

## connectedhomeip citations at the harness commit

Resolved in `CHIP_ROOT` at `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT); hard errors and drift are listed in chip.json and held by their ratchets, not hard errors of the run.

| Metric | Count |
|---|---|
| Bound by the file, dropped: no file of the tree, nor named in a chip sentence of the Go file, at no chip commit of the Go file | 77 |
| Not checked: naming another chip commit | 992 |
| Checked at the harness commit | 1875 |
| … resolved: exact path | 477 |
| … resolved: unique suffix | 44 |
| … resolved: unique basename | 1063 |
| … naming no line (resolution only) | 474 |
| … drift-checked (the sentence names a name the file contains) | 578 |
| … file not found | 165 |
| … ambiguous | 126 |
| … line beyond end of file | 1 |
| **Chip hard errors** | 292 |
| **Chip drift** | 92 |

## Hard errors

| Kind | Count |
|---|---|
| file not found | 2 |

- `script/headercheck/ledger_test.go:185: P.ts:1: file not found`
- `script/headercheck/ledger_test.go:214: P.ts:1: file not found`
