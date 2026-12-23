# matter.js citation check

Pin: `effbe215178f50e654c72b67f8f1df3b32d4b258` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
| Citations | 15054 |
| Go files citing | 2174 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3841 |
| Resolved: unique suffix | 353 |
| Resolved: unique basename | 10853 |
| Checked at their own `at <sha>`, the pin | 7194 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 9 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 619 |
| Drift-checked (the sentence names a name the file contains) | 6551 |
| Hard-checked only | 8496 |
| **Hard errors** | 7 |
| **Drift** | 124 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `d87d1de4` | 2 | 0 |
| `db91886c` | 6 | 1 |
| `e812bd07` | 1 | 0 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 2707 |
| … whose sentence names another matter.js commit | 79 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 637 |
| … checked at another matter.js commit | 1 |
| … with a hard error at the commit it was checked at | 1 |
| A bare line part after a .ts citation or after no file (read by paragraph, below) | 3225 |
| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 4205 |
| … naming a commit that is no matter.js commit | 1799 |
| … at a commit other than the harness commit `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT) | 20 |

| chip commit | chip citations |
|---|---|
| `6170af84` | 12 |
| `645b267a` | 1 |
| `6d3d778` | 5 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |
| `bc967cb5ef3f` | 1 |

## Bare line parts

Read by paragraph: each means the file named last before it, at its sentence's commit. The findings are counted per Go file in bare.json.

| Metric | Count |
|---|---|
| Bare line parts in Go files that cite a source | 4848 |
| … after a file of another language or tree (not checked) | 34 |
| … no file named before it in the paragraph | 0 |
| … file not found or ambiguous | 0 |
| … beyond the end of the file | 0 |
| **Bare line parts that cite nothing a reader can open** | 0 |

## connectedhomeip citations at the harness commit

Resolved in `CHIP_ROOT` at `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT); hard errors and drift are listed in chip.json and held by their ratchets, not hard errors of the run.

| Metric | Count |
|---|---|
| Bound by the file, dropped: no file of the tree, nor named in a chip sentence of the Go file, at no chip commit of the Go file | 48 |
| Named in a chip sentence, dropped: a file of this repository, none of the tree | 19 |
| Not checked: naming another chip commit | 20 |
| Checked at the harness commit | 4185 |
| … resolved: exact path | 1071 |
| … resolved: unique suffix | 95 |
| … resolved: unique basename | 2818 |
| … resolved: a name the Go file or its package defines | 0 |
| … resolved: named in full elsewhere in the Go file | 183 |
| … naming no line (resolution only) | 590 |
| … drift-checked (the sentence names a name the file contains) | 1863 |
| … file not found | 11 |
| … ambiguous | 7 |
| … line beyond end of file | 0 |
| **Chip hard errors** | 18 |
| **Chip drift** | 107 |

## Where the cited ranges start

Citations and bare line parts of all trees whose first line is none of the code or text they mean; listed in edges.json.

| Starts on | Count |
|---|---|
| closing bracket | 0 |
| end of a comment | 0 |
| empty line | 0 |
| **References that start behind something** | 0 |

## Hard errors

| Kind | Count |
|---|---|
| file not found | 7 |

- `script/headercheck/ledger_test.go:216: X.ts:1-9: file not found`
- `script/headercheck/ledger_test.go:217: X.ts:1-9: file not found`
- `script/headercheck/ledger_test.go:218: X.ts:1-9: file not found`
- `script/headercheck/ledger_test.go:219: X.ts:1-9: file not found`
- `script/headercheck/ledger_test.go:220: X.ts:1-9: file not found`
- `script/headercheck/ledger_test.go:221: X.ts:1-9: file not found`
- `script/headercheck/ledger_test.go:222: X.ts:1-9: file not found`
