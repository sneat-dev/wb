# Clean up branches and worktrees: commands and traps

WB retires a worktree and its branch — local and remote — in one audited
transaction, so branch hygiene is a WB command, never a raw-Git loop. These are
the exact commands; [clean.md](clean.md) has the decision table,
the full flag surface, and how to read a skip reason.

```sh
wb clean
wb clean --filter 'owner/*' --only landed
wb clean --scope all --apply
wb worktree backfill
wb worktree backfill --apply
wb worktree adopt --all-external
wb worktree adopt --all-external --apply
wb worktree list
wb worktree list --only active
wb worktree list --only orphaned
wb worktree retire <task>
wb worktree retire <task> --apply --remote --older-than 0
wb worktree abort <task> --disposition discarded --apply --remote
```

`wb clean` is the widest triage WB has, and a dry run until `--apply`: every
WB checkout, every branch without a checkout, and every unmanaged linked
worktree, each with a class and its evidence. Narrow it with `--filter`
(substring or glob such as `'owner/*'`), `--org`, `--repo`, `--branch`,
`--task`, `--scope local|remote|all` and `--only <class>|landed`; a selection
matching nothing exits 1 with "0 repositories matched". Start a historic sweep
there, not with `wb worktree retire`.

Four traps decide whether a sweep retires anything at all:

1. **Only WB-managed checkouts are retired.** A worktree created by
   `git worktree add`, or one predating WB, is an `unmanaged` row and is never
   removed. Run `wb worktree adopt` (after `wb worktree backfill`) to bring it
   under the landing classifier.
2. **Eligibility needs a merge receipt**, not merged-looking content: the head
   is an ancestor of the freshly fetched exact `origin/<base>`, or GitHub's
   commit-to-PR index names a merged PR whose landing WB then proves locally.
   A branch squash-merged from its exact tip stays retirable after the target
   moves on, unless the target reverted the landing. Patch-id equality alone
   (`absorbed`) is never a receipt, and `git cherry` emptiness is not evidence
   WB accepts: it cannot tell landed from landed-then-reverted.
3. **The recorded base is the target.** Each worktree is judged against its
   recorded base. If that branch is gone, or has itself landed in the
   repository default, WB falls back to the freshly fetched default branch. An
   explicit `--base <branch>` selects exactly that origin branch.
4. **Dry run is the default.** `--apply` is required to act. For a named task,
   `wb worktree retire --apply` requires `--remote` only while its origin
   branch still exists; `wb clean --scope all` retires unchanged origin
   branches with their checkouts.

`wb worktree retire` flags: `--base`, `--apply`, `--remote`, `--older-than`,
`--parallel`, `--report-dir`, `--absorbed-by`, `--superseded-by`,
`--allow-residue`, `--resume-interrupted`, `--recover-stages`,
`--recover-terminal-lock`, `--merge-receipt`, `--repo`,
`--preserve`, `--format`, and `--verbose` (`-v`). Root flags also include
`--filter`, `--projects-root`, `--quiet`, and `--non-interactive`. Apply writes
durable audit evidence below `<projects-root>/.wb/reports/worktree-cleanup/`.

Never delete a branch or worktree WB refused. A skip is preserved evidence —
`awaiting push`, an open PR, local changes, or a blocked coordinated sibling —
and the fix is to land, close, or decide, not to force the sweep through.
