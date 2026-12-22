# matter.js citation check

Pin: `effbe215178f50e654c72b67f8f1df3b32d4b258` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
| Citations | 12506 |
| Go files citing | 2039 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3620 |
| Resolved: unique suffix | 278 |
| Resolved: unique basename | 8598 |
| Checked at their own `at <sha>`, the pin | 5629 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 449 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 668 |
| Drift-checked (the sentence names a name the file contains) | 5650 |
| Hard-checked only | 6846 |
| **Hard errors** | 10 |
| **Drift** | 246 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `b25ed960` | 7 | 0 |
| `d87d1de4` | 2 | 0 |
| `db91886c` | 439 | 32 |
| `e812bd07` | 1 | 0 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 3142 |
| … whose sentence names another matter.js commit | 279 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 702 |
| … checked at another matter.js commit | 32 |
| … with a hard error at the commit it was checked at | 3 |
| A bare line part after a .ts citation or after no file (read by paragraph, below) | 3393 |
| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 2836 |
| … naming a commit that is no matter.js commit | 1280 |
| … at a commit other than the harness commit `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT) | 338 |

| chip commit | chip citations |
|---|---|
| `6170af84` | 326 |
| `6170af8461b10b1766044122ac83332c6d00ab20` | 10 |
| `645b267a` | 1 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |

## Bare line parts

Read by paragraph: each means the file named last before it, at its sentence's commit. The findings are counted per Go file in bare.json.

| Metric | Count |
|---|---|
| Bare line parts in Go files that cite a source | 10139 |
| … after a file of another language or tree (not checked) | 189 |
| … no file named before it in the paragraph | 4955 |
| … file not found or ambiguous | 28 |
| … beyond the end of the file | 107 |
| **Bare line parts that cite nothing a reader can open** | 5090 |

## connectedhomeip citations at the harness commit

Resolved in `CHIP_ROOT` at `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT); hard errors and drift are listed in chip.json and held by their ratchets, not hard errors of the run.

| Metric | Count |
|---|---|
| Bound by the file, dropped: no file of the tree, nor named in a chip sentence of the Go file, at no chip commit of the Go file | 53 |
| Named in a chip sentence, dropped: a file of this repository, none of the tree | 18 |
| Not checked: naming another chip commit | 338 |
| Checked at the harness commit | 2498 |
| … resolved: exact path | 825 |
| … resolved: unique suffix | 71 |
| … resolved: unique basename | 1319 |
| … resolved: a name the Go file or its package defines | 144 |
| … resolved: named in full elsewhere in the Go file | 74 |
| … naming no line (resolution only) | 534 |
| … drift-checked (the sentence names a name the file contains) | 957 |
| … file not found | 35 |
| … ambiguous | 30 |
| … line beyond end of file | 1 |
| **Chip hard errors** | 66 |
| **Chip drift** | 124 |

## Hard errors

| Kind | Count |
|---|---|
| file not found | 10 |

- `script/citecheck/order_test.go:18: X.ts:1: file not found`
- `script/citecheck/order_test.go:19: Y.ts:1: file not found`
- `script/citecheck/order_test.go:20: X.ts:1: file not found`
- `script/citecheck/order_test.go:21: X.ts:1: file not found`
- `script/citecheck/order_test.go:61: X.ts:1: file not found`
- `script/citecheck/order_test.go:61: X.ts:20: file not found`
- `script/citecheck/order_test.go:69: X.ts:100: file not found`
- `script/citecheck/order_test.go:69: X.ts:2: file not found`
- `script/citecheck/order_test.go:87: X.ts:12: file not found`
- `script/citecheck/order_test.go:91: X.ts:12: file not found`
