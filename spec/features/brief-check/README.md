---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Brief Check

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/brief-check?op=request-change) |
**Status:** Draft
**Source Ideas:** —
**Depends On:** [Work Log](../work-log/README.md), [Agent Dispatch](../agent-dispatch/README.md)

## Summary

`wb brief check <file|->` asks decision models whether an agent task brief is
ready to dispatch. Every distinct voting model (Jev on typesafe, D2 on
gemini-decisions) answers the same typed questions in parallel, and WB
reports READY or FIX by consensus. A disputed question that could change the
verdict goes to one arbiter call, a read-only, tool-less codex profile (Luna).
Every check is recorded privately with the brief in full, so `wb brief
stats`, `wb brief show`, `wb brief checks` and `wb brief label` can analyse
past checks and improve the questions.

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
an unknown type, malformed, null or empty criteria, empty score levels, a
repeated key or trailing data is a usage error.

### REQ: parallel-voters

Every voting profile (`briefs.check.profiles`, else every configured voting
profile, or `--profile a,b`) is asked at once, each under its own timeout:
`--timeout` when given, else the profile's `timeout`, else one minute.
Profiles naming the same provider and model are one voter: the model is asked
once and WB notes which aliases it collapsed. Two profiles naming different
aliases of one model (`jev-latest` and `jev-1.14.0`) are a configuration
mistake that WB does not detect. A profile name or model longer than 128
bytes is refused when the configuration loads, because both are repeated on
every vote a record keeps. The typesafe provider sends the
brief as `state.brief` with an `Authorization: Bearer` key and the noul
criteria natively. The gemini-decisions provider sends `brief:\n<brief>` as
text input with an `x-goog-api-key` key; it does not accept criteria on noul
questions, so they are folded into the instructions. A reply with status 529
is retried once. A malformed reply (see brief-check#req:strict-answers) is not
retried, so a bad reply is never paid for twice.

Before any model is asked, every voter's key variable must hold more than
whitespace and the store must open for appending (brief-check#req:record). A
missing key or a store that cannot take the record exits 1, and no model is
asked.

### REQ: strict-answers

A reply is checked before anything in it is redacted or kept. A voter's reply
is at most 4 MiB (WB reads one byte more, and a larger reply is refused
whole, never cut to a prefix), one JSON value with no trailing data and no
repeated key. Every object's field names must be exactly the expected ones,
case included: the top level `answers` and optionally `model` and `usage`;
each answer `type` and optionally `noul`, `score`, `confidence`, `legend` and
`probabilities` (the fields the two APIs return). So `"noul": 0.1, "NOUL":
0.9` is refused rather than read as either. The reply answers every question
it was asked and no other, each with the question's type: a noul answer
carries a probability in [0, 1] and no score or legend; a score answer a
score from 0 to the index of the question's last level, level probabilities
and a `legend` (level index to text) keyed by those indexes only, and no
probability of yes. A `confidence` is a number in [0, 1] and legend text is
not empty. Any other type, `null` or a nested object, is refused. A reply that holds the key anywhere,
or whose model snapshot decodes to text holding it, is refused, because
redaction would change it.

The arbiter's answer file is at most 1 MiB and holds exactly `answers`, each
question it was sent with exactly a boolean `yes` (never `null`) and a
non-blank `why`: `"yes": false, "YES": true` is refused. A malformed arbiter
answer is retried once, then the call fails; a malformed voter reply fails the
voter at once.

### REQ: keys-never-leak

A profile names its key only by environment variable (`api_key_env`). The key
is never logged, printed, stored or included in an error. Check output, text
and JSON, carries only fixed error messages (`HTTP 401`, `network error`,
`malformed reply`, ``codex exited 1; check `codex login status` ``) and never a
provider- or model-supplied string, key or field name. The detail behind a
failure (the provider's error message field, a transport error, what was
malformed) is redacted, bounded to 200 bytes and kept as `error_detail` in
the private record only, which `wb brief show --format json` prints. The snapshot a reply
reports is kept with control characters and newlines removed, bounded to 200
bytes. The HTTP client refuses every redirect, so a key header is never
replayed to another host. A missing key stops the whole check before any
request (brief-check#req:parallel-voters).

### REQ: consensus

A voter votes yes when p > 0.5. Under `--consensus unanimous` (the default) a
question is agreed when every responding voter votes the same way; under
`majority`, when most do, and a tie is disputed. Only distinct voters count
toward `min_responses` (`--min-responses`, else
`briefs.check.min_responses`, default 2); the arbiter never stands in for a
missing voter, and a lone voter's answers are never arbitrated. A
`min_responses` above the number of distinct voters is a usage error of `wb
brief check`, decided after its flags are applied; loading the configuration
never checks it, so `stats`, `show`, `label` and `checks` work with any
parseable configuration. An explicit 1 is accepted with a warning that one
voter may decide. Fewer responding voters
than `min_responses` is status `error` (exit 1), never READY. READY needs the
quorum and every noul question to end yes. FIX lists agreed-no questions,
then disputed ones with each model's probability. Score questions show each
score and the mean and never decide the verdict. A failed provider is
reported and excluded.

### REQ: arbiter

`--arbitrate` (or `briefs.check.arbitrate`) chooses when the arbiter profile
(`briefs.check.arbiter`; default the codex profile named `luna`) is called:

In every mode the arbiter is called only once the voter quorum is met; a
dispute left for want of it is recorded as `arbiter_skipped: no-quorum`.

- `decisive` (the default) calls it only when its answer can change the
  verdict: some noul question is disputed and no question is agreed no or
  answered no by a lone voter (`single`, which stands when `min_responses`
  is 1).
  Otherwise the record carries `arbiter_skipped: non-decisive` and the
  output says `arbiter: skipped(non-decisive)`.
- `always` calls it whenever a noul question is disputed.
- `never` (or `briefs.check.arbiter: ""`) never calls it. An empty
  `--arbitrate=` is a usage error, not the default.

The record carries the mode. The arbiter must be a codex profile whose model
is on WB's arbiter allowlist (`gpt-6-luna`); any other is a usage error of
`wb brief check`, unless it runs with `--arbitrate never`.

Before the decision, WB runs `codex features list`, in the arbiter's
environment, and disables every feature it lists. Each listed line must be a
name (lower-case letters, digits, `_` and `.`, never starting with `-`), a
one- or two-word stage and `true` or `false`. The listing is read whole up
to 1 MiB, never as a tail. A listing that fails for any reason (a non-zero
exit, a kill, more than 1 MiB, any other shape, or no feature at all)
fails arbitration with the fixed message `codex features could not be
listed; no arbitration`, before any decision call, and the verdict is FIX.

The call is `codex exec --ephemeral --ignore-user-config --skip-git-repo-check
-s read-only -C <fresh empty 0700 directory> -m <model>`, then `--disable
<feature>` for each feature above, then `-c web_search="disabled"`, WB's
Codex hardening overrides (shared with the agent harness:
`approval_policy="never"`, `shell_environment_policy.inherit="core"` and the
credential exclusions), `[-c model_reasoning_effort=...]`, `--output-schema
<schema> -o <answer> --json --color never -`, with the prompt on stdin; the
directory is removed afterwards. The arbiter therefore has no tool and can
read nothing but its prompt. It runs with a minimal environment: `PATH`,
`HOME`, `CODEX_HOME`, `TMPDIR`, `LANG`, `LC_*`, the proxy variables, codex's
own credentials `OPENAI_API_KEY` and `CODEX_API_KEY`, and its TLS trust
`SSL_CERT_FILE` and `CODEX_CA_CERTIFICATE`; a voter's key variable is never
passed, even if it is one of these. Its stderr never reaches error text; a
failed codex reports ``codex exited N; check `codex login status` ``. An
attempt is recorded only once the codex process has started: a failure to
find codex, prepare its directory or start it is an arbiter error with no
attempt. `--timeout` bounds the voters only; the arbiter has
`--arbiter-timeout`, else the arbiter profile's `timeout`, else two minutes.

The prompt holds the brief; the original prompt when known, labelled as the
requester's words; and for each disputed question only, its instructions,
criteria and each voter's explicit vote and full probability (at least three
decimals). Agreed questions are not sent. The arbiter decides the disputed
questions (`resolved_by: arbiter`). If it fails, they stay disputed and the
verdict is FIX, whatever `min_responses` is. Check output names the
arbiter's ruling and points to `wb brief show` for its reasoning; check JSON
omits the reasoning, which only the private record and `show` carry. Codex
documents no option that stops `$CODEX_HOME/AGENTS.md` loading, so the
arbiter still reads the user's global instructions.

### REQ: record

Each check appends one JSON line to a private store
(`briefs.check.store`, default `<WB home>/briefs/checks.jsonl`). The store
format starts at this release: no earlier version of `wb brief` shipped, so
there is no older record to read or migrate. The
directory must be 0700 and the file 0600, owned by the user and not a
symlink; every open, append or read, tightens a wider mode and refuses a
symlink, another owner or a non-regular file. A final line a crash left
unterminated gets its newline before the next record. A record over the
store's 64 MiB line limit is refused, and a reader skips an oversized line.
Past lines are never rewritten. The record holds:

- the check ID, time and wb version;
- the standard's path and sha256;
- the brief in full with its sha256;
- the original prompt in full with its sha256, or `null`;
- each voter's provider, requested model, snapshot, latency, HTTP status or
  error class with its fixed message and private `error_detail`, retries,
  request-body sha256 and raw answers;
- every attempt of every call (voters, retries, failures and a killed
  arbiter included) with its HTTP status and its input, cached-input, output
  and reasoning tokens, each `null` when the provider did not report it;
- the arbitration mode, the arbiter call or why it was skipped, its prompt
  sha256 and its untruncated reasoning;
- each question's version, voter consensus, final consensus and resolver;
- the verdict;
- every `--tag` and `--source`.

Before any model is asked, the store is opened for appending and validated
exactly as an append would; a store that cannot take the record exits 1 and
nothing is paid for. A write that still fails after the calls is a warning
and does not change the verdict.

### REQ: original-prompt

`--original-prompt <file|->` supplies the request the brief was written from.
Otherwise WB reads the original prompt recorded for the WB worktree that
contains the brief, or the one `--worktree` names; a recorded prompt over
1 MiB is refused like an explicit one. Otherwise it records `null`. It is
never required and never sent to the voters.

### REQ: check-id-and-show

Every check has a stable `check_id` (`brief-` and 24 hex digits). Text output
ends with `check: <id>`, and JSON output carries `check_id` but never the
brief or prompt text. `wb brief show <check_id>` prints the stored record:
brief and original prompt in full, every digest, the answers, the arbiter
rulings and the verdict. `--format json` prints the record exactly. An
unknown ID is a usage error. The read path is `briefcheck.Store.Find`. A
`task-` ID prints a task check instead (task-check#req:record-and-stats).

### REQ: brief-lookup

`briefcheck.Store.ChecksForBrief(sha256)` returns every check of the brief
with that sha256, newest first. An empty result means the brief was never
checked. `wb brief checks <brief-file|sha256> [--format json]` lists them:
check ID, time, verdict, agreed-no and disputed questions, never the brief
text or reasoning. A worktree's creation brief digest is shown by `wb worktree log`;
see work-log#req:brief-archive.

### REQ: stats

`wb brief stats [--since <dur>]` reports:

- the number of checks and the READY/FIX/error split, how many checks called
  the arbiter and how many skipped it (non-decisive or no quorum);
- per question, the yes rate over decided outcomes, and the dispute and
  arbitration rates over outcomes at least two voters answered; error checks
  never enter these rates;
- per voting model, grouped by provider and the snapshot it reported (with
  the profiles that used it): agreement with a shared consensus (a lone
  voter never agrees with itself), p50/p95 latency, failure share, accuracy
  against labels, and the input, cached-input, output and reasoning tokens
  of every attempt with the count of attempts that did not report each. A
  call that reported no snapshot is grouped under `<requested model>
  (snapshot unknown)`, never under a snapshot seen in another call;
- the arbiter's failure share, latency, tokens, how often it sided with each
  model, and its accuracy.

Task checks are never counted among these; they follow in their own section
(task-check#req:record-and-stats), which is absent when the store holds none.

`--disputes [--question <key>]` lists arbitrated cases newest first, each with
its question version, each voter's snapshot and probability, and the
arbiter's answer and full reasoning. It also reports, per question version,
the dispute rate (checks with at least two voters, error checks excluded) and
the arbiter's agreement with each model.

### REQ: label

`wb brief label <check_id> <question> yes|no [--note]` appends a ground-truth
label for one noul question of a recorded check. The latest label for a check
and question wins. Labels never rewrite past records.

### REQ: exit-codes

`wb brief check` exits 0 for READY, 1 for FIX, error, a missing voter key or
a store that cannot be resolved or opened, and 2 for usage. `checks`, `stats`, `show` and `label` exit 0
on success, 1 when the store cannot be resolved, read or written, and 2 on
usage.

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

**Given** jev answering yes, d2 timing out and an arbiter that would answer
yes; separately an arbiter that fails with `min_responses: 1`
**When** the checks run
**Then** the first is status `error` (exit 1) without arbitration, and the
failed arbiter leaves the question disputed and the verdict FIX.

### AC: quorum-and-aliases

**Requirements:** brief-check#req:consensus, brief-check#req:parallel-voters

**Given** `briefs.check.profiles: [jev]` with the default `min_responses`,
and separately two profiles naming one provider and model
**When** `wb brief stats` runs, then `wb brief check`, then `wb brief check
--profile jev,d2`
**Then** stats succeeds; the first check is a usage error naming the
distinct voter count and the second runs; the aliases are asked once and
count as one voter.

### AC: decisive-arbitration

**Requirements:** brief-check#req:arbiter

**Given** a check with one question agreed no and another disputed, and a
check with a dispute but too few voters
**When** each runs under `decisive` and under `always`
**Then** for the first `decisive` makes no arbiter call and records
`arbiter_skipped: non-decisive` while `always` makes one; the second makes
no call in either mode and records `arbiter_skipped: no-quorum`.

### AC: strict-answers

**Requirements:** brief-check#req:strict-answers, brief-check#req:standard

**Given** replies with trailing data, a repeated key, a field that differs
only in case (`"noul"` and `"NOUL"`), an unknown field, a wrong answer type,
a score outside the question's levels, a body over the size limit, the key
anywhere, a missing or unasked question, and arbiter answers with `"yes":
false, "YES": true`, a null yes, a blank why, an extra key or an unsent
question
**When** they are parsed
**Then** each is a malformed answer, reported with a fixed message.

### AC: private-store

**Requirements:** brief-check#req:record

**Given** a store directory at 0755 and file at 0644, a symlinked store
directory or file, and a file whose last line was cut short
**When** a check is appended and the store read
**Then** the modes are tightened to 0700/0600, the symlinks are refused
without writing through them, and the next record is found intact.

### AC: request-shapes-and-keys

**Requirements:** brief-check#req:parallel-voters, brief-check#req:keys-never-leak

**Given** a fake HTTP transport
**When** each provider is asked
**Then** typesafe sends `state.brief`, a Bearer key and native noul criteria;
gemini-decisions sends text input, `x-goog-api-key` and criteria folded into
the instructions. A 529 is retried exactly once; a malformed reply is not
retried. No error, output or record contains the key, and check output holds
no provider message. A missing key or an unopenable store stops the check
before any request.

### AC: arbiter-argv-and-prompt

**Requirements:** brief-check#req:arbiter, brief-check#req:original-prompt

**Given** a fake codex runner
**When** the arbiter is called with an original prompt
**Then** the argv is exactly the read-only shape in brief-check#req:arbiter,
disabling every listed feature but the kept ones; a listing of unknown shape
fails before any decision call; the work directory is fresh, empty and 0700
and is removed afterwards; the stdin prompt holds the brief, the requester's
words and only the disputed questions; and a codex that never started is no
attempt.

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
**When** `wb brief show <id>` runs, and `ChecksForBrief` and `wb brief
checks` are asked for each brief and for an unchecked one
**Then** show prints the brief, original prompt, digests and verdict, and an
unknown ID exits 2. The lookup returns the three checks newest first, then
the one check, then none, and `wb brief checks` prints no brief text.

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

**Given** a non-positive timeout, an unknown consensus rule or arbitration
mode, an unreadable or invalid standard, an unknown profile, an unreachable
`--min-responses`, or an empty brief
**When** `wb brief check` runs
**Then** it exits 2 before asking any model.

## Accepted Risks

- The arbiter reads the user's global `$CODEX_HOME/AGENTS.md`: Codex has no
  per-invocation switch to stop it. Running codex with a private
  `CODEX_HOME` would avoid this, but it risks rotating the real login's
  refresh token, so it is not done.
- The arbiter authenticates with the user's own Codex login, not through a
  WB agent provider, because WB's only Codex agent provider routes to
  DeepSeek, which does not serve `gpt-6-luna`. A custom endpoint would be
  expressed in the user's Codex `config.toml`, which `--ignore-user-config`
  deliberately skips so that no MCP server or hook starts. The arbiter
  therefore keeps the `CODEX_HOME` login, bounded by the model allowlist, the
  disabled features, the read-only sandbox, the minimal environment and the
  hardening overrides in brief-check#req:arbiter. On 2026-12-17, with codex
  0.177.1, a probe with the feature-list argv (every listed feature
  disabled) told to read a file outside its directory with its shell made
  no tool call and could not read it, while the same probe with no feature
  disabled read it with `cat`.
- Failure mode of that login: when it is missing or expired, or codex cannot
  reach its endpoint through the passed proxy and TLS variables, codex exits
  non-zero, the arbitration fails with ``codex exited N; check `codex login
  status` ``, and every dispute leaves the verdict FIX. Codex's
  `system_proxy_fallback` feature is disabled with the rest, so codex sees
  only the proxy variables WB passes. When `OPENAI_API_KEY`
  or `CODEX_API_KEY` is set in the user's environment it is passed, and codex
  may bill that key instead of the login.
- The store is opened by path: a process that can replace a parent of the
  store directory between its checks and the open could redirect it. The
  store lives under the user's own home, its directory's owner and mode are
  checked on every open, and replacing a parent needs write access to that
  home, which already defeats any file-level check.

## Out of Scope

- Reusing an earlier verdict when an unchanged brief is checked again, to
  save the voters' and arbiter's cost: needs a founder decision on
  staleness (how long a verdict stays valid as models and the standard
  change).

## Open Questions

None.

---
*This document follows the https://specscore.org/feature-specification*
