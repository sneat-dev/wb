---
command: wb worktree retire
---

## What it is for
<!-- section: what-it-is-for -->

`wb worktree retire` ends one named task, or one branch: it removes the task's
worktrees and branches once their work has landed. Modes cover work that did
not land: `--preserve` archives it, `--saved` drops only the local checkout of
work saved on origin, and `--discard` deletes unmerged work the founder decided
to drop. Every mode is a dry run until `--apply`.

## When to use it
<!-- section: when-to-use-it -->

Use it for one task you just finished or dropped. Use `wb clean` to sweep every
finished item across the fleet. Use `--discard` only for work someone decided
to throw away, such as a lane replaced by a squash or a comparison attempt that
lost: it deletes the checkout with its dirty files, the local branch and the
remote branch in every repository of the task, and archives nothing.

## Example
<!-- section: example -->

```sh
# Retire a landed task, including its origin branch
wb worktree retire my-task --apply --remote

# See what discarding a dropped task would delete and its plan digest,
# then delete exactly that
wb worktree retire my-task --discard --confirm my-task
wb worktree retire my-task --discard --confirm my-task --plan <digest> --apply

# Pin each head under refs/tags/retired/ before discarding
wb worktree retire my-task --discard --confirm my-task --keep-tag
wb worktree retire my-task --discard --confirm my-task --keep-tag --plan <digest> --apply
```

## Pitfalls
<!-- section: pitfalls -->

- Without landing evidence, plain retirement refuses. It never deletes
  unmerged work; that takes `--preserve`, `--saved` or `--discard`.
- `--discard` takes exactly one task, and `--confirm` must repeat its exact
  name. Any other retirement flag with it is a usage error (exit 2).
- `--apply` needs the `--plan` digest the dry run printed. If the evidence
  changed since then (a new commit, a moved remote, any dirty or ignored file
  added, removed or rewritten, a repository that joined the task), apply
  deletes nothing and exits 2: dry-run again. Only 20 names print per
  repository, but every path and its content are bound.
- An open pull request, an adopted checkout, a protected or default branch, an
  origin with more than one destination, a `url.*.insteadOf` or
  `pushInsteadOf` rule rewriting it or a remote named after it, a symbolic branch ref, a checkout with no
  Work Log claim naming the task and its live branch, another checkout or
  repository inside the checkout (bare, or `.git` in any letter case), or another machine's claim refuses the whole
  task. Close the pull request first.
- `--apply` checks the remote task store for another machine's claim, as
  `--preserve` does, and refuses when none is configured.
- After an interrupted discard, dry-run again and apply the new plan. A branch
  recreated after the interrupted run deleted it is refused; delete it by hand
  if it should go. A plan made with `--keep-tag` applies only with
  `--keep-tag`; the tag carries the apply day's date.
- Not guarded: a file written into the checkout after the last check, a pull
  request opened after the last check before the push, and concurrent changes
  to another repository during a coordinated apply.
