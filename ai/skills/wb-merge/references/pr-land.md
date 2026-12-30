# Land a pull request with wb pr land

`wb pr land <owner/repository#number>` is the one verb for "this pull request is
ready — land it". It verifies, merges, proves the merge reached the base,
deletes the branch, and retires the worktree that produced it.

To bring the target into the PR head **without landing it**, run
`wb pr update <owner/repository#number>`. It uses GitHub update-branch with an
observed-head lease, verifies and records the exact before/after/target SHAs,
and fast-forwards a clean WB-managed checkout when one holds the head branch.
It does not wait for CI, arm auto-merge, merge the PR into its target, or
clean up. Inspect the receipt and new-head CI before a later `wb pr land`.

Use `wb pr land` whenever you would otherwise run `gh pr merge`. Never run `gh pr merge`
by hand: that is the measured root cause of sixty abandoned worktrees on one
machine — the merge stage of the older verb broke on the installed `gh`, people
fell back to the raw command, and the opt-in cleanup that should have retired
the worktree never ran.

```sh
# A green dependency bump. Its worktree is retired; nothing is left behind.
wb pr land sneat-co/sneat-go#1041

# A reviewed change (a review file or a comment URL — unchanged).
wb pr land sneat-co/sneat-go#1041 --approved-by review-sneat-go-1041.md

# A reviewed change where the review is declared inline: WB posts the review
# text as a PR comment naming the reviewer and the exact head it reviewed.
wb pr land sneat-co/sneat-go#1041 --approved-by opus@codex@run-42 \
  --review-comment "the diff is scoped to go.mod/go.sum only"

# Land past a non-required check that is already red on target tip.
wb pr land specscore/specscore#63 --waive-check "Workers Builds: specscore-md" \
  --waive-reason "fails on target tip and is not required by main"

# A target that requires a merge queue: enqueued and observed, never merged
# directly (see below).
wb pr land datatug/datatug-apps#480

# Machine-readable envelope for an agent.
wb pr land sneat-co/sneat-go#1041 --format json
```

Exit codes: `0` landed · `1` the work is not ready (checks red or pending, or
the landing could not be verified) · `2` a guard refused.

## Wait, then merge; behind is not a refusal

`wb pr land` never arms GitHub auto-merge. GitHub would merge whatever head
next passes the required checks — a CI fix or a conflict resolution nobody
reviewed — and its `expectedHeadOid` is checked only when auto-merge is
enabled. So WB waits for the required checks itself, then merges with the head
SHA as a lease (`sha` on the merge API), and only when the review covers that
head: the `Reviewed-Head`, or WB's own proven update-branch merge of it. A push
during the wait, a red check, a conflicting update, or a head the review no
longer covers refuses and merges nothing.

WB makes no merge write unless a `wb pr land` run is alive when the checks go
green (an auto-merge someone else enabled, or a merge-queue entry, can still
merge without it). The
run blocks until they settle or `--timeout` (default 45m) runs out, so **run it
in the background** when CI may outlast the harness's ~10-minute foreground
ceiling. A run that runs out of budget ends `checks-pending` with nothing armed;
run the printed resume command.

Auto-merge already on when the run starts: one wb armed earlier (WB's commit
message for this pull request, enabled by the account WB acts as)
is turned off, and the landing refuses with `auto-merge-still-on` if that
fails; anyone else's is reported (an `auto-merge:` line in text output,
`evidence.auto_merge` in JSON) and left as it is.
WB does not rely on it, but when it merges the pull request during the wait WB
still verifies, syncs and cleans up, records `merged_by: github auto-merge`,
and judges the review binding on the head GitHub merged.

On a target that requires branches to be up to date, a candidate behind the
target is updated through GitHub's update-branch (observed head as
compare-and-swap) and its checks are waited on again, all inside one `--timeout`
budget — repeated if the target moves mid-wait. So after another PR lands, rerun
`wb pr land`; do not merge main by hand. When a local WB worktree has the PR's
head branch checked out, each successful update-branch also fast-forwards it
to the new head, best effort: a clean worktree ends up there with `LocalSync`
recording it, and a dirty or diverged one is left untouched with a note
explaining why, so a follow-up commit is not rejected as non-fast-forward.

`--no-update-branch` refuses a behind candidate instead of updating it.
`--no-auto-merge` is deprecated and has no effect.

## Merge-queue targets are enqueued, never merged

When the target's active rules include a `merge_queue` rule, `wb pr land`:

- waits for the pull request's own required checks as usual, but performs no
  update-branch (the queue builds its merge group on the current target, so a
  behind candidate costs no extra CI cycle) and arms no auto-merge;
- adds the pull request with GraphQL `enqueuePullRequest`, pinned to the head it
  observed green, and watches the queue until GitHub merges it, removes it, or
  the `--timeout` budget runs out;
- never calls a merge endpoint, even when the caller is a ruleset bypass actor
  (an organization admin with bypass mode `always`) who could merge around the
  queue and land a head never tested on top of the current target;
- verifies the merge commit is on the base, then syncs and cleans up as for any
  landing, recording `merged_by: github merge queue` and a `merge_queue` receipt.

The queue merges with its own configured method and message, so an explicit
`--merge-method` that differs from it, `--subject`, or `--keep-commits` is
refused before anything is written. Once the pull request is queued WB releases
its landing lane (`wb lane release`), because the queue now serializes the target. `wb worktree
land` routes a queue target through the same pull-request path.

Detection reads the target's active ruleset rules (`rules/branches/<target>`);
when they cannot be read the landing stops rather than guessing. The one
exception is a 403 on that read under explicit `--allow-unfenced`, the same
policy gap that flag already accepts for required checks: the landing proceeds
without queue detection and records the gap on the receipt, so never pass
`--allow-unfenced` where a queue must not be bypassed. A queue required through classic branch protection rather than a
ruleset is not detected yet.

## Release an interrupted landing claim

Once the WB landing command has stopped, `wb lane release owner/repository --target main` releases only your registered session's idle landing lane (`wb lane release`) claim. An absent
claim succeeds; another owner or a running operation is refused. It leaves the
PR, branches and worktrees intact. Legacy claims conservatively require no
other WB executable to be running; see the
[release lifecycle](../../wb-worktrees/references/lifecycle.md#release-an-idle-landing-lane).

## Cleanup is the default

The task's worktree is removed and its claim released as part of landing.
`--keep` is the only way to retain them, and it is for the case where the next
round of work continues in the same checkout. An opt-in cleanup is a cleanup
that does not happen.

## Merge commits preserve the reviewed boundary

Merge commit is the default. It preserves the branch's commits and records the
pull request boundary without rewriting either. Configure repositories with
`wb fleet merge-policy`; the desired GitHub setting uses the pull request title
and body for that merge commit.

Use `--merge-method squash` when one aggregated commit is intentional. In that
explicit mode the message is built rather than defaulted:

- **subject** — the pull request's title. GitHub substitutes the branch's first
  commit subject when none is given, which is how a `wip(...)` message lands on
  `main` and cannot be corrected without rewriting history on a protected
  branch.
- **body** — the pull request's summary, then one line per source commit
  (`<short-sha> <subject>`, with any commit body that carries real information
  folded underneath), then the pull request number and the review that
  authorized it.

Explicit `--merge-method rebase` remains available when replaying each commit
without a merge commit is the repository's deliberate exception.

### Keeping a commit in its own place in the history

```sh
wb pr land sneat-co/sneat-go#1041 --approved-by review.md \
  --merge-method squash --keep-commits 4f2a1c9 \
  --reason "the migration must be revertable on its own"
```

This hybrid requires an explicit `--merge-method squash`; merge already keeps
every reviewed commit, while rebase selects a different landing contract. wb
rebuilds the branch so the named commits land as their own commits, in their
original relative order, with everything else squashed into one aggregated
commit that records the reason. The rewritten SHAs are paired with their source
SHAs on the receipt, because a rebase merge rewrites every commit and that
pairing is the only way back to the originals.

- **`--reason` is mandatory.** A commit standing alone in the history of a
  default branch has to say why it is there.
- **Each kept commit must build on its own.** One that does not is refused,
  naming a smaller `--keep-commits` set — a commit that does not build is not a
  place anyone can bisect to, so promoting it is worse than aggregating it.
- **The rewrite changes history, never content** (#1106). Before publishing it,
  WB proves the rewritten head's tree is the approved head's tree, or the tree
  a clean merge of the base into that head writes. Different content refuses
  `review-stale`, an unreadable tree refuses `review-unverified`, and the pull
  request's branch is left untouched.
- **Only a reviewed landing keeps commits.** A mechanical bump lands without a
  review, so `--keep-commits` on one refuses `keep-commits-on-mechanical-bump`;
  land it as one commit.
- **A rewritten head is a new head.** If its own checks are not green, there is
  no resume command: the receipt names the new SHA, and landing it needs a fresh
  review naming that `Reviewed-Head`.

## Review: what needs one, decided from the diff

A **mechanical bump** — a diff touching only `go.mod`, `go.sum`, `package.json`
dependency fields, `pnpm-lock.yaml`, `pnpm-workspace.yaml` — lands on its batch
verification with no review ledger entry.

Anything else needs `--approved-by <value>`, which is recorded on the receipt
and in the aggregated commit body. The value is one of:

- an existing **review file path** or a pull-request **comment URL** whose
  text carries a `Reviewed-Head: <full sha>` line (without one it refuses
  `review-unbound`; an unreadable file or comment refuses `review-unverified`);
- a **reviewer identity** `{model}[@{harness}[@{session}]]` (e.g.
  `opus@codex@run-42`), which needs a non-empty `--review-comment <text>` or
  `--review-comment-file <path>`. WB posts that text as a PR comment whose
  header names the reviewer and the exact head SHA it reviewed, and records
  the reviewer, the reviewed head, a digest of the review text, and the
  posted comment's URL on the receipt. Any part of the identity you omit is
  filled from the environment when it can be (`$CLAUDE_CODE_SESSION_ID`
  gives harness `claude-code` plus that session); anything still
  undeterminable is recorded as `unknown`, never guessed. `self_review: true`
  is recorded — not refused — only when the reviewer's model, harness *and*
  session all match the invoking session's own identity.

A value shaped unambiguously like `{model}@{harness}[@{session}]` — at most
three non-empty `@`-separated segments, no `/` anywhere, and no `.` in the
harness segment unless it names a known runtime (`claude-code`, `codex`,
`copilot`, `gemini`, …) or `unknown` — is always the identity shape. This is
deliberately narrow (round 3): an email address, an `@handle`, or a path
segment that happens to contain `@` (e.g. `/tmp/user@example.com/x.md`) is
**not** the identity shape even though it contains `@`, and stays the
pre-#604 free-form approval string. A bare word with no `@` (e.g. a single
model name) is only recognized as the identity shape when a review comment
accompanies it via `--review-comment` or `--review-comment-file`; without
one it stays free-form, so existing callers that pass an arbitrary label are
unaffected.

The identity form's comment is posted **once**, only after landing's own
preflight has passed (never on a preflight refusal such as
`cleanup-blocked-dirty`). Once it is posted, every resume/sanctioned command
WB then prints carries `--approved-by <the posted comment URL>` in place of
the original identity/comment text. The review text itself never appears in
a resume command on **any** path, including one where a transient GitHub
read failure exhausts its retries before the comment is ever posted (round
4): a file-backed review carries its file's path instead, and an inline
review with no file gets a placeholder (`--review-comment-file
'<review.md>'`) that the accompanying message explains — never the review's
own literal text, which may contain a backtick or `$(...)` that would run on
copy-paste (issue #619's B4).

**The approval never bypasses the mechanical classifier.** The diff is still
classified from its own content whether or not `--approved-by` is given; a
mechanical bump needs no approval and none of the above runs for it. No verdict
carries across a head change (#1107): when the head WB is about to merge is not
the one it classified (it adopted a push made during an update-branch race),
the diff is classified again, from a complete listing (GitHub's changed-file
count for that head must match the files listed, below the 3000-file cap, or it
refuses `review-unverified`), and the receipt's file list is refreshed. A fresh
verdict of application code needs a review, full stop, and so does any other
non-mechanical verdict: a dependency bot's workflow-pin or fixture bump needs a
review once WB has updated it from main, because WB's merge commit is not the
bot's (founder decision 2026-12-16). Every listed file must be served at that
head too, and a listing that cannot be read refuses `review-unverified`.
A fresh non-mechanical verdict refuses `unapproved-patch-set`.

### Binding a review to the commit it reviewed (`Reviewed-Head:`)

A review — file, comment URL, or the identity form's posted comment — binds
to whatever commit it names with a machine-readable line:

```
Reviewed-Head: <full 40-character SHA>
```

- The **identity form** always writes this line itself, in the comment WB
  posts, naming the exact head it reviewed.
- A **review file** binds to whatever `Reviewed-Head: <sha>` line appears
  anywhere in the file — write one when hand-authoring a review file you
  intend to reuse if the branch advances safely.
- A **comment URL** binds only when it points at a GitHub PR/issue comment
  (`...#issuecomment-<id>`); WB fetches that comment's body and parses the
  same line out of it. Any other URL shape names no head.

**When a review names a head, landing is gated on it** (issue #586): if the
pull request's current head is not that commit, and does not descend from it
solely through WB/GitHub update-branch merges, `wb pr land` refuses with
`review-stale` — distinct from `head-moved`, which only protects one
invocation's own observation-to-merge gap. This is what makes a review stale
across *separate* invocations: someone reviews head A, someone else pushes a
foreign commit, and a later `wb pr land` run — even with the same
`--approved-by` file or URL — is refused, because the binding is re-read from
the review artifact itself each time, not just from what this invocation
happened to observe.

Each update-branch hop in between is proved, not assumed: its target-side
parent must be an ancestor of the current remote target, and its tree must
exactly match `git merge-tree --write-tree`. A foreign push, a "fix lint"
commit, or a force-push in between fails that proof and is refused; wb arms
nothing and merges nothing.

This check runs before the wait whenever the review names a head different
from the one currently observed, and again after the wait, immediately
before the merge write, for a push that lands during the wait itself. And when
an auto-merge someone else enabled is what lands the pull request
(`mergedByGitHub`), WB verifies the merged head equals the reviewed head, or
is a proven update-branch descendant of it — never assumes it, since
GitHub's own merge is not gated on WB's staleness check at all. On a mismatch
it never claims `review_bound: true`; it records `review_bound: false` and an
explanatory finding instead.

**"Provably stale" is not the same as "unverifiable."** Proving the
update-branch chain needs a real local checkout of the branch to walk; when
none exists anywhere WB can find (no worktree, no canonical clone), the check
cannot run at all. Any failed GitHub read while proving a hop (transient or
not), or a proof step that cannot run, is the same. Neither is reported as `review-stale`: both refuse with
`review-unverified` (founder decision 2026-12-16, #1105), naming the cause,
and nothing merges. WB merges only the `Reviewed-Head` or a head it proves is
only update-branch merges of it.

**When a review names no head at all** — a review file or comment URL with no
`Reviewed-Head:` line — `wb pr land` refuses with `review-unbound` (founder
decision 2026-12-16, #1105, replacing 2026-09-18's "warn, still land"): a
review that names no head covers none. Add `Reviewed-Head: <sha>` and rerun.
`reviewed_head` is `omitempty` on the receipt: it appears only when a review
named a head, and is omitted when no review applied (e.g. a mechanical
bump).
`review_bound` is tri-state (round 3, minor 7): omitted entirely on a
landing no review ever applied to (e.g. a mechanical bump), and otherwise
`true` or `false`.

A `Reviewed-Head:` line must be exactly 40 hex characters (compared
case-insensitively); a shorter or malformed value refuses with
`review-head-malformed` rather than being treated as permanently stale. A
review comment URL must also point at the exact repository and pull request
being landed — a URL for a different repository or a different PR number
refuses with `review-comment-cross-repo` — so a copy-pasted URL from the
wrong pull request can never be silently accepted as this one's review.

`--approved-by ci` still refuses unconditionally — implementing it is
tracked as a follow-up, [issue #619](https://github.com/sneat-dev/wb/issues/619).

The classification is made **from the diff's content**, never from filenames and
never from the title, author or labels:

- `package.json` counts only when **every changed line** is a dependency entry
  inside `dependencies`, `devDependencies`, `peerDependencies` or
  `optionalDependencies`. A `scripts` edit is a change to what CI runs.
- **Nothing that rewrites the graph is ever mechanical**, however much the line
  looks like a version: `overrides`, `resolutions`, `packageExtensions`,
  `patchedDependencies`, `catalog`/`catalogs` in `package.json` or
  `pnpm-workspace.yaml`, and `replace`, `exclude`, `go` or `toolchain` in
  `go.mod`. `"semver": "7.6.0"` inside `overrides` reads exactly like the same
  line inside `dependencies` and means something entirely different: every
  package in the workspace that asked for any other semver now gets this one.
- a manifest under `testdata/`, `docs/`, `examples/` or `fixtures/` is a
  fixture, so it is code.
- `go.mod`, `go.sum` and the lockfiles are mechanical **only when they are the
  only files changed**.
- a file GitHub could not diff cannot be classified, so it is not mechanical.
  Absence of evidence is not evidence that a change is safe to land unreviewed.

A pull request titled as a Renovate bump whose diff also edits a `.go` or `.ts`
file is not mechanical, and is refused until a review is recorded.

## Waiving non-required checks already failing on target

When an external build or optional check fails on a pull request, is **not required** by the target branch's server-enforced policy, and **fails with the exact same conclusion on the target branch's current tip**, `wb pr land` permits landing past it via:

```sh
wb pr land <owner/repo#n> --waive-check "<name>" --waive-reason "<why safe>"
```

`--waive-check` is repeatable. Every named check is verified authoritatively against exact commit SHAs:
- The check failed or was cancelled on the PR head.
- The target branch server-enforced protection policy does not require it.
- The target branch current tip commit has the check with the same failing conclusion.

If any named check is required by target policy, passed on target tip, had a different conclusion, or was not failing on the head, `wb pr land` refuses.

- **Still running.** A waived check that has not concluded is waited for, never judged: the result is `waived-check-pending` with a resume command. A real failure of a non-waived check wins over it (`checks_failed`), and once GitHub auto-merge merged the PR the waivers are recorded as moot.
- **No concluded run on the target tip.** WB refuses `waived-check-absent-on-target` (no run) or `waived-check-hung-on-target` (still running) and names the nearest first-parent ancestor within 20 commits that failed the same way; rerun with `--waive-baseline <sha>`. A tip that ran the check green always wins, and a baseline older than a green run is refused (`waived-check-baseline-invalid`).
- **Aggregators.** `--waive-aggregate deploy-gate` waives an aggregator job when every input in its workflow job's `needs:` (read at the run's own head) passed or is waived, at least one is waived, and neither it nor any input is required; otherwise `waived-aggregate-unproven`.
- **Unfenced target.** With no server-enforced required checks, waivers need `--allow-unfenced`; WB merges after the verdict. Without it: `waived-check-target-unfenced`.

The receipt records each waived check's name, head conclusion, target tip SHA, baseline SHA (and whether it was the tip), authority, and reason; an aggregator also records its inputs and workflow file.

## Merge reviewed lanes into an integration branch

### Cut a lane from the work branch

The worktree's own branch is the **work branch**: push it as often as you like
(`wb git push`); it is never reviewed, merged or rewritten. When it is ready,
cut an **integration lane** (`wb lane cut`), `lane/<task>/<n>`, one commit on
the integration branch whose tree is the work branch merged onto it. It is
unrelated to the landing lane (`wb lane release`) that serialises landings:

```sh
wb lane cut --integration <integration>
```

- It refuses a dirty tree, an unpushed head, a conflict with the integration
  branch (files listed), an empty delta and a task another WB operation
  holds, creating no ref (exit 1).
- The cut is pushed, then recorded in the task's Work Log. A cut never
  deletes a lane, and never rewrites one. After a lane merges, run `git merge
  origin/<integration>` in the work branch before the next cut
  (`lane-cut-sync-needed` otherwise), then keep fixing or reverting there; lanes never
  merged (a `land=no` review) need no sync.
- Review pins the lane SHA. A pin that is not one commit on the integration
  branch refuses `batch-lane-not-single-commit`, and a review whose last
  `VERDICT:` line is not `blockers=0 majors=0 ... land=yes` refuses
  `batch-source-not-landable`. Only the newest lane of a task may enter:
  merging `lane/<task>/<n>` while origin or the candidate's history holds a
  higher-numbered lane of the task refuses `integration-lane-superseded`;
  merge the newest instead. A lane cut before a lower lane of its task
  merged (staged, published, or arriving by refresh) refuses
  `integration-lane-unsynced`: merge `origin/<integration>` into the work
  branch, push, and cut again. A cut is judged by its own `Wb-Lane-Cut:`
  trailer, whatever branch it is pinned under, and the rule runs again on
  the complete candidate right before the push.
  Before pushing, a local merge of a lane cut that no pin of the run names
  must be a cut this machine's Work Log records (`batch-lane-unrecorded`;
  ordinary branches need none; the refusal and `wb pr batch add` print the
  command with its positional pins), and a conflict-free one must carry
  exactly the plain merge of its parents (`batch-merge-tree-mismatch`).
- Promote with a merge commit (a squashed promotion is not supported).
  Landing into the default branch (`wb pr land`, `wb worktree land`) behaves
  as it does without lane cuts: it deletes no lane, work branch or checkout
  because of a cut, and the branch sweep of `wb clean` never deletes a lane.
- `wb history line <path>:<line>` names the lane, task and review that last
  changed a line on main.

### Merge the reviewed lanes

Lanes that target an integration branch (for example `public-demo`) push their
branch and open **no** pull request. A reviewer posts the review as a commit
comment on the lane SHA, ending `Reviewed-Head: <sha>`:

```sh
gh api repos/<owner>/<repo>/commits/<sha>/comments -F body=@review.md
```

The operator merges each reviewed SHA into the integration branch locally, runs
the local checks and pushes — never by hand:

```sh
wb create <task> <owner/repo> --base <integration> --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>
wb integration merge <owner/repository> <integration> <branch@sha=review-url>...
```

- A pin is `<branch>@<sha>=https://github.com/<owner>/<repo>/commit/<sha>#commitcomment-<id>`.
  Every pin is verified before Git is touched; every refusal is reported at once.
- Each pinned SHA gets its own `--no-ff` merge commit carrying `Wb-Lane`,
  `Wb-Review`, `Wb-Review-Digest`, `Wb-Reviewer` and `Wb-Merged-By` trailers.
  WB never rebases, squashes or force-pushes.
- The repository's local-check recipe must pass before the push: `--checks`,
  else `.wb/quality.yaml` `integration_checks: [lint, test, ...]`, else lint,
  test and build plus `typecheck` where a project defines that script; no CI runs on that push, and the
  integration branch needs no ruleset.
- A conflict stops with the files listed: resolve, `git commit --no-edit`
  (keeps the trailers), rerun the same command. Merged pins are skipped.
- `wb pr batch add <owner/repository> --target <integration> <branch@sha=review-url>...`
  does only the merges, without checking or pushing.
- Full CI and a fresh review of the exact head happen once, on the one
  integration → main pull request, which lands under the repository's merge
  policy:

```sh
wb integration promote <owner/repository> <integration>
wb pr batch delta <owner/repository> --target <integration> --overlap
wb pr land <owner/repo>#<n> --approved-by <review-comment-url>
```

- `promote` re-proves every lane merge from its `Wb-*` trailers (a merge it
  cannot prove refuses `batch-unrecorded-merge`) and opens or refreshes the one
  pull request. The reviewer reads only `delta`: conflict resolutions, fix
  commits, unrecorded merges, and with `--overlap` each lane's diff of files
  several lanes changed. An empty delta is still reviewed.
- `wb pr land` on that pull request needs the review to name its current head,
  from a session that made none of the lane merges; it never updates the
  branch or arms auto-merge.

## Refusals and what resolves each

| Refusal code | What it means | Sanctioned next step |
| --- | --- | --- |
| `unapproved-patch-set` | the diff is not a mechanical bump, including a head adopted mid-landing that is no longer one (#1107): application code, or a bot's workflow-pin or fixture bump after WB's own update merge | the printed command: the full invocation with a quoted `--approved-by '<a review naming Reviewed-Head: <sha>>'` placeholder to replace |
| `review-comment-empty` | a reviewer-identity `--approved-by` with no (or empty) review text | add `--review-comment "<the review>"` or `--review-comment-file <path>` |
| `review-stale` | the head is not the one named by the review's `Reviewed-Head:` line, and does not descend from it solely through update-branch merges | review the current head, then rerun `wb pr land …` with a fresh `--approved-by` (or comment) naming it |
| `review-stale` (`--keep-commits`) | the rewrite would change the approved content (#1106); nothing was published | land without `--keep-commits`, or fix the kept-commit plan and rerun |
| `review-unbound` | a review file or comment URL names no `Reviewed-Head:` | add `Reviewed-Head: <the full SHA you reviewed>` to the review, then rerun `wb pr land …` |
| `review-unverified` | WB could not show what it would merge: the review names a different head and the update-merge proof could not run (no local checkout, a failed read or step); the review file or comment could not be read; a `--keep-commits` rewrite's tree could not be read; or an adopted head's diff listing could not be read, was incomplete, reached GitHub's 3000-file cap (narrow the pull request; rerunning cannot help), or listed a file for another commit | fix the cause and rerun the printed command (the full invocation). For a review binding WB could not prove, a fresh review of the current head also works; for an adopted head's listing it does not (the listing is needed either way), and at the cap there is no command: narrow the pull request |
| `review-head-malformed` | a `Reviewed-Head:` line is present but is not exactly 40 hex characters | fix the review artifact's `Reviewed-Head:` line to the full 40-character SHA |
| `review-comment-cross-repo` | the `--approved-by` comment URL names a different repository or pull request than the one being landed | pass the comment URL for this repository/pull request |
| `draft-pull-request` | landing a draft would bypass the review it is waiting for | `gh pr ready <n> --repo <repo>` |
| `pull-request-not-open` | already merged, or closed | `wb clean --apply` when it is merged; open it in the browser otherwise |
| `not-mergeable` | GitHub reports a conflict | `wb worktree merge <task> --route auto` |
| `head-moved` | the branch moved after its checks were observed | rerun `wb pr land …`; the head SHA is sent as a lease, so a race cannot land an unverified head |
| `target-has-no-strict-fence` | the target branch has no server-enforced strict up-to-date policy, so green checks prove the head was green, not that it still is | `wb pr land … --allow-unfenced`, recorded on the receipt |
| `waived-check-required` | a waived check is required by target branch server-enforced policy | fix the failure or change target policy; waivers cannot bypass required checks |
| `waived-check-green-on-target` | a waived check passed on target tip SHA | investigate the failure on the PR head; the failure is not pre-existing on the target |
| `waived-check-absent-on-target` | a waived check is not found on target tip SHA | rerun with the suggested `--waive-baseline <sha>`, or run the check on target tip |
| `waived-check-hung-on-target` | a waived check's run on target tip has not concluded | rerun with the suggested `--waive-baseline <sha>`, or wait for the tip run |
| `waived-check-baseline-invalid` | `--waive-baseline` is not a first-parent ancestor within 20 commits, did not fail the same way, or is older than a green run | use the baseline WB suggests |
| `waived-check-pending` | the only checks still running are waived; they are judged once they conclude | run the printed resume command |
| `waived-aggregate-unproven` | an aggregator's `needs:` inputs do not all pass or carry a waiver | waive the failing input too, or fix it |
| `waived-check-conclusion-mismatch` | a waived check failed on target tip but with a different conclusion | investigate the differing failure on the PR head |
| `waived-check-not-failed` | a waived check did not fail or cancel on the PR head | omit the unnecessary waiver flag |
| `waived-check-target-unfenced` | the target branch has no server-enforced required checks, so non-required checks cannot be waived | `wb pr land … --allow-unfenced` |
| `waive-reason-empty` | `--waive-check` passed without a non-empty `--waive-reason` (or `--waive-reason` given without `--waive-check`) | add `--waive-reason "<text>"` explaining why the waiver is safe |
| `keep-commits-without-reason` | `--keep-commits` with no justification | add `--reason "<why these commits stand alone>"` |
| `keep-commit-not-on-branch` | a named commit is not on this branch | name a commit of the branch being landed |
| `kept-commit-does-not-build` | a kept commit does not build on its own | `--keep-commits` with a smaller set |
| `keep-commits-on-mechanical-bump` | `--keep-commits` on a mechanical bump, which lands without a review (#1106) | rerun the printed command, which drops `--keep-commits` |
| `update-branch-conflict` | the candidate is behind and updating it conflicts; wb arms nothing and merges nothing | resolve the conflict on the branch, push, get the new head reviewed, rerun `wb pr land …` |
| `auto-merge-still-on` | an auto-merge wb armed earlier (its own commit message, enabled by the account wb acts as) could not be turned off; it would merge the next green head, reviewed or not | run the printed `gh api graphql … disablePullRequestAutoMerge …` command (WB's agent guard refuses `gh pr merge --disable-auto`), then rerun `wb pr land …` |
| `merge-queue-option-conflict` | the target's merge queue overrides `--merge-method`, `--subject` or `--keep-commits` | rerun the printed command, which drops the overridden flags |
| `merge-queue-enqueue-rejected` | GitHub refused to add the pull request to the merge queue | open the pull request, fix what GitHub names, rerun `wb pr land …` |
| `merge-group-failed` | exit 1: the queue removed the pull request because its merge group's checks failed or timed out; the finding names the failing checks | push a fix (a newer head is enqueued again automatically), or run the printed command, which adds `--requeue`, to retry the same head |
| `merge-queue-dequeued` | exit 1: the pull request left the queue unmerged for another reason (a manual removal, say) | run the printed command, which adds `--requeue`, once a retry is intended |
| `merge-queue-pending` | exit 1: still queued when the budget ran out; GitHub merges it without WB if the merge group passes | run the printed resume command in the background; it finds the pull request already queued and only observes, verifies and cleans up. If the queue removed it meanwhile, the resume reports that removal instead of enqueuing the same head again |
| `checks-pending` | exit 1, not a refusal: the budget ran out before the checks settled; wb arms nothing and merges nothing (an auto-merge someone else enabled is reported and can still merge) | run the printed resume command in the background, not in the foreground - it carries a `--timeout` budget (at least 45 minutes) above the harness's ~10-minute foreground ceiling, and every landing flag the original invocation used (`--allow-unfenced`, `--no-update-branch`, `--approved-by`, `--keep-commits`/`--reason`). After a `--keep-commits` rewrite there is no resume command: the new head needs a fresh review naming it |
| `checks-failed` | exit 1, not a refusal: a check is red | the finding names the failing check(s) and their first error line; the sanctioned command opens the failing job (or its log) directly, not the PR page. After a `--keep-commits` rewrite there is no command: fix the checks, then land the new head with a fresh review naming it |
| `cleanup-blocked-dirty` | the worktree that produced the branch has uncommitted changes, so landing would merge the work and then be unable to retire the checkout | `wb worktree end <task>`, or land with `--keep` |
| `cleanup-blocked-live-link` | a worktree still holds a live local dependency link | `wb deps propagate local … --undo`, or land with `--keep` |

`wb pr land` is on WB's **landing surface**: before any GitHub call it refuses
when an open stream worktree of the repository still builds against an
unpublished tree. Landing then would publish a commit whose CI ran against
something the registry never carried.

The live-link check runs **whatever `--keep` says**: `--keep` opts out of
retiring the worktree, not out of the rule that a worktree building against an
unpublished tree must not be landed. And when WB cannot read a stream at all, it
says so and stops rather than reporting no link — "I could not tell" must never
be spelled the same way as "there is none".

Both of those are checked **before** the merge, while refusing is still free.
Discovering afterwards that the checkout cannot be retired leaves the landing
done and the tidy-up impossible — which is the shape that produced sixty
abandoned checkouts.

## Closed issues (#615)

`wb pr land` always reports which issues the landing closes, read from
GitHub's own `closingIssuesReferences` — never guessed from the branch name
or title: `closes: #591, #614` in the receipt's evidence, or the
informational finding `no linked issue` when there are none. This is never a
refusal. See `pr-create.md` for `--closes`, which is what actually links an
issue in the first place — always pass it when the task names one.

## What it records

Every invocation writes **one stream event** — success, findings or refusal, and
including `--keep` — carrying the pull request, the head, the mechanical
verdict, the approval reference, the kept commits and `saved_tool_calls`. A
refused invocation records **zero** saved calls: it did none of your work.

`--format json` emits the envelope: `outcome`, `refusal_code`,
`sanctioned_command`, the evidence it relied on, the changed files and the
classification made from them, the source-to-landed commit pairing, the cleaned
tasks, and `saved_tool_calls` / `saved_tokens_est` with the manual sequence it
replaced. In interactive mode the same figures appear as a footer line, labelled
an estimate; `--non-interactive` suppresses the footer and keeps the fields.

## Lane contract

Consume a library through `wb deps propagate local`; the orchestrator runs
`remote` at the end. End with `wb worktree end` — or let `wb pr land` end it for
you, which is the point.

## Adopt completed legacy WB merge provenance

For an older completed direct WB worktree-merge receipt lacking lane trailers:

```sh
wb integration adopt-legacy <owner/repository> <integration> --receipt <receipt>
wb integration adopt-legacy <owner/repository> <integration> --receipt <receipt> --apply
wb integration promote <owner/repository> <integration> --legacy-record <commit-comment-url>=sha256:<digest>
```

Dry-run is read-only. Apply archives a sanitized portable provenance projection;
it never edits original receipts, commits, branches or historical reviews. The
unsigned original receipt hash is audit identity, not proof of authorship. Full
legacy merge diffs stay visible beside later fixes. The independent current-head
review must also bind the exact `Reviewed-Legacy-Provenance:` inventory digest.
Delta, promote and land revalidate remote evidence; unknown merges and changed
records fail closed. Existing full CI/current-target/no-auto gates remain.

Removing a promotion marker while retaining any typed inventory is refused.
Even if both body markers are removed, WB checks complete comment inventories
on unmarked source merges for durable legacy records before ordinary approval
side effects. Unknown provider outcomes fail closed. If all typed body AND
remote archive evidence has been erased, no historical adoption classification
can be proved; WB does not invent a hidden authority list. Ordinary PR review
and CI still apply. Harness/session identities are bounded ASCII atoms; models additionally allow
relative provider/model segments. Absolute paths, controls, empty/dot segments
and oversized values are rejected before publication without rewriting identity.

### Prepared / CI-deferred provenance

For an immutable single-source `prepare`/`prepared` receipt whose original merge is now on the current published candidate's first-parent history, use the explicit typed mode (dry-run first):

```sh
wb integration adopt-legacy <owner/repository> <candidate-branch> --to <target> --worktree <candidate-worktree> --receipt <original-receipt> --prepared
```

The same command with `--apply` appends a separate portable record; it never edits the original receipt or source history. It requires clean managed custody by the recorded owner, unchanged source/merge identities, exact current local/remote/open-PR head, and fresh authoritative strict required-check policy. A deferred check remains deferred, never a fabricated pass. Use the returned exact `--legacy-record` binding in the normal full-delta/promotion flow; the independent current-head review still binds the inventory digest, and all CI/target/landing gates remain unchanged. This narrow mode rejects completed/failed/rewritten, multi-source and unknown-remote shapes rather than guessing recovery.
