# matter.js citation check

Pin: `db91886cbe742f28d2d6ae513dfc33988436bf02` (parity/schema.json matter.sourceCommit). Regenerate with `make cite-report`; `make cite-check` fails when this file or drift.json moves.

Second tree: a sentence naming matterjs-server is checked against `MATTERJS_SERVER_DIR` (default `../matterjs-server`) at its own `at <sha>`; it has no pin.

| Metric | Count |
|---|---|
<<<<<<< HEAD
| Citations | 12061 |
| Go files citing | 1943 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3531 |
| Resolved: unique suffix | 248 |
| Resolved: unique basename | 8282 |
| Checked at their own `at <sha>`, the pin | 2441 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 3117 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 668 |
| Drift-checked (the sentence names a name the file contains) | 5447 |
| Hard-checked only | 6614 |
=======
| Citations | 12054 |
| Go files citing | 1942 |
| Resolved: exact path from a tree root (packages/, support/, examples/) | 3524 |
| Resolved: unique suffix | 248 |
| Resolved: unique basename | 8282 |
| Checked at their own `at <sha>`, the pin | 2421 |
| **Checked at another matter.js commit** (their own `at <sha>`, not the pin) | 3126 |
| Checked against matterjs-server (`MATTERJS_SERVER_DIR`) at their `at <sha>` | 668 |
| Drift-checked (the sentence names a name the file contains) | 5442 |
| Hard-checked only | 6612 |
>>>>>>> 76751379f (Snapshots follow the rebase onto main)
| **Hard errors** | 0 |
| **Drift** | 397 |

## Off the pin, by commit

Line citations whose sentence names a matter.js commit other than the pin are checked at that commit; their count is held by `citecheckOffPinRatchet`, exactly. The bound bare parts are counted beside them, not ratcheted.

| Commit | Line citations | Bare parts bound to a file |
|---|---|---|
| `0ceb202d` | 113 | 7 |
| `862ad75f` | 3 | 120 |
| `9892fa39` | 2 | 0 |
| `b25ed960` | 659 | 12 |
| `d87d1de4` | 2 | 0 |
| `db021da0` | 2337 | 174 |
| `e812bd07` | 1 | 0 |

## Counted, not ratcheted

| Reference | Count |
|---|---|
| A .ts file named without a line part | 2764 |
| … whose sentence names another matter.js commit | 606 |
| A bare line part bound to the .ts file named before it (checked; not a citation, drift or hard error of the run) | 621 |
| … checked at another matter.js commit | 313 |
| … with a hard error at the commit it was checked at | 3 |
| A bare line part after a .ts citation or after no file (not checked) | 3238 |
| A chip citation (a chip source in a sentence naming chip or connectedhomeip) | 1896 |
| … naming a commit that is no matter.js commit | 957 |
| … at a commit other than the harness commit `6170af84` (Makefile CHIP_TEST_IMAGE_COMMIT) | 5 |

| chip commit | chip citations |
|---|---|
| `443f6934` | 2 |
| `645b267a` | 2 |
| `6feac778f196483b6355d35fc529f183b293b71f` | 1 |
