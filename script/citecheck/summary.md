# matter.js citation check

Pin: `2fc8945be5066dea9957abb4d86a361b947fb400` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
| Citations | 15908 |
| Go files citing | 2281 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 4039 |
| Resolved: unique suffix | 369 |
| Resolved: unique basename | 11500 |
| Checked at their own `at <sha>`, the pin | 7631 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 9 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 679 |
| Drift-checked (the sentence names a name the file contains) | 7492 |
| Hard-checked only | 8416 |
| **Hard errors** | 0 |
| **Drift** | 121 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `d87d1de4` | 2 | 0 |
| `e812bd07` | 1 | 0 |
| `effbe215` | 6 | 3 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 2726 |
| … whose sentence names another matter.js commit | 57 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 617 |
| … checked at another matter.js commit | 3 |
| … with a hard error at the commit it was checked at | 1 |
| A bare line part after a .ts citation or after no file (read by paragraph, below) | 3203 |
| A chip citation (a chip source named in a Go file whose sentence beside one names chip or connectedhomeip; a file of this repository excepted) | 4373 |
| … naming a commit that is no matter.js commit | 1894 |
| … at a commit other than the harness commit `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT) | 22 |

| chip commit | chip citations |
|---|---|
| `2167b725` | 2 |
| `6170af84` | 12 |
| `645b267a` | 1 |
| `6d3d778` | 5 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |
| `bc967cb5ef3f` | 1 |

## Bare line parts

Read by paragraph: each means the file named last before it, at its sentence's commit. The findings are counted per Go file in bare.json.

| Metric | Count |
|---|---|
| Bare line parts in Go files that cite a source | 4822 |
| … after a file of another language or tree (not checked) | 37 |
| … no file named before it in the paragraph | 0 |
| … file not found or ambiguous | 0 |
| … beyond the end of the file | 0 |
| **Bare line parts that cite nothing a reader can open** | 0 |

## connectedhomeip citations at the harness commit

Resolved in `CHIP_ROOT` at `043d5633` (Makefile CHIP_TEST_IMAGE_COMMIT); hard errors and drift are listed in chip.json and held by their ratchets, not hard errors of the run.

| Metric | Count |
|---|---|
| Bound by the file, dropped: no file of the tree, nor named in a chip sentence of the Go file, at no chip commit of the Go file | 46 |
| Named in a chip sentence, dropped: a file of this repository, none of the tree | 21 |
| Not checked: naming another chip commit | 22 |
| Checked at the harness commit | 4351 |
| … resolved: exact path | 1140 |
| … resolved: unique suffix | 97 |
| … resolved: unique basename | 2915 |
| … resolved: a name the Go file or its package defines | 0 |
| … resolved: named in full elsewhere in the Go file | 181 |
| … naming no line (resolution only) | 604 |
| … drift-checked (the sentence names a name the file contains) | 2025 |
| … file not found | 11 |
| … ambiguous | 7 |
| … line beyond end of file | 0 |
| **Chip hard errors** | 18 |
| **Chip drift** | 103 |

## Where the cited ranges start

Citations and bare line parts of all trees whose first line is none of the code or text they mean; listed in edges.json.

| Starts on | Count |
|---|---|
| closing bracket | 0 |
| end of a comment | 0 |
| empty line | 0 |
| **References that start behind something** | 0 |
