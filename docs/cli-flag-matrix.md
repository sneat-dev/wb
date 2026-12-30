# WB root-flag support matrix

Generated from the persistent flags shown by `wb --help` on 2026-08-28 and
enforced by `cmd/wb/main.go`. A persistent flag is never accepted and ignored:
an unsupported combination exits with usage code `2` before the command starts.
Leaf help hides inherited selectors that the selected command would reject.
This matrix covers inherited/root flags; command-specific flags are listed by
their own `wb <command> --help` and remain scoped to that command.

An unknown subcommand of any command group exits with `2`. A bare group prints
its help and exits `0`, unless it has an action of its own, as `wb fleet` has. A `--format` value that is rejected before the work also
exits with `2`. `status`, `fleet status`, `repo status`, `coverage`,
`fleet coverage`, `verify` and `check` still reject it after the work, with `1`.
Under `wb hooks agent` a rejected invocation exits `1` instead, also when a wrong
flag stands before `agent`, because an agent harness reads `2` from a tool-call
hook as "block this call".

`coverage --changed` (the per-change coverage ratchet,
spec/plans/coverage-to-100/README.md task-3) is command-specific, not root:
`--target <branch-or-ref>` (required with `--changed`), `--baseline-file`, and
`--baseline-timeout` all apply only to `coverage`, are rejected without
`--changed`, and are incompatible with `--fleet`, `--resume`, and
`--test-shards`. Under `--changed`, `--format` accepts only `markdown` or
`json`.

`coverage --changed --affected-packages` selects changed packages and transitive
reverse dependents from the union of base/head default and native-tag import
and test-import graphs. Both measurements use the same logical selection;
new/deleted packages contribute only at revisions where they exist. Package
fixtures and embedded assets retain owning-package ratchets; all production,
test and external-test embedding consumers also own the asset change. Shared build inputs
select the full module, and graph discovery errors fail validation. A selected
package whose default/native tag membership differs also uses full-module
measurement, so the Go tool handles excluded packages in each tier. Scope
reports identify the exact base/head revisions and a private build-environment
hash; differing effective Go versions or build flags fail the comparison. Selected runs
reject `--minimum` and ignore published full-module baseline artifacts; their
profiles are unsuitable for repository-wide coverage summaries. CI uses this
selection unless it reuses an exact trusted PR receipt. Full-module coverage,
the 94% floor, baseline and summary artifacts run in the nightly workflow on
main (including manual dispatch from main). Core changes can select many
dependents; this policy makes no latency guarantee.

`coverage --include-e2e` measures the default tier and native E2E/contract tests
separately, then merges their actual coverage profiles. It is disabled by default
and rejected with `--ci` or `--resume`. `coverage baseline --include-e2e` records
the same tier identity; a mismatched baseline triggers a fresh merge-base run.

`cockpit` also has the command-specific `--listen <host:port>` (loopback only; names the
address to start on, default `127.0.0.1:8766`, and never moves a running daemon), `--hosted`, `--format`, `--json` and
`--print-url` (print the login URL, which is a credential, though stdout is not a terminal; in JSON as `login_url`).
`cockpit export` has the command-specific `--format json` and `--metrics-only` (omit the fleet); it reads the
running daemon's record under `--projects-root` and never starts a daemon.

`coverage baseline <coverage-profile>` (the per-change coverage ratchet's
baseline publisher) is also command-specific: `--module` (the Go module
root, default `.`), `--sha` (the commit the profile was measured at, for
traceability), and `--out` (the output baseline JSON path, default
`coverage-baseline.json`).

`coverage worklist <coverage-profile>` (task-25's worklist generator,
spec/plans/coverage-to-100/README.md) is also command-specific: `--module`
(the Go module root, default `.`; its go.mod names the module path the
profile uses, and its source maps blocks to enclosing functions via
go/ast), `--unit-size` (target statement count per unit, default `300`),
and `--format` (`text`, the default, or `json`).

Mutation admission flags are command-specific: `worktree adopt`,
`worktree rename`, and the recovery leaves `worktree merge
acknowledge-landed-failed`/`acknowledge-missing-cleanup`/`acknowledge-target-absorbed`/`acknowledge-stranded-landing`/`acknowledge-attested-landing`/`acknowledge-absorbed-conflict`/`acknowledge-retired-prepare-candidate`/`acknowledge-retired-publication`/`acknowledge-retired-unpublished-validation-failure`/`acknowledge-unpublished-conflict`/`acknowledge-receipt-collision`/`adopt-published-candidate`/`seal-validation-failed`/`supersede-validation-failed`/`prepare-published-forward-repair` expose `--mode` and
`--initiator` (only `--apply` requires admission); `worktree own` and
`worktree correct-identity` always mutate and therefore use the same flags.
Work Log mutation leaves inherit these flags from `worktree log`; `show`, and
`recover`/`archive` without `--apply`, remain read-only. `--mode agent`
requires a live registered session, while `--mode manual` requires
`--initiator`.

The machine-readable, checked-in capability × help × AI-skill × tests view is
[`ai/capabilities.json`](../ai/capabilities.json). It conforms to the exact
checked-in SpecsCore schema at
[`ai/cli-capability-delivery.schema.json`](../ai/cli-capability-delivery.schema.json).
That validation input is digest-pinned to the canonical SpecsCore commit and
its provenance/update contract is documented in [`ai/README.md`](../ai/README.md).
Its validator resolves every runtime command/flag, renders help anchors, parses
skill examples, resolves executable tests, and enforces sorted `wb.` IDs.

| Command surface | `--projects-root` | `--filter` | `--org` | `--non-interactive` |
|---|---:|---:|---:|---:|
| `msg ack` | yes | rejected | rejected | yes |
| `msg answer` | yes | rejected | rejected | yes |
| `msg ask` | yes | rejected | rejected | yes |
| `msg cancel` | yes | rejected | rejected | yes |
| `msg history` | yes | rejected | rejected | yes |
| `msg inbox` | yes | rejected | rejected | yes |
| `msg pending` | yes | rejected | rejected | yes |
| `msg read` | yes | rejected | rejected | yes |
| `msg remove` | yes | rejected | rejected | yes |
| `msg reply` | yes | rejected | rejected | yes |
| `msg search` | yes | rejected | rejected | yes |
| `msg send` | yes | rejected | rejected | yes |
| `msg thread` | yes | rejected | rejected | yes |
| `msg wait` | yes | rejected | rejected | yes |
| `lane cut` | yes | rejected | rejected | yes |
| `lane release` | yes | rejected | rejected | yes |
| `sync` | yes | yes | yes; both root and command-local spellings restrict owners | yes |
| `sync-report validate` | rejected | rejected | rejected | yes |
| `sync-report publish` | yes | rejected | rejected | yes |
| `run` | yes | yes | yes | yes |
| `worker connect` | yes | rejected | rejected | yes |
| `cockpit` | yes | rejected | rejected | yes |
| `cockpit export` | yes | rejected | rejected | yes |
| `daemon serve`, `start`, `status`, `stop`, `restart`, `recover`; `daemon operation submit`, `get`, `wait`, `cancel` | yes | rejected | rejected | yes |
| `migrate` | yes | rejected | rejected | yes |
| `deps graph`, `deps set`, `deps drift` | yes | yes | `--fleet` only | yes |
| `deps propagate local` | yes | rejected | rejected | yes |
| `deps bump` | yes | yes | yes (`--fleet` is mandatory) | yes |
| `deps peers` | rejected | rejected | rejected | yes |
| `deps publish npm` | yes | yes | yes (`--fleet` is mandatory) | yes |
| `ci audit` | `--fleet` only | `--fleet` only | rejected | yes |
| `ci wait` | rejected | rejected | rejected | yes |
| `wait pr` | rejected | rejected | rejected | yes |
| `wait list` | rejected | rejected | rejected | yes |
| `wait checks` | rejected | rejected | rejected | yes |
| `wait agent` | yes | rejected | rejected | yes |
| `wait operation` | yes | rejected | rejected | yes |
| `hooks install`, `check`, `repair` | yes | `--fleet` only | rejected | yes |
| `hooks measure` | yes | rejected | rejected | yes |
| hidden `hooks run` | yes | rejected | rejected | yes |
| `hooks agent inbox`, `hooks agent pre-tool-use`, `hooks agent install` | yes | rejected | rejected | yes |
| `hooks metrics` | rejected | rejected | rejected | yes |
| `hooks lifecycle backfill` | yes | yes | rejected | yes |
| `hooks lifecycle check`, `status`, `resume`, `retry`, `gc` | rejected | rejected | rejected | yes |
| `coverage`, `verify`, `check` | `--fleet` only | `--fleet` only | rejected | yes |
| `deadcode` | rejected | rejected | rejected | yes |
| `disk` | yes | rejected | rejected | yes |
| `disk dependency-cache` | rejected | rejected | rejected | yes |
| `disk prune` | rejected | rejected | rejected | yes |
| `status` | no-path default fleet only | no-path default fleet only | rejected | yes |
| `fleet`, `fleet overview`, `fleet stats`, `fleet status` | yes | yes | rejected | yes |
| `fleet merge-policy` | yes | yes | yes | yes |
| `fleet default-branch` | yes | yes | yes | yes |
| `fleet prs` | rejected | rejected | yes | yes |
| `git commit`, `git push` | yes | rejected | rejected | yes |
| `remote publish`, `remote status`, `remote machines`, `remote enroll` | yes | `remote publish` only | rejected | yes |
| `remote claim`, `remote release`, `remote claims` | yes | rejected | rejected | yes |
| `cockpit connect`, `cockpit disconnect`, `cockpit push` | yes | rejected | rejected | yes |
| `cockpit status`, `cockpit task-key export` | rejected | rejected | rejected | yes |
| `peers invite`, `join`, `list`, `get`, `block`, `unblock`, `disconnect` | yes | rejected | rejected | yes |
| `session register`, `list`, `prune`, `move`, `receive`, `park`, `resume` (`pickup` alias), `recall` (`request-handoff` alias), `send`, `receive-message` | yes | rejected | rejected | yes |
| `task offload`, `task park`, `task pickup`, `task check` | yes | rejected | rejected | yes |
| `agent dispatch`, `run`, `compare`, `experiment`, `profiles`, `task-types`, `diff`, `review`, `prune`, `status`, `await`, `list`, `stats`, `logs`, `stop` | yes | rejected | rejected | yes |
| `agent image build`, `agent image verify` | yes | rejected | rejected | yes |
| `brief check`, `checks`, `show`, `stats`, `label` | yes | rejected | rejected | yes |
| `stream start`, `stream join`, `stream status`, `stream end`, `stream delete`, `stream sync` | yes | rejected | rejected | yes |
| `umbrella show`, `umbrella close` | yes | rejected | rejected | yes |
| `layout audit`, `layout clean`, `layout migrate` | yes | rejected | rejected | yes |
| `archive clean` | yes | yes | rejected | yes |
| `repo status` | rejected | rejected | rejected | yes |
| `repo transfer cleanup` | yes | rejected | rejected | yes |
| `worktree active`, `list`, `retire`, `relocate`, `rename`, `summary` | yes | yes | rejected | yes |
| `clean` (root; leaf selectors `--repo`, `--branch`, repeatable `--task`, `--scope`, `--only`) | yes | yes (substring or glob, e.g. `'datatug/*'`) | yes; repeatable, and here it narrows to exact owners of local clones rather than adding owners to query | yes |
| `worktree join`, `leave`, `take-ownership`, `transfer-ownership`, `rebind`, `message send`, `message inbox`, `message ack` | yes | rejected | rejected | yes |
| `pr create` | yes | rejected | rejected | yes |
| `pr update` | yes | rejected | rejected | yes |
| `pr land` | yes | rejected | rejected | yes |
| `pr batch add` | yes | rejected | rejected | yes |
| `integration merge` | yes | rejected | rejected | yes |
| `pr batch delta` | rejected | rejected | rejected | yes |
| `integration promote` | rejected | rejected | rejected | yes |
| `integration adopt-legacy` | rejected | rejected | rejected | yes |
| `history line` | rejected | rejected | rejected | yes |
| `worktree marker`, `worktree rescue` | yes | yes | rejected | yes |
| `worktree abort` | yes | yes | rejected | yes |
| `create` (root alias), `worktree create`, `guard`, `log`, `info` | yes | rejected | rejected | yes |
| `worktree restore` | yes | rejected | rejected | yes |
| `worktree end` | yes | rejected | rejected | yes |
| `worktree merge acknowledge-unpublished-conflict` | yes | rejected | rejected | yes |
| `land` (root alias), `worktree land` | yes | rejected | rejected | yes |
| `worktree merge`, `merge prepare` (including `--rebatch-receipt` and target-fenced `--rebatch-published-target-sha`, with read-only `--rebatch-audit-only`), `merge land`, `merge resume` (including PR-only `--stop-before-merge`), `merge revert`, `merge acknowledge-landed-failed` (including opt-in `--legacy-removed-pr`), `merge acknowledge-missing-cleanup`, `merge acknowledge-target-absorbed` (including opt-in `--candidate-commit-file`), `merge acknowledge-stranded-landing`, `merge acknowledge-attested-landing`, `merge acknowledge-absorbed-conflict`, `merge acknowledge-retired-prepare-candidate`, `merge acknowledge-retired-publication`, `merge acknowledge-retired-unpublished-validation-failure`, `merge acknowledge-receipt-collision`, `merge adopt-published-candidate`, `merge seal-validation-failed`, `merge supersede-validation-failed` (repeat `--reviewed-source branch=full-SHA` to bind all advanced sources before fresh validation), `merge prepare-published-forward-repair` | yes | rejected | rejected | yes |
| `worktree log init`, `steer`, `show`, `checkpoint`, `refresh`, `integrate`, `handoff`, `recover`, `finalize`, `sync`, `archive` | yes | rejected | rejected | yes |
| `worktree backfill` | yes | rejected | rejected | yes |
| `worktree adopt` | yes | yes with `--all-external`; rejected with a path | rejected | yes |
| `worktree checkpoint-fetch` | rejected | rejected | rejected | yes |
| `worktree set` | yes | rejected | rejected | yes |
| `branch list`, `count` | yes | yes | yes; exact owner of locally discovered canonical clones only | yes |
| `branch quarantine` (leaf flags include `--annotate`, `--description`, repeatable `--replacement`, and `--retention`) | yes | yes | rejected | yes |
| `branch saved` | yes | rejected | rejected | yes |
| `branch archive-target` | rejected | rejected | rejected | yes |
| `version`, `self-update`, `install`, `upgrade` | rejected | rejected | rejected | yes |
| `skills sync`, `skills hook print`, `skills hook install` | rejected | rejected | rejected | yes |
| hidden `skills hook run` | rejected | rejected | rejected | yes |
| `commands` (leaf flags `--search`, `--limit`, which needs `--search`, `--format`, and `--full`, which needs `--format json` and excludes `--search`) | rejected | rejected | rejected | yes |

`branch list --with-prs` opts into GitHub PR history for selected remote branch rows, including in-use branches; protected, unreadable, and retired rows are excluded. Its default list path does not query PRs; `clean` checks open PRs for eligible remote deletion candidates.

## `archive clean` command flags

`wb archive clean` plans by default. `--apply` deletes an archived clone only
after its normal safety predicate passes. Untracked paths are itemized in every
plan; `--apply` alone refuses them. `--delete-untracked` is valid only as the
separate narrow authority alongside `--apply`: it rereads the exact manifest,
refuses drift, symlinks, and traversal, records the durable itemized receipt,
and then allows the normal archive prune. It is not a cache-name exception or
a general force flag.

## `layout migrate` command flags

`--include-task <task>` (repeatable) and `--include-active-tasks` each lift
only the live-Work-Log-claim refusal — for the named tasks, or for every
active task. Task names are matched exactly (case-sensitive). Every other
refusal (a busy process, a Git operation in progress, an occupied
destination) still applies, including the re-check immediately
before each clone's move. An `--include-task` name that matches no live
claim in any resolved home is a usage error before anything moves. A clone
planned only because of an inclusion names the included task in its dry-run
reason. `--apply` records which tasks an inclusion covered in its manifest;
`--undo` honours exactly those and refuses `--include-task`/
`--include-active-tasks` passed alongside it as a usage error.

## Precedence and non-interactive contract

- `--projects-root` overrides the default `<home>/projects` for the selected
  invocation. It is the single root: WB-managed state lives at `<root>/.wb` and
  the checkout store at `<root>/.worktrees`. `WB_HOME` is retired — it selects
  nothing, and WB warns on stderr naming the value it ignored. CI audit,
  coverage, verify, and check consume `--projects-root` only with `--fleet`;
  status consumes it only in no-path default fleet mode. Supplying it with a
  direct repository path is rejected.
  `wb fleet` / `overview` / `stats` / `status` always consume `--projects-root`
  and `--filter`. `wb repo status` rejects both because it targets one path.
- Root `--org` is consumed only by fleet commands that query owners. For sync,
  `wb --org acme sync` and `wb sync --org acme` both restrict selection to the
  named owner; the command-local spelling intentionally shadows the root flag.
- `--filter` selects repository identities on the listed fleet/worktree
  inventory surfaces. CI, hook, coverage, verify, and check commands require
  explicit `--fleet`; status requires its no-path default fleet mode; the
  `wb fleet …` leaves always accept it. The flag
  is intentionally rejected for a direct canonical
  worktree create/guard, where silently skipping the requested repository
  would be unsafe: those commands have no per-repository report for an
  excluded repository to appear in. `worktree abort` is the one exception
  (#170): it narrows which repositories in a coordinated task are touched,
  but every excluded repository is still reported via `AbortResult.Excluded`
  — never silently dropped — and the task remains non-terminal (its remote
  claim, if any, is not released) until a later abort call resolves it too.
  This lets one repository blocked on something abort cannot fix stop
  blocking the rest of the task without ever widening into #76's cross-repo
  blast-radius concern.
- `worktree abort --absorbed-by <merged-pr>` is accepted only with the
  terminal `--disposition discarded`. It fetches and verifies the named PR
  receipt before a clean source is removed; `--absorbed-by` never widens a
  handoff or converts a commit message into deletion authority.
- `worktree abort --closed-pr <pr-number|pr-url> --reason <text>` is accepted
  only with the terminal `--disposition discarded` and excludes
  `--absorbed-by`. It discards a clean checkout whose pull request GitHub
  reports closed unmerged with head branch and commit exactly equal to the
  checkout's, re-proves that under the task lock, and writes an audit record
  to `closed-pr-discards/` under WB home before removal.
- `--non-interactive` disables every live terminal UI and progress line,
  including sync, status, fleet quality checks, CI waits, dependency campaigns,
  npm publication, remote publication, and hierarchical migration.
  `WB_NON_INTERACTIVE=1` has the same rendering effect; it is not a universal
  JSON mode. Structured command output remains on stdout while interactive
  progress uses stderr.
- `--quiet` prints only the outcome and any refusal: no progress, heartbeat,
  inspection-progress, remote-claim success, `info:` (bar the `applied=true`
  cleanup line, which says a mutation happened) or `suggestion:` lines.
  Stdout outcome lines, refusal blocks (`refusal:`, `resolve with:`), warnings,
  errors, exit codes, and the `--format json` document are unchanged. It is
  consumed only by `create`, `worktree create`, `land`, `worktree land`,
  `worktree merge` (and `prepare`, `land`, `resume`, `revert`), `pr create`,
  `pr land`, and `worktree retire`; every other command rejects it before it
  starts, except `run` and `worktree guard`, which keep their own local
  `--quiet`. `WB_QUIET=1` has the same effect on the consuming verbs and none
  elsewhere. It differs from `--non-interactive`: that removes terminal-only UI
  while a non-terminal agent still receives newline-delimited progress; quiet
  removes the progress too. It exists so a caller never has to pipe a verb
  through `tail`, which hides the verb's exit status
  (spec/features/quiet-verbs-and-masked-status-guard); the agent pre-tool-use
  hook refuses that pipe.
- `--format`/`--json`, `--dry-run`, `--apply`, `--check`, and config flags are
  command-specific. They are never advertised as root flags. Commands that
  mutate default to their documented dry-run/plan behavior unless their own
  `--apply`/publication flag says otherwise.

## Audit procedure

Run `wb --help`, then `wb <command> --help` for every root command and nested
subcommand. For each inherited flag, add it to `persistentFlagSupport` only
when the command consumes it; otherwise the command must reject it. The
conformance test `TestPersistentFlagMatrix` exercises every root-flag ×
leaf-command cell; focused negative cases remain in
`TestPersistentFlagsAreRejectedWhenTheSelectedCommandCannotUseThem`.

`daemon operation wait` accepts `--progress=false` for terminal-only output or
`--progress-file <path>` to append human heartbeats separately. These flags are
independent of `--format` / `--json`; failure receipts retain error details.

`worktree merge resume` accepts `--prepare-timeout`, `--check-timeout`, and
`--shard-attempt-timeout` when recovering an interrupted preparing receipt.
Unspecified validation limits retain the persisted values. `worktree merge`,
`worktree land`, `merge land`, `merge resume`, and `merge revert` accept `--allow-unfenced`;
the approval is persisted in the merge receipt through post-merge verification
and later resumes. It permits unavailable branch-policy authority, and it makes
an empty observed check set with no enumerated required checks terminal for a
pull-request candidate as well as a direct target, so a repository with no CI at
all lands instead of polling until the slice deadline. A pull-request candidate
without any GitHub Actions check passes that way only when WB has read its
workflow files and none of their triggers applies to it; otherwise the wait
stays pending and names the workflows whose checks are missing. A `push` trigger with a
path filter is not counted, because WB cannot tell whether it applies. Both phases
still require stable exact-head check observations whenever checks exist. Prepare does not
accept the flag because it performs no remote landing or CI-fence decision.

`worktree rebind --take-unknown-ownership` requires exact expected root, owner,
owner epoch and revision, plus `--reason` and `--handoff-approval` recording
explicit user authority. It refuses live owners, unreadable status and a previous
root that still exists; it preserves checkout Git identity and writes one audit.

`integration adopt-legacy --prepared --to <target>` explicitly selects separately typed prepared/CI-deferred provenance; completed-direct mode remains the default. This metadata does not approve code or waive required CI.

`worktree retire --preserve branch|tag` can archive a worktree whose recorded base is not an ancestor of its live head. All other claim and custody proofs remain mandatory. Its private archive includes `history.bundle` with `preserved-source` and `preserved-base` refs; the original claim is retained unchanged. Normal attachment, park, landing, and deletion without preservation still reject the mismatch.

`worktree retire --saved [--contained-in <remote-branch>]` retires only the local checkout and local branch of work already saved on origin (the remote branch and pull requests stay; an open pull request does not block it). It is exclusive with `--preserve`, `--remote`, `--resume-interrupted`, `--recover-stages`, `--absorbed-by` and `--superseded-by`, and takes exactly one task. Another process writing into the checkout during retirement is not guarded against. `--contained-in` also pushes `refs/tags/retired/<date>-<task>-<sha12>` at the exact head.

`worktree retire <task> --discard --confirm <task> [--keep-tag] [--plan <digest> --apply]` deletes one task's unmerged work the founder decided to drop, in every repository the task holds. `--confirm` must repeat the exact task name, and exactly one task is accepted; there is no bulk or `--filter` form. Combining `--discard` with `--preserve`, `--saved`, `--contained-in`, `--absorbed-by`, `--superseded-by`, `--remote`, `--base`, `--repo`, `--older-than`, `--report-dir`, `--message`, `--allow-residue`, `--peer-evidence`, `--require-host`, `--recover-stages`, `--recover-terminal-lock`, `--merge-receipt`, `--resume-interrupted`, `--parallel`, `--workers` or `--verbose`; any `--filter`, even an empty one; a missing or mismatched `--confirm`; `--confirm`, `--keep-tag` or `--plan` without `--discard`; `--apply` without `--plan`; or `--plan` without `--apply` is a usage error (exit 2). The dry run writes nothing and prints, per repository, the head SHA, commits not in `origin/<base>`, tree-based squash containment, dirty and ignored file counts, the origin URL, the remote branch SHA, open pull requests and the Work Log claim, then a plan digest. `--apply --plan <digest>` recomputes the evidence under the task lock: a different digest is exit 2 and deletes nothing. Any refusal refuses the whole task with exit 1. Refusals include an open pull request, an adopted checkout, a protected or default branch, an origin that is not one URL naming the repository, a Work Log claim of another task, and, on `--apply`, another machine's claim or no configured remote task store. The digest binds `--keep-tag`. `--keep-tag` pushes `refs/tags/retired/<yyyymmdd>-<task>-<sha12>` at each head before deleting; `--format json`/`--json` print the outcome.

| `worktree repair-missing-registration` | yes | rejected | rejected | yes |

`worktree repair-missing-registration <repository-path> <registered-path>` accepts
exact absolute paths, `--apply`, `--format text|json`, and ordinary mutation
admission flags. Dry run fetches `origin/main` and proves a detached contained
HEAD and retained ORIG_HEAD/reflog commit roots using raw history, clean retained
index against the raw HEAD tree, absent non-aliased checkout, stable admin identity,
and no active claim or lock. Replacements/grafts cannot supply proof; malformed
exact-path active claims refuse before task filtering. Apply privately preserves and quarantines exactly
that Git registration; it never deletes checkout files, refs or Work Logs.
Unknown metadata or unavailable proof refuses repair; other registrations remain.

`pr land --source-worktree <absolute-path>` reconciles one exact registered producer
only when the explicitly addressed same-repository PR is already merged. It
verifies current GitHub fetch/push origin, numeric repository ID, exact PR
head/base/merge, registered Git identity and the ordinary cleanup guards. Local
Work Log names and paths remain unchanged. This is not a repository relocation
or an unbound retire/publication alias.
