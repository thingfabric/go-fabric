# Provenance

Where the files of this repository come from, which rules hold for that, and
which check holds each rule. The checks are one program,
[`script/headercheck`](https://github.com/thingfabric/go-fabric/tree/main/script/headercheck);
its package comments describe the measurements in detail.

## Rules

1. **The Matter specification is cited, never quoted.** A comment, a page or a
   note gives the section number, the names the specification defines
   (clusters, attributes, commands, fields, enum values, status codes), the
   values, and the obligation in the module's own words: that something is
   mandatory, optional or forbidden, and under which condition. It contains no
   sentence of the specification: none quoted, none rearranged, none
   translated.
2. **Comments and pages are in the module's own words** and cite the source
   whose behaviour they describe. A text shared with a source is attributed,
   recorded, and falls from release to release.
3. **A file with a portion of another project says so.** Its copyright line
   names the project, the holder and the licence; `THIRD-PARTY-NOTICES.md`
   lists the works.
   A portion is about five statements, members or table rows in the source's
   order that neither a protocol nor a required behaviour fixes. In doubt it is
   a portion. A notice goes only when a read of the code against the source
   found none; rewording comments or messages removes no notice. A comment that
   said "port" where the file has the source's behaviour only names the
   behaviour instead, and the notice stays by a row of `kept.tsv`. `make
   header-check` compares every file with the commit the branch starts from: one
   that lost a notice, renamed or split off files included, needs a row of
   `decided.tsv` that says what was read.
4. **A file with the structure of a source file declares it:**
   `// Structure: parallel to <path> (<project>) — <reason>.`, a comment of its
   own. The reason is one of these:
   - `pin lifts are followed function by function`
   - `the order of its steps is the behaviour, held by Test…`
   - `the protocol fixes its steps`

   A file that follows a source and declares nothing fails, unless a row of
   `reads.tsv` gives the reason: the domain divides the matter so, or only a
   passage follows the source. `make structure-list` prints the declared files
   as tab-separated columns: file, source, project, reason, lines of code, and
   the commits of the source in the six months before its pin;
   `REASON='pin lifts'` keeps the rows of one reason.
5. **What a file says of its origin is true.** A statement of a port that no
   measurement and no read supports is as wrong as a missing one.
6. **Another project is described, not judged.** A text states what it does,
   with its lines, and what this module does.
7. **Every work the repository refers to is on one list**, with its licence,
   the revision referred to and how it is compared.

## Classes

Every tracked file has one class. It is derived from what the file says at
every check, and stored nowhere.

| Class | The file |
| --- | --- |
| own | names no source |
| mirrors behaviour | cites the source whose behaviour it has |
| parallel structure | declares the source file whose structure it has (rule 4) |
| ported test | a test that names the test file it ports, or that `script/testparity` records as the port of one |
| generated | says that a program writes it |
| data, third party | has no head; a row of `unchecked.tsv` gives the class and the reason |

## Which check holds which rule

| Rule | Check | Runs in |
| --- | --- | --- |
| 1 | `make spectext-check`; `TestHeadercheckSpecText` holds its record to the texts | locally; `make ci` |
| 2 | `make header-check`: runs of seven or more words in comments and pages, of six or more in string literals | `make ci-net`, the `cite-check` job |
| 3, 5 | `TestLicenseHeaderOnEveryGoFile` | `make ci` |
| 4 | `make header-check`: functions compared by their names and by their bodies | `make ci-net`, the `cite-check` job |
| 6 | `TestLicenseHeaderOnEveryGoFile`, with the words of `judging.tsv` | `make ci` |
| 7 | `TestWorks`, `TestProjectLicences` | `make ci` |
| all | `TestHeadercheckLedger`: every tracked file × every check | `make ci` |

`make ledger` prints the state of every check of every file that is not clean.
A cell is *measured clean*, *read clean* (a committed row says what was read
and why), *not applicable* or *open*. The open cells of each check are counted
by a ratchet that is exact and only falls.

### The specification's text

The specification is not in the repository, and the check prints no word of it:
a finding names the file, its line, the number of words and the section. The
environment variable `MATTER_SPEC_TEXT` names a directory with its four
documents as text files. Without them the check does not run, and says so.

`spectext.tsv` records the result by file, bound to the words of the file. A
changed text therefore needs `make spectext-report` before the pull request. A
contributor without the specification leaves that to the maintainer, who runs it
before the merge.

### Records and lists

All below `script/headercheck/`:

| File | Holds | Written by |
| --- | --- | --- |
| `overlap.json` | every shared run, by the hash of its words | `make header-report`; a new run `make header-accept REASON=…` |
| `parallel.tsv` | the pairs of files the structure measures find | `make header-report` |
| `plants.tsv` | the rate at which each kind of takeover is found | `make header-report` |
| `spectext.tsv` | the runs of the specification's words, by file | `make spectext-report` |
| `notices.tsv` | the copyright notices of the sources | `make header-report` |
| `compared.tsv` | functions compared with a source's: a portion, the behaviour, or a protocol layout with its section | `make compared FROM=…` |
| `reads.tsv` | the class a read found, by the hash of the code that was read, and why a file that follows a source declares nothing | by hand |
| `carried.tsv`, `chip.tsv` | the source files of a portion | by hand |
| `kept.tsv` | files that keep the notice a comment gave them that names the behaviour now | by hand |
| `decided.tsv` | what was read and is no portion, with the reason | by hand |
| `exempt.tsv` | shared runs that stay, with the reason: a name, a quotation with its source, a text a peer reads | by hand |
| `unchecked.tsv` | files a check leaves out, with class and reason | by hand |
| `works.tsv`, `licences.tsv` | the works, their revisions and licences | by hand |

A read holds as long as the code is the one that was read; another comment does
not end it, any change of the code does. The row of a changed test is set anew
without a read when the measures find no new run and no new pair in it.

## At a pin lift

`make header-check` at the new pin, then `make header-report`. Read the diff of
`overlap.json`, `parallel.tsv`, `notices.tsv` and `plants.tsv`; read every
declared file, and every row of `compared.tsv` and `reads.tsv` whose source file
moved, again; record the result in `notes/parity/pin-lifts.md`. Put the commit
the lift leaves at the front of `earlier` in
`script/citecheck/stalecheck.go`, then `make cite-report`: `stale.json` lists the
references whose lines still fit the old commit, with the line the code has now.
The weekly job
`upstream-text` (`make header-upstream`) says what the next lift will bring.

## Limits

- **Thresholds.** A run of six words or fewer in a comment is not counted, nor
  is a pair of files with fewer than three functions alike by their bodies and
  fewer common names than the thresholds of `script/headercheck/structure`.
- **Detection rates.** `plants.tsv` has them by kind and source. The word runs
  find a text however it is wrapped, cited into or swapped by halves; with each
  fifth word another they find next to none. Structure is found nearly always
  when functions are renamed or reordered, less often when they are merged or
  every name is another. A kind without a rate is not measured. What the
  measures miss is found by reading only.
- **Reads.** A row says what a model read, against what, and found. It is
  evidence of a read, not a proof. `make provenance-sample SEED=<n>` draws a
  repeatable sample for a read that does not know the rows: no finding among
  its 300 files excludes a share above 1 % at 95 %, not a single file.
- **Specification text.** The public checks verify that a result is recorded
  for exactly these texts, not that the comparison ran.
- **Works not on the list** are not compared, and one that is used and named
  nowhere leaves no trace for the check.
- **Judging words** are a list; a judgement in other words passes.
- **Shell scripts.** Their functions are not measured; each has a read.
- **History.** The rules hold for the tree at a commit, not for earlier commits,
  tags, module versions or published builds.
