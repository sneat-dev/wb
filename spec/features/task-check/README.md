---
format: https://specscore.md/feature-specification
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
`<id>`; a task with active worktrees in more than one repository is a usage
error naming them (run the check inside the worktree instead). `--head`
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
  (work-log#req:brief-archive). A worktree created without a brief (`wb
  worktree create --original-prompt-file` only) uses its original prompt as
  the brief, verified against the prompt's recorded sha256, and the record
  says `brief.path: original-prompt`. A worktree with neither, or an archive
  that does not match its digest, is a finding.
- **Original prompt.** The prompt the Work Log recorded, verified against its
  sha256, or none. When it is the brief itself, the context says so instead of
  repeating it.
- **Base and head.** The base is the claim's `base_sha`; the head is resolved
  to a full commit SHA.
- **Diff.** `git diff <base> <head>` with every option that changes its text
  pinned on the command line (`--no-color --no-ext-diff --no-textconv
  --no-renames --no-relative --submodule=short --unified=3
  --inter-hunk-context=0 --full-index --diff-algorithm=myers
  --indent-heuristic --src-prefix=a/ --dst-prefix=b/`, `-c
  core.quotepath=false -c diff.suppressBlankEmpty=false`), so no user or
  repository diff setting changes it. Each hunk header keeps only its line
  ranges: the function name Git appends depends on attributes and is
  dropped. Files are sorted by path. A lockfile (`go.sum`, `go.work.sum`, `package-lock.json`,
  `npm-shrinkwrap.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`,
  `Cargo.lock`, `Gemfile.lock`, `composer.lock`, `poetry.lock`, `uv.lock`,
  `flake.lock`) or a generated file (its head version carries Go's `// Code
  generated ... DO NOT EDIT.` line, found with `git grep` at the head; a
  failed search marks no file generated) is summarised by name and line
  counts, never shown.
- **Telemetry.** The `wb run` telemetry recorded at the head (see
  task-check#req:run-telemetry): for each distinct command, its latest
  finished run, with its exit code and output tail, labelled with the brief's
  command text when the brief names it (task-check#req:brief-parse), else with
  its kind and argument digest. Every voter key value is redacted from the
  tails before they enter a request or the record. Times and operation IDs are
  never part of the context.

The context is plain text in a fixed order, each part between markers. It
holds no path of the machine, time, latency or ID, so two runs over the same
inputs send byte-identical request bodies. The record keeps the sha256 of
each input (`brief`, `original_prompt`, `base`, `head`, `diff`, `telemetry`,
`report`) and of each request body, and names the inputs that changed since
the previous task check of the same task and repository
(`changed_inputs`); of two earlier checks recorded at the same time, the
later appended is the previous one.

### REQ: brief-parse

The brief is Markdown. Headings inside fenced code blocks are ignored.

- **Acceptance criteria.** The section whose heading starts with `Acceptance
  criteria` (any level, any case), up to the next heading of the same or a
  higher level. When the section has sub-headings, each sub-heading with its
  body is one criterion (`### AC: slug` in a spec). Otherwise each top-level
  list item (`1.`, `1)`, `-`, `*` or `+` at the section's smallest list
  indentation) with every line up to the next top-level item is one
  criterion, nested bullets and `*Verify:*` lines included. Criteria are
  numbered `AC1`, `AC2`, ... in order.
- **Scope.** The section headed exactly `Scope`. Each inline code span in it
  is a path pattern: one ending in `/` or `/**` matches every path below that
  directory; any other is a `path.Match` glob on the whole repository-relative
  path. A brief with no Scope section declares no scope.
- **Checks.** The section headed exactly `Checks`. Each inline code span in
  it is a command; a leading `wb run --` is dropped, and the rest is split on
  white space into the argument vector `wb run --` would receive. A command
  matches telemetry whose argument digest (the sha256 of the JSON argument
  vector) is equal; nothing else is compared.

### REQ: mechanical

Before any model is asked, in this order:

1. the brief is found and verified, and declares at least one acceptance
   criterion;
2. the worktree has no staged, unstaged or untracked change (ignored files
   excepted);
3. the head commit and the claim's base commit exist (when either does not,
   no diff is built and the next two checks are not run);
4. every path changed between base and head matches a scope pattern, when the
   brief declares a scope;
5. every check the brief names has a finished `wb run` at the head that exited
   0.

Every failure is a finding that starts with its name (`no-brief`,
`no-criteria`, `dirty-tree`, `head-missing`, `base-missing`, `out-of-scope:
<path>`, `check-missing` naming the command, `check-failed` naming the command
and its exit code). Any finding exits 1, is
recorded as status `fix` with its findings, and no model is asked. A missing
voter key or a store that cannot take the record also exits 1 before any
model is asked, as in brief-check#req:parallel-voters.

### REQ: questions

Voters are asked one noul question per acceptance criterion (`AC<n>`: is this
criterion met by the diff, its own verification included?) and
`tests_exercise_criteria` (does each new or changed test exercise the
criterion it is for?). These requests never contain the agent's report. With
`--report <file|->`, one separate request per voter carries the context plus
the report and asks only `report_matches_diff` (do the report's claims match
the diff and the telemetry?). Each request is decided as a brief check is
(brief-check#req:consensus, brief-check#req:arbiter) by the same voters,
quorum, consensus rule and arbiter. The arbiter receives the full context of
its request, never truncated, under a prompt for finished work rather than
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
+added -deleted` per file) followed by whole changed hunks, each with its
file's header, in path order, stopping before the first hunk that would pass
the limit, and a final line saying how many hunks were shown. The record
marks that voter's request `truncated: true`.

### REQ: run-telemetry

`wb run -- <argv>` in a WB worktree records, on its events, the worktree's
`HEAD` commit when the command started (`head_sha`). When its output is not a
terminal, it also keeps the last 4096 bytes of the command's combined stdout
and stderr in `.wb/local/run/tails/<args_sha256>.json` (mode 0600, directory
0700), with the operation ID it came from; a later run of the same command
replaces it. Task check uses a tail only when its operation ID is the run it
reports. Output written to a terminal is not captured. To keep the tail, a
non-terminal run's output passes through a pipe instead of the inherited
file: a process the command leaves running in the background stops holding
that pipe after a short grace period, and the run's result is still the
command's own exit status.

### REQ: record-and-stats

Each task check appends one record with `kind: task` to the brief-check store
(brief-check#req:record), never mixed with brief checks: `ChecksForBrief`,
`Find` and `wb brief label` see brief checks only. The record holds the task,
repository, base, head, the brief, original prompt and report in full with
their digests, the input digests, the findings, each voter request's profile,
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
named check with no telemetry and one that failed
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
**Then** that voter receives the diffstat and the hunks that fit, the other
voter the whole diff, and the record marks only the first `truncated: true`.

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
- Telemetry of a command run with its output on a terminal has no tail.
- The tail file holds the command's output as it was printed; keys are
  redacted only when a task check reads it, so the file stays private (0600
  in a 0700 directory) like the rest of `.wb/local`.
- Output a background process writes after its command exited, past the
  grace period, reaches neither the terminal stream nor the tail.
- `--task` resolves a task through the active Work Log claims of this
  machine; a task whose only worktree is on another machine has no active
  worktree here, which is a usage error.
- A command matches a named check only by its exact argument vector: `go test
  ./...` run as `go test -count=1 ./...` is a different command and leaves
  the check missing.

## Open Questions

- Hooks that run `wb task check` automatically (before `wb git push`, or when
  an agent reports done) need a founder decision; none is built.
- The output-tail file and the `head_sha` event field are new local storage
  (task-check#req:run-telemetry) and await the founder's approval of their
  layout.

---
*This document follows the https://specscore.md/feature-specification*
