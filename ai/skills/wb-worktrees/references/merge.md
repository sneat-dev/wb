# Merge and land completed worktrees

Use `wb worktree land` as soon as one or more clean WB worktrees are ready and
their integration requires no behavioral judgment. It is the normal terminal
counterpart to `wb worktree create`, and a target may receive many such batches.

Trigger on requests and states such as: merge, integrate, land, finish, deliver,
ship, drain completed branches, merge to main, merge to a feature/integration
branch, push the target, open or merge a PR, wait for checks, sync/pull the
canonical clone, clean the worktree, resume a merge, or revert a bad landing.

## One-command default

```sh
wb worktree land <source-worktree...> --format json
wb worktree land <source-worktree...> --progress --format json
# Legacy spelling with explicit cleanup:
wb worktree merge <source-worktree...> --route auto --cleanup --format json
```

The default target is the repository's remote default branch. Pass
`--target <branch>` for a feature or integration target. `--route auto` uses a
direct target push only when authoritative GitHub policy supports it; otherwise
it uses a PR; a merge-queue target always takes the PR route, enqueued
through GitHub's queue rather than merged directly. WB derives PR text from
commit messages, waits for exact-head checks, verifies the remote landing, and
fast-forwards a clean canonical checkout already on the target.
Use `--progress` from non-terminal agent tools so stderr reports the current
stage and exact-check poll without contaminating the terminal JSON on stdout.

Cleanup defaults on for `wb worktree land`. Pass `--cleanup=false` only when
another agent still needs the proved source/candidate assets, then later run the
receipt with `merge resume ... --cleanup`. The legacy `wb worktree merge`
spelling keeps cleanup opt-in.

## wb land: the root-level alias

`wb land` is the identical root-level alias for `wb worktree land` — same
flags, same help, same exit codes, built from the same constructor, so the two
can never drift apart. Use whichever is shorter to type:

```sh
wb land <source-worktree...> --format json
```

It takes every worktree of one task IN ONE REPOSITORY in a single call — a
call refuses worktrees from more than one repository (`all source worktrees
must belong to one repository`). A task that spans several repositories
(`wb worktree create <task> owner/repo1 owner/repo2 ...`) still lands with one
call per repository. This is the fast path `wb-merge`'s Fast path section
points to; never reach for `gh pr merge` instead — see rule
land-with-wb-verb (sneat-co/backstage).

## Two phases

```sh
wb worktree merge prepare <source-worktree...> --target <branch> --progress --format json
wb worktree merge land <candidate-worktree-or-receipt> --route auto --cleanup --progress --format json
```

Prepare creates an isolated integration worktree and immutable candidate SHA,
without merging into local `main` or changing source worktrees. Other agents
can rebase onto that SHA while Phase 2 waits for GitHub.

## Recovery

A merge is terminal only when WB exits code 0 with a terminal receipt (`status: complete` or
`status: landed`). Never jump forward based on GitHub PR `MERGED` state while WB is still
pending (`checks_pending`). Resume pending slices immediately with `wb worktree merge resume <receipt>`.

If an interrupted landing command has exited but its session still holds the
landing lane, run `wb lane release owner/repository --target main`. This only
releases your idle lane claim; preserve the receipt and source worktree for a
later resume. See [release lifecycle](lifecycle.md#release-an-idle-landing-lane)
for active-operation and legacy-process refusals. Terminated operations idle for
longer than 5 minutes (`DefaultDeadOperationStaleAfter`) are automatically taken
over on subsequent landing commands. If an incoming agent is blocked by a terminated
operation, override immediately with `--take-over-lane --lane-reason "<reason>"`.

```sh
wb worktree merge resume <candidate-worktree-or-receipt> --progress --format json
wb worktree merge revert <landing-receipt> --route auto --cleanup --progress --format json
wb worktree merge seal-validation-failed <validation-failed-receipt> --apply --actor <operator> --reason <reason>
```

Use the receipt's exact `resume_args`; do not reconstruct state from branch
names. Conflicts stop for judgment. A landed failure can create a forward
inverse candidate, never a reset or force-push. If post-target CI instead needs
a forward fix, keep the same source and receipt, commit the repair, and rerun
`merge prepare`; WB records the failed landing and advances the retained
candidate onto the current target before opening a new PR.

Landing surfaces accept `--allow-unfenced` only as an explicit approval when
the target has no server-enforced strict up-to-date fence. WB persists that
approval through post-target verification and later resumes. It permits
unavailable branch-policy authority in both PR and target-check phases, and it
makes an empty observed check set with no enumerated required checks terminal
for a candidate as well as a direct target, so a repository with no CI at all
lands instead of polling until the slice deadline. A candidate without any
GitHub Actions check passes that way only when none of its workflow triggers
applies; otherwise the wait stays pending and names the missing workflows, so
start them on the branch or push a new commit. A `push` trigger with a path
filter is not counted, because WB cannot tell whether it applies. Both phases still require
stable exact-head check observations whenever checks exist. If an externally
merged PR has already lost its integration worktree, `resume` proves the merge
from GitHub's current commit, tree, ancestry, and target evidence before
continuing checks, synchronization, and cleanup. A partially completed cleanup
is resumed only after immutable terminal Work Log and branch-removal evidence
validates every already-absent asset.

For the dedicated merger role and policy detail, read the `wb-merge` skill and
its `references/worktree-merge.md` contract.
