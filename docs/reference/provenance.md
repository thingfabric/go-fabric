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
   **A test carries the notice of a project it names.** A test file, or Go code
   below a `testdata` directory, that names matter.js, matterjs-server or
   connectedhomeip, or one of their files, as where a value, a case or a
   behaviour is from has that project's notice, whether or not anybody found a
   portion in it. This is a precaution: a test repeats the values of what it tests
   against. The notice there says that the file names the source; that a portion
   was read is a row of `compared.tsv`. The holder and the years are those of the
   files it names, or the project's where it names none. `make headers` derives
   it from the comments, without a row per file. The checks of the projects
   themselves (`script/headercheck` and its neighbours) are left out: they name
   the projects as what they read.
   A portion is about five statements, members or table rows in the source's
   order that neither a protocol nor a required behaviour fixes. In doubt it is
   a portion. A notice goes only when a read of the code against the source
   found none; rewording comments or messages removes no notice. A comment that
   said "port" where the file has the source's behaviour only names the
   behaviour instead, and the notice stays by a row of `kept.tsv`. `make
   header-check` compares every file with the commit the branch starts from: one
   that lost a notice, renamed or split off files included, needs a row of
   `decided.tsv` that says what was read.
4. **A file, or a connected part of a file, that follows a source file function
   by function declares it:**
   `// Structure: parallel to <path> (<project>) — <reason>.`, a comment of its
   own. The reason is one of these:
   - `pin lifts are followed function by function`
   - `the order of its steps is the behaviour, held by Test…`
   - `the protocol fixes its steps`

   A part is connected when three or more of its functions follow one another in
   the order the source has theirs in, with at most one function of the module's
   own between two. A file that follows two sources declares both.

   `make header-check` measures it (`script/headercheck/follows.go`). A function
   or method stands for the source's function that its comment, or one in its
   first lines, cites with a line, or that has its name in a file ours names.
   `New`, `Start`, `Stop`, `Close` and `String` stand for none, nor do types and
   constants. A step does not count when the protocol gives it: the data model
   lists the two names in this order, by their ids, or an enumeration of message
   types of a source does. A test that follows a test file names it and needs no
   declaration. A `Test…` function has the structure of no function it tests.

   The measure misses two cases, which a reader declares by hand, with the class
   *parallel structure* in `reads.tsv`: one function of the source told in several
   of ours, and a part with two or more functions of the module's own between.

   A file that follows a source and declares nothing fails, unless a row of
   `reads.tsv` gives the reason: the domain divides the matter so, or fewer than
   three functions follow the source. For a run the order measure found, the
   reason names the source file. `make structure-list` prints the declared files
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
| parallel structure | declares the source file whose structure it, or a connected part of it, has (rule 4) |
| ported test | a test that names the test file it ports, or that `script/testparity` records as the port of one |
| generated | says that a program writes it |
| data, third party | has no head; a row of `unchecked.tsv` gives the class and the reason |

## Which check holds which rule

| Rule | Check | Runs in |
| --- | --- | --- |
| 1 | `make spectext-check`; `TestHeadercheckSpecText` holds its record to the texts | locally; `make ci` |
| 2 | `make header-check`: runs of seven or more words in comments and pages, of six or more in string literals | `make ci-net`, the `cite-check` job |
| 3, 5 | `TestLicenseHeaderOnEveryGoFile` | `make ci` |
| 4 | `make header-check`: functions compared by their names, by their bodies and by their order; lists of five or more names, calls or values in the order of a source, tests included | `make ci-net`, the `cite-check` job |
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

A **run** is eight words of the specification in a row; it is reworded, or has a
row in `exempt.tsv` with its reason.

A keyword of an obligation in capitals fails in every tracked text, by `make ci`:
a rule of this module is in lower case, and what the specification asks stands in
the module's own words with its section. Only a sentence of an RFC in quotation
marks may have one, where the text names the RFC, and a licence kept verbatim.

`spectext.tsv` records the result by file, bound to the words of the file. A
changed text therefore needs `make spectext-report` before the pull request. A
contributor without the specification leaves that to the maintainer, who runs it
before the merge.

A sentence told again in another order has no such run. `make spectext-sense`
measures that by the **clause**: what stands between two marks, or between two
commas of it. Its score is the share of its content words, their order aside,
that stand close together in one sentence of the specification that obliges. From
0.6 up the clause is listed, unless it is in `specread.tsv`, the record of those
somebody read. This is no gate but a list for a reader, run before a release and
at a pin lift: nearly every clause listed is harmless, as a statement about
commissioning has the terms of commissioning. The reader rewords what says the
specification's sentence in its way and records the rest with
`make spectext-sense READ=1`.

| Score | Clauses | Read | Too close, reworded |
| --- | --- | --- | --- |
| 0.8 and more | 2,024 | all | about 20 |
| 0.6 to 0.8 | 2,929 | all | 9 |
| above 0, below 0.6 | 15,005 | 100, drawn at random | 0 |
| all below 0.6 | 278,507 | 100, drawn at random | 0 |

What it finds and what not, measured with a stand-in text (`senseRates` in
`script/headercheck/specsense_test.go`): a sentence with its words in another
order is found every time; one that keeps the terms and has other words around
them, six times in eight. A clause of fewer than five content words is not
measured, nor is a sentence that obliges to nothing. A paraphrase with other terms
is found by reading only.

### Records and lists

All below `script/headercheck/`:

| File | Holds | Written by |
| --- | --- | --- |
| `overlap.json` | every shared run, by the hash of its words | `make header-report`; a new run `make header-accept REASON=…` |
| `parallel.tsv` | the pairs of files the structure measures find | `make header-report` |
| `lists.tsv` | the lists in the order of a source whose notice the file has not, each with the verdict of a read: a portion, or none and why | by hand; `make header-report` drops the row of a list that is gone; one whose names still stand in their order stays, also while it weighs too little |
| `plants.tsv` | the rate at which each kind of takeover is found | `make header-report` |
| `spectext.tsv` | the runs of the specification's words, by file | `make spectext-report` |
| `specread.tsv` | the clauses close to a sentence of the specification that somebody read and left, by the hash of their words | `make spectext-sense READ=1` |
| `notices.tsv` | the copyright notices of the sources | `make header-report` |
| `compared.tsv` | functions compared with a source's: a portion, the behaviour, or a protocol layout with its section | `make compared FROM=…` |
| `reads.tsv` | the class a read found, by the hash of the code that was read, and why a file that follows a source declares nothing | by hand |
| `carried.tsv`, `chip.tsv` | the source files of a portion | by hand |
| `kept.tsv` | files that keep the notice a comment gave them that names the behaviour now | by hand |
| `decided.tsv` | what was read and is no portion, with the reason | by hand |
| `exempt.tsv` | shared runs that stay, with the reason: a name, a quotation with its source, a text a peer reads | by hand |
| `unchecked.tsv` | files a check leaves out, with class and reason | by hand |
| `works.tsv`, `licences.tsv` | the works, their revisions and licences | by hand |

A row stands for the whole file it names: one whose reason says that a part was
not read or not compared leaves the file open in `reads.tsv`, `decided.tsv` and
`compared.tsv` alike.

A read holds as long as the code is the one that was read; another comment does
not end it, any change of the code does. The row of a changed test is set anew
without a read when the measures find no new run and no new pair in it.

## At a pin lift

`make header-check` at the new pin, then `make header-report`, and
`make spectext-sense` with the specification at hand. Read the diff of
`overlap.json`, `parallel.tsv`, `lists.tsv`, `notices.tsv` and `plants.tsv`; read every
declared file, and every row of `compared.tsv` and `reads.tsv` whose source file
moved, again; record the result in `notes/parity/pin-lifts.md`. Put the commit
the lift leaves at the front of `earlier` in
`script/citecheck/stalecheck.go`, then `make cite-report`: `stale.json` lists the
references whose lines still fit the old commit, with the line the code has now.
The weekly job
`upstream-text` (`make header-upstream`) says what the next lift will bring.

## Citations and records

A citation names the file, the lines and what stands there: a function, a type,
the title of a test, a line of code. `script/citecheck` reads it at the commit it
names, else at the pin (matter.js), the harness commit (connectedhomeip) or the
commit `script/testparity` follows (matterjs-server), and fails when the lines
do not show what the sentence names. A pin lift moves the citations of the code,
the tests, `docs/` and the parity registers.

Not moved are the records of a day: `notes/reference/`, `notes/parity/pin-lifts.md` and
`notes/parity/matter_behaviour_findings_closed.md`. Their line numbers hold at the commit they name; where they name none, at the pin of
their date.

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
- **Lists.** Five names, calls or values in the order of a source are found when
  they are rare enough together; four are not, nor is a sequence of checks or of
  arithmetic, whose members say too little. An order the data model has, or a
  file of the other project, counts as the protocol's: a list both projects
  arrange alike in a way of their own is missed.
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
