---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Task Check

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/task-check?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/task-check?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/task-check?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/task-check?op=request-change) |
**Status:** Draft
**Source Ideas:** —
**Depends On:** [Brief Check](../brief-check/README.md), [Work Log](../work-log/README.md)

## Summary

`wb task check` is the last step of an agent's work. WB builds, from IDs and
commits alone, a deterministic context for the decision models: the
worktree's brief, the original prompt, the base and head commits, a
canonical diff and the `wb run` telemetry at the head. It first checks the
mechanical facts (clean tree, head exists, changed paths in scope, named
checks passed), then asks the voters and arbiter of `wb brief check` whether
each of the brief's acceptance criteria is met by the diff. The verdict is
READY or FIX, with brief check's exit codes, and every check is recorded in
the brief-check store with `kind=task`.

## Problem

A worker's "done" is only a claim. The orchestrator re-reads diffs by hand,
and reviewers spend whole rounds finding unmet acceptance criteria. An agent
asked to summarise its own work tends to report what it meant to do, and a
model shown that report judges the report, not the diff.

## Behavior

### REQ: invocation

`wb task check` runs inside a WB worktree and checks its `HEAD`. `wb task
check --task <id> [--head <sha>]` checks the one active worktree of task
`<id>`, found through each active claim's settled relocation receipts (a
claim whose relocation chain cannot be verified is an error, never its old
path); a task with active worktrees in more than one repository is a usage
error naming them (run the check inside the worktree instead), and a
worktree whose claim names another task is a usage error. `--head`
defaults to the worktree's `HEAD` and may name any commit. `--report
<file|->` adds the agent's report (see task-check#req:questions). The decision
flags of `wb brief check` apply unchanged: `--config`, `--profile`,
`--consensus`, `--min-responses`, `--arbitrate`, `--timeout`,
`--arbiter-timeout` and `--format json`. No standard is read: the questions
come from the brief.

### REQ: context

The context is built only from what WB recorded and Git holds:

- **Brief.** The creation brief archived on the worktree's Work Log claim,
  read whole and verified against its recorded sha256 by the Work Log view,
  which returns its body only when `wb task check` asks for it
  (work-log#req:brief-archive). A worktree created without a brief, or an
  archive that does not match its digest, is a `no-brief` finding: the
  original prompt never stands in for the brief.
- **Original prompt.** The prompt the Work Log recorded, verified against the
  immutable claim's `prompt_sha256` (never the journal's own digest), or
  none. The prompt journal ends every file with a newline, so the body
  without that final newline also verifies.
- **Base and head.** The base is the claim's `base_sha`; the head is resolved
  to a full commit SHA.
- **Diff.** `git diff <fork point> <head>`, where the fork point is `git
  merge-base <claim base> <head>` and is what the record keeps as `base`.
  For a head that descends from the claim's base (the usual case) the fork
  point is that base; it differs only when the head does not (a rebase onto
  newer work, a reset, or `--head` naming another line), and then commits
  on the base side are not counted as the agent's work. With every option that changes its text
  pinned on the command line (`--no-color --text --no-ext-diff --no-textconv
  --no-renames --no-relative --ignore-submodules=none -O/dev/null
  --submodule=short --unified=3 --inter-hunk-context=0 --full-index
  --diff-algorithm=myers --indent-heuristic --src-prefix=a/ --dst-prefix=b/`,
  `-c core.quotepath=false -c core.bigFileThreshold=2g -c
  diff.suppressBlankEmpty=false -c core.attributesFile=/dev/null`), and Git
  run without `GIT_DIFF_OPTS`, `GIT_EXTERNAL_DIFF`, `GIT_CONFIG_PARAMETERS`,
  `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_*`, `GIT_CONFIG_VALUE_*`,
  `GIT_CONFIG_SYSTEM` and `GIT_ATTR_SOURCE` and with `GIT_CONFIG_NOSYSTEM=1`
  and `GIT_ATTR_NOSYSTEM=1`, so no environment, user or repository diff
  setting changes it. `--text` keeps every attribute source
  (`$GIT_DIR/info/attributes`, `.gitattributes`, `core.attributesFile`:
  `-diff`, `binary`, a diff driver's `binary`, `textconv`, `command` or
  `algorithm`) from changing or hiding a patch; WB itself summarises a patch
  holding a NUL byte as a binary file, by name and line counts. Each hunk header keeps only its line ranges: the
  function name Git appends depends on attributes and is dropped. Files are
  sorted by path; a path whose type changed has two patches, kept in Git's
  order. A lockfile (`go.sum`, `go.work.sum`, `package-lock.json`,
  `npm-shrinkwrap.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`,
  `Cargo.lock`, `Gemfile.lock`, `composer.lock`, `poetry.lock`, `uv.lock`,
  `flake.lock`) is summarised by name and line counts, never shown. Generated
  files are shown like any other; a large one is bounded by
  task-check#req:large-diffs.
- **Telemetry.** The `wb run` telemetry recorded at the head (see
  task-check#req:run-telemetry): for each distinct command, its latest
  finished run and its exit code, labelled with the brief's command text when
  the brief names it (task-check#req:brief-parse), else with its kind and
  argument digest. An event whose argument digest is not 64 lowercase hex
  characters is ignored. A line of the event log that is not valid JSON or
  uses a newer schema is the finding `telemetry-unreadable` naming its line
  number, and no run result is read: the unreadable line could be the
  latest run of a check, which an older pass must not stand in for. No
  command output is read. Times and operation IDs are never part of the
  context.

The context is plain text in a fixed order, each part between markers. It
holds no path of the machine, time, latency or ID, so two runs over the same
inputs send byte-identical request bodies. The record keeps the sha256 of
each input (`brief`, `original_prompt`, `base`, `head`, `diff`, `telemetry`,
`report`) and of each request body, and names the inputs that changed since
the previous task check of the same task and repository
(`changed_inputs`); of two earlier checks recorded at the same time, the
later appended is the previous one.

### REQ: brief-parse

The brief is parsed as CommonMark by goldmark (`github.com/yuin/goldmark`,
no extensions); sections, list items, code spans and fenced code blocks are
read from its syntax tree, so the brief means to task check what it means to
any CommonMark renderer. Headings are goldmark's heading nodes at any level,
ATX and setext alike, named by their rendered text (goldmark's HTML for the
heading with its tags stripped, so `Ch&#101;cks` is Checks).
Acceptance criteria and Checks run from their heading to the next heading
of the same or a higher level among the document's top-level blocks, so a
`### Lint` sub-section adds its checks; Scope ends at the next top-level
heading of any level, so a `### Out of scope` sub-heading never widens it. Only the first matching top-level heading
counts. A second Acceptance criteria, Scope or Checks heading anywhere is
the finding `duplicate-section`, and one inside a list item or block quote
is the finding `nested-section`, so no section is silently shadowed or
left unread. A leading front-matter block as spec files carry (a `---`
first line, then only plain `key: value` lines, then `---` or `...`) is
blanked before goldmark sees the brief, keeping line numbers; any other
content between a leading `---` and such a closing line is the finding
`front-matter-unsupported`, because such a block could hide a section. A brief line holding white space other than
spaces, tabs and line ends, or any other control character, is the finding
`brief-unsupported-whitespace`, because Markdown, the shell and Go disagree
on what such a line is.

- **Acceptance criteria.** The section whose heading starts with `Acceptance
  criteria` (any level, any case), up to the next heading of the same or a
  higher level. When the section has sub-headings, each sub-heading with its
  body is one criterion (`### AC: slug` in a spec). Otherwise each item of
  the section's top-level lists, with every line up to the next such item,
  is one criterion, nested bullets, blank lines and unindented `*Verify:*`
  paragraphs included. Criteria are
  numbered `AC1`, `AC2`, ... in order.
- **Scope.** The section headed exactly `Scope`. The first code span of each
  list item (outside its nested lists) is a path pattern; any other code
  span is prose: one ending in `/` or `/**` matches every path below that
  directory; any other is a `path.Match` glob on the whole repository-relative
  path. A brief with no Scope section declares no scope; a Scope section that
  names nothing is the finding `brief-section-empty`.
- **Checks.** The section headed exactly `Checks`. The first code span of
  each list item (outside its nested lists) is a command, and so is each
  non-blank line of a fenced code block that does not start with `#`; any
  other code span is prose. A command is split on ASCII spaces and tabs
  only, a leading `wb run` or `wb run --` is dropped, and the rest is the
  argument vector `wb run --` would receive. A command containing `'`, `"`,
  `\`, `$`, `;`, `|`, `<`, `>`, `*`, `?`, `~` or a backtick, an `&&` other
  than a leading `cd DIR &&`,
  or a leading `NAME=value` is the finding `check-unsupported`, naming its
  line number and never its text. A
  Checks section that yields no command is the finding
  `brief-section-empty`. A command
  matches telemetry whose argument digest (the sha256 of the JSON argument
  vector) is equal and whose recorded `cwd` is the worktree root (`.`); a
  check written `cd DIR && cmd` (a leading `wb run --` of `cmd` dropped too)
  matches a run of `cmd` whose `cwd` is `DIR`, cleaned. An event with no
  `cwd` (recorded before the field existed) matches no named check. Nothing
  else is compared.

### REQ: mechanical

Before any model is asked, in this order:

1. the brief is found and verified, and declares at least one acceptance
   criterion (a worktree created without `--brief-file` has none to find);
2. the worktree has no staged, unstaged or untracked change (ignored files
   excepted);
3. the head commit and the claim's base commit exist and share history (when
   either does not, or they do not, no diff is built and the next checks are
   not run);
4. the diff changes something;
5. every path changed between the fork point and head matches a scope
   pattern, when the brief declares a scope;
6. every check the brief names has a finished `wb run` at the head that exited
   0.

Independently, no configured API key value (`decisions.profiles.<name>.api_key_env`
of every profile, trimmed) may appear in the task, repository, brief,
original prompt, diff, telemetry or report. Each input holding one is a
`secret-in-input` finding naming the input, never the value; such a check
replaces every other finding with these, and its record keeps the input
digests but no input text, task, repository, previous check or changed
inputs. Before anything reads or echoes an argument, every flag value given
(the `--report` path, `--head`, `--task`, `--config` and the rest), the
current directory and the projects root are scanned the same way, right
after the configuration loads (it names the keys, so its path is the one
argument read first) and before the store is resolved or any flag is
validated or echoed; a key there exits 1 with nothing read, sent or
recorded.

Every failure is a finding that starts with its name (`no-brief`,
`no-criteria`, `brief-section-empty`, `brief-unsupported-whitespace`,
`front-matter-unsupported`, `duplicate-section`, `nested-section`,
`check-unsupported`, `telemetry-unreadable`, `dirty-tree`, `head-missing`,
`base-missing`, `base-unrelated`, `empty-diff`, `diff-too-large`,
`out-of-scope: <path>`, `check-missing` naming the command, `check-failed` naming the command
and its exit code). Any finding exits 1, is
recorded as status `fix` with its findings, and no model is asked. A missing
voter key or a store that cannot take the record also exits 1 before any
model is asked, as in brief-check#req:parallel-voters, and so does a record
that would pass the store's line limit (64 MiB): its size is estimated from
the inputs plus room for what the record keeps of each answer to come, sized
from the real profile names, providers and models and the 200-byte bounded
snapshot, each counted six times over for JSON escaping, once per place the
record repeats it (per voter and request, and again per vote), plus fixed
room per voter request (8 KiB), vote (256 bytes) and question (1 KiB), and
12 MiB per arbiter, whose answer file of at most 1 MiB is kept twice and may
grow sixfold when JSON escapes it.

### REQ: questions

Voters are asked one noul question per acceptance criterion (`AC<n>`: is this
criterion met by the diff, its own verification included?) and
`tests_exercise_criteria` (does each new or changed test exercise the
criterion it is for?). These requests never contain the agent's report. With
`--report <file|->`, one separate request per voter carries the context plus
the report and asks only `report_matches_diff` (do the report's claims match
the diff and the telemetry?). Each request is decided as a brief check is
(brief-check#req:consensus, brief-check#req:arbiter) by the same voters,
quorum, consensus rule and arbiter, except that every request's voters are
asked before any arbiter: in `decisive` mode no arbiter is asked once
another request has made READY impossible (a question agreed no or
answered no by a lone voter, or too few voters). The arbiter receives the context of its request, its diff bounded
as task-check#req:large-diffs says, under a prompt for finished work rather than
for a brief.

### REQ: verdict

READY needs no mechanical finding, the criteria request READY and, with a
report, the report request READY. Any FIX makes FIX; too few voters on either
request is status `error`. Exit codes mirror `wb brief check`: 0 READY, 1 FIX,
findings or error, 2 usage. Text output lists the findings or the per-question
table, names the changed inputs, and ends with `check: task-<24 hex>`. JSON
output carries the check ID, commits, findings, input and request digests,
the changed inputs and the outcomes without the arbiter's reasoning, never
the brief, prompt, report or telemetry text.

### REQ: large-diffs

Each decision profile may set `max_input_bytes` in `wb.yaml`; unset means
32768 bytes, the size at which Jev answered accurately. When the canonical
diff is larger than a voter's limit, that voter is sent the diffstat (`path |
+added -deleted` per file), then, in path order, each changed hunk that still
fits with its file's header and, in place of each that does not, the line
`[<path>: hunk of N lines omitted]`, and a final line saying how many hunks
were shown. The record marks that voter's request `truncated: true`. The
arbiter is sent the diff bounded the same way to the largest voter limit;
no request is unbounded. When a voter's bounded diff would show less than
half of the changed lines (files summarised by name not counted), the check
is the finding `diff-too-large`, naming the voter, the lines it would see,
its limit and the diff's size, and no model is asked.

### REQ: run-telemetry

`wb run -- <argv>` in a WB worktree records, on its events, the worktree's
`HEAD` commit sampled immediately before the command starts, after CPU
admission (`head_sha`): a command queued while the checkout moved records
the commit it ran against. The founder approved this storage: "Approve
both (Recommended)". The command's output is neither
captured nor redirected. Evidence for a named check is its exit code at
`head_sha`.

Each event also records `cwd`, the directory the command ran in relative to
the worktree root with forward slashes (`.` for the root), so a run of the
same command from a subdirectory never stands in for the check the brief
names at the root. Status of this stored field: cwd (relative to the worktree root) recorded on each wb run event: approved by the founder on 2026-12-18 ("Approve (Recommended)").
A run that is no named check is listed with its directory when it is not
the root.

Output tails were dropped on 2026-12-18 after review (privacy, ordering and terminal-capture risks); evidence is exit code at head_sha.

### REQ: record-and-stats

Each task check appends one record with `kind: task` to the brief-check store
(brief-check#req:record), never mixed with brief checks: `ChecksForBrief`,
`Find` and `wb brief label` see brief checks only. The record holds the task,
repository, base, head, the brief, original prompt and report in full with
their digests (only the digests after a `secret-in-input` finding), the input digests, the findings, each voter request's profile,
kind (`criteria` or `report`), body sha256 and `truncated` flag, and the
criteria and report outcomes as brief check records them. `wb brief show
<task-id>` prints it. `wb brief stats` reports task checks in a separate
`task checks` section with the same measures as brief checks, the criteria
and report requests of one check counted as one check.

## Acceptance Criteria

### AC: deterministic-context

**Requirements:** task-check#req:context, task-check#req:brief-parse

**Given** the same brief, prompt, commits, diff and telemetry
**When** the context and request bodies are built twice, and again with only
the report changed
**Then** the bodies are byte-identical, and the second build changes only the
report request's sha256 while the record's `changed_inputs` is `[report]`.

### AC: mechanical-first

**Requirements:** task-check#req:mechanical

**Given** a dirty tree, a missing head, a path outside the declared scope, a
named check with no telemetry, one that failed, a worktree without an
archived brief, a configured key value in the brief or report, and a record
too large for the store
**When** `wb task check` runs with a provider that fails the test if called
**Then** each exits 1 with its named finding and no model is asked.

### AC: questions-exclude-report

**Requirements:** task-check#req:questions

**Given** a brief with three criteria and a report
**When** the questions and request bodies are built
**Then** the criteria request asks `AC1`..`AC3` and `tests_exercise_criteria`
and contains no report text; the report request asks only
`report_matches_diff` and contains the report.

### AC: verdicts

**Requirements:** task-check#req:verdict

**Given** voters that agree, voters that disagree with an arbiter that
decides, and an arbiter that fails
**When** the task check runs
**Then** it is READY (exit 0), the arbiter's answer decides, and FIX (exit 1)
respectively.

### AC: truncation

**Requirements:** task-check#req:large-diffs

**Given** a diff larger than one voter's `max_input_bytes`
**When** the requests are built
**Then** that voter receives the diffstat, the hunks that fit and a note for
each that does not, the other voter the whole diff, and the record marks only
the first `truncated: true`; a voter that would see less than half the
changed lines makes the finding `diff-too-large`.

### AC: store-and-stats

**Requirements:** task-check#req:record-and-stats

**Given** a store with brief checks and task checks
**When** it is read and `wb brief stats` runs
**Then** task records round-trip as `kind: task`, brief lookups never return
them, and stats prints them in their own section.

## Accepted Risks

- A command's telemetry is matched to the head the worktree had when it
  started. A run on a dirty tree whose changes were later discarded rather
  than committed still counts for that head.
- The voters receive the context in the provider's brief field (`state.brief`
  or the `brief:` text input), because the decision APIs have one input.
- The models see each command's exit code only, never its output, so a
  command that exits 0 while printing failures counts as passing.
- A key value is found only verbatim; an encoded or split key is not.
- `--task` resolves a task through the active Work Log claims of this
  machine; a task whose only worktree is on another machine has no active
  worktree here, which is a usage error.
- A command matches a named check only by its exact argument vector: `go test
  ./...` run as `go test -count=1 ./...` is a different command and leaves
  the check missing.
- Task check guards an honest agent's mistakes, not a hostile agent. The
  `wb run` telemetry lives inside the worktree the agent controls, so an
  agent can forge a passing run by writing the event log; nothing signs it.
- The diff runs from the fork point with the immutable claim base, so after
  a sync or rebase onto newer main the upstream changes enter the diff; this
  fails safe, as a FIX with upstream paths out of scope, never a false READY.
- A hunk that fits is shown whole and one that does not is only noted, so a
  voter may judge a change from half of its hunks.
- Fixture-heavy work (large test data beside small code) can be
  `diff-too-large` though the code itself would fit.
- Only the first code span of a Scope or Checks list item is read; a second
  span in the same item is ignored (in Scope this narrows the scope, which
  fails safe).
- A check's result depends on the environment it ran in (environment
  variables, tool versions, caches, network); the same argument vector at the
  same head may pass for the agent and fail elsewhere. Task check records
  what ran, not that it would pass again.

## Open Questions

- Hooks that run `wb task check` automatically (before `wb git push`, or when
  an agent reports done) need a founder decision; none is built.

---
*This document follows the https://specscore.org/feature-specification*
