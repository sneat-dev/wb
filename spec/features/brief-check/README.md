---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Brief Check

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=request-change) |
**Status:** Draft
**Source Ideas:** —
**Depends On:** [Work Log](../work-log/README.md), [Agent Dispatch](../agent-dispatch/README.md)

## Summary

`wb brief check <file|->` asks decision models whether an agent task brief is
ready to dispatch. Every voting model (Jev on typesafe, D2 on
gemini-decisions) answers the same typed questions in parallel, and WB
reports READY or FIX by consensus. A disputed question goes to one arbiter
call, a read-only codex profile (Luna). Every check is recorded privately with
the brief in full, so `wb brief stats`, `wb brief show` and `wb brief label`
can analyse past checks and improve the questions.

## Problem

Briefs sent to delegated agents fail in repeatable ways: no testable
acceptance criteria, no verification command, a vague goal, a missing
authority line. A human reviewer catches some of this, slowly. One model's
answer is noisy: on 2026-12-16 D2 and Jev disagreed on the same brief's safety
question (0.02 against 0.66). Without a record of each check, nobody can tell
which question is ambiguous, which model drifts, or whether a brief that
passed was in fact ready.

## Behavior

### REQ: standard

The questions are a JSON object of named questions, from `--standard` or
`briefs.standard` in `wb.yaml`; WB ships none. A `noul` question has
`instructions` and optional `criteria` `{"true": ..., "false": ...}` and is
answered with a probability of yes. A `score` question has `instructions` and
at least two criteria levels. Key order is kept. Each question's version is
the sha256 of its compact JSON definition. A standard with no noul question,
an unknown type or malformed criteria is a usage error.

### REQ: parallel-voters

Every voting profile (`briefs.check.profiles`, else every configured voting
profile, or `--profile a,b`) is asked at once, each under its own timeout:
`--timeout` when given, else the profile's `timeout`, else one minute. The
typesafe provider sends the brief as `state.brief` with an
`Authorization: Bearer` key and the noul criteria natively. The
gemini-decisions provider sends `brief:\n<brief>` as text input with an
`x-goog-api-key` key; it does not accept criteria on noul questions, so they
are folded into the instructions. A reply with status 529 is retried once.

### REQ: keys-never-leak

A profile names its key only by environment variable (`api_key_env`). The key
is never logged, printed, stored or included in an error; provider error text
is limited to the provider's message field, truncated, with the key redacted.
A missing key fails that provider without sending a request.

### REQ: consensus

A voter votes yes when p > 0.5. Under `--consensus unanimous` (the default) a
question is agreed when every responding voter votes the same way; under
`majority`, when most do, and a tie is disputed. READY needs every noul
question to end yes and at least `min_responses` successful providers
(`--min-responses`, else `briefs.check.min_responses`, default 2, never below
1). FIX lists agreed-no questions, then disputed ones with each model's
probability. Score questions show each score and the mean and never decide
the verdict. A failed provider is reported and excluded. Too few responses is
status `error`, never READY.

### REQ: arbiter

When a noul question is disputed, or only one voter answered, WB makes one
call to the arbiter profile (`briefs.check.arbiter`; default the codex profile
named `luna`). The call is `codex exec --ephemeral --ignore-user-config
--skip-git-repo-check -s read-only -C <fresh empty 0700 directory> -m <model>
[-c model_reasoning_effort=...] --output-schema <schema> -o <answer> --json
--color never -`, with the prompt on stdin, and the whole directory is removed
afterwards. The prompt holds the brief; the original prompt when known,
labelled as the requester's words; and for each disputed question only, its
instructions, criteria and each voter's model and probability. Agreed
questions are not sent. The arbiter answers
`{"answers": {key: {"yes": bool, "why": "..."}}}`. A malformed answer is
retried once. The arbiter decides the disputed questions (`resolved_by:
arbiter`). If it fails, they stay disputed and the verdict is FIX.
`--no-arbiter` or `briefs.check.arbiter: ""` disables it. Codex documents no
option that stops `$CODEX_HOME/AGENTS.md` loading, so the arbiter still reads
the user's global instructions.

### REQ: record

Each check appends one JSON line to a private store
(`briefs.check.store`, default `<WB home>/briefs/checks.jsonl`). The
directory is 0700 and the file 0600, and past lines are never rewritten. The
record holds:

- the check ID, time and wb version;
- the standard's path and sha256;
- the brief in full with its sha256;
- the original prompt in full with its sha256, or `null`;
- each voter's provider, requested model, snapshot, latency, input tokens,
  HTTP status or error class, retries, request-body sha256 and raw answers;
- the arbiter call, its prompt sha256 and its untruncated reasoning;
- each question's version, voter consensus, final consensus and resolver;
- the verdict;
- every `--tag` and `--source`.

A store write failure is a warning and does not change the verdict.

### REQ: original-prompt

`--original-prompt <file|->` supplies the request the brief was written from.
Otherwise WB reads the original prompt recorded for the WB worktree that
contains the brief, or the one `--worktree` names. Otherwise it records
`null`. It is never required and never sent to the voters.

### REQ: check-id-and-show

Every check has a stable `check_id` (`brief-` and 24 hex digits). Text output
ends with `check: <id>`, and JSON output carries `check_id` but never the
brief or prompt text. `wb brief show <check_id>` prints the stored record:
brief and original prompt in full, every digest, the answers, the arbiter
rulings and the verdict. `--format json` prints the record exactly. An
unknown ID is a usage error. The read path is `briefcheck.Store.Find`.

### REQ: brief-lookup

`briefcheck.Store.ChecksForBrief(sha256)` returns every check of the brief
with that sha256, newest first. An empty result means the brief was never
checked. A worktree's brief is read with `worktrees.WorktreeBrief`; see
work-log#req:brief-archive.

### REQ: stats

`wb brief stats [--since <dur>]` reports:

- the number of checks and the READY/FIX/error split;
- per question, the yes rate, the dispute rate and the arbitration rate;
- per voter, agreement with the consensus, p50/p95 latency, mean input
  tokens, failure share and accuracy against labels;
- the arbiter's failure share and latency, how often it sided with each
  voter, and its accuracy.

`--disputes [--question <key>]` lists arbitrated cases newest first, each with
its question version, each voter's snapshot and probability, and the
arbiter's answer and full reasoning. It also reports, per question version,
the dispute rate and the arbiter's agreement with each voter.

### REQ: label

`wb brief label <check_id> <question> yes|no [--note]` appends a ground-truth
label for one noul question of a recorded check. The latest label for a check
and question wins. Labels never rewrite past records.

### REQ: exit-codes

`wb brief check` exits 0 for READY, 1 for FIX or error, and 2 for usage.
`stats`, `show` and `label` exit 0 on success and 2 on usage; `show` and
`label` exit 1 when the store cannot be read or written.

## Acceptance Criteria

### AC: agreed-ready-without-arbiter

**Requirements:** brief-check#req:consensus, brief-check#req:arbiter, brief-check#req:check-id-and-show

**Given** two voters that both answer yes to every noul question
**When** `wb brief check brief.md` runs
**Then** it prints READY, makes no arbiter call, exits 0, and its last line is
`check: <check_id>`.

### AC: majority-and-tie

**Requirements:** brief-check#req:consensus

**Given** three voters split two to one on a question, and in another check
two voters split one to one
**When** checks run under `unanimous` and under `majority`
**Then** the two-to-one split is disputed under unanimous and decided by the
majority under majority; the one-to-one tie is disputed under both.

### AC: arbiter-decides-disputes

**Requirements:** brief-check#req:arbiter

**Given** voters that disagree on one question
**When** the check runs with an arbiter that answers yes, and again with one
that answers no
**Then** the arbiter is sent only that question with both voters'
probabilities, its answer decides the question (READY for yes, FIX for no),
and the record stores `resolved_by: arbiter` and its reasoning.

### AC: arbiter-failure-and-lone-voter

**Requirements:** brief-check#req:arbiter, brief-check#req:consensus

**Given** an arbiter that fails, and separately one voter that is down
**When** the checks run
**Then** a failed arbiter leaves the question disputed and the verdict FIX. A
lone voter's answers go to the arbiter, and the check is an error when the
responses fall below `min_responses`.

### AC: request-shapes-and-keys

**Requirements:** brief-check#req:parallel-voters, brief-check#req:keys-never-leak

**Given** a fake HTTP transport
**When** each provider is asked
**Then** typesafe sends `state.brief`, a Bearer key and native noul criteria;
gemini-decisions sends text input, `x-goog-api-key` and criteria folded into
the instructions. A 529 is retried exactly once. No error, output or record
contains the key.

### AC: arbiter-argv-and-prompt

**Requirements:** brief-check#req:arbiter, brief-check#req:original-prompt

**Given** a fake codex runner
**When** the arbiter is called with an original prompt
**Then** the argv is exactly the read-only shape in brief-check#req:arbiter,
the work directory is fresh, empty and 0700 and is removed afterwards, and the
stdin prompt holds the brief, the requester's words and only the disputed
questions.

### AC: record-carries-brief-and-digests

**Requirements:** brief-check#req:record, brief-check#req:original-prompt

**Given** a check with `--original-prompt`, `--tag` and `--source`
**When** it completes
**Then** the store line holds:

- the brief text in full with its sha256;
- the original prompt in full with its sha256;
- the standard sha256 and each question's version;
- each voter's request sha256 and the arbiter prompt sha256;
- the tags and the source.

The file is mode 0600. A check with no original prompt records `null`.

### AC: show-and-lookup

**Requirements:** brief-check#req:check-id-and-show, brief-check#req:brief-lookup

**Given** recorded checks of one brief at three times and one check of
another brief
**When** `wb brief show <id>` runs, and `ChecksForBrief` is asked for each
brief and for an unchecked one
**Then** show prints the brief, original prompt, digests and verdict, and an
unknown ID exits 2. The lookup returns the three checks newest first, then
the one check, then none.

### AC: stats-and-disputes

**Requirements:** brief-check#req:stats, brief-check#req:label

**Given** a store with a READY check, a FIX check whose dispute the arbiter
settled, a check with a timed-out voter and a failed arbiter, and a
superseded label
**When** `wb brief stats` and `wb brief stats --disputes` run
**Then** they report the verdict split, rates, model agreement, failure share,
latency percentiles, arbiter side rates and label accuracy using the latest
label. The disputed cases are listed newest first with the arbiter's
reasoning.

### AC: usage-errors

**Requirements:** brief-check#req:exit-codes, brief-check#req:standard

**Given** a non-positive timeout, an unknown consensus rule, an unreadable or
invalid standard, an unknown profile, an unreachable `--min-responses`, or an
empty brief
**When** `wb brief check` runs
**Then** it exits 2 before asking any model.

## Accepted Risks

- The arbiter reads the user's global `$CODEX_HOME/AGENTS.md`: Codex has no
  per-invocation switch to stop it. Running codex with a private
  `CODEX_HOME` would avoid this, but it risks rotating the real login's
  refresh token, so it is not done.

## Open Questions

None.
