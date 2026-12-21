# UC-09: `TC_EGC_2_3.py` and `TC_SEPR_2_3.py` gate on `EGC.F00` / `SEPR.F00`

**Target:** connectedhomeip. **Read at:** connectedhomeip `043d5633` (harness pin) and HEAD `9a881e527`. Back to the [register](README.md).

Everywhere else in `src/python_testing` a server feature code
is written `X.S.Fnn` (600 occurrences against these 2).

- **Verdict:** still present at `043d5633` and HEAD.
- **Evidence:** `src/python_testing/TC_EGC_2_3.py:59-64`; `src/python_testing/TC_SEPR_2_3.py:74-77`; siblings `TC_EGC_2_1.py:64`, `TC_EGC_2_2.py:64` gate on `EGC.S` only. Count: `git grep -ohE '[A-Z0-9]+\.[A-Z0-9]+\.F[0-9A-Fa-f]{2}|[A-Z0-9]+\.F[0-9A-Fa-f]{2}' 043d5633caf595cf69465d9fe9ae69d58b729ab9 -- src/python_testing | awk -F. '{print (NF==3 ? $2 : "none")}' | sort | uniq -c` → `S` 600, `C` 2, `EWATERHTR` 3 (log text), none 3 (`EGC.F00`, `SEPR.F00`, the identifier `ZM.Fea`).
- **Observed:** the EGC case is skipped with our PICS file in the `X.S.F00` spelling (`internal/chiptool/families_table_test.go:970-981`); for SEPR inferred from the golden.
- **Not verified:** the official PICS definition (CSA test plan XML, not in the tree).
- **Duplicates:** none; nearest PR #38893, PR #73498 (touched SEPR's function and kept the code), issue #39937.
- **Source spots:** `internal/chiptool/families_table_test.go:970-981`; `notes/briefs/reports/O.md:38-43`, `:167-170`.

## Raw data: links at the commits read

- [`TC_EGC_2_3.py:59-64`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/python_testing/TC_EGC_2_3.py#L59-L64)
- [`TC_SEPR_2_3.py:74-77`](https://github.com/project-chip/connectedhomeip/blob/043d5633caf595cf69465d9fe9ae69d58b729ab9/src/python_testing/TC_SEPR_2_3.py#L74-L77)
