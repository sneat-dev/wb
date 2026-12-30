# Closing a task without landing — `wb worktree end`

[Check the remote branches](clean.md#before-ending-a-session)
for every lane you pushed, including replaced drafts. A terminal local log
after `wb worktree retire --saved` leaves remote cleanup with the owner.
Run `wb branch saved --repo owner/repo --format json`. For a seed, stack
or PR, use `--saved --handoff-to <owner> --handoff-reason <reason>` only
with an agreed receiver. Retire a proven landing against the exact target.
For a replaced draft, preflight `wb branch archive-target --repo owner/repo`
and review [private archive and restore](../../wb-branches/SKILL.md#saved-remote-recovery).
Keep blocked tips visible. A failed archive still needs follow-up.

`wb worktree end <task>` is the closing half of `wb worktree create`, and the
last line of every lane contract. It lands nothing: finished work lands with
`wb land <worktree>`, or with `wb pr land <owner/repo#n>` when its pull request
is already open, and both retire eligible worktrees by default.

```sh
wb worktree end improve-login            # dry-run plan
wb worktree end improve-login --apply    # close it
```

In order, and the order is the contract:

1. **refuse** while any worktree holds a live local link — a checkout that
   builds against an unpublished library working tree must never be retired
   silently. For a recorded link the refusal names the exact
   `wb deps propagate local <library> --to <consumer> --undo` that clears it;
   for a `go.work` no stream records, it names a commit, restore or manual
   removal instead. A `go.work` committed and unchanged from `HEAD` is
   repository content and is not refused.
2. **capture** uncommitted work and print where it went, **before** anything is
   removed. A dirty worktree is *not* a refusal: refusing one would leave
   exactly the choice this verb exists to remove — hand-roll the removal, or
   leave residue. The work is captured as a git stash commit in the repository
   the worktree was cut from, so it survives the removal, and the exact SHA is
   printed. Recover it with `git stash apply <sha>`.
3. **seal** a closing note into the Work Log (`--note` supplies the text).
4. **retire** each worktree through the existing `wb worktree retire`
   transaction — so cleanup's own guards still apply. An unmerged branch is
   refused by cleanup with its reason, not deleted by some other route here.
5. **release** the fleet-wide claim, but only once every worktree is gone. A
   claim released while a checkout survives would advertise the task as free.

Flags: `--apply`, `--repo` (narrow a coordinated task), `--note`, `--no-capture`
(only when the work is already preserved elsewhere), `--format`.

If a capture fails, **nothing is removed** — retiring a checkout whose work
could not be preserved is the one outcome that loses data irrecoverably.
