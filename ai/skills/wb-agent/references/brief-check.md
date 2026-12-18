# Brief check

Check a task brief before dispatching it. `wb brief check` asks every voting
decision model in parallel the typed questions of your standard, and reports
READY or FIX by consensus. Profiles naming one model count as one voter,
and the arbiter never counts toward `min_responses` (default 2). Once that quorum is met, a disputed question
that could change the verdict goes to one arbiter call, which decides it and
records why (`--arbitrate decisive`, the default; `always`; `never`).

```sh
wb brief check task.md
wb brief check task.md --profile jev,d2 --consensus majority --format json
wb brief check task.md --original-prompt request.txt --tag pilot --source orchestrator
wb brief check task.md --arbitrate always --arbiter-timeout 3m
```

Exit codes: `0` READY, `1` FIX, error (too few voters), a voter key that is
not set or an unusable store (both before any model is asked), `2` usage. Text output ends with
`check: <check_id>`, and JSON carries `check_id`.

Configure it in `~/.config/wb/wb.yaml`. Each profile names only the
environment variable that holds its key, never the key itself:

```yaml
decisions:
  profiles:
    jev:  {provider: typesafe, model: jev-latest, api_key_env: JEV_API_KEY, timeout: 30s}
    d2:   {provider: gemini-decisions, model: gemini-decision-2, api_key_env: GEMINI_API_KEY, timeout: 30s}
    luna: {provider: codex, model: gpt-6-luna, effort: low, timeout: 2m}
briefs:
  standard: ~/briefs/questions.json
  check: {profiles: [jev, d2], min_responses: 2, arbiter: luna, arbitrate: decisive}
```

Every check is appended to a private store with the brief and the original
prompt in full, every digest, every answer, the tokens of every attempt and
the verdict. `wb brief checks` lists one brief's checks by file or sha256.

```sh
wb brief show brief-0123456789abcdef01234567
wb brief checks task.md
wb brief checks task.md --format json
wb brief stats --since 168h
wb brief stats --disputes --question P_verify
wb brief label brief-0123456789abcdef01234567 P_verify no --note untested-AC5
```

To link a worktree to its brief, pass it at creation. WB archives the exact
text beside the original prompt and records its sha256; that sha256 finds every
check of the brief with `wb brief checks <sha256>`. A `wb agent run` that
creates its worktree records its task the same way; a later run into that
worktree reports its own `task_sha256` in `wb agent status --format json`. No check is
required.

```sh
wb worktree create fix-login acme/app --model unknown --original-prompt-file request.txt --brief-file task.md
```

## Task check

As the last step of a task, check the finished work against its brief.
`wb task check` builds the context itself from the worktree: the brief
archived by `wb worktree create --brief-file` (required), the original
prompt, the base and head commits, the canonical diff and the exit code of
the latest `wb run` of each command at the head. It first checks that no
configured API key appears in any input, a clean tree, the head commit, the
brief's `## Scope` paths and its `## Checks` commands (each must have passed
through `wb run --` at the head); any finding exits 1 without asking a
model. Then the same voters and arbiter
answer one question per acceptance criterion. A report, if given, is asked
about in its own request, never beside the criteria.

The brief is the file given to `wb worktree create --brief-file`. Task
check reads three sections from it:

```markdown
## Acceptance criteria
1. The 403 is gone.
   *Verify:* a test logs in with a fresh token.
2. The log names the rejected scope.

## Scope
- `internal/login/` (a directory: everything below it)
- `cmd/*.go` (a glob on the whole path)

## Checks
- `go test ./internal/login/...`
- Lint the module: `golangci-lint run` (only the first code span counts)
```

Each top-level item (or `###` sub-heading) of Acceptance criteria is one
question, with every line up to the next item. The brief is parsed as
CommonMark (goldmark), so it means what any Markdown renderer shows. In
Scope, each list item's first code span is a path pattern. In Checks, each list item's first code span, and each line of
a fenced block (`#` lines skipped), is one command, split on spaces and
tabs, with a leading `wb run --` dropped; quotes, `\`, `$`, `;`, `|`,
redirection, globs, `~`, `&&`,
and a leading `NAME=value` are
refused, except a leading `cd DIR &&`; so is any white space but spaces and
tabs anywhere in the brief, a repeated section heading, and a section
heading inside a list item or quote; each must have passed through `wb run --` at
the head, run from the worktree root. Write `cd DIR && cmd` for a command
that must run from a subdirectory; a run from any other directory does not
count. A Scope or Checks heading that names nothing is a finding.

```sh
wb run -- go test ./internal/app/...
wb task check
wb task check --report report.md
wb task check --task fix-login --head 1a2b3c4 --format json
```

Exit codes match `wb brief check`. Each check is stored as kind `task` with
the sha256 of every input and request body and the inputs changed since the
previous check of the task; `wb brief show task-<id>` prints it and `wb
brief stats` reports task checks in their own section. Set
`max_input_bytes` on a decision profile to the diff size it judges well
(default 32768); a larger diff reaches it as the diffstat, the hunks that fit
and a one-line note per omitted hunk, and one that would show less than half
its changed lines is the finding `diff-too-large`.
