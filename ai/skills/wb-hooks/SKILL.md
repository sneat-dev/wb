---
name: wb-hooks
description: Install Codex and Claude Code inbox reminders. Install, inspect, repair, and price WB-managed Git hooks, including the cheap commit profile and the stream-branch push that defers to CI. Use when a repository needs fleet-standard pre-commit or pre-push checks, hook drift is reported, worktree policy must be enforced, or local hook cost and failures need diagnosis.
---

# WB hooks

Repository policy lives in `.wb/hooks.yaml`; optional user policy lives in
the `git_hooks:` section of `~/.config/wb/wb.yaml`. WB owns managed shim blocks while preserving local
commands around them.

## Route

- Read [manage.md](references/manage.md) to install, check, or repair hooks.
- Read [policy.md](references/policy.md) to add profiles or templates.
- Read [metrics.md](references/metrics.md) to diagnose hook time and failures,
  and to price the profiles with `wb hooks measure`.

## Fast path

```sh
wb hooks check .
wb hooks install .
wb hooks check .
```

Use `repair` when managed hooks are stale or missing:

```sh
wb hooks repair .
```

Do not hand-edit generated WB shim blocks. Do not use `--force` until the
reported unmanaged hook or `core.hooksPath` has been inspected; repair backs
up conflicts, but replacement is still an explicit decision.

For a non-default projects root, pass the same `--projects-root` to every WB
command. Let Git invoke hidden `wb hooks run`; it is an internal dispatcher,
not the normal way to test policy. For iterative commits and pushes on an open
PR or integration branch, use `wb git commit` and `wb git push` (`$wb-git`),
which run pre-commit and pre-push hooks through WB's CPU admission queue and
record privacy-safe timing and catch-rate telemetry.

## Inbox reminders

Install the reminder for each harness you use. This leaves the existing
tool guard and other settings in place. Use `--dry-run` to preview locally.
The preview includes the full settings file, so keep its contents private.

```sh
wb hooks agent install --inbox codex
wb hooks agent install --inbox claude
```

Open a fresh session. In Codex, review the three new commands in `/hooks`
and trust the verified WB executable. Fresh Codex registrations capture
`CODEX_THREAD_ID` when available. An unbound Codex registration receives
no reminder. A shared app-server PID alone cannot identify a thread.
Claude Code uses its settings file. Use an absolute `--projects-root`
to pin a nondefault WB workspace. Export the same `WB_PROJECTS_ROOT` in
the agent shell or pass that root to `wb msg inbox --unread --projects-root <path>`.
For linked settings, pass the target
file explicitly using `--settings`.
The harness supplies the event on standard input to this command:

```sh
wb hooks agent inbox
```

SessionStart, UserPromptSubmit and PostToolUse can add a count and
`wb msg inbox --unread` to the next model request. The hook checks local
MessageBoard deliveries for the registered caller across its joined
checkouts. It runs only on events. An idle agent sees the reminder when it
next runs. Tool events skip the board query once the file timestamp is stable. Temporary contention
or missing registration can suppress a reminder. Keep the usual
[worktree inbox checks](../wb-worktrees/references/messaging.md) and
review requests before marking mail read or acknowledging it.

## Agent tool-call guard

Git hooks judge a commit. They cannot see the write that never reaches one,
and a canonical clone is ruined by the write: a `git checkout -- .` that
discards an unlanded lesson never commits anything.

`wb hooks agent pre-tool-use` closes that gap. It reads a Claude Code
PreToolUse payload on stdin and carries these policies:

- **Canonical-clone write** — refuses a tool call that would write inside
  `<projects-root>/<owner>/<repository>`, naming `wb worktree create` as the
  remedy.
- **Hook bypass** — refuses `--no-verify`/`-n` on `git commit`/`push`/`merge`,
  `git -c core.hooksPath=…`, and `git config core.hooksPath`, in any
  WB-managed checkout (canonical clone or linked worktree, not only the
  former). A red hook is informational output about real risk, never an
  obstacle; `wb worktree rescue --push` is the sanctioned recovery path and is
  never itself refused.
- **Auto-tagging** — refuses a hand-pushed `git tag`/`git push --tags`/
  `git push origin <tag>` in a repository whose own CI already tags it: an
  explicit `agent.autoTags: true` in `.wb/hooks.yaml` (or the global
  `git_hooks:` policy), or a `strongo/cicd` reusable workflow with no
  `disable-version-bumping: true` beside it.
- **Governed heavy validation** — rewrites `go test`/`golangci-lint`/etc. run
  directly inside a managed worktree into `wb run -- …` instead of refusing
  it (wb#637, founder decision 2026-09-18: rewrite, not refuse), but only for
  the narrow "simple command" shape below. See below.
- **Subagent-ID stamp** — when the payload carries `agent_id` (Claude Code
  sends it only from a subagent, never the main thread) and the Bash command
  is, entirely on its own, a simple invocation of `wb` (no other command
  chained onto the line), prefixes `export WB_SUBAGENT_ID=<agent_id>
  WB_SUBAGENT_TOOL_USE_ID=<tool_use_id>;` onto it, so every WB record that
  `wb` invocation writes carries the subagent and tool-call identity (feeds
  the provenance fields wb#631 stamps onto claims, fleet events, `wb run`
  events, and wait records). These names are deliberately outside the
  `WB_AGENT_*` family WB's own owner-identity variables use (`WB_AGENT_ID`
  already names the session that claims a worktree; see `ownership.md`), so
  a subagent stamp is never mistaken for a declared owner identity by `wb`'s
  own admission checks (wb#645 review Blocker 3). Both IDs are validated
  against a compact safe charset before they are ever interpolated into the
  rewritten command; an unsafe or absent `agent_id` drops the whole prefix.
- **Delegation model choice** (`Agent`/`Task` tool) — allows the orchestrator
  to select a supported model or inherit the runtime default. Separate WB
  session and work-log execution-provenance requirements still apply.
- **Literal report path** (`Agent`/`Task` tool) — refuses a dispatch prompt
  that hand-writes a WB report path (e.g. `$HOME/.wb/reports/...`) instead of
  deriving it from `wb worktree log finalize --report`.
- **Dispatch into a live claim** (`Agent`/`Task` tool) — refuses a dispatch
  naming a repository another live WB claim already covers, read locally from
  the repository's own `.worktrees/` manifests and the local wb-state mirror
  (`<projects-root>/.wb/remote-store/<owner>/<name>`; no network). A dispatch from inside the claimed worktree itself is treated
  as that lane continuing its own work, not a second claim.
- **Land with the WB verb** — refuses every call that `gh` itself would run
  as `pr merge`, naming `wb worktree land`/`wb land` and
  `wb pr land <owner/repo#n>` instead (rule `land-with-wb-verb`,
  `sneat-co/backstage`). It reads gh's arguments the way gh's own command
  lookup does, so a flag before `pr` or between `pr` and `merge` does not
  hide the call (`gh pr -R o/r merge 1`, `gh pr --squash 1 merge`), while
  `gh help pr merge`, `gh search issues pr merge` and `gh pr merge --help`
  are allowed. It finds the call:
  - chained with `&&`, `||`, `;`, `|` or a newline, or inside `( )`, `{ }`
    or an unquoted `$( )`;
  - in an `if`/`elif`/`while`/`until` condition, a `then`/`else` branch, a
    loop's `do` body, or after `!` or `coproc`;
  - behind `VAR=value` assignments, and behind `sudo`, `env`, `nice`,
    `nohup`, `time`, `stdbuf`, `exec`, `command`, `builtin`, `noglob`,
    `nocorrect`, `timeout`, `caffeinate`, `xargs` and `wb run --`, together
    with each wrapper's own options and their values;
  - in the `-c` payload of `bash`, `sh`, `zsh`, `dash` and `ksh`, taken the
    way that shell takes it (the first word after its option words, so
    `bash -c -e '…'`, `bash -o pipefail -c '…'` and `bash -c -- '…'` count),
    recursing up to a depth of 8;
  - through the shell's brace expansion of any word (`gh pr {merge,} 1`
    is `gh pr merge 1` on bash, sh and zsh), and whatever the letter case
    of the program name (`Gh pr merge 1` runs gh on macOS's
    case-insensitive file system).

  The `gh api` routes that merge a pull request are refused under the same
  policy, with the same escape hatch: a `PUT` to
  `repos/<owner>/<repo>/pulls/<n>/merge` (`-X`, `-XPUT`, `--method` or
  `--method=`, any letter case, with or without a leading slash or query
  string) and a GraphQL call whose words name the `mergePullRequest`
  mutation. `GET …/merge`, every other method and endpoint, a GraphQL
  query and `gh api … --help` stay allowed.

  A `#` that starts a word opens a comment, exactly as bash reads it, so
  nothing after it on that line is inspected or refused (`ls # && gh pr
  merge 1` is allowed).

  **Not inspected, so still allowed:**
  - `gh` aliases and extensions, and a GraphQL mutation read from
    `gh api --input <file>`;
  - scripts run from files, `eval`, here-strings, backticks, a quoted
    `"$( … )"`, ANSI-C `$'…'` quoting and `env -S`;
  - a word the shell builds by parameter or glob expansion (`gh pr
    ${X:-merge} 1`, `gh pr merge$X 1`): words are read literally and never
    expanded, brace lists excepted;
  - other interpreters (`python3 -c`, `node -e`) and wrappers not listed
    above (`ssh`, `watch`, `doas`, `parallel`, `find -exec`);
  - `git push` to the base branch, and `hub merge`.

  **Escape hatch:** put `WB_AGENTGUARD_ALLOW_GH_PR_MERGE="<reason>"` on
  that exact call, where the shell really puts it into gh's environment.
  That means at the start of the call, or right after `env`, `sudo`, `time`
  or a shell keyword. It lets that one call through, and the guard records
  the reason when it allows the call. The record proves only that the guard
  allowed the call, not that the call ran. The hook process's own ambient
  environment is never read, so a value set ahead of time cannot silently
  cover a whole session. This policy refuses nothing else: `gh pr
  view`/`checks`/`list` and every other gh command pass it.

A `specscore`/`go`/`npm`/`pnpm`/`yarn`/`bun` invocation is never refused for
naming a write verb when its own words are shaped as a genuine help request
(wb#493), but which shape counts depends on the tool:

- `specscore` is cobra-based, so its own trailing `--help`/`-h` always prints
  help no matter how many subcommand words precede it: a subcommand chain
  with no other flag at all, trailing in exactly one `--help`/`-h` and
  nothing after it (`specscore feature change-status --help`), or the
  literal word `help` first with no flag anywhere in the rest (`specscore
  help feature change-status`).
- `go`/`npm`/`pnpm`/`yarn`/`bun` get only the bare top-level shape — exactly
  `<tool> --help`/`<tool> -h` with nothing else after the program name
  (`go --help`, `pnpm -h`), or `<tool> help` followed by zero or more
  non-flag words (`go help build`, `npm help install`) — because each of
  these five has at least one subcommand that passes positional arguments
  straight through to a script or program instead of stopping at its own
  flag parser. Confirmed against the real binaries: `pnpm run build --help`
  and `bun run build --help` ran the build script, and `go run . --help` ran
  the program; pnpm/yarn/bun also run a package.json script when invoked
  WITHOUT `run` (`pnpm build --help` runs the `build` script too), so no
  denylist of pass-through verbs is safe for them either.

Any other flag on the line is inspected normally instead — including one
positioned to be swallowed as an earlier flag's own value (`specscore feature
change-status <id> --caller --help --to Approved` really calls change-status,
because `--caller` takes the next token unconditionally as its value and
never sees `--help` as a flag), a `--` separator that hands `--help` to a
script instead of the wrapper (`npm run build -- --help` really runs the
build script with `--help` as its own argument), and — for the five non-cobra
tools only — any subcommand word at all in front of `--help`/`-h` (`npm run
build --help`, `go test ./... -h`, `pnpm build --help`). For these tools,
"inspected normally" means the line still hits the governed-validation gate
inside a managed worktree exactly like the same command without `--help`
would. `gh pr merge`'s own `--help`/`-h` recognition is separate and reads
the flags the way gh does:
- `gh pr merge 123 --subject --help` and `gh pr merge 123 -st --help` are
  real merges, for the identical reason: `--subject`, like the `-t` that
  ends `-st`, takes the next token as its value.
- `gh pr merge -- --help` is a real merge too, because `--` makes `--help`
  a positional argument.
- Only a `--help`/`-h` that no value-taking flag consumed and that comes
  before any `--` is treated as help. It may stand alone or sit in a
  cluster of boolean short flags such as `-sh`.

Register it once per machine:

```sh
wb hooks agent install
```

Re-running `install` is idempotent, including across a policy rollout: if an
already-registered entry's matcher is narrower than the current policy set
needs (e.g. an install from before the `Agent`/`Task` policies existed), it
widens the matcher in place rather than leaving it stale or adding a
duplicate entry.

It fails open without exception — an unreadable payload, an unknown tool, a
shell construct it cannot model, and a WB too old to know the subcommand all
allow the call. It leaves `git fetch`, `git merge --ff-only`, `git status`, and
`git log` alone inside a canonical clone.

Inside a WB-managed worktree, the same hook rewrites CPU-heavy validation into
the governed command gateway instead of refusing it, but only for the narrow
"simple command" shape wb#645's review restricted this to (founder decision):
a single governed command, optionally prefixed by `VAR=value` assignments
and/or a leading `cd <dir> &&`. The env assignments move in front of
`wb run` so they still apply, and a leading `cd` stays outside `wb run --` so
it still changes the shell's directory:

```
go test ./internal/worktrees        → wb run -- go test ./internal/worktrees
GOOS=windows go build ./...         → GOOS=windows wb run -- go build ./...
cd internal && go test ./runlog     → cd internal && wb run -- go test ./runlog
```

Any other compound command (`&&` a second time, `;`, a pipeline, `||`, a
subshell, a heredoc) is never rewritten — it falls back to the pre-PR refusal
that names the command to submit through `wb run --` directly. There is no
`sh -c` wrapping anywhere any more: it hid the inner command from the user's
own Bash permission rules, changed semantics under a non-bash `/bin/sh`
(dash), and could let a governed command hide a chained deny (wb#645 review
Blockers 1, 4, Major 1). `time <command>` is treated as a compound shape and
is never rewritten either, because `wb run -- time …` would run
`/usr/bin/time` instead of the shell's own `time` keyword.

Every WB deny policy is evaluated across the whole command line — ignoring
any governed-validation match while doing so — before a rewrite is even
considered, so a real deny anywhere on the line (a chained `gh pr merge`, a
canonical-clone write, …) always wins over a rewrite (wb#645 review
Blocker 2, "deny wins").

That boundary gives validation an operation ID and privacy-safe timing receipt,
and lets a local scheduler queue or coalesce it. Run `gofmt` and Prettier
directly on edited files; immediate formatting is deliberately outside the
queue. Unmanaged worktrees and human shells are unaffected because this is an
agent PreToolUse policy, not a shell wrapper, and a call already under
`wb run --` is left untouched.

A rewrite (governed or the subagent-ID stamp) is the guard's one exception to
"only a deny is ever written": it emits `updatedInput.command` set to the
substituted command, carrying every other `tool_input` field the call sent
(`description`, `timeout`, `run_in_background`, …) through unchanged — but it
deliberately never sets `permissionDecision`. Claude Code v2.1.276 applies a
response that carries `updatedInput` with no `permissionDecision` as the new
input and then runs its normal permission flow on that input, so the user's
own prompts and allow/deny/ask rules still apply to the rewritten command
exactly as they would to the one the agent proposed. This relies on Claude
Code >= 2.1.276's behaviour for that combination, which is undocumented; an
explicit `allow` here was found to suppress the permission prompt entirely
(wb#645 review), which is not this guard's call to make.

Rehearse a decision against a saved payload without a pipe:

```sh
wb hooks agent pre-tool-use --input payload.json
```
