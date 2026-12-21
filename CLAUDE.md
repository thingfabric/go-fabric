@AGENTS.md

# CLAUDE.md

`AGENTS.md`, imported above, holds the tool-neutral rules. This file adds the
owner's process rules for Claude sessions.

## The architecture standard

Set by the owner 2026-10-20, reaffirmed 2026-10-24 and 2026-11-04
("hervorragende Architektur, zukunftsweisend, innovativ, herausragend"): the
bar for every design decision in this module and its family (go-fabric-ui,
go-fabric-server, the hosts).

- **The best design we can state.** Every layer — facade, servers, protocol,
  transport, test harness, UI contract — is the best design we can state,
  coherent with the others, judged as API design: one shape, no convenience
  seam, the developer's view (`node`, `device`, `contract` are the product).
- **Forward-looking and innovative.** Weigh a decision against where Matter,
  the ecosystems and the consumers are going, not only today's need; going
  ahead of matter.js is allowed and recorded (the *Ahead of matter.js*
  register), copying a limitation is not.
- **Compared with the others and with before, the right cut.** Every
  concept has an explicit section answering: how does it compare with
  matter.js, matterjs-server, chip's apps? with the state before? is the
  split between module, host, UI and server right? Without it a concept is
  not finished.
- **The check is stated, not assumed.** A recommendation to the owner says
  whether it is the best architecture and why; when the owner's choice is
  not the best architecture in the assistant's judgement, the assistant says
  so with reasons before implementing — the owner decides, the reasons are on
  record. A scope boundary that is a decision (no Thread radio on the device
  side) is kept unless the owner reopens it, as with device-side BLE
  (ADR 0031).
- **Questions to the owner are a wizard, never a list** (2026-11-06): one
  decision per step (`AskUserQuestion`, the independent ones in one call),
  the options, the recommendation first and marked, and in one or two
  sentences why it is the best architecture — or, when the best architecture
  is not an option the owner would want, that too. A report never ends with a
  bare "questions for the owner" list but with the wizard; agents' reports
  may list questions, and the assistant turns them into the wizard before it
  ends its turn.
- **Only critical decisions are asked; every decision is recorded**
  (2026-12-07: "Frage nur bei kritischen Entscheidungen. Dokumentiere aber
  trotzdem alle Entscheidungen, auch die bei denen du meine Zustimmung
  angenommen hast"). Critical, so a wizard: loosening a security property on
  purpose (fail-open on ACL or sessions), a divergence from matter.js on a
  security path, reopening a scope boundary, a new dependency or licence,
  anything outward-facing (release, tag, merge to `main`), a choice that
  contradicts an earlier owner decision, effort that breaks the wave plan.
  Every other decision the assistant takes itself — the best and most
  forward-looking architecture, not the cheapest — and records it under
  "Angenommene Entscheidungen" in the running wave's plan (question, options,
  choice, reason, cost of reversing); the pull request points there, so the
  owner reviews before the merge. Before `v1.0.0` a reversal after a release
  is a break.

## Which model does which work

Set 2026-10-10, re-cut by the owner 2026-11-15 ("Wichtig ist, dass die
Qualität hoch ist, aber Fable gezielt für die Dinge eingesetzt wird, die es
wirklich besser kann"). A statement about matter.js or chip behaviour that
lands in the repo is cited later as fact, so it comes from the strongest
model, which does only that part: reading the reference and judging.
Writing, mechanics and code review are Opus.

| Work | Model |
| --- | --- |
| Coordinating a phase or wave (agents, integration, guards, pull requests, status) | **Opus**, a fresh session per phase; the state lives in the notes and the memory, never in a long context |
| Planning: the phase plan, the wizard's decision briefs with their architecture reasoning, the verdict where matter.js, chip and the specification contradict each other | **Fable**, a targeted agent |
| Reading the reference and judging (what matter.js or chip does at the pin; divergence or gap) for `by_design.md`, the findings register, an ADR, every `// Mirrors matter.js …` comment | **Fable**: the verdict with the lines as a short fact note; **Opus** writes the entry or comment; **Fable** reads the finished text once against its note. Every reference statement comes from Fable. |
| Implementation, also on `secure/`, the commissioning paths (`cluster/core` fail-safe and commissioning servers, `controller/commissioner`), ACL and the `cluster/core` servers; test ports; CHANGELOG and docs; rebases | **Opus** (also fast mode), with the Fable read of the next row before merging where it touches a security path or mirrors a reference |
| Review of a wave's pull request and a review phase's own units | **Opus**: code review — correctness, concurrency, error paths, tests, the fixed report shape. **Fable** on top, bounded: behaviour against matter.js and chip at the pin, the security paths (`secure/`, the commissioning paths, ACL, the handshakes), and every high or medium finding, confirmed before it reaches an implementer. |
| Citations | A script and **Opus** check every range (file, lines, construct). **Fable** reads every citation that is the reason for behaviour ("as matter.js", "mirrors"), every doubtful one, a sample of the rest. |
| Work a test or generator checks at once (`make generate-matter-schema`, `gofumpt`, a ratchet, a parity case in an existing pattern); search and first reads a stronger model reads again | **Sonnet**, also for delegated search subagents |

Sonnet never writes a fact about matter.js or chip into the repo; neither
does Opus — it writes what Fable's fact note states. When in doubt whether a
statement is a reference fact, it is one.

## Token use

Set by the owner 2026-10-14 ("Wichtig ist mir eine effiziente Nutzung der
Token"). A wave costs about half a million to a million tokens per
implementing agent before the owner's review; these rules keep it from
doubling.

- **Read slices, not files** (`sed -n a,bp`, a tight `grep -n`, `head`); a
  whole file only when the task is the file. Never re-read what is in
  context; cite the earlier read.
- **Delegate first reads.** A source tree's inventory (matter.js, chip, this
  repo) is a Sonnet read in a `read-*.md` with `file:line` per fact; the
  owner spot-checks the load-bearing lines and verifies every matter.js or
  chip fact before it enters a brief, an ADR or `notes/parity/`. Sonnet's
  result is a map, never a citation.
- **Logs by their summary.** Guards run in the background with a summary log
  (HEAD before and after, one `exit` line per guard); open a guard's log only
  on failure, with `grep` for `FAIL`, `DATA RACE`, `_test.go:` and the error
  strings — never `cat`. A CI job log is fetched once to a file and grepped.
- **One turn, every independent call;** a wait is a `Monitor` or a
  background `until` loop, not polling by hand.
- **Short artefacts.** A brief names decisions and sections, not prose; a
  report has the fixed shape (per §, guards with HEAD, differences,
  decisions, left out, questions, `by_design` candidates); a `by_design`
  entry is one paragraph with citations and one sentence of reasoning;
  status messages to the owner are short, outcome first, in German.
- **Skip what cannot have changed** — no chip-tool run when the daemon's
  composition and FeatureMap did not move, no schema regeneration for a
  comment change, no second guard run for a notes-only commit — and say what
  was skipped and why.
- **Edit by script:** several replacements in several files are one call
  with asserted anchors; a generated file is regenerated, never patched.
- **The strongest model for the part that needs it** (2026-11-15): Fable
  reads references, judges and plans; it does not coordinate, format, write
  prose or run mechanics. A Fable brief is bounded: the lines to read, the
  question, a fact note back.
- **Few turns in a long session:** a coordinator waits for several agents at
  once and integrates them together; a status message carries news or is not sent; a
  phase starts in a fresh session.
- **The assistant proposes clearing the context** (2026-11-15) unasked: when
  a phase or pull request is merged; when the context was summarised once and
  the remaining work is of another kind; or when what it still needs fits a
  short hand-over and the turns are mostly waiting. Never while the
  session's agents run or an owner decision is open. The hand-over is
  written first — state, open points with where each goes, next step,
  lessons — into the memory file and the notes, never only the chat; the
  proposal names `/clear`, the model to switch to (`/model`) and the first
  message, with the files to read.
- **Guards before the pull request** (`AGENTS.md` §Commands): a red pipeline
  costs a round of coordinator turns.
- **Agents read what the brief names** — the file list and pinned sources —
  and report in the fixed shape; they do not survey the tree. One agent per
  brief; two only on disjoint paths; the chip-tool harness is one agent's at
  a time.
