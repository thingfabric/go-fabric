@AGENTS.md

# CLAUDE.md

The tool-neutral rules are in `AGENTS.md`, imported above. This file adds
the owner's process rules for Claude sessions: the architecture standard,
which model does which work, and token use.

## The architecture standard

Set by the owner on 2026-10-20, reaffirmed 2026-10-24 and 2026-11-04
("hervorragende Architektur, zukunftsweisend, innovativ, herausragend"). It
is the bar for every design decision in this module and its family
(go-fabric-ui, go-fabric-server, the hosts):

- **Outstanding, not adequate.** Every layer — facade, servers, protocol,
  transport, test harness, UI contract — is the best design we can state,
  coherent with the others, and judged as API design: one shape, no
  convenience seam, the developer's view (`node`, `device`, `contract` are
  the product).
- **Forward-looking and innovative.** A decision is weighed against where
  Matter, the ecosystems and the consumers are going, not only today's need;
  going ahead of matter.js is allowed and recorded (the *Ahead of matter.js*
  register), copying a limitation is not.
- **Better than others, better than before, the right cut.** Every concept
  carries an explicit section answering: better than the comparison targets
  (matter.js, matterjs-server, chip's apps)? better than the state before?
  is the split between module, host, UI and server right? A concept without
  it is not finished.
- **The check is stated, not assumed.** A decision put to the owner says
  whether the recommendation is the best architecture and why; when the
  owner's choice is not the best architecture in the assistant's judgement,
  the assistant says so with its reasons before implementing — the owner
  decides, the reasons are on record. A scope boundary that is a decision
  (no Thread radio on the device side) is kept unless the owner reopens it,
  as the owner reopened device-side BLE (ADR 0031).
- **Questions to the owner are a wizard, never a list** (2026-11-06). Every
  open decision is put one step at a time (`AskUserQuestion`, one decision
  per step, the independent ones in one call): the options, the
  recommendation first and marked, and in one or two sentences why it is the
  best architecture — or, when the best architecture is not an option the
  owner would want, that too. A report never ends with a bare "questions for
  the owner" list; it ends with the wizard. Agents' reports may list
  questions; the assistant turns them into the wizard before it ends its
  turn.
- **Only critical decisions are asked; every decision is recorded**
  (2026-12-07: "Frage nur bei kritischen Entscheidungen. Dokumentiere aber
  trotzdem alle Entscheidungen, auch die bei denen du meine Zustimmung
  angenommen hast"). Critical, and so a wizard: loosening a security
  property on purpose (fail-open on ACL or sessions), a divergence from
  matter.js on a security path, reopening a scope boundary, a new dependency
  or licence, anything outward-facing (release, tag, merge to `main`), a
  choice that contradicts an earlier owner decision, or effort that breaks
  the wave plan. Every other decision the assistant takes itself — the best
  and most forward-looking architecture, not the cheapest — and records it
  under "Angenommene Entscheidungen" in the running wave's plan: question,
  options, choice, reason, cost of reversing. The pull request points at
  that section, so the owner reviews before the merge; before `v1.0.0` a
  reversal after a release is a break.

## Which model does which work

Set 2026-10-10, re-cut by the owner 2026-11-15 ("Wichtig ist, dass die
Qualität hoch ist, aber Fable gezielt für die Dinge eingesetzt wird, die es
wirklich besser kann"). A statement about matter.js or chip behaviour that
lands in the repo is cited later as fact, so it comes from the strongest
model — but that model does only the part that needs it: reading the
reference and judging. Writing, mechanics and code review are Opus.

| Work | Model |
| --- | --- |
| **Coordination** of a phase or wave: starting agents, integrating, guards, pull requests, status | **Opus**, a fresh session per phase (the state is in the notes and the memory, never in a long context) |
| **Planning and decisions:** the phase plan; the decision briefs behind the owner's wizard, with the architecture reasoning; the verdict where matter.js, connectedhomeip and the specification contradict each other | **Fable**, as a targeted agent |
| **Reading the reference and judging:** what matter.js or chip does at the pin, and whether a difference is a deliberate divergence or a gap — for `by_design.md`, the findings register, an ADR and every `// Mirrors matter.js …` comment | **Fable** gives the verdict with the lines as a short fact note; **Opus** writes the entry or comment in the file's form; **Fable** reads the finished text once against its note. Every reference statement comes from Fable. |
| **Implementation**, also on `secure/`, the commissioning paths (`cluster/core` fail-safe and commissioning servers, `controller/commissioner`), ACL and the `cluster/core` servers; test ports; CHANGELOG and docs; rebases | **Opus** (also what fast mode runs on) — with the Fable read of the next row before it merges where it touches a security path or mirrors a reference |
| **Review** of a wave's pull request and of a review phase's own units | **Opus** does the code review — correctness, concurrency, error paths, tests, the fixed report shape. **Fable** reads on top, bounded: behaviour against matter.js and chip at the pin, the security paths (`secure/`, the commissioning paths named above, ACL, the handshakes), and every high or medium finding for confirmation before it reaches an implementer. |
| **Citations** | A script and **Opus** check every range (file, lines, the construct the sentence names). **Fable** reads every citation that is the reason for behaviour ("as matter.js", "mirrors"), every doubtful one and a sample of the rest. |
| Work a test or generator checks at once: `make generate-matter-schema`, `gofumpt`, regenerating a ratchet, a parity case in an existing pattern; search and first reading of a source tree that a stronger model reads again | **Sonnet**, also as the model of a delegated search subagent |

Sonnet never writes a fact about matter.js or chip into the repo. Opus does
not either: it writes what Fable's fact note states. When in doubt whether a
statement is a reference fact, it is one.

## Token use

Set by the owner on 2026-10-14 ("Wichtig ist mir eine effiziente Nutzung
der Token"). A wave costs on the order of half a million to a million tokens
per implementing agent before the owner's review; these rules keep it from
doubling.

- **Read slices, not files:** `sed -n a,bp`, `grep -n` with a tight pattern,
  `head`; a whole file only when the task is the file. Never re-read what is
  in context; cite the earlier read.
- **Delegate first reads.** A source tree's inventory (matter.js, chip, this
  repo) is a Sonnet read written to a `read-*.md` with `file:line` for every
  fact; the owner spot-checks the load-bearing lines and verifies every
  matter.js or chip fact before it enters a brief, an ADR or `notes/parity/`
  — Sonnet's result is a map, never a citation.
- **Logs by their summary.** Guards run in the background with a summary log
  (HEAD before and after, one `exit` line per guard); read the summary, and
  open a guard's log only on failure, with `grep` for `FAIL`, `DATA RACE`,
  `_test.go:` and the error strings — never `cat`. CI likewise: the job log
  is fetched once to a file and grepped.
- **One turn, every independent call.** Independent reads, checks and
  background starts go out together; a wait is a `Monitor` or an `until`
  loop in the background, not polling by hand.
- **Short artefacts.** A brief names decisions and sections, not prose; a
  report follows the fixed shape (per §, guards with HEAD, differences,
  decisions, left out, questions, `by_design` candidates); a `by_design`
  entry is one paragraph with the citations and one sentence of reasoning;
  status messages to the owner are short, outcome first, in German.
- **Skip what cannot have changed.** No chip-tool run when the daemon's
  composition and FeatureMap did not move; no schema regeneration for a
  comment change; no second guard run for a notes-only commit — say what was
  skipped and why.
- **Edit by script.** Several replacements in several files are one scripted
  call with asserted anchors, not a chain of interactive edits; a generated
  file is regenerated, never patched.
- **The strongest model for the part that needs it** (2026-11-15). Fable
  reads references, judges and plans (the table above); it does not
  coordinate, format, write prose or run mechanics. A Fable agent's brief is
  bounded: the lines to read, the question, a fact note back.
- **Few turns in a long session.** A coordinator waits for several agents at
  once and integrates them together; a status message carries new
  information or is not sent; a phase starts in a fresh session.
- **The assistant says when to clear the context** (2026-11-15), without
  being asked: when a phase or pull request is merged; when the context has
  been summarised once and the remaining work is of another kind; or when
  what it still needs fits in a short hand-over and the turns are mostly
  waiting for agents or pipelines. Not while agents of the session run or an
  owner decision is open. The proposal comes with the hand-over already
  written — the state, the open points with where each goes, the next step,
  the lessons — into the memory file and the notes (never only the chat),
  and with the exact way on: `/clear`, the model to switch to (`/model`),
  and the first message, naming the files to read.
- **Guards before the pull request** (`AGENTS.md` §Commands): a red
  pipeline costs a round of coordinator turns.
- **Agents read what the brief names.** An implementing agent gets the file
  list and the pinned sources in the brief, reads those, and reports in the
  fixed shape; it does not survey the tree. One agent per brief; two only on
  disjoint paths, and the chip-tool harness is one agent's at a time.
