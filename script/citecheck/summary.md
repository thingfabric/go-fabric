# matter.js citation check

Pin: `db91886cbe742f28d2d6ae513dfc33988436bf02` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
| Citations | 11961 |
| Go files citing | 1906 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3512 |
| Resolved: unique suffix | 246 |
| Resolved: unique basename | 8203 |
| Checked at their own `at <sha>`, the pin | 2234 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 3202 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 679 |
| Drift-checked (the sentence names a name the file contains) | 5399 |
| Hard-checked only | 6562 |
| **Hard errors** | 0 |
| **Drift** | 400 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `0ceb202d` | 113 | 7 |
| `862ad75f` | 3 | 120 |
| `9892fa39` | 2 | 0 |
| `b25ed960` | 665 | 12 |
| `d87d1de4` | 2 | 0 |
| `db021da0` | 2416 | 180 |
| `e812bd07` | 1 | 0 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 2771 |
| … whose sentence names another matter.js commit | 612 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 609 |
| … checked at another matter.js commit | 319 |
| … with a hard error at the commit it was checked at | 3 |
| A bare line part after a .ts citation or after no file (not checked) | 3188 |
| A chip citation (a chip source in a sentence naming chip or connectedhomeip) | 1821 |
| … naming a commit that is no matter.js commit | 882 |
| … at a commit other than the harness commit `6170af84` (Makefile CHIP_TEST_IMAGE_COMMIT) | 5 |

| chip commit | chip citations |
|---|---|
| `443f6934` | 2 |
| `645b267a` | 2 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |
