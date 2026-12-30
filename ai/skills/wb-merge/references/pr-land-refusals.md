# Refusals of wb pr land and what resolves each

The [landing guide](pr-land.md) describes the verb. Find the code WB printed
here and take the step beside it, never a hand-made way around it.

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
| `cleanup-blocked-live-link` | a worktree still holds a live local dependency link | run the remedy that the reason prints after `clear it with:`. `wb deps propagate local … --undo` clears recorded links only; a `go.work` that no stream records has another remedy there. Then check the branch against the released version and rerun `wb pr land …` |
